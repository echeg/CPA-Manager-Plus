import { describe, expect, test, vi } from 'vitest';
import type { ApiCallResult } from '@/features/personal-quota-support/services/api/apiCall';
import type { AuthFileItem } from '@/features/personal-quota-support/types';
import {
  CODEX_RESPONSES_URL,
  buildCodexTestRequest,
  classifyCodexTestResult,
  runAccountTest,
  summarizeAccountTest,
  type AccountTestCall,
} from './accountTest';

const sse = (...events: object[]) =>
  events.map((event) => `data: ${JSON.stringify(event)}`).join('\n\n');
const result = (bodyText: string, statusCode = 200): ApiCallResult => ({
  statusCode,
  header: {},
  bodyText,
  body: null,
});

describe('buildCodexTestRequest', () => {
  test('sends a minimal streamed Responses call through the credential token', () => {
    const file = { name: 'codex-a.json', type: 'codex', authIndex: 'a1' } as AuthFileItem;
    const request = buildCodexTestRequest(file, 'gpt-6.3-astra');
    expect(request.authIndex).toBe('a1');
    expect(request.method).toBe('POST');
    expect(request.url).toBe(CODEX_RESPONSES_URL);
    expect(request.header?.Authorization).toBe('Bearer $TOKEN$');
    expect(request.header?.Accept).toBe('text/event-stream');
    const body = JSON.parse(request.data ?? '{}');
    expect(body).toMatchObject({ model: 'gpt-6.3-astra', stream: true, store: false });
  });
});

describe('classifyCodexTestResult', () => {
  test('a completed stream is ok', () => {
    const body = sse({ type: 'response.created' }, { type: 'response.completed' });
    expect(classifyCodexTestResult(result(body))).toEqual({ ok: true, code: 'ok' });
  });

  test('an error event in a 200 stream reports its code', () => {
    const body = sse(
      { type: 'response.created', response: { error: null } },
      { type: 'error', error: { code: 'server_is_overloaded', type: 'service_unavailable_error' } }
    );
    expect(classifyCodexTestResult(result(body))).toEqual({
      ok: false,
      code: 'server_is_overloaded',
    });
  });

  test('response.failed reports the nested error', () => {
    const body = sse({
      type: 'response.failed',
      response: { error: { type: 'rate_limit_error' } },
    });
    expect(classifyCodexTestResult(result(body)).code).toBe('rate_limit_error');
  });

  test('a non-2xx answer without events is http_<status>', () => {
    expect(classifyCodexTestResult(result('{"detail":"Unauthorized"}', 401))).toEqual({
      ok: false,
      code: 'http_401',
    });
  });

  test('a 200 stream that never completes is incomplete', () => {
    expect(classifyCodexTestResult(result(sse({ type: 'response.created' }))).code).toBe(
      'incomplete'
    );
  });
});

describe('summarizeAccountTest', () => {
  test('counts ok calls, groups failures and takes the median of ok durations', () => {
    const calls: AccountTestCall[] = [
      { ok: true, code: 'ok', durationMs: 6000 },
      { ok: false, code: 'server_is_overloaded', durationMs: 7000 },
      { ok: true, code: 'ok', durationMs: 8000 },
      { ok: false, code: 'server_is_overloaded', durationMs: 7000 },
      { ok: false, code: 'http_500', durationMs: 100 },
    ];
    expect(summarizeAccountTest(calls)).toEqual({
      total: 5,
      ok: 2,
      failures: [
        { code: 'server_is_overloaded', count: 2 },
        { code: 'http_500', count: 1 },
      ],
      medianOkMs: 7000,
    });
    expect(summarizeAccountTest([]).medianOkMs).toBeNull();
  });
});

describe('runAccountTest', () => {
  const okBody = sse({ type: 'response.completed' });

  test('sends the planned calls with the pause between them and reports each', async () => {
    let clock = 0;
    const sleep = vi.fn(async (ms: number) => {
      clock += ms;
    });
    const send = vi.fn(async () => {
      clock += 500;
      return result(okBody);
    });
    const onCall = vi.fn();
    const calls = await runAccountTest({
      calls: 3,
      intervalMs: 20_000,
      signal: new AbortController().signal,
      send,
      onCall,
      sleep,
      now: () => clock,
    });
    expect(send).toHaveBeenCalledTimes(3);
    expect(sleep).toHaveBeenCalledTimes(2);
    expect(sleep).toHaveBeenCalledWith(20_000, expect.anything());
    expect(calls.map((call) => call.durationMs)).toEqual([500, 500, 500]);
    expect(onCall).toHaveBeenCalledTimes(3);
    expect(onCall.mock.calls[2][0]).toHaveLength(3);
  });

  test('stops when aborted and does not record the aborted call', async () => {
    const controller = new AbortController();
    let sent = 0;
    const send = vi.fn(async () => {
      sent += 1;
      if (sent === 2) {
        controller.abort();
        throw new Error('canceled');
      }
      return result(okBody);
    });
    const calls = await runAccountTest({
      calls: 5,
      intervalMs: 0,
      signal: controller.signal,
      send,
      onCall: () => {},
      sleep: async () => {},
    });
    expect(send).toHaveBeenCalledTimes(2);
    expect(calls).toHaveLength(1);
  });

  test('a transport failure is recorded and the run continues', async () => {
    const send = vi
      .fn()
      .mockRejectedValueOnce(new Error('network'))
      .mockResolvedValueOnce(result(okBody));
    const calls = await runAccountTest({
      calls: 2,
      intervalMs: 0,
      signal: new AbortController().signal,
      send,
      onCall: () => {},
      sleep: async () => {},
    });
    expect(calls.map((call) => call.code)).toEqual(['request_failed', 'ok']);
  });
});
