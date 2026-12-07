// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0

import { createExecutionContext, waitOnExecutionContext } from "cloudflare:test";
import { env } from "cloudflare:workers";
import { beforeEach, describe, expect, it } from "vitest";
import { classify, client, clientVersion, counts, handle } from "../src/index";

describe("classify", () => {
  it.each([
    ["releases.smartdisk.io", "/v0.6.0/smartdisk-darwin-arm64", { product: "cli", kind: "download", version: "v0.6.0", platform: "darwin/arm64" }],
    ["releases.smartdisk.io", "/latest/smartdisk-linux-amd64", { product: "cli", kind: "download", version: "latest", platform: "linux/amd64" }],
    ["releases.smartdisk.io", "/install.sh", { product: "cli", kind: "install-script", version: "", platform: "" }],
    ["releases.smartdisk.io", "/version.json", { product: "cli", kind: "check" }],
    ["download.smartdisk.io", "/0.1.0/SmartDisk-0.1.0.dmg", { product: "app", kind: "download", version: "0.1.0", platform: "macos" }],
    ["download.smartdisk.io", "/latest/SmartDisk.dmg", { product: "app", kind: "download", version: "latest" }],
    ["download.smartdisk.io", "/appcast.xml", { product: "app", kind: "check" }],
    ["download.smartdisk.io", "/version.json", { product: "app", kind: "check" }],
  ])("%s%s", (host, path, want) => {
    expect(classify(host, path)).toMatchObject(want);
  });

  it.each([
    ["releases.smartdisk.io", "/v0.6.0/checksums.txt"],
    ["releases.smartdisk.io", "/v0.6.0/checksums.txt.sig"],
    ["releases.smartdisk.io", "/v0.6.0/smartdisk-windows-amd64"],
    ["download.smartdisk.io", "/0.1.0/SHA256SUMS"],
    ["download.smartdisk.io", "/0.1.0/SmartDisk-0.2.0.dmg"],
    ["smartdisk.cloud", "/version.json"],
  ])("ignores %s%s", (host, path) => {
    expect(classify(host, path)).toBeNull();
  });
});

describe("client", () => {
  it.each([
    ["smartdisk/v0.6.0", "cli", "v0.6.0"],
    ["smartdisk/v0.6.0-3-gabc1234-dirty", "cli", "v0.6.0-3-gabc1234-dirty"],
    ["SmartDisk/0.1.0 Sparkle/2.8.0", "app", "0.1.0"],
    ["curl/8.7.1", "script", ""],
    ["Wget/1.21.4", "script", ""],
    ["Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15", "browser", ""],
    ["Go-http-client/2.0", "other", ""],
    [null, "other", ""],
  ])("%s", (ua, kind, version) => {
    expect(client(ua)).toBe(kind);
    expect(clientVersion(ua)).toBe(version);
  });
});

describe("counts", () => {
  const get = (range?: string) => new Request("https://x/", { headers: range ? { Range: range } : {} });
  it("counts complete downloads only", () => {
    expect(counts(get(), new Response("", { status: 200 }))).toBe(true);
    expect(counts(get("bytes=0-"), new Response("", { status: 206 }))).toBe(true);
    expect(counts(get("bytes=1000-"), new Response("", { status: 206 }))).toBe(false);
    expect(counts(get(), new Response(null, { status: 304 }))).toBe(false);
    expect(counts(get(), new Response("", { status: 404 }))).toBe(false);
    expect(counts(new Request("https://x/", { method: "HEAD" }), new Response("", { status: 200 }))).toBe(false);
  });
});

describe("handle", () => {
  beforeEach(async () => {
    await env.DB.exec("DELETE FROM downloads");
  });

  async function hit(url: string, ua: string, status = 200, country = "DE", origin?: string) {
    const req = new Request(url, { headers: { "User-Agent": ua, ...(origin ? { Origin: origin } : {}) } });
    Object.defineProperty(req, "cf", { value: { country } });
    const ctx = createExecutionContext();
    const res = await handle(req, env, ctx, async () => new Response("body", { status }));
    await waitOnExecutionContext(ctx);
    return res;
  }

  it("passes the bucket's response through and counts per day", async () => {
    const res = await hit("https://releases.smartdisk.io/v0.6.0/smartdisk-linux-arm64", "smartdisk/v0.5.0");
    expect(await res.text()).toBe("body");
    await hit("https://releases.smartdisk.io/v0.6.0/smartdisk-linux-arm64", "smartdisk/v0.5.0");
    await hit("https://releases.smartdisk.io/v0.6.0/smartdisk-linux-arm64", "curl/8.7.1", 200, "US");
    await hit("https://download.smartdisk.io/0.1.0/SmartDisk-0.1.0.dmg", "Mozilla/5.0", 200, "AT");
    await hit("https://download.smartdisk.io/0.1.0/SmartDisk-0.1.0.dmg", "Mozilla/5.0", 404, "AT");
    await hit("https://releases.smartdisk.io/v0.6.0/checksums.txt", "smartdisk/v0.5.0");

    const { results } = await env.DB.prepare(
      "SELECT product, kind, version, platform, client, client_version, country, count FROM downloads ORDER BY product, client",
    ).all();
    const day = new Date().toISOString().slice(0, 10);
    expect(results).toEqual([
      { product: "app", kind: "download", version: "0.1.0", platform: "macos", client: "browser", client_version: "", country: "AT", count: 1 },
      { product: "cli", kind: "download", version: "v0.6.0", platform: "linux/arm64", client: "cli", client_version: "v0.5.0", country: "DE", count: 2 },
      { product: "cli", kind: "download", version: "v0.6.0", platform: "linux/arm64", client: "script", client_version: "", country: "US", count: 1 },
    ]);
    const days = await env.DB.prepare("SELECT DISTINCT day FROM downloads").all();
    expect(days.results).toEqual([{ day }]);
  });

  it("lets web pages read version.json without counting it as a check", async () => {
    const page = await hit("https://releases.smartdisk.io/version.json", "Mozilla/5.0", 200, "DE", "https://smartdisk.io");
    expect(page.headers.get("Access-Control-Allow-Origin")).toBe("*");
    expect(await page.text()).toBe("body");
    const app = await hit("https://download.smartdisk.io/version.json", "SmartDisk/0.2.1 Sparkle/2.10.1");
    expect(app.headers.get("Access-Control-Allow-Origin")).toBe("*");
    const other = await hit("https://download.smartdisk.io/appcast.xml", "Mozilla/5.0", 200, "DE", "https://smartdisk.io");
    expect(other.headers.get("Access-Control-Allow-Origin")).toBeNull();
    const dmg = await hit("https://download.smartdisk.io/latest/SmartDisk.dmg", "Mozilla/5.0", 200, "DE", "https://smartdisk.io");
    expect(dmg.headers.get("Access-Control-Allow-Origin")).toBeNull();

    const { results } = await env.DB.prepare("SELECT kind, file, client FROM downloads ORDER BY file").all();
    expect(results).toEqual([
      { kind: "download", file: "latest/SmartDisk.dmg", client: "browser" },
      { kind: "check", file: "version.json", client: "app" },
    ]);
  });

  it("still answers when counting fails", async () => {
    await env.DB.exec("DROP TABLE downloads");
    try {
      const res = await hit("https://releases.smartdisk.io/install.sh", "curl/8.7.1");
      expect(res.status).toBe(200);
    } finally {
      await env.DB.exec(
        "CREATE TABLE downloads (day TEXT NOT NULL, product TEXT NOT NULL, kind TEXT NOT NULL, file TEXT NOT NULL, version TEXT NOT NULL, platform TEXT NOT NULL, client TEXT NOT NULL, client_version TEXT NOT NULL, country TEXT NOT NULL, count INTEGER NOT NULL, PRIMARY KEY (day, product, kind, file, version, platform, client, client_version, country))",
      );
    }
  });
});
