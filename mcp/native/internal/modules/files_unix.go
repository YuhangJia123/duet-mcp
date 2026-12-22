//go:build linux || darwin

package modules

import (
	"golang.org/x/sys/unix"
	"os"
	"syscall"
)

func fingerprint(s os.FileInfo) stamp {
	st := s.Sys().(*syscall.Stat_t)
	return stamp{uint64(st.Dev), st.Ino, s.Size(), s.ModTime().UnixNano(), changed(st), uint64(st.Nlink), st.Uid == uint32(os.Getuid())}
}
func acquire(f *os.File, exclusive bool) error {
	lock := unix.LOCK_SH
	if exclusive {
		lock = unix.LOCK_EX
	}
	return unix.Flock(int(f.Fd()), lock|unix.LOCK_NB)
}
