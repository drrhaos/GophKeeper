package tuiclient

import (
	"slices"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/atotto/clipboard"
)

const pageRows = 10

// target возвращает поле, в которое сейчас идет ввод, или nil.
func (m *model) target() *field {
	if d := m.top(); d != nil {
		if d.busy != "" {
			return nil
		}
		return d.input()
	}
	switch m.focus {
	case focusFilter:
		return m.filter
	case focusForm:
		return m.form.input()
	}
	return nil
}

// top возвращает окно, которое получает ввод, или nil.
func (m *model) top() *dialog {
	if m.dialog != nil {
		return m.dialog
	}
	return m.start
}

// insert вставляет текст в активное поле.
func (m *model) insert(text string, warning string) {
	f := m.target()
	if f == nil {
		return
	}
	if d := m.top(); d != nil {
		d.err = ""
	}
	m.fieldNote(joinNotes(f.paste(text), warning))
	m.filterChanged()
}

// fieldNote показывает предупреждение поля там, где его увидит пользователь.
func (m *model) fieldNote(text string) {
	if d := m.top(); d != nil {
		if text != "" {
			d.err = text
		}
		return
	}
	m.warn(text)
}

// burst вставка без bracketed paste: терминал присылает ее как быстрый набор.
// Текст копится и попадает в поле целиком, иначе длинная вставка тормозит экран.
type burst struct {
	text  string
	last  time.Time // время последней клавиши с текстом
	armed bool      // таймер окончания вставки запущен
	cr    bool      // последним был "\r", следующий "\n" относится к нему
	// enter отложен: внутри вставки в однострочное поле это перевод строки,
	// который нужно убрать, а в конце - обычное нажатие Enter.
	enter   bool
	dropped bool // переводы строк внутри вставки убраны
	quiet   bool // последнее сообщение только пополнило text
}

func (m *model) onKey(msg tea.KeyPressMsg) tea.Cmd {
	b := &m.burst
	name, now := keyName(msg), m.now()
	enter := name == "enter"
	f := m.target()
	if f != nil && !f.check && now.Sub(b.last) < burstGap && (msg.Text != "" || enter) {
		b.last, b.quiet = now, true
		switch {
		case !enter:
			b.text += msg.Text
			b.dropped = b.dropped || b.enter
			b.enter = false
		case !f.multi:
			b.enter = true
		case msg.Code != 'j' || !b.cr:
			b.text += "\n"
		}
		b.cr = enter && msg.Code != 'j'
		return m.armBurst()
	}
	cmd := m.flushBurst()
	b.cr = enter && msg.Code != 'j'
	if msg.Text != "" || (enter && f != nil && f.multi) {
		b.last = now
	}
	return tea.Batch(cmd, m.press(name, msg))
}

func (m *model) armBurst() tea.Cmd {
	if m.burst.armed {
		return nil
	}
	m.burst.armed = true
	return m.tick(burstGap, func(time.Time) tea.Msg { return burstMsg{} })
}

// onBurst завершает вставку, если новых клавиш больше нет.
func (m *model) onBurst() tea.Cmd {
	m.burst.armed = false
	if m.now().Sub(m.burst.last) < burstGap {
		return m.armBurst()
	}
	return m.flushBurst()
}

// flushBurst переносит накопленный текст в поле и выполняет отложенный Enter.
func (m *model) flushBurst() tea.Cmd {
	b := &m.burst
	text, enter, warning := b.text, b.enter, ""
	if b.dropped {
		warning = "Переводы строк при вставке удалены"
	}
	b.text, b.enter, b.dropped = "", false, false
	if text != "" {
		m.insert(text, warning)
	}
	if enter {
		return m.press("enter", tea.KeyPressMsg{Code: tea.KeyEnter})
	}
	return nil
}

func (m *model) press(name string, msg tea.KeyPressMsg) tea.Cmd {
	if name == "ctrl+c" {
		return m.quit()
	}
	if name == "ctrl+v" {
		if m.target() == nil {
			return nil
		}
		return func() tea.Msg {
			text, err := clipboard.ReadAll()
			return clipMsg{text: text, err: err}
		}
	}
	if d := m.top(); d != nil {
		return m.dialogKey(d, name, msg)
	}
	switch name {
	case "f1", "ctrl+k":
		return m.openMenu()
	case "ctrl+x":
		m.abortOp()
		return nil
	}
	for _, a := range m.actions {
		if slices.Contains(a.keys, name) {
			return a.run(m)
		}
	}
	switch m.focus {
	case focusFilter:
		return m.filterKey(name, msg)
	case focusForm:
		return m.formKey(name, msg)
	}
	return m.treeKey(name)
}

func (m *model) dialogKey(d *dialog, name string, msg tea.KeyPressMsg) tea.Cmd {
	if d.busy != "" {
		if name == "esc" {
			m.abortOp()
		}
		return nil
	}
	input := d.input()
	switch name {
	case "pgup":
		d.scroll++
		return nil
	case "pgdown":
		d.scroll = max(0, d.scroll-1)
		return nil
	}
	d.scroll = 0
	switch name {
	case "esc":
		if m.dialog == nil {
			return m.quit()
		}
		return m.closeDialog()
	case "tab", "down":
		d.setFocus(d.focus + 1)
		return nil
	case "shift+tab", "up":
		d.setFocus(d.focus - 1)
		return nil
	case "enter":
		if input == nil {
			if i := d.focus - len(d.inputs); i < len(d.buttons) {
				d.err = ""
				return d.buttons[i].run()
			}
			return nil
		}
		// На последнем поле Enter нажимает главную кнопку.
		if d.focus == len(d.inputs)-1 {
			d.err = ""
			return d.buttons[0].run()
		}
		d.setFocus(d.focus + 1)
		return nil
	}
	switch {
	case input == nil && name == "right":
		d.setFocus(d.focus + 1)
	case input == nil && name == "left":
		d.setFocus(d.focus - 1)
	case input != nil && input.check:
		if name == "space" {
			input.on = !input.on
		}
	case input != nil:
		d.err = ""
		m.fieldNote(input.update(msg))
	}
	return nil
}

func (m *model) formKey(name string, msg tea.KeyPressMsg) tea.Cmd {
	f := m.form
	input := f.input()
	switch name {
	case "esc":
		m.setFocus(focusTree)
		return nil
	case "tab":
		if f.focus == fieldFile {
			m.setFocus(focusTree)
			return nil
		}
		f.setFocus(f.focus + 1)
		return nil
	case "shift+tab":
		if f.focus == fieldName {
			m.setFocus(focusTree)
			return nil
		}
		f.setFocus(f.focus - 1)
		return nil
	case "up", "down":
		down := name == "down"
		if input != nil && !input.atEdge(down) {
			break
		}
		if down && f.focus < fieldFile {
			f.setFocus(f.focus + 1)
		} else if !down && f.focus > fieldName {
			f.setFocus(f.focus - 1)
		}
		return nil
	case "enter":
		if input == nil {
			return m.fileMenu()
		}
		if !input.multi {
			f.setFocus(f.focus + 1)
			return nil
		}
		msg = tea.KeyPressMsg{Code: tea.KeyEnter}
	}
	if input != nil {
		m.dropInfo()
		m.fieldNote(input.update(msg))
	}
	return nil
}

func (m *model) filterKey(name string, msg tea.KeyPressMsg) tea.Cmd {
	switch name {
	case "esc":
		m.clearFilter()
		return nil
	case "enter", "tab", "down":
		m.setFocus(focusTree)
		if key := m.tree.key(); key != "" && !m.form.dirty() {
			m.tree.want = key
		}
		return nil
	}
	m.fieldNote(m.filter.update(msg))
	m.filterChanged()
	return nil
}

func (m *model) filterChanged() {
	if m.filter.text() == m.tree.filter {
		return
	}
	m.tree.filter = m.filter.text()
	m.rebuildTree()
	m.showSelected()
}

func (m *model) clearFilter() {
	m.setFilter("")
	m.setFocus(focusTree)
	m.rebuildTree()
	m.showSelected()
}

func (m *model) treeKey(name string) tea.Cmd {
	row, ok := m.tree.row()
	total := len(m.tree.rows)
	switch name {
	case "esc":
		if m.tree.filter != "" {
			m.clearFilter()
			return nil
		}
		return m.quit()
	case "/", ".": // на русской раскладке клавиша «/» дает точку
		return m.openFilter()
	case "insert":
		return m.addRecord()
	case "delete":
		return m.askDelete()
	case "tab", "shift+tab":
		if m.form.active {
			m.form.focus = fieldName
			if name == "shift+tab" {
				m.form.focus = fieldFile
			}
			m.setFocus(focusForm)
		}
		return nil
	}
	if !ok {
		return nil
	}
	switch name {
	case "up":
		return m.moveTo((m.tree.cur - 1 + total) % total)
	case "down":
		return m.moveTo((m.tree.cur + 1) % total)
	case "pgup":
		return m.moveTo(max(0, m.tree.cur-pageRows))
	case "pgdown":
		return m.moveTo(min(total-1, m.tree.cur+pageRows))
	case "home":
		return m.moveTo(0)
	case "end":
		return m.moveTo(total - 1)
	case "enter":
		if row.folder != "" {
			return m.toggleFolder(row, !row.collapsed)
		}
		return m.editSelected()
	case "right":
		if row.folder != "" {
			if row.collapsed {
				return m.toggleFolder(row, false)
			}
			return m.moveTo(min(total-1, m.tree.cur+1))
		}
		return m.editSelected()
	case "left":
		if row.folder != "" && !row.collapsed && m.tree.filter == "" {
			return m.toggleFolder(row, true)
		}
		if i := m.tree.parent(); i >= 0 {
			return m.moveTo(i)
		}
	}
	return nil
}

// moveTo выбирает строку дерева, спросив о несохраненных изменениях.
func (m *model) moveTo(i int) tea.Cmd {
	key := m.tree.rows[i].key()
	if i == m.tree.cur && !m.form.draft {
		return nil
	}
	return m.guard(func() tea.Cmd {
		m.dropInfo()
		m.tree.want = key
		m.form.clear()
		m.rebuildTree()
		m.showSelected()
		return nil
	})
}

// editSelected переводит ввод в поля выбранной записи.
func (m *model) editSelected() tea.Cmd {
	row, _ := m.tree.row()
	edit := func() tea.Cmd {
		if m.form.active {
			m.form.focus = fieldName
			m.setFocus(focusForm)
		}
		return nil
	}
	if !m.form.draft && m.form.active && m.form.base.ID == row.uuid {
		return edit()
	}
	return m.guard(func() tea.Cmd {
		m.tree.want = row.key()
		m.form.clear()
		m.rebuildTree()
		m.showSelected()
		return edit()
	})
}

func (m *model) toggleFolder(row treeRow, collapse bool) tea.Cmd {
	if m.tree.filter != "" {
		m.info("При поиске папки раскрыты. Сбросить поиск: Esc")
		return nil
	}
	return m.guard(func() tea.Cmd {
		if collapse {
			m.tree.collapsed[row.folder] = true
		} else {
			delete(m.tree.collapsed, row.folder)
		}
		m.tree.want = row.key()
		m.rebuildTree()
		m.showSelected()
		return nil
	})
}
