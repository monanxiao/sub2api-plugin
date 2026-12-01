package managed

import (
	"os/exec"
	"strconv"
	"syscall"
)

func configureProcess(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
func killProcess(c *exec.Cmd) {
	if c.Process != nil {
		cmd := exec.Command("taskkill", "/PID", strconv.Itoa(c.Process.Pid), "/T", "/F")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = cmd.Run()
		_ = c.Process.Kill()
	}
}
