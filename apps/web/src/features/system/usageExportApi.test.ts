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
  getUsageExport,
  runUsageExport,
  saveUsageExport,
  UsageExportApiError,
  type UsageExportState,
} from './usageExportApi';

const BASE = 'http://manager.local:18317/';
const KEY = 'panel-admin-key';
const URL = 'http://manager.local:18317/usage-service/usage-export';

const state = (): UsageExportState => ({
  settings: {
    enabled: true,
    receiver_base_url: 'https://billing.example.com',
    service_key_configured: true,
    service_key_unreadable: false,
    source: 'cpa-main',
    interval_minutes: 5,
    revision: 3,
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
  },
});

const axiosError = (status: number | undefined, data?: unknown, message = 'Request failed') =>
  Object.assign(new Error(message), {
    isAxiosError: true,
    response: status === undefined ? undefined : { status, data },
  });

const lastConfig = () => mocks.request.mock.lastCall?.[0] as Record<string, unknown>;

describe('usageExportApi', () => {
  beforeEach(() => {
    mocks.request.mockReset();
    mocks.request.mockResolvedValue({ data: state() });
  });

  it('reads the settings and status with a GET', async () => {
    await expect(getUsageExport(BASE, KEY)).resolves.toEqual(state());
    expect(lastConfig()).toMatchObject({
      url: URL,
      method: 'GET',
      data: undefined,
      headers: { Authorization: `Bearer ${KEY}` },
    });
  });

  it('saves the settings with a PUT carrying the input as the body', async () => {
    const input = {
      enabled: true,
      receiver_base_url: 'https://billing.example.com',
      service_key: 'svc-secret',
      source: 'cpa-main',
      interval_minutes: 10,
      revision: 3,
    };
    await expect(saveUsageExport(BASE, KEY, input)).resolves.toEqual(state());
    expect(lastConfig()).toMatchObject({
      url: URL,
      method: 'PUT',
      data: input,
      headers: { Authorization: `Bearer ${KEY}` },
    });
  });

  it('starts a manual run with a POST to /run, with and without a start hour', async () => {
    await runUsageExport(BASE, KEY, '2026-11-01T00:00:00Z');
    expect(lastConfig()).toMatchObject({
      url: `${URL}/run`,
      method: 'POST',
      data: { from: '2026-11-01T00:00:00Z' },
      headers: { Authorization: `Bearer ${KEY}` },
    });

    await runUsageExport(BASE, KEY);
    expect(lastConfig()).toMatchObject({ url: `${URL}/run`, method: 'POST', data: {} });
  });

  it('surfaces the server message, status and code of a rejected request', async () => {
    mocks.request.mockRejectedValueOnce(
      axiosError(400, {
        error: 'the receiver address changed; enter the service key again',
        code: 'service_key_required_for_new_receiver',
      })
    );
    const error = await saveUsageExport(BASE, KEY, {
      enabled: false,
      receiver_base_url: 'https://other.example.com',
      source: 'cpa-main',
      interval_minutes: 5,
    }).catch((err: unknown) => err);

    expect(error).toBeInstanceOf(UsageExportApiError);
    expect(error).toMatchObject({
      message: 'the receiver address changed; enter the service key again',
      status: 400,
      code: 'service_key_required_for_new_receiver',
    });
  });

  it('uses a plain-text error body as the message', async () => {
    mocks.request.mockRejectedValueOnce(axiosError(503, 'usage export unavailable\n'));
    await expect(runUsageExport(BASE, KEY)).rejects.toMatchObject({
      message: 'usage export unavailable',
      status: 503,
      code: '',
    });
  });

  it("falls back to axios' own message when there is no response", async () => {
    mocks.request.mockRejectedValueOnce(axiosError(undefined, undefined, 'Network Error'));
    await expect(getUsageExport(BASE, KEY)).rejects.toMatchObject({
      message: 'Network Error',
      status: undefined,
      code: '',
    });
  });
});
