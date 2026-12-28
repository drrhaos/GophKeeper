package vault

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"gophkeeper/internal/client/grpcclient"
	"gophkeeper/internal/client/keeper"
	"gophkeeper/internal/crypt"
)

func (v *Vault) newRemote(srv *server) (*grpcclient.Client, error) {
	return grpcclient.New(grpcclient.Config{
		Address: srv.Address, CA: srv.CA, Fingerprint: srv.Fingerprint, Timeouts: v.m.timeouts,
	})
}

// newServer проверяет параметры подключения.
func newServer(cfg keeper.ServerConfig) (*server, error) {
	srv := &server{Address: strings.TrimSpace(cfg.Address), Login: strings.TrimSpace(cfg.Login), Password: cfg.Password}
	if srv.Login == "" || srv.Password == "" {
		return nil, errors.New("логин и пароль сервера не могут быть пустыми")
	}
	var err error
	if srv.Fingerprint, err = grpcclient.ParseFingerprint(cfg.Fingerprint); err != nil {
		return nil, err
	}
	if cfg.CAFile != "" {
		if srv.CA, err = os.ReadFile(cfg.CAFile); err != nil {
			return nil, fmt.Errorf("не удалось прочитать файл CA: %w", err)
		}
		if err := grpcclient.CheckCA(srv.CA); err != nil {
			return nil, err
		}
	}
	return srv, nil
}

// Connect входит на сервер и объединяет локальные записи с записями аккаунта.
func (v *Vault) Connect(ctx context.Context, cfg keeper.ServerConfig) error {
	ctx, end, err := v.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	return v.closeErr(v.connect(ctx, cfg))
}

func (v *Vault) connect(ctx context.Context, cfg keeper.ServerConfig) error {
	srv, err := newServer(cfg)
	if err != nil {
		return err
	}
	if err := v.acquireNet(ctx); err != nil {
		return err
	}
	defer v.releaseNet()
	defer v.hold()()

	v.mu.Lock()
	// Если при прежнем подключении к этому серверу сохранен отпечаток, о его
	// смене нужно предупредить, даже когда новый отпечаток не передан.
	if old := v.state.Server; old != nil && old.Address == srv.Address && srv.Fingerprint == "" && len(srv.CA) == 0 {
		srv.Fingerprint = old.Fingerprint
		srv.CA = old.CA
	}
	v.mu.Unlock()

	remote, err := v.newRemote(srv)
	if err != nil {
		return err
	}
	adopted := false
	defer func() {
		if !adopted {
			_ = remote.Close()
		}
	}()

	accountCipher, err := v.logIn(ctx, remote, srv, cfg)
	if err != nil {
		return err
	}
	var list grpcclient.List
	if !cfg.Register { // у нового аккаунта записей нет
		if list, err = remote.List(ctx); err != nil {
			return err
		}
	}

	link := &linker{v: v, ctx: ctx, srv: srv, register: cfg.Register, cipher: accountCipher, list: list,
		blobs: map[string]*fileRef{}}
	link.decode()
	for {
		err := link.try(remote)
		if err == nil {
			break
		}
		if !errors.Is(err, errRetry) {
			link.cleanup(nil)
			return err
		}
	}
	adopted = true
	link.cleanup(v.usedBlobs())

	// Подключение сохранено. Записи аккаунта появляются сразу, а неудача здесь
	// ничего не портит: слияние повторит следующая синхронизация.
	s := newSyncer(v, ctx, remote)
	_, err = s.merge(list)
	if err == nil {
		err = s.recordErrors()
	}
	v.mu.Lock()
	v.lastErr = v.closeErr(err)
	v.mu.Unlock()
	return nil
}

func (v *Vault) usedBlobs() map[string]bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.state.blobs()
}

// localWrapped шифрует текущий ключ данных местным мастер-паролем для сервера.
func (v *Vault) localWrapped() ([]byte, error) {
	v.mu.Lock()
	cipher, master := v.cipher, bytes.Clone(v.master)
	v.mu.Unlock()
	defer clear(master)
	return cipher.Wrap(master, v.m.kdf)
}

// logIn входит или регистрируется и возвращает шифр аккаунта. Ключ, хранящийся
// на сервере, записывает в srv.Key. Если ключ данных аккаунта совпадает с
// местным, возвращает nil.
func (v *Vault) logIn(ctx context.Context, remote *grpcclient.Client, srv *server, cfg keeper.ServerConfig) (*crypt.Cipher, error) {
	if cfg.Register {
		wrapped, err := v.localWrapped()
		if err != nil {
			return nil, err
		}
		srv.Key = wrapped
		return nil, remote.Register(ctx, srv.Login, srv.Password, wrapped)
	}

	key, err := remote.Login(ctx, srv.Login, srv.Password)
	if err != nil {
		return nil, err
	}
	if len(key) == 0 {
		// Аккаунт создан администратором или через REST: ключ задает первое устройство.
		wrapped, err := v.localWrapped()
		if err != nil {
			return nil, err
		}
		err = remote.SetKey(ctx, nil, wrapped)
		if err == nil {
			srv.Key = wrapped
			return nil, nil
		}
		if !errors.Is(err, grpcclient.ErrConflict) {
			return nil, err
		}
		// Другое устройство успело раньше.
		if key, err = remote.Login(ctx, srv.Login, srv.Password); err != nil {
			return nil, err
		}
	}
	srv.Key = key

	id, err := crypt.WrappedKeyID(key)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	same := bytes.Equal(id, v.cipher.KeyID())
	master := bytes.Clone(v.master)
	v.mu.Unlock()
	defer clear(master)
	if same {
		// Используется уже известный ключ, а не присланный, поэтому мастер-пароль
		// аккаунта не нужен.
		return nil, nil
	}
	if cfg.AccountMaster != "" {
		master = []byte(cfg.AccountMaster)
	}
	cipher, err := crypt.Unwrap(key, master)
	if errors.Is(err, crypt.ErrDecrypt) {
		return nil, keeper.ErrAccountMaster
	}
	return cipher, err
}

// linker готовит состояние хранилища для нового подключения. Изменения
// записываются одним действием, до этого хранилище не меняется.
type linker struct {
	v        *Vault
	ctx      context.Context
	srv      *server
	register bool
	cipher   *crypt.Cipher // шифр аккаунта, nil если ключ данных прежний
	list     grpcclient.List
	remote   map[string]content
	versions map[string]int64
	blobs    map[string]*fileRef // перешифрованные вложения по "исходный SHA-256/новый ID"
}

func (l *linker) decode() {
	cipher := l.cipher
	if cipher == nil {
		cipher = l.v.currentCipher()
	}
	l.remote, l.versions = map[string]content{}, map[string]int64{}
	for id, rec := range l.list.Records {
		// О нечитаемых записях сообщит слияние.
		if c, err := decodeRecord(cipher, id, rec.Data); err == nil && rec.Version > 0 {
			l.remote[id], l.versions[id] = c, rec.Version
		}
	}
}

// try готовит и записывает новое состояние. errRetry означает, что за это время
// хранилище изменилось; готовые вложения при повторе используются снова.
func (l *linker) try(remote *grpcclient.Client) error {
	v := l.v
	v.mu.Lock()
	cur, gen, oldCipher, wrapped := v.state, v.gen, v.cipher, v.wrapped
	master := bytes.Clone(v.master)
	v.mu.Unlock()
	defer clear(master)

	next := cur.clone()
	srv := *l.srv
	next.Server = &srv
	next.Account = srv.account()
	cipher := oldCipher
	if l.cipher != nil {
		cipher = l.cipher
		var err error
		if wrapped, err = cipher.Wrap(master, v.m.kdf); err != nil {
			return err
		}
	}

	old := cur.Server
	if l.cipher == nil && old != nil && !bytes.Equal(old.NewKey, srv.Key) &&
		(bytes.Equal(old.Key, srv.Key) || old.sent(srv.Key)) {
		// Новый мастер-пароль еще не отправлен.
		srv.NewKey, srv.KeySent = old.NewKey, old.KeySent
	}
	if l.cipher == nil && !l.register && old != nil && old.Address == srv.Address && old.Login == srv.Login &&
		sameKeyID(old.Key, srv.Key) {
		// Тот же аккаунт: изменились только пароль или сертификат.
		srv.LastSync = old.LastSync
	} else if err := l.relink(cur, next, oldCipher, cipher); err != nil {
		return err
	}

	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closed {
		return ErrClosed
	}
	if err := l.ctx.Err(); err != nil {
		return err
	}
	if gen != v.gen {
		return errRetry
	}
	if err := v.commit(next, cipher, wrapped); err != nil {
		return err
	}
	if v.remote != nil {
		_ = v.remote.Close()
	}
	v.remote, v.loggedIn, v.online, v.lastErr = remote, true, true, nil
	v.loginAfter, v.loginErr = time.Time{}, nil
	clear(v.rejected)
	return nil
}

func sameKeyID(a []byte, b []byte) bool {
	idA, errA := crypt.WrappedKeyID(a)
	idB, errB := crypt.WrappedKeyID(b)
	return errA == nil && errB == nil && bytes.Equal(idA, idB)
}

// relink готовит записи к работе с другим аккаунтом: забывает версии прежнего
// сервера, переводит вложения на ключ аккаунта и сопоставляет одинаковые записи.
func (l *linker) relink(cur state, next state, from *crypt.Cipher, to *crypt.Cipher) error {
	// Записи сервера, которых нет в хранилище под тем же ID.
	free := map[string][]string{}
	for _, id := range sortedKeys(l.remote) {
		if _, ok := cur.Records[id]; !ok {
			key := l.remote[id].identity()
			free[key] = append(free[key], id)
		}
	}
	for _, id := range sortedKeys(cur.Records) {
		e := cur.Records[id].detached()
		if cur.Account != next.Server.account() {
			e = e.forgotten()
		}
		delete(next.Records, id)
		if e.Deleted {
			continue
		}
		newID, twin := id, false
		if _, ok := l.versions[id]; !ok {
			if ids := free[e.Content.identity()]; len(ids) > 0 {
				newID, twin = ids[0], true
				free[e.Content.identity()] = ids[1:]
			}
		}
		if (newID != id || from != to) && e.Blob {
			ref, err := l.recrypt(from, id, to, newID, e.Content.File)
			if err != nil {
				return fmt.Errorf("запись %q: %w", e.Content.Name, err)
			}
			unchanged := e.unchanged()
			e.Content.File = ref
			e.Hash = e.Content.hash()
			if unchanged {
				e.Base = e.Hash
			}
		}
		if twin {
			// Если у записи есть файл, ссылки на него отличаются, и запись будет
			// отправлена вместе с местным файлом: он точно существует.
			remote := l.remote[newID]
			if remote.File != nil && !e.Blob {
				e = newEntry(remote, false)
			}
			e = e.agreed(l.versions[newID], remote.hash())
		}
		next.Records[newID] = e
	}
	return nil
}

func (l *linker) recrypt(from *crypt.Cipher, id string, to *crypt.Cipher, newID string, ref *fileRef) (*fileRef, error) {
	key := ref.Sum + "/" + newID
	if done, ok := l.blobs[key]; ok {
		return done, nil
	}
	done, err := l.v.recryptLocal(l.ctx, from, id, to, newID, ref)
	if err == nil {
		l.blobs[key] = done
	}
	return done, err
}

// cleanup удаляет подготовленные вложения, которые не понадобились.
func (l *linker) cleanup(used map[string]bool) {
	for _, ref := range l.blobs {
		if !used[ref.Sum] {
			l.v.m.disk.removeBlob(ref.Sum)
		}
	}
}

// Disconnect забывает сервер.
func (v *Vault) Disconnect(ctx context.Context) error {
	ctx, end, err := v.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	v.mu.Lock()
	if v.stopSync != nil {
		v.stopSync()
	}
	v.mu.Unlock()
	if err := v.acquireNet(ctx); err != nil {
		return v.closeErr(err)
	}
	defer v.releaseNet()

	err = v.update(nil, func(st *state) (bool, error) {
		if st.Server == nil {
			return false, nil
		}
		st.Server = nil
		for id, e := range st.Records {
			if e.Deleted {
				delete(st.Records, id)
				continue
			}
			st.Records[id] = e.detached()
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.remote != nil {
		_ = v.remote.Close()
	}
	v.remote, v.loggedIn, v.online, v.lastErr = nil, false, false, nil
	return nil
}
