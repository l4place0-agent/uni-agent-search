import { expect, test as base } from "@playwright/test";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";

const binary = fileURLToPath(new URL("./bin/uas-server", import.meta.url));

// The public fetch endpoint is deliberately left alone. Only the configurable
// provider endpoints use this local routing and search fixtures.
function upstream(calls, failures, decision, holds) {
  return createServer(async (req, res) => {
    const url = new URL(req.url, "http://127.0.0.1");
    if (url.pathname === "/v1/systemone" && req.method === "POST" && req.headers.authorization) {
      req.resume();
      calls.push({ kind: "router" });
      res.setHeader("Content-Type", "application/json");
      res.end(JSON.stringify({ answers: {
        route: { type: "choice", choice: "cn_ecosystem", confidence: decision.confidence },
      } }));
      return;
    }
    const kind = url.pathname === "/rss" ? "bing" : "searxng";
    const format = kind === "bing" ? "rss" : "json";
    if (req.method !== "GET" || !["/rss", "/search"].includes(url.pathname) ||
        url.searchParams.get("format") !== format || req.headers.authorization) {
      res.writeHead(400).end();
      return;
    }
    const query = url.searchParams.get("q");
    const sequence = calls.push({ kind, query });
    // A hold applies only to the next occurrence of this query.
    const hold = holds.get(query);
    if (hold) {
      holds.delete(query);
      await hold;
    }
    if (failures.has(kind)) {
      res.writeHead(503).end();
    } else if (kind === "bing") {
      res.setHeader("Content-Type", "application/rss+xml");
      res.end("<rss><channel><item><title>本地资料</title>" +
        "<link>https://docs.example.org/guide?utm_source=rss</link>" +
        "<description>RSS fixture</description></item></channel></rss>");
    } else {
      res.setHeader("Content-Type", "application/json");
      res.end(JSON.stringify({ results: [
        { title: "本地资料", url: "https://docs.example.org/guide#intro", content: `离线检索样本 ${sequence} ${query}` },
        { title: "其他资料", url: "https://other.example.org/about", content: "第二条结果" },
      ] }));
    }
  });
}

async function listen(child) {
  // The kernel assigns the port. Reading the bound address avoids a free-port
  // race between concurrent jobs and does not require a fixed startup sleep.
  const lines = createInterface({ input: child.stderr });
  const timeout = setTimeout(() => child.kill("SIGKILL"), 15_000);
  try {
    for await (const line of lines) {
      const match = line.match(/listening on (127\.0\.0\.1:\d+)/);
      if (match) return "http://" + match[1];
    }
    throw new Error("cmd/server did not report its loopback address within 15s");
  } finally {
    clearTimeout(timeout);
    lines.close();
    child.stderr.resume();
  }
}

async function start(dir) {
  const child = spawn(binary, [], {
    stdio: ["ignore", "ignore", "pipe"],
    env: {
      SAS_DATA_DIR: dir, SAS_LISTEN: "127.0.0.1:0",
      // Never forward requests to a developer's proxy or paid provider.
      HTTP_PROXY: "http://127.0.0.1:1", HTTPS_PROXY: "http://127.0.0.1:1",
      NO_PROXY: "127.0.0.1",
    },
  });
  const exit = once(child, "exit");
  async function stop() {
    child.kill("SIGTERM");
    const timeout = setTimeout(() => child.kill("SIGKILL"), 17_000);
    try {
      const [code, signal] = await exit;
      expect({ code, signal }).toEqual({ code: 0, signal: null });
    } finally {
      clearTimeout(timeout);
    }
  }
  try {
    const url = await Promise.race([listen(child), exit.then(() => {
      throw new Error("cmd/server exited before startup");
    })]);
    const tokens = JSON.parse(await readFile(join(dir, "credentials.json"), "utf8"));
    async function api(path, { role = "client", method = "GET", body, status = 200 } = {}) {
      const headers = { "Content-Type": "application/json" };
      if (role) headers.Authorization = "Bearer " + tokens[role + "_token"];
      const response = await fetch(url + path, {
        method, headers, body: JSON.stringify(body), signal: AbortSignal.timeout(6000),
      });
      expect(response.status, method + " " + path).toBe(status);
      return response.json();
    }
    const health = await api("/healthz", { role: null });
    const ready = await api("/readyz", { role: null });
    expect(health.status).toBe("ok");
    expect(health.instance_id).toBeTruthy();
    expect(ready).toMatchObject({ status: "ready", instance_id: health.instance_id });
    return { url, tokens, api, stop, instance: health.instance_id };
  } catch (error) {
    await stop().catch(() => {});
    throw error;
  }
}

export const test = base.extend({
  service: async ({}, use) => {
    const dir = await mkdtemp(join(tmpdir(), "uas-e2e-"));
    const calls = [];
    const failures = new Set();
    const decision = { confidence: 0.9 };
    const holds = new Map();
    const mock = upstream(calls, failures, decision, holds);
    let server;
    try {
      mock.listen(0, "127.0.0.1");
      await once(mock, "listening");
      const origin = "http://127.0.0.1:" + mock.address().port;
      server = await start(dir);
      const list = () => server.api("/api/admin/providers", { role: "admin" });
      async function configure(...ids) {
        for (const p of await list()) {
          const enabled = ids.includes(p.id);
          if (!enabled && !p.enabled) continue;
          await server.api("/api/admin/providers/" + p.id, {
            role: "admin", method: "PUT",
            body: { name: p.name, enabled, timeout_seconds: 3,
              base_url: origin + ({ bing: "/rss", searxng: "/search", router: "/v1/systemone" }[p.id] ?? "") },
          });
        }
        const active = (await list()).filter(p => p.enabled);
        expect(active.map(p => p.id).sort()).toEqual([...ids].sort());
        for (const p of active) expect(new URL(p.base_url).origin).toBe(origin);
      }
      await configure("searxng");
      await use({
        calls, failures, decision, configure, holds,
        get server() { return server; },
        async restart() {
          await server.stop();
          server = undefined;
          server = await start(dir);
        },
      });
    } finally {
      try {
        await server?.stop();
      } finally {
        mock.closeAllConnections();
        mock.close();
        await rm(dir, { recursive: true, force: true });
      }
    }
  },
});
