// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0
//
// Download counter in front of the two release buckets:
//   releases.smartdisk.io  engine/CLI (smartdisk-releases)
//   download.smartdisk.io  Mac app   (smartdisk-app-releases)
//
// Every request goes through to the bucket unchanged; downloads and update
// checks are counted per day in D1. No IP address, no user agent string and
// nothing else that identifies a person is stored – only the day, what was
// fetched (file, version, platform), the kind and version of the client and
// the country.
//
// version.json may be read by any web page (CORS), so smartdisk.io can show
// the current versions; a request from a page (it carries an Origin header,
// which the CLI and Sparkle never send) is not an update check and is not
// counted.

export type Client = "cli" | "script" | "app" | "browser" | "other";

export interface Hit {
  product: "cli" | "app";
  kind: "download" | "install-script" | "check";
  file: string;
  version: string; // "latest" for the latest/ aliases, "" for checks and the install script
  platform: string; // "darwin/arm64", "macos" or ""
}

const CLI_BINARY = /^\/(v\d+\.\d+\.\d+[^/]*|latest)\/smartdisk-(darwin|linux)-(amd64|arm64)$/;
const APP_DMG = /^\/(\d+\.\d+\.\d+)\/SmartDisk-\1\.dmg$/;

// classify says what a path is worth counting as; null for everything else
// (checksums, signatures, unknown paths).
export function classify(host: string, path: string): Hit | null {
  if (host === "releases.smartdisk.io") {
    const m = CLI_BINARY.exec(path);
    if (m) return { product: "cli", kind: "download", file: path.slice(1), version: m[1], platform: `${m[2]}/${m[3]}` };
    if (path === "/install.sh") return { product: "cli", kind: "install-script", file: "install.sh", version: "", platform: "" };
    if (path === "/version.json") return { product: "cli", kind: "check", file: "version.json", version: "", platform: "" };
    return null;
  }
  if (host === "download.smartdisk.io") {
    const m = APP_DMG.exec(path);
    if (m) return { product: "app", kind: "download", file: path.slice(1), version: m[1], platform: "macos" };
    if (path === "/latest/SmartDisk.dmg") return { product: "app", kind: "download", file: "latest/SmartDisk.dmg", version: "latest", platform: "macos" };
    if (path === "/version.json" || path === "/appcast.xml") return { product: "app", kind: "check", file: path.slice(1), version: "", platform: "" };
    return null;
  }
  return null;
}

// client sorts the user agent into a few kinds; the string itself is not kept.
export function client(ua: string | null): Client {
  const u = (ua ?? "").toLowerCase();
  if (u.includes("sparkle/")) return "app"; // the app's updater: "SmartDisk/0.1.0 Sparkle/2.8"
  if (u.startsWith("smartdisk/")) return "cli"; // `smartdisk update`
  if (u.startsWith("curl/") || u.startsWith("wget/")) return "script"; // install.sh, scripts
  if (u.includes("mozilla/")) return "browser";
  return "other";
}

// clientVersion is the version of the program asking: "v0.5.0" from
// "smartdisk/v0.5.0", "0.1.0" from Sparkle's "SmartDisk/0.1.0 Sparkle/2.8".
// Browsers and curl give "".
export function clientVersion(ua: string | null): string {
  return /^smartdisk\/(v?\d+\.\d+\.\d+[\w.+-]*)/i.exec(ua ?? "")?.[1] ?? "";
}

// counts: only a complete download, not every chunk of a resumed or
// parallel download.
export function counts(req: Request, res: Response): boolean {
  if (req.method !== "GET") return false;
  if (res.status === 200) return true;
  if (res.status !== 206) return false;
  return /^bytes=0-/.test(req.headers.get("Range") ?? "");
}

export async function record(db: D1Database, hit: Hit, who: Client, from: string, country: string, day: string): Promise<void> {
  await db
    .prepare(
      `INSERT INTO downloads (day, product, kind, file, version, platform, client, client_version, country, count)
       VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, 1)
       ON CONFLICT (day, product, kind, file, version, platform, client, client_version, country)
       DO UPDATE SET count = count + 1`,
    )
    .bind(day, hit.product, hit.kind, hit.file, hit.version, hit.platform, who, from, country)
    .run();
}

// readable: the files any web page may read – the version, nothing else.
export function readable(path: string): boolean {
  return path === "/version.json";
}

export async function handle(
  req: Request,
  env: Env,
  ctx: ExecutionContext,
  origin: (r: Request) => Promise<Response> = (r) => fetch(r),
): Promise<Response> {
  let res = await origin(req);
  const url = new URL(req.url);
  const fromPage = req.headers.has("Origin");
  if (readable(url.pathname)) {
    res = new Response(res.body, res);
    res.headers.set("Access-Control-Allow-Origin", "*");
  }
  const hit = classify(url.hostname, url.pathname);
  if (hit && counts(req, res) && !(fromPage && hit.kind === "check")) {
    const country = String((req.cf as { country?: string } | undefined)?.country ?? "XX");
    const day = new Date().toISOString().slice(0, 10);
    // Counting never holds up or breaks a download.
    const ua = req.headers.get("User-Agent");
    ctx.waitUntil(record(env.DB, hit, client(ua), clientVersion(ua), country, day).catch((e) => console.error("count failed", e)));
  }
  return res;
}

export default {
  fetch(req, env, ctx) {
    ctx.passThroughOnException(); // if the Worker fails, the bucket answers on its own
    return handle(req, env, ctx);
  },
} satisfies ExportedHandler<Env>;
