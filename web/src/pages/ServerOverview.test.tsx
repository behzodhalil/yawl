import { describe, expect, it, vi } from "vitest";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import { fail, fakeApi } from "../test-api";
import { ServerOverview, rate } from "./ServerOverview";
import { Servers } from "./Servers";

const now = Date.now();
const base = { id: "srv_1", name: "hel1", public_ip: "198.51.100.10", agent_version: "1.0.0", last_heartbeat: now, disk_used_pct: 41, offline: false };
const facts = { os_name: "Ubuntu 24.04.1 LTS", os_id: "ubuntu", kernel: "6.8.0-48-generic", cores: 4, booted_at: now - 12 * 86_400_000, mem_total: 8e9, disk_total: 80e9 };
const point = (i: number, net: boolean) => ({ at: now - (3 - i) * 60_000, cpu: 20 + i, mem: 4e9 + i * 1e8, mem_total: 8e9, disk: 32e9, disk_total: 80e9, load: 0.5,
  ...(net ? { net_rx: 1.25e6, net_tx: 2.5e5 } : {}) });
const svc = (name: string, mem: number, mem_limit: number) => ({ project: "acme", env: "production", name, cpu: 12, mem, cpu_limit: 0, mem_limit });

describe("ServerOverview", () => {
  it("shows the machine's facts, its measures now and its services", async () => {
    fakeApi({
      "GET /api/servers": [{ ...base, ...facts }],
      "GET /api/servers/hel1/metrics": { range: "24h", step_s: 60, points: [0, 1, 2].map((i) => point(i, true)),
        services: [svc("api", 470e6, 512e6), svc("web", 200e6, 0)] },
    });
    const { container } = render(<ServerOverview name="hel1" />);
    expect(await screen.findByText("Ubuntu 24.04.1 LTS")).toBeTruthy();
    expect(screen.getByText("6.8.0-48-generic")).toBeTruthy();
    expect(screen.getByText("4 cores")).toBeTruthy();
    expect(screen.getByText("8 GB")).toBeTruthy();
    expect(screen.getByText("12 days ago")).toBeTruthy();
    expect(await screen.findByRole("img", { name: /^CPU now 22%/ })).toBeTruthy();
    expect(screen.getByText("4.2 GB of 8 GB")).toBeTruthy();
    expect(screen.getAllByText("In 10.0 Mbps").length).toBeGreaterThan(0);
    expect(screen.getAllByText("Out 2.0 Mbps").length).toBeGreaterThan(0);
    expect(screen.getByRole("img", { name: /^Network now 10 Mbps/ })).toBeTruthy();
    expect(screen.getByText("470 MB of 512 MB")).toBeTruthy();
    expect(container.querySelectorAll("[role=meter] .from-kumo-danger")).toHaveLength(1);
    expect(screen.queryByText("Not reported")).toBeNull();
  });

  it("lists running services by CPU as links with one decimal and folds stopped containers away", async () => {
    const withCpu = (name: string, cpu: number, mem: number) => ({ ...svc(name, mem, 0), cpu });
    fakeApi({
      "GET /api/servers": [{ ...base, ...facts }],
      "GET /api/servers/hel1/metrics": { range: "24h", step_s: 60, points: [0, 1, 2].map((i) => point(i, true)),
        services: [withCpu("idle", 0.4, 1e6), withCpu("gone", 0, 0), withCpu("busy", 35.26, 2e6), withCpu("old", 0, 0)] },
    });
    const { container } = render(<ServerOverview name="hel1" />);
    expect(await screen.findByText("8.8% of 4 cores")).toBeTruthy();
    expect(screen.getByText("0.1% of 4 cores")).toBeTruthy();
    const rows = within(screen.getByRole("region", { name: "Services" })).getAllByRole("link") as HTMLAnchorElement[];
    expect(rows.map((r) => r.querySelector("b")!.textContent)).toEqual(["busy", "idle", "gone", "old"]);
    expect(rows[0].getAttribute("href")).toBe("/p/acme/production/s/busy");
    const folded = container.querySelector("details")!;
    expect(folded.open).toBe(false);
    expect(folded.querySelector("summary")!.textContent).toBe("2 stopped containers");
    const stopped = folded.querySelectorAll("a");
    expect(stopped).toHaveLength(2);
    expect(stopped[0].textContent).toBe("goneacme/productionStopped");
    expect(folded.querySelector("[role=meter]")).toBeNull();
    expect(rows[0].querySelectorAll("[role=meter]")).toHaveLength(2);
  });

  it("says one stopped container in the singular and keeps the empty line above it", async () => {
    fakeApi({
      "GET /api/servers": [{ ...base, ...facts }],
      "GET /api/servers/hel1/metrics": { range: "24h", step_s: 60, points: [0, 1, 2].map((i) => point(i, true)),
        services: [svc("gone", 0, 0)] },
    });
    const { container } = render(<ServerOverview name="hel1" />);
    expect(await screen.findByText("No service is running here.")).toBeTruthy();
    expect(container.querySelector("summary")!.textContent).toBe("1 stopped container");
  });

  it("an older agent's server says what it did not report and never breaks", async () => {
    fakeApi({
      "GET /api/servers": [base],
      "GET /api/servers/hel1/metrics": { range: "24h", step_s: 60, points: [0, 1, 2].map((i) => point(i, false)) },
    });
    render(<ServerOverview name="hel1" />);
    await screen.findByRole("img", { name: /^CPU now/ });
    expect(screen.getAllByText("Not reported")).toHaveLength(6);
    expect(screen.getByText("No service is running here.")).toBeTruthy();
  });

  it("the list says each server's size when reported", async () => {
    fakeApi({ "GET /api/servers": [{ ...base, ...facts }, { ...base, id: "srv_2", name: "old1" }] });
    render(<Servers />);
    expect(await screen.findByText("4 cores, 8 GB")).toBeTruthy();
    expect(screen.getAllByText(/cores/)).toHaveLength(1);
  });

  it("names a broken private network briefly and keeps the cause on hover", async () => {
    const cause = "the private network is not up: interface yawl0: operation not permitted";
    fakeApi({
      "GET /api/servers": [{ ...base, ...facts, private_ip: "10.73.0.1", network: cause }],
      "GET /api/servers/hel1/metrics": { range: "24h", step_s: 60, points: [], services: [] },
    });
    render(<ServerOverview name="hel1" />);
    expect((await screen.findByText("Private network down")).getAttribute("title")).toBe(cause);
    cleanup();
    fakeApi({
      "GET /api/servers": [{ ...base, ...facts, network: "rejoin to use the private network" }],
      "GET /api/servers/hel1/metrics": { range: "24h", step_s: 60, points: [], services: [] },
    });
    render(<ServerOverview name="hel1" />);
    expect(await screen.findByText("rejoin to use the private network")).toBeTruthy();
  });
  it("says network speed in bits", () => {
    expect(rate(1.25e6)).toBe("10.0 Mbps");
    expect(rate(5000)).toBe("40 kbps");
    expect(rate(2.5e8)).toBe("2.0 Gbps");
  });
  it("asks again after POLL_MS", async () => {
    vi.useFakeTimers({ toFake: ["setInterval", "clearInterval"] });
    try {
      const calls = fakeApi({ "GET /api/servers": [{ ...base, ...facts }], "GET /api/servers/hel1/metrics": { range: "24h", step_s: 60, points: [point(0, true)] } });
      render(<ServerOverview name="hel1" />);
      await screen.findByText("Ubuntu 24.04.1 LTS");
      const n = calls.filter((c) => c.url.startsWith("/api/servers")).length;
      await act(async () => { vi.advanceTimersByTime(5000); });
      expect(calls.filter((c) => c.url.startsWith("/api/servers")).length).toBeGreaterThan(n);
    } finally { cleanup(); vi.useRealTimers(); }
  });

  describe("needs attention", () => {
    const metrics = { range: "24h", step_s: 60, points: [0, 1, 2].map((i) => point(i, true)) };
    const fw = (n: number) => ({ status: { ports: [...Array(n)].map(() => ({ proto: "tcp", port: 1, address: "0.0.0.0", exposure: "everyone" })).concat([{ proto: "tcp", port: 2, address: "127.0.0.1", exposure: "closed" }]) } });
    const show = (s: object, extra: Record<string, unknown> = {}) => {
      const calls = fakeApi({ "GET /api/servers": [{ ...base, ...s }], "GET /api/servers/hel1/metrics": metrics, "GET /api/servers/hel1/os": { Updates: 0, Security: 0 }, ...extra });
      render(<ServerOverview name="hel1" />);
      return calls;
    };

    it("warns early about a filling disk and memory near the top", async () => {
      const full = { range: "24h", step_s: 60, points: [0, 1, 2].map((i) => ({ ...point(i, false), mem: 7.6e9 })) };
      show({ disk_used_pct: 84 }, { "GET /api/servers/hel1/metrics": full });
      const disk = await screen.findByText("Disk 84% used");
      expect(disk.closest("a")?.getAttribute("href")).toBe("/servers/hel1/disk");
      expect(disk.className).not.toContain("text-kumo-danger");
      expect((await screen.findByText("Memory 95% used")).className).toContain("text-kumo-danger");
      expect(within(screen.getByRole("region", { name: "Memory" })).getAllByText("95%")[0].className).toContain("text-kumo-danger");
    });

    it("lists memory from 85% without the alarm colour", async () => {
      show({}, { "GET /api/servers/hel1/metrics": { range: "24h", step_s: 60, points: [{ ...point(0, false), mem: 7.04e9 }] } });
      expect((await screen.findByText("Memory 88% used")).className).not.toContain("text-kumo-danger");
    });

    it("is absent when nothing needs attention", async () => {
      const calls = show({});
      await screen.findByRole("img", { name: /^CPU now/ });
      expect(screen.queryByText("Needs attention")).toBeNull();
      expect(calls.some((c) => c.url.endsWith("/firewall"))).toBe(false);
    });

    it("links the firewall, disk and updates lines to their tabs and counts public ports", async () => {
      show({ firewall_off: true, forecast: { days: 17, gb_per_day: 1.25, growing: true } },
        { "GET /api/servers/hel1/firewall": fw(3), "GET /api/servers/hel1/os": { Updates: 12, Security: 4 } });
      const link = async (text: string) => (await screen.findByText(text)).closest("a")?.getAttribute("href");
      expect(await link("Firewall off, 3 public ports open")).toBe("/servers/hel1/firewall");
      expect(await link("Disk 41% used, full in about 17 days")).toBe("/servers/hel1/disk");
      expect(await link("12 updates waiting, 4 security")).toBe("/servers/hel1/os");
    });

    it("links a restart line to the updates tab after the updates line and lists up to three packages", async () => {
      show({}, { "GET /api/servers/hel1/os": { Updates: 2, Security: 0, Reboot: true, RebootPkgs: ["linux-image-6.8", "linux-headers-6.8", "systemd", "libc6", "dbus"] } });
      const a = (await screen.findByText("Reboot required to finish an update (linux-image-6.8, linux-headers-6.8, systemd +2 more)")).closest("a");
      expect(a?.getAttribute("href")).toBe("/servers/hel1/os");
      expect(a?.className).not.toContain("text-kumo-danger");
      const items = screen.getAllByRole("listitem").map((li) => li.textContent);
      expect(items.findIndex((t) => /updates waiting/.test(t ?? ""))).toBeLessThan(items.findIndex((t) => /^Reboot required/.test(t ?? "")));
    });

    it("says a restart is needed without packages when none are named", async () => {
      show({}, { "GET /api/servers/hel1/os": { Updates: 0, Security: 0, Reboot: true } });
      expect(await screen.findByText("Reboot required to finish an update")).toBeTruthy();
    });

    it("shows one restart line when the heartbeat also flags it", async () => {
      show({ reboot_required: true }, { "GET /api/servers/hel1/os": { Updates: 0, Security: 0, Reboot: true } });
      await screen.findByText("Reboot required to finish an update");
      expect(screen.getAllByText(/Reboot required/)).toHaveLength(1);
    });

    it("shows no restart line when none is needed or the os request fails", async () => {
      show({ firewall_off: true }, { "GET /api/servers/hel1/os": { Updates: 0, Security: 0, Reboot: false, RebootPkgs: ["systemd"] } });
      await screen.findByText("Firewall off");
      expect(screen.queryByText(/Reboot required/)).toBeNull();
    });

    it.each([[1, "1 public port open", "1 update waiting", "about 1 day$"], [2, "2 public ports open", "2 updates waiting", "about 2 days$"]])("counts %i in the right form", async (n, ports, updates, days) => {
      show({ firewall_off: true, forecast: { days: n, gb_per_day: 1, growing: true } }, { "GET /api/servers/hel1/firewall": fw(n), "GET /api/servers/hel1/os": { Updates: n, Security: 0 } });
      expect(await screen.findByText(new RegExp(`${ports}$`))).toBeTruthy();
      expect(await screen.findByText(new RegExp(days))).toBeTruthy();
      expect(await screen.findByText(`${updates}`)).toBeTruthy();
    });

    it("says only firewall off when no port is public", async () => {
      show({ firewall_off: true }, { "GET /api/servers/hel1/firewall": fw(0) });
      const a = (await screen.findByText("Firewall off")).closest("a");
      expect(a?.getAttribute("href")).toBe("/servers/hel1/firewall");
      expect(a?.className).not.toContain("text-kumo-danger");
      expect(screen.queryByText(/public/)).toBeNull();
    });

    it("colours the urgent lines like the server list does", async () => {
      show({ firewall_off: true, forecast: { days: 5, gb_per_day: 3, growing: true } }, { "GET /api/servers/hel1/firewall": fw(1) });
      expect((await screen.findByText("Disk 41% used, full in about 5 days")).className).toContain("text-kumo-danger");
      expect((await screen.findByText("Firewall off, 1 public port open")).className).not.toContain("text-kumo-danger");
    });

    it("drops the details it cannot load", async () => {
      show({ firewall_off: true }, { "GET /api/servers/hel1/firewall": fail(500, "agent offline"), "GET /api/servers/hel1/os": fail(500, "agent offline") });
      expect(await screen.findByText("Firewall off")).toBeTruthy();
      expect(screen.queryByText(/waiting/)).toBeNull();
      expect(screen.queryByText(/Reboot required/)).toBeNull();
    });

    it("says only offline for an offline server and asks the agent nothing", async () => {
      const calls = show({ offline: true, firewall_off: true });
      expect((await screen.findByText(/^Offline, last seen/)).className).toBe("text-kumo-danger");
      expect(calls.some((c) => c.url.endsWith("/firewall") || c.url.endsWith("/os"))).toBe(false);
    });

    it("leaves the server list chips as they were", async () => {
      fakeApi({ "GET /api/servers": [{ ...base, firewall_off: true, forecast: { days: 17, gb_per_day: 1.25, growing: true } }] });
      render(<Servers />);
      expect(await screen.findByText("Firewall off")).toBeTruthy();
      expect(screen.getByText("Disk 41% used, full in about 17 days")).toBeTruthy();
    });
  });
});
