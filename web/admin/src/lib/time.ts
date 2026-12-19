// Times are shown in the browser's time zone, with UTC on hover (11 §5
// item 6). Only the browser's Intl, no date library (11 §7).

const relative = new Intl.RelativeTimeFormat("zh-CN", { numeric: "auto" });

/** "3 小时前" and the like. */
export function ago(at: string | Date, now: Date = new Date()): string {
  const seconds = Math.round((new Date(at).getTime() - now.getTime()) / 1000);
  const abs = Math.abs(seconds);
  if (abs < 60) return relative.format(seconds, "second");
  if (abs < 3600) return relative.format(Math.round(seconds / 60), "minute");
  if (abs < 86400) return relative.format(Math.round(seconds / 3600), "hour");
  return relative.format(Math.round(seconds / 86400), "day");
}

/** The local time, to the minute. */
export function localTime(at: string | Date, timeZone?: string): string {
  return new Intl.DateTimeFormat("zh-CN", {
    year: "numeric",
    month: "2-digit",
    day: "2-digit",
    hour: "2-digit",
    minute: "2-digit",
    hour12: false,
    timeZone,
  }).format(new Date(at));
}

/** For the title attribute: the time in UTC as the API gives it. */
export function utcTitle(at: string | Date): string {
  return new Date(at).toISOString().replace(".000Z", "Z") + " (UTC)";
}

/** True when at is more than a day before now. */
export function olderThanADay(at: string | Date, now: Date = new Date()): boolean {
  return now.getTime() - new Date(at).getTime() > 86_400_000;
}
