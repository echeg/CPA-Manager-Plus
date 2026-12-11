import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ALERTS_STATUS_POLL_INTERVAL_MS, AlertsPage } from './AlertsPage';
import { AlertsApiError, type AlertSettings, type AlertStatus } from './alertsApi';

const mocks = vi.hoisted(() => ({
  getSettings: vi.fn(),
  saveSettings: vi.fn(),
  getStatus: vi.fn(),
  sendTest: vi.fn(),
  notify: vi.fn(),
  headerRefresh: vi.fn(),
  available: true,
}));
vi.mock('./alertsApi', async (importOriginal) => ({
  ...(await importOriginal<typeof import('./alertsApi')>()),
  getAlertSettings: mocks.getSettings,
  saveAlertSettings: mocks.saveSettings,
  getAlertStatus: mocks.getStatus,
  sendAlertTest: mocks.sendTest,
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

const settings = (patch: Partial<AlertSettings> = {}): AlertSettings => ({
  enabled: true,
  bot_token_set: true,
  bot_token_unreadable: false,
  chat_id: '-1001234567890',
  language: 'ru',
  capacity_threshold: 1,
  forecast_horizon_hours: 12,
  down_after_minutes: 5,
  fallback_quiet_minutes: 15,
  kinds: { down: true, capacity: true, forecast: true, fallback: true, cpa_unreachable: true },
  revision: 3,
  ...patch,
});

const NOW = Date.parse('2026-12-11T12:00:00Z');

const status = (patch: Partial<AlertStatus> = {}): AlertStatus => ({
  firing: [
    {
      key: 'capacity:claude',
      kind: 'capacity',
      severity: 'critical',
      fired_at_ms: NOW - 3_600_000,
      data: { provider: 'claude', available: 0, total: 7 },
    },
    {
      key: 'down:codex:abc123',
      kind: 'down',
      severity: 'warning',
      fired_at_ms: NOW - 600_000,
      data: { provider: 'codex', auth_index: 'abc123', label: 'team@example.com' },
    },
  ],
  history: [
    {
      at_ms: NOW - 600_000,
      key: 'down:codex:abc123',
      kind: 'down',
      severity: 'warning',
      transition: 'fired',
      sent: true,
      send_error: '',
    },
    {
      at_ms: NOW - 3_600_000,
      key: 'capacity:claude',
      kind: 'capacity',
      severity: 'critical',
      transition: 'escalated',
      sent: false,
      send_error: 'telegram: chat not found',
    },
  ],
  forecast: {
    claude: {
      state: 'ok',
      eta_ms: NOW + 5 * 3_600_000,
      remaining_weighted_percent: 12.345,
      burn_per_hour: 2.5,
    },
    codex: { state: 'insufficient_data', eta_ms: 0, remaining_weighted_percent: 0, burn_per_hour: 0 },
  },
  pending_count: 2,
  last_poll_at_ms: NOW - 30_000,
  last_poll_error: '',
  last_send: { at_ms: NOW - 600_000, ok: true, error: '' },
  ...patch,
});

beforeEach(() => {
  mocks.available = true;
  mocks.getSettings.mockResolvedValue(settings());
  mocks.getStatus.mockResolvedValue(status());
  vi.useFakeTimers({ shouldAdvanceTime: false });
  vi.setSystemTime(NOW);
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
const byTestId = (id: string) =>
  root().find((node) => node.props['data-testid'] === id && typeof node.type === 'string');
const queryTestId = (id: string) =>
  root().findAll((node) => node.props['data-testid'] === id && typeof node.type === 'string');
const button = (key: string) =>
  root().find((node) => node.type === 'button' && text(node).includes(key));
const checkbox = (label: string) =>
  root().find(
    (node) =>
      node.type === 'input' && node.props.type === 'checkbox' && node.props['aria-label'] === label
  );

async function renderPage() {
  await act(async () => {
    renderer = create(
      <MemoryRouter initialEntries={['/system/alerts']}>
        <AlertsPage />
      </MemoryRouter>
    );
  });
}
async function type(id: string, value: string) {
  await act(async () => {
    input(id).props.onChange({ target: { value } });
  });
}
async function toggle(label: string, checked: boolean) {
  await act(async () => {
    checkbox(label).props.onChange({ target: { checked } });
  });
}
async function submit() {
  await act(async () => {
    root().findByType('form').props.onSubmit({ preventDefault: vi.fn() });
  });
}
async function clickTest() {
  await act(async () => {
    byTestId('alerts-test').props.onClick();
  });
}
// Runs the refresh the page handed to the header refresh button.
async function refreshFromHeader() {
  await act(async () => {
    void mocks.headerRefresh.mock.lastCall![0]();
  });
}
async function unmount() {
  await act(async () => renderer?.unmount());
  renderer = undefined;
}

// A promise the test settles by hand, to answer a request at a chosen moment.
function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

describe('AlertsPage', () => {
  it('renders the settings without the token and the status', async () => {
    await renderPage();
    expect(mocks.getSettings).toHaveBeenCalledWith('http://manager.test', 'admin-key');
    expect(mocks.getStatus).toHaveBeenCalledWith('http://manager.test', 'admin-key');
    expect(input('alerts-chat-id').props.value).toBe('-1001234567890');
    expect(input('alerts-capacity-threshold').props.value).toBe('1');
    expect(input('alerts-forecast-horizon').props.value).toBe('12');
    expect(input('alerts-down-after').props.value).toBe('5');
    expect(input('alerts-fallback-quiet').props.value).toBe('15');
    expect(checkbox('alerts.enabled').props.checked).toBe(true);
    expect(checkbox('alerts.kinds.fallback').props.checked).toBe(true);
    expect(text(byTestId('alerts-token-badge'))).toBe('alerts.bot_token_set');
    expect(queryTestId('alerts-token-unreadable')).toHaveLength(0);
    expect(mocks.headerRefresh).toHaveBeenLastCalledWith(expect.any(Function), true);

    expect(text(byTestId('alerts-pending'))).toBe('2');
    expect(text(byTestId('alerts-last-poll'))).toContain('alerts.last_poll_at');
    expect(text(byTestId('alerts-last-send'))).toContain('alerts.last_send_ok');
    expect(text(byTestId('alerts-forecast-claude'))).toContain(
      'alerts.forecast.ok:{"provider":"alerts.providers.claude","eta":"5usage_stats.duration_unit_h:{\\"defaultValue\\":\\"h\\"}"}'
    );
    expect(text(byTestId('alerts-forecast-claude'))).toContain(
      'alerts.forecast.details:{"percent":"12.3","burn":"2.5"}'
    );
    expect(text(byTestId('alerts-forecast-codex'))).toBe(
      'alerts.forecast.insufficient_data:{"provider":"alerts.providers.codex"}'
    );

    const firing = text(byTestId('alerts-firing'));
    expect(firing).toContain('alerts.kinds.capacity');
    expect(firing).toContain('alerts.severities.critical');
    expect(firing).toContain('alerts.providers.codex · team@example.com');
    const history = text(byTestId('alerts-history'));
    expect(history).toContain('alerts.transitions.escalated');
    expect(history).toContain('alerts.providers.codex · abc123');
    expect(history).toContain('alerts.delivery_sent');
    expect(history).toContain('alerts.delivery_failed:{"error":"telegram: chat not found"}');
  });

  it('shows the horizon for a forecast that does not run out and the empty tables', async () => {
    mocks.getSettings.mockResolvedValue(settings({ forecast_horizon_hours: 24 }));
    mocks.getStatus.mockResolvedValue(
      status({
        firing: [],
        history: [],
        forecast: {
          claude: {
            state: 'not_within_horizon',
            eta_ms: 0,
            remaining_weighted_percent: 80,
            burn_per_hour: 0,
          },
          codex: {
            state: 'insufficient_data',
            eta_ms: 0,
            remaining_weighted_percent: 0,
            burn_per_hour: 0,
          },
        },
        last_poll_at_ms: 0,
        last_poll_error: 'GET /v8/management/credentials: status 401',
        last_send: { at_ms: NOW, ok: false, error: 'telegram: bot was blocked' },
      })
    );
    await renderPage();
    expect(text(byTestId('alerts-forecast-claude'))).toContain(
      'alerts.forecast.not_within_horizon:{"provider":"alerts.providers.claude","hours":24}'
    );
    expect(text(byTestId('alerts-firing-empty'))).toBe('alerts.firing_empty');
    expect(text(byTestId('alerts-history-empty'))).toBe('alerts.history_empty');
    expect(text(byTestId('alerts-last-poll'))).toContain('alerts.never');
    expect(text(byTestId('alerts-last-poll'))).toContain('status 401');
    expect(text(byTestId('alerts-last-send'))).toContain('alerts.last_send_failed');
    expect(text(byTestId('alerts-last-send'))).toContain('telegram: bot was blocked');
  });

  it('saves the edited settings with the revision and a new token', async () => {
    mocks.saveSettings.mockResolvedValue(
      settings({ chat_id: '@alerts', capacity_threshold: 2, revision: 4 })
    );
    await renderPage();
    await type('alerts-bot-token', ' 123456:ABC-def ');
    await type('alerts-chat-id', ' @alerts ');
    await type('alerts-capacity-threshold', '2');
    await type('alerts-down-after', '');
    await toggle('alerts.kinds.forecast', false);
    await submit();
    expect(mocks.saveSettings).toHaveBeenCalledWith('http://manager.test', 'admin-key', {
      revision: 3,
      enabled: true,
      bot_token: '123456:ABC-def',
      chat_id: '@alerts',
      language: 'ru',
      capacity_threshold: 2,
      forecast_horizon_hours: 12,
      down_after_minutes: undefined,
      fallback_quiet_minutes: 15,
      kinds: { down: true, capacity: true, forecast: false, fallback: true, cpa_unreachable: true },
    });
    expect(mocks.notify).toHaveBeenCalledWith('alerts.saved', 'success');
    // The saved settings replace the form; the token field is empty again.
    expect(input('alerts-bot-token').props.value).toBe('');
    expect(input('alerts-chat-id').props.value).toBe('@alerts');
    expect(input('alerts-capacity-threshold').props.value).toBe('2');
  });

  it('keeps the stored token when the field is empty and clears it on request', async () => {
    mocks.saveSettings.mockResolvedValue(settings());
    await renderPage();
    await toggle('alerts.enabled', false);
    await submit();
    const kept = mocks.saveSettings.mock.calls[0][2];
    expect(kept.enabled).toBe(false);
    expect(kept).not.toHaveProperty('bot_token');
    expect(kept).not.toHaveProperty('clear_bot_token');

    mocks.saveSettings.mockResolvedValue(settings({ bot_token_set: false, enabled: false }));
    await act(async () => {
      button('alerts.bot_token_clear').props.onClick();
    });
    expect(input('alerts-bot-token').props.disabled).toBe(true);
    await submit();
    expect(mocks.saveSettings.mock.calls[1][2]).toMatchObject({ clear_bot_token: true });
    expect(mocks.saveSettings.mock.calls[1][2]).not.toHaveProperty('bot_token');
    expect(text(byTestId('alerts-token-badge'))).toBe('alerts.bot_token_not_set');
  });

  it('never prefills the token field', async () => {
    await renderPage();
    const token = input('alerts-bot-token');
    expect(token.props.value).toBe('');
    expect(token.props.type).toBe('password');
    expect(token.props.autoComplete).toBe('new-password');
    // The settings answer has no token, and nothing on the page shows one.
    expect(JSON.stringify(renderer!.toJSON())).not.toContain('123456:');
  });

  it('warns about an unreadable token and offers to clear it', async () => {
    mocks.getSettings.mockResolvedValue(
      settings({ bot_token_set: false, bot_token_unreadable: true })
    );
    await renderPage();
    expect(text(byTestId('alerts-token-unreadable'))).toContain('alerts.bot_token_unreadable');
    expect(text(byTestId('alerts-token-badge'))).toBe('alerts.bot_token_not_set');
    expect(button('alerts.bot_token_clear')).toBeTruthy();
  });

  it('shows the conflict message and the settings saved meanwhile under the edits', async () => {
    mocks.saveSettings.mockRejectedValue(
      new AlertsApiError('settings changed', 409, 'settings_changed')
    );
    await renderPage();
    await type('alerts-chat-id', '@mine');
    mocks.getSettings.mockResolvedValue(settings({ forecast_horizon_hours: 6, revision: 5 }));
    await submit();
    expect(text(byTestId('alerts-save-error'))).toContain('alerts.settings_changed');
    // The unedited field follows the newer settings, the edit is kept.
    expect(input('alerts-forecast-horizon').props.value).toBe('6');
    expect(input('alerts-chat-id').props.value).toBe('@mine');

    mocks.saveSettings.mockResolvedValue(settings({ chat_id: '@mine', revision: 6 }));
    await submit();
    expect(mocks.saveSettings.mock.calls[1][2]).toMatchObject({
      revision: 5,
      chat_id: '@mine',
      forecast_horizon_hours: 6,
    });
  });

  it('keeps a kind toggle another operator saved meanwhile after a conflict', async () => {
    mocks.saveSettings.mockRejectedValue(
      new AlertsApiError('settings changed', 409, 'settings_changed')
    );
    await renderPage();
    await toggle('alerts.kinds.down', false);
    // Meanwhile another operator turned the capacity alerts off.
    const theirs = settings().kinds;
    mocks.getSettings.mockResolvedValue(
      settings({ kinds: { ...theirs, capacity: false }, revision: 5 })
    );
    await submit();
    expect(checkbox('alerts.kinds.down').props.checked).toBe(false);
    expect(checkbox('alerts.kinds.capacity').props.checked).toBe(false);

    mocks.saveSettings.mockResolvedValue(settings({ revision: 6 }));
    await submit();
    expect(mocks.saveSettings.mock.calls[1][2]).toMatchObject({
      revision: 5,
      kinds: { down: false, capacity: false, forecast: true, fallback: true, cpa_unreachable: true },
    });
  });

  it('keeps a save when a settings read started before it answers after it', async () => {
    await renderPage();
    const stale = deferred<AlertSettings>();
    mocks.getSettings.mockReturnValue(stale.promise);
    await refreshFromHeader();
    expect(mocks.getSettings).toHaveBeenCalledTimes(2);

    mocks.saveSettings.mockResolvedValue(settings({ chat_id: '@new', revision: 4 }));
    await type('alerts-chat-id', '@new');
    await submit();
    expect(input('alerts-chat-id').props.value).toBe('@new');

    // The read answers with the settings from before the save.
    await act(async () => {
      stale.resolve(settings());
      await stale.promise;
    });
    expect(input('alerts-chat-id').props.value).toBe('@new');

    // The next save is based on the saved revision, not the stale one.
    mocks.saveSettings.mockResolvedValue(settings({ chat_id: '@new', revision: 5 }));
    await submit();
    expect(mocks.saveSettings.mock.calls[1][2]).toMatchObject({ revision: 4, chat_id: '@new' });
  });

  it('ignores a settings read that fails after a save', async () => {
    await renderPage();
    const stale = deferred<AlertSettings>();
    mocks.getSettings.mockReturnValue(stale.promise);
    await refreshFromHeader();
    mocks.saveSettings.mockResolvedValue(settings({ revision: 4 }));
    await submit();

    await act(async () => {
      stale.reject(new AlertsApiError('boom', 503));
      await stale.promise.catch(() => undefined);
    });
    expect(queryTestId('alerts-load-error')).toHaveLength(0);
  });

  it('drops a save that answers after the page left', async () => {
    await renderPage();
    const pending = deferred<AlertSettings>();
    mocks.saveSettings.mockReturnValue(pending.promise);
    await submit();
    const reads = mocks.getStatus.mock.calls.length;
    await unmount();

    await act(async () => {
      pending.resolve(settings({ revision: 4 }));
      await pending.promise;
    });
    expect(mocks.notify).not.toHaveBeenCalled();
    expect(mocks.getStatus).toHaveBeenCalledTimes(reads);
  });

  it('drops a save conflict that answers after the page left', async () => {
    await renderPage();
    const pending = deferred<AlertSettings>();
    mocks.saveSettings.mockReturnValue(pending.promise);
    await submit();
    await unmount();

    await act(async () => {
      pending.reject(new AlertsApiError('settings changed', 409, 'settings_changed'));
      await pending.promise.catch(() => undefined);
    });
    // A conflict on the page would read the settings again.
    expect(mocks.getSettings).toHaveBeenCalledTimes(1);
  });

  it('drops a test message answer that arrives after the page left', async () => {
    await renderPage();
    const pending = deferred<void>();
    mocks.sendTest.mockReturnValue(pending.promise);
    await clickTest();
    const reads = mocks.getStatus.mock.calls.length;
    await unmount();

    await act(async () => {
      pending.resolve();
      await pending.promise;
    });
    expect(mocks.notify).not.toHaveBeenCalled();
    expect(mocks.getStatus).toHaveBeenCalledTimes(reads);
  });

  it('translates a validation error code', async () => {
    mocks.saveSettings.mockRejectedValue(
      new AlertsApiError('chat id is invalid', 400, 'chat_id_invalid')
    );
    await renderPage();
    await submit();
    expect(text(byTestId('alerts-save-error'))).toBe(
      'alerts.save_failed:{"message":"alerts.errors.chat_id_invalid"}'
    );
  });

  it('sends a test message and reports success', async () => {
    mocks.sendTest.mockResolvedValue(undefined);
    await renderPage();
    const reads = mocks.getStatus.mock.calls.length;
    await clickTest();
    expect(mocks.sendTest).toHaveBeenCalledWith('http://manager.test', 'admin-key');
    expect(mocks.notify).toHaveBeenCalledWith('alerts.test_sent', 'success');
    expect(queryTestId('alerts-test-error')).toHaveLength(0);
    // The last delivery changed, so the status is read again.
    expect(mocks.getStatus.mock.calls.length).toBe(reads + 1);
  });

  it('shows the redacted reason of a failed test message', async () => {
    mocks.sendTest.mockRejectedValue(
      new AlertsApiError('telegram: Bad Request: chat not found', 502, 'send_failed')
    );
    await renderPage();
    await clickTest();
    expect(text(byTestId('alerts-test-error'))).toBe(
      'alerts.test_failed:{"message":"alerts.errors.send_failed:{\\"message\\":\\"telegram: Bad Request: chat not found\\"}"}'
    );
    expect(mocks.notify).not.toHaveBeenCalledWith('alerts.test_sent', 'success');
  });

  it('re-reads the status periodically', async () => {
    await renderPage();
    const reads = mocks.getStatus.mock.calls.length;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(ALERTS_STATUS_POLL_INTERVAL_MS);
    });
    expect(mocks.getStatus.mock.calls.length).toBe(reads + 1);
    expect(mocks.getSettings).toHaveBeenCalledTimes(1);
  });

  it('shows a load error', async () => {
    mocks.getSettings.mockRejectedValue(new AlertsApiError('boom', 503));
    await renderPage();
    expect(text(byTestId('alerts-load-error'))).toBe('alerts.load_failed:{"message":"boom"}');
  });

  it('shows the notice and reads nothing without a Manager Server', async () => {
    mocks.available = false;
    await renderPage();
    expect(text(byTestId('alerts-unavailable'))).toContain('alerts.unavailable');
    expect(mocks.getSettings).not.toHaveBeenCalled();
    expect(mocks.getStatus).not.toHaveBeenCalled();
  });
});
