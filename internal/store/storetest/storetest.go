// Package storetest проверяет, что реализации хранилища ведут себя одинаково.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"gophkeeper/internal/store"
	"gophkeeper/pkg/proto"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	protobuf "google.golang.org/protobuf/proto"
)

func noop() error { return nil }

// Run выполняет проверки. newStore должен возвращать пустое хранилище.
func Run(t *testing.T, newStore func(t *testing.T) store.StorageInterface) {
	for name, test := range map[string]func(*testing.T, store.StorageInterface){
		"Users":              testUsers,
		"Sessions":           testSessions,
		"ListUsers":          testListUsers,
		"DeleteUser":         testDeleteUser,
		"SetKey":             testSetKey,
		"Fields":             testFields,
		"DuplicateUUID":      testDuplicateUUID,
		"ForeignField":       testForeignField,
		"Versions":           testVersions,
		"FileVersions":       testFileVersions,
		"Rollback":           testRollback,
		"Deleted":            testDeleted,
		"ConcurrentDelete":   testConcurrentDelete,
		"ConcurrentRegister": testConcurrentRegister,
		"ConcurrentSetKey":   testConcurrentSetKey,
		"ConcurrentAdd":      testConcurrentAdd,
		"ConcurrentEdit":     testConcurrentEdit,
		"ConcurrentUpload":   testConcurrentUpload,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, newStore(t))
		})
	}
}

func addUser(t *testing.T, s store.StorageInterface, login string) {
	t.Helper()
	_, err := s.UserRegister(context.Background(), login, "pass", nil)
	require.NoError(t, err)
}

func addField(t *testing.T, s store.StorageInterface, user string, data *proto.FieldKeep) string {
	t.Helper()
	id := uuid.New().String()
	version, err := s.AddField(context.Background(), user, id, data)
	require.NoError(t, err)
	require.EqualValues(t, 1, version)
	return id
}

func list(t *testing.T, s store.StorageInterface, user string) *proto.ListFieldsKeepResponse {
	t.Helper()
	resp, err := s.ListFields(context.Background(), user)
	require.NoError(t, err)
	return resp
}

// parallel одновременно вызывает f и возвращает ошибки.
func parallel(n int, f func(i int) error) []error {
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { errs[i] = f(i) })
	}
	wg.Wait()
	return errs
}

// requireOneWinner проверяет, что успешен ровно один вызов, а остальные вернули want.
func requireOneWinner(t *testing.T, errs []error, want error) {
	t.Helper()
	winners := 0
	for _, err := range errs {
		if err == nil {
			winners++
		} else {
			assert.ErrorIs(t, err, want)
		}
	}
	require.Equal(t, 1, winners)
}

func testUsers(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	_, err := s.UserRegister(ctx, "user", "pass", []byte("key"))
	require.NoError(t, err)
	addUser(t, s, "nokey")

	_, err = s.UserRegister(ctx, "user", "other", nil)
	assert.ErrorIs(t, err, store.ErrLoginDuplicate)
	key, _, err := s.UserLogin(ctx, "user", "pass")
	require.NoError(t, err)
	assert.Equal(t, []byte("key"), key)
	key, _, err = s.UserLogin(ctx, "nokey", "pass")
	require.NoError(t, err)
	assert.Empty(t, key)

	_, _, err = s.UserLogin(ctx, "user", "wrong")
	assert.ErrorIs(t, err, store.ErrAuthentication)
	_, _, err = s.UserLogin(ctx, "missing", "pass")
	assert.ErrorIs(t, err, store.ErrAuthentication)
}

func testSessions(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	first, err := s.UserRegister(ctx, "user", "pass", []byte("key"))
	require.NoError(t, err)
	_, session, err := s.UserLogin(ctx, "user", "pass")
	require.NoError(t, err)
	assert.Equal(t, first, session, "вход не должен завершать другие сессии")
	require.NoError(t, s.CheckSession(ctx, "user", first))
	assert.ErrorIs(t, s.CheckSession(ctx, "user", ""), store.ErrUserNotFound)
	assert.ErrorIs(t, s.CheckSession(ctx, "missing", first), store.ErrUserNotFound)

	require.NoError(t, s.SetPassword(ctx, "user", "new"))
	assert.ErrorIs(t, s.CheckSession(ctx, "user", first), store.ErrUserNotFound)
	_, _, err = s.UserLogin(ctx, "user", "pass")
	assert.ErrorIs(t, err, store.ErrAuthentication)
	key, second, err := s.UserLogin(ctx, "user", "new")
	require.NoError(t, err)
	assert.Equal(t, []byte("key"), key)
	require.NoError(t, s.CheckSession(ctx, "user", second))
	assert.ErrorIs(t, s.SetPassword(ctx, "missing", "new"), store.ErrUserNotFound)

	// Новый пользователь с тем же логином не принимает старые сессии.
	require.NoError(t, s.DeleteUser(ctx, "user", func(string) error { return nil }))
	addUser(t, s, "user")
	assert.ErrorIs(t, s.CheckSession(ctx, "user", second), store.ErrUserNotFound)
}

func testListUsers(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	users, err := s.ListUsers(ctx)
	require.NoError(t, err)
	assert.Empty(t, users)

	addUser(t, s, "b")
	addUser(t, s, "a")
	addField(t, s, "a", &proto.FieldKeep{})
	addField(t, s, "a", &proto.FieldKeep{})
	users, err = s.ListUsers(ctx)
	require.NoError(t, err)
	require.Len(t, users, 2)
	assert.Equal(t, "a", users[0].Login)
	assert.Equal(t, 2, users[0].Fields)
	assert.Equal(t, "b", users[1].Login)
	assert.Zero(t, users[1].Fields)
	assert.WithinDuration(t, time.Now(), users[0].RegisteredAt, time.Minute)
	assert.WithinDuration(t, time.Now(), users[0].LastTime, time.Minute)
}

func testDeleteUser(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	addUser(t, s, "user")
	addUser(t, s, "other")
	ids := []string{addField(t, s, "user", &proto.FieldKeep{}), addField(t, s, "user", &proto.FieldKeep{})}
	otherID := addField(t, s, "other", &proto.FieldKeep{})

	errDisk := errors.New("disk")
	assert.ErrorIs(t, s.DeleteUser(ctx, "user", func(string) error { return errDisk }), errDisk)
	assert.Len(t, list(t, s, "user").GetData(), 2)

	var dropped []string
	drop := func(id string) error {
		dropped = append(dropped, id)
		return nil
	}
	require.NoError(t, s.DeleteUser(ctx, "user", drop))
	assert.ElementsMatch(t, ids, dropped)
	_, err := s.ListFields(ctx, "user")
	assert.ErrorIs(t, err, store.ErrUserNotFound)
	assert.ErrorIs(t, s.CheckField(ctx, "user", ids[0]), store.ErrFieldNotFound)
	assert.Contains(t, list(t, s, "other").GetData(), otherID)
	assert.ErrorIs(t, s.DeleteUser(ctx, "user", drop), store.ErrUserNotFound)

	// Записи удалены, а не скрыты: их UUID снова свободны.
	_, err = s.AddField(ctx, "other", ids[0], &proto.FieldKeep{})
	assert.NoError(t, err)
}

func testSetKey(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	addUser(t, s, "user")
	require.NoError(t, s.SetKey(ctx, "user", nil, []byte("one")))
	assert.ErrorIs(t, s.SetKey(ctx, "user", nil, []byte("two")), store.ErrConflict)
	assert.ErrorIs(t, s.SetKey(ctx, "user", []byte("wrong"), []byte("two")), store.ErrConflict)
	require.NoError(t, s.SetKey(ctx, "user", []byte("one"), []byte("two")))
	key, _, err := s.UserLogin(ctx, "user", "pass")
	require.NoError(t, err)
	assert.Equal(t, []byte("two"), key)
	assert.ErrorIs(t, s.SetKey(ctx, "missing", nil, []byte("one")), store.ErrUserNotFound)
}

func testFields(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	addUser(t, s, "user")
	field := &proto.FieldKeep{Name: "n", Login: "l", Password: "p", Data: "d", CardNumber: "1",
		CardCVC: "2", CardDate: "3", CardOwner: "4", FileName: "f"}
	id := addField(t, s, "user", field)
	assert.True(t, protobuf.Equal(field, list(t, s, "user").GetData()[id]))

	changed := &proto.FieldKeep{Name: "n2", Login: "l2", Password: "p2", Data: "d2", CardNumber: "12",
		CardCVC: "22", CardDate: "32", CardOwner: "42", FileName: "f2"}
	_, err := s.EditField(ctx, "user", id, changed, 0, noop)
	require.NoError(t, err)
	assert.True(t, protobuf.Equal(changed, list(t, s, "user").GetData()[id]))

	require.NoError(t, s.DelField(ctx, "user", id, 0, noop))
	assert.Empty(t, list(t, s, "user").GetData())

	_, err = s.ListFields(ctx, "missing")
	assert.ErrorIs(t, err, store.ErrUserNotFound)
	_, err = s.AddField(ctx, "missing", uuid.New().String(), field)
	assert.ErrorIs(t, err, store.ErrUserNotFound)
}

func testDuplicateUUID(t *testing.T, s store.StorageInterface) {
	addUser(t, s, "owner")
	addUser(t, s, "other")
	id := addField(t, s, "owner", &proto.FieldKeep{Name: "first"})
	for _, user := range []string{"owner", "other"} {
		_, err := s.AddField(context.Background(), user, id, &proto.FieldKeep{Name: "second"})
		assert.ErrorIs(t, err, store.ErrFieldExists, user)
	}
	assert.Equal(t, "first", list(t, s, "owner").GetData()[id].GetName())
	assert.Empty(t, list(t, s, "other").GetData())
}

func testForeignField(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	addUser(t, s, "owner")
	addUser(t, s, "other")
	id := addField(t, s, "owner", &proto.FieldKeep{Name: "first"})
	forbidden := func() error {
		t.Error("изменен файл чужой записи")
		return nil
	}

	require.NoError(t, s.CheckField(ctx, "owner", id))
	for _, target := range []struct{ user, id string }{{"other", id}, {"owner", uuid.New().String()}} {
		assert.ErrorIs(t, s.CheckField(ctx, target.user, target.id), store.ErrFieldNotFound)
		// Неверная версия чужой записи не должна выдавать, что запись существует.
		for _, version := range []int64{0, 1, 7} {
			_, err := s.EditField(ctx, target.user, target.id, &proto.FieldKeep{}, version, forbidden)
			assert.ErrorIs(t, err, store.ErrFieldNotFound)
			err = s.DelField(ctx, target.user, target.id, version, forbidden)
			assert.ErrorIs(t, err, store.ErrFieldNotFound)
		}
		_, err := s.SaveFile(ctx, target.user, target.id, forbidden)
		assert.ErrorIs(t, err, store.ErrFieldNotFound)
	}
	assert.Equal(t, "first", list(t, s, "owner").GetData()[id].GetName())
}

func testVersions(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	addUser(t, s, "user")
	id := addField(t, s, "user", &proto.FieldKeep{Name: "1", FileName: "f"})
	edit := func(name string, base int64) (int64, error) {
		return s.EditField(ctx, "user", id, &proto.FieldKeep{Name: name, FileName: "f"}, base, noop)
	}

	version, err := edit("2", 1)
	require.NoError(t, err)
	assert.EqualValues(t, 2, version)
	_, err = edit("stale", 1)
	assert.ErrorIs(t, err, store.ErrConflict)
	version, err = edit("3", 0)
	require.NoError(t, err)
	assert.EqualValues(t, 3, version)

	resp := list(t, s, "user")
	assert.Equal(t, map[string]int64{id: 3}, resp.GetVersions())
	assert.Equal(t, map[string]int64{id: 0}, resp.GetFileVersions())
	assert.Equal(t, "3", resp.GetData()[id].GetName())

	assert.ErrorIs(t, s.DelField(ctx, "user", id, 2, noop), store.ErrConflict)
	require.NoError(t, s.DelField(ctx, "user", id, 3, noop))
}

func testFileVersions(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	addUser(t, s, "user")
	id := addField(t, s, "user", &proto.FieldKeep{FileName: "f"})
	for want := int64(1); want <= 2; want++ {
		version, err := s.SaveFile(ctx, "user", id, noop)
		require.NoError(t, err)
		assert.Equal(t, want, version)
	}

	dropped := 0
	drop := func() error {
		dropped++
		return nil
	}
	_, err := s.EditField(ctx, "user", id, &proto.FieldKeep{FileName: "renamed"}, 0, drop)
	require.NoError(t, err)
	assert.Zero(t, dropped)
	assert.EqualValues(t, 2, list(t, s, "user").GetFileVersions()[id])

	_, err = s.EditField(ctx, "user", id, &proto.FieldKeep{}, 0, drop)
	require.NoError(t, err)
	assert.Equal(t, 1, dropped)
	assert.Zero(t, list(t, s, "user").GetFileVersions()[id])

	version, err := s.SaveFile(ctx, "user", id, noop)
	require.NoError(t, err)
	assert.EqualValues(t, 3, version, "номер версии использован повторно")
	require.NoError(t, s.DelField(ctx, "user", id, 0, drop))
	assert.Equal(t, 2, dropped)
}

// Удаленные записи перечислены только у владельца, а их UUID заняты для всех.
func testDeleted(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	addUser(t, s, "owner")
	addUser(t, s, "other")
	kept := addField(t, s, "owner", &proto.FieldKeep{Name: "kept"})
	first := addField(t, s, "owner", &proto.FieldKeep{FileName: "f"})
	second := addField(t, s, "owner", &proto.FieldKeep{})
	assert.Empty(t, list(t, s, "owner").GetDeleted())

	// Неудачное удаление не оставляет отметку.
	errDisk := errors.New("disk")
	assert.ErrorIs(t, s.DelField(ctx, "owner", first, 0, func() error { return errDisk }), errDisk)
	assert.ErrorIs(t, s.DelField(ctx, "owner", first, 7, noop), store.ErrConflict)
	assert.ErrorIs(t, s.DelField(ctx, "other", first, 0, noop), store.ErrFieldNotFound)
	assert.Empty(t, list(t, s, "owner").GetDeleted())

	for _, id := range []string{first, second} {
		require.NoError(t, s.DelField(ctx, "owner", id, 0, noop))
		assert.ErrorIs(t, s.DelField(ctx, "owner", id, 0, noop), store.ErrFieldNotFound)
		for _, user := range []string{"owner", "other"} {
			_, err := s.AddField(ctx, user, id, &proto.FieldKeep{})
			assert.ErrorIs(t, err, store.ErrFieldExists, user)
		}
	}
	resp := list(t, s, "owner")
	assert.ElementsMatch(t, []string{first, second}, resp.GetDeleted())
	assert.Len(t, resp.GetData(), 1)
	assert.Equal(t, map[string]int64{kept: 1}, resp.GetVersions())
	assert.Equal(t, map[string]int64{kept: 0}, resp.GetFileVersions())
	assert.Empty(t, list(t, s, "other").GetDeleted())

	// Отметки удаляются вместе с пользователем.
	require.NoError(t, s.DeleteUser(ctx, "owner", func(string) error { return nil }))
	addUser(t, s, "owner")
	assert.Empty(t, list(t, s, "owner").GetDeleted())
}

// Запись нельзя создать заново, даже если ее добавляют одновременно с удалением, и
// в любой момент она видна либо как запись, либо как удаленная.
func testConcurrentDelete(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	addUser(t, s, "user")
	for range 10 {
		id := addField(t, s, "user", &proto.FieldKeep{})
		for _, err := range parallel(9, func(i int) error {
			switch {
			case i == 0:
				return s.DelField(ctx, "user", id, 0, noop)
			case i%2 == 0:
				resp, err := s.ListFields(ctx, "user")
				if err != nil {
					return err
				}
				if (resp.GetData()[id] != nil) == slices.Contains(resp.GetDeleted(), id) {
					return errors.New("список не согласован")
				}
				return nil
			default:
				if _, err := s.AddField(ctx, "user", id, &proto.FieldKeep{}); !errors.Is(err, store.ErrFieldExists) {
					return fmt.Errorf("запись создана заново: %v", err)
				}
				return nil
			}
		}) {
			require.NoError(t, err)
		}
	}
	assert.Empty(t, list(t, s, "user").GetData())
	assert.Len(t, list(t, s, "user").GetDeleted(), 10)
}

// Ошибка при работе с файлом отменяет изменение записи.
func testRollback(t *testing.T, s store.StorageInterface) {
	ctx := context.Background()
	addUser(t, s, "user")
	id := addField(t, s, "user", &proto.FieldKeep{Name: "old", FileName: "f"})
	errDisk := errors.New("disk")
	fail := func() error { return errDisk }

	_, err := s.SaveFile(ctx, "user", id, fail)
	assert.ErrorIs(t, err, errDisk)
	_, err = s.EditField(ctx, "user", id, &proto.FieldKeep{Name: "new"}, 0, fail)
	assert.ErrorIs(t, err, errDisk)
	assert.ErrorIs(t, s.DelField(ctx, "user", id, 0, fail), errDisk)

	resp := list(t, s, "user")
	assert.Equal(t, "old", resp.GetData()[id].GetName())
	assert.EqualValues(t, 1, resp.GetVersions()[id])
	assert.Zero(t, resp.GetFileVersions()[id])
}

func testConcurrentRegister(t *testing.T, s store.StorageInterface) {
	requireOneWinner(t, parallel(4, func(int) error {
		_, err := s.UserRegister(context.Background(), "same", "pass", nil)
		return err
	}), store.ErrLoginDuplicate)
}

func testConcurrentSetKey(t *testing.T, s store.StorageInterface) {
	addUser(t, s, "user")
	requireOneWinner(t, parallel(8, func(i int) error {
		return s.SetKey(context.Background(), "user", nil, []byte{byte(i + 1)})
	}), store.ErrConflict)
}

// Одновременные записи не должны завершаться ошибкой блокировки базы.
func testConcurrentAdd(t *testing.T, s store.StorageInterface) {
	addUser(t, s, "user")
	for _, err := range parallel(50, func(int) error {
		_, err := s.AddField(context.Background(), "user", uuid.New().String(), &proto.FieldKeep{})
		return err
	}) {
		assert.NoError(t, err)
	}
	assert.Len(t, list(t, s, "user").GetData(), 50)
}

func testConcurrentEdit(t *testing.T, s store.StorageInterface) {
	addUser(t, s, "user")
	id := addField(t, s, "user", &proto.FieldKeep{})
	requireOneWinner(t, parallel(8, func(i int) error {
		_, err := s.EditField(context.Background(), "user", id, &proto.FieldKeep{Name: fmt.Sprint(i)}, 1, noop)
		return err
	}), store.ErrConflict)
	assert.EqualValues(t, 2, list(t, s, "user").GetVersions()[id])
}

func testConcurrentUpload(t *testing.T, s store.StorageInterface) {
	addUser(t, s, "user")
	id := addField(t, s, "user", &proto.FieldKeep{FileName: "f"})
	stored := -1 // меняется только под блокировкой записи
	var mu sync.Mutex
	versions := make([]int64, 8)
	for _, err := range parallel(len(versions), func(i int) (err error) {
		versions[i], err = s.SaveFile(context.Background(), "user", id, func() error {
			mu.Lock()
			defer mu.Unlock()
			stored = i
			return nil
		})
		return err
	}) {
		require.NoError(t, err)
	}
	assert.ElementsMatch(t, []int64{1, 2, 3, 4, 5, 6, 7, 8}, versions)
	assert.EqualValues(t, 8, versions[stored], "остался файл не последней версии")
}
