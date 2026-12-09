import { normalizeRawPlanType } from '../normalize';
import type { PlanResolverDescriptor } from './types';

const descriptor = (canonicalPlanType: string, labelKey: string, labelDefault: string) =>
  ({
    canonicalPlanType,
    shortLabelKey: labelKey,
    shortDefault: labelDefault,
  }) satisfies PlanResolverDescriptor;

/**
 * Claude quota resolution currently emits the `plan_*` values below. Plain
 * names are accepted as credential compatibility aliases without changing the
 * raw value retained by quota state.
 */
export const CLAUDE_PLAN_DESCRIPTORS: Readonly<Record<string, PlanResolverDescriptor>> = {
  plan_free: descriptor('free', 'plans.claude.free', 'Free'),
  free: descriptor('free', 'plans.claude.free', 'Free'),
  plan_pro: descriptor('pro', 'plans.claude.pro', 'Pro'),
  pro: descriptor('pro', 'plans.claude.pro', 'Pro'),
  plan_max: descriptor('max', 'plans.claude.max', 'Max'),
  max: descriptor('max', 'plans.claude.max', 'Max'),
  plan_max5: descriptor('max_5x', 'plans.claude.max_5x', 'Max 5x'),
  max_5x: descriptor('max_5x', 'plans.claude.max_5x', 'Max 5x'),
  plan_max20: descriptor('max_20x', 'plans.claude.max_20x', 'Max 20x'),
  max_20x: descriptor('max_20x', 'plans.claude.max_20x', 'Max 20x'),
  plan_team: descriptor('team', 'plans.claude.team', 'Team'),
  team: descriptor('team', 'plans.claude.team', 'Team'),
};

export const resolveClaudePlanDescriptor = (planType: unknown): PlanResolverDescriptor | null => {
  const normalized = normalizeRawPlanType(planType);
  return normalized ? (CLAUDE_PLAN_DESCRIPTORS[normalized] ?? null) : null;
};

/**
 * The OAuth profile only flags `has_claude_max`; the multiplier lives in
 * `organization.rate_limit_tier` (`default_claude_max_20x`, `default_claude_max_5x`).
 */
export const claudeMaxPlanFromTier = (tier: unknown): 'plan_max5' | 'plan_max20' | 'plan_max' => {
  const value = typeof tier === 'string' ? tier.trim().toLowerCase() : '';
  if (value.endsWith('max_20x')) return 'plan_max20';
  if (value.endsWith('max_5x')) return 'plan_max5';
  return 'plan_max';
};
