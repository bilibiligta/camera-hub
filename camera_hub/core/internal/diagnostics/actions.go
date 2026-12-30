package diagnostics

// Action is a closed vocabulary. Callers report successful transitions only,
// never account names, device identifiers, request paths or media.
type Action uint8

const (
	ActionLogin Action = iota + 1
	ActionLogout
	ActionDeviceOnline
	ActionDeviceOffline
	ActionPreview
	ActionPlayback
	ActionTalkStart
	ActionTalkStop
	ActionBroadcastStart
	ActionBroadcastStop
	ActionBroadcastSchedule
	ActionBroadcastCancel
	ActionLogLimit
	ActionLogDownload
	ActionLogDelete
	ActionSpeakerVolume
	ActionEnrollFace
	ActionDeleteFace
)

var actions = [...]struct{ area, label string }{
	ActionSpeakerVolume:     {"broadcast", "确认设备喇叭音量"},
	ActionEnrollFace:        {"device", "录入人脸样本"},
	ActionDeleteFace:        {"device", "删除人脸样本"},
	ActionLogin:             {"session", "用户登录"},
	ActionLogout:            {"session", "用户退出"},
	ActionDeviceOnline:      {"device", "设备上线"},
	ActionDeviceOffline:     {"device", "设备下线"},
	ActionPreview:           {"preview", "发起观看"},
	ActionPlayback:          {"playback", "开始回放"},
	ActionTalkStart:         {"talk", "开始对讲"},
	ActionTalkStop:          {"talk", "结束对讲"},
	ActionBroadcastStart:    {"broadcast", "开始广播"},
	ActionBroadcastStop:     {"broadcast", "结束广播"},
	ActionBroadcastSchedule: {"broadcast", "创建广播任务"},
	ActionBroadcastCancel:   {"broadcast", "取消广播任务"},
	ActionLogLimit:          {"logs", "调整日志容量"},
	ActionLogDownload:       {"logs", "请求下载日志"},
	ActionLogDelete:         {"logs", "删除运行日志"},
}

func RecordAction(action Action) {
	if action == 0 || int(action) >= len(actions) {
		return
	}
	a := actions[action]
	Operations.add(Entry{Area: a.area, Level: "info", Action: a.label})
}
