//go:build windows

package main

import "golang.org/x/sys/windows"

// openWithDefaultApp opens a file with the app that Windows has for its type. ShellExecute takes
// the path as a path: url.dll would read "#" and "%" in a file name as parts of a URL.
func openWithDefaultApp(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	return windows.ShellExecute(0, nil, p, nil, nil, windows.SW_SHOWNORMAL)
}
