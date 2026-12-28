package vault

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"gophkeeper/internal/client/grpcclient"
	"gophkeeper/internal/client/keeper"
	"gophkeeper/internal/crypt"

	"github.com/google/uuid"
)

// maxRounds ограничивает число повторов, если записи одновременно меняет
// другое устройство. Остаток отправит следующая синхронизация.
const maxRounds = 4

// Sync отправляет локальные изменения и получает чужие.
func (v *Vault) Sync(ctx context.Context) (keeper.SyncResult, error) {
	ctx, end, err := v.begin(ctx)
	if err != nil {
		return keeper.SyncResult{}, err
	}
	defer end()
	if err := v.acquireNet(ctx); err != nil {
		return keeper.SyncResult{}, v.closeErr(err)
	}
	defer v.releaseNet()
	defer v.hold()()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	v.mu.Lock()
	if v.state.Server == nil {
		v.mu.Unlock()
		return keeper.SyncResult{}, keeper.ErrNoServer
	}
	if v.remote == nil {
		// Подключение прочитано с диска, соединения еще нет.
		if v.remote, err = v.newRemote(v.state.Server); err != nil {
			v.lastErr = err
			v.mu.Unlock()
			return keeper.SyncResult{}, err
		}
	}
	s := newSyncer(v, ctx, v.remote)
	v.stopSync = cancel
	v.mu.Unlock()

	err = v.closeErr(s.run())

	v.mu.Lock()
	defer v.mu.Unlock()
	v.stopSync = nil
	v.lastErr = err
	return s.result(), err
}

// syncer одна синхронизация. Работает в одной горутине с захваченным v.net,
// поэтому поля синхронизации записей больше никто не меняет.
type syncer struct {
	v      *Vault
	ctx    context.Context
	remote *grpcclient.Client
	cipher *crypt.Cipher

	pushed    map[string]bool
	pulled    map[string]bool
	conflicts int

	errs    map[string]error // ошибки записей, которые не мешают остальным
	skip    map[string]bool  // записи, которые нельзя отправлять
	foreign map[string]bool  // ID занят чужой записью
	keyErr  error
}

func newSyncer(v *Vault, ctx context.Context, remote *grpcclient.Client) *syncer {
	return &syncer{
		v: v, ctx: ctx, remote: remote,
		pushed: map[string]bool{}, pulled: map[string]bool{}, foreign: map[string]bool{},
	}
}

func (s *syncer) result() keeper.SyncResult {
	return keeper.SyncResult{Pushed: len(s.pushed), Pulled: len(s.pulled), Conflicts: s.conflicts}
}

func (s *syncer) recordErrors() error {
	errs := []error{s.keyErr}
	for _, id := range sortedKeys(s.errs) {
		errs = append(errs, s.errs[id])
	}
	return errors.Join(errs...)
}

// fail запоминает ошибку одной записи. Ошибки, после которых продолжать нельзя,
// возвращает.
func (s *syncer) fail(id string, name string, err error) error {
	var untrusted *keeper.UntrustedCertError
	var limited *grpcclient.TooManyAttemptsError
	switch {
	case err == nil:
		return nil
	case s.ctx.Err() != nil:
		return s.ctx.Err()
	case errors.Is(err, keeper.ErrOffline), errors.Is(err, keeper.ErrServerAuth), errors.Is(err, keeper.ErrKeyChanged),
		errors.Is(err, ErrClosed), errors.As(err, &limited), errors.As(err, &untrusted):
		return err
	}
	if name == "" {
		name = id
	}
	s.errs[id] = fmt.Errorf("запись %q: %w", name, err)
	return nil
}

func (s *syncer) run() error {
	if err := s.pushKey(); err != nil {
		return err
	}
	for round := 1; ; round++ {
		var list grpcclient.List
		err := s.call(func() (err error) {
			list, err = s.remote.List(s.ctx)
			return err
		})
		if err != nil {
			return err
		}
		again, err := s.merge(list)
		if err != nil {
			return err
		}
		pushAgain, err := s.push()
		if err != nil {
			return err
		}
		if (again || pushAgain) && round < maxRounds {
			continue
		}
		if err := s.files(list.Records); err != nil {
			return err
		}
		break
	}
	if err := s.recordErrors(); err != nil {
		return err
	}
	return s.v.update(nil, func(st *state) (bool, error) {
		st.Server.LastSync = time.Now()
		return true, nil
	})
}

// call выполняет запрос и один раз входит заново, если токен устарел.
func (s *syncer) call(fn func() error) error {
	s.v.mu.Lock()
	loggedIn := s.v.loggedIn
	s.v.mu.Unlock()
	if !loggedIn {
		if _, err := s.login(); err != nil {
			return err
		}
	}
	err := s.online(fn())
	if errors.Is(err, keeper.ErrServerAuth) {
		if _, err := s.login(); err != nil {
			return err
		}
		err = s.online(fn())
	}
	return err
}

// online обновляет признак связи по результату запроса.
func (s *syncer) online(err error) error {
	var untrusted *keeper.UntrustedCertError
	if s.ctx.Err() == nil {
		s.v.mu.Lock()
		s.v.online = !errors.Is(err, keeper.ErrOffline) && !errors.As(err, &untrusted)
		s.v.mu.Unlock()
	}
	return err
}

// login входит на сервер и проверяет, что ключ данных аккаунта прежний. Иначе
// сервер мог бы подменить аккаунт, и синхронизация удалила бы местные записи.
func (s *syncer) login() ([]byte, error) {
	v := s.v
	v.mu.Lock()
	srv := *v.state.Server
	id := v.cipher.KeyID()
	v.loggedIn = false
	wait, errLogin := time.Now().Before(v.loginAfter), v.loginErr
	v.mu.Unlock()
	if wait {
		return nil, errLogin
	}

	key, err := s.remote.Login(s.ctx, srv.Login, srv.Password)
	s.holdLogin(err)
	if s.online(err) != nil {
		return nil, err
	}
	remoteID, err := crypt.WrappedKeyID(key)
	if err != nil || !bytes.Equal(remoteID, id) {
		return nil, keeper.ErrKeyChanged
	}
	err = v.update(nil, func(st *state) (bool, error) {
		// Пока новый мастер-пароль не отправлен, чужую замену ключа обнаружит pushKey.
		if st.Server.NewKey != nil || bytes.Equal(st.Server.Key, key) {
			return false, nil
		}
		st.Server.Key = key
		return true, nil
	})
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	v.loggedIn = true
	v.mu.Unlock()
	return key, nil
}

// holdLogin откладывает следующую попытку входа, если сервер отказал.
func (s *syncer) holdLogin(err error) {
	var limited *grpcclient.TooManyAttemptsError
	pause := s.v.m.loginPause
	if errors.As(err, &limited) {
		pause = max(pause, limited.RetryAfter)
	} else if !errors.Is(err, keeper.ErrServerAuth) {
		return
	}
	s.v.mu.Lock()
	defer s.v.mu.Unlock()
	s.v.loginAfter, s.v.loginErr = time.Now().Add(pause), err
}

// pushKey отправляет ключ данных, зашифрованный новым мастер-паролем. Ошибка
// отправки не мешает синхронизации записей.
func (s *syncer) pushKey() error {
	for range 2 {
		var old, key []byte
		err := s.v.update(nil, func(st *state) (bool, error) {
			srv := st.Server
			old, key = srv.Key, srv.NewKey
			if key == nil || srv.sent(key) {
				return false, nil
			}
			srv.KeySent = append(slices.Clone(srv.KeySent), key)
			return true, nil
		})
		if err != nil || key == nil {
			return err
		}
		err = s.call(func() error { return s.remote.SetKey(s.ctx, old, key) })
		if err == nil {
			return s.confirmKey(key, true)
		}
		if !errors.Is(err, grpcclient.ErrConflict) {
			s.errs = map[string]error{}
			if err := s.fail("", "", err); err != nil {
				return err
			}
			s.keyErr = fmt.Errorf("не удалось сменить мастер-пароль аккаунта: %w", err)
			return nil
		}

		current, err := s.login()
		if err != nil {
			return err
		}
		ours := false
		err = s.v.update(nil, func(st *state) (bool, error) {
			ours = st.Server.sent(current)
			return false, nil
		})
		if err != nil {
			return err
		}
		if !ours {
			// Другое устройство сменило мастер-пароль аккаунта раньше.
			s.keyErr = keeper.ErrMasterChange
			return s.confirmKey(current, false)
		}
		// Прошлая отправка удалась, но ответ потерялся.
		if err := s.confirmKey(current, true); err != nil {
			return err
		}
	}
	return nil
}

// confirmKey запоминает ключ, который хранится на сервере. Если он наш, а
// мастер-пароль за это время сменили снова, следующий ключ остается в очереди.
func (s *syncer) confirmKey(key []byte, ours bool) error {
	return s.v.update(nil, func(st *state) (bool, error) {
		srv := st.Server
		srv.Key, srv.KeySent = key, nil
		if !ours || bytes.Equal(srv.NewKey, key) {
			srv.NewKey = nil
		}
		return true, nil
	})
}

// change запись сервера, которая отличается от известной.
type change struct {
	content content
	hash    string
	version int64
}

// replaced возвращает запись, замененную версией сервера.
func (c change) replaced(old entry) entry {
	e := newEntry(c.content, false)
	e.Rev, e.Base, e.Past = old.Rev, old.Base, old.Past
	e = e.agreed(c.version, c.hash)
	if e.Content.File != nil && old.Content.File != nil && e.Content.File.Sum == old.Content.File.Sum {
		e.Blob, e.FileVersion, e.FileSynced = old.Blob, old.FileVersion, old.FileSynced
	}
	return e
}

// merge применяет к хранилищу список записей сервера. Возвращает true, если за
// время слияния запись изменили и его нужно повторить.
func (s *syncer) merge(list grpcclient.List) (again bool, err error) {
	s.errs, s.skip = map[string]error{}, map[string]bool{}
	s.v.mu.Lock()
	s.cipher = s.v.cipher
	known := s.v.state.Records
	s.v.mu.Unlock()

	changes := map[string]change{}
	for id, rec := range list.Records {
		e := known[id]
		c, err := decodeRecord(s.cipher, id, rec.Data)
		if err == nil && rec.Version <= 0 {
			err = errors.New("сервер не сообщил версию записи")
		}
		if err != nil {
			s.skip[id] = true
			if err := s.fail(id, e.Content.Name, err); err != nil {
				return false, err
			}
			continue
		}
		// Одной версии мало: у записи, созданной заново под тем же ID, они
		// начинаются с 1.
		if hash := c.hash(); rec.Version != e.Version || hash != e.Base {
			changes[id] = change{content: c, hash: hash, version: rec.Version}
		}
	}

	// Записи, у которых нужно сохранить обе версии. true - прежний ID остается у
	// местной версии, false - у версии сервера.
	split := map[string]bool{}
	pulled := map[string]bool{}
	conflicts := 0
	err = s.v.update(s.cipher, func(st *state) (bool, error) {
		changed := false
		for id, r := range changes {
			e, ok := st.Records[id]
			last := e.lastVersion()
			adopt := func() {
				e = e.agreed(r.version, r.hash)
				if r.version <= last {
					// Сервер мог откатиться вместе с файлом, номерам верить нельзя.
					e.FileVersion, e.FileSynced = unknownFile, ""
				}
				st.Records[id] = e
				changed = true
			}
			replace := func() {
				st.Records[id] = r.replaced(e)
				pulled[id], changed = true, true
			}
			switch {
			case !ok:
				replace()
			case r.hash == e.Base || r.hash == e.Hash || slices.Contains(e.Sent, r.hash):
				// На сервере наша же версия, местные правки сделаны после нее.
				adopt()
			case r.version < last && slices.Contains(e.Past, r.hash):
				// Сервер восстановлен из старой копии: местная версия новее.
				adopt()
			case e.Deleted:
				replace()
				conflicts++
			case e.Version > 0 && e.unchanged() && r.version > last:
				replace()
			case r.content.identity() == e.Content.identity():
				adopt()
			case e.unchanged() && last > 0 && r.version > last:
				replace()
			case r.version < last:
				// Сервер откатился, но такой версии здесь не видели: возможно, это
				// новая правка другого устройства.
				split[id] = true
			default:
				split[id] = false
			}
		}
		for id, e := range st.Records {
			if _, ok := list.Records[id]; ok {
				continue
			}
			switch {
			case e.Deleted, list.Deleted[id] && e.unchanged():
				// Без отметки об удалении исчезновение записи - потеря данных
				// сервером, а не удаление.
				delete(st.Records, id)
				changed = true
				if !e.Deleted {
					pulled[id] = true
				}
			case list.Deleted[id], s.foreign[id]:
				split[id] = false
			case e.Version > 0:
				st.Records[id] = e.detached()
				changed = true
			}
		}
		return changed, nil
	})
	if err != nil {
		return false, err
	}
	for id := range pulled {
		s.pulled[id] = true
	}
	s.conflicts += conflicts

	for _, id := range sortedKeys(split) {
		var r *change
		if c, ok := changes[id]; ok {
			r = &c
		}
		retry, err := s.split(id, r, split[id])
		if err != nil {
			s.skip[id] = true
			if err := s.fail(id, s.name(id), err); err != nil {
				return false, err
			}
		}
		again = again || retry
	}
	return again, nil
}

func (s *syncer) name(id string) string {
	e, _ := s.v.entry(id)
	return e.Content.Name
}

// split разделяет запись, у которой нужно сохранить обе версии. При keepLocal
// прежний ID остается у местной версии, а версия сервера r становится новой
// записью, иначе наоборот. Если r равна nil, записи на сервере нет, и местная
// версия просто получает новый ID.
func (s *syncer) split(id string, r *change, keepLocal bool) (again bool, err error) {
	e, err := s.v.entry(id)
	if err != nil {
		return true, nil // запись успели удалить
	}
	newID := uuid.NewString()
	c, blob := e.Content, e.Blob
	if keepLocal {
		c, blob = r.content, false
	}
	if c.File != nil {
		// nil, если файла больше нигде нет
		if c.File, err = s.moveFile(id, c.File, blob, newID); err != nil {
			return false, err
		}
	}
	if r != nil {
		c.Name = fmt.Sprintf("%s (конфликт %s)", c.Name, time.Now().Format("2006-01-02 15:04"))
	}

	err = s.v.update(s.cipher, func(st *state) (bool, error) {
		cur, err := st.get(id)
		if err != nil || cur.Hash != e.Hash {
			return false, errRetry
		}
		st.Records[newID] = newEntry(c, true)
		switch {
		case keepLocal:
			cur = cur.agreed(r.version, r.hash)
			cur.FileVersion, cur.FileSynced = unknownFile, ""
			st.Records[id] = cur
		case r != nil:
			st.Records[id] = r.replaced(cur)
		default:
			delete(st.Records, id)
		}
		return true, nil
	})
	if err != nil {
		if c.File != nil {
			s.v.m.disk.removeBlob(c.File.Sum)
		}
		if errors.Is(err, errRetry) {
			return true, nil
		}
		return false, err
	}
	if r != nil {
		s.pulled[id] = true
		s.conflicts++
	}
	return false, nil
}

// moveFile шифрует файл записи для нового ID. Если файла нет на устройстве
// (blob равно false), пробует получить его с сервера.
func (s *syncer) moveFile(id string, ref *fileRef, blob bool, newID string) (*fileRef, error) {
	if !blob {
		sum, err := s.fetch(id, ref, true)
		if err != nil {
			return nil, err
		}
		if sum != ref.Sum {
			return nil, nil
		}
		defer s.v.discard(sum)
	}
	return s.v.recryptLocal(s.ctx, s.cipher, id, s.cipher, newID, ref)
}

// push отправляет измененные записи. Возвращает true, если на сервере оказалась
// другая версия и нужно снова получить список.
func (s *syncer) push() (again bool, err error) {
	type job struct {
		id string
		entry
	}
	var jobs []job
	// Отправляемое содержимое запоминается заранее: если ответ потеряется,
	// следующая синхронизация узнает в версии сервера свою.
	err = s.v.update(s.cipher, func(st *state) (bool, error) {
		marked := false
		for _, id := range sortedKeys(st.Records) {
			e := st.Records[id]
			if e.synced() || s.skip[id] {
				continue
			}
			jobs = append(jobs, job{id, e})
			if !e.Deleted && !slices.Contains(e.Sent, e.Hash) {
				e.Sent = append(slices.Clone(e.Sent), e.Hash)
				st.Records[id] = e
				marked = true
			}
		}
		return marked, nil
	})
	if err != nil {
		return false, err
	}

	for _, j := range jobs {
		if j.Deleted && j.Version == 0 {
			again = true // удалена во время слияния, дошла ли она до сервера, покажет список
			continue
		}
		var version int64
		err := s.call(func() (err error) {
			switch {
			case j.Deleted:
				err = s.remote.Delete(s.ctx, j.id, j.Version)
				if errors.Is(err, keeper.ErrNotFound) {
					err = nil
				}
			case j.Version == 0:
				version, err = s.remote.Add(s.ctx, j.id, s.cipher.EncRecord(j.id, j.Content.toProto()))
			default:
				version, err = s.remote.Edit(s.ctx, j.id, s.cipher.EncRecord(j.id, j.Content.toProto()), j.Version)
			}
			if err == nil && !j.Deleted && version <= 0 {
				err = errors.New("сервер не сообщил версию записи")
			}
			return err
		})
		if errors.Is(err, grpcclient.ErrConflict) || errors.Is(err, grpcclient.ErrExists) || errors.Is(err, keeper.ErrNotFound) {
			again = true
			s.foreign[j.id] = errors.Is(err, grpcclient.ErrExists)
		}
		if err != nil {
			if err := s.fail(j.id, j.Content.Name, err); err != nil {
				return false, err
			}
			continue
		}

		err = s.v.update(s.cipher, func(st *state) (bool, error) {
			if j.Deleted {
				delete(st.Records, j.id)
				return true, nil
			}
			// Запись могли изменить или удалить во время отправки: местное
			// содержимое не трогаем, оно останется неотправленным.
			e := st.Records[j.id]
			e = e.agreed(version, j.Hash)
			if j.Content.File == nil {
				e.FileVersion, e.FileSynced = 0, ""
			}
			st.Records[j.id] = e
			return true, nil
		})
		if err != nil {
			return false, err
		}
		s.pushed[j.id] = true
	}
	return again, nil
}

// files передает вложения в обе стороны. Верный файл определяет запись: в ней
// указан SHA-256, поэтому чужой или устаревший файл не принимается.
func (s *syncer) files(list map[string]grpcclient.Record) error {
	type job struct {
		id string
		entry
	}
	var jobs []job
	s.v.mu.Lock()
	for id, e := range s.v.state.Records {
		if e.Content.File != nil && e.synced() && !s.skip[id] {
			jobs = append(jobs, job{id, e})
		}
	}
	s.v.mu.Unlock()
	// Сначала небольшие файлы: сбой на большом не задержит остальные.
	slices.SortFunc(jobs, func(a, b job) int {
		return cmp.Or(cmp.Compare(a.Content.File.Size, b.Content.File.Size), cmp.Compare(a.id, b.id))
	})

	for _, j := range jobs {
		err := s.file(j.id, j.entry, list[j.id].FileVersion)
		if err := s.fail(j.id, j.Content.Name, err); err != nil {
			return err
		}
	}
	return nil
}

// file приводит в соответствие один файл. version - версия файла на сервере.
func (s *syncer) file(id string, e entry, version int64) error {
	ref := e.Content.File
	stored := e.FileSynced // SHA-256 файла на сервере
	if version != e.FileVersion {
		// Файл появился или сменился: узнать его можно, только получив.
		stored = ""
		if version > 0 {
			sum, err := s.fetch(id, ref, !e.Blob)
			if err != nil {
				return err
			}
			stored = sum
		}
		if err := s.setFile(id, ref, version, stored, stored == ref.Sum); err != nil {
			return err
		}
		if stored == ref.Sum && !e.Blob {
			s.pulled[id] = true
		}
	} else if !e.Blob && stored == ref.Sum {
		sum, err := s.fetch(id, ref, true)
		if err != nil {
			return err
		}
		if sum == ref.Sum {
			s.pulled[id] = true
		}
		return s.setFile(id, ref, version, sum, sum == ref.Sum)
	}
	if !e.Blob || stored == ref.Sum {
		return nil // файл на месте либо его еще не отправило другое устройство
	}
	return s.upload(id, ref)
}

// setFile запоминает, какой файл хранится на сервере.
func (s *syncer) setFile(id string, ref *fileRef, version int64, stored string, have bool) error {
	used := false
	err := s.v.update(s.cipher, func(st *state) (bool, error) {
		e, ok := st.Records[id]
		if !ok {
			return false, nil
		}
		e.FileVersion, e.FileSynced = version, stored
		if have && !e.Deleted && e.Content.File != nil && e.Content.File.Sum == ref.Sum {
			e.Blob, used = true, true
		}
		st.Records[id] = e
		return true, nil
	})
	if have && (err != nil || !used) {
		// Запись изменили во время загрузки, файл больше не нужен.
		s.v.discard(ref.Sum)
	}
	return err
}

// discard удаляет вложение, если на него нет ссылок.
func (v *Vault) discard(sum string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.state.blobs()[sum] {
		v.m.disk.removeBlob(sum)
	}
}

var errOtherFile = errors.New("на сервере другой файл")

// limitWriter прерывает загрузку, если файл больше ожидаемого.
type limitWriter struct {
	w    io.Writer
	left int64
}

func (l *limitWriter) Write(p []byte) (int, error) {
	l.left -= int64(len(p))
	if l.left < 0 {
		return 0, errOtherFile
	}
	return l.w.Write(p)
}

// fetch получает файл записи с сервера и возвращает его SHA-256. Если файл не
// тот, который ожидается, или его нет, возвращает другое значение. При keep
// верный файл сохраняется в хранилище.
func (s *syncer) fetch(id string, ref *fileRef, keep bool) (sum string, err error) {
	download := func(w io.Writer) error {
		return s.remote.Download(s.ctx, id, &limitWriter{w: w, left: ref.Size})
	}
	err = s.call(func() (err error) {
		if keep {
			sum, _, err = s.v.m.disk.writeBlob(download)
			return err
		}
		m := newMeter()
		err = download(m)
		sum = m.sum()
		return err
	})
	if errors.Is(err, errOtherFile) || errors.Is(err, keeper.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if keep && sum != ref.Sum {
		s.v.m.disk.removeBlob(sum)
	}
	return sum, nil
}

func (s *syncer) upload(id string, ref *fileRef) error {
	v := s.v
	v.mu.Lock()
	rejected, ok := v.rejected[ref.Sum]
	v.mu.Unlock()
	errLarge := fmt.Errorf("файл %q слишком большой для сервера: %w", ref.Name, grpcclient.ErrTooLarge)
	if ok && time.Since(rejected) < v.m.tooLargePause {
		return errLarge
	}
	var version int64
	err := s.call(func() error {
		file, err := os.Open(v.m.disk.blobPath(ref.Sum))
		if err != nil {
			return err
		}
		defer file.Close()
		version, err = s.remote.Upload(s.ctx, id, &checkedReader{src: file, want: ref.Sum, meter: newMeter()})
		return err
	})
	if errors.Is(err, grpcclient.ErrTooLarge) {
		v.mu.Lock()
		v.rejected[ref.Sum] = time.Now()
		v.mu.Unlock()
		return errLarge
	}
	if err != nil {
		return err
	}
	s.pushed[id] = true
	return s.setFile(id, ref, version, ref.Sum, false)
}
