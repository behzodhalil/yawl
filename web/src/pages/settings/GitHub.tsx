import { useState } from "react";
import { Button, linkVariants } from "@cloudflare/kumo";
import { api } from "../../api";
import { Callout, errText, useBusy, useLoad } from "../../ui";

export function GitHub() {
  const [err, setErr] = useState("");
  const [finish, setFinish] = useState("");
  const gh = useLoad<{ connected: boolean; slug?: string; install_url?: string }>("/api/github");
  const [busy, run] = useBusy();
  const status = useLoad<{ github: string }>("/api/settings/commit-status");
  return (
    <div className="flex max-w-[720px] flex-col gap-3">
      <p className="text-kumo-subtle">Yawl makes a GitHub App of its own for this panel. Install it on the repositories you deploy.</p>
      {gh.data?.connected && (
        <Callout tone="ok" title={`Connected as ${gh.data.slug}`}>
          {gh.data.install_url && <>Install the app on more repositories: <a className={linkVariants({ variant: "inline" })} href={gh.data.install_url} target="_blank" rel="noreferrer">{gh.data.install_url}</a></>}
        </Callout>
      )}
      {!gh.data?.connected && <div><Button variant="primary" disabled={busy} onClick={() => run(async () => {
        setErr(""); setFinish("");
        // Safari blocks a window.open made after an await.
        const tab = window.open("about:blank", "_blank");
        if (tab) tab.opener = null;
        try {
          const r = await api<{ url?: string; connected?: boolean; install_url?: string }>("POST", "/api/github/connect");
          if (!r.connected && r.url && tab) tab.location.href = r.url;
          else tab?.close();
          if (!r.connected && r.url && !tab) setFinish(r.url);
          if (r.connected) gh.reload();
        } catch (e) {
          tab?.close();
          setErr(errText(e));
        }
      })}>Connect GitHub</Button></div>}
      {finish && <Callout tone="warn">The pop-up was blocked. <a className={linkVariants({ variant: "inline" })} href={finish} target="_blank" rel="noreferrer">Open GitHub to finish</a></Callout>}
      {err && <Callout tone="bad">{err}</Callout>}
      {status.data?.github && (
        <Callout tone="warn">{`Commit statuses were refused (${status.data.github}). Accept the app's new permission on GitHub, commit statuses: write.`}</Callout>
      )}
    </div>
  );
}
