//go:build windows

package usage

import (
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"
)

const (
	winCreateNoWindow = 0x08000000
	winSWShowNormal   = 1
)

var (
	modShell32       = syscall.NewLazyDLL("shell32.dll")
	procShellExecute = modShell32.NewProc("ShellExecuteW")
)

func configureHiddenCmd(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: winCreateNoWindow,
	}
}

func openExternalURL(targetURL string) error {
	verbPtr, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	filePtr, err := syscall.UTF16PtrFromString(targetURL)
	if err != nil {
		return err
	}
	r1, _, callErr := procShellExecute.Call(
		0,
		uintptr(unsafe.Pointer(verbPtr)),
		uintptr(unsafe.Pointer(filePtr)),
		0,
		0,
		uintptr(winSWShowNormal),
	)
	if r1 <= 32 {
		if callErr != nil && callErr != syscall.Errno(0) {
			return fmt.Errorf("打开链接失败（ShellExecute=%d）：%w", r1, callErr)
		}
		return fmt.Errorf("打开链接失败（ShellExecute=%d）", r1)
	}
	return nil
}
