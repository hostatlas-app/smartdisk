// Copyright 2026 HostAtlas Technologies LLC
// SPDX-License-Identifier: Apache-2.0
//
// Worker tests run inside workerd with local D1, R2 and rate-limit bindings
// (no Cloudflare account needed). D1 migrations are applied per test file.

import path from "node:path";
import { cloudflareTest, readD1Migrations } from "@cloudflare/vitest-plugin";
import { defineConfig } from "vitest/config";

export default defineConfig(async () => {
  const migrations = await readD1Migrations(path.join(import.meta.dirname, "migrations"));
  return {
    plugins: [
      cloudflareTest({
        wrangler: { configPath: "./wrangler.jsonc" },
        miniflare: { bindings: { TEST_MIGRATIONS: migrations } },
      }),
    ],
    test: { setupFiles: ["./test/apply-migrations.ts"] },
  };
});
