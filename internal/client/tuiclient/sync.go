package tuiclient

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gophkeeper/internal/client/keeper"

	tea "charm.land/bubbletea/v2"
)

const (
	syncInterval    = 30 * time.Second
	syncMaxInterval = 5 * time.Minute
)

type syncTickMsg struct{ gen int }

// syncState расписание синхронизации.
type syncState struct {
	running bool
	cancel  context.CancelFunc
	again   bool // запросили еще раз, пока шла предыдущая
	manual  bool // пользователь ждет итога
	done    bool // хотя бы одна попытка завершилась
	fails   int
	gen     int    // отбрасывает устаревшие таймеры
	epoch   int    // растет при смене подключения
	noted   string // последняя показанная ошибка
	halted  error  // причина, по которой повторять без пользователя нельзя
}

// needsUser сообщает, что ошибку не исправит повтор.
func needsUser(err error) bool {
	var cert *keeper.UntrustedCertError
	return errors.As(err, &cert) || errors.Is(err, keeper.ErrServerAuth) ||
		errors.Is(err, keeper.ErrAccountMaster) || errors.Is(err, keeper.ErrKeyChanged)
}

// startSync запускает синхронизацию, если есть сервер. Две сразу не идут.
func (m *model) startSync() tea.Cmd {
	s := &m.sync
	if !m.status.Connected || s.halted != nil {
		return nil
	}
	if s.running || (m.op != nil && m.op.kind >= opImport) {
		s.again = true
		return nil
	}
	ctx, cancel := context.WithCancel(m.session.ctx)
	s.running, s.cancel, s.again = true, cancel, false
	s.gen++
	return m.session.sync(ctx, s.epoch)
}

// resumeSync запускает отложенную синхронизацию.
func (m *model) resumeSync() tea.Cmd {
	if !m.sync.again {
		return nil
	}
	return m.startSync()
}

// syncNow синхронизация по команде пользователя.
func (m *model) syncNow() tea.Cmd {
	if !m.status.Connected {
		m.info("Сервер не подключен, данные хранятся локально. Подключить: F10")
		return nil
	}
	m.sync.halted, m.sync.fails, m.sync.manual = nil, 0, true
	m.info("Синхронизация…")
	return m.startSync()
}

// serverChanged сбрасывает расписание после подключения или отключения.
func (m *model) serverChanged() {
	m.sync.epoch++
	m.sync.gen++
	m.sync.halted, m.sync.fails, m.sync.again, m.sync.done = nil, 0, false, false
}

func (m *model) onSynced(msg syncedMsg) tea.Cmd {
	s := &m.sync
	s.running = false
	s.cancel()
	m.apply(msg.snap)
	if msg.epoch != s.epoch || !m.status.Connected {
		return m.resumeSync() // результат относится к прежнему подключению
	}
	manual := s.manual
	s.manual, s.done = false, true

	err := msg.err
	if err == nil {
		err = msg.snap.status.Err
	}
	if msg.res.Conflicts > 0 {
		m.warn(fmt.Sprintf("Конфликтов: %d, сохранены обе версии", msg.res.Conflicts))
	}
	switch {
	case err == nil:
		s.fails, s.noted = 0, ""
		if manual {
			m.info(fmt.Sprintf("Синхронизировано: отправлено %d, получено %d", msg.res.Pushed, msg.res.Pulled))
		}
	case needsUser(err):
		s.halted, s.again = err, false
		m.fail(errText(err) + ". Синхронизация остановлена, откройте настройки сервера: F10")
		return nil
	default:
		s.fails++
		text := errText(err)
		// О пропавшей связи говорит строка состояния, остальное показываем один раз:
		// хранилище может сообщить о причине только в этой попытке.
		quiet := text == s.noted || errors.Is(err, keeper.ErrOffline) || errors.Is(err, context.Canceled)
		if manual || !quiet {
			m.fail("Синхронизация: " + text)
		}
		s.noted = text
	}
	if s.again {
		return m.startSync()
	}
	gen := s.gen
	return m.tick(syncDelay(s.fails), func(time.Time) tea.Msg { return syncTickMsg{gen: gen} })
}

// syncDelay возвращает паузу перед следующей попыткой.
func syncDelay(fails int) time.Duration {
	return min(syncInterval<<min(max(fails-1, 0), 8), syncMaxInterval)
}
