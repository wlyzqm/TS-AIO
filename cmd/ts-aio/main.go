package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"ts-aio/internal/panel"
	"ts-aio/web"
)

func main() {
	if err := run(); err != nil {
		slog.Error("TS-AIO 已停止", "error", err)
		os.Exit(1)
	}
}
func run() error {
	// Soft limit for Go-managed memory; FFmpeg and the OS page cache are separate.
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(256 << 20)
	}
	configPath := flag.String("config", "config.yaml", "配置文件路径")
	initOnly := flag.Bool("init", false, "生成或检查配置后退出")
	flag.Parse()
	config, created, err := panel.LoadConfig(*configPath)
	if err != nil {
		return err
	}
	if created {
		slog.Info("已生成私有配置；管理员密码请从文件读取", "config", *configPath)
	}
	if *initOnly {
		slog.Info("配置有效")
		return nil
	}
	app, err := panel.NewApp(config, web.Files())
	if err != nil {
		return err
	}
	defer app.Close()
	server := &http.Server{Addr: config.Listen, Handler: app, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32 << 10}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	go func() {
		if config.TLSCert != "" {
			done <- server.ListenAndServeTLS(config.TLSCert, config.TLSKey)
		} else {
			done <- server.ListenAndServe()
		}
	}()
	slog.Info("TS-AIO 控制台启动", "listen", config.Listen, "https", config.TLSCert != "")
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdown); err != nil {
			_ = server.Close()
			return err
		}
	}
	return nil
}
