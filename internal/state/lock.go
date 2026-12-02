//go:build unix

package state

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// ErrLocked reports that another `up` holds the stack's run lock.
var ErrLocked = errors.New("stack is already up")

// Lock takes the exclusive run lock without blocking. The kernel drops the
// lock when the holding process dies, so a crashed `up` never leaves it
// stuck. The returned release function is idempotent. The lock file stays on
// disk; only the lock on it is released.
func (d Dir) Lock() (release func(), err error) {
	if err := os.MkdirAll(d.Root, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(d.path("lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, err
		}
		if r, ok, rerr := d.ReadRunning(); rerr == nil && ok {
			return nil, fmt.Errorf("%w (pid %d)", ErrLocked, r.PID)
		}
		return nil, ErrLocked
	}
	return func() { f.Close() }, nil
}
