//go:build unix

package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Proc identifies a started host process and its process group.
type Proc struct{ PID, PGID int }

// Running records a live (or crashed) `up` session so a later run can find
// and clean up what it left behind.
type Running struct {
	PID  int // the `up` process
	Args []string
	// ServiceArgs says Args name services, never a profile: a running stack
	// that grew records its selection as a service list.
	ServiceArgs bool `json:",omitempty"`
	External    []string
	Procs       map[string]Proc
	Started     time.Time
}

// WriteRunning replaces the run record atomically.
func (d Dir) WriteRunning(r Running) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(d.path("running.json"), data, 0o644)
}

// ReadRunning returns the run record; ok is false when none exists. A corrupt
// record is an error, leaving the recovery decision to the caller.
func (d Dir) ReadRunning() (Running, bool, error) {
	data, err := os.ReadFile(d.path("running.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return Running{}, false, nil
	}
	if err != nil {
		return Running{}, false, err
	}
	var r Running
	if err := json.Unmarshal(data, &r); err != nil {
		return Running{}, false, fmt.Errorf("read %s: %w", d.path("running.json"), err)
	}
	return r, true, nil
}

// ClearRunning removes the run record; removing an absent one is not an error.
func (d Dir) ClearRunning() error {
	if err := os.Remove(d.path("running.json")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Alive reports whether a process with this PID exists. EPERM counts as alive:
// the process exists but belongs to someone else.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// writeFileAtomic writes via a temporary file in the same directory followed
// by a rename, so readers never observe a partial file.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
