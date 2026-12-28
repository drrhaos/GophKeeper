// Package main осуществляет запуск клиента
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"gophkeeper/internal/client/configure"
	"gophkeeper/internal/client/tuiclient"
	"gophkeeper/internal/client/vault"
	"gophkeeper/internal/logger"

	"google.golang.org/grpc/grpclog"
)

var (
	buildVersion = "N/A"
	buildDate    = "N/A"
)

func main() {
	if err := logger.Initialize("warn"); err != nil {
		fail(err)
	}
	var cfg configure.Config
	if !cfg.ReadConfig() {
		os.Exit(1)
	}

	// Сообщения журнала испортили бы экран, поэтому дальше ошибки показывает интерфейс.
	logger.Disable()
	grpclog.SetLoggerV2(grpclog.NewLoggerV2(io.Discard, io.Discard, io.Discard))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := tuiclient.Run(ctx, vault.NewManager(cfg), tuiclient.Options{
		BuildVersion: buildVersion,
		BuildDate:    buildDate,
		DataDir:      cfg.DataDir,
	})
	if err != nil && ctx.Err() == nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "Ошибка:", err)
	os.Exit(1)
}
