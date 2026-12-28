package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gophkeeper/internal/client/keeper"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func backup(t *testing.T, v *Vault) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "backup.gkb")
	require.NoError(t, v.Backup(bg, path))
	return path
}

func TestBackupRestore(t *testing.T) {
	server, cfg := startServer(t)
	cfg.Password = "SERVERPASS"
	v := create(t, newManager(t.TempDir()), "m")
	rec := save(t, v, keeper.Record{Name: "SECRETNAME", Password: "p"})
	big := saveFile(t, v, keeper.Record{Name: "big"}, "big.bin", strings.Repeat("0123456789", 30_000))
	empty := saveFile(t, v, keeper.Record{Name: "empty"}, "empty", "")
	cfg.Register = true
	require.NoError(t, v.Connect(bg, cfg))
	_, err := v.Sync(bg)
	require.NoError(t, err)
	gone := save(t, v, keeper.Record{Name: "gone"})
	require.NoError(t, v.Delete(bg, gone.ID))
	path := backup(t, v)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.False(t, bytes.Contains(data, []byte("SECRETNAME")))
	server.Stop()

	// Копия открывается паролем на момент создания.
	require.NoError(t, v.ChangeMaster(bg, "m", "changed"))
	root := t.TempDir()
	m := newManager(filepath.Join(root, "new"))
	_, err = m.Restore(bg, path, "changed")
	assert.ErrorIs(t, err, keeper.ErrWrongMaster)
	_, err = m.Restore(bg, filepath.Join(root, "none"), "m")
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.NoDirExists(t, m.disk.dir)

	s, err := m.Restore(bg, path, "m")
	require.NoError(t, err)
	restored := closeLater(t, s)
	assert.Equal(t, keeper.Status{}, restored.Status(), "сервер не входит в копию")
	assert.Equal(t, []string{"SECRETNAME", "big", "empty"}, names(restored))
	assert.Equal(t, rec, byName(t, restored, "SECRETNAME"))
	restored = reopen(t, restored, "m")
	assert.Len(t, export(t, restored, big.ID), 300_000)
	assert.Empty(t, export(t, restored, empty.ID))

	_, err = m.Restore(bg, path, "m")
	assert.ErrorIs(t, err, keeper.ErrVaultExists)
	_, err = v.m.Restore(bg, path, "m")
	assert.ErrorIs(t, err, keeper.ErrVaultExists)
}

func TestBackupDamaged(t *testing.T) {
	v := create(t, newManager(t.TempDir()), "m")
	saveFile(t, v, keeper.Record{Name: "a"}, "f", strings.Repeat("x", 100_000))
	saveFile(t, v, keeper.Record{Name: "b"}, "f", strings.Repeat("y", 100_000))
	data, err := os.ReadFile(backup(t, v))
	require.NoError(t, err)
	target := create(t, newManager(t.TempDir()), "t")
	save(t, target, keeper.Record{Name: "own"})

	check := func(name string, broken []byte) {
		path := tempFile(t, "broken", string(broken))
		root := t.TempDir()
		_, err := newManager(filepath.Join(root, "x", "y")).Restore(bg, path, "m")
		assert.ErrorIs(t, err, keeper.ErrBadBackup, name)
		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		assert.Empty(t, entries, name)

		count, err := target.Import(bg, path, "m")
		assert.ErrorIs(t, err, keeper.ErrBadBackup, name)
		assert.Zero(t, count)
		assert.Equal(t, []string{"own"}, names(target))
		checkBlobs(t, target)
	}
	check("пустой", nil)
	check("не копия", bytes.Repeat([]byte("z"), 1000))
	for _, size := range []int{5, 60, 150, 200, len(data) / 2, len(data) - 1} {
		check("обрезан", data[:size])
	}
	for _, i := range []int{0, 10, 50, 100, 140, 200, len(data) / 2, len(data) - 1} {
		broken := bytes.Clone(data)
		broken[i] ^= 1
		check("изменен", broken)
	}
	check("дописан", append(bytes.Clone(data), 1))
}

func TestBackupIsAtomic(t *testing.T) {
	v := create(t, newManager(t.TempDir()), "m")
	saveFile(t, v, keeper.Record{Name: "a"}, "f", "text")
	path := tempFile(t, "backup", "previous")
	errDisk := errors.New("сбой")
	for _, step := range []string{"write", "sync", "rename"} {
		v.m.disk.fail = func(s string) error {
			if s == step {
				return errDisk
			}
			return nil
		}
		assert.ErrorIs(t, v.Backup(bg, path), errDisk)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "previous", string(data))
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1)
	v.m.disk.fail = nil
	assert.Error(t, v.Backup(bg, v.m.disk.vaultPath()))
}

func TestImport(t *testing.T) {
	src := create(t, newManager(t.TempDir()), "src")
	same := save(t, src, keeper.Record{Name: "same", Password: "1"})
	saveFile(t, src, keeper.Record{Name: "file"}, "f.txt", "text")
	path := backup(t, src)

	// Другое хранилище с другим ключом данных.
	dst := create(t, newManager(t.TempDir()), "dst")
	save(t, dst, keeper.Record{Name: "same", Password: "1"})
	save(t, dst, keeper.Record{Name: "own"})
	_, err := dst.Import(bg, path, "dst")
	assert.ErrorIs(t, err, keeper.ErrWrongMaster)
	count, err := dst.Import(bg, path, "src")
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.Equal(t, []string{"file", "own", "same"}, names(dst))
	assert.Equal(t, "text", export(t, dst, byName(t, dst, "file").ID))
	count, err = dst.Import(bg, path, "src")
	require.NoError(t, err)
	assert.Zero(t, count)
	checkBlobs(t, dst)

	// То же хранилище: измененная запись остается, старая добавляется рядом.
	same.Password = "2"
	save(t, src, same)
	count, err = src.Import(bg, path, "src")
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.Equal(t, []string{"file", "same", "same"}, names(src))

	// Сбой посередине ничего не добавляет.
	empty := create(t, newManager(t.TempDir()), "e")
	writes := 0
	empty.m.disk.fail = func(step string) error {
		if step == "write" {
			if writes++; writes == 2 {
				return errors.New("сбой")
			}
		}
		return nil
	}
	_, err = empty.Import(bg, path, "src")
	require.Error(t, err)
	assert.Empty(t, empty.List())
	checkBlobs(t, empty)
}
