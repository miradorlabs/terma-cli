//go:build windows

package service

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/windows/registry"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
)

// On Windows the service is a per-user Run key value, needing no administrator, that starts
// the launcher script at every logon.

const runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`

// supervisorWait covers a supervisor noticing its launcher changed (a second) and the
// relay's grace, StopWindow, before the supervisor kills it.
const supervisorWait = RestartWait

func (m Manager) installWindows(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	def, err := m.Definition()
	if err != nil {
		return err
	}
	launcher := []byte(def)
	if have, err := os.ReadFile(path); err == nil && string(have) == string(launcher) && supervisorRunning(m.RelayDir) {
		return nil // installed as it is, and running
	}
	if err := config.WriteFileAtomic(path, launcher, 0o600); err != nil {
		return err
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open the Run key: %w", err)
	}
	defer func() { _ = key.Close() }()
	wscript := filepath.Join(os.Getenv("SystemRoot"), "System32", "wscript.exe")
	if os.Getenv("SystemRoot") == "" {
		wscript = "wscript.exe"
	}
	if err := key.SetStringValue(m.Name, `"`+wscript+`" //B //Nologo "`+path+`"`); err != nil {
		return fmt.Errorf("write the Run key: %w", err)
	}
	// The replaced launcher's supervisor retires on its own; start this one now, not at next logon.
	if !waitSupervisorGone(m.RelayDir) {
		return errors.New("the previous relay supervisor did not stop; the new one starts at the next logon")
	}
	if m.StartSupervisor == nil {
		return nil
	}
	return m.StartSupervisor()
}

// removeWindows removes the Run key's value and the launcher, whichever is there, and reports
// whether either was. With ErrNotOurs both stay where the value starts another launcher, and
// the launcher where it was edited.
func (m Manager) removeWindows(path string) (removed bool, err error) {
	key, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE|registry.SET_VALUE)
	var notOurs error
	if err == nil {
		var value string
		if value, _, err = key.GetStringValue(m.Name); err == nil {
			if startsLauncher(value, path) {
				err = key.DeleteValue(m.Name)
				removed = err == nil
			} else {
				notOurs = fmt.Errorf("the Run key's %s: %w", m.Name, ErrNotOurs)
			}
		}
		_ = key.Close()
	}
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return false, fmt.Errorf("remove the Run key's value: %w", err)
	}
	if notOurs != nil {
		return false, notOurs
	}
	if launcher, err := os.ReadFile(path); err == nil && !isLauncher(launcher) {
		notOurs = fmt.Errorf("%s: %w", path, ErrNotOurs)
	} else if err := os.Remove(path); err == nil {
		removed = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return removed, err
	}
	// Without its launcher the supervisor stops the relay and exits.
	if !waitSupervisorGone(m.RelayDir) && m.StopRelay != nil {
		m.StopRelay()
	}
	return removed, notOurs
}

// startWindows starts the supervisor the Run key would start at logon, unless one runs.
func (m Manager) startWindows() error {
	if supervisorRunning(m.RelayDir) || m.StartSupervisor == nil {
		return nil
	}
	return m.StartSupervisor()
}

func supervisorRunning(dir string) bool {
	path := filepath.Join(dir, SuperviseLock)
	// Trying the lock makes its file, which teardown has just removed.
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false
	}
	unlock, err := flock.TryLock(path)
	if err == nil {
		unlock()
		return false
	}
	return flock.IsBusy(err)
}

func waitSupervisorGone(dir string) bool {
	for deadline := time.Now().Add(supervisorWait); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if !supervisorRunning(dir) {
			return true
		}
	}
	return false
}
