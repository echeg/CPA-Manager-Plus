import { describe, expect, it } from 'vitest';
import en from '@/i18n/locales/en.json';
import ru from '@/i18n/locales/ru.json';
import zhCN from '@/i18n/locales/zh-CN.json';
import zhTW from '@/i18n/locales/zh-TW.json';
import badgeSource from './components/AccountHealthBadge.tsx?raw';
import disabledBarSource from './components/DisabledCredentialBar.tsx?raw';
import testDialogSource from './components/AccountTestDialog.tsx?raw';
import quotaPageSource from './QuotaPage.tsx?raw';

const locales = { en, ru, 'zh-CN': zhCN, 'zh-TW': zhTW } as unknown as Record<string, unknown>;
const HEALTH = 'quota_management.compact.health.';

const lookup = (locale: unknown, path: string): unknown =>
  path
    .split('.')
    .reduce<unknown>(
      (node, key) =>
        node && typeof node === 'object' ? (node as Record<string, unknown>)[key] : undefined,
      locale
    );

const healthKeys = (source: string): string[] =>
  [...source.matchAll(/['"`](quota_management\.compact\.health\.[a-z_]+)['"`]/g)].map(
    (match) => match[1]
  );

describe('account health locales', () => {
  // A key written into the wrong subtree renders as its raw path in the dialog.
  it('resolves every health key the badge, the disabled bar and the page use', () => {
    const keys = new Set([
      ...healthKeys(badgeSource),
      ...healthKeys(disabledBarSource),
      ...healthKeys(testDialogSource).concat(
        // AccountTestDialog builds its keys from a prefix.
        [...testDialogSource.matchAll(/`\$\{prefix\}\.([a-z_]+)`/g)].map(
          (match) => `${HEALTH}${match[1]}`
        )
      ),
      ...healthKeys(quotaPageSource),
      // Built from the verdict at runtime.
      `${HEALTH}verdict_ok`,
      `${HEALTH}verdict_slow`,
      `${HEALTH}verdict_failing`,
    ]);
    expect(keys.size).toBeGreaterThan(15);
    for (const [name, locale] of Object.entries(locales)) {
      for (const key of keys) {
        const value = lookup(locale, key);
        expect(typeof value === 'string' && value.trim() !== '', `${name} ${key}`).toBe(true);
      }
    }
  });

  it('has the same health keys in every locale', () => {
    const keysOf = (locale: unknown) =>
      Object.keys(lookup(locale, HEALTH.slice(0, -1)) as Record<string, string>).sort();
    const expected = keysOf(locales.en);
    for (const [name, locale] of Object.entries(locales)) {
      expect(keysOf(locale), name).toEqual(expected);
    }
  });
});
