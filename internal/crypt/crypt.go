// Package crypt предназначен для шифрования данных.
//
// Записи и файлы шифруются случайным ключом данных. Сам ключ данных хранится
// зашифрованным ключом, выведенным из мастер-пароля (см. Cipher.Wrap).
package crypt

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"gophkeeper/pkg/proto"
)

const (
	// prefixV3 обозначает версию формата шифрования полей.
	prefixV3 = "v3:"

	// KeySize размер ключа данных.
	KeySize = 32
	// KeyIDSize размер идентификатора ключа данных.
	KeyIDSize = 16
)

var (
	ErrEmptyMaster = errors.New("мастер-пароль не может быть пустым")                           // ErrEmptyMaster не задан мастер-пароль.
	ErrDecrypt     = errors.New("не удалось расшифровать: неверный ключ или данные повреждены") // ErrDecrypt данные не удалось расшифровать.
)

// Cipher шифрует и расшифровывает данные пользователя ключом данных.
type Cipher struct {
	key   []byte
	id    []byte
	field cipher.AEAD
	blob  cipher.AEAD
}

// NewDataKey создает случайный ключ данных.
func NewDataKey() []byte {
	key := make([]byte, KeySize)
	_, _ = rand.Read(key) // не возвращает ошибок
	return key
}

// NewCipher создает шифр для ключа данных.
func NewCipher(dataKey []byte) (*Cipher, error) {
	if len(dataKey) != KeySize {
		return nil, fmt.Errorf("неверный размер ключа данных: %d", len(dataKey))
	}
	c := &Cipher{key: append([]byte(nil), dataKey...)}
	var err error
	// Идентификатор не секретен. По нему видно, что ключ подменен, даже когда
	// мастер-пароль неизвестен.
	if c.id, err = hkdf.Key(sha256.New, c.key, nil, "gophkeeper key id", KeyIDSize); err != nil {
		return nil, err
	}
	if c.field, err = c.derive(nil, "gophkeeper field"); err != nil {
		return nil, err
	}
	if c.blob, err = c.derive(nil, "gophkeeper blob"); err != nil {
		return nil, err
	}
	return c, nil
}

// KeyID возвращает идентификатор ключа данных.
func (c *Cipher) KeyID() []byte {
	return append([]byte(nil), c.id...)
}

// Wipe стирает ключ данных из памяти. После этого шифр использовать нельзя.
func (c *Cipher) Wipe() {
	clear(c.key)
}

// derive создает шифр с ключом, производным от ключа данных.
func (c *Cipher) derive(salt []byte, info string) (cipher.AEAD, error) {
	key, err := hkdf.Key(sha256.New, c.key, salt, info, KeySize)
	if err != nil {
		return nil, err
	}
	return newGCM(key)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func seal(aead cipher.AEAD, plaintext []byte, aad []byte) []byte {
	nonce := make([]byte, aead.NonceSize())
	_, _ = rand.Read(nonce) // не возвращает ошибок
	return aead.Seal(nonce, nonce, plaintext, aad)
}

func open(aead cipher.AEAD, data []byte, aad []byte) ([]byte, error) {
	if len(data) < aead.NonceSize() {
		return nil, ErrDecrypt
	}
	nonce, ciphertext := data[:aead.NonceSize()], data[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plaintext, nil
}

// Seal шифрует произвольные данные. Расшифровать их можно только с тем же aad.
func (c *Cipher) Seal(aad []byte, plaintext []byte) []byte {
	return seal(c.blob, plaintext, aad)
}

// Unseal расшифровывает результат Seal.
func (c *Cipher) Unseal(aad []byte, data []byte) ([]byte, error) {
	return open(c.blob, data, aad)
}

type recordField struct {
	name  string
	value *string
}

// recordFields перечисляет шифруемые поля записи. Имена входят в
// аутентифицируемые данные, поэтому менять их нельзя.
func recordFields(rec *proto.FieldKeep) []recordField {
	return []recordField{
		{"name", &rec.Name},
		{"login", &rec.Login},
		{"password", &rec.Password},
		{"data", &rec.Data},
		{"cardNumber", &rec.CardNumber},
		{"cardCVC", &rec.CardCVC},
		{"cardDate", &rec.CardDate},
		{"cardOwner", &rec.CardOwner},
		{"fileName", &rec.FileName},
	}
}

// EncRecord шифрует поля записи с идентификатором id.
func (c *Cipher) EncRecord(id string, dec *proto.FieldKeep) *proto.FieldKeep {
	enc := &proto.FieldKeep{}
	src := recordFields(dec)
	for i, dst := range recordFields(enc) {
		*dst.value = c.encField(id, dst.name, *src[i].value)
	}
	return enc
}

// DecRecord расшифровывает поля записи с идентификатором id. Значения, взятые
// из другой записи или другого поля, отклоняются.
func (c *Cipher) DecRecord(id string, enc *proto.FieldKeep) (*proto.FieldKeep, error) {
	if enc == nil {
		return nil, ErrDecrypt
	}
	dec := &proto.FieldKeep{}
	src := recordFields(enc)
	for i, dst := range recordFields(dec) {
		value, err := c.decField(id, dst.name, *src[i].value)
		if err != nil {
			return nil, err
		}
		*dst.value = value
	}
	return dec, nil
}

// fieldAAD привязывает значение к записи и полю. Имена полей не содержат
// нулевых байтов, поэтому разбор однозначен при любом id.
func fieldAAD(id string, field string) []byte {
	return []byte(id + "\x00" + field)
}

// encField шифрует строку. Пустая строка остается пустой.
func (c *Cipher) encField(id string, field string, value string) string {
	if value == "" {
		return ""
	}
	return prefixV3 + base64.StdEncoding.EncodeToString(seal(c.field, []byte(value), fieldAAD(id, field)))
}

func (c *Cipher) decField(id string, field string, value string) (string, error) {
	if value == "" {
		return "", nil
	}
	encoded, ok := strings.CutPrefix(value, prefixV3)
	if !ok {
		return "", ErrDecrypt
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", ErrDecrypt
	}
	plaintext, err := open(c.field, data, fieldAAD(id, field))
	return string(plaintext), err
}
