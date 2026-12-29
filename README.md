# Uni Agent Search

面向 Agent 的自托管搜索服务。Go 服务端包含 Web 控制台；客户端是可随 Skill 分发的 sh/pwsh 脚本。

v0.4.0 提供 Bing RSS / DuckDuckGo 免 Key 搜索，Tavily、Brave、Exa、知乎搜索、豆包搜索 API，Grok / xAI 官方 Responses 联网搜索、Grok 兼容中转 Chat Completions，以及自建 SearXNG JSON 搜索。多服务商并行检索，URL 去重并保留排名来源；Bing/DDG 按相关组降低重复加分。API Key 池使用加权轮询，支持并发上限、429 冷却、401/403 停用及单请求最多 3 个 Key 尝试。服务商网络错误和 5xx 不轮番重试全部 Key。可选接入外部**决策模型**（Nace Drex）把 Agent 的问题自动路由到最合适的检索路径，未配置时行为与之前完全一致。

## 自动验证

推送、拉取请求和合并队列检查会并行触发两条 GitHub Actions 工作流。同一工作流在相同分支或拉取请求上的新运行会取消旧运行。两条工作流也支持手动运行。

| 工作流 | 检查范围 | 结果 |
| --- | --- | --- |
| [CI](.github/workflows/ci.yml) | Linux Go 竞态检测、覆盖率、搜索性能对比、静态检查、DOM 合约、脚本与部署模拟，以及 Windows 完整 Go 测试和禁止跳过检查 | 作业摘要、覆盖率文件和基准原始数据 |
| [E2E](.github/workflows/e2e.yml) | 启动 Go 服务，使用隔离的 SQLite、模拟上游、sh、PowerShell 和 Chromium 检查完整请求链路 | JUnit 结果和失败时的页面截图 |

两条工作流只需读取仓库，产物保留 7 天。无需真实服务商密钥。详见[覆盖率与合并检查](docs/ci.md)和[本地复跑与验收范围](e2e/README.md)。

另有独立的 [Provider smoke](.github/workflows/provider-smoke.yml) 可从默认分支手动检查 Bing RSS 和 DuckDuckGo。定时访问默认关闭，常规 CI 只回放离线样本。详见[服务商冒烟测试](docs/ci.md#服务商冒烟测试)。

## 本地运行

```sh
go test ./...
go run ./cmd/server
```

打开 `http://localhost:8080`。首次启动在 `data/credentials.json` 生成独立的 `admin_token` 和 `client_token`。`data/master.key` 用于 AES-GCM 加密数据库中的服务商 Key；备份时必须同时保留数据库和 master.key。密钥文件与数据库位于同一信任边界，不能代替磁盘访问控制。`master.key` 与 `credentials.json` 在创建时和每次启动时都会被收窄为「仅所有者可读」：POSIX 上是 0600，Windows 上是断开继承、只授所有者 / SYSTEM / Administrators 的 DACL（Windows 会忽略 0600 模式位）；收窄失败则拒绝启动。数据文件属主与进程 uid 不一致时（例如宿主 `root:root` 挂进容器里的 uid 10001），启动会直接失败并打印当前属主、服务运行的 uid:gid 与可直接执行的 `chown -R <uid>:<gid> <数据目录>`，不会降级为告警继续运行。

```sh
docker compose up -d --build
```

Compose 默认监听 `127.0.0.1:8098`。WSLC 远程部署方式见 [deploy/README.md](deploy/README.md)。

## 控制台

打开实例根路径即控制台（admin token 登录），侧边栏四个入口：

- **仪表盘**：运行状态、四项指标、路由状态、渠道健康、快速检索（搜索 / 只看路由 / 读取网页）与最近请求。
- **渠道**：统一服务商配置页，展开后分四类子入口——决策模型、LLM 引擎（Tavily / Exa）、公域搜索能力（Bing / Brave / DuckDuckGo / SearXNG）、私域搜索能力（Grok / X、豆包、知乎）。每类下按服务商展开配置接口、模型与独立 Key 池。
- **服务监控**：请求日志（可过滤）、请求链路（逐次服务商尝试、耗时条与路由决策）、运行状态（存活与就绪探测、进程计数）。
- **配置**：外观（跟随系统 / 浅色 / 深色）、缓存清空、Agent 接入片段、会话与安全说明。

前端是零构建的原生 ES + CSS，`go:embed` 直接分发；图标是内联 SVG（含 hover 形变），不引用任何 CDN，也不使用内联脚本或内联样式——服务端的 CSP（`script-src 'self'`、`style-src 'self'`）始终生效。

## 客户端

```sh
export SAS_URL=http://localhost:8098
export SAS_TOKEN_FILE=/path/to/client-token
sh skills/uni-agent-search/scripts/uas.sh search "Go graceful shutdown" --max-results 6
sh skills/uni-agent-search/scripts/uas.sh fetch https://go.dev/doc/
```

Windows PowerShell 7：

```powershell
$env:SAS_URL='http://localhost:8098'
$env:SAS_TOKEN_FILE='C:\path\client-token'
pwsh -NoProfile -File skills/uni-agent-search/scripts/uas.ps1 search 'Go graceful shutdown'
```

sh 客户端依赖 curl、jq。将整个 `skills/uni-agent-search` 目录复制到 Agent 的 Skill 目录即可，CLI 使用手册在 [SKILL.md](skills/uni-agent-search/SKILL.md)。

改名后的上游为 https://github.com/l4place0-agent/uni-agent-search 。现有 `SAS_*` 环境变量、`sas-server` 构建产物名及 `sas-data` 数据卷保留兼容，不需要重置令牌或数据库。已有部署请先阅读 [改名迁移说明](docs/rename-migration.md)，不要直接在新目录运行 Compose 创建空数据卷。架构审计见 [architecture-audit.md](docs/architecture-audit.md)。

## API

| 接口 | 鉴权 | 用途 |
| --- | --- | --- |
| `GET /healthz` | 无 | 健康检查 |
| `GET /v1/capabilities` | Client/Admin Bearer token | 能力、服务商与路由状态 |
| `POST /v1/search` | Client/Admin Bearer token | 搜索与融合 |
| `POST /v1/route` | Client/Admin Bearer token | 只返回路由决策，不执行检索 |
| `POST /v1/fetch` | Client/Admin Bearer token | 读取公开 HTML / 文本 |
| `/api/admin/*` | Admin Bearer token | 面板管理接口 |

搜索输入示例：`{"query":"Go HTTP server","max_results":8,"providers":["tavily"],"include_domains":["go.dev"],"no_cache":false}`。不传 providers 时使用所有启用的服务商；配置并启用了决策模型后，改为由它选择一条候选路径（见下文「决策模型与自动路由」）。`route` 可取 `auto`（默认）或 `all`，与 `providers` 互斥。没有结果时返回 HTTP 502 和完整尝试记录；部分成功返回结果及 warnings。查询最长 2000 个字符（按字符计，不按字节）；某个服务商因此需要缩短查询时（如 Brave 的 400 字符上限），该次 attempt 会带 `degraded` 说明，面板同时提示，不静默改动检索条件。

读取输入示例：`{"url":"https://go.dev/doc/","focus":"modules","offset":0,"limit":16000}`。正文按字符窗口返回，可用 next_offset 继续读取；每次会重新抓取，页面可能变化。读取请求阻止本地、私网、保留地址和重定向绕过。

管理面板按服务商展开配置接口地址、模型、启停状态和独立 Key 池。支持一行一个 Key 批量添加并去重，修改标签、轮询权重与并发，就地替换 Key、重置冷却、测试指定 Key，并查看最近请求。批量写入为原子操作，重复或非法 Key 会回滚整个请求。连接测试会实际调用上游并可能计费。服务商 Key 不通过 API 返回。

## 健康检查与运行诊断

- `/healthz` 是存活检查，保持旧客户端兼容；`/readyz` 检查数据库可读与 Key 状态持久化是否正常，失败返回 503。两者返回当前进程的 `instance_id`，它不是凭据，重启后变化。
- Key 状态写入失败后暂停 Key 调度，避免继续使用可能已失效/限流的凭据；排除存储故障后重启。记录日志写失败会输出脱敏告警，不虚构落库成功。
- 搜索/读取入口包括缓存命中、鉴权失败、并发拒绝与抓取失败在内，每次记录一次。管理概览保留 2000 条窗口统计，另有 `traffic_since_start` 启动以来计数；结构化运行日志只记录 request ID、状态、耗时和安全错误类别。
- WSLC 升级、inspect 保真和恢复计划见 [deploy/README.md](deploy/README.md)；代码职责与验证层次见 [docs/code-boundaries.md](docs/code-boundaries.md)。

## MVP 边界

- 融合分仅用于排序，未经过真实相关性数据集校准。结果是搜索摘录，不能直接视为事实验证。
- 决策模型（可选）只做路径分类：它的概率没有在本服务的检索数据上校准，路由表也没有用相关性数据集评估过；`0.40` 置信度门槛是保守起点。它不判断内容真假，也不改变 `basis=model_citation` 的未核验语义。未配置时服务行为与之前一致。
- 免 Key 引擎可能限流或返回挑战页；可在面板配置 API 服务商。没有附带用户的搜索服务商 Key。
- 暂不支持 PDF、登录态网页、浏览器渲染、定时研究或服务端 Agent 自主研究循环。
- Key 调度状态保存在 SQLite；执行中的并发和轮询游标为单实例内存状态。部署为一个服务实例；共享账户额度、每分钟配额和计费额度不在 MVP 调度范围。
- 收到 SIGTERM/中断后停止接收新请求，最多排空 10 秒（不保证完成最长 90 秒搜索）；超时取消请求并关闭连接，再等待最多 5 秒收尾后释放数据库。若仍有 handler 无法结束，非零退出。容器/服务管理器的停止宽限期应大于 15 秒，否则可能在收尾前被外部强杀。
- 搜索缓存 5 分钟，降级结果 30 秒；最多 200 项。操作记录最多约 2,000 条，并保存问题/URL，不记录 Key 或上游错误正文。
- 同一实例内，路由选择完成后，使用相同查询、筛选条件、结果上限、服务商集合和配置版本的并发搜索可以共享一次正在执行的检索。每个请求独立占用执行槽并记录日志。只有读到已写入的缓存才标记 `cache_hit`。设置 `no_cache: true` 会单独检索并在成功时更新缓存。清空缓存后，新请求不会等待旧版本的检索。
- 管理令牌与调用令牌可分别通过 `SAS_ADMIN_TOKEN`、`SAS_CLIENT_TOKEN` 覆盖；至少 24 字符且必须不同。环境变量覆盖时 credentials.json 保留的是初始令牌。

## 实现参考

架构调研参考 [Smart Search](https://github.com/konbakuyomu/smartsearch) 和 [SearchBoost](https://github.com/Mr-remon219/search-boost)。本项目独立实现，未复制其源码。

## Grok 接入

- **Grok / xAI 官方**（provider ID `xai`）：调用 `/v1/responses`，发送官方 `web_search` / `x_search` 工具，模型与搜索范围可在服务商配置中修改。
- **Grok / 兼容中转**（`grok-compatible`）：调用 `/chat/completions`，显式发送 tools: [{type: "web_search"}]，仅开启网页搜索，要求中转支持此工具。中转没有联网或没有返回可引用来源时，不会把普通聊天回答冒充搜索结果。请求按来源返回 JSON，保留标题、摘要、作者 author、发布时间 published_at；这些内容仍是模型提供的未核验信息（basis=model_citation），不是页面抓取正文。
- 两种 Grok 路由都返回 `basis=model_citation` 的引用候选，不能当成来源正文。普通搜索摘录仍为 `search_extract`，混合结果优先保留实际搜索摘录。
- SearXNG（`searxng`）不需要 Key，需在实例启用 JSON 格式。
- Grok 默认停用，需要用户填写有效 Key 和账户可用模型；默认模型名称可以修改。搜索总体超时 90 秒，客户端超时 100 秒，服务商超时可配置为 2–75 秒。

接口依据：[xAI Web Search](https://docs.x.ai/developers/tools/web-search)、[xAI Citations](https://docs.x.ai/developers/tools/citations)、[SearXNG Search API](https://docs.searxng.org/dev/search_api.html)。

## 知乎与豆包接入

两者都是 HTTP 200 + 业务码，错误分类集中在 `internal/app/provider_errors.go`，走同一套 Key 池、并发上限、冷却与停用逻辑。

- **知乎搜索**（`zhihu`）：`GET {base}/api/v1/content/zhihu_search?Query=&Count=`，头带 `Authorization: Bearer <Access Secret>` 与秒级 `X-Request-Timestamp`。单次最多 10 条。`20001` 鉴权失败停用 Key；`30001` 先查 `/api/v1/quota`（不消耗额度）：剩余为 0 判为当日额度耗尽、冷却到次日 0 点；额度接口不可用时退化为 5 分钟冷却（不把可能耗尽的额度当一分钟限流反复重试）；剩余充足则按限流冷却 60 秒。`10001` 参数错误不重试。
- **豆包搜索**（`doubao`，火山引擎「联网搜索」Custom 版）：`POST {base}/search_api/web_search`，头带 `Authorization: Bearer <API Key>`，请求 `SearchType=web`、`Count<=50`、`Filter.NeedUrl=true`。摘要优先取 `Summary`（500–1000 字，适合 Agent），没有则退回 `Snippet`。`700429` 与 HTTP 429 按限流冷却（尊重 `Retry-After`）；`10406` 冷却到下月 1 日，`10412`（订阅套餐额度不足，套餐按月计费且接口不返回重置时间）同样冷却到下月 1 日，`10410/10408/10409` 冷却 24 小时；`700901/10401` 停用 Key。
- 额度耗尽是账户状态而不是坏凭据：Key 保持启用、只做长冷却，不会进入「换 Key 短冷却重试」的路径。
- 知乎直答（生成式回答）暂未接入：它带生成不是纯检索，单独评估。

接口依据：[知乎开放平台文档](https://developer.zhihu.com/docs)、[豆包搜索 Custom 版 API](https://docs.volcengine.com/docs/zh/networked-search/networked-search.md)。

## 决策模型与自动路由

可选接入外部决策模型 [Nace Drex](https://console.nace.ai/docs/drex)，把「这个问题该走哪条检索路径」交给它判断。它只做分类，不检索、不再写检索词。

- **配置**：管理面板里的「决策模型 / Drex」默认停用。填写根地址（默认 `https://console.nace.ai`）、`nace_sk_` 开头的 Key 和模型名（`drex-latest` 或固定版本如 `drex-max-v1.1`），启用后生效；可用面板的「测试」按一次真实分类验证凭据。
- **行为**：未指定 `providers` 的搜索会先问它选一条候选路径，然后只调用该路径上的服务商。指定 `providers` 或传 `route: "all"` 时不咨询模型。
- **候选路径**：`web_general`、`api_search`、`cn_ecosystem`、`social_realtime`、`research_deep`、`keyless_only`，由服务端按当前可用服务商动态生成；模型只能在候选标签里选，标签到服务商的映射在代码里（`internal/app/router.go`）。
- **降级**：模型未配置、超时、返回非法响应、返回未知标签或置信度低于 0.40 时，一律退回「全部启用的服务商」（含没配 Key 或 Key 冷却中的，它们照常出现在 `attempts`），在响应 `routing` 里标注 `degraded` 与原因；搜索本身不会因此失败。
- **可解释**：`/v1/search` 的每个响应都带 `routing`（来源、路由、服务商、置信度、概率、耗时、降级原因）；`POST /v1/route` 只返回决策与候选集，不消耗检索额度（仍会消耗决策额度）。
- **成本**：按输入 token 计费，一次路由几百 token；相同问题 5 分钟内复用决策，配置变更会立即失效。决策调用有 10 秒硬上限，不会占用检索的搜索预算。

接口形态、模型名、价格与 token 量都按官方文档实现和估算，**尚未用真实账号调用验证过**；测试全部基于离线假上游。设计取舍、降级矩阵、错误码映射与未验证边界见 [决策模型与自动路由](docs/routing.md)。
