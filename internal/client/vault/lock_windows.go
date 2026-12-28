package vault

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// tryLock блокирует файл. Блокировка снимается при закрытии файла, в том числе
// когда процесс завершается аварийно.
func tryLock(file *os.File) (bool, error) {
	err := windows.LockFileEx(windows.Handle(file.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_IO_PENDING) {
		return false, nil
	}
	return err == nil, err
}

// syncDir не нужна: Windows не позволяет синхронизировать каталог.
func syncDir(string) {}
