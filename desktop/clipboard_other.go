//go:build !windows

package main

import "errors"

// Clipboard recording works only on Windows: on Linux under Wayland, an app in the background
// cannot read the clipboard.

func (a *App) StartClipboardRecording() error {
	return errors.New("Clipboard recording works only on Windows.")
}

func (a *App) StopClipboardRecording() {}

// CopySecret reports false: on Linux the UI copies the sync key and empties the clipboard itself.
func (a *App) CopySecret(string) (bool, error) { return false, nil }
