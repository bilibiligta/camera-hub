package api

import (
	"camera-hub/internal/control"
	"camera-hub/internal/model"
	"encoding/binary"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSpeechValidation(t *testing.T) {
	s := &Server{}
	s.speaking.Store(true)
	for _, tc := range []struct {
		body  string
		admin bool
		code  int
	}{
		{`{"text":"hello","voice":"cmn"}`, false, 401},
		{`{"text":" ","voice":"cmn"}`, true, 400},
		{`{"text":"hello","voice":"other"}`, true, 400},
		{`{"text":"` + strings.Repeat("你", 201) + `","voice":"cmn"}`, true, 400},
		{`{"text":"你好","voice":"cmn"}`, true, 429},
	} {
		r := httptest.NewRequest("POST", "/api/v1/broadcast/speech", strings.NewReader(tc.body))
		if tc.admin {
			r = r.WithContext(control.WithAuthenticatedSession(r.Context(), "operator", model.RoleAdmin, "test"))
		}
		w := httptest.NewRecorder()
		s.handleSpeech(w, r)
		if w.Code != tc.code || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d expected %d", w.Code, tc.code)
		}
	}
}
func TestSpeechWaveLengths(t *testing.T) {
	wave := make([]byte, 1024)
	copy(wave, "RIFF")
	copy(wave[8:], "WAVEfmt ")
	copy(wave[36:], "data")
	if _, err := finishWave(wave[:44]); err == nil {
		t.Fatal("empty audio accepted")
	}
	out, err := finishWave(wave)
	if err != nil || binary.LittleEndian.Uint32(out[4:]) != 1016 || binary.LittleEndian.Uint32(out[40:]) != 980 {
		t.Fatal("wrong RIFF lengths")
	}
}
