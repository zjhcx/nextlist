//go:build linux

package local

import "time"

// fileBirthTime skips the redundant times.Stat syscall on Linux because
// standard stat(2) does not expose file birth time (HasBirthTime is false).
func fileBirthTime(_ string) time.Time {
	return time.Time{}
}
