package sqlstore

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

// Сравнение с фиктивным хешем должно занимать столько же, сколько с настоящим.
func TestDummyHash(t *testing.T) {
	cost, err := bcrypt.Cost(dummyHash)
	require.NoError(t, err)
	assert.Equal(t, bcrypt.DefaultCost, cost)
	assert.ErrorIs(t, bcrypt.CompareHashAndPassword(dummyHash, []byte("x")), bcrypt.ErrMismatchedHashAndPassword)
}
