"use strict";

/* 配置：外观、缓存、接入方式、会话与安全。 */

function renderSettings() {
  const o = state.overview;
  const themeValue = state.theme;
  const buttons = Array.from(document.querySelectorAll("#theme-options button"));
  for (const button of buttons) {
    button.setAttribute("aria-checked", button.dataset.themeValue === themeValue ? "true" : "false");
  }

  const cache = $("#cache-summary");
  if (cache && o) {
    cache.textContent =
      "当前 " + o.cached_searches + " 条搜索缓存 · 上限 200 条 · 搜索缓存 5 分钟，降级结果 30 秒。";
  }

  const snippet = $("#cli-snippet");
  if (snippet) {
    const origin =
      typeof location !== "undefined" && location.origin ? location.origin : "http://127.0.0.1:8098";
    snippet.textContent = [
      "# 1. 把客户端令牌写入私有文件（只含令牌本身）",
      "printf '%s' '<client_token>' > ~/.config/uas-client-token",
      "",
      "# 2. 指向本实例并用客户端身份检索",
      "export SAS_URL=" + origin,
      "export SAS_TOKEN_FILE=~/.config/uas-client-token",
      "sh skills/uni-agent-search/scripts/uas.sh search 'Go HTTP 服务如何优雅关闭' --max-results 6",
      "",
      "# 3. 只看路由决策，不消耗检索额度",
      "sh skills/uni-agent-search/scripts/uas.sh route '最新 AI 公告'",
    ].join("\n");
  }

  const facts = $("#session-facts");
  if (facts) {
    const rows = [
      ["当前身份", "管理员（admin_token）"],
      ["令牌存储", "sessionStorage · 仅当前标签页"],
      ["服务版本", o ? "v" + o.version : "—"],
      ["实例 ID", shortId((state.health && state.health.instance_id) || "")],
      ["请求记录上限", o ? o.log_limit + " 条" : "—"],
      ["数据位置", "服务端 data 目录（SQLite + master.key）"],
    ];
    facts.replaceChildren(
      ...rows.map(([label, value]) => {
        const item = node("div");
        item.append(node("dt", "", label), node("dd", "", value));
        return item;
      }),
    );
  }
}
