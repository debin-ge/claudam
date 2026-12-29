// A line chart drawn by React as SVG (11 §5 "监控", §7: no chart library).
// One y axis from zero; gaps where the data has none; a crosshair and a
// readout of the hovered time above the plot. No inline styles: colours are
// classes, positions are SVG attributes (11 §4.3).
import { useMemo, useState } from "react";
import { formatTick, linePath, nearest, timeTicks } from "../lib/metrics";
import { cn } from "../lib/utils";

export interface Series {
  label: string;
  /** stroke-series-1 … 3 */
  stroke: string;
  /** bg-series-1 … 3, for the legend swatch */
  swatch: string;
  values: (number | null)[];
  dashed?: boolean;
}

export interface ChartProps {
  title: string;
  /** Times of the points, Unix seconds, ascending. */
  ts: number[];
  step: number;
  series: Series[];
  /** The top of the y axis (already rounded). */
  max: number;
  format: (v: number) => string;
  /** A dashed reference line (a limit). */
  limit?: { value: number; label: string };
  long: boolean;
  note?: string;
}

const W = 560;
const H = 180;
const PAD = { l: 76, r: 10, t: 8, b: 22 };

export function LineChart({ title, ts, step, series, max, format, limit, long, note }: ChartProps) {
  const [hover, setHover] = useState<number | null>(null);
  const from = ts[0] ?? 0;
  const to = ts[ts.length - 1] ?? 0;
  const span = Math.max(to - from, step);
  const x = (t: number) => PAD.l + ((t - from) / span) * (W - PAD.l - PAD.r);
  const y = (v: number) => H - PAD.b - (Math.min(v, max) / max) * (H - PAD.t - PAD.b);
  const paths = series.map((s) => linePath(ts.map((t, i) => ({ t, v: s.values[i] ?? null })), x, y, step));
  const xticks = useMemo(() => timeTicks(from, to, 4), [from, to]);
  // Allow half a label (4em for MM/DD HH:mm, 2em for HH:mm) in the SVG's
  // coordinate system. Near the edge, end the text at its tick instead.
  const tickHalfWidth = long ? 44 : 22;
  const yticks = [0, max / 2, max];
  const empty = series.every((s) => s.values.every((v) => v === null));

  const onMove = (e: React.PointerEvent<SVGSVGElement>) => {
    const r = e.currentTarget.getBoundingClientRect();
    if (r.width <= 0 || ts.length === 0) return;
    const vx = ((e.clientX - r.left) / r.width) * W;
    const t = from + ((vx - PAD.l) / (W - PAD.l - PAD.r)) * span;
    setHover(nearest(ts, t));
  };

  const h = hover !== null && hover >= 0 ? hover : null;
  return (
    <figure className="space-y-1" data-testid={`chart-${title}`}>
      <figcaption className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
        <span className="text-sm font-medium">{title}</span>
        {series.length > 1 && (
          <span className="flex flex-wrap gap-x-3 text-xs text-muted-foreground" aria-label="图例">
            {series.map((s) => (
              <span key={s.label} className="inline-flex items-center gap-1">
                <span aria-hidden className={cn("inline-block h-0.5 w-3 rounded", s.swatch, s.dashed && "opacity-60")} />
                {s.label}
              </span>
            ))}
          </span>
        )}
      </figcaption>
      <p className="min-h-4 text-xs text-muted-foreground tabular-nums" aria-live="polite" data-testid="chart-readout">
        {h !== null ? (
          <>
            {formatTick(ts[h]!, true)}
            {series.map((s) => (
              <span key={s.label} className="ml-3">
                {s.label} {s.values[h] == null ? "—" : format(s.values[h]!)}
              </span>
            ))}
          </>
        ) : empty ? (
          "这段时间没有数据"
        ) : (
          "移到图上看数值"
        )}
      </p>
      <svg
        role="img"
        aria-label={`${title}，${series.map((s) => s.label).join("、")}`}
        viewBox={`0 0 ${W} ${H}`}
        className="w-full touch-none select-none"
        onPointerMove={onMove}
        onPointerLeave={() => setHover(null)}
      >
        {yticks.map((v) => (
          <g key={v}>
            <line x1={PAD.l} x2={W - PAD.r} y1={y(v)} y2={y(v)} className="stroke-border" strokeWidth={1} />
            <text x={PAD.l - 6} y={y(v)} dy="0.32em" textAnchor="end" className="fill-muted-foreground text-[11px] tabular-nums">
              {format(v)}
            </text>
          </g>
        ))}
        {xticks.map((t) => {
          const tx = x(t);
          return (
            <text key={t} x={tx} y={H - 6} textAnchor={tx + tickHalfWidth > W ? "end" : "middle"} className="fill-muted-foreground text-[11px] tabular-nums">
              {formatTick(t, long)}
            </text>
          );
        })}
        {limit && limit.value <= max && (
          <g>
            <line x1={PAD.l} x2={W - PAD.r} y1={y(limit.value)} y2={y(limit.value)} className="stroke-muted-foreground" strokeDasharray="4 4" strokeWidth={1} />
            <text x={W - PAD.r} y={y(limit.value) - PAD.t < 14 ? y(limit.value) + 13 : y(limit.value) - 4} textAnchor="end" className="fill-muted-foreground text-[11px]">
              {limit.label}
            </text>
          </g>
        )}
        {series.map((s, i) => (
          <path
            key={s.label}
            d={paths[i]}
            fill="none"
            className={cn(s.stroke, s.dashed && "opacity-60")}
            strokeWidth={2}
            strokeLinejoin="round"
            strokeLinecap="round"
            strokeDasharray={s.dashed ? "3 3" : undefined}
          />
        ))}
        {h !== null && (
          <g>
            <line x1={x(ts[h]!)} x2={x(ts[h]!)} y1={PAD.t} y2={H - PAD.b} className="stroke-muted-foreground" strokeWidth={1} />
            {series.map((s) =>
              s.values[h] == null ? null : (
                <circle key={s.label} cx={x(ts[h]!)} cy={y(s.values[h]!)} r={4} className={cn(s.stroke, "fill-background")} strokeWidth={2} />
              ),
            )}
          </g>
        )}
        <rect x={PAD.l} y={PAD.t} width={W - PAD.l - PAD.r} height={H - PAD.t - PAD.b} fill="transparent" />
      </svg>
      {note && <p className="text-xs text-muted-foreground">{note}</p>}
    </figure>
  );
}
