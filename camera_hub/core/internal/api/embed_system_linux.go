package api

import (
	"os"
	"strconv"
	"strings"

	"camera-hub/internal/record"
	"golang.org/x/sys/unix"
)

func init() { embedReadHost = linuxHostNumbers }

func linuxHostNumbers(rec *record.Recorder) hostNumbers {
	var v hostNumbers
	if raw, err := os.ReadFile("/proc/loadavg"); err == nil {
		if field, _, found := strings.Cut(string(raw), " "); found {
			load, err := strconv.ParseFloat(field, 64)
			v.load, v.loadOK = load, err == nil
		}
	}
	if rec != nil {
		var fs unix.Statfs_t
		if dir := rec.Config().Dir; dir != "" && unix.Statfs(dir, &fs) == nil {
			size := fs.Frsize
			if size <= 0 {
				size = fs.Bsize
			}
			v.disk(fs.Blocks, fs.Bfree, fs.Bavail, int64(size))
		}
	}
	return v
}
