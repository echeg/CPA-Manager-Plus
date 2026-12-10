import { describe, expect, it } from 'vitest';
import en from '@/i18n/locales/en.json';
import ru from '@/i18n/locales/ru.json';
import zhCN from '@/i18n/locales/zh-CN.json';
import zhTW from '@/i18n/locales/zh-TW.json';
import { ALERTS_ERROR_CODES } from './alertsApi';

// Flattens a nested string table into its dotted key paths.
const keyPaths = (value: unknown, prefix = ''): string[] => {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return [prefix];
  return Object.entries(value as Record<string, unknown>)
    .flatMap(([key, child]) => keyPaths(child, prefix ? `${prefix}.${key}` : key))
    .sort();
};

const locales = { en, ru, 'zh-CN': zhCN, 'zh-TW': zhTW } as Record<string, Record<string, unknown>>;

describe('alerts locale strings', () => {
  const reference = keyPaths(en.alerts);

  it('exist in English', () => {
    expect(reference.length).toBeGreaterThan(0);
  });

  it.each(Object.keys(locales))('%s has the same key paths as English', (lang) => {
    expect(keyPaths(locales[lang].alerts)).toEqual(reference);
  });

  it.each(Object.keys(locales))('%s has no empty strings', (lang) => {
    const table = locales[lang].alerts as Record<string, unknown>;
    for (const path of keyPaths(table)) {
      const text = path
        .split('.')
        .reduce<unknown>((node, key) => (node as Record<string, unknown>)[key], table);
      expect(typeof text === 'string' && text.trim().length > 0, `${lang}: ${path}`).toBe(true);
    }
  });

  it('names every value the server can send', () => {
    expect(Object.keys(en.alerts.errors).sort()).toEqual([...ALERTS_ERROR_CODES].sort());
    expect(Object.keys(en.alerts.kinds).sort()).toEqual(
      ['capacity', 'cpa_unreachable', 'down', 'fallback', 'forecast', 'test'].sort()
    );
    expect(Object.keys(en.alerts.severities).sort()).toEqual(['critical', 'info', 'warning']);
    expect(Object.keys(en.alerts.transitions).sort()).toEqual(
      ['deescalated', 'escalated', 'fired', 'resolved'].sort()
    );
    expect(Object.keys(en.alerts.forecast)).toEqual(
      expect.arrayContaining(['ok', 'not_within_horizon', 'insufficient_data'])
    );
  });

  it.each(Object.keys(locales))('%s keeps the forecast placeholders', (lang) => {
    const forecast = (locales[lang].alerts as { forecast: Record<string, string> }).forecast;
    expect(forecast.ok).toContain('{{provider}}');
    expect(forecast.ok).toContain('{{eta}}');
    expect(forecast.not_within_horizon).toContain('{{hours}}');
    expect(forecast.insufficient_data).toContain('{{provider}}');
  });
});
