package restmode

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/server/grpcmode"
	"gophkeeper/internal/server/keyfile"
	"gophkeeper/internal/store/mocks"
	"gophkeeper/internal/testcert"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testServer struct {
	t      *testing.T
	client *http.Client
	url    string
	token  string
	store  *mocks.MemoryStore
}

func newTestServer(t *testing.T, cert tls.Certificate, change func(cfg *configure.Config)) *testServer {
	t.Helper()
	listen, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listen.Addr().String())
	require.NoError(t, err)
	cfg := configure.Config{
		Port: port, StaticPath: t.TempDir(), WorkPath: t.TempDir(),
		SecretKey: "0123456789abcdef0123456789abcdef", Registration: configure.RegistrationOpen,
	}
	change(&cfg)
	storage := mocks.NewMemoryStore()
	grpcServer := grpcmode.NewServer(cfg, cert, storage)
	go func() { _ = grpcServer.Serve(listen) }()
	t.Cleanup(grpcServer.Stop)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	restServer, err := NewServer(ctx, cfg, cert)
	require.NoError(t, err)
	listenRest, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = restServer.ServeTLS(listenRest, "", "") }()
	t.Cleanup(func() { _ = restServer.Close() })

	transport := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}
	t.Cleanup(transport.CloseIdleConnections)
	return &testServer{t: t, client: &http.Client{Transport: transport},
		url: "https://" + listenRest.Addr().String(), store: storage}
}

func loadCert(t *testing.T) tls.Certificate {
	t.Helper()
	cert, err := tls.LoadX509KeyPair(testcert.Write(t))
	require.NoError(t, err)
	return cert
}

func (s *testServer) do(method string, path string, body string, headers ...string) (int, map[string]any) {
	s.t.Helper()
	req, err := http.NewRequest(method, s.url+path, strings.NewReader(body))
	require.NoError(s.t, err)
	if s.token != "" {
		req.Header.Set("Authorization", "Bearer "+s.token)
	}
	for i := 0; i < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	resp, err := s.client.Do(req)
	require.NoError(s.t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	require.NoError(s.t, err)
	var decoded map[string]any
	_ = json.Unmarshal(data, &decoded)
	return resp.StatusCode, decoded
}

func (s *testServer) register(login string) {
	s.t.Helper()
	code, body := s.do(http.MethodPost, "/api/register", fmt.Sprintf(`{"login":%q,"password":"pass"}`, login))
	require.Equal(s.t, http.StatusOK, code, body)
	s.token = body["token"].(string)
}

func TestStatusCodes(t *testing.T) {
	s := newTestServer(t, loadCert(t), func(*configure.Config) {})
	code, _ := s.do(http.MethodGet, "/api/list", "")
	assert.Equal(t, http.StatusUnauthorized, code)
	s.register("user")
	code, _ = s.do(http.MethodGet, "/api/list", "", "Authorization", s.token)
	assert.Equal(t, http.StatusOK, code, "токен без Bearer")

	id := "11111111-2222-4333-8444-555555555555"
	missing := "11111111-2222-4333-8444-666666666666"
	for _, tt := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPost, "/api/register", `{"login":"user","password":"pass"}`, http.StatusConflict},
		{http.MethodPost, "/api/register", `{"login":"","password":"pass"}`, http.StatusBadRequest},
		{http.MethodPost, "/api/register", `{`, http.StatusBadRequest},
		{http.MethodPost, "/api/login", `{"login":"user","password":"wrong"}`, http.StatusUnauthorized},
		{http.MethodPost, "/api/login", `{"login":"user","password":"pass"}`, http.StatusOK},
		{http.MethodPut, "/api/key", `{"wrappedKey":"a2V5"}`, http.StatusOK},
		{http.MethodPut, "/api/key", `{"wrappedKey":"a2V5"}`, http.StatusConflict},
		{http.MethodPost, "/api/add", `{"uuid":"x","data":{}}`, http.StatusBadRequest},
		{http.MethodPost, "/api/add", `{"uuid":"` + id + `","data":{"name":"n"}}`, http.StatusOK},
		{http.MethodPost, "/api/add", `{"uuid":"` + id + `","data":{"name":"n"}}`, http.StatusConflict},
		{http.MethodPut, "/api/edit", `{"uuid":"` + id + `","data":{},"baseVersion":"1"}`, http.StatusOK},
		{http.MethodPut, "/api/edit", `{"uuid":"` + id + `","data":{},"baseVersion":"1"}`, http.StatusConflict},
		{http.MethodPut, "/api/edit", `{"uuid":"` + missing + `","data":{}}`, http.StatusNotFound},
		{http.MethodGet, "/api/download?uuid=" + id, "", http.StatusNotFound},
		{http.MethodDelete, "/api/delete/" + id + "?baseVersion=1", "", http.StatusConflict},
		{http.MethodDelete, "/api/delete/" + id + "?baseVersion=2", "", http.StatusOK},
		{http.MethodDelete, "/api/delete/" + id, "", http.StatusNotFound},
	} {
		code, body := s.do(tt.method, tt.path, tt.body)
		assert.Equal(t, tt.want, code, "%s %s %s: %v", tt.method, tt.path, tt.body, body)
	}
	code, _ = s.do(http.MethodPost, "/api/add", `{"data":{"data":"`+strings.Repeat("a", maxBodySize)+`"}}`)
	assert.Equal(t, http.StatusBadRequest, code, "слишком большое тело")
}

func TestRegistrationClosed(t *testing.T) {
	s := newTestServer(t, loadCert(t), func(cfg *configure.Config) { cfg.Registration = "" })
	code, _ := s.do(http.MethodPost, "/api/register", `{"login":"user","password":"pass"}`)
	assert.Equal(t, http.StatusForbidden, code)
}

// Долгая передача файла не обрывается, даже если длится дольше предела простоя.
func TestFiles(t *testing.T) {
	saved := transferTimeout
	transferTimeout = time.Second
	t.Cleanup(func() { transferTimeout = saved })

	s := newTestServer(t, loadCert(t), func(cfg *configure.Config) { cfg.MaxFileSize = 1 << 20 })
	s.register("user")
	id := "11111111-2222-4333-8444-555555555555"
	code, _ := s.do(http.MethodPost, "/api/add", `{"uuid":"`+id+`","data":{"fileName":"f"}}`)
	require.Equal(t, http.StatusOK, code)

	upload := func(pause time.Duration, chunks ...string) (*http.Response, error) {
		reader, writer := io.Pipe()
		go func() {
			for _, chunk := range chunks {
				_, err := fmt.Fprintf(writer, `{"uuid":%q,"chunk":%q}`+"\n", id, base64.StdEncoding.EncodeToString([]byte(chunk)))
				if err != nil {
					return
				}
				time.Sleep(pause)
			}
			_ = writer.Close()
		}()
		req, err := http.NewRequest(http.MethodPost, s.url+"/api/upload", reader)
		require.NoError(t, err)
		req.Header.Set("Authorization", s.token)
		return s.client.Do(req)
	}
	resp, err := upload(250*time.Millisecond, "a", "b", "c", "d", "e", "f")
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Contains(t, string(body), `"fileVersion":"1"`)

	time.Sleep(2 * transferTimeout) // срок прошлого запроса не действует на следующий
	code, result := s.do(http.MethodGet, "/api/download?uuid="+id, "")
	assert.Equal(t, http.StatusOK, code)
	assert.Equal(t, base64.StdEncoding.EncodeToString([]byte("abcdef")), result["result"].(map[string]any)["chunk"])

	if resp, err = upload(0, strings.Repeat("a", 1<<19), strings.Repeat("a", 1<<19), "a"); err == nil {
		resp.Body.Close()
		assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	}

	// Зависшая передача обрывается.
	start := time.Now()
	if resp, err = upload(5*time.Second, "a"); err == nil {
		resp.Body.Close()
		assert.NotEqual(t, http.StatusOK, resp.StatusCode)
	}
	assert.Less(t, time.Since(start), 4*time.Second)
}

// Лимит попыток считается по адресу HTTP клиента, заголовки его не меняют.
func TestLoginLimit_ForwardedHeaders(t *testing.T) {
	s := newTestServer(t, loadCert(t), func(*configure.Config) {})
	_, err := s.store.UserRegister(context.Background(), "user", "pass", nil)
	require.NoError(t, err)
	login := func(i int) int {
		address := fmt.Sprintf("10.0.0.%d", i)
		code, _ := s.do(http.MethodPost, "/api/login", `{"login":"user","password":"wrong"}`,
			"X-Forwarded-For", address, "Forwarded", "for="+address, "X-Real-Ip", address,
			"X-Gophkeeper-Client", "x "+address, "Grpc-Metadata-X-Gophkeeper-Client", "x "+address)
		return code
	}
	for i := range 5 {
		require.Equal(t, http.StatusUnauthorized, login(i))
	}
	assert.Equal(t, http.StatusTooManyRequests, login(6))
}

// Разные HTTP клиенты не делят один лимит, хотя для gRPC все они 127.0.0.1.
func TestLoginLimit_SeparateClients(t *testing.T) {
	cert := loadCert(t)
	s := newTestServer(t, cert, func(*configure.Config) {})
	_, err := s.store.UserRegister(context.Background(), "user", "pass", nil)
	require.NoError(t, err)
	listen, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, _ := net.SplitHostPort(listen.Addr().String())
	cfg := configure.Config{Port: port, WorkPath: t.TempDir(), SecretKey: strings.Repeat("k", 32)}
	grpcServer := grpcmode.NewServer(cfg, cert, s.store)
	go func() { _ = grpcServer.Serve(listen) }()
	t.Cleanup(grpcServer.Stop)
	handler, err := newHandler(t.Context(), cfg, cert)
	require.NoError(t, err)

	login := func(address string, password string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/login", strings.NewReader(`{"login":"user","password":"`+password+`"}`))
		req.RemoteAddr = address + ":1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}
	for range 5 {
		require.Equal(t, http.StatusUnauthorized, login("10.0.0.1", "wrong"))
	}
	assert.Equal(t, http.StatusTooManyRequests, login("10.0.0.1", "pass"))
	assert.Equal(t, http.StatusOK, login("10.0.0.2", "pass"))
}

func TestGateway_ExpiredCertificate(t *testing.T) {
	cert, err := tls.LoadX509KeyPair(testcert.WriteExpired(t))
	require.NoError(t, err)
	newTestServer(t, cert, func(*configure.Config) {}).register("user")
}

// Созданный сервером сертификат, в отличие от тестового, не является CA.
func TestGateway_GeneratedCertificate(t *testing.T) {
	cert, err := keyfile.Certificate(configure.Config{WorkPath: t.TempDir()})
	require.NoError(t, err)
	newTestServer(t, cert, func(*configure.Config) {}).register("user")
}

func TestGateway_RejectsOtherCertificate(t *testing.T) {
	listen, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, _ := net.SplitHostPort(listen.Addr().String())
	cfg := configure.Config{Port: port}
	grpcServer := grpcmode.NewServer(cfg, loadCert(t), mocks.NewMemoryStore())
	go func() { _ = grpcServer.Serve(listen) }()
	t.Cleanup(grpcServer.Stop)
	handler, err := newHandler(t.Context(), cfg, loadCert(t))
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/list", nil))
	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
}

func TestPlainHTTPRejected(t *testing.T) {
	s := newTestServer(t, loadCert(t), func(*configure.Config) {})
	resp, err := http.Get(strings.Replace(s.url, "https", "http", 1) + "/api/list")
	if err == nil {
		resp.Body.Close()
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	}
}

func TestSwagger(t *testing.T) {
	s := newTestServer(t, loadCert(t), func(cfg *configure.Config) {
		require.NoError(t, os.WriteFile(filepath.Join(cfg.StaticPath, "a.txt"), bytes.Repeat([]byte("a"), 10), 0o600))
	})
	code, _ := s.do(http.MethodGet, "/swagger-ui/a.txt", "")
	assert.Equal(t, http.StatusOK, code)
}
