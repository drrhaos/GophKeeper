package tuiclient

import (
	"errors"
	"net"
	"strings"

	"gophkeeper/internal/client/keeper"

	tea "charm.land/bubbletea/v2"
)

const (
	serverAddress = iota
	serverLogin
	serverPassword
	serverCA
	serverRegister
)

// openServer показывает состояние подключения или форму подключения.
func (m *model) openServer() tea.Cmd {
	if !m.status.Connected {
		return m.askConnect()
	}
	d := &dialog{
		title: "Сервер синхронизации",
		alarm: certAlarm(m.serverErr()),
		text: []string{
			"Адрес: " + m.status.Address,
			"Логин: " + m.status.Login,
			"Состояние: " + m.syncText(),
		},
		vertical: true,
		buttons: []dialogButton{
			{label: "Синхронизировать", hint: "F5", run: m.closeThen(m.syncNow)},
			{label: "Подключиться заново", run: m.closeThen(m.askConnect)},
			{label: "Отключить сервер", run: m.closeThen(m.askDisconnect)},
			{label: "Закрыть", hint: "Esc", run: m.closeDialog},
		},
	}
	if err := m.serverErr(); err != nil && d.alarm == "" {
		d.text = append(d.text, "Ошибка: "+errText(err))
	}
	focus := 0
	if m.sync.halted != nil {
		focus = 1
	}
	return m.openDialog(d, focus)
}

// serverErr возвращает последнюю ошибку сервера.
func (m *model) serverErr() error {
	if m.sync.halted != nil {
		return m.sync.halted
	}
	return m.status.Err
}

// certAlarm предупреждает о смене сертификата.
func certAlarm(err error) string {
	var cert *keeper.UntrustedCertError
	if !errors.As(err, &cert) || cert.Previous == "" {
		return ""
	}
	return "ВНИМАНИЕ: сертификат сервера изменился. Если администратор его не менял, соединение перехватывают: не продолжайте и не вводите пароль."
}

func (m *model) askConnect() tea.Cmd {
	d := &dialog{
		title: "Подключить сервер",
		alarm: certAlarm(m.serverErr()),
		text:  []string{"Сервер синхронизирует записи между устройствами. Локальные записи и записи аккаунта объединятся."},
		inputs: []*field{
			newField("Адрес, host:port", false),
			newField("Логин", false),
			newField("Пароль сервера (не мастер-пароль)", true),
			newField("Файл CA (необязательно)", false),
			newCheckField("Создать учетную запись"),
		},
	}
	d.inputs[serverAddress].set(m.status.Address)
	d.inputs[serverLogin].set(m.status.Login)
	// Отпечаток, подтвержденный в этом окне, не нужно подтверждать после опечатки в пароле.
	trusted := map[string]string{}
	d.buttons = []dialogButton{
		{label: "Подключить", run: func() tea.Cmd {
			cfg, ok := d.serverConfig()
			if !ok {
				return nil
			}
			cfg.Fingerprint = trusted[cfg.Address]
			return m.connect(d, cfg, trusted)
		}},
		{label: "Отмена", run: m.closeDialog},
	}
	focus := serverAddress
	if m.status.Connected {
		focus = serverPassword
	}
	return m.openDialog(d, focus)
}

// serverConfig проверяет поля формы подключения.
func (d *dialog) serverConfig() (keeper.ServerConfig, bool) {
	cfg := keeper.ServerConfig{
		Address:  strings.TrimSpace(d.inputs[serverAddress].value()),
		Login:    strings.TrimSpace(d.inputs[serverLogin].value()),
		Password: d.inputs[serverPassword].value(),
		CAFile:   d.inputs[serverCA].value(),
		Register: d.inputs[serverRegister].on,
	}
	reject := func(i int, text string) (keeper.ServerConfig, bool) {
		d.err = text
		d.setFocus(i)
		return cfg, false
	}
	host, port, err := net.SplitHostPort(cfg.Address)
	switch {
	case err != nil || host == "" || port == "":
		return reject(serverAddress, "Укажите адрес в виде host:port, например keeper.example.com:8080")
	case cfg.Login == "":
		return reject(serverLogin, "Введите логин")
	case cfg.Password == "":
		return reject(serverPassword, "Введите пароль сервера")
	}
	if cfg.CAFile != "" {
		if cfg.CAFile, err = expandPath(cfg.CAFile); err != nil {
			return reject(serverCA, errText(err))
		}
	}
	return cfg, true
}

// connect подключает сервер и при необходимости спрашивает подтверждение
// сертификата или мастер-пароль аккаунта. Введенные значения остаются в окне d.
func (m *model) connect(d *dialog, cfg keeper.ServerConfig, trusted map[string]string) tea.Cmd {
	ctx, tick, ok := m.begin(opServer, "Подключение", d)
	if !ok {
		return nil
	}
	if m.sync.running {
		m.sync.cancel()
	}
	return tea.Batch(tick, m.session.do(func(svc keeper.Service) error {
		return svc.Connect(ctx, cfg)
	}, func(err error) tea.Cmd {
		var cert *keeper.UntrustedCertError
		switch {
		case err == nil:
			m.closeDialog()
			m.serverChanged()
			m.info("Сервер подключен")
			return m.startSync()
		case errors.As(err, &cert):
			return m.askTrust(cert, func() tea.Cmd {
				trusted[cfg.Address] = cert.Fingerprint
				cfg.Fingerprint = cert.Fingerprint
				return m.connect(d, cfg, trusted)
			})
		case errors.Is(err, keeper.ErrAccountMaster), errors.Is(err, keeper.ErrWrongMaster):
			return m.askAccountMaster(cfg.AccountMaster != "", func(master string) tea.Cmd {
				cfg.AccountMaster = master
				return m.connect(d, cfg, trusted)
			})
		}
		d.err = errText(err)
		if errors.Is(err, keeper.ErrServerAuth) {
			d.setFocus(serverPassword)
		}
		return nil
	}))
}

// askTrust показывает отпечаток сертификата. По умолчанию выбран отказ.
func (m *model) askTrust(cert *keeper.UntrustedCertError, trust func() tea.Cmd) tea.Cmd {
	validity := "не указан"
	if !cert.NotAfter.IsZero() {
		validity = cert.NotAfter.Local().Format("02.01.2006 15:04")
		if cert.NotAfter.Before(m.now()) {
			validity += " (истек)"
		}
	}
	d := &dialog{title: "Неизвестный сертификат сервера", alarm: certAlarm(cert)}
	if cert.Previous != "" {
		d.title = "Сертификат сервера изменился"
		d.text = append(d.text, "Прежний отпечаток SHA-256:")
		d.text = append(d.text, splitFingerprint(cert.Previous)...)
		d.text = append(d.text, "Новый отпечаток SHA-256:")
	} else {
		d.text = append(d.text, "Отпечаток SHA-256:")
	}
	d.text = append(d.text, splitFingerprint(cert.Fingerprint)...)
	d.text = append(d.text, "", "Владелец: "+cert.Subject, "Действует до: "+validity, "",
		"Сравните отпечаток с тем, что сервер печатает при запуске (команда gophkeeper-server cert). Логин и пароль еще не отправлены.")
	d.buttons = []dialogButton{
		{label: "Отпечаток совпадает, доверять", run: m.closeThen(trust)},
		{label: "Отмена", run: m.closeDialog},
	}
	return m.openDialog(d, 1)
}

// splitFingerprint делит отпечаток на две строки по 16 байт, чтобы его было легче сверить.
func splitFingerprint(s string) []string {
	const half = 16 * 3
	if len(s) != 2*half-1 {
		return []string{s}
	}
	return []string{s[:half-1], s[half:]}
}

func (m *model) askAccountMaster(again bool, next func(master string) tea.Cmd) tea.Cmd {
	d := &dialog{
		title:  "Мастер-пароль аккаунта",
		text:   []string{"Данные на сервере защищены другим мастер-паролем. Введите тот, с которым создан аккаунт. Мастер-пароль на этом устройстве не изменится."},
		inputs: []*field{newField("Мастер-пароль аккаунта", true)},
	}
	if again {
		d.err = "Этот мастер-пароль не подходит к аккаунту"
	}
	d.buttons = []dialogButton{
		{label: "Продолжить", run: func() tea.Cmd {
			master := d.inputs[0].value()
			if master == "" {
				d.err = "Введите мастер-пароль аккаунта"
				return nil
			}
			m.closeDialog()
			return next(master)
		}},
		{label: "Отмена", run: m.closeDialog},
	}
	return m.openDialog(d, 0)
}

func (m *model) askDisconnect() tea.Cmd {
	d := &dialog{
		title: "Отключить сервер",
		text:  []string{"Синхронизация прекратится. Записи останутся и на этом устройстве, и на сервере."},
	}
	if m.status.Pending > 0 {
		d.alarm = "Есть неотправленные изменения: на сервер они не попадут."
	}
	d.buttons = []dialogButton{
		{label: "Отключить", run: func() tea.Cmd {
			ctx, tick, ok := m.begin(opServer, "Отключение", d)
			if !ok {
				return nil
			}
			if m.sync.running {
				m.sync.cancel()
			}
			return tea.Batch(tick, m.session.do(func(svc keeper.Service) error {
				return svc.Disconnect(ctx)
			}, func(err error) tea.Cmd {
				if err != nil {
					d.err = errText(err)
					return nil
				}
				m.closeDialog()
				m.serverChanged()
				m.info("Сервер отключен, данные хранятся локально")
				return nil
			}))
		}},
		{label: "Отмена", run: m.closeDialog},
	}
	return m.openDialog(d, 1)
}
