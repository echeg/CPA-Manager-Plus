import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import type { TFunction } from 'i18next';
import { Button } from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import { Input } from '@/components/ui/Input';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import { IconChevronRight, IconInfo, IconRefreshCw, IconX } from '@/components/ui/icons';
import { isDemoMode } from '@/features/demo/demoMode';
import { useHeaderRefresh } from '@/hooks/useHeaderRefresh';
import { usePanelFeatureAvailability } from '@/hooks/usePanelFeatureAvailability';
import { useAuthStore, useNotificationStore } from '@/stores';
import { formatDateTime } from '@/utils/format';
import {
  getUsageExport,
  runUsageExport,
  saveUsageExport,
  UsageExportApiError,
  USAGE_EXPORT_ERROR_SERVICE_KEY_FOR_NEW_RECEIVER,
  USAGE_EXPORT_ERROR_SETTINGS_CHANGED,
  type UsageExportAliasSync,
  type UsageExportRunSummary,
  type UsageExportSettings,
  type UsageExportSettingsInput,
  type UsageExportState,
  type UsageExportStatus,
} from './usageExportApi';
import {
  bucketToDisplayHour,
  bucketToInput,
  inputToBucket,
  inputToDisplayHour,
} from './usageExportHours';
import styles from './UsageExportPage.module.scss';

// How often the status is re-read while a run is in progress.
export const USAGE_EXPORT_POLL_INTERVAL_MS = 2_000;
// How long after the turn of a UTC hour the status is re-read, so a warning
// hour the receiver no longer accepts is not offered; the delay leaves room
// for the server's clock to turn the hour too.
export const USAGE_EXPORT_HOUR_TURN_DELAY_MS = 30_000;
const HOUR_MS = 3_600_000;
const DEFAULT_INTERVAL_MINUTES = 5;

interface FormState {
  enabled: boolean;
  receiverUrl: string;
  serviceKey: string;
  clearKey: boolean;
  source: string;
  interval: string;
}

interface RequestError {
  message: string;
  code: string;
}

const emptyForm: FormState = {
  enabled: false,
  receiverUrl: '',
  serviceKey: '',
  clearKey: false,
  source: '',
  interval: String(DEFAULT_INTERVAL_MINUTES),
};

function formFromSettings(settings: UsageExportSettings): FormState {
  return {
    enabled: settings.enabled,
    receiverUrl: settings.receiver_base_url,
    serviceKey: '',
    clearKey: false,
    source: settings.source,
    interval: String(settings.interval_minutes),
  };
}

function toRequestError(error: unknown): RequestError {
  if (error instanceof UsageExportApiError) return { message: error.message, code: error.code };
  if (error instanceof Error) return { message: error.message, code: '' };
  return { message: String(error), code: '' };
}

// The interval Save sends for the field's text: an empty or non-numeric one
// sends the default.
function intervalToSave(text: string): number {
  const interval = Math.trunc(Number(text));
  return text.trim() === '' || !Number.isFinite(interval) ? DEFAULT_INTERVAL_MINUTES : interval;
}

// White space at either end of a text field, as the browser or the server
// counts it: String.prototype.trim's (\s) and Go's strings.TrimSpace's, which
// adds U+0085. The server trims the receiver address, the source and the key,
// so Save sends them trimmed of both and the form compares them that way;
// the server's own trimming then leaves them as the form saw them.
const FIELD_SPACE = /^[\s\u0085]+|[\s\u0085]+$/g;

function trimField(text: string): string {
  return text.replace(FIELD_SPACE, '');
}

// The save request: an empty key field keeps the stored key, the clear
// action removes it. revision is that of the settings the form shows, so the
// server refuses the save if they were saved again since.
function toSettingsInput(form: FormState, revision: number): UsageExportSettingsInput {
  const input: UsageExportSettingsInput = {
    revision,
    enabled: form.enabled,
    receiver_base_url: trimField(form.receiverUrl),
    source: trimField(form.source),
    interval_minutes: intervalToSave(form.interval),
  };
  const key = trimField(form.serviceKey);
  if (form.clearKey) input.clear_service_key = true;
  else if (key) input.service_key = key;
  return input;
}

interface Warning {
  id: string;
  text: string;
  bucket: string | null;
}

// Warnings of the last run, plus the capped catch-up notice, which comes from
// backfill_from because a capped run's gap is no longer in the next last_run.
function statusWarnings(status: UsageExportStatus, t: TFunction) {
  const warnings = status.last_run ? runWarnings(status.last_run, t) : [];
  if (status.backfill_from) {
    warnings.push({
      id: 'capped',
      text: status.backfill_expired
        ? t('usage_export.warning_capped') + ' ' + t('usage_export.warning_capped_expired')
        : t('usage_export.warning_capped'),
      bucket: status.backfill_from,
    });
  }
  return warnings;
}

// Codes of a warning or skipped alias sync that have their own explanation.
// http_<status> is matched separately; any other code gets the fallback text
// that names it.
const ALIAS_SYNC_CODE_KEYS = new Map<string, string>([
  ['not_supported', 'usage_export.alias_sync.code_not_supported'],
  ['unavailable', 'usage_export.alias_sync.code_unavailable'],
  ['aliases_rejected', 'usage_export.alias_sync.code_aliases_rejected'],
  ['client_keys_unavailable', 'usage_export.alias_sync.code_client_keys_unavailable'],
  ['too_many_aliases', 'usage_export.alias_sync.code_too_many_aliases'],
]);

const ALIAS_SYNC_OUTCOME_KEYS = new Map<string, string>([
  ['ok', 'usage_export.alias_sync.outcome_ok'],
  ['stale', 'usage_export.alias_sync.outcome_stale'],
  ['warning', 'usage_export.alias_sync.outcome_warning'],
  ['skipped', 'usage_export.alias_sync.outcome_skipped'],
]);

// The detail of an alias sync: the counts when the receiver took the snapshot
// (ok, or stale when it already had a newer one), otherwise what the code means.
function aliasSyncDetail(alias: UsageExportAliasSync, t: TFunction): string {
  if (alias.outcome === 'ok' || alias.outcome === 'stale') {
    return t('usage_export.alias_sync.counts', {
      sent: alias.sent,
      filtered: alias.filtered,
      stored: alias.stored,
      removed: alias.removed,
    });
  }
  const httpStatus = /^http_(\d{3})$/.exec(alias.code);
  if (httpStatus) return t('usage_export.alias_sync.code_http_status', { status: httpStatus[1] });
  const key = ALIAS_SYNC_CODE_KEYS.get(alias.code);
  if (key) return t(key, { rejected: alias.rejected });
  return t('usage_export.alias_sync.code_other', { code: alias.code || '-' });
}

function aliasSyncText(
  alias: UsageExportAliasSync,
  t: TFunction,
  formatTime: (value: string | null | undefined) => string
): string {
  const outcomeKey = ALIAS_SYNC_OUTCOME_KEYS.get(alias.outcome);
  const outcome = outcomeKey ? t(outcomeKey) : alias.outcome;
  return [formatTime(alias.at), outcome, aliasSyncDetail(alias, t)].join(' · ');
}

function runWarnings(run: UsageExportRunSummary, t: TFunction) {
  const warnings: Warning[] = [];
  if (run.skipped_keys > 0) {
    warnings.push({
      id: 'skipped',
      text: t('usage_export.warning_skipped_keys', { count: run.skipped_keys }),
      bucket: null,
    });
  }
  if (run.invalid_rows > 0) {
    warnings.push({
      id: 'invalid',
      text: t('usage_export.warning_invalid_rows', { count: run.invalid_rows }),
      bucket: run.first_invalid_bucket,
    });
  }
  if (run.incomplete_hours > 0) {
    warnings.push({
      id: 'incomplete',
      text: t('usage_export.warning_incomplete_hours', { count: run.incomplete_hours }),
      bucket: run.first_incomplete_bucket,
    });
  }
  // These hours can no longer be sent, so there is no start hour to offer.
  if (run.expired_hours > 0) {
    warnings.push({
      id: 'expired',
      text: t('usage_export.warning_expired_hours', { count: run.expired_hours }),
      bucket: null,
    });
  }
  return warnings;
}

// The form: the latest settings the server reported and the operator's
// unsaved edits over them, field by field. A field without an edit shows the
// latest settings, so a refresh shows what another operator changed; a save
// based on settings that were saved again since is refused by the server.
// bases holds what an edited field showed before its first edit. keyDropped
// reports a typed key that a refresh discarded (see followServer).
interface FormModel {
  server: FormState;
  edits: Partial<FormState>;
  bases: Partial<FormState>;
  keyDropped: boolean;
}

const emptyModel: FormModel = { server: emptyForm, edits: {}, bases: {}, keyDropped: false };

// scheme://host[:port] of a receiver address, the unit the server binds the
// service key to; the address itself when the server would refuse it.
function receiverOrigin(url: string): string {
  return canonicalReceiver(url)?.origin ?? trimField(url);
}

// Whether two values of a field read the same: Save trims the receiver
// address and the source (see trimField), neither of which may hold a space.
function sameValue<K extends keyof FormState>(field: K, a: FormState[K], b: FormState[K]) {
  if ((field === 'receiverUrl' || field === 'source') && typeof a === 'string') {
    return trimField(a) === trimField(b as string);
  }
  return a === b;
}

// Whether Go's net/url leaves a path byte unescaped: letters, digits and
// -_.~$&+,/:;= and @.
function goKeepsPathByte(byte: number): boolean {
  return (
    (byte >= 0x30 && byte <= 0x39) ||
    (byte >= 0x41 && byte <= 0x5a) ||
    (byte >= 0x61 && byte <= 0x7a) ||
    (byte < 0x80 && '-_.~$&+,/:;=@'.includes(String.fromCharCode(byte)))
  );
}

// A receiver path as the server writes it back (Go's URL.EscapedPath): as
// typed when it holds only characters a path may carry unescaped, %XX
// sequences included; otherwise decoded and escaped again byte by byte, so
// /café is stored as /caf%C3%A9. null for a path the server refuses: a
// stray %, or a query or fragment.
function goEscapedPath(path: string): string | null {
  if (/[?#]|%(?![0-9a-fA-F]{2})/.test(path)) return null;
  if (/^[\w\-.~$&+,/:;=@!'()*[\]%]*$/.test(path)) return path;
  const bytes: number[] = [];
  const utf8 = new TextEncoder().encode(path);
  for (let i = 0; i < utf8.length; i++) {
    if (utf8[i] === 0x25) {
      bytes.push(parseInt(String.fromCharCode(utf8[i + 1], utf8[i + 2]), 16));
      i += 2;
    } else {
      bytes.push(utf8[i]);
    }
  }
  return bytes
    .map((byte) =>
      goKeepsPathByte(byte)
        ? String.fromCharCode(byte)
        : '%' + byte.toString(16).toUpperCase().padStart(2, '0')
    )
    .join('');
}

// The scheme, the host and an optional port of a receiver address in the
// forms the server accepts: a host name of ASCII letters, digits, dots, dashes
// and underscores, or a bracketed IPv6 address without a zone. Their
// canonical form is only lower casing, so it is derived here as the server
// does it; the browser's URL parser is not used, since it maps hosts the
// server refuses or keeps as typed (İ.example, a zone, an IPv6 or IPv4
// literal spelled long) to other addresses.
const RECEIVER_AUTHORITY = /^(https?):\/\/(\[[0-9a-f:.]+\]|[a-z0-9._-]+)(?::(\d*))?(?=[/?#]|$)/i;

// A receiver address as the server stores it, split into origin and path:
// scheme and host in lower case, the port as a plain number and none when it
// is the default, the path escaped as Go escapes it, trailing slashes
// trimmed. null for an address the server refuses.
function canonicalReceiver(url: string): { origin: string; path: string } | null {
  const trimmed = trimField(url);
  // Go refuses any control character.
  if ([...trimmed].some((char) => char < ' ' || char === '\x7f')) return null;
  const match = RECEIVER_AUTHORITY.exec(trimmed);
  if (!match) return null;
  const [authority, scheme, host, port = ''] = match;
  const path = goEscapedPath(trimmed.slice(authority.length));
  if (path === null) return null;
  const lowerScheme = scheme.toLowerCase();
  let shownPort = '';
  if (port !== '') {
    const number = Number(port);
    if (number < 1 || number > 65535) return null;
    const isDefault =
      (lowerScheme === 'https' && number === 443) || (lowerScheme === 'http' && number === 80);
    if (!isDefault) shownPort = ':' + number;
  }
  return {
    origin: `${lowerScheme}://${host.toLowerCase()}${shownPort}`,
    path: path.replace(/\/+$/, ''),
  };
}

// The receiver address as the server stores it (see canonicalReceiver). An
// address the server refuses stays as typed, trimmed.
function savedReceiver(url: string): string {
  const parts = canonicalReceiver(url);
  return parts ? parts.origin + parts.path : trimField(url);
}

// Whether two values of a field are saved as the same setting: the server
// stores the receiver address in its canonical form, and Save sends the
// interval as a whole number.
function savesSame<K extends keyof FormState>(field: K, a: FormState[K], b: FormState[K]) {
  if (field === 'receiverUrl') return savedReceiver(a as string) === savedReceiver(b as string);
  if (field === 'interval') return intervalToSave(a as string) === intervalToSave(b as string);
  return sameValue(field, a, b);
}

const shownReceiver = (model: FormModel) => model.edits.receiverUrl ?? model.server.receiverUrl;

// A typed key, or a pending removal, was meant for the receiver the form
// showed then. When the shown receiver moves to another origin without the
// operator entering it, saving would pair the key edit with that receiver, so
// it is discarded and must be made again.
function dropKeyEditIfReceiverMoved(model: FormModel, shownBefore: string): FormModel {
  if (!('serviceKey' in model.edits || 'clearKey' in model.edits)) return model;
  if (receiverOrigin(shownBefore) === receiverOrigin(shownReceiver(model))) return model;
  const edits = { ...model.edits };
  const bases = { ...model.bases };
  delete edits.serviceKey;
  delete bases.serviceKey;
  delete edits.clearKey;
  delete bases.clearKey;
  return { ...model, edits, bases, keyDropped: true };
}

// Applies the latest settings a read reported under the unsaved edits.
//   - An edit the latest settings now match is no edit any more: the field
//     follows the server again, also when it changes later.
//   - An edit that is saved as the previous settings were, such as an
//     address with a trailing slash or an interval of 05, is kept as typed
//     while they stay; once they change, the field follows them, since
//     saving the edit would put the previous settings back.
//   - A pending key removal is done once no key is stored.
//   - A key edit is discarded when the shown receiver moves to another
//     origin (see dropKeyEditIfReceiverMoved).
function followServer(model: FormModel, server: FormState, keyStored: boolean): FormModel {
  const edits = { ...model.edits };
  const bases = { ...model.bases };
  for (const field of Object.keys(edits) as (keyof FormState)[]) {
    const edit = edits[field]!;
    const previous = model.server[field];
    const rewrotePrevious =
      savesSame(field, edit, previous) && !savesSame(field, server[field], previous);
    if (sameValue(field, edit, server[field]) || rewrotePrevious) {
      delete edits[field];
      delete bases[field];
    }
  }
  if (!keyStored) {
    delete edits.clearKey;
    delete bases.clearKey;
  }
  return dropKeyEditIfReceiverMoved({ ...model, server, edits, bases }, shownReceiver(model));
}

// Records one field's edit. An edit back to the value the field showed before
// it, or to the latest settings, is no edit: the field follows the server
// again. Once a refresh has moved the setting away from that value, an edit
// saved as it, such as an interval of 05 for 5, is an undo too: saving it
// would put the previous setting back. A cleared field is still being typed.
function editField<K extends keyof FormState>(
  model: FormModel,
  field: K,
  value: FormState[K]
): FormModel {
  const base = field in model.bases ? model.bases[field]! : model.server[field];
  const edits = { ...model.edits };
  const bases = { ...model.bases };
  const rewritesBase =
    typeof value === 'string' &&
    trimField(value) !== '' &&
    !savesSame(field, base, model.server[field]) &&
    savesSame(field, value, base);
  if (
    sameValue(field, value, base) ||
    rewritesBase ||
    sameValue(field, value, model.server[field])
  ) {
    delete edits[field];
    delete bases[field];
  } else {
    edits[field] = value;
    bases[field] = base;
  }
  return { ...model, edits, bases };
}

export function UsageExportPage() {
  const { t, i18n } = useTranslation();
  const { showNotification } = useNotificationStore();
  const auth = useAuthStore((s) => s.isAuthenticated);
  const managementKey = useAuthStore((s) => s.managementKey);
  const availability = usePanelFeatureAvailability();
  const base = availability.managerServiceBase;
  // Same guard as the update check: nothing network-bound without a Manager
  // Server or on the demo site.
  const available =
    auth && availability.managerServiceAvailable && !!base && !(__DEMO_SITE__ && isDemoMode());

  const [data, setData] = useState<UsageExportState | null>(null);
  const [loadError, setLoadError] = useState('');
  const [model, setModel] = useState<FormModel>(emptyModel);
  const form: FormState = { ...model.server, ...model.edits };
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<RequestError | null>(null);
  const [runFrom, setRunFrom] = useState('');
  const [starting, setStarting] = useState(false);
  const [runError, setRunError] = useState('');
  // Bumped by every failed read so the poll timer re-arms: a failure changes
  // no data.
  const [readFailures, setReadFailures] = useState(0);
  const titleRef = useRef<HTMLHeadingElement>(null);
  // Only the latest read may apply its answer.
  const reads = useRef(0);
  // Bumped when the page leaves or the server changes; a save or run start
  // applies its answer only within the session it started in.
  const session = useRef(0);

  useEffect(() => {
    titleRef.current?.focus({ preventScroll: true });
  }, []);

  // Applies a server answer. Unedited fields follow it; unsaved edits are
  // kept until a save, which resets them.
  const apply = useCallback((next: UsageExportState, resetForm: boolean) => {
    setData(next);
    const server = formFromSettings(next.settings);
    const keyStored = next.settings.service_key_configured || next.settings.service_key_unreadable;
    setModel((old) =>
      resetForm
        ? { server, edits: {}, bases: {}, keyDropped: false }
        : followServer(old, server, keyStored)
    );
  }, []);

  const refresh = useCallback(async () => {
    if (!available) return;
    const request = ++reads.current;
    try {
      const next = await getUsageExport(base, managementKey);
      if (request !== reads.current) return;
      apply(next, false);
      setLoadError('');
    } catch (error) {
      if (request !== reads.current) return;
      setLoadError(toRequestError(error).message);
      setReadFailures((count) => count + 1);
    }
  }, [available, base, managementKey, apply]);

  // Applies the answer of a save or a run start. It is newer than any read
  // still in flight, so those reads are dropped.
  const applyChange = (started: number, next: UsageExportState, resetForm: boolean) => {
    if (started !== session.current) return;
    reads.current += 1;
    apply(next, resetForm);
  };

  useEffect(() => {
    if (!available) return;
    void refresh();
    return () => {
      // Drop answers that arrive after the page left or the server changed.
      reads.current += 1;
      session.current += 1;
    };
  }, [available, refresh]);

  useHeaderRefresh(refresh, available);

  // While a run is in progress, re-read the status; every answer or failed
  // read re-arms the timer, and it stops once the server reports the run
  // finished.
  const running = !!data?.status.running;
  useEffect(() => {
    if (!available || !running) return;
    const timer = setTimeout(() => void refresh(), USAGE_EXPORT_POLL_INTERVAL_MS);
    return () => clearTimeout(timer);
  }, [available, running, data, readFailures, refresh]);

  // The status names only warning hours the receiver accepts when it is
  // read. An idle page is not polled, so it re-reads the status after every
  // turn of the UTC hour, when such an hour may age out. The timer is not
  // re-armed by other reads: one answered just after the turn may have been
  // read before it.
  useEffect(() => {
    if (!available) return;
    let timer: ReturnType<typeof setTimeout>;
    const arm = () => {
      const delay = HOUR_MS - (Date.now() % HOUR_MS) + USAGE_EXPORT_HOUR_TURN_DELAY_MS;
      timer = setTimeout(() => {
        void refresh();
        arm();
      }, delay);
    };
    arm();
    return () => clearTimeout(timer);
  }, [available, refresh]);

  // The updater reads only its argument: React may run it twice.
  const update = (patch: Partial<FormState>) => {
    setModel((old) => {
      let next = old;
      for (const field of Object.keys(patch) as (keyof FormState)[]) {
        next = editField(next, field, patch[field]!);
      }
      // An address edit undone back to its base shows the latest address,
      // which may be another receiver than the one the operator typed.
      if (patch.receiverUrl !== undefined) {
        next = dropKeyEditIfReceiverMoved(next, patch.receiverUrl);
      }
      // A new key edit answers the notice of a discarded one.
      if ('serviceKey' in patch || 'clearKey' in patch) next = { ...next, keyDropped: false };
      return next;
    });
    setSaveError(null);
  };

  const save = async (event?: FormEvent) => {
    event?.preventDefault();
    // A save and a run start answer with the whole state; one at a time, so
    // the older answer never lands last.
    if (!available || !data || saving || starting) return;
    setSaving(true);
    setSaveError(null);
    const started = session.current;
    try {
      const next = await saveUsageExport(
        base,
        managementKey,
        toSettingsInput(form, data.settings.revision)
      );
      applyChange(started, next, true);
      showNotification(t('usage_export.saved'), 'success');
    } catch (error) {
      const failure = toRequestError(error);
      if (failure.code === USAGE_EXPORT_ERROR_SETTINGS_CHANGED) {
        // Show the settings saved meanwhile under the unsaved edits, so the
        // next save is based on them.
        setSaveError({ ...failure, message: t('usage_export.settings_changed') });
        void refresh();
      } else {
        setSaveError(failure);
      }
    } finally {
      setSaving(false);
    }
  };

  const fromBucket = inputToBucket(runFrom);
  const fromInvalid = runFrom.trim() !== '' && !fromBucket;

  const sendNow = async () => {
    if (!available || saving || starting || running || fromInvalid) return;
    setStarting(true);
    setRunError('');
    const started = session.current;
    try {
      const next = await runUsageExport(base, managementKey, fromBucket ?? undefined);
      applyChange(started, next, false);
      showNotification(t('usage_export.run_started'), 'success');
    } catch (error) {
      setRunError(toRequestError(error).message);
    } finally {
      setStarting(false);
    }
  };

  const settings = data?.settings;
  const status = data?.status;
  const keyConfigured = !!settings?.service_key_configured;
  // An unreadable key is still stored (it may be recoverable with the
  // original data key), so it can be cleared like a configured one.
  const keyStored = keyConfigured || !!settings?.service_key_unreadable;
  const newReceiverError = saveError?.code === USAGE_EXPORT_ERROR_SERVICE_KEY_FOR_NEW_RECEIVER;
  const formDisabled = !available || !data || saving;

  const formatTime = (value: string | null | undefined) => {
    if (!value) return t('usage_export.never');
    const date = new Date(value);
    return Number.isFinite(date.getTime())
      ? formatDateTime(date, i18n.language)
      : t('usage_export.never');
  };

  const warnings = status ? statusWarnings(status, t) : [];

  return (
    <div className={styles.page}>
      <nav className={styles.breadcrumb} aria-label={t('common.navigation')}>
        <Link to="/system">{t('nav.system_info')}</Link>
        <IconChevronRight size={13} aria-hidden="true" />
        <span aria-current="page">{t('usage_export.title')}</span>
      </nav>
      <div className={styles.heading}>
        <h1 ref={titleRef} tabIndex={-1}>
          {t('usage_export.title')}
        </h1>
        <p className={styles.subtitle}>{t('usage_export.description')}</p>
      </div>

      {!available ? (
        <Card className={styles.card}>
          <p className={styles.notice} role="status" data-testid="usage-export-unavailable">
            <IconInfo size={18} aria-hidden="true" />
            {t('usage_export.unavailable')}
          </p>
        </Card>
      ) : (
        <>
          {loadError && (
            <p className={styles.error} role="alert" data-testid="usage-export-load-error">
              {t('usage_export.load_failed', { message: loadError })}
            </p>
          )}
          {!data && !loadError && (
            <p className={styles.muted} role="status">
              {t('usage_export.loading')}
            </p>
          )}

          <Card className={styles.card} title={t('usage_export.settings')}>
            {settings?.service_key_unreadable && (
              <p className={styles.warning} role="alert" data-testid="usage-export-key-unreadable">
                <IconInfo size={18} aria-hidden="true" />
                {t('usage_export.service_key_unreadable')}
              </p>
            )}
            <form className={styles.form} onSubmit={(event) => void save(event)}>
              <div className={styles.toggleRow}>
                <div>
                  <span className={styles.fieldLabel}>{t('usage_export.enabled')}</span>
                  <p className={styles.fieldHint}>{t('usage_export.enabled_hint')}</p>
                </div>
                <ToggleSwitch
                  ariaLabel={t('usage_export.enabled')}
                  checked={form.enabled}
                  onChange={(enabled) => update({ enabled })}
                  disabled={formDisabled}
                />
              </div>
              <Input
                id="usage-export-receiver-url"
                label={t('usage_export.receiver_url')}
                hint={t('usage_export.receiver_url_hint')}
                placeholder={t('usage_export.receiver_url_placeholder')}
                value={form.receiverUrl}
                onChange={(event) => update({ receiverUrl: event.target.value })}
                disabled={formDisabled}
                autoComplete="off"
                spellCheck={false}
              />
              <div className={styles.keyField}>
                <div className={styles.keyHeader}>
                  <span
                    className={`${styles.badge} ${keyConfigured ? styles.badgeOn : styles.badgeOff}`}
                    data-testid="usage-export-key-badge"
                  >
                    {t(
                      keyConfigured
                        ? 'usage_export.service_key_configured'
                        : 'usage_export.service_key_not_configured'
                    )}
                  </span>
                  {keyStored && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      onClick={() => update({ clearKey: !form.clearKey, serviceKey: '' })}
                      disabled={formDisabled}
                    >
                      {!form.clearKey && <IconX size={13} aria-hidden="true" />}
                      {t(
                        form.clearKey
                          ? 'usage_export.service_key_clear_undo'
                          : 'usage_export.service_key_clear'
                      )}
                    </Button>
                  )}
                </div>
                <Input
                  id="usage-export-service-key"
                  name="usage-export-service-key"
                  type="password"
                  label={t('usage_export.service_key')}
                  placeholder={t('usage_export.service_key_placeholder')}
                  hint={
                    form.clearKey
                      ? t('usage_export.service_key_clear_pending')
                      : keyConfigured
                        ? t('usage_export.service_key_keep_hint')
                        : undefined
                  }
                  error={
                    newReceiverError
                      ? t('usage_export.service_key_new_receiver')
                      : model.keyDropped
                        ? t('usage_export.service_key_receiver_changed')
                        : undefined
                  }
                  value={form.serviceKey}
                  onChange={(event) => update({ serviceKey: event.target.value })}
                  disabled={formDisabled || form.clearKey}
                  autoComplete="new-password"
                  autoCorrect="off"
                  autoCapitalize="none"
                  spellCheck={false}
                  data-lpignore="true"
                  data-1p-ignore="true"
                />
              </div>
              <div className={styles.row}>
                <Input
                  id="usage-export-source"
                  label={t('usage_export.source')}
                  hint={t('usage_export.source_hint')}
                  placeholder={t('usage_export.source_placeholder')}
                  value={form.source}
                  onChange={(event) => update({ source: event.target.value })}
                  disabled={formDisabled}
                  autoComplete="off"
                  spellCheck={false}
                />
                <Input
                  id="usage-export-interval"
                  type="number"
                  min={1}
                  max={60}
                  step={1}
                  label={t('usage_export.interval')}
                  hint={t('usage_export.interval_hint')}
                  value={form.interval}
                  onChange={(event) => update({ interval: event.target.value })}
                  disabled={formDisabled}
                />
              </div>
              {saveError && (
                <p className={styles.error} role="alert" data-testid="usage-export-save-error">
                  {t('usage_export.save_failed', { message: saveError.message })}
                </p>
              )}
              <div className={styles.actions}>
                <Button type="submit" loading={saving} disabled={formDisabled || starting}>
                  {t(saving ? 'usage_export.saving' : 'usage_export.save')}
                </Button>
              </div>
            </form>
          </Card>

          <Card className={styles.card} title={t('usage_export.status')}>
            <p
              className={running ? styles.running : styles.muted}
              role="status"
              aria-live="polite"
              data-testid="usage-export-running"
            >
              {running && <IconRefreshCw size={14} aria-hidden="true" className={styles.spin} />}
              {t(running ? 'usage_export.running' : 'usage_export.idle')}
            </p>
            {status && (
              <dl className={styles.statusList}>
                <div>
                  <dt>{t('usage_export.last_success')}</dt>
                  <dd>{formatTime(status.last_success_at)}</dd>
                </div>
                <div>
                  <dt>{t('usage_export.last_finished')}</dt>
                  <dd>{formatTime(status.last_finished_at)}</dd>
                </div>
                {status.last_run && (
                  <div>
                    <dt>{t('usage_export.last_run')}</dt>
                    <dd data-testid="usage-export-last-run">
                      {t(
                        status.last_run.trigger === 'manual'
                          ? 'usage_export.trigger_manual'
                          : 'usage_export.trigger_schedule'
                      ) +
                        ' · ' +
                        t('usage_export.run_summary', {
                          hours: status.last_run.hours,
                          rows: status.last_run.rows_sent,
                          changed: status.last_run.rows_changed,
                        })}
                    </dd>
                  </div>
                )}
                {status.alias_sync && (
                  <div>
                    <dt>{t('usage_export.alias_sync.label')}</dt>
                    <dd data-testid="usage-export-alias-sync">
                      {aliasSyncText(status.alias_sync, t, formatTime)}
                    </dd>
                  </div>
                )}
                {status.last_error && (
                  <div>
                    <dt>{t('usage_export.last_error')}</dt>
                    <dd className={styles.errorText} data-testid="usage-export-last-error">
                      {status.last_error}
                    </dd>
                  </div>
                )}
              </dl>
            )}
            {warnings.length > 0 && (
              <section className={styles.warnings} aria-labelledby="usage-export-warnings-title">
                <h3 id="usage-export-warnings-title">{t('usage_export.warnings')}</h3>
                <ul>
                  {warnings.map((warning) => (
                    <li key={warning.id} data-testid={'usage-export-warning-' + warning.id}>
                      <span>{warning.text}</span>
                      {warning.bucket && (
                        <span className={styles.warningHour}>
                          {t('usage_export.first_hour', {
                            hour: bucketToDisplayHour(warning.bucket),
                          })}
                          <Button
                            type="button"
                            variant="ghost"
                            size="xs"
                            onClick={() => setRunFrom(bucketToInput(warning.bucket))}
                          >
                            {t('usage_export.use_as_start')}
                          </Button>
                        </span>
                      )}
                    </li>
                  ))}
                </ul>
              </section>
            )}

            <div className={styles.runBox}>
              <Input
                id="usage-export-run-from"
                type="datetime-local"
                step={3600}
                label={t('usage_export.run_from')}
                hint={
                  fromBucket
                    ? t('usage_export.run_from_preview', { hour: inputToDisplayHour(runFrom) })
                    : t('usage_export.run_from_hint')
                }
                value={runFrom}
                onChange={(event) => {
                  setRunFrom(event.target.value);
                  setRunError('');
                }}
                disabled={!data}
              />
              <Button
                type="button"
                variant="secondary"
                onClick={() => void sendNow()}
                loading={starting}
                disabled={!data || saving || starting || running || fromInvalid}
              >
                {t(starting || running ? 'usage_export.sending' : 'usage_export.send_now')}
              </Button>
            </div>
            {runError && (
              <p className={styles.error} role="alert" data-testid="usage-export-run-error">
                {t('usage_export.run_failed', { message: runError })}
              </p>
            )}
          </Card>
        </>
      )}
    </div>
  );
}
