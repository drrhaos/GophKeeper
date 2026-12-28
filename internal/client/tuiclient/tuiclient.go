// Package tuiclient реализует интерфейс пользователя в терминале.
package tuiclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"

	"gophkeeper/internal/client/keeper"

	tea "charm.land/bubbletea/v2"
)

// Options параметры интерфейса.
type Options struct {
	BuildVersion string
	BuildDate    string
	DataDir      string // каталог данных, только для показа пользователю
}

// Run показывает интерфейс и возвращается после выхода пользователя. Хранилище,
// открытое через manager, к этому моменту закрыто. При отмене ctx возвращает его ошибку.
func Run(ctx context.Context, manager keeper.Manager, opts Options) error {
	// Любой вывод в терминал портит экран.
	logOutput := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(logOutput)

	m := newModel(ctx, manager, opts)
	_, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	pending, closeErr := m.session.close(closeTimeout)

	switch {
	case ctx.Err() != nil:
		err = ctx.Err()
	case errors.Is(err, tea.ErrInterrupted):
		err = nil
	}
	if pending > 0 {
		fmt.Printf("Не отправлено изменений: %d. Они сохранены на этом устройстве и уйдут на сервер при следующем подключении.\n", pending)
	}
	if closeErr != nil {
		closeErr = fmt.Errorf("не удалось закрыть хранилище: %w", closeErr)
	}
	return errors.Join(err, closeErr)
}
