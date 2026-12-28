// Package grpcclient реализует интерфейс взаимодействия с GRPC сервером.
// Пакет передает уже зашифрованные данные и переводит коды gRPC в ошибки клиента.
package grpcclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"sync"
	"time"

	"gophkeeper/internal/client/keeper"
	"gophkeeper/pkg/proto"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

var (
	ErrConflict = errors.New("данные на сервере изменены другим устройством")      // ErrConflict версия на сервере отличается от ожидаемой.
	ErrExists   = errors.New("запись уже существует на сервере")                   // ErrExists запись с таким UUID уже есть.
	ErrTooLarge = errors.New("сервер отклонил данные: превышен допустимый размер") // ErrTooLarge данные больше, чем принимает сервер.
)

// TooManyAttemptsError сервер ограничил частоту входов.
type TooManyAttemptsError struct {
	RetryAfter time.Duration // 0, если сервер не сообщил срок
}

func (e *TooManyAttemptsError) Error() string {
	if e.RetryAfter == 0 {
		return "слишком много попыток входа, повторите позже"
	}
	return fmt.Sprintf("слишком много попыток входа, повторите через %d с", int(e.RetryAfter.Seconds()))
}

// tooLargeError хранит текст сервера: при входе в нем указан срок ожидания.
type tooLargeError struct{ message string }

func (e tooLargeError) Error() string { return ErrTooLarge.Error() }
func (e tooLargeError) Unwrap() error { return ErrTooLarge }

var retryIn = regexp.MustCompile(`retry in (\d{1,6})`)

// loginError уточняет ошибку входа: код слишком больших данных при входе
// означает слишком частые попытки.
func loginError(err error) error {
	var limited tooLargeError
	if !errors.As(err, &limited) {
		return err
	}
	res := &TooManyAttemptsError{}
	if match := retryIn.FindStringSubmatch(limited.message); match != nil {
		seconds, _ := strconv.Atoi(match[1])
		res.RetryAfter = time.Duration(seconds) * time.Second
	}
	return res
}

const (
	chunkSize = 64 * 1024
	// maxListSize ограничивает размер списка записей: стандартных 4 МиБ не
	// хватает для большого хранилища.
	maxListSize = 256 * 1024 * 1024
)

// Timeouts ограничения времени сетевых операций.
type Timeouts struct {
	Login time.Duration // вход и регистрация вместе с установкой соединения
	Call  time.Duration // остальные короткие вызовы
	Idle  time.Duration // передача файла без продвижения
}

// DefaultTimeouts ограничения, если в Config они не заданы.
var DefaultTimeouts = Timeouts{Login: 10 * time.Second, Call: 30 * time.Second, Idle: 30 * time.Second}

// Config параметры соединения.
type Config struct {
	Address     string // host:port
	CA          []byte // дополнительные сертификаты CA в формате PEM
	Fingerprint string // сохраненный отпечаток сертификата сервера
	Timeouts    Timeouts
}

// Record запись в том виде, в котором она хранится на сервере.
type Record struct {
	Data        *proto.FieldKeep
	Version     int64
	FileVersion int64
}

// List содержимое аккаунта на сервере.
type List struct {
	Records map[string]Record
	Deleted map[string]bool // удаленные записи; если записи нет и здесь, сервер ее потерял
}

// Client соединение с сервером. После сетевой ошибки следующий вызов открывает
// соединение заново.
type Client struct {
	address  string
	creds    credentials.TransportCredentials
	timeouts Timeouts

	mu        sync.Mutex
	conn      *grpc.ClientConn
	token     string
	untrusted *keeper.UntrustedCertError
}

// New проверяет параметры и готовит соединение, к сети не обращается.
func New(cfg Config) (*Client, error) {
	client := &Client{address: cfg.Address, timeouts: cfg.Timeouts}
	if client.timeouts == (Timeouts{}) {
		client.timeouts = DefaultTimeouts
	}
	tlsCfg, err := tlsConfig(cfg, client.setUntrusted)
	if err != nil {
		return nil, err
	}
	client.creds = credentials.NewTLS(tlsCfg)
	if _, err := client.connect(); err != nil {
		return nil, err
	}
	return client, nil
}

func (c *Client) setUntrusted(err *keeper.UntrustedCertError) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.untrusted = err
}

func (c *Client) connect() (proto.GophKeeperClient, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.conn == nil {
		conn, err := grpc.NewClient(c.address,
			grpc.WithTransportCredentials(c.creds),
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxListSize)))
		if err != nil {
			return nil, err
		}
		c.conn = conn
		c.untrusted = nil
	}
	return proto.NewGophKeeperClient(c.conn), nil
}

// drop закрывает неисправное соединение и возвращает отклоненный сертификат,
// если причина в нем. Без этого gRPC после неудачи до двух минут отклоняет
// вызовы, не проверяя, вернулась ли связь.
func (c *Client) drop() *keeper.UntrustedCertError {
	c.mu.Lock()
	conn, untrusted := c.conn, c.untrusted
	c.conn = nil
	c.mu.Unlock()
	if conn != nil {
		_ = conn.Close()
	}
	return untrusted
}

// Close закрывает соединение и забывает токен.
func (c *Client) Close() error {
	c.drop()
	c.setToken("")
	return nil
}

func (c *Client) setToken(token string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.token = token
}

func (c *Client) withToken(ctx context.Context) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	return metadata.NewOutgoingContext(ctx, metadata.Pairs("Authorization", c.token))
}

// convert переводит ошибку gRPC в ошибку клиента. ctx - контекст вызывающего:
// его отмена не считается потерей связи.
func (c *Client) convert(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	switch st.Code() {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		if untrusted := c.drop(); untrusted != nil {
			return untrusted
		}
		return keeper.ErrOffline
	case codes.Unauthenticated:
		return keeper.ErrServerAuth
	case codes.AlreadyExists:
		return ErrExists
	case codes.Aborted:
		return ErrConflict
	case codes.NotFound:
		return keeper.ErrNotFound
	case codes.ResourceExhausted:
		return tooLargeError{st.Message()}
	default:
		return fmt.Errorf("ошибка сервера: %s (%s)", st.Message(), st.Code())
	}
}

// call выполняет короткий вызов с ограничением времени.
func call[Req, Resp any](ctx context.Context, c *Client, timeout time.Duration,
	method func(proto.GophKeeperClient, context.Context, Req, ...grpc.CallOption) (Resp, error), req Req,
) (Resp, error) {
	client, err := c.connect()
	if err != nil {
		var empty Resp
		return empty, err
	}
	callCtx, cancel := context.WithTimeout(c.withToken(ctx), timeout)
	defer cancel()
	resp, err := method(client, callCtx, req)
	if err != nil && status.Code(err) == codes.PermissionDenied {
		return resp, errDenied
	}
	return resp, c.convert(ctx, err)
}

// callIdempotent после быстрого сетевого отказа повторяет вызов один раз в новом
// соединении: сервер могли перезапустить, пока клиент простаивал.
func callIdempotent[Req, Resp any](ctx context.Context, c *Client, timeout time.Duration,
	method func(proto.GophKeeperClient, context.Context, Req, ...grpc.CallOption) (Resp, error), req Req,
) (Resp, error) {
	start := time.Now()
	resp, err := call(ctx, c, timeout, method, req)
	if errors.Is(err, keeper.ErrOffline) && time.Since(start) < timeout {
		return call(ctx, c, timeout, method, req)
	}
	return resp, err
}

var errDenied = errors.New("сервер запретил операцию")

// Register создает пользователя и запоминает его токен.
func (c *Client) Register(ctx context.Context, login string, password string, wrappedKey []byte) error {
	c.setToken("")
	resp, err := call(ctx, c, c.timeouts.Login, proto.GophKeeperClient.Register,
		&proto.RegisterRequest{Login: login, Password: password, WrappedKey: wrappedKey})
	switch {
	case errors.Is(err, ErrExists):
		return keeper.ErrUserExists
	case errors.Is(err, errDenied):
		return keeper.ErrRegistrationClosed
	case err != nil:
		return loginError(err)
	}
	c.setToken(resp.GetToken())
	return nil
}

// Login входит на сервер, запоминает токен и возвращает зашифрованный ключ данных.
func (c *Client) Login(ctx context.Context, login string, password string) ([]byte, error) {
	c.setToken("")
	resp, err := callIdempotent(ctx, c, c.timeouts.Login, proto.GophKeeperClient.Login,
		&proto.LoginRequest{Login: login, Password: password})
	if err != nil {
		return nil, loginError(err)
	}
	c.setToken(resp.GetToken())
	return resp.GetWrappedKey(), nil
}

// SetKey заменяет зашифрованный ключ данных, если на сервере хранится old.
func (c *Client) SetKey(ctx context.Context, old []byte, wrappedKey []byte) error {
	_, err := call(ctx, c, c.timeouts.Call, proto.GophKeeperClient.SetKey,
		&proto.SetKeyRequest{OldWrappedKey: old, WrappedKey: wrappedKey})
	return err
}

// List возвращает все записи пользователя.
func (c *Client) List(ctx context.Context) (List, error) {
	resp, err := callIdempotent(ctx, c, c.timeouts.Call, proto.GophKeeperClient.ListFields, &proto.ListFieldsKeepRequest{})
	if err != nil {
		return List{}, err
	}
	list := List{Records: make(map[string]Record, len(resp.GetData())), Deleted: map[string]bool{}}
	for id, data := range resp.GetData() {
		list.Records[id] = Record{Data: data, Version: resp.GetVersions()[id], FileVersion: resp.GetFileVersions()[id]}
	}
	for _, id := range resp.GetDeleted() {
		list.Deleted[id] = true
	}
	return list, nil
}

// Add создает запись id и возвращает ее версию.
func (c *Client) Add(ctx context.Context, id string, data *proto.FieldKeep) (int64, error) {
	resp, err := call(ctx, c, c.timeouts.Call, proto.GophKeeperClient.AddField,
		&proto.AddFieldKeepRequest{Uuid: id, Data: data})
	return resp.GetVersion(), err
}

// Edit изменяет запись версии base и возвращает новую версию.
func (c *Client) Edit(ctx context.Context, id string, data *proto.FieldKeep, base int64) (int64, error) {
	resp, err := call(ctx, c, c.timeouts.Call, proto.GophKeeperClient.EditField,
		&proto.EditFieldKeepRequest{Uuid: id, Data: data, BaseVersion: base})
	return resp.GetVersion(), err
}

// Delete удаляет запись версии base.
func (c *Client) Delete(ctx context.Context, id string, base int64) error {
	_, err := call(ctx, c, c.timeouts.Call, proto.GophKeeperClient.DelField,
		&proto.DeleteFieldKeepRequest{Uuid: id, BaseVersion: base})
	return err
}

// watch отменяет контекст, если за время idle ни разу не вызвана функция progress.
// Общее время передачи не ограничено: оно зависит от размера файла.
func watch(ctx context.Context, idle time.Duration) (res context.Context, progress func(), stop func()) {
	res, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(idle, cancel)
	return res, func() { timer.Reset(idle) }, func() {
		timer.Stop()
		cancel()
	}
}

// Upload передает содержимое src как файл записи id и возвращает версию файла.
// При ошибке чтения src загрузка на сервере отменяется.
func (c *Client) Upload(ctx context.Context, id string, src io.Reader) (int64, error) {
	client, err := c.connect()
	if err != nil {
		return 0, err
	}
	streamCtx, progress, stop := watch(c.withToken(ctx), c.timeouts.Idle)
	defer stop()
	stream, err := client.Upload(streamCtx)
	if err != nil {
		return 0, c.convert(ctx, err)
	}

	buf := make([]byte, chunkSize)
	for first := true; ; first = false {
		n, errRead := io.ReadFull(src, buf)
		if errRead != nil && !errors.Is(errRead, io.EOF) && !errors.Is(errRead, io.ErrUnexpectedEOF) {
			return 0, errRead
		}
		if n > 0 || first {
			progress()
			err := stream.Send(&proto.FileUploadRequest{Uuid: id, Chunk: buf[:n]})
			if errors.Is(err, io.EOF) {
				break // сервер завершил поток: причину вернет CloseAndRecv
			}
			if err != nil {
				return 0, c.convert(ctx, err)
			}
		}
		if errRead != nil {
			break
		}
	}
	progress()
	resp, err := stream.CloseAndRecv()
	return resp.GetFileVersion(), c.convert(ctx, err)
}

// Download записывает файл записи id в dst.
func (c *Client) Download(ctx context.Context, id string, dst io.Writer) error {
	client, err := c.connect()
	if err != nil {
		return err
	}
	streamCtx, progress, stop := watch(c.withToken(ctx), c.timeouts.Idle)
	defer stop()
	stream, err := client.Download(streamCtx, &proto.FileDownRequest{Uuid: id})
	if err != nil {
		return c.convert(ctx, err)
	}
	for {
		resp, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return c.convert(ctx, err)
		}
		progress()
		if _, err := dst.Write(resp.GetChunk()); err != nil {
			return err
		}
	}
}
