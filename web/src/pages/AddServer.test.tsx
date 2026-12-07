import { describe, expect, it } from "vitest";
import { waitFor } from "@testing-library/react";
import { render, screen, fireEvent } from "@testing-library/react";
import { fakeApi } from "../test-api";
import { SessionContext } from "../session";
import { fail } from "../test-api";
import { AddServer } from "./AddServer";

const managedPage = () => render(<SessionContext.Provider value={{ claimed: true, managed: true }}><AddServer /></SessionContext.Provider>);
const servers = (n: number) => Array.from({ length: n }, (_, i) => ({ id: String(i), offline: false }));
const standing = { deploys: true, card_url: "https://cloud.test/billing", included_servers: 3, extra_server: "$2 a month" };

describe("AddServer", () => {
  it("makes the command on request and shows it with copy", async () => {
    const calls = fakeApi({ "POST /api/join-token": { command: "yawl agent join https://panel.acme.uz TOKEN" }, "GET /api/hetzner": { connected: false } });
    render(<AddServer />);
    expect(calls.filter((c) => c.method === "POST")).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: "Make the join command" }));
    await screen.findByText((_, el) => el?.tagName === "CODE" && el.textContent === "yawl agent join https://panel.acme.uz TOKEN");
    expect(screen.getByText("Good for one hour and one use.")).toBeTruthy();
    expect(await screen.findAllByRole("button", { name: /Copy/ }, { timeout: 5000 })).toHaveLength(1);
  });

  it("connects Hetzner, then makes a server there", async () => {
    let connected = false;
    const calls = fakeApi({
      "GET /api/hetzner": () => connected
        ? { connected: true, locations: [{ name: "hel1", city: "Helsinki" }], types: [{ name: "cx22", cores: 2, memory: 4, disk: 40, prices: { hel1: "4.51" } }],
            made: [{ name: "old1", ip: "203.0.113.9", at: 1, late: true }] }
        : { connected: false },
      "PUT /api/settings/hetzner": () => { connected = true; return null; },
      "POST /api/hetzner/servers": { id: 42, ip: "203.0.113.5" },
    });
    render(<AddServer />);
    fireEvent.change(await screen.findByLabelText("Hetzner API token"), { target: { value: "hz-tok" } });
    fireEvent.click(screen.getByRole("button", { name: "Connect Hetzner" }));
    fireEvent.change(await screen.findByLabelText("Name"), { target: { value: "fsn2" } });
    expect(screen.getByText("cx22: 2 cores, 4 GB, 40 GB disk, 4.51 € a month")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Create the server" }));
    await screen.findByText("fsn2 is being made at 203.0.113.5. It installs Yawl and joins in a few minutes, then appears in Servers.");
    expect(screen.getByText("old1 (203.0.113.9) did not join in 15 minutes. Read /var/log/cloud-init-output.log on it, or delete it in the Hetzner console.")).toBeTruthy();
    expect(calls.find((c) => c.method === "POST" && c.url === "/api/hetzner/servers")?.body).toEqual({ name: "fsn2", type: "cx22", location: "hel1" });
  });

  it("two quick clicks on Make the join command send one request", async () => {
    const calls = fakeApi({ "POST /api/join-token": { command: "yawl agent join X" }, "GET /api/hetzner": { connected: false } });
    render(<AddServer />);
    const b = screen.getByRole("button", { name: "Make the join command" });
    fireEvent.click(b);
    fireEvent.click(b);
    await screen.findByText((_, el) => el?.tagName === "CODE" && el.textContent === "yawl agent join X");
    await waitFor(() => expect(calls.filter((c) => c.method === "POST")).toHaveLength(1));
  });

  it("tells an active panel what a server after the included ones costs", async () => {
    fakeApi({ "GET /api/billing": { ...standing, state: "active" }, "GET /api/servers": servers(3) });
    managedPage();
    await screen.findByText("Each server after 3 adds $2 a month to your Yawl Cloud bill.");
  });

  it("asks a trialing panel at its cap for a card", async () => {
    fakeApi({ "GET /api/billing": { ...standing, state: "trialing" }, "GET /api/servers": servers(3) });
    managedPage();
    await screen.findByText("Your plan includes 3 servers. Add a card to join more.");
    expect(screen.getByRole("link", { name: "Add a card" }).getAttribute("href")).toBe("https://cloud.test/billing");
  });

  it("says nothing below the included count or without billing", async () => {
    fakeApi({ "GET /api/billing": { ...standing, state: "active" }, "GET /api/servers": servers(2) });
    managedPage();
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByText(/Yawl Cloud bill|Add a card/)).toBeNull();
    fakeApi({ "GET /api/billing": () => fail(404, "no billing"), "GET /api/servers": servers(3) });
    managedPage();
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByText(/Yawl Cloud bill|Add a card/)).toBeNull();
  });
});
