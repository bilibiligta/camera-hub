//go:build ignore

// 使用本地 go2rtc 模块依赖编译。由 offline-media.cjs 启动，仅读取环回地址上的合成音视频。
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/webrtc/v4"
)

func check(err error) {
	if err != nil {
		panic(err)
	}
}

func main() {
	var cfg webrtc.SettingEngine
	cfg.SetIncludeLoopbackCandidate(true)
	cfg.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	cfg.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	cfg.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(cfg)).NewPeerConnection(webrtc.Configuration{})
	check(err)
	defer pc.Close()
	tracks := make(chan string, 4)
	pc.OnTrack(func(track *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for i := 0; i < 5; i++ {
			if _, _, err := track.ReadRTP(); err != nil {
				return
			}
		}
		tracks <- track.Codec().MimeType
	})
	for _, kind := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeAudio} {
		_, err = pc.AddTransceiverFromKind(kind, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
		check(err)
	}
	done := webrtc.GatheringCompletePromise(pc)
	offer, err := pc.CreateOffer(nil)
	check(err)
	check(pc.SetLocalDescription(offer))
	<-done
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	token, err := io.ReadAll(os.Stdin)
	check(err)
	req, err := http.NewRequestWithContext(ctx, "POST", "http://127.0.0.1:"+os.Args[1]+"/api/v1/devices/synthetic-hub/webrtc", strings.NewReader(pc.LocalDescription().SDP))
	check(err)
	req.Header.Set("Authorization", "Bearer "+string(token))
	req.Header.Set("Content-Type", "application/sdp")
	started := time.Now()
	resp, err := http.DefaultClient.Do(req)
	check(err)
	b, err := io.ReadAll(resp.Body)
	check(err)
	resp.Body.Close()
	fmt.Printf("signal_ms=%d status=%d\n", time.Since(started).Milliseconds(), resp.StatusCode)
	if resp.StatusCode != 200 {
		panic(fmt.Sprintf("signal HTTP %d", resp.StatusCode))
	}
	check(pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: string(b)}))
	mediaCtx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	defer stop()
	for i := 0; i < 2; i++ {
		select {
		case codec := <-tracks:
			fmt.Println("received RTP:", codec, time.Since(started).Milliseconds())
		case <-mediaCtx.Done():
			panic("media timeout")
		}
	}
}
