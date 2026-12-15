//go:build !unix

package main

import (
	"os"
	"os/exec"
)

// 非 unix 平台仅用于本地开发调试：直接结束进程，没有 graceful 语义。
func setProcGroup(cmd *exec.Cmd) {}

func gracefulShutdown(pid int) error {
	return forceKill(pid)
}

func forceKill(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

func shutdownSignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}
