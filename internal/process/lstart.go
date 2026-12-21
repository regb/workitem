package process

import (
	"strings"
	"time"
)

// Process identity is a hash of the start time text macOS ps printed for
// lstart in the C locale ("%a %b %e %H:%M:%S %Y", in local time at second
// precision), split into words. Runtime records keep that hash, so it is
// rebuilt here from the kernel's start time exactly as ps wrote it.

// startText is ps's C-locale lstart text for a start time, in the start
// time's zone, which ps takes from TZ like time.Local.
func startText(start time.Time) string {
	return start.Format("Mon Jan _2 15:04:05 2006")
}

// startIdentity hashes the words of a start time text with FNV-1a 64.
func startIdentity(text string) uint64 {
	joined := strings.Join(strings.Fields(text), " ")
	var hash uint64 = 1469598103934665603
	for j := 0; j < len(joined); j++ {
		hash ^= uint64(joined[j])
		hash *= 1099511628211
	}
	return hash
}
