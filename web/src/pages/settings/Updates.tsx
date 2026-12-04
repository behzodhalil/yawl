import { useEffect, useState } from "react";
import { Button, Loader } from "@cloudflare/kumo";
import { api } from "../../api";
import { Callout, Loading, Modal, errText, useBusy, useLoad, Card } from "../../ui";

type Result = { from: string; to: string; outcome: "ok" | "rolled_back" | "blocked"; reason: string; journal: string; at: number };
type State = { current: string; guard?: boolean; checking?: boolean; prev?: string; prev_blocked?: string; result?: Result; latest?: string; error?: string };
type Kind = "update" | "rollback";

const CHECK_STOPPED = "check stopped before it finished";
const GIVE_UP_MS = 240_000;

const numericParts = (v: string) => v.split("-")[0].split(".").map((n) => parseInt(n, 10) || 0);

function isOlder(a: string, b: string) {
  const x = numericParts(a);
  const y = numericParts(b);
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    const d = (x[i] ?? 0) - (y[i] ?? 0);
    if (d !== 0) return d < 0;
  }
  return false;
}

export function Updates() {
  const cur = useLoad<State>("/api/update");
  const [phase, setPhase] = useState<"" | "restarting" | "done" | "lost">("");
  const [target, setTarget] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const [dismissing, dismissRun] = useBusy();
  const me = useLoad<{ role: string }>("/api/me");
  const [asking, setAsking] = useState<Kind | "">("");
  const [confirmingBack, setConfirmingBack] = useState(false);
  const [lastKind, setLastKind] = useState<Kind>("update");
  const [noBackup, setNoBackup] = useState("");
  const [staleAt, setStaleAt] = useState<number | undefined>();
  const reload = cur.reload;
  useEffect(() => {
    if (phase !== "restarting") return;
    const t = setInterval(async () => {
      try {
        const s = await api<State>("GET", "/api/update");
        const r = s.result;
        if (r && r.to === target && r.outcome !== "ok" && r.at !== staleAt) {
          setPhase("");
          reload();
        } else if (s.current === target && !s.checking) setPhase("done");
      } catch {}
    }, 2000);
    const giveUp = setTimeout(() => setPhase("lost"), GIVE_UP_MS);
    return () => (clearInterval(t), clearTimeout(giveUp));
  }, [phase, target, staleAt, reload]);
  if (!cur.data) return <Loading what={cur} />;
  const s = cur.data;
  const newer = s.latest && s.latest !== s.current;
  const backupFailed = err.startsWith("The backup before the update failed");
  const admin = me.data?.role === "admin";
  const prev = s.prev ?? "";
  const verb = prev && isOlder(prev, s.current) ? "Go back" : "Return";
  const verbPhrase = verb === "Go back" ? "goes back" : "returns";
  const start = async (kind: Kind, skipBackup: boolean) => {
    setErr("");
    setAsking("");
    setConfirmingBack(false);
    setLastKind(kind);
    setStaleAt(s.result?.at);
    setBusy(true);
    try {
      const r = kind === "update"
        ? await api<{ version: string; backup?: string }>("POST", "/api/update", skipBackup ? { version: s.latest, skip_backup: true } : { version: s.latest })
        : await api<{ version: string; backup?: string }>("POST", "/api/update/rollback", skipBackup ? { skip_backup: true } : {});
      setNoBackup(r.backup?.startsWith("none: ") ? r.backup.slice(6) : "");
      setTarget(r.version);
      setPhase("restarting");
    } catch (e) {
      setErr(errText(e));
    } finally {
      setBusy(false);
    }
  };
  const dismiss = () =>
    dismissRun(async () => {
      try {
        await api("DELETE", "/api/update/result");
        cur.reload();
      } catch (e) {
        setErr(errText(e));
      }
    });
  const result = s.result && s.result.outcome !== "ok" && !phase ? s.result : undefined;
  const unconfirmed = result?.outcome === "blocked" && result.reason === CHECK_STOPPED;
  const resultTitle = result && (unconfirmed ? `The update to v${result.to} was not confirmed` : `The update to v${result.to} did not come up`);
  const resultBody = !result
    ? ""
    : unconfirmed
      ? "The check stopped before it finished. Check that the panel is working."
      : result.outcome === "rolled_back"
        ? `The panel went back to v${result.from}: ${result.reason}.`
        : `It could not go back: ${result.reason}.`;
  return (
    <Card title="Updates" className="max-w-[var(--w-form)]">
      <p>This panel runs <code>{s.current === "dev" ? "dev" : "v" + s.current}</code>.</p>
      {s.error && <Callout tone="warn">{s.error}</Callout>}
      {phase === "restarting" && <Callout tone="warn" title="The panel is restarting…">Apps keep running. This page notices when it is back.</Callout>}
      {phase === "lost" && <Callout tone="bad">{`The panel did not come back on ${target}. Check the server with yawl status.`}</Callout>}
      {phase && noBackup && <Callout tone="warn">{`No backup was taken: ${noBackup}.`}</Callout>}
      {phase === "done" && <Callout tone="ok" title={`The panel runs v${target}.`}>Agents update themselves at their next connect.</Callout>}
      {!phase && newer && (
        <>
          <p>{`v${s.latest} is out.`}</p>
          <div className="flex flex-wrap items-center gap-2.5">
            <Button icon={busy ? <span aria-hidden="true" className="inline-flex"><Loader size={14} /></span> : undefined} variant="primary" disabled={busy} onClick={() => start("update", false)}>{busy ? "Backing up and updating…" : `Update to v${s.latest}`}</Button>
            {backupFailed && lastKind === "update" && <Button variant="destructive" disabled={busy} onClick={() => setAsking("update")}>Update without a backup</Button>}
          </div>
        </>
      )}
      {!phase && !newer && !s.error && <p className="text-kumo-subtle">This is the latest release.</p>}
      {s.guard === false && <p className="text-kumo-subtle">No automatic rollback on this server: systemd-run is not available.</p>}
      {result && (
        <Callout tone={unconfirmed ? "warn" : "bad"} title={resultTitle}>
          <p>{resultBody}</p>
          {result.journal && (
            <details>
              <summary>Journal</summary>
              <pre className="font-mono text-xs whitespace-pre-wrap">{result.journal}</pre>
            </details>
          )}
          {admin && <Button variant="secondary" disabled={dismissing} onClick={dismiss}>Dismiss</Button>}
        </Callout>
      )}
      {!phase && prev && admin && (
        <div className="flex flex-wrap items-center gap-2.5">
          <Button variant="secondary" disabled={busy || !!s.prev_blocked} aria-describedby={s.prev_blocked ? "prev-blocked" : undefined} onClick={() => setConfirmingBack(true)}>{`${verb} to v${prev}`}</Button>
          {s.prev_blocked && <span id="prev-blocked" className="text-kumo-subtle">{s.prev_blocked}</span>}
          {backupFailed && lastKind === "rollback" && <Button variant="destructive" disabled={busy} onClick={() => setAsking("rollback")}>{`${verb} without a backup`}</Button>}
        </div>
      )}
      {err && <Callout tone="bad">{err}</Callout>}
      {confirmingBack && (
        <Modal title={`${verb} to v${prev}?`} onClose={() => setConfirmingBack(false)}>
          <p>{`The panel ${verbPhrase} to v${prev}. Data stays as it is; agents follow within minutes.`}</p>
          <div className="flex flex-wrap items-center gap-2.5">
            <Button variant="destructive" disabled={busy} onClick={() => start("rollback", false)}>{verb}</Button>
            <Button variant="ghost" onClick={() => setConfirmingBack(false)}>Cancel</Button>
          </div>
        </Modal>
      )}
      {asking && (
        <Modal title={asking === "update" ? `Update to v${s.latest} with no backup?` : `${verb} to v${prev} with no backup?`} onClose={() => setAsking("")}>
          <p>If the {asking === "update" ? "update" : "change"} goes wrong, there is no copy of the panel from just before it to restore.</p>
          <div className="flex flex-wrap items-center gap-2.5">
            <Button variant="destructive" onClick={() => start(asking, true)}>{asking === "update" ? "Update with no backup" : `${verb} with no backup`}</Button>
            <Button variant="ghost" onClick={() => setAsking("")}>Cancel</Button>
          </div>
        </Modal>
      )}
    </Card>
  );
}
