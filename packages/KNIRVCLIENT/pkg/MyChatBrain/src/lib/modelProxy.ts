// C7.3: model calls go to the user's local model or the knirv proxy. Both are
// off by default. MODEL_PROXY_ROUTE and the request payload are NOT defined by
// the spec or the repo. The route below is a placeholder to replace when the
// Supervisor supplies the contract (T-689 question). Nothing calls it yet.
export const MODEL_PROXY_ROUTE = '/v1/chat/completions';

export function modelProxyEndpoint(): string | null {
  if (process.env.CHATBRAIN_MODEL_PROXY_ENABLED !== 'true') return null;
  const base = (process.env.CHATBRAIN_MODEL_PROXY_URL || '').trim().replace(/\/+$/, '');
  if (!base) return null;
  return `${base}${MODEL_PROXY_ROUTE}`;
}

// The hosted embedder (Google) is kept as an opt-in setting, off by default (OQ-362 B).
export function hostedEmbedderEnabled(): boolean {
  return process.env.CHATBRAIN_HOSTED_EMBEDDER === 'true';
}
