package tuiclient

import (
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// maxDataLines ограничение textarea: строки сверх 10000 она молча отбрасывает.
const maxDataLines = 9999

// field поле ввода: однострочное, многострочное или отметка.
type field struct {
	label  string
	check  bool
	on     bool // состояние отметки
	masked bool
	multi  bool
	input  textinput.Model
	area   textarea.Model

	// Виджеты убирают из текста табуляции и управляющие символы. Поэтому исходное
	// значение хранится отдельно и возвращается, пока пользователь не менял поле.
	raw      string
	shown    string
	readOnly bool
}

func newField(label string, masked bool) *field {
	f := &field{label: label, masked: masked, input: textinput.New()}
	f.input.Prompt = ""
	f.input.EchoCharacter = '•'
	styles := f.input.Styles()
	styles.Focused.Text, styles.Blurred.Text = lipgloss.NewStyle(), lipgloss.NewStyle()
	styles.Cursor.Blink = false
	f.input.SetStyles(styles)
	// Буфер обмена читает модель: ей нужно убрать переводы строк.
	f.input.KeyMap.Paste = key.NewBinding(key.WithDisabled())
	f.setReveal(false)
	return f
}

func newCheckField(label string) *field {
	f := newField(label, false)
	f.check = true
	return f
}

func newAreaField(label string) *field {
	f := &field{label: label, multi: true, area: textarea.New()}
	f.area.Prompt = ""
	f.area.ShowLineNumbers = false
	f.area.CharLimit = 0
	f.area.MaxHeight = 1000
	plain := textarea.StyleState{Selection: lipgloss.NewStyle().Reverse(true)}
	f.area.SetStyles(textarea.Styles{
		Focused: plain, Blurred: plain,
		Cursor: textarea.CursorStyle{Shape: tea.CursorBlock},
	})
	f.area.KeyMap.Paste = key.NewBinding(key.WithDisabled())
	// Эти сочетания меняют текст неожиданно для пользователя.
	f.area.KeyMap.TransposeCharacterBackward = key.NewBinding(key.WithDisabled())
	f.area.KeyMap.CapitalizeWordForward = key.NewBinding(key.WithDisabled())
	f.area.KeyMap.LowercaseWordForward = key.NewBinding(key.WithDisabled())
	f.area.KeyMap.UppercaseWordForward = key.NewBinding(key.WithDisabled())
	return f
}

func (f *field) text() string {
	if f.multi {
		return f.area.Value()
	}
	return f.input.Value()
}

// edited сообщает, менял ли пользователь текст после set.
func (f *field) edited() bool { return f.text() != f.shown }

// value возвращает значение без потерь: нетронутое поле отдает исходный текст.
func (f *field) value() string {
	if f.edited() {
		return f.text()
	}
	return f.raw
}

// set задает новое исходное значение.
func (f *field) set(v string) {
	f.raw = v
	if f.multi {
		f.area.SetValue(v)
		f.area.MoveToBegin()
		f.readOnly = strings.Count(v, "\n") >= maxDataLines
	} else {
		f.input.SetValue(strings.NewReplacer("\r", "", "\n", "").Replace(v))
		f.toStart()
	}
	f.shown = f.text()
}

// toStart показывает начало текста. Через конец строки, иначе виджет не
// пересчитывает видимую часть после смены значения.
func (f *field) toStart() {
	f.input.CursorEnd()
	f.input.CursorStart()
}

func (f *field) setReveal(on bool) {
	f.input.EchoMode = textinput.EchoNormal
	if f.masked && !on {
		f.input.EchoMode = textinput.EchoPassword
	}
}

func (f *field) focus() {
	if f.multi {
		f.area.Focus()
		return
	}
	f.input.Focus()
	f.input.CursorEnd()
}

func (f *field) blur() {
	if f.multi {
		f.area.Blur()
		return
	}
	f.input.Blur()
	f.toStart()
}

func (f *field) resize(width int, height int) {
	if f.multi {
		if f.area.Width() != max(1, width) {
			f.area.SetWidth(max(1, width))
		}
		if f.area.Height() != max(1, height) {
			f.area.SetHeight(max(1, height))
		}
		return
	}
	// Одну колонку занимает курсор в конце строки.
	if width = max(1, width-1); f.input.Width() != width {
		pos := f.input.Position()
		f.input.SetWidth(width)
		// SetWidth не пересчитывает видимую часть текста.
		f.toStart()
		f.input.SetCursor(pos)
	}
}

func (f *field) view(width int) []string {
	lines := []string{f.input.View()}
	if f.multi {
		lines = strings.Split(f.area.View(), "\n")
	}
	for i := range lines {
		lines[i] = fit(lines[i], width)
	}
	return lines
}

// paste вставляет текст и возвращает предупреждение, если его пришлось изменить.
func (f *field) paste(text string) string {
	if f.check {
		return ""
	}
	if f.readOnly {
		return "Описание слишком длинное, здесь его нельзя изменить"
	}
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	warning := ""
	if f.multi {
		if strings.Count(f.text(), "\n")+strings.Count(text, "\n") >= maxDataLines {
			return "Не вставлено: в описании может быть не больше 10000 строк"
		}
		if strings.Contains(text, "\t") {
			warning = "Табуляции при вставке заменены пробелами"
		}
	} else if strings.Contains(text, "\n") {
		text = strings.ReplaceAll(text, "\n", "")
		warning = "Переводы строк при вставке удалены"
	}
	return joinNotes(f.update(tea.PasteMsg{Content: text}), warning)
}

// update передает сообщение виджету и предупреждает о потере спецсимволов.
func (f *field) update(msg tea.Msg) string {
	if f.readOnly {
		if press, ok := msg.(tea.KeyPressMsg); !ok || !isMovement(press) {
			return "Описание слишком длинное, здесь его нельзя изменить"
		}
	}
	was := f.edited()
	if f.multi {
		f.area, _ = f.area.Update(msg)
	} else {
		f.input, _ = f.input.Update(msg)
	}
	if !was && f.edited() && f.raw != f.shown {
		return "В поле «" + f.label + "» были табуляции или управляющие символы: после правки они не сохранятся"
	}
	return ""
}

// atEdge сообщает, что курсор описания стоит на первой или последней строке.
func (f *field) atEdge(down bool) bool {
	if !f.multi {
		return true
	}
	info := f.area.LineInfo()
	if down {
		return f.area.Line() == f.area.LineCount()-1 && info.RowOffset >= info.Height-1
	}
	return f.area.Line() == 0 && info.RowOffset == 0
}

func isMovement(msg tea.KeyPressMsg) bool {
	switch msg.Code {
	case tea.KeyUp, tea.KeyDown, tea.KeyLeft, tea.KeyRight, tea.KeyHome, tea.KeyEnd, tea.KeyPgUp, tea.KeyPgDown:
		return true
	}
	return false
}

func joinNotes(a string, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "; " + b
}
