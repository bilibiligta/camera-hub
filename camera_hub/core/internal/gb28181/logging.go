package gb28181

import (
	"context"
	"log"
	"log/slog"
	"strings"
	"sync"
)

// gb28181-go 的注册、设备详情和媒体接收器直接使用全局 slog。
// gosip 的调试消息还可能包含整段 SIP 报文。依赖没有提供日志注入接口，
// 因此在创建 SIP 监听前过滤整个协议栈，保留应用自己的日志。
type protocolLogFilter struct{ slog.Handler }

func (h protocolLogFilter) WithAttrs(attrs []slog.Attr) slog.Handler {
	for _, a := range attrs {
		if a.Key == "component" && (a.Value.String() == "gb28181_sip" || a.Value.String() == "gb28181-platform") {
			return slog.DiscardHandler
		}
	}
	return protocolLogFilter{h.Handler.WithAttrs(attrs)}
}

func (h protocolLogFilter) WithGroup(name string) slog.Handler {
	return protocolLogFilter{h.Handler.WithGroup(name)}
}

func (h protocolLogFilter) Handle(ctx context.Context, rec slog.Record) error {
	if strings.HasPrefix(rec.Message, "gb28181:") {
		return nil
	}
	if src := rec.Source(); src != nil && (strings.HasPrefix(src.Function, "github.com/mickeyzzc/gb28181-go/") ||
		strings.HasPrefix(src.Function, "github.com/ghettovoice/gosip")) {
		return nil
	}
	return h.Handler.Handle(ctx, rec)
}

var (
	initialLogger = slog.Default()
	logFilterMu   sync.Mutex
)

func filterProtocolLogs() {
	logFilterMu.Lock()
	defer logFilterMu.Unlock()
	l := slog.Default()
	if _, ok := l.Handler().(protocolLogFilter); ok {
		return
	}
	writer, flags := log.Writer(), log.Flags()
	next := l.Handler()
	if l == initialLogger {
		// 原始 slog 默认处理器会回调标准 log，直接包装会与 SetDefault
		// 安装的 log → slog 重定向形成递归。
		next = slog.NewTextHandler(writer, nil)
	}
	slog.SetDefault(slog.New(protocolLogFilter{next}))
	log.SetOutput(writer)
	log.SetFlags(flags)
}
