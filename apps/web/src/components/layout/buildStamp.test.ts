import { describe, expect, test } from 'vitest';
import { buildStamp } from './buildStamp';

const builtAt = new Date(2026, 11, 9, 12, 40).toISOString();

describe('build stamp', () => {
  test('shows version, commit and local build time', () => {
    expect(buildStamp({ version: 'v1.14.10-personal.6', commit: 'a3a43ce', builtAt })).toEqual({
      line: 'v1.14.10-personal.6 · a3a43ce',
      date: '2026-12-09 12:40',
      title: 'v1.14.10-personal.6 · a3a43ce · 2026-12-09 12:40',
    });
  });

  test('drops parts the build did not record', () => {
    expect(buildStamp({ version: 'dev', commit: '', builtAt: '' })).toEqual({
      line: 'dev',
      date: '',
      title: 'dev',
    });
    expect(buildStamp({ version: '', commit: 'a3a43ce', builtAt: 'not a date' }).line).toBe(
      'a3a43ce'
    );
  });
});
