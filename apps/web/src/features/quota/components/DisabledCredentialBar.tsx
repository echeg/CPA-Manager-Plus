import { useState } from 'react';
import { useTranslation } from 'react-i18next';
import type { AuthFileItem } from '@/features/personal-quota-support/types';
import { AccountTestDialog } from './AccountTestDialog';
import styles from './AccountHealthBadge.module.scss';

interface DisabledCredentialBarProps {
  /** Turns the credential back on; omitted when the page cannot change it. */
  onEnable?: () => Promise<unknown>;
  /** The credential to send test calls through; omitted when it cannot be tested. */
  testFile?: AuthFileItem;
  /** Model for the test calls, e.g. the one its health verdict named. */
  testModel?: string;
}

/** Shown on the card of a disabled credential: its quota is not queried until it is on again. */
export function DisabledCredentialBar({
  onEnable,
  testFile,
  testModel,
}: DisabledCredentialBarProps) {
  const { t } = useTranslation();
  const [saving, setSaving] = useState(false);
  const [testing, setTesting] = useState(false);
  const [error, setError] = useState('');

  const enable = async () => {
    if (!onEnable || saving) return;
    setSaving(true);
    setError('');
    try {
      await onEnable();
    } catch (err: unknown) {
      setError(
        err instanceof Error && err.message
          ? err.message
          : t('quota_management.compact.health.toggle_failed')
      );
    } finally {
      setSaving(false);
    }
  };

  return (
    <div className={styles.disabledBar} data-disabled-bar="">
      <span>{t('quota_management.compact.health.disabled_notice')}</span>
      {onEnable && (
        <button
          type="button"
          className={styles.enableButton}
          data-enable-credential=""
          disabled={saving}
          onClick={() => void enable()}
        >
          {t('quota_management.compact.health.enable')}
        </button>
      )}
      {testFile && (
        <button
          type="button"
          className={styles.enableButton}
          data-test-credential=""
          onClick={() => setTesting(true)}
        >
          {t('quota_management.compact.health.test')}
        </button>
      )}
      {error && (
        <span className={styles.error} role="alert">
          {error}
        </span>
      )}
      {testFile && testing && (
        <AccountTestDialog
          open
          file={testFile}
          defaultModel={testModel}
          onClose={() => setTesting(false)}
        />
      )}
    </div>
  );
}
