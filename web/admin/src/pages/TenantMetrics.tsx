// The work VM's monitoring on the tenant detail (11 §5 "监控", 08 rule 5.26):
// what PVE recorded itself, read through the agent on request. CPU, memory,
// network, disk I/O and pressure; no disk usage (it needs the Guest Agent,
// which is not called after delivery).
import { useState } from "react";
import { RefreshCwIcon } from "lucide-react";
import { ApiError } from "../api/client";
import { useWorkMetrics } from "../api/queries";
import type { MetricPoint, TenantDetail, WorkMetrics } from "../api/types";
import { LineChart, type Series } from "../components/LineChart";
import { Time } from "../components/status";
import { Alert, AlertDescription, AlertTitle } from "../components/ui/alert";
import { Button } from "../components/ui/button";
import {
  RANGES,
  autoRefresh,
  createdInside,
  formatBitRate,
  formatByteRate,
  formatBytes,
  formatPercent,
  niceBytesMax,
  niceMax,
  type Range,
} from "../lib/metrics";

const MINUTE = 60_000;

export const MEMORY_NOTE =
  "宿主机为这台 VM 实际占用的内存。VM 里用过的内存会算进来，释放后通常不回落，所以比 VM 里 free 看到的已用偏高。";

interface Sizes {
  cores?: number;
  memoryMiB?: number;
}

function sizesOf(t: TenantDetail): Sizes {
  const w = (t.spec as { work?: { sizes?: Sizes } } | null | undefined)?.work?.sizes;
  return w ?? {};
}

export function TenantMetrics({ t }: { t: TenantDetail }) {
  const [range, setRange] = useState<Range>("1h");
  const id = t.id ?? "";
  const q = useWorkMetrics(id, range, true, autoRefresh(range) ? MINUTE : false);
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-center gap-2">
        <div role="group" aria-label="时间范围" className="flex flex-wrap gap-1">
          {RANGES.map((r) => (
            <Button key={r.value} size="sm" variant={r.value === range ? "default" : "outline"} aria-pressed={r.value === range} onClick={() => setRange(r.value)}>
              {r.label}
            </Button>
          ))}
        </div>
        <Button size="sm" variant="ghost" onClick={() => void q.refetch()} disabled={q.isFetching}>
          <RefreshCwIcon data-icon="inline-start" />
          刷新
        </Button>
        <span className="text-xs text-muted-foreground">
          {autoRefresh(range) ? "每分钟自动刷新。" : "不自动刷新。"}
          {q.data && (
            <>
              {" "}
              取于 <Time at={q.data.collectedAt} />，每 {q.data.stepSeconds >= 60 ? `${q.data.stepSeconds / 60} 分钟` : `${q.data.stepSeconds} 秒`}一个点
            </>
          )}
        </span>
      </div>
      {q.data && createdInside(range, q.data.collectedAt, q.data.since) && (
        <p className="text-xs text-muted-foreground" data-testid="metrics-since">
          这一组建于 <Time at={q.data.since} />，图从那时开始。之前同一编号的 VM 属于别的组，它的历史不显示。
        </p>
      )}
      {q.data ? (
        <Charts m={q.data} sizes={sizesOf(t)} long={range === "3d" || range === "7d" || range === "24h"} showMax={range === "3d" || range === "7d"} />
      ) : q.isError ? (
        <MetricsError err={q.error} />
      ) : (
        <p className="text-sm text-muted-foreground" aria-busy="true">
          正在取…
        </p>
      )}
      <p className="text-xs text-muted-foreground">
        数据是 PVE 自己记的（经 agent 现读，平台不另存）。没有磁盘使用：VM 里的使用率只能经 Guest Agent 读，交付后不进工作 VM。
      </p>
    </div>
  );
}

function MetricsError({ err }: { err: unknown }) {
  const e = err instanceof ApiError ? err : null;
  const reason = typeof e?.details?.reason === "string" ? e.details.reason : "";
  let title = "取不到";
  let text = e?.message ?? String(err);
  if (reason === "NoWorkVM") {
    title = "还没有工作 VM";
    text = "这一组还没开出工作 VM，或者已经删掉了。";
  } else if (reason === "AgentTooOld") {
    title = "这台宿主机的 agent 太旧";
    text = "升级 agent 之后才看得到监控。";
  } else if (reason === "HostDisconnected") {
    title = "宿主机没连上";
    text = "控制面现在连不到这台宿主机的 agent，连上后再刷新。";
  } else if (reason === "MetricsUnavailable") {
    title = "agent 没读到";
    text = "agent 读 PVE 的历史数据失败了，过一会儿再刷新；原因在控制面的日志里。";
  }
  return (
    <Alert variant={reason === "NoWorkVM" ? "default" : "warning"}>
      <AlertTitle>{title}</AlertTitle>
      <AlertDescription>
        {text}
        {reason && <span className="ml-2 font-mono text-xs text-muted-foreground">{reason}</span>}
      </AlertDescription>
    </Alert>
  );
}

function col(pts: MetricPoint[], k: keyof MetricPoint, scale = 1): (number | null)[] {
  return pts.map((p) => {
    const v = p[k];
    return typeof v === "number" ? v * scale : null;
  });
}

function top(...cols: (number | null)[][]): number {
  let m = 0;
  for (const c of cols) for (const v of c) if (v !== null && v > m) m = v;
  return m;
}

const S1 = { stroke: "stroke-series-1", swatch: "bg-series-1" };
const S2 = { stroke: "stroke-series-2", swatch: "bg-series-2" };
const S3 = { stroke: "stroke-series-3", swatch: "bg-series-3" };

function Charts({ m, sizes, long, showMax }: { m: WorkMetrics; sizes: Sizes; long: boolean; showMax: boolean }) {
  const pts = m.points;
  if (pts.length === 0) return <p className="text-sm text-muted-foreground">这段时间没有数据（VM 停着，或者刚建好）。</p>;
  const ts = pts.map((p) => p.t);
  const common = { ts, step: m.stepSeconds, long };

  const cpu: Series[] = [{ label: "平均", ...S1, values: col(pts, "cpu", 100) }];
  if (showMax) cpu.push({ label: "最大", ...S2, values: col(pts, "cpuMax", 100), dashed: true });
  const memLimit = sizes.memoryMiB ? sizes.memoryMiB * 1048576 : undefined;
  const mem: Series[] = [{ label: "内存", ...S1, values: col(pts, "mem") }];
  const net: Series[] = [
    { label: "收", ...S1, values: col(pts, "netIn") },
    { label: "发", ...S2, values: col(pts, "netOut") },
  ];
  const disk: Series[] = [
    { label: "读", ...S1, values: col(pts, "diskRead") },
    { label: "写", ...S2, values: col(pts, "diskWrite") },
  ];
  const psi: Series[] = [
    { label: "CPU", ...S1, values: col(pts, "psiCpu") },
    { label: "IO", ...S2, values: col(pts, "psiIo") },
    { label: "内存", ...S3, values: col(pts, "psiMem") },
  ];
  return (
    <div className="grid gap-6 lg:grid-cols-2">
      <LineChart
        {...common}
        title={sizes.cores ? `CPU（${sizes.cores} 核的百分比）` : "CPU（占分配核数的百分比）"}
        series={cpu}
        max={niceMax(top(...cpu.map((s) => s.values)), 1)}
        format={formatPercent}
      />
      <LineChart
        {...common}
        title="内存"
        series={mem}
        max={niceBytesMax(Math.max(top(mem[0]!.values), memLimit ?? 0))}
        format={formatBytes}
        limit={memLimit ? { value: memLimit, label: `分配 ${formatBytes(memLimit)}` } : undefined}
        note={MEMORY_NOTE}
      />
      <LineChart {...common} title="网络" series={net} max={niceMax(top(...net.map((s) => s.values)), 1024)} format={formatBitRate} />
      <LineChart {...common} title="磁盘读写" series={disk} max={niceBytesMax(Math.max(top(...disk.map((s) => s.values)), 1024))} format={formatByteRate} />
      <LineChart
        {...common}
        title="压力（some，10 秒平均）"
        series={psi}
        max={niceMax(top(...psi.map((s) => s.values)), 1)}
        format={formatPercent}
        note="有任务因为等这种资源而停下的时间占比。持续偏高说明宿主机这边挤着这台 VM 了。"
      />
    </div>
  );
}
