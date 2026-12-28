// Package sqlstore содержит общую для Postgres и SQLite реализацию хранилища.
package sqlstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"

	"gophkeeper/internal/store"
	"gophkeeper/pkg/proto"

	"golang.org/x/crypto/bcrypt"
)

// txTimeout предел длительности транзакции. Она не прерывается при отключении
// клиента: к моменту фиксации файл уже изменен.
const txTimeout = 30 * time.Second

// dummyHash хеш со стоимостью bcrypt.DefaultCost. С ним сравнивается пароль
// неизвестного пользователя, чтобы время ответа не выдавало наличие логина.
var dummyHash = []byte("$2a$10$N9qo8uLOickgx2ZMRZoMyeIjZAgcfl7p92ldGxad68LJZdL17lhWy")

// Dialect различия баз данных. Запросы пишутся с параметрами вида ?1.
type Dialect struct {
	Param             string // префикс параметра вместо "?"
	LockUser          string // суффикс SELECT, блокирующий строку users
	LockField         string // суффикс SELECT, блокирующий строку store
	IsUniqueViolation func(err error) bool
}

// Store хранит данные в SQL базе.
type Store struct {
	db      *sql.DB
	dialect Dialect
}

var _ store.StorageInterface = (*Store)(nil)

// New создает хранилище поверх подключения с готовой схемой.
func New(db *sql.DB, dialect Dialect) *Store {
	return &Store{db: db, dialect: dialect}
}

// Close закрывает соединения с базой данных.
func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) query(text string) string {
	return strings.ReplaceAll(text, "?", s.dialect.Param)
}

func (s *Store) exec(ctx context.Context, text string, args ...any) (affected int64, err error) {
	result, err := s.db.ExecContext(ctx, s.query(text), args...)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// inTx выполняет change в транзакции.
func (s *Store) inTx(ctx context.Context, change func(tx *sql.Tx) error) error {
	ctxTx, cancel := context.WithTimeout(context.WithoutCancel(ctx), txTimeout)
	defer cancel()
	tx, err := s.db.BeginTx(ctxTx, nil)
	if err != nil {
		return err
	}
	// После Commit откат ничего не делает.
	defer func() { _ = tx.Rollback() }()
	if err := change(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// notNull заменяет nil пустым срезом: колонка ключа не допускает NULL.
func notNull(key []byte) []byte {
	if key == nil {
		return []byte{}
	}
	return key
}

func hashPassword(password string) (string, error) {
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(hash), err
}

func (s *Store) getUserID(ctx context.Context, user string) (idUser int64, err error) {
	err = s.db.QueryRowContext(ctx, s.query(`SELECT id FROM users WHERE login = ?1`), user).Scan(&idUser)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, store.ErrUserNotFound
	}
	return idUser, err
}

// UserRegister добавляет нового пользователя.
func (s *Store) UserRegister(ctx context.Context, login string, password string, wrappedKey []byte) (string, error) {
	// Предварительная проверка избавляет от лишнего хеширования, гонку исключает
	// ограничение уникальности.
	_, err := s.getUserID(ctx, login)
	if err == nil {
		return "", store.ErrLoginDuplicate
	}
	if !errors.Is(err, store.ErrUserNotFound) {
		return "", err
	}

	hash, err := hashPassword(password)
	if err != nil {
		return "", err
	}
	session := rand.Text()
	_, err = s.exec(ctx,
		`INSERT INTO users (login, password, wrapped_key, session, registered_at, last_time)
			VALUES (?1, ?2, ?3, ?4, ?5, ?5)`,
		login, hash, notNull(wrappedKey), session, time.Now().UTC())
	if err != nil && s.dialect.IsUniqueViolation(err) {
		return "", store.ErrLoginDuplicate
	}
	if err != nil {
		return "", err
	}
	return session, nil
}

// UserLogin проверяет учетные данные пользователя.
func (s *Store) UserLogin(ctx context.Context, login string, password string) ([]byte, string, error) {
	var hash, session string
	var wrappedKey []byte
	err := s.db.QueryRowContext(ctx,
		s.query(`SELECT password, wrapped_key, session FROM users WHERE login = ?1`), login).
		Scan(&hash, &wrappedKey, &session)
	if errors.Is(err, sql.ErrNoRows) {
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		return nil, "", store.ErrAuthentication
	}
	if err != nil {
		return nil, "", err
	}

	if err := bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)); err != nil {
		return nil, "", store.ErrAuthentication
	}

	_, err = s.exec(ctx, `UPDATE users SET last_time = ?1 WHERE login = ?2`, time.Now().UTC(), login)
	if err != nil {
		return nil, "", err
	}
	return wrappedKey, session, nil
}

// CheckSession проверяет, что пользователь существует и не менял пароль.
func (s *Store) CheckSession(ctx context.Context, login string, session string) error {
	var current string
	err := s.db.QueryRowContext(ctx, s.query(`SELECT session FROM users WHERE login = ?1`), login).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && current != session) {
		return store.ErrUserNotFound
	}
	return err
}

// SetPassword меняет пароль и сессию пользователя.
func (s *Store) SetPassword(ctx context.Context, login string, password string) error {
	hash, err := hashPassword(password)
	if err != nil {
		return err
	}
	affected, err := s.exec(ctx, `UPDATE users SET password = ?1, session = ?2 WHERE login = ?3`,
		hash, rand.Text(), login)
	if err == nil && affected == 0 {
		return store.ErrUserNotFound
	}
	return err
}

// ListUsers возвращает пользователей.
func (s *Store) ListUsers(ctx context.Context) ([]store.User, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT login, registered_at, last_time, (SELECT count(*) FROM store WHERE user_id = users.id)
			FROM users ORDER BY login`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []store.User
	for rows.Next() {
		var user store.User
		if err := rows.Scan(&user.Login, &user.RegisteredAt, &user.LastTime, &user.Fields); err != nil {
			return nil, err
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// DeleteUser удаляет пользователя, его записи и файлы.
func (s *Store) DeleteUser(ctx context.Context, login string, dropFile func(id string) error) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		// Блокировка пользователя не дает добавить запись, а записей - загрузить файл.
		var idUser int64
		err := tx.QueryRowContext(ctx,
			s.query(`SELECT id FROM users WHERE login = ?1`+s.dialect.LockUser), login).Scan(&idUser)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrUserNotFound
		}
		if err != nil {
			return err
		}
		ids, err := s.lockFields(ctx, tx, idUser)
		if err != nil {
			return err
		}
		// Записи удаляются каскадно.
		if _, err := tx.ExecContext(ctx, s.query(`DELETE FROM users WHERE id = ?1`), idUser); err != nil {
			return err
		}
		for _, id := range ids {
			if err := dropFile(id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) lockFields(ctx context.Context, tx *sql.Tx, idUser int64) (ids []string, err error) {
	rows, err := tx.QueryContext(ctx,
		s.query(`SELECT s.uuid FROM store s WHERE s.user_id = ?1`+s.dialect.LockField), idUser)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// SetKey заменяет зашифрованный ключ, если старое значение совпало.
func (s *Store) SetKey(ctx context.Context, user string, oldKey []byte, newKey []byte) error {
	affected, err := s.exec(ctx,
		`UPDATE users SET wrapped_key = ?1 WHERE login = ?2 AND wrapped_key = ?3`,
		notNull(newKey), user, notNull(oldKey))
	if err != nil {
		return err
	}
	if affected == 0 {
		if _, err := s.getUserID(ctx, user); err != nil {
			return err
		}
		return store.ErrConflict
	}
	return nil
}

// AddField добавляет запись с версией 1.
func (s *Store) AddField(ctx context.Context, user string, id string, data *proto.FieldKeep) (int64, error) {
	idUser, err := s.getUserID(ctx, user)
	if err != nil {
		return 0, err
	}
	now := time.Now().UTC()
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, s.query(
			`INSERT INTO store (user_id, uuid, login, password, data, card_number, card_cvc, card_date, card_owner,
				file_name, name, update_at, version)
			VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, 1)`),
			idUser,
			id,
			data.GetLogin(),
			data.GetPassword(),
			data.GetData(),
			data.GetCardNumber(),
			data.GetCardCVC(),
			data.GetCardDate(),
			data.GetCardOwner(),
			data.GetFileName(),
			data.GetName(),
			now)
		if err != nil && s.dialect.IsUniqueViolation(err) {
			return store.ErrFieldExists
		}
		if err != nil {
			return err
		}
		// Проверяется после вставки: она дожидается одновременного удаления, поэтому
		// его отметка уже видна.
		var deleted int
		err = tx.QueryRowContext(ctx, s.query(`SELECT count(*) FROM deleted WHERE uuid = ?1`), id).Scan(&deleted)
		if err == nil && deleted != 0 {
			return store.ErrFieldExists
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	return 1, nil
}

// lockedField заблокированная строка store.
type lockedField struct {
	rowID       int64
	userID      int64
	version     int64
	fileCounter int64
}

// changeField блокирует запись пользователя, проверяет ее версию и выполняет change
// в той же транзакции.
func (s *Store) changeField(ctx context.Context, user string, id string, baseVersion int64,
	change func(tx *sql.Tx, field lockedField) error) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var field lockedField
		err := tx.QueryRowContext(ctx,
			s.query(`SELECT s.id, s.user_id, s.version, s.file_counter FROM store s JOIN users u ON u.id = s.user_id
				WHERE u.login = ?1 AND s.uuid = ?2`+s.dialect.LockField),
			user, id).Scan(&field.rowID, &field.userID, &field.version, &field.fileCounter)
		if errors.Is(err, sql.ErrNoRows) {
			return store.ErrFieldNotFound
		}
		if err != nil {
			return err
		}
		if baseVersion != 0 && baseVersion != field.version {
			return store.ErrConflict
		}
		return change(tx, field)
	})
}

// EditField изменяет данные.
func (s *Store) EditField(ctx context.Context, user string, id string, data *proto.FieldKeep, baseVersion int64, dropFile func() error) (version int64, err error) {
	err = s.changeField(ctx, user, id, baseVersion, func(tx *sql.Tx, field lockedField) error {
		version = field.version + 1
		_, err := tx.ExecContext(ctx,
			s.query(`UPDATE store
			SET
				login=?1,
				password=?2,
				data=?3,
				card_number=?4,
				card_cvc=?5,
				card_date=?6,
				card_owner=?7,
				file_name=?8,
				name=?9,
				update_at=?10,
				version=?11
			WHERE
				id=?12`),
			data.GetLogin(),
			data.GetPassword(),
			data.GetData(),
			data.GetCardNumber(),
			data.GetCardCVC(),
			data.GetCardDate(),
			data.GetCardOwner(),
			data.GetFileName(),
			data.GetName(),
			time.Now().UTC(),
			version,
			field.rowID)
		if err != nil || data.GetFileName() != "" {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.query(`UPDATE store SET file_version = 0 WHERE id = ?1`), field.rowID); err != nil {
			return err
		}
		return dropFile()
	})
	if err != nil {
		return 0, err
	}
	return version, nil
}

// DelField удаляет данные и запоминает UUID записи.
func (s *Store) DelField(ctx context.Context, user string, id string, baseVersion int64, dropFile func() error) error {
	return s.changeField(ctx, user, id, baseVersion, func(tx *sql.Tx, field lockedField) error {
		if _, err := tx.ExecContext(ctx, s.query(`DELETE FROM store WHERE id = ?1`), field.rowID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, s.query(`INSERT INTO deleted (uuid, user_id, deleted_at) VALUES (?1, ?2, ?3)`),
			id, field.userID, time.Now().UTC())
		if err != nil {
			return err
		}
		return dropFile()
	})
}

// SaveFile увеличивает версию файла. Номера не повторяются и после открепления файла.
func (s *Store) SaveFile(ctx context.Context, user string, id string, onCommit func() error) (fileVersion int64, err error) {
	err = s.changeField(ctx, user, id, 0, func(tx *sql.Tx, field lockedField) error {
		fileVersion = field.fileCounter + 1
		_, err := tx.ExecContext(ctx,
			s.query(`UPDATE store SET file_counter = ?1, file_version = ?1 WHERE id = ?2`), fileVersion, field.rowID)
		if err != nil {
			return err
		}
		return onCommit()
	})
	if err != nil {
		return 0, err
	}
	return fileVersion, nil
}

// ListFields возвращает список данных. Записи и отметки об удалении читаются одним
// запросом, чтобы относиться к одному моменту времени.
func (s *Store) ListFields(ctx context.Context, user string) (*proto.ListFieldsKeepResponse, error) {
	idUser, err := s.getUserID(ctx, user)
	if err != nil {
		return nil, err
	}

	rows, err := s.db.QueryContext(ctx,
		s.query(`SELECT
			0 AS is_deleted,
			uuid,
			version,
			file_version,
			login,
			password,
			data,
			card_number,
			card_cvc,
			card_date,
			card_owner,
			file_name,
			name
		FROM
			store
		WHERE
			user_id = ?1
		UNION ALL
		SELECT 1, uuid, 0, 0, '', '', '', '', '', '', '', '', '' FROM deleted WHERE user_id = ?1`),
		idUser)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	list := &proto.ListFieldsKeepResponse{
		Data:         make(map[string]*proto.FieldKeep),
		Versions:     make(map[string]int64),
		FileVersions: make(map[string]int64),
	}
	for rows.Next() {
		var field proto.FieldKeep
		var id string
		var deleted int
		var version, fileVersion int64
		err = rows.Scan(
			&deleted,
			&id,
			&version,
			&fileVersion,
			&field.Login,
			&field.Password,
			&field.Data,
			&field.CardNumber,
			&field.CardCVC,
			&field.CardDate,
			&field.CardOwner,
			&field.FileName,
			&field.Name)
		if err != nil {
			return nil, err
		}
		if deleted != 0 {
			list.Deleted = append(list.Deleted, id)
			continue
		}
		list.Data[id] = &field
		list.Versions[id] = version
		list.FileVersions[id] = fileVersion
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return list, nil
}

// CheckField проверяет, что запись существует и принадлежит пользователю.
func (s *Store) CheckField(ctx context.Context, user string, id string) error {
	var rowID int64
	err := s.db.QueryRowContext(ctx,
		s.query(`SELECT s.id FROM store s JOIN users u ON u.id = s.user_id WHERE u.login = ?1 AND s.uuid = ?2`),
		user, id).Scan(&rowID)
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrFieldNotFound
	}
	return err
}
