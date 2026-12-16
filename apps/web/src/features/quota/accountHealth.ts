import { normalizeAuthIndex } from '@/features/quota/utils/quota';
import type { AccountHealth, AccountHealthResponse } from '@/services/api/usageService';

/** Index health by the same normalized auth index the quota cards use. */
export function indexAccountHealth(
  response: AccountHealthResponse | null
): Map<string, AccountHealth> {
  const map = new Map<string, AccountHealth>();
  for (const account of response?.accounts ?? []) {
    const key = normalizeAuthIndex(account.auth_index);
    if (key) map.set(key, account);
  }
  return map;
}

const MODEL_PREFIX = /^(?:gpt-\d+(?:\.\d+)*-|claude-)/;

/** Short display name: 'gpt-6.3-astra' -> 'astra', 'claude-opus-5-5' -> 'opus-5-5'. */
export function shortModelName(model: string): string {
  const short = model.replace(MODEL_PREFIX, '');
  return short || model;
}

/** The badge renders only for a failing or slow verdict whose model entry exists. */
export function shouldShowAccountHealth(health: AccountHealth): boolean {
  return (
    health.verdict !== 'ok' && health.models.some((item) => item.model === health.verdict_model)
  );
}
