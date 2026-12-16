import { createElement } from 'react';
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeAll, beforeEach, describe, expect, test, vi } from 'vitest';
import i18n from '@/i18n';
import type { AccountHealth, AccountHealthModel } from '@/services/api/usageService';
import { AccountHealthBadge } from './AccountHealthBadge';
import { QuotaCompactCardItem } from './QuotaCompactCardItem';

(
  globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT?: boolean }
).IS_REACT_ACT_ENVIRONMENT = true;

const astra: AccountHealthModel = {
  model: 'gpt-6.3-astra',
  requests: 6,
  failures: 4,
  failure_rate: 4 / 6,
  median_ttft_ms: 0,
  ttft_samples: 0,
  peer_count: 3,
  peer_median_failure_rate: 0.02,
  peer_median_ttft_ms: 4100,
  verdict: 'failing',
  error_codes: [
    { code: 'server_is_overloaded', count: 4, counted: true },
    { code: 'context_canceled', count: 2, counted: false },
  ],
};

const failing: AccountHealth = {
  auth_index: 'a1',
  provider: 'codex',
  auth_type: 'oauth',
  verdict: 'failing',
  verdict_model: 'gpt-6.3-astra',
  models: [astra],
};

const slow: AccountHealth = {
  auth_index: 'a2',
  provider: 'codex',
  auth_type: 'oauth',
  verdict: 'slow',
  verdict_model: 'gpt-6.3-astra',
  models: [
    {
      ...astra,
      requests: 20,
      failures: 0,
      failure_rate: 0,
      median_ttft_ms: 10300,
      ttft_samples: 12,
      verdict: 'slow',
      error_codes: [],
    },
  ],
};

let renderer: ReactTestRenderer | undefined;
let listeners: Record<string, Array<(event: unknown) => void>>;

beforeAll(async () => {
  await i18n.changeLanguage('en');
});
beforeEach(() => {
  listeners = {};
  vi.stubGlobal('document', {
    addEventListener: (type: string, fn: (event: unknown) => void) =>
      (listeners[type] ??= []).push(fn),
    removeEventListener: (type: string, fn: (event: unknown) => void) => {
      listeners[type] = (listeners[type] ?? []).filter((item) => item !== fn);
    },
  });
});
afterEach(async () => {
  await act(async () => renderer?.unmount());
  renderer = undefined;
  vi.unstubAllGlobals();
});

async function create_(
  element: Parameters<typeof create>[0],
  createNodeMock?: (node: ReactTestInstance) => unknown
) {
  await act(async () => {
    renderer = create(
      element,
      createNodeMock ? { createNodeMock: createNodeMock as never } : undefined
    );
  });
  return renderer!;
}

async function mount(element: Parameters<typeof create>[0]) {
  await act(async () => {
    renderer = create(element);
  });
  return renderer!;
}

function text(node: ReactTestInstance | string): string {
  if (typeof node === 'string') return node;
  return node.children.map((child) => text(child as ReactTestInstance | string)).join('');
}

const healthNodes = (root: ReactTestInstance) =>
  root.findAll((node) => typeof node.type === 'string' && node.props['data-health'] !== undefined);

describe('AccountHealthBadge', () => {
  test('renders failing badge', async () => {
    const { root } = await mount(createElement(AccountHealthBadge, { health: failing }));
    const [badge] = healthNodes(root);
    expect(badge.props['data-health']).toBe('failing');
    const label = text(badge);
    expect(label).toContain('67% fail');
    expect(label).toContain('astra');
    expect(label).not.toContain('gpt-6.3');
    expect(label).toContain('4/6');
  });

  test('renders slow badge', async () => {
    const { root } = await mount(createElement(AccountHealthBadge, { health: slow }));
    const [badge] = healthNodes(root);
    expect(badge.props['data-health']).toBe('slow');
    expect(text(badge)).toContain('10.3s vs 4.1s');
  });

  test('renders nothing for ok', async () => {
    const ok: AccountHealth = { ...failing, verdict: 'ok', verdict_model: undefined };
    const view = await mount(createElement(AccountHealthBadge, { health: ok }));
    expect(view.toJSON()).toBeNull();
  });

  test('opens popover with per-model table and codes, closes on Escape', async () => {
    const { root } = await mount(createElement(AccountHealthBadge, { health: failing }));
    const button = root.findByType('button');
    expect(button.props['aria-expanded']).toBe(false);
    expect(root.findAllByType('table')).toHaveLength(0);

    await act(async () => button.props.onClick());
    expect(root.findByType('button').props['aria-expanded']).toBe(true);
    const popover = text(root.findByType('table'));
    expect(popover).toContain('gpt-6.3-astra');
    const all = text(root.findByProps({ 'data-health-popover': '' }));
    expect(all).toContain('Last hour vs other accounts on the same model');
    expect(all).toContain('server_is_overloaded ×4');
    expect(all).toMatch(/context_canceled ×2 \(not counted\)/);
    expect(all).not.toMatch(/server_is_overloaded ×4 \(not counted\)/);

    await act(async () => listeners.keydown?.forEach((fn) => fn({ key: 'Escape' })));
    expect(root.findAllByType('table')).toHaveLength(0);
    expect(root.findByType('button').props['aria-expanded']).toBe(false);
    expect(listeners.keydown).toHaveLength(0);
    expect(listeners.mousedown).toHaveLength(0);
  });

  test('closes on an outside mousedown, keeps open for an inside one, cleans up on unmount', async () => {
    const inside = {};
    const view = await create_(createElement(AccountHealthBadge, { health: failing }), (node) =>
      node.type === 'span' ? { contains: (target: unknown) => target === inside } : null
    );
    const { root } = view;
    await act(async () => root.findByType('button').props.onClick());
    expect(listeners.mousedown).toHaveLength(1);

    await act(async () => listeners.mousedown.forEach((fn) => fn({ target: inside })));
    expect(root.findAllByType('table')).toHaveLength(1);

    await act(async () => listeners.mousedown.forEach((fn) => fn({ target: {} })));
    expect(root.findAllByType('table')).toHaveLength(0);
    expect(listeners.mousedown).toHaveLength(0);

    await act(async () => root.findByType('button').props.onClick());
    expect(listeners.mousedown).toHaveLength(1);
    await act(async () => view.unmount());
    expect(listeners.mousedown).toHaveLength(0);
    expect(listeners.keydown).toHaveLength(0);
  });

  test('closes when health stops being shown, and shows dashes without peers', async () => {
    const noPeers: AccountHealth = {
      ...failing,
      models: [{ ...astra, peer_count: 0, failure_rate: Number.NaN }],
    };
    const view = await create_(createElement(AccountHealthBadge, { health: noPeers }));
    await act(async () => view.root.findByType('button').props.onClick());
    const cells = view.root.findAllByType('td').map((cell) => text(cell));
    expect(cells).toEqual(['6', '4', '—', '—', '—', '—', 'failing']);
    expect(view.root.findByProps({ 'data-health-popover': '' }).props['aria-label']).toBe(
      'Last hour vs other accounts on the same model'
    );
    await act(async () =>
      view.update(createElement(AccountHealthBadge, { health: { ...noPeers, verdict: 'ok' } }))
    );
    expect(view.toJSON()).toBeNull();
    expect(listeners.mousedown).toHaveLength(0);
    await act(async () => view.update(createElement(AccountHealthBadge, { health: noPeers })));
    expect(view.root.findAllByType('table')).toHaveLength(0);
  });
});

describe('QuotaCompactCardItem health wiring', () => {
  const props = {
    entry: { file: { name: 'account-a.json', type: 'codex', authIndex: 'a1' }, type: 'codex' },
    quota: undefined,
    resolvedTheme: 'light',
    now: 0,
    showEmails: true,
    canRefresh: true,
    codexResetting: false,
    onRefresh: vi.fn(),
    onReset: vi.fn(),
  } as unknown as Parameters<typeof QuotaCompactCardItem>[0];

  test('renders no badge without health and no empty chips row', async () => {
    // kimi has no reserve control and no chips, so the row must not render empty.
    const kimi = {
      ...props,
      entry: { file: { name: 'k.json', type: 'kimi', authIndex: 'k1' }, type: 'kimi' },
    } as unknown as Parameters<typeof QuotaCompactCardItem>[0];
    const { root } = await mount(createElement(QuotaCompactCardItem, kimi));
    expect(healthNodes(root)).toHaveLength(0);
    expect(
      root.findAll(
        (node) => typeof node.type === 'string' && node.props['data-chips'] !== undefined
      )
    ).toHaveLength(0);
  });

  test('renders the badge in a chips row when health is set', async () => {
    const { root } = await mount(
      createElement(QuotaCompactCardItem, { ...props, health: failing })
    );
    expect(healthNodes(root)[0].props['data-health']).toBe('failing');
  });

  test('ok health on a bare card renders no badge and no chips row', async () => {
    const kimi = {
      ...props,
      health: { ...failing, verdict: 'ok', verdict_model: undefined },
      entry: { file: { name: 'k.json', type: 'kimi', authIndex: 'k1' }, type: 'kimi' },
    } as unknown as Parameters<typeof QuotaCompactCardItem>[0];
    const { root } = await mount(createElement(QuotaCompactCardItem, kimi));
    expect(healthNodes(root)).toHaveLength(0);
    expect(root.findAll((n) => n.props['data-chips'] !== undefined)).toHaveLength(0);
    const missing = { ...kimi, health: { ...failing, verdict_model: 'nope' } };
    await act(async () => renderer!.update(createElement(QuotaCompactCardItem, missing)));
    expect(root.findAll((n) => n.props['data-chips'] !== undefined)).toHaveLength(0);
  });

  test('renders the chips row for health alone', async () => {
    const kimi = {
      ...props,
      health: failing,
      entry: { file: { name: 'k.json', type: 'kimi', authIndex: 'k1' }, type: 'kimi' },
    } as unknown as Parameters<typeof QuotaCompactCardItem>[0];
    const { root } = await mount(createElement(QuotaCompactCardItem, kimi));
    expect(healthNodes(root)).toHaveLength(1);
  });

  test('renders same code counted and not counted without duplicate keys', async () => {
    const spy = vi.spyOn(console, 'error').mockImplementation(() => {});
    try {
      const both: AccountHealth = {
        ...failing,
        models: [
          {
            ...astra,
            error_codes: [
              { code: 'http_500', count: 3, counted: true },
              { code: 'http_500', count: 2, counted: false },
            ],
          },
        ],
      };
      const { root } = await mount(createElement(AccountHealthBadge, { health: both }));
      await act(async () => root.findByType('button').props.onClick());
      const all = text(root.findByProps({ 'data-health-popover': '' }));
      expect(all).toContain('http_500 ×3');
      expect(all).toMatch(/http_500 ×2 \(not counted\)/);
      const keyWarnings = spy.mock.calls.filter((args) =>
        args.some((arg) => typeof arg === 'string' && arg.includes('same key'))
      );
      expect(keyWarnings).toHaveLength(0);
    } finally {
      spy.mockRestore();
    }
  });
});
