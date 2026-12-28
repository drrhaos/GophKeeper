package vault

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"time"

	"gophkeeper/internal/client/keeper"
	"gophkeeper/internal/crypt"
	"gophkeeper/pkg/proto"
)

const (
	vaultMagic  = "GKVAULT1\n"
	stateFormat = 1
	// unknownFile версия файла на сервере еще не проверялась.
	unknownFile = -1
)

// fileRef описывает файл записи. Сервер видит описание только зашифрованным,
// поэтому не может подменить файл незаметно.
type fileRef struct {
	Name string `json:"name"`
	Sum  string `json:"sum"`  // SHA-256 зашифрованного файла
	Size int64  `json:"size"` // размер зашифрованного файла
	Hash string `json:"hash"` // SHA-256 исходного файла
}

// content расшифрованное содержимое записи. Значение неизменяемо.
type content struct {
	Name       string   `json:"name,omitempty"`
	Login      string   `json:"login,omitempty"`
	Password   string   `json:"password,omitempty"`
	Data       string   `json:"data,omitempty"`
	CardNumber string   `json:"card_number,omitempty"`
	CardCVC    string   `json:"card_cvc,omitempty"`
	CardDate   string   `json:"card_date,omitempty"`
	CardOwner  string   `json:"card_owner,omitempty"`
	File       *fileRef `json:"file,omitempty"`
}

func jsonHash(value any) string {
	data, _ := json.Marshal(value) // типы пакета всегда кодируются
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// hash отличает любые изменения записи.
func (c content) hash() string {
	return jsonHash(c)
}

// identity одинакова у записей, одинаковых для пользователя: один и тот же файл
// каждый раз шифруется по-разному.
func (c content) identity() string {
	if c.File != nil {
		c.File = &fileRef{Name: c.File.Name, Hash: c.File.Hash}
	}
	return c.hash()
}

func (c content) toProto() *proto.FieldKeep {
	field := &proto.FieldKeep{
		Name: c.Name, Login: c.Login, Password: c.Password, Data: c.Data,
		CardNumber: c.CardNumber, CardCVC: c.CardCVC, CardDate: c.CardDate, CardOwner: c.CardOwner,
	}
	if c.File != nil {
		data, _ := json.Marshal(c.File)
		field.FileName = string(data)
	}
	return field
}

// decodeRecord расшифровывает запись сервера.
func decodeRecord(cipher *crypt.Cipher, id string, enc *proto.FieldKeep) (content, error) {
	field, err := cipher.DecRecord(id, enc)
	if err != nil {
		return content{}, err
	}
	c := content{
		Name: field.GetName(), Login: field.GetLogin(), Password: field.GetPassword(), Data: field.GetData(),
		CardNumber: field.GetCardNumber(), CardCVC: field.GetCardCVC(), CardDate: field.GetCardDate(), CardOwner: field.GetCardOwner(),
	}
	if field.GetFileName() != "" {
		c.File = &fileRef{}
		if err := json.Unmarshal([]byte(field.GetFileName()), c.File); err != nil || !c.File.valid() {
			return content{}, crypt.ErrDecrypt
		}
	}
	return c, nil
}

func (f *fileRef) valid() bool {
	return f.Name != "" && f.Size > 0 && isSum(f.Sum)
}

// entry запись хранилища вместе с состоянием синхронизации.
type entry struct {
	Content content `json:"content"`
	Hash    string  `json:"hash"`          // Content.hash()
	Rev     uint64  `json:"rev,omitempty"` // растет при каждом изменении содержимого
	Blob    bool    `json:"blob,omitempty"`
	Deleted bool    `json:"deleted,omitempty"` // удалена локально, сервер еще не знает

	Version int64    `json:"version,omitempty"` // версия на сервере, 0 - сервер о записи не знает
	Seen    int64    `json:"seen,omitempty"`    // версия до отключения сервера, см. state.Account
	Base    string   `json:"base,omitempty"`    // хеш содержимого, согласованного с сервером
	Sent    []string `json:"sent,omitempty"`    // хеши отправленного, но не подтвержденного содержимого
	Past    []string `json:"past,omitempty"`    // хеши содержимого, согласованного раньше Base

	FileVersion int64  `json:"file_version,omitempty"` // последняя проверенная версия файла на сервере
	FileSynced  string `json:"file_synced,omitempty"`  // SHA-256 файла этой версии
}

func newEntry(c content, blob bool) entry {
	return entry{Content: c, Hash: c.hash(), Blob: blob && c.File != nil, FileVersion: unknownFile}
}

// detached возвращает запись без сведений о версиях сервера. Согласованное
// содержимое остается: по нему видно, кто изменил запись, если сервер подключат снова.
func (e entry) detached() entry {
	if e.Version > 0 {
		e.Seen = e.Version
	}
	e.Version, e.FileVersion, e.FileSynced = 0, unknownFile, ""
	return e
}

// forgotten возвращает запись, которая не согласована ни с одним сервером.
func (e entry) forgotten() entry {
	e = e.detached()
	e.Seen, e.Base, e.Sent, e.Past = 0, "", nil, nil
	return e
}

// maxPast ограничивает число запоминаемых прежних версий.
const maxPast = 50

// agreed возвращает запись, согласованную с версией сервера. Прежнее содержимое
// запоминается: если сервер вернет его, значит, он восстановлен из старой копии.
func (e entry) agreed(version int64, hash string) entry {
	if e.Base != "" && e.Base != hash && !slices.Contains(e.Past, e.Base) {
		e.Past = append(slices.Clone(e.Past), e.Base)
		e.Past = e.Past[max(0, len(e.Past)-maxPast):]
	}
	e.Version, e.Base, e.Sent = version, hash, nil
	return e
}

// lastVersion последняя версия сервера, которую видело устройство.
func (e entry) lastVersion() int64 {
	if e.Version > 0 {
		return e.Version
	}
	return e.Seen
}

// revision отличает состояния записи для keeper.Record.Revision.
func (e entry) revision() string {
	return fmt.Sprintf("%d-%s", e.Rev, e.Hash)
}

// unchanged сообщает, что локальных правок после согласования не было.
func (e entry) unchanged() bool {
	return !e.Deleted && e.Hash == e.Base
}

// synced сообщает, что поля записи отправлены на сервер.
func (e entry) synced() bool {
	return e.unchanged() && e.Version > 0
}

func (e entry) filePending() bool {
	return e.Blob && e.FileSynced != e.Content.File.Sum
}

func (e entry) pending() bool {
	return !e.synced() || e.filePending()
}

// blob возвращает имя локального файла, если он есть.
func (e entry) blob() string {
	if e.Blob && e.Content.File != nil {
		return e.Content.File.Sum
	}
	return ""
}

func (e entry) record(id string, connected bool) keeper.Record {
	c := e.Content
	rec := keeper.Record{
		ID: id, Name: c.Name, Login: c.Login, Password: c.Password, Data: c.Data,
		CardNumber: c.CardNumber, CardCVC: c.CardCVC, CardDate: c.CardDate, CardOwner: c.CardOwner,
		Revision: e.revision(), Pending: connected && e.pending(),
	}
	if c.File != nil {
		rec.FileName = c.File.Name
	}
	return rec
}

// server параметры подключенного сервера.
type server struct {
	Address     string    `json:"address"`
	Login       string    `json:"login"`
	Password    string    `json:"password"`
	CA          []byte    `json:"ca,omitempty"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	LastSync    time.Time `json:"last_sync,omitzero"`

	Key     []byte   `json:"key"`                // зашифрованный ключ, который хранится на сервере
	NewKey  []byte   `json:"new_key,omitempty"`  // ключ с новым мастер-паролем, ждет отправки
	KeySent [][]byte `json:"key_sent,omitempty"` // отправленные ключи без подтверждения
}

func (s *server) account() string {
	return s.Address + "\n" + s.Login
}

// sent сообщает, что ключ отправляло это устройство.
func (s *server) sent(key []byte) bool {
	return slices.ContainsFunc(s.KeySent, func(sent []byte) bool { return bytes.Equal(sent, key) })
}

// state все данные хранилища. На диске зашифрованы.
type state struct {
	Format  int              `json:"format"`
	Records map[string]entry `json:"records"`
	Server  *server          `json:"server,omitempty"`
	// Account последний подключенный аккаунт. Поля Seen, Base и Sent записей
	// относятся только к нему.
	Account string `json:"account,omitempty"`
}

func newState() state {
	return state{Format: stateFormat, Records: map[string]entry{}}
}

// clone возвращает копию, которую можно изменять независимо.
func (s state) clone() state {
	s.Records = maps.Clone(s.Records)
	if s.Server != nil {
		srv := *s.Server
		s.Server = &srv
	}
	return s
}

func (s state) blobs() map[string]bool {
	res := map[string]bool{}
	for _, e := range s.Records {
		if sum := e.blob(); sum != "" {
			res[sum] = true
		}
	}
	return res
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

func randomID() string {
	id := make([]byte, 16)
	_, _ = rand.Read(id) // не возвращает ошибок
	return hex.EncodeToString(id)
}

// writeVault сохраняет хранилище одним файлом: ключ и данные меняются вместе.
func (d disk) writeVault(cipher *crypt.Cipher, wrapped []byte, st state) error {
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	header := append([]byte(vaultMagic), wrapped...)
	sealed := cipher.Seal(header, data)
	clear(data)
	return d.writeFile(d.vaultPath(), func(w io.Writer) error {
		if _, err := w.Write(header); err != nil {
			return err
		}
		_, err := w.Write(sealed)
		return err
	})
}

// readVault открывает хранилище мастер-паролем.
func (d disk) readVault(master []byte) (*crypt.Cipher, []byte, state, error) {
	var st state
	data, err := os.ReadFile(d.vaultPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, st, keeper.ErrNoVault
	}
	if err != nil {
		return nil, nil, st, err
	}
	size := len(vaultMagic) + crypt.WrappedSize
	if len(data) < size || !bytes.HasPrefix(data, []byte(vaultMagic)) {
		return nil, nil, st, ErrDamaged
	}
	header, wrapped := data[:size], bytes.Clone(data[len(vaultMagic):size])
	cipher, err := crypt.Unwrap(wrapped, master)
	switch {
	case errors.Is(err, crypt.ErrDecrypt):
		return nil, nil, st, keeper.ErrWrongMaster
	case err != nil:
		return nil, nil, st, ErrDamaged
	}
	plain, err := cipher.Unseal(header, data[size:])
	if err != nil {
		return nil, nil, st, ErrDamaged
	}
	defer clear(plain)
	if err := json.Unmarshal(plain, &st); err != nil {
		return nil, nil, st, ErrDamaged
	}
	if st.Format != stateFormat {
		return nil, nil, st, fmt.Errorf("хранилище создано другой версией программы (формат %d)", st.Format)
	}
	if st.Records == nil {
		st.Records = map[string]entry{}
	}
	return cipher, wrapped, st, nil
}
