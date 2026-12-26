#!/bin/sh
# Run from a checkout on the NAS. Never print the expanded Compose configuration.
set -eu
cd "$(dirname "$0")"
action=${1:-check}
profile=${2:-ai}
case "$action" in check|up|verify) ;; *) echo '用法 sh fnos.sh check|up|verify base|native|ai|intel|vision|full' >&2; exit 2;; esac
set -- -f docker-compose.yml
case "$profile" in
  base) ;;
  native) set -- "$@" -f compose.native.yml ;;
  ai|intel|full) set -- "$@" -f compose.ai.yml ;;
  vision) ;;
  *) echo '请选择 base、native、ai、intel、vision 或 full' >&2; exit 2 ;;
esac
case "$profile" in vision|full) set -- "$@" -f compose.vision.yml ;; esac
if [ "$profile" = intel ]; then
  render=/dev/dri/renderD128
  [ -c "$render" ] || { echo '未发现 Intel 渲染设备，请改用 ai 模式' >&2; exit 1; }
  RENDER_GID=$(stat -c %g "$render")
  export RENDER_GID
  set -- "$@" -f compose.intel.yml
fi
docker compose version >/dev/null
docker compose "$@" config -q
case "$action" in
  check) echo 'Compose 配置检查通过，尚未启动容器' ;;
  up) docker compose "$@" up -d --build ;;
  verify)
    docker compose "$@" exec -T camera-hub sh -ec 'test -w /app/config && test -w /data/recordings && test -w /data/broadcast-media'
    if [ "$profile" != native ]; then
      docker compose "$@" exec -T go2rtc wget -q -O /dev/null -T 3 http://127.0.0.1:1984/api/streams
    fi
    if [ "$profile" != base ] && [ "$profile" != vision ] && [ "$profile" != native ]; then
      docker compose "$@" exec -T camera-hub test -S /ipc/cry.sock
      docker compose "$@" exec -T camera-ai python -B /health.py
    fi
    if [ "$profile" = vision ] || [ "$profile" = full ]; then
      docker compose "$@" exec -T camera-hub test -S /vision/vision.sock
      docker compose "$@" exec -T camera-vision python3 -B /worker.py health
    fi
    if [ "$profile" = intel ]; then
      docker compose "$@" exec -T camera-hub ffmpeg -nostdin -loglevel error -vaapi_device /dev/dri/renderD128 -f lavfi -i color=size=320x240:rate=1 -vf format=nv12,hwupload -frames:v 1 -c:v h264_vaapi -f null -
      docker compose "$@" exec -T go2rtc ffmpeg -nostdin -loglevel error -vaapi_device /dev/dri/renderD128 -f lavfi -i color=size=320x240:rate=1 -vf format=nv12,hwupload -frames:v 1 -c:v h264_vaapi -f null -
    fi
    echo '所选部署模式自检通过' ;;
esac
