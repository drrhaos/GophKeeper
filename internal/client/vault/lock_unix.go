//go:build !windows

package vault

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// tryLock блокирует файл. Блокировка снимается при закрытии файла, в том числе
// когда процесс завершается аварийно.
func tryLock(file *os.File) (bool, error) {
	err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}

// syncDir сохраняет на диск изменения каталога. Не все файловые системы это
// умеют, а переименование уже выполнено, поэтому ошибка не важна.
func syncDir(path string) {
	if dir, err := os.Open(path); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
}
