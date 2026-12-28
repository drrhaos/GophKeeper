// Package grpcmode запускает сервер.
package grpcmode

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gophkeeper/internal/logger"
	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/store"
	"gophkeeper/internal/store/pg"

	"gophkeeper/pkg/proto"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
)

// UserClaims JWT структура
type UserClaims struct {
	jwt.RegisteredClaims
	Username string
}

var (
	ErrNotValidToken = errors.New("token not valid") // ErrNotValidToken токен не прошел проверку.
	ErrNotValidData  = errors.New("data not valid")  // ErrNotValidData не верный формат данных.
	ErrFileNotFound  = errors.New("file not found")  // ErrFileNotFound файл не загружен.
)

const (
	registerTokenTTL = 5 * time.Minute
	loginTokenTTL    = 3 * time.Hour
	fileChunkSize    = 64 * 1024
)

// Run запускает сервер
func Run(cfg configure.Config) {
	err := pg.Migrations(cfg)
	if err != nil {
		logger.Log.Panic("Не выполнить миграции", zap.Error(err))
	}

	tlsCreds, err := credentials.NewServerTLSFromFile(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		logger.Log.Panic("Не удалось создать сертификаты", zap.Error(err))
	}

	storeKeeper := &store.StorageContext{}
	storeKeeper.SetStorage(pg.NewDatabase(cfg.DatabaseDsn))

	listen, err := net.Listen("tcp", fmt.Sprintf(":%s", cfg.Port))
	if err != nil {
		logger.Log.Panic("Не удалось открыть порт", zap.Error(err))
	}

	// создаём gRPC-сервер без зарегистрированной службы
	s := grpc.NewServer(grpc.Creds(tlsCreds))

	// регистрируем сервис
	metricsServer := GophKeeperServer{
		Storage: storeKeeper,
		Cfg:     cfg,
	}
	proto.RegisterGophKeeperServer(s, &metricsServer)

	// получаем запрос gRPC
	if err := s.Serve(listen); err != nil {
		logger.Log.Panic("Не удалось запустить сервер", zap.Error(err))
	}
}

// GophKeeperServer поддерживает все необходимые методы сервера.
type GophKeeperServer struct {
	proto.UnimplementedGophKeeperServer

	Storage *store.StorageContext
	Cfg     configure.Config
}

// Register регистрирует нового пользователя.
func (ms *GophKeeperServer) Register(ctx context.Context, in *proto.RegisterRequest) (*proto.RegisterResponse, error) {
	var response proto.RegisterResponse

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if in.Login == "" || in.Password == "" {
		return &response, ErrNotValidData
	}

	err := ms.Storage.UserRegister(ctx, in.Login, in.Password)
	if err != nil {
		return &response, err
	}

	response.Token, err = ms.newToken(in.GetLogin(), registerTokenTTL)
	if err != nil {
		logger.Log.Warn("Ошибка создания токена:", zap.Error(err))
		return &response, err
	}

	logger.Log.Info("Пользователь аутентифицирован")

	logger.Log.Info("Новый пользователь зарегистрирован и атентифицирован")

	return &response, nil
}

// Login аутентифицирует нового пользователя.
func (ms *GophKeeperServer) Login(ctx context.Context, in *proto.LoginRequest) (*proto.LoginResponse, error) {
	var response proto.LoginResponse

	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	if in.Login == "" || in.Password == "" {
		return &response, ErrNotValidData
	}

	err := ms.Storage.UserLogin(ctx, in.Login, in.Password)
	if err != nil {
		return &response, err
	}

	response.Token, err = ms.newToken(in.GetLogin(), loginTokenTTL)
	if err != nil {
		logger.Log.Warn("Ошибка создания токена:", zap.Error(err))
		return &response, err
	}

	logger.Log.Info("Пользователь аутентифицирован")

	return &response, nil
}

// AddField добавдяет запись в хранилище.
func (ms *GophKeeperServer) AddField(ctx context.Context, in *proto.AddFieldKeepRequest) (*proto.AddFieldKeepResponse, error) {
	var response proto.AddFieldKeepResponse
	claims, err := ms.checkToken(ctx)
	if err != nil {
		return &response, err
	}

	var ok bool
	response.Uuid, response.Data, ok = ms.Storage.AddField(ctx, claims.Username, in.GetData())
	if !ok {
		return &response, ErrNotValidData
	}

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
	if in.GetData() == nil {
		return &response, ErrNotValidData
	}
	var ok bool
	response.Data, ok = ms.Storage.EditField(ctx, claims.Username, in.GetUuid(), in.GetData())
	if !ok {
		return &response, ErrNotValidData
	}
	// Пустое имя файла означает, что файл откреплен от записи.
	if in.GetData().GetFileName() == "" {
		ms.removeFile(in.GetUuid())
	}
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

	uuid, ok := ms.Storage.DelField(ctx, claims.Username, in.GetUuid())
	if !ok {
		return &response, ErrNotValidData
	}
	response.Uuid = uuid
	ms.removeFile(uuid)
	logger.Log.Info("Запись удалена")

	return &response, nil
}

// ListFields возвращает список записей.
func (ms *GophKeeperServer) ListFields(ctx context.Context, _ *proto.ListFieldsKeepRequest) (*proto.ListFielsdKeepResponse, error) {
	var response *proto.ListFielsdKeepResponse
	claims, err := ms.checkToken(ctx)
	if err != nil {
		return response, err
	}
	var ok bool
	response, ok = ms.Storage.ListFields(ctx, claims.Username)
	if !ok {
		return response, ErrNotValidData
	}

	logger.Log.Info("Данные получены")

	return response, nil
}

func (ms *GophKeeperServer) newToken(login string, ttl time.Duration) (string, error) {
	claims := &UserClaims{
		Username: login,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(ttl)),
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
	return claims, nil
}

// isFileID проверяет, что идентификатор является UUID в каноничной форме
// и его можно использовать как имя файла.
func isFileID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func (ms *GophKeeperServer) removeFile(id string) {
	if !isFileID(id) {
		return
	}
	err := os.Remove(filepath.Join(ms.Cfg.WorkPath, id))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		logger.Log.Warn("Не удалось удалить файл", zap.Error(err))
	}
}

// checkFileAccess проверяет, что запись с файлом принадлежит пользователю.
func (ms *GophKeeperServer) checkFileAccess(ctx context.Context, user string, id string) error {
	if !isFileID(id) || !ms.Storage.HasField(ctx, user, id) {
		return ErrNotValidData
	}
	return nil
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
		return err
	}
	defer func() {
		if err := file.Close(); err != nil {
			logger.Log.Warn("Ошибка при закрытии файла", zap.Error(err))
		}
	}()

	var fileSize uint32
	for {
		chunk := req.GetChunk()
		fileSize += uint32(len(chunk))
		if err := file.Write(chunk); err != nil {
			return err
		}

		req, err = stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
	}
	if err := file.Commit(); err != nil {
		return err
	}

	logger.Log.Info(fmt.Sprintf("saved file: %s, size: %d", id, fileSize))
	return stream.SendAndClose(&proto.FileUploadResponse{FileName: id, Size: fileSize})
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
		return err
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
			return err
		}
	}
}
