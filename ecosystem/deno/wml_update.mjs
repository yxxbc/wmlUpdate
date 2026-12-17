// Zero-dependency Deno adapter for the WML Update sidecar.
//
// Wraps `wml-update --json` (NDJSON) and the optional loopback HTTP/SSE API
// using Deno.Command, fetch and web streams. No third-party modules and no
// node: compatibility imports are required.

export class WmlUpdateError extends Error {
  constructor(code, message, exitCode = null, events = []) {
    super(message);
    this.name = "WmlUpdateError";
    this.code = code;
    this.exitCode = exitCode;
    this.events = events;
  }
}

const EXIT_CODES = new Map([
  [2, "config"],
  [3, "source"],
  [4, "integrity"],
  [5, "install"],
  [6, "locked"],
  [130, "cancelled"],
]);

function exitCodeName(code) {
  return EXIT_CODES.get(code) ?? "internal";
}

async function* linesOf(stream) {
  const reader = stream.getReader();
  const decoder = new TextDecoder();
  let buffer = "";
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) break;
      buffer += decoder.decode(value, { stream: true });
      let index;
      while ((index = buffer.indexOf("\n")) >= 0) {
        const line = buffer.slice(0, index).replace(/\r$/, "");
        buffer = buffer.slice(index + 1);
        yield line;
      }
    }
    buffer += decoder.decode();
    if (buffer.length > 0) yield buffer.replace(/\r$/, "");
  } finally {
    try {
      await reader.cancel();
    } catch {
      // stream already closed
    }
  }
}

async function drainText(stream) {
  let text = "";
  const decoder = new TextDecoder();
  try {
    for await (const chunk of stream) {
      text += decoder.decode(chunk, { stream: true });
    }
    text += decoder.decode();
  } catch {
    // stream closed during cancellation
  }
  return text;
}

/**
 * Run one updater command and return its terminal result.
 */
export async function runUpdate({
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
  if (signal?.aborted) {
    throw new WmlUpdateError("cancelled", "cancelled by caller");
  }
  const args = [];
  if (config !== undefined && config !== null) args.push("--config", String(config));
  args.push("--json", command);
  if (currentVersion !== undefined && currentVersion !== null) {
    args.push("--current-version", String(currentVersion));
  }
  args.push(...extra.map(String));

  const child = new Deno.Command(String(binary), {
    args,
    stdin: "null",
    stdout: "piped",
    stderr: "piped",
    env: { ...Deno.env.toObject(), ...env },
    cwd,
  }).spawn();

  const events = [];
  let result = null;
  let failure = null;
  let timedOut = false;
  let timer = null;
  const abortListener = () => {
    try {
      child.kill();
    } catch {
      // already exited
    }
  };
  if (signal) {
    if (signal.aborted) abortListener();
    else signal.addEventListener("abort", abortListener, { once: true });
  }
  if (typeof timeoutMs === "number" && timeoutMs > 0) {
    timer = setTimeout(() => {
      timedOut = true;
      try {
        child.kill();
      } catch {
        // already exited
      }
    }, timeoutMs);
  }

  const stderrPromise = drainText(child.stderr);
  try {
    for await (const rawLine of linesOf(child.stdout)) {
      const line = rawLine.trim();
      if (!line) continue;
      let obj;
      try {
        obj = JSON.parse(line);
      } catch {
        continue;
      }
      if (!obj || typeof obj !== "object" || Array.isArray(obj)) continue;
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
    }
  } finally {
    if (timer !== null) clearTimeout(timer);
    if (signal) signal.removeEventListener("abort", abortListener);
  }
  const status = await child.status;
  const stderr = await stderrPromise;
  const exitCode = status.code ?? (status.success ? 0 : 1);

  if (timedOut) {
    throw new WmlUpdateError(
      "cancelled",
      `updater timed out after ${timeoutMs}ms`,
      null,
      events,
    );
  }
  if (failure || exitCode !== 0) {
    const code = failure?.code ?? exitCodeName(exitCode);
    const message =
      failure?.message ?? (stderr.trim() || `updater exited with code ${exitCode}`);
    throw new WmlUpdateError(code, message, exitCode, events);
  }
  return { exitCode, result, events, stderr };
}

/** Supervised `wml-update serve` process with a loopback HTTP/SSE client. */
export class ApiServer {
  constructor(child, baseUrl, token) {
    this.child = child;
    this.baseUrl = baseUrl.replace(/\/+$/, "");
    this.token = token;
    this.pid = child.pid;
    this._closed = false;
    this._statusPromise = child.status;
  }

  static async start({ binary, config, env = {}, token, startupTimeoutMs = 15000, cwd }) {
    const childEnv = { ...Deno.env.toObject(), ...env };
    if (token) childEnv.WML_UPDATE_TOKEN = token;
    const child = new Deno.Command(String(binary), {
      args: ["--config", String(config), "--json", "serve"],
      stdin: "null",
      stdout: "piped",
      stderr: "piped",
      env: childEnv,
      cwd,
    }).spawn();
    let stderr = "";
    drainText(child.stderr).then((text) => {
      stderr = text;
    });
    let ready = null;
    const started = Date.now();
    const stdoutReader = child.stdout.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    try {
      while (!ready) {
        const remaining = startupTimeoutMs - (Date.now() - started);
        if (remaining <= 0) break;
        let timer = null;
        const chunk = await Promise.race([
          stdoutReader.read(),
          new Promise((resolve) => {
            timer = setTimeout(() => resolve({ timeout: true }), remaining);
          }),
        ]);
        if (timer !== null) clearTimeout(timer);
        if (chunk.timeout) break;
        if (chunk.done) break;
        buffer += decoder.decode(chunk.value, { stream: true });
        let index;
        while ((index = buffer.indexOf("\n")) >= 0) {
          const line = buffer.slice(0, index).replace(/\r$/, "").trim();
          buffer = buffer.slice(index + 1);
          if (!line) continue;
          try {
            const obj = JSON.parse(line);
            if (obj && obj.type === "ready") {
              ready = obj;
              break;
            }
          } catch {
            // ignore non-JSON line
          }
        }
      }
    } catch (err) {
      try {
        child.kill();
      } catch {
        // ignore
      }
      throw new WmlUpdateError("internal", `serve failed: ${err.message}`);
    }
    // Keep draining stdout in the background so the server cannot block.
    (async () => {
      try {
        for (;;) {
          const { done } = await stdoutReader.read();
          if (done) break;
        }
      } catch {
        // stream closed on stop
      }
    })();
    if (!ready) {
      try {
        child.kill();
      } catch {
        // ignore
      }
      throw new WmlUpdateError(
        "internal",
        stderr.trim() || "serve exited before becoming ready",
      );
    }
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
      throw new WmlUpdateError("network", `request failed: ${err.message}`);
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
    if (currentVersion !== undefined && currentVersion !== null) {
      payload.current_version = currentVersion;
    }
    return this.request("POST", "/v1/check", payload);
  }

  update(currentVersion, { force = false, defer = false, waitPids = [] } = {}) {
    const payload = { force, defer, wait_pids: waitPids };
    if (currentVersion !== undefined && currentVersion !== null) {
      payload.current_version = currentVersion;
    }
    return this.request("POST", "/v1/update", payload);
  }

  fetch(currentVersion, output) {
    const payload = {};
    if (currentVersion !== undefined && currentVersion !== null) {
      payload.current_version = currentVersion;
    }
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
      throw new WmlUpdateError("network", `event stream failed: ${err.message}`);
    }
    if (!response.ok) {
      let text = "";
      try {
        text = await response.text();
      } catch (err) {
        throw new WmlUpdateError("network", `event stream failed: ${err.message}`);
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
      for await (const rawLine of linesOf(response.body)) {
        const line = rawLine;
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
      const obj = parseEvent();
      if (obj) yield obj;
    } catch (err) {
      throw new WmlUpdateError("network", `event stream failed: ${err.message}`);
    }
  }

  async close() {
    if (this._closed) return;
    this._closed = true;
    try {
      this.child.kill();
    } catch {
      // already exited
    }
    let timer = null;
    const timeout = new Promise((resolve) => {
      timer = setTimeout(() => resolve("timeout"), 1000);
    });
    const status = await Promise.race([this._statusPromise, timeout]);
    if (timer !== null) clearTimeout(timer);
    if (status === "timeout") {
      try {
        this.child.kill("SIGKILL");
      } catch {
        // ignore
      }
      await this._statusPromise;
    }
  }
}
