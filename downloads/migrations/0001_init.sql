-- Copyright 2026 HostAtlas Technologies LLC
-- SPDX-License-Identifier: Apache-2.0
--
-- Downloads and update checks per day. No IP addresses, no user agents:
-- `client` is one of cli, script, app, browser, other; `country` is the
-- two-letter code Cloudflare derives from the request (XX if unknown).
CREATE TABLE downloads (
  day      TEXT    NOT NULL, -- YYYY-MM-DD (UTC)
  product  TEXT    NOT NULL, -- cli | app
  kind     TEXT    NOT NULL, -- download | install-script | check
  file     TEXT    NOT NULL, -- path in the bucket
  version  TEXT    NOT NULL, -- v0.6.0, 0.1.0, latest or ''
  platform TEXT    NOT NULL, -- darwin/arm64, linux/amd64, macos or ''
  client   TEXT    NOT NULL,
  client_version TEXT NOT NULL, -- version of the asking smartdisk or app ('' for browsers, curl)
  country  TEXT    NOT NULL,
  count    INTEGER NOT NULL,
  PRIMARY KEY (day, product, kind, file, version, platform, client, client_version, country)
);

CREATE INDEX downloads_product_day ON downloads (product, kind, day);
