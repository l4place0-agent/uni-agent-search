import { expect } from "@playwright/test";
import { execFile } from "node:child_process";
import { fileURLToPath } from "node:url";
import { promisify } from "node:util";
import { test } from "./service.mjs";

const query = "端到端 search + café";
const guide = "https://docs.example.org/guide";
const search = (api, body, status = 200) =>
  api("/v1/search", { method: "POST", body: { query, ...body }, status });

test("routing is read-only and admin operations require an admin", async ({ service }) => {
  const { api } = service.server;
  await api("/v1/capabilities", { role: null, status: 401 });
  await api("/api/admin/providers", { status: 401 });
  await api("/api/admin/cache/clear", { method: "POST", status: 401 });
  const capabilities = await api("/v1/capabilities");
  expect(capabilities.operations).toContain("route");
  const preview = await api("/v1/route", { method: "POST", body: { query } });
  expect(preview).toMatchObject({ explain_only: true, providers: ["searxng"] });
  await search(api, { route: "all", providers: ["searxng"] }, 400);
  expect(service.calls).toEqual([]);
});

test("automatic routing selects a subset and low confidence falls back to all sources", async ({ service }) => {
  const { api } = service.server;
  await service.configure("bing", "searxng", "router");
  await api("/api/admin/keys", {
    role: "admin", method: "POST", status: 201,
    body: { provider_id: "router", label: "local-only", secret: crypto.randomUUID() },
  });
  const chosen = await search(api);
  expect(chosen.routing).toMatchObject({
    source: "decision_model", route: "cn_ecosystem", providers: ["bing"], degraded: false,
  });
  expect(service.calls).toEqual([{ kind: "router" }, { kind: "bing", query }]);
  service.decision.confidence = 0.2;
  const fallback = await search(api, { query: "另一条查询" });
  expect(fallback.routing).toMatchObject({ degraded: true, reason: "low confidence" });
  expect(fallback.attempts.map(a => a.provider).sort()).toEqual(["bing", "searxng"]);
  expect(service.calls.filter(c => c.kind === "router")).toHaveLength(2);
});

test("real provider adapters fuse sources, isolate failures and retry an empty search", async ({ service }) => {
  const { api } = service.server;
  await service.configure("bing", "searxng");
  const body = { include_domains: ["docs.example.org"], no_cache: true };
  const full = await search(api, body);
  expect(full.results).toHaveLength(1);
  expect(full.results[0]).toMatchObject({ url: guide, ranks: { bing: 1, searxng: 1 } });
  expect(full.results[0].providers.sort()).toEqual(["bing", "searxng"]);
  expect(full.warnings).toEqual([]);
  service.failures.add("bing");
  const partial = await search(api, body);
  expect(partial.results[0].providers).toEqual(["searxng"]);
  expect(partial.warnings.join(" ")).toContain("bing");
  service.failures.add("searxng");
  const failed = await search(api, { query: "retry" }, 502);
  expect(failed.attempts).toHaveLength(2);
  expect(failed.attempts.every(a => !a.ok)).toBe(true);
  service.failures.clear();
  const recovered = await search(api, { query: "retry" });
  expect(recovered.cache_hit).toBe(false);
  expect(recovered.results.length).toBeGreaterThan(0);
});

test("cache invalidation and a graceful restart preserve settings and logs", async ({ service }) => {
  const { api, instance, tokens } = service.server;
  expect((await search(api)).cache_hit).toBe(false);
  expect((await search(api)).cache_hit).toBe(true);
  expect(service.calls).toHaveLength(1);
  await api("/api/admin/cache/clear", { role: "admin", method: "POST", body: {} });
  expect((await search(api)).cache_hit).toBe(false);
  expect(service.calls).toHaveLength(2);
  await service.restart();
  const next = service.server;
  expect(next.instance).not.toBe(instance);
  expect(next.tokens.client_token === tokens.client_token).toBe(true);
  const logs = await next.api("/api/admin/logs", { role: "admin" });
  expect(logs).toContainEqual(expect.objectContaining({ operation: "search", query, ok: true }));
  const fresh = await search(next.api);
  expect(fresh.cache_hit).toBe(false);
  expect(fresh.routing.providers).toEqual(["searxng"]);
  expect(service.calls).toHaveLength(3);
});

test("16 distinct searches stay isolated, reject overflow and recover", async ({ service }) => {
  const { api } = service.server;
  const queries = Array.from({ length: 16 }, (_, i) => "并发-" + i);
  const release = Promise.withResolvers();
  for (const q of queries) service.holds.set(q, release.promise);
  const pending = Promise.allSettled(queries.map(q => search(api, { query: q })));
  try {
    await expect.poll(() => service.holds.size, { timeout: 2000 }).toBe(0);
    await search(api, { query: "overflow" }, 429);
    expect(service.calls).toHaveLength(16);
    expect((await api("/readyz", { role: null })).status).toBe("ready");
  } finally {
    release.resolve();
    await pending;
  }
  for (const [i, response] of (await pending).entries()) {
    if (response.status === "rejected") throw response.reason;
    expect(response.value.query).toBe(queries[i]);
    expect(response.value.results[0].snippet.endsWith(" " + queries[i])).toBe(true);
  }
  expect((await search(api, { query: "overflow" })).cache_hit).toBe(false);
  expect(service.calls).toHaveLength(17);
});

test("forced refresh and cache clear bypass an in-flight copy of the same query", async ({ service }) => {
  const { api } = service.server;
  const release = Promise.withResolvers();
  service.holds.set(query, release.promise);
  const pending = search(api, {});
  let original, fresh;
  try {
    await expect.poll(() => service.calls.length, { timeout: 2000 }).toBe(1);
    const forced = await search(api, { no_cache: true });
    expect(forced.cache_hit).toBe(false);
    expect(forced.results[0].snippet).toBe("离线检索样本 2 " + query);
    await api("/api/admin/cache/clear", { role: "admin", method: "POST", body: {} });
    fresh = await search(api, {});
    expect(fresh.results[0].snippet).toBe("离线检索样本 3 " + query);
  } finally {
    release.resolve();
    original = await pending;
  }
  expect(original.results[0].snippet).toBe("离线检索样本 1 " + query);
  const cached = await search(api, {});
  expect(cached.cache_hit).toBe(true);
  expect(cached.results).toEqual(fresh.results);
  expect(service.calls).toHaveLength(3);
});

for (const shell of ["sh", "pwsh"]) {
  test(shell + " client → server → SearXNG returns filtered Unicode results", async ({ service }) => {
    const ext = shell === "sh" ? "sh" : "ps1";
    const script = fileURLToPath(new URL("../skills/uni-agent-search/scripts/uas." + ext, import.meta.url));
    const flags = shell === "pwsh" ? ["-NoProfile", "-NonInteractive", "-File"] : [];
    const { stdout } = await promisify(execFile)(shell, [
      ...flags, script, "search", query, "--providers", "searxng", "--include-domains", "docs.example.org",
    ], {
      timeout: 20_000,
      env: { PATH: process.env.PATH, HOME: process.env.HOME, LANG: "C.UTF-8",
        TMPDIR: process.env.TMPDIR, POWERSHELL_TELEMETRY_OPTOUT: "1", POWERSHELL_UPDATECHECK: "Off",
        SAS_URL: service.server.url, SAS_TOKEN: service.server.tokens.client_token },
    });
    const result = JSON.parse(stdout);
    expect(result.query).toBe(query);
    expect(result.results.map(r => r.url)).toEqual([guide]);
    expect(service.calls).toEqual([{ kind: "searxng", query }]);
  });
}

async function login(page, server) {
  await page.goto(server.url);
  await expect(page.locator("#login-dialog")).toBeVisible();
  await page.locator("#admin-token").fill(server.tokens.admin_token);
  await page.locator("#login-form button[type=submit]").click();
  await expect(page.locator("#login-dialog")).toBeHidden();
  await expect(page.locator("#connection")).toContainText("在线");
}

async function run(page, op, status = 200) {
  await page.locator("#run-op").selectOption(op);
  const response = page.waitForResponse(r => r.url().endsWith("/v1/" + op) && r.request().method() === "POST");
  await page.locator("#run-submit").click();
  expect((await response).status()).toBe(status);
  await expect(page.locator("#run-submit")).toBeEnabled();
}

test("console: sign in, preview route, search, use cache, inspect logs, sign out", async ({ page, service }) => {
  const errors = [];
  page.on("pageerror", e => errors.push(e.message));
  await login(page, service.server);
  await page.locator("#run-query").fill(query);
  await run(page, "route");
  await expect(page.locator("#run-results")).toContainText("候选路径");
  expect(service.calls).toHaveLength(0);
  await page.locator("#run-domains").fill(" docs.example.org , , ");
  await run(page, "search");
  const hit = page.locator("#run-results .result-card a");
  await expect(hit).toHaveCount(1);
  await expect(hit).toHaveAttribute("href", guide);
  await expect(hit).toContainText("本地资料");
  await run(page, "search");
  await expect(page.locator("#run-meta")).toContainText("缓存命中");
  expect(service.calls).toHaveLength(1);
  await page.locator("#run-nocache").check();
  await run(page, "search");
  expect(service.calls).toHaveLength(2);
  await page.locator('[data-view="monitor"]').click();
  await expect(page.locator("#logs-table")).toContainText(query);
  await page.locator("#logout").click();
  await expect(page.locator("#login-dialog")).toBeVisible();
  expect(await page.evaluate(() => sessionStorage.getItem("sas-admin") === null)).toBe(true);
  expect(errors).toEqual([]);
});

test("console: a failed dashboard refresh keeps the successful search response", async ({ page, service }) => {
  await login(page, service.server);
  // Only the follow-up dashboard call fails. The search travels through Go.
  await page.route("**/api/admin/overview", route =>
    route.fulfill({ status: 503, json: { error: "fixture refresh unavailable" } }), { times: 1 });
  await page.locator("#run-query").fill(query);
  await run(page, "search");
  await expect(page.locator("#run-results .result-card")).toHaveCount(2);
  await expect(page.locator("#notice")).toContainText("仪表盘刷新失败");
  const raw = JSON.parse(await page.locator("#run-raw").textContent());
  expect(raw.query).toBe(query);
  expect(raw.results).toHaveLength(2);
  expect(service.calls).toEqual([{ kind: "searxng", query }]);
  await run(page, "search");
  await expect(page.locator("#notice")).toBeHidden();
  await expect(page.locator("#run-meta")).toContainText("缓存命中");
});
