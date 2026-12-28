package tuiclient

import (
	"context"
	"errors"
	"sync"
	"time"

	"gophkeeper/internal/client/keeper"

	tea "charm.land/bubbletea/v2"
)

// closeTimeout сколько ждать прерванные операции при выходе.
const closeTimeout = 5 * time.Second

// session владеет хранилищем и выполняет обращения к нему вне цикла интерфейса.
type session struct {
	ctx     context.Context
	cancel  context.CancelFunc
	manager keeper.Manager

	mu     sync.Mutex
	svc    keeper.Service
	closed bool
	wg     sync.WaitGroup

	snapMu sync.Mutex
	seq    uint64
}

// snapshot список записей и состояние с порядковым номером. Результаты операций
// приходят в произвольном порядке, номер позволяет отбросить устаревшие.
type snapshot struct {
	seq     uint64
	records []keeper.Record
	status  keeper.Status
}

type (
	existsMsg struct {
		exists bool
		err    error
	}
	openedMsg struct {
		err  error
		snap snapshot
	}
	savedMsg struct {
		rec  keeper.Record
		err  error
		snap snapshot
	}
	deletedMsg struct {
		err  error
		snap snapshot
	}
	// doneMsg итог операции, после которой могли измениться записи или состояние.
	doneMsg struct {
		err  error
		snap snapshot
		then func(err error) tea.Cmd
	}
	syncedMsg struct {
		epoch int // подключение, для которого запускали синхронизацию
		res   keeper.SyncResult
		err   error
		snap  snapshot
	}
	attachedMsg struct {
		gen  int // запись, для которой выбирали файл
		path string
		err  error
	}
	// writtenMsg итог записи файла на диск.
	writtenMsg struct {
		path   string
		exists bool // файл уже есть, нужно подтверждение
		err    error
	}
)

func newSession(ctx context.Context, manager keeper.Manager) *session {
	s := &session{manager: manager}
	s.ctx, s.cancel = context.WithCancel(ctx)
	return s
}

// cmd оборачивает операцию так, чтобы close мог дождаться ее завершения.
func (s *session) cmd(fn func() tea.Msg) tea.Cmd {
	return func() tea.Msg {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil
		}
		s.wg.Add(1)
		s.mu.Unlock()
		defer s.wg.Done()
		return fn()
	}
}

func (s *session) service() keeper.Service {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.svc
}

func (s *session) snapshot() snapshot {
	s.snapMu.Lock()
	defer s.snapMu.Unlock()
	svc := s.service()
	s.seq++
	return snapshot{seq: s.seq, records: svc.List(), status: svc.Status()}
}

func (s *session) exists() tea.Cmd {
	return s.cmd(func() tea.Msg {
		exists, err := s.manager.Exists()
		return existsMsg{exists: exists, err: err}
	})
}

// open получает хранилище от менеджера: открывает, создает или восстанавливает.
func (s *session) open(fn func() (keeper.Service, error)) tea.Cmd {
	return s.cmd(func() tea.Msg {
		svc, err := fn()
		if err != nil {
			return openedMsg{err: err}
		}
		s.mu.Lock()
		closed := s.closed
		if !closed {
			s.svc = svc
		}
		s.mu.Unlock()
		if closed { // программа уже завершается
			_ = svc.Close()
			return nil
		}
		return openedMsg{snap: s.snapshot()}
	})
}

func (s *session) save(ctx context.Context, rec keeper.Record, newFile string) tea.Cmd {
	return s.cmd(func() tea.Msg {
		saved, err := s.service().Save(ctx, rec, newFile)
		return savedMsg{rec: saved, err: err, snap: s.snapshot()}
	})
}

func (s *session) delete(ctx context.Context, id string) tea.Cmd {
	return s.cmd(func() tea.Msg {
		err := s.service().Delete(ctx, id)
		return deletedMsg{err: err, snap: s.snapshot()}
	})
}

// do выполняет fn, а затем в цикле интерфейса вызывает then с ее ошибкой.
func (s *session) do(fn func(keeper.Service) error, then func(err error) tea.Cmd) tea.Cmd {
	return s.cmd(func() tea.Msg {
		err := fn(s.service())
		return doneMsg{err: err, snap: s.snapshot(), then: then}
	})
}

func (s *session) sync(ctx context.Context, epoch int) tea.Cmd {
	return s.cmd(func() tea.Msg {
		res, err := s.service().Sync(ctx)
		return syncedMsg{epoch: epoch, res: res, err: err, snap: s.snapshot()}
	})
}

// attach проверяет путь к прикрепляемому файлу.
func (s *session) attach(gen int, path string) tea.Cmd {
	return s.cmd(func() tea.Msg {
		path, err := expandPath(path)
		if err == nil {
			err = checkSource(path)
		}
		return attachedMsg{gen: gen, path: path, err: err}
	})
}

// write вызывает fn с проверенным путем. Существующий файл без overwrite не
// трогает. Для каталога добавляет к пути имя name.
func (s *session) write(path string, name string, overwrite bool, fn func(svc keeper.Service, path string) error) tea.Cmd {
	return s.cmd(func() tea.Msg {
		path, exists, err := checkDest(path, name)
		if err != nil || (exists && !overwrite) {
			return writtenMsg{path: path, exists: exists, err: err}
		}
		return writtenMsg{path: path, err: fn(s.service(), path)}
	})
}

// close прерывает операции, закрывает хранилище и возвращает число неотправленных
// изменений. Зависшая операция не удерживает программу дольше timeout.
func (s *session) close(timeout time.Duration) (pending int, err error) {
	s.mu.Lock()
	already := s.closed
	s.closed = true
	svc := s.svc
	s.mu.Unlock()
	s.cancel()
	if already {
		return 0, nil
	}

	waited := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-time.After(timeout):
	}
	if svc == nil {
		return 0, nil
	}

	type result struct {
		pending int
		err     error
	}
	done := make(chan result, 1)
	go func() {
		res := result{}
		if status := svc.Status(); status.Connected {
			res.pending = status.Pending
		}
		res.err = svc.Close()
		done <- res
	}()
	select {
	case res := <-done:
		return res.pending, res.err
	case <-time.After(timeout):
		return 0, errors.New("хранилище не закрылось вовремя")
	}
}
