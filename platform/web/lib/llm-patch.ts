// The provider that Go uses, by the rule of FlipJudge.providers in platform/internal/api/flip_judge.go. A masked key counts as stored.
export function activeProvider(s: { provider?: string; ANTHROPIC_API_KEY?: string; OPENAI_API_KEY?: string; OPENAI_BASE_URL?: string }): string {
  const p = s.provider?.trim() || (s.ANTHROPIC_API_KEY ? 'anthropic' : s.OPENAI_API_KEY ? 'openai' : 'none');
  return p === 'openai' && s.OPENAI_BASE_URL?.trim() ? 'openai-compatible' : p;
}

type Models = Record<string, string>;
// Go falls back to the flat model for the active provider that has no entry in models.
export const withFlatModel = (models: Models, active?: string, flat?: string): Models =>
  flat && active && active !== 'none' && !models[active] ? { ...models, [active]: flat } : models;

// The patch the Chat and model card saves. A cleared model or token limit is sent as null, which removes the stored value.
// When the model or the provider changes, a flat model moves into models and is cleared, so neither change brings it back.
export function llmPatch(i: {
  provider: string; model: string; tokens: string; base: string; needsBase: boolean; key: string; akey: string;
  models: Models; active?: string; flat?: string; goOnly?: boolean;
}): Record<string, unknown> {
  const patch: Record<string, unknown> = { provider: i.provider };
  const model = i.model.trim();
  const models = withFlatModel(i.models, i.active, i.flat);
  if (i.provider !== i.active || model !== (models[i.provider] ?? '')) {
    if (model || models[i.provider]) patch.models = { ...models, [i.provider]: model || null };
    else if (i.flat) patch.models = models;
    if (i.flat) patch.model = null;
  }
  // the official provider must not keep a stored base URL: the engine reads openai plus a base URL as openai-compatible
  if (i.needsBase) patch.OPENAI_BASE_URL = i.base.trim();
  else if (i.provider === 'openai') patch.OPENAI_BASE_URL = '';
  // Go derives an unset provider from the stored keys, so without an engine file only a key of the selected provider is sent
  if (i.key.trim() && (!i.goOnly || i.provider === 'openai' || i.provider === 'openai-compatible')) patch.OPENAI_API_KEY = i.key.trim();
  if (i.akey.trim() && (!i.goOnly || i.provider === 'anthropic')) patch.ANTHROPIC_API_KEY = i.akey.trim();
  patch.maxCompletionTokens = i.tokens.trim() ? Number(i.tokens) : null;
  return patch;
}
