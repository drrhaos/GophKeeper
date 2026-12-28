// Package restmode REST сервер.
package restmode

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"math"
	"mime"
	"net/http"
	"strings"
	"time"

	"gophkeeper/internal/logger"
	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/server/gateway"

	"gophkeeper/pkg/proto"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
)

const (
	uploadPath       = "/api/upload"
	maxBodySize      = 4 << 20 // как предел сообщения gRPC сервера
	headerTimeout    = 10 * time.Second
	keepAliveTimeout = 2 * time.Minute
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
// процесса. Вместо имени и срока действия сравнивается сам сертификат: имя может не
// включать 127.0.0.1, а истекший сертификат не должен останавливать REST.
func gatewayCredentials(cert tls.Certificate) credentials.TransportCredentials {
	return credentials.NewTLS(&tls.Config{
		InsecureSkipVerify: true, //nolint:gosec // проверяет VerifyConnection
		VerifyConnection: func(state tls.ConnectionState) error {
			if !bytes.Equal(state.PeerCertificates[0].Raw, cert.Certificate[0]) {
				return errors.New("сертификат gRPC сервера не совпадает с сертификатом шлюза")
			}
			return nil
		},
		MinVersion: tls.VersionTLS12,
	})
}

func newHandler(ctx context.Context, cfg configure.Config, cert tls.Certificate) (http.Handler, error) {
	gwmux := runtime.NewServeMux(
		runtime.WithOutgoingHeaderMatcher(isHeaderAllowed),
		runtime.WithMetadata(func(_ context.Context, request *http.Request) metadata.MD {
			return gateway.Metadata(request)
		}))

	opts := []grpc.DialOption{
		grpc.WithTransportCredentials(gatewayCredentials(cert)),
		// Список записей может быть больше стандартных 4 МиБ.
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(math.MaxInt32)),
	}
	err := proto.RegisterGophKeeperHandlerFromEndpoint(ctx, gwmux, "127.0.0.1:"+cfg.Port, opts)
	if err != nil {
		return nil, err
	}

	mux := http.NewServeMux()
	mux.Handle("/", limitBody(gwmux))
	serveSwagger(mux, cfg)
	return idleTimeout(mux), nil
}

// limitBody ограничивает тело запроса: шлюз читает его в память целиком. Файлы
// шлюз передает частями, их размер ограничивает gRPC сервер.
func limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != uploadPath {
			r.Body = http.MaxBytesReader(w, r.Body, maxBodySize)
		}
		next.ServeHTTP(w, r)
	})
}

// NewServer создает REST сервер с тем же сертификатом, что и у gRPC сервера.
// Соединение шлюза с gRPC сервером закрывается при отмене ctx.
func NewServer(ctx context.Context, cfg configure.Config, cert tls.Certificate) (*http.Server, error) {
	handler, err := newHandler(ctx, cfg, cert)
	if err != nil {
		return nil, err
	}
	return &http.Server{
		Handler:   handler,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		// ReadTimeout и WriteTimeout обрывали бы долгую передачу файлов, вместо них
		// обработчик ограничивает время простоя.
		ReadHeaderTimeout: headerTimeout,
		IdleTimeout:       keepAliveTimeout,
		ErrorLog:          zap.NewStdLog(logger.Log),
	}, nil
}
