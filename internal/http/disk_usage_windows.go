//go:build windows

package http

import "os"

func fileDiskInfo(info os.FileInfo) (size int64, dev uint64, hasDev bool) {
	return info.Size(), 0, false
}

func hardlinkKey(info os.FileInfo) (key [2]uint64, linked bool) {
	return key, false
}
