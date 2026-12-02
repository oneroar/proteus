//go:build unix && !darwin && !linux

package state

import (
	"errors"
	"time"
)

// BootTime is not implemented on this system; callers treat the boot time as
// unknown.
func BootTime() (time.Time, error) {
	return time.Time{}, errors.New("boot time is not available on this system")
}
