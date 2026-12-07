# SmartDisk download counter

A Cloudflare Worker in front of both release buckets. It hands every request to the bucket
unchanged and counts downloads and update checks per day in D1.

Copyright (c) 2026 HostAtlas Technologies LLC. Licensed under the
[Apache License, Version 2.0](../LICENSE).

| Domain | Bucket | Contents |
|---|---|---|
| `releases.smartdisk.io` | `smartdisk-releases` | Engine/CLI binaries, `install.sh`, `version.json` |
| `download.smartdisk.io` | `smartdisk-app-releases` | Mac app DMG, `version.json`, `appcast.xml` |

## What is counted

| `product` | `kind` | Paths |
|---|---|---|
| `cli` | `download` | `/<version>/smartdisk-<os>-<arch>`, `/latest/smartdisk-<os>-<arch>` |
| `cli` | `install-script` | `/install.sh` |
| `cli` | `check` | `/version.json` (`smartdisk update`) |
| `app` | `download` | `/<version>/SmartDisk-<version>.dmg`, `/latest/SmartDisk.dmg` |
| `app` | `check` | `/version.json`, `/appcast.xml` (the app's updater) |

Only complete `GET` downloads count: status 200, or 206 for a range starting at byte 0. Resumed
chunks, `HEAD`, 304 and errors do not. Checksums and signatures are not counted.

Each row of the `downloads` table is one day (UTC) and one combination of `file`, `version`,
`platform`, `client`, `client_version` and `country`, with its `count`:

- `client`: `cli` (`smartdisk/…`), `app` (Sparkle), `script` (curl, wget), `browser`, `other`
- `client_version`: the version of the smartdisk or app that asked, read from its user agent
  (`''` for browsers and curl)
- `country`: Cloudflare's two-letter code for the request (`XX` if unknown)

No IP address and no user agent string is stored. Counting runs after the response is sent; if it
fails, or the Worker throws, the bucket still answers (`passThroughOnException`).

## Queries

```bash
# downloads per product and version
npx wrangler d1 execute smartdisk-downloads --remote --command \
  "SELECT product, version, SUM(count) AS n FROM downloads WHERE kind = 'download' GROUP BY 1, 2 ORDER BY 1, 2"

# per country, last 30 days
npx wrangler d1 execute smartdisk-downloads --remote --command \
  "SELECT product, country, SUM(count) AS n FROM downloads WHERE kind = 'download' AND day >= date('now', '-30 days') GROUP BY 1, 2 ORDER BY n DESC"

# which versions are in use (update checks by the version that asked)
npx wrangler d1 execute smartdisk-downloads --remote --command \
  "SELECT product, client_version, SUM(count) AS n FROM downloads WHERE kind = 'check' AND client_version != '' AND day >= date('now', '-7 days') GROUP BY 1, 2 ORDER BY 1, 2"
```

## Develop and deploy

```bash
npm ci
npm run check   # types
npm test        # runs in workerd with a local D1
npx wrangler d1 migrations apply smartdisk-downloads --remote
npx wrangler deploy
```
