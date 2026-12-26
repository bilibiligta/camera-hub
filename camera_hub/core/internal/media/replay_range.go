package media

import (
	"errors"
	"strings"
	"time"

	"github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/headers"
	"github.com/bluenviron/gortsplib/v5/pkg/liberrors"
)

var (
	ErrReplayUnsupported = errors.New("设备不支持按指定时间回放")
	ErrReplayRange       = errors.New("指定时间无可回放的录像")
)

// ONVIF Streaming §6.4–6.5. gortsplib handles RTSP framing, authentication and UTC ranges.
func configureReplay(client *gortsplib.Client, start time.Time) *headers.Range {
	if start.IsZero() {
		return nil
	}
	start = start.UTC()
	client.OnRequest = func(req *base.Request) {
		if req.Method == base.Setup || req.Method == base.Play {
			req.Header["Require"] = base.HeaderValue{"onvif-replay"}
		}
		// v5.8.0 RangeUTC marshals whole seconds only.
		if req.Method == base.Play && start.Nanosecond() != 0 {
			req.Header["Range"] = base.HeaderValue{start.Format("clock=20060102T150405.999999999Z-")}
		}
	}
	return &headers.Range{Value: &headers.RangeUTC{Start: start}}
}

func replayError(err error) error {
	var status liberrors.ErrClientBadStatusCode
	if errors.As(err, &status) {
		switch status.Code {
		case base.StatusOptionNotSupported, base.StatusNotImplemented, base.StatusHeaderFieldNotValidForResource:
			return ErrReplayUnsupported
		case base.StatusInvalidRange:
			return ErrReplayRange
		}
	}
	return ErrSource
}

func playRTSP(c *gortsplib.Client, replay *headers.Range) error {
	res, err := c.Play(replay)
	if replay == nil {
		if err != nil {
			return ErrSource
		}
		return nil
	}
	if err != nil {
		return replayError(err)
	}
	// A device may omit Range, or adjust UTC to a keyframe. Never accept explicit relative playback.
	if values := res.Header["Range"]; len(values) > 0 && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(values[0])), "clock=") {
		return ErrReplayUnsupported
	}
	return nil
}
