// Package mocks содержит хранилище для тестов.
package mocks

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"slices"
	"sync"
	"time"

	"gophkeeper/internal/store"
	"gophkeeper/pkg/proto"

	protobuf "google.golang.org/protobuf/proto"
)

type memoryUser struct {
	password     string
	wrappedKey   []byte
	session      string
	registeredAt time.Time
	lastTime     time.Time
}

type memoryField struct {
	user        string
	data        *proto.FieldKeep
	version     int64
	fileVersion int64
	fileCounter int64
}

// MemoryStore хранит данные в памяти, используется в сквозных тестах.
type MemoryStore struct {
	mu      sync.Mutex
	users   map[string]*memoryUser
	fields  map[string]*memoryField
	deleted map[string]string // логин владельца по UUID удаленной записи
}

var _ store.StorageInterface = (*MemoryStore)(nil)

// NewMemoryStore создает пустое хранилище.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{users: map[string]*memoryUser{}, fields: map[string]*memoryField{}, deleted: map[string]string{}}
}

func clone(data *proto.FieldKeep) *proto.FieldKeep {
	return protobuf.Clone(data).(*proto.FieldKeep)
}

// UserRegister добавляет пользователя.
func (m *MemoryStore) UserRegister(_ context.Context, login string, password string, wrappedKey []byte) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[login]; ok {
		return "", store.ErrLoginDuplicate
	}
	now := time.Now()
	user := &memoryUser{password: password, wrappedKey: bytes.Clone(wrappedKey), session: rand.Text(),
		registeredAt: now, lastTime: now}
	m.users[login] = user
	return user.session, nil
}

// UserLogin проверяет учетные данные.
func (m *MemoryStore) UserLogin(_ context.Context, login string, password string) ([]byte, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	user, ok := m.users[login]
	if !ok || user.password != password {
		return nil, "", store.ErrAuthentication
	}
	user.lastTime = time.Now()
	return bytes.Clone(user.wrappedKey), user.session, nil
}

// CheckSession проверяет, что сессия действительна.
func (m *MemoryStore) CheckSession(_ context.Context, login string, session string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if user, ok := m.users[login]; !ok || user.session != session {
		return store.ErrUserNotFound
	}
	return nil
}

// SetPassword меняет пароль и сессию.
func (m *MemoryStore) SetPassword(_ context.Context, login string, password string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	user, ok := m.users[login]
	if !ok {
		return store.ErrUserNotFound
	}
	user.password = password
	user.session = rand.Text()
	return nil
}

// ListUsers возвращает пользователей.
func (m *MemoryStore) ListUsers(_ context.Context) ([]store.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := map[string]int{}
	for _, field := range m.fields {
		count[field.user]++
	}
	var users []store.User
	for login, user := range m.users {
		users = append(users, store.User{Login: login, RegisteredAt: user.registeredAt,
			LastTime: user.lastTime, Fields: count[login]})
	}
	slices.SortFunc(users, func(a, b store.User) int { return cmp.Compare(a.Login, b.Login) })
	return users, nil
}

// DeleteUser удаляет пользователя и его записи.
func (m *MemoryStore) DeleteUser(_ context.Context, login string, dropFile func(id string) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[login]; !ok {
		return store.ErrUserNotFound
	}
	for id, field := range m.fields {
		if field.user == login {
			if err := dropFile(id); err != nil {
				return err
			}
		}
	}
	for id, field := range m.fields {
		if field.user == login {
			delete(m.fields, id)
		}
	}
	for id, user := range m.deleted {
		if user == login {
			delete(m.deleted, id)
		}
	}
	delete(m.users, login)
	return nil
}

// SetKey заменяет ключ, если старое значение совпало.
func (m *MemoryStore) SetKey(_ context.Context, login string, oldKey []byte, newKey []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	user, ok := m.users[login]
	if !ok {
		return store.ErrUserNotFound
	}
	if !bytes.Equal(user.wrappedKey, oldKey) {
		return store.ErrConflict
	}
	user.wrappedKey = bytes.Clone(newKey)
	return nil
}

// AddField добавляет запись.
func (m *MemoryStore) AddField(_ context.Context, user string, id string, data *proto.FieldKeep) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[user]; !ok {
		return 0, store.ErrUserNotFound
	}
	_, exists := m.fields[id]
	if _, deleted := m.deleted[id]; exists || deleted {
		return 0, store.ErrFieldExists
	}
	m.fields[id] = &memoryField{user: user, data: clone(data), version: 1}
	return 1, nil
}

func (m *MemoryStore) find(user string, id string, baseVersion int64) (*memoryField, error) {
	field, ok := m.fields[id]
	if !ok || field.user != user {
		return nil, store.ErrFieldNotFound
	}
	if baseVersion != 0 && baseVersion != field.version {
		return nil, store.ErrConflict
	}
	return field, nil
}

// EditField изменяет запись.
func (m *MemoryStore) EditField(_ context.Context, user string, id string, data *proto.FieldKeep, baseVersion int64, dropFile func() error) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	field, err := m.find(user, id, baseVersion)
	if err != nil {
		return 0, err
	}
	if data.GetFileName() == "" {
		if err := dropFile(); err != nil {
			return 0, err
		}
		field.fileVersion = 0
	}
	field.data = clone(data)
	field.version++
	return field.version, nil
}

// DelField удаляет запись.
func (m *MemoryStore) DelField(_ context.Context, user string, id string, baseVersion int64, dropFile func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, err := m.find(user, id, baseVersion); err != nil {
		return err
	}
	if err := dropFile(); err != nil {
		return err
	}
	delete(m.fields, id)
	m.deleted[id] = user
	return nil
}

// ListFields возвращает записи пользователя.
func (m *MemoryStore) ListFields(_ context.Context, user string) (*proto.ListFieldsKeepResponse, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.users[user]; !ok {
		return nil, store.ErrUserNotFound
	}
	resp := &proto.ListFieldsKeepResponse{
		Data:         map[string]*proto.FieldKeep{},
		Versions:     map[string]int64{},
		FileVersions: map[string]int64{},
	}
	for id, field := range m.fields {
		if field.user == user {
			resp.Data[id] = clone(field.data)
			resp.Versions[id] = field.version
			resp.FileVersions[id] = field.fileVersion
		}
	}
	for id, owner := range m.deleted {
		if owner == user {
			resp.Deleted = append(resp.Deleted, id)
		}
	}
	return resp, nil
}

// CheckField проверяет принадлежность записи.
func (m *MemoryStore) CheckField(_ context.Context, user string, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, err := m.find(user, id, 0)
	return err
}

// SaveFile увеличивает версию файла.
func (m *MemoryStore) SaveFile(_ context.Context, user string, id string, onCommit func() error) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	field, err := m.find(user, id, 0)
	if err != nil {
		return 0, err
	}
	if err := onCommit(); err != nil {
		return 0, err
	}
	field.fileCounter++
	field.fileVersion = field.fileCounter
	return field.fileVersion, nil
}
