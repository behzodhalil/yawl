import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, waitFor } from "@testing-library/react";
import { fakeApi, fail } from "../../test-api";
import { Drill, drillPath } from "./Drill";

process.env.TZ = "Asia/Tashkent";

const D = "/api/services/acme/production/acme-db";
const NOW = Date.UTC(2026, 11, 4, 9, 0, 0);
const ok = { id: "drl_1", backup_id: "bak_1", state: "ok", restore_ms: 83_000, tables: 12, created_at: NOW - 3_600_000, finished_at: NOW - 3_000_000 };
const status = { supported: true, enabled: true, panel_enabled: true, last_ok: ok, drills: [ok], rpo_ms: 3_600_000, rto_ms: 83_000 };
const admin = { "GET /api/me": { email: "a@acme.uz", role: "admin" } };

const off = (el: HTMLElement) => (el as HTMLButtonElement).disabled || el.getAttribute("aria-disabled") === "true" || el.hasAttribute("data-disabled");

const show = () => render(<Drill project="acme" env="production" service="acme-db" />);

describe("Drill", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(NOW);
  });
  afterEach(() => vi.useRealTimers());

  it("says when the last restore was verified and how long it took", async () => {
    fakeApi({ ...admin, [`GET ${D}/drills`]: status });
    show();
    expect(await screen.findByText("Last verified restore: 50 min ago · took 1m 23s · 12 tables")).toBeTruthy();
    expect(screen.getByText("Restore time (measured): 1m 23s").getAttribute("title")).toBe("download, decrypt and restore; not counting a new server or the app's redeploy");
    expect(screen.getByText("Data at risk now: 1 h 0 min")).toBeTruthy();
  });

  it("gives the reason when nothing has been verified yet", async () => {
    const failed = { id: "drl_2", backup_id: "bak_1", state: "failed", cause: "not enough disk", created_at: NOW };
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, last_ok: null, drills: [failed], rpo_ms: 0, rto_ms: 0 } });
    show();
    expect(await screen.findByText("No verified restore yet.")).toBeTruthy();
    expect(screen.getAllByText("not enough disk")).toHaveLength(1);
    expect(screen.getByText("Failed")).toBeTruthy();
  });

  it("says when it runs next if there is no drill at all", async () => {
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, last_ok: null, drills: [], rpo_ms: 0, rto_ms: 0 } });
    show();
    expect(await screen.findByText(/It runs about an hour after the next backup\./)).toBeTruthy();
  });

  it("gives the server's reason when there is no drill for this target", async () => {
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, supported: false, reason: "restore drills are for databases and backed-up volumes; acme-db has backups off" } });
    show();
    expect(await screen.findByText("restore drills are for databases and backed-up volumes; acme-db has backups off")).toBeTruthy();
    expect(screen.queryByText("No restore drill for this kind yet.")).toBeNull();
  });

  it("starts a drill now", async () => {
    const calls = fakeApi({ ...admin, [`GET ${D}/drills`]: status, [`POST ${D}/drills`]: { id: "drl_3" } });
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Run drill now" }));
    await waitFor(() => expect(calls.some((c) => c.method === "POST" && c.url === `${D}/drills`)).toBe(true));
  });

  it("puts the switch on the service's drill path", () => {
    expect(drillPath("acme", "production", "drills")).toBe("/api/services/acme/production/drills/drill");
  });

  it("switches the database off", async () => {
    const calls = fakeApi({ ...admin, [`GET ${D}/drills`]: status, [`PUT ${D}/drill`]: null });
    show();
    fireEvent.click(await screen.findByRole("switch", { name: "Nightly restore drill" }));
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ enabled: false }));
  });

  it("hides the switch from anyone but an admin", async () => {
    fakeApi({ "GET /api/me": { email: "d@acme.uz", role: "developer" }, [`GET ${D}/drills`]: status });
    show();
    await screen.findByText("Run drill now");
    expect(screen.queryByRole("switch")).toBeNull();
  });

  it("explains an off database and offers no run button", async () => {
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, enabled: false } });
    show();
    expect(await screen.findByText("Restore drill off for this database.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Run drill now" })).toBeNull();
  });

  it("links to the storage settings when the panel has drills off", async () => {
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, panel_enabled: false } });
    show();
    const link = await screen.findByRole("link", { name: "Turn them on" });
    expect(link.parentElement!.textContent).toBe("Restore drills are off for this panel. Turn them on");
    expect(screen.queryByRole("button", { name: "Run drill now" })).toBeNull();
  });

  it("lists the history with state and cause", async () => {
    const failed = { id: "drl_2", backup_id: "bak_0", state: "failed", cause: "dump is corrupt", created_at: NOW - 86_400_000 };
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, drills: [ok, failed] } });
    show();
    expect(await screen.findByText("dump is corrupt")).toBeTruthy();
    expect(screen.getByText("Failed")).toBeTruthy();
    expect(screen.getByText("Ok")).toBeTruthy();
  });

  it("says a kind without drills has none", async () => {
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, supported: false } });
    show();
    expect(await screen.findByText("No restore drill for this kind yet.")).toBeTruthy();
  });

  it("shows the refusal when starting fails", async () => {
    fakeApi({ ...admin, [`GET ${D}/drills`]: status, [`POST ${D}/drills`]: fail(400, "restore drills are off") });
    show();
    fireEvent.click(await screen.findByRole("button", { name: "Run drill now" }));
    expect(await screen.findByText("restore drills are off")).toBeTruthy();
  });
  it("disables the run button and switch while a request is out", async () => {
    let answer = (_: unknown) => {};
    fakeApi({ ...admin, [`GET ${D}/drills`]: status, [`POST ${D}/drills`]: () => new Promise((r) => { answer = r; }) });
    show();
    const button = await screen.findByRole("button", { name: "Run drill now" });
    fireEvent.click(button);
    await waitFor(() => expect(off(screen.getByRole("button", { name: /Run drill now/ }))).toBe(true));
    expect(off(screen.getByRole("switch", { name: "Nightly restore drill" }))).toBe(true);
    answer({ id: "drl_3" });
    await waitFor(() => expect(off(screen.getByRole("button", { name: /Run drill now/ }))).toBe(false));
  });

  it("drops the last verified restore and figures when the database is off", async () => {
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, enabled: false } });
    show();
    await screen.findByText("Restore drill off for this database.");
    expect(screen.queryByText(/Last verified restore/)).toBeNull();
    expect(screen.queryByText(/Restore time \(measured\)/)).toBeNull();
    expect(screen.queryByText(/Data at risk now/)).toBeNull();
  });

  it("drops the last verified restore when the panel has drills off", async () => {
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, panel_enabled: false } });
    show();
    await screen.findByRole("link", { name: "Turn them on" });
    expect(screen.queryByText(/Last verified restore/)).toBeNull();
    expect(screen.queryByText(/No verified restore yet/)).toBeNull();
  });

  it("counts keys for Valkey and files for a volume", async () => {
    const keys = { ...ok, tables: undefined, keys: 100 };
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, last_ok: keys, drills: [keys] } });
    show();
    expect(await screen.findByText("Last verified restore: 50 min ago · took 1m 23s · 100 keys")).toBeTruthy();
    expect(screen.getAllByRole("columnheader").map((h) => h.textContent)).toEqual(["Started", "State", "Restore time", "Restored"]);
    expect(screen.getByText("100 keys", { selector: "td" })).toBeTruthy();
  });

  it("reads one volume's drills and counts its files", async () => {
    const files = { ...ok, tables: undefined, files: 1 };
    const calls = fakeApi({ ...admin, [`GET ${D}/drills?volume=up%20loads`]: { ...status, last_ok: files, drills: [files] }, [`POST ${D}/drills`]: { id: "drl_3" } });
    render(<Drill project="acme" env="production" service="acme-db" volume="up loads" />);
    expect(await screen.findByText("Last verified restore: 50 min ago · took 1m 23s · 1 file")).toBeTruthy();
    expect(screen.queryByRole("switch")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Run up loads drill now" }));
    await waitFor(() => expect(calls.find((c) => c.method === "POST")?.body).toEqual({ volume: "up loads" }));
  });

  it("says a volume's drill is off for the service", async () => {
    fakeApi({ ...admin, [`GET ${D}/drills?volume=uploads`]: { ...status, enabled: false } });
    render(<Drill project="acme" env="production" service="acme-db" volume="uploads" />);
    expect(await screen.findByText("Restore drill off for this service.")).toBeTruthy();
  });

  it("says table for one table", async () => {
    const one = { ...ok, tables: 1 };
    fakeApi({ ...admin, [`GET ${D}/drills`]: { ...status, last_ok: one, drills: [one] } });
    show();
    expect(await screen.findByText("Last verified restore: 50 min ago · took 1m 23s · 1 table")).toBeTruthy();
  });
});
