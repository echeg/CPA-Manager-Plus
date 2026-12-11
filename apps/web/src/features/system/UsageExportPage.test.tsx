import { StrictMode } from 'react';
import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  USAGE_EXPORT_HOUR_TURN_DELAY_MS,
  USAGE_EXPORT_POLL_INTERVAL_MS,
  UsageExportPage,
} from './UsageExportPage';
import {
  UsageExportApiError,
  USAGE_EXPORT_ERROR_SERVICE_KEY_FOR_NEW_RECEIVER,
  USAGE_EXPORT_ERROR_SETTINGS_CHANGED,
  type UsageExportState,
} from './usageExportApi';

const mocks = vi.hoisted(() => ({
  get: vi.fn(),
  save: vi.fn(),
  run: vi.fn(),
  notify: vi.fn(),
  headerRefresh: vi.fn(),
  available: true,
}));
vi.mock('./usageExportApi', async (importOriginal) => ({
  ...(await importOriginal<typeof import('./usageExportApi')>()),
  getUsageExport: mocks.get,
  saveUsageExport: mocks.save,
  runUsageExport: mocks.run,
}));
vi.mock('@/hooks/useHeaderRefresh', () => ({ useHeaderRefresh: mocks.headerRefresh }));
vi.mock('@/stores', () => ({
  useAuthStore: (select: (s: unknown) => unknown) =>
    select({ isAuthenticated: true, managementKey: 'admin-key' }),
  useNotificationStore: () => ({ showNotification: mocks.notify }),
}));
vi.mock('@/hooks/usePanelFeatureAvailability', () => ({
  usePanelFeatureAvailability: () => ({
    managerServiceAvailable: mocks.available,
    managerServiceBase: mocks.available ? 'http://manager.test' : '',
  }),
}));
vi.mock('@/features/demo/demoMode', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/features/demo/demoMode')>()),
  isDemoMode: () => false,
}));
vi.mock('react-i18next', () => ({
  useTranslation: () => ({
    t: (key: string, values?: Record<string, unknown>) =>
      values ? key + ':' + JSON.stringify(values) : key,
    i18n: { language: 'en' },
  }),
}));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let renderer: ReactTestRenderer | undefined;

const state = (
  patch: {
    settings?: Partial<UsageExportState['settings']>;
    status?: Partial<UsageExportState['status']>;
  } = {}
): UsageExportState => ({
  settings: {
    enabled: true,
    receiver_base_url: 'https://billing.example.com',
    service_key_configured: true,
    service_key_unreadable: false,
    source: 'cpa-main',
    interval_minutes: 10,
    revision: 1,
    ...patch.settings,
  },
  status: {
    running: false,
    last_finished_at: null,
    last_success_at: null,
    last_error: '',
    last_run: null,
    backfill_from: null,
    backfill_until: null,
    backfill_expired: false,
    alias_sync: null,
    ...patch.status,
  },
});

beforeEach(() => {
  mocks.available = true;
  mocks.get.mockResolvedValue(state());
});
afterEach(async () => {
  if (renderer) await act(async () => renderer?.unmount());
  renderer = undefined;
  vi.resetAllMocks();
  vi.useRealTimers();
});

const text = (node: ReactTestInstance): string =>
  node.children.map((child) => (typeof child === 'string' ? child : text(child))).join('');
const root = () => renderer!.root;
const input = (id: string) => root().find((node) => node.type === 'input' && node.props.id === id);
const byTestId = (id: string) => root().find((node) => node.props['data-testid'] === id);
const queryTestId = (id: string) =>
  root().findAll((node) => node.props['data-testid'] === id && typeof node.type === 'string');
const button = (key: string) =>
  root().find((node) => node.type === 'button' && text(node).includes(key));
const inputComponent = (id: string) =>
  root().find((node) => typeof node.type === 'function' && node.props.id === id);

// strict renders under StrictMode, as main.tsx does, so React runs every
// state updater twice.
async function renderPage({ strict = false } = {}) {
  const page = (
    <MemoryRouter initialEntries={['/system/usage-export']}>
      <UsageExportPage />
    </MemoryRouter>
  );
  await act(async () => {
    renderer = create(strict ? <StrictMode>{page}</StrictMode> : page);
  });
}
async function type(id: string, value: string) {
  await act(async () => {
    input(id).props.onChange({ target: { value } });
  });
}
async function submit() {
  await act(async () => {
    root().findByType('form').props.onSubmit({ preventDefault: vi.fn() });
  });
}
// Fake timers on a clock well inside a UTC hour, so the re-read at the turn
// of the hour only happens when a test moves the clock there.
function useFakeClock(now = '2026-11-30T12:10:00Z') {
  vi.useFakeTimers();
  vi.setSystemTime(new Date(now));
}
async function advancePoll(ms = USAGE_EXPORT_POLL_INTERVAL_MS) {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
}
// A request answered when the test says so.
function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((done) => {
    resolve = done;
  });
  return { promise, resolve };
}
const running = (settings: Partial<UsageExportState['settings']> = {}) =>
  state({ settings, status: { running: true } });

describe('UsageExportPage', () => {
  it('loads and shows the settings without the key', async () => {
    await renderPage();
    expect(mocks.get).toHaveBeenCalledWith('http://manager.test', 'admin-key');
    expect(input('usage-export-receiver-url').props.value).toBe('https://billing.example.com');
    expect(input('usage-export-source').props.value).toBe('cpa-main');
    expect(input('usage-export-interval').props.value).toBe('10');
    expect(input('usage-export-service-key').props.value).toBe('');
    expect(input('usage-export-service-key').props.type).toBe('password');
    expect(text(byTestId('usage-export-key-badge'))).toBe('usage_export.service_key_configured');
    const toggle = root().find((node) => node.type === 'input' && node.props.type === 'checkbox');
    expect(toggle.props.checked).toBe(true);
    expect(mocks.headerRefresh).toHaveBeenLastCalledWith(expect.any(Function), true);
    expect(queryTestId('usage-export-key-unreadable')).toHaveLength(0);
  });

  it('saves the edited settings with a new key and resets the key field', async () => {
    mocks.save.mockResolvedValue(
      state({ settings: { receiver_base_url: 'https://other.example.com', interval_minutes: 15 } })
    );
    await renderPage();
    await type('usage-export-receiver-url', ' https://other.example.com ');
    await type('usage-export-service-key', 'new-secret');
    await type('usage-export-interval', '15');
    await submit();
    expect(mocks.save).toHaveBeenCalledWith('http://manager.test', 'admin-key', {
      enabled: true,
      receiver_base_url: 'https://other.example.com',
      service_key: 'new-secret',
      source: 'cpa-main',
      interval_minutes: 15,
      revision: 1,
    });
    expect(input('usage-export-service-key').props.value).toBe('');
    expect(input('usage-export-receiver-url').props.value).toBe('https://other.example.com');
    expect(mocks.notify).toHaveBeenCalledWith('usage_export.saved', 'success');
  });

  it('keeps the stored key when the key field is left empty', async () => {
    mocks.save.mockResolvedValue(state());
    await renderPage();
    await act(async () => {
      root()
        .find((node) => node.type === 'input' && node.props.type === 'checkbox')
        .props.onChange({ target: { checked: false } });
    });
    await submit();
    const sent = mocks.save.mock.calls[0][2];
    expect(sent).toEqual({
      enabled: false,
      receiver_base_url: 'https://billing.example.com',
      source: 'cpa-main',
      interval_minutes: 10,
      revision: 1,
    });
    expect(sent).not.toHaveProperty('service_key');
    expect(sent).not.toHaveProperty('clear_service_key');
  });

  it('sends clear_service_key after the clear action', async () => {
    mocks.save.mockResolvedValue(state({ settings: { service_key_configured: false } }));
    await renderPage();
    await act(async () => {
      button('usage_export.service_key_clear').props.onClick();
    });
    expect(input('usage-export-service-key').props.disabled).toBe(true);
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({ clear_service_key: true });
    expect(mocks.save.mock.calls[0][2]).not.toHaveProperty('service_key');
    expect(text(byTestId('usage-export-key-badge'))).toBe(
      'usage_export.service_key_not_configured'
    );
  });

  it('shows the last error and the warnings with their first hours', async () => {
    mocks.get.mockResolvedValue(
      state({
        status: {
          last_success_at: '2026-11-30T10:00:00Z',
          last_finished_at: '2026-11-30T11:00:00Z',
          last_error: 'receiver answered 401: unauthorized',
          last_run: {
            trigger: 'manual',
            hours: 7,
            rows_sent: 12,
            rows_changed: 3,
            skipped_keys: 2,
            invalid_rows: 1,
            first_invalid_bucket: '2026-11-30T05:00:00Z',
            incomplete_hours: 1,
            first_incomplete_bucket: '2026-11-30T06:00:00Z',
            first_skipped_bucket: null,
            expired_hours: 3,
          },
          backfill_from: '2026-11-15T04:00:00Z',
        },
      })
    );
    await renderPage();
    expect(text(byTestId('usage-export-last-error'))).toBe('receiver answered 401: unauthorized');
    expect(text(byTestId('usage-export-last-run'))).toContain('usage_export.trigger_manual');
    expect(text(byTestId('usage-export-last-run'))).toContain('"hours":7');
    expect(text(byTestId('usage-export-warning-skipped'))).toContain('"count":2');
    expect(text(byTestId('usage-export-warning-invalid'))).toContain('2026-11-30 05:00');
    expect(text(byTestId('usage-export-warning-incomplete'))).toContain('2026-11-30 06:00');
    // Hours that can no longer be sent offer no start hour.
    const expired = byTestId('usage-export-warning-expired');
    expect(text(expired)).toContain('usage_export.warning_expired_hours:{"count":3}');
    expect(
      expired.findAll(
        (node) => node.type === 'button' && text(node).includes('usage_export.use_as_start')
      )
    ).toHaveLength(0);
    expect(text(byTestId('usage-export-warning-capped'))).toContain('2026-11-15 04:00');

    const capped = byTestId('usage-export-warning-capped');
    await act(async () => {
      capped
        .find((node) => node.type === 'button' && text(node).includes('usage_export.use_as_start'))
        .props.onClick();
    });
    expect(input('usage-export-run-from').props.value).toBe('2026-11-15T04:00');
    expect(inputComponent('usage-export-run-from').props.hint).toContain('2026-11-15 04:00');
  });

  it('shows the notice when the stored key cannot be decrypted', async () => {
    mocks.get.mockResolvedValue(
      state({ settings: { service_key_configured: false, service_key_unreadable: true } })
    );
    await renderPage();
    expect(text(byTestId('usage-export-key-unreadable'))).toContain(
      'usage_export.service_key_unreadable'
    );
    expect(text(byTestId('usage-export-key-badge'))).toBe(
      'usage_export.service_key_not_configured'
    );
  });

  it('offers the clear action for a stored key that cannot be decrypted', async () => {
    mocks.get.mockResolvedValue(
      state({ settings: { service_key_configured: false, service_key_unreadable: true } })
    );
    mocks.save.mockResolvedValue(state({ settings: { service_key_configured: false } }));
    await renderPage();
    await act(async () => {
      button('usage_export.service_key_clear').props.onClick();
    });
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({ clear_service_key: true });
  });

  it('adds the expired note to the capped catch-up warning', async () => {
    mocks.get.mockResolvedValue(
      state({ status: { backfill_from: '2025-11-01T01:00:00Z', backfill_expired: true } })
    );
    await renderPage();
    const capped = text(byTestId('usage-export-warning-capped'));
    expect(capped).toContain('usage_export.warning_capped_expired');
    expect(capped).toContain('2025-11-01 01:00');
  });

  describe('alias sync row', () => {
    const aliasSync = (
      patch: Partial<NonNullable<UsageExportState['status']['alias_sync']>> = {}
    ): NonNullable<UsageExportState['status']['alias_sync']> => ({
      outcome: 'ok',
      code: '',
      at: '2026-12-10T10:00:00Z',
      sent: 3,
      filtered: 1,
      stored: 2,
      removed: 4,
      rejected: 0,
      receiver_base_url: 'https://receiver.example',
      source: 'cpa-main',
      ...patch,
    });
    const renderAliasSync = async (
      alias: UsageExportState['status']['alias_sync']
    ): Promise<string | null> => {
      mocks.get.mockResolvedValue(state({ status: { alias_sync: alias } }));
      await renderPage();
      const rows = queryTestId('usage-export-alias-sync');
      return rows.length ? text(rows[0]) : null;
    };

    it('is hidden while no alias sync ran for this receiver', async () => {
      expect(await renderAliasSync(null)).toBeNull();
      expect(text(root()).includes('usage_export.alias_sync.label')).toBe(false);
    });

    it.each(['ok', 'stale'] as const)('shows the time and counts for %s', async (outcome) => {
      const row = await renderAliasSync(aliasSync({ outcome }));
      expect(row).toContain('usage_export.alias_sync.outcome_' + outcome);
      expect(row).toContain('usage_export.alias_sync.counts');
      expect(row).toContain('"sent":3,"filtered":1,"stored":2,"removed":4');
      expect(row).not.toContain('usage_export.never');
      expect(text(root())).toContain('usage_export.alias_sync.label');
    });

    it.each([
      ['warning', 'not_supported'],
      ['warning', 'unavailable'],
      ['warning', 'aliases_rejected'],
      ['skipped', 'client_keys_unavailable'],
      ['skipped', 'too_many_aliases'],
    ] as const)('explains %s code %s with its own text', async (outcome, code) => {
      const row = await renderAliasSync(aliasSync({ outcome, code, rejected: 5 }));
      expect(row).toContain('usage_export.alias_sync.outcome_' + outcome);
      expect(row).toContain('usage_export.alias_sync.code_' + code);
      expect(row).not.toContain('usage_export.alias_sync.code_other');
      expect(row).not.toContain('usage_export.alias_sync.counts');
    });

    it('passes the rejected count to its explanation', async () => {
      const row = await renderAliasSync(
        aliasSync({ outcome: 'warning', code: 'aliases_rejected', rejected: 5 })
      );
      expect(row).toContain('"rejected":5');
    });

    it('names the HTTP status of any other receiver answer', async () => {
      const row = await renderAliasSync(aliasSync({ outcome: 'warning', code: 'http_502' }));
      expect(row).toContain('usage_export.alias_sync.code_http_status:{"status":"502"}');
      expect(row).not.toContain('usage_export.alias_sync.code_other');
    });

    it('falls back to a text naming an unexplained code', async () => {
      const row = await renderAliasSync(aliasSync({ outcome: 'warning', code: 'timeout' }));
      expect(row).toContain('usage_export.alias_sync.code_other:{"code":"timeout"}');
    });
  });

  it('refreshes an unedited form with settings changed elsewhere', async () => {
    await renderPage();
    mocks.get.mockResolvedValueOnce(state({ settings: { enabled: false, interval_minutes: 30 } }));
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;
    await act(async () => {
      await refresh();
    });
    const toggle = root().find((node) => node.type === 'input' && node.props.type === 'checkbox');
    expect(toggle.props.checked).toBe(false);
    expect(input('usage-export-interval').props.value).toBe('30');

    // An edited field stops following the server until a save; the others
    // still follow it.
    await type('usage-export-interval', '45');
    mocks.get.mockResolvedValueOnce(state({ settings: { enabled: true, interval_minutes: 5 } }));
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-interval').props.value).toBe('45');
    expect(
      root().find((node) => node.type === 'input' && node.props.type === 'checkbox').props.checked
    ).toBe(true);

    mocks.save.mockResolvedValue(state({ settings: { enabled: false, interval_minutes: 45 } }));
    await submit();
    mocks.get.mockResolvedValueOnce(state({ settings: { enabled: false, interval_minutes: 20 } }));
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-interval').props.value).toBe('20');
  });

  it('follows the server again once an edit is undone', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;
    const toggle = () =>
      root().find((node) => node.type === 'input' && node.props.type === 'checkbox');

    await type('usage-export-interval', '45');
    await type('usage-export-interval', '10');
    await type('usage-export-service-key', 'sk-typed');
    await type('usage-export-service-key', '');
    mocks.get.mockResolvedValueOnce(state({ settings: { enabled: false, interval_minutes: 10 } }));
    await act(async () => {
      await refresh();
    });
    expect(toggle().props.checked).toBe(false);

    // A save now writes the server's values, not the stale enabled flag.
    mocks.save.mockResolvedValue(state({ settings: { enabled: false } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({ enabled: false, interval_minutes: 10 });
  });

  it('refills an undone edit with settings a refresh brought in during the edit', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;
    const toggle = () =>
      root().find((node) => node.type === 'input' && node.props.type === 'checkbox');

    await type('usage-export-interval', '45');
    mocks.get.mockResolvedValueOnce(state({ settings: { enabled: false, interval_minutes: 10 } }));
    await act(async () => {
      await refresh();
    });
    // The edit is kept while it lasts; the untouched toggle follows the
    // server.
    expect(input('usage-export-interval').props.value).toBe('45');
    expect(toggle().props.checked).toBe(false);

    await type('usage-export-interval', '10');
    expect(input('usage-export-interval').props.value).toBe('10');
    expect(toggle().props.checked).toBe(false);

    // A save right after the undo writes the server's values, not the stale
    // enabled flag.
    mocks.save.mockResolvedValue(state({ settings: { enabled: false } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({ enabled: false, interval_minutes: 10 });
  });

  it('saves an edit with the fields another operator changed meanwhile', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-interval', '45');
    mocks.get.mockResolvedValueOnce(
      state({ settings: { enabled: false, source: 'cpa-other', interval_minutes: 10 } })
    );
    await act(async () => {
      await refresh();
    });

    mocks.save.mockResolvedValue(state({ settings: { enabled: false, interval_minutes: 45 } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      enabled: false,
      source: 'cpa-other',
      interval_minutes: 45,
    });
  });

  it('keeps an undone edit unedited under StrictMode', async () => {
    await renderPage({ strict: true });
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-interval', '45');
    mocks.get.mockResolvedValueOnce(state({ settings: { enabled: false, interval_minutes: 10 } }));
    await act(async () => {
      await refresh();
    });
    await type('usage-export-interval', '10');

    mocks.save.mockResolvedValue(state({ settings: { enabled: false } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({ enabled: false, interval_minutes: 10 });
  });

  it('counts an edit that matches the latest settings as unedited', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-interval', '4');
    mocks.get.mockResolvedValueOnce(state({ settings: { interval_minutes: 45 } }));
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-interval').props.value).toBe('4');

    await type('usage-export-interval', '45');
    mocks.get.mockResolvedValueOnce(state({ settings: { interval_minutes: 20 } }));
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-interval').props.value).toBe('20');
  });

  it('follows a refreshed field that an edit had matched', async () => {
    mocks.get.mockResolvedValueOnce(state({ settings: { enabled: false } }));
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;
    const toggle = () =>
      root().find((node) => node.type === 'input' && node.props.type === 'checkbox');

    await act(async () => {
      toggle().props.onChange({ target: { checked: true } });
    });
    expect(toggle().props.checked).toBe(true);
    // Someone else enables the export too: the edit is no edit any more.
    mocks.get.mockResolvedValueOnce(state({ settings: { enabled: true } }));
    await act(async () => {
      await refresh();
    });
    // So their later disable reaches the form.
    mocks.get.mockResolvedValueOnce(state({ settings: { enabled: false } }));
    await act(async () => {
      await refresh();
    });
    expect(toggle().props.checked).toBe(false);
  });

  it('discards a typed key when a refresh moves the receiver to another origin', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-service-key', 'sk-for-billing');
    // A path change on the same origin keeps the key.
    mocks.get.mockResolvedValueOnce(
      state({ settings: { receiver_base_url: 'https://billing.example.com/v2', revision: 2 } })
    );
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-service-key').props.value).toBe('sk-for-billing');

    // Another origin does not: saving would send the key to it.
    mocks.get.mockResolvedValueOnce(
      state({ settings: { receiver_base_url: 'https://other.example.com', revision: 3 } })
    );
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-service-key').props.value).toBe('');
    expect(inputComponent('usage-export-service-key').props.error).toBe(
      'usage_export.service_key_receiver_changed'
    );

    mocks.save.mockResolvedValue(
      state({ settings: { receiver_base_url: 'https://other.example.com' } })
    );
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      receiver_base_url: 'https://other.example.com',
      revision: 3,
    });
    expect(mocks.save.mock.calls[0][2]).not.toHaveProperty('service_key');
    expect(inputComponent('usage-export-service-key').props.error).toBeUndefined();
  });

  it('keeps a typed key for a receiver address the operator entered', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-receiver-url', 'https://mine.example.com');
    await type('usage-export-service-key', 'sk-for-mine');
    mocks.get.mockResolvedValueOnce(
      state({ settings: { receiver_base_url: 'https://other.example.com', revision: 2 } })
    );
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-receiver-url').props.value).toBe('https://mine.example.com');
    expect(input('usage-export-service-key').props.value).toBe('sk-for-mine');
    expect(inputComponent('usage-export-service-key').props.error).toBeUndefined();
  });

  it('discards a typed key when undoing an address edit shows another receiver', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-receiver-url', 'https://billing.example.com/v2');
    await type('usage-export-service-key', 'sk-for-billing');
    mocks.get.mockResolvedValueOnce(
      state({ settings: { receiver_base_url: 'https://other.example.com', revision: 2 } })
    );
    await act(async () => {
      await refresh();
    });
    // The edit still shows the operator's receiver, so the key stays.
    expect(input('usage-export-service-key').props.value).toBe('sk-for-billing');

    // Undoing it shows the other receiver: the key was not meant for it.
    await type('usage-export-receiver-url', 'https://billing.example.com');
    expect(input('usage-export-receiver-url').props.value).toBe('https://other.example.com');
    expect(input('usage-export-service-key').props.value).toBe('');
    expect(inputComponent('usage-export-service-key').props.error).toBe(
      'usage_export.service_key_receiver_changed'
    );

    mocks.save.mockResolvedValue(
      state({ settings: { receiver_base_url: 'https://other.example.com', revision: 3 } })
    );
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      receiver_base_url: 'https://other.example.com',
      revision: 2,
    });
    expect(mocks.save.mock.calls[0][2]).not.toHaveProperty('service_key');
  });

  it('ends a pending key removal once a refresh reports no stored key', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;
    const undoButtons = () =>
      root().findAll(
        (node) =>
          node.type === 'button' && text(node).includes('usage_export.service_key_clear_undo')
      );

    await act(async () => {
      button('usage_export.service_key_clear').props.onClick();
    });
    expect(input('usage-export-service-key').props.disabled).toBe(true);

    // Another operator removed the key: the removal is done.
    mocks.get.mockResolvedValueOnce(
      state({ settings: { service_key_configured: false, revision: 2 } })
    );
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-service-key').props.disabled).toBe(false);

    // A key saved later is not removed by an unrelated save.
    mocks.get.mockResolvedValueOnce(state({ settings: { revision: 3 } }));
    await act(async () => {
      await refresh();
    });
    expect(undoButtons()).toHaveLength(0);
    await type('usage-export-interval', '45');
    mocks.save.mockResolvedValue(state({ settings: { interval_minutes: 45, revision: 4 } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({ interval_minutes: 45, revision: 3 });
    expect(mocks.save.mock.calls[0][2]).not.toHaveProperty('clear_service_key');
  });

  it('counts a source edit that matches the latest settings once trimmed as unedited', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-source', 'cpa-east ');
    mocks.get.mockResolvedValueOnce(state({ settings: { source: 'cpa-east', revision: 2 } }));
    await act(async () => {
      await refresh();
    });
    mocks.get.mockResolvedValueOnce(state({ settings: { source: 'cpa-west', revision: 3 } }));
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-source').props.value).toBe('cpa-west');

    await type('usage-export-interval', '45');
    mocks.save.mockResolvedValue(state({ settings: { source: 'cpa-west', interval_minutes: 45 } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      source: 'cpa-west',
      interval_minutes: 45,
      revision: 3,
    });
  });

  // U+0085 is white space to the server (Go's strings.TrimSpace) but not to
  // String.prototype.trim, so an edit that only adds one saves the same
  // settings.
  it('follows a refreshed address once it changes when the edit only added white space the server trims', async () => {
    mocks.get.mockResolvedValue(
      state({ settings: { receiver_base_url: 'https://billing.example.com/v1' } })
    );
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-receiver-url', 'https://billing.example.com/v1\u0085');
    mocks.get.mockResolvedValueOnce(
      state({ settings: { receiver_base_url: 'https://billing.example.com/v2', revision: 2 } })
    );
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-receiver-url').props.value).toBe('https://billing.example.com/v2');

    await type('usage-export-interval', '45');
    mocks.save.mockResolvedValue(state({ settings: { revision: 3 } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      receiver_base_url: 'https://billing.example.com/v2',
      interval_minutes: 45,
      revision: 2,
    });
  });

  it('counts a source edit that only adds white space the server trims as unedited', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-source', 'cpa-main\u0085');
    mocks.get.mockResolvedValueOnce(state({ settings: { source: 'cpa-west', revision: 2 } }));
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-source').props.value).toBe('cpa-west');
  });

  it('saves the fields without the white space either the browser or the server trims', async () => {
    await renderPage();

    await type('usage-export-receiver-url', '\uFEFFhttps://billing.example.com/v3\u0085 ');
    await type('usage-export-source', '\u0085cpa-east ');
    await type('usage-export-service-key', '\u0085');
    mocks.save.mockResolvedValue(state());
    await submit();
    const saved = mocks.save.mock.calls[0][2];
    expect(saved).toMatchObject({
      receiver_base_url: 'https://billing.example.com/v3',
      source: 'cpa-east',
    });
    expect(saved).not.toHaveProperty('service_key');
  });

  it('follows a refreshed address that an edit only rewrote once it changes', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    // A refresh while the operator types keeps the text as typed.
    await type('usage-export-receiver-url', 'https://billing.example.com/');
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-receiver-url').props.value).toBe('https://billing.example.com/');

    await type('usage-export-receiver-url', 'https://billing.example.com/v1/');
    // Another operator saves the same receiver, which the server stores
    // without the trailing slash.
    mocks.get.mockResolvedValueOnce(
      state({ settings: { receiver_base_url: 'https://billing.example.com/v1', revision: 2 } })
    );
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-receiver-url').props.value).toBe('https://billing.example.com/v1/');

    // Then moves it: saving the old address would move it back.
    mocks.get.mockResolvedValueOnce(
      state({ settings: { receiver_base_url: 'https://billing.example.com/v2', revision: 3 } })
    );
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-receiver-url').props.value).toBe('https://billing.example.com/v2');

    await type('usage-export-interval', '45');
    mocks.save.mockResolvedValue(
      state({ settings: { receiver_base_url: 'https://billing.example.com/v2', revision: 4 } })
    );
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      receiver_base_url: 'https://billing.example.com/v2',
      interval_minutes: 45,
      revision: 3,
    });
  });

  it('follows a refreshed address once it changes when the edit only spelled its path unescaped', async () => {
    mocks.get.mockResolvedValue(
      state({ settings: { receiver_base_url: 'https://billing.example.com/caf%C3%A9' } })
    );
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    // The server stores /café as /caf%C3%A9, so the edit saves the same
    // address and is kept as typed while it stays.
    await type('usage-export-receiver-url', 'https://billing.example.com/café');
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-receiver-url').props.value).toBe('https://billing.example.com/café');

    mocks.get.mockResolvedValueOnce(
      state({ settings: { receiver_base_url: 'https://billing.example.com/v2', revision: 2 } })
    );
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-receiver-url').props.value).toBe('https://billing.example.com/v2');

    await type('usage-export-interval', '45');
    mocks.save.mockResolvedValue(state({ settings: { revision: 3 } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      receiver_base_url: 'https://billing.example.com/v2',
      interval_minutes: 45,
      revision: 2,
    });
  });

  it('follows a refreshed address once it changes when the edit only added a slash to an IPv6 receiver the browser would shorten', async () => {
    // The server keeps an IPv6 literal as typed, in lower case; the browser
    // would write this one as [2001:db8::1].
    mocks.get.mockResolvedValue(
      state({ settings: { receiver_base_url: 'https://[2001:db8:0:0::1]/v1' } })
    );
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-receiver-url', 'https://[2001:DB8:0:0::1]:0443/v1/');
    mocks.get.mockResolvedValueOnce(
      state({ settings: { receiver_base_url: 'https://[2001:db8:0:0::1]/v2', revision: 2 } })
    );
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-receiver-url').props.value).toBe('https://[2001:db8:0:0::1]/v2');

    await type('usage-export-interval', '45');
    mocks.save.mockResolvedValue(state({ settings: { revision: 3 } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      receiver_base_url: 'https://[2001:db8:0:0::1]/v2',
      interval_minutes: 45,
      revision: 2,
    });
  });

  it('keeps a typed key with an internationalized address the browser would map to the stored host', async () => {
    // The browser writes İ.example as xn--i-9bb.example, but the server
    // refuses it, so the edit is not the stored address and the key stays
    // with it instead of moving to the refreshed one.
    mocks.get.mockResolvedValue(
      state({ settings: { receiver_base_url: 'https://xn--i-9bb.example/v1' } })
    );
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-receiver-url', 'https://İ.example/v1');
    await type('usage-export-service-key', 'sk-typed');
    mocks.get.mockResolvedValueOnce(
      state({ settings: { receiver_base_url: 'https://xn--i-9bb.example/v2', revision: 2 } })
    );
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-receiver-url').props.value).toBe('https://İ.example/v1');
    expect(input('usage-export-service-key').props.value).toBe('sk-typed');

    mocks.save.mockResolvedValue(state({ settings: { revision: 3 } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      receiver_base_url: 'https://İ.example/v1',
      service_key: 'sk-typed',
      revision: 2,
    });
  });

  it('counts an interval edit undone to its old value as unedited once a refresh moved it', async () => {
    mocks.get.mockResolvedValue(state({ settings: { interval_minutes: 5 } }));
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-interval', '05');
    await type('usage-export-interval', '45');
    mocks.get.mockResolvedValueOnce(state({ settings: { interval_minutes: 20, revision: 2 } }));
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-interval').props.value).toBe('45');

    // A cleared field is still being typed.
    await type('usage-export-interval', '');
    expect(input('usage-export-interval').props.value).toBe('');

    // 05 saves as the 5 the field showed before the edit; saving it would
    // put the old schedule back over the refreshed one.
    await type('usage-export-interval', '05');
    expect(input('usage-export-interval').props.value).toBe('20');

    await type('usage-export-source', 'cpa-west');
    mocks.save.mockResolvedValue(state({ settings: { source: 'cpa-west', revision: 3 } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      source: 'cpa-west',
      interval_minutes: 20,
      revision: 2,
    });
  });

  it('follows a refreshed interval that an edit only rewrote once it changes', async () => {
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;

    await type('usage-export-interval', '05');
    mocks.get.mockResolvedValueOnce(state({ settings: { interval_minutes: 5, revision: 2 } }));
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-interval').props.value).toBe('05');

    mocks.get.mockResolvedValueOnce(state({ settings: { interval_minutes: 20, revision: 3 } }));
    await act(async () => {
      await refresh();
    });
    expect(input('usage-export-interval').props.value).toBe('20');
  });

  it('refreshes the form when the settings were saved elsewhere since it loaded', async () => {
    await renderPage();
    expect(mocks.get).toHaveBeenCalledTimes(1);

    await type('usage-export-interval', '45');
    mocks.save.mockRejectedValueOnce(
      new UsageExportApiError(
        'the settings were changed since they were loaded',
        409,
        USAGE_EXPORT_ERROR_SETTINGS_CHANGED
      )
    );
    mocks.get.mockResolvedValueOnce(state({ settings: { enabled: false, revision: 2 } }));
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      enabled: true,
      interval_minutes: 45,
      revision: 1,
    });
    expect(mocks.get).toHaveBeenCalledTimes(2);
    expect(text(byTestId('usage-export-save-error'))).toContain('usage_export.settings_changed');
    // The other save shows; the unsaved edit stays.
    expect(
      root().find((node) => node.type === 'input' && node.props.type === 'checkbox').props.checked
    ).toBe(false);
    expect(input('usage-export-interval').props.value).toBe('45');

    mocks.save.mockResolvedValueOnce(state({ settings: { enabled: false, interval_minutes: 45 } }));
    await submit();
    expect(mocks.save.mock.calls[1][2]).toMatchObject({
      enabled: false,
      interval_minutes: 45,
      revision: 2,
    });
  });

  it('re-reads the status after the turn of the UTC hour', async () => {
    useFakeClock('2026-11-30T12:59:50Z');
    mocks.get.mockResolvedValueOnce(
      state({
        status: {
          last_run: {
            trigger: 'schedule',
            hours: 7,
            rows_sent: 1,
            rows_changed: 1,
            skipped_keys: 0,
            invalid_rows: 1,
            first_invalid_bucket: '2025-10-27T13:00:00Z',
            incomplete_hours: 0,
            first_incomplete_bucket: null,
            first_skipped_bucket: null,
            expired_hours: 0,
          },
        },
      })
    );
    await renderPage();
    expect(queryTestId('usage-export-warning-invalid')).toHaveLength(1);
    expect(button('usage_export.use_as_start')).toBeTruthy();

    // The hour turned: the server no longer names the aged hour.
    await advancePoll(10_000);
    expect(mocks.get).toHaveBeenCalledTimes(1);
    await advancePoll(USAGE_EXPORT_HOUR_TURN_DELAY_MS);
    expect(mocks.get).toHaveBeenCalledTimes(2);
    expect(queryTestId('usage-export-warning-invalid')).toHaveLength(0);

    // And again after the next turn.
    await advancePoll(60 * 60 * 1000);
    expect(mocks.get).toHaveBeenCalledTimes(3);
  });

  it('keeps the re-read after the hour turn when another read lands just after it', async () => {
    useFakeClock('2026-11-30T12:59:50Z');
    await renderPage();
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;
    expect(mocks.get).toHaveBeenCalledTimes(1);

    // A read answered at 13:00:01 may have been read before the turn.
    await advancePoll(11_000);
    mocks.get.mockResolvedValueOnce(state());
    await act(async () => {
      await refresh();
    });
    expect(mocks.get).toHaveBeenCalledTimes(2);

    await advancePoll(USAGE_EXPORT_HOUR_TURN_DELAY_MS);
    expect(mocks.get).toHaveBeenCalledTimes(3);
  });

  it('shows the server error when a changed receiver address needs the key again', async () => {
    mocks.save.mockRejectedValue(
      new UsageExportApiError(
        'a new receiver address needs the service key',
        400,
        USAGE_EXPORT_ERROR_SERVICE_KEY_FOR_NEW_RECEIVER
      )
    );
    await renderPage();
    await type('usage-export-receiver-url', 'https://elsewhere.example.com');
    await submit();
    expect(text(byTestId('usage-export-save-error'))).toContain(
      'a new receiver address needs the service key'
    );
    expect(inputComponent('usage-export-service-key').props.error).toBe(
      'usage_export.service_key_new_receiver'
    );
    // The edit is kept so the operator only has to add the key.
    expect(input('usage-export-receiver-url').props.value).toBe('https://elsewhere.example.com');
    await type('usage-export-service-key', 'k');
    expect(queryTestId('usage-export-save-error')).toHaveLength(0);
  });

  it('shows a load error from the server', async () => {
    mocks.get.mockRejectedValue(new UsageExportApiError('storage unavailable', 503));
    await renderPage();
    expect(text(byTestId('usage-export-load-error'))).toContain('storage unavailable');
    expect(input('usage-export-receiver-url').props.disabled).toBe(true);
  });

  it('renders nothing network-bound when Manager Server is unavailable', async () => {
    mocks.available = false;
    await renderPage();
    expect(mocks.get).not.toHaveBeenCalled();
    expect(text(byTestId('usage-export-unavailable'))).toContain('usage_export.unavailable');
    expect(root().findAllByType('form')).toHaveLength(0);
    expect(mocks.headerRefresh).toHaveBeenLastCalledWith(expect.any(Function), false);
  });

  it('sends a manual run from the chosen hour floored to UTC', async () => {
    mocks.run.mockResolvedValue(state());
    await renderPage();
    await type('usage-export-run-from', '2026-11-01T05:30');
    expect(inputComponent('usage-export-run-from').props.hint).toContain('2026-11-01 05:00');
    await act(async () => {
      button('usage_export.send_now').props.onClick();
    });
    expect(mocks.run).toHaveBeenCalledWith(
      'http://manager.test',
      'admin-key',
      '2026-11-01T05:00:00Z'
    );
    expect(mocks.notify).toHaveBeenCalledWith('usage_export.run_started', 'success');
  });

  it('shows the server message when a run cannot start', async () => {
    mocks.run.mockRejectedValue(new UsageExportApiError('a run is already in progress', 409));
    await renderPage();
    await act(async () => {
      button('usage_export.send_now').props.onClick();
    });
    expect(mocks.run).toHaveBeenCalledWith('http://manager.test', 'admin-key', undefined);
    expect(text(byTestId('usage-export-run-error'))).toContain('a run is already in progress');
  });

  it('polls the status while a run is in progress and stops when it finishes', async () => {
    useFakeClock();
    mocks.run.mockResolvedValue(state({ status: { running: true } }));
    await renderPage();
    expect(mocks.get).toHaveBeenCalledTimes(1);

    mocks.get
      .mockResolvedValueOnce(state({ status: { running: true } }))
      .mockResolvedValueOnce(
        state({ status: { running: false, last_success_at: '2026-11-30T12:00:00Z' } })
      );
    await act(async () => {
      button('usage_export.send_now').props.onClick();
    });
    expect(mocks.run).toHaveBeenCalledTimes(1);
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.running');
    expect(button('usage_export.sending').props.disabled).toBe(true);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(USAGE_EXPORT_POLL_INTERVAL_MS);
    });
    expect(mocks.get).toHaveBeenCalledTimes(2);
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.running');

    await act(async () => {
      await vi.advanceTimersByTimeAsync(USAGE_EXPORT_POLL_INTERVAL_MS);
    });
    expect(mocks.get).toHaveBeenCalledTimes(3);
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.idle');

    await act(async () => {
      await vi.advanceTimersByTimeAsync(USAGE_EXPORT_POLL_INTERVAL_MS * 5);
    });
    expect(mocks.get).toHaveBeenCalledTimes(3);
  });

  it('keeps polling after a failed poll until the run finishes', async () => {
    useFakeClock();
    mocks.get
      .mockResolvedValueOnce(running())
      .mockRejectedValueOnce(new UsageExportApiError('Network Error'))
      .mockResolvedValueOnce(running())
      .mockResolvedValueOnce(
        state({ status: { running: false, last_success_at: '2026-11-30T12:00:00Z' } })
      );
    await renderPage();
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.running');

    await advancePoll();
    expect(mocks.get).toHaveBeenCalledTimes(2);
    expect(text(byTestId('usage-export-load-error'))).toContain('Network Error');
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.running');

    await advancePoll();
    expect(mocks.get).toHaveBeenCalledTimes(3);
    expect(queryTestId('usage-export-load-error')).toHaveLength(0);
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.running');

    await advancePoll();
    expect(mocks.get).toHaveBeenCalledTimes(4);
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.idle');

    await advancePoll(USAGE_EXPORT_POLL_INTERVAL_MS * 5);
    expect(mocks.get).toHaveBeenCalledTimes(4);
  });

  it('applies a save answered after a poll and drops a read older than the save', async () => {
    useFakeClock();
    mocks.get.mockResolvedValueOnce(running());
    await renderPage();

    // Remove the key and edit the source; a poll answers while the save is open.
    const firstSave = deferred<UsageExportState>();
    mocks.save.mockReturnValueOnce(firstSave.promise);
    await act(async () => {
      button('usage_export.service_key_clear').props.onClick();
    });
    await type('usage-export-source', ' cpa-new ');
    await submit();
    expect(mocks.save.mock.calls[0][2]).toMatchObject({
      clear_service_key: true,
      source: 'cpa-new',
    });
    mocks.get.mockResolvedValueOnce(running());
    await advancePoll();
    expect(mocks.get).toHaveBeenCalledTimes(2);
    expect(input('usage-export-source').props.value).toBe(' cpa-new ');

    await act(async () => {
      firstSave.resolve(running({ service_key_configured: false, source: 'cpa-new' }));
    });
    expect(text(byTestId('usage-export-key-badge'))).toBe(
      'usage_export.service_key_not_configured'
    );
    expect(input('usage-export-source').props.value).toBe('cpa-new');
    expect(input('usage-export-service-key').props.disabled).toBe(false);
    expect(inputComponent('usage-export-service-key').props.hint).toBeUndefined();

    // A poll that started before the next save answers after it: the save wins.
    await type('usage-export-service-key', 'new-secret');
    const stalePoll = deferred<UsageExportState>();
    mocks.get.mockReturnValueOnce(stalePoll.promise);
    await advancePoll();
    expect(mocks.get).toHaveBeenCalledTimes(3);
    mocks.save.mockResolvedValueOnce(running({ source: 'cpa-new' }));
    await submit();
    expect(mocks.save.mock.calls[1][2]).toMatchObject({ service_key: 'new-secret' });
    expect(input('usage-export-service-key').props.value).toBe('');
    expect(text(byTestId('usage-export-key-badge'))).toBe('usage_export.service_key_configured');

    await act(async () => {
      stalePoll.resolve(running({ service_key_configured: false, source: 'cpa-new' }));
    });
    expect(text(byTestId('usage-export-key-badge'))).toBe('usage_export.service_key_configured');

    // The dropped read does not end the polling.
    mocks.get.mockResolvedValueOnce(state({ settings: { source: 'cpa-new' } }));
    await advancePoll();
    expect(mocks.get).toHaveBeenCalledTimes(4);
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.idle');
  });

  it('applies a run start answered after a refresh and keeps unsaved edits while polling', async () => {
    useFakeClock();
    await renderPage();
    await type('usage-export-receiver-url', 'https://draft.example.com');

    const started = deferred<UsageExportState>();
    mocks.run.mockReturnValueOnce(started.promise);
    await act(async () => {
      button('usage_export.send_now').props.onClick();
    });
    // The header refresh answers before the run start does.
    const refresh = mocks.headerRefresh.mock.lastCall?.[0] as () => Promise<void>;
    await act(async () => {
      await refresh();
    });
    expect(mocks.get).toHaveBeenCalledTimes(2);
    await act(async () => {
      started.resolve(running());
    });
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.running');

    mocks.get.mockResolvedValueOnce(running());
    await advancePoll();
    expect(mocks.get).toHaveBeenCalledTimes(3);
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.running');
    expect(input('usage-export-receiver-url').props.value).toBe('https://draft.example.com');

    await advancePoll();
    expect(mocks.get).toHaveBeenCalledTimes(4);
    expect(text(byTestId('usage-export-running'))).toBe('usage_export.idle');
    expect(input('usage-export-receiver-url').props.value).toBe('https://draft.example.com');
  });
});
