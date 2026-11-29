package firmware

import (
	"os"
	"syscall"
	"time"
)

// atime is fi's access time, where the platform's Stat_t is known.
func atime(fi os.FileInfo) (time.Time, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return time.Time{}, false
	}
	return time.Unix(st.Atim.Sec, st.Atim.Nsec), true
}
