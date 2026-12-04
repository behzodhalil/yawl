import { afterEach, describe, expect, it, vi } from "vitest";
import { render, screen, fireEvent, act, waitFor } from "@testing-library/react";
import { fail, fakeApi } from "../../test-api";
import { Updates } from "./Updates";

afterEach(() => vi.useRealTimers());

describe("Updates", () => {
  it("updates, says the panel restarts, and polls until the new version answers", async () => {
    let n = 0;
    fakeApi({
      "GET /api/update": () => (n++ < 2 ? { current: "1.1.0", latest: "1.2.0" } : { current: "1.2.0", latest: "1.2.0" }),
      "POST /api/update": { version: "1.2.0" },
    });
    render(<Updates />);
    await screen.findByText("v1.1.0");
    expect(screen.getByText("v1.2.0 is out.")).toBeTruthy();
    vi.useFakeTimers();
    fireEvent.click(screen.getByRole("button", { name: "Update to v1.2.0" }));
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(screen.getByText("The panel is restarting…")).toBeTruthy();
    await act(async () => { await vi.advanceTimersByTimeAsync(4000); });
    expect(screen.getByText("The panel runs v1.2.0.")).toBeTruthy();
  });
  it("waits while the new version is checked", async () => {
    let n = 0;
    fakeApi({
      "GET /api/update": () => (n++ < 1 ? { current: "1.1.0", latest: "1.2.0" } : n < 4 ? { current: "1.2.0", latest: "1.2.0", checking: true } : { current: "1.2.0", latest: "1.2.0", checking: false }),
      "POST /api/update": { version: "1.2.0" },
    });
    render(<Updates />);
    await screen.findByText("v1.1.0");
    vi.useFakeTimers();
    fireEvent.click(screen.getByRole("button", { name: "Update to v1.2.0" }));
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    await act(async () => { await vi.advanceTimersByTimeAsync(4000); });
    expect(screen.getByText("The panel is restarting…")).toBeTruthy();
    expect(screen.queryByText("The panel runs v1.2.0.")).toBeNull();
    await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
    expect(screen.getByText("The panel runs v1.2.0.")).toBeTruthy();
  });

  it("shows the result when the update goes back, not an older one", async () => {
    const old = { from: "1.1.0", to: "1.2.0", outcome: "rolled_back", reason: "an earlier try", at: 1 };
    const now = { ...old, reason: "no answer in 2 minutes", at: 2 };
    let n = 0;
    fakeApi({
      ...admin,
      "GET /api/update": () => (n++ < 2 ? { current: "1.1.0", latest: "1.2.0", result: old } : { current: "1.1.0", latest: "1.2.0", result: now }),
      "POST /api/update": { version: "1.2.0" },
    });
    render(<Updates />);
    await screen.findByText("The panel went back to v1.1.0: an earlier try.");
    vi.useFakeTimers();
    fireEvent.click(screen.getByRole("button", { name: "Update to v1.2.0" }));
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
    expect(screen.getByText("The panel is restarting…")).toBeTruthy();
    await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
    expect(screen.queryByText("The panel is restarting…")).toBeNull();
    expect(screen.getByText("The panel went back to v1.1.0: no answer in 2 minutes.")).toBeTruthy();
  });

  it("shows why a build cannot update", async () => {
    fakeApi({ "GET /api/update": { current: "dev", error: "This is a development build; it does not update itself." } });
    render(<Updates />);
    await screen.findByText("This is a development build; it does not update itself.");
    expect(screen.queryByRole("button", { name: /Update/ })).toBeNull();
  });

  it("stops when the backup before it fails, and goes on only when asked", async () => {
    let tries = 0;
    const calls = fakeApi({
      "GET /api/update": { current: "1.1.0", latest: "1.2.0" },
      "POST /api/update": () => (tries++ === 0 ? fail(409, "The backup before the update failed: upload to b: 403. Fix it, or update without a backup.") : { version: "1.2.0", backup: "skipped" }),
    });
    render(<Updates />);
    fireEvent.click(await screen.findByRole("button", { name: "Update to v1.2.0" }));
    expect(await screen.findByText(/The backup before the update failed/)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Update without a backup" }));
    expect(calls.filter((c) => c.method === "POST").length).toBe(1);
    fireEvent.click(screen.getByRole("button", { name: "Update with no backup" }));
    expect(await screen.findByText("The panel is restarting…")).toBeTruthy();
    expect(calls.filter((c) => c.method === "POST")[1].body).toEqual({ version: "1.2.0", skip_backup: true });
  });

  it("says when no backup was taken, and holds the button while the backup runs", async () => {
    let answer: (v: unknown) => void = () => {};
    fakeApi({
      "GET /api/update": { current: "1.1.0", latest: "1.2.0" },
      "POST /api/update": () => new Promise((r) => (answer = r)),
    });
    render(<Updates />);
    const btn = await screen.findByRole("button", { name: "Update to v1.2.0" });
    fireEvent.click(btn);
    await screen.findByRole("button", { name: "Backing up and updating…" });
    expect((screen.getByRole("button", { name: "Backing up and updating…" }) as HTMLButtonElement).disabled).toBe(true);
    await act(async () => answer({ version: "1.2.0", backup: "none: no backup storage is set" }));
    expect(await screen.findByText(/No backup was taken: no backup storage is set/)).toBeTruthy();
  });
});

describe("Updates timeout", () => {
  it("gives up after four minutes of restarting", async () => {
    fakeApi({ "GET /api/update": { current: "1.1.0", latest: "1.2.0" }, "POST /api/update": { version: "1.2.0" } });
    render(<Updates />);
    await screen.findByText("v1.1.0");
    vi.useFakeTimers();
    fireEvent.click(screen.getByRole("button", { name: "Update to v1.2.0" }));
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(screen.getByText("The panel is restarting…")).toBeTruthy();
    await act(async () => { await vi.advanceTimersByTimeAsync(180_000); });
    expect(screen.getByText("The panel is restarting…")).toBeTruthy();
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000); });
    expect(screen.getByText("The panel did not come back on 1.2.0. Check the server with yawl status.")).toBeTruthy();
    expect(screen.queryByText("The panel is restarting…")).toBeNull();
  });
});

const admin = { "GET /api/me": { role: "admin" } };
const JOURNAL_HINT = "See journalctl -u yawl-server on the server for the failed run.";

describe("Updates rollback", () => {
  it("says a rolled-back update did not come up, points at the journal, and dismisses it", async () => {
    let dismissed = false;
    const calls = fakeApi({
      ...admin,
      "GET /api/update": () => ({ current: "1.1.0", guard: true, result: dismissed ? undefined : { from: "1.1.0", to: "1.2.0", outcome: "rolled_back", reason: "no answer in 2 minutes", at: 1 } }),
      "DELETE /api/update/result": () => { dismissed = true; return null; },
    });
    render(<Updates />);
    expect(await screen.findByText("The update to v1.2.0 did not come up")).toBeTruthy();
    expect(screen.getByText("The panel went back to v1.1.0: no answer in 2 minutes.")).toBeTruthy();
    expect(screen.getByText("journalctl -u yawl-server").tagName).toBe("CODE");
    expect(screen.getByText("journalctl -u yawl-server").closest("p")?.textContent).toBe(JOURNAL_HINT);
    fireEvent.click(await screen.findByRole("button", { name: "Dismiss" }));
    await waitFor(() => expect(screen.queryByText("The update to v1.2.0 did not come up")).toBeNull());
    expect(calls.some((c) => c.method === "DELETE" && c.url === "/api/update/result")).toBe(true);
  });

  it("says what a blocked result cannot do, and shows nothing for ok", async () => {
    fakeApi({ ...admin, "GET /api/update": { current: "1.1.0", result: { from: "1.0.0", to: "1.2.0", outcome: "blocked", reason: "the data needs v1.1.0 or newer", at: 1 } } });
    render(<Updates />);
    expect(await screen.findByText("It could not go back: the data needs v1.1.0 or newer.")).toBeTruthy();
    expect(screen.getByText("journalctl -u yawl-server").closest("p")?.textContent).toBe(JOURNAL_HINT);
    expect(document.querySelector("details")).toBeNull();
  });

  it("shows nothing for an ok result", async () => {
    fakeApi({ ...admin, "GET /api/update": { current: "1.2.0", result: { from: "1.1.0", to: "1.2.0", outcome: "ok", reason: "", at: 1 } } });
    render(<Updates />);
    await screen.findByText("This is the latest release.");
    expect(screen.queryByRole("button", { name: "Dismiss" })).toBeNull();
    expect(screen.queryByText("journalctl -u yawl-server")).toBeNull();
  });

  it("calls a stopped check not confirmed", async () => {
    fakeApi({ ...admin, "GET /api/update": { current: "1.2.0", result: { from: "1.1.0", to: "1.2.0", outcome: "blocked", reason: "check stopped before it finished", at: 1 } } });
    render(<Updates />);
    expect(await screen.findByText("The update to v1.2.0 was not confirmed")).toBeTruthy();
    expect(screen.getByText("The check stopped before it finished. Check that the panel is working.")).toBeTruthy();
    expect(screen.queryByText("journalctl -u yawl-server")).toBeNull();
  });

  it("notes when there is no automatic rollback", async () => {
    fakeApi({ "GET /api/update": { current: "1.1.0", guard: false } });
    render(<Updates />);
    expect(await screen.findByText("No automatic rollback on this server: systemd did not answer on the system bus.")).toBeTruthy();
  });

  it("goes back after a confirm, then waits for the older version", async () => {
    let n = 0;
    const calls = fakeApi({
      ...admin,
      "GET /api/update": () => (n++ < 2 ? { current: "1.2.0", prev: "1.1.0" } : { current: "1.1.0" }),
      "POST /api/update/rollback": { version: "1.1.0", guard: true },
    });
    render(<Updates />);
    fireEvent.click(await screen.findByRole("button", { name: "Go back to v1.1.0" }));
    expect(screen.getByText("The panel goes back to v1.1.0. Data stays as it is; agents follow within minutes.")).toBeTruthy();
    vi.useFakeTimers();
    fireEvent.click(screen.getByRole("button", { name: "Go back" }));
    await act(async () => { await vi.advanceTimersByTimeAsync(0); });
    expect(screen.getByText("The panel is restarting…")).toBeTruthy();
    await act(async () => { await vi.advanceTimersByTimeAsync(4000); });
    expect(screen.getByText("The panel runs v1.1.0.")).toBeTruthy();
    expect(calls.find((c) => c.method === "POST")!.body).toEqual({});
  });

  it("says Return when the previous version is newer", async () => {
    fakeApi({ ...admin, "GET /api/update": { current: "1.1.0", prev: "1.2.0" } });
    render(<Updates />);
    fireEvent.click(await screen.findByRole("button", { name: "Return to v1.2.0" }));
    expect(screen.getByText("The panel returns to v1.2.0. Data stays as it is; agents follow within minutes.")).toBeTruthy();
  });

  it("disables going back with the reason", async () => {
    fakeApi({ ...admin, "GET /api/update": { current: "1.2.0", prev: "1.1.0", prev_blocked: "Data changed since v1.1.0." } });
    render(<Updates />);
    expect(((await screen.findByRole("button", { name: "Go back to v1.1.0" })) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("Data changed since v1.1.0.").id).toBe((screen.getByRole("button", { name: "Go back to v1.1.0" })).getAttribute("aria-describedby"));
  });

  it("offers going back without a backup when the backup fails", async () => {
    let tries = 0;
    const calls = fakeApi({
      ...admin,
      "GET /api/update": { current: "1.2.0", prev: "1.1.0" },
      "POST /api/update/rollback": () => (tries++ === 0 ? fail(409, "The backup before the update failed: x.") : { version: "1.1.0", guard: true, backup: "skipped" }),
    });
    render(<Updates />);
    fireEvent.click(await screen.findByRole("button", { name: "Go back to v1.1.0" }));
    fireEvent.click(screen.getByRole("button", { name: "Go back" }));
    fireEvent.click(await screen.findByRole("button", { name: "Go back without a backup" }));
    fireEvent.click(screen.getByRole("button", { name: "Go back with no backup" }));
    expect(await screen.findByText("The panel is restarting…")).toBeTruthy();
    expect(calls.filter((c) => c.method === "POST")[1].body).toEqual({ skip_backup: true });
  });

  it("hides going back from people who are not admins", async () => {
    fakeApi({ "GET /api/me": { role: "member" }, "GET /api/update": { current: "1.2.0", prev: "1.1.0" } });
    render(<Updates />);
    await screen.findByText("This is the latest release.");
    expect(screen.queryByRole("button", { name: /Go back/ })).toBeNull();
  });
});
