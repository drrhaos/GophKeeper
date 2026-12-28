// Package pg открывает хранилище в базе данных Postgres.
package pg

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"time"

	"gophkeeper/internal/store/sqlstore"

	"github.com/golang-migrate/migrate/v4"
	// необходима для миграции
	_ "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/jackc/pgx/v5/pgconn"
	// драйвер pgx для database/sql
	_ "github.com/jackc/pgx/v5/stdlib"
)

const (
	// uniqueViolation код ошибки Postgres при нарушении уникальности.
	uniqueViolation = "23505"
	connectTimeout  = 5 * time.Second
	maxConns        = 20
)

//go:embed migrations
var fs embed.FS

// Open обновляет схему базы данных и подключается к ней.
func Open(ctx context.Context, dsn string) (*sqlstore.Store, error) {
	if err := migrations(ctx, dsn); err != nil {
		return nil, err
	}
	db, err := connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	return newStore(db), nil
}

func connect(ctx context.Context, dsn string) (*sql.DB, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, fmt.Errorf("подключение к базе данных: %w", err)
	}
	db.SetMaxOpenConns(maxConns)
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("подключение к базе данных: %w", err)
	}
	return db, nil
}

func newStore(db *sql.DB) *sqlstore.Store {
	return sqlstore.New(db, sqlstore.Dialect{
		Param:             "$",
		LockUser:          " FOR UPDATE",
		LockField:         " FOR UPDATE OF s",
		IsUniqueViolation: isUniqueViolation,
	})
}

// migrations обновляет схему базы данных. При отмене ctx возвращается сразу,
// незавершенная миграция откатывается при завершении процесса.
func migrations(ctx context.Context, dsn string) error {
	done := make(chan error, 1)
	go func() { done <- migrateUp(dsn) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func migrateUp(dsn string) (err error) {
	source, err := iofs.New(fs, "migrations")
	if err != nil {
		return err
	}
	m, err := migrate.NewWithSourceInstance("iofs", source, dsn)
	if err != nil {
		return fmt.Errorf("подключение к базе данных: %w", err)
	}
	defer func() {
		errSource, errDB := m.Close()
		err = errors.Join(err, errSource, errDB)
	}()
	if err := m.Up(); err != nil && !errors.Is(err, migrate.ErrNoChange) {
		return fmt.Errorf("обновление базы данных: %w", err)
	}
	return nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolation
}
