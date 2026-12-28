package grpcmode

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/store"
	"gophkeeper/internal/store/mocks"
	"gophkeeper/pkg/proto"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

var conf = configure.Config{SecretKey: "0123456789abcdef0123456789abcdef"}

func assertCode(t *testing.T, want codes.Code, err error, msgAndArgs ...any) {
	t.Helper()
	assert.Equal(t, want, status.Code(err), msgAndArgs...)
}

func TestRegisterAndLogin(t *testing.T) {
	client, _ := newTestClient(t)
	ctx := context.Background()
	reg, err := client.Register(ctx, &proto.RegisterRequest{Login: "user", Password: "pass", WrappedKey: []byte("key")})
	require.NoError(t, err)
	login, err := client.Login(ctx, &proto.LoginRequest{Login: "user", Password: "pass"})
	require.NoError(t, err)
	assert.Equal(t, []byte("key"), login.GetWrappedKey())

	// Токен после регистрации живет столько же, сколько после входа.
	for _, token := range []string{reg.GetToken(), login.GetToken()} {
		claims := &UserClaims{}
		_, _, err := jwt.NewParser().ParseUnverified(token, claims)
		require.NoError(t, err)
		assert.WithinDuration(t, time.Now().Add(3*time.Hour), claims.ExpiresAt.Time, time.Minute)
		_, err = client.ListFields(withToken(token), &proto.ListFieldsKeepRequest{})
		assert.NoError(t, err)
	}

	_, err = client.Register(ctx, &proto.RegisterRequest{Login: "user", Password: "other"})
	assertCode(t, codes.AlreadyExists, err)
	for name, req := range map[string]*proto.RegisterRequest{
		"пустой логин":       {Password: "pass"},
		"пустой пароль":      {Login: "new"},
		"длинный логин":      {Login: strings.Repeat("a", 256), Password: "pass"},
		"управляющий символ": {Login: "a\x00b", Password: "pass"},
		"пароль длиннее 72":  {Login: "new", Password: strings.Repeat("a", 73)},
		"ключ длиннее 4 КиБ": {Login: "new", Password: "pass", WrappedKey: make([]byte, 4097)},
	} {
		_, err := client.Register(ctx, req)
		assertCode(t, codes.InvalidArgument, err, name)
	}

	_, errWrong := client.Login(ctx, &proto.LoginRequest{Login: "user", Password: "wrong"})
	assertCode(t, codes.Unauthenticated, errWrong)
	_, errMissing := client.Login(ctx, &proto.LoginRequest{Login: "missing", Password: "wrong"})
	assert.Equal(t, errWrong.Error(), errMissing.Error(), "ответ выдает наличие логина")
	_, err = client.Login(ctx, &proto.LoginRequest{Login: "user"})
	assertCode(t, codes.InvalidArgument, err)
}

func TestRegister_Closed(t *testing.T) {
	storage := &store.StorageContext{}
	storage.SetStorage(mocks.NewMemoryStore())
	_, err := storage.UserRegister(context.Background(), "user", "pass", nil)
	require.NoError(t, err)
	ms := &GophKeeperServer{Storage: storage, Cfg: conf}
	ms.Cfg.Registration = configure.RegistrationClosed
	for _, login := range []string{"user", "new", ""} {
		_, err := ms.Register(context.Background(), &proto.RegisterRequest{Login: login, Password: "pass"})
		assert.ErrorIs(t, err, ErrRegistration)
		assertCode(t, codes.PermissionDenied, err)
	}
	_, err = ms.Login(context.Background(), &proto.LoginRequest{Login: "user", Password: "pass"})
	assert.NoError(t, err)
}

func TestSetKey(t *testing.T) {
	client, _ := newTestClient(t)
	ctx := register(t, client, "user")
	_, err := client.SetKey(ctx, &proto.SetKeyRequest{WrappedKey: []byte("one")})
	require.NoError(t, err)
	_, err = client.SetKey(ctx, &proto.SetKeyRequest{WrappedKey: []byte("two")})
	assertCode(t, codes.Aborted, err)
	_, err = client.SetKey(ctx, &proto.SetKeyRequest{OldWrappedKey: []byte("one"), WrappedKey: make([]byte, 4096)})
	require.NoError(t, err)
	for _, key := range [][]byte{nil, make([]byte, 4097)} {
		_, err = client.SetKey(ctx, &proto.SetKeyRequest{WrappedKey: key})
		assertCode(t, codes.InvalidArgument, err)
	}
	_, err = client.SetKey(context.Background(), &proto.SetKeyRequest{WrappedKey: []byte("x")})
	assertCode(t, codes.Unauthenticated, err)
}

func TestFields(t *testing.T) {
	client, _ := newTestClient(t)
	owner, other := register(t, client, "owner"), register(t, client, "other")
	data := &proto.FieldKeep{Name: "n"}
	id := uuid.New().String()

	added, err := client.AddField(owner, &proto.AddFieldKeepRequest{Uuid: id, Data: data})
	require.NoError(t, err)
	assert.Equal(t, id, added.GetUuid())
	assert.EqualValues(t, 1, added.GetVersion())
	generated, err := client.AddField(owner, &proto.AddFieldKeepRequest{Data: data})
	require.NoError(t, err)
	assert.True(t, isFileID(generated.GetUuid()))

	_, errOwn := client.AddField(owner, &proto.AddFieldKeepRequest{Uuid: id, Data: data})
	assertCode(t, codes.AlreadyExists, errOwn)
	_, errForeign := client.AddField(other, &proto.AddFieldKeepRequest{Uuid: id, Data: data})
	assert.Equal(t, errOwn.Error(), errForeign.Error(), "ответ выдает владельца")
	for _, bad := range []string{"x", strings.ToUpper(id) + "A", "{" + id + "}", "urn:uuid:" + id, "../../etc"} {
		_, err = client.AddField(owner, &proto.AddFieldKeepRequest{Uuid: bad, Data: data})
		assertCode(t, codes.InvalidArgument, err, bad)
	}
	for _, bad := range []*proto.FieldKeep{nil, {Data: "a\x00"}} {
		_, err = client.AddField(owner, &proto.AddFieldKeepRequest{Data: bad})
		assertCode(t, codes.InvalidArgument, err)
		_, err = client.EditField(owner, &proto.EditFieldKeepRequest{Uuid: id, Data: bad})
		assertCode(t, codes.InvalidArgument, err)
	}

	edited, err := client.EditField(owner, &proto.EditFieldKeepRequest{Uuid: id, Data: &proto.FieldKeep{Name: "2"}, BaseVersion: 1})
	require.NoError(t, err)
	assert.EqualValues(t, 2, edited.GetVersion())
	assert.Equal(t, "2", edited.GetData().GetName())
	_, err = client.EditField(owner, &proto.EditFieldKeepRequest{Uuid: id, Data: data, BaseVersion: 1})
	assertCode(t, codes.Aborted, err)
	_, err = client.EditField(other, &proto.EditFieldKeepRequest{Uuid: id, Data: data})
	assertCode(t, codes.NotFound, err)
	_, err = client.EditField(owner, &proto.EditFieldKeepRequest{Uuid: uuid.New().String(), Data: data})
	assertCode(t, codes.NotFound, err)

	list, err := client.ListFields(owner, &proto.ListFieldsKeepRequest{})
	require.NoError(t, err)
	assert.Equal(t, map[string]int64{id: 2, generated.GetUuid(): 1}, list.GetVersions())
	assert.Equal(t, map[string]int64{id: 0, generated.GetUuid(): 0}, list.GetFileVersions())

	_, err = client.DelField(other, &proto.DeleteFieldKeepRequest{Uuid: id})
	assertCode(t, codes.NotFound, err)
	_, err = client.DelField(owner, &proto.DeleteFieldKeepRequest{Uuid: id, BaseVersion: 1})
	assertCode(t, codes.Aborted, err)
	deleted, err := client.DelField(owner, &proto.DeleteFieldKeepRequest{Uuid: id, BaseVersion: 2})
	require.NoError(t, err)
	assert.Equal(t, id, deleted.GetUuid())
	_, err = client.DelField(owner, &proto.DeleteFieldKeepRequest{Uuid: id})
	assertCode(t, codes.NotFound, err)
	list, err = client.ListFields(owner, &proto.ListFieldsKeepRequest{})
	require.NoError(t, err)
	assert.Equal(t, []string{id}, list.GetDeleted())
	assert.NotContains(t, list.GetData(), id)
	list, err = client.ListFields(other, &proto.ListFieldsKeepRequest{})
	require.NoError(t, err)
	assert.Empty(t, list.GetDeleted())
	for _, ctx := range []context.Context{owner, other} {
		_, err = client.AddField(ctx, &proto.AddFieldKeepRequest{Uuid: id, Data: data})
		assertCode(t, codes.AlreadyExists, err, "UUID удаленной записи использован повторно")
	}
	_, err = client.DelField(owner, &proto.DeleteFieldKeepRequest{Uuid: "x"})
	assertCode(t, codes.InvalidArgument, err)
}

// Внутренние ошибки не раскрываются клиенту.
func TestInternalError(t *testing.T) {
	client, workPath := newTestClient(t)
	ctx := register(t, client, "user")
	field, err := client.AddField(ctx, &proto.AddFieldKeepRequest{Data: &proto.FieldKeep{FileName: "f"}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(workPath, nil, 0o600)) // файл вместо директории
	err = upload(ctx, t, client, field.GetUuid(), "data")
	assertCode(t, codes.Internal, err)
	assert.Equal(t, "internal error", status.Convert(err).Message())
}

func TestTokenRevoked(t *testing.T) {
	db := mocks.NewMemoryStore()
	storage := &store.StorageContext{StorageInterface: db}
	ms := &GophKeeperServer{Storage: storage, Cfg: conf}
	resp, err := ms.Register(context.Background(), &proto.RegisterRequest{Login: "user", Password: "pass"})
	require.NoError(t, err)
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("Authorization", "Bearer "+resp.GetToken()))
	_, err = ms.ListFields(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, db.SetPassword(context.Background(), "user", "new"))
	_, err = ms.ListFields(ctx, nil)
	assert.ErrorIs(t, err, ErrNotValidToken)
	require.NoError(t, db.DeleteUser(context.Background(), "user", func(string) error { return nil }))
	_, err = ms.ListFields(ctx, nil)
	assert.ErrorIs(t, err, ErrNotValidToken)
}

func TestLogin_Limit(t *testing.T) {
	client, _ := newTestClient(t)
	register(t, client, "user")
	register(t, client, "second")
	login := func(ctx context.Context, user string, password string) error {
		_, err := client.Login(ctx, &proto.LoginRequest{Login: user, Password: password})
		return err
	}
	for range 5 {
		assertCode(t, codes.Unauthenticated, login(context.Background(), "user", "wrong"))
	}
	// Подмена заголовков при прямом подключении не обходит ограничение.
	for i, value := range []string{"8.8.8.8", "guess 8.8.8.8"} {
		ctx := metadata.AppendToOutgoingContext(context.Background(), "x-forwarded-for", value, "x-gophkeeper-client", value)
		err := login(ctx, "user", "test")
		assertCode(t, codes.ResourceExhausted, err, i)
	}
	assert.NoError(t, login(context.Background(), "second", "test"))
}

func TestUpload_Limit(t *testing.T) {
	client, workPath := newTestClientConfig(t, func(cfg *configure.Config) { cfg.MaxFileSize = 10 })
	ctx := register(t, client, "user")
	field, err := client.AddField(ctx, &proto.AddFieldKeepRequest{Data: &proto.FieldKeep{FileName: "f"}})
	require.NoError(t, err)
	id := field.GetUuid()
	require.NoError(t, upload(ctx, t, client, id, "12345", "67890"))
	assertCode(t, codes.ResourceExhausted, upload(ctx, t, client, id, "12345", "67890", "1"))

	got, err := download(ctx, t, client, id)
	require.NoError(t, err)
	assert.Equal(t, "1234567890", got)
	entries, err := os.ReadDir(workPath)
	require.NoError(t, err)
	assert.Len(t, entries, 1, "остался временный файл")
}

func TestUpload_Versions(t *testing.T) {
	client, workPath := newTestClient(t)
	ctx := register(t, client, "user")
	field, err := client.AddField(ctx, &proto.AddFieldKeepRequest{Data: &proto.FieldKeep{FileName: "f"}})
	require.NoError(t, err)
	id := field.GetUuid()
	send := func(text string) int64 {
		stream, err := client.Upload(ctx)
		require.NoError(t, err)
		require.NoError(t, stream.Send(&proto.FileUploadRequest{Uuid: id, Chunk: []byte(text)}))
		resp, err := stream.CloseAndRecv()
		require.NoError(t, err)
		assert.EqualValues(t, len(text), resp.GetSize())
		return resp.GetFileVersion()
	}
	fileVersion := func() int64 {
		list, err := client.ListFields(ctx, &proto.ListFieldsKeepRequest{})
		require.NoError(t, err)
		return list.GetFileVersions()[id]
	}
	assert.EqualValues(t, 1, send("a"))
	assert.EqualValues(t, 2, send("b"))
	assert.EqualValues(t, 2, fileVersion())

	_, err = client.EditField(ctx, &proto.EditFieldKeepRequest{Uuid: id, Data: &proto.FieldKeep{}})
	require.NoError(t, err)
	assert.Zero(t, fileVersion())
	assert.NoFileExists(t, filepath.Join(workPath, id))
	_, err = download(ctx, t, client, id)
	assertCode(t, codes.NotFound, err)
	assert.EqualValues(t, 3, send("c"))
}

func TestUpload_Concurrent(t *testing.T) {
	client, workPath := newTestClient(t)
	ctx := register(t, client, "user")
	field, err := client.AddField(ctx, &proto.AddFieldKeepRequest{Data: &proto.FieldKeep{FileName: "f"}})
	require.NoError(t, err)
	id := field.GetUuid()

	const uploads = 8
	var mu sync.Mutex
	texts := map[int64]string{}
	var wg sync.WaitGroup
	for i := range uploads {
		wg.Go(func() {
			chunk := strings.Repeat(string(rune('a'+i)), 50_000)
			stream, err := client.Upload(ctx)
			if !assert.NoError(t, err) {
				return
			}
			for range 5 {
				assert.NoError(t, stream.Send(&proto.FileUploadRequest{Uuid: id, Chunk: []byte(chunk)}))
			}
			resp, err := stream.CloseAndRecv()
			if assert.NoError(t, err) {
				mu.Lock()
				defer mu.Unlock()
				texts[resp.GetFileVersion()] = strings.Repeat(chunk, 5)
			}
		})
	}
	wg.Wait()
	require.Len(t, texts, uploads)
	got, err := download(ctx, t, client, id)
	require.NoError(t, err)
	assert.True(t, got == texts[uploads], "содержимое не соответствует последней версии")
	entries, err := os.ReadDir(workPath)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

// newTestClient запускает сервер с хранилищем в памяти.
func newTestClient(t *testing.T) (client proto.GophKeeperClient, workPath string) {
	t.Helper()
	return newTestClientConfig(t, func(*configure.Config) {})
}

func newTestClientConfig(t *testing.T, change func(cfg *configure.Config)) (client proto.GophKeeperClient, workPath string) {
	t.Helper()
	// Каталог вложен в другой, чтобы проверять выход за его пределы.
	workPath = filepath.Join(t.TempDir(), "data")
	storage := &store.StorageContext{}
	storage.SetStorage(mocks.NewMemoryStore())
	cfg := configure.Config{WorkPath: workPath, SecretKey: conf.SecretKey}
	change(&cfg)
	server := grpc.NewServer()
	proto.RegisterGophKeeperServer(server, &GophKeeperServer{
		Storage: storage,
		Cfg:     cfg,
	})
	listen, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(listen) }()
	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient(listen.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	return proto.NewGophKeeperClient(conn), workPath
}

func register(t *testing.T, client proto.GophKeeperClient, login string) context.Context {
	t.Helper()
	resp, err := client.Register(context.Background(), &proto.RegisterRequest{Login: login, Password: "test"})
	require.NoError(t, err)
	return withToken(resp.GetToken())
}

func withToken(token string) context.Context {
	return metadata.AppendToOutgoingContext(context.Background(), "Authorization", token)
}

func upload(ctx context.Context, t *testing.T, client proto.GophKeeperClient, id string, chunks ...string) error {
	t.Helper()
	stream, err := client.Upload(ctx)
	require.NoError(t, err)
	for _, chunk := range chunks {
		if err := stream.Send(&proto.FileUploadRequest{Uuid: id, Chunk: []byte(chunk)}); err != nil {
			break
		}
	}
	_, err = stream.CloseAndRecv()
	return err
}

func download(ctx context.Context, t *testing.T, client proto.GophKeeperClient, id string) (string, error) {
	t.Helper()
	stream, err := client.Download(ctx, &proto.FileDownRequest{Uuid: id})
	require.NoError(t, err)
	var data []byte
	for {
		resp, err := stream.Recv()
		if err == io.EOF {
			return string(data), nil
		}
		if err != nil {
			return "", err
		}
		data = append(data, resp.GetChunk()...)
	}
}

func TestGophKeeperServer_Files(t *testing.T) {
	client, workPath := newTestClient(t)
	owner, other := register(t, client, "owner"), register(t, client, "other")
	field, err := client.AddField(owner, &proto.AddFieldKeepRequest{Data: &proto.FieldKeep{FileName: "f"}})
	require.NoError(t, err)
	id := field.GetUuid()

	_, err = download(owner, t, client, id)
	assert.ErrorContains(t, err, ErrFileNotFound.Error())

	chunk := strings.Repeat("a", 1500)
	require.NoError(t, upload(owner, t, client, id, chunk, "end"))
	got, err := download(owner, t, client, id)
	require.NoError(t, err)
	assert.Equal(t, chunk+"end", got)

	_, err = download(other, t, client, id)
	assertCode(t, codes.NotFound, err)
	assertCode(t, codes.NotFound, upload(other, t, client, id, "hacked"))
	assertCode(t, codes.InvalidArgument, upload(owner, t, client, id), "загрузка без сообщений")
	assertCode(t, codes.Unauthenticated, upload(context.Background(), t, client, id, "hacked"))

	// Прерванная загрузка не меняет сохраненный файл.
	ctx, cancel := context.WithCancel(owner)
	stream, err := client.Upload(ctx)
	require.NoError(t, err)
	require.NoError(t, stream.Send(&proto.FileUploadRequest{Uuid: id, Chunk: []byte("partial")}))
	cancel()
	assert.Eventually(t, func() bool {
		entries, err := os.ReadDir(workPath)
		return err == nil && len(entries) == 1
	}, 5*time.Second, 10*time.Millisecond)
	got, err = download(owner, t, client, id)
	require.NoError(t, err)
	assert.Equal(t, chunk+"end", got)

	_, err = client.DelField(owner, &proto.DeleteFieldKeepRequest{Uuid: id})
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(workPath, id))
}

func TestGophKeeperServer_PathTraversal(t *testing.T) {
	client, workPath := newTestClient(t)
	ctx := register(t, client, "user")
	secret := filepath.Join(filepath.Dir(workPath), "secret")
	require.NoError(t, os.WriteFile(secret, []byte("secret"), 0o600))

	for _, id := range []string{"../secret", secret, "", ".", "{" + strings.Repeat("0", 36) + "}"} {
		_, err := download(ctx, t, client, id)
		assert.Error(t, err, id)
		assert.Error(t, upload(ctx, t, client, id, "hacked"), id)
	}
	got, err := os.ReadFile(secret)
	require.NoError(t, err)
	assert.Equal(t, "secret", string(got))
	assert.False(t, isFileID("../secret"))
}

func TestGophKeeperServer_checkToken_Rejects(t *testing.T) {
	ms := &GophKeeperServer{Cfg: conf}
	sign := func(method jwt.SigningMethod, key any, claims jwt.Claims) string {
		token, err := jwt.NewWithClaims(method, claims).SignedString(key)
		require.NoError(t, err)
		return token
	}
	valid := jwt.MapClaims{"Username": "victim", "exp": time.Now().Add(time.Hour).Unix()}
	for name, token := range map[string]string{
		"пустой ключ":     sign(jwt.SigningMethodHS256, []byte(""), valid),
		"без подписи":     sign(jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, valid),
		"без срока":       sign(jwt.SigningMethodHS256, []byte(conf.SecretKey), jwt.MapClaims{"Username": "victim"}),
		"просрочен":       sign(jwt.SigningMethodHS256, []byte(conf.SecretKey), jwt.MapClaims{"Username": "victim", "exp": 1}),
		"токен не указан": "",
	} {
		ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("Authorization", token))
		_, err := ms.checkToken(ctx)
		assert.ErrorIs(t, err, ErrNotValidToken, name)
	}
}
