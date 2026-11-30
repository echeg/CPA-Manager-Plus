import { describe, expect, it } from 'vitest';
import {
  bucketToDisplayHour,
  bucketToInput,
  inputToBucket,
  inputToDisplayHour,
} from './usageExportHours';

describe('usage export hour helpers', () => {
  it.each([
    ['2026-11-01T05:00', '2026-11-01T05:00:00Z'],
    ['2026-11-01T05:59', '2026-11-01T05:00:00Z'],
    ['2026-11-01T23:30:15', '2026-11-01T23:00:00Z'],
    ['2026-11-01T00:00:00.500', '2026-11-01T00:00:00Z'],
    [' 2026-11-01T05 ', '2026-11-01T05:00:00Z'],
  ])('floors %s to the UTC hour %s', (value, bucket) => {
    expect(inputToBucket(value)).toBe(bucket);
  });

  it.each([
    '',
    'garbage',
    '2026-02-30T05:00',
    '2026-11-01T24:00',
    '2026-11-01 05:00',
    '2026-11-01',
  ])('rejects %j', (value) => {
    expect(inputToBucket(value)).toBeNull();
    expect(inputToDisplayHour(value)).toBe('');
  });

  it('shows the hour that will be sent', () => {
    expect(inputToDisplayHour('2026-11-01T05:42')).toBe('2026-11-01 05:00');
  });

  it('turns a status bucket into an input value in UTC', () => {
    expect(bucketToInput('2026-11-15T04:00:00Z')).toBe('2026-11-15T04:00');
    expect(bucketToInput('2026-11-15T07:00:00+03:00')).toBe('2026-11-15T04:00');
    expect(bucketToInput(null)).toBe('');
    expect(bucketToInput('not a date')).toBe('');
    expect(bucketToDisplayHour('2026-11-15T04:00:00Z')).toBe('2026-11-15 04:00');
    expect(bucketToDisplayHour('not a date')).toBe('not a date');
  });
});
