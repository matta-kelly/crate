package logs

import (
	"os"
	"syscall"
)

// groupOf is the group id of a file, -1 when the system gives none.
func groupOf(info os.FileInfo) int {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int(st.Gid)
	}
	return -1
}
