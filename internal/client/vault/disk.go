package vault

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gophkeeper/internal/client/keeper"
)

// Содержимое каталога данных. Остальные файлы каталога программа не трогает.
const (
	vaultFile  = "vault.gk"    // ключ данных, зашифрованный мастер-паролем, и состояние
	lockFile   = "vault.lock"  // блокировка от второго экземпляра
	blobsDir   = "attachments" // зашифрованные файлы, имя - SHA-256 содержимого
	tempPrefix = ".gophkeeper-"
)

// disk работает с файлами каталога данных.
type disk struct {
	dir string
	// fail вызывается перед каждым шагом записи, в тестах имитирует сбой.
	fail func(step string) error
}

func (d disk) step(name string) error {
	if d.fail == nil {
		return nil
	}
	return d.fail(name)
}

func (d disk) vaultPath() string {
	return filepath.Join(d.dir, vaultFile)
}

func (d disk) blobPath(sum string) string {
	return filepath.Join(d.dir, blobsDir, sum)
}

func (d disk) exists() (bool, error) {
	_, err := os.Lstat(d.vaultPath())
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// writeFile атомарно создает или заменяет файл: сбой в любой момент оставляет
// либо старое содержимое, либо новое.
func (d disk) writeFile(path string, write func(io.Writer) error) (err error) {
	file, err := os.CreateTemp(filepath.Dir(path), tempPrefix+"*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = file.Close()
			_ = os.Remove(file.Name())
		}
	}()
	if err := d.step("write"); err != nil {
		return err
	}
	buf := bufio.NewWriterSize(file, 64*1024)
	if err := write(buf); err != nil {
		return err
	}
	if err := buf.Flush(); err != nil {
		return err
	}
	if err := d.step("sync"); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := d.step("rename"); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	syncDir(filepath.Dir(path))
	return nil
}

// writeBlob сохраняет файл под именем, равным SHA-256 его содержимого.
func (d disk) writeBlob(write func(io.Writer) error) (sum string, size int64, err error) {
	if err := os.MkdirAll(filepath.Join(d.dir, blobsDir), 0o700); err != nil {
		return "", 0, err
	}
	// Окончательное имя известно только после записи.
	draft := d.blobPath(tempPrefix + randomID())
	meter := newMeter()
	err = d.writeFile(draft, func(w io.Writer) error {
		return write(io.MultiWriter(w, meter))
	})
	if err != nil {
		return "", 0, err
	}
	sum = meter.sum()
	if err := os.Rename(draft, d.blobPath(sum)); err != nil {
		_ = os.Remove(draft)
		return "", 0, err
	}
	syncDir(filepath.Join(d.dir, blobsDir))
	return sum, meter.size, nil
}

func (d disk) removeBlob(sum string) {
	if sum != "" {
		_ = os.Remove(d.blobPath(sum))
	}
}

// clean удаляет временные файлы и вложения, на которые нет ссылок: они остаются
// после аварийного завершения.
func (d disk) clean(used map[string]bool) {
	entries, _ := os.ReadDir(d.dir)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), tempPrefix) && entry.Type().IsRegular() {
			_ = os.Remove(filepath.Join(d.dir, entry.Name()))
		}
	}
	entries, _ = os.ReadDir(filepath.Join(d.dir, blobsDir))
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, tempPrefix) || isSum(name) && !used[name] {
			_ = os.Remove(d.blobPath(name))
		}
	}
}

// lock блокирует каталог данных для других процессов.
func (d disk) lock() (*os.File, error) {
	path := filepath.Join(d.dir, lockFile)
	for {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		ok, err := tryLock(file)
		if err != nil || !ok {
			_ = file.Close()
			if err == nil {
				err = keeper.ErrVaultInUse
			}
			return nil, err
		}
		// Неудачный Restore удаляет файл блокировки. Если это случилось между
		// открытием и блокировкой, заблокирован уже несуществующий файл.
		held, errHeld := file.Stat()
		actual, errActual := os.Stat(path)
		if errHeld == nil && errActual == nil && os.SameFile(held, actual) {
			return file, nil
		}
		_ = file.Close()
	}
}

// makeDir создает каталог данных и возвращает созданные каталоги, начиная с самого
// глубокого.
func makeDir(dir string) (created []string, err error) {
	for path := dir; ; path = filepath.Dir(path) {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			break
		}
		created = append(created, path)
	}
	return created, os.MkdirAll(dir, 0o700)
}

func isSum(value string) bool {
	data, err := hex.DecodeString(value)
	return err == nil && len(data) == sha256.Size && value == strings.ToLower(value)
}

// meter считает размер и SHA-256 записанных данных.
type meter struct {
	hash interface {
		io.Writer
		Sum([]byte) []byte
	}
	size int64
}

func newMeter() *meter {
	return &meter{hash: sha256.New()}
}

func (m *meter) Write(p []byte) (int, error) {
	m.size += int64(len(p))
	return m.hash.Write(p)
}

func (m *meter) sum() string {
	return hex.EncodeToString(m.hash.Sum(nil))
}

// ctxReader прерывает чтение при отмене контекста.
type ctxReader struct {
	ctx context.Context
	src io.Reader
}

func (r ctxReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(p)
}

// checkedReader возвращает ошибку вместо конца файла, если содержимое не
// совпадает с ожидаемым: поврежденный файл нельзя отправлять.
type checkedReader struct {
	src   io.Reader
	want  string
	meter *meter
}

func (r *checkedReader) Read(p []byte) (int, error) {
	n, err := r.src.Read(p)
	_, _ = r.meter.Write(p[:n])
	if errors.Is(err, io.EOF) && r.meter.sum() != r.want {
		return n, errBlobDamaged
	}
	return n, err
}
