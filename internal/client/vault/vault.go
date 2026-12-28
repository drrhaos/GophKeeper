package vault

import (
	"cmp"
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"gophkeeper/internal/client/grpcclient"
	"gophkeeper/internal/client/keeper"
	"gophkeeper/internal/crypt"

	"github.com/google/uuid"
)

// errRetry данные изменились, пока операция готовилась без блокировки.
var errRetry = errors.New("retry")

// Vault открытое хранилище.
//
// mu защищает данные в памяти и запись файла хранилища. С ней не выполняются ни
// сетевые вызовы, ни обработка вложений, поэтому List и Save не ждут сервер.
// net упорядочивает операции с сервером и берется раньше mu.
type Vault struct {
	m    Manager
	lock *os.File

	base context.Context // отменяется при закрытии
	stop context.CancelFunc
	ops  sync.WaitGroup
	net  chan struct{}

	mu       sync.Mutex
	closed   bool
	cipher   *crypt.Cipher
	wrapped  []byte // ключ данных, зашифрованный местным мастер-паролем
	master   []byte // нужен, чтобы создать ключ для сервера
	state    state
	gen      uint64 // растет при каждом изменении
	holds    int    // число операций, читающих вложения
	trash    []string
	remote   *grpcclient.Client
	loggedIn bool
	online   bool
	// После отказа во входе повторять его сразу бесполезно, а сервер ограничивает
	// частоту попыток. До loginAfter синхронизация возвращает loginErr.
	loginAfter time.Time
	loginErr   error
	lastErr    error
	stopSync   context.CancelFunc
	rejected   map[string]time.Time // файлы, отклоненные сервером из-за размера
}

// begin начинает операцию. Ее контекст отменяется и вызывающим, и Close.
func (v *Vault) begin(ctx context.Context) (context.Context, func(), error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return nil, nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	v.ops.Add(1)
	ctx, cancel := context.WithCancel(ctx)
	unlink := context.AfterFunc(v.base, cancel)
	return ctx, func() {
		unlink()
		cancel()
		v.ops.Done()
	}, nil
}

// closeErr заменяет ошибку отмены, если причина в закрытии хранилища.
func (v *Vault) closeErr(err error) error {
	if errors.Is(err, context.Canceled) && v.base.Err() != nil {
		return ErrClosed
	}
	return err
}

// acquireNet ждет окончания других операций с сервером.
func (v *Vault) acquireNet(ctx context.Context) error {
	select {
	case v.net <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (v *Vault) releaseNet() { <-v.net }

// hold откладывает удаление вложений, пока операция их читает.
func (v *Vault) hold() (release func()) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.holds++
	return func() {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.holds--
		v.emptyTrash()
	}
}

func (v *Vault) emptyTrash() {
	if v.holds > 0 || len(v.trash) == 0 {
		return
	}
	used := v.state.blobs() // удаленный файл могли снова получить с сервера
	for _, sum := range v.trash {
		if !used[sum] {
			v.m.disk.removeBlob(sum)
		}
	}
	v.trash = nil
}

// commit записывает новое состояние на диск и только потом меняет его в памяти.
// Вызывается с блокировкой mu.
func (v *Vault) commit(next state, cipher *crypt.Cipher, wrapped []byte) error {
	for id, e := range next.Records {
		if old, ok := v.state.Records[id]; ok && old.Hash != e.Hash && old.Rev >= e.Rev {
			e.Rev = old.Rev + 1
			next.Records[id] = e
		}
	}
	if err := v.m.disk.writeVault(cipher, wrapped, next); err != nil {
		return fmt.Errorf("не удалось сохранить хранилище: %w", err)
	}
	used := next.blobs()
	for sum := range v.state.blobs() {
		if !used[sum] {
			v.trash = append(v.trash, sum)
		}
	}
	v.state, v.cipher, v.wrapped = next, cipher, wrapped
	v.gen++
	v.emptyTrash()
	return nil
}

// update изменяет состояние функцией fn. Если fn вернула false или ошибку,
// состояние не меняется. cipher - шифр, которым подготовлены данные: если он уже
// сменился, возвращается errRetry.
func (v *Vault) update(cipher *crypt.Cipher, fn func(st *state) (bool, error)) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return ErrClosed
	}
	if cipher != nil && cipher != v.cipher {
		return errRetry
	}
	next := v.state.clone()
	changed, err := fn(&next)
	if err != nil || !changed {
		return err
	}
	return v.commit(next, v.cipher, v.wrapped)
}

func (v *Vault) currentCipher() *crypt.Cipher {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.cipher
}

// get возвращает неудаленную запись.
func (s state) get(id string) (entry, error) {
	e, ok := s.Records[id]
	if !ok || e.Deleted {
		return entry{}, keeper.ErrNotFound
	}
	return e, nil
}

func (v *Vault) entry(id string) (entry, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.state.get(id)
}

// List возвращает записи, упорядоченные по имени.
func (v *Vault) List() []keeper.Record {
	v.mu.Lock()
	defer v.mu.Unlock()
	list := make([]keeper.Record, 0, len(v.state.Records))
	for id, e := range v.state.Records {
		if !e.Deleted {
			list = append(list, e.record(id, v.state.Server != nil))
		}
	}
	slices.SortFunc(list, func(a, b keeper.Record) int {
		return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.ID, b.ID))
	})
	return list
}

// Save сохраняет запись локально.
func (v *Vault) Save(ctx context.Context, rec keeper.Record, newFile string) (keeper.Record, error) {
	ctx, end, err := v.begin(ctx)
	if err != nil {
		return keeper.Record{}, err
	}
	defer end()

	id := rec.ID
	if id == "" {
		id = uuid.NewString()
	} else if old, err := v.entry(id); err != nil {
		return keeper.Record{}, err
	} else if err := checkRevision(rec, old); err != nil {
		return keeper.Record{}, err
	}
	c := content{
		Name: rec.Name, Login: rec.Login, Password: rec.Password, Data: rec.Data,
		CardNumber: rec.CardNumber, CardCVC: rec.CardCVC, CardDate: rec.CardDate, CardOwner: rec.CardOwner,
	}

	for {
		var saved keeper.Record
		cipher := v.currentCipher()
		if newFile != "" {
			c.File, err = v.importFile(ctx, cipher, id, newFile)
			if err != nil {
				return keeper.Record{}, v.closeErr(err)
			}
		}
		err = v.update(cipher, func(st *state) (bool, error) {
			next := newEntry(c, newFile != "")
			if rec.ID != "" {
				old, err := st.get(id)
				if err != nil {
					return false, err
				}
				if err := checkRevision(rec, old); err != nil {
					return false, err
				}
				next = old
				next.Content = c
				if newFile != "" {
					next.Blob = true
				} else if rec.FileName != "" {
					next.Content.File = old.Content.File
				}
				next.Blob = next.Blob && next.Content.File != nil
				next.Hash = next.Content.hash()
				if next.Hash != old.Hash {
					next.Rev++
				}
			}
			st.Records[id] = next
			saved = next.record(id, st.Server != nil)
			return rec.ID == "" || next.Hash != v.state.Records[id].Hash, nil
		})
		if err == nil {
			return saved, nil
		}
		if c.File != nil {
			v.m.disk.removeBlob(c.File.Sum)
		}
		if !errors.Is(err, errRetry) {
			return keeper.Record{}, err
		}
	}
}

// checkRevision проверяет, что запись не изменилась после чтения.
func checkRevision(rec keeper.Record, current entry) error {
	if rec.Revision != "" && rec.Revision != current.revision() {
		return keeper.ErrChanged
	}
	return nil
}

// importFile шифрует файл пользователя и помещает его в хранилище.
func (v *Vault) importFile(ctx context.Context, cipher *crypt.Cipher, id string, path string) (*fileRef, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("не удалось открыть файл: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: можно прикрепить только обычный файл", path)
	}
	plain := newMeter()
	ref := &fileRef{Name: filepath.Base(path)}
	ref.Sum, ref.Size, err = v.m.disk.writeBlob(func(w io.Writer) error {
		return cipher.EncryptStream(id, w, io.TeeReader(ctxReader{ctx, file}, plain))
	})
	if err != nil {
		return nil, err
	}
	ref.Hash = plain.sum()
	return ref, nil
}

// plainStream поток расшифрованных данных. Close ждет завершения расшифровки,
// поэтому после него шифр никто не использует.
type plainStream struct {
	*io.PipeReader
	done chan struct{}
}

func (s plainStream) Close() error {
	err := s.PipeReader.Close()
	<-s.done
	return err
}

// plainReader расшифровывает файл записи. Возвращенный поток нужно закрыть.
func plainReader(cipher *crypt.Cipher, id string, src io.Reader) io.ReadCloser {
	r, w := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.CloseWithError(cipher.DecryptStream(id, w, src))
	}()
	return plainStream{r, done}
}

// recryptBlob заново шифрует файл src записи id для записи newID.
func (v *Vault) recryptBlob(ctx context.Context, from *crypt.Cipher, id string, src io.Reader,
	to *crypt.Cipher, newID string, ref *fileRef,
) (*fileRef, error) {
	plain := plainReader(from, id, ctxReader{ctx, src})
	defer plain.Close()
	res := *ref
	var err error
	res.Sum, res.Size, err = v.m.disk.writeBlob(func(w io.Writer) error {
		return to.EncryptStream(newID, w, plain)
	})
	if err != nil {
		return nil, err
	}
	return &res, nil
}

// recryptLocal работает как recryptBlob с файлом из хранилища.
func (v *Vault) recryptLocal(ctx context.Context, from *crypt.Cipher, id string, to *crypt.Cipher, newID string, ref *fileRef) (*fileRef, error) {
	file, err := os.Open(v.m.disk.blobPath(ref.Sum))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return v.recryptBlob(ctx, from, id, file, to, newID, ref)
}

// Delete удаляет запись локально.
func (v *Vault) Delete(ctx context.Context, id string) error {
	_, end, err := v.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	return v.update(nil, func(st *state) (bool, error) {
		e, err := st.get(id)
		if err != nil {
			return false, err
		}
		if st.Server == nil || e.Version == 0 && len(e.Sent) == 0 {
			delete(st.Records, id)
			return true, nil
		}
		e.Deleted, e.Blob = true, false
		st.Records[id] = e
		return true, nil
	})
}

// writeOut записывает файл за пределами хранилища.
func (v *Vault) writeOut(path string, write func(io.Writer) error) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if abs == v.m.disk.vaultPath() || abs == filepath.Join(v.m.disk.dir, lockFile) {
		return errors.New("нельзя перезаписать файл хранилища")
	}
	return v.m.disk.writeFile(abs, write)
}

// ExportFile расшифровывает файл записи в destPath.
func (v *Vault) ExportFile(ctx context.Context, id string, destPath string) error {
	ctx, end, err := v.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	defer v.hold()()

	v.mu.Lock()
	e, err := v.state.get(id)
	cipher := v.cipher
	v.mu.Unlock()
	switch {
	case err != nil:
		return err
	case e.Content.File == nil:
		return ErrNoFile
	case !e.Blob:
		return keeper.ErrFileMissing
	}
	file, err := os.Open(v.m.disk.blobPath(e.Content.File.Sum))
	if err != nil {
		return err
	}
	defer file.Close()
	err = v.writeOut(destPath, func(w io.Writer) error {
		return cipher.DecryptStream(id, w, ctxReader{ctx, file})
	})
	if errors.Is(err, crypt.ErrDecrypt) {
		return errBlobDamaged
	}
	return v.closeErr(err)
}

// ChangeMaster меняет мастер-пароль.
func (v *Vault) ChangeMaster(ctx context.Context, oldMaster string, newMaster string) error {
	_, end, err := v.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	for {
		v.mu.Lock()
		cipher := v.cipher
		match := subtle.ConstantTimeCompare(v.master, []byte(oldMaster)) == 1
		v.mu.Unlock()
		if !match {
			return keeper.ErrWrongMaster
		}
		wrapped, err := cipher.Wrap([]byte(newMaster), v.m.kdf)
		if err != nil {
			return err
		}
		err = v.replaceMaster(cipher, oldMaster, newMaster, wrapped)
		if !errors.Is(err, errRetry) {
			return err
		}
	}
}

func (v *Vault) replaceMaster(cipher *crypt.Cipher, oldMaster string, newMaster string, wrapped []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return ErrClosed
	}
	if cipher != v.cipher || string(v.master) != oldMaster {
		return errRetry
	}
	next := v.state.clone()
	if next.Server != nil {
		next.Server.NewKey = wrapped
	}
	if err := v.commit(next, v.cipher, wrapped); err != nil {
		return err
	}
	clear(v.master)
	v.master = []byte(newMaster)
	return nil
}

// Status возвращает текущее состояние.
func (v *Vault) Status() keeper.Status {
	v.mu.Lock()
	defer v.mu.Unlock()
	srv := v.state.Server
	if srv == nil {
		return keeper.Status{}
	}
	st := keeper.Status{
		Connected: true, Address: srv.Address, Login: srv.Login,
		Online: v.online, LastSync: srv.LastSync, Err: v.lastErr,
	}
	for _, e := range v.state.Records {
		if e.pending() {
			st.Pending++
		}
	}
	return st
}

// Close прерывает операции и закрывает хранилище.
func (v *Vault) Close() error {
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return nil
	}
	v.closed = true
	v.mu.Unlock()
	v.stop()
	v.ops.Wait()

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.remote != nil {
		_ = v.remote.Close()
		v.remote = nil
	}
	clear(v.master)
	v.cipher.Wipe()
	v.state = state{}
	return v.lock.Close()
}
