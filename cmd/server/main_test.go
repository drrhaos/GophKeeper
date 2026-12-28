package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain позволяет запускать тестовый файл как сам сервер.
func TestMain(m *testing.M) {
	if os.Getenv("GOPHKEEPER_TEST_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func command(t *testing.T, dir string, env []string, args ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], args...)
	cmd.Dir = dir
	// Окружение не наследуется, чтобы проверить запуск без настроек.
	cmd.Env = append([]string{"GOPHKEEPER_TEST_MAIN=1"}, env...)
	return cmd
}

func freePort(t *testing.T) string {
	t.Helper()
	listen, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listen.Close()
	_, port, err := net.SplitHostPort(listen.Addr().String())
	require.NoError(t, err)
	return port
}

func TestZeroConfig(t *testing.T) {
	dir := t.TempDir()
	portRest := freePort(t)
	// Заданы только порты: стандартные могут быть заняты на машине с тестами.
	server := command(t, dir, []string{"PORT=" + freePort(t), "PORT_REST=" + portRest})
	var log bytes.Buffer
	server.Stderr = &log
	require.NoError(t, server.Start())
	exited := make(chan error, 1)
	go func() { exited <- server.Wait() }()
	defer func() { _ = server.Process.Kill() }()

	client := &http.Client{Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, DisableKeepAlives: true}}
	post := func(path string) int {
		resp, err := client.Post("https://127.0.0.1:"+portRest+path, "application/json",
			strings.NewReader(`{"login":"bob","password":"pass"}`))
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode
	}
	require.Eventually(t, func() bool { return post("/api/register") == http.StatusForbidden },
		20*time.Second, 50*time.Millisecond)

	add := command(t, dir, nil, "user", "add", "bob")
	add.Stdin = strings.NewReader("pass\n")
	out, err := add.CombinedOutput()
	require.NoError(t, err, string(out))
	assert.Equal(t, http.StatusOK, post("/api/login"))

	fingerprint, err := command(t, dir, nil, "cert").Output()
	require.NoError(t, err)
	assert.Regexp(t, `^([0-9A-F]{2}:){31}[0-9A-F]{2}\n$`, string(fingerprint))

	require.NoError(t, server.Process.Signal(syscall.SIGTERM))
	select {
	case err := <-exited:
		require.NoError(t, err, log.String())
	case <-time.After(15 * time.Second):
		t.Fatal("сервер не остановился")
	}
	assert.Contains(t, log.String(), strings.TrimSpace(string(fingerprint)))

	for name, perm := range map[string]os.FileMode{
		"gophkeeper.db": 0o600, "secret.key": 0o600, "server.key": 0o600, "server.crt": 0o644} {
		info, err := os.Stat(filepath.Join(dir, "data", name))
		require.NoError(t, err)
		assert.Equal(t, perm, info.Mode().Perm(), name)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "data"))
	require.NoError(t, err)
	assert.Len(t, entries, 4, "лишние файлы: %v", entries)
}

func TestExitCodes(t *testing.T) {
	busy, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer busy.Close()
	_, port, _ := net.SplitHostPort(busy.Addr().String())

	for _, tt := range []struct {
		name string
		env  []string
		args []string
		code int
		want string
	}{
		{"порт занят", []string{"PORT=" + port}, nil, 1, "address already in use"},
		{"порт REST занят", []string{"PORT=" + freePort(t), "PORT_REST=" + port}, nil, 1, "address already in use"},
		{"короткий ключ", []string{"SECRET_KEY=short"}, nil, 1, "SECRET_KEY"},
		{"неизвестная команда", nil, []string{"unknown"}, 2, "Использование"},
		{"справка", nil, []string{"-h"}, 0, "user add <логин>"},
		{"нет пользователя", nil, []string{"user", "passwd", "nobody"}, 1, "не найден"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := command(t, t.TempDir(), tt.env, tt.args...)
			out, err := cmd.CombinedOutput()
			if tt.code == 0 {
				assert.NoError(t, err)
			}
			assert.Equal(t, tt.code, cmd.ProcessState.ExitCode(), string(out))
			assert.Regexp(t, regexp.QuoteMeta(tt.want), string(out))
			assert.NotContains(t, string(out), "goroutine 1 [")
		})
	}
}
