package record

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	eventLockName = ".camera-hub.lock"
	postMarker    = ".post"
	orphanAge     = 24 * time.Hour
)

// 与 os.MkdirTemp(dir, ".event-") 的十进制随机后缀一致。
func eventDirName(name string) bool {
	s, ok := strings.CutPrefix(name, ".event-")
	if !ok {
		return false
	}
	n, err := strconv.ParseUint(s, 10, 32)
	return err == nil && strconv.FormatUint(n, 10) == s
}

func newEventDir(dir string) (string, func(), error) {
	tmp, err := os.MkdirTemp(dir, ".event-")
	if err != nil {
		return "", nil, err
	}
	lease, err := os.OpenFile(filepath.Join(tmp, eventLockName), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		_ = os.Remove(tmp)
		return "", nil, err
	}
	if !lockEventFile(lease) {
		// 不支持文件锁的挂载仍可录像。非空标记只能由本次会话回收。
		if _, err := lease.WriteString("unlocked"); err != nil {
			_ = lease.Close()
			_ = os.Remove(lease.Name())
			_ = os.Remove(tmp)
			return "", nil, err
		}
	}
	return tmp, func() {
		owner, err := lease.Stat()
		_ = lease.Close()
		if err != nil {
			return
		}
		parent, err := os.OpenRoot(dir)
		if err != nil {
			return
		}
		defer parent.Close()
		if removeEventDir(parent, filepath.Base(tmp), time.Time{}, owner) {
			InvalidateStorageUsage(dir, filepath.Dir(dir))
		}
	}, nil
}

// 仅从设备目录检查一层。旧版没有锁文件，必须同时有分片和完整的过期证据。
// 先核对整个目录，再逐个移除普通文件，绝不递归删除未知内容。
func removeEventDir(parent *os.Root, name string, cutoff time.Time, owner os.FileInfo) (removed bool) {
	info, err := parent.Lstat(name)
	if err != nil || !info.IsDir() || (owner == nil && !info.ModTime().Before(cutoff)) {
		return false
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return false
	}
	defer root.Close()
	if actual, err := root.Stat("."); err != nil || !os.SameFile(info, actual) {
		return false
	}
	guard, err := root.Lstat(eventLockName)
	if err != nil && !os.IsNotExist(err) {
		return false
	}
	if owner != nil {
		if guard == nil || !guard.Mode().IsRegular() || !os.SameFile(owner, guard) {
			return false
		}
	} else if guard != nil {
		lease := staleLease(root, guard, cutoff)
		if lease == nil {
			return false
		}
		defer lease.Close()
	}
	files, ok := eventFiles(root, cutoff, guard != nil)
	if !ok {
		return false
	}
	for _, fi := range files {
		current, err := root.Lstat(fi.Name())
		if err != nil || !os.SameFile(fi, current) || current.Size() != fi.Size() || !current.ModTime().Equal(fi.ModTime()) {
			return removed
		}
		if root.Remove(fi.Name()) != nil {
			return removed
		}
		removed = true
	}
	if guard != nil {
		current, err := root.Lstat(eventLockName)
		if err != nil || !os.SameFile(guard, current) || root.Remove(eventLockName) != nil {
			return removed
		}
	}
	_ = root.Close()
	if current, err := parent.Lstat(name); err == nil && os.SameFile(info, current) {
		_ = parent.Remove(name)
	}
	return removed
}

func staleLease(root *os.Root, guard os.FileInfo, cutoff time.Time) *os.File {
	if guard == nil || !guard.Mode().IsRegular() || guard.Size() != 0 || !guard.ModTime().Before(cutoff) {
		return nil
	}
	lease, err := root.OpenFile(eventLockName, os.O_RDWR, 0)
	if err != nil {
		return nil
	}
	if actual, err := lease.Stat(); err != nil || !os.SameFile(guard, actual) || !lockEventFile(lease) {
		_ = lease.Close()
		return nil
	}
	return lease
}

func eventFiles(root *os.Root, cutoff time.Time, marked bool) ([]os.FileInfo, bool) {
	dir, err := root.Open(".")
	if err != nil {
		return nil, false
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return nil, false
	}
	files := make([]os.FileInfo, 0, len(entries))
	hasPart := false
	for _, entry := range entries {
		file := entry.Name()
		switch {
		case file == eventLockName && marked:
			continue
		case file == postMarker && marked && !cutoff.IsZero() && len(entries) == 2:
			// 仅回收异常退出留下的空目录。存在任何其他文件时保留整个会话。
		case partName.MatchString(file):
			hasPart = true
		case file == "window.mp4", file == "window.ffconcat":
		default:
			return nil, false
		}
		fi, err := root.Lstat(file)
		if err != nil || !fi.Mode().IsRegular() || (file == postMarker && fi.Size() != 0) || (!cutoff.IsZero() && !fi.ModTime().Before(cutoff)) {
			return nil, false
		}
		files = append(files, fi)
	}
	if !hasPart && !marked {
		return nil, false
	}
	return files, true
}
