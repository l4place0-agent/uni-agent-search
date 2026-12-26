import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import vm from 'node:vm';

// Offline DOM contract tests for the console. They run the real bundled scripts
// against a small DOM shim: no browser, no network, no provider call. The shim
// intentionally throws on innerHTML so a regression cannot silently introduce
// string-built markup.
class Element {
  constructor(tag = 'div', registry = null) {
    this.tagName = tag;
    this.children = [];
    this.dataset = {};
    this.events = new Map();
    this._classes = [];
    this._attrs = new Map();
    this.style = {};
    this.registry = registry;
    if (registry) registry.push(this);
  }
  set innerHTML(_) {
    throw new Error('Unsafe innerHTML is not allowed');
  }
  get className() {
    return this._classes.join(' ');
  }
  set className(value) {
    this._classes = String(value || '').split(/\s+/).filter(Boolean);
  }
  get classList() {
    const self = this;
    return {
      add: (...names) => names.forEach(n => { if (!self._classes.includes(n)) self._classes.push(n); }),
      remove: (...names) => { self._classes = self._classes.filter(c => !names.includes(c)); },
      toggle: (name, force) => {
        const has = self._classes.includes(name);
        const want = force === undefined ? !has : Boolean(force);
        if (want && !has) self._classes.push(name);
        if (!want && has) self._classes = self._classes.filter(c => c !== name);
        return want;
      },
      contains: name => self._classes.includes(name),
    };
  }
  append(...nodes) {
    for (const n of nodes) this.children.push(n);
  }
  replaceChildren(...nodes) {
    this.children = nodes;
  }
  setAttribute(name, value) {
    this._attrs.set(name, String(value));
    if (name === 'id') this.id = String(value);
    if (name === 'class') this.className = value;
    if (name.startsWith('data-')) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      this.dataset[key] = String(value);
    }
  }
  removeAttribute(name) {
    this._attrs.delete(name);
    if (name.startsWith('data-')) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      delete this.dataset[key];
    }
  }
  getAttribute(name) {
    if (name === 'id') return this.id ?? null;
    if (name === 'class') return this.className;
    if (name.startsWith('data-')) {
      const key = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
      return this.dataset[key] ?? null;
    }
    return this._attrs.has(name) ? this._attrs.get(name) : null;
  }
  addEventListener(name, callback) {
    if (!this.events.has(name)) this.events.set(name, []);
    this.events.get(name).push(callback);
  }
  dispatch(name, event = {}) {
    for (const callback of this.events.get(name) || []) callback({ preventDefault() {}, ...event });
  }
  querySelector(selector) {
    return matches(this.children, selector)[0] || null;
  }
  querySelectorAll(selector) {
    return matches(this.children, selector);
  }
  showModal() { this.open = true; }
  close() { this.open = false; }
  scrollIntoView() {}
}

function matches(nodes, selector) {
  const out = [];
  const seen = new Set();
  const walk = list => {
    for (const element of list) {
      if (!(element instanceof Element) || seen.has(element)) continue;
      seen.add(element);
      if (selectorMatches(element, selector)) out.push(element);
      walk(element.children);
    }
  };
  walk(nodes);
  return out;
}

function selectorMatches(element, selector) {
  return selector.split(',').some(part => matchOne(element, part.trim()));
}

function matchOne(element, selector) {
  const compound = selector.split(/\s+/).pop();
  const attrs = [...compound.matchAll(/\[([^\]=]+)(?:="([^"]*)")?\]/g)];
  const rest = compound.replace(/\[[^\]]*\]/g, '');
  const classes = [...rest.matchAll(/\.([\w-]+)/g)].map(m => m[1]);
  const tagMatch = rest.match(/^[a-zA-Z][\w-]*/);
  const tag = tagMatch ? tagMatch[0].toLowerCase() : null;
  if (tag && String(element.tagName).toLowerCase() !== tag) return false;
  for (const cls of classes) if (!element._classes.includes(cls)) return false;
  for (const [, name, value] of attrs) {
    const actual = name.startsWith('data-')
      ? element.dataset[name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase())]
      : element[name];
    if (value === undefined ? actual === undefined : actual !== value) return false;
  }
  return true;
}

function browser() {
  const all = [];
  const stored = new Map();
  const themeStored = new Map();
  const byId = new Map();
  const document = {
    readyState: 'complete',
    documentElement: new Element('html', all),
    createElement: tag => new Element(tag, all),
    createElementNS: (_ns, tag) => new Element(tag, all),
    createTextNode: text => ({ textContent: String(text) }),
    getElementById(id) {
      const existing = all.find(el => el.id === id);
      if (existing) return existing;
      if (!byId.has(id)) {
        const el = new Element('div', all);
        el.id = id;
        byId.set(id, el);
      }
      return byId.get(id);
    },
    querySelector(selector) {
      if (selector.startsWith('#')) return this.getElementById(selector.slice(1));
      return matches(all, selector)[0] || null;
    },
    querySelectorAll(selector) {
      const found = matches(all, selector);
      if (found.length) return found;
      if (selector.startsWith('#')) return [this.getElementById(selector.slice(1))];
      return [];
    },
    addEventListener() {},
  };
  // Views are toggled by id, so they must exist before the scripts boot.
  for (const view of ['dashboard', 'channels', 'monitor', 'settings']) {
    const el = new Element('section', all);
    el.id = 'view-' + view;
    el.className = 'view';
    byId.set('view-' + view, el);
  }
  const context = vm.createContext({
    document,
    window: {},
    URL,
    console,
    Date,
    Math,
    JSON,
    Number,
    String,
    Array,
    Object,
    Set,
    Map,
    Error,
    Promise,
    setTimeout,
    clearTimeout,
    sessionStorage: {
      getItem: key => stored.get(key),
      setItem: (key, value) => stored.set(key, value),
      removeItem: key => stored.delete(key),
    },
    localStorage: {
      getItem: key => themeStored.get(key),
      setItem: (key, value) => themeStored.set(key, value),
      removeItem: key => themeStored.delete(key),
    },
    fetch() {
      throw new Error('Unexpected network request');
    },
    location: { origin: 'http://127.0.0.1:8098', reload() {} },
    confirm: () => false,
  });
  for (const script of ['providers.js', 'monitor.js', 'settings.js', 'app.js']) {
    vm.runInContext(readFileSync(new URL('../web/' + script, import.meta.url), 'utf8'), context, {
      filename: script,
    });
  }
  return { context, document, stored, themeStored, run: source => vm.runInContext(source, context) };
}

function allText(element) {
  const parts = [element.textContent ?? ''];
  for (const child of element.children ?? []) parts.push(allText(child));
  return parts.join(' ');
}

function seed(state) {
  return `state.providers = ${JSON.stringify(state.providers)};
    state.keys = ${JSON.stringify(state.keys || [])};
    renderChannels();
    renderChannelCounts();`;
}

const provider = (id, kind, name, extra = {}) => ({
  id, kind, name, base_url: 'https://example.com', enabled: false, timeout_seconds: 12, model: '', search_mode: '', ...extra,
});

test('safe links stay http(s) and model citations remain unverified text', () => {
  const b = browser();
  assert.equal(b.run(`safeLink('javascript:alert(1)')`), '#');
  assert.equal(b.run(`safeLink('data:text/html,test')`), '#');
  assert.equal(b.run(`safeLink('https://example.com/')`), 'https://example.com/');
  b.run(`renderRunResult({results:[{title:'<img src=x onerror=alert(1)>',url:'javascript:alert(1)',snippet:'<script>attack()</script>',basis:'model_citation',providers:['bing']}]})`);
  const text = allText(b.document.getElementById('run-results'));
  assert.match(text, /<img src=x onerror=alert\(1\)>/);
  assert.match(text, /<script>attack\(\)<\/script>/);
  assert.match(text, /模型提供，未核验/);
});

test('a routing decision is reported in plain text and its fallback is visible', () => {
  const b = browser();
  b.run(`renderRunResult({routing:{source:'decision_model',route:'api_search',providers:['tavily'],model:'drex-latest',confidence:0.86,max_results:4,degraded:false},results:[],attempts:[],warnings:[]})`);
  let text = allText(b.document.getElementById('run-results'));
  assert.match(text, /决策模型/);
  // The console shows the Chinese route name; the machine label stays available.
  assert.match(text, /API 检索/);
  assert.equal(b.run(`document.querySelector('.route-chip').getAttribute('title')`), 'api_search');
  assert.match(text, /tavily/);
  assert.match(text, /0\.86/);
  assert.equal(text.includes('已降级'), false);
  // A degraded route must say why, and the reason is rendered as text only.
  b.run(`renderRunResult({routing:{source:'default',providers:['bing'],degraded:true,reason:'<img src=x onerror=alert(1)>'},results:[]})`);
  text = allText(b.document.getElementById('run-results'));
  assert.match(text, /已降级/);
  assert.match(text, /<img src=x onerror=alert\(1\)>/);
  assert.match(allText(b.document.getElementById('notice')), /路由已降级/);
});

test('channels follow the console information architecture', () => {
  const b = browser();
  const providers = [
    provider('router', 'decision', '决策模型', { enabled: true, model: 'drex-latest' }),
    provider('tavily', 'tavily', 'Tavily'),
    provider('exa', 'exa', 'Exa'),
    provider('bing', 'bing', 'Bing RSS', { enabled: true }),
    provider('duckduckgo', 'duckduckgo', 'DuckDuckGo'),
    provider('brave', 'brave', 'Brave'),
    provider('searxng', 'searxng', 'SearXNG'),
    provider('xai', 'xai', 'Grok / xAI'),
    provider('grok-compatible', 'grok-compatible', 'Grok 中转'),
    provider('zhihu', 'zhihu', '知乎搜索'),
    provider('doubao', 'doubao', '豆包搜索'),
  ];
  b.run(seed({ providers }));
  // The four groups exist, in order, and each kind lands in exactly one of them.
  assert.equal(b.run(`CHANNEL_GROUPS.map(g => g.key).join(',')`), 'decision,llm,public,private');
  assert.equal(b.run(`channelOf('decision')`), 'decision');
  assert.equal(b.run(`channelOf('tavily')`), 'llm');
  assert.equal(b.run(`channelOf('bing')`), 'public');
  assert.equal(b.run(`channelOf('xai')`), 'private');
  assert.equal(b.run(`channelOf('zhihu')`), 'private');
  assert.equal(b.run(`channelOf('doubao')`), 'private');
  // Every provider is rendered exactly once, inside its own group.
  for (const id of providers.map(p => p.id)) {
    assert.equal(b.run(`document.querySelectorAll('[data-provider-id="${id}"]').length`), 1, id);
  }
  assert.match(allText(b.document.getElementById('group-private')), /Grok \/ xAI/);
  assert.match(allText(b.document.getElementById('group-private')), /知乎搜索/);
  assert.match(allText(b.document.getElementById('group-decision')), /不是搜索来源/);
  assert.equal(b.document.getElementById('count-public').textContent, '1/4');
});

test('provider and key controls render through safe DOM operations', () => {
  const b = browser();
  b.run(seed({
    providers: [provider('tavily', 'tavily', 'Tavily', { enabled: true })],
    keys: [{ id: 7, provider_id: 'tavily', label: '<script>label</script>', masked: '••••fake', enabled: true, cooldown_until: 0, weight: 1, max_concurrent: 2, in_flight: 0, uses: 2, successes: 1 }],
  }));
  const card = b.run(`document.querySelector('[data-provider-id="tavily"]')`);
  assert.equal(card.dataset.providerId, 'tavily');
  const text = allText(card);
  assert.match(text, /<script>label<\/script>/);
  assert.match(text, /重置并启用/);
  assert.match(text, /测试此 Key/);
  assert.match(text, /保存配置/);
});

test('an unauthorized response clears the session token and reopens login', async () => {
  const b = browser();
  // `state` is a top-level lexical binding of the console scripts, so read it
  // through the context rather than expecting a property on the sandbox.
  const state = b.run('state');
  state.token = 'stale-token';
  b.stored.set('sas-admin', 'stale-token');
  b.context.fetch = async () => ({ status: 401, ok: false, json: async () => ({ error: 'invalid token' }) });
  await assert.rejects(async () => b.run(`api('/api/admin/overview')`), /令牌无效/);
  assert.equal(b.stored.has('sas-admin'), false);
  assert.equal(state.token, '');
  assert.equal(b.document.getElementById('login-dialog').open, true);
});

test('navigation toggles exactly one view and marks the active item', () => {
  const b = browser();
  b.run(`setView('monitor')`);
  assert.equal(b.document.getElementById('view-monitor').hidden, false);
  assert.equal(b.document.getElementById('view-dashboard').hidden, true);
  assert.equal(b.document.getElementById('page-title').textContent, '服务监控');
  b.run(`setView('channels')`);
  assert.equal(b.document.getElementById('view-channels').hidden, false);
  assert.equal(b.document.getElementById('view-monitor').hidden, true);
  assert.match(b.document.getElementById('breadcrumb').textContent, /渠道/);
});

test('theme choice is applied to the document element and remembered', () => {
  const b = browser();
  b.run(`applyTheme('dark')`);
  assert.equal(b.document.documentElement.getAttribute('data-theme'), 'dark');
  assert.equal(b.themeStored.get('sas-theme'), 'dark');
  b.run(`applyTheme('light')`);
  assert.equal(b.document.documentElement.getAttribute('data-theme'), 'light');
});

test('a request record without details still renders a trace', () => {
  const b = browser();
  // Failed requests and cache hits can carry a null result; the trace must not
  // throw and must still show the recorded facts.
  b.run(`state.selectedLog = {id: 9, created_at: '2026-11-25T10:00:00Z', operation: 'fetch', query: 'http://127.0.0.1:18099/search', ok: false, elapsed_ms: 3, result_count: 0, details: {request_id: 'abc', status: 502, cache_hit: false, result: null}};
    renderTrace();`);
  const text = allText(b.document.getElementById('trace-body'));
  assert.match(text, /该记录没有服务商尝试/);
  assert.match(text, /502|abc/);
});

test('request trace renders attempts as text, with failures marked', () => {
  const b = browser();
  b.run(`state.selectedLog = {id: 3, created_at: '2026-11-25T10:00:00Z', operation: 'search', query: 'Go 并发', ok: false, elapsed_ms: 42, result_count: 0, details: {attempts: [{provider: 'bing', ok: false, error: '<b>boom</b>', elapsed_ms: 40, result_count: 0}], routing: {source: 'decision_model', route: 'web_general', providers: ['bing'], confidence: 0.9, degraded: false}}};
    renderTrace();`);
  const text = allText(b.document.getElementById('trace-body'));
  assert.match(text, /路由决策/);
  // Chinese name in the summary, machine label preserved in the raw record.
  assert.match(text, /通用网页/);
  assert.match(allText(b.document.getElementById('trace-raw')), /web_general/);
  assert.match(text, /<b>boom<\/b>/);
  assert.match(allText(b.document.getElementById('trace-raw')), /"provider": "bing"/);
});

test('a failed background refresh preserves the successful result and raw response', async () => {
  const b = browser();
  const field = id => b.document.getElementById(id);
  field('run-query').value = 'test search';
  field('run-op').value = 'search';
  field('run-domains').value = '';
  b.run('state').token = 'test';
  const result = { results: [{ title: 'First result', url: 'https://example.org/' }] };
  b.context.fetch = async path => path === '/v1/search'
    ? { status: 200, ok: true, json: async () => result }
    : { status: 503, ok: false, json: async () => ({ error: 'overview unavailable' }) };
  await b.run('runRequest()');
  assert.match(allText(field('run-results')), /First result/);
  assert.deepEqual(JSON.parse(field('run-raw').textContent), result);
  assert.match(field('notice').textContent, /仪表盘刷新失败/);
  assert.equal(field('run-submit').disabled, false);
});

test('a failed request still renders its own error without refreshing', async () => {
  const b = browser();
  const field = id => b.document.getElementById(id);
  field('run-query').value = 'test search';
  field('run-op').value = 'search';
  field('run-domains').value = '';
  const requests = [];
  b.context.fetch = async path => {
    requests.push(path);
    return { status: 500, ok: false, json: async () => ({ error: 'query failed' }) };
  };
  await b.run('runRequest()');
  assert.deepEqual(requests, ['/v1/search']);
  assert.match(field('run-raw').textContent, /query failed/);
  assert.match(field('notice').textContent, /query failed/);
});
