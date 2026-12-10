import { beforeEach, describe, expect, it, vi } from 'vitest';

const mocks = vi.hoisted(() => ({ request: vi.fn() }));

vi.mock('axios', () => ({
  default: {
    request: mocks.request,
    // The shared API client, pulled in through usageService, builds an
    // instance at import time.
    create: () => ({
      defaults: {},
      interceptors: { request: { use: vi.fn() }, response: { use: vi.fn() } },
    }),
    isAxiosError: (error: unknown) =>
      Boolean(error && typeof error === 'object' && 'isAxiosError' in error),
  },
}));

import {
  AlertsApiError,
  getAlertSettings,
  getAlertStatus,
  isAlertsErrorCode,
  saveAlertSettings,
  sendAlertTest,
  TEST_TIMEOUT_MS,
  type AlertSettings,
  type AlertSettingsInput,
  type AlertStatus,
} from './alertsApi';

const BASE = 'http://manager.local:18317/';
const KEY = 'panel-admin-key';
const URL = 'http://manager.local:18317/usage-service/alerts';

// Field names as pinned by the Task 13 endpoint tests
// (internal/httpapi/alerts_test.go).
const settings = (): AlertSettings => ({
  enabled: true,
  bot_token_set: true,
  bot_token_unreadable: false,
  chat_id: '-1001234567890',
  language: 'ru',
  capacity_threshold: 1,
  forecast_horizon_hours: 12,
  down_after_minutes: 5,
  fallback_quiet_minutes: 15,
  kinds: { down: true, capacity: true, forecast: false, fallback: true, cpa_unreachable: true },
  revision: 3,
});

const status = (): AlertStatus => ({
  firing: [
    {
      key: 'capacity:claude',
      kind: 'capacity',
      severity: 'critical',
      fired_at_ms: 1_765_400_000_000,
      data: { provider: 'claude', available: 0, total: 7, next_reset_at_ms: 1_765_420_000_000 },
    },
  ],
  history: [
    {
      at_ms: 1_765_400_000_000,
      key: 'capacity:claude',
      kind: 'capacity',
      severity: 'critical',
      transition: 'escalated',
      sent: true,
      send_error: '',
    },
  ],
  forecast: {
    claude: {
      state: 'ok',
      eta_ms: 1_765_430_000_000,
      remaining_weighted_percent: 12.5,
      burn_per_hour: 2.1,
    },
    codex: {
      state: 'insufficient_data',
      eta_ms: 0,
      remaining_weighted_percent: 0,
      burn_per_hour: 0,
    },
  },
  pending_count: 0,
  last_poll_at_ms: 1_765_400_000_000,
  last_poll_error: '',
  last_send: { at_ms: 1_765_400_000_000, ok: true, error: '' },
});

const axiosError = (status: number | undefined, data?: unknown, message = 'Request failed') =>
  Object.assign(new Error(message), {
    isAxiosError: true,
    response: status === undefined ? undefined : { status, data },
  });

const lastConfig = () => mocks.request.mock.lastCall?.[0] as Record<string, unknown>;

describe('alertsApi', () => {
  beforeEach(() => {
    mocks.request.mockReset();
  });

  it('reads the settings with a GET', async () => {
    mocks.request.mockResolvedValueOnce({ data: settings() });
    await expect(getAlertSettings(BASE, KEY)).resolves.toEqual(settings());
    expect(lastConfig()).toMatchObject({
      url: `${URL}/settings`,
      method: 'GET',
      data: undefined,
      headers: { Authorization: `Bearer ${KEY}` },
    });
  });

  it('saves the settings with a PUT carrying the input as the body', async () => {
    mocks.request.mockResolvedValueOnce({ data: settings() });
    const input: AlertSettingsInput = {
      enabled: true,
      bot_token: '123456:ABC-def_ghi',
      chat_id: '-1001234567890',
      language: 'en',
      capacity_threshold: 2,
      forecast_horizon_hours: 24,
      down_after_minutes: 10,
      fallback_quiet_minutes: 30,
      kinds: { down: true, capacity: true, forecast: false, fallback: true, cpa_unreachable: true },
      revision: 3,
    };
    await expect(saveAlertSettings(BASE, KEY, input)).resolves.toEqual(settings());
    expect(lastConfig()).toMatchObject({
      url: `${URL}/settings`,
      method: 'PUT',
      data: input,
      headers: { Authorization: `Bearer ${KEY}` },
    });
  });

  it('sends a token removal as clear_bot_token without a token', async () => {
    mocks.request.mockResolvedValueOnce({ data: { ...settings(), bot_token_set: false } });
    await saveAlertSettings(BASE, KEY, {
      enabled: false,
      clear_bot_token: true,
      chat_id: '',
      language: 'ru',
      revision: 4,
    });
    const body = lastConfig().data as Record<string, unknown>;
    expect(body).toEqual({
      enabled: false,
      clear_bot_token: true,
      chat_id: '',
      language: 'ru',
      revision: 4,
    });
    expect(body).not.toHaveProperty('bot_token');
  });

  it('reads the status with a GET', async () => {
    mocks.request.mockResolvedValueOnce({ data: status() });
    await expect(getAlertStatus(BASE, KEY)).resolves.toEqual(status());
    expect(lastConfig()).toMatchObject({
      url: `${URL}/status`,
      method: 'GET',
      data: undefined,
      headers: { Authorization: `Bearer ${KEY}` },
    });
  });

  it('sends a test with a POST and an empty object, waiting longer than the server', async () => {
    mocks.request.mockResolvedValueOnce({ data: { ok: true } });
    await expect(sendAlertTest(BASE, KEY)).resolves.toBeUndefined();
    expect(lastConfig()).toMatchObject({
      url: `${URL}/test`,
      method: 'POST',
      data: {},
      timeout: TEST_TIMEOUT_MS,
      headers: { Authorization: `Bearer ${KEY}` },
    });
    // The server bounds a test send at 60 s.
    expect(TEST_TIMEOUT_MS).toBeGreaterThan(60_000);
  });

  it('surfaces a settings validation error with its status and code', async () => {
    mocks.request.mockRejectedValueOnce(
      axiosError(400, {
        error: 'the chat id must be a number such as -1001234567890 or a @channel username',
        code: 'chat_id_invalid',
      })
    );
    const error = await saveAlertSettings(BASE, KEY, {
      enabled: true,
      chat_id: 'not a chat',
      language: 'ru',
    }).catch((err: unknown) => err);

    expect(error).toBeInstanceOf(AlertsApiError);
    expect(error).toMatchObject({
      message: 'the chat id must be a number such as -1001234567890 or a @channel username',
      status: 400,
      code: 'chat_id_invalid',
    });
  });

  it('surfaces a revision conflict as settings_changed with 409', async () => {
    mocks.request.mockRejectedValueOnce(
      axiosError(409, {
        error: 'the settings were changed since they were loaded: review them and save again',
        code: 'settings_changed',
      })
    );
    await expect(
      saveAlertSettings(BASE, KEY, { enabled: false, chat_id: '', language: 'ru', revision: 1 })
    ).rejects.toMatchObject({ status: 409, code: 'settings_changed' });
  });

  it('surfaces a failed test delivery as send_failed with the redacted reason', async () => {
    mocks.request.mockRejectedValueOnce(
      axiosError(502, { error: 'telegram: 400 Bad Request: chat not found', code: 'send_failed' })
    );
    await expect(sendAlertTest(BASE, KEY)).rejects.toMatchObject({
      message: 'telegram: 400 Bad Request: chat not found',
      status: 502,
      code: 'send_failed',
    });
  });

  it('uses a plain-text error body as the message', async () => {
    mocks.request.mockRejectedValueOnce(axiosError(503, 'alerts unavailable\n'));
    await expect(getAlertStatus(BASE, KEY)).rejects.toMatchObject({
      message: 'alerts unavailable',
      status: 503,
      code: '',
    });
  });

  it("falls back to axios' own message when there is no response", async () => {
    mocks.request.mockRejectedValueOnce(axiosError(undefined, undefined, 'Network Error'));
    await expect(getAlertSettings(BASE, KEY)).rejects.toMatchObject({
      message: 'Network Error',
      status: undefined,
      code: '',
    });
  });

  it('wraps a non-axios failure', async () => {
    mocks.request.mockRejectedValueOnce(new Error('boom'));
    await expect(getAlertSettings(BASE, KEY)).rejects.toMatchObject({
      name: 'AlertsApiError',
      message: 'boom',
      code: '',
    });
  });

  it('recognises the known error codes only', () => {
    expect(isAlertsErrorCode('bot_token_required')).toBe(true);
    expect(isAlertsErrorCode('send_failed')).toBe(true);
    expect(isAlertsErrorCode('something_else')).toBe(false);
    expect(isAlertsErrorCode('')).toBe(false);
  });
});
