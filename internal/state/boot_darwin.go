//go:build darwin

package state

import (
	"encoding/binary"
	"fmt"
	"syscall"
	"time"
)

// BootTime returns when the system last booted, from sysctl kern.boottime.
// The value is a struct timeval (64-bit seconds, then 32-bit microseconds);
// syscall.Sysctl strips one trailing NUL byte, so only its first 12 bytes are
// relied on. Darwin runs on little-endian hardware only.
func BootTime() (time.Time, error) {
	raw, err := syscall.Sysctl("kern.boottime")
	if err != nil {
		return time.Time{}, fmt.Errorf("sysctl kern.boottime: %w", err)
	}
	if len(raw) < 12 {
		return time.Time{}, fmt.Errorf("sysctl kern.boottime: unexpected %d-byte value", len(raw))
	}
	b := []byte(raw)
	sec := int64(binary.LittleEndian.Uint64(b[:8]))
	usec := int64(binary.LittleEndian.Uint32(b[8:12]))
	return time.Unix(sec, usec*int64(time.Microsecond)), nil
}
