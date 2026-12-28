package vault

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gophkeeper/internal/client/fakeserver"
	"gophkeeper/internal/client/grpcclient"
	"gophkeeper/internal/client/keeper"
	"gophkeeper/internal/crypt"
	"gophkeeper/pkg/proto"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var errLost = status.Error(codes.Unavailable, "lost")

// startServer запускает сервер и возвращает параметры подключения к нему.
func startServer(t *testing.T) (*fakeserver.Server, keeper.ServerConfig) {
	t.Helper()
	server := fakeserver.Start(t, fakeserver.NewCert(t, fakeserver.CertOptions{}))
	cfg := keeper.ServerConfig{Address: server.Address, Login: "user", Password: "pass"}
	cfg.Fingerprint = certOf(t, cfg)
	return server, cfg
}

// certOf узнает отпечаток так же, как интерфейс: по отказу в подключении.
func certOf(t *testing.T, cfg keeper.ServerConfig) string {
	t.Helper()
	client, err := grpcclient.New(grpcclient.Config{Address: cfg.Address})
	require.NoError(t, err)
	defer client.Close()
	_, err = client.Login(bg, "", "")
	var untrusted *keeper.UntrustedCertError
	require.ErrorAs(t, err, &untrusted)
	return untrusted.Fingerprint
}

// device создает устройство и подключает его к серверу.
func device(t *testing.T, cfg keeper.ServerConfig) *Vault {
	t.Helper()
	v := create(t, newManager(t.TempDir()), "m")
	require.NoError(t, v.Connect(bg, cfg))
	return v
}

// devices создает два синхронизированных устройства одного пользователя.
func devices(t *testing.T) (*fakeserver.Server, *Vault, *Vault) {
	t.Helper()
	server, cfg := startServer(t)
	server.AddUser("user", "pass")
	return server, device(t, cfg), device(t, cfg)
}

func syncOK(t *testing.T, v *Vault) keeper.SyncResult {
	t.Helper()
	res, err := v.Sync(bg)
	require.NoError(t, err)
	st := v.Status()
	assert.True(t, st.Online)
	assert.NoError(t, st.Err)
	assert.WithinDuration(t, time.Now(), st.LastSync, time.Minute)
	checkBlobs(t, v)
	return res
}

// once вызывает fn при первом вызове метода.
func once(method string, fn func() error) func(string) error {
	var mu sync.Mutex
	done := false
	return func(m string) error {
		mu.Lock()
		run := m == method && !done
		done = done || run
		mu.Unlock()
		if run {
			return fn()
		}
		return nil
	}
}

func TestTwoDevices(t *testing.T) {
	server, a, b := devices(t)
	rec := saveFile(t, a, keeper.Record{Name: "doc", Password: "1"}, "f.txt", "text")
	assert.True(t, rec.Pending)
	assert.Equal(t, 1, a.Status().Pending)
	assert.Equal(t, keeper.SyncResult{Pushed: 1}, syncOK(t, a))
	assert.Zero(t, a.Status().Pending)
	assert.Equal(t, keeper.SyncResult{Pulled: 1}, syncOK(t, b))

	// Файл уже на втором устройстве и доступен без связи.
	server.Stop()
	assert.Equal(t, "text", export(t, b, rec.ID))
	b = reopen(t, b, "m")
	got := byName(t, b, "doc")
	assert.Equal(t, "f.txt", got.FileName)
	assert.False(t, got.Pending)
	got.Password = "2"
	saveFile(t, b, got, "g.txt", "other")
	_, err := b.Sync(bg)
	assert.ErrorIs(t, err, keeper.ErrOffline)
	st := b.Status()
	assert.False(t, st.Online)
	assert.ErrorIs(t, st.Err, keeper.ErrOffline)
	assert.Equal(t, 1, st.Pending)
}

func TestEditAndDelete(t *testing.T) {
	server, a, b := devices(t)
	rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f.txt", "one")
	syncOK(t, a)
	syncOK(t, b)

	uploads := server.Calls("Upload")
	edited := byName(t, b, "doc")
	edited.Login = "new"
	save(t, b, edited)
	syncOK(t, b)
	syncOK(t, a)
	assert.Equal(t, "new", byName(t, a, "doc").Login)
	assert.Equal(t, "one", export(t, a, rec.ID))
	assert.Equal(t, uploads, server.Calls("Upload"), "файл не менялся")

	saveFile(t, a, byName(t, a, "doc"), "g.txt", "two")
	syncOK(t, a)
	syncOK(t, b)
	assert.Equal(t, "two", export(t, b, rec.ID))

	detached := byName(t, b, "doc")
	detached.FileName = ""
	save(t, b, detached)
	syncOK(t, b)
	syncOK(t, a)
	assert.Empty(t, byName(t, a, "doc").FileName)
	saveFile(t, a, byName(t, a, "doc"), "h.txt", "three")
	syncOK(t, a)
	syncOK(t, b)
	assert.Equal(t, "three", export(t, b, rec.ID))

	require.NoError(t, a.Delete(bg, rec.ID))
	assert.Empty(t, a.List())
	assert.Equal(t, 1, a.Status().Pending)
	syncOK(t, a)
	assert.Equal(t, 1, syncOK(t, b).Pulled)
	assert.Empty(t, b.List())
	server.Records("user", func(records map[string]*fakeserver.Record) { assert.Empty(t, records) })

	idle := server.Calls("ListFields")
	syncOK(t, a)
	assert.Equal(t, idle+1, server.Calls("ListFields"))
}

func TestNeverPushedIsNeverSent(t *testing.T) {
	server, a, _ := devices(t)
	rec := save(t, a, keeper.Record{Name: "x"})
	require.NoError(t, a.Delete(bg, rec.ID))
	assert.Zero(t, a.Status().Pending)
	syncOK(t, a)
	assert.Zero(t, server.Calls("AddField"))
	assert.Zero(t, server.Calls("DelField"))
}

func TestConflictKeepsBoth(t *testing.T) {
	_, a, b := devices(t)
	rec := saveFile(t, a, keeper.Record{Name: "doc", Password: "0"}, "f", "base")
	syncOK(t, a)
	syncOK(t, b)
	ra, rb := byName(t, a, "doc"), byName(t, b, "doc")
	ra.Password, rb.Password = "A", "B"
	saveFile(t, a, ra, "a", "file A")
	saveFile(t, b, rb, "b", "file B")
	syncOK(t, a)
	res := syncOK(t, b)
	assert.Equal(t, 1, res.Conflicts)
	syncOK(t, a)

	for _, v := range []*Vault{a, b} {
		list := v.List()
		require.Len(t, list, 2)
		assert.Equal(t, rec.ID, list[0].ID)
		assert.Equal(t, "A", list[0].Password)
		assert.Equal(t, "file A", export(t, v, rec.ID))
		assert.Regexp(t, `^doc \(конфликт \d{4}-\d\d-\d\d \d\d:\d\d\)$`, list[1].Name)
		assert.Equal(t, "B", list[1].Password)
		assert.Equal(t, "file B", export(t, v, list[1].ID))
	}
	assert.Zero(t, syncOK(t, b))
}

// Другое устройство изменило запись между получением списка и отправкой.
func TestConflictDuringPush(t *testing.T) {
	server, a, b := devices(t)
	save(t, a, keeper.Record{Name: "doc"})
	syncOK(t, a)
	syncOK(t, b)
	rb := byName(t, b, "doc")
	rb.Login = "B"
	save(t, b, rb)
	ra := byName(t, a, "doc")
	ra.Login = "A"
	save(t, a, ra)
	server.Before(once("EditField", func() error {
		_, err := b.Sync(bg)
		return err
	}))
	assert.Equal(t, 1, syncOK(t, a).Conflicts)
	assert.Len(t, a.List(), 2)
	assert.Equal(t, "B", byName(t, a, "doc").Login)
}

func TestSameEditIsNotConflict(t *testing.T) {
	_, a, b := devices(t)
	save(t, a, keeper.Record{Name: "doc"})
	syncOK(t, a)
	syncOK(t, b)
	for _, v := range []*Vault{a, b} {
		rec := byName(t, v, "doc")
		rec.Login = "same"
		saveFile(t, v, rec, "f", "same file")
	}
	syncOK(t, a)
	assert.Zero(t, syncOK(t, b).Conflicts)
	syncOK(t, a)
	for _, v := range []*Vault{a, b} {
		require.Len(t, v.List(), 1)
		assert.Equal(t, "same file", export(t, v, v.List()[0].ID))
		assert.Zero(t, syncOK(t, v))
	}
}

func TestEditOfDeletedRecord(t *testing.T) {
	_, a, b := devices(t)
	rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f", "text")
	syncOK(t, a)
	syncOK(t, b)
	require.NoError(t, a.Delete(bg, rec.ID))
	syncOK(t, a)
	rb := byName(t, b, "doc")
	rb.Login = "edited"
	save(t, b, rb)
	syncOK(t, b)
	syncOK(t, a)
	for _, v := range []*Vault{a, b} {
		require.Len(t, v.List(), 1)
		got := v.List()[0]
		assert.Equal(t, "edited", got.Login)
		assert.NotEqual(t, rec.ID, got.ID)
		assert.Equal(t, "text", export(t, v, got.ID))
	}
}

func TestDeleteOfChangedRecord(t *testing.T) {
	_, a, b := devices(t)
	rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f", "text")
	syncOK(t, a)
	syncOK(t, b)
	ra := byName(t, a, "doc")
	ra.Login = "edited"
	save(t, a, ra)
	syncOK(t, a)
	require.NoError(t, b.Delete(bg, rec.ID))
	assert.Equal(t, 1, syncOK(t, b).Conflicts)
	assert.Equal(t, "edited", byName(t, b, "doc").Login)
	assert.Equal(t, "text", export(t, b, rec.ID))
}

// Ответ на каждый вид запроса теряется после того, как сервер его выполнил.
func TestLostResponses(t *testing.T) {
	for _, method := range []string{"AddField", "EditField", "DelField", "Upload"} {
		for _, edit := range []bool{false, true} {
			t.Run(fmt.Sprint(method, edit), func(t *testing.T) {
				server, a, b := devices(t)
				rec := save(t, a, keeper.Record{Name: "doc"})
				switch method {
				case "EditField":
					syncOK(t, a)
					rec.Login = "1"
					save(t, a, rec)
				case "DelField":
					syncOK(t, a)
					require.NoError(t, a.Delete(bg, rec.ID))
				case "Upload":
					saveFile(t, a, rec, "f", "text")
				}
				server.After(once(method, func() error { return errLost }))
				_, err := a.Sync(bg)
				require.ErrorIs(t, err, keeper.ErrOffline)
				a = reopen(t, a, "m")

				want := 1
				if method == "DelField" {
					want = 0
				} else if edit {
					got := byName(t, a, "doc")
					got.Password = "later"
					save(t, a, got)
				}
				res := syncOK(t, a)
				assert.Zero(t, res.Conflicts)
				syncOK(t, b)
				for _, v := range []*Vault{a, b} {
					require.Len(t, v.List(), want)
					if want > 0 {
						assert.Equal(t, edit, v.List()[0].Password == "later")
						if method == "Upload" {
							assert.Equal(t, "text", export(t, v, rec.ID))
						}
					}
				}
			})
		}
	}
}

func TestDeleteAfterLostAdd(t *testing.T) {
	server, a, _ := devices(t)
	rec := save(t, a, keeper.Record{Name: "doc"})
	server.After(once("AddField", func() error { return errLost }))
	_, err := a.Sync(bg)
	require.Error(t, err)
	require.NoError(t, a.Delete(bg, rec.ID))
	syncOK(t, a)
	server.Records("user", func(records map[string]*fakeserver.Record) { assert.Empty(t, records) })
	assert.Empty(t, a.state.Records)
}

// Правка и удаление во время отправки не теряются, а Save не ждет сеть.
func TestLocalChangesDuringPush(t *testing.T) {
	server, a, b := devices(t)
	one := save(t, a, keeper.Record{Name: "1"})
	two := save(t, a, keeper.Record{Name: "2"})
	entered, leave := make(chan struct{}), make(chan struct{})
	server.Before(once("AddField", func() error {
		close(entered)
		<-leave
		return nil
	}))
	done := make(chan error, 1)
	go func() {
		_, err := a.Sync(bg)
		done <- err
	}()
	<-entered
	start := time.Now()
	one.Login = "edited"
	save(t, a, one)
	require.NoError(t, a.Delete(bg, two.ID))
	save(t, a, keeper.Record{Name: "3"})
	assert.Equal(t, []string{"1", "3"}, names(a))
	a.Status()
	assert.Less(t, time.Since(start), 2*time.Second)
	close(leave)
	require.NoError(t, <-done)
	assert.Positive(t, a.Status().Pending)
	assert.Zero(t, syncOK(t, a).Conflicts)
	syncOK(t, b)
	assert.Equal(t, []string{"1", "3"}, names(b))
	assert.Equal(t, "edited", byName(t, b, "1").Login)
}

func TestConcurrentSaveAndSync(t *testing.T) {
	_, a, b := devices(t)
	source := tempFile(t, "f", "text")
	var wg sync.WaitGroup
	for i, v := range []*Vault{a, b} {
		wg.Go(func() {
			for j := range 10 {
				rec, err := v.Save(bg, keeper.Record{Name: fmt.Sprintf("%d-%d", i, j)}, source)
				if assert.NoError(t, err) {
					rec.Login = "edited"
					_, err = v.Save(bg, rec, "")
					assert.NoError(t, err)
				}
			}
		})
		for range 2 {
			wg.Go(func() {
				for range 4 {
					_, err := v.Sync(bg)
					assert.NoError(t, err)
				}
			})
		}
	}
	wg.Wait()
	syncOK(t, a)
	syncOK(t, b)
	syncOK(t, a)
	assert.Len(t, a.List(), 20)
	assert.Equal(t, names(a), names(b))
	for _, rec := range b.List() {
		assert.Equal(t, "edited", rec.Login)
		assert.Equal(t, "text", export(t, b, rec.ID))
	}
}

func TestCorruptRecordDoesNotBlockOthers(t *testing.T) {
	server, a, b := devices(t)
	bad := save(t, a, keeper.Record{Name: "bad"})
	save(t, a, keeper.Record{Name: "good"})
	syncOK(t, a)
	syncOK(t, b)
	var good *proto.FieldKeep
	server.Records("user", func(records map[string]*fakeserver.Record) {
		// Сервер подставляет значения другой записи.
		for id, rec := range records {
			if id != bad.ID {
				good = rec.Data
			}
		}
		records[bad.ID].Data = good
		records[bad.ID].Version++
		records["6f1c0ab4-0000-4000-8000-000000000000"] = &fakeserver.Record{Data: &proto.FieldKeep{Name: "мусор"}, Version: 1}
	})
	save(t, a, keeper.Record{Name: "new"})
	_, err := a.Sync(bg)
	require.ErrorIs(t, err, crypt.ErrDecrypt)
	assert.ErrorContains(t, a.Status().Err, "bad")
	assert.True(t, a.Status().Online)
	_, err = b.Sync(bg)
	require.Error(t, err)
	for _, v := range []*Vault{a, b} {
		assert.Equal(t, []string{"bad", "good", "new"}, names(v))
	}
	server.Records("user", func(records map[string]*fakeserver.Record) { assert.Len(t, records, 4) })
}

func TestFileTooLarge(t *testing.T) {
	server, a, b := devices(t)
	server.SetMaxFile(1000)
	big := saveFile(t, a, keeper.Record{Name: "big"}, "big.bin", strings.Repeat("x", 200_000))
	saveFile(t, a, keeper.Record{Name: "small"}, "small", "s")
	_, err := a.Sync(bg)
	require.ErrorIs(t, err, grpcclient.ErrTooLarge)
	assert.ErrorContains(t, err, "big.bin")
	assert.Equal(t, 1, a.Status().Pending)
	assert.True(t, byName(t, a, "big").Pending)
	assert.False(t, byName(t, a, "small").Pending)

	uploads := server.Calls("Upload")
	_, err = a.Sync(bg)
	require.ErrorIs(t, err, grpcclient.ErrTooLarge)
	assert.Equal(t, uploads, server.Calls("Upload"), "отклоненный файл не отправляется при каждой синхронизации")

	syncOK(t, b)
	assert.Equal(t, "s", export(t, b, byName(t, b, "small").ID))
	assert.ErrorIs(t, b.ExportFile(bg, big.ID, "x"), keeper.ErrFileMissing)
	assert.Zero(t, b.Status().Pending)

	server.SetMaxFile(0)
	a.m.tooLargePause = 0
	syncOK(t, a)
	syncOK(t, b)
	assert.Len(t, export(t, b, big.ID), 200_000)
}

func TestInterruptedTransfers(t *testing.T) {
	server, a, b := devices(t)
	rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f", strings.Repeat("x", 300_000))
	server.Before(once("Upload", func() error { return errLost }))
	_, err := a.Sync(bg)
	require.ErrorIs(t, err, keeper.ErrOffline)
	assert.Equal(t, 1, a.Status().Pending)
	syncOK(t, b)
	assert.ErrorIs(t, b.ExportFile(bg, rec.ID, "x"), keeper.ErrFileMissing)
	syncOK(t, a)

	server.Before(once("Download", func() error { return errLost }))
	_, err = b.Sync(bg)
	require.ErrorIs(t, err, keeper.ErrOffline)
	syncOK(t, b)
	assert.Len(t, export(t, b, rec.ID), 300_000)
}

// Конфликт записи, файл которой еще не загружен на это устройство.
func TestConflictWithoutLocalFile(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		t.Run(fmt.Sprint(deleted), func(t *testing.T) {
			server, a, b := devices(t)
			rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f", "text")
			syncOK(t, a)
			server.Before(once("Download", func() error { return errLost }))
			_, err := b.Sync(bg)
			require.ErrorIs(t, err, keeper.ErrOffline)
			edited := byName(t, b, "doc")
			edited.Login = "B"
			save(t, b, edited)
			if deleted {
				require.NoError(t, a.Delete(bg, rec.ID))
			} else {
				rec.Login = "A"
				save(t, a, rec)
			}
			syncOK(t, a)
			syncOK(t, b)
			if deleted {
				require.Len(t, b.List(), 1)
				assert.Equal(t, "B", b.List()[0].Login)
				assert.Empty(t, b.List()[0].FileName, "файла больше нигде нет")
				return
			}
			require.Len(t, b.List(), 2)
			for _, got := range b.List() {
				assert.Equal(t, "text", export(t, b, got.ID))
			}
		})
	}
}

// Файл заменили, пока загружалась прежняя версия.
func TestSaveDuringDownload(t *testing.T) {
	server, a, b := devices(t)
	rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f", "old")
	syncOK(t, a)
	server.Before(once("Download", func() error {
		saveFile(t, b, byName(t, b, "doc"), "f", "new")
		return nil
	}))
	_, err := b.Sync(bg)
	require.NoError(t, err)
	assert.Equal(t, "new", export(t, b, rec.ID))
	assert.Equal(t, 1, b.Status().Pending)
	syncOK(t, b)
	syncOK(t, a)
	assert.Equal(t, "new", export(t, a, rec.ID))
}

// Сервер подменил или потерял файл: устройства с верной копией его возвращают.
func TestServerFileIsVerified(t *testing.T) {
	server, a, b := devices(t)
	rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f", "text")
	syncOK(t, a)
	server.Records("user", func(records map[string]*fakeserver.Record) {
		records[rec.ID].File = []byte("подмена")
		records[rec.ID].FileVersion++
	})
	syncOK(t, b)
	assert.ErrorIs(t, b.ExportFile(bg, rec.ID, "x"), keeper.ErrFileMissing)
	assert.Equal(t, 1, syncOK(t, a).Pushed)
	syncOK(t, b)
	assert.Equal(t, "text", export(t, b, rec.ID))
}

func TestTokenExpired(t *testing.T) {
	server, a, _ := devices(t)
	rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f", "text")
	server.ExpireTokens()
	syncOK(t, a)
	rec.Login = "x"
	saveFile(t, a, rec, "f", "text2")
	server.Before(once("Upload", func() error { server.ExpireTokens(); return nil }))
	syncOK(t, a)
}

func TestServerPasswordChanged(t *testing.T) {
	server, a, _ := devices(t)
	save(t, a, keeper.Record{Name: "doc"})
	key := server.Key("user")
	server.AddUser("user", "new")
	server.SetUserKey("user", key)
	server.ExpireTokens()
	_, err := a.Sync(bg)
	require.ErrorIs(t, err, keeper.ErrServerAuth)
	assert.True(t, a.Status().Online)
	assert.Equal(t, 1, a.Status().Pending)
	logins := server.Calls("Login")
	_, err = a.Sync(bg)
	require.ErrorIs(t, err, keeper.ErrServerAuth)
	assert.Equal(t, logins, server.Calls("Login"), "вход не повторяется сразу после отказа")
	cfg := keeper.ServerConfig{Address: server.Address, Login: "user", Password: "new"}
	require.NoError(t, a.Connect(bg, cfg), "отпечаток известен по прежнему подключению")
	syncOK(t, a)
}

// Сервер не может подменить ключ данных или обнулить аккаунт.
func TestServerSwapsKey(t *testing.T) {
	server, a, _ := devices(t)
	save(t, a, keeper.Record{Name: "doc"})
	syncOK(t, a)
	other := create(t, newManager(t.TempDir()), "m")
	for _, key := range [][]byte{nil, []byte("мусор"), other.wrapped} {
		server.AddUser("user", "pass")
		server.SetUserKey("user", key)
		server.ExpireTokens()
		_, err := a.Sync(bg)
		require.ErrorIs(t, err, keeper.ErrKeyChanged)
		assert.Equal(t, []string{"doc"}, names(a), "записи не должны пропасть")
	}
	a = reopen(t, a, "m")
	assert.Equal(t, []string{"doc"}, names(a))
}

// Аккаунт создан заново: синхронизация ничего не удаляет, а Connect отправляет все.
func TestReconnectAfterKeyLost(t *testing.T) {
	server, a, _ := devices(t)
	rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f", "text")
	save(t, a, keeper.Record{Name: "other"})
	syncOK(t, a)
	server.AddUser("user", "pass")
	server.ExpireTokens()
	_, err := a.Sync(bg)
	require.ErrorIs(t, err, keeper.ErrKeyChanged)
	require.Len(t, a.List(), 2)
	require.NoError(t, a.Connect(bg, keeper.ServerConfig{Address: server.Address, Login: "user", Password: "pass"}))
	assert.Equal(t, 2, a.Status().Pending)
	assert.Equal(t, 2, syncOK(t, a).Pushed)
	server.Records("user", func(records map[string]*fakeserver.Record) {
		require.Len(t, records, 2)
		assert.NotEmpty(t, records[rec.ID].File)
	})
}

func TestChangeMasterSync(t *testing.T) {
	server, a, b := devices(t)
	save(t, a, keeper.Record{Name: "doc"})
	syncOK(t, a)
	before := server.Key("user")
	server.Stop()
	require.NoError(t, a.ChangeMaster(bg, "m", "new"))
	a = reopen(t, a, "new")
	assert.Equal(t, before, server.Key("user"))
	server.Restart(t, fakeserver.NewCert(t, fakeserver.CertOptions{}))
	_, err := a.Sync(bg)
	var untrusted *keeper.UntrustedCertError
	require.ErrorAs(t, err, &untrusted, "сертификат сменился")
	assert.NotEmpty(t, untrusted.Previous)
	assert.False(t, a.Status().Online)
	cfg := keeper.ServerConfig{Address: server.Address, Login: "user", Password: "pass", Fingerprint: untrusted.Fingerprint}
	require.NoError(t, a.Connect(bg, cfg))

	server.After(once("SetKey", func() error { return errLost }))
	_, err = a.Sync(bg)
	require.ErrorIs(t, err, keeper.ErrOffline)
	require.NoError(t, a.ChangeMaster(bg, "new", "newer"))
	syncOK(t, a)
	_, err = crypt.Unwrap(server.Key("user"), []byte("newer"))
	require.NoError(t, err)

	// На втором устройстве прежний мастер-пароль продолжает работать.
	cfg.Fingerprint = untrusted.Fingerprint
	require.NoError(t, b.Connect(bg, cfg))
	syncOK(t, b)
	b = reopen(t, b, "m")
	assert.Equal(t, []string{"doc"}, names(b))

	// Новому устройству нужен новый мастер-пароль аккаунта.
	c := create(t, newManager(t.TempDir()), "m")
	assert.ErrorIs(t, c.Connect(bg, cfg), keeper.ErrAccountMaster)
	assert.Equal(t, keeper.Status{}, c.Status())
	cfg.AccountMaster = "newer"
	require.NoError(t, c.Connect(bg, cfg))
	syncOK(t, c)
	c = reopen(t, c, "m")
	assert.Equal(t, []string{"doc"}, names(c))
}

func TestChangeMasterRace(t *testing.T) {
	server, a, b := devices(t)
	require.NoError(t, a.ChangeMaster(bg, "m", "A"))
	require.NoError(t, b.ChangeMaster(bg, "m", "B"))
	syncOK(t, a)
	save(t, b, keeper.Record{Name: "doc"})
	_, err := b.Sync(bg)
	require.ErrorIs(t, err, keeper.ErrMasterChange)
	assert.ErrorIs(t, b.Status().Err, keeper.ErrMasterChange)
	assert.Zero(t, b.Status().Pending, "записи отправлены")
	_, err = crypt.Unwrap(server.Key("user"), []byte("A"))
	require.NoError(t, err, "чужая смена не перезаписана")
	b = reopen(t, b, "B")
	syncOK(t, b)

	// Осознанная повторная смена проходит.
	require.NoError(t, b.ChangeMaster(bg, "B", "B"))
	syncOK(t, b)
	_, err = crypt.Unwrap(server.Key("user"), []byte("B"))
	require.NoError(t, err)
}

func TestConnectErrors(t *testing.T) {
	server, cfg := startServer(t)
	v := create(t, newManager(t.TempDir()), "m")
	saveFile(t, v, keeper.Record{Name: "doc"}, "f", "text")
	fingerprint := cfg.Fingerprint
	server.AddUser("busy", "pass")

	check := func(want any, change func(cfg *keeper.ServerConfig)) {
		t.Helper()
		bad := cfg
		change(&bad)
		err := v.Connect(bg, bad)
		switch want := want.(type) {
		case error:
			assert.ErrorIs(t, err, want)
		default:
			assert.Error(t, err)
		}
		assert.Equal(t, keeper.Status{}, v.Status())
		assert.Equal(t, []string{"doc"}, names(v))
		checkBlobs(t, v)
	}
	check(nil, func(c *keeper.ServerConfig) { c.Address = "localhost" })
	check(nil, func(c *keeper.ServerConfig) { c.Login = "" })
	check(nil, func(c *keeper.ServerConfig) { c.Password = "" })
	check(nil, func(c *keeper.ServerConfig) { c.Fingerprint = "AB" })
	check(os.ErrNotExist, func(c *keeper.ServerConfig) { c.CAFile = filepath.Join(t.TempDir(), "none") })
	check(nil, func(c *keeper.ServerConfig) { c.CAFile = tempFile(t, "ca", "мусор") })
	check(keeper.ErrServerAuth, func(*keeper.ServerConfig) {})
	check(keeper.ErrOffline, func(c *keeper.ServerConfig) { c.Address = "127.0.0.1:1" })
	check(keeper.ErrUserExists, func(c *keeper.ServerConfig) { c.Login, c.Register = "busy", true })
	calls := server.Calls("Login")
	check(nil, func(c *keeper.ServerConfig) { c.Fingerprint = "" })
	assert.Equal(t, calls, server.Calls("Login"), "без доверия пароль не отправляется")
	server.CloseRegistration()
	check(keeper.ErrRegistrationClosed, func(c *keeper.ServerConfig) { c.Register = true })
	assert.Equal(t, fingerprint, cfg.Fingerprint)
}

func TestConnectWithCAFile(t *testing.T) {
	ca := fakeserver.NewCert(t, fakeserver.CertOptions{IsCA: true})
	server := fakeserver.Start(t, fakeserver.NewCert(t, fakeserver.CertOptions{CA: ca}))
	path := tempFile(t, "ca.pem", string(ca.PEM))
	v := create(t, newManager(t.TempDir()), "m")
	cfg := keeper.ServerConfig{Address: server.Address, Login: "user", Password: "pass", Register: true, CAFile: path}
	require.NoError(t, v.Connect(bg, cfg))
	require.NoError(t, os.Remove(path))
	v = reopen(t, v, "m")
	syncOK(t, v)
	// Другой сертификат того же CA принимается: отпечаток не сохранялся.
	server.Stop()
	server.Restart(t, fakeserver.NewCert(t, fakeserver.CertOptions{CA: ca}))
	syncOK(t, v)
}

// Аккаунт с другим ключом данных: записи объединяются, одинаковые не повторяются.
func TestConnectAdoptsAccountKey(t *testing.T) {
	server, cfg := startServer(t)
	a := create(t, newManager(t.TempDir()), "account")
	cfg.Register = true
	require.NoError(t, a.Connect(bg, cfg))
	cfg.Register = false
	save(t, a, keeper.Record{Name: "same", Password: "1"})
	saveFile(t, a, keeper.Record{Name: "same file"}, "f", "text")
	save(t, a, keeper.Record{Name: "remote"})
	syncOK(t, a)

	b := create(t, newManager(t.TempDir()), "local")
	save(t, b, keeper.Record{Name: "same", Password: "1"})
	saveFile(t, b, keeper.Record{Name: "same file"}, "f", "text")
	local := saveFile(t, b, keeper.Record{Name: "local"}, "l", "local text")
	oldKey := b.cipher.KeyID()
	assert.ErrorIs(t, b.Connect(bg, cfg), keeper.ErrAccountMaster)
	assert.Equal(t, oldKey, b.cipher.KeyID())
	cfg.AccountMaster = "account"

	// Сбой при записи и отказ сервера не меняют хранилище.
	for _, step := range []int{1, 2, 3} {
		writes := 0
		b.m.disk.fail = func(s string) error {
			if s == "rename" {
				if writes++; writes == step {
					return errors.New("сбой")
				}
			}
			return nil
		}
		require.Error(t, b.Connect(bg, cfg))
		assert.Equal(t, keeper.Status{}, b.Status())
		checkBlobs(t, b)
	}
	b.m.disk.fail = nil
	server.Before(func(method string) error {
		if method == "ListFields" {
			return errLost
		}
		return nil
	})
	require.ErrorIs(t, b.Connect(bg, cfg), keeper.ErrOffline)
	server.Before(nil)
	b = reopen(t, b, "local")
	assert.Equal(t, "local text", export(t, b, local.ID))
	assert.Equal(t, oldKey, b.cipher.KeyID())

	require.NoError(t, b.Connect(bg, cfg))
	assert.Equal(t, a.cipher.KeyID(), b.cipher.KeyID())
	assert.Equal(t, []string{"local", "remote", "same", "same file"}, names(b))
	assert.True(t, byName(t, b, "local").Pending)
	assert.False(t, byName(t, b, "same").Pending)
	b = reopen(t, b, "local")
	syncOK(t, b)
	syncOK(t, a)
	assert.Equal(t, names(b), names(a))
	assert.Equal(t, "local text", export(t, a, byName(t, a, "local").ID))
	for _, v := range []*Vault{a, b} {
		assert.Equal(t, "text", export(t, v, byName(t, v, "same file").ID))
	}
	server.Records("user", func(records map[string]*fakeserver.Record) { assert.Len(t, records, 4) })
}

// Записи, сохраненные во время Connect, не теряются при смене ключа данных.
func TestSaveDuringConnect(t *testing.T) {
	_, cfg := startServer(t)
	a := create(t, newManager(t.TempDir()), "m")
	cfg.Register = true
	require.NoError(t, a.Connect(bg, cfg))
	cfg.Register = false
	b := create(t, newManager(t.TempDir()), "m")
	source := tempFile(t, "f", strings.Repeat("x", 200_000))
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for j := range 5 {
				_, err := b.Save(bg, keeper.Record{Name: fmt.Sprint(i, j)}, source)
				assert.NoError(t, err)
			}
		})
	}
	require.NoError(t, b.Connect(bg, cfg))
	wg.Wait()
	require.Len(t, b.List(), 20)
	for _, rec := range b.List() {
		assert.Len(t, export(t, b, rec.ID), 200_000)
	}
	syncOK(t, b)
	syncOK(t, a)
	assert.Len(t, a.List(), 20)
}

func TestConnectKeylessRace(t *testing.T) {
	server, cfg := startServer(t)
	server.AddUser("user", "pass")
	a := create(t, newManager(t.TempDir()), "m")
	b := create(t, newManager(t.TempDir()), "m")
	server.Before(once("SetKey", func() error { return b.Connect(bg, cfg) }))
	require.NoError(t, a.Connect(bg, cfg))
	assert.Equal(t, b.cipher.KeyID(), a.cipher.KeyID())
	save(t, a, keeper.Record{Name: "doc"})
	syncOK(t, a)
	syncOK(t, b)
	assert.Equal(t, []string{"doc"}, names(b))
}

func TestDisconnectAndReconnect(t *testing.T) {
	server, a, b := devices(t)
	cfg := keeper.ServerConfig{Address: server.Address, Login: "user", Password: "pass", Fingerprint: a.state.Server.Fingerprint}
	for _, name := range []string{"same", "local edit", "remote edit", "both"} {
		saveFile(t, a, keeper.Record{Name: name}, "f", name)
	}
	syncOK(t, a)
	syncOK(t, b)
	require.NoError(t, a.Disconnect(bg))
	require.NoError(t, a.Disconnect(bg))
	assert.Equal(t, keeper.Status{}, a.Status())
	_, err := a.Sync(bg)
	assert.ErrorIs(t, err, keeper.ErrNoServer)
	a = reopen(t, a, "m")
	assert.Len(t, a.List(), 4)

	edit := func(v *Vault, name string, login string) {
		rec := byName(t, v, name)
		rec.Login = login
		assert.Equal(t, v == b, save(t, v, rec).Pending)
	}
	edit(a, "local edit", "A")
	edit(b, "remote edit", "B")
	edit(a, "both", "A")
	edit(b, "both", "B")
	syncOK(t, b)

	require.NoError(t, a.Connect(bg, cfg))
	syncOK(t, a)
	syncOK(t, b)
	for _, v := range []*Vault{a, b} {
		require.Len(t, v.List(), 5, "%v", names(v))
		assert.Equal(t, "A", byName(t, v, "local edit").Login)
		assert.Equal(t, "B", byName(t, v, "remote edit").Login)
		assert.Equal(t, "B", byName(t, v, "both").Login)
		for _, rec := range v.List() {
			export(t, v, rec.ID)
		}
	}
}

// Запись удалили на сервере, пока одно устройство было отключено, а другое не
// синхронизировалось. Она возвращается под новым ID.
func TestReconnectAfterRemoteDelete(t *testing.T) {
	server, a, b := devices(t)
	cfg := keeper.ServerConfig{Address: server.Address, Login: "user", Password: "pass", Fingerprint: a.state.Server.Fingerprint}
	c := device(t, cfg)
	rec := saveFile(t, a, keeper.Record{Name: "doc"}, "f", "text")
	for _, v := range []*Vault{a, b, c} {
		syncOK(t, v)
	}
	copied := backup(t, a)
	require.NoError(t, a.Disconnect(bg))
	rec.Login = "edited"
	save(t, a, rec)
	require.NoError(t, b.Delete(bg, rec.ID))
	syncOK(t, b)

	require.NoError(t, a.Connect(bg, cfg))
	syncOK(t, a)
	for _, v := range []*Vault{a, b, c} {
		syncOK(t, v)
		require.Len(t, v.List(), 1)
		assert.NotEqual(t, rec.ID, v.List()[0].ID)
		assert.Equal(t, "edited", v.List()[0].Login)
		assert.Equal(t, "text", export(t, v, v.List()[0].ID))
	}

	// Копия тоже может содержать запись, удаленную с сервера.
	s, err := newManager(t.TempDir()).Restore(bg, copied, "m")
	require.NoError(t, err)
	restored := closeLater(t, s)
	require.NoError(t, restored.Connect(bg, cfg))
	syncOK(t, restored)
	server.Records("user", func(records map[string]*fakeserver.Record) {
		assert.Len(t, records, 2)
		assert.NotContains(t, records, rec.ID)
	})
}

// Под известным ID и с той же версией на сервере оказалась другая запись.
func TestRecreatedWithSameVersion(t *testing.T) {
	server, a, b := devices(t)
	rec := save(t, a, keeper.Record{Name: "doc", Login: "1"})
	syncOK(t, a)
	syncOK(t, b)
	server.Records("user", func(records map[string]*fakeserver.Record) {
		records[rec.ID].Data = a.cipher.EncRecord(rec.ID, content{Name: "doc", Login: "2"}.toProto())
	})
	assert.Equal(t, 1, syncOK(t, b).Conflicts)
	assert.Equal(t, "2", byName(t, b, "doc").Login)
	assert.Len(t, b.List(), 2)
}

func TestLoginRateLimit(t *testing.T) {
	server, a, _ := devices(t)
	server.ExpireTokens()
	server.Before(func(method string) error {
		if method == "Login" {
			return status.Error(codes.ResourceExhausted, "too many attempts, retry in 90 s")
		}
		return nil
	})
	calls := server.Calls("Login")
	for range 3 {
		_, err := a.Sync(bg)
		var limited *grpcclient.TooManyAttemptsError
		require.ErrorAs(t, err, &limited)
		assert.Equal(t, calls+1, server.Calls("Login"))
	}
	server.Before(nil)
	a.mu.Lock()
	assert.Greater(t, time.Until(a.loginAfter), 80*time.Second)
	a.loginAfter = time.Time{}
	a.mu.Unlock()
	syncOK(t, a)
}

// Перенос на другой сервер и возврат на прежний, где записи успели устареть.
func TestAnotherServer(t *testing.T) {
	_, first := startServer(t)
	secondServer, second := startServer(t)
	first.Register, second.Register = true, true
	v := create(t, newManager(t.TempDir()), "m")
	rec := saveFile(t, v, keeper.Record{Name: "doc", Login: "old"}, "f", "text")
	require.NoError(t, v.Connect(bg, first))
	syncOK(t, v)
	require.NoError(t, v.Connect(bg, second), "Disconnect не обязателен")
	assert.Equal(t, 1, v.Status().Pending)
	syncOK(t, v)
	secondServer.Records("user", func(records map[string]*fakeserver.Record) {
		require.Len(t, records, 1)
		assert.NotEmpty(t, records[rec.ID].File)
	})
	rec.Login = "new"
	save(t, v, rec)
	syncOK(t, v)

	require.NoError(t, v.Disconnect(bg))
	first.Register = false
	require.NoError(t, v.Connect(bg, first))
	syncOK(t, v)
	logins := []string{}
	for _, r := range v.List() {
		logins = append(logins, r.Login)
		assert.Equal(t, "text", export(t, v, r.ID))
	}
	assert.ElementsMatch(t, []string{"new", "old"}, logins, "новая версия не потеряна")
}

// Второй аккаунт на том же сервере: ID записей уже заняты первым.
func TestAnotherAccountSameServer(t *testing.T) {
	_, cfg := startServer(t)
	cfg.Register = true
	v := create(t, newManager(t.TempDir()), "m")
	saveFile(t, v, keeper.Record{Name: "doc"}, "f", "text")
	require.NoError(t, v.Connect(bg, cfg))
	syncOK(t, v)
	require.NoError(t, v.Disconnect(bg))
	cfg.Login = "second"
	require.NoError(t, v.Connect(bg, cfg))
	syncOK(t, v)
	require.Equal(t, []string{"doc"}, names(v))
	assert.Equal(t, "text", export(t, v, v.List()[0].ID))
	assert.Zero(t, v.Status().Pending)
}

// Восстановленная копия подключается к тому же аккаунту без повторов.
func TestRestoreAndConnect(t *testing.T) {
	server, a, _ := devices(t)
	saveFile(t, a, keeper.Record{Name: "doc"}, "f", "text")
	syncOK(t, a)
	s, err := newManager(t.TempDir()).Restore(bg, backup(t, a), "m")
	require.NoError(t, err)
	restored := closeLater(t, s)
	cfg := keeper.ServerConfig{Address: server.Address, Login: "user", Password: "pass", Fingerprint: a.state.Server.Fingerprint}
	require.NoError(t, restored.Connect(bg, cfg))
	uploads := server.Calls("Upload")
	syncOK(t, restored)
	assert.Equal(t, uploads, server.Calls("Upload"))
	assert.Equal(t, []string{"doc"}, names(restored))
	assert.Zero(t, restored.Status().Pending)
}

// Close и Disconnect прерывают зависшую синхронизацию.
func TestInterruptSync(t *testing.T) {
	server, a, b := devices(t)
	block := make(chan struct{})
	defer close(block)
	entered := make(chan struct{}, 10)
	server.Before(func(method string) error {
		entered <- struct{}{}
		<-block
		return nil
	})
	done := make(chan error, 2)
	run := func(v *Vault) {
		_, err := v.Sync(bg)
		done <- err
	}
	start := time.Now()
	go run(a)
	<-entered
	require.NoError(t, a.Close())
	assert.ErrorIs(t, <-done, ErrClosed)
	go run(b)
	<-entered
	require.NoError(t, b.Disconnect(bg))
	assert.Error(t, <-done)
	assert.Less(t, time.Since(start), 4*time.Second)
	assert.Equal(t, keeper.Status{}, b.Status())
}
