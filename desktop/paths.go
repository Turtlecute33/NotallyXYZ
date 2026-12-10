package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/zalando/go-keyring"
)

// paths: settings in the config folder; the sealed cache in the data folder.
// NOTALLYXYZ_HOME puts everything into one folder and keeps the key in a file (portable use, tests).
type paths struct {
	config, data string
	keyFileOnly  bool
}

func appPaths() (paths, error) {
	if home := os.Getenv("NOTALLYXYZ_HOME"); home != "" {
		return paths{config: home, data: home, keyFileOnly: true}, nil
	}
	// No fallback to the temporary folder: other users can read and write there.
	config, err := os.UserConfigDir()
	if err != nil {
		return paths{}, err
	}
	var data string
	switch runtime.GOOS {
	case "windows":
		data = os.Getenv("LOCALAPPDATA")
	case "darwin":
		data = config
	default:
		data = os.Getenv("XDG_DATA_HOME")
		if home, err := os.UserHomeDir(); data == "" && err == nil {
			data = filepath.Join(home, ".local", "share")
		}
	}
	if data == "" {
		data = config
	}
	name := "NotallyXYZ"
	if runtime.GOOS == "darwin" {
		name = "NotallyXYZ Desktop" // apart from the native macOS app
	}
	return paths{config: filepath.Join(config, name), data: filepath.Join(data, name)}, nil
}

func (p paths) settingsFile() string { return filepath.Join(p.config, "settings.json") }
func (p paths) configFile() string   { return filepath.Join(p.config, "config.json") }
func (p paths) keyFile() string      { return filepath.Join(p.config, "sync-key") }
func (p paths) cacheDir() string     { return filepath.Join(p.data, "cache") }

// The sync key goes into the system key store (Secret Service on Linux, Credential Manager on
// Windows). Without one, it goes into a file that only this user can read.
const keyringService, keyringUser = "NotallyXYZ", "sync-key"

func saveKey(p paths, key string) (inFile bool, err error) {
	if !p.keyFileOnly && keyring.Set(keyringService, keyringUser, key) == nil {
		err := os.Remove(p.keyFile())
		if err == nil || errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		// loadKey reads the file first: it must not keep an older key.
	}
	if err := os.MkdirAll(p.config, 0o700); err != nil {
		return true, err
	}
	return true, writeKeyFile(p.keyFile(), key)
}

func writeKeyFile(path, key string) error { return writePrivateFile(path, []byte(key+"\n")) }

// writePrivateFile replaces a file in one step, so that a crash cannot leave a cut file.
// CreateTemp makes the new file with mode 0600, also if the old file had a wider mode.
func writePrivateFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// moveKeyToKeyring moves the key from the key file into the system key store, if one works
// now. The file goes only when the key store gives the key back.
func moveKeyToKeyring(p paths, key string) bool {
	if p.keyFileOnly || keyring.Set(keyringService, keyringUser, key) != nil {
		return false
	}
	if got, err := keyring.Get(keyringService, keyringUser); err != nil || got != key {
		return false
	}
	return os.Remove(p.keyFile()) == nil
}

// loadKey reads the key file first. The file exists only when the key store did not work at
// setup, and then the key store can still hold the key of an older setup that it could not delete.
func loadKey(p paths) (key string, inFile bool, err error) {
	if b, err := os.ReadFile(p.keyFile()); err == nil {
		return strings.TrimSpace(string(b)), true, nil
	}
	if !p.keyFileOnly {
		if key, err := keyring.Get(keyringService, keyringUser); err == nil {
			return key, false, nil
		}
	}
	return "", false, errors.New("no sync key")
}

func deleteKey(p paths) {
	if !p.keyFileOnly {
		_ = keyring.Delete(keyringService, keyringUser)
	}
	_ = os.Remove(p.keyFile())
}
