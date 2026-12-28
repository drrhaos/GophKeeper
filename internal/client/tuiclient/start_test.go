package tuiclient

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gophkeeper/internal/client/keeper"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStart_Unlock(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{exists: true, master: testMaster, records: names("почта")}
	h := newHarness(t, vault)
	h.see("GophKeeper", "1.2.3", "/data/dir", "Мастер-пароль", "Открыть")

	h.key("enter")
	h.see("Введите мастер-пароль")
	assert.Zero(t, vault.count("open"))

	h.typeText("неверный")
	h.dontSee("неверный")
	h.see("••••••••")
	h.key("enter")
	h.see("Неверный мастер-пароль")

	h.key("ctrl+u")
	h.send(tea.PasteMsg{Content: testMaster + "\n"})
	h.key("enter")
	h.see("почта", "локально", "только на этом диске")
	assert.Nil(t, h.m.start)
	assert.Zero(t, vault.count("sync"))
}

func TestStart_CancelOpen(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{exists: true, master: testMaster}
	h := newHarness(t, vault)
	h.typeText(testMaster)
	h.hold = true
	h.key("enter")
	h.see("Открытие хранилища… 0 с")
	h.fire(1e9)
	h.see("1 с. Esc — прервать")
	h.key("esc")
	h.see("прерывание")
	h.release()
	h.see("Операция прервана")
	assert.False(t, h.quit)
}

func TestStart_Create(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{}
	h := newHarness(t, vault)
	h.see("еще нет хранилища", "Создать хранилище", "Восстановить из копии")
	h.key("enter")
	h.see("восстановить его не сможет никто")
	h.typeText("коротко")
	h.key("enter", "enter")
	h.see("не короче 8 символов")
	h.typeText("1")
	h.key("enter")
	h.typeText("другое")
	h.key("enter")
	h.see("не совпадают")
	assert.Zero(t, vault.count("create"))
	h.key("ctrl+u")
	h.typeText("коротко1")
	h.key("enter")
	assert.Equal(t, "коротко1", vault.master)
	h.see("Записей нет", "локально")
}

func TestStart_CreateRace(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{}
	h := newHarness(t, vault)
	h.key("enter")
	vault.exists, vault.master = true, testMaster
	h.typeText("12345678")
	h.key("enter")
	h.typeText("12345678")
	h.key("enter")
	h.see("Хранилище уже создано", "Открыть")
}

func TestStart_Restore(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "x.backup")
	vault := &fakeVault{backupPass: "пароль копии"}
	h := newHarness(t, vault)
	h.key("down", "enter")
	h.key("enter", "enter")
	h.see("Укажите путь")
	h.send(tea.PasteMsg{Content: path})
	h.key("enter")
	h.typeText("не тот")
	h.key("enter")
	h.see("не найден")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	h.key("enter", "enter")
	h.see("Неверный мастер-пароль")
	h.key("ctrl+u")
	h.typeText("пароль копии")
	h.key("enter")
	h.see("из копии")
}

func TestStart_Errors(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{existsErr: errors.New("диск \x1b[31mсломан")}
	h := newHarness(t, vault)
	h.see("диск сломан", "Повторить")
	vault.existsErr, vault.exists = nil, true
	h.key("enter")
	h.see("Мастер-пароль")
	h.key("esc")
	assert.True(t, h.quit)
}

func TestSession_CloseWaitsAndClosesLateService(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{exists: true, master: testMaster}
	started := make(chan struct{})
	vault.block = func(ctx context.Context, _ string) { close(started); <-ctx.Done() }
	s := newSession(t.Context(), vault)
	// Менеджер вернул хранилище уже после начала выхода.
	cmd := s.open(func() (keeper.Service, error) {
		_, _ = vault.Open(s.ctx, testMaster)
		return vault, nil
	})
	done := make(chan tea.Msg)
	go func() { done <- cmd() }()
	<-started
	_, err := s.close(closeTimeout)
	require.NoError(t, err)
	assert.Nil(t, <-done)
	assert.Equal(t, 1, vault.closed)
	assert.Nil(t, s.sync(s.ctx, 0)(), "после закрытия операции не запускаются")
}

func TestSession_CloseReportsPending(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{status: keeper.Status{Connected: true, Pending: 3}}
	s := newSession(t.Context(), vault)
	s.svc = vault
	pending, err := s.close(closeTimeout)
	require.NoError(t, err)
	assert.Equal(t, 3, pending)
	assert.Equal(t, 1, vault.closed)
	assert.Error(t, s.ctx.Err())
}
