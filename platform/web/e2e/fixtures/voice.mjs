// Replaces the microphone, the audio output and the WebSocket of a page for a voice conversation. No sound and no message leaves the page.
// `window.voice` keeps what the console did, and its fields let a check hold or refuse a permission.
// With `realSocket`, the page keeps its WebSocket, and only the media parts are replaced.
export async function replaceVoice(page, { realSocket = false } = {}) {
  await page.addInitScript((realSocket) => {
    const voice = window.voice = { asked: [], tracks: [], played: [], sent: [], contexts: [], socket: null, node: null, permission: null, module: null, broken: false, rate: 48000 };
    class Track extends EventTarget { on = true; stop() { this.on = false; } }
    const getUserMedia = async (wanted) => {
      voice.asked.push(wanted);
      await voice.permission?.promise;
      const track = new Track();
      voice.tracks.push(track);
      return { getTracks: () => [track] };
    };
    Object.defineProperty(navigator, 'mediaDevices', { value: { getUserMedia }, configurable: true });
    window.MediaRecorder ??= class {}; // WebKit on Linux has none, and the console then hides "Mic"
    const part = () => ({ connect() {}, disconnect() {} });
    window.AudioContext = class {
      destination = {}; open = true;
      audioWorklet = { addModule: async () => { await voice.module?.promise; } };
      constructor({ sampleRate = voice.rate } = {}) { this.sampleRate = sampleRate; voice.contexts.push(this); }
      get currentTime() { return performance.now() / 1000; }
      async resume() {}
      async close() { this.open = false; }
      createMediaStreamSource() { if (voice.broken) throw new Error('no source'); return part(); }
      createBuffer(_, length, rate) { const data = new Float32Array(length); return { duration: length / rate, getChannelData: () => data }; }
      createBufferSource() {
        const source = { ...part(), on: false, start: (at) => {
          source.on = true; source.at = at;
          voice.played.push(source);
          setTimeout(() => { if (source.on) source.stop(); }, (at - this.currentTime + source.buffer.duration) * 1000);
        }, stop: () => { source.on = false; source.onended?.(); } };
        return source;
      }
    };
    window.AudioWorkletNode = class { port = {}; constructor() { voice.node = this; } connect() {} };
    const Real = window.WebSocket;
    if (!realSocket) window.WebSocket = class extends EventTarget {
      static OPEN = 1;
      readyState = 0; bufferedAmount = 0;
      constructor(url, ...rest) { super(); if (!url.endsWith('/api/v1/voice')) return new Real(url, ...rest); voice.socket = this; }
      send(data) { voice.sent.push(typeof data === 'string' ? JSON.parse(data) : data.byteLength); }
      close() { this.readyState = 3; }
    };
    voice.on = () => voice.tracks.filter((t) => t.on).length;
    voice.sounds = () => voice.played.filter((s) => s.on).length;
    voice.speak = () => voice.node.port.onmessage({ data: new Int16Array(4800) }); // 100 ms of the microphone
    voice.open = () => { voice.socket.readyState = 1; voice.socket.dispatchEvent(new Event('open')); };
    voice.get = (data) => voice.socket.dispatchEvent(new MessageEvent('message', { data }));
    voice.drop = () => { voice.socket.readyState = 3; voice.socket.dispatchEvent(new Event('close')); };
  }, realSocket);
  return {
    // each event goes to the console as a message, and a number as a sound of so many seconds
    get: (...events) => page.evaluate((list) => list.forEach((e) => window.voice.get(typeof e === 'number' ? new Int16Array(24_000 * e).buffer : JSON.stringify(e))), events),
    sent: () => page.evaluate(() => window.voice.sent),
    // taps "Voice" and opens the connection, up to the message "ready"
    async start() {
      await page.getByRole('button', { name: 'Voice', exact: true }).click();
      await page.waitForFunction(() => window.voice.socket);
      await page.evaluate(() => { window.voice.open(); window.voice.get('{"type":"ready"}'); });
    },
  };
}
