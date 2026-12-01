// Helpers for the manual run's start hour. The server takes a UTC hour start
// (2026-11-01T05:00:00Z) and rejects anything that is not hour-aligned, so the
// page floors whatever the operator typed to the hour and reads it as UTC.

const INPUT_PATTERN = /^(\d{4})-(\d{2})-(\d{2})T(\d{2})(?::\d{2}(?::\d{2}(?:\.\d+)?)?)?$/;

interface HourParts {
  year: string;
  month: string;
  day: string;
  hour: string;
}

function parseInput(value: string): HourParts | null {
  const match = INPUT_PATTERN.exec(value.trim());
  if (!match) return null;
  const [, year, month, day, hour] = match;
  const time = Date.UTC(Number(year), Number(month) - 1, Number(day), Number(hour));
  const date = new Date(time);
  // Reject values Date.UTC silently rolls over (2026-02-30, hour 24).
  if (
    !Number.isFinite(time) ||
    date.getUTCFullYear() !== Number(year) ||
    date.getUTCMonth() !== Number(month) - 1 ||
    date.getUTCDate() !== Number(day) ||
    date.getUTCHours() !== Number(hour)
  ) {
    return null;
  }
  return { year, month, day, hour };
}

// A datetime-local value (read as UTC) to the hour bucket the server expects,
// or null when the value is empty or not a date.
export function inputToBucket(value: string): string | null {
  const parts = parseInput(value);
  if (!parts) return null;
  return `${parts.year}-${parts.month}-${parts.day}T${parts.hour}:00:00Z`;
}

// The hour as shown to the operator: "2026-11-01 05:00" (UTC).
export function inputToDisplayHour(value: string): string {
  const parts = parseInput(value);
  if (!parts) return '';
  return `${parts.year}-${parts.month}-${parts.day} ${parts.hour}:00`;
}

// A bucket from the status (any RFC 3339 instant) to a datetime-local value
// in UTC, or '' when it cannot be parsed.
export function bucketToInput(bucket: string | null | undefined): string {
  if (!bucket) return '';
  const time = Date.parse(bucket);
  if (!Number.isFinite(time)) return '';
  return new Date(time).toISOString().slice(0, 16);
}

// A bucket from the status as a display hour, falling back to the raw text.
export function bucketToDisplayHour(bucket: string): string {
  return inputToDisplayHour(bucketToInput(bucket)) || bucket;
}
