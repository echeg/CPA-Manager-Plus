import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Modal } from '@/components/ui/Modal';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import type { AccountHealth, AccountHealthModel } from '@/services/api/usageService';
import { shortModelName, shouldShowAccountHealth } from '../accountHealth';
import styles from './AccountHealthBadge.module.scss';

const NO_VALUE = '—';
const percent = (rate: number) => (Number.isFinite(rate) ? `${Math.round(rate * 100)}%` : NO_VALUE);
const seconds = (ms: number) => (ms / 1000).toFixed(1);

interface AccountHealthBadgeProps {
  health: AccountHealth;
  /** Current disabled state of the credential the badge belongs to. */
  disabled?: boolean;
  /** Enables or disables the credential; omitted when the card cannot change it. */
  onSetDisabled?: (disabled: boolean) => Promise<unknown>;
}

/**
 * Backend verdict as-is; shown only for failing or slow accounts. Clicking it opens a
 * centered dialog with the per-model breakdown and the account's enable switch.
 */
export function AccountHealthBadge({ health, disabled = false, onSetDisabled }: AccountHealthBadgeProps) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [saving, setSaving] = useState(false);
  const [toggleError, setToggleError] = useState('');

  const shown = shouldShowAccountHealth(health);
  // Derived reset: a hidden badge never keeps its dialog open.
  if (!shown && open) setOpen(false);

  const focus = health.models.find((item) => item.model === health.verdict_model);
  if (!shown || !focus) return null;

  const model = shortModelName(focus.model);
  const text =
    health.verdict === 'failing'
      ? t('quota_management.compact.health.failing', {
          rate: Math.round(focus.failure_rate * 100),
          model,
          failures: focus.failures,
          requests: focus.requests,
        })
      : t('quota_management.compact.health.slow', {
          model,
          ttft: seconds(focus.median_ttft_ms),
          peer: seconds(focus.peer_median_ttft_ms),
        });
  const ttft = (ms: number, samples = 1) => (samples > 0 && ms > 0 ? `${seconds(ms)}s` : NO_VALUE);
  const row = (item: AccountHealthModel) => (
    <tr key={item.model}>
      <th scope="row">{item.model}</th>
      <td>{item.requests}</td>
      <td>{item.failures}</td>
      <td>{percent(item.failure_rate)}</td>
      <td>{ttft(item.median_ttft_ms, item.ttft_samples)}</td>
      <td>{item.peer_count > 0 ? percent(item.peer_median_failure_rate) : NO_VALUE}</td>
      <td>{item.peer_count > 0 ? ttft(item.peer_median_ttft_ms) : NO_VALUE}</td>
      <td data-verdict={item.verdict}>
        {t(`quota_management.compact.health.verdict_${item.verdict}`)}
      </td>
    </tr>
  );
  const withCodes = health.models.filter((item) => item.error_codes.length > 0);

  const setEnabled = async (enabled: boolean) => {
    if (!onSetDisabled || saving) return;
    setSaving(true);
    setToggleError('');
    try {
      await onSetDisabled(!enabled);
    } catch (err: unknown) {
      setToggleError(
        err instanceof Error && err.message
          ? err.message
          : t('quota_management.compact.health.toggle_failed')
      );
    } finally {
      setSaving(false);
    }
  };

  const title = t('quota_management.compact.health.popover_title');

  return (
    <>
      <button
        type="button"
        className={styles.badge}
        data-health={health.verdict}
        aria-haspopup="dialog"
        aria-expanded={open}
        onClick={() => setOpen(true)}
      >
        {text}
      </button>
      <Modal open={open} title={title} width={640} onClose={() => setOpen(false)}>
        <div className={styles.body} data-health-dialog="">
          <div className={styles.scroll}>
            <table className={styles.table}>
              <thead>
                <tr>
                  <th scope="col">{t('quota_management.compact.health.col_model')}</th>
                  <th scope="col">{t('quota_management.compact.health.col_requests')}</th>
                  <th scope="col">{t('quota_management.compact.health.col_failures')}</th>
                  <th scope="col">{t('quota_management.compact.health.col_failure_rate')}</th>
                  <th scope="col">{t('quota_management.compact.health.col_ttft')}</th>
                  <th scope="col">{t('quota_management.compact.health.col_peer_failure_rate')}</th>
                  <th scope="col">{t('quota_management.compact.health.col_peer_ttft')}</th>
                  <th scope="col">{t('quota_management.compact.health.col_verdict')}</th>
                </tr>
              </thead>
              <tbody>{health.models.map(row)}</tbody>
            </table>
          </div>
          {withCodes.length > 0 && (
            <ul className={styles.codes}>
              {withCodes.map((item) => (
                <li key={item.model}>
                  <b>{shortModelName(item.model)}</b>
                  {item.error_codes.map((code) => (
                    <span
                      key={`${code.code}:${code.counted}`}
                      data-counted={code.counted ? 'true' : 'false'}
                    >
                      {`${code.code} ×${code.count}`}
                      {!code.counted && ` (${t('quota_management.compact.health.not_counted')})`}
                    </span>
                  ))}
                </li>
              ))}
            </ul>
          )}
          {onSetDisabled && (
            <div className={styles.status} data-health-status="">
              <ToggleSwitch
                checked={!disabled}
                disabled={saving}
                onChange={(enabled) => void setEnabled(enabled)}
                label={t('quota_management.compact.health.account_enabled')}
                labelPosition="left"
              />
              <span className={styles.hint}>
                {t('quota_management.compact.health.disabled_hint')}
              </span>
              {toggleError && (
                <span className={styles.error} role="alert">
                  {toggleError}
                </span>
              )}
            </div>
          )}
        </div>
      </Modal>
    </>
  );
}
