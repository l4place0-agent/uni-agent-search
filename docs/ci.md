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
