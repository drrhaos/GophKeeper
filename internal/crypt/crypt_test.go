// Package crypt предназначен для шифрования данных.
package crypt

import (
	"bytes"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"testing"

	"gophkeeper/pkg/proto"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	googleproto "google.golang.org/protobuf/proto"
)

func newTestCipher(t *testing.T, secret, login string) *Cipher {
	t.Helper()
	c, err := NewCipher(secret, login)
	require.NoError(t, err)
	return c
}

func TestNewCipher_EmptySecret(t *testing.T) {
	_, err := NewCipher("", "user")
	assert.ErrorIs(t, err, ErrEmptySecret)
}

func TestEncDecField(t *testing.T) {
	field := &proto.FieldKeep{
		Name: "name", Login: "login", Password: "password", Data: "data",
		CardNumber: "4111", CardCVC: "123", CardDate: "12/30", CardOwner: "owner", FileName: "f.txt",
	}
	enc, err := newTestCipher(t, "secret", "user").EncField(field)
	require.NoError(t, err)
	assert.NotContains(t, enc.String(), "password\"")

	// Ключ зависит только от секрета и логина: другое устройство читает запись.
	dec, err := newTestCipher(t, "secret", "user").DecField(enc)
	require.NoError(t, err)
	assert.True(t, googleproto.Equal(field, dec), "got %v", dec)

	_, err = newTestCipher(t, "other", "user").DecField(enc)
	assert.ErrorIs(t, err, ErrDecrypt)
	_, err = newTestCipher(t, "secret", "user2").DecField(enc)
	assert.ErrorIs(t, err, ErrDecrypt)
}

func TestDecrypt_LegacyFormat(t *testing.T) {
	hash := md5.Sum([]byte("test"))
	aead, err := newGCM([]byte(hex.EncodeToString(hash[:])))
	require.NoError(t, err)
	nonce := make([]byte, aead.NonceSize())
	old := base64.StdEncoding.EncodeToString(aead.Seal(nonce, nonce, []byte("old value"), nil))

	got, err := newTestCipher(t, "test", "user").Decrypt(old)
	require.NoError(t, err)
	assert.Equal(t, "old value", got)
}

func TestDecrypt_Invalid(t *testing.T) {
	c := newTestCipher(t, "secret", "user")
	for _, data := range []string{"YWJj", "v2:YWJj", "v2:", "не base64"} {
		_, err := c.Decrypt(data)
		assert.ErrorIs(t, err, ErrDecrypt, data)
	}
}

func TestStream(t *testing.T) {
	c := newTestCipher(t, "secret", "user")
	for _, size := range []int{0, 1, 1500, chunkSize - 1, chunkSize, chunkSize + 1, 2 * chunkSize} {
		plain := make([]byte, size)
		_, _ = rand.Read(plain)

		var enc, dec bytes.Buffer
		require.NoError(t, c.EncryptStream(&enc, bytes.NewReader(plain)))
		require.NoError(t, c.DecryptStream(&dec, bytes.NewReader(enc.Bytes())))
		assert.True(t, bytes.Equal(plain, dec.Bytes()), "size %d", size)
	}
}

func TestStream_DetectsCorruption(t *testing.T) {
	c := newTestCipher(t, "secret", "user")
	var enc bytes.Buffer
	require.NoError(t, c.EncryptStream(&enc, bytes.NewReader(make([]byte, 2*chunkSize))))
	data := enc.Bytes()

	flipped := bytes.Clone(data)
	flipped[len(flipped)-1] ^= 1
	header := len(fileMagic) + fileSaltSize
	for name, broken := range map[string][]byte{
		"изменен байт":           flipped,
		"обрезан по границе":     data[:header+chunkSize+16],
		"обрезан внутри блока":   data[:header+100],
		"обрезан заголовок":      data[:len(fileMagic)+3],
		"остался один заголовок": data[:header],
	} {
		assert.ErrorIs(t, c.DecryptStream(&bytes.Buffer{}, bytes.NewReader(broken)), ErrDecrypt, name)
	}
}

func TestStream_LegacyPlainFile(t *testing.T) {
	c := newTestCipher(t, "secret", "user")
	for _, plain := range []string{"", "abc", "обычный файл без шифрования"} {
		var dec bytes.Buffer
		require.NoError(t, c.DecryptStream(&dec, bytes.NewReader([]byte(plain))))
		assert.Equal(t, plain, dec.String())
	}
}
