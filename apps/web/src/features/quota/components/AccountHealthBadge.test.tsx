import { createElement, type ReactNode } from 'react';
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeAll, describe, expect, test, vi } from 'vitest';
import i18n from '@/i18n';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import type { AccountHealth, AccountHealthModel } from '@/services/api/usageService';
import { AccountHealthBadge } from './AccountHealthBadge';
import { QuotaCompactCardItem } from './QuotaCompactCardItem';

// The real Modal portals into document.body; the test renderer has no DOM.
vi.mock('@/components/ui/Modal', () => ({
  Modal: ({ open, title, children }: { open: boolean; title: ReactNode; children: ReactNode }) =>
    open ? createElement('section', { 'data-modal': true }, title, children) : null,
}));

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

beforeAll(async () => {
  await i18n.changeLanguage('en');
});
afterEach(async () => {
  await act(async () => renderer?.unmount());
  renderer = undefined;
});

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
const dialog = (root: ReactTestInstance) => root.findByProps({ 'data-modal': true });
const openDialog = (root: ReactTestInstance) =>
  act(async () => root.findByProps({ 'data-health': 'failing' }).props.onClick());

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

  test('opens a centered dialog with the per-model table and codes, closes via onClose', async () => {
    const { root } = await mount(createElement(AccountHealthBadge, { health: failing }));
    expect(root.findAll((n) => n.props['data-modal'] === true)).toHaveLength(0);

    await openDialog(root);
    expect(root.findByProps({ 'data-health': 'failing' }).props['aria-expanded']).toBe(true);
    const all = text(dialog(root));
    expect(all).toContain('Last hour vs other accounts on the same model');
    expect(text(root.findByType('table'))).toContain('gpt-6.3-astra');
    expect(all).toContain('server_is_overloaded ×4');
    expect(all).toMatch(/context_canceled ×2 \(not counted\)/);
    expect(all).not.toMatch(/server_is_overloaded ×4 \(not counted\)/);

    const modal = root.find((n) => typeof n.type === 'function' && 'onClose' in n.props);
    await act(async () => modal.props.onClose());
    expect(root.findAll((n) => n.props['data-modal'] === true)).toHaveLength(0);
  });

  test('closes when health stops being shown, and shows dashes without peers', async () => {
    const noPeers: AccountHealth = {
      ...failing,
      models: [{ ...astra, peer_count: 0, failure_rate: Number.NaN }],
    };
    const view = await mount(createElement(AccountHealthBadge, { health: noPeers }));
    await openDialog(view.root);
    const cells = view.root.findAllByType('td').map((cell) => text(cell));
    expect(cells).toEqual(['6', '4', '—', '—', '—', '—', 'failing']);
    await act(async () =>
      view.update(createElement(AccountHealthBadge, { health: { ...noPeers, verdict: 'ok' } }))
    );
    expect(view.toJSON()).toBeNull();
    await act(async () => view.update(createElement(AccountHealthBadge, { health: noPeers })));
    expect(view.root.findAll((n) => n.props['data-modal'] === true)).toHaveLength(0);
  });

  test('has no enable switch without a handler', async () => {
    const { root } = await mount(createElement(AccountHealthBadge, { health: failing }));
    await openDialog(root);
    expect(root.findAllByType(ToggleSwitch)).toHaveLength(0);
  });

  test('switching the account off calls onSetDisabled(true) and locks the switch while saving', async () => {
    let finish: () => void = () => {};
    const onSetDisabled = vi.fn(
      () =>
        new Promise<void>((resolve) => {
          finish = resolve;
        })
    );
    const { root } = await mount(
      createElement(AccountHealthBadge, { health: failing, disabled: false, onSetDisabled })
    );
    await openDialog(root);
    const toggle = root.findByType(ToggleSwitch);
    expect(toggle.props.checked).toBe(true);
    expect(text(dialog(root))).toContain('Account enabled');

    await act(async () => toggle.props.onChange(false));
    expect(onSetDisabled).toHaveBeenCalledWith(true);
    expect(root.findByType(ToggleSwitch).props.disabled).toBe(true);
    await act(async () => finish());
    expect(root.findByType(ToggleSwitch).props.disabled).toBe(false);
  });

  test('a disabled account turns on with onSetDisabled(false)', async () => {
    const onSetDisabled = vi.fn().mockResolvedValue(undefined);
    const { root } = await mount(
      createElement(AccountHealthBadge, { health: failing, disabled: true, onSetDisabled })
    );
    await openDialog(root);
    expect(root.findByType(ToggleSwitch).props.checked).toBe(false);
    await act(async () => root.findByType(ToggleSwitch).props.onChange(true));
    expect(onSetDisabled).toHaveBeenCalledWith(false);
  });

  test('shows the error next to the switch when the status call fails', async () => {
    const onSetDisabled = vi.fn().mockRejectedValue(new Error('credential not found'));
    const { root } = await mount(
      createElement(AccountHealthBadge, { health: failing, onSetDisabled })
    );
    await openDialog(root);
    await act(async () => root.findByType(ToggleSwitch).props.onChange(false));
    expect(text(root.findByProps({ role: 'alert' }))).toBe('credential not found');
    expect(root.findByType(ToggleSwitch).props.disabled).toBe(false);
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
      const all = text(dialog(root));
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

  test('a disabled credential card shows the disabled bar and turns back on', async () => {
    const onSetDisabled = vi.fn().mockResolvedValue(undefined);
    const off = {
      ...props,
      onSetDisabled,
      entry: {
        file: { name: 'account-a.json', type: 'codex', authIndex: 'a1', disabled: true },
        type: 'codex',
      },
    } as unknown as Parameters<typeof QuotaCompactCardItem>[0];
    const { root } = await mount(createElement(QuotaCompactCardItem, off));
    const bar = root.findByProps({ 'data-disabled-bar': '' });
    expect(text(bar)).toContain('Disabled');
    await act(async () => root.findByProps({ 'data-enable-credential': '' }).props.onClick());
    expect(onSetDisabled).toHaveBeenCalledWith(false);
  });

  test('an enabled credential card has no disabled bar', async () => {
    const { root } = await mount(createElement(QuotaCompactCardItem, props));
    expect(root.findAll((n) => n.props['data-disabled-bar'] !== undefined)).toHaveLength(0);
  });

  test('a disabled codex card offers a test; a disabled card of another provider does not', async () => {
    const offCodex = {
      ...props,
      entry: {
        file: { name: 'account-a.json', type: 'codex', authIndex: 'a1', disabled: true },
        type: 'codex',
      },
    } as unknown as Parameters<typeof QuotaCompactCardItem>[0];
    const { root } = await mount(createElement(QuotaCompactCardItem, offCodex));
    expect(root.findAll((n) => n.props['data-test-credential'] !== undefined)).toHaveLength(1);

    const offKimi = {
      ...props,
      entry: {
        file: { name: 'k.json', type: 'kimi', authIndex: 'k1', disabled: true },
        type: 'kimi',
      },
    } as unknown as Parameters<typeof QuotaCompactCardItem>[0];
    await act(async () => renderer!.update(createElement(QuotaCompactCardItem, offKimi)));
    expect(root.findAll((n) => n.props['data-test-credential'] !== undefined)).toHaveLength(0);
  });
});
