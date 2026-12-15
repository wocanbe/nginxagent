package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

var errNotRunning = errors.New("nginx 未在运行")

// testResult 是一次 nginx -t 的结果。
type testResult struct {
	OK     bool      `json:"ok"`
	Output string    `json:"output"`
	At     time.Time `json:"at"`
}

// nginxStatus 是对外暴露的 nginx 状态快照。
type nginxStatus struct {
	Running        bool        `json:"running"`
	PID            int         `json:"pid"`
	Version        string      `json:"version"`
	StartedAt      *time.Time  `json:"started_at"`
	UptimeSeconds  int64       `json:"uptime_seconds"`
	RestartCount   int         `json:"restart_count"`
	LastExitCode   *int        `json:"last_exit_code"`
	ExitedAt       *time.Time  `json:"exited_at"`
	LastReloadAt   *time.Time  `json:"last_reload_at"`
	LastConfigTest *testResult `json:"last_config_test"`
	AutoRestart    bool        `json:"auto_restart"`
}

// Supervisor 负责 nginx 主进程的生命周期：启动、graceful reload、重启与异常自动拉起。
type Supervisor struct {
	cfg config
	log *slog.Logger

	opMu sync.Mutex // 串行化 start/stop/reload/test 等操作

	mu           sync.Mutex
	cmd          *exec.Cmd
	pid          int
	startedAt    time.Time
	exitedAt     time.Time
	exitCode     int
	restartCount int
	lastReloadAt time.Time
	lastTest     *testResult
	stopping     bool
	closed       bool

	version string

	done     chan struct{}
	doneOnce sync.Once
}

func newSupervisor(cfg config, log *slog.Logger) *Supervisor {
	s := &Supervisor{cfg: cfg, log: log, done: make(chan struct{})}
	s.version = detectVersion(cfg)
	return s
}

func detectVersion(cfg config) string {
	out, err := exec.Command(cfg.nginxBin, "-v").CombinedOutput()
	if text := strings.TrimSpace(string(out)); text != "" {
		return text
	}
	if err != nil {
		return "unknown"
	}
	return "unknown"
}

func (s *Supervisor) nginxArgs(extra ...string) []string {
	args := make([]string, 0, 6)
	if s.cfg.nginxPrefix != "" {
		args = append(args, "-p", s.cfg.nginxPrefix)
	}
	if s.cfg.nginxConf != "" {
		args = append(args, "-c", s.cfg.nginxConf)
	}
	return append(args, extra...)
}

// Start 启动 nginx 主进程（前台模式），若已在运行则直接返回。
func (s *Supervisor) Start() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	return s.startLocked()
}

func (s *Supervisor) startLocked() error {
	s.mu.Lock()
	if s.cmd != nil {
		s.mu.Unlock()
		return nil
	}
	if s.closed {
		s.mu.Unlock()
		return errors.New("agent 正在退出")
	}
	s.stopping = false
	s.mu.Unlock()

	args := s.nginxArgs("-g", "daemon off;")
	cmd := exec.Command(s.cfg.nginxBin, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	setProcGroup(cmd)

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 nginx: %w", err)
	}

	s.mu.Lock()
	s.cmd = cmd
	s.pid = cmd.Process.Pid
	s.startedAt = time.Now()
	s.mu.Unlock()

	s.log.Info("nginx 已启动", "pid", cmd.Process.Pid, "cmd", strings.Join(args, " "))
	go s.wait(cmd)
	return nil
}

// wait 回收子进程，并在异常退出时按退避策略自动拉起。
func (s *Supervisor) wait(cmd *exec.Cmd) {
	err := cmd.Wait()
	code := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		} else {
			code = -1
		}
	}

	s.mu.Lock()
	pid := s.pid
	s.cmd = nil
	s.pid = 0
	s.exitCode = code
	s.exitedAt = time.Now()
	stopping := s.stopping
	closed := s.closed
	attempt := 0
	if !stopping && !closed && s.cfg.autoRestart {
		s.restartCount++
		attempt = s.restartCount
	}
	s.mu.Unlock()

	if stopping || closed {
		s.log.Info("nginx 已退出", "code", code)
		return
	}

	// 主进程异常退出时 worker 可能变成孤儿并继续占用监听端口，先清理整个进程组
	_ = forceKill(pid)
	time.Sleep(200 * time.Millisecond)

	if attempt == 0 {
		s.log.Warn("nginx 异常退出，未启用自动重启", "code", code)
		return
	}

	delay := backoff(attempt)
	s.log.Warn("nginx 异常退出，准备自动重启", "code", code, "attempt", attempt, "delay", delay)
	go func() {
		select {
		case <-s.done:
			return
		case <-time.After(delay):
		}
		if err := s.Start(); err != nil {
			s.log.Error("自动重启 nginx 失败", "err", err)
		}
	}()
}

func backoff(attempt int) time.Duration {
	d := time.Second
	for i := 1; i < attempt; i++ {
		d *= 2
		if d >= 30*time.Second {
			return 30 * time.Second
		}
	}
	return d
}

// Reload 通过 nginx -s reload 平滑加载新配置。
func (s *Supervisor) Reload(ctx context.Context) (string, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	if !s.isRunning() {
		return "", errNotRunning
	}

	out, err := s.runNginx(ctx, "-s", "reload")
	if err != nil {
		return out, err
	}

	s.mu.Lock()
	s.lastReloadAt = time.Now()
	s.mu.Unlock()
	s.log.Info("nginx 已重新加载配置")
	return out, nil
}

// TestConfig 执行 nginx -t 校验配置。
func (s *Supervisor) TestConfig(ctx context.Context) testResult {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	res := testResult{At: time.Now()}
	out, err := s.runNginx(ctx, "-t")
	res.OK = err == nil
	switch {
	case err != nil && out == "":
		res.Output = err.Error()
	case out == "":
		res.Output = "configuration syntax is ok"
	default:
		res.Output = out
	}

	s.mu.Lock()
	s.lastTest = &res
	s.mu.Unlock()

	if res.OK {
		s.log.Info("nginx 配置检查通过")
	} else {
		s.log.Warn("nginx 配置检查失败", "output", res.Output)
	}
	return res
}

// Restart 停掉当前 nginx 主进程后重新启动，用于加载无法 reload 的变更。
func (s *Supervisor) Restart() (string, error) {
	s.opMu.Lock()
	defer s.opMu.Unlock()

	s.mu.Lock()
	pid := s.pid
	running := s.cmd != nil
	s.stopping = true
	s.mu.Unlock()

	var out strings.Builder
	if running {
		fmt.Fprintf(&out, "停止 nginx (pid %d)\n", pid)
		if err := s.stopProcess(pid); err != nil {
			s.mu.Lock()
			s.stopping = false
			s.mu.Unlock()
			return out.String(), err
		}
		out.WriteString("nginx 已停止\n")
	} else {
		out.WriteString("nginx 当前未运行\n")
	}

	s.mu.Lock()
	s.stopping = false
	s.mu.Unlock()

	if err := s.startLocked(); err != nil {
		return out.String(), err
	}

	s.mu.Lock()
	pid = s.pid
	s.restartCount = 0
	s.mu.Unlock()

	fmt.Fprintf(&out, "nginx 已启动 (pid %d)", pid)
	s.log.Info("nginx 已重启", "pid", pid)
	return out.String(), nil
}

// Shutdown 优雅停止 nginx 并阻塞自动重启。
func (s *Supervisor) Shutdown() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.stopping = true
	pid := s.pid
	running := s.cmd != nil
	s.mu.Unlock()

	s.doneOnce.Do(func() { close(s.done) })

	if !running {
		return
	}
	s.log.Info("停止 nginx", "pid", pid)
	if err := s.stopProcess(pid); err != nil {
		s.log.Warn("停止 nginx 失败", "err", err)
	}
}

func (s *Supervisor) stopProcess(pid int) error {
	if err := gracefulShutdown(pid); err != nil {
		s.log.Warn("发送 graceful 退出信号失败", "pid", pid, "err", err)
	}

	deadline := time.Now().Add(s.cfg.stopTimeout)
	for time.Now().Before(deadline) {
		if !s.isRunning() {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}

	s.log.Warn("nginx 未在超时内退出，强制结束", "pid", pid)
	_ = forceKill(pid)

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !s.isRunning() {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("nginx 未能在 %s 内停止", s.cfg.stopTimeout)
}

func (s *Supervisor) runNginx(ctx context.Context, extra ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, s.cfg.nginxBin, s.nginxArgs(extra...)...)
	raw, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(raw))

	if ctx.Err() == context.DeadlineExceeded {
		return text, errors.New("nginx 命令执行超时")
	}
	if err != nil {
		if text == "" {
			return text, err
		}
		return text, fmt.Errorf("nginx %s 失败: %s", strings.Join(extra, " "), text)
	}
	return text, nil
}

func (s *Supervisor) isRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cmd != nil
}

// Snapshot 返回当前状态快照，供 HTTP 层使用。
func (s *Supervisor) Snapshot() nginxStatus {
	s.mu.Lock()
	defer s.mu.Unlock()

	st := nginxStatus{
		Running:      s.cmd != nil,
		PID:          s.pid,
		Version:      s.version,
		RestartCount: s.restartCount,
		AutoRestart:  s.cfg.autoRestart,
	}
	if !s.startedAt.IsZero() {
		t := s.startedAt
		st.StartedAt = &t
	}
	if st.Running {
		st.UptimeSeconds = int64(time.Since(s.startedAt).Seconds())
	}
	if !s.exitedAt.IsZero() {
		t := s.exitedAt
		code := s.exitCode
		st.ExitedAt = &t
		st.LastExitCode = &code
	}
	if !s.lastReloadAt.IsZero() {
		t := s.lastReloadAt
		st.LastReloadAt = &t
	}
	if s.lastTest != nil {
		t := *s.lastTest
		st.LastConfigTest = &t
	}
	return st
}
