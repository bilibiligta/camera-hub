package record

import (
	"os"
	"path/filepath"
	"testing"
)

// TestStorageUsageCache 验证目录统计缓存生效：首次统计后新增文件，
// 30 秒内再次统计应命中缓存（UsedBytes 不变），失效后重新遍历才反映新文件。
func TestStorageUsageCache(t *testing.T) {
	dir := t.TempDir()
	InvalidateStorageUsage() // 清空缓存，避免与其他测试互相影响

	// 首次统计：1 个 1024 字节文件
	f1 := filepath.Join(dir, "a.mp4")
	if err := os.WriteFile(f1, make([]byte, 1024), 0600); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	first := StorageUsage(dir, 20)
	if first.FileCount != 1 || first.UsedBytes != 1024 {
		t.Fatalf("首次统计异常: count=%d used=%d", first.FileCount, first.UsedBytes)
	}

	// 缓存期内新增文件：统计应仍为缓存值
	f2 := filepath.Join(dir, "b.mp4")
	if err := os.WriteFile(f2, make([]byte, 2048), 0600); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	second := StorageUsage(dir, 20)
	if second.FileCount != 1 || second.UsedBytes != 1024 {
		t.Fatalf("缓存未生效: 期望 count=1 used=1024，实际 count=%d used=%d", second.FileCount, second.UsedBytes)
	}

	// 主动失效后重新统计：应反映新文件
	InvalidateStorageUsage(dir)
	third := StorageUsage(dir, 20)
	if third.FileCount != 2 || third.UsedBytes != 3072 {
		t.Fatalf("失效后统计异常: count=%d used=%d", third.FileCount, third.UsedBytes)
	}
}

// TestStorageUsageQuotaAlwaysCurrent 验证配额随 maxGB 变化，即使命中缓存。
func TestStorageUsageQuotaAlwaysCurrent(t *testing.T) {
	dir := t.TempDir()
	InvalidateStorageUsage()
	if err := os.WriteFile(filepath.Join(dir, "a.mp4"), make([]byte, 100), 0600); err != nil {
		t.Fatalf("写入测试文件失败: %v", err)
	}
	_ = StorageUsage(dir, 10)
	withQuota := StorageUsage(dir, 25)
	want := int64(25) * 1024 * 1024 * 1024
	if withQuota.QuotaBytes != want {
		t.Fatalf("配额未随 maxGB 更新: 期望 %d，实际 %d", want, withQuota.QuotaBytes)
	}
}
