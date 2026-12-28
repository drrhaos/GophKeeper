package vault

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"gophkeeper/internal/client/keeper"
	"gophkeeper/internal/crypt"

	"github.com/google/uuid"
)

// Формат резервной копии: сигнатура, зашифрованный ключ данных, SHA-256 этих
// полей и поток, зашифрованный ключом данных. По контрольной сумме поврежденный
// заголовок отличается от неверного пароля. Внутри потока - длина и JSON
// описания, затем вложения подряд в том виде, в котором они лежат в хранилище.
const (
	backupMagic      = "GKBACK1\n"
	backupHeaderSize = len(backupMagic) + crypt.WrappedSize
)

type backupRecord struct {
	ID      string  `json:"id"`
	Content content `json:"content"`
}

type backupIndex struct {
	Format  int            `json:"format"`
	Records []backupRecord `json:"records"`
}

// backupStream привязывает поток к заголовку копии.
func backupStream(header []byte) string {
	return "backup\x00" + string(header)
}

// Backup сохраняет все записи и файлы в один зашифрованный файл.
func (v *Vault) Backup(ctx context.Context, destPath string) error {
	ctx, end, err := v.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	defer v.hold()()

	v.mu.Lock()
	cipher, st := v.cipher, v.state
	header := append([]byte(backupMagic), v.wrapped...)
	v.mu.Unlock()

	index := backupIndex{Format: stateFormat}
	var missing []string
	for _, id := range sortedKeys(st.Records) {
		e := st.Records[id]
		if e.Deleted {
			continue
		}
		if e.Content.File != nil && !e.Blob {
			missing = append(missing, fmt.Sprintf("%q", e.Content.Name))
		}
		index.Records = append(index.Records, backupRecord{ID: id, Content: e.Content})
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		advice := "открепите файлы от этих записей"
		if st.Server != nil {
			advice = "сначала выполните синхронизацию"
		}
		return fmt.Errorf("резервная копия не создана, %s: %w (записи: %s)", advice, keeper.ErrFileMissing, strings.Join(missing, ", "))
	}
	meta, err := json.Marshal(index)
	if err != nil {
		return err
	}
	defer clear(meta)

	r, w := io.Pipe()
	defer r.Close()
	go func() { w.CloseWithError(v.writeBackup(w, meta, index.Records)) }()
	err = v.writeOut(destPath, func(dst io.Writer) error {
		sum := sha256.Sum256(header)
		if _, err := dst.Write(append(bytes.Clone(header), sum[:]...)); err != nil {
			return err
		}
		return cipher.EncryptStream(backupStream(header), dst, ctxReader{ctx, r})
	})
	return v.closeErr(err)
}

func (v *Vault) writeBackup(w io.Writer, meta []byte, records []backupRecord) error {
	if err := binary.Write(w, binary.BigEndian, uint64(len(meta))); err != nil {
		return err
	}
	if _, err := w.Write(meta); err != nil {
		return err
	}
	for _, rec := range records {
		if rec.Content.File == nil {
			continue
		}
		if err := v.copyBlob(w, rec.Content.File); err != nil {
			return fmt.Errorf("запись %q: %w", rec.Content.Name, err)
		}
	}
	return nil
}

func (v *Vault) copyBlob(w io.Writer, ref *fileRef) error {
	file, err := os.Open(v.m.disk.blobPath(ref.Sum))
	if err != nil {
		return err
	}
	defer file.Close()
	_, err = io.Copy(w, &checkedReader{src: file, want: ref.Sum, meter: newMeter()})
	return err
}

// backupFile открытая резервная копия.
type backupFile struct {
	file    *os.File
	plain   io.ReadCloser
	cipher  *crypt.Cipher
	wrapped []byte
	index   backupIndex
}

// badBackup переводит ошибки чтения копии в ErrBadBackup.
func badBackup(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, crypt.ErrDecrypt) {
		return keeper.ErrBadBackup
	}
	return err
}

func openBackup(ctx context.Context, path string, master string) (_ *backupFile, err error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("не удалось открыть резервную копию: %w", err)
	}
	b := &backupFile{file: file}
	defer func() {
		if err != nil {
			b.close()
		}
	}()

	header := make([]byte, backupHeaderSize+sha256.Size)
	if _, err := io.ReadFull(file, header); err != nil {
		return nil, badBackup(err)
	}
	header, sum := header[:backupHeaderSize], header[backupHeaderSize:]
	if want := sha256.Sum256(header); !bytes.Equal(want[:], sum) || !bytes.HasPrefix(header, []byte(backupMagic)) {
		return nil, keeper.ErrBadBackup
	}
	b.wrapped = bytes.Clone(header[len(backupMagic):])
	b.cipher, err = crypt.Unwrap(b.wrapped, []byte(master))
	if errors.Is(err, crypt.ErrDecrypt) {
		return nil, keeper.ErrWrongMaster
	}
	if err != nil {
		return nil, keeper.ErrBadBackup
	}

	b.plain = plainReader(b.cipher, backupStream(header), ctxReader{ctx, file})
	var size uint64
	if err := binary.Read(b.plain, binary.BigEndian, &size); err != nil {
		return nil, badBackup(err)
	}
	if size > 1<<32 {
		return nil, keeper.ErrBadBackup
	}
	meta, err := io.ReadAll(io.LimitReader(b.plain, int64(size)))
	if err != nil {
		return nil, badBackup(err)
	}
	defer clear(meta)
	if uint64(len(meta)) != size || json.Unmarshal(meta, &b.index) != nil || b.index.Format != stateFormat {
		return nil, keeper.ErrBadBackup
	}
	for _, rec := range b.index.Records {
		if rec.ID == "" || rec.Content.File != nil && !rec.Content.File.valid() {
			return nil, keeper.ErrBadBackup
		}
	}
	return b, nil
}

// blob возвращает очередное вложение копии. Вложения читаются по порядку.
func (b *backupFile) blob(ref *fileRef) io.Reader {
	return io.LimitReader(b.plain, ref.Size)
}

// finish проверяет, что копия прочитана до конца и не обрезана.
func (b *backupFile) finish() error {
	n, err := io.Copy(io.Discard, b.plain)
	if err == nil && n > 0 {
		err = keeper.ErrBadBackup
	}
	return badBackup(err)
}

func (b *backupFile) close() {
	if b.plain != nil {
		_ = b.plain.Close()
	}
	_ = b.file.Close()
}

// Restore создает хранилище из резервной копии.
func (m *Manager) Restore(ctx context.Context, backupPath string, master string) (keeper.Service, error) {
	if err := m.mustNotExist(); err != nil {
		return nil, err
	}
	b, err := openBackup(ctx, backupPath, master)
	if err != nil {
		return nil, err
	}
	defer b.close()
	return m.create(ctx, func() (*crypt.Cipher, []byte, state, error) {
		st := newState()
		for _, rec := range b.index.Records {
			// Запись добавляется сразу: при ошибке create удалит ее вложение.
			if rec.Content.File != nil {
				sum, _, err := m.disk.writeBlob(func(w io.Writer) error {
					_, err := io.Copy(w, b.blob(rec.Content.File))
					return err
				})
				if err != nil {
					return nil, nil, st, badBackup(err)
				}
				if sum != rec.Content.File.Sum {
					m.disk.removeBlob(sum)
					return nil, nil, st, keeper.ErrBadBackup
				}
			}
			st.Records[rec.ID] = newEntry(rec.Content, true)
		}
		return b.cipher, b.wrapped, st, b.finish()
	}, []byte(master))
}

// Import добавляет записи из резервной копии.
func (v *Vault) Import(ctx context.Context, backupPath string, master string) (int, error) {
	ctx, end, err := v.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer end()
	for {
		count, err := v.importOnce(ctx, backupPath, master)
		if !errors.Is(err, errRetry) {
			return count, v.closeErr(err)
		}
	}
}

func (v *Vault) importOnce(ctx context.Context, backupPath string, master string) (_ int, err error) {
	b, err := openBackup(ctx, backupPath, master)
	if err != nil {
		return 0, err
	}
	defer b.cipher.Wipe()
	defer b.close()

	v.mu.Lock()
	cipher := v.cipher
	known := map[string]bool{}
	for _, e := range v.state.Records {
		if !e.Deleted {
			known[e.Content.identity()] = true
		}
	}
	v.mu.Unlock()

	added := map[string]entry{}
	defer func() {
		if err != nil {
			for _, e := range added {
				v.m.disk.removeBlob(e.blob())
			}
		}
	}()
	for _, rec := range b.index.Records {
		c, ref := rec.Content, rec.Content.File
		if known[c.identity()] {
			if ref != nil {
				if _, err := io.Copy(io.Discard, b.blob(ref)); err != nil {
					return 0, badBackup(err)
				}
			}
			continue
		}
		id := uuid.NewString()
		if ref != nil {
			c.File, err = v.recryptBlob(ctx, b.cipher, rec.ID, b.blob(ref), cipher, id, ref)
			if err != nil {
				return 0, badBackup(err)
			}
		}
		added[id] = newEntry(c, true)
	}
	if err := b.finish(); err != nil {
		return 0, err
	}
	err = v.update(cipher, func(st *state) (bool, error) {
		for id, e := range added {
			st.Records[id] = e
		}
		return len(added) > 0, nil
	})
	return len(added), err
}
