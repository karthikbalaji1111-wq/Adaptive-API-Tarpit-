import { useMemo, useRef, useState, type MouseEvent } from "react";

import type { Point } from "../lib/api";
import { clock, count, niceMax } from "../lib/format";

// Actions in their fixed order. Each always keeps its own color, whatever
// is filtered out, so a color means the same thing on every chart.
export const ACTIONS = ["allow", "throttle", "block", "tarpit", "deceive"] as const;
export type Action = (typeof ACTIONS)[number];

export function actionColor(a: string): string {
  return (ACTIONS as readonly string[]).includes(a) ? `var(--act-${a})` : "var(--ink-2)";
}

export function ActionPill({ action, n }: { action: string; n?: number }) {
  return (
    <span className="pill">
      <span className="swatch" style={{ background: actionColor(action) }} />
      {action}
      {n !== undefined && <span className="muted">{count(n)}</span>}
    </span>
  );
}

export function Legend({ items }: { items: readonly string[] }) {
  return (
    <div className="legend" role="list">
      {items.map((a) => (
        <span key={a} role="listitem">
          <span className="swatch" style={{ background: actionColor(a) }} />
          {a}
        </span>
      ))}
    </div>
  );
}

// parseGoDuration reads durations as Go prints them, such as "1h0m0s".
export function parseGoDuration(s: string): number {
  let total = 0;
  for (const m of s.matchAll(/(\d+(?:\.\d+)?)(h|ms|m|s)/g)) {
    const n = Number(m[1]);
    total += m[2] === "h" ? n * 3600e3 : m[2] === "m" ? n * 60e3 : m[2] === "s" ? n * 1e3 : n;
  }
  return total;
}

interface Bucket {
  t: number;
  counts: Record<string, number>;
  total: number;
}

// bucketize lays the points onto every step of the window, so quiet
// periods show as gaps instead of being squeezed out.
export function bucketize(points: Point[], windowMs: number, stepMs: number, now: number, shown: readonly string[]): Bucket[] {
  const end = Math.floor(now / stepMs) * stepMs;
  const start = end - Math.ceil(windowMs / stepMs) * stepMs + stepMs;
  const byTime = new Map<number, Bucket>();
  for (let t = start; t <= end; t += stepMs) byTime.set(t, { t, counts: {}, total: 0 });
  for (const p of points) {
    if (!shown.includes(p.action)) continue;
    const t = Math.floor(Date.parse(p.time) / stepMs) * stepMs;
    const b = byTime.get(t);
    if (!b) continue;
    b.counts[p.action] = (b.counts[p.action] ?? 0) + p.count;
    b.total += p.count;
  }
  return [...byTime.values()];
}

const H = 220;
const PAD = { top: 8, right: 8, bottom: 24, left: 44 };

// StackedBars shows requests per time bucket, split by action.
export function StackedBars({
  points,
  window: windowStr,
  step,
  shown,
}: {
  points: Point[];
  window: string;
  step: string;
  shown: readonly string[];
}) {
  const ref = useRef<HTMLDivElement>(null);
  const [hover, setHover] = useState<number | null>(null);
  const width = 900;
  const buckets = useMemo(
    () => bucketize(points, parseGoDuration(windowStr), parseGoDuration(step), Date.now(), shown),
    [points, windowStr, step, shown],
  );
  const max = niceMax(Math.max(0, ...buckets.map((b) => b.total)));
  const plotW = width - PAD.left - PAD.right;
  const plotH = H - PAD.top - PAD.bottom;
  const slot = plotW / Math.max(1, buckets.length);
  const barW = Math.max(1, slot - Math.min(4, slot * 0.25));
  const y = (v: number) => PAD.top + plotH - (v / max) * plotH;
  const ticks = [0, max / 2, max];
  const labelEvery = Math.max(1, Math.ceil(buckets.length / 6));

  function onMove(e: MouseEvent<SVGSVGElement>) {
    const box = e.currentTarget.getBoundingClientRect();
    const x = ((e.clientX - box.left) / box.width) * width - PAD.left;
    const i = Math.floor(x / slot);
    setHover(i >= 0 && i < buckets.length ? i : null);
  }

  const hb = hover === null ? undefined : buckets[hover];
  return (
    <div className="chart" ref={ref}>
      <svg
        viewBox={`0 0 ${width} ${H}`}
        onMouseMove={onMove}
        onMouseLeave={() => setHover(null)}
        role="img"
        aria-label="Requests over time by action"
      >
        <g className="grid">
          {ticks.map((v) => (
            <g key={v}>
              <line x1={PAD.left} x2={width - PAD.right} y1={y(v)} y2={y(v)} />
              <text x={PAD.left - 6} y={y(v) + 4} textAnchor="end">
                {count(v)}
              </text>
            </g>
          ))}
        </g>
        {hb && <rect className="hover-band" x={PAD.left + hover! * slot} y={PAD.top} width={slot} height={plotH} />}
        {buckets.map((b, i) => {
          const x = PAD.left + i * slot + (slot - barW) / 2;
          let acc = 0;
          const segs = shown.filter((a) => (b.counts[a] ?? 0) > 0);
          return (
            <g key={b.t}>
              {segs.map((a, j) => {
                const v = b.counts[a] ?? 0;
                const y0 = y(acc);
                acc += v;
                const y1 = y(acc);
                const top = j === segs.length - 1;
                // A 2px surface gap separates stacked segments.
                const h = Math.max(1, y0 - y1 - (top ? 0 : 2));
                return top ? (
                  <path key={a} d={roundedTop(x, y1, barW, h, Math.min(4, barW / 2, h))} fill={actionColor(a)} />
                ) : (
                  <rect key={a} x={x} y={y1 + 2} width={barW} height={h} fill={actionColor(a)} />
                );
              })}
            </g>
          );
        })}
        <line className="baseline" x1={PAD.left} x2={width - PAD.right} y1={y(0)} y2={y(0)} />
        {buckets.map((b, i) =>
          i % labelEvery === 0 ? (
            <text key={b.t} x={PAD.left + i * slot + slot / 2} y={H - 6} textAnchor="middle">
              {clock(new Date(b.t).toISOString())}
            </text>
          ) : null,
        )}
      </svg>
      {hb && hover !== null && (
        <div
          className="tooltip"
          style={{
            left: `${Math.min(80, ((PAD.left + (hover + 1) * slot) / width) * 100)}%`,
            top: 8,
          }}
        >
          <div className="muted">{clock(new Date(hb.t).toISOString(), true)}</div>
          {shown.map((a) => (
            <div className="t-row" key={a}>
              <span className="row" style={{ gap: 6 }}>
                <span className="swatch" style={{ background: actionColor(a) }} />
                {a}
              </span>
              <span>{count(hb.counts[a] ?? 0)}</span>
            </div>
          ))}
          <div className="t-row" style={{ borderTop: "1px solid var(--hairline)", marginTop: 4, paddingTop: 4 }}>
            <span>total</span>
            <span>{count(hb.total)}</span>
          </div>
        </div>
      )}
    </div>
  );
}

function roundedTop(x: number, y: number, w: number, h: number, r: number): string {
  return `M${x},${y + h} V${y + r} Q${x},${y} ${x + r},${y} H${x + w - r} Q${x + w},${y} ${x + w},${y + r} V${y + h} Z`;
}

// ScoreLine plots one client's risk score over time on a fixed 0 to 100
// scale, with a crosshair and tooltip.
export function ScoreLine({ points }: { points: { ts: string; score: number; reasons: string[] }[] }) {
  const [hover, setHover] = useState<number | null>(null);
  const width = 900;
  const h = 180;
  const pad = { top: 8, right: 12, bottom: 24, left: 36 };
  const plotW = width - pad.left - pad.right;
  const plotH = h - pad.top - pad.bottom;
  const times = points.map((p) => Date.parse(p.ts));
  const t0 = Math.min(...times);
  const t1 = Math.max(...times);
  const x = (t: number) => pad.left + (t1 === t0 ? plotW / 2 : ((t - t0) / (t1 - t0)) * plotW);
  const y = (v: number) => pad.top + plotH - (v / 100) * plotH;
  const d = points.map((p, i) => `${i ? "L" : "M"}${x(times[i]!)},${y(p.score)}`).join(" ");

  function onMove(e: MouseEvent<SVGSVGElement>) {
    const box = e.currentTarget.getBoundingClientRect();
    const px = ((e.clientX - box.left) / box.width) * width;
    let best = 0;
    for (let i = 1; i < points.length; i++) {
      if (Math.abs(x(times[i]!) - px) < Math.abs(x(times[best]!) - px)) best = i;
    }
    setHover(points.length ? best : null);
  }

  const hp = hover === null ? undefined : points[hover];
  return (
    <div className="chart">
      <svg viewBox={`0 0 ${width} ${h}`} onMouseMove={onMove} onMouseLeave={() => setHover(null)} role="img" aria-label="Risk score over time">
        <g className="grid">
          {[0, 50, 100].map((v) => (
            <g key={v}>
              <line x1={pad.left} x2={width - pad.right} y1={y(v)} y2={y(v)} />
              <text x={pad.left - 6} y={y(v) + 4} textAnchor="end">
                {v}
              </text>
            </g>
          ))}
        </g>
        <path d={d} fill="none" stroke="var(--act-allow)" strokeWidth={2} strokeLinejoin="round" />
        {hp && hover !== null && (
          <>
            <line x1={x(times[hover]!)} x2={x(times[hover]!)} y1={pad.top} y2={pad.top + plotH} stroke="var(--axis)" />
            <circle cx={x(times[hover]!)} cy={y(hp.score)} r={4.5} fill="var(--act-allow)" stroke="var(--surface)" strokeWidth={2} />
          </>
        )}
        {points.length > 0 && (
          <>
            <text x={pad.left} y={h - 6}>
              {clock(points[0]!.ts)}
            </text>
            <text x={width - pad.right} y={h - 6} textAnchor="end">
              {clock(points[points.length - 1]!.ts)}
            </text>
          </>
        )}
      </svg>
      {hp && hover !== null && (
        <div className="tooltip" style={{ left: `${Math.min(70, (x(times[hover]!) / width) * 100)}%`, top: 8 }}>
          <div className="muted">{clock(hp.ts, true)}</div>
          <div className="t-row">
            <span>score</span>
            <span>{hp.score.toFixed(1)}</span>
          </div>
          {hp.reasons.map((r) => (
            <div key={r} className="muted" style={{ maxWidth: 260 }}>
              {r}
            </div>
          ))}
        </div>
      )}
    </div>
  );
}

export function RiskBar({ score }: { score: number }) {
  return (
    <div className="risk" title={`Risk score ${score.toFixed(1)} of 100`}>
      <div className="risk-track">
        <div className="risk-fill" style={{ width: `${Math.max(0, Math.min(100, score))}%` }} />
      </div>
      <span className="num">{Math.round(score)}</span>
    </div>
  );
}
