package tuiclient

import (
	"slices"
	"unicode"

	tea "charm.land/bubbletea/v2"
)

// Раскладки, по которым Ctrl с русской буквой приводится к латинской.
var (
	cyrillicKeys = []rune("йцукенгшщзхъфывапролджэячсмитьбю")
	latinKeys    = []rune("qwertyuiop[]asdfghjkl;'zxcvbnm,.")
)

// action команда, доступная по клавише и из меню.
type action struct {
	keys  []string
	hint  string // клавиши в меню
	label string
	run   func(m *model) tea.Cmd
}

// newActions возвращает команды главного экрана. Одиночных букв среди клавиш нет,
// иначе они мешали бы вводу текста и вставке без bracketed paste.
func newActions() []action {
	return []action{
		{[]string{"f2", "ctrl+s"}, "F2, Ctrl+S", "Сохранить запись", func(m *model) tea.Cmd { return m.save(nil) }},
		{[]string{"f3", "ctrl+n"}, "F3, Ctrl+N", "Новая запись", (*model).addRecord},
		{[]string{"ctrl+z"}, "Ctrl+Z", "Отменить изменения", (*model).askRevert},
		{[]string{"f8"}, "F8, Del в списке", "Удалить запись", (*model).askDelete},
		{[]string{"f4", "ctrl+p"}, "F4, Ctrl+P", "Показать или скрыть пароль и CVC", (*model).toggleReveal},
		{[]string{"ctrl+f"}, "Ctrl+F, / в списке", "Поиск по имени", (*model).openFilter},
		{[]string{"f6", "ctrl+o"}, "F6, Ctrl+O", "Прикрепить файл", (*model).askAttach},
		{[]string{"f7"}, "F7", "Открепить файл", (*model).detach},
		{[]string{"f9"}, "F9", "Сохранить файл на диск", (*model).askExport},
		{[]string{"f12", "ctrl+b"}, "F12, Ctrl+B", "Создать резервную копию", (*model).askBackup},
		{[]string{"ctrl+l"}, "Ctrl+L", "Загрузить записи из копии", (*model).askImport},
		{[]string{"f10", "ctrl+t"}, "F10, Ctrl+T", "Сервер синхронизации", (*model).openServer},
		{[]string{"f5", "ctrl+r"}, "F5, Ctrl+R", "Синхронизировать", (*model).syncNow},
		{nil, "", "Сменить мастер-пароль", (*model).askMaster},
		{nil, "Ctrl+C", "Выйти", (*model).quit},
	}
}

// keyName возвращает имя клавиши, одинаковое для латинской и русской раскладки.
func keyName(msg tea.KeyPressMsg) string {
	if msg.Mod == tea.ModCtrl {
		code := unicode.ToLower(msg.Code)
		if i := slices.Index(cyrillicKeys, code); i >= 0 {
			code = latinKeys[i]
		}
		if code == 'm' || code == 'j' {
			return "enter"
		}
		if code > ' ' && code < unicode.MaxASCII {
			return "ctrl+" + string(code)
		}
	}
	if msg.Code == tea.KeyKpEnter {
		return "enter"
	}
	return msg.String()
}
