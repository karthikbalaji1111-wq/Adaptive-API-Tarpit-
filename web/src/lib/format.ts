// Formatting helpers shared by every page.

const compact = new Intl.NumberFormat("en", { notation: "compact", maximumFractionDigits: 1 });
const whole = new Intl.NumberFormat("en");

export function count(n: number): string {
  return Math.abs(n) >= 10_000 ? compact.format(n) : whole.format(n);
}

export function percent(part: number, total: number): string {
  if (total <= 0) return "0%";
  const p = (part / total) * 100;
  return `${p < 10 && p > 0 ? p.toFixed(1) : Math.round(p)}%`;
}

export function ms(n: number): string {
  if (n >= 1000) return `${(n / 1000).toFixed(1)} s`;
  if (n >= 10) return `${Math.round(n)} ms`;
  return `${n.toFixed(1)} ms`;
}

export function bytes(n: number): string {
  const units = ["B", "KB", "MB", "GB"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) {
    n /= 1024;
    i++;
  }
  return `${i === 0 ? n : n.toFixed(1)} ${units[i]}`;
}

export function dateTime(iso: string | null | undefined): string {
  if (!iso) return "never";
  const d = new Date(iso);
  return d.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });
}

export function clock(iso: string, withSeconds = false): string {
  return new Date(iso).toLocaleTimeString(undefined, {
    hour: "2-digit",
    minute: "2-digit",
    second: withSeconds ? "2-digit" : undefined,
  });
}

// ago says how long ago a time was, in the largest sensible unit.
export function ago(iso: string | null | undefined, now = Date.now()): string {
  if (!iso) return "never";
  const s = Math.max(0, Math.round((now - new Date(iso).getTime()) / 1000));
  if (s < 60) return `${s}s ago`;
  if (s < 3600) return `${Math.floor(s / 60)}m ago`;
  if (s < 86400) return `${Math.floor(s / 3600)}h ago`;
  return `${Math.floor(s / 86400)}d ago`;
}

// niceMax rounds an axis maximum up to 1, 2 or 5 times a power of ten, so
// tick labels are round numbers.
export function niceMax(v: number): number {
  if (v <= 0) return 1;
  const p = 10 ** Math.floor(Math.log10(v));
  for (const m of [1, 2, 5, 10]) if (m * p >= v) return m * p;
  return 10 * p;
}

// addresses names a chain's members briefly: the first few distinct
// addresses, then how many more there are.
export function addresses(ips: string[], show = 4): string {
  const seen = [...new Set(ips.filter((ip) => ip !== ""))];
  if (seen.length === 0) return "no address recorded";
  const head = seen.slice(0, show).join(", ");
  return seen.length > show ? `${head} and ${seen.length - show} more` : head;
}

const canaryShape = /^(?:[1-9]\d{8}|[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-a[0-9a-f]{3}-[0-9a-f]{12}|[0-9a-f]{8,64})$/;

// canaryIn picks the last path segment shaped like a canary id, the same
// shapes the proxy checks, or "" when there is none.
export function canaryIn(path: string): string {
  const [route = ""] = path.split("?");
  const segs = route.split("/").reverse();
  return segs.find((s) => canaryShape.test(s)) ?? "";
}
