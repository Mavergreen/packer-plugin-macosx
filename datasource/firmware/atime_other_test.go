//go:build !linux

package firmware

import (
	"os"
	"time"
)

// atime is not read here: Stat_t's field is named per platform.
func atime(os.FileInfo) (time.Time, bool) { return time.Time{}, false }
