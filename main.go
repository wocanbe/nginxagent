// nginx-agent 作为 nginx:alpine 容器的入口进程运行：先启动 nginx 主进程，
// 再对外提供带 token 鉴权的 HTTP API（状态查询、配置检查、reload/restart），
// 供 nginx-ui 之类的控制端调用。
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"
)

// version 由构建时注入，本地直接 go build 时为 dev：
//
//	go build -ldflags "-X main.version=0.0.1"
var version = "dev"

type config struct {
	addr        string
	token       string
	nginxBin    string
	nginxConf   string
	nginxPrefix string
	stopTimeout time.Duration
	autoRestart bool
}

func loadConfig() (config, error) {
	cfg := config{
		addr:        env("NGINX_AGENT_ADDR", "0.0.0.0:8080"),
		token:       strings.TrimSpace(os.Getenv("NGINX_AGENT_TOKEN")),
		nginxBin:    env("NGINX_BIN", "nginx"),
		nginxConf:   env("NGINX_CONF", "/etc/nginx/nginx.conf"),
		nginxPrefix: env("NGINX_PREFIX", "/etc/nginx"),
		stopTimeout: durationEnv("NGINX_AGENT_STOP_TIMEOUT", 15*time.Second),
		autoRestart: boolEnv("NGINX_AGENT_AUTO_RESTART", true),
	}
	if cfg.token == "" {
		return cfg, errors.New("NGINX_AGENT_TOKEN 必须设置")
	}
	return cfg, nil
}

func main() {
	logger := newLogger()
	slog.SetDefault(logger)

	cfg, err := loadConfig()
	if err != nil {
		logger.Error("配置错误", "err", err)
		os.Exit(1)
	}

	sup := newSupervisor(cfg, logger)
	if err := sup.Start(); err != nil {
		logger.Error("启动 nginx 失败", "err", err)
		os.Exit(1)
	}

	api := &api{sup: sup, token: cfg.token, log: logger, startedAt: time.Now()}
	srv := &http.Server{
		Addr:              cfg.addr,
		Handler:           api.handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("nginx-agent 已启动", "version", version, "addr", cfg.addr, "nginx", sup.version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, shutdownSignals()...)

	select {
	case sig := <-sigCh:
		logger.Info("收到退出信号", "signal", sig.String())
	case err := <-errCh:
		logger.Error("HTTP 服务异常", "err", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	sup.Shutdown()
	logger.Info("nginx-agent 已退出")
}

func newLogger() *slog.Logger {
	level := slog.LevelInfo
	switch strings.ToLower(strings.TrimSpace(os.Getenv("NGINX_AGENT_LOG_LEVEL"))) {
	case "debug":
		level = slog.LevelDebug
	case "warn", "warning":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	return slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
}

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func durationEnv(key string, def time.Duration) time.Duration {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	if d, err := time.ParseDuration(raw); err == nil && d > 0 {
		return d
	}
	return def
}

func boolEnv(key string, def bool) bool {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return def
	}
	v, err := strconv.ParseBool(raw)
	if err != nil {
		return def
	}
	return v
}
