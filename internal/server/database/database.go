// Package database выбирает хранилище по конфигурации.
package database

import (
	"context"
	"errors"
	"strings"

	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/store/pg"
	"gophkeeper/internal/store/sqlite"
	"gophkeeper/internal/store/sqlstore"
)

// Open открывает базу данных и обновляет ее схему: Postgres, если задан DATABASE_DSN,
// иначе SQLite в рабочей директории.
func Open(ctx context.Context, cfg configure.Config) (*sqlstore.Store, error) {
	switch {
	case cfg.DatabaseDsn == "":
		return sqlite.Open(ctx, cfg.DatabasePath())
	case strings.HasPrefix(cfg.DatabaseDsn, "postgres://"), strings.HasPrefix(cfg.DatabaseDsn, "postgresql://"):
		return pg.Open(ctx, cfg.DatabaseDsn)
	default:
		// Значение не выводится: в нем может быть пароль.
		return nil, errors.New("DATABASE_DSN должен начинаться с postgres:// или быть пустым")
	}
}
