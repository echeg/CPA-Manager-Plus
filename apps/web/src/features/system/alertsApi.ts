import axios from 'axios';
import { normalizeUsageServiceBase } from '@/services/api/usageService';
import { isRecord } from '@/utils/helpers';

// Alert kinds, as the server names them in condition keys, firing entries and
// history. "test" appears only in the history of a test message.
export type AlertKind = 'down' | 'capacity' | 'forecast' | 'fallback' | 'cpa_unreachable' | 'test';
export type AlertSeverity = 'info' | 'warning' | 'critical';
export type AlertTransition = 'fired' | 'escalated' | 'deescalated' | 'resolved';
export type AlertLanguage = 'ru' | 'en';
export type AlertForecastState = 'ok' | 'not_within_horizon' | 'insufficient_data';

// Which kinds may alert. Every kind is on by default.
export interface AlertKindToggles {
  down: boolean;
  capacity: boolean;
  forecast: boolean;
  fallback: boolean;
  cpa_unreachable: boolean;
}

// Public settings. The bot token itself is never returned: only whether one is
// stored and whether it can still be decrypted. revision changes with every
// save; a save passes back the one it is based on.
export interface AlertSettings {
  enabled: boolean;
  bot_token_set: boolean;
  bot_token_unreadable: boolean;
  chat_id: string;
  language: AlertLanguage;
  capacity_threshold: number;
  forecast_horizon_hours: number;
  down_after_minutes: number;
  fallback_quiet_minutes: number;
  kinds: AlertKindToggles;
  revision: number;
}

// A settings save. An empty or absent bot_token keeps the stored token;
// clear_bot_token removes it. An absent number means its default. With
// revision, the server refuses the save (settings_changed) when the settings
// were saved again since that revision.
export interface AlertSettingsInput {
  enabled: boolean;
  bot_token?: string;
  clear_bot_token?: boolean;
  chat_id: string;
  language: AlertLanguage;
  capacity_threshold?: number;
  forecast_horizon_hours?: number;
  down_after_minutes?: number;
  fallback_quiet_minutes?: number;
  kinds?: Partial<AlertKindToggles>;
  revision?: number;
}

// The payload of a firing condition. Only the fields of its kind are present.
export interface AlertData {
  provider?: string;
  // down
  auth_index?: string;
  label?: string;
  failure_count?: number;
  first_failure_at_ms?: number;
  last_status_code?: number;
  last_fail_summary?: string;
  // capacity
  available?: number;
  total?: number;
  next_reset_at_ms?: number;
  // forecast
  eta_at_ms?: number;
  remaining_percent?: number;
  burn_per_hour?: number;
  horizon_hours?: number;
  // fallback
  target?: string;
  request_count?: number;
  started_at_ms?: number;
  last_at_ms?: number;
  // cpa_unreachable
  last_poll_at_ms?: number;
  last_error?: string;
}

export interface AlertFiring {
  key: string;
  kind: AlertKind;
  severity: AlertSeverity;
  fired_at_ms: number;
  data: AlertData;
}

// One recent transition and whether it was delivered. send_error is empty
// unless the delivery failed for good.
export interface AlertHistoryEntry {
  at_ms: number;
  key: string;
  kind: AlertKind;
  severity: AlertSeverity;
  transition: AlertTransition;
  sent: boolean;
  send_error: string;
}

// The latest forecast of one provider's pool. eta_ms is set only for ok.
export interface AlertForecast {
  state: AlertForecastState;
  eta_ms: number;
  remaining_weighted_percent: number;
  burn_per_hour: number;
}

export interface AlertLastSend {
  at_ms: number;
  ok: boolean;
  error: string;
}

export interface AlertStatus {
  firing: AlertFiring[];
  // The last 50 transitions, newest first.
  history: AlertHistoryEntry[];
  forecast: { claude: AlertForecast; codex: AlertForecast };
  pending_count: number;
  // The latest successful CPA poll, 0 when there was none.
  last_poll_at_ms: number;
  last_poll_error: string;
  last_send: AlertLastSend;
}

// Error codes the server answers with. The settings codes come with a 400,
// settings_changed with a 409 and send_failed with a 502.
export const ALERTS_ERROR_CODES = [
  'bot_token_invalid',
  'bot_token_required',
  'bot_token_unreadable',
  'bot_token_conflict',
  'chat_id_invalid',
  'chat_id_required',
  'language_invalid',
  'capacity_threshold_invalid',
  'forecast_horizon_invalid',
  'down_after_invalid',
  'fallback_quiet_invalid',
  'settings_changed',
  'send_failed',
  'invalid_request',
] as const;
export type AlertsErrorCode = (typeof ALERTS_ERROR_CODES)[number];

export const ALERTS_ERROR_SETTINGS_CHANGED: AlertsErrorCode = 'settings_changed';
export const ALERTS_ERROR_SEND_FAILED: AlertsErrorCode = 'send_failed';

export function isAlertsErrorCode(code: string): code is AlertsErrorCode {
  return (ALERTS_ERROR_CODES as readonly string[]).includes(code);
}

// A rejected request with the server's own message, its HTTP status (absent
// for a network failure) and its error code (empty when the server sent none).
export class AlertsApiError extends Error {
  readonly status?: number;
  readonly code: string;

  constructor(message: string, status?: number, code = '') {
    super(message);
    this.name = 'AlertsApiError';
    this.status = status;
    this.code = code;
  }
}

const FALLBACK_ERROR = 'Manager Server request failed';

const REQUEST_TIMEOUT_MS = 30_000;
// A test send waits for Telegram for up to 60 s on the server, retries
// included; the client waits a little longer so the server's answer wins.
export const TEST_TIMEOUT_MS = 75_000;

function toAlertsError(error: unknown): AlertsApiError {
  if (axios.isAxiosError(error)) {
    const data: unknown = error.response?.data;
    let message = '';
    let code = '';
    if (isRecord(data)) {
      if (typeof data.error === 'string') message = data.error.trim();
      if (typeof data.code === 'string') code = data.code;
    } else if (typeof data === 'string') {
      // Plain-text answers (http.Error) carry the message as the body.
      message = data.trim();
    }
    return new AlertsApiError(
      message || error.message || FALLBACK_ERROR,
      error.response?.status,
      code
    );
  }
  if (error instanceof Error) return new AlertsApiError(error.message || FALLBACK_ERROR);
  return new AlertsApiError(FALLBACK_ERROR);
}

async function alertsRequest<T>(
  base: string,
  key: string,
  suffix: '/settings' | '/status' | '/test',
  method: 'GET' | 'PUT' | 'POST',
  data?: unknown,
  timeout = REQUEST_TIMEOUT_MS
): Promise<T> {
  try {
    const response = await axios.request<T>({
      url: `${normalizeUsageServiceBase(base).replace(/\/+$/, '')}/usage-service/alerts${suffix}`,
      method,
      data,
      timeout,
      headers: { Authorization: `Bearer ${key}` },
    });
    return response.data;
  } catch (error) {
    throw toAlertsError(error);
  }
}

export function getAlertSettings(base: string, key: string): Promise<AlertSettings> {
  return alertsRequest<AlertSettings>(base, key, '/settings', 'GET');
}

export function saveAlertSettings(
  base: string,
  key: string,
  input: AlertSettingsInput
): Promise<AlertSettings> {
  return alertsRequest<AlertSettings>(base, key, '/settings', 'PUT', input);
}

export function getAlertStatus(base: string, key: string): Promise<AlertStatus> {
  return alertsRequest<AlertStatus>(base, key, '/status', 'GET');
}

// Sends a test message with the saved settings. Resolves when Telegram
// accepted it; a failed delivery rejects with send_failed and a redacted
// reason.
export async function sendAlertTest(base: string, key: string): Promise<void> {
  await alertsRequest<{ ok: boolean }>(base, key, '/test', 'POST', {}, TEST_TIMEOUT_MS);
}
