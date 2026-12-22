package algorithm

import (
	"bytes"
	"camera-hub/internal/model"
	"context"
	"encoding/binary"
	"io"
	"net"
	"path/filepath"
	"testing"
)

func TestCryWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c")
	l, err := net.Listen("unix", path)
	if err != nil {
		t.Skip("no unix sockets", err)
	}
	defer l.Close()
	t.Setenv("CAMERA_HUB_CRY_SOCKET", path)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		if _, err = io.ReadFull(c, make([]byte, 31200)); err == nil {
			binary.Write(c, binary.LittleEndian, float32(.9))
		}
	}()
	events := make(chan model.Event, 1)
	err = analyze(context.Background(), bytes.NewReader(make([]byte, 31200)), "test", model.AlgorithmConfig{Model: "local-cry", Confidence: .7}, events, nil)
	if err != io.EOF || len(events) != 1 {
		t.Fatal(err, len(events))
	}
	e := <-events
	if e.Type != model.EventBabyCry || !e.Type.IsReminderOnly() || e.Data["detector"] != "local-cry" {
		t.Fatal("event classification")
	}
}

func TestCryAvailabilityFollowsListener(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cry")
	t.Setenv("CAMERA_HUB_CRY_SOCKET", path)
	if CryAvailable() {
		t.Fatal("absent socket was ready")
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Skip(err)
	}
	defer l.Close()
	l.SetUnlinkOnClose(false)
	if !CryAvailable() {
		t.Fatal("listener unavailable")
	}
	l.Close()
	if CryAvailable() {
		t.Fatal("stale socket was ready")
	}
}
