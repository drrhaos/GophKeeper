// Package configure предназначен для настройки программы.
package configure

import (
	"flag"
	"os"
	"path/filepath"

	"gophkeeper/internal/logger"

	"github.com/caarlos0/env"
	"go.uber.org/zap"
)

// Config хранит текущую конфигурацию клиента. Параметры сервера хранятся в
// зашифрованном виде в самом хранилище.
type Config struct {
	DataDir string `env:"DATA_DIR" json:"data_dir,omitempty"` // каталог локального хранилища
}

// DefaultDataDir возвращает каталог хранилища по умолчанию.
func DefaultDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gophkeeper"), nil
}

func (cfg *Config) readFlags() {
	dataDir := flag.String("w", "", "Каталог локального хранилища (по умолчанию ~/.gophkeeper)")
	flag.Parse()

	if cfg.DataDir == "" {
		cfg.DataDir = *dataDir
	}
}

func (cfg *Config) readEnv() error {
	err := env.Parse(cfg)
	if err != nil {
		logger.Log.Warn("Не удалось найти переменные окружения", zap.Error(err))
		return err
	}
	return nil
}

func (cfg *Config) checkConfig() bool {
	if cfg.DataDir == "" {
		dir, err := DefaultDataDir()
		if err != nil {
			logger.Log.Error("не удалось определить домашний каталог: используйте переменную DATA_DIR или флаг -w", zap.Error(err))
			return false
		}
		cfg.DataDir = dir
	}
	return true
}

// ReadConfig читает конфигурацию клиента
func (cfg *Config) ReadConfig() bool {
	err := cfg.readEnv()
	if err != nil {
		return false
	}

	cfg.readFlags()

	return cfg.checkConfig()
}
