import { useState } from "react";
import { LineChart, type Point } from "../../chart";
import { RANGES, bytes, ms, type Range } from "../../format";
import type { ServiceView } from "../../types";
import { Tabs } from "@cloudflare/kumo";
import { Loading, useLoad } from "../../ui";

type AppPoint = { at: number; cpu: number; mem: number; req: number; err5: number; p95_ms: number };
const SHOWN: Range[] = ["1h", "24h", "7d", "30d", "90d"];
const pct = (v: number) => `${Math.round(v)}%`;

export function Metrics({ project, env, service }: { project: string; env: string; service: string }) {
  const base = `/api/services/${project}/${env}/${service}`;
  const [range, setRange] = useState<Range>("1h");
  const view = useLoad<ServiceView>(base);
  if (!view.data) return <Loading what={view} />;
  return (
    <div className="flex flex-col gap-3">
      <div role="group" aria-label="Range" className="self-start">
        <Tabs variant="segmented" size="sm" tabs={SHOWN.map((k) => ({ value: k, label: k }))} value={range} onValueChange={(v) => setRange(v as Range)} />
      </div>
      <Graphs key={range} base={base} range={range} view={view.data} />
    </div>
  );
}

function Graphs({ base, range, view }: { base: string; range: Range; view: ServiceView }) {
  const data = useLoad<{ step_s: number; points: AppPoint[] }>(`${base}/metrics?range=${range}`);
  if (!data.data) return <Loading what={data} />;
  if (data.data.points.length === 0) return <p className="text-kumo-subtle">No metrics in this range yet. The agent sends a point every minute while the service runs.</p>;
  const web = view.form.kind === "web";
  const step = data.data.step_s * 1000;
  const to = Date.now();
  const span = { from: to - RANGES[range], to };
  const pts = (f: (p: AppPoint) => (number | null)[]): Point[] => data.data!.points.map((p) => ({ at: p.at, values: f(p) }));
  const copies = Math.max(view.form.replicas ?? 1, 1);
  return (
    <>
      <LineChart title="CPU" unit="% of one core" whole limit={view.form.cpu * 100 * copies || undefined} points={pts((p) => [p.cpu])} series={[{ name: "CPU" }]} stepMs={step} format={pct} range={range} {...span} />
      <LineChart title="Memory" limit={view.memory_limit && view.memory_limit * copies} points={pts((p) => [p.mem])} series={[{ name: "Memory" }]} stepMs={step} format={bytes} range={range} {...span} />
      {web && (
        <>
          <LineChart title="Requests" whole points={pts((p) => [p.req, p.err5])} series={[{ name: "Requests" }, { name: "5xx" }]} stepMs={step}
            format={(v) => String(Math.round(v))} range={range} {...span} />
          <LineChart title="Response time p95" whole points={pts((p) => [p.p95_ms])} series={[{ name: "p95" }]} stepMs={step} format={ms} range={range} {...span} />
        </>
      )}
      <p className="text-kumo-subtle">{range === "1h" || range === "24h" ? "One point a minute." : "One point an hour: its busiest minute, requests summed."}</p>
    </>
  );
}
