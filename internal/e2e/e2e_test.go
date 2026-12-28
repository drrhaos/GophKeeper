// Package e2e проверяет настоящее ядро клиента с настоящим сервером.
package e2e

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cClient "gophkeeper/internal/client/configure"
	"gophkeeper/internal/client/keeper"
	"gophkeeper/internal/client/vault"
	"gophkeeper/internal/server"
	cServer "gophkeeper/internal/server/configure"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const master = "мастер-пароль"

type testServer struct {
	t    *testing.T
	cfg  cServer.Config
	addr string
	stop func()
}

func freePort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer l.Close()
	_, port, err := net.SplitHostPort(l.Addr().String())
	require.NoError(t, err)
	return port
}

func newServer(t *testing.T) *testServer {
	t.Helper()
	s := &testServer{t: t, cfg: cServer.Config{
		Port: freePort(t), PortRest: freePort(t), WorkPath: t.TempDir(), StaticPath: t.TempDir(),
		Registration: "open", MaxFileSize: 10 << 20,
	}}
	s.addr = net.JoinHostPort("127.0.0.1", s.cfg.Port)
	s.start()
	t.Cleanup(func() { s.stop() })
	return s
}

func (s *testServer) start() {
	s.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx, s.cfg) }()
	s.stop = func() {
		cancel()
		assert.NoError(s.t, <-done)
		s.stop = func() {}
	}
	require.Eventually(s.t, func() bool {
		conn, err := tls.Dial("tcp", s.addr, &tls.Config{InsecureSkipVerify: true, NextProtos: []string{"h2"}})
		if err != nil {
			return false
		}
		conn.Close()
		return true
	}, 10*time.Second, 20*time.Millisecond)
}

func newDevice(t *testing.T) keeper.Service {
	t.Helper()
	svc, err := vault.NewManager(cClient.Config{DataDir: filepath.Join(t.TempDir(), "vault")}).Create(context.Background(), master)
	require.NoError(t, err)
	t.Cleanup(func() { svc.Close() })
	return svc
}

// connect подтверждает неизвестный сертификат, как это делает пользователь.
func connect(t *testing.T, svc keeper.Service, addr string, register bool) {
	t.Helper()
	cfg := keeper.ServerConfig{Address: addr, Login: "ivan", Password: "server-pass", Register: register}
	err := svc.Connect(context.Background(), cfg)
	var untrusted *keeper.UntrustedCertError
	require.ErrorAs(t, err, &untrusted)
	cfg.Fingerprint = untrusted.Fingerprint
	require.NoError(t, svc.Connect(context.Background(), cfg))
}

func sync(t *testing.T, svc keeper.Service) keeper.SyncResult {
	t.Helper()
	res, err := svc.Sync(context.Background())
	require.NoError(t, err)
	return res
}

func save(t *testing.T, svc keeper.Service, rec keeper.Record, file string) keeper.Record {
	t.Helper()
	rec, err := svc.Save(context.Background(), rec, file)
	require.NoError(t, err)
	return rec
}

func byName(svc keeper.Service) map[string]keeper.Record {
	out := map[string]keeper.Record{}
	for _, rec := range svc.List() {
		out[rec.Name] = rec
	}
	return out
}

func TestTwoDevices(t *testing.T) {
	ctx := context.Background()
	srv := newServer(t)
	a, b := newDevice(t), newDevice(t)

	file := filepath.Join(t.TempDir(), "doc.bin")
	content := strings.Repeat("секретный документ ", 20_000)
	require.NoError(t, os.WriteFile(file, []byte(content), 0o600))
	save(t, a, keeper.Record{Name: "Банк", Password: "видимый-пароль"}, file)
	save(t, b, keeper.Record{Name: "Почта", Password: "p2"}, "")

	connect(t, a, srv.addr, true)
	sync(t, a)
	connect(t, b, srv.addr, false)
	sync(t, b)
	sync(t, a)
	assert.Len(t, a.List(), 2)
	assert.Equal(t, "p2", byName(a)["Почта"].Password)
	assert.Equal(t, "видимый-пароль", byName(b)["Банк"].Password)

	// На сервере нет открытых данных.
	require.NoError(t, filepath.WalkDir(srv.cfg.WorkPath, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		assert.NotContains(t, string(data), "видимый-пароль", path)
		assert.NotContains(t, string(data), "секретный документ", path)
		return err
	}))

	// Без связи доступны записи и файлы, правки уходят позже.
	srv.stop()
	out := filepath.Join(t.TempDir(), "out.bin")
	require.NoError(t, b.ExportFile(ctx, byName(b)["Банк"].ID, out))
	got, err := os.ReadFile(out)
	require.NoError(t, err)
	assert.Equal(t, content, string(got))

	recA, recB := byName(a)["Почта"], byName(b)["Почта"]
	recA.Password, recB.Password = "с устройства A", "с устройства B"
	save(t, a, recA, "")
	save(t, b, recB, "")
	require.NoError(t, b.Delete(ctx, byName(b)["Банк"].ID))
	_, err = a.Sync(ctx)
	assert.ErrorIs(t, err, keeper.ErrOffline)
	assert.Equal(t, 1, a.Status().Pending)

	srv.start()
	sync(t, a)
	assert.Equal(t, 1, sync(t, b).Conflicts)
	sync(t, a)
	for _, svc := range []keeper.Service{a, b} {
		var passwords []string
		for _, rec := range svc.List() {
			passwords = append(passwords, rec.Password)
			assert.False(t, rec.Pending)
		}
		assert.ElementsMatch(t, []string{"с устройства A", "с устройства B"}, passwords)
	}
}

func TestCertificateReplaced(t *testing.T) {
	srv := newServer(t)
	a := newDevice(t)
	connect(t, a, srv.addr, true)
	save(t, a, keeper.Record{Name: "x"}, "")
	srv.stop()
	for _, name := range []string{"server.crt", "server.key"} {
		require.NoError(t, os.Remove(filepath.Join(srv.cfg.WorkPath, name)))
	}
	srv.start()

	_, err := a.Sync(context.Background())
	var untrusted *keeper.UntrustedCertError
	require.True(t, errors.As(err, &untrusted), "%v", err)
	assert.NotEmpty(t, untrusted.Previous)
	assert.NotEqual(t, untrusted.Previous, untrusted.Fingerprint)
	assert.Equal(t, 1, a.Status().Pending)
}

// Администратор вернул сервер из старой копии: клиенты не должны терять записи.
func TestServerRestoredFromOldBackup(t *testing.T) {
	srv := newServer(t)
	a, b := newDevice(t), newDevice(t)
	connect(t, a, srv.addr, true)
	old := save(t, a, keeper.Record{Name: "старая", Password: "v1"}, "")
	sync(t, a)
	connect(t, b, srv.addr, false)
	sync(t, b)

	srv.stop()
	backup := t.TempDir()
	require.NoError(t, os.CopyFS(backup, os.DirFS(srv.cfg.WorkPath)))
	srv.start()

	old.Password = "v2"
	save(t, a, old, "")
	save(t, a, keeper.Record{Name: "новая", Password: "n"}, "")
	sync(t, a)
	sync(t, b)

	srv.stop()
	srv.cfg.WorkPath = backup
	srv.start()
	for range 2 {
		sync(t, a)
		sync(t, b)
	}
	for name, svc := range map[string]keeper.Service{"a": a, "b": b} {
		assert.Equal(t, "n", byName(svc)["новая"].Password, "%s: запись удалена вслед за сервером", name)
		var values []string
		for _, rec := range svc.List() {
			values = append(values, rec.Password)
		}
		assert.Contains(t, values, "v2", "%s: правка откатилась", name)
	}
}

// Отправка на сервер не меняет Revision, а чужая правка меняет, и Save ее не затирает.
func TestSaveDoesNotOverwriteNewerVersion(t *testing.T) {
	srv := newServer(t)
	a, b := newDevice(t), newDevice(t)
	connect(t, a, srv.addr, true)
	file := filepath.Join(t.TempDir(), "f.txt")
	require.NoError(t, os.WriteFile(file, []byte("1"), 0o600))
	opened := save(t, a, keeper.Record{Name: "x", Password: "1"}, file)
	sync(t, a)
	assert.Equal(t, opened.Revision, byName(a)["x"].Revision)

	connect(t, b, srv.addr, false)
	sync(t, b)
	other := byName(b)["x"]
	other.Password = "2"
	save(t, b, other, "")
	sync(t, b)
	sync(t, a)

	opened.Password = "3"
	_, err := a.Save(context.Background(), opened, "")
	assert.ErrorIs(t, err, keeper.ErrChanged)
	assert.Equal(t, "2", byName(a)["x"].Password)
}
