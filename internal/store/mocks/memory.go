package mocks

import (
	"context"
	"sync"

	"gophkeeper/internal/store"
	"gophkeeper/pkg/proto"

	"github.com/google/uuid"
)

// MemoryStore хранит данные в памяти, используется в сквозных тестах.
type MemoryStore struct {
	mu     sync.Mutex
	users  map[string]string
	fields map[string]map[string]*proto.FieldKeep
}

// NewMemoryStore создает пустое хранилище.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{users: map[string]string{}, fields: map[string]map[string]*proto.FieldKeep{}}
}

// UserRegister добавляет пользователя.
func (m *MemoryStore) UserRegister(_ context.Context, login string, password string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[login]; ok {
		return store.ErrLoginDuplicate
	}
	m.users[login] = password
	m.fields[login] = map[string]*proto.FieldKeep{}
	return nil
}

// UserLogin проверяет учетные данные.
func (m *MemoryStore) UserLogin(_ context.Context, login string, password string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if stored, ok := m.users[login]; !ok || stored != password {
		return store.ErrAuthentication
	}
	return nil
}

// AddField добавляет запись.
func (m *MemoryStore) AddField(_ context.Context, user string, data *proto.FieldKeep) (string, *proto.FieldKeep, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[user]; !ok {
		return "", nil, false
	}
	id := uuid.New().String()
	m.fields[user][id] = data
	return id, data, true
}

// EditField изменяет запись.
func (m *MemoryStore) EditField(_ context.Context, user string, id string, data *proto.FieldKeep) (*proto.FieldKeep, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.fields[user][id]; !ok {
		return nil, false
	}
	m.fields[user][id] = data
	return data, true
}

// DelField удаляет запись.
func (m *MemoryStore) DelField(_ context.Context, user string, id string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.fields[user][id]; !ok {
		return "", false
	}
	delete(m.fields[user], id)
	return id, true
}

// ListFields возвращает записи пользователя.
func (m *MemoryStore) ListFields(_ context.Context, user string) (*proto.ListFielsdKeepResponse, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	resp := &proto.ListFielsdKeepResponse{Data: map[string]*proto.FieldKeep{}}
	for id, field := range m.fields[user] {
		resp.Data[id] = field
	}
	_, ok := m.users[user]
	return resp, ok
}

// HasField проверяет принадлежность записи.
func (m *MemoryStore) HasField(_ context.Context, user string, id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.fields[user][id]
	return ok
}
