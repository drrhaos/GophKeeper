package tuiclient

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

const dialogWidth = 70

type dialogButton struct {
	label string
	hint  string // клавиша команды, выводится в меню справа
	run   func() tea.Cmd
}

// dialog окно с пояснением, полями ввода и кнопками.
type dialog struct {
	prev     *dialog // окно, к которому возвращает Esc
	unsaved  bool    // вопрос о несохраненных изменениях
	title    string
	text     []string
	alarm    string // предупреждение, выводится красным перед текстом
	inputs   []*field
	buttons  []dialogButton
	focus    int // сначала поля, затем кнопки
	vertical bool
	err      string
	scroll   int    // на сколько строк текст отлистан вверх
	busy     string // идет операция, ввод закрыт

	overwrite func(path string) tea.Cmd // записать файл после подтверждения
}

func (d *dialog) setFocus(i int) {
	total := len(d.inputs) + len(d.buttons)
	for _, f := range d.inputs {
		f.blur()
	}
	if total == 0 {
		return
	}
	d.focus = (i + total) % total
	if f := d.input(); f != nil {
		f.focus()
	}
}

// input возвращает активное поле или nil, если выбрана кнопка.
func (d *dialog) input() *field {
	if d.focus < len(d.inputs) {
		return d.inputs[d.focus]
	}
	return nil
}

// inner возвращает ширину содержимого без рамки и полей.
func (d *dialog) inner(width int) int { return max(1, min(dialogWidth, width)-4) }

func (d *dialog) resize(width int) {
	for _, f := range d.inputs {
		f.resize(d.inner(width), 1)
	}
}

// view рисует окно не больше заданного размера. Активный элемент всегда виден.
func (d *dialog) view(width int, height int) []string {
	inner := d.inner(width)
	var lines []string
	add := func(style lipgloss.Style, text string) {
		for _, line := range wrapText(clean(text), inner) {
			lines = append(lines, style.Render(line))
		}
	}
	if d.alarm != "" {
		add(styleError, d.alarm)
	}
	for _, text := range d.text {
		add(stylePlain, text)
	}
	if len(lines) > 0 {
		lines = append(lines, "")
	}
	focused := 0
	for i, f := range d.inputs {
		style := styleLabel
		if i == d.focus {
			style = styleFocusLabel
		}
		if f.check {
			mark := "[ ] "
			if f.on {
				mark = "[x] "
			}
			if i == d.focus {
				focused = len(lines)
			}
			add(style, mark+f.label)
			continue
		}
		add(style, f.label)
		if i == d.focus {
			focused = len(lines)
		}
		lines = append(lines, f.view(inner)...)
	}
	switch {
	case d.busy != "":
		add(styleWarn, d.busy)
	case d.err != "":
		add(styleError, d.err)
	case len(d.inputs) > 0:
		lines = append(lines, "")
	}

	row := ""
	for i, b := range d.buttons {
		text := "[ " + b.label + " ]"
		if d.vertical {
			text = fit(b.label, max(1, inner-ansi.StringWidth(b.hint))) + b.hint
		}
		if row != "" && (d.vertical || ansi.StringWidth(row)+2+ansi.StringWidth(text) > inner) {
			lines = append(lines, row)
			row = ""
		}
		if row != "" {
			row += "  "
		}
		if len(d.inputs)+i == d.focus {
			text = styleSelected.Render(text)
			focused = len(lines)
		}
		row += text
	}
	if row != "" {
		lines = append(lines, row)
	}
	rows := max(1, height-2)
	if len(lines) > rows {
		top := min(max(0, focused-rows+1), len(lines)-rows)
		d.scroll = min(d.scroll, top)
		top -= d.scroll
		lines = lines[top : top+rows]
		if top > 0 && rows > 2 {
			lines = append([]string{styleHelp.Render("↑ PgUp — начало текста")}, lines[1:]...)
		}
	}
	return box(d.title, lines, inner+4, true)
}

// box рисует рамку с заголовком. Все строки получают ширину width.
func box(title string, lines []string, width int, focused bool) []string {
	style := styleBorder
	if focused {
		style = styleFocusBorder
	}
	if title = clean(title); title != "" {
		title = ansi.Truncate(" "+title+" ", max(0, width-3), "…")
	}
	bar := strings.Repeat("─", max(0, width-3-ansi.StringWidth(title)))
	out := []string{style.Render("┌─") + styleTitle.Render(title) + style.Render(bar+"┐")}
	for _, line := range lines {
		out = append(out, style.Render("│")+" "+fit(line, width-4)+" "+style.Render("│"))
	}
	return append(out, style.Render("└"+strings.Repeat("─", max(0, width-2))+"┘"))
}

// overlay кладет окно поверх середины экрана.
func overlay(screen []string, win []string, width int) []string {
	top := max(0, (len(screen)-len(win))/2)
	for i, line := range win {
		if top+i >= len(screen) {
			break
		}
		w := ansi.StringWidth(line)
		left := max(0, (width-w)/2)
		base := screen[top+i]
		screen[top+i] = fit(ansi.Cut(base, 0, left), left) + line + fit(ansi.Cut(base, left+w, width), width-left-w)
	}
	return screen
}
