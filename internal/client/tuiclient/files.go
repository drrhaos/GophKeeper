package tuiclient

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// expandPath раскрывает ~ и возвращает абсолютный путь.
func expandPath(path string) (string, error) {
	if path == "" {
		return "", errors.New("не указан путь")
	}
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, "~"+string(filepath.Separator)) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, path[1:])
	}
	return filepath.Abs(path)
}

// showPath готовит путь к выводу: домашний каталог сокращает до ~.
func showPath(path string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if rest, ok := strings.CutPrefix(path, filepath.Clean(home)+string(filepath.Separator)); ok {
			path = "~" + string(filepath.Separator) + rest
		}
	}
	return clean(path)
}

// safeFileName возвращает имя без каталогов и опасных символов: имя файла
// приходит из записи и не должно увести сохранение в другой каталог.
func safeFileName(name string) string {
	name = clean(name)
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, name))
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	return name
}

// checkSource проверяет, что путь ведет к обычному файлу, доступному для чтения.
func checkSource(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("это не обычный файл")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	return file.Close()
}

// checkDest находит путь назначения: для каталога добавляет имя файла.
func checkDest(path string, name string) (dest string, exists bool, err error) {
	if dest, err = expandPath(path); err != nil {
		return dest, false, err
	}
	info, err := os.Stat(dest)
	if err == nil && info.IsDir() {
		dest = filepath.Join(dest, name)
		info, err = os.Stat(dest)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		_, err = os.Stat(filepath.Dir(dest))
		return dest, false, err
	case err != nil:
		return dest, false, err
	case !info.Mode().IsRegular():
		return dest, false, errors.New("по этому пути находится не обычный файл")
	}
	return dest, true, nil
}
