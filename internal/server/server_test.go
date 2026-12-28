package server

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/server/gateway"
	"gophkeeper/internal/store"
	"gophkeeper/internal/store/mocks"
	"gophkeeper/internal/testcert"
	"gophkeeper/pkg/proto"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func freePort(t *testing.T) string {
	t.Helper()
	listen, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listen.Close()
	_, port, err := net.SplitHostPort(listen.Addr().String())
	require.NoError(t, err)
	return port
}

// slowStore задерживает вход, пока не закрыт release или не отменен запрос.
type slowStore struct {
	*mocks.MemoryStore
	started chan struct{}
	release chan struct{}
}

func (s *slowStore) UserLogin(ctx context.Context, login string, password string) ([]byte, string, error) {
	s.started <- struct{}{}
	select {
	case <-s.release:
		return s.MemoryStore.UserLogin(ctx, login, password)
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
}

type fixture struct {
	cfg    configure.Config
	stop   context.CancelFunc
	done   chan error
	client proto.GophKeeperClient
	store  *slowStore
}

func start(t *testing.T, timeout time.Duration) *fixture {
	t.Helper()
	cert, err := tls.LoadX509KeyPair(testcert.Write(t))
	require.NoError(t, err)
	f := &fixture{
		cfg: configure.Config{Port: freePort(t), PortRest: freePort(t), WorkPath: t.TempDir(),
			StaticPath: t.TempDir(), SecretKey: strings.Repeat("k", 32), Registration: configure.RegistrationOpen},
		done:  make(chan error, 1),
		store: &slowStore{mocks.NewMemoryStore(), make(chan struct{}, 10), make(chan struct{})},
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.stop = cancel
	t.Cleanup(cancel)
	go func() { f.done <- serve(ctx, f.cfg, cert, f.store, timeout) }()

	conn, err := grpc.NewClient("127.0.0.1:"+f.cfg.Port,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{InsecureSkipVerify: true})))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	f.client = proto.NewGophKeeperClient(conn)
	return f
}

func (f *fixture) wait(t *testing.T) error {
	t.Helper()
	select {
	case err := <-f.done:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("сервер не остановился")
		return nil
	}
}

func (f *fixture) loginBoth(t *testing.T) (grpcErr chan error, restCode chan int) {
	t.Helper()
	_, err := f.client.Register(context.Background(), &proto.RegisterRequest{Login: "user", Password: "pass"},
		grpc.WaitForReady(true))
	require.NoError(t, err)
	grpcErr, restCode = make(chan error, 1), make(chan int, 1)
	go func() {
		_, err := f.client.Login(context.Background(), &proto.LoginRequest{Login: "user", Password: "pass"})
		grpcErr <- err
	}()
	go func() {
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
		resp, err := client.Post("https://127.0.0.1:"+f.cfg.PortRest+"/api/login", "application/json",
			strings.NewReader(`{"login":"user","password":"pass"}`))
		if err != nil {
			restCode <- 0
			return
		}
		resp.Body.Close()
		restCode <- resp.StatusCode
	}()
	<-f.store.started
	<-f.store.started
	return grpcErr, restCode
}

func TestShutdown_FinishesRequests(t *testing.T) {
	f := start(t, 10*time.Second)
	grpcErr, restCode := f.loginBoth(t)
	f.stop()
	assert.Eventually(t, func() bool {
		conn, err := net.Dial("tcp", "127.0.0.1:"+f.cfg.PortRest)
		if err == nil {
			conn.Close()
		}
		return err != nil
	}, 3*time.Second, 10*time.Millisecond, "сервер принимает новые соединения")
	_, err := f.client.ListFields(context.Background(), &proto.ListFieldsKeepRequest{})
	assert.Equal(t, codes.Unavailable, status.Code(err), "сервер принимает новые прямые запросы")
	stream, err := f.client.Download(context.Background(), &proto.FileDownRequest{})
	require.NoError(t, err)
	_, err = stream.Recv()
	assert.Equal(t, codes.Unavailable, status.Code(err))

	// Начатый REST запрос может обратиться к gRPC серверу и во время остановки.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	ctx := metadata.NewOutgoingContext(context.Background(), gateway.Metadata(req))
	_, err = f.client.ListFields(ctx, &proto.ListFieldsKeepRequest{})
	assert.Equal(t, codes.Unauthenticated, status.Code(err))
	close(f.store.release)
	assert.NoError(t, <-grpcErr)
	assert.Equal(t, http.StatusOK, <-restCode)
	assert.NoError(t, f.wait(t))
}

func TestShutdown_Force(t *testing.T) {
	f := start(t, 200*time.Millisecond)
	grpcErr, restCode := f.loginBoth(t)
	f.stop()
	assert.NoError(t, f.wait(t))
	assert.Equal(t, codes.Unavailable, status.Code(<-grpcErr))
	assert.NotEqual(t, http.StatusOK, <-restCode)
}

func TestServe_PortInUse(t *testing.T) {
	cert, err := tls.LoadX509KeyPair(testcert.Write(t))
	require.NoError(t, err)
	busy, err := net.Listen("tcp", ":0")
	require.NoError(t, err)
	defer busy.Close()
	_, port, _ := net.SplitHostPort(busy.Addr().String())
	var storage store.StorageInterface = mocks.NewMemoryStore()
	for _, cfg := range []configure.Config{
		{Port: port, PortRest: freePort(t)},
		{Port: freePort(t), PortRest: port},
	} {
		err := serve(context.Background(), cfg, cert, storage, time.Second)
		assert.ErrorContains(t, err, port)
	}
}

func TestRun_BadConfig(t *testing.T) {
	for _, change := range []func(*configure.Config){
		func(cfg *configure.Config) { cfg.DatabaseDsn = "mysql://user:secret@host/db" },
		func(cfg *configure.Config) { cfg.CertFile, cfg.KeyFile = "missing", "missing" },
	} {
		cfg := configure.Config{WorkPath: t.TempDir()}
		change(&cfg)
		err := Run(context.Background(), cfg)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "secret")
	}
}

// Токены остаются действительными после перезапуска: ключ подписи сохраняется.
func TestRun_Restart(t *testing.T) {
	cfg := configure.Config{Port: freePort(t), PortRest: freePort(t), WorkPath: t.TempDir(),
		StaticPath: t.TempDir(), Registration: configure.RegistrationOpen}
	conn, err := grpc.NewClient("127.0.0.1:"+cfg.Port,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{InsecureSkipVerify: true})))
	require.NoError(t, err)
	defer conn.Close()
	client := proto.NewGophKeeperClient(conn)

	var token string
	for range 2 {
		ctx, stop := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- Run(ctx, cfg) }()
		callCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		if token == "" {
			resp, err := client.Register(callCtx, &proto.RegisterRequest{Login: "user", Password: "pass"}, grpc.WaitForReady(true))
			require.NoError(t, err)
			token = resp.GetToken()
		}
		_, err := client.ListFields(metadata.AppendToOutgoingContext(callCtx, "Authorization", token),
			&proto.ListFieldsKeepRequest{}, grpc.WaitForReady(true))
		assert.NoError(t, err)
		cancel()
		stop()
		require.NoError(t, <-done)
	}
}
