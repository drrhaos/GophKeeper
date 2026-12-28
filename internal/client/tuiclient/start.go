package tuiclient

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"gophkeeper/internal/client/keeper"

	tea "charm.land/bubbletea/v2"
)

const (
	minMasterLen  = 8
	masterWarning = "Запомните мастер-пароль: восстановить его не сможет никто, без него данные потеряны."
)

// about возвращает строки о программе для экранов до открытия хранилища.
func (m *model) about() []string {
	return []string{
		fmt.Sprintf("Версия: %s, дата сборки: %s", m.opts.BuildVersion, m.opts.BuildDate),
		"Каталог данных: " + showPath(m.opts.DataDir),
	}
}

func (m *model) checkVault() tea.Cmd {
	m.start = &dialog{
		title: "GophKeeper", text: m.about(), busy: "Поиск хранилища…",
		buttons: []dialogButton{{label: "Закрыть", run: m.quit}},
	}
	return m.session.exists()
}

// onExists показывает экран входа или экран первого запуска. notice остается от
// неудачной операции, после которой хранилище искали заново.
func (m *model) onExists(msg existsMsg) tea.Cmd {
	d := &dialog{title: "GophKeeper", text: m.about(), err: m.startNotice}
	m.startNotice = ""
	switch {
	case msg.err != nil:
		d.err = "Не удалось проверить каталог данных: " + errText(msg.err)
		d.buttons = []dialogButton{{label: "Повторить", run: m.checkVault}}
	case msg.exists:
		d.inputs = []*field{newField("Мастер-пароль", true)}
		d.buttons = []dialogButton{{label: "Открыть", run: m.unlock}}
	default:
		d.text = append(d.text, "", "На этом устройстве еще нет хранилища.")
		d.vertical = true
		d.buttons = []dialogButton{
			{label: "Создать хранилище", run: m.askCreate},
			{label: "Восстановить из копии", run: m.askRestore},
		}
	}
	d.buttons = append(d.buttons, dialogButton{label: "Закрыть", run: m.quit})
	d.setFocus(0)
	m.start = d
	return nil
}

func (m *model) unlock() tea.Cmd {
	master := m.start.inputs[0].value()
	if master == "" {
		m.start.err = "Введите мастер-пароль"
		m.start.setFocus(0)
		return nil
	}
	return m.openVault(m.start, "Открытие хранилища", func(ctx context.Context) (keeper.Service, error) {
		return m.session.manager.Open(ctx, master)
	})
}

func (m *model) openVault(d *dialog, title string, fn func(ctx context.Context) (keeper.Service, error)) tea.Cmd {
	ctx, tick, ok := m.begin(opOpen, title, d)
	if !ok {
		return nil
	}
	return tea.Batch(tick, m.session.open(func() (keeper.Service, error) { return fn(ctx) }))
}

// checkMaster проверяет новый мастер-пароль в полях first и first+1.
func (d *dialog) checkMaster(first int) bool {
	master := d.inputs[first].value()
	switch {
	case utf8.RuneCountInString(master) < minMasterLen:
		d.err = fmt.Sprintf("Мастер-пароль должен быть не короче %d символов", minMasterLen)
	case master != d.inputs[first+1].value():
		d.err = "Мастер-пароли не совпадают"
		first++
	default:
		return true
	}
	d.setFocus(first)
	return false
}

func (m *model) askCreate() tea.Cmd {
	d := &dialog{
		title:  "Создать хранилище",
		alarm:  masterWarning,
		inputs: []*field{newField(fmt.Sprintf("Мастер-пароль, не короче %d символов", minMasterLen), true), newField("Повторите мастер-пароль", true)},
	}
	d.buttons = []dialogButton{
		{label: "Создать", run: func() tea.Cmd {
			if !d.checkMaster(0) {
				return nil
			}
			master := d.inputs[0].value()
			return m.openVault(d, "Создание хранилища", func(ctx context.Context) (keeper.Service, error) {
				return m.session.manager.Create(ctx, master)
			})
		}},
		{label: "Назад", run: m.closeDialog},
	}
	return m.openDialog(d, 0)
}

func (m *model) askRestore() tea.Cmd {
	d := &dialog{
		title:  "Восстановить из копии",
		text:   []string{"Хранилище откроется мастер-паролем, который действовал при создании копии."},
		inputs: []*field{newField("Путь к файлу копии", false), newField("Мастер-пароль копии", true)},
	}
	d.buttons = []dialogButton{
		{label: "Восстановить", run: func() tea.Cmd {
			path, master, ok := d.backupInputs()
			if !ok {
				return nil
			}
			return m.openVault(d, "Восстановление", func(ctx context.Context) (keeper.Service, error) {
				if err := checkSource(path); err != nil {
					return nil, err
				}
				return m.session.manager.Restore(ctx, path, master)
			})
		}},
		{label: "Назад", run: m.closeDialog},
	}
	return m.openDialog(d, 0)
}

// backupInputs читает путь к копии и ее мастер-пароль.
func (d *dialog) backupInputs() (path string, master string, ok bool) {
	path, err := expandPath(d.inputs[0].value())
	if err != nil {
		d.err = "Укажите путь к файлу копии"
		d.setFocus(0)
		return "", "", false
	}
	if master = d.inputs[1].value(); master == "" {
		d.err = "Введите мастер-пароль копии"
		d.setFocus(1)
		return "", "", false
	}
	return path, master, true
}

func (m *model) onOpened(msg openedMsg) tea.Cmd {
	d := m.endOp()
	if msg.err != nil {
		d.err = errText(msg.err)
		switch {
		case errors.Is(msg.err, keeper.ErrVaultExists), errors.Is(msg.err, keeper.ErrNoVault):
			// Каталог данных изменился, пока был открыт экран: выбираем его заново.
			m.startNotice = d.err
			m.dialog = nil
			return m.checkVault()
		case errors.Is(msg.err, keeper.ErrWrongMaster):
			d.setFocus(len(d.inputs) - 1)
		}
		return nil
	}
	m.start, m.dialog = nil, nil // вместе с экраном уходит мастер-пароль
	m.setFocus(focusTree)
	m.apply(msg.snap)
	if !m.status.Connected && len(m.records) > 0 {
		m.info("Записи хранятся только на этом диске. От его отказа защитит резервная копия (F12)")
	}
	return m.startSync()
}
