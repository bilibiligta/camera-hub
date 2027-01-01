package gb28181

import (
	"strings"
	"testing"
)

// Exercise actual loopback serialization, not the builder's in-memory params.
// RFC 3581 §§3,5: request rport has no value, not even an empty "=".
func TestAlarmSubscribeWireHeaders(t *testing.T) {
	for _, transport := range []string{"udp4", "tcp4"} {
		t.Run(transport, func(t *testing.T) {
			cam := loopback(t, transport)
			cam.register()
			req := cam.wait("SUBSCRIBE", "<CmdType>Alarm</CmdType>")
			var count int
			for _, param := range strings.Split(strings.ToLower(req.Via), ";")[1:] {
				key, value, hasValue := strings.Cut(strings.TrimSpace(param), "=")
				if key == "rport" {
					if hasValue && value == "" {
						t.Error("SUBSCRIBE serialized rport= instead of bare rport")
					} else if hasValue {
						t.Error("SUBSCRIBE request has a valued rport parameter")
					}
					count++
				}
			}
			if count != 1 || !strings.Contains(req.Via, ";branch=z9hG4bK") {
				t.Error("SUBSCRIBE request lost Via routing parameters")
			}
			if req.UserAgent != sipConfig(cam.svc.cfg).EffectiveUserAgent() {
				t.Error("SUBSCRIBE User-Agent differs from the configured platform identity")
			}
		})
	}
}
