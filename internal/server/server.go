// Package server запускает gRPC и REST серверы и останавливает их.
package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"gophkeeper/internal/logger"
	"gophkeeper/internal/server/configure"
	"gophkeeper/internal/server/database"
	"gophkeeper/internal/server/gateway"
	"gophkeeper/internal/server/grpcmode"
	"gophkeeper/internal/server/keyfile"
	"gophkeeper/internal/server/restmode"
	"gophkeeper/internal/store"

	"go.uber.org/zap"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// shutdownTimeout время на завершение начатых запросов.
const shutdownTimeout = 10 * time.Second

// Run обслуживает запросы до отмены ctx. При первом запуске создает в рабочей
// директории базу данных, сертификат и ключ подписи токенов.
func Run(ctx context.Context, cfg configure.Config) error {
	secret, err := keyfile.Secret(cfg)
	if err != nil {
		return err
	}
	cfg.SecretKey = secret
	cert, err := keyfile.Certificate(cfg)
	if err != nil {
		return err
	}
	logger.Log.Info("Отпечаток сертификата SHA-256: " + keyfile.Fingerprint(cert))

	db, err := database.Open(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() {
		if err := db.Close(); err != nil {
			logger.Log.Warn("Ошибка при закрытии базы данных", zap.Error(err))
		}
	}()
	grpcmode.RemoveStaleUploads(cfg.WorkPath)

	return serve(ctx, cfg, cert, db, shutdownTimeout)
}

// serve возвращает nil после остановки по ctx и ошибку, если один из серверов не
// запустился или остановился сам.
func serve(ctx context.Context, cfg configure.Config, cert tls.Certificate, storage store.StorageInterface, timeout time.Duration) error {
	var draining drain
	grpcServer := grpcmode.NewServer(cfg, cert, storage,
		grpc.ChainUnaryInterceptor(draining.unary), grpc.ChainStreamInterceptor(draining.stream))
	// Контекст шлюза не зависит от ctx: он нужен, пока завершаются REST запросы.
	gatewayCtx, closeGateway := context.WithCancel(context.Background())
	defer closeGateway()
	restServer, err := restmode.NewServer(gatewayCtx, cfg, cert)
	if err != nil {
		return fmt.Errorf("запуск REST сервера: %w", err)
	}

	// Порты занимаются до запуска, чтобы не принимать запросы наполовину готовым сервером.
	grpcListen, err := net.Listen("tcp", ":"+cfg.Port)
	if err != nil {
		return fmt.Errorf("запуск gRPC сервера: %w", err)
	}
	restListen, err := net.Listen("tcp", ":"+cfg.PortRest)
	if err != nil {
		_ = grpcListen.Close()
		return fmt.Errorf("запуск REST сервера: %w", err)
	}

	failed := make(chan error, 2)
	go func() {
		if err := grpcServer.Serve(grpcListen); err != nil {
			failed <- fmt.Errorf("gRPC сервер остановлен: %w", err)
		}
	}()
	go func() {
		if err := restServer.ServeTLS(restListen, "", ""); !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("REST сервер остановлен: %w", err)
		}
	}()
	logger.Log.Info("Сервер запущен", zap.String("grpc", cfg.Port), zap.String("rest", cfg.PortRest))

	select {
	case <-ctx.Done():
		logger.Log.Info("Остановка сервера")
		err = nil
	case err = <-failed:
	}
	draining.Store(true)
	shutdown(restServer, grpcServer, timeout)
	return err
}

// drain после включения отклоняет новые прямые gRPC запросы. Запросы шлюза проходят:
// они нужны, чтобы завершить уже начатые REST запросы.
type drain struct{ atomic.Bool }

func (d *drain) check(ctx context.Context) error {
	if d.Load() && !gateway.IsGateway(ctx) {
		return status.Error(codes.Unavailable, "server is shutting down")
	}
	return nil
}

func (d *drain) unary(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	if err := d.check(ctx); err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

func (d *drain) stream(srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	if err := d.check(stream.Context()); err != nil {
		return err
	}
	return handler(srv, stream)
}

// shutdown ждет завершения начатых запросов, а по истечении timeout обрывает их.
// REST останавливается первым, потому что его запросы выполняет gRPC сервер.
func shutdown(restServer *http.Server, grpcServer *grpc.Server, timeout time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if err := restServer.Shutdown(ctx); err != nil {
		logger.Log.Warn("REST запросы не завершились вовремя", zap.Error(err))
		_ = restServer.Close()
	}

	stopped := make(chan struct{})
	go func() {
		grpcServer.GracefulStop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-ctx.Done():
		logger.Log.Warn("gRPC запросы не завершились вовремя")
		grpcServer.Stop()
		<-stopped
	}
}
