// Package sqlite открывает хранилище в файле SQLite.
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"gophkeeper/internal/store/sqlstore"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

const (
	maxConns = 8
	// Изменяющие транзакции сразу берут блокировку записи, иначе одновременное
	// повышение блокировки завершалось бы ошибкой. С базой могут работать сервер и
	// команды администратора, поэтому нужны WAL и ожидание блокировки.
	params = "?_txlock=immediate&_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)" +
		"&_pragma=foreign_keys(1)&_pragma=synchronous(FULL)"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Open создает или обновляет базу данных в файле path.
func Open(ctx context.Context, path string) (*sqlstore.Store, error) {
	if strings.Contains(path, "?") {
		return nil, fmt.Errorf("путь к базе данных содержит знак вопроса: %s", path)
	}
	// Файл создается заранее, чтобы права были верными с самого начала. Файлы WAL
	// SQLite создает с правами основного файла.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("база данных: %w", err)
	}
	if err := errors.Join(file.Close(), os.Chmod(path, 0o600)); err != nil {
		return nil, fmt.Errorf("база данных: %w", err)
	}

	db, err := sql.Open("sqlite", path+params)
	if err != nil {
		return nil, fmt.Errorf("база данных: %w", err)
	}
	db.SetMaxOpenConns(maxConns)
	db.SetMaxIdleConns(maxConns)
	if err := migrate(ctx, db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("обновление базы данных %s: %w", path, err)
	}
	return sqlstore.New(db, sqlstore.Dialect{Param: "?", IsUniqueViolation: isUniqueViolation}), nil
}

// migrate применяет миграции, номер последней хранится в user_version. Все они
// выполняются в одной транзакции, поэтому база не остается обновленной частично, а
// сервер и команды администратора могут запускаться одновременно.
func migrate(ctx context.Context, db *sql.DB) error {
	files, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var version int
	if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return err
	}
	if version > len(files) {
		return fmt.Errorf("база создана более новой версией программы (схема %d)", version)
	}
	for _, name := range files[version:] {
		text, err := migrations.ReadFile(name)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, string(text)); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, len(files))); err != nil {
		return err
	}
	return tx.Commit()
}

func isUniqueViolation(err error) bool {
	var sqliteErr *sqlite.Error
	return errors.As(err, &sqliteErr) && sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
}
