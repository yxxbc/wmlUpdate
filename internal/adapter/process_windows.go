//go:build windows

package adapter

import (
	"os/exec"
	"strconv"
)

func configureProcess(cmd *exec.Cmd) {}

// killProcess terminates the adapter process tree on Windows.
func killProcess(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	tk := exec.Command("taskkill", "/T", "/F", "/PID", pid)
	_ = tk.Run()
	_ = cmd.Process.Kill()
}
