//go:build unix

package main

import (
	"os"
	"os/exec"
	"syscall"
)

// setProcGroup 让 nginx 及其 worker 独立成一个进程组，便于整组收信号。
func setProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// gracefulShutdown 发送 SIGQUIT，nginx 会平滑退出。
func gracefulShutdown(pid int) error {
	if err := syscall.Kill(-pid, syscall.SIGQUIT); err == nil {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGQUIT)
}

func forceKill(pid int) error {
	if err := syscall.Kill(-pid, syscall.SIGKILL); err == nil {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGKILL)
}

// shutdownSignals 让 agent 收到 SIGQUIT 也按优雅退出处理。
// 官方 nginx 镜像声明了 STOPSIGNAL SIGQUIT，docker stop 会直接把 SIGQUIT 发给入口进程，
// 若不接管会被 Go runtime 当作崩溃处理并打印堆栈。
func shutdownSignals() []os.Signal {
	return []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT}
}
