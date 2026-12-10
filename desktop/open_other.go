//go:build !windows

package main

import (
	"os/exec"
	"runtime"
)

// openWithDefaultApp opens a file with the app that the desktop has for its type.
func openWithDefaultApp(path string) error {
	cmd := exec.Command("xdg-open", path)
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", path)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}
