// camera-hub 核心模块。
// 基础能力只用 Go 标准库；GB28181 平台端（SIP UAS）是唯一显式引入的第三方依赖，
// 由用户确认选用 github.com/mickeyzzc/gb28181-go v0.16.2（该库要求 Go 1.26）。
module camera-hub

go 1.26

toolchain go1.26.6

require github.com/mickeyzzc/gb28181-go v0.16.2

require (
	github.com/discoviking/fsm v0.0.0-20150126104936-f4a273feecca // indirect
	github.com/ghettovoice/gosip v0.0.0-20260919124345-798b72cc95a2 // indirect
	github.com/gobwas/httphead v0.1.0 // indirect
	github.com/gobwas/pool v0.2.1 // indirect
	github.com/gobwas/ws v1.1.0-rc.1 // indirect
	github.com/mattn/go-colorable v0.1.4 // indirect
	github.com/mattn/go-isatty v0.0.8 // indirect
	github.com/mgutz/ansi v0.0.0-20170206155736-9520e82c474b // indirect
	github.com/pion/randutil v0.1.0 // indirect
	github.com/pion/rtp v1.10.2 // indirect
	github.com/satori/go.uuid v1.2.1-0.20181028125025-b2ce2384e17b // indirect
	github.com/sirupsen/logrus v1.8.3 // indirect
	github.com/tevino/abool v0.0.0-20170917061928-9b9efcf221b5 // indirect
	github.com/x-cray/logrus-prefixed-formatter v0.5.2 // indirect
	golang.org/x/crypto v0.54.0 // indirect
	golang.org/x/sys v0.47.0 // indirect
	golang.org/x/term v0.45.0 // indirect
	golang.org/x/text v0.41.0 // indirect
)

replace github.com/mickeyzzc/gb28181-go => ./third_party/gb28181-go
