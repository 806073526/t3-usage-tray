//go:build !windows

package usage

import (
	"os/exec"
	"runtime"
)

func configureHiddenCmd(cmd *exec.Cmd) {}

func openExternalURL(targetURL string) error {
	bin := "xdg-open"
	if runtime.GOOS == "darwin" {
		bin = "open"
	}
	return exec.Command(bin, targetURL).Start()
}
