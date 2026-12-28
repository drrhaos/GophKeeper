package tuiclient

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gophkeeper/internal/client/keeper"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

const testMaster = "мастер-пароль"

// fakeVault хранилище в памяти: и Manager, и Service.
type fakeVault struct {
	mu        sync.Mutex
	exists    bool
	existsErr error
	master    string
	records   []keeper.Record
	status    keeper.Status
	nextID    int
	revs      int
	calls     []string

	saveErr, deleteErr, syncErr, connectErr error

	syncRes    keeper.SyncResult
	onSync     func(f *fakeVault) // чужие изменения, приходят при синхронизации
	connect    func(cfg keeper.ServerConfig) error
	block      func(ctx context.Context, call string) // задержка операции
	configs    []keeper.ServerConfig
	backupPass string
	files      map[string]string
	closed     int
	syncing    int
	maxSyncing int
}

func (f *fakeVault) call(ctx context.Context, name string) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	block := f.block
	f.mu.Unlock()
	if block != nil {
		block(ctx, name)
	}
}

func (f *fakeVault) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == name {
			n++
		}
	}
	return n
}

func (f *fakeVault) Exists() (bool, error) { return f.exists, f.existsErr }

func (f *fakeVault) Create(ctx context.Context, master string) (keeper.Service, error) {
	f.call(ctx, "create")
	if f.exists {
		return nil, keeper.ErrVaultExists
	}
	f.exists, f.master = true, master
	return f, nil
}

func (f *fakeVault) Open(ctx context.Context, master string) (keeper.Service, error) {
	f.call(ctx, "open")
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if master != f.master {
		return nil, keeper.ErrWrongMaster
	}
	return f, nil
}

func (f *fakeVault) Restore(ctx context.Context, _ string, master string) (keeper.Service, error) {
	f.call(ctx, "restore")
	if master != f.backupPass {
		return nil, keeper.ErrWrongMaster
	}
	f.exists, f.master = true, master
	f.records = []keeper.Record{{ID: "restored", Name: "из копии"}}
	return f, nil
}

func (f *fakeVault) List() []keeper.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.records)
}

func (f *fakeVault) index(id string) int {
	return slices.IndexFunc(f.records, func(r keeper.Record) bool { return r.ID == id })
}

func (f *fakeVault) Save(ctx context.Context, rec keeper.Record, newFile string) (keeper.Record, error) {
	f.call(ctx, "save")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.saveErr != nil {
		return keeper.Record{}, f.saveErr
	}
	if newFile != "" {
		rec.FileName = filepath.Base(newFile)
	}
	if i := f.index(rec.ID); i >= 0 && rec.Revision != "" && rec.Revision != f.records[i].Revision {
		return keeper.Record{}, keeper.ErrChanged
	}
	rec.Pending = true
	f.revs++
	rec.Revision = fmt.Sprintf("local-%d", f.revs)
	if rec.ID == "" {
		f.nextID++
		rec.ID = fmt.Sprintf("new-%d", f.nextID)
		f.records = append(f.records, rec)
	} else if i := f.index(rec.ID); i >= 0 {
		f.records[i] = rec
	} else {
		return keeper.Record{}, keeper.ErrNotFound
	}
	f.status.Pending++
	return rec, nil
}

func (f *fakeVault) Delete(ctx context.Context, id string) error {
	f.call(ctx, "delete")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	i := f.index(id)
	if i < 0 {
		return keeper.ErrNotFound
	}
	f.records = slices.Delete(f.records, i, i+1)
	return nil
}

func (f *fakeVault) ExportFile(ctx context.Context, id string, dest string) error {
	f.call(ctx, "export")
	return os.WriteFile(dest, []byte("файл "+id), 0o600)
}

func (f *fakeVault) Backup(ctx context.Context, dest string) error {
	f.call(ctx, "backup")
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return os.WriteFile(dest, []byte("копия"), 0o600)
}

func (f *fakeVault) Import(ctx context.Context, _ string, master string) (int, error) {
	f.call(ctx, "import")
	if master != f.backupPass {
		return 0, keeper.ErrWrongMaster
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.records = append(f.records, keeper.Record{ID: "imp-1", Name: "импорт 1"}, keeper.Record{ID: "imp-2", Name: "импорт 2"})
	return 2, nil
}

func (f *fakeVault) ChangeMaster(ctx context.Context, oldMaster string, newMaster string) error {
	f.call(ctx, "master")
	if oldMaster != f.master {
		return keeper.ErrWrongMaster
	}
	f.master = newMaster
	return nil
}

func (f *fakeVault) Connect(ctx context.Context, cfg keeper.ServerConfig) error {
	f.call(ctx, "connect")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.configs = append(f.configs, cfg)
	if f.connect != nil {
		if err := f.connect(cfg); err != nil {
			return err
		}
	}
	f.status = keeper.Status{Connected: true, Address: cfg.Address, Login: cfg.Login}
	return nil
}

func (f *fakeVault) Disconnect(ctx context.Context) error {
	f.call(ctx, "disconnect")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status = keeper.Status{}
	return nil
}

func (f *fakeVault) Sync(ctx context.Context) (keeper.SyncResult, error) {
	f.mu.Lock()
	f.syncing++
	f.maxSyncing = max(f.maxSyncing, f.syncing)
	f.mu.Unlock()
	f.call(ctx, "sync")
	f.mu.Lock()
	defer f.mu.Unlock()
	f.syncing--
	if ctx.Err() != nil {
		return keeper.SyncResult{}, ctx.Err()
	}
	f.status.Err, f.status.Online = f.syncErr, f.syncErr == nil
	if f.syncErr != nil {
		return keeper.SyncResult{}, f.syncErr
	}
	if f.onSync != nil {
		f.onSync(f)
		f.onSync = nil
	}
	f.status.Pending, f.status.LastSync = 0, time.Now()
	for i := range f.records {
		f.records[i].Pending = false
	}
	res := f.syncRes
	f.syncRes = keeper.SyncResult{}
	return res, nil
}

func (f *fakeVault) Status() keeper.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func (f *fakeVault) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
	return nil
}

func TestMain(m *testing.M) {
	// Тесты не должны писать в домашний и текущий каталоги.
	dir, err := os.MkdirTemp("", "tuiclient")
	if err != nil {
		panic(err)
	}
	for _, name := range []string{"HOME", "USERPROFILE"} {
		if err := os.Setenv(name, dir); err != nil {
			panic(err)
		}
	}
	if err := os.Chdir(dir); err != nil {
		panic(err)
	}
	code := m.Run()
	_ = os.Chdir(os.TempDir())
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// harness гоняет модель через Update без терминала и настоящих таймеров.
type harness struct {
	t     *testing.T
	m     *model
	vault *fakeVault
	clock time.Time
	hold  bool      // не выполнять команды, а копить их
	held  []tea.Cmd // отложенные команды
	ticks map[time.Duration]func(time.Time) tea.Msg
	quit  bool
}

func newHarness(t *testing.T, vault *fakeVault) *harness {
	t.Helper()
	h := &harness{t: t, vault: vault, clock: time.Now(), ticks: map[time.Duration]func(time.Time) tea.Msg{}}
	h.m = newModel(t.Context(), vault, Options{BuildVersion: "1.2.3", BuildDate: "сегодня", DataDir: "/data/dir"})
	h.m.now = func() time.Time { return h.clock }
	h.m.tick = func(d time.Duration, fn func(time.Time) tea.Msg) tea.Cmd {
		h.ticks[d] = fn
		return nil
	}
	h.run(h.m.Init())
	return h
}

// opened возвращает модель с открытым хранилищем.
func opened(t *testing.T, vault *fakeVault) *harness {
	t.Helper()
	vault.exists, vault.master = true, testMaster
	h := newHarness(t, vault)
	h.typeText(testMaster)
	h.key("enter")
	require.Nil(t, h.m.start, h.screen())
	return h
}

func names(list ...string) []keeper.Record {
	var records []keeper.Record
	for i, name := range list {
		records = append(records, keeper.Record{ID: fmt.Sprintf("id-%d", i), Name: name, Login: "логин " + name, Revision: "r0"})
	}
	return records
}

func online() keeper.Status {
	return keeper.Status{Connected: true, Online: true, Address: "host:1", Login: "user"}
}

func (h *harness) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if h.hold {
		h.held = append(h.held, cmd)
		return
	}
	switch msg := cmd().(type) {
	case nil:
	case tea.QuitMsg:
		h.quit = true
	case tea.BatchMsg:
		for _, c := range msg {
			h.run(c)
		}
	default:
		h.send(msg)
	}
}

func (h *harness) send(msg tea.Msg) {
	_, cmd := h.m.Update(msg)
	h.screen()
	h.run(cmd)
}

// release выполняет отложенные команды.
func (h *harness) release() {
	h.hold = false
	held := h.held
	h.held = nil
	for _, cmd := range held {
		h.run(cmd)
	}
}

// fire срабатывает таймером с паузой d.
func (h *harness) fire(d time.Duration) {
	h.t.Helper()
	fn := h.ticks[d]
	require.NotNil(h.t, fn, "нет таймера %s", d)
	delete(h.ticks, d)
	h.clock = h.clock.Add(d)
	h.send(fn(h.clock))
}

func (h *harness) screen() string {
	lines := h.m.render()
	require.Len(h.t, lines, h.m.height)
	for i, line := range lines {
		lines[i] = ansi.Strip(line)
		require.Equal(h.t, h.m.width, ansi.StringWidth(line), "строка %d: %q", i, lines[i])
	}
	return strings.Join(lines, "\n")
}

var specialKeys = map[string]tea.Key{
	"enter": {Code: tea.KeyEnter}, "tab": {Code: tea.KeyTab}, "shift+tab": {Code: tea.KeyTab, Mod: tea.ModShift},
	"esc": {Code: tea.KeyEscape}, "up": {Code: tea.KeyUp}, "down": {Code: tea.KeyDown}, "left": {Code: tea.KeyLeft},
	"right": {Code: tea.KeyRight}, "space": {Code: tea.KeySpace, Text: " "}, "delete": {Code: tea.KeyDelete},
	"insert": {Code: tea.KeyInsert}, "end": {Code: tea.KeyEnd}, "home": {Code: tea.KeyHome}, "backspace": {Code: tea.KeyBackspace},
	"pgup": {Code: tea.KeyPgUp}, "pgdown": {Code: tea.KeyPgDown},
}

func (h *harness) key(list ...string) {
	h.t.Helper()
	for _, name := range list {
		h.clock = h.clock.Add(time.Second)
		k, ok := specialKeys[name]
		var n int
		switch {
		case ok:
		case strings.HasPrefix(name, "ctrl+"):
			k = tea.Key{Code: []rune(name)[5], Mod: tea.ModCtrl}
		default:
			if _, err := fmt.Sscanf(name, "f%d", &n); err == nil {
				k = tea.Key{Code: tea.KeyF1 + rune(n-1)}
			} else {
				require.Len(h.t, []rune(name), 1, name)
				k = tea.Key{Code: []rune(name)[0], Text: name}
			}
		}
		h.send(tea.KeyPressMsg(k))
	}
}

func (h *harness) typeText(text string) {
	for _, r := range text {
		h.key(string(r))
	}
}

// burst имитирует вставку без bracketed paste: символы идут без пауз.
func (h *harness) burst(text string) {
	for _, r := range text {
		k := tea.Key{Code: r, Text: string(r)}
		if r == '\r' {
			k = tea.Key{Code: tea.KeyEnter}
		}
		h.m.Update(tea.KeyPressMsg(k))
		h.m.View()
	}
	if fn := h.ticks[burstGap]; fn != nil {
		h.fire(burstGap)
	}
}

func (h *harness) see(texts ...string) {
	h.t.Helper()
	screen := h.screen()
	for _, text := range texts {
		require.Contains(h.t, screen, text)
	}
}

func (h *harness) dontSee(texts ...string) {
	h.t.Helper()
	screen := h.screen()
	for _, text := range texts {
		require.NotContains(h.t, screen, text)
	}
}

// selected возвращает имя записи, открытой в форме.
func (h *harness) selected() string { return h.m.form.fields[fieldName].value() }
