package tuiclient

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"gophkeeper/internal/client/keeper"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

// Цвета берутся из палитры терминала и видны на светлом и темном фоне.
var (
	stylePlain       = lipgloss.NewStyle()
	styleTitle       = lipgloss.NewStyle().Bold(true)
	styleLabel       = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	styleFocusLabel  = lipgloss.NewStyle().Foreground(lipgloss.Color("6")).Bold(true).Underline(true)
	styleFolder      = lipgloss.NewStyle().Bold(true)
	styleSelected    = lipgloss.NewStyle().Reverse(true)
	styleCurrent     = lipgloss.NewStyle().Underline(true)
	styleBorder      = lipgloss.NewStyle().Faint(true)
	styleFocusBorder = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	styleWarn        = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	styleError       = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	styleHelp        = lipgloss.NewStyle().Faint(true)
)

const (
	labelWidth  = 15
	minSplit    = 60 // уже этой ширины видна только одна панель
	maxNoteRows = 3
	minWidth    = 12
	minHeight   = 5
)

// geometry размеры частей экрана.
type geometry struct {
	note  []string
	panes int // высота панелей вместе с рамкой
	help  bool
	left  int // ширина списка, 0 если он скрыт
	right int
}

func (m *model) geometry() geometry {
	g := geometry{help: m.height >= 12}
	if m.note != "" {
		rows := min(maxNoteRows, max(1, m.height/8))
		lines := wrapText(clean(m.note), m.width)
		if len(lines) > rows {
			// Не поместившийся остаток отмечаем многоточием.
			lines = append(lines[:rows-1], ansi.Truncate(strings.Join(lines[rows-1:], " "), m.width, "…"))
		}
		g.note = lines
	} else if m.height >= 20 {
		g.note = []string{""} // место под сообщение, чтобы экран не прыгал
	}
	g.panes = m.height - len(g.note) - 1
	if g.help {
		g.panes--
	}
	switch {
	case m.width >= minSplit:
		g.left = min(max(24, m.width*35/100), 50)
		g.right = m.width - g.left
	case m.focus == focusForm:
		g.right = m.width
	default:
		g.left = m.width
	}
	return g
}

// layout передает размеры полям ввода.
func (m *model) layout() {
	for d := m.dialog; d != nil; d = d.prev {
		d.resize(m.width)
	}
	if m.start != nil {
		m.start.resize(m.width)
	}
	g := m.geometry()
	m.filter.resize(max(1, g.left-4-2), 1)
	width := max(1, m.valueWidth(g))
	rows := g.panes - 2 - fieldCount + 1
	for _, f := range m.form.fields {
		f.resize(width, min(max(rows, 3), 20))
	}
}

// valueWidth возвращает ширину поля ввода в форме.
func (m *model) valueWidth(g geometry) int {
	inner := g.right - 4
	if inner < labelWidth*2 {
		return inner
	}
	return inner - labelWidth
}

// View рисует экран.
func (m *model) View() tea.View {
	// View вызывается на каждую клавишу. Пока копится вставка, экран не меняется.
	if !m.burst.quiet || m.screen == "" {
		m.screen = strings.Join(m.render(), "\n")
	}
	v := tea.NewView(m.screen)
	v.AltScreen = true
	return v
}

func (m *model) render() []string {
	if m.width < minWidth || m.height < minHeight {
		lines := make([]string, max(0, m.height))
		for i := range lines {
			lines[i] = fit("", m.width)
		}
		if len(lines) > 0 {
			lines[0] = fit("Окно мало", m.width)
		}
		return lines
	}
	screen := m.renderMain()
	if d := m.top(); d != nil {
		screen = overlay(screen, d.view(m.width, m.height), m.width)
	}
	return screen
}

func (m *model) renderMain() []string {
	lines := make([]string, 0, m.height)
	if m.start != nil {
		for range m.height {
			lines = append(lines, fit("", m.width))
		}
		return lines
	}
	g := m.geometry()
	var left, right []string
	if g.left > 0 {
		left = m.renderTree(g)
	}
	if g.right > 0 {
		right = m.renderForm(g)
	}
	for i := range g.panes {
		line := ""
		if left != nil {
			line += left[i]
		}
		if right != nil {
			line += right[i]
		}
		lines = append(lines, line)
	}
	style := []lipgloss.Style{stylePlain, styleWarn, styleError}[m.noteLevel]
	for _, note := range g.note {
		lines = append(lines, style.Render(fit(note, m.width)))
	}
	lines = append(lines, styleSelected.Render(fit(" "+m.syncText(), m.width)))
	if g.help {
		lines = append(lines, styleHelp.Render(fit(m.helpText(), m.width)))
	}
	return lines
}

// pane дополняет содержимое до высоты панели и рисует рамку.
func pane(title string, lines []string, width int, height int, focused bool) []string {
	for len(lines) < height-2 {
		lines = append(lines, "")
	}
	return box(title, lines[:max(0, height-2)], width, focused)
}

func (m *model) renderTree(g geometry) []string {
	focused := m.focus != focusForm
	inner, height := g.left-4, g.panes-2
	var lines []string
	if m.focus == focusFilter || m.tree.filter != "" {
		lines = append(lines, styleLabel.Render("/ ")+m.filter.view(inner - 2)[0])
		height--
	}
	switch {
	case len(m.tree.rows) > 0:
		lines = append(lines, m.tree.view(inner, height, m.focus == focusTree && !m.form.draft)...)
	case m.tree.filter != "":
		lines = append(lines, "Ничего не найдено")
	default:
		lines = append(lines, "Записей нет.", "Добавить: F3")
	}
	return pane(fmt.Sprintf("Записи: %d", len(m.records)), lines, g.left, g.panes, focused)
}

func (m *model) renderForm(g geometry) []string {
	f := m.form
	focused := m.focus == focusForm
	if !f.active {
		text := "Выберите запись или добавьте новую: F3"
		if row, ok := m.tree.row(); ok && row.folder != "" {
			text = fmt.Sprintf("Папка %s\nЗаписей: %d\n\nEnter — свернуть или развернуть\nF3 — новая запись в этой папке", clean(row.folder), row.total)
		}
		return pane("", wrapText(text, g.right-4), g.right, g.panes, focused)
	}

	title := "Запись"
	if f.draft {
		title = "Новая запись"
	}
	if f.dirty() {
		title += " — изменена *"
	} else if f.base.Pending {
		title += " — не отправлена ↑"
	}

	width := m.valueWidth(g)
	stacked := width == g.right-4 // узкое окно: подпись над полем
	var lines []string
	cursor := 0
	for i := range fieldCount {
		label, value := "Файл", []string{m.fileText()}
		if i < fieldFile {
			label, value = f.fields[i].label, f.fields[i].view(width)
		}
		style := styleLabel
		if focused && i == f.focus {
			style = styleFocusLabel
			if i == fieldFile {
				value[0] = styleSelected.Render(fit(value[0], width))
			}
		}
		if stacked {
			lines = append(lines, style.Render(label))
		}
		if i == f.focus && focused {
			cursor = len(lines)
			for n, line := range value {
				if strings.Contains(line, "\x1b[7m") { // строка с курсором описания
					cursor += n
				}
			}
		}
		for n, line := range value {
			if !stacked {
				if n == 0 {
					line = style.Render(label) + strings.Repeat(" ", labelWidth-ansi.StringWidth(label)) + line
				} else {
					line = strings.Repeat(" ", labelWidth) + line
				}
			}
			lines = append(lines, line)
		}
	}
	return pane(title, window(lines, cursor, g.panes-2), g.right, g.panes, focused)
}

func (m *model) fileText() string {
	f := m.form
	name := clean(f.fileName)
	switch {
	case f.newFile != "":
		return name + " (прикрепится при сохранении)"
	case f.fileName == "" && f.base.FileName != "":
		return "нет (открепится при сохранении)"
	case f.fileName == "":
		return "нет"
	}
	return name
}

// syncText описывает состояние синхронизации.
func (m *model) syncText() string {
	s := m.status
	if !s.Connected {
		return "локально"
	}
	parts := []string{"офлайн"}
	switch {
	case m.sync.halted != nil:
		parts[0] = "синхронизация остановлена"
	case s.Online:
		parts[0] = "онлайн"
	case !m.sync.done:
		parts[0] = "подключение…"
	}
	if s.Pending > 0 {
		parts = append(parts, fmt.Sprintf("не отправлено: %d", s.Pending))
	}
	parts = append(parts, "синхр.: "+m.timeText(s.LastSync))
	if err := m.serverErr(); err != nil && !errors.Is(err, keeper.ErrOffline) {
		parts = append(parts, errText(err))
	}
	return strings.Join(parts, " │ ")
}

func (m *model) timeText(t time.Time) string {
	if t.IsZero() {
		return "не было"
	}
	t = t.Local()
	if t.Format(time.DateOnly) == m.now().Local().Format(time.DateOnly) {
		return t.Format("15:04")
	}
	return t.Format("02.01.2006 15:04")
}

// helpText возвращает подсказку по клавишам, которая помещается в строку.
func (m *model) helpText() string {
	items := []string{"F1 команды", "Enter открыть", "/ поиск", "F3 новая", "F8 удалить", "Esc выход", "F10 сервер", "F12 копия"}
	switch m.focus {
	case focusForm:
		items = []string{"F1 команды", "F2 сохранить", "Tab поле", "F4 показать", "F6 файл", "Esc к списку", "Ctrl+Z отменить"}
	case focusFilter:
		items = []string{"Enter к списку", "Esc сбросить"}
	}
	line := ""
	for _, item := range items {
		next := line + " " + item + " "
		if ansi.StringWidth(next) > m.width {
			break
		}
		line = next
	}
	return line
}
