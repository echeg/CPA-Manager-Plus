import { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { AccountHealth, AccountHealthModel } from '@/services/api/usageService';
import { shortModelName } from '../accountHealth';
import styles from './AccountHealthBadge.module.scss';

const NO_VALUE = '—';
const percent = (rate: number) => (Number.isFinite(rate) ? `${Math.round(rate * 100)}%` : NO_VALUE);
const seconds = (ms: number) => (ms / 1000).toFixed(1);

/** The badge renders only for a failing or slow verdict whose model entry exists. */
export function shouldShowAccountHealth(health: AccountHealth): boolean {
  return (
    health.verdict !== 'ok' && health.models.some((item) => item.model === health.verdict_model)
  );
}

/** Backend verdict as-is; shown only for failing or slow accounts, with a per-model popover. */
export function AccountHealthBadge({ health }: { health: AccountHealth }) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLSpanElement>(null);

  const shown = shouldShowAccountHealth(health);

  useEffect(() => {
    if (!shown) setOpen(false);
  }, [shown]);

  useEffect(() => {
    if (!open || !shown) return undefined;
    const onPointerDown = (event: Event) => {
      const root = rootRef.current;
      const target = event.target as Parameters<HTMLElement['contains']>[0];
      if (root && target && !root.contains(target)) setOpen(false);
    };
    const onKeyDown = (event: Event) => {
      if ((event as KeyboardEvent).key === 'Escape') setOpen(false);
    };
    document.addEventListener('mousedown', onPointerDown);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onPointerDown);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, [open, shown]);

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

  return (
    <span className={styles.wrap} ref={rootRef}>
      <button
        type="button"
        className={styles.badge}
        data-health={health.verdict}
        aria-expanded={open}
        onClick={() => setOpen((value) => !value)}
      >
        {text}
      </button>
      {open && (
        <div
          className={styles.popover}
          data-health-popover=""
          role="dialog"
          aria-label={t('quota_management.compact.health.popover_title')}
        >
          <div className={styles.title}>{t('quota_management.compact.health.popover_title')}</div>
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
                    <span key={code.code} data-counted={code.counted ? 'true' : 'false'}>
                      {`${code.code} ×${code.count}`}
                      {!code.counted && ` (${t('quota_management.compact.health.not_counted')})`}
                    </span>
                  ))}
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
    </span>
  );
}
