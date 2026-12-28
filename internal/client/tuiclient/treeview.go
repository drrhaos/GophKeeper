package tuiclient

import (
	"fmt"
	"strings"

	"gophkeeper/internal/client/keeper"
)

// treeView хранит положение в дереве: выбор, свернутые папки, фильтр и прокрутку.
type treeView struct {
	rows      []treeRow
	collapsed map[string]bool
	filter    string
	want      string // ключ строки, выбранной пользователем
	cur       int    // номер выбранной строки или -1
	top       int    // первая видимая строка
}

func matches(rec keeper.Record, filter string) bool {
	return strings.Contains(strings.ToLower(clean(rec.Name)), strings.ToLower(filter))
}

// rebuild перестраивает дерево и сохраняет выбор. Запись pin видна при любом фильтре.
func (t *treeView) rebuild(records []keeper.Record, pin string) {
	collapsed := t.collapsed
	if t.filter != "" {
		var found []keeper.Record
		for _, rec := range records {
			if rec.ID == pin || matches(rec, t.filter) {
				found = append(found, rec)
			}
		}
		records, collapsed = found, nil
	} else {
		t.reveal(records)
	}
	t.rows = buildTree(records, collapsed)

	if i := t.index(t.want); i >= 0 {
		t.cur = i
		return
	}
	if t.want == "" || t.filter != "" {
		// Выбор пользователя скрыт фильтром или еще не сделан: показываем первую запись.
		t.cur = t.firstRecord()
		return
	}
	t.cur = min(max(t.cur, 0), len(t.rows)-1)
	t.want = t.key()
}

// reveal раскрывает папки, в которых лежит выбранная запись.
func (t *treeView) reveal(records []keeper.Record) {
	for _, rec := range records {
		if recordKey(rec.ID) != t.want {
			continue
		}
		path := ""
		folders, _ := splitName(rec.Name)
		for _, folder := range folders {
			path += folder + pathSeparator
			delete(t.collapsed, path)
		}
		return
	}
}

func (t *treeView) index(key string) int {
	for i, row := range t.rows {
		if row.key() == key {
			return i
		}
	}
	return -1
}

func (t *treeView) firstRecord() int {
	for i, row := range t.rows {
		if row.uuid != "" {
			return i
		}
	}
	return len(t.rows) - 1
}

// row возвращает выбранную строку.
func (t *treeView) row() (treeRow, bool) {
	if t.cur < 0 || t.cur >= len(t.rows) {
		return treeRow{}, false
	}
	return t.rows[t.cur], true
}

func (t *treeView) key() string {
	row, ok := t.row()
	if !ok {
		return ""
	}
	return row.key()
}

// parent возвращает номер строки родительской папки или -1.
func (t *treeView) parent() int {
	row, ok := t.row()
	if !ok || row.indent == 0 {
		return -1
	}
	for i := t.cur - 1; i >= 0; i-- {
		if t.rows[i].folder != "" && t.rows[i].indent < row.indent {
			return i
		}
	}
	return -1
}

// view возвращает height строк дерева шириной width.
func (t *treeView) view(width int, height int, focused bool) []string {
	if height <= 0 {
		return nil
	}
	t.top = min(t.top, max(0, len(t.rows)-height))
	if t.cur >= 0 {
		t.top = min(max(t.top, t.cur-height+1), t.cur)
	}
	t.top = max(0, t.top)

	var lines []string
	for i := t.top; i < min(len(t.rows), t.top+height); i++ {
		row := t.rows[i]
		mark := ""
		if row.indent == 0 {
			mark = "  "
		}
		if row.folder != "" {
			mark = "▾ "
			if row.collapsed {
				mark = "▸ "
			}
		}
		text := row.label[:row.indent] + mark + row.label[row.indent:]
		tail := ""
		switch {
		case row.collapsed:
			tail = fmt.Sprintf(" (%d)", row.total)
		case row.pending:
			tail = " ↑"
		}
		text = fit(text, width-len([]rune(tail))) + tail
		switch {
		case i == t.cur && focused:
			text = styleSelected.Render(text)
		case i == t.cur:
			text = styleCurrent.Render(text)
		case row.folder != "":
			text = styleFolder.Render(text)
		}
		lines = append(lines, text)
	}
	return lines
}
