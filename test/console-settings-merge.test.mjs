import { test } from 'node:test';
import assert from 'node:assert/strict';
import { changedPatch } from '../platform/web/lib/settings-merge.ts';

// The console settings form keeps only what the operator changed. Clearing a field must count as a change,
// otherwise the card says "Saved." and the old value stays.
test('clearing the completion token limit sends null', () => {
  const out = changedPatch({ maxCompletionTokens: 4096 }, { maxCompletionTokens: 4096 }, { maxCompletionTokens: null });
  assert.deepEqual(out, { maxCompletionTokens: null });
});

test('clearing a model removes only that provider entry and keeps the fresh map', () => {
  const out = changedPatch({ models: { openai: 'a', anthropic: 'b' } }, { models: { openai: 'a', anthropic: 'b2' } }, { models: { openai: null, anthropic: 'b' } });
  assert.deepEqual(out, { models: { openai: null, anthropic: 'b2' } });
});

test('an untouched field sends nothing', () => {
  assert.deepEqual(changedPatch({ maxCompletionTokens: 4096, provider: 'openai' }, { provider: 'anthropic' }, { maxCompletionTokens: 4096, provider: 'openai' }), {});
});

test('a value that was never set and stays empty sends nothing', () => {
  assert.deepEqual(changedPatch({}, {}, { maxCompletionTokens: null, models: { openai: null } }), {});
});

// The card's patch is built in llmPatch, so these fail if the old "only when non-empty" guard comes back.
import { activeProvider, llmPatch } from '../platform/web/lib/llm-patch.ts';
const card = { provider: 'openai', model: '', tokens: '', base: '', needsBase: false, key: '', akey: '', models: { openai: 'gpt-x' } };

test('llmPatch: a cleared model is sent as null', () => {
  assert.deepEqual(llmPatch(card).models, { openai: null });
});

test('llmPatch: a cleared token limit is sent as null, a set one as a number', () => {
  assert.equal(llmPatch(card).maxCompletionTokens, null);
  assert.equal(llmPatch({ ...card, tokens: '2048' }).maxCompletionTokens, 2048);
});

test('llmPatch: an empty model that was never stored adds no models entry', () => {
  assert.equal('models' in llmPatch({ ...card, models: {} }), false);
});

// Go falls back to the flat model for the active provider, so a save must move it into models and clear it.
const flat = { provider: 'openai', active: 'openai', flat: 'old', models: {} };

test('llmPatch: a save moves the flat model to its provider and clears it', () => {
  const { model, models } = llmPatch({ ...card, ...flat, model: 'old' });
  assert.deepEqual({ model, models }, { model: null, models: { openai: 'old' } });
});

test('llmPatch: a cleared model stays cleared when a flat model is stored', () => {
  const patch = llmPatch({ ...card, ...flat });
  assert.deepEqual({ model: patch.model, models: patch.models }, { model: null, models: { openai: null } });
  assert.deepEqual(changedPatch({ provider: 'openai', model: 'old', models: {} }, {}, { model: patch.model, models: patch.models }), { model: null });
});

test('llmPatch: a provider change keeps the flat model at the provider that used it', () => {
  const { model, models } = llmPatch({ ...card, ...flat, provider: 'claude-code' });
  assert.deepEqual({ model, models }, { model: null, models: { openai: 'old' } });
});

test('llmPatch: a stored entry wins over the flat model, and the provider none takes no entry', () => {
  assert.deepEqual(llmPatch({ ...card, ...flat, provider: 'anthropic', models: { openai: 'new' } }).models, { openai: 'new' });
  assert.deepEqual(llmPatch({ ...card, ...flat, active: 'none', model: 'x' }).models, { openai: 'x' });
});

test('activeProvider follows the provider rule of the Go filter', () => {
  const key = '•••', url = 'https://models.example/v1';
  for (const [settings, want] of [
    [{}, 'none'],
    [{ provider: 'none', OPENAI_API_KEY: key }, 'none'],
    [{ provider: 'pi', ANTHROPIC_API_KEY: key }, 'pi'],
    [{ OPENAI_API_KEY: key }, 'openai'],
    [{ OPENAI_API_KEY: key, ANTHROPIC_API_KEY: key }, 'anthropic'],
    [{ OPENAI_API_KEY: key, OPENAI_BASE_URL: url }, 'openai-compatible'],
    [{ provider: 'openai', OPENAI_BASE_URL: url }, 'openai-compatible'],
    [{ provider: 'openai', OPENAI_BASE_URL: ' ' }, 'openai'],
    [{ provider: 'claude-code', OPENAI_BASE_URL: url }, 'claude-code'],
  ]) assert.equal(activeProvider(settings), want, JSON.stringify(settings));
});
