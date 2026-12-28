package tuiclient

import (
	"context"
	"fmt"
	"time"

	"gophkeeper/internal/client/keeper"

	tea "charm.land/bubbletea/v2"
)

// burstGap клавиши с меньшим промежутком считаются вставкой, а не набором.
const burstGap = 20 * time.Millisecond

type focusArea int

const (
	focusTree focusArea = iota
	focusForm
	focusFilter
)

type opKind int

const (
	opOpen opKind = iota
	opSave
	opDelete
	opFile   // проверка, экспорт или резервное копирование
	opImport // операции, на время которых синхронизация откладывается
	opMaster
	opServer
)

// operation выполняемая операция. Одновременно идет не больше одной, синхронизация
// учитывается отдельно.
type operation struct {
	kind    opKind
	title   string
	started time.Time
	cancel  context.CancelFunc
	aborted bool
	dialog  *dialog // окно, из которого начата операция, или nil
}

type (
	opTickMsg struct{ op *operation }
	burstMsg  struct{}
	clipMsg   struct {
		text string
		err  error
	}
)

type noteLevel int

const (
	noteInfo noteLevel = iota
	noteWarn
	noteError
)

// model состояние интерфейса. Меняется только в Update.
type model struct {
	session *session
	opts    Options
	now     func() time.Time
	tick    func(time.Duration, func(time.Time) tea.Msg) tea.Cmd
	actions []action
	width   int
	height  int

	start       *dialog // экран до открытия хранилища, затем nil
	startNotice string
	dialog      *dialog // верхнее окно

	focus   focusArea
	tree    treeView
	form    *form
	filter  *field
	records []keeper.Record
	status  keeper.Status
	seq     uint64 // номер последнего принятого снимка

	op        *operation
	sent      keeper.Record // то, что сейчас сохраняется
	sentFile  string
	afterSave func() tea.Cmd
	quitting  bool // выйти, когда завершится операция

	sync syncState

	note      string
	noteLevel noteLevel
	noteTurn  int
	turn      int // номер вызова Update

	burst  burst
	screen string // последний нарисованный экран
}

func newModel(ctx context.Context, manager keeper.Manager, opts Options) *model {
	return &model{
		session: newSession(ctx, manager),
		opts:    opts,
		now:     time.Now,
		tick:    tea.Tick,
		actions: newActions(),
		width:   80,
		height:  24,
		tree:    treeView{collapsed: map[string]bool{}, cur: -1},
		form:    newForm(),
		filter:  newField("Поиск", false),
	}
}

// Init запускает поиск хранилища.
func (m *model) Init() tea.Cmd { return m.checkVault() }

// Update обрабатывает сообщение.
func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m.turn++
	m.burst.quiet = false
	var cmd tea.Cmd
	switch msg.(type) {
	case tea.KeyPressMsg, burstMsg:
	default:
		// Остальные сообщения могут сменить поле ввода: сначала завершаем вставку.
		cmd = m.flushBurst()
	}
	cmd = tea.Batch(cmd, m.handle(msg))
	if m.burst.quiet {
		return m, cmd
	}
	if m.quitting && m.op == nil {
		m.quitting = false
		cmd = tea.Batch(cmd, m.quit())
	}
	m.layout()
	return m, cmd
}

func (m *model) handle(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tea.KeyPressMsg:
		return m.onKey(msg)
	case burstMsg:
		return m.onBurst()
	case tea.PasteMsg:
		m.insert(msg.Content, "")
	case clipMsg:
		if msg.err != nil {
			m.warn("Буфер обмена недоступен: вставьте текст средствами терминала")
			return nil
		}
		m.insert(msg.text, "")
	case opTickMsg:
		if m.op != nil && m.op == msg.op {
			return m.opTick()
		}
	case existsMsg:
		return m.onExists(msg)
	case openedMsg:
		return m.onOpened(msg)
	case savedMsg:
		return m.onSaved(msg)
	case doneMsg:
		m.endOp()
		m.apply(msg.snap)
		// Операция могла отложить синхронизацию.
		return tea.Batch(msg.then(msg.err), m.resumeSync())
	case deletedMsg:
		return m.onDeleted(msg)
	case attachedMsg:
		return m.onAttached(msg)
	case writtenMsg:
		return m.onWritten(msg)
	case syncedMsg:
		return m.onSynced(msg)
	case syncTickMsg:
		if msg.gen == m.sync.gen {
			return m.startSync()
		}
	}
	return nil
}

// begin начинает операцию и возвращает ее контекст и команду отсчета времени.
func (m *model) begin(kind opKind, title string, d *dialog) (context.Context, tea.Cmd, bool) {
	if m.op != nil {
		m.warn("Подождите, идет операция: " + m.op.title)
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(m.session.ctx)
	m.op = &operation{kind: kind, title: title, started: m.now(), cancel: cancel, dialog: d}
	return ctx, m.opTick(), true
}

// opTick обновляет сообщение о ходе операции.
func (m *model) opTick() tea.Cmd {
	op := m.op
	elapsed := int(m.now().Sub(op.started) / time.Second)
	switch {
	case op.dialog != nil && op.aborted:
		op.dialog.busy = op.title + ": прерывание…"
	case op.dialog != nil:
		op.dialog.busy = fmt.Sprintf("%s… %d с. Esc — прервать", op.title, elapsed)
	case elapsed >= 2:
		m.info(fmt.Sprintf("%s… %d с. Ctrl+X — прервать", op.title, elapsed))
	}
	return m.tick(time.Second, func(time.Time) tea.Msg { return opTickMsg{op: op} })
}

func (m *model) abortOp() {
	if m.op != nil && !m.op.aborted {
		m.op.aborted = true
		m.op.cancel()
		m.opTick()
	}
}

// endOp завершает операцию и возвращает окно, из которого она начата.
func (m *model) endOp() *dialog {
	op := m.op
	if op == nil {
		return nil
	}
	op.cancel()
	m.op = nil
	if op.dialog != nil {
		op.dialog.busy, op.dialog.err = "", ""
	}
	return op.dialog
}

// changing сообщает, что идет сохранение или удаление и выбор менять нельзя.
func (m *model) changing() bool {
	return m.op != nil && (m.op.kind == opSave || m.op.kind == opDelete)
}

func (m *model) setNote(level noteLevel, text string) {
	if text == "" {
		return
	}
	// Сообщения одного шага не должны вытеснять друг друга.
	if m.note != "" && m.noteTurn == m.turn && m.note != text {
		text = joinNotes(m.note, text)
		level = max(level, m.noteLevel)
	}
	m.note, m.noteLevel, m.noteTurn = text, level, m.turn
}

// dropInfo убирает сообщение об уже завершенном действии.
func (m *model) dropInfo() {
	if m.noteLevel == noteInfo && m.noteTurn != m.turn {
		m.note = ""
	}
}

func (m *model) info(text string) { m.setNote(noteInfo, text) }
func (m *model) warn(text string) { m.setNote(noteWarn, text) }
func (m *model) fail(text string) { m.setNote(noteError, text) }

func (m *model) openDialog(d *dialog, focus int) tea.Cmd {
	d.prev = m.dialog
	d.setFocus(focus)
	m.dialog = d
	return nil
}

// closeDialog возвращает к предыдущему окну.
func (m *model) closeDialog() tea.Cmd {
	if m.dialog != nil {
		m.dialog = m.dialog.prev
	}
	return nil
}

// closeThen возвращает обработчик кнопки, который закрывает окно и вызывает next.
func (m *model) closeThen(next func() tea.Cmd) func() tea.Cmd {
	return func() tea.Cmd {
		m.closeDialog()
		return next()
	}
}

func (m *model) setFocus(area focusArea) {
	m.focus = area
	m.form.blur()
	m.filter.blur()
	switch area {
	case focusForm:
		m.form.setFocus(m.form.focus)
	case focusFilter:
		m.filter.focus()
	}
}

func (m *model) find(id string) (keeper.Record, bool) {
	for _, rec := range m.records {
		if rec.ID == id {
			return rec, true
		}
	}
	return keeper.Record{}, false
}

// apply принимает снимок хранилища, если он новее показанного.
func (m *model) apply(snap snapshot) {
	if snap.seq > m.seq {
		m.seq, m.records, m.status = snap.seq, snap.records, snap.status
		if !m.status.Connected {
			m.records = append([]keeper.Record(nil), m.records...)
			for i := range m.records {
				m.records[i].Pending = false
			}
		}
	}
	m.refresh()
}

// refresh согласует форму и дерево со списком записей. Правки не теряются.
func (m *model) refresh() {
	if m.changing() {
		// Свое изменение нельзя принять за чужое: сверим, когда придет ответ.
		return
	}
	f := m.form
	if f.active && !f.draft {
		rec, ok := m.find(f.base.ID)
		switch {
		case !ok && f.dirty():
			text := "Запись удалена на другом устройстве, ваши правки остались: сохраните их как новую запись"
			if f.orphan() {
				text += ". Прикрепленный файл удален вместе с записью"
			}
			m.warn(text)
		case !ok:
			f.clear()
			if m.focus == focusForm {
				m.setFocus(focusTree)
			}
			m.warn("Запись удалена на другом устройстве")
		case !f.dirty():
			f.load(rec)
		case remoteChanged(rec, f.base):
			f.merge(f.base, "", rec)
			if f.dirty() {
				f.stale = true
				m.warn("Запись изменена на другом устройстве. Ваши правки остались, остальные поля обновлены")
			}
		default:
			f.base = rec
		}
	}
	m.rebuildTree()
	m.showSelected()
}

func (m *model) rebuildTree() {
	pin := ""
	if f := m.form; f.active && !f.draft && (f.dirty() || m.focus == focusForm) {
		pin = f.base.ID
		m.tree.want = recordKey(pin)
	}
	m.tree.rebuild(m.records, pin)
}

// showSelected показывает в форме выбранную запись, если форму не редактируют.
func (m *model) showSelected() {
	if m.form.dirty() || m.form.draft {
		return
	}
	row, ok := m.tree.row()
	if rec, found := m.find(row.uuid); ok && found {
		m.form.load(rec)
		return
	}
	m.form.clear()
}
