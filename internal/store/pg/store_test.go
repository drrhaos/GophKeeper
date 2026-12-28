// Package pg реализует взаимодействие с базой данной Postgres.
package pg

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"gophkeeper/internal/store"
	"gophkeeper/internal/store/storetest"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
	"golang.org/x/crypto/bcrypt"
)

const (
	testUser     = "usr"
	testPassword = "pass"
)

// containerDSN адрес общего для пакета контейнера, %s заменяется именем базы.
var containerDSN string

func TestMain(m *testing.M) {
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	ctx := context.Background()
	container, err := postgres.Run(ctx,
		"docker.io/postgres:16-alpine",
		postgres.WithDatabase("postgres"),
		postgres.WithUsername(testUser),
		postgres.WithPassword(testPassword),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(30*time.Second)),
	)
	if err != nil {
		fmt.Printf("failed to start container: %s\n", err)
		return 1
	}
	defer func() {
		if err := container.Terminate(ctx); err != nil {
			fmt.Printf("failed to terminate container: %s\n", err)
		}
	}()

	host, err := container.Host(ctx)
	if err != nil {
		fmt.Println(err)
		return 1
	}
	port, err := container.MappedPort(ctx, "5432")
	if err != nil {
		fmt.Println(err)
		return 1
	}
	containerDSN = fmt.Sprintf("postgres://%s:%s@%s:%s/", testUser, testPassword, host, port.Port()) + "%s?sslmode=disable"
	return m.Run()
}

var dbCount atomic.Int64

// newEmptyDB создает для теста отдельную базу без миграций и возвращает ее DSN.
func newEmptyDB(t *testing.T) string {
	t.Helper()
	admin := connectDB(t, fmt.Sprintf(containerDSN, "postgres"))
	defer admin.Close()
	name := fmt.Sprintf("test%d", dbCount.Add(1))
	_, err := admin.Exec("CREATE DATABASE " + name)
	require.NoError(t, err)
	return fmt.Sprintf(containerDSN, name)
}

func connectDB(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	db, err := connect(context.Background(), dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func newMigrate(t *testing.T, dsn string) *migrate.Migrate {
	t.Helper()
	source, err := iofs.New(fs, "migrations")
	require.NoError(t, err)
	m, err := migrate.NewWithSourceInstance("iofs", source, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	return m
}

func TestStore(t *testing.T) {
	storetest.Run(t, func(t *testing.T) store.StorageInterface {
		db, err := Open(context.Background(), newEmptyDB(t))
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		return db
	})
}

// Обновление базы с данными не должно терять записи, даже если UUID повторяются.
func TestMigrations_Upgrade(t *testing.T) {
	for _, from := range []uint{1, 3, 6} {
		t.Run(fmt.Sprintf("version %d", from), func(t *testing.T) {
			ctx := context.Background()
			dsn := newEmptyDB(t)
			require.NoError(t, newMigrate(t, dsn).Migrate(from))
			raw := connectDB(t, dsn)
			hash, err := bcrypt.GenerateFromPassword([]byte("test"), bcrypt.MinCost)
			require.NoError(t, err)
			_, err = raw.Exec(`INSERT INTO users (login, password, registered_at, last_time) VALUES ('test', $1, now(), now())`, string(hash))
			require.NoError(t, err)
			ids := []string{"old", "same", "same"}
			if from >= 4 {
				ids[2] = "third" // повторы уже запрещены
			}
			for _, id := range ids {
				_, err = raw.Exec(`INSERT INTO store (user_id, uuid, login, password, data, card_number, card_cvc, card_date, card_owner, file_name, update_at)
					SELECT id, $1::varchar, 'l', 'p', '', '', '', '', '', '', now() FROM users`, id)
				require.NoError(t, err)
			}

			require.NoError(t, migrations(ctx, dsn))
			require.NoError(t, migrations(ctx, dsn), "повторный запуск")

			db := newStore(raw)
			key, _, err := db.UserLogin(ctx, "test", "test")
			require.NoError(t, err)
			assert.Empty(t, key)
			list, err := db.ListFields(ctx, "test")
			require.NoError(t, err)
			require.Len(t, list.GetData(), 3)
			assert.Contains(t, list.GetData(), "same")
			assert.Equal(t, "p", list.GetData()["old"].GetPassword())
			for id := range list.GetData() {
				assert.EqualValues(t, 1, list.GetVersions()[id])
				assert.EqualValues(t, 0, list.GetFileVersions()[id])
			}
			assert.Empty(t, list.GetDeleted())
			require.NoError(t, db.DelField(ctx, "test", "old", 1, func() error { return nil }))
			list, err = db.ListFields(ctx, "test")
			require.NoError(t, err)
			assert.Equal(t, []string{"old"}, list.GetDeleted())
			assert.Len(t, list.GetData(), 2)
		})
	}
}

func TestMigrations_DownAndUp(t *testing.T) {
	m := newMigrate(t, newEmptyDB(t))
	require.NoError(t, m.Up())
	require.NoError(t, m.Migrate(3))
	require.NoError(t, m.Up())
	require.NoError(t, m.Down())
	require.NoError(t, m.Up())
}

func TestOpen_Error(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Open(canceled, "postgres://127.0.0.1:1/none?sslmode=disable")
	assert.Error(t, err)
	_, err = Open(context.Background(), "postgres://127.0.0.1:1/none?sslmode=disable")
	assert.Error(t, err)
}
