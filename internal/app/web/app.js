"use strict";

/* Console shell: state, data loading, navigation, dashboard, quick search.
   Rendering is DOM-only (never innerHTML) because every string here can carry
   model- or upstream-provided text. */

const $ = (selector) => document.querySelector(selector);
const $$ = (selector) => Array.from(document.querySelectorAll(selector));

const state = {
  token: "",
  view: "dashboard",
  tab: "logs",
  theme: "system",
  providers: [],
  keys: [],
  overview: null,
  capabilities: null,
  logs: [],
  selectedLog: null,
  noticeKind: "",
};

const PAGES = {
  dashboard: {
    title: "仪表盘",
    desc: "所有搜索能力与运行状态，一个入口。",
    crumb: "控制台 / 仪表盘",
  },
  channels: {
    title: "渠道",
    desc: "统一服务商配置：决策模型、LLM 引擎与公域 / 私域搜索能力。",
    crumb: "控制台 / 渠道",
  },
  monitor: {
    title: "服务监控",
    desc: "请求日志、链路追踪与运行状态。",
    crumb: "控制台 / 服务监控",
  },
  settings: {
    title: "配置",
    desc: "外观、缓存、会话与接入方式。",
    crumb: "控制台 / 配置",
  },
};

/* ------------------------------------------------------------- primitives --- */

function node(tag, cls, text) {
  const el = document.createElement(tag);
  if (cls) el.className = cls;
  if (text !== undefined) el.textContent = String(text);
  return el;
}

function icon(name) {
  if (typeof document.createElementNS !== "function") return node("span", "icon");
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  svg.setAttribute("class", "icon");
  svg.setAttribute("aria-hidden", "true");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttribute("href", "#i-" + name);
  svg.append(use);
  return svg;
}

function badge(text, cls = "") {
  return node("span", ("badge " + cls).trim(), text);
}

function pill(text, cls = "") {
  return node("span", ("pill " + cls).trim(), text);
}

function notice(text, kind = "") {
  const el = $("#notice");
  if (!el) return;
  el.textContent = text || "";
  el.className = "notice " + (kind || "").trim();
  el.classList.toggle("bad", kind === "bad");
  el.classList.toggle("ok", kind === "ok");
  el.hidden = !text;
  if (el.classList.length === 1) el.className = "notice";
}

function safeLink(raw) {
  try {
    const u = new URL(raw);
    if (["http:", "https:"].includes(u.protocol)) return u.href;
  } catch {}
  return "#";
}

function fmtTime(value) {
  const d = new Date(value);
  return isNaN(d.getTime()) ? String(value || "—") : d.toLocaleString();
}

function fmtNumber(value) {
  return typeof value === "number" ? value.toLocaleString("zh-CN") : value === undefined || value === null ? "—" : String(value);
}

function shortId(value) {
  const s = String(value || "");
  return s.length > 12 ? s.slice(0, 12) + "…" : s || "—";
}

/* -------------------------------------------------------------------- api --- */

async function api(path, method = "GET", body) {
  const response = await fetch(path, {
    method,
    headers: {
      Authorization: "Bearer " + state.token,
      ...(body ? { "Content-Type": "application/json" } : {}),
    },
    body: body ? JSON.stringify(body) : undefined,
  });
  const data = await response.json().catch(() => ({}));
  if (response.status === 401) {
    state.token = "";
    try {
      sessionStorage.removeItem("sas-admin");
    } catch {}
    openLogin();
    throw Error("令牌无效，请重新登录");
  }
  if (!response.ok) {
    const error = Error(data.error || "请求未成功（HTTP " + response.status + "）");
    error.data = data;
    throw error;
  }
  return data;
}

function openLogin() {
  const dialog = $("#login-dialog");
  if (dialog && !dialog.open) dialog.showModal();
}

/* ------------------------------------------------------------------- theme --- */

function applyTheme(value) {
  state.theme = value;
  const root = document.documentElement;
  if (root) root.setAttribute("data-theme", value);
  try {
    localStorage.setItem("sas-theme", value);
  } catch {}
  $$("#theme-options button").forEach((b) =>
    b.setAttribute("aria-checked", b.dataset.themeValue === value ? "true" : "false"),
  );
}

function initTheme() {
  let stored = "system";
  try {
    stored = localStorage.getItem("sas-theme") || "system";
  } catch {}
  if (!["system", "light", "dark"].includes(stored)) stored = "system";
  applyTheme(stored);
}

function systemPrefersDark() {
  try {
    return typeof window !== "undefined" && window.matchMedia
      ? window.matchMedia("(prefers-color-scheme: dark)").matches
      : false;
  } catch {
    return false;
  }
}

function effectiveTheme() {
  return state.theme === "system" ? (systemPrefersDark() ? "dark" : "light") : state.theme;
}

/* -------------------------------------------------------------- navigation --- */

function setView(view) {
  if (!PAGES[view]) return;
  state.view = view;
  $$(".view").forEach((el) => {
    el.hidden = el.id !== "view-" + view;
  });
  $$(".nav-item[data-view]").forEach((el) => {
    if (el.dataset.view === view) el.setAttribute("aria-current", "page");
    else el.removeAttribute("aria-current");
  });
  const page = PAGES[view];
  $("#page-title").textContent = page.title;
  $("#page-desc").textContent = page.desc;
  $("#breadcrumb").textContent = page.crumb;
  notice("");
  if (view === "monitor") {
    if (state.tab === "logs") loadLogs().catch((e) => notice(e.message, "bad"));
    if (state.tab === "health") renderHealth();
  }
  if (view === "settings") renderSettings();
}

function setTab(tab) {
  state.tab = tab;
  $$(".tab").forEach((b) => {
    const active = b.dataset.tab === tab;
    b.classList.toggle("active", active);
    b.setAttribute("aria-selected", active ? "true" : "false");
  });
  $$(".tab-panel").forEach((el) => {
    el.hidden = el.id !== "tab-" + tab;
  });
  if (tab === "logs") loadLogs().catch((e) => notice(e.message, "bad"));
  if (tab === "trace") renderTrace();
  if (tab === "health") renderHealth();
}

function focusChannel(key) {
  setView("channels");
  const tree = $("#nav-sub-channels");
  if (tree) {
    tree.hidden = false;
    const toggle = $('[data-tree="channels"]');
    if (toggle) toggle.setAttribute("aria-expanded", "true");
  }
  $$("#nav-sub-channels button").forEach((b) =>
    b.setAttribute("aria-current", b.dataset.channel === key ? "true" : "false"),
  );
  const group = document.getElementById("group-" + key);
  if (group) {
    group.setAttribute("data-focus", "true");
    if (typeof group.scrollIntoView === "function") group.scrollIntoView({ block: "start", behavior: "smooth" });
    setTimeout(() => group.removeAttribute("data-focus"), 1600);
  }
}

/* -------------------------------------------------------------------- data --- */

async function refresh() {
  if (!state.token) return;
  // /healthz is unauthenticated and carries the instance ID; /api/admin/overview
  // does not, so the two are fetched together.
  const [overview, providers, keys, capabilities, health] = await Promise.all([
    api("/api/admin/overview"),
    api("/api/admin/providers"),
    api("/api/admin/keys"),
    api("/v1/capabilities"),
    fetch("/healthz")
      .then((response) => (response.ok ? response.json() : null))
      .catch(() => null),
  ]);
  state.overview = overview;
  state.providers = providers;
  state.keys = keys;
  state.capabilities = capabilities;
  state.health = health;
  $("#connection").textContent = "在线 · " + overview.version;
  $("#connection").className = "pill ok";
  const foot = $("#foot-status");
  if (foot) foot.textContent = "服务在线 · v" + overview.version;
  const pulse = $("#foot-pulse");
  if (pulse) pulse.className = "pulse on";
  renderDashboard();
  renderChannels();
  renderChannelCounts();
  if (state.view === "settings") renderSettings();
}

function renderDashboard() {
  const o = state.overview;
  if (!o) return;
  const traffic = o.traffic_since_start || {};
  $("#hero-version").textContent = "v" + o.version;
  $("#hero-requests").textContent = fmtNumber(traffic.requests || 0);
  $("#hero-cachehits").textContent = fmtNumber(traffic.cache_hits || 0);
  $("#hero-instance").textContent = shortId((state.health && state.health.instance_id) || "");
  renderMetrics(o);
  renderRouterStatus();
  renderChannelHealth();
  renderRecent();
}

function renderMetrics(o) {
  const items = [
    ["请求次数", fmtNumber(o.requests), "窗口内保留 " + fmtNumber(o.log_limit || 2000) + " 条"],
    ["成功率", o.requests ? Math.round((o.successes / o.requests) * 100) + "%" : "—", "获得有效结果的请求"],
    ["平均耗时", fmtNumber(o.average_ms) + " ms", "搜索与页面读取合计"],
    ["启用的 Key", fmtNumber(o.active_keys), fmtNumber(o.cached_searches) + " 条搜索缓存"],
  ];
  $("#metrics").replaceChildren(
    ...items.map(([label, value, foot]) => {
      const card = node("div", "metric");
      card.append(
        node("div", "metric-label", label),
        node("div", "metric-value", value),
        node("div", "metric-foot", foot),
      );
      return card;
    }),
  );
}

function routingLabel(source) {
  return (
    { decision_model: "决策模型", default: "全部启用", explicit: "指定服务商" }[source] ||
    source ||
    "—"
  );
}

/* The server describes routes in English because the same text is sent to the
   decision model; the console shows a Chinese name and one-line intent. */
const ROUTE_TEXT = {
  web_general: ["通用网页", "日常问题，公开网页"],
  api_search: ["API 检索", "事实核对与对比，排序质量优先"],
  cn_ecosystem: ["中文生态", "中文问答、论坛与国内站点"],
  social_realtime: ["实时社媒", "最新事件、公告与社媒动态"],
  research_deep: ["深度研究", "论文、长报告、多来源证据"],
  keyless_only: ["仅免 Key", "低成本路径，不消耗 Key"],
};

function routeName(label) {
  return (ROUTE_TEXT[label] || [label, ""])[0];
}

function routeIntent(label, fallback) {
  const text = ROUTE_TEXT[label];
  return text && text[1] ? text[1] : fallback || "";
}

function renderRouterStatus() {
  const caps = state.capabilities;
  const body = $("#router-status");
  if (!caps || !body) return;
  const routing = caps.routing || {};
  const available = Boolean(routing.available);
  const pillEl = $("#router-pill");
  pillEl.textContent = available ? "已启用" : "未配置";
  pillEl.className = "pill " + (available ? "ok" : "off");

  const head = node("div", "result-badges");
  head.append(
    badge(routing.provider || "router", "off"),
    badge(routing.model || "—", "info"),
    badge("降级到全部启用的服务商", "off"),
  );
  const routes = node("div", "route-list");
  for (const route of routing.routes || []) {
    const row = node("div", "route-row");
    row.append(node("span", "route-name", routeName(route.route)));
    row.append(node("span", "route-desc", routeIntent(route.route, route.description)));
    const chips = node("span", "route-providers");
    for (const id of route.providers || []) chips.append(node("span", "route-chip", id));
    row.append(chips);
    routes.append(row);
  }
  const hint = node(
    "p",
    "muted",
    available
      ? "未指定服务商的搜索会先问它选一条路径；异常时自动退回全部启用的服务商。"
      : "在「渠道 → 决策模型」填入地址、Key 与模型名后启用。未启用时使用全部启用的服务商。",
  );
  body.replaceChildren(head, routes, hint);
}

function renderChannelHealth() {
  const container = $("#channel-health");
  if (!container) return;
  const groups = typeof channelSummary === "function" ? channelSummary() : [];
  container.replaceChildren(
    ...groups.map((g) => {
      const row = node("div", "route-row");
      row.append(
        node("span", "nav-dot dot-" + g.key),
        node("span", "route-name", g.title),
        node("span", "route-desc", g.enabled + " / " + g.total + " 已启用"),
      );
      const chips = node("span", "route-providers");
      const enabledIds = state.providers.filter((p) => channelOf(p.kind) === g.key && p.enabled);
      for (const provider of enabledIds.slice(0, 5)) chips.append(node("span", "route-chip", provider.id));
      if (!enabledIds.length) chips.append(badge("未启用", "off"));
      row.append(chips);
      return row;
    }),
  );
}

function renderRecent() {
  const body = $("#recent-table");
  if (!body) return;
  const rows = state.logs.slice(0, 10).map((log) => logRow(log, false));
  if (!rows.length) {
    const tr = node("tr", "empty-row");
    const td = node("td", "", "还没有请求记录。");
    td.colSpan = 5;
    tr.append(td);
    rows.push(tr);
  }
  body.replaceChildren(...rows);
}

function logRow(log, clickable) {
  const tr = node("tr", clickable ? "clickable" : "");
  if (clickable) {
    tr.addEventListener("click", () => {
      state.selectedLog = log;
      setTab("trace");
    });
  }
  const queryCell = node("td");
  queryCell.append(node("span", "query-text", log.query), node("small", "", log.operation));
  const stateCell = node("td");
  stateCell.append(badge(log.ok ? "成功" : "失败", log.ok ? "ok" : "bad"));
  tr.append(
    node("td", "mono", fmtTime(log.created_at)),
    queryCell,
    stateCell,
    node("td", "mono", log.elapsed_ms + " ms"),
    node("td", "mono", log.result_count),
  );
  return tr;
}

/* ---------------------------------------------------------------- run form --- */

function routingSummary(routing) {
  const wrap = node("div", "result-badges");
  if (!routing) return wrap;
  wrap.append(badge(routingLabel(routing.source), routing.degraded ? "warn" : "info"));
  if (routing.route) {
    // Show the human name, keep the machine label one hover away so console and
    // log cross-referencing stays possible.
    const chip = node("span", "route-chip", routeName(routing.route));
    chip.setAttribute("title", routing.route);
    wrap.append(chip);
  }
  for (const id of routing.providers || []) wrap.append(node("span", "route-chip", id));
  if (routing.model) wrap.append(badge(routing.model, "off"));
  if (typeof routing.confidence === "number" && routing.confidence > 0)
    wrap.append(badge("置信度 " + routing.confidence.toFixed(2), "off"));
  if (routing.max_results) wrap.append(badge("max_results " + routing.max_results, "off"));
  if (routing.degraded) wrap.append(badge("已降级：" + (routing.reason || "原因未知"), "warn"));
  return wrap;
}

function renderRunResult(out) {
  const container = $("#run-results");
  const meta = $("#run-meta");
  const details = $("#run-raw-details");
  if (!container) return;
  if (details) {
    details.hidden = false;
    $("#run-raw").textContent = JSON.stringify(out, null, 2);
  }
  if (meta) {
    meta.textContent =
      (out.elapsed_ms === undefined ? "—" : out.elapsed_ms + " ms") +
      (out.cache_hit ? " · 缓存命中" : "");
  }
  const blocks = [];
  if (out.routing) blocks.push(routingSummary(out.routing));
  if (out.content !== undefined) {
    const card = node("article", "result-card");
    const link = node("a", "", out.title || out.url || "页面");
    link.href = safeLink(out.url);
    link.target = "_blank";
    link.rel = "noopener noreferrer";
    card.append(link, node("div", "result-url", out.url || ""));
    card.append(node("div", "fetch-content", out.content));
    if (out.truncated) {
      card.append(
        node("p", "muted", "正文已截取，使用 CLI 的 --offset " + out.next_offset + " 继续读取。"),
      );
    }
    blocks.push(card);
  }
  if (out.candidates) {
    const card = node("article", "result-card");
    card.append(node("h4", "", "候选路径 · " + out.candidates.length));
    const list = node("div", "route-list");
    for (const candidate of out.candidates) {
      const row = node("div", "route-row");
      row.append(node("span", "route-name", routeName(candidate.route)));
      row.append(node("span", "route-desc", routeIntent(candidate.route, candidate.description)));
      const chips = node("span", "route-providers");
      for (const id of candidate.providers || []) chips.append(node("span", "route-chip", id));
      row.append(chips);
      list.append(row);
    }
    card.append(list);
    blocks.push(card);
  }
  for (const [i, hit] of (out.results || []).entries()) {
    const card = node("article", "result-card");
    const link = node("a", "", i + 1 + ". " + (hit.title || hit.url));
    link.href = safeLink(hit.url);
    link.target = "_blank";
    link.rel = "noopener noreferrer";
    card.append(link, node("div", "result-url", hit.url || ""), node("p", "result-snippet", hit.snippet || ""));
    const badges = node("div", "result-badges");
    if (hit.author || hit.published_at)
      badges.append(node("span", "result-url", [hit.author, hit.published_at].filter(Boolean).join(" · ")));
    if (hit.basis === "model_citation") badges.append(badge("模型提供，未核验", "warn"));
    for (const id of hit.providers || []) badges.append(badge(id, "off"));
    card.append(badges);
    blocks.push(card);
  }
  if (!blocks.length) blocks.push(node("p", "muted", "本次没有获得结果，请查看完整 JSON 与请求日志。"));
  container.className = "run-results";
  container.replaceChildren(...blocks);

  const noted = [
    out.routing && out.routing.degraded ? "路由已降级：" + (out.routing.reason || "原因未知") : "",
    ...(out.warnings || []),
    ...(out.attempts || []).flatMap((a) => a.degraded || []),
  ].filter(Boolean);
  if (noted.length) notice(noted.join("；"), "bad");
}

async function runRequest(event) {
  if (event) event.preventDefault();
  const button = $("#run-submit");
  const op = $("#run-op").value;
  const query = $("#run-query").value.trim();
  notice("");
  if (!query) {
    notice("请先输入一个问题或网页地址。", "bad");
    return;
  }
  button.disabled = true;
  button.textContent = "正在执行…";
  try {
    let path = "/v1/" + op;
    let body;
    if (op === "fetch") {
      body = { url: query };
    } else {
      body = {
        query,
        max_results: Number($("#run-max").value) || 8,
        include_domains: $("#run-domains")
          .value.split(",")
          .map((x) => x.trim())
          .filter(Boolean),
      };
      if (op === "search") body.no_cache = $("#run-nocache").checked;
    }
    const out = await api(path, "POST", body);
    renderRunResult(out);
    try {
      await refresh();
    } catch (refreshError) {
      // A failed dashboard refresh must never replace a successful response.
      notice("请求已完成，仪表盘刷新失败。" + (refreshError?.message || ""), "bad");
    }
  } catch (error) {
    if (error.data) renderRunResult(error.data);
    notice(error.message, "bad");
  } finally {
    button.disabled = false;
    button.textContent = "执行请求";
  }
}

/* ------------------------------------------------------------------ wiring --- */

function bindShell() {
  $$(".nav-item[data-view]").forEach((button) =>
    button.addEventListener("click", () => setView(button.dataset.view)),
  );
  $$("[data-goto]").forEach((button) =>
    button.addEventListener("click", () => setView(button.dataset.goto)),
  );
  const treeToggle = $('[data-tree="channels"]');
  if (treeToggle) {
    treeToggle.addEventListener("click", () => {
      const expanded = treeToggle.getAttribute("aria-expanded") === "true";
      treeToggle.setAttribute("aria-expanded", expanded ? "false" : "true");
      const sub = $("#nav-sub-channels");
      if (sub) sub.hidden = expanded;
      if (!expanded) setView("channels");
    });
  }
  $$("#nav-sub-channels button").forEach((button) =>
    button.addEventListener("click", () => focusChannel(button.dataset.channel)),
  );
  $$(".tab").forEach((button) => button.addEventListener("click", () => setTab(button.dataset.tab)));
  $$("#theme-options button").forEach((button) =>
    button.addEventListener("click", () => applyTheme(button.dataset.themeValue)),
  );
  const refreshButton = $("#refresh");
  if (refreshButton)
    refreshButton.addEventListener("click", () => refresh().catch((e) => notice(e.message, "bad")));
  const themeToggle = $("#theme-toggle");
  if (themeToggle)
    themeToggle.addEventListener("click", () => applyTheme(effectiveTheme() === "dark" ? "light" : "dark"));
  const runForm = $("#run-form");
  if (runForm) runForm.addEventListener("submit", runRequest);
  const opSelect = $("#run-op");
  if (opSelect) {
    opSelect.addEventListener("change", () => {
      const isFetch = opSelect.value === "fetch";
      $("#run-max").disabled = isFetch;
      $("#run-domains").disabled = isFetch;
      $("#run-nocache").disabled = isFetch;
    });
  }
  const logFilter = $("#log-filter");
  if (logFilter) logFilter.addEventListener("input", () => renderLogs());
  const probe = $("#probe-health");
  if (probe) probe.addEventListener("click", () => probeHealth());
  const logout = $("#logout");
  if (logout) logout.addEventListener("click", logoutNow);
  const logoutInline = $("#logout-inline");
  if (logoutInline) logoutInline.addEventListener("click", logoutNow);
  const clearCache = $("#clear-cache");
  if (clearCache) clearCache.addEventListener("click", () => clearCacheNow(clearCache));

  const loginForm = $("#login-form");
  if (loginForm) loginForm.addEventListener("submit", submitLogin);
}

async function submitLogin(event) {
  event.preventDefault();
  const input = $("#admin-token");
  state.token = input.value.trim();
  try {
    await refresh();
    try {
      sessionStorage.setItem("sas-admin", state.token);
    } catch {}
    input.value = "";
    $("#login-error").textContent = "";
    const dialog = $("#login-dialog");
    if (dialog) dialog.close();
    setView("dashboard");
  } catch (error) {
    $("#login-error").textContent = error.message;
  }
}

function logoutNow() {
  state.token = "";
  try {
    sessionStorage.removeItem("sas-admin");
  } catch {}
  if (typeof location !== "undefined" && location.reload) location.reload();
}

async function clearCacheNow(button) {
  button.disabled = true;
  try {
    await api("/api/admin/cache/clear", "POST", {});
    $("#cache-message").textContent = "搜索缓存与路由决策已清空。";
    $("#cache-message").className = "form-message";
    await refresh();
  } catch (error) {
    $("#cache-message").textContent = error.message;
    $("#cache-message").className = "form-message error";
  } finally {
    button.disabled = false;
  }
}

function boot() {
  initTheme();
  bindShell();
  try {
    state.token = sessionStorage.getItem("sas-admin") || "";
  } catch {}
  if (state.token) {
    refresh().catch((error) => {
      notice(error.message, "bad");
      openLogin();
    });
  } else {
    openLogin();
  }
}

if (document.readyState === "loading") {
  document.addEventListener("DOMContentLoaded", boot);
} else {
  boot();
}
