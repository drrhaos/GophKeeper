package crypt

import (
	"bufio"
	"bytes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
)

// Формат файла: сигнатура, соль и блоки AES-GCM по chunkSize байт.
// Номер блока и признак последнего блока входят в nonce, поэтому перестановка
// блоков и обрезка файла обнаруживаются при расшифровке.
const (
	fileMagic    = "GKFILE2\n"
	fileSaltSize = 32
	chunkSize    = 64 * 1024
)

func (c *Cipher) fileAEAD(salt []byte) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, c.key, salt, "gophkeeper file", keySize)
	if err != nil {
		return nil, err
	}
	return newGCM(key)
}

func chunkNonce(size int, number uint64, last bool) []byte {
	nonce := make([]byte, size)
	binary.BigEndian.PutUint64(nonce, number)
	if last {
		nonce[size-1] = 1
	}
	return nonce
}

// readChunk читает очередной блок и сообщает, является ли он последним.
func readChunk(r *bufio.Reader, buf []byte) (n int, last bool, err error) {
	n, err = io.ReadFull(r, buf)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return n, true, nil
	}
	if err != nil {
		return n, false, err
	}
	_, err = r.Peek(1)
	if errors.Is(err, io.EOF) {
		return n, true, nil
	}
	return n, false, err
}

// EncryptStream шифрует src и записывает результат в dst.
func (c *Cipher) EncryptStream(dst io.Writer, src io.Reader) error {
	salt := make([]byte, fileSaltSize)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	aead, err := c.fileAEAD(salt)
	if err != nil {
		return err
	}
	if _, err := dst.Write(append([]byte(fileMagic), salt...)); err != nil {
		return err
	}

	r := bufio.NewReader(src)
	buf := make([]byte, chunkSize)
	for number := uint64(0); ; number++ {
		n, last, err := readChunk(r, buf)
		if err != nil {
			return err
		}
		if _, err := dst.Write(aead.Seal(nil, chunkNonce(aead.NonceSize(), number, last), buf[:n], nil)); err != nil {
			return err
		}
		if last {
			return nil
		}
	}
}

// DecryptStream расшифровывает src и записывает результат в dst. Файлы без
// сигнатуры загружены старыми версиями клиента без шифрования и копируются как есть.
func (c *Cipher) DecryptStream(dst io.Writer, src io.Reader) error {
	r := bufio.NewReader(src)
	magic, err := r.Peek(len(fileMagic))
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if !bytes.Equal(magic, []byte(fileMagic)) {
		_, err := io.Copy(dst, r)
		return err
	}

	header := make([]byte, len(fileMagic)+fileSaltSize)
	if _, err := io.ReadFull(r, header); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrDecrypt
		}
		return err
	}
	aead, err := c.fileAEAD(header[len(fileMagic):])
	if err != nil {
		return err
	}

	buf := make([]byte, chunkSize+aead.Overhead())
	for number := uint64(0); ; number++ {
		n, last, err := readChunk(r, buf)
		if err != nil {
			return err
		}
		plaintext, err := aead.Open(nil, chunkNonce(aead.NonceSize(), number, last), buf[:n], nil)
		if err != nil {
			return ErrDecrypt
		}
		if _, err := dst.Write(plaintext); err != nil {
			return err
		}
		if last {
			return nil
		}
	}
}
