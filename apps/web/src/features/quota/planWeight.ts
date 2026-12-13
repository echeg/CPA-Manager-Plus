import { getCanonicalPlanType } from '@/utils/plans';

/**
 * Share of the reference plan's limits (Claude Max 20x, Codex Pro 200) that one
 * credential of each plan holds. Totals multiply remaining percent by it, so a
 * Plus credential at 100% counts as 5% of a Pro 200 one.
 */
const LIMIT_WEIGHTS: Readonly<Record<string, Readonly<Record<string, number>>>> = {
  claude: { pro: 0.05, max_5x: 0.25, max_20x: 1 },
  codex: {
    plus: 0.05,
    pro_5x: 0.25,
    business_premium_5x: 0.25,
    pro_20x: 1,
    pro_max: 2.5, // Estimated from the $500 / $200 price ratio.
  },
};

/** Null when the plan's limit multiple is unknown (Free, Team, plain Max, unrecognized). */
export function quotaPlanWeight(provider: string, planType: unknown): number | null {
  const canonical = getCanonicalPlanType(provider, planType);
  if (!canonical) return null;
  return LIMIT_WEIGHTS[provider]?.[canonical] ?? null;
}
