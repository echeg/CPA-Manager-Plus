import { createElement } from 'react';
import { MemoryRouter } from 'react-router-dom';
import { act, create, type ReactTestRenderer } from 'react-test-renderer';
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { authFilesApi } from '@/features/personal-quota-support/services/api/authFiles';
import {
  routingProfilesApi,
  unsupportedRoutingProfiles,
} from '@/features/personal-quota-support/services/api/routingProfiles';
import { subscriptionRoutingApi } from '@/features/personal-quota-support/services/api/subscriptionRouting';
import {
  useAuthStore,
  useConfigStore,
  useNotificationStore,
  useQuotaStore,
} from '@/features/personal-quota-support/stores';
import { monitoringAnalyticsApi } from '@/services/api/usageService';
import { QuotaPage } from './QuotaPage';
import { QuotaCompactCardItem } from './components/QuotaCompactCardItem';
import { QuotaHeader } from './components/QuotaHeader';
import { QuotaSettingsBar } from './components/QuotaSettingsToolbar';
import { QUOTA_ADAPTERS } from './providers';

(
  globalThis as typeof globalThis & { IS_REACT_ACT_ENVIRONMENT?: boolean }
).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock('@/services/storage/secureStorage', () => ({
  obfuscatedStorage: {
    getItem: vi.fn(() => null),
    setItem: vi.fn(),
    removeItem: vi.fn(),
    clear: vi.fn(),
  },
}));

// Page tests focus on requests and session ownership rather than browser animation APIs.
vi.mock('./hooks/motion', async () => {
  const { useRef } = await import('react');
  return { useRevealGroup: () => useRef(null), useCountUp: (value: number) => value };
});

const emptyHealth = { window_ms: 3600000, generated_at_ms: 0, accounts: [] };
const availability = vi.hoisted(() => ({ base: 'https://manager.example', available: true }));
vi.mock('@/hooks/usePanelFeatureAvailability', () => ({
  usePanelFeatureAvailability: () => ({
    managerServiceBase: availability.base,
    requestMonitoringAvailable: availability.available,
  }),
}));

const initialAuth = useAuthStore.getState();
const initialConfig = useConfigStore.getState();
const file = { name: 'account-a.json', type: 'codex', authIndex: 'account-a' };
let renderer: ReactTestRenderer | undefined;

beforeEach(() => {
  availability.base = 'https://manager.example';
  availability.available = true;
  useAuthStore.setState({
    connectionStatus: 'connected',
    apiBase: 'https://cpa-a.example',
    isAuthenticated: true,
  });
  useQuotaStore.getState().clearQuotaCache();
  useConfigStore.setState({ fetchConfig: vi.fn(async () => ({})) });
  vi.spyOn(subscriptionRoutingApi, 'activity').mockResolvedValue([]);
  // An older backend (404 on /routing/profiles): offline, and the legacy strategy select stays.
  vi.spyOn(routingProfilesApi, 'get').mockResolvedValue(unsupportedRoutingProfiles());
  vi.spyOn(monitoringAnalyticsApi, 'getAccountHealth').mockResolvedValue(emptyHealth);
  vi.spyOn(QUOTA_ADAPTERS.codex, 'fetchQuota').mockResolvedValue({ windows: [] });
});

afterEach(async () => {
  await act(async () => {
    renderer?.unmount();
  });
  renderer = undefined;
  vi.restoreAllMocks();
  useAuthStore.setState(initialAuth, true);
  useConfigStore.setState(initialConfig, true);
  useQuotaStore.getState().clearQuotaCache();
});

async function mountPage() {
  await act(async () => {
    renderer = create(createElement(MemoryRouter, null, createElement(QuotaPage)));
  });
}

describe('personal quota page lifecycle', () => {
  test('keeps the legacy toolbar without Profiles or Keys on a backend without profiles', async () => {
    vi.spyOn(authFilesApi, 'list').mockResolvedValue({ files: [file] });
    await mountPage();
    expect(routingProfilesApi.get).toHaveBeenCalled();
    const toolbar = renderer!.root.find((node) => node.props['data-quota-settings']);
    expect(toolbar.props['data-toolbar']).toBeUndefined();
    const buttons = renderer!.root.findAll((node) => node.type === 'button');
    expect(buttons.some((node) => node.props['data-routing-save'])).toBe(true);
    expect(buttons.some((node) => node.props['data-open-profiles'])).toBe(false);
    expect(buttons.some((node) => node.props['data-open-keys'])).toBe(false);
  });

  test('refreshes credential quotas on entry and records completion', async () => {
    const list = vi.spyOn(authFilesApi, 'list').mockResolvedValue({ files: [file] });
    await mountPage();
    expect(list).toHaveBeenCalledTimes(1);
    expect(QUOTA_ADAPTERS.codex.fetchQuota).toHaveBeenCalledWith(file, expect.any(Function));
    expect(renderer!.root.findAllByType(QuotaCompactCardItem)).toHaveLength(1);
    expect(useQuotaStore.getState().lastRefreshAt).toEqual(expect.any(Number));
  });

  test('does not keep the previous connection cards when the new credential list fails', async () => {
    const list = vi.spyOn(authFilesApi, 'list').mockResolvedValue({ files: [file] });
    await mountPage();
    expect(renderer!.root.findAllByType(QuotaCompactCardItem)).toHaveLength(1);

    list.mockRejectedValue(new Error('Connection B is unavailable'));
    await act(async () => {
      useAuthStore.setState({ apiBase: 'https://cpa-b.example' });
    });
    expect(renderer!.root.findAllByType(QuotaCompactCardItem)).toHaveLength(0);
    expect(renderer!.root.findByType(QuotaHeader).props.totalCount).toBe(0);
    expect(renderer!.root.findByType(QuotaSettingsBar).props.files).toEqual([]);
    expect(useQuotaStore.getState().lastRefreshAt).toBeNull();
  });

  test('disables mutations and offers Accounts when the connected backend lacks v8', async () => {
    vi.spyOn(authFilesApi, 'list').mockRejectedValue(
      Object.assign(new Error('v8 required'), { apiCode: 'quota_v8_required' })
    );
    await mountPage();
    expect(renderer!.root.findByType(QuotaSettingsBar).props.disabled).toBe(true);
    expect(renderer!.root.findAllByType(QuotaCompactCardItem)).toHaveLength(0);
    expect(renderer!.root.findAllByType('a').some((link) => link.props.href === '/accounts')).toBe(
      true
    );
    expect(renderer!.root.findByType(QuotaHeader).props.disableControls).toBe(false);
  });

  test('loads account health once on mount and again on refresh all', async () => {
    vi.spyOn(authFilesApi, 'list').mockResolvedValue({ files: [file] });
    const health = vi.mocked(monitoringAnalyticsApi.getAccountHealth);
    await mountPage();
    expect(health).toHaveBeenCalledTimes(1);
    await act(async () => {
      await renderer!.root.findByType(QuotaHeader).props.onRefreshAll();
    });
    expect(health).toHaveBeenCalledTimes(2);
  });

  test('renders cards when account health fails', async () => {
    vi.spyOn(authFilesApi, 'list').mockResolvedValue({ files: [file] });
    const health = vi
      .mocked(monitoringAnalyticsApi.getAccountHealth)
      .mockRejectedValue(new Error('down'));
    await mountPage();
    await act(async () => {
      await Promise.resolve();
    });
    expect(health).toHaveBeenCalled();
    expect(renderer!.root.findAllByType(QuotaCompactCardItem)).toHaveLength(1);
    expect(useNotificationStore.getState().notifications).toHaveLength(0);
  });

  test('health inputs changing does not rerun the quota refresh', async () => {
    const list = vi.spyOn(authFilesApi, 'list').mockResolvedValue({ files: [file] });
    await mountPage();
    expect(list).toHaveBeenCalledTimes(1);
    // Detection resolves late: the manager base changes while the page stays mounted.
    availability.base = 'https://manager-b.example';
    await act(async () => {
      renderer!.update(createElement(MemoryRouter, null, createElement(QuotaPage)));
    });
    expect(list).toHaveBeenCalledTimes(1);
    expect(monitoringAnalyticsApi.getAccountHealth).toHaveBeenCalledTimes(2);
  });

  test('the health dialog switch disables the credential; its card stays and turns back on', async () => {
    vi.spyOn(authFilesApi, 'list').mockResolvedValue({ files: [file] });
    const setStatus = vi
      .spyOn(authFilesApi, 'setStatus')
      .mockResolvedValue({ status: 'ok', disabled: true } as never);
    await mountPage();
    const card = () => renderer!.root.findByType(QuotaCompactCardItem);

    await act(async () => card().props.onSetDisabled(true));
    expect(setStatus).toHaveBeenCalledWith('account-a.json', true, 'account-a');
    expect(card().props.entry.file.disabled).toBe(true);
    let notes = useNotificationStore.getState().notifications;
    expect(notes[notes.length - 1]?.message).toMatch(/account_disabled|account-a\.json disabled/);

    await act(async () => card().props.onSetDisabled(false));
    expect(setStatus).toHaveBeenLastCalledWith('account-a.json', false, 'account-a');
    expect(card().props.entry.file.disabled).toBe(false);
    notes = useNotificationStore.getState().notifications;
    expect(notes[notes.length - 1]?.message).toMatch(
      /account_enabled_notice|account-a\.json enabled/
    );
  });

  test('lists a disabled credential without querying its quota', async () => {
    const off = { ...file, name: 'account-off.json', authIndex: 'account-off', disabled: true };
    vi.spyOn(authFilesApi, 'list').mockResolvedValue({ files: [file, off] });
    await mountPage();
    expect(renderer!.root.findAllByType(QuotaCompactCardItem)).toHaveLength(2);
    expect(QUOTA_ADAPTERS.codex.fetchQuota).toHaveBeenCalledWith(file, expect.any(Function));
    expect(QUOTA_ADAPTERS.codex.fetchQuota).not.toHaveBeenCalledWith(off, expect.any(Function));
  });
});
