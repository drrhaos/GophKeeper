package vault

import (
	"os"
	"path/filepath"
	"testing"

	"gophkeeper/internal/client/fakeserver"
	"gophkeeper/internal/client/keeper"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func serverConfig(v *Vault) keeper.ServerConfig {
	srv := v.state.Server
	return keeper.ServerConfig{Address: srv.Address, Login: srv.Login, Password: srv.Password, Fingerprint: srv.Fingerprint}
}

// Сервер восстановлен из старой копии: правки, новые записи и файлы возвращаются
// с устройств под прежними ID и без лишних копий.
func TestServerRestoredFromOldBackup(t *testing.T) {
	server, a, b := devices(t)
	doc := saveFile(t, a, keeper.Record{Name: "doc", Password: "v1"}, "f", "one")
	same := saveFile(t, a, keeper.Record{Name: "same"}, "f", "same")
	syncOK(t, a)
	syncOK(t, b)
	restore := server.Snapshot()

	doc.Password = "v2"
	doc = saveFile(t, a, doc, "f", "two")
	added := saveFile(t, a, keeper.Record{Name: "new"}, "f", "new")
	syncOK(t, a)
	syncOK(t, b)

	check := func(v *Vault) {
		t.Helper()
		require.Equal(t, []string{"doc", "new", "same"}, names(v))
		assert.Equal(t, "v2", byName(t, v, "doc").Password)
		assert.Equal(t, "two", export(t, v, doc.ID))
		assert.Equal(t, "new", export(t, v, added.ID))
		assert.Equal(t, "same", export(t, v, same.ID))
		assert.Zero(t, v.Status().Pending)
	}
	// Копию возвращают дважды, устройства приходят в разном порядке.
	for _, order := range [][]*Vault{{a, b}, {b, a}} {
		restore()
		for range 2 {
			for _, v := range order {
				assert.Zero(t, syncOK(t, v).Conflicts)
				check(v)
			}
		}
		assert.Zero(t, syncOK(t, a))
		fresh := device(t, serverConfig(a))
		syncOK(t, fresh)
		check(fresh)
	}
}

// Оба устройства одновременно возвращают потерянную запись.
func TestLostRecordReturnedByBothDevices(t *testing.T) {
	server, a, b := devices(t)
	restore := server.Snapshot()
	rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f", "text")
	syncOK(t, a)
	syncOK(t, b)
	restore()
	server.Before(once("AddField", func() error {
		_, err := b.Sync(bg)
		return err
	}))
	assert.Zero(t, syncOK(t, a).Conflicts)
	syncOK(t, b)
	for _, v := range []*Vault{a, b} {
		require.Len(t, v.List(), 1)
		assert.Equal(t, rec.ID, v.List()[0].ID)
		assert.Equal(t, "text", export(t, v, rec.ID))
		assert.Zero(t, v.Status().Pending)
	}
}

// Неотправленные правки и удаления переживают откат сервера.
func TestRollbackWithPendingChanges(t *testing.T) {
	server, a, _ := devices(t)
	one := save(t, a, keeper.Record{Name: "one", Login: "1"})
	two := save(t, a, keeper.Record{Name: "two", Login: "1"})
	syncOK(t, a)
	restore := server.Snapshot()
	one.Login, two.Login = "2", "2"
	one, two = save(t, a, one), save(t, a, two)
	three := save(t, a, keeper.Record{Name: "three", Login: "1"})
	syncOK(t, a)
	one.Login, three.Login = "3", "3"
	save(t, a, one)
	save(t, a, three)
	require.NoError(t, a.Delete(bg, two.ID))
	restore()
	assert.Zero(t, syncOK(t, a).Conflicts)
	require.Equal(t, []string{"one", "three"}, names(a))
	for _, rec := range a.List() {
		assert.Equal(t, "3", rec.Login)
	}
	server.Records("user", func(records map[string]*fakeserver.Record) { assert.Len(t, records, 2) })
}

// После отката запись успело изменить другое устройство: сохраняются обе версии.
func TestRollbackAndForeignEdit(t *testing.T) {
	for _, edits := range []int{1, 2} { // версия на сервере меньше местной и равна ей
		server, a, b := devices(t)
		rec := saveFile(t, a, keeper.Record{Name: "doc", Login: "1"}, "f", "one")
		syncOK(t, a)
		syncOK(t, b)
		restore := server.Snapshot()
		for _, login := range []string{"2", "3"} {
			rec.Login = login
			rec = saveFile(t, a, rec, "f", "file "+login)
			syncOK(t, a)
		}
		restore()
		old := byName(t, b, "doc")
		for _, login := range []string{"b1", "b2"}[:edits] {
			old.Login = login
			old = saveFile(t, b, old, "f", "file "+login)
			syncOK(t, b)
		}
		want := old.Login

		assert.Equal(t, 1, syncOK(t, a).Conflicts)
		syncOK(t, b)
		syncOK(t, a)
		for _, v := range []*Vault{a, b} {
			logins := []string{}
			for _, r := range v.List() {
				logins = append(logins, r.Login)
				assert.Equal(t, "file "+r.Login, export(t, v, r.ID))
			}
			assert.ElementsMatch(t, []string{"3", want}, logins)
		}
		if edits == 1 {
			assert.Equal(t, "3", byName(t, b, "doc").Login, "прежний ID остается у более новой местной версии")
		}
	}
}

// Устройство отключали, а сервер за это время откатился.
func TestRollbackWhileDisconnected(t *testing.T) {
	server, a, _ := devices(t)
	rec := save(t, a, keeper.Record{Name: "doc", Login: "1"})
	syncOK(t, a)
	restore := server.Snapshot()
	rec.Login = "2"
	save(t, a, rec)
	save(t, a, keeper.Record{Name: "new"})
	syncOK(t, a)
	cfg := serverConfig(a)
	require.NoError(t, a.Disconnect(bg))
	restore()
	require.NoError(t, a.Connect(bg, cfg))
	assert.Zero(t, syncOK(t, a).Conflicts)
	require.Equal(t, []string{"doc", "new"}, names(a))
	assert.Equal(t, "2", byName(t, a, "doc").Login)
}

func TestReconnectRemovesDeletedElsewhere(t *testing.T) {
	_, a, b := devices(t)
	rec := save(t, a, keeper.Record{Name: "doc"})
	save(t, a, keeper.Record{Name: "kept"})
	syncOK(t, a)
	syncOK(t, b)
	cfg := serverConfig(a)
	require.NoError(t, a.Disconnect(bg))
	require.NoError(t, b.Delete(bg, rec.ID))
	syncOK(t, b)
	require.NoError(t, a.Connect(bg, cfg))
	syncOK(t, a)
	assert.Equal(t, []string{"kept"}, names(a))
}

// Форма открыта, а синхронизация заменила или удалила запись.
func TestSaveAfterPull(t *testing.T) {
	_, a, b := devices(t)
	saveFile(t, a, keeper.Record{Name: "doc"}, "f", "one")
	syncOK(t, a)
	syncOK(t, b)
	form := byName(t, b, "doc")
	saveFile(t, a, byName(t, a, "doc"), "f", "two")
	syncOK(t, a)
	syncOK(t, b)
	form.Login = "form"
	_, err := b.Save(bg, form, "")
	require.ErrorIs(t, err, keeper.ErrChanged)
	assert.Equal(t, "two", export(t, b, form.ID))

	form = byName(t, b, "doc")
	require.NoError(t, a.Delete(bg, form.ID))
	syncOK(t, a)
	syncOK(t, b)
	_, err = b.Save(bg, form, "")
	require.ErrorIs(t, err, keeper.ErrNotFound)
}

func TestBackupWithMissingFile(t *testing.T) {
	server, a, b := devices(t)
	saveFile(t, a, keeper.Record{Name: "doc"}, "f", "text")
	syncOK(t, a)
	server.Before(func(method string) error {
		if method == "Download" {
			return errLost
		}
		return nil
	})
	_, err := b.Sync(bg)
	require.ErrorIs(t, err, keeper.ErrOffline)

	dir := t.TempDir()
	path := filepath.Join(dir, "backup")
	err = b.Backup(bg, path)
	require.ErrorIs(t, err, keeper.ErrFileMissing)
	assert.ErrorContains(t, err, `"doc"`)
	assert.ErrorContains(t, err, "синхронизацию")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries)
	server.Before(nil)
	syncOK(t, b)
	require.NoError(t, b.Backup(bg, path))
}
