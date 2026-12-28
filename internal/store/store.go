// Package store описывает хранилище пользователей и их записей.
package store

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gophkeeper/pkg/proto"
)

var (
	ErrLoginDuplicate = errors.New("user already exists")           // ErrLoginDuplicate пользователь уже существует.
	ErrAuthentication = errors.New("invalid user name or password") // ErrAuthentication неверный логин или пароль.
	ErrUserNotFound   = errors.New("user not found")                // ErrUserNotFound такого пользователя нет.
	ErrFieldExists    = errors.New("record already exists")         // ErrFieldExists запись с таким UUID уже есть.
	ErrFieldNotFound  = errors.New("record not found")              // ErrFieldNotFound записи нет или она принадлежит другому пользователю.
	ErrConflict       = errors.New("data was changed concurrently") // ErrConflict данные изменились после чтения клиентом.
)

const (
	maxLoginLen    = 255
	maxPasswordLen = 72 // ограничение bcrypt
)

// ValidLogin проверяет длину логина и отсутствие управляющих символов.
func ValidLogin(login string) bool {
	return login != "" && len(login) <= maxLoginLen && utf8.ValidString(login) &&
		!strings.ContainsFunc(login, unicode.IsControl)
}

// ValidPassword проверяет, что пароль не длиннее 72 байт.
func ValidPassword(password string) bool {
	return password != "" && len(password) <= maxPasswordLen
}

// User сведения о пользователе для администратора.
type User struct {
	Login        string
	RegisteredAt time.Time
	LastTime     time.Time // время последнего входа или регистрации
	Fields       int       // число записей
}

// StorageInterface описывает набор методов которые должны реализовывать хранилища.
//
// Функции onCommit и dropFile меняют файл записи. Хранилище вызывает их под
// блокировкой записи перед фиксацией изменений, а при ошибке отменяет изменения,
// поэтому файлы и версии не расходятся при одновременных запросах.
type StorageInterface interface {
	// UserRegister добавляет пользователя, для занятого логина возвращает ErrLoginDuplicate.
	// session - случайный идентификатор, который меняется вместе с паролем.
	UserRegister(ctx context.Context, login string, password string, wrappedKey []byte) (session string, err error)
	// UserLogin проверяет пароль и возвращает зашифрованный ключ данных.
	UserLogin(ctx context.Context, login string, password string) (wrappedKey []byte, session string, err error)
	// CheckSession возвращает ErrUserNotFound, если пользователь удален или сменил пароль.
	CheckSession(ctx context.Context, login string, session string) error
	// SetPassword меняет пароль, ранее выданные сессии становятся недействительными.
	SetPassword(ctx context.Context, login string, password string) error
	// ListUsers возвращает пользователей по алфавиту.
	ListUsers(ctx context.Context) ([]User, error)
	// DeleteUser удаляет пользователя и его записи, dropFile вызывается для каждой записи.
	DeleteUser(ctx context.Context, login string, dropFile func(id string) error) error
	// SetKey заменяет ключ, если текущее значение равно oldKey, иначе возвращает ErrConflict.
	SetKey(ctx context.Context, user string, oldKey []byte, newKey []byte) error
	// AddField добавляет запись с заданным UUID и возвращает ее версию. Если такая
	// запись есть или была удалена, возвращает ErrFieldExists.
	AddField(ctx context.Context, user string, id string, data *proto.FieldKeep) (version int64, err error)
	// EditField изменяет запись и возвращает новую версию. baseVersion 0 отключает
	// проверку версии. Если имя файла пустое, вызывает dropFile.
	EditField(ctx context.Context, user string, id string, data *proto.FieldKeep, baseVersion int64, dropFile func() error) (version int64, err error)
	// DelField удаляет запись, запоминает ее UUID и вызывает dropFile.
	DelField(ctx context.Context, user string, id string, baseVersion int64, dropFile func() error) error
	// ListFields возвращает записи пользователя с версиями и UUID удаленных записей.
	ListFields(ctx context.Context, user string) (*proto.ListFieldsKeepResponse, error)
	// CheckField возвращает ErrFieldNotFound, если у пользователя нет такой записи.
	CheckField(ctx context.Context, user string, id string) error
	// SaveFile увеличивает версию файла записи и вызывает onCommit.
	SaveFile(ctx context.Context, user string, id string, onCommit func() error) (fileVersion int64, err error)
}

// StorageContext содержит текущее хранилище.
type StorageContext struct {
	StorageInterface
}

// SetStorage устанавливает хранилище.
func (sc *StorageContext) SetStorage(storage StorageInterface) {
	sc.StorageInterface = storage
}
