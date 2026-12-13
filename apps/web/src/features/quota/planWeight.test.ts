import { describe, expect, test } from 'vitest';
import { quotaPlanWeight } from './planWeight';

describe('quota plan weight', () => {
  test('weights Claude plans by their limit multiple of Max 20x', () => {
    expect(quotaPlanWeight('claude', 'plan_pro')).toBe(0.05);
    expect(quotaPlanWeight('claude', 'plan_max5')).toBe(0.25);
    expect(quotaPlanWeight('claude', 'max_20x')).toBe(1);
  });

  test('weights Codex plans by their limit multiple of Pro 200', () => {
    expect(quotaPlanWeight('codex', 'plus')).toBe(0.05);
    expect(quotaPlanWeight('codex', 'prolite')).toBe(0.25);
    expect(quotaPlanWeight('codex', 'pro')).toBe(1);
  });

  test.each(['promax', 'Pro Max', 'pro-max', 'pro_max', 'Pro 500', 'pro500', 'pro_500', 'pro-500'])(
    'weights Codex %s as 2.5 Pro 200 accounts',
    (plan) => expect(quotaPlanWeight('codex', plan)).toBe(2.5)
  );

  test('returns null for plans without a known limit multiple', () => {
    expect(quotaPlanWeight('claude', 'plan_max')).toBeNull();
    expect(quotaPlanWeight('claude', 'plan_team')).toBeNull();
    expect(quotaPlanWeight('codex', 'free')).toBeNull();
    expect(quotaPlanWeight('codex', null)).toBeNull();
    expect(quotaPlanWeight('kimi', 'pro')).toBeNull();
  });
});
