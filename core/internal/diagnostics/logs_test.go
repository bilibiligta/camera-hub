package diagnostics

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"camera-hub/internal/media"
)

func TestStageDetailsAreTypedAndSeparate(t *testing.T) {
	Clear()
	defer Clear()
	before := Operations.Read(Filter{}).Through
	start := time.Now().Add(-12 * time.Millisecond)
	RecordStage(HTTPTranscode, start, fmt.Errorf("synthetic-marker %w", media.ErrBudget))
	RecordStage(WebRTCNative, start, context.DeadlineExceeded)
	RecordStage(TalkOpen, start, context.Canceled)
	RecordStage(XiaomiReconnect, start, nil)
	RecordStage(Stage(255), start, nil)
	Record("gb28181", "error", "国标广播 RTP 发送失败 synthetic-marker")
	rows := Recent()
	if len(rows) != 5 || Operations.Read(Filter{}).Through != before {
		t.Fatal("stage diagnostics leaked into actions or accepted unknown stage")
	}
	for i, result := range []string{"转码额度已满或未启用", "超时", "已取消", "成功"} {
		if rows[i].Action != "" || rows[i].DurationMS == nil || *rows[i].DurationMS < 12 || rows[i].Result != result {
			t.Fatal("missing stage outcome or elapsed time")
		}
	}
	data, _ := json.Marshal(rows)
	if strings.Contains(string(data), "synthetic-marker") || rows[4].Error != "国标广播 RTP 发送失败" {
		t.Fatal("missing fixed RTP stage or raw data retained")
	}
}

func TestDiagnosticsKeepOnlySafeFields(t *testing.T) {
	Clear()
	defer Clear()
	marker := "synthetic-marker"
	for _, value := range []string{
		"设备 " + marker + " 建立对讲失败: " + marker,
		"通道 " + marker + " SIP 点对点失败: 设备拒绝音频邀请（SIP 488）",
		"语音广播 MESSAGE 收到 SIP 400 " + marker,
		"定时广播任务 " + marker + " 结束：完成",
		"RTP 源监听启动失败: " + marker,
		"失败 " + marker + " " + strings.Repeat("x", 4000),
		"<body>" + marker + "</body>", marker + "\r\nSIP 403", "SIP 5030" + marker,
	} {
		Record(marker, marker, value)
		Record("gb28181", "error", value)
	}
	data, _ := json.Marshal(Recent())
	if strings.Contains(string(data), marker) {
		t.Fatal("untrusted fields reached diagnostics")
	}
	for _, expected := range []string{"INVITE", "SIP 488", "MESSAGE", "SIP 400", "RTP 源监听启动失败"} {
		if !strings.Contains(string(data), expected) {
			t.Errorf("missing diagnostic stage or status %s", expected)
		}
	}
	if strings.Contains(string(data), "SIP 503") {
		t.Fatal("accepted malformed status")
	}
}

func TestDiagnosticsActionVocabulary(t *testing.T) {
	Operations.Remove(Filter{})
	defer Operations.Remove(Filter{})
	Clear()
	defer Clear()
	for _, action := range []Action{
		ActionLogin, ActionLogout, ActionDeviceOnline, ActionDeviceOffline, ActionPreview, ActionPlayback,
		ActionTalkStart, ActionTalkStop, ActionBroadcastStart, ActionBroadcastStop, ActionBroadcastSchedule, ActionBroadcastCancel,
	} {
		RecordAction(action)
	}
	RecordAction(Action(255))
	Record("talk", "error", "建立对讲失败")
	rows := Operations.Read(Filter{}).Entries
	if len(rows) != 12 || len(Recent()) != 1 {
		t.Fatal("unknown action accepted or categories mixed")
	}
	for _, row := range rows {
		if row.Action == "" || row.Error != "" || row.Level != "info" {
			t.Fatal("unexpected action shape")
		}
	}
}

func TestDiagnosticsIndependentByteAndCountLimits(t *testing.T) {
	log := newLog("runtime")
	if !log.SetLimitKiB(1) || log.SetLimitKiB(0) || log.SetLimitKiB(65) {
		t.Fatal("invalid capacity handling")
	}
	for i := 0; i < 40; i++ {
		log.add(Entry{Area: "talk", Level: "error", Error: strings.Repeat("测", 20) + strconv.Itoa(i)})
	}
	snapshot := log.Read(Filter{})
	size := 0
	for _, entry := range snapshot.Entries {
		b, _ := json.Marshal(entry)
		size += len(b)
	}
	if snapshot.LimitBytes != 1024 || size > 1024 || snapshot.UsedBytes != size || snapshot.Total != len(snapshot.Entries) || snapshot.Total == 0 || !strings.HasSuffix(snapshot.Entries[snapshot.Total-1].Error, "39") {
		t.Fatal("wrong byte accounting or retention order")
	}
	snapshot.Entries[0].Area = "changed"
	if log.Read(Filter{}).Entries[0].Area != "talk" {
		t.Fatal("snapshot shares mutable storage")
	}
	log.SetLimitKiB(64)
	for i := 0; i < maxEntries+1; i++ {
		log.add(Entry{Area: "talk", Level: "error", Error: "失败"})
	}
	if log.Read(Filter{}).Total != maxEntries {
		t.Fatal("count bound lost")
	}
	log.SetLimitKiB(1)
	smaller := log.Read(Filter{})
	if smaller.UsedBytes > 1024 || smaller.Total >= maxEntries || smaller.Total < 1 {
		t.Fatal("shrink must take effect immediately")
	}
	if log.Remove(Filter{}) != smaller.Total || log.Read(Filter{}).UsedBytes != 0 {
		t.Fatal("deletion did not release quota")
	}
}

func TestDiagnosticsInclusiveRangeAndSnapshot(t *testing.T) {
	log := newLog("runtime")
	for i := 0; i < 3; i++ {
		log.add(Entry{Area: "system", Level: "info", Error: "失败"})
	}
	stamp := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range log.items {
		log.items[i].at = stamp.Add(time.Duration(i-1) * time.Second)
	}
	f := Filter{Start: stamp, End: stamp}
	match := log.Read(f)
	if len(match.Entries) != 1 || match.Total != 3 {
		t.Fatal("range must include both endpoints")
	}
	f.Through = match.Through
	log.add(Entry{Area: "system", Level: "info", Error: "失败"})
	log.items[3].at = stamp
	if log.Remove(f) != 1 || log.Read(Filter{}).Total != 3 || len(log.Read(Filter{Start: stamp, End: stamp}).Entries) != 1 {
		t.Fatal("filtered removal affected a newer or nonmatching record")
	}
}

func TestDiagnosticsConcurrentWritersAndAdmin(t *testing.T) {
	log := newLog("runtime")
	var group sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		group.Go(func() {
			for i := 0; i < 150; i++ {
				log.add(Entry{Area: "talk", Level: "error", Error: "建立对讲失败"})
				page := log.Read(Filter{})
				if page.UsedBytes > page.LimitBytes || page.Total != len(page.Entries) {
					t.Error("inconsistent snapshot")
					return
				}
				if i%7 == 0 {
					log.SetLimitKiB(1 + i%4)
				}
				if i%13 == 0 {
					log.Remove(Filter{Through: page.Through})
				}
			}
		})
	}
	group.Wait()
}

func TestDiagnosticsStatusComesFromMetadataOnly(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"REGISTER SIP 503 synthetic-marker", "REGISTER · SIP 503"},
		{"INVITE SIP 400 synthetic-marker", "INVITE · SIP 400"},
		{"SIP 500 Transport failure", "SIP 500 Transport failure"},
		{"语音广播 MESSAGE 被设备拒绝（SIP 400）", "MESSAGE · SIP 400"},
		{"go2rtc 对讲中继返回 HTTP 502", "go2rtc · HTTP 502"},
		{"通道 synthetic-marker SIP 点对点失败: 设备未返回音频端口", "INVITE 未返回音频端口"},
		{"<body> MESSAGE SIP 403 synthetic-marker</body>", "详情已隐藏"},
		{"RTP 源监听启动失败: synthetic-marker SIP 401", "RTP 源监听启动失败"},
		{"synthetic-marker\nREGISTER SIP 503", "详情已隐藏"},
		{"SIP 5030 synthetic-marker", "详情已隐藏"},
	} {
		if summary(tc.raw) != tc.want {
			t.Errorf("expected only %s", tc.want)
		}
	}
}
