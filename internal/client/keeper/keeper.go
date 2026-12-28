// Package keeper описывает границу между интерфейсом пользователя и ядром клиента.
//
// Главное хранилище локальное и полностью работает без сервера. Сервер подключается
// по желанию и нужен только для синхронизации между устройствами.
package keeper

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	ErrWrongMaster        = errors.New("неверный мастер-пароль")                                                                              // ErrWrongMaster мастер-пароль не открывает хранилище.
	ErrVaultExists        = errors.New("хранилище уже создано")                                                                               // ErrVaultExists в каталоге данных уже есть хранилище.
	ErrNoVault            = errors.New("хранилище еще не создано")                                                                            // ErrNoVault в каталоге данных нет хранилища.
	ErrVaultInUse         = errors.New("хранилище уже открыто другим экземпляром клиента")                                                    // ErrVaultInUse хранилище заблокировано.
	ErrNotFound           = errors.New("запись не найдена")                                                                                   // ErrNotFound записи с таким ID нет.
	ErrChanged            = errors.New("запись уже изменена на другом устройстве")                                                            // ErrChanged запись изменилась после чтения.
	ErrFileMissing        = errors.New("файл еще не загружен на это устройство")                                                              // ErrFileMissing файл недоступен локально.
	ErrBadBackup          = errors.New("файл резервной копии поврежден")                                                                      // ErrBadBackup резервную копию не удалось прочитать.
	ErrNoServer           = errors.New("сервер не подключен")                                                                                 // ErrNoServer операция требует подключенного сервера.
	ErrOffline            = errors.New("нет связи с сервером")                                                                                // ErrOffline сервер недоступен.
	ErrServerAuth         = errors.New("неверный логин или пароль сервера")                                                                   // ErrServerAuth сервер отклонил учетные данные.
	ErrUserExists         = errors.New("пользователь уже существует")                                                                         // ErrUserExists логин занят.
	ErrRegistrationClosed = errors.New("регистрация закрыта: обратитесь к администратору")                                                    // ErrRegistrationClosed сервер не принимает регистрацию.
	ErrAccountMaster      = errors.New("нужен мастер-пароль, с которым создан этот аккаунт")                                                  // ErrAccountMaster данные на сервере защищены другим мастер-паролем.
	ErrKeyChanged         = errors.New("ключ данных на сервере не совпадает с ключом хранилища, подключите сервер заново")                    // ErrKeyChanged сервер подменил или потерял ключ данных.
	ErrMasterChange       = errors.New("мастер-пароль аккаунта уже изменен на другом устройстве, новый мастер-пароль действует только здесь") // ErrMasterChange сервер не принял новый мастер-пароль.
)

// UntrustedCertError сертификат сервера не подтвержден ни системой, ни файлом CA,
// ни ранее сохраненным отпечатком. Возвращается до отправки учетных данных.
// Если пользователь подтвердил отпечаток, Connect повторяют с ServerConfig.Fingerprint.
type UntrustedCertError struct {
	Fingerprint string // SHA-256 сертификата: "AB:CD:..."
	Previous    string // ранее сохраненный отпечаток, если сертификат изменился
	Subject     string
	NotAfter    time.Time
}

func (e *UntrustedCertError) Error() string {
	if e.Previous != "" {
		return fmt.Sprintf("сертификат сервера изменился: был %s, стал %s", e.Previous, e.Fingerprint)
	}
	return fmt.Sprintf("неизвестный сертификат сервера: %s", e.Fingerprint)
}

// ServerConfig параметры подключения к серверу.
type ServerConfig struct {
	Address  string // host:port
	Login    string
	Password string // пароль учетной записи на сервере, это не мастер-пароль
	Register bool   // создать учетную запись, если сервер это разрешает

	// CAFile необязательный файл корпоративного центра сертификации. Содержимое
	// копируется в хранилище.
	CAFile string
	// Fingerprint отпечаток, подтвержденный пользователем. Для такого сертификата
	// имя и срок действия не проверяются, как в SSH.
	Fingerprint string
	// AccountMaster мастер-пароль аккаунта, если он отличается от местного.
	AccountMaster string
}

// Record расшифрованная запись.
type Record struct {
	ID         string
	Name       string
	Login      string
	Password   string
	Data       string
	CardNumber string
	CardCVC    string
	CardDate   string
	CardOwner  string
	FileName   string // пусто, если файла нет
	// Revision меняется при каждом изменении записи. Save сравнивает его с текущим,
	// поле задает только хранилище.
	Revision string
	Pending  bool // есть изменения, не отправленные на подключенный сервер
}

// Status состояние синхронизации.
type Status struct {
	Connected bool // сервер настроен; если нет, остальные поля пусты
	Address   string
	Login     string
	Online    bool      // последнее обращение к серверу удалось
	Pending   int       // число записей с неотправленными изменениями
	LastSync  time.Time // время последней успешной синхронизации
	Err       error     // причина последней неудачи, nil после успеха
}

// SyncResult итог синхронизации.
type SyncResult struct {
	Pushed    int
	Pulled    int
	Conflicts int // число записей, для которых сохранены обе версии
}

// Manager управляет хранилищем в каталоге данных. К сети не обращается.
type Manager interface {
	// Exists сообщает, создано ли хранилище.
	Exists() (bool, error)
	// Create создает пустое хранилище, ErrVaultExists если оно уже есть.
	Create(ctx context.Context, master string) (Service, error)
	// Open открывает хранилище.
	Open(ctx context.Context, master string) (Service, error)
	// Restore создает хранилище из резервной копии. master - мастер-пароль копии.
	Restore(ctx context.Context, backupPath string, master string) (Service, error)
}

// Service открытое хранилище. Методы безопасны для одновременного вызова.
type Service interface {
	// List возвращает записи, к сети не обращается.
	List() []Record
	// Save сохраняет запись локально; пустой ID создает новую. Если newFile не
	// пуст, копирует этот файл в хранилище и FileName берет из его имени. Пустой
	// FileName при пустом newFile открепляет файл. Если Revision не пуст и запись с
	// тех пор изменилась, возвращает ErrChanged, если ее уже нет - ErrNotFound. При
	// любой ошибке запись и ее файл не меняются. К сети не обращается.
	Save(ctx context.Context, rec Record, newFile string) (Record, error)
	// Delete удаляет запись локально, к сети не обращается.
	Delete(ctx context.Context, id string) error
	// ExportFile расшифровывает файл записи в destPath. Существующий файл заменяется
	// только после успешной расшифровки.
	ExportFile(ctx context.Context, id string, destPath string) error

	// Backup сохраняет все записи и файлы в один зашифрованный файл. Копия
	// открывается мастер-паролем, действующим на момент создания.
	Backup(ctx context.Context, destPath string) error
	// Import добавляет записи из резервной копии и возвращает их число. Записи,
	// которые уже есть с тем же содержимым, пропускаются, отличающиеся
	// добавляются отдельно. ErrWrongMaster, если пароль не подходит к копии.
	Import(ctx context.Context, backupPath string, master string) (int, error)
	// ChangeMaster меняет мастер-пароль. Работает без связи: ключ на сервере
	// обновляется при следующей синхронизации.
	ChangeMaster(ctx context.Context, oldMaster string, newMaster string) error

	// Connect проверяет сервер, входит и сохраняет параметры в хранилище.
	// Локальные записи и записи аккаунта объединяются. При любой ошибке хранилище
	// и прежнее подключение не меняются.
	Connect(ctx context.Context, cfg ServerConfig) error
	// Disconnect забывает сервер. Локальные записи и данные на сервере остаются.
	Disconnect(ctx context.Context) error
	// Sync отправляет локальные изменения и получает чужие. Без сервера возвращает
	// ErrNoServer.
	Sync(ctx context.Context) (SyncResult, error)
	// Status возвращает текущее состояние, к сети не обращается.
	Status() Status

	// Close закрывает хранилище. Неотправленные изменения остаются на диске.
	Close() error
}
