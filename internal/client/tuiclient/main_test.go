package tuiclient

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gophkeeper/internal/client/keeper"
	"gophkeeper/internal/client/vault"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTree_NavigationAndCollapse(t *testing.T) {
	t.Parallel()
	h := opened(t, &fakeVault{records: names("b/two", "a/one", "three", "a/sub/deep")})
	h.see("▾ a/", "▾ sub/", "one", "Записи: 4")
	assert.Equal(t, "a/sub/deep", h.selected())
	h.key("down")
	assert.Equal(t, "a/one", h.selected())
	h.key("left") // к папке
	h.see("Папка a/", "Записей: 2")
	h.key("left")
	h.see("▸ a/", "(2)")
	h.dontSee("one", "deep")
	h.key("down", "down")
	assert.Equal(t, "b/two", h.selected())
	h.key("up", "up", "enter")
	h.see("one", "deep")
	h.key("up") // по кругу
	assert.Equal(t, "three", h.selected())
	h.key("right")
	assert.Equal(t, focusForm, h.m.focus)
}

func TestTree_ScrollKeepsSelectionVisible(t *testing.T) {
	t.Parallel()
	var list []string
	for i := range 200 {
		list = append(list, fmt.Sprintf("запись %03d", i))
	}
	h := opened(t, &fakeVault{records: names(list...)})
	for _, height := range []int{24, 9, 40} {
		h.send(tea.WindowSizeMsg{Width: 80, Height: height})
		for _, k := range []string{"home", "end", "up", "pgup", "home", "pgdown", "down"} {
			h.key(k)
			left := ""
			for _, line := range strings.Split(h.screen(), "\n") {
				left += string([]rune(line)[:28]) + "\n"
			}
			require.Contains(t, left, h.selected(), "%d %s", height, k)
		}
	}
}

func TestTree_Filter(t *testing.T) {
	t.Parallel()
	h := opened(t, &fakeVault{records: names("Работа/Почта", "Работа/VPN", "Банк")})
	h.key("end")
	assert.Equal(t, "Банк", h.selected())
	h.key("/")
	h.typeText("ПОЧ")
	h.see("Почта", "/ ПОЧ")
	h.dontSee("VPN", "Банк")
	h.key("enter")
	assert.Equal(t, "Работа/Почта", h.selected())
	h.key("esc")
	h.see("VPN", "Банк")
	assert.Equal(t, "Работа/Почта", h.selected())
	assert.False(t, h.quit)

	// Русская раскладка: «/» дает точку, Ctrl+F дает Ctrl+а.
	h.key(".")
	assert.Equal(t, focusFilter, h.m.focus)
	h.key("esc", "ctrl+а")
	assert.Equal(t, focusFilter, h.m.focus)
	h.typeText("нет такого")
	h.see("Ничего не найдено")
	h.key("esc")
	assert.Equal(t, "Работа/Почта", h.selected())
}

func TestForm_AddEditSave(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("Работа/Почта")}
	h := opened(t, vault)
	h.key("left", "f3")
	assert.Equal(t, "Работа/", h.selected())
	h.typeText("Сеть")
	h.key("enter")
	h.typeText("user")
	h.key("enter")
	h.typeText("s3cret")
	h.dontSee("s3cret")
	h.key("f4")
	h.see("s3cret", "изменена *")
	h.key("tab")
	h.typeText("раз")
	h.key("enter")
	h.typeText("два")
	h.key("tab", "tab")
	h.typeText("987")
	h.key("ctrl+ы") // Ctrl+S на русской раскладке
	h.see("Запись сохранена", "Сеть")
	rec := vault.records[1]
	rec.ID, rec.Pending, rec.Revision = "", false, ""
	assert.Equal(t, keeper.Record{Name: "Работа/Сеть", Login: "user", Password: "s3cret", Data: "раз\nдва", CardCVC: "987"}, rec)
	assert.Equal(t, "Работа/Сеть", h.selected())
	assert.False(t, h.m.form.dirty())
	h.dontSee("↑", "не отправлено") // без сервера отметок нет
}

func TestForm_MaskedOnOtherRecord(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: []keeper.Record{{ID: "1", Name: "a", Password: "пароль-а", CardCVC: "111"}, {ID: "2", Name: "b", Password: "пароль-б"}}}
	h := opened(t, vault)
	h.dontSee("пароль-а", "111")
	h.key("f4")
	h.see("пароль-а", "111")
	h.key("down")
	h.dontSee("пароль-б")
}

func TestForm_UnsavedPrompt(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a", "b")}
	h := opened(t, vault)
	edit := func(text string) {
		h.key("enter", "tab")
		h.typeText(text)
		h.key("esc")
	}
	edit("1")
	h.key("down")
	h.see("Несохраненные изменения", "Сохранить", "Не сохранять", "Отмена")
	h.key("esc")
	assert.Equal(t, "a", h.selected())
	assert.True(t, h.m.form.dirty())

	h.key("down", "enter")
	assert.Equal(t, "b", h.selected())
	assert.Equal(t, "логин a1", vault.records[0].Login)

	edit("2")
	h.key("up", "right", "enter")
	assert.Equal(t, "a", h.selected())
	assert.Equal(t, "логин b", vault.records[1].Login)

	for _, k := range []string{"esc", "ctrl+c", "ctrl+с", "f3", "f8", "f12"} {
		edit("3")
		h.key(k)
		h.see("Несохраненные изменения")
		assert.False(t, h.quit)
		h.key("esc")
		h.key("ctrl+z", "left", "enter")
		require.False(t, h.m.form.dirty())
	}
	edit("4")
	h.key("esc", "enter")
	assert.True(t, h.quit)
	assert.Equal(t, "логин a14", vault.records[0].Login)
}

func TestForm_QuitClean(t *testing.T) {
	t.Parallel()
	h := opened(t, &fakeVault{records: names("a")})
	h.key("esc")
	assert.True(t, h.quit)
	assert.Error(t, h.m.session.ctx.Err())
}

func TestForm_SaveErrorKeepsEdits(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a", "b"), saveErr: errors.New("диск полон\x1b[2J")}
	h := opened(t, vault)
	h.key("enter")
	h.typeText("!")
	h.key("esc", "esc", "enter")
	h.see("Запись не сохранена: диск полон")
	assert.False(t, h.quit)
	assert.Equal(t, "a!", h.selected())
	assert.True(t, h.m.form.dirty())
}

func TestForm_TypingDuringSave(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a")}
	h := opened(t, vault)
	h.key("enter")
	h.typeText("1")
	h.hold = true
	h.key("f2")
	h.typeText("2")
	h.key("esc", "ctrl+c") // выход ждет сохранения
	h.see("Выход после завершения")
	h.release()
	assert.Equal(t, "a1", vault.records[0].Name)
	assert.Equal(t, "a12", h.selected())
	h.see("Несохраненные изменения")
	assert.False(t, h.quit)
}

func TestForm_ForcedQuitDuringSave(t *testing.T) {
	t.Parallel()
	h := opened(t, &fakeVault{records: names("a")})
	h.key("enter")
	h.typeText("1")
	h.hold = true
	h.key("f2", "ctrl+c", "ctrl+c")
	assert.Error(t, h.m.session.ctx.Err())
}

func TestDelete(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a", "b", "c")}
	h := opened(t, vault)
	h.key("down", "delete")
	h.see("Удалить «b»?")
	h.key("enter") // по умолчанию выбрана отмена
	assert.Len(t, vault.records, 3)
	h.key("f8", "left", "enter")
	h.see("Запись удалена")
	h.dontSee("другом устройстве")
	assert.Len(t, vault.records, 2)
	assert.Equal(t, "c", h.selected())

	vault.deleteErr = errors.New("сбой")
	h.key("f8", "left", "enter")
	h.see("Запись не удалена: сбой")
	assert.Equal(t, "c", h.selected())
}

func TestDraft_Discard(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a")}
	h := opened(t, vault)
	h.key("f3", "f8")
	assert.Equal(t, "a", h.selected())
	h.key("insert")
	h.typeText("x")
	h.key("f8", "right", "enter")
	assert.Equal(t, "a", h.selected())
	assert.Nil(t, h.m.dialog)
	assert.Len(t, vault.records, 1)
}

func TestPaste(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("длинный текст 0123456789 ", 200) // 5000 символов
	vault := &fakeVault{records: names("a")}
	h := opened(t, vault)
	h.key("enter")
	h.send(tea.PasteMsg{Content: long})
	h.key("tab", "tab")
	h.burst(long)
	h.key("tab")
	h.burst(strings.ReplaceAll(long, "0", "\r"))
	h.key("tab")
	h.send(tea.PasteMsg{Content: "1234\r\n5678\n"})
	h.see("Переводы строк при вставке удалены")
	h.key("f2")
	rec := vault.records[0]
	assert.Equal(t, "a"+long, rec.Name)
	assert.Equal(t, long, rec.Password)
	assert.Equal(t, strings.ReplaceAll(long, "0", "\n"), rec.Data)
	assert.Equal(t, "12345678", rec.CardNumber)
}

func TestPaste_PlainNewlines(t *testing.T) {
	t.Parallel()
	h := opened(t, &fakeVault{records: names("a")})
	h.key("enter")
	h.burst("b\rc\r\rd")
	assert.Equal(t, "abcd", h.selected())
	assert.Equal(t, fieldName, h.m.form.focus)
	h.burst("e\r") // Enter в конце срабатывает как обычно
	assert.Equal(t, "abcde", h.selected())
	assert.Equal(t, fieldLogin, h.m.form.focus)
}

func TestForm_UntouchedFieldsKeepRawValue(t *testing.T) {
	t.Parallel()
	raw := keeper.Record{ID: "1", Name: "a", Password: "p\tq\x01", Data: "x\r\n\ty", CardOwner: "и\nя"}
	vault := &fakeVault{records: []keeper.Record{raw}}
	h := opened(t, vault)
	assert.False(t, h.m.form.dirty())
	h.key("enter")
	h.typeText("1")
	h.key("f2")
	got := vault.records[0]
	got.Pending, got.Revision = false, ""
	raw.Name = "a1"
	assert.Equal(t, raw, got)
	h.key("tab", "tab")
	h.typeText("!")
	h.see("управляющие символы")
}

func TestData_HugeIsReadOnly(t *testing.T) {
	t.Parallel()
	data := strings.Repeat("s\n", maxDataLines)
	f := newAreaField("Описание")
	f.set(data)
	f.focus()
	assert.Contains(t, f.update(tea.KeyPressMsg{Code: 'x', Text: "x"}), "нельзя изменить")
	assert.Contains(t, f.paste("x"), "нельзя изменить")
	assert.Empty(t, f.update(tea.KeyPressMsg{Code: tea.KeyDown}))
	assert.Equal(t, data, f.value())

	f.set("a")
	assert.Contains(t, f.paste(data), "Не вставлено")
	assert.Equal(t, "a", f.value())
}

func TestFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	src := filepath.Join(home, "док.txt")
	require.NoError(t, os.WriteFile(src, []byte("x"), 0o600))
	vault := &fakeVault{records: names("a", "b")}
	h := opened(t, vault)

	h.key("f9")
	h.see("У записи нет файла")
	h.key("f6")
	h.typeText("~/нет")
	h.key("enter")
	h.see("Файл или каталог не найден")
	h.key("ctrl+u")
	h.typeText("~")
	h.key("enter")
	h.see("не обычный файл")
	h.typeText("/док.txt")
	h.key("enter")
	h.see("док.txt (прикрепится", "изменена *")
	assert.Zero(t, vault.count("save"))
	h.key("f9")
	h.see("сначала сохраните")
	h.key("f2")
	assert.Equal(t, "док.txt", vault.records[0].FileName)

	h.key("f9")
	h.see("~/док.txt", "расшифрованном")
	h.key("enter")
	h.see("Файл уже существует", "Заменить ~"+string(filepath.Separator)+"док.txt?")
	h.key("enter") // отмена по умолчанию
	assert.Zero(t, vault.count("export"))
	h.key("enter", "left", "enter")
	h.see("Сохранено:")
	got, err := os.ReadFile(src)
	require.NoError(t, err)
	assert.Equal(t, "файл id-0", string(got))

	h.key("tab", "shift+tab", "shift+tab", "enter")
	h.see("Заменить", "Открепить")
	h.key("down", "down", "enter")
	h.see("открепится")
	h.key("f2")
	assert.Empty(t, vault.records[0].FileName)
}

func TestBackupAndImport(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	vault := &fakeVault{records: names("a"), backupPass: "старый пароль"}
	h := opened(t, vault)
	h.key("f12")
	h.see("единственная", "~/gophkeeper-")
	h.key("enter")
	h.see("Сохранено:", ".backup")
	found, _ := filepath.Glob(filepath.Join(home, "*.backup"))
	require.Len(t, found, 1)

	h.key("ctrl+l")
	h.typeText(found[0])
	h.key("enter")
	h.typeText("не тот")
	h.key("enter")
	h.see("не подходит к этой копии")
	h.key("ctrl+u")
	h.typeText("старый пароль")
	h.key("enter")
	h.see("Добавлено записей: 2", "импорт 1")

	// Прерывание долгой операции.
	h.key("f12", "end")
	h.typeText("2")
	h.hold = true
	h.key("enter")
	h.see("Резервное копирование")
	h.key("f3", "x") // на время операции другие действия закрыты
	assert.False(t, h.m.form.draft)
	h.key("esc")
	h.release()
	h.see("Операция прервана")
}

func TestChangeMaster(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a")}
	h := opened(t, vault)
	h.key("f1", "end")
	for range 2 {
		h.key("up")
	}
	h.see("Сменить мастер-пароль")
	h.key("enter")
	h.see("На других устройствах", "Старые резервные")
	h.typeText("ошибка")
	h.key("enter")
	h.typeText("новый-пароль")
	h.key("enter")
	h.typeText("новый-пароль")
	h.key("enter")
	h.see("введен неверно")
	h.key("ctrl+u")
	h.typeText(testMaster)
	h.key("enter", "enter", "enter")
	h.see("Мастер-пароль изменен")
	assert.Equal(t, "новый-пароль", vault.master)
}

func TestMenu_RunsEveryAction(t *testing.T) {
	t.Parallel()
	for i := range newActions() {
		h := opened(t, &fakeVault{records: names("a"), status: online()})
		h.key("ctrl+л") // Ctrl+K
		h.see("Команды")
		for range i {
			h.key("down")
		}
		h.key("enter")
		h.screen()
	}
}

func TestNoServer_NoSync(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a")}
	h := opened(t, vault)
	h.key("enter")
	h.typeText("1")
	h.key("f2", "f5")
	h.see("Сервер не подключен")
	assert.Zero(t, vault.count("sync"))
	assert.NotContains(t, h.ticks, syncInterval)
}

func TestSync_StatusAndBackoff(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a"), status: online()}
	vault.syncErr = fmt.Errorf("dial: %w", keeper.ErrOffline)
	h := opened(t, vault)
	h.see("офлайн", "не было")
	h.fire(30 * time.Second)
	h.fire(60 * time.Second)
	h.fire(120 * time.Second)
	h.fire(240 * time.Second)
	h.fire(300 * time.Second)

	h.key("enter")
	h.typeText("1")
	h.key("f2")
	h.see("не отправлено: 1", "↑")
	vault.syncErr = errors.New("внутренняя \x1b]0;ошибка\x07 сервера")
	h.key("f5")
	h.see("Синхронизация: внутренняя")
	vault.syncErr = nil
	h.key("f5")
	h.see("онлайн", "Синхронизировано", "синхр.: "+time.Now().Format("15:04"))
	h.dontSee("не отправлено", "↑")
	h.fire(30 * time.Second)
}

func TestSync_NeverConcurrent(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a"), status: online()}
	h := opened(t, vault)
	h.hold = true
	h.key("f5", "f5", "f5")
	assert.Len(t, h.held, 1)
	h.release()
	assert.Equal(t, 3, vault.count("sync")) // при открытии, по клавише и отложенная
	assert.Equal(t, 1, vault.maxSyncing)
}

// change имитирует правку на другом устройстве.
func change(id string, fn func(r *keeper.Record)) func(f *fakeVault) {
	return func(f *fakeVault) {
		if i := f.index(id); i >= 0 {
			fn(&f.records[i])
			f.revs++
			f.records[i].Revision = fmt.Sprintf("remote-%d", f.revs)
		}
	}
}

func remove(id string) func(f *fakeVault) {
	return func(f *fakeVault) {
		i := f.index(id)
		f.records = append(f.records[:i:i], f.records[i+1:]...)
	}
}

func TestSync_UpdatesCleanRecordAndKeepsSelection(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a", "b"), status: online()}
	h := opened(t, vault)
	h.key("down")
	vault.onSync = change("id-1", func(r *keeper.Record) { r.Name, r.Login = "0/переименована", "новый" })
	vault.syncRes = keeper.SyncResult{Conflicts: 2}
	h.key("f5")
	h.see("переименована", "новый", "Конфликтов: 2, сохранены обе версии")
	assert.Equal(t, "0/переименована", h.selected())
	assert.Equal(t, recordKey("id-1"), h.m.tree.key())
}

func TestSync_ChangedWhileEditing(t *testing.T) {
	t.Parallel()
	for _, save := range []string{"поверх", "новая", "отмена"} {
		vault := &fakeVault{records: names("a"), status: online()}
		h := opened(t, vault)
		h.key("enter", "tab")
		h.typeText("мое")
		vault.onSync = change("id-0", func(r *keeper.Record) { r.Login, r.Password = "чужое", "чужой пароль" })
		h.key("f5")
		h.see("Запись изменена на другом устройстве", "логин aмое")
		assert.Equal(t, focusForm, h.m.focus)

		h.key("f2")
		h.see("Сохранить поверх", "Сохранить как новую")
		switch save {
		case "поверх":
			h.key("left", "left", "enter")
			require.Len(t, vault.records, 1)
			assert.Equal(t, "логин aмое", vault.records[0].Login)
			assert.Equal(t, "чужой пароль", vault.records[0].Password)
		case "новая":
			h.key("left", "enter")
			require.Len(t, vault.records, 2)
			assert.Equal(t, "чужое", vault.records[0].Login)
			assert.Equal(t, "логин aмое", vault.records[1].Login)
		default:
			h.key("enter")
			assert.True(t, h.m.form.dirty())
			assert.Equal(t, "чужое", vault.records[0].Login)
		}
	}
}

func TestSync_DeletedWhileEditing(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a", "b"), status: online()}
	vault.records[0].FileName = "f.txt"
	h := opened(t, vault)
	h.key("enter")
	h.typeText("1")
	vault.onSync = remove("id-0")
	h.key("f5")
	h.see("удалена на другом", "Новая запись", "a1", "Прикрепленный файл удален")
	h.key("f2")
	require.Len(t, vault.records, 2)
	assert.Equal(t, "a1", vault.records[1].Name)
	assert.Empty(t, vault.records[1].FileName)
}

func TestSync_DeletedCleanMovesFocusToTree(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a", "b"), status: online()}
	h := opened(t, vault)
	h.key("enter")
	vault.onSync = remove("id-0")
	h.key("f5")
	h.see("Запись удалена на другом устройстве")
	assert.Equal(t, focusTree, h.m.focus)
	assert.Equal(t, "b", h.selected())
	h.typeText("xyz")
	assert.Equal(t, "b", h.selected())
}

func TestSync_DeletedWhileAttaching(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a", "b"), status: online()}
	src := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(src, nil, 0o600))
	h := opened(t, vault)
	h.key("f6")
	h.typeText(src)
	vault.onSync = remove("id-0")
	h.fire(syncInterval)
	h.key("enter")
	h.see("Файл не прикреплен")
	assert.False(t, h.m.form.dirty())
}

// Снимок синхронизации, сделанный до сохранения, приходит после него.
func TestSync_StaleSnapshotIgnored(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a"), status: online()}
	h := opened(t, vault)
	stale := syncedMsg{epoch: h.m.sync.epoch, snap: h.m.session.snapshot()}
	h.key("enter")
	h.typeText("1")
	h.hold = true
	h.key("f2")
	h.release()
	h.m.sync.running, h.m.sync.cancel = true, func() {}
	h.send(stale)
	assert.Equal(t, "a1", h.selected())
	h.dontSee("другом устройстве")
}

// Снимок с собственным сохранением приходит раньше ответа Save.
func TestSync_OwnSaveSeenBeforeReply(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a"), status: online()}
	h := opened(t, vault)
	h.key("enter")
	h.typeText("1")
	h.hold = true
	h.key("f2")
	require.Len(t, h.held, 1)
	reply := h.held[0]()
	h.held = nil
	h.m.sync.running, h.m.sync.cancel = true, func() {}
	h.send(syncedMsg{epoch: h.m.sync.epoch, snap: h.m.session.snapshot()})
	h.dontSee("другом устройстве")
	h.send(reply)
	h.see("Запись сохранена")
	h.dontSee("другом устройстве")
	assert.False(t, h.m.form.dirty())
}

func TestSave_NotFound(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a")}
	h := opened(t, vault)
	h.key("enter")
	h.typeText("1")
	vault.records = nil
	h.key("f2")
	h.see("Запись не найдена", "Новая запись")
	h.key("f2")
	require.Len(t, vault.records, 1)
	assert.Equal(t, "a1", vault.records[0].Name)
}

func TestSanitizedView(t *testing.T) {
	t.Parallel()
	evil := "\x1b[2Jзло\x1b]0;t\x07\n\u202eabc"
	vault := &fakeVault{status: online(), records: []keeper.Record{{
		ID: "1", Name: evil, Login: evil, Password: evil, Data: evil, FileName: evil,
	}}}
	vault.status.Address = evil
	h := opened(t, vault)
	for _, k := range []string{"f4", "f10", "esc", "f8"} {
		h.key(k)
		raw := strings.Join(h.m.render(), "")
		assert.NotContains(t, raw, "\x1b[2J")
		assert.NotContains(t, raw, "\x1b]")
		assert.NotContains(t, raw, "\x07")
	}
}

func TestTinySizes(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a/b/очень длинное имя записи", "世界 🎉"), status: online()}
	vault.connect = func(keeper.ServerConfig) error {
		return &keeper.UntrustedCertError{Fingerprint: "AB:CD", Previous: "EF:01"}
	}
	h := opened(t, vault)
	sizes := func() {
		for w := 0; w <= 90; w += 1 + w/12 {
			for _, height := range []int{0, 1, 2, 4, 5, 6, 8, 11, 12, 20, 24} {
				h.send(tea.WindowSizeMsg{Width: w, Height: height})
			}
		}
	}
	sizes()
	h.key("enter")
	sizes()
	h.key("tab", "tab", "tab")
	h.typeText("много\tтекста")
	sizes()
	for _, k := range []string{"f1", "f10", "f8", "f6"} {
		h.key(k)
		sizes()
		h.key("esc")
	}
	h2 := newHarness(t, &fakeVault{})
	h2.key("enter")
	for w := range 40 {
		h2.send(tea.WindowSizeMsg{Width: w, Height: w / 3})
	}
}

// Случайные клавиши и ответы в произвольном порядке не ломают модель.
func TestRandomKeys(t *testing.T) {
	t.Parallel()
	keys := []string{
		"enter", "tab", "shift+tab", "esc", "up", "down", "left", "right", "space", "delete", "insert", "backspace",
		"f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9", "f10", "f12", "ctrl+z", "ctrl+f", "ctrl+l", "ctrl+x", "a", "ж", "/",
	}
	for seed := range uint64(8) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewPCG(seed, 1))
			h := opened(t, &fakeVault{records: names("a/x", "a/y", "b", "c/d/e"), status: online()})
			for range 200 {
				h.hold = rnd.IntN(3) > 0
				h.key(keys[rnd.IntN(len(keys))])
				if len(h.held) > 0 && rnd.IntN(3) == 0 {
					i := rnd.IntN(len(h.held))
					cmd := h.held[i]
					h.held = append(h.held[:i:i], h.held[i+1:]...)
					hold := h.hold
					h.hold = false
					h.run(cmd)
					h.hold = hold
				}
				require.LessOrEqual(t, h.vault.maxSyncing, 1)
				if h.m.session.ctx.Err() != nil {
					break
				}
			}
		})
	}
}

func TestSync_Cancelled(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{status: online()}
	h := opened(t, vault)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	h.send(h.m.session.sync(ctx, 0)())
	h.dontSee("Операция прервана")
}

func TestField_ResizeKeepsTextVisible(t *testing.T) {
	t.Parallel()
	h := opened(t, &fakeVault{records: names(strings.Repeat("abcdefghij", 30))})
	h.send(tea.WindowSizeMsg{Width: 40, Height: 12})
	h.key("enter")
	h.see("hijabcdefghij")
	h.send(tea.WindowSizeMsg{Width: 110, Height: 30})
	h.see(strings.Repeat("abcdefghij", 5))
}

func TestField_LongValueVisibleWhenBlurred(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("abcdefghij", 30)
	h := opened(t, &fakeVault{records: []keeper.Record{{ID: "1", Name: "a", Login: "xy"}, {ID: "2", Name: "b", Login: long}}})
	h.key("down")
	h.see(long[:33])
	h.key("enter", "tab", "tab")
	h.see(long[:33])
}

// Чужая правка попала в хранилище, а список в интерфейсе еще прежний.
func TestSave_ErrChanged(t *testing.T) {
	t.Parallel()
	setup := func() (*harness, *fakeVault) {
		vault := &fakeVault{records: names("a", "b")}
		h := opened(t, vault)
		h.key("enter", "tab")
		h.typeText("мое")
		change("id-0", func(r *keeper.Record) { r.Login, r.Password = "чужое", "чужой пароль" })(vault)
		h.key("f2")
		h.see("Сохранить поверх", "Сохранить как новую")
		assert.Equal(t, "чужое", vault.records[0].Login)
		return h, vault
	}

	h, vault := setup()
	h.key("enter") // отмена
	assert.True(t, h.m.form.dirty())
	h.key("f2", "left", "left", "enter")
	assert.Equal(t, "логин aмое", vault.records[0].Login)
	assert.Equal(t, "чужой пароль", vault.records[0].Password)
	assert.False(t, h.m.form.dirty())

	h, vault = setup()
	h.key("left", "enter")
	require.Len(t, vault.records, 3)
	assert.Equal(t, "чужое", vault.records[0].Login)

	// Пока вопрос открыт, запись изменили еще раз: спрашиваем заново.
	h, vault = setup()
	change("id-0", func(r *keeper.Record) { r.CardOwner = "третья версия" })(vault)
	h.key("left", "left", "enter")
	h.see("Сохранить поверх")
	assert.Equal(t, "чужое", vault.records[0].Login)
	h.key("left", "left", "enter")
	assert.Equal(t, "логин aмое", vault.records[0].Login)
	assert.Equal(t, "третья версия", vault.records[0].CardOwner)
}

func TestSync_ChangedAgainWhileAsking(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a"), status: online()}
	h := opened(t, vault)
	h.key("enter", "tab")
	h.typeText("мое")
	vault.onSync = change("id-0", func(r *keeper.Record) { r.Password = "вторая" })
	h.key("f5", "f2")
	vault.onSync = change("id-0", func(r *keeper.Record) { r.Password = "третья" })
	h.fire(syncInterval)
	saves := vault.count("save")
	h.key("left", "left", "enter")
	assert.Equal(t, saves, vault.count("save"), "показанная версия устарела")
	h.see("Сохранить поверх")
}

func TestSync_FileReplacedUnderSameName(t *testing.T) {
	t.Parallel()
	vault := &fakeVault{records: names("a"), status: online()}
	vault.records[0].FileName = "f.txt"
	h := opened(t, vault)
	h.key("enter")
	h.typeText("1")
	vault.onSync = change("id-0", func(*keeper.Record) {})
	h.key("f5")
	h.see("Запись изменена на другом устройстве")
	h.key("f2")
	h.see("Сохранить поверх")
}

func TestVaultErrorHints(t *testing.T) {
	t.Parallel()
	assert.Contains(t, errText(keeper.ErrMasterChange), "Сменить мастер-пароль")
	assert.True(t, needsUser(fmt.Errorf("x: %w", keeper.ErrKeyChanged)))
	assert.Contains(t, errText(vault.ErrDamaged), "хранилище повреждено")
	missing := errors.Join(errors.New("первая"), fmt.Errorf("запись %q: %w", "Банк", keeper.ErrFileMissing))
	assert.Equal(t, `первая; запись "Банк": файл еще не загружен на это устройство. Синхронизируйте записи: F5`, errText(missing))
}

// Хранилище сообщает о причине один раз, она не должна пропасть незамеченной.
func TestSync_BackgroundErrorShownOnce(t *testing.T) {
	t.Parallel()
	fake := &fakeVault{records: names("a"), status: online()}
	h := opened(t, fake)
	fake.syncErr = keeper.ErrMasterChange
	h.fire(syncInterval)
	h.see("мастер-пароль аккаунта уже изменен", "F1")
	fake.syncErr = nil
	h.fire(syncInterval)
	h.see("мастер-пароль аккаунта уже изменен", "онлайн")

	fake.syncErr = keeper.ErrKeyChanged
	h.fire(syncInterval)
	h.see("подключите сервер", "F10", "синхронизация остановлена")
	assert.NotContains(t, h.ticks, syncInterval)
}
