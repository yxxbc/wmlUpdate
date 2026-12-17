// Zero-dependency Node.js adapter for the WML Update sidecar.
//
// It wraps `wml-update --json` (NDJSON) and the optional loopback HTTP API.
// No scheduler, daemon or host restart policy lives here.

import { spawn } from "node:child_process";
import readline from "node:readline";

const EXIT_CODES = new Map([
  [2, "config"],
  [3, "source"],
  [4, "integrity"],
  [5, "install"],
  [6, "locked"],
  [130, "cancelled"],
]);

export class WmlUpdateError extends Error {
  constructor(code, message, exitCode = null, events = [], cause = undefined) {
    super(message, cause === undefined ? undefined : { cause });
    this.name = "WmlUpdateError";
    this.code = code;
    this.exitCode = exitCode;
    this.events = events;
  }
}

function exitCodeName(code) {
  return EXIT_CODES.get(code) ?? "internal";
}

/**
 * Run one updater command and resolve with its terminal result.
 *
 * @param {object} options
 * @param {string} options.binary
 * @param {string} [options.config]
 * @param {string} [options.command]
 * @param {string} [options.currentVersion]
 * @param {string[]} [options.extra]
 * @param {number} [options.timeoutMs]
 * @param {AbortSignal} [options.signal]
 * @param {(event: object) => void} [options.onEvent]
 * @param {Record<string,string>} [options.env]
 * @param {string} [options.cwd]
 */
export function runUpdate({
  binary,
  config,
  command = "check",
  currentVersion,
  extra = [],
  timeoutMs,
  signal,
  onEvent,
  env = {},
  cwd,
}) {
  const argv = [];
  if (config !== undefined && config !== null) argv.push("--config", String(config));
  argv.push("--json", command);
  if (currentVersion !== undefined && currentVersion !== null) {
    argv.push("--current-version", String(currentVersion));
  }
  argv.push(...extra.map(String));
  if (signal?.aborted) {
    return Promise.reject(new WmlUpdateError("cancelled", "cancelled by caller"));
  }

  return new Promise((resolve, reject) => {
    const child = spawn(binary, argv, {
      stdio: ["ignore", "pipe", "pipe"],
      env: { ...process.env, ...env },
      cwd,
      windowsHide: true,
    });
    const events = [];
    let result = null;
    let failure = null;
    let stderr = "";
    let settled = false;
    let timedOut = false;
    let timer = null;

    const cleanup = () => {
      if (timer !== null) clearTimeout(timer);
      if (signal) signal.removeEventListener("abort", onAbort);
    };
    const kill = () => {
      if (!settled && child.exitCode === null) {
        try {
          child.kill();
        } catch {
          // The process may already have exited.
        }
      }
    };
    const onAbort = () => {
      kill();
    };

    if (signal) {
      if (signal.aborted) {
        kill();
      } else {
        signal.addEventListener("abort", onAbort, { once: true });
      }
    }
    if (typeof timeoutMs === "number" && timeoutMs > 0) {
      timer = setTimeout(() => {
        timedOut = true;
        kill();
      }, timeoutMs);
    }

    child.stderr.setEncoding("utf8");
    child.stderr.on("data", (chunk) => {
      stderr += chunk;
    });

    const rl = readline.createInterface({ input: child.stdout, crlfDelay: Infinity });
    rl.on("line", (raw) => {
      const line = raw.trim();
      if (!line) return;
      let obj;
      try {
        obj = JSON.parse(line);
      } catch {
        return;
      }
      if (!obj || typeof obj !== "object" || Array.isArray(obj)) return;
      if (typeof onEvent === "function") {
        try {
          onEvent(obj);
        } catch {
          // A host callback must not break event draining.
        }
      }
      if (obj.type === "result") {
        if (obj.data && typeof obj.data === "object") result = obj.data;
        events.push(obj);
      } else if (obj.type === "error") {
        const err = obj.error ?? {};
        failure = {
          code: String(err.code ?? "internal"),
          message: String(err.message ?? "updater error"),
        };
        events.push(obj);
      } else if (!obj.type) {
        result = obj;
        events.push(obj);
      } else {
        events.push(obj);
      }
    });

    child.on("error", (err) => {
      if (settled) return;
      settled = true;
      cleanup();
      reject(new WmlUpdateError("config", `cannot start updater: ${err.message}`, null, events, err));
    });

    child.on("close", (code) => {
      if (settled) return;
      settled = true;
      cleanup();
      rl.close();
      const exitCode = code === null ? 1 : code;
      if (timedOut || failure || exitCode !== 0) {
        if (timedOut) {
          reject(new WmlUpdateError("cancelled", `updater timed out after ${timeoutMs}ms`, null, events));
          return;
        }
        const failureCode = failure?.code ?? exitCodeName(exitCode);
        const message = failure?.message ?? (stderr.trim() || `updater exited with code ${exitCode}`);
        reject(new WmlUpdateError(failureCode, message, exitCode, events));
        return;
      }
      resolve({ exitCode, result, events, stderr });
    });
  });
}

/**
 * A supervised `wml-update serve` process with a loopback HTTP client.
 */
export class ApiServer {
  constructor(child, baseUrl, token) {
    this.child = child;
    this.baseUrl = baseUrl.replace(/\/+$/, "");
    this.token = token;
    this.pid = child.pid;
    this._closed = false;
    this._exitPromise = new Promise((resolve) => {
      child.once("exit", (code, signal) => resolve({ code, signal }));
    });
  }

  static async start({ binary, config, env = {}, token, startupTimeoutMs = 15000, cwd }) {
    const argv = ["--config", String(config), "--json", "serve"];
    const childEnv = { ...process.env, ...env };
    if (token) childEnv.WML_UPDATE_TOKEN = token;
    const child = spawn(binary, argv, {
      stdio: ["ignore", "pipe", "pipe"],
      env: childEnv,
      cwd,
      windowsHide: true,
    });
    let stderr = "";
    child.stderr.setEncoding("utf8");
    child.stderr.on("data", (chunk) => {
      stderr += chunk;
    });
    const rl = readline.createInterface({ input: child.stdout, crlfDelay: Infinity });
    const ready = await new Promise((resolve, reject) => {
      let settled = false;
      const finish = (fn, value) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        fn(value);
      };
      const timer = setTimeout(() => {
        finish(reject, new WmlUpdateError("internal", "timed out waiting for the serve ready line"));
        try {
          child.kill();
        } catch {
          // ignore
        }
      }, startupTimeoutMs);
      rl.on("line", (raw) => {
        if (settled) return;
        const line = raw.trim();
        if (!line) return;
        let obj;
        try {
          obj = JSON.parse(line);
        } catch {
          return;
        }
        if (obj && obj.type === "ready") finish(resolve, obj);
      });
      child.once("error", (err) => {
        finish(reject, new WmlUpdateError("config", `cannot start updater server: ${err.message}`, null, [], err));
      });
      child.once("exit", (code) => {
        finish(reject, new WmlUpdateError("internal", stderr.trim() || `server exited with code ${String(code)}`));
      });
    });
    const tokenValue = ready.token ?? token ?? childEnv.WML_UPDATE_TOKEN;
    if (!ready.url || !tokenValue) {
      try {
        child.kill();
      } catch {
        // ignore
      }
      throw new WmlUpdateError("internal", "serve ready line did not include a url or token");
    }
    return new ApiServer(child, String(ready.url), String(tokenValue));
  }

  async request(method, path, payload, { timeoutMs = 30000, headers = {} } = {}) {
    const requestHeaders = { Authorization: `Bearer ${this.token}`, ...headers };
    let body;
    if (payload !== undefined) {
      requestHeaders["Content-Type"] = "application/json";
      body = JSON.stringify(payload);
    }
    let response;
    let text;
    try {
      response = await fetch(this.baseUrl + path, {
        method,
        headers: requestHeaders,
        body,
        signal: AbortSignal.timeout(timeoutMs),
      });
      text = await response.text();
    } catch (err) {
      throw new WmlUpdateError("network", `request failed: ${err.message}`, null, [], err);
    }
    let obj = {};
    if (text) {
      try {
        obj = JSON.parse(text);
      } catch {
        obj = { data: text };
      }
    }
    if (!response.ok) {
      const err = obj && typeof obj.error === "object" ? obj.error : {};
      throw new WmlUpdateError(
        String(err.code ?? "http"),
        String(err.message ?? (text || `HTTP ${response.status}`)),
        response.status,
      );
    }
    return obj ?? {};
  }

  health() {
    return this.request("GET", "/v1/health");
  }

  info() {
    return this.request("GET", "/v1/info");
  }

  status() {
    return this.request("GET", "/v1/status");
  }

  check(currentVersion) {
    const payload = {};
    if (currentVersion !== undefined && currentVersion !== null) payload.current_version = currentVersion;
    return this.request("POST", "/v1/check", payload);
  }

  update(currentVersion, { force = false, defer = false, waitPids = [] } = {}) {
    const payload = { force, defer, wait_pids: waitPids };
    if (currentVersion !== undefined && currentVersion !== null) payload.current_version = currentVersion;
    return this.request("POST", "/v1/update", payload);
  }

  fetch(currentVersion, output) {
    const payload = {};
    if (currentVersion !== undefined && currentVersion !== null) payload.current_version = currentVersion;
    if (output !== undefined) payload.output = output;
    return this.request("POST", "/v1/fetch", payload);
  }

  rollback() {
    return this.request("POST", "/v1/rollback", {});
  }

  mark(version, sha256) {
    const payload = { version };
    if (sha256 !== undefined) payload.sha256 = sha256;
    return this.request("POST", "/v1/mark", payload);
  }

  async jobs() {
    const obj = await this.request("GET", "/v1/jobs");
    return Array.isArray(obj.jobs) ? obj.jobs : [];
  }

  job(id) {
    return this.request("GET", `/v1/jobs/${id}`);
  }

  cancel(id) {
    return this.request("POST", `/v1/jobs/${id}/cancel`, {});
  }

  async waitJob(id, { timeoutMs = 60000, pollMs = 50 } = {}) {
    const deadline = Date.now() + timeoutMs;
    for (;;) {
      const snapshot = await this.job(id);
      if (snapshot.status !== "running") return snapshot;
      if (Date.now() >= deadline) {
        throw new WmlUpdateError("cancelled", `timed out waiting for job ${id}`);
      }
      await new Promise((resolve) => setTimeout(resolve, pollMs));
    }
  }

  async *events(id, { lastEventId, timeoutMs = 60000 } = {}) {
    const headers = {
      Authorization: `Bearer ${this.token}`,
      Accept: "text/event-stream",
    };
    if (lastEventId !== undefined && lastEventId !== null) {
      headers["Last-Event-ID"] = String(lastEventId);
    }
    let response;
    try {
      response = await fetch(`${this.baseUrl}/v1/jobs/${id}/events`, {
        headers,
        signal: AbortSignal.timeout(timeoutMs),
      });
    } catch (err) {
      throw new WmlUpdateError("network", `event stream failed: ${err.message}`, null, [], err);
    }
    if (!response.ok) {
      let text = "";
      try {
        text = await response.text();
      } catch (err) {
        throw new WmlUpdateError("network", `event stream failed: ${err.message}`, null, [], err);
      }
      let obj = {};
      try {
        obj = JSON.parse(text);
      } catch {
        // not JSON
      }
      const err = obj && typeof obj.error === "object" ? obj.error : {};
      throw new WmlUpdateError(
        String(err.code ?? "http"),
        String(err.message ?? (text || `HTTP ${response.status}`)),
        response.status,
      );
    }
    if (!response.body) {
      throw new WmlUpdateError("internal", "event stream has no body");
    }
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    let dataLines = [];
    const parseEvent = () => {
      if (dataLines.length === 0) return null;
      const payload = dataLines.join("\n");
      dataLines = [];
      try {
        const obj = JSON.parse(payload);
        return obj && typeof obj === "object" ? obj : null;
      } catch {
        return null;
      }
    };
    try {
      for (;;) {
        let chunk;
        try {
          chunk = await reader.read();
        } catch (err) {
          throw new WmlUpdateError("network", `event stream failed: ${err.message}`, null, [], err);
        }
        if (chunk.done) break;
        buffer += decoder.decode(chunk.value, { stream: true });
        let index;
        while ((index = buffer.indexOf("\n")) >= 0) {
          const line = buffer.slice(0, index).replace(/\r$/, "");
          buffer = buffer.slice(index + 1);
          if (line === "") {
            const obj = parseEvent();
            if (obj) yield obj;
            continue;
          }
          if (line.startsWith(":")) continue;
          if (!line.startsWith("data:")) continue;
          let value = line.slice(5);
          if (value.startsWith(" ")) value = value.slice(1);
          dataLines.push(value);
        }
      }
      buffer += decoder.decode();
      if (buffer.length > 0) {
        const line = buffer.replace(/\r$/, "");
        if (line.startsWith("data:")) {
          let value = line.slice(5);
          if (value.startsWith(" ")) value = value.slice(1);
          dataLines.push(value);
        }
      }
      const obj = parseEvent();
      if (obj) yield obj;
    } finally {
      try {
        await reader.cancel();
      } catch {
        // ignore
      }
    }
  }

  async close() {
    if (this._closed) return;
    this._closed = true;
    try {
      this.child.kill();
    } catch {
      // ignore
    }
    let timer;
    const timeout = new Promise((resolve) => {
      timer = setTimeout(() => resolve(false), 5000);
    });
    const exited = await Promise.race([this._exitPromise.then(() => true), timeout]);
    clearTimeout(timer);
    if (!exited) {
      try {
        this.child.kill("SIGKILL");
      } catch {
        // ignore
      }
      await this._exitPromise;
    }
    try {
      this.child.stdout?.destroy();
      this.child.stderr?.destroy();
    } catch {
      // ignore
    }
  }
}
