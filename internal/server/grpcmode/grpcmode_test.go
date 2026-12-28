// Package grpcmode запускает сервер.
package grpcmode

import (
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/store"
	"gophkeeper/internal/store/mocks"
	"gophkeeper/pkg/proto"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
)

var conf = configure.Config{SecretKey: "0123456789abcdef0123456789abcdef"}

func TestGophKeeperServer_Register(t *testing.T) {
	storeKeeper := &store.StorageContext{}
	mockStore := new(mocks.MockStore)
	mockStore.On("UserRegister", mock.Anything, "test", "test").Return(store.ErrLoginDuplicate)
	mockStore.On("UserRegister", mock.Anything, "test2", "test").Return(nil)
	storeKeeper.SetStorage(mockStore)

	type fields struct {
		UnimplementedGophKeeperServer proto.UnimplementedGophKeeperServer
		cfg                           configure.Config
	}
	type args struct {
		ctx context.Context
		in  *proto.RegisterRequest
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		want    *proto.RegisterResponse
		wantErr bool
	}{
		{
			name: "Positive #1",
			args: args{
				ctx: context.Background(),
				in: &proto.RegisterRequest{
					Login:    "test",
					Password: "test",
				},
			},
			fields: fields{
				UnimplementedGophKeeperServer: proto.UnimplementedGophKeeperServer{},
				cfg:                           conf,
			},
			want:    &proto.RegisterResponse{},
			wantErr: true,
		},
		{
			name: "Negative #2",
			args: args{
				ctx: context.Background(),
				in: &proto.RegisterRequest{
					Login:    "test2",
					Password: "test",
				},
			},
			fields: fields{
				UnimplementedGophKeeperServer: proto.UnimplementedGophKeeperServer{},
				cfg:                           conf,
			},
			want: &proto.RegisterResponse{
				Token: "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJleHAiOjE3MjA3MzI0MDQsInVzZXJuYW1lIjoidGVzdDIifQ.wxicxzfUPXyReBwUQ5FdEMibB0_KNoRT2jOuhRrieI4",
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms := &GophKeeperServer{
				UnimplementedGophKeeperServer: tt.fields.UnimplementedGophKeeperServer,
				Storage:                       storeKeeper,
				Cfg:                           tt.fields.cfg,
			}
			got, err := ms.Register(tt.args.ctx, tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("GophKeeperServer.Register() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(len(got.Token), len(tt.want.Token)) {
				t.Errorf("GophKeeperServer.Register() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGophKeeperServer_Login(t *testing.T) {
	storeKeeper := &store.StorageContext{}
	mockStore := new(mocks.MockStore)
	mockStore.On("UserLogin", mock.Anything, "test", "test").Return(store.ErrAuthentication)
	mockStore.On("UserLogin", mock.Anything, "test2", "test").Return(nil)
	storeKeeper.SetStorage(mockStore)

	type fields struct {
		UnimplementedGophKeeperServer proto.UnimplementedGophKeeperServer
		cfg                           configure.Config
	}
	type args struct {
		ctx context.Context
		in  *proto.LoginRequest
	}
	tests := []struct {
		name    string
		fields  fields
		args    args
		want    *proto.LoginResponse
		wantErr bool
	}{
		{
			name: "Negtive #1",
			args: args{
				ctx: context.Background(),
				in: &proto.LoginRequest{
					Login:    "test",
					Password: "test",
				},
			},
			fields: fields{
				UnimplementedGophKeeperServer: proto.UnimplementedGophKeeperServer{},
				cfg:                           conf,
			},
			want:    &proto.LoginResponse{},
			wantErr: true,
		},
		{
			name: "Positive #1",
			args: args{
				ctx: context.Background(),
				in: &proto.LoginRequest{
					Login:    "test2",
					Password: "test",
				},
			},
			fields: fields{
				UnimplementedGophKeeperServer: proto.UnimplementedGophKeeperServer{},
				cfg:                           conf,
			},
			want:    &proto.LoginResponse{Token: "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJleHAiOjE3MjA3NDM5ODMsIlVzZXJuYW1lIjoidGVzdDIifQ.FW-NqOjZXZluWc9_hNw9D43gq9XJkL5EZAL2V22nDiU"},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms := &GophKeeperServer{
				UnimplementedGophKeeperServer: tt.fields.UnimplementedGophKeeperServer,
				Storage:                       storeKeeper,
				Cfg:                           tt.fields.cfg,
			}
			got, err := ms.Login(tt.args.ctx, tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("GophKeeperServer.Login() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(len(got.Token), len(tt.want.Token)) {
				t.Errorf("GophKeeperServer.Login() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGophKeeperServer_AddField(t *testing.T) {
	storeKeeper := &store.StorageContext{}
	mockStore := new(mocks.MockStore)
	mockStore.On("UserLogin", mock.Anything, "test", "test").Return(nil)
	prot := proto.FieldKeep{Login: "user", Password: "password"}
	mockStore.On("AddField", mock.Anything, "test", &prot).Return("63636363636636", &prot, true)
	storeKeeper.SetStorage(mockStore)

	type fields struct {
		UnimplementedGophKeeperServer proto.UnimplementedGophKeeperServer
		cfg                           configure.Config
	}
	type args struct {
		ctx context.Context
		in  *proto.AddFieldKeepRequest
	}
	tests := []struct {
		name     string
		user     string
		password string
		fields   fields
		args     args
		want     *proto.AddFieldKeepResponse
		wantErr  bool
	}{
		{
			name:     "Positive test #1",
			user:     "test",
			password: "test",
			fields: fields{
				UnimplementedGophKeeperServer: proto.UnimplementedGophKeeperServer{},
				cfg:                           conf,
			},
			args: args{
				ctx: context.Background(),
				in: &proto.AddFieldKeepRequest{
					Data: &proto.FieldKeep{
						Login:    "user",
						Password: "password",
					},
				},
			},
			want: &proto.AddFieldKeepResponse{
				Uuid: "63636363636636",
				Data: &proto.FieldKeep{
					Login:    "user",
					Password: "password",
				},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms := &GophKeeperServer{
				UnimplementedGophKeeperServer: tt.fields.UnimplementedGophKeeperServer,
				Storage:                       storeKeeper,
				Cfg:                           tt.fields.cfg,
			}

			resp, errLogin := ms.Login(tt.args.ctx, &proto.LoginRequest{Login: tt.user, Password: tt.password})
			if errLogin != nil {
				t.Errorf("Login error = %v", errLogin)
			}

			md := metadata.New(map[string]string{"Authorization": resp.Token})
			ctx := metadata.NewIncomingContext(context.Background(), md)

			got, err := ms.AddField(ctx, tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("GophKeeperServer.AddField() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got.Uuid, tt.want.Uuid) {
				t.Errorf("GophKeeperServer.AddField() = %v, want %v", got.Uuid, tt.want.Uuid)
			}
		})
	}
}

func TestGophKeeperServer_EditField(t *testing.T) {
	storeKeeper := &store.StorageContext{}
	mockStore := new(mocks.MockStore)
	mockStore.On("UserLogin", mock.Anything, "test", "test").Return(nil)
	prot := proto.FieldKeep{Login: "user", Password: "password1"}
	mockStore.On("EditField", mock.Anything, "test", "6666", &prot).Return(&prot, true)
	storeKeeper.SetStorage(mockStore)

	type fields struct {
		UnimplementedGophKeeperServer proto.UnimplementedGophKeeperServer
		cfg                           configure.Config
	}
	type args struct {
		ctx context.Context
		in  *proto.EditFieldKeepRequest
	}
	tests := []struct {
		name     string
		user     string
		password string
		fields   fields
		args     args
		want     *proto.EditFieldKeepResponse
		wantErr  bool
	}{
		{
			name:     "Positive test #1",
			user:     "test",
			password: "test",
			fields: fields{
				UnimplementedGophKeeperServer: proto.UnimplementedGophKeeperServer{},
				cfg:                           conf,
			},
			args: args{
				ctx: context.Background(),
				in: &proto.EditFieldKeepRequest{
					Uuid: "6666",
					Data: &proto.FieldKeep{
						Login:    "user",
						Password: "password1",
					},
				},
			},
			want: &proto.EditFieldKeepResponse{
				Data: &proto.FieldKeep{
					Login:    "user",
					Password: "password1",
				},
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms := &GophKeeperServer{
				UnimplementedGophKeeperServer: tt.fields.UnimplementedGophKeeperServer,
				Storage:                       storeKeeper,
				Cfg:                           tt.fields.cfg,
			}

			resp, errLogin := ms.Login(tt.args.ctx, &proto.LoginRequest{Login: tt.user, Password: tt.password})
			if errLogin != nil {
				t.Errorf("Login error = %v", errLogin)
			}

			md := metadata.New(map[string]string{"Authorization": resp.Token})
			ctx := metadata.NewIncomingContext(context.Background(), md)

			got, err := ms.EditField(ctx, tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("GophKeeperServer.EditField() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got.Data.GetPassword(), tt.want.Data.GetPassword()) {
				t.Errorf("GophKeeperServer.EditField() = %v, want %v", got.Data.GetPassword(), tt.want.Data.GetPassword())
			}
		})
	}
}

func TestGophKeeperServer_DelField(t *testing.T) {
	storeKeeper := &store.StorageContext{}
	mockStore := new(mocks.MockStore)
	mockStore.On("UserLogin", mock.Anything, "test", "test").Return(nil)
	mockStore.On("DelField", mock.Anything, "test", "6666").Return("6666", true)
	storeKeeper.SetStorage(mockStore)

	type fields struct {
		UnimplementedGophKeeperServer proto.UnimplementedGophKeeperServer
		cfg                           configure.Config
	}
	type args struct {
		ctx context.Context
		in  *proto.DeleteFieldKeepRequest
	}
	tests := []struct {
		name     string
		user     string
		password string
		fields   fields
		args     args
		want     *proto.DeleteFieldKeepResponse
		wantErr  bool
	}{
		{
			name:     "Positive test #1",
			user:     "test",
			password: "test",
			fields: fields{
				cfg:                           conf,
				UnimplementedGophKeeperServer: proto.UnimplementedGophKeeperServer{},
			},
			args: args{
				ctx: context.Background(),
				in: &proto.DeleteFieldKeepRequest{
					Uuid: "6666",
				},
			},
			want:    &proto.DeleteFieldKeepResponse{Uuid: "6666"},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms := &GophKeeperServer{
				UnimplementedGophKeeperServer: tt.fields.UnimplementedGophKeeperServer,
				Storage:                       storeKeeper,
				Cfg:                           tt.fields.cfg,
			}
			resp, errLogin := ms.Login(tt.args.ctx, &proto.LoginRequest{Login: tt.user, Password: tt.password})
			if errLogin != nil {
				t.Errorf("Login error = %v", errLogin)
			}

			md := metadata.New(map[string]string{"Authorization": resp.Token})
			ctx := metadata.NewIncomingContext(context.Background(), md)

			got, err := ms.DelField(ctx, tt.args.in)
			if (err != nil) != tt.wantErr {
				t.Errorf("GophKeeperServer.DelField() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got.Uuid, tt.want.Uuid) {
				t.Errorf("GophKeeperServer.DelField() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGophKeeperServer_ListFields(t *testing.T) {
	storeKeeper := &store.StorageContext{}
	mockStore := new(mocks.MockStore)
	mockStore.On("UserLogin", mock.Anything, "test", "test").Return(nil)
	field := proto.FieldKeep{
		Login:    "user",
		Password: "password",
	}
	resp := &proto.ListFielsdKeepResponse{
		Data: make(map[string]*proto.FieldKeep),
	}

	resp.Data["6666"] = &field
	mockStore.On("ListFields", mock.Anything, "test").Return(resp, true)
	storeKeeper.SetStorage(mockStore)

	type fields struct {
		UnimplementedGophKeeperServer proto.UnimplementedGophKeeperServer
		cfg                           configure.Config
	}
	type args struct {
		ctx context.Context
		in1 *proto.ListFieldsKeepRequest
	}
	tests := []struct {
		name     string
		user     string
		password string
		fields   fields
		args     args
		want     *proto.ListFielsdKeepResponse
		wantErr  bool
	}{
		{
			name:     "Positive test #1",
			user:     "test",
			password: "test",
			fields: fields{
				cfg:                           conf,
				UnimplementedGophKeeperServer: proto.UnimplementedGophKeeperServer{},
			},
			args: args{
				ctx: context.Background(),
				in1: &proto.ListFieldsKeepRequest{},
			},
			want:    resp,
			wantErr: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms := &GophKeeperServer{
				UnimplementedGophKeeperServer: tt.fields.UnimplementedGophKeeperServer,
				Storage:                       storeKeeper,
				Cfg:                           tt.fields.cfg,
			}

			resp, errLogin := ms.Login(tt.args.ctx, &proto.LoginRequest{Login: tt.user, Password: tt.password})
			if errLogin != nil {
				t.Errorf("Login error = %v", errLogin)
			}

			md := metadata.New(map[string]string{"Authorization": resp.Token})
			ctx := metadata.NewIncomingContext(context.Background(), md)

			got, err := ms.ListFields(ctx, tt.args.in1)
			if (err != nil) != tt.wantErr {
				t.Errorf("GophKeeperServer.ListFields() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !reflect.DeepEqual(got.GetData(), tt.want.GetData()) {
				t.Errorf("GophKeeperServer.ListFields() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGophKeeperServer_checkToken(t *testing.T) {
	storeKeeper := &store.StorageContext{}
	mockStore := new(mocks.MockStore)
	mockStore.On("UserLogin", mock.Anything, "test", "test").Return(nil)
	mockStore.On("UserLogin", mock.Anything, "test", "test2").Return(store.ErrAuthentication)
	storeKeeper.SetStorage(mockStore)

	type fields struct {
		UnimplementedGophKeeperServer proto.UnimplementedGophKeeperServer
		cfg                           configure.Config
	}
	type args struct {
		ctx context.Context
	}
	tests := []struct {
		name     string
		user     string
		password string
		fields   fields
		args     args
		want     *UserClaims
		wantErr  bool
	}{
		{
			name:     "Positive test #1",
			user:     "test",
			password: "test",
			fields: fields{
				UnimplementedGophKeeperServer: proto.UnimplementedGophKeeperServer{},
				cfg:                           conf,
			},
			args: args{ctx: context.Background()},
			want: &UserClaims{
				Username: "test",
			},
			wantErr: false,
		},
		{
			name:     "Negative test #1",
			user:     "test",
			password: "test2",
			fields: fields{
				UnimplementedGophKeeperServer: proto.UnimplementedGophKeeperServer{},
				cfg:                           conf,
			},
			args:    args{ctx: context.Background()},
			want:    &UserClaims{},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ms := &GophKeeperServer{
				UnimplementedGophKeeperServer: tt.fields.UnimplementedGophKeeperServer,
				Storage:                       storeKeeper,
				Cfg:                           tt.fields.cfg,
			}

			resp, _ := ms.Login(tt.args.ctx, &proto.LoginRequest{Login: tt.user, Password: tt.password})

			md := metadata.New(map[string]string{"Authorization": resp.Token})
			ctx := metadata.NewIncomingContext(context.Background(), md)

			got, err := ms.checkToken(ctx)
			if (err != nil) != tt.wantErr {
				t.Errorf("GophKeeperServer.checkToken() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got.Username, tt.want.Username) {
				t.Errorf("GophKeeperServer.checkToken() = %v, want %v", got, tt.want)
			}
		})
	}
}

// newTestClient запускает сервер с хранилищем в памяти.
func newTestClient(t *testing.T) (client proto.GophKeeperClient, workPath string) {
	t.Helper()
	// Каталог вложен в другой, чтобы проверять выход за его пределы.
	workPath = filepath.Join(t.TempDir(), "data")
	storage := &store.StorageContext{}
	storage.SetStorage(mocks.NewMemoryStore())
	server := grpc.NewServer()
	proto.RegisterGophKeeperServer(server, &GophKeeperServer{
		Storage: storage,
		Cfg:     configure.Config{WorkPath: workPath, SecretKey: conf.SecretKey},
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
	return metadata.AppendToOutgoingContext(context.Background(), "Authorization", resp.GetToken())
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
	assert.Error(t, err)
	assert.Error(t, upload(other, t, client, id, "hacked"))
	assert.Error(t, upload(owner, t, client, id), "загрузка без сообщений")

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
