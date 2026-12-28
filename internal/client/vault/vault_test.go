package vault

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"gophkeeper/internal/client/configure"
	"gophkeeper/internal/client/grpcclient"
	"gophkeeper/internal/client/keeper"
	"gophkeeper/internal/crypt"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	bg      = context.Background()
	testKDF = crypt.KDFParams{Time: 1, Memory: 8 * 1024, Threads: 1}
)

const childEnv = "GOPHKEEPER_TEST_CHILD"

func TestMain(m *testing.M) {
	if dir := os.Getenv(childEnv); dir != "" {
		saveForever(dir)
	}
	os.Exit(m.Run())
}

func newManager(dir string) *Manager {
	m := NewManager(configure.Config{DataDir: dir}).(*Manager)
	m.kdf = testKDF
	m.timeouts = grpcclient.Timeouts{Login: 5 * time.Second, Call: 5 * time.Second, Idle: 5 * time.Second}
	return m
}

func closeLater(t *testing.T, s keeper.Service) *Vault {
	t.Helper()
	t.Cleanup(func() { _ = s.Close() })
	return s.(*Vault)
}

func create(t *testing.T, m *Manager, master string) *Vault {
	t.Helper()
	s, err := m.Create(bg, master)
	require.NoError(t, err)
	return closeLater(t, s)
}

func reopen(t *testing.T, v *Vault, master string) *Vault {
	t.Helper()
	require.NoError(t, v.Close())
	s, err := v.m.Open(bg, master)
	require.NoError(t, err)
	return closeLater(t, s)
}

func save(t *testing.T, v *Vault, rec keeper.Record) keeper.Record {
	t.Helper()
	res, err := v.Save(bg, rec, "")
	require.NoError(t, err)
	return res
}

// tempFile создает файл с содержимым text и именем name.
func tempFile(t *testing.T, name string, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return path
}

func saveFile(t *testing.T, v *Vault, rec keeper.Record, name string, text string) keeper.Record {
	t.Helper()
	res, err := v.Save(bg, rec, tempFile(t, name, text))
	require.NoError(t, err)
	assert.Equal(t, name, res.FileName)
	return res
}

func export(t *testing.T, v *Vault, id string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "out")
	require.NoError(t, v.ExportFile(bg, id, path))
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// names возвращает имена записей по порядку.
func names(v *Vault) []string {
	res := []string{}
	for _, rec := range v.List() {
		res = append(res, rec.Name)
	}
	return res
}

func byName(t *testing.T, v *Vault, name string) keeper.Record {
	t.Helper()
	for _, rec := range v.List() {
		if rec.Name == name {
			return rec
		}
	}
	require.Failf(t, "нет записи", "%s среди %v", name, names(v))
	return keeper.Record{}
}

// blobCount проверяет, что на диске ровно те вложения, на которые есть ссылки.
func checkBlobs(t *testing.T, v *Vault) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(v.m.disk.dir, blobsDir))
	if !errors.Is(err, os.ErrNotExist) {
		require.NoError(t, err)
	}
	got := map[string]bool{}
	for _, e := range entries {
		got[e.Name()] = true
	}
	assert.Equal(t, v.usedBlobs(), got)
}

func TestLifecycle(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "vault")
	m := newManager(dir)
	exists, err := m.Exists()
	require.NoError(t, err)
	assert.False(t, exists)
	_, err = m.Open(bg, "master")
	assert.ErrorIs(t, err, keeper.ErrNoVault)
	assert.NoDirExists(t, dir, "Open не должен ничего создавать")
	_, err = m.Create(bg, "")
	assert.ErrorIs(t, err, crypt.ErrEmptyMaster)

	v := create(t, m, "master")
	exists, err = m.Exists()
	require.NoError(t, err)
	assert.True(t, exists)
	_, err = m.Create(bg, "other")
	assert.ErrorIs(t, err, keeper.ErrVaultExists)
	_, err = m.Open(bg, "master")
	assert.ErrorIs(t, err, keeper.ErrVaultInUse)

	bank := save(t, v, keeper.Record{Name: "bank", Login: "me", Password: "hunter2", CardNumber: "4111", CardCVC: "123", CardDate: "12/30", CardOwner: "ME", Data: "note"})
	assert.NotEmpty(t, bank.ID)
	assert.False(t, bank.Pending)
	withFile := saveFile(t, v, keeper.Record{Name: "doc"}, "doc.txt", "contents")

	v = reopen(t, v, "master")
	require.Len(t, v.List(), 2)
	assert.Equal(t, bank, byName(t, v, "bank"))
	assert.Equal(t, "contents", export(t, v, withFile.ID))
	assert.ErrorIs(t, v.ExportFile(bg, bank.ID, "x"), ErrNoFile)
	assert.ErrorIs(t, v.ExportFile(bg, "none", "x"), keeper.ErrNotFound)

	// Без сервера ничего не ждет отправки.
	assert.Equal(t, keeper.Status{}, v.Status())
	_, err = v.Sync(bg)
	assert.ErrorIs(t, err, keeper.ErrNoServer)
	assert.Equal(t, keeper.Status{}, v.Status())

	require.NoError(t, v.Close())
	require.NoError(t, v.Close())
	_, err = m.Open(bg, "wrong")
	assert.ErrorIs(t, err, keeper.ErrWrongMaster)
	_, err = m.Open(bg, "")
	assert.ErrorIs(t, err, keeper.ErrWrongMaster)
	_, err = v.Save(bg, keeper.Record{}, "")
	assert.ErrorIs(t, err, ErrClosed)
	_, err = v.Sync(bg)
	assert.ErrorIs(t, err, ErrClosed)
	assert.ErrorIs(t, v.Delete(bg, bank.ID), ErrClosed)
}

func TestSave(t *testing.T) {
	v := create(t, newManager(t.TempDir()), "m")
	rec := saveFile(t, v, keeper.Record{Name: "a"}, "one.txt", "one")

	// Правка полей не трогает файл.
	rec.Login = "login"
	rec = save(t, v, rec)
	assert.Equal(t, "one.txt", rec.FileName)
	assert.Equal(t, "one", export(t, v, rec.ID))

	rec = saveFile(t, v, rec, "two.txt", "two")
	assert.Equal(t, "two", export(t, v, rec.ID))
	checkBlobs(t, v)

	rec.FileName = ""
	rec = save(t, v, rec)
	assert.Empty(t, rec.FileName)
	assert.ErrorIs(t, v.ExportFile(bg, rec.ID, "x"), ErrNoFile)
	checkBlobs(t, v)

	_, err := v.Save(bg, keeper.Record{ID: "none"}, "")
	assert.ErrorIs(t, err, keeper.ErrNotFound)
	_, err = v.Save(bg, keeper.Record{}, filepath.Join(t.TempDir(), "none"))
	assert.ErrorIs(t, err, os.ErrNotExist)
	_, err = v.Save(bg, keeper.Record{}, t.TempDir())
	assert.Error(t, err)
	canceled, cancel := context.WithCancel(bg)
	cancel()
	_, err = v.Save(canceled, keeper.Record{}, "")
	assert.ErrorIs(t, err, context.Canceled)
	assert.Error(t, v.ExportFile(bg, rec.ID, v.m.disk.vaultPath()))

	require.NoError(t, v.Delete(bg, rec.ID))
	assert.ErrorIs(t, v.Delete(bg, rec.ID), keeper.ErrNotFound)
	assert.Empty(t, v.List())
}

func TestRevision(t *testing.T) {
	v := create(t, newManager(t.TempDir()), "m")
	first := saveFile(t, v, keeper.Record{Name: "a"}, "f", "one")
	require.NotEmpty(t, first.Revision)
	assert.Equal(t, first.Revision, save(t, v, first).Revision, "ничего не изменилось")

	edited := first
	edited.Login = "x"
	edited = save(t, v, edited)
	back := edited
	back.Login = ""
	back = save(t, v, back)
	assert.NotEqual(t, first.Revision, back.Revision, "содержимое прежнее, но запись менялась")

	// Файл с тем же именем и содержимым - тоже изменение.
	replaced := saveFile(t, v, back, "f", "one")
	assert.NotEqual(t, back.Revision, replaced.Revision)

	first.Password = "потеряется"
	for _, file := range []string{"", tempFile(t, "g", "two")} {
		_, err := v.Save(bg, first, file)
		require.ErrorIs(t, err, keeper.ErrChanged)
	}
	detach := first
	detach.FileName = ""
	_, err := v.Save(bg, detach, "")
	require.ErrorIs(t, err, keeper.ErrChanged)
	assert.Equal(t, []keeper.Record{replaced}, v.List())
	assert.Equal(t, "one", export(t, v, first.ID))
	checkBlobs(t, v)
	v = reopen(t, v, "m")
	assert.Equal(t, replaced, v.List()[0])

	first.Revision = ""
	save(t, v, first)
	require.NoError(t, v.Delete(bg, first.ID))
	_, err = v.Save(bg, replaced, "")
	assert.ErrorIs(t, err, keeper.ErrNotFound)
}

func TestNothingPlainOnDisk(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "vault")
	v := create(t, newManager(dir), "MASTERSECRET")
	saveFile(t, v, keeper.Record{Name: "SECRETNAME", Password: "SECRETPASS"}, "SECRETFILE.txt", strings.Repeat("SECRETTEXT", 100))

	info, err := os.Stat(dir)
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		assert.Equal(t, fs.FileMode(0o700), info.Mode().Perm())
	}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		require.NoError(t, err)
		assert.NotContains(t, path, "SECRET")
		info, err := d.Info()
		require.NoError(t, err)
		if d.IsDir() {
			return nil
		}
		if runtime.GOOS != "windows" {
			assert.Equal(t, fs.FileMode(0o600), info.Mode().Perm(), path)
		}
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.False(t, bytes.Contains(data, []byte("SECRET")), path)
		return nil
	})
	require.NoError(t, err)
}

func TestUnknownFilesKept(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, blobsDir), 0o700))
	old := []string{"vault", "notes.txt", filepath.Join(blobsDir, "photo.jpg")}
	for _, name := range old {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o600))
	}
	orphans := []string{tempPrefix + "1", filepath.Join(blobsDir, tempPrefix+"2"), filepath.Join(blobsDir, strings.Repeat("ab", 32))}
	v := create(t, newManager(dir), "m")
	for _, name := range orphans {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("tmp"), 0o600))
	}
	reopen(t, v, "m")
	for _, name := range old {
		assert.FileExists(t, filepath.Join(dir, name))
	}
	for _, name := range orphans {
		assert.NoFileExists(t, filepath.Join(dir, name))
	}
}

func TestDamagedVault(t *testing.T) {
	v := create(t, newManager(t.TempDir()), "m")
	require.NoError(t, v.Close())
	path := v.m.disk.vaultPath()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	for name, broken := range map[string][]byte{
		"пустой":  {},
		"обрезан": data[:len(data)-1],
		"изменен": append(bytes.Clone(data[:len(data)-1]), data[len(data)-1]^1),
		"чужой":   []byte(strings.Repeat("x", len(data))),
	} {
		require.NoError(t, os.WriteFile(path, broken, 0o600))
		_, err := v.m.Open(bg, "m")
		assert.ErrorIs(t, err, ErrDamaged, name)
	}
	require.NoError(t, os.WriteFile(path, data, 0o600))
	s, err := v.m.Open(bg, "m")
	require.NoError(t, err, "неудачные попытки не должны держать блокировку")
	require.NoError(t, s.Close())
}

func TestDamagedBlob(t *testing.T) {
	v := create(t, newManager(t.TempDir()), "m")
	rec := saveFile(t, v, keeper.Record{Name: "a"}, "f", "text")
	e, err := v.entry(rec.ID)
	require.NoError(t, err)
	path := v.m.disk.blobPath(e.blob())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	data[len(data)-1] ^= 1
	require.NoError(t, os.WriteFile(path, data, 0o600))
	dest := tempFile(t, "dest", "keep")
	assert.ErrorIs(t, v.ExportFile(bg, rec.ID, dest), errBlobDamaged)
	got, err := os.ReadFile(dest)
	require.NoError(t, err)
	assert.Equal(t, "keep", string(got))
	assert.Error(t, v.Backup(bg, dest), "в копию не должен попасть испорченный файл")

	require.NoError(t, os.Remove(path))
	v = reopen(t, v, "m")
	assert.ErrorIs(t, v.ExportFile(bg, rec.ID, dest), keeper.ErrFileMissing)
	assert.Equal(t, []string{"a"}, names(v))
}

// Сбой на любом шаге записи оставляет прежнее состояние и в памяти, и на диске.
func TestWriteFailures(t *testing.T) {
	errDisk := errors.New("диск переполнен")
	for _, step := range []string{"write", "sync", "rename"} {
		for number := 1; number <= 2; number++ {
			t.Run(fmt.Sprintf("%s %d", step, number), func(t *testing.T) {
				v := create(t, newManager(t.TempDir()), "m")
				rec := saveFile(t, v, keeper.Record{Name: "a"}, "f", "old")
				seen := 0
				v.m.disk.fail = func(s string) error {
					if s == step {
						if seen++; seen == number {
							return errDisk
						}
					}
					return nil
				}
				rec.Name = "b"
				_, err := v.Save(bg, rec, tempFile(t, "f", "new"))
				require.ErrorIs(t, err, errDisk)
				assert.Equal(t, []string{"a"}, names(v))
				checkBlobs(t, v)
				v.m.disk.fail = nil
				v = reopen(t, v, "m")
				assert.Equal(t, []string{"a"}, names(v))
				assert.Equal(t, "old", export(t, v, rec.ID))
			})
		}
	}
}

func TestCreateFailureLeavesNothing(t *testing.T) {
	root := t.TempDir()
	m := newManager(filepath.Join(root, "a", "b"))
	m.disk.fail = func(string) error { return errors.New("сбой") }
	_, err := m.Create(bg, "m")
	require.Error(t, err)
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

// saveForever выполняется в дочернем процессе, который тест убивает.
func saveForever(dir string) {
	s, err := newManager(dir).Open(bg, "m")
	if err != nil {
		fmt.Println("ошибка", err)
		os.Exit(1)
	}
	file := filepath.Join(dir, "source")
	_ = os.WriteFile(file, bytes.Repeat([]byte("x"), 200_000), 0o600)
	for i := 0; ; i++ {
		name := fmt.Sprintf("%06d", i)
		if _, err := s.Save(bg, keeper.Record{Name: name}, file); err != nil {
			fmt.Println("ошибка", err)
			os.Exit(1)
		}
		fmt.Println(name)
	}
}

type lineCounter struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (c *lineCounter) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.Write(p)
}

func (c *lineCounter) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data.String()
}

// Убитый процесс не теряет подтвержденных записей и не оставляет блокировку.
func TestKilledProcess(t *testing.T) {
	dir := t.TempDir()
	v := create(t, newManager(dir), "m")
	require.NoError(t, v.Close())
	for range 3 {
		out := &lineCounter{}
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), childEnv+"="+dir)
		cmd.Stdout = out
		require.NoError(t, cmd.Start())
		assert.Eventually(t, func() bool { return strings.Count(out.String(), "\n") >= 5 }, 20*time.Second, time.Millisecond)
		_, errOpen := v.m.Open(bg, "m")
		assert.ErrorIs(t, errOpen, keeper.ErrVaultInUse)
		require.NoError(t, cmd.Process.Kill())
		_ = cmd.Wait()
		require.NotContains(t, out.String(), "ошибка")

		s, err := v.m.Open(bg, "m")
		require.NoError(t, err)
		opened := s.(*Vault)
		saved := strings.Fields(out.String())
		assert.Subset(t, names(opened), saved)
		checkBlobs(t, opened)
		for _, rec := range opened.List() {
			assert.Len(t, export(t, opened, rec.ID), 200_000)
			require.NoError(t, opened.Delete(bg, rec.ID))
		}
		require.NoError(t, s.Close())
	}
}

func TestChangeMaster(t *testing.T) {
	v := create(t, newManager(t.TempDir()), "old")
	save(t, v, keeper.Record{Name: "a"})
	assert.ErrorIs(t, v.ChangeMaster(bg, "wrong", "new"), keeper.ErrWrongMaster)
	assert.ErrorIs(t, v.ChangeMaster(bg, "old", ""), crypt.ErrEmptyMaster)

	v.m.disk.fail = func(string) error { return errors.New("сбой") }
	require.Error(t, v.ChangeMaster(bg, "old", "new"))
	v.m.disk.fail = nil
	v = reopen(t, v, "old")

	require.NoError(t, v.ChangeMaster(bg, "old", "new"))
	assert.ErrorIs(t, v.ChangeMaster(bg, "old", "x"), keeper.ErrWrongMaster)
	require.NoError(t, v.Close())
	_, err := v.m.Open(bg, "old")
	assert.ErrorIs(t, err, keeper.ErrWrongMaster)
	v = reopen(t, v, "new")
	assert.Equal(t, []string{"a"}, names(v))
}

func TestConcurrentLocal(t *testing.T) {
	v := create(t, newManager(t.TempDir()), "m")
	source := tempFile(t, "f", "text")
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			rec, err := v.Save(bg, keeper.Record{Name: fmt.Sprint(i)}, source)
			assert.NoError(t, err)
			v.List()
			v.Status()
			if i%2 == 0 {
				assert.NoError(t, v.Delete(bg, rec.ID))
			}
			assert.NoError(t, v.Backup(bg, filepath.Join(t.TempDir(), "b")))
		})
	}
	wg.Go(func() { assert.NoError(t, v.ChangeMaster(bg, "m", "n")) })
	wg.Wait()
	assert.Equal(t, []string{"1", "3", "5", "7"}, names(v))
	checkBlobs(t, v)
	reopen(t, v, "n")
}
