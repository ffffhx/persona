#!/usr/bin/env node
/**
 * Sync or verify web_bundle.files SHA-256 digests and byte lengths in
 * extensions/ttftwatch/persona-extension.json against web/privileged/dashboard/.
 *
 * Usage:
 *   node extensions/ttftwatch/scripts/sync-manifest.mjs          # update manifest
 *   node extensions/ttftwatch/scripts/sync-manifest.mjs --check  # verify only
 */
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const extRoot = path.resolve(here, "..");
const manifestPath = path.join(extRoot, "persona-extension.json");
const bundleDir = path.join(extRoot, "web", "privileged", "dashboard");

const checkOnly = process.argv.includes("--check");

const manifest = JSON.parse(fs.readFileSync(manifestPath, "utf8"));
const dashboardUi = (manifest.contributes?.ui || []).find((u) => u.id === "dashboard");
if (!dashboardUi?.web_bundle) {
  console.error("Missing dashboard web_bundle in persona-extension.json");
  process.exit(1);
}

const diskFiles = fs
  .readdirSync(bundleDir)
  .filter((name) => fs.statSync(path.join(bundleDir, name)).isFile())
  .sort()
  .map((name) => {
    const buf = fs.readFileSync(path.join(bundleDir, name));
    return {
      path: name,
      sha256: crypto.createHash("sha256").update(buf).digest("hex"),
      bytes: buf.length,
    };
  });

const current = JSON.stringify(dashboardUi.web_bundle.files);
const expected = JSON.stringify(diskFiles);

if (checkOnly) {
  if (current !== expected) {
    console.error("ttftwatch web_bundle.files out of sync with disk.");
    console.error("Manifest:", current);
    console.error("Disk:    ", expected);
    process.exit(1);
  }
  console.log(`ttftwatch web_bundle manifest ok (${diskFiles.length} files, ${diskFiles.reduce((a, f) => a + f.bytes, 0)} bytes)`);
  process.exit(0);
}

dashboardUi.web_bundle.files = diskFiles;
fs.writeFileSync(manifestPath, JSON.stringify(manifest, null, 2) + "\n", "utf8");
console.log(`Updated ${manifestPath} (${diskFiles.length} files)`);
