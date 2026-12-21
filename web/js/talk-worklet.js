// AudioWorklet 在浏览器本地将单声道麦克风转换为 8 kHz G.711 A-law。
// 对积分窗口求均值，保留跨块的小数部分，兼容 44.1/48 kHz 输入。
function alaw(sample) {
  var x = Math.max(-32768, Math.min(32767, Math.round(sample * 32768)));
  var mask = x < 0 ? 0x55 : 0xd5;
  if (x < 0) x = -x - 1;
  var exponent = Math.max(0, 24 - Math.clz32(x));
  return ((exponent << 4) | ((x >> Math.max(4, exponent + 3)) & 15)) ^ mask;
}

class CameraTalkProcessor extends AudioWorkletProcessor {
  constructor() {
    super();
    this.width = sampleRate / 8000;
    this.left = this.width;
    this.sum = 0;
    this.frame = new Uint8Array(320);
    this.offset = 0;
  }
  process(inputs) {
    var channel = inputs[0] && inputs[0][0];
    if (!channel) return true;
    for (var x of channel) {
      var weight = 1;
      while (weight > 0) {
        var part = Math.min(weight, this.left);
        this.sum += x * part;
        weight -= part;
        this.left -= part;
        if (this.left < 1e-8) {
          this.frame[this.offset++] = alaw(this.sum / this.width);
          this.sum = 0;
          this.left = this.width;
          if (this.offset === this.frame.length) {
            this.port.postMessage(this.frame, [this.frame.buffer]);
            this.frame = new Uint8Array(320);
            this.offset = 0;
          }
        }
      }
    }
    return true;
  }
}
registerProcessor('camera-talk', CameraTalkProcessor);
