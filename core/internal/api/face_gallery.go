package api

import (
	"bytes"
	"camera-hub/internal/diagnostics"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

var faceName = regexp.MustCompile(`^[\p{Han}a-zA-Z0-9 _-]{1,32}$`)
var faceID = regexp.MustCompile(`^[a-f0-9]{32}$`)
var faceWrites = make(chan struct{}, 1)

type galleryEntry struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type galleryState struct {
	Models  map[string]bool `json:"models"`
	Entries []galleryEntry  `json:"entries"`
	Ready   bool            `json:"ready"`
	Failure string          `json:"failure,omitempty"`
}

func (s *Server) handleFaceGallery(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	var photo []byte
	var value string
	bad := func() {
		writeError(w, 400, errors.New("请检查名称和照片，仅支持 8 MiB 以内的单人 JPEG 或 PNG"))
	}
	if r.Method != "GET" {
		select {
		case faceWrites <- struct{}{}:
			defer func() { <-faceWrites }()
		default:
			writeError(w, 409, errors.New("人脸库正在更新，请稍后重试"))
			return
		}
	}
	switch r.Method {
	case "GET":
	case "POST":
		r.Body = http.MaxBytesReader(w, r.Body, (8<<20)+(32<<10))
		if r.ParseMultipartForm(9<<20) != nil {
			bad()
			return
		}
		defer r.MultipartForm.RemoveAll()
		value = strings.TrimSpace(r.PostForm.Get("name"))
		file, _, err := r.FormFile("photo")
		if err != nil {
			bad()
			return
		}
		defer file.Close()
		photo, err = io.ReadAll(file)
		if err != nil || len(photo) > 8<<20 || !faceName.MatchString(value) {
			bad()
			return
		}
		cfg, kind, err := image.DecodeConfig(bytes.NewReader(photo))
		if err != nil || (kind != "jpeg" && kind != "png") || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8388608/cfg.Height {
			bad()
			return
		}
	case "DELETE":
		value = r.URL.Query().Get("id")
		if !faceID.MatchString(value) {
			bad()
			return
		}
	default:
		w.WriteHeader(405)
		return
	}
	unavailable := func() {
		writeError(w, 503, errors.New("本地模型服务未就绪，请启用本地 AI 并检查工作进程版本"))
	}
	path := os.Getenv("CAMERA_HUB_VISION_SOCKET")
	if path == "" {
		unavailable()
		return
	}
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(r.Context(), "unix", path)
	if err != nil {
		unavailable()
		return
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	header, _ := json.Marshal([]any{r.Method, value, len(photo)})
	var frame bytes.Buffer
	frame.WriteString("CHG1!")
	_ = binary.Write(&frame, binary.BigEndian, uint32(len(header)))
	frame.Write(header)
	frame.Write(photo)
	if _, err = frame.WriteTo(conn); err != nil {
		unavailable()
		return
	}
	var out galleryState
	if json.NewDecoder(io.LimitReader(conn, 32768)).Decode(&out) != nil {
		unavailable()
		return
	}
	if out.Failure != "" {
		msg := map[string]string{"full": "已达到 32 张登记上限", "photo": "请上传恰好有一张清晰正脸的照片", "model": "请先安装 YuNet 和 SFace 模型", "missing": "登记项不存在", "storage": "人脸库无法安全读写，请检查存储权限"}[out.Failure]
		if msg == "" {
			unavailable()
			return
		}
		writeError(w, 422, errors.New(msg))
		return
	}
	if r.Method == "POST" {
		diagnostics.RecordAction(diagnostics.ActionEnrollFace)
	} else if r.Method == "DELETE" {
		diagnostics.RecordAction(diagnostics.ActionDeleteFace)
	}
	writeJSON(w, 200, out)
}
