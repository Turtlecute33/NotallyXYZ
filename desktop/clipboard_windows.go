//go:build windows

package main

import (
	"os"
	"strings"
	"time"
	"unsafe"

	wruntime "github.com/wailsapp/wails/v2/pkg/runtime"
	"golang.org/x/sys/windows"
)

// Clipboard recording of a text note: each text that the user copies in another app goes to the
// UI as the event "clip". The loop compares the clipboard sequence number, which reads no content.

var (
	user32                         = windows.NewLazySystemDLL("user32.dll")
	procGetClipboardSequenceNumber = user32.NewProc("GetClipboardSequenceNumber")
	procIsClipboardFormatAvailable = user32.NewProc("IsClipboardFormatAvailable")
	procRegisterClipboardFormatW   = user32.NewProc("RegisterClipboardFormatW")
)

// Password managers put one of these formats next to a copied secret. A clipboard monitor must not take it.
var privateFormatNames = []string{"ExcludeClipboardContentFromMonitorProcessing", "Clipboard Viewer Ignore", "CanIncludeInClipboardHistory"}

func (a *App) StartClipboardRecording() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.clipStop == nil {
		a.clipStop = make(chan struct{})
		go a.clipboardLoop(a.clipStop)
	}
	return nil
}

func (a *App) StopClipboardRecording() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.clipStop != nil {
		close(a.clipStop)
		a.clipStop = nil
	}
}

func (a *App) clipboardLoop(stop chan struct{}) {
	var private []uintptr
	for _, name := range privateFormatNames {
		p, err := windows.UTF16PtrFromString(name)
		if err != nil {
			continue
		}
		if f, _, _ := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(p))); f != 0 {
			private = append(private, f)
		}
	}
	isPrivate := func() bool {
		for _, f := range private {
			if ok, _, _ := procIsClipboardFormatAvailable.Call(f); ok != 0 {
				return true
			}
		}
		return false
	}

	seq, _, _ := procGetClipboardSequenceNumber.Call()
	wasInFront := ownWindowInFront()
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		inFront := ownWindowInFront()
		// A copy in this app (for example inside the note) does not go into the note.
		copiedHere := wasInFront && inFront
		wasInFront = inFront
		n, _, _ := procGetClipboardSequenceNumber.Call()
		if n == seq {
			continue
		}
		seq = n
		if copiedHere || isPrivate() {
			continue
		}
		text, err := wruntime.ClipboardGetText(a.ctx)
		text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
		if err == nil && text != "" {
			wruntime.EventsEmit(a.ctx, "clip", text)
		}
	}
}

// ownWindowInFront tells if the window that has the focus belongs to this app.
func ownWindowInFront() bool {
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(windows.GetForegroundWindow(), &pid); err != nil {
		return false
	}
	return int(pid) == os.Getpid()
}
