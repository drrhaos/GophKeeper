package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"gophkeeper/internal/logger"
	"gophkeeper/internal/server"
	"gophkeeper/internal/server/admin"
	"gophkeeper/internal/server/configure"

	"go.uber.org/zap"
)

const flagLogLevel = "info"

func main() {
	if err := logger.Initialize(flagLogLevel); err != nil {
		fmt.Fprintln(os.Stderr, "Не удалось создать журнал:", err)
		os.Exit(1)
	}
	code := run()
	_ = logger.Log.Sync()
	os.Exit(code)
}

func run() int {
	var cfg configure.Config
	if !cfg.ReadConfig() {
		fmt.Fprintln(os.Stderr, "Неверная конфигурация")
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// После первого сигнала возвращается обычная обработка: второй завершает процесс сразу.
	context.AfterFunc(ctx, stop)

	if flag.NArg() == 0 {
		if err := server.Run(ctx, cfg); err != nil {
			logger.Log.Error("Сервер завершился с ошибкой", zap.Error(err))
			return 1
		}
		return 0
	}

	err := admin.Run(ctx, cfg, flag.Args(), os.Stdin, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Ошибка:", err)
	}
	if errors.Is(err, admin.ErrUsage) {
		fmt.Fprintln(os.Stderr)
		flag.Usage()
		return 2
	}
	if err != nil {
		return 1
	}
	return 0
}
