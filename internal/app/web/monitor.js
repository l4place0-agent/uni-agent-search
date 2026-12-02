"use strict";

/* 服务监控：请求日志、请求链路与运行状态。
   Everything here reads the admin API only; no provider is contacted. */

async function loadLogs() {
  state.logs = await api("/api/admin/logs");
  renderLogs();
  renderRecent();
}

function filteredLogs() {
  const input = $("#log-filter");
  const term = input ? input.value.trim().toLowerCase() : "";
  if (!term) return state.logs;
  return state.logs.filter(
    (log) =>
      String(log.query || "").toLowerCase().includes(term) ||
      String(log.operation || "").toLowerCase().includes(term),
  );
}

function renderLogs() {
  const body = $("#logs-table");
  if (!body) return;
  const logs = filteredLogs();
  const summary = $("#log-summary");
  if (summary) summary.textContent = logs.length + " / " + state.logs.length + " 条记录";

  const rows = logs.map((log) => {
    const tr = logRow(log, true);
    tr.setAttribute("aria-label", "查看 " + log.operation + " 的链路");
    if (state.selectedLog && state.selectedLog.id === log.id) tr.setAttribute("aria-current", "true");
    return tr;
  });
  if (!rows.length) {
    const tr = node("tr", "empty-row");
    const td = node("td", "", state.logs.length ? "没有匹配的记录。" : "还没有请求记录。");
    td.colSpan = 5;
    tr.append(td);
    rows.push(tr);
  }
  body.replaceChildren(...rows);
}

/* ------------------------------------------------------------------ trace --- */

function renderTrace() {
  const body = $("#trace-body");
  const raw = $("#trace-raw");
  const idLabel = $("#trace-id");
  if (!body) return;
  const log = state.selectedLog;
  if (!log) {
    body.replaceChildren(node("p", "muted", "在「请求日志」里点击一条记录。"));
    if (raw) raw.textContent = "—";
    if (idLabel) idLabel.textContent = "未选择";
    return;
  }
  if (idLabel) idLabel.textContent = "#" + log.id + " · " + log.operation;

  // The stored record is {request_id, status, cache_hit, result}, and `result`
  // holds {attempts, routing}. Older rows may still be a bare attempts array,
  // and a failed request can carry a null result.
  const record = log.details && typeof log.details === "object" ? log.details : {};
  const payload = record.result === undefined || record.result === null ? record : record.result;
  const attempts = Array.isArray(payload) ? payload : (payload && payload.attempts) || [];
  const routing = Array.isArray(payload) ? null : (payload && payload.routing) || null;

  const facts = node("div", "detail-grid");
  for (const [label, value] of [
    ["时间", fmtTime(log.created_at)],
    ["操作", log.operation],
    ["结果", log.ok ? "成功" : "失败"],
    ["耗时", log.elapsed_ms + " ms"],
    ["结果数", log.result_count],
    ["请求 ID", record.request_id || "—"],
    ["请求", log.query],
  ]) {
    const item = node("div", "detail");
    item.append(node("dt", "", label), node("dd", "", value));
    facts.append(item);
  }
  body.replaceChildren();

  if (routing) {
    const heading = node("h4", "", "路由决策");
    body.append(heading, routingSummary(routing));
  }

  const traceHeading = node("h4", "", "服务商尝试 · " + attempts.length);
  body.append(traceHeading);
  if (!attempts.length) {
    body.append(node("p", "muted", "该记录没有服务商尝试（例如缓存命中或参数错误）。"));
  } else {
    const max = Math.max(1, ...attempts.map((a) => a.elapsed_ms || 0));
    const list = node("div", "trace-list");
    for (const attempt of attempts) {
      const row = node("div", "trace-row");
      const bar = node("div", "trace-bar");
      const fill = node("span", attempt.ok ? "" : "fail");
      // CSSOM assignment is allowed under the console's strict CSP; a style
      // attribute in markup would not be.
      const width = Math.max(3, Math.round(((attempt.elapsed_ms || 0) / max) * 100)) + "%";
      fill.style.width = width;
      fill.setAttribute("data-width", width);
      bar.append(fill);
      const label = node("div", "trace-status");
      label.textContent = (attempt.elapsed_ms || 0) + " ms · " + (attempt.result_count || 0) + " 条";
      const name = node("div", "trace-provider", attempt.provider + (attempt.key_id ? " #" + attempt.key_id : ""));
      row.append(name, bar, label);
      if (!attempt.ok && attempt.error) {
        const error = node("p", "key-error", attempt.error);
        row.append(error);
      }
      for (const note of attempt.degraded || []) row.append(node("p", "muted", note));
      list.append(row);
    }
    body.append(list);
  }
  body.append(facts);

  if (raw) raw.textContent = JSON.stringify(record, null, 2);
}

/* ----------------------------------------------------------------- health --- */

function renderHealth() {
  const o = state.overview;
  const metrics = $("#health-metrics");
  if (metrics && o) {
    const traffic = o.traffic_since_start || {};
    const instance = (state.health && state.health.instance_id) || "";
    const items = [
      ["存活", state.health ? "在线" : "未知", "version " + o.version],
      ["实例 ID", shortId(instance), "重启后变化，不是凭据"],
      ["缓存条目", fmtNumber(o.cached_searches), "上限 200"],
      ["窗口记录", fmtNumber(o.log_limit || 2000), "数据库保留上限"],
      ["启动以来请求", fmtNumber(traffic.requests || 0), "当前进程内存计数"],
      ["上游失败", fmtNumber(traffic.upstream_failures || 0), "含决策模型调用"],
    ];
    metrics.replaceChildren(
      ...items.map(([label, value, foot]) => {
        const card = node("div", "metric");
        card.append(node("div", "metric-label", label), node("div", "metric-value", value), node("div", "metric-foot", foot));
        return card;
      }),
    );
  }
  const counters = $("#traffic-counters");
  if (counters && o) {
    const traffic = o.traffic_since_start || {};
    const dl = node("dl", "kv");
    for (const [label, value] of [
      ["requests", traffic.requests || 0],
      ["successes", traffic.successes || 0],
      ["cache_hits", traffic.cache_hits || 0],
      ["rejected_429", traffic.rejected_429 || 0],
      ["upstream_failures", traffic.upstream_failures || 0],
    ]) {
      const item = node("div");
      item.append(node("dt", "", label), node("dd", "", fmtNumber(value)));
      dl.append(item);
    }
    counters.replaceChildren(dl);
  }
  probeHealth().catch(() => {});
}

async function probeHealth() {
  const container = $("#probe-results");
  if (!container) return;
  const rows = [];
  for (const [path, label] of [
    ["/healthz", "存活检查"],
    ["/readyz", "就绪检查"],
  ]) {
    const started = Date.now();
    try {
      const response = await fetch(path, { headers: { Accept: "application/json" } });
      const body = await response.json().catch(() => ({}));
      const ok = response.ok;
      const row = node("div", "route-row");
      row.append(
        badge(label, ok ? "ok" : "bad"),
        node("span", "route-name", path),
        node("span", "route-desc", ok ? "HTTP " + response.status : (body.error || "HTTP " + response.status)),
        node("span", "route-providers", node("span", "route-chip", Date.now() - started + " ms")),
      );
      rows.push(row);
    } catch (error) {
      const row = node("div", "route-row");
      row.append(badge(label, "bad"), node("span", "route-name", path), node("span", "route-desc", error.message));
      rows.push(row);
    }
  }
  container.replaceChildren(...rows);
}
