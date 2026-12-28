package mocks

import (
	"testing"

	"gophkeeper/internal/store"
	"gophkeeper/internal/store/storetest"
)

func TestMemoryStore(t *testing.T) {
	storetest.Run(t, func(*testing.T) store.StorageInterface { return NewMemoryStore() })
}
