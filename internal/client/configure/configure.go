// Package configure предназначен для настройки программы.
package configure

import (
	"flag"
	"net/url"

	"gophkeeper/internal/logger"

	"github.com/caarlos0/env"
	"go.uber.org/zap"
)

// Config хранит текущую конфигурацию сервиса.
type Config struct {
	Address string `env:"ADDRESS" json:"address,omitempty"` // адрес сервера grpc
	Secret  string `env:"SECRET" json:"secret,omitempty"`   // ключ шифрования
	CAFile  string `env:"CA_FILE" json:"ca_file,omitempty"` // путь до файла CA
}

func (cfg *Config) readFlags() {
	address := flag.String("g", "127.0.0.1:8080", "Сетевой адрес grpc host:port")
	secret := flag.String("s", "", "Ключ шифрования (обязательный)")
	caFile := flag.String("c", "./ca.crt", "Путь до файла CA")
	flag.Parse()

	if cfg.Address == "" {
		cfg.Address = *address
	}

	if cfg.Secret == "" {
		cfg.Secret = *secret
	}

	if cfg.CAFile == "" {
		cfg.CAFile = *caFile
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
	if cfg.Address == "" {
		cfg.Address = "127.0.0.1:8080"
	}
	_, errURL := url.ParseRequestURI("http://" + cfg.Address)
	if errURL != nil {
		logger.Log.Error("неверный формат адреса")
		return false
	}

	if cfg.Secret == "" {
		logger.Log.Error("не задан ключ шифрования: используйте переменную SECRET или флаг -s")
		return false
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
