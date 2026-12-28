package crypt

import (
	"bufio"
	"bytes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
)

// Формат файла: сигнатура, соль и блоки AES-GCM по chunkSize байт.
// Номер блока и признак последнего блока входят в nonce, поэтому перестановка
// блоков и обрезка файла обнаруживаются при расшифровке. Ключ файла зависит от
// идентификатора записи, поэтому файл нельзя выдать за файл другой записи.
const (
	fileMagic    = "GKFILE3\n"
	fileSaltSize = 32
	chunkSize    = 64 * 1024
)

func (c *Cipher) fileAEAD(id string, salt []byte) (cipher.AEAD, error) {
	return c.derive(salt, "gophkeeper file\x00"+id)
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

// EncryptStream шифрует файл src записи id и записывает результат в dst.
func (c *Cipher) EncryptStream(id string, dst io.Writer, src io.Reader) error {
	salt := make([]byte, fileSaltSize)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	aead, err := c.fileAEAD(id, salt)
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

// DecryptStream расшифровывает файл src записи id и записывает результат в dst.
// Данные без сигнатуры отклоняются: сервер не может подменить файл незашифрованным.
func (c *Cipher) DecryptStream(id string, dst io.Writer, src io.Reader) error {
	r := bufio.NewReader(src)
	header := make([]byte, len(fileMagic)+fileSaltSize)
	if _, err := io.ReadFull(r, header); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return ErrDecrypt
		}
		return err
	}
	if !bytes.HasPrefix(header, []byte(fileMagic)) {
		return ErrDecrypt
	}
	aead, err := c.fileAEAD(id, header[len(fileMagic):])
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
