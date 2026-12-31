import { test } from 'node:test';
import assert from 'node:assert/strict';
import { sharedFilterModel } from './llm-patch.ts';

test('sharedFilterModel names what the filter uses for each stored state', () => {
  const OPENAI_API_KEY = '•••', OPENAI_BASE_URL = 'https://models.example/v1';
  const broken = 'No model or no base URL is stored, so every call of the filter to openai-compatible fails.';
  const noKey = (provider) => `No API key is stored, so every call of the filter to ${provider} fails.`;
  const unsupported = (provider) => `The provider ${provider} is not supported, so every call of the filter to it fails.`;
  for (const [stored, want] of [
    [{ OPENAI_API_KEY, OPENAI_BASE_URL, model: 'X' }, 'The filter uses openai-compatible with the model X.'],
    [{ provider: 'openai', OPENAI_API_KEY, model: 'flat', models: { openai: 'X' } }, 'The filter uses openai with the model X.'],
    [{ provider: 'claude-code', models: { 'claude-code': 'sonnet' } }, 'The filter uses claude-code with the model sonnet.'],
    [{ provider: 'openai', OPENAI_API_KEY }, 'The filter uses openai with the model gpt-5.4-mini.'],
    [{ provider: 'claude-code', models: { openai: 'X' } }, 'The filter uses claude-code with its default model.'],
    [{ provider: 'openai-compatible', OPENAI_API_KEY, OPENAI_BASE_URL }, broken],
    [{ provider: 'openai-compatible', OPENAI_API_KEY, model: 'X' }, broken],
    [{ provider: 'openai', model: 'X' }, noKey('openai')],
    [{ provider: 'openai-compatible', OPENAI_BASE_URL, model: 'X' }, noKey('openai-compatible')],
    [{ provider: 'pi', model: 'X' }, unsupported('pi')],
    [{ ANTHROPIC_API_KEY: '•••' }, unsupported('anthropic')],
    [{ provider: 'none', OPENAI_API_KEY }, 'The filter is off, and alerts go out unfiltered.'],
    [{}, 'The filter is off, and alerts go out unfiltered.'],
  ]) assert.equal(sharedFilterModel(stored), want, JSON.stringify(stored));
});
