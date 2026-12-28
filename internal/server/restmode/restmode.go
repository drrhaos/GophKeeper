// Package restmode REST сервер.
package restmode

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"mime"
	"net/http"
	"strings"

	"gophkeeper/internal/logger"
	"gophkeeper/internal/server/configure"

	"gophkeeper/pkg/proto"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
)

var allowedHeaders = map[string]struct{}{
	"Authorization": {},
}

func serveSwagger(mux *http.ServeMux, cfg configure.Config) {
	err := mime.AddExtensionType(".svg", "image/svg+xml")
	if err != nil {
		logger.Log.Warn("Не удалось загрузить статические файлы", zap.Error(err))
	}

	fileServer := http.FileServer(http.Dir(cfg.StaticPath))
	prefix := "/swagger-ui/"
	mux.Handle(prefix, http.StripPrefix(prefix, fileServer))
}

func isHeaderAllowed(s string) (string, bool) {
	// check if allowedHeaders contain the header
	if _, isAllowed := allowedHeaders[s]; isAllowed {
		// send uppercase header
		return strings.ToUpper(s), true
	}
	// if not in the allowed header, don't send the header
	return s, false
}

// gatewayCredentials настраивает TLS для подключения шлюза к gRPC серверу этого же
// процесса: доверенным считается только собственный сертификат сервера.
func gatewayCredentials(cfg configure.Config) (credentials.TransportCredentials, error) {
	pair, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)

	serverName := "localhost"
	if len(leaf.DNSNames) > 0 {
		// Имя вида *.example.com заменяем подходящим под маску.
		serverName = strings.Replace(leaf.DNSNames[0], "*", "gateway", 1)
	}
	return credentials.NewTLS(&tls.Config{
		RootCAs:    pool,
		ServerName: serverName,
		MinVersion: tls.VersionTLS12,
	}), nil
}

func newHandler(ctx context.Context, cfg configure.Config) (http.Handler, error) {
	gwmux := runtime.NewServeMux(
		runtime.WithOutgoingHeaderMatcher(isHeaderAllowed),
		runtime.WithMetadata(func(_ context.Context, request *http.Request) metadata.MD {
			return metadata.Pairs("Authorization", request.Header.Get("Authorization"))
		}))

	creds, err := gatewayCredentials(cfg)
	if err != nil {
		return nil, err
	}
	opts := []grpc.DialOption{grpc.WithTransportCredentials(creds)}
	err = proto.RegisterGophKeeperHandlerFromEndpoint(ctx, gwmux, fmt.Sprintf("127.0.0.1:%s", cfg.Port), opts)
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.Handle("/", gwmux)
	serveSwagger(mux, cfg)
	return mux, nil
}

// Run запуск REST сервера.
func Run(cfg configure.Config) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	handler, err := newHandler(ctx, cfg)
	if err != nil {
		logger.Log.Panic("Не удалось запустить REST сервер", zap.Error(err))
	}

	if err := http.ListenAndServe(fmt.Sprintf(":%s", cfg.PortRest), handler); err != nil {
		logger.Log.Panic("Не удалось запустить REST сервер", zap.Error(err))
	}
}
