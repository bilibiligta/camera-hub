/* 只在人工按压期间采集音频。用户松手时同步停止媒体轨，晚到的授权不得恢复采集。 */
(function (global) {
  'use strict';
  var CH = global.CH = global.CH || {};
  // 同一设备的停止接口按设备 ID 生效，必须等旧请求完成才能再次连接。
  var stopping = new Map();

  function open(id, volume, failure, mode) {
    var closed = false, started = false, requested = false;
    var context, mic, processor, gain, starting, sending = false;
    var abort = new AbortController();
    var queue = [];

    async function stopDevice() {
      try {
        var res = await CH.api.talk(id, 'stop');
        if (res.ok) return;
      } catch (_) {}
      CH.ui.toast('本机已停止采集，请检查设备端对讲状态', 'warn');
    }

    function close() {
      if (closed) return;
      closed = true;
      abort.abort();
      queue.length = 0;
      if (mic) mic.getTracks().forEach(function (track) { track.onended = null; track.stop(); });
      if (processor) {
        processor.port.onmessage = null;
        processor.onprocessorerror = null;
        processor.disconnect();
      }
      if (context) context.close().catch(function () {});
      if (requested) {
        var done = Promise.allSettled([starting, stopDevice()]);
        stopping.set(id, done);
        done.then(function () {
          if (stopping.get(id) === done) stopping.delete(id);
        });
      }
    }

    async function send() {
      if (sending || closed || !started) return;
      sending = true;
      try {
        while (queue.length && !closed) {
          var packet = new Uint8Array(320 * queue.length);
          queue.splice(0).forEach(function (f, i) { packet.set(f, i * 320); });
          await CH.api.sendAudio(id, packet, abort.signal);
        }
      } catch (_) {
        if (!closed) { close(); failure('音频发送失败，已停止对讲'); }
      } finally { sending = false; }
    }

    function start() {
      if (closed) return Promise.resolve(false);
      if (!starting) starting = connect().catch(function (err) {
        if (closed) return false;
        close();
        throw err;
      });
      return starting;
    }

    async function connect() {
      if (CH.api.isDemo()) return true;
      if (!global.isSecureContext) throw new Error('当前页面不安全。请用受信任的 HTTPS 地址打开，远程电脑上的 localhost 指向电脑本身。');
      var policy = document.permissionsPolicy || document.featurePolicy;
      if (policy && policy.allowsFeature && !policy.allowsFeature('microphone')) throw new Error('嵌入页未获麦克风权限，请在新标签页打开 Camera Hub 的 HTTPS 地址');
      if (!navigator.mediaDevices || !navigator.mediaDevices.getUserMedia) throw new Error('浏览器未提供麦克风接口，请检查系统隐私设置');
      if (!global.AudioWorkletNode || !global.AudioContext) throw new Error('浏览器不支持音频处理，请使用支持 AudioWorklet 的浏览器');
      context = new AudioContext();
      await context.resume();
      if (closed) return false;
      try { await context.audioWorklet.addModule(new URL('js/talk-worklet.js', document.baseURI)); }
      catch (_) { throw new Error('麦克风处理模块加载失败，请检查反向代理的静态资源路径'); }
      if (closed) return false;
      while (stopping.has(id)) {
        await stopping.get(id);
        if (closed) return false;
      }
      try { mic = await navigator.mediaDevices.getUserMedia({
        audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true }, video: false
      }); } catch (err) {
        var reasons = { NotAllowedError: '麦克风权限被拒绝，请检查网站和操作系统的麦克风权限', NotFoundError: '未找到麦克风，请连接音频输入设备', NotReadableError: '无法读取麦克风，请检查设备占用或驱动', SecurityError: '当前页面的安全策略禁止麦克风' };
        if (Object.hasOwn(reasons, err.name)) throw new Error(reasons[err.name]);
        throw err;
      }
      if (closed) { mic.getTracks().forEach(function (t) { t.stop(); }); return false; }
      mic.getAudioTracks()[0].onended = function () {
        if (!closed) { close(); failure('麦克风已断开'); }
      };
      gain = context.createGain();
      setVolume(volume);
      processor = new AudioWorkletNode(context, 'camera-talk', {numberOfInputs: 1, numberOfOutputs: 0});
      processor.onprocessorerror = function () {
        if (!closed) { close(); failure('麦克风音频处理已中断'); }
      };
      processor.port.onmessage = function (event) {
        if (!started || closed) return;
        // 只保留最近 200 ms，网络变慢时不回放旧语音。
        if (queue.length >= 5) queue.shift();
        queue.push(event.data);
        send();
      };
      requested = true;
      var res = await CH.api.talk(id, 'start', mode);
      if (closed) {
        if (res.ok) await stopDevice();
        return false;
      }
      if (!res.ok) {
        // 明确拒绝时不打断已存在的会话。网络超时则仍尝试释放设备。
        requested = res.status === 0;
        throw new Error(res.error || '设备未接受对讲');
      }
      started = true;
      context.createMediaStreamSource(mic).connect(gain).connect(processor);
      return true;
    }
    function setVolume(value) {
      if (closed || !Number.isFinite(value)) return;
      volume = Math.max(0, Math.min(100, value));
      if (gain) gain.gain.value = volume / 100;
    }
    return { start: start, close: close, setVolume: setVolume };
  }
  CH.Talk = { open: open };
})(window);
