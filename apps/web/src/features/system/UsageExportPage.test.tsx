import { act, create, type ReactTestInstance, type ReactTestRenderer } from 'react-test-renderer';
import { MemoryRouter } from 'react-router-dom';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { USAGE_EXPORT_POLL_INTERVAL_MS, UsageExportPage } from './UsageExportPage';
import {
  UsageExportApiError,
  USAGE_EXPORT_ERROR_SERVICE_KEY_FOR_NEW_RECEIVER,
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
    ...patch.settings,
  },
  status: {
    running: false,
    last_finished_at: null,
    last_success_at: null,
    last_error: '',
    last_run: null,
    backfill_from: null,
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

async function renderPage() {
  await act(async () => {
    renderer = create(
      <MemoryRouter initialEntries={['/system/usage-export']}>
        <UsageExportPage />
      </MemoryRouter>
    );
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
    vi.useFakeTimers();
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
    vi.useFakeTimers();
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
    vi.useFakeTimers();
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
    vi.useFakeTimers();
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
