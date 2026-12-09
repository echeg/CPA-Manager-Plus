import { describe, expect, test } from 'vitest';
import { resolveClaudePlanType } from './data';

const profile = (hasMax: boolean, hasPro: boolean, tier?: string) => ({
  account: { has_claude_max: hasMax, has_claude_pro: hasPro },
  organization: {
    organization_type: hasMax ? 'claude_max' : 'claude_pro',
    subscription_status: 'active',
    ...(tier ? { rate_limit_tier: tier } : {}),
  },
});

describe('Claude plan type', () => {
  test('tells Max 20x from Max 5x by the organization rate limit tier', () => {
    expect(resolveClaudePlanType(profile(true, false, 'default_claude_max_20x'))).toBe(
      'plan_max20'
    );
    expect(resolveClaudePlanType(profile(true, false, 'default_claude_max_5x'))).toBe('plan_max5');
  });

  test('keeps plain Max when the tier is missing or unrecognized', () => {
    expect(resolveClaudePlanType(profile(true, false))).toBe('plan_max');
    expect(resolveClaudePlanType(profile(true, false, 'default_claude_ai'))).toBe('plan_max');
  });

  test('leaves Pro unchanged', () => {
    expect(resolveClaudePlanType(profile(false, true, 'default_claude_ai'))).toBe('plan_pro');
  });
});
