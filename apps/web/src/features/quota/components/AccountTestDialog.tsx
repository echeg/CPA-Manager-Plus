import { useEffect, useRef, useState } from 'react';
import { useTranslation } from 'react-i18next';
import { Button } from '@/components/ui/Button';
import { Input } from '@/components/ui/Input';
import { Modal } from '@/components/ui/Modal';
import { apiCallApi } from '@/features/personal-quota-support/services/api/apiCall';
import type { AuthFileItem } from '@/features/personal-quota-support/types';
import {
  DEFAULT_TEST_CALLS,
  DEFAULT_TEST_INTERVAL_SECONDS,
  DEFAULT_TEST_MODEL,
  MAX_TEST_CALLS,
  TEST_CALL_TIMEOUT_MS,
  buildCodexTestRequest,
  runAccountTest,
  summarizeAccountTest,
  type AccountTestCall,
} from '../accountTest';
import styles from './AccountHealthBadge.module.scss';

interface AccountTestDialogProps {
  open: boolean;
  file: AuthFileItem;
  /** Model to test with; the health verdict's model when there is one. */
  defaultModel?: string;
  onClose: () => void;
}

const clampInt = (value: string, min: number, max: number, fallback: number) => {
  const parsed = Number.parseInt(value, 10);
  return Number.isFinite(parsed) ? Math.min(max, Math.max(min, parsed)) : fallback;
};
const seconds = (ms: number) => `${(ms / 1000).toFixed(1)}s`;

/**
 * Sends a series of small Codex calls through this credential, bypassing the proxy's
 * rotation, to see whether its subscription answers again before turning it on.
 */
export function AccountTestDialog({ open, file, defaultModel, onClose }: AccountTestDialogProps) {
  const { t } = useTranslation();
  const [calls, setCalls] = useState(String(DEFAULT_TEST_CALLS));
  const [interval, setIntervalSeconds] = useState(String(DEFAULT_TEST_INTERVAL_SECONDS));
  const [model, setModel] = useState(defaultModel || DEFAULT_TEST_MODEL);
  const [results, setResults] = useState<AccountTestCall[]>([]);
  const [planned, setPlanned] = useState(0);
  const [running, setRunning] = useState(false);
  const controllerRef = useRef<AbortController | null>(null);

  // Closing the dialog or leaving the page stops a run in progress.
  useEffect(() => () => controllerRef.current?.abort(), []);

  const start = async () => {
    const total = clampInt(calls, 1, MAX_TEST_CALLS, DEFAULT_TEST_CALLS);
    const intervalMs = clampInt(interval, 0, 600, DEFAULT_TEST_INTERVAL_SECONDS) * 1000;
    const testModel = model.trim() || DEFAULT_TEST_MODEL;
    const controller = new AbortController();
    controllerRef.current = controller;
    setResults([]);
    setPlanned(total);
    setRunning(true);
    try {
      await runAccountTest({
        calls: total,
        intervalMs,
        signal: controller.signal,
        send: (signal) =>
          apiCallApi.request(buildCodexTestRequest(file, testModel), {
            signal,
            timeout: TEST_CALL_TIMEOUT_MS,
          }),
        onCall: (next) => {
          if (controllerRef.current === controller) setResults(next);
        },
      });
    } finally {
      if (controllerRef.current === controller) {
        controllerRef.current = null;
        setRunning(false);
      }
    }
  };

  const stop = () => {
    controllerRef.current?.abort();
    controllerRef.current = null;
    setRunning(false);
  };

  const close = () => {
    stop();
    onClose();
  };

  const summary = summarizeAccountTest(results);
  const prefix = 'quota_management.compact.health';

  return (
    <Modal
      open={open}
      title={t(`${prefix}.test_title`, { name: file.name })}
      width={640}
      className={styles.dialog}
      onClose={close}
      footer={
        running ? (
          <Button variant="secondary" onClick={stop} data-test-stop="">
            {t(`${prefix}.test_stop`)}
          </Button>
        ) : (
          <Button onClick={() => void start()} data-test-start="">
            {t(`${prefix}.test_start`)}
          </Button>
        )
      }
    >
      <div className={styles.body} data-account-test="">
        <p className={styles.testIntro}>{t(`${prefix}.test_intro`)}</p>
        <div className={styles.testFields}>
          <Input
            label={t(`${prefix}.test_calls`)}
            type="number"
            min={1}
            max={MAX_TEST_CALLS}
            value={calls}
            disabled={running}
            onChange={(event) => setCalls(event.target.value)}
          />
          <Input
            label={t(`${prefix}.test_interval`)}
            type="number"
            min={0}
            max={600}
            value={interval}
            disabled={running}
            onChange={(event) => setIntervalSeconds(event.target.value)}
          />
          <Input
            label={t(`${prefix}.test_model`)}
            value={model}
            disabled={running}
            onChange={(event) => setModel(event.target.value)}
          />
        </div>

        {(running || results.length > 0) && (
          <>
            <div className={styles.testSummary} data-test-summary="">
              <b>
                {t(`${prefix}.test_summary`, {
                  ok: summary.ok,
                  done: summary.total,
                  planned,
                })}
              </b>
              {summary.medianOkMs !== null && (
                <span>{t(`${prefix}.test_median`, { value: seconds(summary.medianOkMs) })}</span>
              )}
              {summary.failures.map((failure) => (
                <span key={failure.code} data-test-failure={failure.code}>
                  {`${failure.code} ×${failure.count}`}
                </span>
              ))}
              {running && <span>{t(`${prefix}.test_running`)}</span>}
            </div>
            <ol className={styles.testCalls}>
              {results.map((call, index) => (
                <li key={index} data-ok={call.ok ? 'true' : 'false'}>
                  <span>{`#${index + 1}`}</span>
                  <span>{call.ok ? 'OK' : call.code}</span>
                  <span>{seconds(call.durationMs)}</span>
                </li>
              ))}
            </ol>
          </>
        )}
      </div>
    </Modal>
  );
}
