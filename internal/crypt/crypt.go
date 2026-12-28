// Package crypt предназначен для шифрования данных.
package crypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"gophkeeper/pkg/proto"

	"golang.org/x/crypto/argon2"
)

const (
	// prefixV2 отмечает данные, зашифрованные ключом Argon2id.
	// Данные без префикса созданы старыми версиями клиента (ключ MD5).
	prefixV2 = "v2:"

	keySize       = 32
	argonTime     = 3
	argonMemory   = 64 * 1024 // КиБ
	argonParallel = 4
)

var (
	ErrEmptySecret = errors.New("encryption secret is empty")                        // ErrEmptySecret не задан ключ шифрования.
	ErrDecrypt     = errors.New("unable to decrypt: wrong secret or corrupted data") // ErrDecrypt данные не удалось расшифровать.
)

// Cipher шифрует и расшифровывает данные пользователя.
type Cipher struct {
	key    []byte
	aead   cipher.AEAD
	legacy cipher.AEAD
}

// NewCipher выводит ключ из секрета. Соль зависит от логина, поэтому на всех
// устройствах пользователя получается одинаковый ключ.
func NewCipher(secret string, login string) (*Cipher, error) {
	if secret == "" {
		return nil, ErrEmptySecret
	}

	salt := sha256.Sum256([]byte("gophkeeper:v2:" + login))
	key := argon2.IDKey([]byte(secret), salt[:], argonTime, argonMemory, argonParallel, keySize)
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}

	// Ключ старого формата, нужен только для чтения ранее сохраненных записей.
	hash := md5.Sum([]byte(secret))
	legacy, err := newGCM([]byte(hex.EncodeToString(hash[:])))
	if err != nil {
		return nil, err
	}

	return &Cipher{key: key, aead: aead, legacy: legacy}, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// fieldPairs сопоставляет шифруемые поля двух записей.
func fieldPairs(dst, src *proto.FieldKeep) map[*string]string {
	return map[*string]string{
		&dst.Name:       src.GetName(),
		&dst.Login:      src.GetLogin(),
		&dst.Password:   src.GetPassword(),
		&dst.Data:       src.GetData(),
		&dst.CardNumber: src.GetCardNumber(),
		&dst.CardCVC:    src.GetCardCVC(),
		&dst.CardDate:   src.GetCardDate(),
		&dst.CardOwner:  src.GetCardOwner(),
		&dst.FileName:   src.GetFileName(),
	}
}

// EncField шифрует данные
func (c *Cipher) EncField(dec *proto.FieldKeep) (*proto.FieldKeep, error) {
	enc := &proto.FieldKeep{}
	for dst, value := range fieldPairs(enc, dec) {
		res, err := c.Encrypt(value)
		if err != nil {
			return nil, err
		}
		*dst = res
	}
	return enc, nil
}

// DecField расшифровывает данные
func (c *Cipher) DecField(enc *proto.FieldKeep) (*proto.FieldKeep, error) {
	dec := &proto.FieldKeep{}
	for dst, value := range fieldPairs(dec, enc) {
		res, err := c.Decrypt(value)
		if err != nil {
			return nil, err
		}
		*dst = res
	}
	return dec, nil
}

// Encrypt шифрует строку. Пустая строка остается пустой.
func (c *Cipher) Encrypt(plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	nonce := make([]byte, c.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate nonce: %w", err)
	}
	ciphertext := c.aead.Seal(nonce, nonce, []byte(plaintext), nil)

	return prefixV2 + base64.StdEncoding.EncodeToString(ciphertext), nil
}

// Decrypt расшифровывает строку, в том числе сохраненную в старом формате.
func (c *Cipher) Decrypt(data string) (string, error) {
	if data == "" {
		return "", nil
	}

	aead := c.legacy
	encoded, isV2 := strings.CutPrefix(data, prefixV2)
	if isV2 {
		aead = c.aead
	}

	ciphertext, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(ciphertext) < aead.NonceSize() {
		return "", ErrDecrypt
	}
	nonce, ciphertext := ciphertext[:aead.NonceSize()], ciphertext[aead.NonceSize():]

	plaintext, err := aead.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", ErrDecrypt
	}

	return string(plaintext), nil
}
