import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';
import { Link } from 'react-router-dom';
import { useTranslation } from 'react-i18next';
import type { TFunction } from 'i18next';
import { Button } from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import { Input } from '@/components/ui/Input';
import { Select } from '@/components/ui/Select';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import { IconChevronRight, IconInfo, IconSend, IconX } from '@/components/ui/icons';
import { isDemoMode } from '@/features/demo/demoMode';
import { useHeaderRefresh } from '@/hooks/useHeaderRefresh';
import { usePanelFeatureAvailability } from '@/hooks/usePanelFeatureAvailability';
import { useAuthStore, useNotificationStore } from '@/stores';
import { formatDateTime } from '@/utils/format';
import {
  ALERTS_ERROR_SEND_FAILED,
  ALERTS_ERROR_SETTINGS_CHANGED,
  AlertsApiError,
  getAlertSettings,
  getAlertStatus,
  isAlertsErrorCode,
  saveAlertSettings,
  sendAlertTest,
  type AlertForecast,
  type AlertFiring,
  type AlertHistoryEntry,
  type AlertKindToggles,
  type AlertLanguage,
  type AlertSeverity,
  type AlertSettings,
  type AlertSettingsInput,
  type AlertStatus,
} from './alertsApi';
import styles from './AlertsPage.module.scss';

// How often the status is re-read while the page is open. The server polls
// CPA every 60 s, so a faster refresh would show nothing new.
export const ALERTS_STATUS_POLL_INTERVAL_MS = 30_000;

const KIND_KEYS: (keyof AlertKindToggles)[] = [
  'down',
  'capacity',
  'forecast',
  'fallback',
  'cpa_unreachable',
];
const PROVIDERS = ['claude', 'codex'] as const;

interface FormState {
  enabled: boolean;
  botToken: string;
  clearToken: boolean;
  chatId: string;
  language: AlertLanguage;
  capacityThreshold: string;
  forecastHorizon: string;
  downAfter: string;
  fallbackQuiet: string;
  kinds: AlertKindToggles;
}

interface RequestError {
  message: string;
  code: string;
}

function formFromSettings(settings: AlertSettings): FormState {
  return {
    enabled: settings.enabled,
    botToken: '',
    clearToken: false,
    chatId: settings.chat_id,
    language: settings.language,
    capacityThreshold: String(settings.capacity_threshold),
    forecastHorizon: String(settings.forecast_horizon_hours),
    downAfter: String(settings.down_after_minutes),
    fallbackQuiet: String(settings.fallback_quiet_minutes),
    kinds: { ...settings.kinds },
  };
}

// A number field as Save sends it: empty or unparsable text is left out, so
// the server applies its default; anything else goes as typed and the server
// validates the range.
function numberToSave(text: string): number | undefined {
  if (text.trim() === '') return undefined;
  const value = Number(text);
  return Number.isFinite(value) ? value : undefined;
}

// The save request. An empty token field keeps the stored token, the clear
// action removes it. revision is that of the settings the form shows, so the
// server refuses the save if they were saved again since.
function toSettingsInput(form: FormState, revision: number): AlertSettingsInput {
  const input: AlertSettingsInput = {
    revision,
    enabled: form.enabled,
    chat_id: form.chatId.trim(),
    language: form.language,
    capacity_threshold: numberToSave(form.capacityThreshold),
    forecast_horizon_hours: numberToSave(form.forecastHorizon),
    down_after_minutes: numberToSave(form.downAfter),
    fallback_quiet_minutes: numberToSave(form.fallbackQuiet),
    kinds: { ...form.kinds },
  };
  const token = form.botToken.trim();
  if (form.clearToken) input.clear_bot_token = true;
  else if (token) input.bot_token = token;
  return input;
}

function toRequestError(error: unknown): RequestError {
  if (error instanceof AlertsApiError) return { message: error.message, code: error.code };
  if (error instanceof Error) return { message: error.message, code: '' };
  return { message: String(error), code: '' };
}

// The text of a failed request: the translated code when the server sent a
// known one, its own message otherwise.
function errorText(error: RequestError, t: TFunction): string {
  if (error.code === ALERTS_ERROR_SEND_FAILED) {
    return t('alerts.errors.send_failed', { message: error.message });
  }
  if (isAlertsErrorCode(error.code)) return t(`alerts.errors.${error.code}`);
  return error.message;
}

// The form fields edited one by one; each kind toggle is its own field.
type FieldEdits = Partial<Omit<FormState, 'kinds'>>;

// The form: the latest settings the server reported and the operator's
// unsaved edits over them. A field without an edit follows the server, so a
// refresh after a conflicting save shows the settings saved meanwhile under
// the edits; an edit back to the server's value is no edit any more. Kind
// toggles are edited per kind, so a toggle another operator saved meanwhile
// is shown and kept.
interface FormModel {
  server: FormState;
  edits: FieldEdits;
  kindEdits: Partial<AlertKindToggles>;
}

function formOf(model: FormModel): FormState {
  return {
    ...model.server,
    ...model.edits,
    kinds: { ...model.server.kinds, ...model.kindEdits },
  };
}

const emptyForm: FormState = {
  enabled: false,
  botToken: '',
  clearToken: false,
  chatId: '',
  language: 'ru',
  capacityThreshold: '1',
  forecastHorizon: '12',
  downAfter: '5',
  fallbackQuiet: '15',
  kinds: { down: true, capacity: true, forecast: true, fallback: true, cpa_unreachable: true },
};

function editField<K extends keyof FieldEdits>(
  model: FormModel,
  field: K,
  value: FormState[K]
): FormModel {
  const edits = { ...model.edits };
  if (value === model.server[field]) delete edits[field];
  else edits[field] = value;
  return { ...model, edits };
}

function editKind(model: FormModel, kind: keyof AlertKindToggles, on: boolean): FormModel {
  const kindEdits = { ...model.kindEdits };
  if (on === model.server.kinds[kind]) delete kindEdits[kind];
  else kindEdits[kind] = on;
  return { ...model, kindEdits };
}

function followServer(model: FormModel, server: FormState, tokenStored: boolean): FormModel {
  const edits = { ...model.edits };
  for (const field of Object.keys(edits) as (keyof FieldEdits)[]) {
    if (edits[field] === server[field]) delete edits[field];
  }
  const kindEdits = { ...model.kindEdits };
  for (const kind of Object.keys(kindEdits) as (keyof AlertKindToggles)[]) {
    if (kindEdits[kind] === server.kinds[kind]) delete kindEdits[kind];
  }
  // A pending removal is done once no token is stored.
  if (!tokenStored) delete edits.clearToken;
  return { server, edits, kindEdits };
}

const providerName = (provider: string | undefined, t: TFunction) =>
  provider === 'claude' || provider === 'codex' ? t(`alerts.providers.${provider}`) : provider;

// What a firing alert is about: the provider and, for a down subscription,
// the credential.
function firingSubject(firing: AlertFiring, t: TFunction): string {
  const parts = [
    providerName(firing.data.provider, t),
    firing.data.label || firing.data.auth_index,
  ].filter(Boolean);
  return parts.length ? parts.join(' · ') : firing.key;
}

// What a history entry is about, from its condition key
// (kind:provider[:auth_index]); history carries no payload.
function keySubject(entry: AlertHistoryEntry, t: TFunction): string {
  const [, provider, ...rest] = entry.key.split(':');
  const parts = [providerName(provider, t), rest.join(':')].filter(Boolean);
  return parts.length ? parts.join(' · ') : entry.key;
}

function kindLabel(kind: string, t: TFunction): string {
  return t(`alerts.kinds.${kind}`, { defaultValue: kind });
}

function severityLabel(severity: string, t: TFunction): string {
  return t(`alerts.severities.${severity}`, { defaultValue: severity });
}

const severityClass: Record<AlertSeverity, string> = {
  warning: styles.severityWarning,
  critical: styles.severityCritical,
};

// The time until a forecast ETA in its two largest units, such as 5 h 30 m
// or 2 d 3 h; under a minute shows as 0 m.
function formatEta(ms: number, t: TFunction): string {
  const totalMinutes = Math.max(0, Math.floor(ms / 60_000));
  const days = Math.floor(totalMinutes / 1_440);
  const hours = Math.floor((totalMinutes % 1_440) / 60);
  const minutes = totalMinutes % 60;
  const parts = (
    [
      ['d', days],
      ['h', hours],
      ['m', minutes],
    ] as const
  ).filter(([, value]) => value > 0);
  if (!parts.length) return '0' + t('usage_stats.duration_unit_m', { defaultValue: 'm' });
  return parts
    .slice(0, 2)
    .map(([unit, value]) => value + t(`usage_stats.duration_unit_${unit}`, { defaultValue: unit }))
    .join(' ');
}

const formatPercent = (value: number) => (Math.round(value * 10) / 10).toString();

export function AlertsPage() {
  const { t, i18n } = useTranslation();
  const { showNotification } = useNotificationStore();
  const auth = useAuthStore((s) => s.isAuthenticated);
  const managementKey = useAuthStore((s) => s.managementKey);
  const availability = usePanelFeatureAvailability();
  const base = availability.managerServiceBase;
  // Same guard as usage export: nothing network-bound without a Manager
  // Server or on the demo site.
  const available =
    auth && availability.managerServiceAvailable && !!base && !(__DEMO_SITE__ && isDemoMode());

  const [settings, setSettings] = useState<AlertSettings | null>(null);
  const [status, setStatus] = useState<AlertStatus | null>(null);
  const [loadError, setLoadError] = useState('');
  const [statusError, setStatusError] = useState('');
  const [model, setModel] = useState<FormModel>({ server: emptyForm, edits: {}, kindEdits: {} });
  const form = formOf(model);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<RequestError | null>(null);
  const [testing, setTesting] = useState(false);
  const [testError, setTestError] = useState<RequestError | null>(null);
  const titleRef = useRef<HTMLHeadingElement>(null);
  // Only the latest read of each kind may apply its answer.
  const settingsReads = useRef(0);
  const statusReads = useRef(0);
  // Bumped when the page leaves or the server changes; a save or test applies
  // its answer only within the session it started in.
  const session = useRef(0);

  useEffect(() => {
    titleRef.current?.focus({ preventScroll: true });
  }, []);

  const applySettings = useCallback((next: AlertSettings, resetForm: boolean) => {
    setSettings(next);
    const server = formFromSettings(next);
    const tokenStored = next.bot_token_set || next.bot_token_unreadable;
    setModel((old) =>
      resetForm ? { server, edits: {}, kindEdits: {} } : followServer(old, server, tokenStored)
    );
  }, []);

  const refreshSettings = useCallback(async () => {
    if (!available) return;
    const request = ++settingsReads.current;
    try {
      const next = await getAlertSettings(base, managementKey);
      if (request !== settingsReads.current) return;
      applySettings(next, false);
      setLoadError('');
    } catch (error) {
      if (request !== settingsReads.current) return;
      setLoadError(toRequestError(error).message);
    }
  }, [available, base, managementKey, applySettings]);

  const refreshStatus = useCallback(async () => {
    if (!available) return;
    const request = ++statusReads.current;
    try {
      const next = await getAlertStatus(base, managementKey);
      if (request !== statusReads.current) return;
      setStatus(next);
      setStatusError('');
    } catch (error) {
      if (request !== statusReads.current) return;
      setStatusError(toRequestError(error).message);
    }
  }, [available, base, managementKey]);

  const refresh = useCallback(
    () => Promise.all([refreshSettings(), refreshStatus()]).then(() => undefined),
    [refreshSettings, refreshStatus]
  );

  useEffect(() => {
    if (!available) return;
    void refresh();
    return () => {
      // Drop answers that arrive after the page left or the server changed.
      settingsReads.current += 1;
      statusReads.current += 1;
      session.current += 1;
    };
  }, [available, refresh]);

  useHeaderRefresh(refresh, available);

  useEffect(() => {
    if (!available) return;
    const timer = setInterval(() => void refreshStatus(), ALERTS_STATUS_POLL_INTERVAL_MS);
    return () => clearInterval(timer);
  }, [available, refreshStatus]);

  // The updater reads only its argument: React may run it twice.
  const update = (patch: FieldEdits) => {
    setModel((old) => {
      let next = old;
      for (const field of Object.keys(patch) as (keyof FieldEdits)[]) {
        next = editField(next, field, patch[field]!);
      }
      return next;
    });
    setSaveError(null);
  };

  const updateKind = (kind: keyof AlertKindToggles, on: boolean) => {
    setModel((old) => editKind(old, kind, on));
    setSaveError(null);
  };

  const save = async (event?: FormEvent) => {
    event?.preventDefault();
    if (!available || !settings || saving) return;
    setSaving(true);
    setSaveError(null);
    const started = session.current;
    try {
      const next = await saveAlertSettings(
        base,
        managementKey,
        toSettingsInput(form, settings.revision)
      );
      if (started !== session.current) return;
      // The answer is newer than any read still in flight.
      settingsReads.current += 1;
      applySettings(next, true);
      showNotification(t('alerts.saved'), 'success');
      void refreshStatus();
    } catch (error) {
      if (started !== session.current) return;
      const failure = toRequestError(error);
      if (failure.code === ALERTS_ERROR_SETTINGS_CHANGED) {
        // Show the settings saved meanwhile under the unsaved edits, so the
        // next save is based on them.
        setSaveError({ ...failure, message: t('alerts.settings_changed') });
        void refreshSettings();
      } else {
        setSaveError({ ...failure, message: errorText(failure, t) });
      }
    } finally {
      setSaving(false);
    }
  };

  const sendTest = async () => {
    if (!available || !settings || testing) return;
    setTesting(true);
    setTestError(null);
    const started = session.current;
    try {
      await sendAlertTest(base, managementKey);
      if (started !== session.current) return;
      showNotification(t('alerts.test_sent'), 'success');
    } catch (error) {
      if (started !== session.current) return;
      const failure = toRequestError(error);
      setTestError({ ...failure, message: errorText(failure, t) });
    } finally {
      setTesting(false);
      if (started === session.current) void refreshStatus();
    }
  };

  const tokenSet = !!settings?.bot_token_set;
  // An unreadable token is still stored, so it can be cleared like a set one.
  const tokenStored = tokenSet || !!settings?.bot_token_unreadable;
  const formDisabled = !available || !settings || saving;

  const formatTime = (ms: number | null | undefined) =>
    ms ? formatDateTime(new Date(ms), i18n.language) : t('alerts.never');

  const forecastLine = (provider: (typeof PROVIDERS)[number], forecast: AlertForecast) => {
    const name = t(`alerts.providers.${provider}`);
    if (forecast.state === 'ok') {
      return t('alerts.forecast.ok', {
        provider: name,
        eta: formatEta(forecast.eta_ms - Date.now(), t),
      });
    }
    if (forecast.state === 'not_within_horizon') {
      return t('alerts.forecast.not_within_horizon', {
        provider: name,
        hours: settings?.forecast_horizon_hours ?? emptyForm.forecastHorizon,
      });
    }
    return t('alerts.forecast.insufficient_data', { provider: name });
  };

  const numberField = (
    id: string,
    field: 'capacityThreshold' | 'forecastHorizon' | 'downAfter' | 'fallbackQuiet',
    label: string,
    hint: string,
    min: number,
    max: number
  ) => (
    <Input
      id={id}
      type="number"
      min={min}
      max={max}
      step={1}
      label={label}
      hint={hint}
      value={form[field]}
      onChange={(event) => update({ [field]: event.target.value })}
      disabled={formDisabled}
    />
  );

  return (
    <div className={styles.page}>
      <nav className={styles.breadcrumb} aria-label={t('common.navigation')}>
        <Link to="/system">{t('nav.system_info')}</Link>
        <IconChevronRight size={13} aria-hidden="true" />
        <span aria-current="page">{t('alerts.title')}</span>
      </nav>
      <div className={styles.heading}>
        <h1 ref={titleRef} tabIndex={-1}>
          {t('alerts.title')}
        </h1>
        <p className={styles.subtitle}>{t('alerts.description')}</p>
      </div>

      {!available ? (
        <Card className={styles.card}>
          <p className={styles.notice} role="status" data-testid="alerts-unavailable">
            <IconInfo size={18} aria-hidden="true" />
            {t('alerts.unavailable')}
          </p>
        </Card>
      ) : (
        <>
          {loadError && (
            <p className={styles.error} role="alert" data-testid="alerts-load-error">
              {t('alerts.load_failed', { message: loadError })}
            </p>
          )}
          {!settings && !loadError && (
            <p className={styles.muted} role="status">
              {t('alerts.loading')}
            </p>
          )}

          <Card className={styles.card} title={t('alerts.settings')}>
            {settings?.bot_token_unreadable && (
              <p className={styles.warning} role="alert" data-testid="alerts-token-unreadable">
                <IconInfo size={18} aria-hidden="true" />
                {t('alerts.bot_token_unreadable')}
              </p>
            )}
            <form className={styles.form} onSubmit={(event) => void save(event)}>
              <div className={styles.toggleRow}>
                <div>
                  <span className={styles.fieldLabel}>{t('alerts.enabled')}</span>
                  <p className={styles.fieldHint}>{t('alerts.enabled_hint')}</p>
                </div>
                <ToggleSwitch
                  ariaLabel={t('alerts.enabled')}
                  checked={form.enabled}
                  onChange={(enabled) => update({ enabled })}
                  disabled={formDisabled}
                />
              </div>

              <div className={styles.keyField}>
                <div className={styles.keyHeader}>
                  <span
                    className={`${styles.badge} ${tokenSet ? styles.badgeOn : styles.badgeOff}`}
                    data-testid="alerts-token-badge"
                  >
                    {t(tokenSet ? 'alerts.bot_token_set' : 'alerts.bot_token_not_set')}
                  </span>
                  {tokenStored && (
                    <Button
                      type="button"
                      variant="ghost"
                      size="xs"
                      onClick={() => update({ clearToken: !form.clearToken, botToken: '' })}
                      disabled={formDisabled}
                    >
                      {!form.clearToken && <IconX size={13} aria-hidden="true" />}
                      {t(form.clearToken ? 'alerts.bot_token_clear_undo' : 'alerts.bot_token_clear')}
                    </Button>
                  )}
                </div>
                <Input
                  id="alerts-bot-token"
                  name="alerts-bot-token"
                  type="password"
                  label={t('alerts.bot_token')}
                  placeholder={t('alerts.bot_token_placeholder')}
                  hint={
                    form.clearToken
                      ? t('alerts.bot_token_clear_pending')
                      : tokenSet
                        ? t('alerts.bot_token_keep_hint')
                        : t('alerts.bot_token_hint')
                  }
                  value={form.botToken}
                  onChange={(event) => update({ botToken: event.target.value })}
                  disabled={formDisabled || form.clearToken}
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
                  id="alerts-chat-id"
                  label={t('alerts.chat_id')}
                  hint={t('alerts.chat_id_hint')}
                  placeholder={t('alerts.chat_id_placeholder')}
                  value={form.chatId}
                  onChange={(event) => update({ chatId: event.target.value })}
                  disabled={formDisabled}
                  autoComplete="off"
                  spellCheck={false}
                />
                <div className="form-group">
                  <label id="alerts-language-label">{t('alerts.language')}</label>
                  <Select
                    id="alerts-language"
                    ariaLabelledBy="alerts-language-label"
                    value={form.language}
                    options={[
                      { value: 'ru', label: t('alerts.language_ru') },
                      { value: 'en', label: t('alerts.language_en') },
                    ]}
                    onChange={(value) => update({ language: value as AlertLanguage })}
                    disabled={formDisabled}
                    fullWidth
                  />
                </div>
              </div>

              <h3 className={styles.sectionTitle}>{t('alerts.thresholds')}</h3>
              <div className={styles.grid}>
                {numberField(
                  'alerts-capacity-threshold',
                  'capacityThreshold',
                  t('alerts.capacity_threshold'),
                  t('alerts.capacity_threshold_hint'),
                  0,
                  50
                )}
                {numberField(
                  'alerts-forecast-horizon',
                  'forecastHorizon',
                  t('alerts.forecast_horizon'),
                  t('alerts.forecast_horizon_hint'),
                  1,
                  72
                )}
                {numberField(
                  'alerts-down-after',
                  'downAfter',
                  t('alerts.down_after'),
                  t('alerts.down_after_hint'),
                  1,
                  60
                )}
                {numberField(
                  'alerts-fallback-quiet',
                  'fallbackQuiet',
                  t('alerts.fallback_quiet'),
                  t('alerts.fallback_quiet_hint'),
                  1,
                  240
                )}
              </div>

              <h3 className={styles.sectionTitle}>{t('alerts.kinds_title')}</h3>
              <p className={styles.fieldHint}>{t('alerts.kinds_hint')}</p>
              <div className={styles.kinds}>
                {KIND_KEYS.map((kind) => (
                  <div className={styles.toggleRow} key={kind} data-testid={'alerts-kind-' + kind}>
                    <div>
                      <span className={styles.fieldLabel}>{t(`alerts.kinds.${kind}`)}</span>
                      <p className={styles.fieldHint}>{t(`alerts.kind_hints.${kind}`)}</p>
                    </div>
                    <ToggleSwitch
                      ariaLabel={t(`alerts.kinds.${kind}`)}
                      checked={form.kinds[kind]}
                      onChange={(on) => updateKind(kind, on)}
                      disabled={formDisabled}
                    />
                  </div>
                ))}
              </div>

              {saveError && (
                <p className={styles.error} role="alert" data-testid="alerts-save-error">
                  {t('alerts.save_failed', { message: saveError.message })}
                </p>
              )}
              <div className={styles.actions}>
                <span className={styles.fieldHint}>{t('alerts.test_hint')}</span>
                <Button
                  type="button"
                  variant="secondary"
                  onClick={() => void sendTest()}
                  loading={testing}
                  disabled={!settings || testing}
                  data-testid="alerts-test"
                >
                  {!testing && <IconSend size={14} aria-hidden="true" />}
                  {t(testing ? 'alerts.test_sending' : 'alerts.test')}
                </Button>
                <Button type="submit" loading={saving} disabled={formDisabled}>
                  {t(saving ? 'alerts.saving' : 'alerts.save')}
                </Button>
              </div>
              {testError && (
                <p className={styles.error} role="alert" data-testid="alerts-test-error">
                  {t('alerts.test_failed', { message: testError.message })}
                </p>
              )}
            </form>
          </Card>

          <Card className={styles.card} title={t('alerts.status')}>
            {statusError && (
              <p className={styles.error} role="alert" data-testid="alerts-status-error">
                {t('alerts.refresh_failed', { message: statusError })}
              </p>
            )}
            {status && (
              <>
                <dl className={styles.statusList}>
                  <div>
                    <dt>{t('alerts.last_poll')}</dt>
                    <dd data-testid="alerts-last-poll">
                      {status.last_poll_at_ms
                        ? t('alerts.last_poll_at', { time: formatTime(status.last_poll_at_ms) })
                        : t('alerts.never')}
                      {status.last_poll_error && (
                        <span className={styles.errorText}>
                          {' · '}
                          {t('alerts.last_poll_error', { error: status.last_poll_error })}
                        </span>
                      )}
                    </dd>
                  </div>
                  <div>
                    <dt>{t('alerts.last_send')}</dt>
                    <dd
                      data-testid="alerts-last-send"
                      className={
                        status.last_send.at_ms && !status.last_send.ok ? styles.errorText : undefined
                      }
                    >
                      {!status.last_send.at_ms
                        ? t('alerts.never')
                        : status.last_send.ok
                          ? t('alerts.last_send_ok', { time: formatTime(status.last_send.at_ms) })
                          : t('alerts.last_send_failed', {
                              time: formatTime(status.last_send.at_ms),
                              error: status.last_send.error,
                            })}
                    </dd>
                  </div>
                  <div>
                    <dt>{t('alerts.pending')}</dt>
                    <dd data-testid="alerts-pending">{status.pending_count}</dd>
                  </div>
                  <div>
                    <dt>{t('alerts.forecast_title')}</dt>
                    <dd>
                      <ul className={styles.forecastList}>
                        {PROVIDERS.map((provider) => {
                          const forecast = status.forecast[provider];
                          return (
                            <li key={provider} data-testid={'alerts-forecast-' + provider}>
                              <span>{forecastLine(provider, forecast)}</span>
                              {forecast.state !== 'insufficient_data' && (
                                <span className={styles.forecastDetails}>
                                  {t('alerts.forecast.details', {
                                    percent: formatPercent(forecast.remaining_weighted_percent),
                                    burn: formatPercent(forecast.burn_per_hour),
                                  })}
                                </span>
                              )}
                            </li>
                          );
                        })}
                      </ul>
                    </dd>
                  </div>
                </dl>

                <section className={styles.tableSection} aria-labelledby="alerts-firing-title">
                  <h3 id="alerts-firing-title">{t('alerts.firing_title')}</h3>
                  {status.firing.length === 0 ? (
                    <p className={styles.muted} data-testid="alerts-firing-empty">
                      {t('alerts.firing_empty')}
                    </p>
                  ) : (
                    <div className={styles.tableWrap}>
                      <table className={styles.table} data-testid="alerts-firing">
                        <thead>
                          <tr>
                            <th>{t('alerts.columns.time')}</th>
                            <th>{t('alerts.columns.kind')}</th>
                            <th>{t('alerts.columns.severity')}</th>
                            <th>{t('alerts.columns.subject')}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {status.firing.map((firing) => (
                            <tr key={firing.key}>
                              <td>{formatTime(firing.fired_at_ms)}</td>
                              <td>{kindLabel(firing.kind, t)}</td>
                              <td>
                                <span className={`${styles.severity} ${severityClass[firing.severity]}`}>
                                  {severityLabel(firing.severity, t)}
                                </span>
                              </td>
                              <td className={styles.subject}>{firingSubject(firing, t)}</td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </section>

                <section className={styles.tableSection} aria-labelledby="alerts-history-title">
                  <h3 id="alerts-history-title">{t('alerts.history_title')}</h3>
                  {status.history.length === 0 ? (
                    <p className={styles.muted} data-testid="alerts-history-empty">
                      {t('alerts.history_empty')}
                    </p>
                  ) : (
                    <div className={styles.tableWrap}>
                      <table className={styles.table} data-testid="alerts-history">
                        <thead>
                          <tr>
                            <th>{t('alerts.columns.time')}</th>
                            <th>{t('alerts.columns.kind')}</th>
                            <th>{t('alerts.columns.severity')}</th>
                            <th>{t('alerts.columns.subject')}</th>
                            <th>{t('alerts.columns.transition')}</th>
                            <th>{t('alerts.columns.delivery')}</th>
                          </tr>
                        </thead>
                        <tbody>
                          {status.history.map((entry, index) => (
                            <tr key={`${entry.at_ms}-${entry.key}-${index}`}>
                              <td>{formatTime(entry.at_ms)}</td>
                              <td>{kindLabel(entry.kind, t)}</td>
                              <td>
                                <span className={`${styles.severity} ${severityClass[entry.severity]}`}>
                                  {severityLabel(entry.severity, t)}
                                </span>
                              </td>
                              <td className={styles.subject}>{keySubject(entry, t)}</td>
                              <td>
                                {t(`alerts.transitions.${entry.transition}`, {
                                  defaultValue: entry.transition,
                                })}
                              </td>
                              <td className={entry.send_error ? styles.errorText : undefined}>
                                {entry.sent
                                  ? t('alerts.delivery_sent')
                                  : entry.send_error
                                    ? t('alerts.delivery_failed', { error: entry.send_error })
                                    : t('alerts.delivery_pending')}
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  )}
                </section>
              </>
            )}
          </Card>
        </>
      )}
    </div>
  );
}
