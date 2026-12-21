package model

// TalkModeKey selects a transport for one manual request only.
type TalkModeKey struct{}

const TalkAuto = "auto"
const TalkBroadcast = "gb-broadcast"
const TalkSeparate = "rtsp-separate"
