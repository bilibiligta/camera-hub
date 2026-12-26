//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package record

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockEventFile(f *os.File) bool {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) == nil
}
