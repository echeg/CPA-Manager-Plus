import { describe, expect, test } from 'vitest';
import type { AccountHealth } from '@/services/api/usageService';
import { indexAccountHealth, shortModelName } from './accountHealth';

const account = (auth_index: string): AccountHealth => ({
  auth_index,
  provider: 'codex',
  auth_type: 'oauth',
  verdict: 'ok',
  models: [],
});

describe('accountHealth', () => {
  test('indexes accounts by normalized auth index', () => {
    expect(indexAccountHealth(null).size).toBe(0);
    const map = indexAccountHealth({
      window_ms: 3600000,
      generated_at_ms: 1,
      accounts: [account('  abc123 '), account('')],
    });
    expect(map.size).toBe(1);
    expect(map.get('abc123')?.auth_index).toBe('  abc123 ');
  });

  test('shortens model names', () => {
    expect(shortModelName('gpt-6.3-astra')).toBe('astra');
    expect(shortModelName('gpt-6-luna')).toBe('luna');
    expect(shortModelName('claude-opus-5-5')).toBe('opus-5-5');
    expect(shortModelName('custom')).toBe('custom');
  });
});
