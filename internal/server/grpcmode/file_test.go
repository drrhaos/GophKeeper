package grpcmode

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFile_Commit(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new")
	f := NewFile()
	require.NoError(t, f.SetFile("name", dir))
	require.NoError(t, f.Write([]byte("te")))
	require.NoError(t, f.Write([]byte("st")))
	require.NoError(t, f.Sync())
	assert.NoFileExists(t, filepath.Join(dir, "name"))
	require.NoError(t, f.Commit())
	require.NoError(t, f.Close())
	data, err := os.ReadFile(filepath.Join(dir, "name"))
	require.NoError(t, err)
	assert.Equal(t, "test", string(data))
}

func TestFile_CloseRemovesUncommitted(t *testing.T) {
	dir := t.TempDir()
	f := NewFile()
	require.NoError(t, f.SetFile("name", dir))
	require.NoError(t, f.Write([]byte("test")))
	require.NoError(t, f.Close())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestFile_NotOpened(t *testing.T) {
	f := NewFile()
	assert.Error(t, f.Write(nil))
	assert.Error(t, f.Sync())
	assert.Error(t, f.Commit())
	assert.NoError(t, f.Close())
}

func TestRemoveStaleUploads(t *testing.T) {
	dir := t.TempDir()
	old := time.Now().Add(-2 * staleUpload)
	for _, name := range []string{".upload-old", ".upload-new", "record"} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, nil, 0o600))
		if name != ".upload-new" {
			require.NoError(t, os.Chtimes(path, old, old))
		}
	}
	RemoveStaleUploads(dir)
	assert.NoFileExists(t, filepath.Join(dir, ".upload-old"))
	assert.FileExists(t, filepath.Join(dir, ".upload-new"))
	assert.FileExists(t, filepath.Join(dir, "record"))
}
