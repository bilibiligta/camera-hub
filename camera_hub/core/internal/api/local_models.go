package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"camera-hub/internal/algorithm"
)

type localModel struct {
	Role      string `json:"role"`
	Name      string `json:"name"`
	Filename  string `json:"filename"`
	Source    string `json:"source,omitempty"`
	Detail    string `json:"detail"`
	Limit     int64  `json:"max_bytes"`
	Installed bool   `json:"installed"`
	Ready     bool   `json:"ready"`
	digest    string
}

// OpenCV Zoo 官方 Git LFS 对象摘要，YuNet (MIT)、SFace (Apache-2.0)。
// 下载由用户在浏览器中发起，核心不联网取模型。
const zoo = "https://github.com/opencv/opencv_zoo/tree/main/models/"

var localModels = [...]localModel{
	{Role: "yunet", Name: "人脸定位 · YuNet", Filename: "face_detection_yunet_2023mar.onnx", Source: zoo + "face_detection_yunet", Limit: 4 << 20, digest: "8f2383e4dd3cfbb4553ea8718107fc0423210dc964f9f4280604804ed2552fa4", Detail: "与 SFace 配套使用。"},
	{Role: "sface", Name: "人脸识别 · SFace", Filename: "face_recognition_sface_2021dec_int8.onnx", Source: zoo + "face_recognition_sface", Limit: 64 << 20, digest: "2b0e941e6f16cc048c20aee0c8e31f569118f65d702914540f7bfdc14048d78a", Detail: "需在模型目录的 faces 子目录放入本人授权的单人照片。"},
	{Role: "cover", Name: "婴儿面部遮挡", Filename: "baby_face_cover.onnx", Limit: 128 << 20, Detail: "RGB [1,3,224,224]，输出无遮挡、遮挡、证据不足三类概率。"},
	{Role: "cry", Name: "婴儿啼哭", Filename: "baby_cry.onnx", Limit: 128 << 20, Detail: "16 kHz 波形 [1,15600]，输出非啼哭、啼哭两类概率。"},
}
var modelUpload = make(chan struct{}, 1)

func (s *Server) handleLocalModels(w http.ResponseWriter, r *http.Request) {
	if err := requireAdmin(r); err != nil {
		handleError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	dir := os.Getenv("CAMERA_HUB_VISION_MODELS")
	var root *os.Root
	if filepath.IsAbs(dir) {
		if info, err := os.Lstat(dir); err == nil && info.IsDir() {
			root, _ = os.OpenRoot(dir)
			if root != nil {
				defer root.Close()
			}
		}
	}
	switch r.Method {
	case http.MethodGet:
		available := algorithm.VisionAvailable(r.Context())
		items := localModels
		for i := range items {
			m := &items[i]
			if root != nil {
				info, err := root.Lstat(m.Filename)
				if m.Role == "sface" && errors.Is(err, os.ErrNotExist) {
					const alt = "face_recognition_sface_2021dec.onnx"
					if altInfo, altErr := root.Lstat(alt); altErr == nil {
						info, err, m.Filename = altInfo, nil, alt
					}
				}
				m.Installed = err == nil && info.Mode().IsRegular() && info.Size() > 0 && info.Size() <= m.Limit
			}
			switch m.Role {
			case "yunet", "sface":
				m.Ready = available["local-face"]
			case "cover":
				m.Ready = available["local-baby-cover"]
			case "cry":
				m.Ready = algorithm.CryAvailable()
			}
		}
		writeJSON(w, 200, map[string]any{"enabled": root != nil, "items": items})
	case http.MethodPost:
		// Only authenticated imports may extend the normal small request deadline.
		controller := http.NewResponseController(w)
		deadline := time.Now().Add(3 * time.Minute)
		_ = controller.SetReadDeadline(deadline)
		_ = controller.SetWriteDeadline(deadline)
		if root == nil {
			writeError(w, 503, errors.New("未配置可访问的模型目录"))
			return
		}
		for _, m := range localModels {
			if m.Role == r.URL.Query().Get("role") {
				importModel(w, r, root, m)
				return
			}
		}
		writeError(w, 400, errors.New("未知模型类型"))
	default:
		writeError(w, 405, errors.New("仅支持 GET、POST"))
	}
}

func importModel(w http.ResponseWriter, r *http.Request, root *os.Root, m localModel) {
	if r.Header.Get("Content-Type") != "application/octet-stream" {
		writeError(w, 415, errors.New("请上传二进制模型文件"))
		return
	}
	if r.ContentLength > m.Limit {
		writeError(w, 413, errors.New("模型文件过大"))
		return
	}
	select {
	case modelUpload <- struct{}{}:
		defer func() { <-modelUpload }()
	default:
		writeError(w, 409, errors.New("已有模型正在导入"))
		return
	}
	conflict := errors.New("已有同类文件，请在主机核对，导入不会覆盖")
	if _, err := root.Lstat(m.Filename); !errors.Is(err, os.ErrNotExist) {
		writeError(w, 409, conflict)
		return
	}
	if m.Role == "sface" {
		if _, err := root.Lstat("face_recognition_sface_2021dec.onnx"); !errors.Is(err, os.ErrNotExist) {
			writeError(w, 409, conflict)
			return
		}
	}
	failed := errors.New("无法保存模型，请检查模型目录权限、剩余空间与硬链接支持")
	stage := ".import-" + rand.Text()
	if err := root.Mkdir(stage, 0700); err != nil {
		writeError(w, 500, failed)
		return
	}
	defer root.Remove(stage)
	tmp := filepath.Join(stage, m.Filename)
	file, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		writeError(w, 500, failed)
		return
	}
	defer root.Remove(tmp)
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), http.MaxBytesReader(w, r.Body, m.Limit))
	closeErr := file.Close()
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		writeError(w, 413, errors.New("模型文件过大"))
		return
	}
	if err != nil || closeErr != nil {
		writeError(w, 500, failed)
		return
	}
	if n == 0 {
		writeError(w, 400, errors.New("模型文件为空"))
		return
	}
	if m.digest != "" {
		if hex.EncodeToString(hash.Sum(nil)) != m.digest {
			writeError(w, 422, errors.New("与指定的 OpenCV 官方模型不一致，请下载对应版本的 ONNX 文件"))
			return
		}
	} else if err := checkBabyModel(r.Context(), filepath.Join(root.Name(), stage), m.Role); err != nil {
		writeError(w, 422, err)
		return
	}
	if r.Context().Err() != nil {
		return
	}
	if err := root.Link(tmp, m.Filename); err != nil {
		if errors.Is(err, os.ErrExist) {
			writeError(w, 409, conflict)
		} else {
			writeError(w, 500, failed)
		}
		return
	}
	writeJSON(w, 201, map[string]bool{"installed": true, "restart_required": true})
}

// 复用工作进程的模型加载及零输入测试，独立限时进程不继承设备或服务凭据。
func checkBabyModel(ctx context.Context, dir, role string) error {
	worker := os.Getenv("CAMERA_HUB_VISION_WORKER")
	if worker == "" {
		worker = "/opt/camera-hub/vision/worker.py"
	}
	unavailable := errors.New("本机未安装模型校验环境，请先启用本地 AI 并重启")
	if info, err := os.Stat(worker); err != nil || !info.Mode().IsRegular() || !filepath.IsAbs(worker) {
		return unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	const check = `import sys,runpy,pathlib
try:
    worker=runpy.run_path(sys.argv[1])
except ImportError:
    sys.exit(2)
worker[{"cry":"Cry","cover":"BabyCover"}[sys.argv[2]]](pathlib.Path.cwd())`
	cmd := exec.CommandContext(ctx, "python3", "-I", "-B", "-c", check, worker, role)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot")}
	if err := cmd.Run(); err != nil {
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() == 2 {
			return unavailable
		}
		return errors.New("ONNX 模型不兼容或试运行失败，请检查输入输出与 OpenCV 支持情况")
	}
	return nil
}
