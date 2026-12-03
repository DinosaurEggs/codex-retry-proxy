# AGENTS.md

## 项目概况

Codex Retry Proxy 是面向 ChatGPT 账号登录的 Codex CLI 的本地 HTTP/SSE 重试代理。默认监听 127.0.0.1:8765，默认上游基础地址为 https://chatgpt.com/backend-api/codex，可通过 base_url 配置。项目使用 Go 1.23.2 或以上版本，优先使用标准库；目前唯一第三方依赖 github.com/klauspost/compress v1.18.4 用于读取 Zstd 压缩请求的模型元数据。

README.md 面向 GitHub 用户，本文面向开发者及编码 Agent。修改前读取相关实现与测试，以当前源码为准；除非用户明确要求改变行为，否则保留已有接口、配置、日志及请求处理效果。

## 目录结构

| 路径 | 职责 |
| --- | --- |
| main.go | 程序入口、配置加载、HTTP 服务及传输层初始化 |
| internal/config/config.go | 配置定义、默认值、JSONC 读取、解析与自动生成 |
| internal/logging/logger.go | 日志等级过滤、平台日志路径、控制台和文件输出及热切换 |
| internal/proxy/proxy.go | 请求状态、统一重试调度及单次请求执行 |
| internal/proxy/transport.go | 上游请求构造、HTTP 头处理及响应读取超时 |
| internal/proxy/response.go | 普通 HTTP 响应与非 Codex SSE 转发 |
| internal/proxy/retry.go | 传输异常分类、指数退避与可取消等待 |
| internal/proxy/sse.go | SSE 帧解析、事件分类及缓存与实时转发 |
| internal/proxy/model.go | 请求模型、思考等级与响应模型提取、模型一致性检查 |
| internal/proxy/logging.go | 请求各阶段、重试及最终结果日志 |
| internal/proxy/config_reload.go | 配置文件热更新与配置快照发布 |
| build/windows/ | Windows 绿色版交互式构建脚本 |
| build/linux/ | Linux 绿色版交互式构建脚本 |
| build/macos/ | macOS 绿色版交互式构建脚本 |
| .github/workflows/ci.yml | 手动触发 Windows、Linux、macOS 测试与静态检查，可被发布流程调用 |
| .github/workflows/release.yml | 手动发布指定版本，测试通过后交叉编译、打包及发布 |
| packaging/windows/ | Inno Setup 安装器、EXE 图标资源配置及 Windows 发行包构建脚本 |
| packaging/linux/ | nFPM 配置及 Linux 发行包构建脚本 |
| packaging/macos/ | pkgbuild 安装包及 macOS 发行包构建脚本 |
| assets/ | 三平台共用的应用图标 PNG 和 Windows ICO |

测试文件使用 _test.go 后缀，与对应源码位于同一个 Go 包，允许直接测试未导出的内部实现。保持单一程序入口和现有 internal 包边界，不为简单逻辑新增无必要的包、接口或抽象层。

## 构建、测试与部署

在项目根目录执行：

```bash
go test -count=1 ./...
go vet ./...
```

Windows 原开发环境的 Go SDK 位于 F:\Programs\Go\1.27\bin\go.exe。若未配置 PATH，使用该绝对路径执行上述命令。各平台的交互式构建使用 build/ 下对应平台的脚本，依次选择 Go 位置和输出目录，默认从 PATH 查找 Go 并输出到对应脚本目录。本地部署可运行 build/windows/build.cmd 并输入 F:\Programs\codex-retry-proxy 作为输出目录。本地与 Release 的 Windows 构建共用 packaging/windows/generate-icon.cmd，使用固定版本 go-winres 生成图标资源并在构建后清理临时 .syso 文件。

- 交互式构建的默认产物及对应运行配置位于 build/ 下的平台目录，由 Git 忽略。其他构建产物与运行配置放在源码目录之外。绿色版在可执行文件同目录生成 config.jsonc；安装版通过 -ldflags "-X main.installMode=installed" 构建，使用 os.UserConfigDir() 下的 codex-retry-proxy/config.jsonc。安装、升级及卸载不得覆盖或删除用户配置。Windows 安装器仅管理自身添加的快捷方式及当前用户 PATH 条目。
- 安装版桌面入口统一启动可见终端中的代理进程。Windows 开始菜单与桌面快捷方式及 PATH 均可选；Linux 安装标准 .desktop 文件及 hicolor 图标，不判断桌面环境且不引入图形依赖；macOS 安装 Applications 下的 .app 启动入口，通过 Terminal 运行 /usr/local/bin/codex-retry-proxy。保留所有平台的命令行启动方式。
- 修改后运行相关测试、全量单元测试及 Go Vet。涉及部署时验证构建结果；如果代理正在运行，不擅自停止进程或覆盖正在使用的 EXE。
- 测试使用本地模拟上游，不使用真实账号凭据，不修改用户 Codex 配置、认证文件、会话数据或外部系统。
- Git 仅纳入源码、测试、文档和项目构建文件；.idea、*.iml、运行配置、日志及编译产物由 .gitignore 排除。
- 未经用户授权不提交、推送或发布。
- GitHub Actions 的 CI 和 Release 均由 workflow_dispatch 手动触发，不在每次提交时自动运行。Release 默认版本为 v1.2.0，后续填写实际版本标签；发布前调用 CI，使用 Go 1.27.4 构建三个平台的 amd64 / arm64 绿色版和安装版。绿色版均提供 ZIP，Linux 与 macOS 另提供 TAR.GZ；安装包分别使用 Inno Setup、nFPM 和 pkgbuild 构建，最终统一生成 SHA256SUMS.txt。发布包不包含运行配置，已有标签不得强制覆盖。
- 从 Actions 网页手动启动 Release 时，可以选择 master 分支。已有版本标签时，测试、打包和发布均使用该标签对应的提交；发布新版本时使用手动运行所选分支或引用的提交，发布阶段为该提交创建标签。

## 编码规范

- 优先复用 Go 标准库及现有实现，仅在明确需求下引入依赖。保持函数职责清晰、控制分支简洁，避免多余状态、重复校验、推测性的兜底和兼容逻辑。
- Go 代码统一使用 4 个空格缩进，JSONC 使用 2 个空格缩进，不使用 Tab。若执行 gofmt，保存前将格式化缩进中的 Tab 恢复为空格。
- 除 main 函数外，所有 Go 类型、具名函数及方法使用中文 Go Doc 注释，首句以声明名称开头。根据实际情况使用 # 参数、# 返回值、# 字段 小节，说明全部参数、返回值、错误条件及字段，省略无内容的小节，不使用 JavaDoc 标签。
- 结构体字段与关键常量上方添加独立中文注释，说明用途、单位和特殊取值；关键逻辑注释解释必要约束，不重复代码本身。
- 只修改任务涉及的文件。重构必须保留可观察行为及已有测试覆盖，不为假设场景增加功能或限制。

## 必须保持的请求处理行为

- 所有 HTTP API 共用重试流程。HTTP 500–599 可重试，HTTP 4xx 不重试（包括 408、429），其余状态码不因状态码本身重试。可恢复的上游传输异常仅在尚未提交响应时重试；客户端取消、客户端读写失败、证书验证及不可恢复的传输配置错误不重试。
- 保留原始请求体、认证、模型、查询参数及 SSE 字节，仅调整必要的 HTTP 转发字段。重试重放同一份原始请求，不添加模型映射、账号管理或伪造 SSE 事件。
- 生成接口的成功响应按 SSE 解析，不依赖 Content-Type；上下文压缩接口按响应媒体类型区分 SSE 和普通 JSON。普通非 SSE 响应完整接收后转发，其他 SSE 接口实时透传。
- 生成及压缩 SSE 的明确可重试错误码为 server_is_overloaded、policy_capacity_unavailable、rate_limit_exceeded、slow_down。response.failed 默认可重试，但明确终止性错误码除外；完整分类参见 README.md 的重试策略与 sse.go。response.incomplete 不重试。未知普通 error 事件或无法解析的普通帧不单独触发重试；提前 EOF、读取失败及无法解析的完成事件按现有规则处理。已收到明确终止事件后的 EOF 不触发重试。
- 生成及压缩接口比较请求模型与服务端明确报告的响应模型。使用 HTTP OpenAI-Model 和 SSE 嵌套或顶层响应头中的 OpenAI-Model / X-OpenAI-Model，保留嵌套优先级和最近一次有效报告规则。不依据 response.model、生成文本或推测判断实际模型；缺少模型信息不触发重试，终止性业务错误优先保留。
- buffered 模式丢弃可重试的失败尝试，在最终响应提交前检查模型；realtime 模式只允许在提交响应之前重试，提交后不得透明重放。达到重试上限后保留最后一次原始错误响应；传输失败且无完整响应时按现有规则返回 502 或中断连接。
- max_retries=0 表示不限次数，正整数限制首次请求之外的重试次数。退避采用本地配置、指数增长及随机抖动，实际等待不得超过 max_retry_delay_ms，不受上游 Retry-After 影响。客户端取消必须能停止上游请求及重试等待。上游响应头与响应体空闲读取超时均为 300 秒。

## 配置与日志约定

- 配置默认值以 internal/config/config.go 为准；自动生成配置的内容和默认值保持一致。JSONC 支持独占一行的 // 注释，每个配置项注明是否支持热更新。
- base_url 省略时使用 https://chatgpt.com/backend-api/codex，首次生成配置时在 port 后显式写入。支持带可选路径前缀的绝对 HTTP(S) 地址，不接受用户信息、查询或片段。代理移除本地 /backend-api/codex 路径前缀，将剩余接口路径拼接到上游基础地址，保留接口路径的编码和查询参数。热更新后的新请求使用新地址，进行中的请求及其全部重试使用原地址。
- 新请求读取最新有效配置，进行中的请求及其全部重试使用同一份不可变业务配置快照。config_reload_interval_ms 默认 1000 毫秒且可热更新，port 变更须重启；无效配置保留上一份有效配置。日志等级和文件输出由共享日志实例实时切换。
- log_level 为 debug 时记录请求开始、每次尝试发送成功、首个有效响应及响应完成；同一客户端请求使用相同编号。发送成功以 httptrace.WroteRequest 为准。缓存模式只为最终成功且无需重试的响应记录开始响应日志，耗时采用实际首次输出时间；实时模式在有效输出时记录。
- 请求基本信息中的思考等级取自原始 JSON 或 Zstd 压缩请求的 reasoning.effort，保留客户端原值，缺失或无法解析时省略；不根据模型名称推断，不参与模型一致性判断。
- 不限重试次数仅显示当前次数，有限重试显示当前次数/上限。API 错误仅记录真实返回的错误码，网络异常直接使用具体异常描述，不输出已移除的来源、原因或异常字段。不得记录认证信息、查询参数或请求及响应正文。
- 日志等级为 debug、info、warn、error、off，默认 debug。保持既有日志级别、字段、时序和耗时口径；off 关闭全部运行期日志。log_to_file 默认 false，启用后同时追加到 log_file_path 指定文件，空路径使用平台默认用户日志位置，相对路径以配置文件目录为基准。日志配置切换失败保留上一份有效配置，关闭文件日志时释放文件句柄且保留已有文件。旧 debug 配置不再读取或生成。

## 验证与文档维护

保留现有本地模拟测试覆盖，包括原始请求重放、认证及查询参数、HTTP/SSE 重试、终止错误、重试上限、取消、实时与缓存模式、模型检查、配置热更新及日志。发生面向用户的行为变化时同步更新 README.md 的配置、示例及使用说明；内部工程约束更新本文。不要把本机路径和内部开发流程作为公开用户的默认安装方式。
