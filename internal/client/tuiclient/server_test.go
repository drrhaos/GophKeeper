package tuiclient

import (
	"strings"
	"testing"
	"time"

	"gophkeeper/internal/client/keeper"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	printA = strings.TrimSuffix(strings.Repeat("AA:", 32), ":")
	printB = strings.TrimSuffix(strings.Repeat("BB:", 32), ":")
)

func (h *harness) fillServer(address, login, password string) {
	h.typeText(address)
	h.key("enter")
	h.typeText(login)
	h.key("enter")
	h.typeText(password)
	h.key("enter")
}

func TestServer_ConnectWithCertAndAccountMaster(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a")}
	registered := false
	vault.connect = func(cfg keeper.ServerConfig) error {
		switch {
		case cfg.Fingerprint != printA:
			return &keeper.UntrustedCertError{Fingerprint: printA, Subject: "CN=\x1b[1mсервер", NotAfter: time.Date(2020, 1, 2, 3, 0, 0, 0, time.Local)}
		case cfg.Password != "верный":
			return keeper.ErrServerAuth
		case cfg.AccountMaster != "мастер аккаунта":
			return keeper.ErrAccountMaster
		}
		registered = cfg.Register
		return nil
	}
	h := opened(t, vault)
	h.key("f10")
	h.see("Подключить сервер", "необязательно", "[ ] Создать учетную запись")
	h.fillServer("без порта", "user", "пароль")
	h.key("tab", "space", "enter")
	h.see("host:port, например", "[x] Создать")
	assert.Zero(t, vault.count("connect"))

	h.key("ctrl+u")
	h.typeText("host:8080")
	h.key("tab", "tab", "tab", "tab", "enter")
	h.see("Неизвестный сертификат", printA[:47], "CN=сервер", "02.01.2020 03:00 (истек)", "gophkeeper-server cert")
	h.key("enter") // по умолчанию отказ
	assert.Equal(t, 1, vault.count("connect"))
	h.see("host:8080", "user")

	h.key("enter", "left", "enter")
	h.see("Сервер отклонил логин или пароль", "host:8080")
	h.dontSee("Неизвестный сертификат")
	h.key("ctrl+u")
	h.typeText("верный")
	h.key("tab", "tab", "enter") // отпечаток второй раз не спрашивают
	h.see("Мастер-пароль аккаунта")
	h.typeText("мимо")
	h.key("enter")
	h.see("не подходит к аккаунту")
	h.typeText("мастер аккаунта")
	h.key("enter")
	h.see("Сервер подключен", "онлайн")
	assert.True(t, registered)
	assert.Equal(t, 1, vault.count("sync"))
}

func TestServer_ErrorsKeepValues(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{}
	h := opened(t, vault)
	h.key("f10")
	h.fillServer("host:1", "вася", "p")
	h.key("tab")
	for err, text := range map[error]string{
		keeper.ErrRegistrationClosed: "не принимает регистрацию",
		keeper.ErrUserExists:         "Логин уже занят",
		keeper.ErrOffline:            "Нет связи с сервером",
	} {
		vault.connect = func(keeper.ServerConfig) error { return err }
		h.key("enter")
		h.see(text, "host:1", "вася")
	}
	h.key("esc")
	h.see("локально")
	assert.Zero(t, vault.count("sync"))
}

func TestServer_CancelConnect(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{}
	h := opened(t, vault)
	h.key("f10")
	h.fillServer("host:1", "u", "p")
	h.key("tab")
	h.hold = true
	h.key("enter")
	h.see("Подключение… 0 с. Esc — прервать")
	ctx := h.m.op
	h.key("esc")
	assert.True(t, ctx.aborted)
	vault.connect = func(keeper.ServerConfig) error { return h.m.session.ctx.Err() }
	h.release()
	assert.Nil(t, h.m.op)
}

func TestServer_ManageConnected(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a"), status: online()}
	h := opened(t, vault)
	h.key("ctrl+е") // Ctrl+T
	h.see("host:1", "user", "Подключиться заново", "Отключить сервер")
	h.key("down", "enter")
	h.see("Подключить сервер", "host:1")
	assert.Equal(t, serverPassword, h.m.dialog.focus)
	h.key("esc", "f10", "down", "down", "enter")
	h.see("останутся и на этом устройстве")
	h.key("enter")
	assert.Zero(t, vault.count("disconnect"))
	h.key("f10", "down", "down", "enter", "left", "enter")
	h.see("локально", "Сервер отключен")
	assert.Equal(t, 1, vault.count("disconnect"))

	// Прежний таймер больше не запускает синхронизацию.
	before := vault.count("sync")
	h.fire(syncInterval)
	assert.Equal(t, before, vault.count("sync"))
}

func TestServer_CertChangedInBackground(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a"), status: online()}
	h := opened(t, vault)
	h.key("enter")
	h.typeText("1")
	vault.syncErr = &keeper.UntrustedCertError{Fingerprint: printB, Previous: printA}
	h.fire(syncInterval)
	h.see("Сертификат сервера изменился", "F10", "синхронизация остановлена", "a1")
	assert.Nil(t, h.m.dialog, "окно не должно перехватывать набор")
	assert.NotContains(t, h.ticks, syncInterval)
	before := vault.count("sync")
	h.key("f2")
	assert.Equal(t, before, vault.count("sync"), "после остановки сохранение не обращается к серверу")

	h.key("f10")
	h.see("ВНИМАНИЕ", "перехватывают")
	h.key("enter")
	h.see("ВНИМАНИЕ")
	vault.connect = func(cfg keeper.ServerConfig) error {
		if cfg.Fingerprint != printB {
			return &keeper.UntrustedCertError{Fingerprint: printB, Previous: printA}
		}
		return nil
	}
	vault.syncErr = nil
	h.typeText("p")
	h.key("tab", "tab", "enter")
	h.see("Сертификат сервера изменился", printA[:47], printB[:47], "ВНИМАНИЕ")
	h.key("left", "enter")
	h.see("онлайн")
	require.Nil(t, h.m.sync.halted)
	h.fire(syncInterval)
}

func TestServer_AuthFailureStopsSync(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{status: online(), syncErr: keeper.ErrServerAuth}
	h := opened(t, vault)
	h.see("отклонил логин или пароль", "F10")
	assert.NotContains(t, h.ticks, syncInterval)
	assert.Equal(t, 1, vault.count("sync"))
	vault.syncErr = nil
	h.key("f5")
	h.see("онлайн")
	h.fire(syncInterval)
}

// Синхронизация с прежним сервером завершилась после отключения.
func TestServer_LateSyncAfterDisconnect(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{status: online()}
	h := opened(t, vault)
	h.hold = true
	h.key("f5")
	late := h.held
	h.held, h.hold = nil, false
	h.key("f10", "down", "down", "enter", "left", "enter")
	for _, cmd := range late {
		h.run(cmd)
	}
	h.see("локально")
	h.dontSee("прервана", "Синхронизация:")
}
