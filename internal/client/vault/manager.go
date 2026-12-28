// Package vault реализует зашифрованное локальное хранилище, которое по желанию
// синхронизируется с сервером.
package vault

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"gophkeeper/internal/client/configure"
	"gophkeeper/internal/client/grpcclient"
	"gophkeeper/internal/client/keeper"
	"gophkeeper/internal/crypt"
)

var (
	ErrDamaged = errors.New("хранилище повреждено или создано другой версией программы") // ErrDamaged файл хранилища не читается.
	ErrClosed  = errors.New("хранилище закрыто")                                         // ErrClosed метод вызван после Close.
	ErrNoFile  = errors.New("к записи не прикреплен файл")                               // ErrNoFile у записи нет файла.

	errBlobDamaged = errors.New("локальная копия файла повреждена")
)

// Manager открывает хранилище в каталоге данных.
type Manager struct {
	disk     disk
	kdf      crypt.KDFParams
	timeouts grpcclient.Timeouts
	// tooLargePause время, на которое откладывается повторная отправка файла,
	// отклоненного сервером из-за размера.
	tooLargePause time.Duration
	// loginPause пауза между попытками входа после отказа сервера.
	loginPause time.Duration
}

// NewManager создает Manager для каталога cfg.DataDir.
func NewManager(cfg configure.Config) keeper.Manager {
	dir := cfg.DataDir
	if dir == "" {
		// Ошибка проявится при первом обращении к каталогу.
		dir, _ = configure.DefaultDataDir()
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return &Manager{
		disk:          disk{dir: dir},
		kdf:           crypt.DefaultKDF,
		timeouts:      grpcclient.DefaultTimeouts,
		tooLargePause: 10 * time.Minute,
		loginPause:    time.Minute,
	}
}

// Exists сообщает, создано ли хранилище.
func (m *Manager) Exists() (bool, error) {
	return m.disk.exists()
}

// create создает хранилище. Функция fill заполняет его, при ошибке все созданное
// удаляется.
func (m *Manager) create(ctx context.Context, fill func() (*crypt.Cipher, []byte, state, error), master []byte) (_ keeper.Service, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := m.mustNotExist(); err != nil {
		return nil, err
	}
	created, err := makeDir(m.disk.dir)
	if err != nil {
		return nil, err
	}
	removeDirs := func() {
		for _, dir := range created {
			_ = os.Remove(dir) // непустой каталог не удалится
		}
	}
	_, errLock := os.Stat(filepath.Join(m.disk.dir, lockFile))
	lock, err := m.disk.lock()
	if err != nil {
		removeDirs()
		return nil, err
	}
	var st state
	defer func() {
		if err == nil {
			return
		}
		if exists, errExists := m.disk.exists(); !exists && errExists == nil {
			for sum := range st.blobs() {
				m.disk.removeBlob(sum)
			}
			_ = os.Remove(filepath.Join(m.disk.dir, blobsDir))
			if errors.Is(errLock, os.ErrNotExist) {
				path := filepath.Join(m.disk.dir, lockFile)
				if os.Remove(path) != nil {
					// Windows не удаляет открытый файл.
					_ = lock.Close()
					_ = os.Remove(path)
				}
			}
		}
		_ = lock.Close()
		removeDirs()
	}()
	if err := m.mustNotExist(); err != nil {
		return nil, err
	}

	var cipher *crypt.Cipher
	var wrapped []byte
	cipher, wrapped, st, err = fill()
	if err != nil {
		return nil, err
	}
	if err := m.disk.writeVault(cipher, wrapped, st); err != nil {
		return nil, err
	}
	return m.newVault(lock, cipher, wrapped, st, master), nil
}

func (m *Manager) mustNotExist() error {
	exists, err := m.disk.exists()
	if err == nil && exists {
		err = keeper.ErrVaultExists
	}
	return err
}

// Create создает пустое хранилище.
func (m *Manager) Create(ctx context.Context, master string) (keeper.Service, error) {
	if master == "" {
		return nil, crypt.ErrEmptyMaster
	}
	return m.create(ctx, func() (*crypt.Cipher, []byte, state, error) {
		cipher, err := crypt.NewCipher(crypt.NewDataKey())
		if err != nil {
			return nil, nil, state{}, err
		}
		wrapped, err := cipher.Wrap([]byte(master), m.kdf)
		return cipher, wrapped, newState(), err
	}, []byte(master))
}

// Open открывает хранилище.
func (m *Manager) Open(ctx context.Context, master string) (keeper.Service, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	exists, err := m.disk.exists()
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, keeper.ErrNoVault
	}
	lock, err := m.disk.lock()
	if err != nil {
		return nil, err
	}
	cipher, wrapped, st, err := m.disk.readVault([]byte(master))
	if err != nil {
		_ = lock.Close()
		return nil, err
	}

	m.disk.clean(st.blobs())
	for id, e := range st.Records {
		if sum := e.blob(); sum != "" {
			// Если файл пропал, его можно снова получить с сервера.
			info, err := os.Stat(m.disk.blobPath(sum))
			e.Blob = err == nil && info.Size() == e.Content.File.Size
			st.Records[id] = e
		}
	}
	return m.newVault(lock, cipher, wrapped, st, []byte(master)), nil
}

func (m *Manager) newVault(lock *os.File, cipher *crypt.Cipher, wrapped []byte, st state, master []byte) *Vault {
	v := &Vault{
		m: *m, lock: lock, cipher: cipher, wrapped: wrapped, state: st, master: slices.Clone(master),
		net: make(chan struct{}, 1), rejected: map[string]time.Time{},
	}
	v.base, v.stop = context.WithCancel(context.Background())
	return v
}
