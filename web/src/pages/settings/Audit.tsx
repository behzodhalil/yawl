import { useState } from "react";
import { dateTime, dayMonth, hhmm, parseDay } from "../../format";
import { InputGroup, LayerCard, Select, buttonVariants, cn } from "@cloudflare/kumo";
import { Field, Icon, Loading, useLoad, Input } from "../../ui";
import { Pager } from "../../table";

type Row = { at: number; actor: string; text: string; kind: string; ref?: string };

const SENTENCES: Record<string, string> = {
  "terminal.opened": "opened a terminal session",
  "deploy.queued": "started a deployment",
  "deploy.live": "completed a deployment",
  "deploy.canceled": "canceled a deployment",
  "backup.queued": "started a backup",
  "backup.ok": "completed a backup",
  "restore.queued": "started a backup restore",
  "spec.applied": "applied yawl.yaml",
  "env.revealed": "revealed a variable value",
  "member.joined": "joined the team",
  "panel.adopted": "adopted the services already running on the servers",
  "owner.claimed": "claimed ownership of the panel",
  "service.stopped": "stopped a service",
  "service.copied": "copied a service",
  "env.compared": "compared two environments",
  "env.move.started": "started an environment migration",
  "env.move.retried": "retried an environment migration",
  "firewall.ban": "blocked an IP address in the firewall",
};

export const plain = (r: Row) => SENTENCES[r.text] ?? (r.text === r.kind ? r.text.replace(/[._]/g, " ") : r.text);

type Tone = "ok" | "bad" | "mute";

const OUTCOMES: Record<string, [string, Tone]> = {
  "deploy.live": ["live", "ok"],
  "deploy.failed": ["failed", "bad"],
  "deploy.canceled": ["canceled", "mute"],
  "deploy.rolled_back": ["rolled back", "bad"],
  "deploy.auto_rollback": ["rolled back", "bad"],
};

const TONE_CLASS: Record<Tone, string> = { ok: "text-kumo-success", bad: "text-kumo-danger", mute: "text-kumo-subtle" };

const PAIR_MS = 5000;

type Deploy = { at: number; actor: string; text: string; outcome?: [string, Tone]; took?: number; rows: Row[] };
export type Entry = { row: Row } | { deploy: Deploy };

export function entries(rows: Row[]): Entry[] {
  const byRef = new Map<string, Row[]>();
  for (const r of rows) if (r.ref) byRef.set(r.ref, [...(byRef.get(r.ref) ?? []), r]);
  const used = new Set<Row>();
  const anchors = new Map<Row, Deploy>();
  for (const q of rows) {
    if (q.kind !== "deploy.queued" || !q.ref) continue;
    const request = rows.find((r) => r.kind === "audit" && r.text.startsWith("deployed ") && r.actor === q.actor && !used.has(r) && Math.abs(r.at - q.at) <= PAIR_MS);
    const members = [...(request ? [request] : []), ...(byRef.get(q.ref) ?? [])].sort((a, b) => a.at - b.at);
    const end = members.filter((r) => OUTCOMES[r.kind]).at(-1);
    members.forEach((r) => used.add(r));
    anchors.set(q, { at: q.at, actor: q.actor, text: request ? request.text : plain(q), outcome: end && OUTCOMES[end.kind], took: end && end.at - q.at, rows: members });
  }
  return rows.flatMap((r): Entry[] => (anchors.has(r) ? [{ deploy: anchors.get(r)! }] : used.has(r) ? [] : [{ row: r }]));
}

const entryAt = (e: Entry) => ("row" in e ? e.row.at : e.deploy.at);

function took(ms: number): string {
  const s = Math.max(0, Math.round(ms / 1000));
  return s < 60 ? `${s}s` : `${Math.floor(s / 60)}m ${s % 60}s`;
}

const RANGES = [["today", "Today", 0], ["7d", "Last 7 days", 6], ["30d", "Last 30 days", 29]] as const;

const day = (ms: number) => `${dayMonth(ms)} ${new Date(ms).getFullYear()}`;

function daysBack(n: number): string {
  const d = new Date();
  d.setDate(d.getDate() - n);
  return day(d.getTime());
}

function heading(ms: number): string {
  const label = day(ms);
  return label === daysBack(0) ? "Today" : label === daysBack(1) ? "Yesterday" : label;
}

function byDay(items: Entry[]): { head: string; items: Entry[] }[] {
  const groups: { head: string; items: Entry[] }[] = [];
  for (const e of items) {
    const head = heading(entryAt(e));
    const last = groups.at(-1);
    if (last?.head === head) last.items.push(e);
    else groups.push({ head, items: [e] });
  }
  return groups;
}

const ROW = "flex items-baseline gap-2.5 py-2 [overflow-wrap:anywhere]";

function Line({ r }: { r: Row }) {
  return (
    <>
      <time className="font-mono text-sm text-kumo-subtle" dateTime={new Date(r.at).toISOString()} title={dateTime(r.at)}>{hhmm(r.at)}</time>
      <span><span className={r.actor === "system" ? "font-semibold text-kumo-subtle" : "font-semibold"}>{actorName(r.actor)}</span> <span title={r.text}>{plain(r)}</span></span>
    </>
  );
}

function DeployItem({ d }: { d: Deploy }) {
  return (
    <details className="group">
      <summary className={cn(ROW, "cursor-pointer list-none hover:bg-kumo-tint/60 [&::-webkit-details-marker]:hidden")}>
        <time className="font-mono text-sm text-kumo-subtle" dateTime={new Date(d.at).toISOString()} title={dateTime(d.at)}>{hhmm(d.at)}</time>
        <span><span className={d.actor === "system" ? "font-semibold text-kumo-subtle" : "font-semibold"}>{actorName(d.actor)}</span> {d.text}</span>
        <span className={cn("text-sm", d.outcome ? TONE_CLASS[d.outcome[1]] : "text-kumo-subtle")}>{d.outcome ? `${d.outcome[0]} in ${took(d.took ?? 0)}` : "in progress"}</span>
        <span className="ml-auto flex flex-none items-center gap-1.5 self-center text-sm text-kumo-subtle [&_.ico]:size-3.5 [&_.ico]:transition-transform group-open:[&_.ico]:rotate-90">{d.rows.length} events<Icon name="chev" /></span>
      </summary>
      <ul className="m-0 mb-2 list-none bg-kumo-recessed px-3">
        {d.rows.map((r, i) => <li key={r.at + ":" + i} className={ROW}><Line r={r} /></li>)}
      </ul>
    </details>
  );
}

const ANYONE = "*";

export function actorName(actor: string): string {
  if (actor === "system") return "System";
  const token = /^API token (.+?)(?: \((.+)\))?$/.exec(actor);
  return token ? [token[1], token[2]].filter(Boolean).join(" · ") : actor;
}

const BAD_DAY = "Use a date like 23 Nov 2026";

function dayAfter(ms: number): number {
  const d = new Date(ms);
  d.setDate(d.getDate() + 1);
  return d.getTime();
}

export function auditQuery(who: string, text: string, from: string, to: string): string {
  const params = new URLSearchParams();
  const start = parseDay(from);
  const end = parseDay(to);
  if (who) params.set("actor", who);
  if (text) params.set("q", text);
  if (start !== null) params.set("from", String(start));
  if (end !== null) params.set("to", String(dayAfter(end)));
  return params.toString();
}

const badDay = (s: string) => s.trim() !== "" && parseDay(s) === null;

function DayField({ label, value, onChange }: { label: string; value: string; onChange: (v: string) => void }) {
  const [left, setLeft] = useState(false);
  const shown = left && badDay(value);
  return (
    <Field label={label} hint={shown && <span className="text-kumo-danger">{BAD_DAY}</span>}>{(id) => (
      <Input id={id} placeholder="23 Nov 2026" aria-invalid={shown} value={value}
        onChange={(e) => (setLeft(false), onChange(e.target.value))} onBlur={() => setLeft(true)} />
    )}</Field>
  );
}

export function Audit() {
  const [who, setWho] = useState(ANYONE);
  const [text, setText] = useState("");
  const [range, setRange] = useState("7d");
  const [from, setFrom] = useState("");
  const [to, setTo] = useState("");
  const [page, setPage] = useState(0);
  const back = RANGES.find(([k]) => k === range)?.[2];
  const filter = back === undefined ? auditQuery(who === ANYONE ? "" : who, text, from, to) : auditQuery(who === ANYONE ? "" : who, text, daysBack(back), "");
  const list = useLoad<{ rows: Row[]; more: boolean }>(`/api/audit?${filter}${filter ? "&" : ""}page=${page}`);
  const reset = (f: () => void) => (f(), setPage(0));
  const actors = [...new Set([who, ...(list.data?.rows ?? []).map((r) => r.actor)].filter((a) => a && a !== ANYONE))];
  return (
    <LayerCard className="flex flex-col gap-4 p-4">
      <p className="text-kumo-subtle">Every change through the panel or the API, kept a year. Variable values are never recorded, only names.</p>
      <div className="flex flex-wrap items-center gap-2 max-sm:[&>*]:flex-[1_1_100%]">
        <InputGroup className="flex-[1_1_220px] sm:max-w-[340px]">
          <InputGroup.Addon><Icon name="search" /></InputGroup.Addon>
          <InputGroup.Input type="search" aria-label="Search events" placeholder="Search events…" value={text} onChange={(e) => reset(() => setText(e.target.value))} />
        </InputGroup>
        <Select aria-label="Who" value={who} onValueChange={(v) => reset(() => setWho(String(v)))}
          items={{ [ANYONE]: "Anyone", ...Object.fromEntries(actors.map((a) => [a, actorName(a)])) }} />
        <Select aria-label="Range" value={range} onValueChange={(v) => reset(() => setRange(String(v)))}
          items={{ ...Object.fromEntries(RANGES), custom: "Custom" }} />
        <a className={cn(buttonVariants(), "sm:ml-auto")} href={`/api/audit.csv${filter ? "?" + filter : ""}`}>Export CSV</a>
      </div>
      {range === "custom" && (
        <div className="flex flex-wrap items-start gap-2.5">
          <DayField label="From" value={from} onChange={(v) => reset(() => setFrom(v))} />
          <DayField label="To" value={to} onChange={(v) => reset(() => setTo(v))} />
        </div>
      )}
      {!list.data ? <Loading what={list} /> : list.data.rows.length === 0 ? <p className="text-kumo-subtle">Nothing matches.</p> : byDay(entries(list.data.rows)).map((g) => (
        <section key={g.head}>
          <h3 className="border-b border-kumo-hairline py-2">{g.head}</h3>
          <ul className="m-0 list-none p-0">
            {g.items.map((e, i) => (
              <li key={entryAt(e) + ":" + i} className={"row" in e ? cn(ROW, "border-b border-kumo-hairline") : "border-b border-kumo-hairline"}>
                {"row" in e ? <Line r={e.row} /> : <DeployItem d={e.deploy} />}
              </li>
            ))}
          </ul>
        </section>
      ))}
      <Pager page={page} more={list.data?.more} onPage={setPage} />
    </LayerCard>
  );
}
