package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"gophkeeper/internal/store"
	"gophkeeper/internal/store/sqlstore"
	"gophkeeper/internal/store/storetest"
	"gophkeeper/pkg/proto"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func open(t *testing.T, path string) *sqlstore.Store {
	t.Helper()
	db, err := Open(context.Background(), path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestStore(t *testing.T) {
	storetest.Run(t, func(t *testing.T) store.StorageInterface {
		return open(t, filepath.Join(t.TempDir(), "test.db"))
	})
}

func TestOpen_FileMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "каталог с пробелом%20#.db")
	require.NoError(t, os.WriteFile(path, nil, 0o644))
	db := open(t, path)
	_, err := db.UserRegister(context.Background(), "user", "pass", nil)
	require.NoError(t, err)

	files, err := filepath.Glob(path + "*")
	require.NoError(t, err)
	assert.Contains(t, files, path+"-wal")
	for _, name := range files {
		info, err := os.Stat(name)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), name)
	}
}

func TestOpen_Reopen(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	db := open(t, path)
	_, err := db.UserRegister(ctx, "user", "pass", nil)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	_, _, err = open(t, path).UserLogin(ctx, "user", "pass")
	assert.NoError(t, err)
}

func TestOpen_Errors(t *testing.T) {
	dir := t.TempDir()
	newer := filepath.Join(dir, "newer.db")
	raw, err := sql.Open("sqlite", newer)
	require.NoError(t, err)
	_, err = raw.Exec(`PRAGMA user_version = 1000`)
	require.NoError(t, err)
	require.NoError(t, raw.Close())
	garbage := filepath.Join(dir, "garbage.db")
	require.NoError(t, os.WriteFile(garbage, []byte("это не база данных, а произвольный текст"), 0o600))

	for _, path := range []string{newer, garbage, dir, filepath.Join(dir, "a?b.db")} {
		_, err := Open(context.Background(), path)
		assert.Error(t, err, path)
	}
}

// Сервер и команды администратора открывают одну базу разными подключениями.
func TestOpen_Concurrent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			db, err := Open(ctx, path)
			if !assert.NoError(t, err) {
				return
			}
			defer db.Close()
			user := fmt.Sprint(i)
			_, err = db.UserRegister(ctx, user, "pass", nil)
			assert.NoError(t, err)
			for range 20 {
				_, err := db.AddField(ctx, user, uuid.New().String(), &proto.FieldKeep{})
				assert.NoError(t, err)
			}
		})
	}
	wg.Wait()
	users, err := open(t, path).ListUsers(ctx)
	require.NoError(t, err)
	require.Len(t, users, 4)
	for _, user := range users {
		assert.Equal(t, 20, user.Fields)
	}
}

func TestOpen_Upgrade(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	raw, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	schema, err := migrations.ReadFile("migrations/0001_init.sql")
	require.NoError(t, err)
	_, err = raw.Exec(string(schema) + `
		INSERT INTO users (id, login, password, session, registered_at, last_time)
			VALUES (1, 'user', '', 's', '2026-01-01 00:00:00', '2026-01-01 00:00:00');
		INSERT INTO store (user_id, uuid, name, login, password, data, card_number, card_cvc, card_date, card_owner, file_name, update_at, version)
			VALUES (1, 'old', 'n', '', '', '', '', '', '', '', '', '2026-01-01 00:00:00', 5);
		PRAGMA user_version = 1;`)
	require.NoError(t, err)
	require.NoError(t, raw.Close())

	db := open(t, path)
	list, err := db.ListFields(ctx, "user")
	require.NoError(t, err)
	assert.Equal(t, "n", list.GetData()["old"].GetName())
	assert.EqualValues(t, 5, list.GetVersions()["old"])
	assert.Empty(t, list.GetDeleted())
	require.NoError(t, db.DelField(ctx, "user", "old", 5, func() error { return nil }))
	list, err = db.ListFields(ctx, "user")
	require.NoError(t, err)
	assert.Equal(t, []string{"old"}, list.GetDeleted())
}
