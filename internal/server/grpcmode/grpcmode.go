// Package grpcmode реализует gRPC сервер.
package grpcmode

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gophkeeper/internal/logger"
	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/server/gateway"
	"gophkeeper/internal/store"

	"gophkeeper/pkg/proto"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

// UserClaims JWT структура
type UserClaims struct {
	jwt.RegisteredClaims
	Username string
	Session  string // см. store.StorageInterface.UserRegister
}

var (
	ErrNotValidToken = status.Error(codes.Unauthenticated, "token not valid")         // ErrNotValidToken токен не прошел проверку.
	ErrNotValidData  = status.Error(codes.InvalidArgument, "data not valid")          // ErrNotValidData не верный формат данных.
	ErrFileNotFound  = status.Error(codes.NotFound, "file not found")                 // ErrFileNotFound файл не загружен.
	ErrRegistration  = status.Error(codes.PermissionDenied, "registration is closed") // ErrRegistration регистрация закрыта.
	ErrFileTooLarge  = status.Error(codes.ResourceExhausted, "file too large")        // ErrFileTooLarge файл больше MAX_FILE_SIZE.
)

const (
	tokenTTL         = 3 * time.Hour
	fileChunkSize    = 64 * 1024
	maxWrappedKeyLen = 4 * 1024
	keepaliveTime    = 2 * time.Minute // как часто проверять неактивные соединения
)

// statusCodes соответствие ошибок хранилища кодам gRPC.
var statusCodes = map[error]codes.Code{
	store.ErrLoginDuplicate:  codes.AlreadyExists,
	store.ErrFieldExists:     codes.AlreadyExists,
	store.ErrAuthentication:  codes.Unauthenticated,
	store.ErrUserNotFound:    codes.Unauthenticated,
	store.ErrFieldNotFound:   codes.NotFound,
	store.ErrConflict:        codes.Aborted,
	context.Canceled:         codes.Canceled,
	context.DeadlineExceeded: codes.DeadlineExceeded,
}

// statusError переводит ошибку в статус gRPC. Подробности внутренних ошибок
// остаются в журнале и клиенту не передаются.
func statusError(err error) error {
	for target, code := range statusCodes {
		if errors.Is(err, target) {
			return status.Error(code, target.Error())
		}
	}
	logger.Log.Error("Внутренняя ошибка", zap.Error(err))
	return status.Error(codes.Internal, "internal error")
}

// NewServer создает gRPC сервер с TLS. Регистрация закрыта, если явно не разрешена.
func NewServer(cfg configure.Config, cert tls.Certificate, storage store.StorageInterface, opts ...grpc.ServerOption) *grpc.Server {
	if cfg.Registration == "" {
		cfg.Registration = configure.RegistrationClosed
	}
	tlsCreds := credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12})
	s := grpc.NewServer(append([]grpc.ServerOption{
		grpc.Creds(tlsCreds),
		grpc.KeepaliveParams(keepalive.ServerParameters{Time: keepaliveTime}),
		// Stop ждет обработчики, чтобы после него можно было закрыть хранилище.
		grpc.WaitForHandlers(true),
	}, opts...)...)
	proto.RegisterGophKeeperServer(s, &GophKeeperServer{
		Storage: &store.StorageContext{StorageInterface: storage},
		Cfg:     cfg,
	})
	return s
}

// GophKeeperServer поддерживает все необходимые методы сервера.
type GophKeeperServer struct {
	proto.UnimplementedGophKeeperServer

	Storage *store.StorageContext
	Cfg     configure.Config

	limiter loginLimiter
}

// validText проверяет, что строки можно сохранить: Postgres не хранит символ NUL.
func validText(values ...string) bool {
	for _, value := range values {
		if strings.ContainsRune(value, 0) {
			return false
		}
	}
	return true
}

func validField(data *proto.FieldKeep) bool {
	return data != nil && validText(data.GetName(), data.GetLogin(), data.GetPassword(), data.GetData(),
		data.GetCardNumber(), data.GetCardCVC(), data.GetCardDate(), data.GetCardOwner(), data.GetFileName())
}

// Register регистрирует нового пользователя.
func (ms *GophKeeperServer) Register(ctx context.Context, in *proto.RegisterRequest) (*proto.RegisterResponse, error) {
	var response proto.RegisterResponse

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Проверяется первой, чтобы ответ не зависел от логина.
	if ms.Cfg.Registration == configure.RegistrationClosed {
		return &response, ErrRegistration
	}
	if !store.ValidLogin(in.GetLogin()) || !store.ValidPassword(in.GetPassword()) || len(in.GetWrappedKey()) > maxWrappedKeyLen {
		return &response, ErrNotValidData
	}

	session, err := ms.Storage.UserRegister(ctx, in.GetLogin(), in.GetPassword(), in.GetWrappedKey())
	if err != nil {
		return &response, statusError(err)
	}

	response.Token, err = ms.newToken(in.GetLogin(), session)
	if err != nil {
		return &response, statusError(err)
	}
	ms.limiter.trust(in.GetLogin(), gateway.ClientAddress(ctx))

	logger.Log.Info("Новый пользователь зарегистрирован и аутентифицирован")

	return &response, nil
}

// Login аутентифицирует пользователя.
func (ms *GophKeeperServer) Login(ctx context.Context, in *proto.LoginRequest) (*proto.LoginResponse, error) {
	var response proto.LoginResponse

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if !store.ValidLogin(in.GetLogin()) || !store.ValidPassword(in.GetPassword()) {
		return &response, ErrNotValidData
	}

	address := gateway.ClientAddress(ctx)
	if wait := ms.limiter.acquire(in.GetLogin(), address); wait > 0 {
		logger.Log.Warn("Превышено число попыток входа", zap.String("address", address))
		return &response, status.Errorf(codes.ResourceExhausted,
			"too many login attempts, retry in %d s", int(wait.Seconds())+1)
	}

	wrappedKey, session, err := ms.Storage.UserLogin(ctx, in.GetLogin(), in.GetPassword())
	if !errors.Is(err, store.ErrAuthentication) {
		ms.limiter.release(in.GetLogin(), address)
	}
	if err != nil {
		return &response, statusError(err)
	}
	ms.limiter.trust(in.GetLogin(), address)

	response.Token, err = ms.newToken(in.GetLogin(), session)
	if err != nil {
		return &response, statusError(err)
	}
	response.WrappedKey = wrappedKey

	logger.Log.Info("Пользователь аутентифицирован")

	return &response, nil
}

// SetKey заменяет зашифрованный ключ данных, если клиент знает его текущее значение.
func (ms *GophKeeperServer) SetKey(ctx context.Context, in *proto.SetKeyRequest) (*proto.SetKeyResponse, error) {
	var response proto.SetKeyResponse
	claims, err := ms.checkToken(ctx)
	if err != nil {
		return &response, err
	}
	// Пустой ключ сделал бы записи пользователя нечитаемыми.
	if len(in.GetWrappedKey()) == 0 || len(in.GetWrappedKey()) > maxWrappedKeyLen {
		return &response, ErrNotValidData
	}
	err = ms.Storage.SetKey(ctx, claims.Username, in.GetOldWrappedKey(), in.GetWrappedKey())
	if err != nil {
		return &response, statusError(err)
	}
	logger.Log.Info("Ключ данных изменен")

	return &response, nil
}

// AddField добавляет запись в хранилище.
func (ms *GophKeeperServer) AddField(ctx context.Context, in *proto.AddFieldKeepRequest) (*proto.AddFieldKeepResponse, error) {
	var response proto.AddFieldKeepResponse
	claims, err := ms.checkToken(ctx)
	if err != nil {
		return &response, err
	}

	id := in.GetUuid()
	if id == "" {
		id = uuid.New().String()
	}
	if !isFileID(id) || !validField(in.GetData()) {
		return &response, ErrNotValidData
	}
	response.Version, err = ms.Storage.AddField(ctx, claims.Username, id, in.GetData())
	if err != nil {
		return &response, statusError(err)
	}
	response.Uuid = id
	response.Data = in.GetData()

	logger.Log.Info("Данные добавлены")

	return &response, nil
}

// EditField изменяет запись в хранилище.
func (ms *GophKeeperServer) EditField(ctx context.Context, in *proto.EditFieldKeepRequest) (*proto.EditFieldKeepResponse, error) {
	var response proto.EditFieldKeepResponse
	claims, err := ms.checkToken(ctx)
	if err != nil {
		return &response, err
	}
	if !isFileID(in.GetUuid()) || !validField(in.GetData()) {
		return &response, ErrNotValidData
	}
	// Пустое имя файла означает, что файл откреплен от записи.
	response.Version, err = ms.Storage.EditField(ctx, claims.Username, in.GetUuid(), in.GetData(), in.GetBaseVersion(),
		func() error { return ms.removeFile(in.GetUuid()) })
	if err != nil {
		return &response, statusError(err)
	}
	response.Data = in.GetData()
	logger.Log.Info("Данные изменены")

	return &response, nil
}

// DelField удаляет запись из хранилища.
func (ms *GophKeeperServer) DelField(ctx context.Context, in *proto.DeleteFieldKeepRequest) (*proto.DeleteFieldKeepResponse, error) {
	var response proto.DeleteFieldKeepResponse
	claims, err := ms.checkToken(ctx)
	if err != nil {
		return &response, err
	}
	if !isFileID(in.GetUuid()) {
		return &response, ErrNotValidData
	}

	err = ms.Storage.DelField(ctx, claims.Username, in.GetUuid(), in.GetBaseVersion(),
		func() error { return ms.removeFile(in.GetUuid()) })
	if err != nil {
		return &response, statusError(err)
	}
	response.Uuid = in.GetUuid()
	logger.Log.Info("Запись удалена")

	return &response, nil
}

// ListFields возвращает список записей.
func (ms *GophKeeperServer) ListFields(ctx context.Context, _ *proto.ListFieldsKeepRequest) (*proto.ListFieldsKeepResponse, error) {
	claims, err := ms.checkToken(ctx)
	if err != nil {
		return nil, err
	}
	response, err := ms.Storage.ListFields(ctx, claims.Username)
	if err != nil {
		return nil, statusError(err)
	}

	logger.Log.Info("Данные получены")

	return response, nil
}

func (ms *GophKeeperServer) newToken(login string, session string) (string, error) {
	claims := &UserClaims{
		Username: login,
		Session:  session,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(tokenTTL)),
		},
	}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte(ms.Cfg.SecretKey))
}

func (ms *GophKeeperServer) checkToken(ctx context.Context) (*UserClaims, error) {
	var token string
	md, ok := metadata.FromIncomingContext(ctx)
	if ok {
		values := md.Get("Authorization")
		if len(values) > 0 {
			token = strings.TrimPrefix(values[0], "Bearer ")
		}
	}

	claims := &UserClaims{}
	parsedToken, err := jwt.ParseWithClaims(token, claims,
		func(_ *jwt.Token) (interface{}, error) {
			return []byte(ms.Cfg.SecretKey), nil
		},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithExpirationRequired())

	if err != nil || !parsedToken.Valid {
		logger.Log.Warn("Недействительный JWT-токен")
		return claims, ErrNotValidToken
	}
	// Смена пароля и удаление пользователя отзывают выданные токены.
	err = ms.Storage.CheckSession(ctx, claims.Username, claims.Session)
	if errors.Is(err, store.ErrUserNotFound) {
		return claims, ErrNotValidToken
	}
	if err != nil {
		return claims, statusError(err)
	}
	return claims, nil
}

// isFileID проверяет, что идентификатор является UUID в каноничной форме
// и его можно использовать как имя файла.
func isFileID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func (ms *GophKeeperServer) removeFile(id string) error {
	return RemoveFile(ms.Cfg.WorkPath, id)
}

// RemoveFile удаляет файл записи id, если он есть.
func RemoveFile(workPath string, id string) error {
	if !isFileID(id) {
		return nil // файл с таким именем не мог быть загружен
	}
	err := os.Remove(filepath.Join(workPath, id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// checkFileAccess проверяет, что запись с файлом принадлежит пользователю.
func (ms *GophKeeperServer) checkFileAccess(ctx context.Context, user string, id string) error {
	if !isFileID(id) {
		return ErrNotValidData
	}
	if err := ms.Storage.CheckField(ctx, user, id); err != nil {
		return statusError(err)
	}
	return nil
}

func (ms *GophKeeperServer) maxFileSize() int64 {
	if ms.Cfg.MaxFileSize > 0 {
		return ms.Cfg.MaxFileSize
	}
	return configure.DefaultMaxFileSize
}

// Upload загрузка файла на сервер. UUID записи передается в первом сообщении.
func (ms *GophKeeperServer) Upload(stream proto.GophKeeper_UploadServer) error {
	claims, err := ms.checkToken(stream.Context())
	if err != nil {
		return err
	}

	req, err := stream.Recv()
	if errors.Is(err, io.EOF) {
		return ErrNotValidData
	}
	if err != nil {
		return err
	}
	id := req.GetUuid()
	if err := ms.checkFileAccess(stream.Context(), claims.Username, id); err != nil {
		return err
	}

	file := NewFile()
	if err := file.SetFile(id, ms.Cfg.WorkPath); err != nil {
		return statusError(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			logger.Log.Warn("Ошибка при закрытии файла", zap.Error(err))
		}
	}()

	var fileSize int64
	for {
		chunk := req.GetChunk()
		fileSize += int64(len(chunk))
		if fileSize > ms.maxFileSize() {
			return ErrFileTooLarge
		}
		if err := file.Write(chunk); err != nil {
			return statusError(err)
		}

		req, err = stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	// Долгая запись на диск выполняется до блокировки записи.
	if err := file.Sync(); err != nil {
		return statusError(err)
	}
	// Файл заменяется под блокировкой записи, поэтому при одновременных загрузках
	// остается файл, получивший последнюю версию.
	fileVersion, err := ms.Storage.SaveFile(stream.Context(), claims.Username, id, file.Commit)
	if err != nil {
		return statusError(err)
	}

	logger.Log.Info(fmt.Sprintf("saved file: %s, size: %d", id, fileSize))
	return stream.SendAndClose(&proto.FileUploadResponse{FileName: id, Size: uint32(fileSize), FileVersion: fileVersion})
}

// Download выгрузка файла с сервера.
func (ms *GophKeeperServer) Download(req *proto.FileDownRequest, stream proto.GophKeeper_DownloadServer) error {
	claims, err := ms.checkToken(stream.Context())
	if err != nil {
		return err
	}

	id := req.GetUuid()
	if err := ms.checkFileAccess(stream.Context(), claims.Username, id); err != nil {
		return err
	}

	f, err := os.Open(filepath.Join(ms.Cfg.WorkPath, id))
	if errors.Is(err, os.ErrNotExist) {
		return ErrFileNotFound
	}
	if err != nil {
		return statusError(err)
	}
	defer f.Close()

	buf := make([]byte, fileChunkSize)
	for {
		n, err := f.Read(buf)
		if n > 0 {
			if err := stream.Send(&proto.FileDownResponse{Chunk: buf[:n]}); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			logger.Log.Info(fmt.Sprintf("return file: %s", id))
			return nil
		}
		if err != nil {
			return statusError(err)
		}
	}
}
