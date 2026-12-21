package api

import (
	"camera-hub/internal/gb28181"
	"camera-hub/internal/model"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"sync"
)

type gbPreferences struct {
	mu                sync.Mutex
	path              string
	base, next        model.GB28181Config
	override, pending bool
}
type gbForm struct {
	Enabled                                    bool
	ServerID, Realm, MediaTransport, PortRange string
	Port                                       int
	AutoPlayOnRegister                         bool
}

func gbView(c model.GB28181Config) gbForm {
	_, p, _ := net.SplitHostPort(c.SIPListen)
	port, _ := strconv.Atoi(p)
	return gbForm{c.Enabled, c.ServerID, c.Realm, c.MediaTransport, c.PortRange, port, c.AutoPlayOnRegister}
}
func (f gbForm) apply(c model.GB28181Config) (model.GB28181Config, error) {
	if !f.Enabled {
		c.Enabled = false
		return c, nil
	}
	host, _, err := net.SplitHostPort(c.SIPListen)
	if err != nil || f.Port < 1024 || f.Port > 65535 || !regexp.MustCompile("^[0-9]{20}$").MatchString(f.ServerID) || !regexp.MustCompile("^[0-9]{10}$").MatchString(f.Realm) {
		return c, errors.New("请检查 SIP 端口、20 位平台编号和 10 位域")
	}
	var lo, hi int
	parts := regexp.MustCompile("^([0-9]{1,5})-([0-9]{1,5})$").FindStringSubmatch(f.PortRange)
	if parts != nil {
		lo, _ = strconv.Atoi(parts[1])
		hi, _ = strconv.Atoi(parts[2])
	}
	if lo < 1024 || hi < lo || hi > 65535 || hi-lo > 4095 || lo <= f.Port && f.Port <= hi {
		return c, errors.New("RTP 范围应为 1024–65535 内的连续端口，最多 4096 个，不能包含 SIP 端口")
	}
	c.SIPListen = net.JoinHostPort(host, strconv.Itoa(f.Port))
	c.Enabled, c.ServerID, c.Realm, c.PortRange, c.MediaTransport, c.AutoPlayOnRegister = f.Enabled, f.ServerID, f.Realm, f.PortRange, f.MediaTransport, f.AutoPlayOnRegister
	c.StrictAuth = true
	return c, gb28181.CheckServerSettings(c)
}
func (s *Server) LoadGBPreferences(path string, base model.GB28181Config) (model.GB28181Config, error) {
	p := &gbPreferences{path: path, base: base, next: base}
	s.gbPrefs = p
	b, err := os.ReadFile(path)
	if info, e := os.Stat(path); runtime.GOOS != "windows" && e == nil && info.Mode().Perm()&0077 != 0 {
		return base, errors.New("国标配置权限不安全，请修复文件权限")
	}
	if os.IsNotExist(err) {
		return base, nil
	}
	p.override = true
	var f gbForm
	if err == nil {
		err = json.Unmarshal(b, &f)
	}
	if err == nil {
		p.next, err = f.apply(base)
	}
	if err != nil {
		p.next = base
		p.next.Enabled = false
	}
	return p.next, err
}
func storeGB(path string, f gbForm) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".gb-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err = file.Chmod(0600); err != nil {
		return err
	}
	err = json.NewEncoder(file).Encode(f)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	return os.Chmod(path, 0600)
}
func (s *Server) gbConfig(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	p := s.gbPrefs
	if p == nil {
		handleError(w, model.ErrNotFound)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch r.Method {
	case "GET":
	case "DELETE":
		if err := os.Remove(p.path); err != nil && !os.IsNotExist(err) {
			writeError(w, 500, errors.New("恢复失败"))
			return
		}
		p.next, p.override, p.pending = p.base, false, true
	case "PUT":
		var f gbForm
		if decodeJSON(r, &f) != nil {
			writeError(w, 400, errors.New("配置格式有误"))
			return
		}
		next, err := f.apply(p.base)
		if err != nil {
			writeError(w, 400, err)
			return
		}
		if storeGB(p.path, f) != nil {
			writeError(w, 500, errors.New("保存失败，请检查配置目录权限"))
			return
		}
		if err := os.Chmod(p.path, 0600); err != nil {
			writeError(w, 500, errors.New("限制配置文件权限失败"))
			return
		}
		p.next, p.override, p.pending = next, true, true
	default:
		writeError(w, 405, model.ErrUnsupported)
		return
	}
	writeJSON(w, 200, map[string]any{"form": gbView(p.next), "override": p.override, "pending": p.pending, "running": s.gb28181 != nil, "has_key": p.base.Password != ""})
}
