package crypt

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"

	"golang.org/x/crypto/argon2"
)

// ErrKeyFormat зашифрованный ключ данных поврежден или создан другой версией программы.
var ErrKeyFormat = errors.New("неизвестный формат зашифрованного ключа данных")

// KDFParams параметры Argon2id.
type KDFParams struct {
	Time    uint32
	Memory  uint32 // КиБ
	Threads uint8
}

// DefaultKDF параметры, с которыми создаются новые ключи.
var DefaultKDF = KDFParams{Time: 3, Memory: 64 * 1024, Threads: 4}

// Границы параметров. Зашифрованный ключ приходит и с сервера, которому клиент
// не доверяет: без верхней границы сервер мог бы исчерпать память клиента.
const (
	minMemory  = 8 * 1024
	maxMemory  = 512 * 1024
	maxTime    = 10
	maxThreads = 16
)

func (p KDFParams) valid() bool {
	return p.Time >= 1 && p.Time <= maxTime &&
		p.Memory >= minMemory && p.Memory <= maxMemory &&
		p.Threads >= 1 && p.Threads <= maxThreads
}

func (p KDFParams) derive(master []byte, salt []byte) []byte {
	return argon2.IDKey(master, salt, p.Time, p.Memory, p.Threads, KeySize)
}

// Формат зашифрованного ключа: сигнатура с версией, параметры Argon2id, соль,
// идентификатор ключа данных, nonce и сам ключ, зашифрованный AES-GCM. Все, что
// до nonce, входит в аутентифицируемые данные.
const (
	keyMagic      = "GKKEY1\n"
	kdfOffset     = len(keyMagic)
	saltOffset    = kdfOffset + 4 + 4 + 1
	keySaltSize   = 16
	keyIDOffset   = saltOffset + keySaltSize
	keyHeaderSize = keyIDOffset + KeyIDSize

	// WrappedSize размер зашифрованного ключа данных.
	WrappedSize = keyHeaderSize + 12 + KeySize + 16
)

// Wrap шифрует ключ данных мастер-паролем.
func (c *Cipher) Wrap(master []byte, params KDFParams) ([]byte, error) {
	if len(master) == 0 {
		return nil, ErrEmptyMaster
	}
	if !params.valid() {
		return nil, ErrKeyFormat
	}
	salt := make([]byte, keySaltSize)
	_, _ = rand.Read(salt) // не возвращает ошибок

	header := []byte(keyMagic)
	header = binary.BigEndian.AppendUint32(header, params.Time)
	header = binary.BigEndian.AppendUint32(header, params.Memory)
	header = append(header, params.Threads)
	header = append(header, salt...)
	header = append(header, c.id...)

	aead, err := newGCM(params.derive(master, salt))
	if err != nil {
		return nil, err
	}
	return append(header, seal(aead, c.key, header)...), nil
}

// Unwrap расшифровывает ключ данных и создает шифр. Неверный мастер-пароль дает
// ErrDecrypt, негодный формат - ErrKeyFormat.
func Unwrap(wrapped []byte, master []byte) (*Cipher, error) {
	if _, err := WrappedKeyID(wrapped); err != nil {
		return nil, err
	}
	header := wrapped[:keyHeaderSize]
	params := KDFParams{
		Time:    binary.BigEndian.Uint32(header[kdfOffset:]),
		Memory:  binary.BigEndian.Uint32(header[kdfOffset+4:]),
		Threads: header[kdfOffset+8],
	}
	if !params.valid() {
		return nil, ErrKeyFormat
	}
	if len(master) == 0 {
		return nil, ErrDecrypt
	}

	aead, err := newGCM(params.derive(master, header[saltOffset:keyIDOffset]))
	if err != nil {
		return nil, err
	}
	dataKey, err := open(aead, wrapped[keyHeaderSize:], header)
	if err != nil {
		return nil, err
	}
	defer clear(dataKey)
	return NewCipher(dataKey)
}

// WrappedKeyID возвращает идентификатор ключа данных, не расшифровывая сам ключ.
func WrappedKeyID(wrapped []byte) ([]byte, error) {
	if len(wrapped) != WrappedSize || !bytes.HasPrefix(wrapped, []byte(keyMagic)) {
		return nil, ErrKeyFormat
	}
	return bytes.Clone(wrapped[keyIDOffset:keyHeaderSize]), nil
}
