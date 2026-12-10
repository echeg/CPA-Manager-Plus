import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useSearchParams } from 'react-router-dom';
import { isDemoMode } from '@/features/demo/demoMode';
import {
  routingProfilesApi,
  type ApiCredentials,
} from '@/features/personal-quota-support/services/api/routingProfiles';
import { useAuthStore } from '@/stores/useAuthStore';
import { useMonitoringAnalytics } from '@/features/monitoring/hooks/useMonitoringAnalytics';
import { useUsageData } from '@/features/monitoring/hooks/useUsageData';
import { buildApiKeyDisplayMap } from '@/features/monitoring/model/apiKeys';
import { buildMonitoringAuthMetaMap } from '@/features/monitoring/model/authMeta';
import { maskEmailLike, readString } from '@/features/monitoring/model/base';
import type { MonitoringChannelMeta } from '@/features/monitoring/model/types';
import { loadMonitoringMetaPayload } from '@/features/monitoring/services/monitoringMetaService';
import type { MonitoringAnalyticsRequest } from '@/services/api/usageService';
import { useConfigStore } from '@/stores';
import type { AuthFileItem } from '@/types/authFile';
import type { CredentialInfo } from '@/types/sourceInfo';
import { buildSourceInfoMap } from '@/utils/sourceResolver';
import { normalizeAuthIndex } from '@/utils/usage';
import {
  adaptUsageAnalyticsData,
  analyzeUsageBucket,
  buildApiKeyTrendSeries,
  buildSelectedApiKeyTrendSeries,
  buildSelectedCredentialTrendSeries,
  buildCredentialQuotaRows,
  buildEntityTrendSeries,
  buildEstimatedModelTrendSeries,
  buildKeyAnomalies,
  buildModelTrendSeries,
  buildUsageInsights,
  buildUsageHeatmap,
  buildUsageHeatmapCellDetail,
  buildUsageHeatmapCellDateOptions,
  buildUsageHeatmapHighlights,
  buildUsageHeatmapRangeContext,
  buildUsageMatrix,
  buildUsageSummaryDelta,
  buildUsageCredentialTimeline,
  buildUsageApiKeyTimeline,
  buildUsageModelTimeline,
  buildUsageAnalyticsFilters,
  buildUsageAnalyticsFilterSelectorsInclude,
  buildUsageAnalyticsInclude,
  buildUsageTimeline,
  getSelectableApiKeyHash,
  getUsagePresentationRangeScopeKey,
  getUsageRangeBounds,
  resolveUsageGranularity,
  selectModelTrendIds,
  USAGE_ANALYTICS_DEFAULT_FILTERS,
  type UsageMatrixDimension,
  type UsageMatrixMetricKey,
  type UsageTrendMetricKey,
  type UsageAnalyticsFiltersState,
  type UsageAnalyticsTab,
  type UsageSelectedFilterKey,
  type UsageAnomalyAnalysis,
  type UsageHeatmapCellSelection,
  type UsageHeatmapDateOption,
  type UsageHeatmapMetricKey,
  type UsageHeatmapScaleMode,
  type UsageTimelinePoint,
  type UsageCredentialDisplayContext,
} from './usageAnalyticsModel';
import {
  buildUsageAnalyticsSearchParams,
  buildUsageAnalyticsUiStateFromSearchParams,
  readUsageAnalyticsUiState,
  writeUsageAnalyticsUiState,
  type UsageAnalyticsUiState,
} from './usageAnalyticsUiState';

const USAGE_SEARCH_DEBOUNCE_MS = 350;
const USAGE_HEATMAP_ALL_DATES_KEY = 'all';
const API_KEY_TREND_SERIES_LIMIT = 4;
const MODEL_TREND_SERIES_LIMIT = 4;

const isModelTrendTab = (tab: UsageAnalyticsTab) => tab === 'trends' || tab === 'models';

// Two responses cover the same range when they were requested with the same range and
// "now". A refresh moves both, and the responses can arrive in either order.
const isSameAnalyticsRange = (
  left: MonitoringAnalyticsRequest | null,
  right: MonitoringAnalyticsRequest | null
) =>
  Boolean(left && right) &&
  left?.from_ms === right?.from_ms &&
  left?.to_ms === right?.to_ms &&
  left?.now_ms === right?.now_ms;

type UsageAnalyticsMonitoringMeta = {
  authFiles: AuthFileItem[];
  channels: MonitoringChannelMeta[];
};

const EMPTY_USAGE_ANALYTICS_MONITORING_META: UsageAnalyticsMonitoringMeta = {
  authFiles: [],
  channels: [],
};

const getBrowserTimeZone = () => {
  if (typeof Intl === 'undefined') return 'UTC';
  return Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
};

function useDebouncedValue<T>(value: T, delayMs: number): T {
  const [debouncedValue, setDebouncedValue] = useState(value);

  useEffect(() => {
    const timer = setTimeout(() => setDebouncedValue(value), delayMs);
    return () => clearTimeout(timer);
  }, [delayMs, value]);

  return debouncedValue;
}

export function useUsageAnalytics() {
  const config = useConfigStore((state) => state.config);
  const { apiKeyAliases, loadApiKeyAliases } = useUsageData({ loadUsageEvents: false });
  const [monitoringMeta, setMonitoringMeta] = useState<UsageAnalyticsMonitoringMeta>(
    EMPTY_USAGE_ANALYTICS_MONITORING_META
  );
  const [monitoringMetaError, setMonitoringMetaError] = useState('');
  const [searchParams, setSearchParams] = useSearchParams();
  const [initialUiState] = useState<UsageAnalyticsUiState>(() =>
    buildUsageAnalyticsUiStateFromSearchParams(searchParams, readUsageAnalyticsUiState())
  );
  const [filters, setFiltersState] = useState<UsageAnalyticsFiltersState>(() => ({
    ...initialUiState.filters,
    apiKeyHash: getSelectableApiKeyHash(initialUiState.filters.apiKeyHash) || 'all',
  }));
  const [activeTabState, setActiveTabState] = useState<UsageAnalyticsTab>(
    () => initialUiState.activeTab
  );
  const [nowMs, setNowMs] = useState(() => Date.now());
  const [refreshGeneration, setRefreshGeneration] = useState(0);
  const handledRefreshGenerationRef = useRef(0);
  const [selectedBucketMs, setSelectedBucketMs] = useState<number | null>(null);
  const [selectedModelId, setSelectedModelId] = useState('');
  const [selectedApiKeyHash, setSelectedApiKeyHash] = useState('');
  const [selectedCredentialId, setSelectedCredentialId] = useState('');
  const [trendMetric, setTrendMetric] = useState<UsageTrendMetricKey>('requestCount');
  const [matrixDimension, setMatrixDimension] = useState<UsageMatrixDimension>('apiKeyModel');
  const [matrixMetric, setMatrixMetric] = useState<UsageMatrixMetricKey>('requestCount');
  const [heatmapMetric, setHeatmapMetric] = useState<UsageHeatmapMetricKey>('requestCount');
  const [heatmapScaleMode, setHeatmapScaleMode] = useState<UsageHeatmapScaleMode>('absolute');
  const [selectedHeatmapDateKey, setSelectedHeatmapDateKey] = useState(USAGE_HEATMAP_ALL_DATES_KEY);
  const [selectedHeatmapCell, setSelectedHeatmapCell] = useState<UsageHeatmapCellSelection | null>(
    null
  );
  const browserTimeZone = useMemo(() => getBrowserTimeZone(), []);
  const apiBase = useAuthStore((state) => state.apiBase);
  const managementKey = useAuthStore((state) => state.managementKey);
  // The routing keys are kept with the connection and refresh they were
  // loaded for, so a changed connection or a refresh shows none until the new
  // answer arrives, without resetting state inside the effect.
  const [loadedRoutingKeys, setLoadedRoutingKeys] = useState<{
    apiBase: string;
    managementKey: string;
    refreshGeneration: number;
    keys: ApiCredentials;
  } | null>(null);
  const routingKeys =
    loadedRoutingKeys &&
    loadedRoutingKeys.apiBase === apiBase &&
    loadedRoutingKeys.managementKey === managementKey &&
    loadedRoutingKeys.refreshGeneration === refreshGeneration
      ? loadedRoutingKeys.keys
      : null;
  useEffect(() => {
    if (!apiBase || !managementKey || (__DEMO_SITE__ && isDemoMode())) return;
    let active = true;
    void routingProfilesApi
      .get()
      .catch(() => null)
      .then((profiles) => {
        if (active && profiles) {
          setLoadedRoutingKeys({
            apiBase,
            managementKey,
            refreshGeneration,
            keys: profiles.apiCredentials,
          });
        }
      });
    return () => {
      active = false;
    };
  }, [apiBase, managementKey, refreshGeneration]);

  const apiKeyDisplayMap = useMemo(
    () => buildApiKeyDisplayMap(config?.apiKeys || [], apiKeyAliases || []),
    [apiKeyAliases, config?.apiKeys]
  );
  const loadMonitoringMeta = useCallback(async () => {
    const payload = await loadMonitoringMetaPayload(config);
    setMonitoringMeta((current) => ({
      authFiles: payload.authFilesLoaded ? payload.authFiles : current.authFiles,
      channels: payload.channelsLoaded ? payload.channels : current.channels,
    }));
    setMonitoringMetaError(payload.error);
  }, [config]);
  useEffect(() => {
    let cancelled = false;
    loadMonitoringMetaPayload(config)
      .then((payload) => {
        if (cancelled) return;
        setMonitoringMeta({
          authFiles: payload.authFiles,
          channels: payload.channels,
        });
        setMonitoringMetaError(payload.error);
      })
      .catch((error) => {
        if (!cancelled) {
          setMonitoringMeta(EMPTY_USAGE_ANALYTICS_MONITORING_META);
          setMonitoringMetaError(error instanceof Error ? error.message : String(error));
        }
      });
    return () => {
      cancelled = true;
    };
  }, [config]);
  const authMetaMap = useMemo(
    () => buildMonitoringAuthMetaMap(monitoringMeta.authFiles),
    [monitoringMeta.authFiles]
  );
  const authFileMap = useMemo(() => {
    const map = new Map<string, CredentialInfo>();
    monitoringMeta.authFiles.forEach((entry) => {
      const authIndex = normalizeAuthIndex(entry['auth_index'] ?? entry.authIndex);
      if (!authIndex) return;
      map.set(authIndex, {
        name:
          readString(entry.label) ||
          readString(entry.name) ||
          readString(entry.email) ||
          readString(entry.account) ||
          authIndex,
        type: readString(entry.provider) || readString(entry.type),
      });
    });
    return map;
  }, [monitoringMeta.authFiles]);
  const sourceInfoMap = useMemo(
    () =>
      buildSourceInfoMap({
        geminiApiKeys: config?.geminiApiKeys || [],
        claudeApiKeys: config?.claudeApiKeys || [],
        codexApiKeys: config?.codexApiKeys || [],
        xaiApiKeys: config?.xaiApiKeys || [],
        metaApiKeys: config?.metaApiKeys || [],
        vertexApiKeys: config?.vertexApiKeys || [],
        openaiCompatibility: config?.openaiCompatibility || [],
      }),
    [config]
  );
  const channelByAuthIndex = useMemo(() => {
    const map = new Map<string, MonitoringChannelMeta>();
    monitoringMeta.channels.forEach((channel) => {
      channel.authIndices.forEach((authIndex) => {
        map.set(authIndex, channel);
      });
    });
    return map;
  }, [monitoringMeta.channels]);
  const credentialDisplayContext = useMemo<UsageCredentialDisplayContext>(
    () => ({
      authMetaMap,
      authFileMap,
      sourceInfoMap,
      channelByAuthIndex,
    }),
    [authFileMap, authMetaMap, channelByAuthIndex, sourceInfoMap]
  );
  const setActiveTab = useCallback((tab: UsageAnalyticsTab) => {
    setActiveTabState(tab);
    writeUsageAnalyticsUiState({ activeTab: tab });
  }, []);
  const debouncedSearchQuery = useDebouncedValue(
    filters.searchQuery.trim(),
    USAGE_SEARCH_DEBOUNCE_MS
  );

  const bounds = useMemo(() => getUsageRangeBounds(filters, nowMs), [filters, nowMs]);
  const presentationRangeScopeKey = getUsagePresentationRangeScopeKey(filters, bounds);
  const heatmapRangeContext = useMemo(
    () => buildUsageHeatmapRangeContext(bounds, 'en-US', browserTimeZone),
    [bounds, browserTimeZone]
  );
  const heatmapDateOptions = useMemo(
    () => buildUsageHeatmapCellDateOptions(heatmapRangeContext, selectedHeatmapCell),
    [heatmapRangeContext, selectedHeatmapCell]
  );
  const selectedHeatmapDate = useMemo<UsageHeatmapDateOption | null>(
    () =>
      selectedHeatmapDateKey === USAGE_HEATMAP_ALL_DATES_KEY
        ? null
        : (heatmapDateOptions.find((option) => option.key === selectedHeatmapDateKey) ?? null),
    [heatmapDateOptions, selectedHeatmapDateKey]
  );
  const activeHeatmapDateKey = selectedHeatmapDate
    ? selectedHeatmapDateKey
    : USAGE_HEATMAP_ALL_DATES_KEY;
  const resolvedGranularity = useMemo(
    () => resolveUsageGranularity(filters, nowMs),
    [filters, nowMs]
  );
  const filterSelectorsInclude = useMemo(() => buildUsageAnalyticsFilterSelectorsInclude(), []);
  const filterSelectorsDataScopeKey = useMemo(
    () =>
      JSON.stringify({
        presentationRangeScopeKey,
        searchQuery: debouncedSearchQuery,
      }),
    [presentationRangeScopeKey, debouncedSearchQuery]
  );
  const filterSelectorsAnalytics = useMonitoringAnalytics({
    fromMs: bounds?.fromMs,
    toMs: bounds?.toMs,
    nowMs,
    dataScopeKey: filterSelectorsDataScopeKey,
    searchQuery: debouncedSearchQuery,
    include: filterSelectorsInclude,
    throttleMs: 0,
  });
  // The selected model is matched exactly only when the server listed it as an analytics
  // identity. A raw name from an older saved URL keeps the legacy normalized matching. The
  // check reads the retained selector data, not only the current scope's, so a range change
  // does not flip the filter back to legacy matching while the new options load.
  const selectorModelIds = filterSelectorsAnalytics.data?.filter_options?.models;
  const exactModelFilter = useMemo(
    () => filters.model !== 'all' && (selectorModelIds ?? []).includes(filters.model),
    [filters.model, selectorModelIds]
  );
  const analyticsFilters = useMemo(
    () =>
      buildUsageAnalyticsFilters(
        {
          ...filters,
          apiKeyHash: getSelectableApiKeyHash(filters.apiKeyHash) || 'all',
        },
        { exactModel: exactModelFilter }
      ),
    [exactModelFilter, filters]
  );

  useEffect(() => {
    const nextState = { activeTab: activeTabState, filters };
    writeUsageAnalyticsUiState(nextState);
    const nextParams = buildUsageAnalyticsSearchParams(nextState);
    if (nextParams.toString() !== searchParams.toString()) {
      setSearchParams(nextParams, { replace: true });
    }
  }, [activeTabState, filters, searchParams, setSearchParams]);
  const drilldownPreview = useMemo(() => {
    if (selectedBucketMs === null) return null;
    return {
      fromMs: selectedBucketMs,
      toMs:
        selectedBucketMs + (resolvedGranularity === 'day' ? 24 * 60 * 60 * 1000 : 60 * 60 * 1000),
      limit: 12,
    };
  }, [resolvedGranularity, selectedBucketMs]);
  const include = useMemo(
    () => buildUsageAnalyticsInclude(activeTabState, resolvedGranularity, drilldownPreview),
    [activeTabState, drilldownPreview, resolvedGranularity]
  );
  const dataScopeKey = useMemo(
    () =>
      JSON.stringify({
        activeTab: activeTabState,
        presentationRangeScopeKey,
        drilldownPreview,
        filters: analyticsFilters,
        granularity: resolvedGranularity,
        searchQuery: debouncedSearchQuery,
      }),
    [
      activeTabState,
      analyticsFilters,
      presentationRangeScopeKey,
      debouncedSearchQuery,
      drilldownPreview,
      resolvedGranularity,
    ]
  );

  const analytics = useMonitoringAnalytics({
    fromMs: bounds?.fromMs,
    toMs: bounds?.toMs,
    nowMs,
    dataScopeKey,
    searchQuery: debouncedSearchQuery,
    filters: analyticsFilters,
    include,
    throttleMs: 0,
  });

  const heatmapDateInclude = useMemo(
    () => ({
      granularity: 'hour' as const,
      heatmap: true,
    }),
    []
  );
  const heatmapDateDataScopeKey = useMemo(
    () =>
      JSON.stringify({
        date: selectedHeatmapDate
          ? {
              fromMs: selectedHeatmapDate.fromMs,
              key: selectedHeatmapDate.key,
              toMs: selectedHeatmapDate.toMs,
            }
          : null,
        filters: analyticsFilters,
        searchQuery: debouncedSearchQuery,
      }),
    [analyticsFilters, debouncedSearchQuery, selectedHeatmapDate]
  );
  const heatmapDateAnalytics = useMonitoringAnalytics({
    fromMs: selectedHeatmapDate?.fromMs,
    toMs: selectedHeatmapDate?.toMs,
    nowMs,
    dataScopeKey: heatmapDateDataScopeKey,
    searchQuery: debouncedSearchQuery,
    filters: analyticsFilters,
    include: heatmapDateInclude,
    throttleMs: 0,
  });

  const analyticsData = analytics.dataStale ? null : analytics.data;
  const filterSelectorsData = filterSelectorsAnalytics.dataStale
    ? null
    : filterSelectorsAnalytics.data;
  // Fill the timeline over the range the displayed response was requested for. A refresh of
  // a rolling range keeps that response until the new one arrives; filled over the new bounds,
  // it would draw the hours it never queried as zeros, and the exact trend series that follow
  // its buckets would too.
  const analyticsDataRequest = analyticsData ? analytics.dataRequest : null;
  const timelineBounds = useMemo(
    () =>
      include.timeline && analyticsDataRequest
        ? { fromMs: analyticsDataRequest.from_ms, toMs: analyticsDataRequest.to_ms }
        : null,
    [analyticsDataRequest, include.timeline]
  );
  const adapted = useMemo(
    () =>
      adaptUsageAnalyticsData(
        analyticsData,
        resolvedGranularity,
        filters.apiKeyKeyword,
        apiKeyDisplayMap,
        credentialDisplayContext,
        timelineBounds
      ),
    [
      analyticsData,
      apiKeyDisplayMap,
      credentialDisplayContext,
      filters.apiKeyKeyword,
      timelineBounds,
      resolvedGranularity,
    ]
  );
  const apiKeyTrendRows = useMemo(
    () => adapted.apiKeyRows.filter((row) => Boolean(getSelectableApiKeyHash(row.apiKeyHash))),
    [adapted.apiKeyRows]
  );
  const apiKeyTrendHashes = useMemo(() => {
    if (activeTabState !== 'overview' && activeTabState !== 'trends') return [];
    return Array.from(
      new Set(apiKeyTrendRows.map((row) => getSelectableApiKeyHash(row.apiKeyHash)))
    ).slice(0, API_KEY_TREND_SERIES_LIMIT);
  }, [activeTabState, apiKeyTrendRows]);
  const apiKeyTrendFilters = useMemo(
    () =>
      apiKeyTrendHashes.length > 0
        ? { ...analyticsFilters, api_key_hashes: apiKeyTrendHashes }
        : analyticsFilters,
    [analyticsFilters, apiKeyTrendHashes]
  );
  const apiKeyTrendInclude = useMemo(
    () => ({
      granularity: resolvedGranularity,
      api_key_timeline: true,
    }),
    [resolvedGranularity]
  );
  const apiKeyTrendDataScopeKey = useMemo(
    () =>
      JSON.stringify({
        activeTab: activeTabState,
        apiKeyHashes: apiKeyTrendHashes,
        presentationRangeScopeKey,
        filters: apiKeyTrendFilters,
        granularity: resolvedGranularity,
        searchQuery: debouncedSearchQuery,
      }),
    [
      activeTabState,
      apiKeyTrendFilters,
      apiKeyTrendHashes,
      presentationRangeScopeKey,
      debouncedSearchQuery,
      resolvedGranularity,
    ]
  );
  const apiKeyTrendAnalytics = useMonitoringAnalytics({
    fromMs:
      (activeTabState === 'overview' || activeTabState === 'trends') && apiKeyTrendHashes.length > 0
        ? bounds?.fromMs
        : undefined,
    toMs:
      (activeTabState === 'overview' || activeTabState === 'trends') && apiKeyTrendHashes.length > 0
        ? bounds?.toMs
        : undefined,
    nowMs,
    dataScopeKey: apiKeyTrendDataScopeKey,
    searchQuery: debouncedSearchQuery,
    filters: apiKeyTrendFilters,
    include: apiKeyTrendInclude,
    throttleMs: 0,
  });
  const apiKeyTrendData = apiKeyTrendAnalytics.dataStale ? null : apiKeyTrendAnalytics.data;
  const apiKeyTimeline = useMemo(
    () => buildUsageApiKeyTimeline(apiKeyTrendData?.api_key_timeline ?? [], resolvedGranularity),
    [apiKeyTrendData, resolvedGranularity]
  );
  // Same guard as the model trend below: a failed follow-up keeps its last good response, and
  // after a refresh the follow-up can still answer the previous range. Either way its buckets
  // would draw the new hours as exact zeros, so use the estimate until it matches again.
  const hasExactAPIKeyTimeline =
    !apiKeyTrendAnalytics.error &&
    isSameAnalyticsRange(apiKeyTrendAnalytics.dataRequest, analytics.dataRequest) &&
    Array.isArray(apiKeyTrendData?.api_key_timeline);
  const modelTrendIds = useMemo(
    () =>
      isModelTrendTab(activeTabState)
        ? selectModelTrendIds(adapted.modelRows, MODEL_TREND_SERIES_LIMIT)
        : [],
    [activeTabState, adapted.modelRows]
  );
  // modelTrendIds is empty outside the trends and models tabs.
  const modelTrendRequestEnabled = modelTrendIds.length > 0;
  // The ids are model_stats identities, so the server must match them verbatim.
  const modelTrendFilters = useMemo(
    () =>
      modelTrendIds.length > 0
        ? { ...analyticsFilters, models: modelTrendIds, exact_models: true }
        : analyticsFilters,
    [analyticsFilters, modelTrendIds]
  );
  const modelTrendInclude = useMemo(
    () => ({
      granularity: resolvedGranularity,
      model_timeline: true,
    }),
    [resolvedGranularity]
  );
  const modelTrendDataScopeKey = useMemo(
    () =>
      JSON.stringify({
        activeTab: activeTabState,
        modelIds: modelTrendIds,
        presentationRangeScopeKey,
        filters: modelTrendFilters,
        granularity: resolvedGranularity,
        searchQuery: debouncedSearchQuery,
      }),
    [
      activeTabState,
      modelTrendFilters,
      modelTrendIds,
      presentationRangeScopeKey,
      debouncedSearchQuery,
      resolvedGranularity,
    ]
  );
  const modelTrendAnalytics = useMonitoringAnalytics({
    fromMs: modelTrendRequestEnabled ? bounds?.fromMs : undefined,
    toMs: modelTrendRequestEnabled ? bounds?.toMs : undefined,
    nowMs,
    dataScopeKey: modelTrendDataScopeKey,
    searchQuery: debouncedSearchQuery,
    filters: modelTrendFilters,
    include: modelTrendInclude,
    throttleMs: 0,
  });
  const modelTrendData = modelTrendAnalytics.dataStale ? null : modelTrendAnalytics.data;
  const modelTimeline = useMemo(
    () => buildUsageModelTimeline(modelTrendData?.model_timeline ?? [], resolvedGranularity),
    [modelTrendData, resolvedGranularity]
  );
  // A failed follow-up keeps the last good response, which can predate the main response
  // (for example after a price change or an import). Use the estimate and its hint then,
  // instead of drawing the old buckets as exact. The same holds while a refresh is pending:
  // until the follow-up covers the range of the displayed main response, its buckets can end
  // before the new timeline does, and the new hours would be drawn as exact zeros.
  const hasExactModelTimeline =
    modelTrendRequestEnabled &&
    !modelTrendAnalytics.error &&
    isSameAnalyticsRange(modelTrendAnalytics.dataRequest, analytics.dataRequest) &&
    Array.isArray(modelTrendData?.model_timeline);
  const heatmapDateData = heatmapDateAnalytics.dataStale ? null : heatmapDateAnalytics.data;
  const heatmapDateRows = useMemo(
    () => buildUsageHeatmap(heatmapDateData?.heatmap ?? [], apiKeyDisplayMap),
    [apiKeyDisplayMap, heatmapDateData]
  );
  const heatmapDetailSource = selectedHeatmapDate ? heatmapDateRows : adapted.heatmap;
  const heatmapDateRefreshing = Boolean(
    selectedHeatmapDate &&
    (heatmapDateAnalytics.loading ||
      heatmapDateAnalytics.dataStale ||
      (!heatmapDateAnalytics.data && !heatmapDateAnalytics.error))
  );
  const summaryDelta = useMemo(
    () => buildUsageSummaryDelta(adapted.summary, adapted.summaryComparison),
    [adapted.summary, adapted.summaryComparison]
  );

  const selectedBucket = useMemo(
    () =>
      selectedBucketMs === null
        ? null
        : (adapted.timeline.find((point) => point.bucketMs === selectedBucketMs) ?? null),
    [adapted.timeline, selectedBucketMs]
  );

  const anomalyAnalysis = useMemo<UsageAnomalyAnalysis | null>(
    () =>
      selectedBucketMs === null ? null : analyzeUsageBucket(adapted.timeline, selectedBucketMs),
    [adapted.timeline, selectedBucketMs]
  );

  const selectedModel =
    adapted.modelRows.find((row) => row.id === selectedModelId) ?? adapted.modelRows[0] ?? null;
  const filterOptions = filterSelectorsData?.filter_options ?? adapted.filterOptions;
  const providerCredentialOptions = useMemo(() => {
    const labels = new Map<string, string>();
    for (const row of filterOptions?.account_stats ?? []) {
      for (const index of row.auth_indices ?? []) {
        const name =
          authFileMap.get(index)?.name || row.auth_label_snapshot || row.account_snapshot;
        labels.set(index, maskEmailLike(name || row.auth_provider_snapshot || index));
      }
    }
    for (const [index, entry] of sourceInfoMap.byAuthIndex) {
      if (entry) labels.set(index, entry.displayName);
    }
    for (const [provider, keys] of Object.entries(routingKeys ?? {})) {
      for (const key of keys) labels.set(key.authIndex, key.label || provider);
    }
    if (filters.authIndex !== 'all' && !labels.has(filters.authIndex)) {
      labels.set(filters.authIndex, filters.authIndex);
    }
    return Array.from(labels, ([value, name]) => ({
      value,
      label: name === value ? name : `${name} · ${value.slice(-8)}`,
    })).sort((a, b) => a.label.localeCompare(b.label));
  }, [filterOptions, authFileMap, sourceInfoMap, routingKeys, filters.authIndex]);

  const selectedApiKey =
    adapted.apiKeyRows.find((row) => {
      const apiKeyHash = getSelectableApiKeyHash(row.apiKeyHash);
      return Boolean(apiKeyHash) && apiKeyHash === selectedApiKeyHash;
    }) ??
    adapted.apiKeyRows.find((row) => Boolean(getSelectableApiKeyHash(row.apiKeyHash))) ??
    adapted.apiKeyRows[0] ??
    null;
  const selectedCredential =
    adapted.credentialRows.find((row) => row.id === selectedCredentialId) ??
    adapted.credentialRows[0] ??
    null;

  const modelTrendSeries = useMemo(
    () =>
      hasExactModelTimeline
        ? buildModelTrendSeries(
            adapted.modelRows,
            adapted.timeline,
            modelTimeline,
            trendMetric,
            MODEL_TREND_SERIES_LIMIT
          )
        : buildEstimatedModelTrendSeries(
            adapted.modelRows,
            adapted.timeline,
            trendMetric,
            MODEL_TREND_SERIES_LIMIT
          ),
    [adapted.modelRows, adapted.timeline, hasExactModelTimeline, modelTimeline, trendMetric]
  );
  const apiKeyTrendSeries = useMemo(
    () =>
      hasExactAPIKeyTimeline
        ? buildApiKeyTrendSeries(
            apiKeyTrendRows,
            adapted.timeline,
            apiKeyTimeline,
            trendMetric,
            API_KEY_TREND_SERIES_LIMIT
          )
        : buildEntityTrendSeries(
            apiKeyTrendRows,
            adapted.timeline,
            trendMetric,
            API_KEY_TREND_SERIES_LIMIT,
            adapted.apiKeyRows
          ),
    [
      apiKeyTimeline,
      apiKeyTrendRows,
      adapted.apiKeyRows,
      adapted.timeline,
      hasExactAPIKeyTimeline,
      trendMetric,
    ]
  );
  const selectedApiKeyFilterHash = getSelectableApiKeyHash(selectedApiKey?.apiKeyHash);
  const selectedApiKeyTimelineFilters = useMemo(
    () =>
      selectedApiKeyFilterHash
        ? buildUsageAnalyticsFilters(
            { ...filters, apiKeyHash: selectedApiKeyFilterHash },
            { exactModel: exactModelFilter }
          )
        : {},
    [exactModelFilter, filters, selectedApiKeyFilterHash]
  );
  const selectedApiKeyTimelineInclude = useMemo(
    () => ({
      granularity: resolvedGranularity,
      timeline: true,
    }),
    [resolvedGranularity]
  );
  const selectedApiKeyTimelineDataScopeKey = useMemo(
    () =>
      JSON.stringify({
        activeTab: activeTabState,
        presentationRangeScopeKey,
        filters: selectedApiKeyTimelineFilters,
        granularity: resolvedGranularity,
        searchQuery: debouncedSearchQuery,
        selectedApiKeyHash: selectedApiKeyFilterHash,
      }),
    [
      activeTabState,
      presentationRangeScopeKey,
      debouncedSearchQuery,
      resolvedGranularity,
      selectedApiKeyFilterHash,
      selectedApiKeyTimelineFilters,
    ]
  );
  const selectedApiKeyTimelineAnalytics = useMonitoringAnalytics({
    fromMs: activeTabState === 'apiKeys' && selectedApiKeyFilterHash ? bounds?.fromMs : undefined,
    toMs: activeTabState === 'apiKeys' && selectedApiKeyFilterHash ? bounds?.toMs : undefined,
    nowMs,
    dataScopeKey: selectedApiKeyTimelineDataScopeKey,
    searchQuery: debouncedSearchQuery,
    filters: selectedApiKeyTimelineFilters,
    include: selectedApiKeyTimelineInclude,
    throttleMs: 0,
  });
  const selectedApiKeyTimelineData = selectedApiKeyTimelineAnalytics.dataStale
    ? null
    : selectedApiKeyTimelineAnalytics.data;
  const selectedApiKeyTimeline = useMemo(
    () => buildUsageTimeline(selectedApiKeyTimelineData?.timeline ?? [], resolvedGranularity),
    [resolvedGranularity, selectedApiKeyTimelineData]
  );
  const selectedApiKeyTrendSeries = useMemo(
    () => buildSelectedApiKeyTrendSeries(selectedApiKey, selectedApiKeyTimeline, trendMetric),
    [selectedApiKey, selectedApiKeyTimeline, trendMetric]
  );
  const selectedCredentialFilterID = selectedCredential?.id || '';
  const selectedCredentialTimelineFilters = useMemo(
    () =>
      selectedCredentialFilterID
        ? { ...analyticsFilters, credential_ids: [selectedCredentialFilterID] }
        : analyticsFilters,
    [analyticsFilters, selectedCredentialFilterID]
  );
  const selectedCredentialTimelineInclude = useMemo(
    () => ({
      granularity: resolvedGranularity,
      credential_timeline: true,
    }),
    [resolvedGranularity]
  );
  const selectedCredentialTimelineDataScopeKey = useMemo(
    () =>
      JSON.stringify({
        activeTab: activeTabState,
        presentationRangeScopeKey,
        filters: selectedCredentialTimelineFilters,
        granularity: resolvedGranularity,
        searchQuery: debouncedSearchQuery,
        selectedCredentialID: selectedCredentialFilterID,
      }),
    [
      activeTabState,
      presentationRangeScopeKey,
      debouncedSearchQuery,
      resolvedGranularity,
      selectedCredentialFilterID,
      selectedCredentialTimelineFilters,
    ]
  );
  const selectedCredentialTimelineAnalytics = useMonitoringAnalytics({
    fromMs:
      activeTabState === 'credentials' && selectedCredentialFilterID ? bounds?.fromMs : undefined,
    toMs: activeTabState === 'credentials' && selectedCredentialFilterID ? bounds?.toMs : undefined,
    nowMs,
    dataScopeKey: selectedCredentialTimelineDataScopeKey,
    searchQuery: debouncedSearchQuery,
    filters: selectedCredentialTimelineFilters,
    include: selectedCredentialTimelineInclude,
    throttleMs: 0,
  });
  const selectedCredentialTimelineData = selectedCredentialTimelineAnalytics.dataStale
    ? null
    : selectedCredentialTimelineAnalytics.data;
  const credentialTrendLoading = Boolean(
    activeTabState === 'credentials' &&
    selectedCredentialFilterID &&
    (selectedCredentialTimelineAnalytics.loading ||
      selectedCredentialTimelineAnalytics.dataStale ||
      (!selectedCredentialTimelineAnalytics.data && !selectedCredentialTimelineAnalytics.error))
  );
  const credentialTrendError =
    activeTabState === 'credentials' && selectedCredentialFilterID
      ? selectedCredentialTimelineAnalytics.error
      : '';
  const selectedCredentialTimeline = useMemo(
    () =>
      buildUsageCredentialTimeline(
        selectedCredentialTimelineData?.credential_timeline ?? [],
        resolvedGranularity,
        credentialDisplayContext
      ),
    [credentialDisplayContext, resolvedGranularity, selectedCredentialTimelineData]
  );
  const credentialTrendSeries = useMemo(
    () =>
      buildSelectedCredentialTrendSeries(
        selectedCredential,
        selectedCredentialTimeline,
        trendMetric
      ),
    [selectedCredential, selectedCredentialTimeline, trendMetric]
  );
  const heatmapDetail = useMemo(
    () => buildUsageHeatmapCellDetail(heatmapDetailSource, selectedHeatmapCell, heatmapMetric),
    [heatmapDetailSource, heatmapMetric, selectedHeatmapCell]
  );
  const heatmapHighlights = useMemo(
    () => buildUsageHeatmapHighlights(adapted.heatmap),
    [adapted.heatmap]
  );
  const matrix = useMemo(
    () =>
      buildUsageMatrix({
        apiKeyRows: adapted.apiKeyRows,
        credentialRows: adapted.credentialRows,
        dimension: matrixDimension,
        metric: matrixMetric,
      }),
    [adapted.apiKeyRows, adapted.credentialRows, matrixDimension, matrixMetric]
  );
  const keyAnomalies = useMemo(() => buildKeyAnomalies(adapted.apiKeyRows), [adapted.apiKeyRows]);
  const credentialAnomalies = useMemo(
    () => buildKeyAnomalies(adapted.credentialRows),
    [adapted.credentialRows]
  );
  const credentialQuotaRows = useMemo(
    () => buildCredentialQuotaRows(adapted.credentialRows, nowMs),
    [adapted.credentialRows, nowMs]
  );
  const insights = useMemo(
    () =>
      buildUsageInsights({
        apiKeyRows: adapted.apiKeyRows,
        credentialRows: adapted.credentialRows,
        modelRows: adapted.modelRows,
        providerRows: adapted.providerRows,
        summary: adapted.summary,
      }),
    [
      adapted.apiKeyRows,
      adapted.credentialRows,
      adapted.modelRows,
      adapted.providerRows,
      adapted.summary,
    ]
  );
  const setFilters = useCallback((patch: Partial<UsageAnalyticsFiltersState>) => {
    setFiltersState((current) => {
      const next = {
        ...current,
        ...patch,
        ...(patch.apiKeyHash === undefined
          ? {}
          : { apiKeyHash: getSelectableApiKeyHash(patch.apiKeyHash) || 'all' }),
      };
      writeUsageAnalyticsUiState({ filters: next });
      return next;
    });
    setSelectedBucketMs(null);
    setSelectedHeatmapDateKey(USAGE_HEATMAP_ALL_DATES_KEY);
    setSelectedHeatmapCell(null);
  }, []);

  const resetFilters = useCallback(() => {
    setFiltersState(USAGE_ANALYTICS_DEFAULT_FILTERS);
    writeUsageAnalyticsUiState({ filters: USAGE_ANALYTICS_DEFAULT_FILTERS });
    setSelectedBucketMs(null);
    setSelectedHeatmapDateKey(USAGE_HEATMAP_ALL_DATES_KEY);
    setSelectedHeatmapCell(null);
  }, []);

  const clearFilter = useCallback((key: UsageSelectedFilterKey) => {
    setFiltersState((current) => {
      const next = {
        ...current,
        [key]: 'all',
      };
      writeUsageAnalyticsUiState({ filters: next });
      return next;
    });
    setSelectedBucketMs(null);
    setSelectedHeatmapDateKey(USAGE_HEATMAP_ALL_DATES_KEY);
    setSelectedHeatmapCell(null);
  }, []);

  const selectBucket = useCallback((point: UsageTimelinePoint | null) => {
    setSelectedBucketMs(point?.bucketMs ?? null);
  }, []);

  const selectHeatmapCell = useCallback((cell: UsageHeatmapCellSelection | null) => {
    setSelectedHeatmapCell(cell);
    setSelectedHeatmapDateKey(USAGE_HEATMAP_ALL_DATES_KEY);
  }, []);

  const selectHeatmapDate = useCallback((key: string) => {
    setSelectedHeatmapDateKey(key || USAGE_HEATMAP_ALL_DATES_KEY);
  }, []);

  const selectApiKeyHash = useCallback((hash: string) => {
    setSelectedApiKeyHash(getSelectableApiKeyHash(hash));
  }, []);

  // The forced fetches run after the render that applies the new nowMs. Started from
  // refresh() itself, they would still carry the previous range end, and on a rolling range
  // the in-flight dedupe would then drop the request for the new range. A request still in
  // flight for an older range end (a follow-up started after the previous refresh, say) is
  // superseded too: otherwise its response would be kept as if it covered the new range.
  useEffect(() => {
    if (refreshGeneration === handledRefreshGenerationRef.current) return;
    handledRefreshGenerationRef.current = refreshGeneration;
    const options = { force: true, supersedeInFlight: true };
    void analytics.refresh(options);
    void filterSelectorsAnalytics.refresh(options);
    if (selectedApiKeyTimelineAnalytics.enabled) {
      void selectedApiKeyTimelineAnalytics.refresh(options);
    }
    if (apiKeyTrendAnalytics.enabled) {
      void apiKeyTrendAnalytics.refresh(options);
    }
    if (modelTrendAnalytics.enabled) {
      void modelTrendAnalytics.refresh(options);
    }
    if (selectedCredentialTimelineAnalytics.enabled) {
      void selectedCredentialTimelineAnalytics.refresh(options);
    }
    if (selectedHeatmapDate) {
      void heatmapDateAnalytics.refresh(options);
    }
  }, [
    analytics,
    apiKeyTrendAnalytics,
    filterSelectorsAnalytics,
    heatmapDateAnalytics,
    modelTrendAnalytics,
    refreshGeneration,
    selectedApiKeyTimelineAnalytics,
    selectedCredentialTimelineAnalytics,
    selectedHeatmapDate,
  ]);

  const refresh = useCallback(() => {
    setNowMs(Date.now());
    setRefreshGeneration((current) => current + 1);
    void loadApiKeyAliases();
    void loadMonitoringMeta();
  }, [loadApiKeyAliases, loadMonitoringMeta]);

  return {
    filters,
    setFilters,
    resetFilters,
    clearFilter,
    activeTab: activeTabState,
    setActiveTab,
    bounds,
    resolvedGranularity,
    hasAnalyticsResponse: analyticsData !== null,
    loading: analytics.loading,
    error: analytics.error || monitoringMetaError,
    enabled: analytics.enabled,
    apiKeyDisplayMap,
    unavailableReason: analytics.unavailableReason,
    lastRefreshedAt: analytics.lastRefreshedAt,
    refresh,
    coverage: adapted.coverage,
    summary: adapted.summary,
    summaryDelta,
    timeline: adapted.timeline,
    modelRows: adapted.modelRows,
    apiKeyRows: adapted.apiKeyRows,
    credentialRows: adapted.credentialRows,
    allCredentialRows: adapted.credentialRows,
    providerRows: adapted.providerRows,
    heatmap: adapted.heatmap,
    heatmapMetric,
    setHeatmapMetric,
    heatmapScaleMode,
    setHeatmapScaleMode,
    heatmapDateOptions,
    selectedHeatmapDateKey: activeHeatmapDateKey,
    selectHeatmapDate,
    heatmapDateLoading: heatmapDateRefreshing,
    heatmapDateLoaded: Boolean(heatmapDateData),
    heatmapDateError: selectedHeatmapDate ? heatmapDateAnalytics.error : '',
    selectedHeatmapCell,
    selectHeatmapCell,
    heatmapDetail,
    heatmapHighlights,
    browserTimeZone,
    matrix,
    matrixDimension,
    setMatrixDimension,
    matrixMetric,
    setMatrixMetric,
    trendMetric,
    setTrendMetric,
    modelTrendSeries,
    modelTrendEstimated: !hasExactModelTimeline,
    apiKeyTrendSeries,
    selectedApiKeyTrendSeries,
    credentialTrendSeries,
    credentialTrendLoading,
    credentialTrendLoaded: Boolean(selectedCredentialTimelineData),
    credentialTrendError,
    keyAnomalies,
    credentialAnomalies,
    credentialQuotaRows,
    insights,
    anomalyPoints: adapted.anomalyPoints,
    drilldownPreview: adapted.drilldownPreview,
    filterOptions,
    providerCredentialOptions,
    selectedBucket,
    selectBucket,
    anomalyAnalysis,
    selectedModel,
    setSelectedModelId,
    selectedApiKey,
    setSelectedApiKeyHash: selectApiKeyHash,
    selectedCredential,
    setSelectedCredentialId,
  };
}
