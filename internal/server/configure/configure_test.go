// Package configure предназначен для настройки программы.
package configure

import (
	"os"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
)

func TestConfig_ReadConfig(t *testing.T) {
	os.Args = append(os.Args, "--s=/home/user")
	os.Args = append(os.Args, "--d=test")

	type want struct {
		cfg Config
		ok  bool
	}
	tests := []struct {
		name  string
		want  want
		isEnv bool
	}{
		{
			name:  "positive test #1",
			isEnv: false,
			want: want{
				ok: true,
				cfg: Config{
					Port:        "8080",
					PortRest:    "8081",
					WorkPath:    "./home",
					StaticPath:  "/home/user",
					DatabaseDsn: "test",
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("SECRET_KEY", strings.Repeat("k", 32))
			t.Setenv("WORK_PATH", t.TempDir())
			var cfg Config
			ok := cfg.ReadConfig()
			assert.Equal(t, tt.want.ok, ok)
			assert.Equal(t, tt.want.cfg.Port, cfg.Port)
			assert.Equal(t, tt.want.cfg.PortRest, cfg.PortRest)
			assert.Equal(t, tt.want.cfg.StaticPath, cfg.StaticPath)
			assert.Equal(t, tt.want.cfg.DatabaseDsn, cfg.DatabaseDsn)
		})
	}
}

func TestConfig_Check(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		ok   bool
	}{
		{"без настроек", Config{}, true},
		{"длинный ключ", Config{SecretKey: strings.Repeat("k", 32)}, true},
		{"короткий ключ", Config{SecretKey: "short"}, false},
		{"свой сертификат", Config{CertFile: "a", KeyFile: "b"}, true},
		{"сертификат без ключа", Config{CertFile: "a"}, false},
		{"ключ без сертификата", Config{KeyFile: "a"}, false},
		{"отрицательный размер", Config{MaxFileSize: -1}, false},
		{"слишком большой размер", Config{MaxFileSize: 1 << 32}, false},
		{"регистрация открыта", Config{Registration: "open"}, true},
		{"неверная регистрация", Config{Registration: "true"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.cfg.WorkPath = t.TempDir()
			assert.Equal(t, tt.ok, tt.cfg.checkConfig())
		})
	}
}

func TestConfig_Defaults(t *testing.T) {
	cfg := Config{WorkPath: t.TempDir()}
	assert.Equal(t, true, cfg.checkConfig())
	assert.Equal(t, int64(100<<20), cfg.MaxFileSize)
	assert.Equal(t, RegistrationClosed, cfg.Registration)
}

func TestConfig_Env(t *testing.T) {
	t.Setenv("MAX_FILE_SIZE", "123")
	t.Setenv("TLS_HOSTS", "a,b")
	var cfg Config
	assert.NilError(t, cfg.readEnv())
	assert.Equal(t, int64(123), cfg.MaxFileSize)
	assert.Equal(t, "a,b", cfg.TLSHosts)
	t.Setenv("MAX_FILE_SIZE", "many")
	assert.Equal(t, true, cfg.readEnv() != nil)
}
