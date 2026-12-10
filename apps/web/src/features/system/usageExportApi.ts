import axios from 'axios';
import { normalizeUsageServiceBase } from '@/services/api/usageService';
import { isRecord } from '@/utils/helpers';

// Public settings of the usage export. The service key itself is never
// returned: only whether one is stored and whether it can still be decrypted.
// revision changes with every save; a save passes back the one it is based on.
export interface UsageExportSettings {
  enabled: boolean;
  receiver_base_url: string;
  service_key_configured: boolean;
  service_key_unreadable: boolean;
  source: string;
  interval_minutes: number;
  revision: number;
}

// The last finished run. The first_*_bucket values are UTC hour starts to
// pass as `from` in a manual run.
export interface UsageExportRunSummary {
  trigger: 'schedule' | 'manual';
  hours: number;
  rows_sent: number;
  rows_changed: number;
  skipped_keys: number;
  invalid_rows: number;
  first_invalid_bucket: string | null;
  incomplete_hours: number;
  first_incomplete_bucket: string | null;
  // Set when the catch-up cap cut the range: the oldest hour that was not sent.
  first_skipped_bucket: string | null;
  // Hours with usage that became 400 days old while the run was still reading
  // or sending them; the receiver refuses them, so they were not sent, or not
  // completely, and cannot be.
  expired_hours: number;
}

// The last alias sync: the client key alias snapshot sent after the usage
// uploads. It carries counts and a fixed code only, never an alias or a key
// hash. code explains a warning or a skipped sync and is empty otherwise; it
// is one of not_supported, unavailable, http_<status>, invalid_response,
// redirect, timeout, network, aliases_rejected (warning) or too_many_aliases,
// body_too_large, client_keys_unavailable, aliases_unavailable (skipped).
export interface UsageExportAliasSync {
  outcome: 'ok' | 'stale' | 'warning' | 'skipped';
  code: string;
  at: string;
  sent: number;
  filtered: number;
  stored: number;
  removed: number;
  rejected: number;
  receiver_base_url: string;
  source: string;
}

export interface UsageExportStatus {
  running: boolean;
  last_finished_at: string | null;
  last_success_at: string | null;
  last_error: string;
  last_run: UsageExportRunSummary | null;
  // The oldest hour a capped catch-up left unsent. Unlike last_run it outlives
  // later runs; a successful manual run from at or before it clears it.
  backfill_from: string | null;
  // The first hour after that gap. Once it is 400 days old the whole gap is
  // lost and backfill_from is no longer reported.
  backfill_until: string | null;
  // Hours of that gap before backfill_from are 400 days old or older; the
  // receiver refuses them, so they can no longer be sent.
  backfill_expired: boolean;
  // Null until an alias sync ran for the current receiver and source.
  alias_sync: UsageExportAliasSync | null;
}

export interface UsageExportState {
  settings: UsageExportSettings;
  status: UsageExportStatus;
}

// A settings save. An empty or absent service_key keeps the stored key;
// clear_service_key removes it. With revision, the server refuses the save
// (settings_changed) when the settings were saved again since that revision.
export interface UsageExportSettingsInput {
  enabled: boolean;
  receiver_base_url: string;
  service_key?: string;
  clear_service_key?: boolean;
  source: string;
  interval_minutes: number;
  revision?: number;
}

// Error codes the server answers with; the page reacts to some of them.
export const USAGE_EXPORT_ERROR_SERVICE_KEY_FOR_NEW_RECEIVER =
  'service_key_required_for_new_receiver';
export const USAGE_EXPORT_ERROR_SETTINGS_CHANGED = 'settings_changed';

// A rejected request with the server's own message, its HTTP status (absent
// for a network failure) and its error code (empty when the server sent none).
export class UsageExportApiError extends Error {
  readonly status?: number;
  readonly code: string;

  constructor(message: string, status?: number, code = '') {
    super(message);
    this.name = 'UsageExportApiError';
    this.status = status;
    this.code = code;
  }
}

const FALLBACK_ERROR = 'Manager Server request failed';

function toUsageExportError(error: unknown): UsageExportApiError {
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
    return new UsageExportApiError(
      message || error.message || FALLBACK_ERROR,
      error.response?.status,
      code
    );
  }
  if (error instanceof Error) return new UsageExportApiError(error.message || FALLBACK_ERROR);
  return new UsageExportApiError(FALLBACK_ERROR);
}

async function usageExportRequest<T>(
  base: string,
  key: string,
  suffix: string,
  method: 'GET' | 'PUT' | 'POST',
  data?: unknown
): Promise<T> {
  try {
    const response = await axios.request<T>({
      url: `${normalizeUsageServiceBase(base).replace(/\/+$/, '')}/usage-service/usage-export${suffix}`,
      method,
      data,
      timeout: 30_000,
      headers: { Authorization: `Bearer ${key}` },
    });
    return response.data;
  } catch (error) {
    throw toUsageExportError(error);
  }
}

export function getUsageExport(base: string, key: string): Promise<UsageExportState> {
  return usageExportRequest<UsageExportState>(base, key, '', 'GET');
}

export function saveUsageExport(
  base: string,
  key: string,
  input: UsageExportSettingsInput
): Promise<UsageExportState> {
  return usageExportRequest<UsageExportState>(base, key, '', 'PUT', input);
}

// Starts a manual run. from is an optional UTC hour start (RFC 3339); without
// it the run resumes from the receiver's cursor.
export function runUsageExport(
  base: string,
  key: string,
  from?: string
): Promise<UsageExportState> {
  return usageExportRequest<UsageExportState>(base, key, '/run', 'POST', from ? { from } : {});
}
