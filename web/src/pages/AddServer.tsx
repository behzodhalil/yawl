import { Suspense, lazy, useContext, useState } from "react";
import { api } from "../api";
import { SessionContext } from "../session";
import { Shell, type Billing } from "../Shell";
import { Button, LayerCard } from "@cloudflare/kumo";
import { ButtonLink, Callout, Link, errText, useBusy, useLoad } from "../ui";
import type { ServerView } from "../types";
import { Hetzner } from "./Hetzner";

const Command = lazy(() => import("../blocks/command"));

export function JoinCommand({ intro }: { intro: string }) {
  const [cmd, setCmd] = useState("");
  const [err, setErr] = useState("");
  const [busy, run] = useBusy();
  return (
    <LayerCard className="flex max-w-[720px] flex-col gap-3 p-4">
      <p>{intro}</p>
      {cmd ? (
        <>
          <Suspense fallback={<code className="block rounded-sm bg-kumo-recessed p-4 font-mono text-sm break-all ring ring-kumo-hairline">{cmd}</code>}>
            <Command code={cmd} />
          </Suspense>
          <p className="text-kumo-subtle">Good for one hour and one use.</p>
        </>
      ) : (
        <div>
          <Button variant="primary" disabled={busy} onClick={() => run(async () => {
            try {
              setCmd((await api<{ command: string }>("POST", "/api/join-token")).command);
            } catch (e) {
              setErr(errText(e));
            }
          })}>Make the join command</Button>
        </div>
      )}
      {err && <Callout tone="bad">{err}</Callout>}
    </LayerCard>
  );
}

export const MANAGED_NEEDS = "A server needs Ubuntu 22.04 to 26.04 or Debian 12, ports 80 and 443 open, and 1 GB of memory.";

function ServerPrice() {
  const b = useLoad<Billing>("/api/billing").data;
  const servers = useLoad<ServerView[]>("/api/servers").data;
  if (!b?.included_servers || !servers || servers.length < b.included_servers) return null;
  if (b.state === "active") return <p className="max-w-[720px] text-kumo-subtle">Each server after {b.included_servers} adds {b.extra_server} to your Yawl Cloud bill.</p>;
  return (
    <div className="flex max-w-[720px] items-center gap-3">
      <p className="text-kumo-subtle">Your plan includes {b.included_servers} servers. Add a card to join more.</p>
      {b.card_url && <ButtonLink to={b.card_url} size="sm">Add a card</ButtonLink>}
    </div>
  );
}

export function AddServer() {
  const managed = useContext(SessionContext).managed;
  return (
    <Shell crumb={[<Link to="/servers">Servers</Link>, "Add server"]} active="/servers">
      <h1>Add server</h1>
      {managed && <ServerPrice />}
      <JoinCommand intro={managed ? `${MANAGED_NEEDS} Run the command on it; the server appears in the list within a minute.`
        : "Any Linux box with Docker works: Hetzner, AWS, Alibaba Cloud or your own. Run the command on it; the server appears in the list within seconds."} />
      {!managed && <Hetzner />}
    </Shell>
  );
}
