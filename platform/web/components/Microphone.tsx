'use client';
import { useLayoutEffect, useRef, useState } from 'react';
import { api } from '@/lib/api';

type Props = {
  onText: (text: string) => void;
  onError: (message: string | null) => void;
  onActive: (active: boolean) => void; // true from the start of a recording until its text arrives or it ends
};

export function Microphone({ onText, onError, onActive }: Props) {
  const [phase, setPhase] = useState<'hidden' | 'idle' | 'starting' | 'recording' | 'waiting'>('hidden');
  const session = useRef<AbortController | null>(null);
  const recorder = useRef<MediaRecorder | null>(null);

  useLayoutEffect(() => {
    if (typeof navigator.mediaDevices?.getUserMedia === 'function' && typeof MediaRecorder !== 'undefined') setPhase('idle');
    return () => session.current?.abort();
  }, []);

  const active = phase !== 'hidden' && phase !== 'idle';
  useLayoutEffect(() => {
    onActive(active);
    return () => onActive(false);
  }, [active, onActive]);

  const start = async () => {
    const ctl = new AbortController();
    session.current = ctl;
    const { signal } = ctl;
    const fail = (message: string) => {
      if (signal.aborted) return;
      ctl.abort();
      recorder.current = null;
      onError(message);
      setPhase('idle');
    };
    setPhase('starting');
    onError(null);
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const release = () => stream.getTracks().forEach((track) => track.stop());
      if (signal.aborted) return release(); // conversation changed during permission prompt
      signal.addEventListener('abort', release, { once: true });
      const rec = new MediaRecorder(stream);
      recorder.current = rec;
      const chunks: Blob[] = [];
      rec.ondataavailable = (event) => chunks.push(event.data);
      rec.onerror = () => fail('Recording failed. Try again.');
      rec.onstop = async () => {
        if (signal.aborted) return;
        if (recorder.current === rec) return fail('Recording interrupted. Try again.');
        signal.removeEventListener('abort', release);
        release();
        setPhase('waiting');
        const body = new Blob(chunks, { type: rec.mimeType || chunks[0]?.type || 'audio/webm' });
        if (!body.size) return fail('No audio recorded. Try again.');
        if (body.size > 25 * 1024 * 1024) return fail('Recording exceeds 25 MiB. Try a shorter recording.');
        try {
          const result = await api<{ text: string }>('/transcribe', {
            method: 'POST', signal, body, headers: { 'content-type': body.type },
          });
          if (signal.aborted) return;
          const text = result.text?.trim();
          if (!text) return fail('No speech detected. Try again.');
          onText(text);
          setPhase('idle');
        } catch (e) {
          fail(e instanceof Error ? e.message : 'Transcription failed. Try again.');
        }
      };
      rec.start();
      setPhase('recording');
    } catch {
      fail('Cannot record. Check microphone access and try again.');
    }
  };

  if (phase === 'hidden') return null;
  const recording = phase === 'recording';
  const label = recording ? 'Stop recording' : phase === 'waiting' ? 'Transcribing…' : phase === 'starting' ? 'Starting…' : 'Start recording';
  return (
    <button type="button" className="ghost" aria-label={label} title={label} aria-pressed={recording}
      disabled={!recording && phase !== 'idle'} onClick={() => {
        if (!recording) return void start();
        setPhase('waiting');
        const rec = recorder.current;
        recorder.current = null; // Only an operator stop may upload the clip.
        rec?.stop();
      }}>
      {recording ? 'Stop mic' : phase === 'idle' ? 'Mic' : label}
    </button>
  );
}
