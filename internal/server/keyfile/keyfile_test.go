package keyfile

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/testcert"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info.Mode().Perm()
}

func TestCertificate_Create(t *testing.T) {
	cfg := configure.Config{WorkPath: t.TempDir(), TLSHosts: "keeper.lan, 192.168.1.5,,localhost"}
	cert, err := Certificate(cfg)
	require.NoError(t, err)
	leaf := cert.Leaf
	hosts := []string{"localhost", "127.0.0.1", "::1", "keeper.lan", "192.168.1.5"}
	if hostname, err := os.Hostname(); err == nil {
		hosts = append(hosts, hostname)
	}
	for _, host := range hosts {
		assert.NoError(t, leaf.VerifyHostname(host), host)
	}
	assert.Equal(t, elliptic.P256(), leaf.PublicKey.(*ecdsa.PublicKey).Curve)
	assert.WithinDuration(t, time.Now().AddDate(10, 0, 0), leaf.NotAfter, time.Hour)
	assert.False(t, leaf.IsCA)

	// Клиент может указать этот файл как доверенный.
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	_, err = leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "keeper.lan"})
	assert.NoError(t, err)

	certFile, keyFile := cfg.DefaultCertPaths()
	assert.Equal(t, os.FileMode(0o600), mode(t, keyFile))
	assert.FileExists(t, certFile)
	entries, err := os.ReadDir(cfg.WorkPath)
	require.NoError(t, err)
	assert.Len(t, entries, 2, "остались временные файлы")

	cfg.TLSHosts = "other.lan"
	again, err := Certificate(cfg)
	require.NoError(t, err)
	assert.Equal(t, cert.Certificate, again.Certificate, "сертификат перезаписан")
}

func TestFingerprint(t *testing.T) {
	cert := tls.Certificate{Certificate: [][]byte{[]byte("der")}}
	got := Fingerprint(cert)
	assert.Regexp(t, `^([0-9A-F]{2}:){31}[0-9A-F]{2}$`, got)
	assert.Equal(t, strings.ToUpper(fmt.Sprintf("%x", sha256.Sum256([]byte("der")))), strings.ReplaceAll(got, ":", ""))
}

func TestCertificate_Incomplete(t *testing.T) {
	saved := pairTimeout
	pairTimeout = 50 * time.Millisecond
	t.Cleanup(func() { pairTimeout = saved })
	for _, removeKey := range []bool{true, false} {
		cfg := configure.Config{WorkPath: t.TempDir()}
		_, err := Certificate(cfg)
		require.NoError(t, err)
		keep, remove := cfg.DefaultCertPaths()
		if !removeKey {
			keep, remove = remove, keep
		}
		before, err := os.ReadFile(keep)
		require.NoError(t, err)
		require.NoError(t, os.Remove(remove))
		_, err = Certificate(cfg)
		assert.ErrorContains(t, err, "нет "+remove)
		after, err := os.ReadFile(keep)
		require.NoError(t, err)
		assert.Equal(t, before, after)
		assert.NoFileExists(t, remove)
	}
}

func TestCertificate_Explicit(t *testing.T) {
	certFile, keyFile := testcert.Write(t)
	cfg := configure.Config{WorkPath: t.TempDir(), CertFile: certFile, KeyFile: keyFile}
	_, err := Certificate(cfg)
	require.NoError(t, err)
	cfg.KeyFile = filepath.Join(cfg.WorkPath, "missing")
	_, err = Certificate(cfg)
	assert.ErrorIs(t, err, fs.ErrNotExist)
	entries, err := os.ReadDir(cfg.WorkPath)
	require.NoError(t, err)
	assert.Empty(t, entries, "при явной настройке ничего не создается")
}

func TestCertificate_BadHost(t *testing.T) {
	_, err := Certificate(configure.Config{WorkPath: t.TempDir(), TLSHosts: "сервер.рф"})
	assert.ErrorContains(t, err, "punycode")
}

// Сервер и команда cert могут запускаться впервые одновременно.
func TestConcurrentCreate(t *testing.T) {
	cfg := configure.Config{WorkPath: t.TempDir()}
	var certs, secrets sync.Map
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			cert, err := Certificate(cfg)
			if assert.NoError(t, err) {
				certs.Store(Fingerprint(cert), true)
			}
			secret, err := Secret(cfg)
			if assert.NoError(t, err) {
				secrets.Store(secret, true)
			}
		})
	}
	wg.Wait()
	for _, m := range []*sync.Map{&certs, &secrets} {
		count := 0
		m.Range(func(any, any) bool { count++; return true })
		assert.Equal(t, 1, count)
	}
}

func TestSecret(t *testing.T) {
	cfg := configure.Config{WorkPath: t.TempDir()}
	secret, err := Secret(cfg)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, len(secret), 32)
	assert.Equal(t, os.FileMode(0o600), mode(t, cfg.SecretPath()))
	again, err := Secret(cfg)
	require.NoError(t, err)
	assert.Equal(t, secret, again)

	explicit := strings.Repeat("k", 32)
	got, err := Secret(configure.Config{WorkPath: cfg.WorkPath, SecretKey: explicit})
	require.NoError(t, err)
	assert.Equal(t, explicit, got)

	require.NoError(t, os.WriteFile(cfg.SecretPath(), []byte("short"), 0o600))
	_, err = Secret(cfg)
	assert.Error(t, err)
}
