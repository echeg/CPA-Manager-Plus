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

// The save request: an empty key field keeps the stored key, the clear
// action removes it.
function toSettingsInput(form: FormState): UsageExportSettingsInput {
  const interval = Math.trunc(Number(form.interval));
  const input: UsageExportSettingsInput = {
    enabled: form.enabled,
    receiver_base_url: form.receiverUrl.trim(),
    source: form.source.trim(),
    interval_minutes:
      form.interval.trim() === '' || !Number.isFinite(interval)
        ? DEFAULT_INTERVAL_MINUTES
        : interval,
  };
  const key = form.serviceKey.trim();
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
      text: t('usage_export.warning_capped'),
      bucket: status.backfill_from,
    });
  }
  return warnings;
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
  return warnings;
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
  const [form, setForm] = useState<FormState>(emptyForm);
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<RequestError | null>(null);
  const [runFrom, setRunFrom] = useState('');
  const [starting, setStarting] = useState(false);
  const [runError, setRunError] = useState('');
  // Bumped by every failed read so the poll timer re-arms: a failure changes
  // no data.
  const [readFailures, setReadFailures] = useState(0);
  const titleRef = useRef<HTMLHeadingElement>(null);
  const formLoaded = useRef(false);
  // Only the latest read may apply its answer.
  const reads = useRef(0);
  // Bumped when the page leaves or the server changes; a save or run start
  // applies its answer only within the session it started in.
  const session = useRef(0);

  useEffect(() => {
    titleRef.current?.focus({ preventScroll: true });
  }, []);

  // Applies a server answer. The form is filled from the first answer and
  // after a save; later reads (polling, header refresh) keep the operator's
  // unsaved edits.
  const apply = useCallback((next: UsageExportState, resetForm: boolean) => {
    setData(next);
    if (resetForm || !formLoaded.current) {
      formLoaded.current = true;
      setForm(formFromSettings(next.settings));
    }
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

  const update = (patch: Partial<FormState>) => {
    setForm((old) => ({ ...old, ...patch }));
    setSaveError(null);
  };

  const save = async (event?: FormEvent) => {
    event?.preventDefault();
    // A save and a run start answer with the whole state; one at a time, so
    // the older answer never lands last.
    if (!available || saving || starting) return;
    setSaving(true);
    setSaveError(null);
    const started = session.current;
    try {
      const next = await saveUsageExport(base, managementKey, toSettingsInput(form));
      applyChange(started, next, true);
      showNotification(t('usage_export.saved'), 'success');
    } catch (error) {
      setSaveError(toRequestError(error));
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
                  {keyConfigured && (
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
                  error={newReceiverError ? t('usage_export.service_key_new_receiver') : undefined}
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
