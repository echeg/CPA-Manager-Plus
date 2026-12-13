import { beforeAll, describe, expect, test } from 'vitest';
import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import i18n from '@/i18n';
import { QuotaTotalsStrip } from './components/QuotaTotalsStrip';
import type { ClaudeQuotaState, CodexQuotaState } from '@/features/personal-quota-support/types';
import type { QuotaFileEntry } from '@/features/quota/logic';
import { buildQuotaTotals } from '@/features/quota/quotaTotalsModel';

beforeAll(async () => {
  await i18n.changeLanguage('en');
});

const now = Date.UTC(2026, 9, 8, 12);
const day = 86_400_000;
const iso = (ms: number) => new Date(ms).toISOString();

const claude = (used: number, fable: number, grants: ClaudeQuotaState['resetGrants'] = []) =>
  ({
    status: 'success',
    windows: [
      {
        id: 'five-hour',
        label: '5-hour limit',
        usedPercent: 3,
        resetLabel: '-',
        resetAtMs: now + 3_600_000,
        periodHours: 5,
      },
      {
        id: 'seven-day',
        label: '7-day limit',
        usedPercent: used,
        resetLabel: '-',
        resetAtMs: now + 5 * day,
        periodHours: 168,
      },
      {
        id: 'seven-day-fable',
        label: '7-day Fable 5',
        usedPercent: fable,
        resetLabel: '-',
        resetAtMs: now + 6 * day,
        periodHours: 168,
      },
    ],
    resetGrants: grants,
  }) as ClaudeQuotaState;

const grant = (endsAt: number, left = 1) => ({
  id: `g-${endsAt}`,
  label: 'Opus 5.5 launch',
  resetsTotal: left,
  resetsLeft: left,
  startsAt: null,
  endsAt: iso(endsAt),
  clears: ['five_hour' as const, 'seven_day' as const],
  paused: false,
  usableNow: true,
  useRequiresLimit: false,
  percentUsed: {},
});

const codex = (used: number | null, credits: number[] = []) =>
  ({
    status: 'success',
    windows: [
      {
        id: 'weekly',
        label: 'Weekly limit',
        usedPercent: used,
        resetLabel: '-',
        resetAtMs: now + 5 * day,
      },
    ],
    rateLimitResetCredits: credits.map((ms, index) => ({
      id: `c-${index}`,
      status: 'available',
      grantedAt: iso(now - day),
      expiresAt: iso(ms),
    })),
  }) as CodexQuotaState;

const codexWithFiveHour = (fiveHourUsed: number, weeklyUsed: number) =>
  ({
    status: 'success',
    windows: [
      {
        id: 'five-hour',
        label: '5-hour limit',
        usedPercent: fiveHourUsed,
        resetLabel: '-',
        resetAtMs: now + 3_600_000,
        periodHours: 5,
      },
      {
        id: 'weekly',
        label: 'Weekly limit',
        usedPercent: weeklyUsed,
        resetLabel: '-',
        resetAtMs: now + 5 * day,
      },
    ],
    rateLimitResetCredits: [],
  }) as CodexQuotaState;

const entry = (name: string, type: 'claude' | 'codex'): QuotaFileEntry => ({
  file: { name, type, provider: type } as never,
  type,
});

const entries = [
  entry('claude-a.json', 'claude'),
  entry('claude-b.json', 'claude'),
  entry('codex-a.json', 'codex'),
  entry('codex-b.json', 'codex'),
];

const quotas: Record<string, unknown> = {
  'claude-a.json': claude(3, 0, [grant(now + 14 * day)]),
  'claude-b.json': claude(45, 2, [grant(now + 14 * day + 3_600_000)]),
  'codex-a.json': codex(30, [now + 15 * day, now + 21 * day, now + 29 * day]),
  'codex-b.json': codex(4, [now + 14 * day + 7_200_000, now + 21 * day, now + 29 * day]),
};
const quotaFor = (item: QuotaFileEntry) => quotas[item.file.name] as never;

describe('quota totals model', () => {
  test('sums Claude 7-day and 7-day Fable separately and Codex weekly', () => {
    const totals = buildQuotaTotals(entries, quotaFor, i18n.t, now);
    expect(
      totals.tiles.map((tile) => [tile.provider, tile.windowId, tile.remaining, tile.capacity])
    ).toEqual([
      ['claude', 'now', 152, 200],
      ['claude', 'seven-day', 152, 200],
      ['claude', 'seven-day-fable', 198, 200],
      ['codex', 'now', 166, 200],
      ['codex', 'weekly', 166, 200],
    ]);
    expect(totals.tiles[1].segments).toEqual([97, 55]);
    expect(totals.tiles[1].credentialCount).toBe(2);
    expect(totals.tiles[1].resetAtMs).toBe(now + 5 * day);
    expect(totals.tiles[4].label).toBe('Weekly limit');
  });

  test('counts measured windows even when another account has no percentage', () => {
    const totals = buildQuotaTotals(
      [entry('codex-a.json', 'codex'), entry('codex-x.json', 'codex')],
      (item) => (item.file.name === 'codex-a.json' ? codex(30) : codex(null)) as never,
      i18n.t,
      now
    );
    expect(totals.tiles[1]).toMatchObject({
      remaining: 70, capacity: 100, knownCount: 1, segments: [70, null],
    });
  });

  test('shows weekly sums and coverage beside an expired Claude credential', () => {
    const totals = buildQuotaTotals(
      entries.filter((item) => item.type === 'claude'),
      (item) => item.file.name === 'claude-a.json'
        ? claude(100, 4)
        : { status: 'error', errorStatus: 401, error: 'OAuth access token has expired', windows: [] },
      i18n.t,
      now
    );
    expect(totals.tiles.map((tile) => tile.remaining)).toEqual([0, 0, 96]);
    const html = renderToStaticMarkup(createElement(QuotaTotalsStrip, { totals, now }));
    expect(html).toContain('<strong>0%</strong>');
    expect(html).toContain('<strong>96%</strong>');
    expect(html).toContain('of 100%');
    expect(html).toContain(i18n.t('quota_management.ledger.observed', { count: 1, total: 2 }));
  });

  test('leaves the total unknown when no percentage was measured', () => {
    const totals = buildQuotaTotals([entry('unknown.json', 'codex')], () => codex(null), i18n.t, now);
    expect(totals.tiles[1]).toMatchObject({ remaining: null, knownCount: 0, segments: [null] });
    const html = renderToStaticMarkup(createElement(QuotaTotalsStrip, { totals, now }));
    expect(html).toContain('data-total-unknown');
    expect(html).not.toContain('of 0%');
  });

  test('shows what each credential can spend now as the tightest of its limits', () => {
    const totals = buildQuotaTotals(entries, quotaFor, i18n.t, now);
    const claudeNow = totals.tiles[0];
    expect(claudeNow).toMatchObject({ windowId: 'now', segments: [97, 55], knownCount: 2 });
    expect(claudeNow.label).toBe(i18n.t('quota_management.totals.now_label'));
    expect(claudeNow.resetAtMs).toBe(now + 3_600_000);
  });

  test('takes the 5-hour limit when it is tighter and the weekly one when 5-hour is absent', () => {
    const totals = buildQuotaTotals(
      [entry('codex-a.json', 'codex'), entry('codex-b.json', 'codex')],
      (item) =>
        (item.file.name === 'codex-a.json' ? codexWithFiveHour(80, 10) : codex(40)) as never,
      i18n.t,
      now
    );
    expect(totals.tiles[0]).toMatchObject({ windowId: 'now', segments: [20, 60], remaining: 80 });
  });

  test('weights each credential by its plan limit multiple', () => {
    const totals = buildQuotaTotals(
      entries.filter((item) => item.type === 'claude'),
      (item) =>
        (item.file.name === 'claude-a.json'
          ? { ...claude(3, 0), planType: 'plan_max5' }
          : { ...claude(45, 2), planType: 'plan_max20' }) as never,
      i18n.t,
      now
    );
    const weekly = totals.tiles.find((tile) => tile.windowId === 'seven-day')!;
    expect(weekly.remaining).toBeCloseTo(97 * 0.25 + 55);
    expect(weekly.capacity).toBeCloseTo(125);
    expect(weekly.weights).toEqual([0.25, 1]);
  });

  test('weights Pro Max capacity and remaining quota in both Codex tiles', () => {
    const totals = buildQuotaTotals(
      [entry('max.json', 'codex'), entry('pro.json', 'codex')],
      (item) =>
        item.file.name === 'max.json'
          ? { ...codex(60), planType: 'promax' }
          : { ...codex(20), planType: 'pro' },
      i18n.t,
      now
    );
    expect(totals.tiles.map((tile) => tile.windowId)).toEqual(['now', 'weekly']);
    for (const tile of totals.tiles) {
      expect(tile).toMatchObject({
        weights: [2.5, 1],
        segments: [40, 80],
        capacity: 350,
        remaining: 180,
      });
    }
  });

  test('falls back to the credential file plan and counts unknown plans at full weight', () => {
    const totals = buildQuotaTotals(
      [
        { file: { name: 'codex-a.json', type: 'codex', provider: 'codex', plan_type: 'plus' } as never, type: 'codex' },
        entry('codex-b.json', 'codex'),
      ],
      (item) => codex(item.file.name === 'codex-a.json' ? 0 : 50) as never,
      i18n.t,
      now
    );
    const weekly = totals.tiles[1];
    expect(weekly).toMatchObject({ weights: [0.05, 1] });
    expect(weekly.remaining).toBeCloseTo(5 + 50);
    expect(weekly.capacity).toBeCloseTo(105);
  });

  test('counts held resets per provider and finds the soonest expiry', () => {
    const { resets } = buildQuotaTotals(entries, quotaFor, i18n.t, now);
    expect(resets).toEqual({
      total: 8,
      byProvider: { claude: 2, codex: 6 },
      soonestMs: now + 14 * day,
    });
  });

  test('ignores failed reset reads, expired items and providers without resets', () => {
    const { resets, tiles } = buildQuotaTotals(
      [entry('codex-a.json', 'codex'), entry('claude-a.json', 'claude')],
      (item) =>
        (item.type === 'codex'
          ? { ...codex(30, [now - day]), rateLimitResetCreditsError: undefined }
          : { ...claude(3, 0), resetGrants: null, resetGrantsError: 'boom' }) as never,
      i18n.t,
      now
    );
    expect(resets).toBeNull();
    expect(tiles).toHaveLength(5);
  });

  test('omits providers without entries', () => {
    const totals = buildQuotaTotals([entry('codex-a.json', 'codex')], quotaFor, i18n.t, now);
    expect(totals.tiles.map((tile) => tile.provider)).toEqual(['codex', 'codex']);
    expect(buildQuotaTotals([], quotaFor, i18n.t, now)).toEqual({ tiles: [], resets: null });
  });
});
