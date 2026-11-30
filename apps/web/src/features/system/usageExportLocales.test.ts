import { describe, expect, it } from 'vitest';
import en from '@/i18n/locales/en.json';
import ru from '@/i18n/locales/ru.json';
import zhCN from '@/i18n/locales/zh-CN.json';
import zhTW from '@/i18n/locales/zh-TW.json';

// Flattens a nested string table into its dotted key paths.
const keyPaths = (value: unknown, prefix = ''): string[] => {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return [prefix];
  return Object.entries(value as Record<string, unknown>)
    .flatMap(([key, child]) => keyPaths(child, prefix ? `${prefix}.${key}` : key))
    .sort();
};

const locales = { en, ru, 'zh-CN': zhCN, 'zh-TW': zhTW } as Record<string, Record<string, unknown>>;

describe('usage_export locale strings', () => {
  const reference = keyPaths(en.usage_export);

  it('exist in English', () => {
    expect(reference.length).toBeGreaterThan(0);
  });

  it.each(Object.keys(locales))('%s has the same key paths as English', (lang) => {
    expect(keyPaths(locales[lang].usage_export)).toEqual(reference);
  });

  it.each(Object.keys(locales))('%s has no empty strings', (lang) => {
    const table = locales[lang].usage_export as Record<string, unknown>;
    for (const path of keyPaths(table)) {
      const text = path
        .split('.')
        .reduce<unknown>((node, key) => (node as Record<string, unknown>)[key], table);
      expect(typeof text === 'string' && text.trim().length > 0, `${lang}: ${path}`).toBe(true);
    }
  });
});
