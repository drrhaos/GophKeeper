// Package grpcclient реализует интерфейс взаимодействия с GRPC сервером.
package grpcclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"gophkeeper/internal/client/configure"
	"gophkeeper/internal/crypt"

	"gophkeeper/pkg/proto"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

// GRPCClient хранит соединение с сервером.
type GRPCClient struct {
	client proto.GophKeeperClient
	token  string
	cipher *crypt.Cipher
}

// dial открывает соединение. Без TLS клиент работает, только если CAFile пуст.
func dial(cfg configure.Config) (*grpc.ClientConn, error) {
	creds := insecure.NewCredentials()
	if cfg.CAFile != "" {
		var err error
		creds, err = credentials.NewClientTLSFromFile(cfg.CAFile, "localhost")
		if err != nil {
			return nil, err
		}
	}
	return grpc.NewClient(cfg.Address, grpc.WithTransportCredentials(creds))
}

// open соединяется с сервером и получает токен функцией auth.
func open(cfg configure.Config, user string, auth func(proto.GophKeeperClient) (string, error)) (*GRPCClient, error) {
	cipher, err := crypt.NewCipher(cfg.Secret, user)
	if err != nil {
		return nil, err
	}
	conn, err := dial(cfg)
	if err != nil {
		return nil, err
	}

	client := proto.NewGophKeeperClient(conn)
	token, err := auth(client)
	if err != nil {
		conn.Close()
		return nil, err
	}
	return &GRPCClient{client: client, token: token, cipher: cipher}, nil
}

// Connect устанавливает соединение с сервером.
func Connect(cfg configure.Config, user string, password string) (*GRPCClient, error) {
	return open(cfg, user, func(client proto.GophKeeperClient) (string, error) {
		res, err := client.Login(context.Background(), &proto.LoginRequest{Login: user, Password: password})
		return res.GetToken(), err
	})
}

// Reg регистрирует нового пользователя.
func Reg(cfg configure.Config, user string, password string) (*GRPCClient, error) {
	return open(cfg, user, func(client proto.GophKeeperClient) (string, error) {
		res, err := client.Register(context.Background(), &proto.RegisterRequest{Login: user, Password: password})
		return res.GetToken(), err
	})
}

func (client *GRPCClient) withToken(ctx context.Context) context.Context {
	return metadata.NewOutgoingContext(ctx, metadata.Pairs("Authorization", client.token))
}

// GetListFields получает с сервера список записей. Если часть записей не удалось
// расшифровать, возвращает остальные вместе с ошибкой.
func (client *GRPCClient) GetListFields() (*proto.ListFielsdKeepResponse, error) {
	respEnc, err := client.client.ListFields(client.withToken(context.Background()), &proto.ListFieldsKeepRequest{})
	if err != nil {
		return nil, err
	}

	respDec := &proto.ListFielsdKeepResponse{
		Data: make(map[string]*proto.FieldKeep),
	}

	var errs []error
	for key, enc := range respEnc.GetData() {
		dec, err := client.cipher.DecField(enc)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", key, err))
			continue
		}
		respDec.Data[key] = dec
	}

	return respDec, errors.Join(errs...)
}

// SaveField сохранение записи на сервере.
func (client *GRPCClient) SaveField(field *proto.EditFieldKeepRequest) (*proto.EditFieldKeepResponse, error) {
	enc, err := client.cipher.EncField(field.GetData())
	if err != nil {
		return nil, err
	}

	respEnc, err := client.client.EditField(client.withToken(context.Background()),
		&proto.EditFieldKeepRequest{Uuid: field.GetUuid(), Data: enc})
	if err != nil {
		return nil, err
	}

	dec, err := client.cipher.DecField(respEnc.GetData())
	if err != nil {
		return nil, err
	}
	return &proto.EditFieldKeepResponse{Data: dec}, nil
}

// AddField добавление записи на сервере.
func (client *GRPCClient) AddField(field *proto.AddFieldKeepRequest) (*proto.AddFieldKeepResponse, error) {
	enc, err := client.cipher.EncField(field.GetData())
	if err != nil {
		return nil, err
	}

	respEnc, err := client.client.AddField(client.withToken(context.Background()), &proto.AddFieldKeepRequest{Data: enc})
	if err != nil {
		return nil, err
	}

	dec, err := client.cipher.DecField(respEnc.GetData())
	if err != nil {
		return nil, err
	}
	return &proto.AddFieldKeepResponse{Uuid: respEnc.GetUuid(), Data: dec}, nil
}

// DelField удаление записи на сервере.
func (client *GRPCClient) DelField(field *proto.DeleteFieldKeepRequest) (*proto.DeleteFieldKeepResponse, error) {
	return client.client.DelField(client.withToken(context.Background()), field)
}

// uploadWriter отправляет записанные данные в поток загрузки.
type uploadWriter struct {
	stream proto.GophKeeper_UploadClient
	uuid   string
}

func (w *uploadWriter) Write(chunk []byte) (int, error) {
	if err := w.stream.Send(&proto.FileUploadRequest{Uuid: w.uuid, Chunk: chunk}); err != nil {
		return 0, err
	}
	return len(chunk), nil
}

// downloadReader читает данные из потока выгрузки.
type downloadReader struct {
	stream proto.GophKeeper_DownloadClient
	chunk  []byte
}

func (r *downloadReader) Read(p []byte) (int, error) {
	for len(r.chunk) == 0 {
		resp, err := r.stream.Recv()
		if err != nil {
			return 0, err
		}
		r.chunk = resp.GetChunk()
	}
	n := copy(p, r.chunk)
	r.chunk = r.chunk[n:]
	return n, nil
}

// Upload шифрует файл и загружает его на сервер для записи uuid.
func (client *GRPCClient) Upload(ctx context.Context, uuid string, filePath string) error {
	file, err := os.Open(filePath)
	if err != nil {
		return err
	}
	defer file.Close()

	// При ошибке чтения файла отмена контекста прерывает загрузку на сервере.
	ctx, cancel := context.WithCancel(client.withToken(ctx))
	defer cancel()
	stream, err := client.client.Upload(ctx)
	if err != nil {
		return err
	}

	err = client.cipher.EncryptStream(&uploadWriter{stream: stream, uuid: uuid}, file)
	// io.EOF означает, что сервер завершил поток: причину вернет CloseAndRecv.
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	_, err = stream.CloseAndRecv()
	return err
}

// Download загружает файл записи uuid с сервера и расшифровывает его в destPath.
// Существующий файл заменяется только после успешной загрузки.
func (client *GRPCClient) Download(ctx context.Context, uuid string, destPath string) error {
	ctx, cancel := context.WithCancel(client.withToken(ctx))
	defer cancel()
	stream, err := client.client.Download(ctx, &proto.FileDownRequest{Uuid: uuid})
	if err != nil {
		return err
	}

	file, err := os.CreateTemp(filepath.Dir(destPath), ".gophkeeper-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())

	err = client.cipher.DecryptStream(file, &downloadReader{stream: stream})
	if errClose := file.Close(); err == nil {
		err = errClose
	}
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), destPath)
}
