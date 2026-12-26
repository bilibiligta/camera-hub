//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly

package record

import "os"

func lockEventFile(*os.File) bool { return false }
