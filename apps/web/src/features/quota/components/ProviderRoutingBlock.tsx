import { useId } from 'react';
import { useTranslation } from 'react-i18next';
import { SegmentedTabs, type SegmentedTabItem } from '@/components/ui/SegmentedTabs';
import { ToggleSwitch } from '@/components/ui/ToggleSwitch';
import {
  CODEX_SPEEDS,
  FALLBACK_TARGETS,
  effectiveFallbackTarget,
  type ApiProvider,
  type CodexSpeed,
  type FallbackTarget,
  type ProviderMode,
  type ProviderRouting,
} from '@/features/personal-quota-support/services/api/routingProfiles';
import type { CodexSpeedUse } from '../codexSpeedModel';
import { providerFieldErrors, type ApiKeyOption } from '../providerRoutingModel';
import { FallbackModeMappings } from './FallbackSettingsEditor';
import { Select, type SelectOption } from './Select';
import toolbarStyles from './QuotaSettingsToolbar.module.scss';
import styles from './ProviderRoutingBlock.module.scss';

const PROVIDER_LABELS: Record<ApiProvider, string> = { claude: 'Claude', codex: 'Codex' };

/** The AI Providers page; the app uses a hash router, so a plain link needs no router context. */
const AI_PROVIDERS_HREF = '#/ai-providers';

export interface ProviderRoutingBlockProps {
  provider: ApiProvider;
  value: ProviderRouting;
  /** The preferred subscription's `auth_index`; `''` for Automatic. */
  preferred: string;
  preferredOptions: SelectOption[];
  /** From `apiCredentialOptions`; empty when the provider has no API key configured. */
  apiKeyOptions: ApiKeyOption[];
  models: { claude: string[]; codex: string[] };
  /** Nothing can be changed (read-only profile or a save in progress). */
  disabled: boolean;
  /** Mode and fallback are locked (`supported: false`); Preferred stays editable. */
  modeLocked: boolean;
  /** `false` on an older backend: only Subscription mode and the Codex target can be written. */
  providersSupported: boolean;
  /** `false` on a backend without the Codex speed: the Speed row is not rendered. */
  speedSupported?: boolean;
  /**
   * `codexSpeedUse` of the draft: `unused` disables the Speed row with an explanation,
   * `claude_fallback` keeps it enabled with a note.
   */
  speedUse?: CodexSpeedUse;
  /** `false` on a backend without the provider `disabled` flag: the Enabled switch is locked. */
  providerToggleSupported?: boolean;
  /** The draft's Codex is off: the Claude block warns that its Codex fallback will not run. */
  codexDisabled?: boolean;
  onChange: (value: ProviderRouting) => void;
  onPreferredChange: (authIndex: string) => void;
}

/**
 * One provider's routing in a profile: Subscription mode with a preferred subscription
 * and a fallback target, or API key mode. Values hidden by the current mode or target
 * (the mapping table, the chosen key) stay in `value`, so switching back restores them.
 * The Enabled switch works the same way: a provider switched off keeps its settings
 * (disabled, not cleared), so switching it back on restores them unchanged.
 */
export function ProviderRoutingBlock({
  provider,
  value,
  preferred,
  preferredOptions,
  apiKeyOptions,
  models,
  disabled,
  modeLocked,
  providersSupported,
  speedSupported = false,
  speedUse = 'applies',
  providerToggleSupported = false,
  codexDisabled = false,
  onChange,
  onPreferredChange,
}: ProviderRoutingBlockProps) {
  const { t } = useTranslation();
  const id = useId();
  const label = PROVIDER_LABELS[provider];
  const noKeys = apiKeyOptions.length === 0;
  // CPA does not enforce `disabled` under a scheduler plugin, so the lock ignores it.
  const off = value.disabled && !modeLocked;
  const routingLocked = disabled || modeLocked || off;
  const toggleLocked = disabled || modeLocked || !providerToggleSupported;
  const codexFallbackSkipped =
    provider === 'claude' &&
    codexDisabled &&
    !value.disabled &&
    !modeLocked &&
    effectiveFallbackTarget(value) === 'codex';
  const errors = providerFieldErrors(provider, value, providersSupported);

  // Why an "API key" choice is unavailable; `undefined` when it can be chosen.
  const apiUnavailable = !providersSupported
    ? t('quota_management.provider_routing.requires_backend')
    : noKeys
      ? t('quota_management.provider_routing.no_keys', { provider: label })
      : undefined;

  const modeItems: SegmentedTabItem<ProviderMode>[] = [
    { id: 'subscription', label: t('quota_management.provider_routing.mode_subscription') },
    {
      id: 'api',
      label: t('quota_management.provider_routing.mode_api'),
      disabled: Boolean(apiUnavailable),
      title: apiUnavailable,
    },
  ];
  const targetItems: SegmentedTabItem<FallbackTarget>[] = FALLBACK_TARGETS[provider].map(
    (target) => ({
      id: target,
      label: t(`quota_management.provider_routing.target_${target}`),
      ...(target === 'api' && apiUnavailable ? { disabled: true, title: apiUnavailable } : {}),
    })
  );
  // The mapping table shows its own error; a hidden one still blocks the save, so say why.
  const mappingsShown = value.mode !== 'api' && value.fallback.target === 'codex';

  const speedShown = provider === 'codex' && speedSupported;
  // The lock itself never disables the row: CPA ignores the stored mode while it is locked.
  const speedDisabled = disabled || off || speedUse === 'unused';
  const speedItems: SegmentedTabItem<CodexSpeed>[] = CODEX_SPEEDS.map((speed) => ({
    id: speed,
    label: t(`quota_management.codex_speed.speed_${speed}`),
  }));

  const selectedKey = apiKeyOptions.find((option) => option.value === value.apiCredential.trim());
  const keyErrorId = `${id}-key-error`;
  const keyWarningId = `${id}-key-warning`;
  const keyHintId = `${id}-key-hint`;
  const keyWarning =
    selectedKey?.status === 'disabled'
      ? t('quota_management.provider_routing.key_disabled_warning')
      : selectedKey?.status === 'unknown'
        ? t('quota_management.provider_routing.key_unknown_warning')
        : '';

  // CPA stores API-only routing as mode=api with target=off. Rebuild the API
  // fallback on release even if the editor was reopened after a save.
  const forceApi = value.mode === 'api';
  const apiKeyField = (forceApi || value.fallback.target === 'api') && (
    <div className={styles.field} data-provider-api-key>
      <div className={styles.row}>
        <span className={styles.caption} id={`${id}-key`}>
          {t('quota_management.provider_routing.api_key')}
        </span>
        <Select
          size="sm"
          className={styles.select}
          value={value.apiCredential.trim()}
          options={apiKeyOptions}
          placeholder={t('quota_management.provider_routing.api_key_placeholder')}
          ariaLabel={t('quota_management.provider_routing.api_key_label', { provider: label })}
          ariaInvalid={errors.apiCredential ? true : undefined}
          ariaDescribedBy={
            [errors.apiCredential ? keyErrorId : '', keyWarning ? keyWarningId : '', keyHintId]
              .filter(Boolean)
              .join(' ') || undefined
          }
          disabled={routingLocked || !providersSupported || (noKeys && !value.apiCredential)}
          onChange={(apiCredential) => onChange({ ...value, apiCredential })}
        />
      </div>
      {errors.apiCredential && (
        <span id={keyErrorId} role="alert" className={styles.fieldError}>
          {t(errors.apiCredential)}
        </span>
      )}
      {keyWarning && (
        <p id={keyWarningId} className={styles.warning} data-provider-key-warning>
          {keyWarning}
        </p>
      )}
      <div className={styles.forceApi}>
        <ToggleSwitch
          checked={forceApi}
          label={t('quota_management.provider_routing.force_api')}
          ariaLabel={t('quota_management.provider_routing.force_api_label', { provider: label })}
          disabled={
            routingLocked || !providersSupported || (!forceApi && selectedKey?.status !== 'ok')
          }
          onChange={(checked) =>
            onChange({
              ...value,
              mode: checked ? 'api' : 'subscription',
              fallback: { ...value.fallback, target: checked ? 'off' : 'api' },
            })
          }
        />
      </div>
      <p id={keyHintId} className={forceApi && !off && !modeLocked ? styles.warning : styles.hint}>
        {forceApi
          ? t('quota_management.provider_routing.api_mode_hint')
          : t('quota_management.provider_routing.api_fallback_hint')}
      </p>
    </div>
  );

  const preferredRow = (
    <div className={styles.row}>
      <span className={styles.caption} id={`${id}-preferred`}>
        {t('quota_management.key_profiles.editor.accounts')}
      </span>
      <Select
        size="sm"
        className={styles.select}
        value={preferred}
        options={preferredOptions}
        ariaLabel={t('quota_management.routing.preferred_account', { provider: label })}
        disabled={disabled || off}
        onChange={onPreferredChange}
      />
    </div>
  );

  return (
    <section
      className={styles.block}
      aria-labelledby={`${id}-title`}
      data-provider-routing={provider}
    >
      <div className={styles.header}>
        <h4 id={`${id}-title`} className={styles.title}>
          {label}
        </h4>
        <ToggleSwitch
          checked={!value.disabled}
          disabled={toggleLocked}
          onChange={(checked) => onChange({ ...value, disabled: !checked })}
          label={t('quota_management.provider_routing.enabled')}
          ariaLabel={t('quota_management.provider_routing.enabled_label', { provider: label })}
          labelPosition="left"
        />
      </div>
      {/* Right under the switch, apart from the mode's own backend hint below: the mode
          still works here. The mode lock and that hint already explain a locked switch. */}
      {providersSupported && !providerToggleSupported && !modeLocked && (
        <p className={styles.hint} data-provider-toggle-old-backend>
          {t('quota_management.provider_routing.requires_backend')}
        </p>
      )}
      {off && (
        <p className={styles.hint} data-provider-off>
          {t('quota_management.provider_routing.off_hint', { provider: label })}
        </p>
      )}

      <div className={styles.field}>
        <SegmentedTabs
          items={modeItems}
          activeTab={value.mode}
          ariaLabel={t('quota_management.provider_routing.mode', { provider: label })}
          idBase={`${id}-mode`}
          className={styles.segmented}
          responsiveFullWidth={false}
          disabled={routingLocked || !providersSupported}
          onChange={(mode) => onChange({ ...value, mode })}
        />
        {modeLocked && (
          <p className={styles.hint} data-provider-routing-locked>
            {t('quota_management.provider_routing.locked')}
          </p>
        )}
        {!providersSupported && (
          <p className={styles.hint} data-provider-routing-old-backend>
            {t('quota_management.provider_routing.requires_backend')}
          </p>
        )}
        {providersSupported && noKeys && (
          <p className={styles.hint} data-provider-routing-no-keys>
            {t('quota_management.provider_routing.no_keys', { provider: label })}{' '}
            <a href={AI_PROVIDERS_HREF}>{t('quota_management.provider_routing.no_keys_link')}</a>
          </p>
        )}
      </div>

      {/* CPA ignores the mode while it is locked, so the subscription still routes. */}
      {(!forceApi || modeLocked) && preferredRow}
      {!forceApi && (
        <>
          <div className={styles.row}>
            <span className={styles.caption}>
              {t('quota_management.provider_routing.fallback')}
            </span>
            <SegmentedTabs
              items={targetItems}
              activeTab={value.fallback.target}
              ariaLabel={t('quota_management.provider_routing.fallback_label', {
                provider: label,
              })}
              idBase={`${id}-target`}
              className={styles.segmented}
              responsiveFullWidth={false}
              disabled={routingLocked}
              onChange={(target) => onChange({ ...value, fallback: { ...value.fallback, target } })}
            />
          </div>
          {codexFallbackSkipped && (
            <p className={styles.warning} data-provider-codex-fallback-off>
              {t('quota_management.provider_routing.codex_off_fallback')}
            </p>
          )}

          {mappingsShown && (
            <div className={toolbarStyles.fallbackEditor} data-provider-codex-fallback>
              <FallbackModeMappings
                value={value.fallback}
                models={models}
                disabled={routingLocked}
                onChange={({ mode, mappings }) =>
                  onChange({ ...value, fallback: { ...value.fallback, mode, mappings } })
                }
              />
            </div>
          )}
        </>
      )}
      {apiKeyField}
      {speedShown && (
        <div className={styles.field} data-provider-codex-speed>
          <div className={styles.row}>
            <span className={styles.caption}>{t('quota_management.codex_speed.row_label')}</span>
            <SegmentedTabs
              items={speedItems}
              activeTab={value.speed}
              ariaLabel={t('quota_management.codex_speed.row_aria', { provider: label })}
              idBase={`${id}-speed`}
              className={styles.segmented}
              responsiveFullWidth={false}
              disabled={speedDisabled}
              onChange={(speed) => onChange({ ...value, speed })}
            />
          </div>
          <ToggleSwitch
            checked={value.ignoreClientTier}
            disabled={speedDisabled}
            onChange={(ignoreClientTier) => onChange({ ...value, ignoreClientTier })}
            label={t('quota_management.codex_speed.ignore_client_tier')}
          />
          <p className={styles.hint}>{t('quota_management.codex_speed.ignore_client_tier_hint')}</p>
          <p className={styles.hint}>{t('quota_management.codex_speed.ultrafast_hint')}</p>
          {!off && speedUse === 'unused' && (
            <p className={styles.hint} data-provider-speed-api-mode>
              {t('quota_management.codex_speed.api_mode_hint')}
            </p>
          )}
          {!off && speedUse === 'claude_fallback' && (
            <p className={styles.hint} data-provider-speed-claude-fallback>
              {t('quota_management.codex_speed.claude_fallback_hint')}
            </p>
          )}
        </div>
      )}
      {errors.mappings && !mappingsShown && (
        <p role="alert" className={styles.fieldError} data-provider-hidden-mappings-error>
          {t('quota_management.provider_routing.errors.hidden_mappings')}
        </p>
      )}
    </section>
  );
}
