package grpcmode

import (
	"os"
	"path/filepath"
)

// File записывает данные во временный файл и заменяет им целевой только после Commit,
// поэтому прерванная загрузка не портит ранее сохраненный файл.
type File struct {
	FilePath   string
	OutputFile *os.File
}

// NewFile создает новый файл
func NewFile() *File {
	return &File{}
}

// SetFile создает временный файл в каталоге path
func (f *File) SetFile(fileName, path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(path, ".upload-*")
	if err != nil {
		return err
	}
	f.FilePath = filepath.Join(path, fileName)
	f.OutputFile = file
	return nil
}

// Write записывает данные в файл
func (f *File) Write(chunk []byte) error {
	if f.OutputFile == nil {
		return os.ErrInvalid
	}
	_, err := f.OutputFile.Write(chunk)
	return err
}

// Commit сохраняет записанные данные под целевым именем
func (f *File) Commit() error {
	if f.OutputFile == nil {
		return os.ErrInvalid
	}
	tmpPath := f.OutputFile.Name()
	err := f.OutputFile.Close()
	f.OutputFile = nil
	if err == nil {
		err = os.Rename(tmpPath, f.FilePath)
	}
	if err != nil {
		_ = os.Remove(tmpPath)
	}
	return err
}

// Close закрывает файл и удаляет данные, для которых не был вызван Commit
func (f *File) Close() error {
	if f.OutputFile == nil {
		return nil
	}
	tmpPath := f.OutputFile.Name()
	err := f.OutputFile.Close()
	f.OutputFile = nil
	if errRemove := os.Remove(tmpPath); err == nil {
		err = errRemove
	}
	return err
}
