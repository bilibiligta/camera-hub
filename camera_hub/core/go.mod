// camera-hub 核心模块。
// 国标平台沿用 gb28181-go。原生媒体复用 gortsplib、mediacommon 和 Pion。
module camera-hub

go 1.26.0

toolchain go1.26.6

require (
	github.com/abema/go-mp4 v1.8.0
	github.com/google/uuid v1.6.0
	github.com/mickeyzzc/gb28181-go v0.16.2
	github.com/pion/logging v0.2.4
	go.etcd.io/bbolt v1.5.1
	golang.org/x/sync v0.25.0
)

require (
	github.com/gorilla/websocket v1.5.3 // indirect
	github.com/pion/datachannel v1.6.4 // indirect
	github.com/pion/dtls/v3 v3.1.16 // indirect
	github.com/pion/ice/v4 v4.4.10 // indirect
	github.com/pion/interceptor v0.1.53 // indirect
	github.com/pion/mdns/v2 v2.2.2 // indirect
	github.com/pion/rtcp v1.2.21 // indirect
	github.com/pion/sctp v1.12.3 // indirect
	github.com/pion/sdp/v3 v3.0.20 // indirect
	github.com/pion/srtp/v3 v3.1.3 // indirect
	github.com/pion/stun/v4 v4.0.1 // indirect
	github.com/pion/transport/v5 v5.1.7 // indirect
	github.com/pion/turn/v5 v5.1.4 // indirect
	github.com/wlynxg/anet v0.0.5 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/time v0.14.0 // indirect
)

require (
	github.com/bluenviron/gortsplib/v5 v5.8.0
	github.com/bluenviron/mediacommon/v2 v2.11.0
	github.com/discoviking/fsm v0.0.0-20150126104936-f4a273feecca // indirect
	github.com/ghettovoice/gosip v0.0.0-20261219111846-a6de91233408 // indirect
	github.com/gobwas/httphead v0.1.0 // indirect
	github.com/gobwas/pool v0.2.1 // indirect
	github.com/gobwas/ws v1.1.0-rc.1 // indirect
	github.com/mattn/go-colorable v0.1.4 // indirect
	github.com/mattn/go-isatty v0.0.8 // indirect
	github.com/mgutz/ansi v0.0.0-20170206155736-9520e82c474b // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/rtp v1.10.6
	github.com/pion/webrtc/v4 v4.2.30
	github.com/satori/go.uuid v1.2.1-0.20181028125025-b2ce2384e17b // indirect
	github.com/sirupsen/logrus v1.8.3 // indirect
	github.com/tevino/abool v0.0.0-20170917061928-9b9efcf221b5 // indirect
	github.com/x-cray/logrus-prefixed-formatter v0.5.2 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/sys v0.51.0
	golang.org/x/term v0.49.0 // indirect
	golang.org/x/text v0.45.0 // indirect
)

replace github.com/mickeyzzc/gb28181-go => ./third_party/gb28181-go
