<h1 align="center">Codex Retry Proxy</h1>

<p align="center">
  面向 Codex CLI 的本地 HTTP/SSE 重试代理。
  <br>
  自动处理模型过载、上游网络中断及可重试的响应错误。
</p>

<p align="center">
  <a href="#快速开始">快速开始</a> ·
  <a href="#配置">配置</a> ·
  <a href="#流式模式">流式模式</a> ·
  <a href="#重试策略">重试策略</a> ·
  <a href="#日志">日志</a> ·
  <a href="#开发">开发</a>
</p>

Codex Retry Proxy 是一个使用 Go 编写的轻量级本地代理，适用于通过 ChatGPT 账号登录的 [Codex CLI](https://github.com/openai/codex)。它在 CLI 和官方后端之间处理可恢复的请求失败，并按本地配置自动重试，减少临时故障对工作流程的中断。

```text
                         HTTP/SSE                   HTTPS
Codex CLI ────────────► Codex Retry Proxy ────────────► chatgpt.com
                        127.0.0.1:8765
                        错误识别 / 重试 / 日志
```

## 特性

- **自动重试**：处理 HTTP 5xx、模型过载、上游连接异常及 SSE 提前结束等可恢复错误。
- **双流式模式**：缓存模式支持生成途中失败后的透明重试；实时模式保留流式输出体验。
- **模型一致性检查**：比较请求模型与服务端明确报告的响应模型，按规则处理不一致。
- **可配置退避**：支持有限或不限次数的重试、指数退避及随机抖动。
- **配置热更新**：无需重启即可调整重试参数、流式模式和日志开关。
- **阶段化日志**：记录请求发送、首次有效响应、重试及响应完成，便于定位故障。
- **独立可执行文件**：复用 Codex CLI 的登录状态，不需要额外 API Key，不修改 Codex 认证文件及会话数据。

## 快速开始

### 1. 获取并启动代理

发布后可从 [GitHub Releases](https://github.com/DinosaurEggs/codex-retry-proxy/releases) 下载对应系统和架构的压缩包（Windows、Linux、macOS，均提供 amd64 / arm64），解压到独立目录后运行可执行文件。下载目录中的 SHA256SUMS.txt 可用于校验压缩包。不需要安装 Go。

<details>
<summary>从源码构建</summary>

准备 Go 1.23.2 或以上版本及已登录 ChatGPT 账号的 Codex CLI。下载或克隆本仓库源码，在项目根目录执行对应平台的命令。

**Windows（PowerShell）**

```powershell
New-Item -ItemType Directory -Force "$env:USERPROFILE\codex-retry-proxy" | Out-Null
go build -trimpath -o "$env:USERPROFILE\codex-retry-proxy\codex-retry-proxy.exe" .
& "$env:USERPROFILE\codex-retry-proxy\codex-retry-proxy.exe"
```

**Linux / WSL（Bash）**

```bash
mkdir -p "$HOME/codex-retry-proxy"
go build -trimpath -o "$HOME/codex-retry-proxy/codex-retry-proxy" .
"$HOME/codex-retry-proxy/codex-retry-proxy"
```

</details>

首次启动会在可执行文件旁自动生成带中文注释的 `config.jsonc`。默认监听 `127.0.0.1:8765`，无需启动参数。建议代理与 Codex CLI 在同一系统环境中运行。

### 2. 配置 Codex CLI

将以下内容合并到 `~/.codex/config.toml`（Windows 下为 `%USERPROFILE%\.codex\config.toml`）：

```toml
model_provider = "codex-retry-proxy"

[model_providers.codex-retry-proxy]
name = "OpenAI"
base_url = "http://127.0.0.1:8765/backend-api/codex"
wire_api = "responses"
requires_openai_auth = true
supports_websockets = false
supports_standalone_web_search = true
stream_idle_timeout_ms = 3600000
```

如果已有 `model_provider`，直接修改原字段，并将其保留在第一个 TOML 表之前。保留原有模型选择及其他配置。

其中 `requires_openai_auth` 使 CLI 继续使用自身认证，`supports_websockets = false` 使用 HTTP/SSE 传输。`stream_idle_timeout_ms` 示例为一小时，它控制 CLI 的流式空闲超时，并非代理的重试时间上限。

### 3. 开始使用

保持代理运行，重启 Codex CLI 并开启一个新会话。代理控制台应出现请求及响应日志。已有会话可能保存旧 provider ID，恢复会话时不一定经过代理。

## 配置

编辑可执行文件同目录下的 `config.jsonc`：

```jsonc
{
  "port": 8765,
  "stream_mode": "buffered",
  "max_retries": 0,
  "retry_delay_ms": 100,
  "max_retry_delay_ms": 500,
  "debug": true,
  "config_reload_interval_ms": 1000
}
```

| 参数 | 默认值 | 说明 | 热更新 |
| --- | --- | --- | :---: |
| `port` | `8765` | 本地监听端口 | 否 |
| `stream_mode` | `"buffered"` | `buffered` 或 `realtime` | 是 |
| `max_retries` | `0` | 首次请求之外的最大重试次数，0 表示不限次数 | 是 |
| `retry_delay_ms` | `100` | 初始退避间隔（毫秒） | 是 |
| `max_retry_delay_ms` | `500` | 单次实际等待时间上限，包含随机抖动（毫秒） | 是 |
| `debug` | `true` | 输出请求各阶段及取消的调试日志 | 是 |
| `config_reload_interval_ms` | `1000` | 配置文件检查间隔（毫秒） | 是 |

配置支持独占一行的 `//` 注释，省略的字段采用默认值。有效变更对新请求生效，进行中的请求及其全部重试使用原配置快照。无效配置或读取失败时保留上一份有效配置。

## 流式模式

| | `buffered`（默认） | `realtime` |
| --- | --- | --- |
| 输出时机 | 完整接收单次模型响应后转发 | 首个非初始化事件到达后开始转发 |
| 流中途失败 | 可丢弃失败尝试并重新请求 | 已提交响应后不再重试 |
| 首次输出延迟 | 随响应长度增加 | 接近上游流式响应 |
| 内存占用 | 缓存单次响应 | 无需完整缓存 |

缓存模式保留原始 SSE 字节，缓存范围仅为单次模型请求，并非整轮 Agent 任务。实时模式先暂存 `response.created`、`response.in_progress` 和无数据帧，随后持续转发。一旦向 CLI 提交响应，不再透明重放，避免重复输出及工具调用。

普通非 SSE 响应完整接收后转发。其他 SSE 接口始终实时透传，仅在提交响应前支持传输异常重试。

## 重试策略

所有代理 HTTP API 使用同一套重试预算及退避算法。

| 场景 | 处理方式 |
| --- | --- |
| HTTP 500–599 | 重试 |
| HTTP 400–499（含 408、429） | 保留原始错误，不重试 |
| 上游连接失败、DNS、连接重置、读取超时 | 未提交响应时重试，HTTP 4xx 除外 |
| SSE 明确可重试错误 | 重试 |
| SSE 提前 EOF 或无法解析的完成事件 | 重试 |
| 明确的业务拒绝、额度不足、内容或安全策略错误 | 不重试 |
| `response.incomplete` | 保留原始响应，不重试 |
| 客户端取消、客户端读写失败、TLS 证书验证失败 | 不重试 |

上述重试均受配置预算及响应提交状态约束。等待时间采用指数退避和随机抖动，仅由本地配置决定，不使用上游 `Retry-After`。上游响应头等待和响应体无数据读取超时均为 300 秒。其他不可恢复的传输配置错误同样不重试。

<details>
<summary>完整 SSE 错误分类</summary>

生成与压缩 SSE 中，从 `error.code` 或 `response.error.code` 识别明确可重试错误：

- `server_is_overloaded`
- `policy_capacity_unavailable`
- `rate_limit_exceeded`
- `slow_down`

明确不重试的 SSE 错误码：

- `insufficient_quota`、`credit_balance_exhausted`、`organization_usage_limit_exceeded`、`usage_limit_reached`、`usage_not_included`、`api_key_spend_limit_exceeded`、`project_spend_limit_exceeded`、`organization_spend_limit_exceeded`、`budget_reached`。
- `context_length_exceeded`、`invalid_prompt`、`invalid_access_program`、`unsupported_access_program`、`access_program_not_enabled`、`model_not_found`、`inference_hook_denied`、`content_policy_violation`、`misalignment_policy_violation`、`cyber_policy`、`bio_policy`、`flex_unavailable`。
- `audio_too_large`、`audio_too_short`、`invalid_audio`、`invalid_audio_data`、`invalid_audio_format`、`missing_audio_sample_rate`。

`response.failed` 在未匹配明确终止性错误码时默认重试，包括错误码缺失的情况。未知的普通 `error` 事件和无法解析的普通 JSON 帧不单独触发重试；如果流随后提前结束，则按 EOF 规则处理。生成 SSE 收到可解析的 `response.completed` 才视为成功，明确终止事件之后的 EOF 不再触发重试。

生成接口的成功响应直接按 SSE 解析，不依赖 Content-Type；上下文压缩接口按照响应媒体类型区分 SSE 与普通 JSON。

</details>

### 模型一致性

生成与压缩请求从 JSON 的 `model` 字段读取请求模型，支持 Zstd 压缩请求。响应模型取自 HTTP `OpenAI-Model` 响应头，以及 SSE 嵌套或顶层响应头中的 `OpenAI-Model` / `X-OpenAI-Model`。

当两个标识均存在且不同，缓存模式在完整成功响应提交前比较最后一次明确报告的模型，实时模式在输出前检查，已提交后仅告警。非 SSE 压缩响应在完整成功接收后检查。模型缺失不触发重试，明确终止性业务错误和 HTTP 4xx 优先保留。

该检查仅比较服务端公开的模型标识，不能验证实际运行的内部模型或推理能力，也不解析模型别名。

## 日志

开启 `debug` 时，一次发生过载重试的请求可能产生以下日志（示例耗时）：

```text
[DEBUG] [000001] 请求开始，方法=POST，路径="/backend-api/codex/responses"，请求模型="example"
[DEBUG] [000001] 请求发送成功，耗时=23ms
[WARN] [000001] 模型过载，状态码=200，错误码="server_is_overloaded"，重试次数=1，等待时间=112ms
[DEBUG] [000001] 请求发送成功，耗时=20ms
[DEBUG] [000001] 模型开始响应，状态码=200，响应模型="example"，耗时=1.235s
[INFO] [000001] 响应完成，重试次数=1，耗时=9.234s
```

同一客户端请求的所有尝试使用相同编号。缓存模式只为最终保留的成功响应输出开始响应日志，耗时仍取实际首次输出时间。实时模式在有效输出时记录。

| 阶段 | 耗时口径 |
| --- | --- |
| 请求发送成功 | 单次尝试开始至 HTTP 请求写入完成 |
| 模型开始响应 | 发送完成至首个有效输出事件；无输出时采用有效完成事件 |
| 响应完成 | 客户端请求总耗时，包含重试及等待 |

普通 HTTP API 使用“开始响应”，以收到响应头的时间作为首次响应时间；其他流式 API 以首次有效读取为准。未观察到发送完成时省略首响耗时。关闭 `debug` 后仍记录重试、重试后的成功、请求失败及启动日志。有限重试显示 `1/10`，不限次数仅显示 `1`。

网络异常直接记录具体异常，例如 `SSE 流提前结束 (EOF)`；API 错误码只记录上游实际返回的值。日志不记录认证头、查询参数或请求及响应正文。

## 常见问题

**是否会改变我的登录状态或模型设置？**

代理透传原始认证、请求体、模型和查询参数。Codex CLI 仍负责登录及令牌刷新，无需读取 `auth.json` 或修改会话数据库。代理固定转发到 `https://chatgpt.com`，仅监听本机回环地址。

**为什么开启缓存模式后等待时间变长？**

代理需要接收完整的单次 SSE 响应后才能确认其是否需要重试。响应越长，首字节等待时间及内存占用可能越大。可以切换至 `realtime`，但已输出的失败响应不能重新请求。

**不限次数是否意味着请求一定成功？**

不是。CLI 的独立超时、客户端取消和不可重试错误仍然会终止处理。达到配置重试上限后返回最后一次错误响应；没有完整响应的传输失败可能返回 502，已经提交响应时可能中断连接。重试可能增加模型使用量，普通写入请求也可能重复执行，代理不保证上游操作幂等。

**为什么 Codex 没有经过代理？如何恢复直连？**

确认代理已经启动、端口与 `base_url` 一致，并检查项目配置或环境变量是否覆盖 provider。修改 provider 后使用新会话验证。恢复直连时将 `model_provider` 改回原值（通常为 `openai`），或删除新增的 provider 配置，再重启 CLI。

**是否支持 WebSocket？**

目前仅支持 HTTP/SSE 代理和重试，不提供 WebSocket 级重试。缓存或退避过程中不注入伪造 SSE 事件或心跳。

## 开发

```bash
go test -count=1 ./...
go vet ./...
```

当前已通过 Windows 构建、全量单元测试及 Go Vet。测试使用本地模拟上游，无需真实账号凭据。Linux / WSL 构建及真实 Codex CLI 端到端运行尚未进行完整验证。

欢迎通过 GitHub Issues 反馈问题，附上 Codex CLI 版本、代理配置、错误码及必要的脱敏日志。项目结构、开发规范及构建部署约定见 [AGENTS.md](AGENTS.md)。

## 参考

重试和模型识别规则参考 [OpenAI Codex](https://github.com/openai/codex) 的实现：

- [Model provider](https://github.com/openai/codex/blob/main/codex-rs/model-provider-info/src/lib.rs)
- [HTTP retry](https://github.com/openai/codex/blob/main/codex-rs/codex-client/src/retry.rs)
- [Responses SSE](https://github.com/openai/codex/blob/main/codex-rs/codex-api/src/sse/responses.rs) · [SSE errors](https://github.com/openai/codex/blob/main/codex-rs/codex-api/src/sse/responses_error.rs)
- [Provider errors](https://github.com/openai/codex/blob/main/codex-rs/codex-api/src/error.rs) · [Protocol errors](https://github.com/openai/codex/blob/main/codex-rs/protocol/src/error.rs)

本项目为独立的第三方工具，与 OpenAI 无官方关联。
