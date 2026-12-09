export interface BuildInfo {
  version: string;
  commit: string;
  /** ISO timestamp of the build; empty when unknown. */
  builtAt: string;
}

const pad = (value: number) => String(value).padStart(2, '0');

function localStamp(iso: string): string {
  const date = iso ? new Date(iso) : null;
  if (!date || Number.isNaN(date.getTime())) return '';
  return (
    `${date.getFullYear()}-${pad(date.getMonth() + 1)}-${pad(date.getDate())} ` +
    `${pad(date.getHours())}:${pad(date.getMinutes())}`
  );
}

/** Sidebar footer text: which commit the running panel was built from, and when. */
export function buildStamp({ version, commit, builtAt }: BuildInfo) {
  const line = [version, commit].filter(Boolean).join(' · ');
  const date = localStamp(builtAt);
  return { line, date, title: [line, date].filter(Boolean).join(' · ') };
}
