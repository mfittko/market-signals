// The provider that Go uses, by the rule of FlipJudge.providers in platform/internal/api/flip_judge.go. A masked key counts as stored.
export function activeProvider(s: { provider?: string; ANTHROPIC_API_KEY?: string; OPENAI_API_KEY?: string; OPENAI_BASE_URL?: string }): string {
  const p = s.provider?.trim() || (s.ANTHROPIC_API_KEY ? 'anthropic' : s.OPENAI_API_KEY ? 'openai' : 'none');
  return p === 'openai' && s.OPENAI_BASE_URL?.trim() ? 'openai-compatible' : p;
}

type Models = Record<string, string>;
// Go falls back to the flat model for the active provider that has no entry in models.
export const withFlatModel = (models: Models, active?: string, flat?: string): Models =>
  flat && active && active !== 'none' && !models[active] ? { ...models, [active]: flat } : models;

export type StoredModel = {
  provider?: string; model?: string; models?: Models; OPENAI_BASE_URL?: string; OPENAI_API_KEY?: string; ANTHROPIC_API_KEY?: string;
  [key: string]: unknown;
};
export const DEFAULT_MODEL = 'gpt-5.4-mini'; // Go uses it for openai without a model name
// What the alert filter uses while it has no model of its own.
export function sharedFilterModel(s: StoredModel): string {
  const provider = activeProvider(s);
  const model = withFlatModel(s.models ?? {}, provider, s.model)[provider]?.trim();
  if (provider === 'none') return 'The filter is off, and alerts go out unfiltered.';
  if (provider === 'claude-code') return `The filter uses claude-code with ${model ? `the model ${model}` : 'its default model'}.`;
  if (provider !== 'openai' && provider !== 'openai-compatible') return `The provider ${provider} is not supported, so every call of the filter to it fails.`;
  if (!s.OPENAI_API_KEY) return `No API key is stored, so every call of the filter to ${provider} fails.`;
  if (provider === 'openai-compatible' && !(model && s.OPENAI_BASE_URL?.trim())) return 'No model or no base URL is stored, so every call of the filter to openai-compatible fails.';
  return `The filter uses ${provider} with the model ${model || DEFAULT_MODEL}.`;
}

// The patch the Chat and model card saves. A cleared model or token limit is sent as null, which removes the stored value.
// When the model or the provider changes, a flat model moves into models and is cleared, so neither change brings it back.
export function llmPatch(i: {
  provider: string; model: string; tokens: string; base: string; needsBase: boolean; key: string; akey: string;
  models: Models; active?: string; flat?: string;
}): Record<string, unknown> {
  const patch: Record<string, unknown> = { provider: i.provider };
  const model = i.model.trim();
  const models = withFlatModel(i.models, i.active, i.flat);
  if (i.provider !== i.active || model !== (models[i.provider] ?? '')) {
    if (model || models[i.provider]) patch.models = { ...models, [i.provider]: model || null };
    else if (i.flat) patch.models = models;
    if (i.flat) patch.model = null;
  }
  // the official provider must not keep a stored base URL: openai plus a base URL counts as openai-compatible
  if (i.needsBase) patch.OPENAI_BASE_URL = i.base.trim();
  else if (i.provider === 'openai') patch.OPENAI_BASE_URL = '';
  // Go derives an unset provider from the stored keys, so only a key of the selected provider is sent
  if (i.key.trim() && (i.provider === 'openai' || i.provider === 'openai-compatible')) patch.OPENAI_API_KEY = i.key.trim();
  if (i.akey.trim() && i.provider === 'anthropic') patch.ANTHROPIC_API_KEY = i.akey.trim();
  patch.maxCompletionTokens = i.tokens.trim() ? Number(i.tokens) : null;
  return patch;
}
