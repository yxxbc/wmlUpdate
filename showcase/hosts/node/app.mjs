#!/usr/bin/env node
// Minimal Node.js host used by the WML Showcase.

import { WmlUpdateError, runUpdate } from "../../../ecosystem/node/wml-update.mjs";

function arg(name) {
  const index = process.argv.indexOf(name);
  return index >= 0 ? process.argv[index + 1] : undefined;
}

const config = arg("--config");
const currentVersion = arg("--current-version");
if (!config || !currentVersion) {
  console.error("usage: showcase-node --config updater.json --current-version 1.0.0");
  process.exit(2);
}
const binary = process.env.WML_UPDATE_BIN || "wml-update";

try {
  const check = await runUpdate({ binary, config, command: "check", currentVersion });
  const result = check.result ?? {};
  console.log(
    `check: ${result.current_version} -> ${result.latest_version} (${result.status})`,
  );
  if (result.status !== "update_available") {
    console.log("up to date");
    process.exit(0);
  }
  const update = await runUpdate({ binary, config, command: "update", currentVersion });
  const updated = update.result ?? {};
  console.log(
    `apply: ${updated.previous_version} -> ${updated.current_version} (${updated.status})`,
  );
  console.log(`installed: ${updated.current_version}`);
} catch (err) {
  if (err instanceof WmlUpdateError) {
    console.error(`error [${err.code}]: ${err.message}`);
    process.exit(1);
  }
  throw err;
}
