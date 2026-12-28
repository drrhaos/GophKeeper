package tuiclient

import (
	"context"
	"errors"
	"io/fs"
	"regexp"
	"strings"
	"unicode"

	"gophkeeper/internal/client/keeper"

	"github.com/charmbracelet/x/ansi"
)

const maxErrLen = 600

// Начала сообщений хранилища, для которых в пакете keeper нет своих ошибок.
// Соответствие проверяет TestVaultErrorHints.
const ()

var csiSequence = regexp.MustCompile("(\x1b\\[|\u009b)[0-?]*[ -/]*[@-~]")

// clean готовит чужой текст к выводу в одну строку: убирает управляющие
// последовательности и символы, меняющие направление письма.
func clean(s string) string {
	s = csiSequence.ReplaceAllString(strings.ToValidUTF8(s, "?"), "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r' || r == '\t' || r == '\u2028' || r == '\u2029':
			return ' '
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r):
			return -1
		}
		return r
	}, s)
}

// fit обрезает или дополняет строку пробелами ровно до ширины width.
func fit(s string, width int) string {
	if width <= 0 {
		return ""
	}
	if ansi.StringWidth(s) > width {
		s = ansi.Truncate(s, width, "…")
	}
	return s + strings.Repeat(" ", max(0, width-ansi.StringWidth(s)))
}

// wrapText переносит текст по ширине.
func wrapText(s string, width int) []string {
	return strings.Split(ansi.Wrap(s, max(1, width), ""), "\n")
}

// window возвращает не более height строк так, чтобы строка focus была видна.
func window(lines []string, focus int, height int) []string {
	if height <= 0 {
		return nil
	}
	if len(lines) <= height {
		return lines
	}
	top := min(max(0, focus-height+1), len(lines)-height)
	return lines[top : top+height]
}

// errText переводит ошибку в понятное пользователю сообщение.
func errText(err error) string {
	var cert *keeper.UntrustedCertError
	text := err.Error()
	switch {
	// Ошибки отдельных записей называют запись, общий текст это скрыл бы.
	case strings.Contains(text, "запись \""), errors.Is(err, keeper.ErrMasterChange):
		text = plainErr(err)
		if errors.Is(err, keeper.ErrFileMissing) {
			text += ". Синхронизируйте записи: F5"
		}
		if errors.Is(err, keeper.ErrMasterChange) {
			text += ". Сменить его здесь: F1, «Сменить мастер-пароль»"
		}
		return text
	case errors.As(err, &cert) && cert.Previous != "":
		return "Сертификат сервера изменился: возможен перехват соединения"
	case errors.As(err, &cert):
		return "Сертификат сервера не подтвержден"
	case errors.Is(err, keeper.ErrWrongMaster):
		return "Неверный мастер-пароль"
	case errors.Is(err, keeper.ErrVaultExists):
		return "Хранилище уже создано"
	case errors.Is(err, keeper.ErrNoVault):
		return "Хранилище еще не создано"
	case errors.Is(err, keeper.ErrBadBackup):
		return "Файл резервной копии поврежден или это не копия GophKeeper"
	case errors.Is(err, keeper.ErrNoServer):
		return "Сервер не подключен"
	case errors.Is(err, keeper.ErrOffline):
		return "Нет связи с сервером"
	case errors.Is(err, keeper.ErrServerAuth):
		return "Сервер отклонил логин или пароль"
	case errors.Is(err, keeper.ErrUserExists):
		return "Логин уже занят. Если это ваша учетная запись, снимите отметку «Создать учетную запись»"
	case errors.Is(err, keeper.ErrRegistrationClosed):
		return "Сервер не принимает регистрацию: попросите администратора создать учетную запись"
	case errors.Is(err, keeper.ErrAccountMaster):
		return "Данные на сервере защищены другим мастер-паролем"
	case errors.Is(err, keeper.ErrVaultInUse):
		return "Хранилище уже открыто другим экземпляром клиента: закройте его и повторите"
	case errors.Is(err, keeper.ErrNotFound):
		return "Запись не найдена"
	case errors.Is(err, keeper.ErrChanged):
		return "Запись уже изменена на другом устройстве"
	case errors.Is(err, keeper.ErrFileMissing):
		return "Файл еще не загружен на это устройство: выполните синхронизацию (F5)"
	case errors.Is(err, context.Canceled):
		return "Операция прервана"
	case errors.Is(err, context.DeadlineExceeded):
		return "Истекло время ожидания"
	case errors.Is(err, fs.ErrNotExist):
		return "Файл или каталог не найден"
	case errors.Is(err, fs.ErrPermission):
		return "Нет доступа к файлу или каталогу"
	}
	return plainErr(err)
}

// plainErr возвращает текст ошибки в одну строку.
func plainErr(err error) string {
	text := strings.ReplaceAll(strings.TrimSpace(err.Error()), "\n", "; ")
	return ansi.Truncate(clean(text), maxErrLen, "…")
}
