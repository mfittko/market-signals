// Replaces the microphone, the audio output and the WebSocket of a page for a voice conversation. No sound and no message leaves the page.
// `window.voice` keeps what the console did, and its fields let a check hold or refuse a permission.
// With `realSocket`, the page keeps its WebSocket, and only the media parts are replaced.
export async function replaceVoice(page, { realSocket = false } = {}) {
  await page.addInitScript((realSocket) => {
    const voice = window.voice = { asked: [], tracks: [], played: [], sent: [], heard: [], contexts: [], speakers: [], pieces: [], socket: null, permission: null, module: null, broken: false, mute: false, rate: 48000 };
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
    const part = () => ({ connect(to) { this.to = to; }, disconnect() {} });
    // `plays` holds the type of the browser event in which each call of play came, and `mute` refuses the call
    window.Audio = class extends EventTarget {
      paused = true; srcObject = null; plays = [];
      constructor() { super(); voice.speakers.push(this); }
      async play() {
        this.plays.push(window.event?.type);
        if (voice.mute) throw new DOMException('no', 'NotAllowedError');
        this.paused = false;
      }
      pause() { if (this.paused) return; this.paused = true; this.dispatchEvent(new Event('pause')); }
    };
    window.AudioContext = class {
      destination = {}; open = true;
      processors = {};
      // runs the text of the console with the names that a browser gives to a worklet
      audioWorklet = { addModule: async (url) => {
        await voice.module?.promise;
        const text = await (await fetch(url)).text();
        new Function('AudioWorkletProcessor', 'registerProcessor', 'sampleRate', text)(class { port = {}; }, (name, processor) => { this.processors[name] = processor; }, this.sampleRate);
      } };
      constructor({ sampleRate = voice.rate } = {}) { this.sampleRate = sampleRate; voice.contexts.push(this); }
      get currentTime() { return performance.now() / 1000; }
      async resume() {}
      async close() { this.open = false; }
      createMediaStreamDestination() { return { ...part(), stream: {} }; }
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
    window.AudioWorkletNode = class {
      port = {};
      constructor(context, name) {
        const processor = new context.processors[name]();
        // a copy, as a browser makes it, because the processor fills the same piece again
        processor.port.postMessage = (piece) => { voice.pieces.push(piece.slice()); this.port.onmessage({ data: piece.slice() }); };
        voice.process = (channels) => processor.process([channels]);
      }
      connect() {}
    };
    const Real = window.WebSocket;
    if (!realSocket) window.WebSocket = class extends EventTarget {
      static OPEN = 1;
      readyState = 0; bufferedAmount = 0;
      constructor(url, ...rest) { super(); if (!url.endsWith('/api/v1/voice')) return new Real(url, ...rest); voice.socket = this; }
      send(data) {
        voice.sent.push(typeof data === 'string' ? JSON.parse(data) : data.byteLength);
        if (typeof data !== 'string') voice.heard.push(data.some(Boolean)); // whether the piece holds more than silence
      }
      close() { this.readyState = 3; }
    };
    voice.on = () => voice.tracks.filter((t) => t.on).length;
    voice.sounds = () => voice.played.filter((s) => s.on).length;
    // 100 ms of the microphone, in the blocks of 128 samples that a browser gives
    voice.speak = (samples = new Float32Array(4800)) => { for (let i = 0; i < samples.length; i += 128) voice.process([samples.subarray(i, i + 128)]); };
    voice.open = () => { voice.socket.readyState = 1; voice.socket.dispatchEvent(new Event('open')); };
    voice.get = (data) => voice.socket.dispatchEvent(new MessageEvent('message', { data }));
    voice.drop = () => { voice.socket.readyState = 3; voice.socket.dispatchEvent(new Event('close')); };
  }, realSocket);
  return {
    // each event goes to the console as a message, and a number as a sound of so many seconds; speech interrupts an answer if a question does not say otherwise
    get: (...events) => page.evaluate((list) => list.forEach((e) => window.voice.get(typeof e === 'number' ? new Int16Array(24_000 * e).buffer : JSON.stringify(e.type === 'question' ? { speechInterrupts: true, ...e } : e))), events),
    sent: () => page.evaluate(() => window.voice.sent),
    // taps "Voice" and opens the connection, up to the message "ready"
    async start() {
      await page.getByRole('button', { name: 'Voice', exact: true }).click();
      await page.waitForFunction(() => window.voice.socket);
      await page.evaluate(() => { window.voice.open(); window.voice.get('{"type":"ready"}'); });
    },
  };
}
