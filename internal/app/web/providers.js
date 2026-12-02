"use strict";

/* 渠道：四类服务商统一配置，每类下是各自的子入口。
   Group order follows the console information architecture:
   决策模型 → LLM 引擎 → 公域搜索能力 → 私域搜索能力. */

const CHANNEL_GROUPS = [
  {
    key: "decision",
    title: "决策模型",
    caption: "决定一次搜索走哪条路径，不参与检索",
    kinds: ["decision"],
  },
  {
    key: "llm",
    title: "LLM 引擎",
    caption: "面向 LLM 的检索引擎，返回可直接引用的摘要",
    kinds: ["tavily", "exa"],
  },
  {
    key: "public",
    title: "公域搜索能力",
    caption: "公开网页索引与聚合搜索",
    kinds: ["bing", "duckduckgo", "brave", "searxng"],
  },
  {
    key: "private",
    title: "私域搜索能力",
    caption: "X / 豆包 / 知乎 等账户态与垂直来源",
    kinds: ["xai", "grok-compatible", "zhihu", "doubao"],
  },
];

const providerNotes = {
  decision: {
    caption: "决策模型 · 自动路由（不是搜索来源）",
    hint: "填入 Nace Drex 的根地址（默认 https://console.nace.ai），Key 为 nace_sk_ 开头的 API Key，模型填 drex-latest 或固定版本号。启用后，未指定 providers 的搜索会先问它选一条路径；它只从当前可用的候选路径里挑标签，不决定服务商 ID，失败时自动退回全部启用服务商。",
  },
  xai: {
    caption: "官方实时检索 · Responses API",
    hint: "使用 xAI 官方联网工具，支持网页搜索和 X 搜索。地址填到 /v1，模型按账户实际可用名称填写。",
  },
  "grok-compatible": {
    caption: "兼容中转 · Chat Completions",
    hint: "调用支持 web_search 工具的 Grok 中转，仅开启网页搜索。地址填到 /v1 或完整 /chat/completions；未返回引用来源会报错。",
  },
  tavily: {
    caption: "面向 Agent 的网页搜索",
    hint: "填写 Tavily REST API 根地址，在下方添加一个或多个 API Key。",
  },
  exa: {
    caption: "语义搜索与来源发现",
    hint: "填写 Exa API 根地址，在下方配置 Key 和轮询权重。",
  },
  brave: {
    caption: "独立搜索索引",
    hint: "填写 Brave Search API 根地址，所有 Key 只用于本服务商。",
  },
  searxng: {
    caption: "自建聚合搜索 · 免 Key",
    hint: "填入 SearXNG 实例地址，并在实例中启用 JSON 输出。容器内的 localhost 指当前搜索容器，请填写可达的实例地址。",
  },
  zhihu: {
    caption: "知乎站内搜索 · 每日额度",
    hint: "地址填知乎开放平台根地址（默认 https://developer.zhihu.com），Key 为个人中心的 Access Secret。每日额度 5000 次；额度用尽会冷却到次日 0 点，不会当临时限流反复重试。",
  },
  doubao: {
    caption: "豆包搜索 · 每月额度",
    hint: "地址填豆包搜索（联网搜索 Custom 版）根地址（默认 https://open.feedcoopapi.com），Key 为控制台创建的 API Key。每月免费 500 次；错误码 10406/10412 按额度耗尽处理，冷却到下月或 24 小时。",
  },
  bing: {
    caption: "公共 RSS 搜索 · 免 Key",
    hint: "公共搜索入口可能返回限流或不相关结果，可随时停用。",
  },
  duckduckgo: {
    caption: "公共网页搜索 · 免 Key",
    hint: "公共 HTML 搜索入口可能限流；不需要配置 API Key。",
  },
};

const expandedProviders = new Set();

function channelOf(kind) {
  for (const group of CHANNEL_GROUPS) if (group.kinds.includes(kind)) return group.key;
  return "public";
}

function providersOfGroup(key) {
  return state.providers.filter((p) => channelOf(p.kind) === key);
}

function keysOfProvider(id) {
  return state.keys.filter((k) => k.provider_id === id);
}

function readyKeys(provider) {
  const pool = keysOfProvider(provider.id);
  const now = Date.now() / 1000;
  const ready = pool.filter((k) => k.enabled && k.cooldown_until <= now).length;
  return { pool, ready };
}

function keyedKind(kind) {
  return !["bing", "duckduckgo", "searxng"].includes(kind);
}

/* Counts in the sidebar tree and the dashboard health rows. */
function channelSummary() {
  return CHANNEL_GROUPS.map((group) => {
    const items = providersOfGroup(group.key);
    const enabled = items.filter((p) => p.enabled).length;
    const notes = [];
    for (const provider of items) {
      if (!provider.enabled) continue;
      if (keyedKind(provider.kind)) {
        const { pool, ready } = readyKeys(provider);
        notes.push(provider.id + " " + ready + "/" + pool.length + " Key");
      }
    }
    return {
      key: group.key,
      title: group.title,
      ids: items.map((p) => p.id),
      total: items.length,
      enabled,
      note: notes.length ? notes.join(" · ") : enabled ? "免 Key 或无需 Key" : "未启用",
    };
  });
}

function renderChannelCounts() {
  for (const group of CHANNEL_GROUPS) {
    const el = document.getElementById("count-" + group.key);
    if (!el) continue;
    const items = providersOfGroup(group.key);
    el.textContent = items.filter((p) => p.enabled).length + "/" + items.length;
  }
}

/* --------------------------------------------------------------- rendering --- */

function renderChannels() {
  const container = $("#channel-groups");
  if (!container) return;
  container.replaceChildren(
    ...CHANNEL_GROUPS.map((group) => {
      const items = providersOfGroup(group.key);
      const groupEl = node("section", "channel-group");
      groupEl.setAttribute("id", "group-" + group.key);

      const head = node("div", "channel-head");
      const mark = node("span", "channel-mark", String(items.length));
      const text = node("div");
      text.append(node("h3", "", group.title), node("p", "", group.caption));
      const spacer = node("span", "spacer");
      const enabledCount = items.filter((p) => p.enabled).length;
      head.append(mark, text, spacer, badge(enabledCount + " / " + items.length + " 已启用", enabledCount ? "ok" : "off"));
      groupEl.append(head);

      const body = node("div", "channel-body");
      if (!items.length) {
        body.append(node("p", "muted", "此类暂无服务商。"));
      } else {
        for (const provider of items) body.append(renderProvider(provider));
      }
      groupEl.append(body);
      return groupEl;
    }),
  );
}

function renderProvider(provider) {
  const meta = providerNotes[provider.kind] || { caption: provider.kind, hint: "" };
  const keyed = keyedKind(provider.kind);
  const { pool, ready } = readyKeys(provider);

  const card = node("details", "provider-card");
  card.dataset.providerId = provider.id;
  card.open = expandedProviders.has(provider.id);
  card.addEventListener("toggle", () => {
    if (card.open) expandedProviders.add(provider.id);
    else expandedProviders.delete(provider.id);
  });

  const summary = node("summary");
  const initials = (provider.name || provider.id).trim().slice(0, 1);
  const iconEl = node("span", "provider-icon", initials);
  const text = node("div");
  text.append(node("div", "provider-name", provider.name), node("div", "provider-sub", meta.caption));
  const side = node("div", "provider-side");
  side.append(
    badge(provider.enabled ? "已启用" : "未启用", provider.enabled ? "ok" : "off"),
    badge(keyed ? pool.length + " Key" : "免 Key", keyed ? (ready ? "info" : "warn") : "off"),
  );
  const chevron = node("span", "provider-chevron");
  chevron.append(icon("chevron"));
  side.append(chevron);
  summary.append(iconEl, text, side);
  card.append(summary);

  const body = node("div", "provider-body");
  body.append(node("p", "provider-hint", meta.hint));

  const form = node("form", "provider-settings");
  form.setAttribute("aria-label", provider.name + " 接口配置");
  const fields = node("div", "provider-fields");
  const endpoint = input("url", provider.base_url);
  endpoint.required = true;
  const timeout = numberField(provider.timeout_seconds, 2, 75);
  const model = input("text", provider.model || "", "填写可用的模型名称");
  model.maxLength = 200;
  const needsModel = ["xai", "grok-compatible", "decision"].includes(provider.kind);
  if (needsModel) {
    model.required = true;
    fields.append(field("接口地址", endpoint, "grow"), field("模型", model), field("超时（秒）", timeout));
  } else {
    fields.append(field("接口地址", endpoint, "grow"), field("超时（秒）", timeout));
  }

  const mode = node("select");
  for (const [value, label] of [
    ["web", "网页搜索"],
    ["web_and_x", "网页 + X 搜索"],
    ["x", "仅 X 搜索"],
  ]) {
    const option = node("option", "", label);
    option.value = value;
    mode.append(option);
  }
  mode.value = provider.search_mode || "web";
  if (provider.kind === "xai") fields.append(field("搜索范围", mode));

  const actions = node("div", "provider-actions");
  const toggle = node("label", "switch");
  const enabledInput = input("checkbox", "");
  enabledInput.checked = provider.enabled;
  toggle.append(enabledInput, node("span", "", "启用此服务商"));
  const test = node("button", "secondary-button", "测试连接");
  test.type = "button";
  const save = node("button", "primary-button", "保存配置");
  save.type = "submit";
  actions.append(toggle, test, save);
  const status = node("p", "form-message");
  status.setAttribute("role", "status");
  form.append(fields, actions, status);

  form.addEventListener("submit", async (event) => {
    event.preventDefault();
    save.disabled = true;
    try {
      await api("/api/admin/providers/" + provider.id, "PUT", {
        name: provider.name,
        base_url: endpoint.value.trim(),
        enabled: enabledInput.checked,
        timeout_seconds: Number(timeout.value),
        model: model.value.trim(),
        search_mode: provider.kind === "xai" ? mode.value : "",
      });
      await refresh();
      notice(provider.name + " 配置已保存", "ok");
    } catch (error) {
      message(status, error.message, true);
    } finally {
      save.disabled = false;
    }
  });

  test.addEventListener("click", async () => {
    test.disabled = true;
    message(status, "正在使用已保存的配置测试…");
    try {
      const out = await api("/api/admin/providers/" + provider.id + "/test", "POST", {});
      const attempts = out.attempts || [];
      message(
        status,
        attempts.map((a) => (a.ok ? "连接成功 · " + a.result_count + " 条来源" : a.error)).join("；"),
        !attempts.some((a) => a.ok),
      );
      state.keys = await api("/api/admin/keys");
      const list = card.querySelector("[data-key-list]");
      if (list) renderKeyRows(list, provider);
    } catch (error) {
      message(status, error.message, true);
    } finally {
      test.disabled = false;
    }
  });

  body.append(form);

  if (keyed) {
    const section = node("section", "key-section");
    const keyHead = node("div", "key-head");
    keyHead.append(node("h4", "", "API Key · " + pool.length), node("span", "muted", "加密保存 · 独立轮询"));
    section.append(keyHead);
    const list = node("div", "key-list");
    list.dataset.keyList = provider.id;
    renderKeyRows(list, provider);
    section.append(list, addKeyForm(provider));
    body.append(section);
  } else {
    body.append(node("div", "key-empty", "此服务商无需 API Key，保存接口地址后即可启用。"));
  }

  card.append(body);
  return card;
}

function message(el, text, bad = false) {
  el.textContent = text;
  el.className = "form-message" + (bad ? " error" : "");
}

function field(text, control, cls = "") {
  const label = node("label", ("field " + cls).trim());
  label.append(node("span", "", text), control);
  return label;
}

function input(type, value, placeholder = "") {
  const el = node("input");
  el.type = type;
  el.value = value === undefined || value === null ? "" : String(value);
  el.placeholder = placeholder;
  return el;
}

function numberField(value, min, max) {
  const el = input("number", value);
  el.min = min;
  el.max = max;
  el.required = true;
  return el;
}

function keyStatus(key) {
  const now = Date.now() / 1000;
  if (!key.enabled) return badge("已停用", "off");
  if (key.cooldown_until > now) return badge("冷却至 " + new Date(key.cooldown_until * 1000).toLocaleTimeString(), "warn");
  return badge("可用", "ok");
}

/* -------------------------------------------------------------- key pool --- */

function renderKeyRows(container, provider) {
  const pool = keysOfProvider(provider.id);
  if (!pool.length) {
    container.replaceChildren(
      node("div", "key-empty", "还没有 Key。在此处添加后，将只用于 " + provider.name + "。"),
    );
    return;
  }
  container.replaceChildren(
    ...pool.map((key) => {
      const row = node("div", "key-row");
      row.dataset.keyId = String(key.id);
      const head = node("div", "key-row-head");
      const identity = node("div", "key-id");
      identity.append(node("strong", "", key.label), node("code", "", key.masked));
      const meta = node("div", "key-meta");
      meta.append(
        keyStatus(key),
        node("span", "", key.successes + "/" + key.uses + " 成功 · 权重 " + key.weight + " · 并发 " + key.in_flight + "/" + key.max_concurrent),
      );
      head.append(identity, meta);
      row.append(head);
      if (key.last_error) row.append(node("p", "key-error", key.last_error));

      const actions = node("div", "key-actions");
      const toggle = node("button", "ghost-button", key.enabled ? "停用" : "启用");
      const test = node("button", "ghost-button", "测试此 Key");
      const reset = node("button", "ghost-button", "重置并启用");
      const remove = node("button", "ghost-button danger-text", "删除");
      for (const button of [toggle, test, reset, remove]) button.type = "button";
      const status = node("p", "form-message");
      status.setAttribute("role", "status");

      const saveKey = async (changes) => {
        await api("/api/admin/keys/" + key.id, "PUT", {
          enabled: key.enabled,
          weight: key.weight,
          max_concurrent: key.max_concurrent,
          reset_cooldown: false,
          ...changes,
        });
        state.keys = await api("/api/admin/keys");
        renderKeyRows(container, provider);
      };

      toggle.addEventListener("click", async () => {
        toggle.disabled = true;
        try {
          await saveKey({ enabled: !key.enabled });
        } catch (error) {
          message(status, error.message, true);
          toggle.disabled = false;
        }
      });
      reset.addEventListener("click", async () => {
        reset.disabled = true;
        try {
          await saveKey({ enabled: true, reset_cooldown: true });
        } catch (error) {
          message(status, error.message, true);
          reset.disabled = false;
        }
      });
      test.addEventListener("click", async () => {
        test.disabled = true;
        message(status, "正在测试此 Key…");
        try {
          const out = await api("/api/admin/keys/" + key.id + "/test", "POST", {});
          state.keys = await api("/api/admin/keys");
          renderKeyRows(container, provider);
          const fresh = container.querySelector('[data-key-id="' + key.id + '"] .form-message');
          if (fresh) message(fresh, out.ok ? "连接成功 · " + out.result_count + " 条来源" : out.error, !out.ok);
        } catch (error) {
          message(status, error.message, true);
        } finally {
          test.disabled = false;
        }
      });
      remove.addEventListener("click", async () => {
        if (typeof confirm === "function" && !confirm("删除 " + provider.name + " 的 Key「" + key.label + "」？")) return;
        remove.disabled = true;
        try {
          await api("/api/admin/keys/" + key.id, "DELETE");
          await refresh();
        } catch (error) {
          message(status, error.message, true);
          remove.disabled = false;
        }
      });
      actions.append(toggle, test, reset, remove);
      row.append(actions);

      const details = node("details", "key-editor");
      details.append(node("summary", "", "编辑标签、权重与并发"));
      const editor = node("form");
      const editorFields = node("div", "key-edit-fields");
      const label = input("text", key.label);
      label.required = true;
      label.maxLength = 100;
      const weight = numberField(key.weight, 1, 20);
      const concurrency = numberField(key.max_concurrent, 1, 32);
      const replacement = input("password", "", "留空保留原 Key");
      replacement.autocomplete = "off";
      editorFields.append(
        field("标签", label),
        field("权重", weight),
        field("最大并发", concurrency),
        field("替换 Key（可选）", replacement),
      );
      const saveButton = node("button", "secondary-button", "保存 Key 设置");
      saveButton.type = "submit";
      editor.append(editorFields, saveButton);
      editor.addEventListener("submit", async (event) => {
        event.preventDefault();
        saveButton.disabled = true;
        try {
          await saveKey({
            label: label.value.trim(),
            weight: Number(weight.value),
            max_concurrent: Number(concurrency.value),
            secret: replacement.value,
          });
        } catch (error) {
          message(status, error.message, true);
          saveButton.disabled = false;
        }
      });
      details.append(editor);
      row.append(details, status);
      return row;
    }),
  );
}

function addKeyForm(provider) {
  const form = node("form", "add-key");
  form.setAttribute("aria-label", provider.name + " 添加 Key");
  const head = node("div", "add-key-head");
  const mode = node("select");
  for (const [value, label] of [
    ["single", "单个添加"],
    ["batch", "批量添加"],
  ]) {
    const option = node("option", "", label);
    option.value = value;
    mode.append(option);
  }
  mode.setAttribute("aria-label", "添加方式");
  head.append(node("h4", "", "添加 Key"), mode);
  form.append(head);

  const secret = input("password", "", "粘贴 " + provider.name + " API Key");
  secret.autocomplete = "off";
  const single = field("API Key", secret);
  const batch = node("textarea", "masked-secrets");
  batch.rows = 3;
  batch.placeholder = "每行一个 API Key，最多 100 个";
  batch.autocomplete = "off";
  batch.setAttribute("aria-label", "批量 API Keys");
  const batchField = field("API Keys（每行一个）", batch);
  batchField.hidden = true;

  const show = node("label", "switch");
  const showInput = input("checkbox", "");
  show.append(showInput, node("span", "", "显示输入"));
  showInput.addEventListener("change", () => {
    secret.type = showInput.checked ? "text" : "password";
    batch.classList.toggle("masked-secrets", !showInput.checked);
  });

  const label = input("text", "", "例如：主账户（可选）");
  label.maxLength = 95;
  const weight = numberField(1, 1, 20);
  const concurrency = numberField(2, 1, 32);
  const fields = node("div", "add-key-fields");
  fields.append(field("标签 / 前缀", label), field("权重", weight), field("最大并发", concurrency));

  const foot = node("div", "add-key-foot");
  const submit = node("button", "secondary-button", "添加 Key");
  submit.type = "submit";
  const count = node("span", "muted", "");
  foot.append(show, count, submit);

  const status = node("p", "form-message");
  status.setAttribute("role", "status");
  form.append(single, batchField, fields, foot, status);

  const lines = () => [
    ...new Set(
      batch.value
        .split(/\r?\n/)
        .map((x) => x.trim())
        .filter(Boolean),
    ),
  ];
  const sync = () => {
    const bulk = mode.value === "batch";
    single.hidden = bulk;
    batchField.hidden = !bulk;
    secret.required = !bulk;
    batch.required = bulk;
    submit.textContent = bulk ? "批量添加" : "添加 Key";
    count.textContent = bulk ? lines().length + " 个不重复 Key" : "";
  };
  mode.addEventListener("change", sync);
  batch.addEventListener("input", sync);
  sync();

  form.addEventListener("submit", async (event) => {
    event.preventDefault();
    const values = mode.value === "batch" ? lines() : [secret.value.trim()];
    if (values.length < 1 || values.length > 100) {
      message(status, "每次请添加 1–100 个 Key", true);
      return;
    }
    submit.disabled = true;
    try {
      const out = await api("/api/admin/providers/" + provider.id + "/keys", "POST", {
        keys: values.map((value, index) => ({
          secret: value,
          label: label.value.trim()
            ? values.length > 1
              ? label.value.trim() + " " + (index + 1)
              : label.value.trim()
            : "Key " + (keysOfProvider(provider.id).length + index + 1),
          weight: Number(weight.value),
          max_concurrent: Number(concurrency.value),
        })),
      });
      secret.value = "";
      batch.value = "";
      expandedProviders.add(provider.id);
      await refresh();
      notice(provider.name + "：已添加 " + out.added + " 个 Key" + (provider.enabled ? "" : "，请启用此服务商"), "ok");
    } catch (error) {
      message(status, error.message, true);
    } finally {
      submit.disabled = false;
    }
  });
  return form;
}
