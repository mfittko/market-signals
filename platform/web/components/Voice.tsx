'use client';
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { api } from '@/lib/api';
import { readSpoken, type Spoken } from '@/lib/chat-stream';

type State = 'Starting' | 'Listening' | 'Thinking' | 'Speaking' | 'Paused';
type Place = { page: string; id?: string; instrument?: string; granularity?: string; loading?: boolean };
type Heard = (event: Exclude<Spoken, { type: 'ready' | 'speech' | 'error' }>) => void;
type Ended = (reason?: string) => void;
type Call = { stop: () => void; move: (place: Place) => void; end: Ended };

const ANSWER_RATE = 24_000; // samples in each second of an answer
const MAX_RATE = 48_000; // the api refuses more samples in each second of the microphone
const AGAIN = ', then start voice again.';
const LOST = `The connection to the platform ended. Check the network${AGAIN}`;
const LEFT = 'Voice ended because you left the console. Start voice again.';
const MUTE = `The browser stopped the sound of voice. Check the speaker or the headset${AGAIN}`;
const ECHO = 500; // ms after the last sound of an answer in which the microphone can still hear it

// Gives the sound of the microphone in pieces of 100 ms, 16-bit mono. It has no file, so it loads from a blob address.
const CAPTURE = `registerProcessor('capture', class extends AudioWorkletProcessor {
  piece = new Int16Array(sampleRate / 10);
  length = 0;
  process([[samples = []]]) {
    for (const s of samples) {
      this.piece[this.length++] = Math.max(-1, Math.min(1, s)) * 32767;
      if (this.length === this.piece.length) { this.port.postMessage(this.piece); this.length = 0; }
    }
    return true;
  }
});`;

const refusal = (e: unknown) => {
  const name = e instanceof Error ? e.name : '';
  if (name === 'NotAllowedError') return `The browser refused the microphone. Allow it for this page in the browser settings${AGAIN}`;
  if (name === 'NotFoundError') return `No microphone was found. Connect one${AGAIN}`;
  return `The microphone did not start. Check it${AGAIN}`;
};

// One voice conversation. The microphone is on only between its start and `end`, and only while no modal dialog is open.
function call(place: Place, threadId: string | null, show: (state: State) => void, heard: Heard, ended: Ended): Call {
  const over = new AbortController(), { signal } = over; // its abort removes each listener
  let context = new AudioContext();
  if (context.sampleRate > MAX_RATE) { void context.close(); context = new AudioContext({ sampleRate: MAX_RATE }); }
  const playing = new Set<AudioBufferSourceNode>();
  // The answer plays through an element, because the echo cancellation of a browser can miss the direct output of the context.
  const output = context.createMediaStreamDestination(), speaker = new Audio();
  speaker.srcObject = output.stream;
  let microphone: MediaStream | undefined, input: MediaStreamAudioSourceNode | undefined, socket: WebSocket | undefined;
  let asking = false, paused = false, ready = false, answering = false, silent = false, interrupts = true, busy = false;
  let playsTo = 0; // the end of the sound that is planned, on the clock of the audio context
  let deafTo = 0; // the end of a possible echo, on the clock of the page

  const send = (message: object) => { if (socket?.readyState === WebSocket.OPEN) socket.send(JSON.stringify(message)); };
  const here = () => ({ ...place, tz: Intl.DateTimeFormat().resolvedOptions().timeZone });
  const changed = () => {
    if (signal.aborted) return;
    const state = playing.size ? 'Speaking' : answering && !silent ? 'Thinking' : 'Listening';
    if (busy && state === 'Listening') deafTo = performance.now() + ECHO;
    busy = state !== 'Listening';
    show(paused ? 'Paused' : ready ? state : 'Starting');
  };
  const release = () => {
    microphone?.getTracks().forEach((track) => track.stop());
    input?.disconnect();
    microphone = input = undefined;
  };
  // Drops the sound of the answer, also what still arrives of it before the next question.
  const silence = () => {
    silent = true; playsTo = 0;
    for (const source of playing) source.stop();
    playing.clear();
  };
  // the one place that ends voice
  const end: Ended = (reason) => {
    if (signal.aborted) return;
    over.abort();
    release();
    silence();
    speaker.pause();
    speaker.srcObject = null;
    dialogs.disconnect();
    socket?.close();
    void context.close();
    ended(reason);
  };

  // A pause that comes before the sound has started aborts `play`, and its event then plays again.
  const speak = () => { speaker.play().catch((e: unknown) => { if ((e as Error).name !== 'AbortError') end(MUTE); }); };
  speaker.addEventListener('pause', speak, { signal }); // a headset key, the media controls or a changed audio route

  const play = (sound: ArrayBuffer) => {
    const samples = new Int16Array(sound, 0, sound.byteLength >> 1);
    if (silent || !samples.length) return;
    const buffer = context.createBuffer(1, samples.length, ANSWER_RATE), source = context.createBufferSource();
    buffer.getChannelData(0).set(Float32Array.from(samples, (s) => s / 32768));
    source.buffer = buffer;
    source.connect(output);
    source.onended = () => { playing.delete(source); changed(); };
    playing.add(source);
    playsTo = Math.max(playsTo, context.currentTime);
    source.start(playsTo);
    playsTo += buffer.duration;
  };

  const connect = () => {
    const connection = socket = new WebSocket(`${location.origin.replace('http', 'ws')}/api/v1/voice`);
    let opened = false;
    connection.binaryType = 'arraybuffer';
    setTimeout(() => { if (!ready) end(LOST); }, 30_000); // a connection can die without a close event also before "ready"
    connection.addEventListener('open', () => {
      opened = true;
      send({ type: 'start', sampleRate: context.sampleRate, threadId, ...here() });
      if (paused) send({ type: 'pause' });
    }, { signal });
    connection.addEventListener('message', ({ data }: MessageEvent<string | ArrayBuffer>) => {
      if (typeof data !== 'string') { play(data); return changed(); }
      let event: Spoken;
      try { event = readSpoken(data); } catch { return end(`The platform sent no valid voice message. Reload the console${AGAIN}`); }
      if (event.type === 'error') return end(event.error);
      if (event.type === 'ready') ready = true;
      else if (event.type === 'speech') silence();
      else {
        if (event.type === 'question') { answering = true; silent = event.stopped ?? false; interrupts = event.speechInterrupts; }
        if (event.type === 'done') answering = false;
        heard(event);
      }
      changed();
    }, { signal });
    connection.addEventListener('close', () => {
      end(opened ? LOST : `The platform refused the voice connection. Check the network and the login${AGAIN}`);
      if (!opened) void api('/session').catch(() => {}); // a missing login shows the login page
    }, { signal });
  };

  const capture = context.audioWorklet.addModule(URL.createObjectURL(new Blob([CAPTURE], { type: 'text/javascript' }))).then(() => {
    const node = new AudioWorkletNode(context, 'capture');
    node.port.onmessage = ({ data }) => {
      if (!ready || !microphone || socket?.readyState !== WebSocket.OPEN) return;
      if (socket.bufferedAmount > 20 * context.sampleRate) return end(LOST); // 10 seconds of sound wait: a dead connection can stay open without a close event
      if (!interrupts && (busy || performance.now() < deafTo)) data.fill(0); // the api and the provider still get their steady stream
      socket.send(data);
    };
    node.connect(context.destination); // it gives no sound, but a browser can skip a node without a destination
    return node;
  });
  capture.catch(() => {}); // listen handles it

  const listen = async () => {
    asking = true;
    let stream: MediaStream;
    try { stream = await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true } }); }
    catch (e) { return end(refusal(e)); }
    finally { asking = false; }
    microphone = stream;
    if (signal.aborted || modal()) return release(); // the permission came too late, and the end of the dialog asks again
    for (const track of stream.getTracks()) track.addEventListener('ended', () => end(`The microphone stopped. Check it${AGAIN}`), { signal });
    // the window gets its focus back a moment after the question of the browser
    if (!document.hasFocus()) setTimeout(() => { if (!document.hasFocus()) end(LEFT); }, 500);
    try {
      const node = await capture;
      if (microphone !== stream) return; // released meanwhile
      input = context.createMediaStreamSource(stream);
      input.connect(node);
    } catch { return end(`The browser cannot read the sound of the microphone. Reload the console${AGAIN}`); }
    if (paused) { paused = false; send({ type: 'resume' }); }
    if (!socket) connect();
    changed();
  };

  const modal = () => document.querySelector('dialog:modal') !== null;
  const dialogs = new MutationObserver(() => {
    if (modal()) {
      release(); // also while "Paused", because a new microphone can already wait for the capture
      if (paused) return;
      paused = true;
      send({ type: 'pause' });
      changed();
    } else if (!microphone && !asking) void listen();
  });
  dialogs.observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ['open'] });

  document.addEventListener('visibilitychange', () => { if (document.hidden) end(LEFT); }, { signal });
  window.addEventListener('blur', () => { if (!asking) end(LEFT); }, { signal });
  void context.resume().catch(() => {}); // inside the tap, because an iPhone allows the sound only there
  speak();
  void listen();
  changed();
  return {
    end,
    stop: () => { send({ type: 'stop' }); silence(); changed(); },
    move: (next) => { place = next; send({ type: 'page', ...here() }); },
  };
}

export type Voice = ReturnType<typeof useVoice>;

// The voice conversation of the console. `state` is undefined while voice is off.
export function useVoice() {
  const [state, setState] = useState<State>();
  const [waits, setWaits] = useState(false); // a card of the last spoken answer waits for its click
  const active = useRef<Call>(null);
  const end = useCallback((reason?: string) => active.current?.end(reason), []);
  useEffect(() => () => end(), [end]);
  const start = useCallback((place: Place, threadId: string | null, heard: Heard, ended: Ended) => {
    if (active.current) return;
    if (!navigator.mediaDevices?.getUserMedia) return ended(`This address gives the console no microphone. Open the console with an address that starts with https://${AGAIN}`);
    active.current = call(place, threadId, setState, heard, (reason) => { active.current = null; setState(undefined); ended(reason); });
  }, []);
  const stop = useCallback(() => active.current?.stop(), []);
  const move = useCallback((place: Place) => active.current?.move(place), []);
  return useMemo(() => ({ state, waits, setWaits, start, stop, move, end }), [state, waits, start, stop, move, end]);
}

// moves the focus of a button that goes away to the one behind it
const passFocus = (el: HTMLButtonElement) => () => { if (document.activeElement === el) (el.nextElementSibling as HTMLElement).focus(); };

// Shows that voice is on. `onGone` runs when the bar goes away with the focus.
export function VoiceBar({ voice: { state, stop, end }, onGone }: { voice: Voice; onGone: () => void }) {
  const bar = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const el = bar.current!;
    return () => { if (el.contains(document.activeElement)) queueMicrotask(onGone); };
  }, []);
  return (
    <div ref={bar} className="voice-bar" role="group" aria-label="Voice">
      <span><span className="dot pulse" aria-hidden="true" /> {state}</span>
      {(state === 'Thinking' || state === 'Speaking') && <button type="button" className="ghost" ref={passFocus} onClick={stop}>Stop</button>}
      <button type="button" autoFocus onClick={() => end()}>Stop voice</button>
    </div>
  );
}
