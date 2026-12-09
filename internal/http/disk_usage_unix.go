//go:build !windows

package http

import (
	"os"
	"syscall"
)

func fileDiskInfo(info os.FileInfo) (size int64, dev uint64, hasDev bool) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return int64(st.Blocks) * 512, uint64(st.Dev), true
	}
	return info.Size(), 0, false
}

func hardlinkKey(info os.FileInfo) (key [2]uint64, linked bool) {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Nlink > 1 {
		return [2]uint64{uint64(st.Dev), uint64(st.Ino)}, true
	}
	return key, false
}
