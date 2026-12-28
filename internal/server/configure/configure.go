// Package configure предназначен для настройки программы.
package configure

import (
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"

	"gophkeeper/internal/logger"

	"github.com/caarlos0/env"
	"go.uber.org/zap"
)

// minSecretKeyLen минимальная длина ключа подписи JWT.
const minSecretKeyLen = 32

// DefaultMaxFileSize предел размера файла, если MAX_FILE_SIZE не задан.
const DefaultMaxFileSize = 100 << 20

// Значения REGISTRATION.
const (
	RegistrationOpen   = "open"
	RegistrationClosed = "closed"
)

// Имена файлов в рабочей директории.
const (
	databaseName = "gophkeeper.db"
	certName     = "server.crt"
	keyName      = "server.key"
	secretName   = "secret.key"
)

// Usage описание команд, печатается перед списком флагов.
const Usage = `Использование:
  %[1]s [флаги]                              запустить сервер
  %[1]s [флаги] user add <логин>             добавить пользователя
  %[1]s [флаги] user passwd <логин>          сменить пароль, выданные токены перестают действовать
  %[1]s [флаги] user list                    показать пользователей
  %[1]s [флаги] user delete [--yes] <логин>  удалить пользователя, его записи и файлы
  %[1]s [флаги] cert                         показать отпечаток сертификата

Команды можно выполнять, пока сервер работает. Они должны использовать ту же рабочую
директорию и базу данных, что и сервер. Пароль вводится с клавиатуры или читается из
стандартного ввода. Переменные окружения важнее флагов.

Флаги:
`

// Config хранит текущую конфигурацию сервиса.
type Config struct {
	Port         string `env:"PORT" json:"address,omitempty"`                // порт сервера grpc
	PortRest     string `env:"PORT_REST" json:"address_rest,omitempty"`      // порт сервера rest
	StaticPath   string `env:"STATIC_PATH" json:"static_path,omitempty"`     // путь до статических файлов
	WorkPath     string `env:"WORK_PATH" json:"work_path,omitempty"`         // путь до рабочей дирректории
	CertFile     string `env:"CERT_FILE" json:"cert_file,omitempty"`         // путь до сертификата, пусто - создать в рабочей директории
	KeyFile      string `env:"KEY_FILE" json:"key_file,omitempty"`           // путь до ключа
	TLSHosts     string `env:"TLS_HOSTS" json:"tls_hosts,omitempty"`         // имена и IP создаваемого сертификата через запятую
	DatabaseDsn  string `env:"DATABASE_DSN" json:"database_dsn,omitempty"`   // DSN Postgres, пусто - SQLite в рабочей директории
	SecretKey    string `env:"SECRET_KEY" json:"secret_key,omitempty"`       // ключ подписи JWT, пусто - создать в рабочей директории
	MaxFileSize  int64  `env:"MAX_FILE_SIZE" json:"max_file_size,omitempty"` // максимальный размер файла в байтах
	Registration string `env:"REGISTRATION" json:"registration,omitempty"`   // open разрешает регистрацию через API
}

func (cfg *Config) readFlags() {
	port := flag.String("g", "8080", "Сетевой порт grpc")
	portRest := flag.String("r", "8081", "Сетевой порт rest")
	staticPath := flag.String("s", "../../swagger-ui/", "Путь до файлов статики ")
	workPath := flag.String("w", "./data", "Путь до рабочей дирректории")
	certFile := flag.String("c", "", "Путь до сертификата (по умолчанию создается в рабочей директории)")
	keyFile := flag.String("k", "", "Путь до файла ключа (по умолчанию создается в рабочей директории)")
	databaseDsn := flag.String("d", "",
		"Адрес базы данных postgres://user:password@host:5432/db?sslmode=disable (по умолчанию SQLite в рабочей директории)")
	maxFileSize := flag.Int64("m", DefaultMaxFileSize, "Максимальный размер файла в байтах")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), Usage, filepath.Base(os.Args[0]))
		flag.PrintDefaults()
	}
	flag.Parse()

	if cfg.Port == "" {
		cfg.Port = *port
	}

	if cfg.PortRest == "" {
		cfg.PortRest = *portRest
	}

	if cfg.StaticPath == "" {
		cfg.StaticPath = *staticPath
	}

	if cfg.WorkPath == "" {
		cfg.WorkPath = *workPath
	}

	if cfg.CertFile == "" {
		cfg.CertFile = *certFile
	}

	if cfg.KeyFile == "" {
		cfg.KeyFile = *keyFile
	}

	if cfg.DatabaseDsn == "" {
		cfg.DatabaseDsn = *databaseDsn
	}

	if cfg.MaxFileSize == 0 {
		cfg.MaxFileSize = *maxFileSize
	}
}

func (cfg *Config) readEnv() error {
	err := env.Parse(cfg)
	if err != nil {
		logger.Log.Error("Не удалось прочитать переменные окружения", zap.Error(err))
		return err
	}

	return nil
}

func (cfg *Config) checkConfig() bool {
	if cfg.Port == "" {
		cfg.Port = "8080"
	}

	if cfg.PortRest == "" {
		cfg.PortRest = "8081"
	}

	if cfg.SecretKey != "" && len(cfg.SecretKey) < minSecretKeyLen {
		logger.Log.Error("Переменная SECRET_KEY короче 32 символов")
		return false
	}

	if (cfg.CertFile == "") != (cfg.KeyFile == "") {
		logger.Log.Error("CERT_FILE и KEY_FILE нужно задавать вместе")
		return false
	}

	if cfg.MaxFileSize == 0 {
		cfg.MaxFileSize = DefaultMaxFileSize
	}
	// Размер файла передается клиенту как uint32.
	if cfg.MaxFileSize < 0 || cfg.MaxFileSize > math.MaxUint32 {
		logger.Log.Error("Переменная MAX_FILE_SIZE должна быть от 1 до 4294967295")
		return false
	}

	switch cfg.Registration {
	case "":
		cfg.Registration = RegistrationClosed
	case RegistrationOpen, RegistrationClosed:
	default:
		logger.Log.Error("Переменная REGISTRATION должна быть open или closed")
		return false
	}

	if err := os.MkdirAll(cfg.WorkPath, 0o700); err != nil {
		logger.Log.Error("Не удалось создать рабочую директорию", zap.Error(err))
		return false
	}
	return true
}

// ReadConfig читает конфигурацию сервера
func (cfg *Config) ReadConfig() bool {
	err := cfg.readEnv()
	if err != nil {
		return false
	}

	cfg.readFlags()
	return cfg.checkConfig()
}

// DatabasePath возвращает путь до файла SQLite.
func (cfg *Config) DatabasePath() string {
	return filepath.Join(cfg.WorkPath, databaseName)
}

// DefaultCertPaths возвращает пути до сертификата и ключа, которые создает сервер.
func (cfg *Config) DefaultCertPaths() (certFile string, keyFile string) {
	return filepath.Join(cfg.WorkPath, certName), filepath.Join(cfg.WorkPath, keyName)
}

// SecretPath возвращает путь до ключа подписи JWT, который создает сервер.
func (cfg *Config) SecretPath() string {
	return filepath.Join(cfg.WorkPath, secretName)
}
