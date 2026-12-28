// Package crypt предназначен для шифрования данных.
package crypt

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"strings"
	"testing"

	"gophkeeper/pkg/proto"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	googleproto "google.golang.org/protobuf/proto"
)

var testKDF = KDFParams{Time: 1, Memory: minMemory, Threads: 1}

func newTestCipher(t *testing.T) *Cipher {
	t.Helper()
	c, err := NewCipher(NewDataKey())
	require.NoError(t, err)
	return c
}

func TestNewCipher_BadKey(t *testing.T) {
	_, err := NewCipher([]byte("short"))
	assert.Error(t, err)
}

func TestWrap(t *testing.T) {
	c := newTestCipher(t)
	for _, params := range []KDFParams{testKDF, DefaultKDF} {
		first, err := c.Wrap([]byte("master"), params)
		require.NoError(t, err)
		second, err := c.Wrap([]byte("master"), params)
		require.NoError(t, err)
		assert.NotEqual(t, first, second, "соль должна быть случайной")
		assert.False(t, bytes.Contains(first, c.key))

		got, err := Unwrap(first, []byte("master"))
		require.NoError(t, err)
		assert.Equal(t, c.key, got.key)
		_, err = Unwrap(first, []byte("other"))
		assert.ErrorIs(t, err, ErrDecrypt)
		_, err = Unwrap(first, nil)
		assert.ErrorIs(t, err, ErrDecrypt)

		id, err := WrappedKeyID(first)
		require.NoError(t, err)
		assert.Equal(t, c.KeyID(), id)
	}
	_, err := c.Wrap(nil, testKDF)
	assert.ErrorIs(t, err, ErrEmptyMaster)
	assert.NotEqual(t, c.KeyID(), newTestCipher(t).KeyID())
}

func TestUnwrap_Untrusted(t *testing.T) {
	wrapped, err := newTestCipher(t).Wrap([]byte("master"), testKDF)
	require.NoError(t, err)

	params := func(time, memory uint32, threads uint8) []byte {
		res := bytes.Clone(wrapped)
		binary.BigEndian.PutUint32(res[kdfOffset:], time)
		binary.BigEndian.PutUint32(res[kdfOffset+4:], memory)
		res[kdfOffset+8] = threads
		return res
	}
	for name, broken := range map[string][]byte{
		"пустой":        nil,
		"обрезан":       wrapped[:len(wrapped)-1],
		"другая версия": append([]byte("GKKEY2\n"), wrapped[len(keyMagic):]...),
		"нулевое время": params(0, minMemory, 1),
		"много времени": params(maxTime+1, minMemory, 1),
		"мало памяти":   params(1, 1024, 1),
		"много памяти":  params(1, 1<<31, 1),
		"нет потоков":   params(1, minMemory, 0),
		"много потоков": params(1, minMemory, 255),
	} {
		_, err := Unwrap(broken, []byte("master"))
		assert.ErrorIs(t, err, ErrKeyFormat, name)
	}

	// Любой измененный байт за пределами параметров обнаруживается.
	for i := saltOffset; i < len(wrapped); i++ {
		broken := bytes.Clone(wrapped)
		broken[i] ^= 1
		_, err := Unwrap(broken, []byte("master"))
		assert.ErrorIs(t, err, ErrDecrypt, "байт %d", i)
	}
}

func TestRecord(t *testing.T) {
	c := newTestCipher(t)
	field := &proto.FieldKeep{
		Name: "name", Login: "login", Password: "password", Data: "data",
		CardNumber: "4111", CardCVC: "123", CardDate: "12/30", CardOwner: "owner", FileName: "f.txt",
	}
	enc := c.EncRecord("id", field)
	assert.NotContains(t, enc.String(), "4111")

	dec, err := c.DecRecord("id", enc)
	require.NoError(t, err)
	assert.True(t, googleproto.Equal(field, dec), "got %v", dec)

	_, err = newTestCipher(t).DecRecord("id", enc)
	assert.ErrorIs(t, err, ErrDecrypt)
	_, err = c.DecRecord("other", enc)
	assert.ErrorIs(t, err, ErrDecrypt, "значения из другой записи")
	enc.Login, enc.Password = enc.Password, enc.Login
	_, err = c.DecRecord("id", enc)
	assert.ErrorIs(t, err, ErrDecrypt, "поля переставлены местами")
	_, err = c.DecRecord("id", nil)
	assert.ErrorIs(t, err, ErrDecrypt)

	assert.True(t, googleproto.Equal(&proto.FieldKeep{}, c.EncRecord("id", &proto.FieldKeep{})), "пустые поля остаются пустыми")
}

func TestDecRecord_Invalid(t *testing.T) {
	c := newTestCipher(t)
	for _, data := range []string{"YWJj", "v2:YWJj", "v3:YWJj", "v3:", "v3:не base64"} {
		_, err := c.DecRecord("id", &proto.FieldKeep{Name: data})
		assert.ErrorIs(t, err, ErrDecrypt, data)
	}
}

func TestSeal(t *testing.T) {
	c := newTestCipher(t)
	data := c.Seal([]byte("a"), []byte("text"))
	got, err := c.Unseal([]byte("a"), data)
	require.NoError(t, err)
	assert.Equal(t, "text", string(got))
	_, err = c.Unseal([]byte("b"), data)
	assert.ErrorIs(t, err, ErrDecrypt)
	_, err = c.Unseal([]byte("a"), data[:5])
	assert.ErrorIs(t, err, ErrDecrypt)
}

func TestStream(t *testing.T) {
	c := newTestCipher(t)
	for _, size := range []int{0, 1, 1500, chunkSize - 1, chunkSize, chunkSize + 1, 2 * chunkSize} {
		plain := make([]byte, size)
		_, _ = rand.Read(plain)

		var enc, dec bytes.Buffer
		require.NoError(t, c.EncryptStream("id", &enc, bytes.NewReader(plain)))
		require.NoError(t, c.DecryptStream("id", &dec, bytes.NewReader(enc.Bytes())))
		assert.True(t, bytes.Equal(plain, dec.Bytes()), "size %d", size)
		assert.ErrorIs(t, c.DecryptStream("other", &dec, bytes.NewReader(enc.Bytes())), ErrDecrypt)
	}
}

func TestStream_DetectsCorruption(t *testing.T) {
	c := newTestCipher(t)
	var enc bytes.Buffer
	require.NoError(t, c.EncryptStream("id", &enc, bytes.NewReader(make([]byte, 2*chunkSize))))
	data := enc.Bytes()

	flipped := bytes.Clone(data)
	flipped[len(flipped)-1] ^= 1
	header := len(fileMagic) + fileSaltSize
	block := chunkSize + 16
	swapped := bytes.Clone(data[:header])
	swapped = append(swapped, data[header+block:]...)
	swapped = append(swapped, data[header:header+block]...)
	for name, broken := range map[string][]byte{
		"изменен байт":           flipped,
		"переставлены блоки":     swapped,
		"обрезан по границе":     data[:header+block],
		"обрезан внутри блока":   data[:header+100],
		"обрезан заголовок":      data[:len(fileMagic)+3],
		"остался один заголовок": data[:header],
	} {
		assert.ErrorIs(t, c.DecryptStream("id", &bytes.Buffer{}, bytes.NewReader(broken)), ErrDecrypt, name)
	}
}

func TestStream_RejectsPlainFile(t *testing.T) {
	c := newTestCipher(t)
	for _, plain := range []string{"", "abc", strings.Repeat("обычный файл без шифрования", 10)} {
		var dec bytes.Buffer
		assert.ErrorIs(t, c.DecryptStream("id", &dec, strings.NewReader(plain)), ErrDecrypt)
		assert.Zero(t, dec.Len())
	}
}
