package admin

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/server/database"
	"gophkeeper/pkg/proto"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func run(t *testing.T, cfg configure.Config, input string, args ...string) (string, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	require.NoError(t, os.WriteFile(path, []byte(input), 0o600))
	in, err := os.Open(path)
	require.NoError(t, err)
	defer in.Close()
	var out, prompt bytes.Buffer
	err = Run(context.Background(), cfg, args, in, &out, &prompt)
	return out.String(), err
}

func TestUserCommands(t *testing.T) {
	ctx := context.Background()
	cfg := configure.Config{WorkPath: t.TempDir()}
	// База остается открытой, как при работающем сервере.
	db, err := database.Open(ctx, cfg)
	require.NoError(t, err)
	defer db.Close()

	_, err = run(t, cfg, "pass\r\n", "user", "add", "bob")
	require.NoError(t, err)
	key, session, err := db.UserLogin(ctx, "bob", "pass")
	require.NoError(t, err)
	assert.Empty(t, key)
	_, err = run(t, cfg, "pass", "user", "add", "bob")
	assert.ErrorContains(t, err, "уже существует")

	_, err = run(t, cfg, "new", "user", "passwd", "bob")
	require.NoError(t, err)
	assert.Error(t, db.CheckSession(ctx, "bob", session))
	_, _, err = db.UserLogin(ctx, "bob", "new")
	require.NoError(t, err)

	id := uuid.New().String()
	_, err = db.AddField(ctx, "bob", id, &proto.FieldKeep{})
	require.NoError(t, err)
	file := filepath.Join(cfg.WorkPath, id)
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	out, err := run(t, cfg, "", "user", "list")
	require.NoError(t, err)
	assert.Regexp(t, `(?m)^bob +1 +\d{4}-`, out)

	for _, answer := range []string{"", "no\n", "y\n"} {
		_, err = run(t, cfg, answer, "user", "delete", "bob")
		assert.Error(t, err, answer)
	}
	assert.FileExists(t, file)
	_, err = run(t, cfg, "yes\n", "user", "delete", "bob")
	require.NoError(t, err)
	assert.NoFileExists(t, file)

	_, err = run(t, cfg, "pass", "user", "add", "alice")
	require.NoError(t, err)
	_, err = run(t, cfg, "", "user", "delete", "alice", "--yes")
	require.NoError(t, err)
	for _, command := range []string{"passwd", "delete"} {
		_, err = run(t, cfg, "pass", "user", command, "alice")
		assert.ErrorContains(t, err, "не найден")
	}
}

func TestInvalidPassword(t *testing.T) {
	cfg := configure.Config{WorkPath: t.TempDir()}
	for _, password := range []string{"", "\n", strings.Repeat("a", 73)} {
		_, err := run(t, cfg, password, "user", "add", "bob")
		assert.Error(t, err)
	}
	for _, login := range []string{"", "a\nb", "-w"} {
		_, err := run(t, cfg, "pass", "user", "add", login)
		assert.Error(t, err)
	}
	out, err := run(t, cfg, "", "user", "list")
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(out, "\n"))
}

func TestUsage(t *testing.T) {
	cfg := configure.Config{WorkPath: t.TempDir()}
	for _, args := range [][]string{
		{"unknown"}, {"user"}, {"user", "unknown", "x"}, {"user", "add"}, {"user", "add", "bob", "password"},
		{"user", "list", "x"}, {"user", "delete", "--yes"}, {"cert", "x"},
	} {
		_, err := run(t, cfg, "pass", args...)
		assert.ErrorIs(t, err, ErrUsage, args)
	}
	assert.NoFileExists(t, cfg.DatabasePath())
}

func TestCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	in, writer, err := os.Pipe()
	require.NoError(t, err)
	defer writer.Close()
	defer in.Close()
	c := &promptWatcher{cancel: cancel}
	cfg := configure.Config{WorkPath: t.TempDir()}
	_, err = run(t, cfg, "pass", "user", "add", "bob")
	require.NoError(t, err)
	err = Run(ctx, cfg, []string{"user", "delete", "bob"}, in, &bytes.Buffer{}, c)
	assert.ErrorContains(t, err, "прервано")
}

// promptWatcher отменяет команду, когда она спрашивает подтверждение.
type promptWatcher struct{ cancel context.CancelFunc }

func (p *promptWatcher) Write(data []byte) (int, error) {
	p.cancel()
	return len(data), nil
}
