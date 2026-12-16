/**
 * Test calls for a Codex credential that the proxy does not route to (it is disabled).
 * Each call goes through CPA's management api-call, which substitutes the credential's
 * token by auth_index, so it reaches chatgpt.com through that exact subscription.
 */

import type { AuthFileItem } from '@/features/personal-quota-support/types';
import type {
  ApiCallRequest,
  ApiCallResult,
} from '@/features/personal-quota-support/services/api/apiCall';
import { normalizeAuthIndex } from '@/features/quota/utils/authIndex';
import { buildCodexRequestHeader } from './providers/codex/data';

export const CODEX_RESPONSES_URL = 'https://chatgpt.com/backend-api/codex/responses';
export const DEFAULT_TEST_MODEL = 'gpt-6.3-astra';
export const DEFAULT_TEST_CALLS = 10;
export const DEFAULT_TEST_INTERVAL_SECONDS = 20;
export const MAX_TEST_CALLS = 50;
/** CPA's api-call gives up after 60 s; wait a little longer for its answer. */
export const TEST_CALL_TIMEOUT_MS = 70_000;

export interface AccountTestCall {
  ok: boolean;
  /** `ok`, an upstream error code (server_is_overloaded, ...), `http_<status>` or `incomplete`. */
  code: string;
  durationMs: number;
}

export interface AccountTestSummary {
  total: number;
  ok: number;
  /** Failure codes with counts, most frequent first. */
  failures: Array<{ code: string; count: number }>;
  /** Median duration of successful calls, or null without any. */
  medianOkMs: number | null;
}

/** One minimal streamed Responses call, the shape the Codex CLI sends. */
export function buildCodexTestRequest(file: AuthFileItem, model: string): ApiCallRequest {
  const authIndex = normalizeAuthIndex(file.auth_index ?? file.authIndex) ?? undefined;
  return {
    authIndex,
    method: 'POST',
    url: CODEX_RESPONSES_URL,
    header: {
      ...buildCodexRequestHeader(file),
      Accept: 'text/event-stream',
      Originator: 'codex-tui',
    },
    data: JSON.stringify({
      model,
      instructions: 'You are a connectivity test. Reply with the single word OK.',
      input: [{ type: 'message', role: 'user', content: [{ type: 'input_text', text: 'ping' }] }],
      stream: true,
      store: false,
      reasoning: { effort: 'low' },
    }),
  };
}

const errorCodeOf = (event: Record<string, unknown>): string => {
  const response = event.response as Record<string, unknown> | undefined;
  const error = (event.error ?? response?.error) as Record<string, unknown> | undefined;
  for (const value of [error?.code, error?.type, event.code]) {
    if (typeof value === 'string' && value.trim()) return value.trim();
  }
  return 'error';
};

/** Reads the buffered SSE body api-call returns and decides how the call ended. */
export function classifyCodexTestResult(
  result: ApiCallResult
): Omit<AccountTestCall, 'durationMs'> {
  const text = result.bodyText ?? '';
  for (const line of text.split('\n')) {
    if (!line.startsWith('data:')) continue;
    let event: Record<string, unknown>;
    try {
      event = JSON.parse(line.slice(5));
    } catch {
      continue;
    }
    if (event.type === 'response.completed') return { ok: true, code: 'ok' };
    if (event.type === 'error' || event.type === 'response.failed') {
      return { ok: false, code: errorCodeOf(event) };
    }
  }
  if (result.statusCode < 200 || result.statusCode >= 300) {
    return { ok: false, code: `http_${result.statusCode || 0}` };
  }
  return { ok: false, code: 'incomplete' };
}

export function summarizeAccountTest(calls: AccountTestCall[]): AccountTestSummary {
  const counts = new Map<string, number>();
  const durations: number[] = [];
  for (const call of calls) {
    if (call.ok) durations.push(call.durationMs);
    else counts.set(call.code, (counts.get(call.code) ?? 0) + 1);
  }
  durations.sort((a, b) => a - b);
  const mid = Math.floor(durations.length / 2);
  const medianOkMs =
    durations.length === 0
      ? null
      : durations.length % 2
        ? durations[mid]
        : (durations[mid - 1] + durations[mid]) / 2;
  return {
    total: calls.length,
    ok: durations.length,
    failures: [...counts.entries()]
      .map(([code, count]) => ({ code, count }))
      .sort((a, b) => b.count - a.count || a.code.localeCompare(b.code)),
    medianOkMs,
  };
}

export interface RunAccountTestOptions {
  calls: number;
  intervalMs: number;
  signal: AbortSignal;
  /** Sends one test call; rejects on a transport failure. */
  send: (signal: AbortSignal) => Promise<ApiCallResult>;
  /** Called after each call with every result so far. */
  onCall: (calls: AccountTestCall[]) => void;
  sleep?: (ms: number, signal: AbortSignal) => Promise<void>;
  now?: () => number;
}

const abortableSleep = (ms: number, signal: AbortSignal) =>
  new Promise<void>((resolve) => {
    if (signal.aborted || ms <= 0) {
      resolve();
      return;
    }
    const timer = setTimeout(done, ms);
    function done() {
      clearTimeout(timer);
      signal.removeEventListener('abort', done);
      resolve();
    }
    signal.addEventListener('abort', done);
  });

/**
 * Sends `calls` test calls one after another with `intervalMs` between the end of one
 * and the start of the next, so throttling that comes and goes shows up. Stops early
 * when the signal aborts; a call aborted in flight is not recorded.
 */
export async function runAccountTest({
  calls,
  intervalMs,
  signal,
  send,
  onCall,
  sleep = abortableSleep,
  now = () => Date.now(),
}: RunAccountTestOptions): Promise<AccountTestCall[]> {
  const results: AccountTestCall[] = [];
  for (let index = 0; index < calls && !signal.aborted; index += 1) {
    if (index > 0) {
      await sleep(intervalMs, signal);
      if (signal.aborted) break;
    }
    const started = now();
    let call: AccountTestCall;
    try {
      const result = await send(signal);
      call = { ...classifyCodexTestResult(result), durationMs: now() - started };
    } catch {
      if (signal.aborted) break;
      call = { ok: false, code: 'request_failed', durationMs: now() - started };
    }
    results.push(call);
    onCall([...results]);
  }
  return results;
}
