package restmode

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/server/grpcmode"
	"gophkeeper/internal/store"
	"gophkeeper/internal/store/mocks"
	"gophkeeper/internal/testcert"
	"gophkeeper/pkg/proto"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func TestGateway(t *testing.T) {
	certFile, keyFile := testcert.Write(t)
	creds, err := credentials.NewServerTLSFromFile(certFile, keyFile)
	require.NoError(t, err)
	listen, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	_, port, err := net.SplitHostPort(listen.Addr().String())
	require.NoError(t, err)

	cfg := configure.Config{
		Port: port, CertFile: certFile, KeyFile: keyFile,
		StaticPath: t.TempDir(), WorkPath: t.TempDir(), SecretKey: "0123456789abcdef0123456789abcdef",
	}
	storage := &store.StorageContext{}
	storage.SetStorage(mocks.NewMemoryStore())
	server := grpc.NewServer(grpc.Creds(creds))
	proto.RegisterGophKeeperServer(server, &grpcmode.GophKeeperServer{Storage: storage, Cfg: cfg})
	go func() { _ = server.Serve(listen) }()
	t.Cleanup(server.Stop)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	handler, err := newHandler(ctx, cfg)
	require.NoError(t, err)

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/register",
		strings.NewReader(`{"login":"user","password":"pass"}`)))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var body struct{ Token string }
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
	require.NotEmpty(t, body.Token)

	for auth, want := range map[string]int{
		"Bearer " + body.Token: http.StatusOK,
		body.Token:             http.StatusOK,
		"":                     http.StatusInternalServerError,
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/list", nil)
		req.Header.Set("Authorization", auth)
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		assert.Equal(t, want, rec.Code, rec.Body.String())
	}
}
