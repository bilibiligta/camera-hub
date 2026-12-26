package record

import (
	"os"

	"golang.org/x/sys/windows"
)

// 关闭文件即释放锁。清理任务不能等待其他录像进程。
func lockEventFile(f *os.File) bool {
	const flags = windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY
	return windows.LockFileEx(windows.Handle(f.Fd()), flags, 0, 1, 0, &windows.Overlapped{}) == nil
}
