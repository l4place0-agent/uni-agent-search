# 覆盖率与合并检查

## 覆盖率比较

Linux 任务比较整个 Go 模块中已执行语句占全部语句的比例。候选版本必须同时达到目标版本的覆盖率和初始下限 1611/2074（约 77.6760%）。比较使用精确分数。执行次数和显示精度均不影响判定。该指标不包含浏览器、Python 或脚本覆盖率，也不约束单包覆盖率。

| 事件 | 参考版本 |
| --- | --- |
| 拉取请求 | 事件中的目标分支提交 |
| 合并队列检查 | 队列对应的目标提交 |
| 向 main 推送 | 推送前的 main 提交 |
| 其他推送或手动运行 | 运行时检出的 main |

初始 main 提交 `1b86156` 的额度测试会在北京时间午夜前误报。仅对这个已测量的提交复用初始数据。其余参考版本在单独的检出目录执行同一条 Go 测试命令。参考测试失败或覆盖率文件无效时检查失败。候选覆盖率文件在比较前上传，失败时仍可下载检查。

在与 CI 一致的 Linux 环境中运行以下命令。`BASE_DIR` 指向单独检出的目标提交。

```sh
set -e
out=$(mktemp -d)
go test -count=1 -race -coverprofile="$out/current.out" ./...
(cd "${BASE_DIR:?set BASE_DIR to a separate checkout}" && go test -count=1 -race -coverprofile="$out/base.out" ./...)
python3 scripts/coverage_gate.py "$out/current.out" --base "$out/base.out"
```

省略 `--base` 只检查初始下限。退出码 0 表示通过，1 表示覆盖率下降，2 表示参数或输入文件无效。用 `go tool cover -func="$out/current.out"` 定位未覆盖的函数。

## 搜索并发与性能

Linux 和 Windows 测试用本地上游阻塞首次请求，让同一查询填满 16 个执行槽。单个密钥并发上限为 1 时，16 个调用应各自拿到结果且只发起一次上游检索。另行验证等待者取消、首个请求断线、空结果和存储错误。真实服务的 [E2E](../e2e/README.md) 验证不同查询之间的隔离、过载恢复和清缓存时旧请求的处理。

Linux 任务在同一台运行器上分别编译参考版本和候选版本。通过 Go 的 `-overlay` 让参考版本使用同一份基准测试文件。两版交替先后顺序，各执行 4 轮，固定 `GOMAXPROCS=4`。摘要列出耗时、内存分配字节和分配次数的中位数。原始样本在 `search-bench` 产物中保留 7 天。

| 用例 | 计量范围 |
| --- | --- |
| Fusion/2x10、Fusion/8x20 | 分别合并 2×10 和 8×20 条结果。一半链接去掉跟踪参数后跨源重合。 |
| Search/Hit、Search/HitParallel | 预热后串行或并发调用 HTTP 处理器，包含鉴权、序列化和 SQLite 日志。缓存命中不得访问上游。 |
| Search/Refresh | 每次强制刷新，包含本机 HTTP 往返和密钥调度。每个请求恰好访问一次模拟上游。 |

并行用例的每次操作耗时是吞吐量的倒数。单次 CI 耗时波动只作观察，基准执行失败、调用次数不符或样本缺失会让 CI 失败。所有上游都在本机，不测真实供应商的网络延迟。

在 Linux 上复跑时，将 `BASE_DIR` 设为参考提交的独立检出目录。

```sh
go test -race -count=20 -run '^TestConcurrentSearch' ./internal/app
python3 scripts/benchmark_search.py --base "$BASE_DIR" --output "$(mktemp -d)"
```

## 服务商冒烟测试

[Provider smoke](../.github/workflows/provider-smoke.yml) 单独检查 Bing RSS 和 DuckDuckGo。它不参与合并检查。上游限流或验证页会让当次检查失败，常规 CI 和 E2E 仍使用模拟上游。

工作流进入默认分支后，可选以下方式。

| 操作 | 配置 |
| --- | --- |
| 手动运行一次 | 在 Actions → Provider smoke → Run workflow 选默认分支和一个来源，或选 `both`。无需设置仓库变量。 |
| 每天运行 | 在 Settings → Secrets and variables → Actions → Variables 中添加仓库变量 `UAS_SMOKE_PROVIDERS`，值为 `bing`、`duckduckgo` 或 `both`。计划时间为北京时间 09:17（UTC 01:17）。 |
| 停止定时访问 | 删除该变量。变量为空时定时作业跳过。其他非空值会让作业在发出搜索请求前失败。 |

每次检查创建临时 SQLite 数据库和临时令牌。测试通过进程内的 `POST /v1/search` 分别指定来源，跳过缓存，只允许向每个选中来源的默认 HTTPS 地址发送一次固定查询 `Go programming language documentation`。每个来源默认超时 12 秒，不跟随重定向，不抓取结果页，不使用服务商密钥。

检查要求每次搜索成功、保留指定来源、返回 1 至 3 条带标题、HTTP(S) 链接和来源排名的结果。选择 `both` 时，无论首个来源是否成功都会检查第二个来源，任一失败会让作业失败。作业摘要列出运行模式、来源、状态、结果数和耗时。HTTP 429 表示限流。若上游返回 2xx 但结果为空，检查是否出现验证页或上游格式变更。通过只说明当次请求和解析成功，不衡量结果相关性。

在仓库根目录复跑离线样本和故障测试。常规 `go test ./...` 不包含联网入口。

```sh
bash scripts/provider_smoke.sh offline
go test -race -count=1 -run '^TestProviderSmoke' ./internal/app
```

以下命令会实际访问两个外部搜索服务。

```sh
UAS_SMOKE_PROVIDERS=both bash scripts/provider_smoke.sh live
```

## 配置 main 必需检查

[规则文件](../.github/rulesets/main.json)只作用于 `refs/heads/main`。启用后，合并前须基于最新目标分支通过以下三个 GitHub Actions 检查。

- `Linux tests and coverage`
- `Windows tests`
- `Go server, clients and Chromium`

提交 JSON 文件不会自动修改 GitHub 设置。请先确认三个名称都已出现在待合并版本的检查结果中。仓库管理员可以在 Settings → Rules → Rulesets 导入 JSON，或在已登录管理员账号的仓库目录首次执行以下命令。已有同名规则时编辑原规则，避免重复创建。

```sh
gh api --method POST repos/{owner}/{repo}/rulesets --input .github/rulesets/main.json
gh api repos/{owner}/{repo}/rules/branches/main --jq '.[] | select(.type=="required_status_checks") | .parameters'
```

核对返回的检查名称、来源和严格模式。三个检查的来源均为 GitHub Actions（应用 ID 15368）。更改工作流的任务名称时应同步调整线上规则和 JSON。工作流本身无需管理员令牌。
