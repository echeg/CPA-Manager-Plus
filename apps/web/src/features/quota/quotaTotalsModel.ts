import type { TFunction } from 'i18next';
import { QUOTA_TAB_ORDER } from './constants';
import { ledgerWindows, summarizeLedgerWindows, type LedgerWindow } from './ledgerModel';
import type { QuotaFileEntry } from './logic';
import type { QuotaCardState } from './providers';
import type { QuotaProviderType } from './providers/types';
import { quotaPlanWeight } from './planWeight';
import { countResets } from './resetActions';
import { buildResetInventory } from './resetInventory';
import { resolveAuthFilePlanType } from '@/utils/plans';

export interface QuotaTotalTile {
  provider: QuotaProviderType;
  windowId: string;
  label: string;
  credentialCount: number;
  knownCount: number;
  /** Observed accounts whose plan has no known limit multiple, counted at weight 1. */
  unweightedCount: number;
  /** Plan-weighted sum over observed accounts; null when there are no observations. */
  remaining: number | null;
  /** Plan-weighted capacity of the observed accounts (100 per Max 20x / Pro 200). */
  capacity: number;
  /** Remaining percent per account, in entry order. */
  segments: (number | null)[];
  /** Plan weight per account, in entry order (1 when unknown). */
  weights: number[];
  resetAtMs: number | null;
}

export interface QuotaResetsTotal {
  total: number;
  byProvider: { claude: number; codex: number };
  soonestMs: number | null;
}

export interface QuotaTotals {
  tiles: QuotaTotalTile[];
  resets: QuotaResetsTotal | null;
}

/** Claude's weekly limit is split by model; both weekly windows get their own tile. */
const CLAUDE_TOTAL_WINDOWS = ['seven-day', 'seven-day-fable'];

/** Windows that all gate a request right now; the tightest one decides what is spendable. */
const NOW_WINDOWS: Partial<Record<QuotaProviderType, readonly string[]>> = {
  claude: ['five-hour', 'seven-day', 'seven-day-fable'],
  codex: ['five-hour', 'weekly', 'monthly'],
};

type WindowPick = Pick<LedgerWindow, 'remaining' | 'resetAtMs'> | undefined;

function weightedTile(
  provider: QuotaProviderType,
  windowId: string,
  label: string,
  picks: WindowPick[],
  planWeights: (number | null)[],
  nowMs: number
): QuotaTotalTile {
  let remaining = 0;
  let capacity = 0;
  let knownCount = 0;
  let unweightedCount = 0;
  picks.forEach((pick, index) => {
    if (pick?.remaining == null) return;
    const weight = planWeights[index] ?? 1;
    knownCount += 1;
    if (planWeights[index] == null) unweightedCount += 1;
    remaining += pick.remaining * weight;
    capacity += 100 * weight;
  });
  const resets = picks.flatMap((pick) =>
    pick?.resetAtMs && pick.resetAtMs > nowMs ? [pick.resetAtMs] : []
  );
  return {
    provider,
    windowId,
    label,
    credentialCount: picks.length,
    knownCount,
    unweightedCount,
    remaining: knownCount ? remaining : null,
    capacity,
    segments: picks.map((pick) => pick?.remaining ?? null),
    weights: planWeights.map((weight) => weight ?? 1),
    resetAtMs: resets.length ? Math.min(...resets) : null,
  };
}

function tile(
  provider: QuotaProviderType,
  rows: LedgerWindow[][],
  planWeights: (number | null)[],
  nowMs: number
): QuotaTotalTile | null {
  const aggregate = summarizeLedgerWindows(rows, nowMs);
  if (!aggregate.primary) return null;
  const { id, label } = aggregate.primary;
  return weightedTile(provider, id, label, aggregate.windows, planWeights, nowMs);
}

/** Per account, the gating window with the least remaining; its reset is when headroom returns. */
function nowTile(
  provider: QuotaProviderType,
  rows: LedgerWindow[][],
  planWeights: (number | null)[],
  t: TFunction,
  nowMs: number
): QuotaTotalTile | null {
  const ids = NOW_WINDOWS[provider];
  if (!ids || !rows.some((row) => row.length)) return null;
  const picks = rows.map((row) => {
    let tightest: LedgerWindow | undefined;
    for (const window of row) {
      if (!ids.includes(window.id) || window.remaining == null) continue;
      if (tightest?.remaining == null || window.remaining < tightest.remaining) tightest = window;
    }
    return tightest;
  });
  return weightedTile(
    provider,
    'now',
    t('quota_management.totals.now_label'),
    picks,
    planWeights,
    nowMs
  );
}

function planWeightFor(entry: QuotaFileEntry, quota: QuotaCardState | undefined) {
  const planType = (quota as { planType?: unknown } | undefined)?.planType;
  return quotaPlanWeight(entry.type, planType || resolveAuthFilePlanType(entry.file));
}

/** Provider window totals and held resets for the Cards view strip. */
export function buildQuotaTotals(
  entries: QuotaFileEntry[],
  quotaFor: (entry: QuotaFileEntry) => QuotaCardState | undefined,
  t: TFunction,
  nowMs: number
): QuotaTotals {
  const tiles: QuotaTotalTile[] = [];
  const byProvider = { claude: 0, codex: 0 };
  let soonestMs: number | null = null;

  for (const provider of QUOTA_TAB_ORDER) {
    const group = entries.filter((entry) => entry.type === provider);
    if (group.length === 0) continue;
    const rows = group.map((entry) => ledgerWindows(provider, quotaFor(entry), t));
    const planWeights = group.map((entry) => planWeightFor(entry, quotaFor(entry)));
    const available = nowTile(provider, rows, planWeights, t, nowMs);
    if (available) tiles.push(available);
    const split =
      provider === 'claude'
        ? CLAUDE_TOTAL_WINDOWS.map((id) =>
            tile(
              provider,
              rows.map((windows) => windows.filter((window) => window.id === id)),
              planWeights,
              nowMs
            )
          ).filter((value): value is QuotaTotalTile => value !== null)
        : [];
    if (split.length) tiles.push(...split);
    else {
      const aggregate = tile(provider, rows, planWeights, nowMs);
      if (aggregate) tiles.push(aggregate);
    }

    if (provider !== 'claude' && provider !== 'codex') continue;
    for (const entry of group) {
      const items = buildResetInventory(provider, quotaFor(entry), nowMs)?.items ?? [];
      byProvider[provider] += countResets(items);
      const first = items[0]?.expiresAtMs;
      if (typeof first === 'number' && (soonestMs === null || first < soonestMs)) {
        soonestMs = first;
      }
    }
  }

  const total = byProvider.claude + byProvider.codex;
  return { tiles, resets: total > 0 ? { total, byProvider, soonestMs } : null };
}
