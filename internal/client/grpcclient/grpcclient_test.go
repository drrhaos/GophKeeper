// Package grpcclient реализует интерфейс взаимодействия с GRPC сервером.
package grpcclient

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"gophkeeper/internal/client/fakeserver"
	"gophkeeper/internal/client/keeper"
	"gophkeeper/pkg/proto"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func newClient(t *testing.T, cfg Config) *Client {
	t.Helper()
	client, err := New(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })
	return client
}

func pinned(server *fakeserver.Server, cert *fakeserver.Cert) Config {
	return Config{Address: server.Address, Fingerprint: fingerprint(cert.Leaf)}
}

func TestTrust(t *testing.T) {
	ca := fakeserver.NewCert(t, fakeserver.CertOptions{Host: "ca", IsCA: true})
	self := fakeserver.NewCert(t, fakeserver.CertOptions{})
	other := fakeserver.NewCert(t, fakeserver.CertOptions{})
	expired := fakeserver.NewCert(t, fakeserver.CertOptions{Expired: true, Host: "other.example"})
	signed := fakeserver.NewCert(t, fakeserver.CertOptions{CA: ca})
	wrongHost := fakeserver.NewCert(t, fakeserver.CertOptions{CA: ca, Host: "localhost"})
	signedExpired := fakeserver.NewCert(t, fakeserver.CertOptions{CA: ca, Expired: true})

	tests := []struct {
		name string
		cert *fakeserver.Cert
		ca   []byte
		pin  *fakeserver.Cert
		ok   bool
	}{
		{name: "неизвестный", cert: self},
		{name: "сохраненный отпечаток", cert: self, pin: self, ok: true},
		{name: "сертификат сменился", cert: self, pin: other},
		{name: "просроченный с отпечатком и чужим именем", cert: expired, pin: expired, ok: true},
		{name: "просроченный", cert: expired, ca: expired.PEM},
		{name: "самоподписанный в файле CA", cert: self, ca: self.PEM, ok: true},
		{name: "CA и верное имя", cert: signed, ca: ca.PEM, ok: true},
		{name: "CA и чужое имя", cert: wrongHost, ca: ca.PEM},
		{name: "CA и просроченный", cert: signedExpired, ca: ca.PEM},
		{name: "подписан CA, но сохранен другой отпечаток", cert: signed, ca: ca.PEM, pin: other},
		{name: "без файла CA", cert: signed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := fakeserver.Start(t, tt.cert)
			server.AddUser("user", "pass")
			cfg := Config{Address: server.Address, CA: tt.ca}
			if tt.pin != nil {
				cfg.Fingerprint = strings.ToLower(fingerprint(tt.pin.Leaf))
			}
			client := newClient(t, cfg)

			start := time.Now()
			_, err := client.Login(context.Background(), "user", "pass")
			if tt.ok {
				require.NoError(t, err)
				return
			}
			var untrusted *keeper.UntrustedCertError
			require.ErrorAs(t, err, &untrusted)
			assert.Less(t, time.Since(start), 2*time.Second)
			assert.Equal(t, fingerprint(tt.cert.Leaf), untrusted.Fingerprint)
			assert.Len(t, untrusted.Fingerprint, 32*3-1)
			assert.Contains(t, untrusted.Subject, "gophkeeper test")
			assert.True(t, tt.cert.Leaf.NotAfter.Equal(untrusted.NotAfter))
			if tt.pin != nil {
				assert.Equal(t, fingerprint(tt.pin.Leaf), untrusted.Previous)
			} else {
				assert.Empty(t, untrusted.Previous)
			}
			assert.Zero(t, server.Calls("Login"), "учетные данные не должны отправляться")
		})
	}
}

func TestNew_Invalid(t *testing.T) {
	for _, cfg := range []Config{
		{Address: ""},
		{Address: "example.com"},
		{Address: ":8080"},
		{Address: "example.com:1", Fingerprint: "AB:CD"},
		{Address: "example.com:1", Fingerprint: "zz"},
		{Address: "example.com:1", CA: []byte("не сертификат")},
	} {
		_, err := New(cfg)
		assert.Error(t, err, "%+v", cfg)
	}
}

func TestErrors(t *testing.T) {
	cert := fakeserver.NewCert(t, fakeserver.CertOptions{})
	server := fakeserver.Start(t, cert)
	client := newClient(t, pinned(server, cert))
	ctx := context.Background()

	_, err := client.List(ctx)
	assert.ErrorIs(t, err, keeper.ErrServerAuth)
	require.NoError(t, client.Register(ctx, "user", "pass", []byte("key")))
	assert.ErrorIs(t, client.Register(ctx, "user", "pass", nil), keeper.ErrUserExists)
	_, err = client.Login(ctx, "user", "wrong")
	assert.ErrorIs(t, err, keeper.ErrServerAuth)
	key, err := client.Login(ctx, "user", "pass")
	require.NoError(t, err)
	assert.Equal(t, "key", string(key))
	assert.ErrorIs(t, client.SetKey(ctx, []byte("old"), []byte("new")), ErrConflict)

	version, err := client.Add(ctx, "id", &proto.FieldKeep{Name: "a", FileName: "f"})
	require.NoError(t, err)
	assert.EqualValues(t, 1, version)
	_, err = client.Add(ctx, "id", &proto.FieldKeep{})
	assert.ErrorIs(t, err, ErrExists)
	_, err = client.Edit(ctx, "id", &proto.FieldKeep{}, 7)
	assert.ErrorIs(t, err, ErrConflict)
	assert.ErrorIs(t, client.Delete(ctx, "none", 1), keeper.ErrNotFound)

	data := bytes.Repeat([]byte("abc"), 100_000)
	fileVersion, err := client.Upload(ctx, "id", bytes.NewReader(data))
	require.NoError(t, err)
	assert.EqualValues(t, 1, fileVersion)
	var got bytes.Buffer
	require.NoError(t, client.Download(ctx, "id", &got))
	assert.True(t, bytes.Equal(data, got.Bytes()))
	_, err = client.Upload(ctx, "id", io.MultiReader(bytes.NewReader(data), errReader{}))
	assert.ErrorIs(t, err, errRead)
	server.SetMaxFile(1000)
	_, err = client.Upload(ctx, "id", bytes.NewReader(data))
	assert.ErrorIs(t, err, ErrTooLarge)

	server.CloseRegistration()
	assert.ErrorIs(t, client.Register(ctx, "new", "pass", nil), keeper.ErrRegistrationClosed)
	server.Before(func(string) error { return status.Error(codes.ResourceExhausted, "too many attempts, retry in 17 s") })
	_, err = client.Login(ctx, "user", "pass")
	var limited *TooManyAttemptsError
	require.ErrorAs(t, err, &limited)
	assert.Equal(t, 17*time.Second, limited.RetryAfter)
	server.Before(func(string) error { return status.Error(codes.Internal, "boom") })
	_, err = client.List(ctx)
	assert.ErrorContains(t, err, "boom")
}

var errRead = errors.New("read")

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errRead }

// Связь восстанавливается сразу, без ожидания внутренних пауз gRPC.
func TestReconnect(t *testing.T) {
	cert := fakeserver.NewCert(t, fakeserver.CertOptions{})
	server := fakeserver.Start(t, cert)
	server.AddUser("user", "pass")
	client := newClient(t, pinned(server, cert))
	server.Stop()
	for range 3 {
		_, err := client.Login(context.Background(), "user", "pass")
		assert.ErrorIs(t, err, keeper.ErrOffline)
	}
	server.Restart(t, cert)
	_, err := client.Login(context.Background(), "user", "pass")
	assert.NoError(t, err)
}

func TestTimeouts(t *testing.T) {
	// Слушатель принимает соединения, но не отвечает.
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer silent.Close()
	timeouts := Timeouts{Login: 200 * time.Millisecond, Call: 200 * time.Millisecond, Idle: 200 * time.Millisecond}
	client := newClient(t, Config{Address: silent.Addr().String(), Timeouts: timeouts})
	start := time.Now()
	_, err = client.Login(context.Background(), "user", "pass")
	assert.ErrorIs(t, err, keeper.ErrOffline)
	assert.Less(t, time.Since(start), 2*time.Second)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = client.Login(ctx, "user", "pass")
	assert.ErrorIs(t, err, context.Canceled)

	// Передача файла дольше Idle допустима, пока данные идут.
	cert := fakeserver.NewCert(t, fakeserver.CertOptions{})
	server := fakeserver.Start(t, cert)
	cfg := pinned(server, cert)
	cfg.Timeouts = timeouts
	cfg.Timeouts.Login = 5 * time.Second
	client = newClient(t, cfg)
	require.NoError(t, client.Register(context.Background(), "user", "pass", nil))
	_, err = client.Add(context.Background(), "id", &proto.FieldKeep{FileName: "f"})
	require.NoError(t, err)
	start = time.Now()
	_, err = client.Upload(context.Background(), "id", &slowReader{left: 8, pause: 60 * time.Millisecond})
	require.NoError(t, err)
	assert.Greater(t, time.Since(start), timeouts.Idle)

	block := make(chan struct{})
	defer close(block)
	server.Before(func(string) error { <-block; return nil })
	assert.ErrorIs(t, client.Download(context.Background(), "id", io.Discard), keeper.ErrOffline)
}

type slowReader struct {
	left  int
	pause time.Duration
}

func (r *slowReader) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	r.left--
	time.Sleep(r.pause)
	return min(len(p), chunkSize), nil
}
