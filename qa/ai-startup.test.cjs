'use strict'
const {test} = require('node:test')
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const {spawnSync} = require('node:child_process')

const root = path.resolve(__dirname, '..')
const bash = process.platform === 'win32'
  ? path.join(process.env.ProgramFiles, 'Git', 'bin', 'bash.exe') : 'bash'
const script = fs.readFileSync(path.join(root, 'camera_hub/run.sh'), 'utf8').replace(/\r\n/g, '\n')
const branch = script.slice(script.indexOf('unset CAMERA_HUB_VISION_SOCKET'), script.indexOf('echo "Starting camera-hub core'))
assert.ok(branch.includes('apk add --no-cache') && branch.includes('ai_status ready'))

// Execute the add-on branch with no host package manager, models or credentials.
// A marker file stands in for the UNIX socket on Git Bash.
function run(t, scenario) {
  const tools = path.join(root, '.tools')
  fs.mkdirSync(tools, {recursive:true})
  assert.ok(fs.lstatSync(tools).isDirectory())
  const dir = fs.mkdtempSync(path.join(tools, 'test-ai-init-'))
  t.after(() => fs.rmSync(dir, {recursive:true, force:true}))
  const fixture = branch.replaceAll('/run/camera-hub-ai.', './camera-hub-ai.')
    .replaceAll('/share/camera-hub/models', './models')
    .replaceAll('/opt/camera-hub/vision/worker.py', './worker.py')
    .replaceAll('[ -S ', '[ -f ').replaceAll('[ ! -S ', '[ ! -f ')
  const runner = `
set -euo pipefail
umask 077
scenario=$1
read_option() { if [ "$scenario" = disabled ]; then echo false; else echo true; fi; }
warn() { echo "$*" >&2; }
chown() { [ "$scenario" != directory_failed ]; }
sleep() { if [ "$1" = 1 ]; then command sleep 0.05; else echo "delay $1"; fi; }
mkdir models
touch models/face_detection_yunet_2023mar.onnx models/face_recognition_sface_2021dec_int8.onnx
if [ "$scenario" != no_cry ]; then touch models/baby_cry.onnx; fi
if [ "$scenario" != denied ]; then touch worker.py; fi
CONF_DIR=.
RUNAS=(as_user)
as_user() {
  [[ "$1 $2" == 'env -i' && "$(umask)" == 0077 ]] || return 97
  if [[ "$*" != *' python3 '* ]]; then command "$@"; return; fi
  echo sensitive-marker >&2
  if [[ "$*" == *'import cv2'* ]]; then
    [[ "$scenario" != import_failed && ( "$scenario" != retry && "$scenario" != offline || -f installed ) ]]
    return
  fi
  if [[ "$*" == *'worker.py cry' ]]; then
    [[ "$scenario" != cry_failed ]] || return 1
    : > "$CAMERA_HUB_CRY_SOCKET"
  else
    [[ "$scenario" != worker_failed ]] || return 1
    : > "$CAMERA_HUB_VISION_SOCKET"
  fi
  for ((n=0;n<160;n++)); do
    case "$(<"$ai_dir/startup")" in ready|worker_failed|cry_failed) return;; esac
    command sleep 0.05
  done
  return 98
}
env() {
  [[ "$*" == '-i PATH='*' apk add --no-cache '* && "$(umask)" == 0022 ]] || return 99
  echo sensitive-marker >&2
  echo attempt >> attempts
  [[ "$scenario" != offline && $(wc -l < attempts) -gt 1 || "$scenario" = import_failed ]] || return 1
  touch installed
}
${fixture}
wait
if [ -f attempts ]; then echo "attempts $(wc -l < attempts)"; fi
if [ "$scenario" = disabled ] || [ "$scenario" = directory_failed ]; then
  test -z "\${CAMERA_HUB_VISION_SOCKET:-}"
else
  cat "$ai_dir/startup"
fi
`
  const res = spawnSync(bash, ['--noprofile','--norc','-s','--',scenario],
    {cwd:dir, input:runner, encoding:'utf8', timeout:20000, windowsHide:true})
  assert.equal(res.status, 0, res.stderr || res.error?.message)
  assert.doesNotMatch(res.stderr + res.stdout, /sensitive-marker/)
  return res.stdout.trim().replace(/\r/g,'')
}

for (const [scenario, expected] of Object.entries({
  disabled:'', directory_failed:'', ready:'ready', no_cry:'ready', denied:'permission_failed',
  retry:'delay 15\nattempts 2\nready',
  offline:'delay 15\ndelay 60\nattempts 3\ndependency_failed',
  import_failed:'attempts 1\ndependency_failed',
  worker_failed:'worker_failed', cry_failed:'cry_failed',
})) {
  test('HAOS optional AI startup: ' + scenario, t => assert.equal(run(t, scenario), expected))
}
