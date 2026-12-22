package modules

import (
	"golang.org/x/sys/windows"
	"os"
)

// Files without verified ownership and link count are always retained on Windows.
func fingerprint(s os.FileInfo) stamp {
	return stamp{Size: s.Size(), Modified: s.ModTime().UnixNano(), Owner: true}
}
func acquire(f *os.File, exclusive bool) error {
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if exclusive {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	return windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &windows.Overlapped{})
}
