import { useState } from "react";
import { api } from "../../api";
import { ago, dayTime, took } from "../../format";
import type { BadgeKind } from "../../ui";
import { Button, LayerCard, Switch, Table, linkVariants } from "@cloudflare/kumo";
import { Callout, Link, StatusBadge, errText, useBusy, useLiveLoad, useLoad } from "../../ui";
import { Cause } from "./Cause";

export type DrillView = { id: string; backup_id: string; state: "queued" | "running" | "ok" | "failed" | "skipped"; cause?: string;
  restore_ms?: number; tables?: number; keys?: number; files?: number; created_at: number; finished_at?: number };

export type DrillStatus = { supported: boolean; reason?: string; enabled: boolean; panel_enabled: boolean; last_ok: DrillView | null; drills: DrillView[]; rpo_ms: number; rto_ms: number };

const STATE_KIND: Record<DrillView["state"], BadgeKind> = { ok: "ok", failed: "bad", queued: "busy", running: "busy", skipped: "off" };

const HOUR_MS = 3_600_000;

export function span(ms: number): string {
  if (ms < HOUR_MS) return took(ms) || "0s";
  const minutes = Math.floor((ms % HOUR_MS) / 60_000);
  return `${Math.floor(ms / HOUR_MS)} h ${minutes} min`;
}

const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? "" : "s"}`;

const restored = (d: DrillView) => d.files !== undefined ? plural(d.files, "file") : d.keys !== undefined ? plural(d.keys, "key") : plural(d.tables ?? 0, "table");

export const drillsPath = (project: string, env: string, service: string) => `/api/services/${project}/${env}/${service}/drills`;

export const drillPath = (project: string, env: string, service: string) => `/api/services/${project}/${env}/${service}/drill`;

export function DrillFigures({ status }: { status: DrillStatus }) {
  return (
    <>
      {status.rto_ms > 0 && <span title="download, decrypt and restore; not counting a new server or the app's redeploy">{`Restore time (measured): ${span(status.rto_ms)}`}</span>}
      {status.rpo_ms > 0 && <span>{`Data at risk now: ${span(status.rpo_ms)}`}</span>}
    </>
  );
}

function History({ rows }: { rows: DrillView[] }) {
  return (
    <LayerCard className="overflow-x-auto p-0">
      <Table>
        <Table.Header><Table.Row><Table.Head>Started</Table.Head><Table.Head>State</Table.Head><Table.Head>Restore time</Table.Head><Table.Head>Restored</Table.Head></Table.Row></Table.Header>
        <Table.Body>
          {rows.map((d) => (
            <Table.Row key={d.id}>
              <Table.Cell>{dayTime(d.created_at)}</Table.Cell>
              <Table.Cell><div className="flex flex-col gap-1"><StatusBadge kind={STATE_KIND[d.state]}>{d.state}</StatusBadge>{d.cause && <Cause text={d.cause} />}</div></Table.Cell>
              <Table.Cell className="font-mono text-sm tabular-nums">{took(d.restore_ms)}</Table.Cell>
              <Table.Cell className="font-mono text-sm tabular-nums">{d.state === "ok" ? restored(d) : ""}</Table.Cell>
            </Table.Row>
          ))}
        </Table.Body>
      </Table>
    </LayerCard>
  );
}

export function DrillSwitch({ project, env, service, volume, onChange }: { project: string; env: string; service: string; volume: string; onChange: () => void }) {
  const status = useLoad<DrillStatus>(`${drillsPath(project, env, service)}?volume=${encodeURIComponent(volume)}`);
  const me = useLoad<{ role: string }>("/api/me");
  const [err, setErr] = useState("");
  const [busy, run] = useBusy();
  const s = status.data;
  if (me.data?.role !== "admin" || !s?.supported) return null;
  const flip = () => run(async () => {
    setErr("");
    try {
      await api("PUT", drillPath(project, env, service), { enabled: !s.enabled });
      status.reload();
      onChange();
    } catch (e) { setErr(errText(e)); }
  });
  return (
    <>
      <Switch label="Nightly restore drill" size="sm" checked={s.enabled} disabled={busy} onClick={flip} />
      {err && <Callout tone="bad">{err}</Callout>}
    </>
  );
}

export function Drill({ project, env, service, volume }: { project: string; env: string; service: string; volume?: string }) {
  const path = drillsPath(project, env, service);
  const status = useLiveLoad<DrillStatus>(volume ? `${path}?volume=${encodeURIComponent(volume)}` : path, (s) => s.drills.some((d) => d.state === "queued" || d.state === "running"));
  const me = useLoad<{ role: string }>("/api/me");
  const [err, setErr] = useState("");
  const [busy, run] = useBusy();
  const s = status.data;
  if (!s) return status.error ? <Callout tone="bad">{status.error}</Callout> : null;
  if (!s.supported) return <p className="text-kumo-subtle">{s.reason || "No restore drill for this kind yet."}</p>;

  const act = (f: () => Promise<unknown>) => run(async () => {
    setErr("");
    try { await f(); status.reload(); } catch (e) { setErr(errText(e)); }
  });
  const canRun = s.enabled && s.panel_enabled;
  const reason = s.drills[0]?.cause;

  return (
    <section className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2.5">
        <h3>Restore drill</h3>
        <div className="flex flex-wrap items-center gap-2.5">
          {!volume && me.data?.role === "admin" && (
            <Switch label="Nightly restore drill" size="sm" checked={s.enabled} disabled={busy} onClick={() => act(() => api("PUT", drillPath(project, env, service), { enabled: !s.enabled }))} />
          )}
          {canRun && <Button aria-label={volume ? `Run ${volume} drill now` : undefined} loading={busy} onClick={() => act(() => api("POST", path, volume ? { volume } : undefined))}>Run drill now</Button>}
        </div>
      </div>
      {!s.panel_enabled && (
        <p className="text-kumo-subtle">Restore drills are off for this panel. <Link className={linkVariants({ variant: "inline" })} to="/settings/storage">Turn them on</Link></p>
      )}
      {s.panel_enabled && !s.enabled && <p className="text-kumo-subtle">{`Restore drill off for this ${volume ? "service" : "database"}.`}</p>}
      {canRun && (s.last_ok
        ? <p>{`Last verified restore: ${ago(s.last_ok.finished_at ?? s.last_ok.created_at)} · took ${took(s.last_ok.restore_ms) || "0s"} · ${restored(s.last_ok)}`}</p>
        : <p>{reason ? "No verified restore yet." : "No verified restore yet. It runs about an hour after the next backup."}</p>)}
      {canRun && <div className="flex flex-wrap gap-x-6 gap-y-1 text-kumo-subtle"><DrillFigures status={s} /></div>}
      {err && <Callout tone="bad">{err}</Callout>}
      {s.drills.length > 0 && <History rows={s.drills} />}
    </section>
  );
}
