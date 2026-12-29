package record

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func ageEventDir(t *testing.T, dir string) {
	t.Helper()
	old := time.Now().Add(-48 * time.Hour)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			if err := os.Chtimes(filepath.Join(dir, entry.Name()), old, old); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatal(err)
	}
}

func TestAbandonedPostDirectories(t *testing.T) {
	dir := t.TempDir()
	for _, extra := range []string{"", "window.mp4", "part000000000.mp4", "notes"} {
		tmp, err := os.MkdirTemp(dir, ".event-")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{eventLockName, ".post", extra} {
			if name != "" {
				if err := os.WriteFile(filepath.Join(tmp, name), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		ageEventDir(t, tmp)
		if err := maintainDirectory(dir, 0, 0, nil, func() bool { return true }); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(tmp); os.IsNotExist(err) != (extra == "") {
			t.Fatalf("unexpected retention of post directory with %q: %v", extra, err)
		}
	}
}

func TestPostUsageSeparatesLiveAndAbandoned(t *testing.T) {
	dir := t.TempDir()
	p, err := newPostArchive(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"part000000000.mp4", "window.mp4", "unknown.mp4"} {
		if err := os.WriteFile(filepath.Join(p.tmp, name), []byte("raw"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ageEventDir(t, p.tmp)
	check := func(orphan int64) {
		t.Helper()
		InvalidateStorageUsage(dir)
		info := StorageUsage(dir, 1)
		if info.UsedBytes != 9 || info.FileCount != 3 || info.PostBytes != 3 || info.OrphanPostBytes != orphan {
			t.Fatalf("incorrect protected usage: %+v", info)
		}
	}
	check(0)
	p.cleanup() // release the lease without publishing
	if err := maintainDirectory(dir, 1, 1, nil, func() bool { return true }); err != nil {
		t.Fatal(err)
	}
	check(3)
}

func TestEventLeaseRecovery(t *testing.T) {
	r, _, _ := testRecorder(t)
	dir, err := prepareDirectory(r.Config().Dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	tmp, err := os.MkdirTemp(dir, ".event-")
	if err != nil {
		t.Fatal(err)
	}
	if !eventDirName(filepath.Base(tmp)) {
		t.Fatal("generated session name rejected")
	}
	part := filepath.Join(tmp, "part000000000.mp4")
	if err := os.WriteFile(part, []byte("active"), 0600); err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(tmp, eventLockName)
	if err := os.WriteFile(lock, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ageEventDir(t, tmp)
	lease, err := os.OpenFile(lock, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()
	if !lockEventFile(lease) {
		t.Skip("file locks unavailable")
	}
	r.cleanup()
	if data, err := os.ReadFile(part); err != nil || string(data) != "active" {
		t.Fatal("removed files held by another recording session")
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	r.cleanup()
	if _, err := os.Lstat(tmp); !os.IsNotExist(err) {
		t.Fatal("released stale session not cleaned up")
	}
}

func TestEventDirShutdown(t *testing.T) {
	r, _, _ := testRecorder(t)
	dir, err := prepareDirectory(r.Config().Dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	for _, mixed := range []bool{false, true} {
		tmp, finish, err := newEventDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		part := filepath.Join(tmp, "part000000011.mp4")
		if err := os.WriteFile(part, []byte("part"), 0600); err != nil {
			finish()
			t.Fatal(err)
		}
		user := filepath.Join(tmp, "saved.mp4")
		if mixed {
			if err := os.WriteFile(user, []byte("keep"), 0600); err != nil {
				finish()
				t.Fatal(err)
			}
		}
		finish()
		if mixed {
			if data, err := os.ReadFile(user); err != nil || string(data) != "keep" {
				t.Fatal("shutdown removed a user file")
			}
		} else if _, err := os.Lstat(tmp); !os.IsNotExist(err) {
			t.Fatal("owned session survived normal shutdown")
		}
	}
}

func TestOrphanSymlinks(t *testing.T) {
	r, _, _ := testRecorder(t)
	dir, err := prepareDirectory(r.Config().Dir, "test")
	if err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	const part = "part000000001.mp4"
	if err := os.WriteFile(filepath.Join(target, part), []byte("private"), 0600); err != nil {
		t.Fatal(err)
	}
	ageEventDir(t, target)
	link := filepath.Join(dir, ".event-1234")
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlinks unavailable")
	}
	tmp, err := os.MkdirTemp(dir, ".event-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, part), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(target, part), filepath.Join(tmp, "window.mp4")); err != nil {
		t.Fatal(err)
	}
	ageEventDir(t, tmp)
	r.cleanup()
	for _, path := range []string{link, filepath.Join(tmp, part), filepath.Join(tmp, "window.mp4"), filepath.Join(target, part)} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatal("cleanup touched a link, its target, or the containing cache")
		}
	}
}

func TestCleanupOrphanPrebuffers(t *testing.T) {
	r, _, _ := testRecorder(t)
	base := r.Config().Dir
	dir, err := prepareDirectory(base, "test")
	if err != nil {
		t.Fatal(err)
	}
	const part = "part000000001.mp4"
	const clip = "20261201_120000.mp4"
	makeDir := func(name string, files ...string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			p := filepath.Join(path, file)
			if err := os.WriteFile(p, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		ageEventDir(t, path)
		return path
	}
	orphan := makeDir(".event-123456789", part, "window.ffconcat", "window.mp4")
	mixed := makeDir(".event-234567890", part, clip)
	unknown := makeDir(".event-345678901", part, "notes.txt")
	lookalike := makeDir(".event-holiday", part)
	fresh := makeDir(".event-456789012", part)
	recent := makeDir(".event-567890123", part)
	if err := os.Chtimes(fresh, time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(recent, part), time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	nested := makeDir(".event-678901234", part)
	if err := os.Mkdir(filepath.Join(nested, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	ageEventDir(t, nested)
	unlocked := makeDir(".event-789012345", part, eventLockName)
	noParts := makeDir(".event-890123456", "window.mp4")
	if err := ApplyRetention(dir, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatal("standalone recording retention entered a subdirectory")
	}
	if err := os.WriteFile(filepath.Join(dir, clip), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	before := StorageUsage(base, 0)
	deviceBefore := r.DeviceUsage("test")
	r.cleanup()
	if _, err := os.Lstat(orphan); !os.IsNotExist(err) {
		t.Error("old prebuffer with only generated files was not reclaimed")
	}
	for _, path := range []string{mixed, unknown, lookalike, fresh, recent, nested, unlocked} {
		if data, err := os.ReadFile(filepath.Join(path, part)); err != nil || string(data) != "keep" {
			t.Error("changed a recent, mixed or unrelated directory")
		}
	}
	for _, path := range []string{filepath.Join(dir, clip), filepath.Join(mixed, clip), filepath.Join(unknown, "notes.txt"), filepath.Join(noParts, "window.mp4")} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "keep" {
			t.Error("user file changed")
		}
	}
	if StorageUsage(base, 0).FileCount != before.FileCount-2 || r.DeviceUsage("test").FileCount != deviceBefore.FileCount-2 {
		t.Error("storage usage still includes orphaned MP4s")
	}
}
