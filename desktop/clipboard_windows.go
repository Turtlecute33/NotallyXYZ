//go:build windows

package main

import (
	"errors"
	"os"
	"runtime"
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
	procOpenClipboard              = user32.NewProc("OpenClipboard")
	procCloseClipboard             = user32.NewProc("CloseClipboard")
	procEmptyClipboard             = user32.NewProc("EmptyClipboard")
	procSetClipboardData           = user32.NewProc("SetClipboardData")
	kernel32                       = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalAlloc                = kernel32.NewProc("GlobalAlloc")
	procGlobalLock                 = kernel32.NewProc("GlobalLock")
	procGlobalUnlock               = kernel32.NewProc("GlobalUnlock")
	procGlobalFree                 = kernel32.NewProc("GlobalFree")
	procRtlMoveMemory              = kernel32.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// CopySecret copies the sync key. Windows keeps it out of the clipboard history and the cloud
// clipboard, and the key is removed after 60 s if the clipboard still holds it. It reports true:
// the UI does not copy the key itself.
func (a *App) CopySecret(text string) (bool, error) {
	seq, err := setSecretClipboard(text)
	if err != nil {
		return true, errors.New("The clipboard is in use by another app. Try again.")
	}
	time.AfterFunc(60*time.Second, func() {
		// Only if nothing was copied since: the sequence number changes with each change.
		if n, _, _ := procGetClipboardSequenceNumber.Call(); uint32(n) == seq {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			if openClipboard() {
				procEmptyClipboard.Call()
				procCloseClipboard.Call()
			}
		}
	})
	return true, nil
}

// openClipboard opens the clipboard for this thread, waiting up to a second for another app.
// The caller has locked the OS thread: CloseClipboard must run on the same thread.
func openClipboard() bool {
	for range 100 {
		if ok, _, _ := procOpenClipboard.Call(0); ok != 0 {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// setSecretClipboard puts text on the clipboard with the formats that keep it out of the clipboard
// history and the cloud clipboard (Win32 "Clipboard Formats"). It returns the new sequence number.
func setSecretClipboard(text string) (uint32, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	data, err := windows.UTF16FromString(text)
	if err != nil {
		return 0, err
	}
	if !openClipboard() {
		return 0, errors.New("clipboard busy")
	}
	err = fillSecretClipboard(data)
	if err != nil {
		procEmptyClipboard.Call() // no key on the clipboard without the formats that keep it private
	}
	procCloseClipboard.Call()
	if err != nil {
		return 0, err
	}
	seq, _, _ := procGetClipboardSequenceNumber.Call()
	return uint32(seq), nil
}

// fillSecretClipboard empties the open clipboard and puts the text and the private formats on it.
func fillSecretClipboard(data []uint16) error {
	if ok, _, err := procEmptyClipboard.Call(); ok == 0 {
		return err
	}
	set := func(format uintptr, src unsafe.Pointer, size uintptr) error {
		h, _, err := procGlobalAlloc.Call(gmemMoveable, size)
		if h == 0 {
			return err
		}
		p, _, err := procGlobalLock.Call(h)
		if p == 0 {
			procGlobalFree.Call(h)
			return err
		}
		procRtlMoveMemory.Call(p, uintptr(src), size)
		procGlobalUnlock.Call(h)
		// After SetClipboardData the system owns the memory; else it is freed here.
		if ok, _, err := procSetClipboardData.Call(format, h); ok == 0 {
			procGlobalFree.Call(h)
			return err
		}
		return nil
	}
	if err := set(cfUnicodeText, unsafe.Pointer(&data[0]), uintptr(len(data)*2)); err != nil {
		return err
	}
	// A DWORD 0 for each format means "do not keep" (the first one needs no particular value).
	var zero uint32
	for _, name := range []string{"ExcludeClipboardContentFromMonitorProcessing", "CanIncludeInClipboardHistory", "CanUploadToCloudClipboard"} {
		p, err := windows.UTF16PtrFromString(name)
		if err != nil {
			return err
		}
		f, _, err := procRegisterClipboardFormatW.Call(uintptr(unsafe.Pointer(p)))
		if f == 0 {
			return err
		}
		if err := set(f, unsafe.Pointer(&zero), 4); err != nil {
			return err
		}
	}
	return nil
}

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
		// 0: no access to the clipboard now (for example on the lock screen). It is no change.
		if n == seq || n == 0 {
			continue
		}
		seq = n
		if copiedHere || isPrivate() {
			continue
		}
		text, err := wruntime.ClipboardGetText(a.ctx)
		// A change after the check (a password manager that copies now) is not read: the next
		// tick checks it.
		if after, _, _ := procGetClipboardSequenceNumber.Call(); after != seq {
			continue
		}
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
