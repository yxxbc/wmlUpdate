import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import zlib from "node:zlib";

import { ApiServer, WmlUpdateError, runUpdate } from "./wml-update.mjs";

const repoRoot = fileURLToPath(new URL("../../", import.meta.url));

function resolveBinary() {
  if (process.env.WML_UPDATE_BIN) return process.env.WML_UPDATE_BIN;
  const probe = spawnSync("go", ["version"], { encoding: "utf8" });
  if (probe.status !== 0) {
    console.error("SKIP: go toolchain not available and WML_UPDATE_BIN is unset");
    process.exit(0);
  }
  const dir = mkdtempSync(path.join(tmpdir(), "wml-node-bin-"));
  const out = path.join(dir, process.platform === "win32" ? "wml-update.exe" : "wml-update");
  const build = spawnSync("go", ["build", "-trimpath", "-o", out, "./cmd/wml-update"], {
    cwd: repoRoot,
    encoding: "utf8",
  });
  if (build.status !== 0) {
    throw new Error(`go build failed: ${build.stderr || build.stdout}`);
  }
  return out;
}

const binary = resolveBinary();

function platformNames() {
  const osName = process.platform === "darwin" ? "darwin" : process.platform === "win32" ? "windows" : "linux";
  const arch = process.arch === "arm64" ? "arm64" : "amd64";
  return { osName, arch };
}

function octal(value, length) {
  return value.toString(8).padStart(length - 1, "0") + "\0";
}

function tarHeader(name, size) {
  const header = Buffer.alloc(512);
  header.write(name, 0, 100, "utf8");
  header.write(octal(0o755, 8), 100, 8, "ascii");
  header.write(octal(0, 8), 108, 8, "ascii");
  header.write(octal(0, 8), 116, 8, "ascii");
  header.write(octal(size, 12), 124, 12, "ascii");
  header.write(octal(0, 12), 136, 12, "ascii");
  header.write("        ", 148, 8, "ascii");
  header.write("0", 156, 1, "ascii");
  header.write("ustar\0", 257, 6, "ascii");
  header.write("00", 263, 2, "ascii");
  let sum = 0;
  for (const byte of header) sum += byte;
  header.write(sum.toString(8).padStart(6, "0") + "\0 ", 148, 8, "ascii");
  return header;
}

function createTarGz(files) {
  const chunks = [];
  for (const [name, content] of Object.entries(files)) {
    const data = Buffer.from(content, "utf8");
    chunks.push(tarHeader(name, data.length));
    chunks.push(data);
    const pad = (512 - (data.length % 512)) % 512;
    if (pad) chunks.push(Buffer.alloc(pad));
  }
  chunks.push(Buffer.alloc(1024));
  return zlib.gzipSync(Buffer.concat(chunks));
}

async function createFeed() {
  const root = mkdtempSync(path.join(tmpdir(), "wml-node-feed-"));
  const feedDir = path.join(root, "feed");
  mkdirSync(feedDir, { recursive: true });
  const target = path.join(root, "app", "current");
  mkdirSync(target, { recursive: true });
  writeFileSync(path.join(target, "VERSION"), "1.0.0\n");
  writeFileSync(path.join(target, "app"), "app 1.0.0\n");
  const stateDir = path.join(root, "state");

  const artifact = createTarGz({
    VERSION: "2.0.0\n",
    app: "app 2.0.0\n",
  });
  const artifactName = "app-2.0.0.tar.gz";
  const digest = createHash("sha256").update(artifact).digest("hex");
  const { osName, arch } = platformNames();
  const manifest = {
    schema_version: 1,
    app_id: "com.wml.node.test",
    channel: "stable",
    version: "2.0.0",
    notes: "Node adapter fixture",
    assets: [
      {
        name: artifactName,
        os: osName,
        arch,
        url: artifactName,
        sha256: digest,
        size: artifact.length,
        format: "tar.gz",
      },
    ],
  };

  const requests = [];
  const server = createServer((req, res) => {
    requests.push(req.url);
    if (req.url === "/manifest.json") {
      const body = JSON.stringify(manifest);
      res.writeHead(200, { "Content-Type": "application/json", "Content-Length": Buffer.byteLength(body) });
      res.end(body);
      return;
    }
    if (req.url === `/${artifactName}`) {
      res.writeHead(200, { "Content-Type": "application/octet-stream", "Content-Length": artifact.length });
      res.end(artifact);
      return;
    }
    res.writeHead(404);
    res.end("not found");
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const port = server.address().port;
  const baseUrl = `http://127.0.0.1:${port}`;
  const configPath = path.join(root, "updater.json");
  writeFileSync(
    configPath,
    JSON.stringify(
      {
        schema_version: 1,
        app_id: "com.wml.node.test",
        channel: "stable",
        current_version: "1.0.0",
        source: { type: "static", manifest_url: `${baseUrl}/manifest.json` },
        asset_rules: [{ os: osName, arch, match: "app-*.tar.gz", format: "tar.gz" }],
        install: { type: "directory", path: target, keep_backups: 1 },
        state_dir: stateDir,
        download: { timeout: "20s", retries: 1, stall_timeout: "4s" },
      },
      null,
      2,
    ) + "\n",
  );

  return {
    root,
    target,
    stateDir,
    configPath,
    requests,
    corruptChecksum() {
      manifest.assets[0].sha256 = "0".repeat(64);
    },
    async close() {
      server.closeAllConnections?.();
      await new Promise((resolve) => server.close(resolve));
      rmSync(root, { recursive: true, force: true });
    },
  };
}

test("ndjson check, update and recheck", async () => {
  const feed = await createFeed();
  try {
    const events = [];
    const check = await runUpdate({
      binary,
      config: feed.configPath,
      command: "check",
      currentVersion: "1.0.0",
      onEvent: (event) => events.push(event),
    });
    assert.equal(check.result.status, "update_available");
    assert.equal(check.result.latest_version, "2.0.0");
    assert.ok(events.some((event) => event.type === "result"));

    const update = await runUpdate({
      binary,
      config: feed.configPath,
      command: "update",
      currentVersion: "1.0.0",
    });
    assert.equal(update.result.status, "updated");
    assert.equal(readFileSync(path.join(feed.target, "VERSION"), "utf8"), "2.0.0\n");

    const again = await runUpdate({
      binary,
      config: feed.configPath,
      command: "check",
      currentVersion: "2.0.0",
    });
    assert.equal(again.result.status, "up_to_date");
  } finally {
    await feed.close();
  }
});

test("integrity failure rejects with a typed error", async () => {
  const feed = await createFeed();
  try {
    feed.corruptChecksum();
    await assert.rejects(
      runUpdate({
        binary,
        config: feed.configPath,
        command: "update",
        currentVersion: "1.0.0",
      }),
      (err) => {
        assert.ok(err instanceof WmlUpdateError);
        assert.equal(err.code, "integrity");
        assert.equal(err.exitCode, 4);
        return true;
      },
    );
    assert.equal(readFileSync(path.join(feed.target, "VERSION"), "utf8"), "1.0.0\n");
  } finally {
    await feed.close();
  }
});

test("missing config is a config error", async () => {
  const feed = await createFeed();
  try {
    await assert.rejects(
      runUpdate({
        binary,
        config: path.join(feed.root, "missing.json"),
        command: "check",
        currentVersion: "1.0.0",
      }),
      (err) => {
        assert.ok(err instanceof WmlUpdateError);
        assert.equal(err.code, "config");
        assert.equal(err.exitCode, 2);
        return true;
      },
    );
  } finally {
    await feed.close();
  }
});

test("http api jobs, SSE events and rollback", async () => {
  const feed = await createFeed();
  let server;
  try {
    server = await ApiServer.start({ binary, config: feed.configPath });
    assert.equal((await server.health()).ok, true);
    assert.equal((await server.info()).source, "static");
    const checked = await server.check("1.0.0");
    assert.equal(checked.status, "update_available");

    const job = await server.update("1.0.0");
    assert.equal(job.kind, "update");
    const events = [];
    for await (const event of server.events(job.id)) events.push(event);
    assert.ok(events.some((event) => event.type === "result"));
    const snapshot = await server.waitJob(job.id);
    assert.equal(snapshot.status, "succeeded");
    assert.equal(snapshot.result.status, "updated");
    assert.equal(readFileSync(path.join(feed.target, "VERSION"), "utf8"), "2.0.0\n");

    const rollback = await server.rollback();
    const rolled = await server.waitJob(rollback.id);
    assert.equal(rolled.status, "succeeded");
    assert.equal(rolled.result.status, "rolled_back");
    assert.equal(readFileSync(path.join(feed.target, "VERSION"), "utf8"), "1.0.0\n");
    assert.equal((await server.status()).installed_version, "1.0.0");
  } finally {
    if (server) await server.close();
    await feed.close();
  }
});

test("pre-aborted signal rejects as cancelled", async () => {
  const controller = new AbortController();
  controller.abort();
  await assert.rejects(
    runUpdate({
      binary,
      config: "/does-not-exist.json",
      command: "check",
      signal: controller.signal,
    }),
    (err) => {
      assert.ok(err instanceof WmlUpdateError);
      assert.equal(err.code, "cancelled");
      return true;
    },
  );
});

test("api server token env fallback and closed server network errors", async () => {
  const feed = await createFeed();
  let server;
  try {
    const token = "0123456789abcdef";
    server = await ApiServer.start({
      binary,
      config: feed.configPath,
      env: { WML_UPDATE_TOKEN: token },
    });
    assert.equal(server.token, token);
    assert.equal((await server.health()).ok, true);
    const closed = server;
    server = null;
    await closed.close();
    await assert.rejects(
      closed.health(),
      (err) => {
        assert.ok(err instanceof WmlUpdateError);
        assert.equal(err.code, "network");
        return true;
      },
    );
  } finally {
    if (server) await server.close();
    await feed.close();
  }
});

test("events parser accepts multi-line SSE data", async () => {
  const server = createServer((_req, res) => {
    res.writeHead(200, { "Content-Type": "text/event-stream" });
    res.end('id: 1\ndata: {"ok":\ndata: true}\n\n');
  });
  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  try {
    const fakeChild = { pid: 0, kill() {}, once() {} };
    const api = new ApiServer(fakeChild, `http://127.0.0.1:${server.address().port}`, "token");
    const events = [];
    for await (const event of api.events("job")) events.push(event);
    assert.deepEqual(events, [{ ok: true }]);
  } finally {
    server.closeAllConnections?.();
    await new Promise((resolve) => server.close(resolve));
  }
});

if (!existsSync(repoRoot)) {
  console.error("unexpected repository root", repoRoot);
  process.exit(1);
}
