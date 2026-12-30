package api

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"testing"
	"time"

	"camera-hub/internal/media"
	"camera-hub/internal/model"
)

func TestHTTPPreviewAuthAndRelease(t *testing.T) {
	t.Setenv("CAMERA_HUB_EVENT_PASSWORD",testPassword+"-event")
	s,auth,_:=newTestServer(t)
	defer s.hub.Close()
	h:=adminHeader(t,auth)
	event,_,_,err:=auth.Login("event",testPassword+"-event")
	if err!=nil{t.Fatal("test event login failed")}
	var pool media.Pool
	defer pool.Close()
	stream,err:=pool.Open(t.Context(),"fixture",func(context.Context)(*media.Input,error){return syntheticInput(t),nil})
	if err!=nil{t.Fatal("synthetic input unavailable")}
	hits:=rejectRelay(t,s.hub)
	cfg:=model.DeviceConfig{ID:"fixture",Protocol:model.ProtocolRTSP,Enabled:true,RTSPURL:stream.LocalURL(),Capabilities:model.Capabilities{Audio:true}}
	if err=s.hub.AddDevice(withAdmin(t.Context(),"qa"),cfg);err!=nil{t.Fatal(err)}
	const path="/api/v1/devices/fixture/http-preview"
	for _,tc:=range []struct{auth,method,query string;code int}{
		{"","GET","",401},{"Bearer "+event,"GET","",403},{h,"POST","",405},{h,"GET","?profile=bad",400},
	}{
		if w:=doRequest(t,s,tc.method,path+tc.query,tc.auth,"");w.Code!=tc.code{t.Fatalf("access status %d, want %d",w.Code,tc.code)}
	}
	if stream.Readers()!=0{t.Fatal("unauthorized preview opened upstream")}
	server:=httptest.NewServer(s.Handler())
	defer server.Close()
	ctx,cancel:=context.WithTimeout(t.Context(),18*time.Second)
	defer cancel()
	s.httpViewers.Store(8) // An active ninth viewer must not be refused.
	req,err:=http.NewRequestWithContext(ctx,"GET",server.URL+path+"?profile=main",nil)
	if err!=nil{t.Fatal(err)}
	req.Header.Set("Authorization",h)
	resp,err:=server.Client().Do(req)
	if err!=nil{t.Fatal("preview failed")}
	defer resp.Body.Close()
	if resp.StatusCode!=200||resp.Header.Get("X-Accel-Buffering")!="no"||!regexp.MustCompile(`^avc1\.[A-F0-9]{6},mp4a\.40\.2$`).MatchString(resp.Header.Get("X-Camera-Hub-Codecs")) {
		t.Fatalf("wrong headers HTTP %d",resp.StatusCode)
	}
	buf:=make([]byte,65536)
	if _,err=io.ReadFull(resp.Body,buf);err!=nil||!bytes.Contains(buf,[]byte("moof")) ||hits.Load()!=0{t.Fatal("missing native media fragments")}
	if err=auth.Logout(h);err!=nil{t.Fatal(err)}
	if _,err=io.Copy(io.Discard,resp.Body);err!=nil||ctx.Err()!=nil{t.Fatal("stream not released upon sign-out")}
	if s.httpViewers.Load()!=8 {t.Fatal("viewer not released")}
}
