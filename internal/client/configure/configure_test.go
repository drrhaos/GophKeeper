// Package configure предназначен для настройки программы.
package configure

import (
	"os"
	"path/filepath"
	"testing"

	"gotest.tools/v3/assert"
)

func TestConfig_ReadConfig(t *testing.T) {
	t.Setenv("DATA_DIR", "")
	os.Args = append(os.Args, "--w=vaults")

	var cfg Config
	assert.Equal(t, true, cfg.ReadConfig())
	assert.Equal(t, "vaults", cfg.DataDir)
}

func TestConfig_Env(t *testing.T) {
	t.Setenv("DATA_DIR", "/tmp/vaults")
	var cfg Config
	assert.NilError(t, cfg.readEnv())
	assert.Equal(t, "/tmp/vaults", cfg.DataDir)
}

func TestConfig_Defaults(t *testing.T) {
	var cfg Config
	assert.Equal(t, true, cfg.checkConfig())
	assert.Equal(t, ".gophkeeper", filepath.Base(cfg.DataDir))
}
