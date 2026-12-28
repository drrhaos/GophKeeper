package tuiclient

import (
	"errors"
	"fmt"

	"gophkeeper/internal/client/keeper"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// maxNameLen длина имени записи в сообщениях.
const maxNameLen = 60

// guard выполняет next, а при несохраненных изменениях сначала спрашивает о них.
func (m *model) guard(next func() tea.Cmd) tea.Cmd {
	if m.changing() {
		m.warn("Подождите, идет операция: " + m.op.title)
		return nil
	}
	if !m.form.dirty() {
		return next()
	}
	text := "Запись «" + m.formName() + "» изменена."
	return m.openDialog(&dialog{
		unsaved: true,
		title:   "Несохраненные изменения",
		text:    []string{text},
		buttons: []dialogButton{
			{label: "Сохранить", run: m.closeThen(func() tea.Cmd { return m.save(next) })},
			{label: "Не сохранять", run: m.closeThen(func() tea.Cmd {
				m.revert()
				return next()
			})},
			{label: "Отмена", run: m.closeDialog},
		},
	}, 0)
}

// formName возвращает имя открытой записи для сообщений.
func (m *model) formName() string {
	_, name := splitName(m.form.fields[fieldName].value())
	return ansi.Truncate(name, maxNameLen, "…")
}

// revert отбрасывает изменения.
func (m *model) revert() {
	if m.form.draft {
		m.form.clear()
	} else {
		m.form.load(m.form.base)
	}
	m.rebuildTree()
	m.showSelected()
}

func (m *model) askRevert() tea.Cmd {
	if !m.form.dirty() {
		m.info("Нет несохраненных изменений")
		return nil
	}
	return m.openDialog(&dialog{
		title: "Отменить изменения",
		text:  []string{"Вернуть запись к сохраненному состоянию? Ваши правки пропадут."},
		buttons: []dialogButton{
			{label: "Вернуть", run: m.closeThen(func() tea.Cmd {
				m.revert()
				m.setFocus(focusTree)
				m.info("Изменения отменены")
				return nil
			})},
			{label: "Нет", run: m.closeDialog},
		},
	}, 1)
}

// save сохраняет запись и затем выполняет after.
func (m *model) save(after func() tea.Cmd) tea.Cmd {
	f := m.form
	switch {
	case !f.active:
		m.info("Запись не выбрана")
		return nil
	case !f.dirty():
		m.info("Нет изменений")
		if after != nil {
			return after()
		}
		return nil
	case f.stale:
		shown := f.base.Revision
		return m.openDialog(&dialog{
			title: "Запись изменилась",
			text: []string{
				"Пока вы редактировали запись, ее изменили на другом устройстве. Сохранить то, что сейчас на экране, поверх новой версии?",
			},
			buttons: []dialogButton{
				{label: "Сохранить поверх", run: m.closeThen(func() tea.Cmd {
					if f.base.Revision != shown {
						return m.save(after) // пока окно было открыто, пришла еще одна версия
					}
					return m.doSave(after)
				})},
				{label: "Сохранить как новую", run: m.closeThen(func() tea.Cmd {
					if f.orphan() {
						m.warn("Файл остался в исходной записи: к новой его нужно прикрепить отдельно")
					}
					return m.doSave(after)
				})},
				{label: "Отмена", run: m.closeDialog},
			},
		}, 2)
	}
	return m.doSave(after)
}

func (m *model) doSave(after func() tea.Cmd) tea.Cmd {
	ctx, tick, ok := m.begin(opSave, "Сохранение", nil)
	if !ok {
		return nil
	}
	m.sent, m.sentFile, m.afterSave = m.form.record(), m.form.newFile, after
	return tea.Batch(tick, m.session.save(ctx, m.sent, m.sentFile))
}

func (m *model) onSaved(msg savedMsg) tea.Cmd {
	m.endOp()
	after := m.afterSave
	m.afterSave = nil
	if errors.Is(msg.err, keeper.ErrChanged) {
		m.quitting = false
		m.apply(msg.snap)
		// Спрашиваем, даже если список еще не показывает новую версию.
		m.form.stale = m.form.dirty() && !m.form.draft
		return m.save(after)
	}
	if msg.err != nil {
		m.quitting = false
		m.fail("Запись не сохранена: " + errText(msg.err))
		if errors.Is(msg.err, keeper.ErrNotFound) && m.form.orphan() {
			m.warn("Прикрепленный файл удален вместе с записью")
		}
		m.apply(msg.snap)
		if m.form.draft && m.sent.ID != "" {
			m.warn("Сохраните еще раз, чтобы создать ее заново")
		}
		return nil
	}
	m.form.saved(m.sent, m.sentFile, msg.rec)
	m.tree.want = recordKey(msg.rec.ID)
	if m.tree.filter != "" && !matches(msg.rec, m.tree.filter) {
		m.setFilter("")
	}
	m.info("Запись сохранена")
	m.apply(msg.snap)
	cmd := m.startSync()
	if after != nil {
		// Во время сохранения могли набрать что-то еще.
		cmd = tea.Batch(cmd, m.guard(after))
	}
	return cmd
}

func (m *model) addRecord() tea.Cmd {
	return m.guard(func() tea.Cmd {
		name := ""
		if row, ok := m.tree.row(); ok && row.folder != "" {
			name = row.folder
		}
		m.form.startDraft(name)
		m.form.focus = fieldName
		m.setFocus(focusForm)
		m.info("Новая запись. Папки в имени отделяйте знаком «/», сохранить: F2")
		return nil
	})
}

func (m *model) askDelete() tea.Cmd {
	f := m.form
	if !f.active {
		m.info("Выберите запись, а не папку")
		return nil
	}
	draft := f.draft
	return m.guard(func() tea.Cmd {
		if draft && f.draft {
			m.revert()
			m.setFocus(focusTree)
		}
		if draft || !f.active {
			return nil // черновика больше нет, а соседнюю запись удалять не просили
		}
		id := f.base.ID
		return m.openDialog(&dialog{
			title: "Удалить запись",
			text:  []string{"Удалить «" + m.formName() + "»? Вернуть запись будет нельзя."},
			buttons: []dialogButton{
				{label: "Удалить", run: m.closeThen(func() tea.Cmd {
					ctx, tick, ok := m.begin(opDelete, "Удаление", nil)
					if !ok {
						return nil
					}
					return tea.Batch(tick, m.session.delete(ctx, id))
				})},
				{label: "Отмена", run: m.closeDialog},
			},
		}, 1)
	})
}

func (m *model) onDeleted(msg deletedMsg) tea.Cmd {
	m.endOp()
	if msg.err != nil && !errors.Is(msg.err, keeper.ErrNotFound) {
		m.quitting = false
		m.fail("Запись не удалена: " + errText(msg.err))
		m.apply(msg.snap)
		return nil
	}
	// Текст, набранный во время удаления, относится к удаленной записи.
	m.form.clear()
	m.setFocus(focusTree)
	m.info("Запись удалена")
	m.apply(msg.snap)
	return m.startSync()
}

func (m *model) toggleReveal() tea.Cmd {
	m.form.setReveal(!m.form.reveal)
	return nil
}

func (m *model) openFilter() tea.Cmd {
	m.setFocus(focusFilter)
	return nil
}

func (m *model) setFilter(text string) {
	m.filter.set(text)
	m.tree.filter = text
}

func (m *model) askAttach() tea.Cmd {
	if !m.form.active {
		m.info("Запись не выбрана")
		return nil
	}
	gen := m.form.gen
	d := &dialog{
		title:  "Прикрепить файл",
		text:   []string{"Файл попадет в хранилище при сохранении записи."},
		inputs: []*field{newField("Путь к файлу", false)},
	}
	d.buttons = []dialogButton{
		{label: "Прикрепить", run: func() tea.Cmd {
			_, tick, ok := m.begin(opFile, "Проверка файла", d)
			if !ok {
				return nil
			}
			return tea.Batch(tick, m.session.attach(gen, d.inputs[0].value()))
		}},
		{label: "Отмена", run: m.closeDialog},
	}
	return m.openDialog(d, 0)
}

func (m *model) onAttached(msg attachedMsg) tea.Cmd {
	aborted := m.op != nil && m.op.aborted
	d := m.endOp()
	switch {
	case msg.err != nil:
		d.err = errText(msg.err)
	case aborted:
		d.err = "Операция прервана"
	case m.form.gen != msg.gen: // запись исчезла, пока выбирали файл
		m.closeDialog()
		m.warn("Файл не прикреплен: записи больше нет")
	default:
		m.closeDialog()
		m.form.attach(msg.path)
		m.info("Файл выбран. Сохраните запись, чтобы он попал в хранилище: F2")
	}
	return nil
}

func (m *model) detach() tea.Cmd {
	if !m.form.active || m.form.fileName == "" {
		m.info("У записи нет файла")
		return nil
	}
	m.form.detach()
	m.info("Файл будет откреплен при сохранении записи: F2")
	return nil
}

// fileMenu предлагает действия с файлом по Enter на строке файла.
func (m *model) fileMenu() tea.Cmd {
	if m.form.fileName == "" {
		return m.askAttach()
	}
	gen := m.form.gen
	// Пока окно открыто, синхронизация могла удалить запись и показать соседнюю.
	pick := func(run func() tea.Cmd) func() tea.Cmd {
		return m.closeThen(func() tea.Cmd {
			if m.form.gen != gen {
				m.warn("Записи больше нет")
				return nil
			}
			return run()
		})
	}
	return m.openDialog(&dialog{
		title:    "Файл " + m.form.fileName,
		vertical: true,
		buttons: []dialogButton{
			{label: "Сохранить на диск", hint: "F9", run: pick(m.askExport)},
			{label: "Заменить", hint: "F6", run: pick(m.askAttach)},
			{label: "Открепить", hint: "F7", run: pick(m.detach)},
			{label: "Отмена", hint: "Esc", run: m.closeDialog},
		},
	}, 0)
}

// askWrite спрашивает путь и записывает файл, для существующего просит подтверждения.
func (m *model) askWrite(d *dialog, path string, action string, start func(path string, overwrite bool) tea.Cmd) tea.Cmd {
	d.inputs = []*field{newField("Куда сохранить", false)}
	d.inputs[0].set(path)
	d.buttons = []dialogButton{
		{label: action, run: func() tea.Cmd { return start(d.inputs[0].value(), false) }},
		{label: "Отмена", run: m.closeDialog},
	}
	d.overwrite = func(path string) tea.Cmd { return start(path, true) }
	return m.openDialog(d, 0)
}

func (m *model) onWritten(msg writtenMsg) tea.Cmd {
	d := m.endOp()
	switch {
	case msg.err != nil:
		d.err = errText(msg.err)
	case msg.exists:
		return m.openDialog(&dialog{
			title: "Файл уже существует",
			text:  []string{"Заменить " + showPath(msg.path) + "? Прежнее содержимое пропадет."},
			buttons: []dialogButton{
				{label: "Заменить", run: m.closeThen(func() tea.Cmd { return d.overwrite(msg.path) })},
				{label: "Отмена", run: m.closeDialog},
			},
		}, 1)
	default:
		m.closeDialog()
		m.info("Сохранено: " + showPath(msg.path))
	}
	return nil
}

func (m *model) askExport() tea.Cmd {
	f := m.form
	switch {
	case !f.active || f.fileName == "":
		m.info("У записи нет файла")
		return nil
	case f.newFile != "":
		m.info("Файл еще не в хранилище: сначала сохраните запись")
		return nil
	}
	id, name := f.base.ID, safeFileName(f.fileName)
	d := &dialog{title: "Сохранить файл на диск", text: []string{"Файл будет записан в расшифрованном виде."}}
	return m.askWrite(d, "~/"+name, "Сохранить", func(path string, overwrite bool) tea.Cmd {
		ctx, tick, ok := m.begin(opFile, "Сохранение файла", d)
		if !ok {
			return nil
		}
		return tea.Batch(tick, m.session.write(path, name, overwrite, func(svc keeper.Service, path string) error {
			return svc.ExportFile(ctx, id, path)
		}))
	})
}

func (m *model) askBackup() tea.Cmd {
	return m.guard(func() tea.Cmd {
		name := "gophkeeper-" + m.now().Format("2006-01-02") + ".backup"
		d := &dialog{
			title: "Резервная копия",
			text: []string{
				"Все записи и файлы попадут в один зашифрованный файл. Он открывается мастер-паролем, который действует сейчас.",
			},
		}
		if !m.status.Connected {
			d.text = append(d.text, "Сервер не подключен: копия на другом носителе — единственная защита от отказа диска.")
		}
		return m.askWrite(d, "~/"+name, "Создать копию", func(path string, overwrite bool) tea.Cmd {
			ctx, tick, ok := m.begin(opFile, "Резервное копирование", d)
			if !ok {
				return nil
			}
			return tea.Batch(tick, m.session.write(path, name, overwrite, func(svc keeper.Service, path string) error {
				return svc.Backup(ctx, path)
			}))
		})
	})
}

func (m *model) askImport() tea.Cmd {
	d := &dialog{
		title:  "Загрузить записи из копии",
		text:   []string{"Записи добавятся к имеющимся. Совпадающие пропускаются, отличающиеся добавляются отдельно."},
		inputs: []*field{newField("Путь к файлу копии", false), newField("Мастер-пароль копии", true)},
	}
	d.buttons = []dialogButton{
		{label: "Загрузить", run: func() tea.Cmd {
			path, master, ok := d.backupInputs()
			if !ok {
				return nil
			}
			ctx, tick, ok := m.begin(opImport, "Загрузка из копии", d)
			if !ok {
				return nil
			}
			added := 0
			return tea.Batch(tick, m.session.do(func(svc keeper.Service) (err error) {
				if err = checkSource(path); err == nil {
					added, err = svc.Import(ctx, path, master)
				}
				return err
			}, func(err error) tea.Cmd {
				if errors.Is(err, keeper.ErrWrongMaster) {
					d.err = "Мастер-пароль не подходит к этой копии"
					d.setFocus(1)
					return nil
				}
				if err != nil {
					d.err = errText(err)
					return nil
				}
				m.closeDialog()
				m.info(fmt.Sprintf("Добавлено записей: %d", added))
				return m.startSync()
			}))
		}},
		{label: "Отмена", run: m.closeDialog},
	}
	return m.openDialog(d, 0)
}

func (m *model) askMaster() tea.Cmd {
	d := &dialog{
		title: "Сменить мастер-пароль",
		alarm: masterWarning,
		text: []string{
			"Связь с сервером не нужна. На других устройствах остается их мастер-пароль, пока вы не смените его там. Старые резервные копии открываются старым паролем.",
		},
		inputs: []*field{
			newField("Текущий мастер-пароль", true),
			newField(fmt.Sprintf("Новый, не короче %d символов", minMasterLen), true),
			newField("Повторите новый", true),
		},
	}
	d.buttons = []dialogButton{
		{label: "Сменить", run: func() tea.Cmd {
			oldMaster, newMaster := d.inputs[0].value(), d.inputs[1].value()
			switch {
			case oldMaster == "":
				d.err = "Введите текущий мастер-пароль"
				d.setFocus(0)
				return nil
			case !d.checkMaster(1):
				return nil
			case oldMaster == newMaster:
				d.err = "Новый мастер-пароль совпадает с текущим"
				d.setFocus(1)
				return nil
			}
			ctx, tick, ok := m.begin(opMaster, "Смена мастер-пароля", d)
			if !ok {
				return nil
			}
			return tea.Batch(tick, m.session.do(func(svc keeper.Service) error {
				return svc.ChangeMaster(ctx, oldMaster, newMaster)
			}, func(err error) tea.Cmd {
				if errors.Is(err, keeper.ErrWrongMaster) {
					d.err = "Текущий мастер-пароль введен неверно"
					d.setFocus(0)
					return nil
				}
				if err != nil {
					d.err = errText(err)
					return nil
				}
				m.closeDialog()
				m.info("Мастер-пароль изменен. Сделайте новую резервную копию: F12")
				return m.startSync()
			}))
		}},
		{label: "Отмена", run: m.closeDialog},
	}
	return m.openDialog(d, 0)
}

// openMenu показывает все команды: клавиши терминала могут быть заняты.
func (m *model) openMenu() tea.Cmd {
	d := &dialog{title: "Команды", vertical: true}
	for _, a := range m.actions {
		d.buttons = append(d.buttons, dialogButton{
			label: a.label, hint: a.hint, run: m.closeThen(func() tea.Cmd { return a.run(m) }),
		})
	}
	return m.openDialog(d, 0)
}

// quit завершает программу. Повторный вызов во время операции выходит сразу.
func (m *model) quit() tea.Cmd {
	if m.start != nil || (m.op != nil && m.quitting) {
		m.session.cancel()
		return tea.Quit
	}
	if m.op != nil && (m.changing() || m.form.dirty()) {
		if !m.changing() {
			m.abortOp()
		}
		m.quitting = true
		m.warn("Выход после завершения операции: " + m.op.title + ". Ctrl+C — выйти немедленно")
		return nil
	}
	if m.dialog != nil && m.dialog.unsaved {
		return nil // вопрос уже задан
	}
	m.dialog = nil
	return m.guard(func() tea.Cmd {
		m.session.cancel()
		return tea.Quit
	})
}
