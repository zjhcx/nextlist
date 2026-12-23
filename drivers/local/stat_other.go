//go:build !linux

package local

import (
	"time"

	"github.com/OpenListTeam/times"
)

func fileBirthTime(path string) time.Time {
	t, err := times.Stat(path)
	if err == nil && t.HasBirthTime() {
		return t.BirthTime()
	}
	return time.Time{}
}
