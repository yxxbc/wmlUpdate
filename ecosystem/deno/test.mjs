// Conformance tests for the Deno adapter. Run with:
//   deno run --allow-run --allow-read --allow-write --allow-env --allow-net \
//     ecosystem/deno/test.mjs

import { ApiServer, WmlUpdateError, runUpdate } from "./wml_update.mjs";

const binary = Deno.env.get("WML_UPDATE_BIN");
if (!binary) {
  throw new Error("set WML_UPDATE_BIN to a wml-update binary");
}

const ARTIFACT = new TextEncoder().encode("file 2.0.0\n");
const GOOD_SHA = "6d2bcdb2a56f5820bb4896390879a27a0e4b0f0cab9d3a0ee1d2a7bb715689d7";
const ZERO_SHA = "0".repeat(64);

function assert(condition, message) {
  if (!condition) throw new Error(message);
}

function platformNames() {
  const osName = Deno.build.os === "darwin" ? "darwin" : Deno.build.os === "windows" ? "windows" : "linux";
  const arch = Deno.build.arch === "aarch64" ? "arm64" : "amd64";
  return { osName, arch };
}

function manifest(sha) {
  const { osName, arch } = platformNames();
  return JSON.stringify({
    schema_version: 1,
    app_id: "com.wml.deno.test",
    channel: "stable",
    version: "2.0.0",
    notes: "deno fixture",
    assets: [
      {
        name: "app-2.0.0.bin",
        os: osName,
        arch,
        url: "app-2.0.0.bin",
        sha256: sha,
        size: ARTIFACT.length,
        format: "raw",
      },
    ],
  });
}

async function createFeed(sha) {
  const manifestBody = manifest(sha);
  const requests = [];
  let closed = false;
  let port = 0;
  let resolvePort;
  const portReady = new Promise((resolve) => {
    resolvePort = resolve;
  });
  const server = Deno.serve(
    {
      hostname: "127.0.0.1",
      port: 0,
      onListen(info) {
        port = info.port;
        resolvePort(port);
      },
    },
    (req) => {
      const path = new URL(req.url).pathname;
      requests.push(path);
      if (path === "/manifest.json") {
        return new Response(manifestBody, { headers: { "Content-Type": "application/json" } });
      }
      if (path === "/app-2.0.0.bin") {
        return new Response(ARTIFACT, { headers: { "Content-Type": "application/octet-stream" } });
      }
      return new Response("not found", { status: 404 });
    },
  );
  await portReady;
  const root = await Deno.makeTempDir({ prefix: "wml-deno-" });
  const target = `${root}/app.bin`;
  const stateDir = `${root}/state`;
  await Deno.writeTextFile(target, "file 1.0.0\n");
  const { osName, arch } = platformNames();
  const configPath = `${root}/updater.json`;
  await Deno.writeTextFile(
    configPath,
    JSON.stringify(
      {
        schema_version: 1,
        app_id: "com.wml.deno.test",
        channel: "stable",
        current_version: "1.0.0",
        source: { type: "static", manifest_url: `http://127.0.0.1:${port}/manifest.json` },
        asset_rules: [{ os: osName, arch, match: "app-*.bin", format: "raw" }],
        install: { type: "file", path: target, keep_backups: 1 },
        state_dir: stateDir,
        download: { timeout: "20s", retries: 1, stall_timeout: "4s" },
      },
      null,
      2,
    ),
  );
  return {
    configPath,
    target,
    requests,
    async close() {
      if (closed) return;
      closed = true;
      await server.shutdown();
      await Deno.remove(root, { recursive: true });
    },
  };
}

async function testNdjsonCheckUpdateRecheck() {
  const feed = await createFeed(GOOD_SHA);
  try {
    const events = [];
    const check = await runUpdate({
      binary,
      config: feed.configPath,
      command: "check",
      currentVersion: "1.0.0",
      onEvent: (event) => events.push(event),
    });
    assert(check.result?.status === "update_available", `check status=${check.result?.status}`);
    assert(check.result?.latest_version === "2.0.0", "latest version mismatch");
    assert(events.some((event) => event.type === "result"), "missing result event");

    const update = await runUpdate({
      binary,
      config: feed.configPath,
      command: "update",
      currentVersion: "1.0.0",
    });
    assert(update.result?.status === "updated", `update status=${update.result?.status}`);
    assert((await Deno.readTextFile(feed.target)) === "file 2.0.0\n", "installed content mismatch");
    assert(feed.requests.includes("/app-2.0.0.bin"), "artifact was not downloaded");

    const again = await runUpdate({
      binary,
      config: feed.configPath,
      command: "check",
      currentVersion: "2.0.0",
    });
    assert(again.result?.status === "up_to_date", `recheck status=${again.result?.status}`);
  } finally {
    await feed.close();
  }
}

async function testIntegrityErrorIsTyped() {
  const feed = await createFeed(ZERO_SHA);
  try {
    let error = null;
    try {
      await runUpdate({
        binary,
        config: feed.configPath,
        command: "update",
        currentVersion: "1.0.0",
      });
    } catch (err) {
      error = err;
    }
    assert(error instanceof WmlUpdateError, "expected WmlUpdateError");
    assert(error.code === "integrity", `code=${error.code}`);
    assert(error.exitCode === 4, `exitCode=${error.exitCode}`);
    assert((await Deno.readTextFile(feed.target)) === "file 1.0.0\n", "target changed after integrity error");
  } finally {
    await feed.close();
  }
}

async function testPreAbortedSignal() {
  const controller = new AbortController();
  controller.abort();
  let error = null;
  try {
    await runUpdate({
      binary: "/does-not-exist",
      config: "/does-not-exist.json",
      signal: controller.signal,
    });
  } catch (err) {
    error = err;
  }
  assert(error instanceof WmlUpdateError && error.code === "cancelled", "expected cancelled error");
}

async function testHttpApiAndTokenFallback() {
  const feed = await createFeed(GOOD_SHA);
  const token = "0123456789abcdef";
  let server = null;
  try {
    server = await ApiServer.start({
      binary,
      config: feed.configPath,
      env: { WML_UPDATE_TOKEN: token },
    });
    assert(server.token === token, "token fallback mismatch");
    assert((await server.health()).ok === true, "health failed");
    const checked = await server.check("1.0.0");
    assert(checked.status === "update_available", `check status=${checked.status}`);

    const job = await server.update("1.0.0");
    const events = [];
    for await (const event of server.events(job.id)) events.push(event);
    assert(events.some((event) => event.type === "result"), "SSE missing result");
    const snapshot = await server.waitJob(job.id);
    assert(snapshot.status === "succeeded", `job status=${snapshot.status}`);
    assert(snapshot.result?.status === "updated", "job result mismatch");
    assert((await Deno.readTextFile(feed.target)) === "file 2.0.0\n", "installed content mismatch");

    const rollback = await server.rollback();
    const rolled = await server.waitJob(rollback.id);
    assert(rolled.status === "succeeded", `rollback status=${rolled.status}`);
    assert(rolled.result?.status === "rolled_back", "rollback result mismatch");
    assert((await Deno.readTextFile(feed.target)) === "file 1.0.0\n", "rollback content mismatch");

    const closed = server;
    server = null;
    await closed.close();
    let networkError = null;
    try {
      await closed.health();
    } catch (err) {
      networkError = err;
    }
    assert(
      networkError instanceof WmlUpdateError && networkError.code === "network",
      "expected network error after close",
    );
  } finally {
    if (server) await server.close();
    await feed.close();
  }
}

await testNdjsonCheckUpdateRecheck();
await testIntegrityErrorIsTyped();
await testPreAbortedSignal();
await testHttpApiAndTokenFallback();
console.log("deno adapter tests: 4 passed");
