package proxy

import (
    "bufio"
    "bytes"
    "context"
    "encoding/json"
    "io"
    "net/http"
    "strings"
)

// overloadCode 是官方 Codex CLI 用于识别模型过载的上游错误码。
const overloadCode = "server_is_overloaded"

// wireError 保存上游结构化错误码。
//
// # 字段
//
//   - Code：上游错误码。
type wireError struct {
    // Code 为上游错误码，用于识别可重试及终止性错误。
    Code    string         `json:"code"`
}

// wireEvent 保存 SSE 事件类型、原始错误及响应对象，以及解析后的终止状态。
//
// # 字段
//
//   - Type：SSE 事件类型。
//   - Error：普通 error 事件的错误对象。
//   - Response：生成响应对象。
//   - Headers：SSE 顶层响应头对象。
//   - code：已提取的结构化错误码。
//   - terminal：事件是否明确终止当前响应。
type wireEvent struct {
    // Type 标记 SSE 事件类型。
    Type string `json:"type"`
    // Error 保留原始错误对象，避免无关字段影响事件识别。
    Error json.RawMessage `json:"error"`
    // Response 保留原始响应对象，按事件类型分别解析。
    Response json.RawMessage `json:"response"`
    // Headers 保存顶层响应头，用于读取服务端模型信息。
    Headers json.RawMessage `json:"headers"`
    // code 保存实际提取的结构化错误码。
    code string
    // terminal 表示服务端已经明确终止本次响应。
    terminal bool
}

// terminalErrorCode 判断错误码是否属于明确不允许代理重试的业务错误。
//
// # 参数
//
//   - code：上游结构化错误码。
//
// # 返回值
//
//   - bool：额度、认证权限、请求参数或策略等终止性错误为 true。
func terminalErrorCode(code string) bool {
    switch code {
    case "insufficient_quota", "credit_balance_exhausted", "organization_usage_limit_exceeded",
        "usage_limit_reached", "usage_not_included", "api_key_spend_limit_exceeded",
        "project_spend_limit_exceeded", "organization_spend_limit_exceeded", "budget_reached",
        "context_length_exceeded", "invalid_prompt", "invalid_access_program",
        "unsupported_access_program", "access_program_not_enabled", "model_not_found",
        "inference_hook_denied", "content_policy_violation", "misalignment_policy_violation",
        "cyber_policy", "bio_policy", "flex_unavailable", "audio_too_large", "audio_too_short",
        "invalid_audio", "invalid_audio_data", "invalid_audio_format", "missing_audio_sample_rate":
        return true
    }
    return false
}

// eventErrorCode 从指定的错误对象提取错误码。
//
// # 参数
//
//   - data：上游原始错误对象。
//
// # 返回值
//
//   - string：实际错误码，无法提取时为空。
func eventErrorCode(data json.RawMessage) string {
    var e wireError
    if json.Unmarshal(data, &e) != nil {
        return ""
    }
    return e.Code
}

// validCompletion 检查完成事件中 Codex 解析完成响应所需的核心字段。
//
// # 参数
//
//   - data：response.completed 的响应对象。
//
// # 返回值
//
//   - bool：响应对象具有必需的 ID，且可选用量及结束标记可解析时为 true。
func validCompletion(data json.RawMessage) bool {
    var response struct {
        // ID 为官方 ResponseCompleted 必需的字符串字段。
        ID *string `json:"id"`
        // Usage 保存可选的用量统计；提供时三个基本计数字段均为必需。
        Usage *struct {
            // InputTokens 为输入 token 数。
            InputTokens *int64 `json:"input_tokens"`
            // OutputTokens 为输出 token 数。
            OutputTokens *int64 `json:"output_tokens"`
            // TotalTokens 为总 token 数。
            TotalTokens *int64 `json:"total_tokens"`
            // InputDetails 保存可选的输入 token 细分。
            InputDetails *struct {
                // CachedTokens 为缓存 token 数。
                CachedTokens *int64 `json:"cached_tokens"`
                // CacheWriteTokens 为缓存写入 token 数。
                CacheWriteTokens int64 `json:"cache_write_tokens"`
            } `json:"input_tokens_details"`
            // OutputDetails 保存可选的输出 token 细分。
            OutputDetails *struct {
                // ReasoningTokens 为推理 token 数。
                ReasoningTokens *int64 `json:"reasoning_tokens"`
            } `json:"output_tokens_details"`
            // BudgetUnits 保存可选的预算用量数值。
            BudgetUnits *json.Number `json:"codex_rollout_budget_units"`
        } `json:"usage"`
        // EndTurn 表示是否结束当前轮次。
        EndTurn *bool `json:"end_turn"`
    }
    if json.Unmarshal(data, &response) != nil || response.ID == nil {
        return false
    }
    usage := response.Usage
    return usage == nil || (usage.InputTokens != nil && usage.OutputTokens != nil &&
        usage.TotalTokens != nil && (usage.InputDetails == nil || usage.InputDetails.CachedTokens != nil) &&
        (usage.OutputDetails == nil || usage.OutputDetails.ReasoningTokens != nil))
}

// sseFrame 保存单个 SSE 事件的原始字节以及合并后的 data 字段。
//
// # 字段
//
//   - raw：原始 SSE 帧字节，用于无损转发。
//   - data：合并后的 data 字段内容，用于解析 JSON 事件。
type sseFrame struct {
    // raw 保存 SSE 帧的完整原始字节，用于无损转发。
    raw   []byte
    // data 保存合并后的 data 字段，用于解析事件 JSON。
    data  []byte
}

// readFrame 读取完整的 SSE 事件并保留原始字节。
// 使用 bufio.Reader 避免 Scanner 默认的 64 KiB 行长度限制，以支持大尺寸模型及工具输出。
//
// # 参数
//
//   - r：用于连续读取上游 SSE 响应的缓冲读取器。
//
// # 返回值
//
//   - sseFrame：本次读取的原始帧字节及合并后的 data 字段。
//   - error：成功读取完整帧时为 nil；流结束时为 io.EOF，也可能返回已读取的部分帧；其他读取失败返回对应错误。
func readFrame(r *bufio.Reader) (sseFrame, error) {
    var frame sseFrame
    var raw, data bytes.Buffer
    for {
        line, err := r.ReadBytes('\n')
        raw.Write(line)
        field := strings.TrimSuffix(strings.TrimSuffix(string(line), "\n"), "\r")
        // SSE 事件以空行分隔，保留原始帧并移除合并数据末尾的换行。
        if field == "" {
            frame.raw, frame.data = raw.Bytes(), bytes.TrimSuffix(data.Bytes(), []byte("\n"))
            return frame, err
        }
        name, value, _ := strings.Cut(field, ":")
        value = strings.TrimPrefix(value, " ")
        switch name {
        // 同一事件的多个 data 字段按 SSE 协议使用换行连接。
        case "data":
            data.WriteString(value)
            data.WriteByte('\n')
        }
        if err != nil {
            frame.raw, frame.data = raw.Bytes(), bytes.TrimSuffix(data.Bytes(), []byte("\n"))
            return frame, err
        }
    }
}

// classify 按确认的 SSE 规则识别可重试错误、终止事件和可暂存的初始化帧。
//
// # 返回值
//
//   - bool：事件允许重试时为 true。
//   - bool：是否为可暂存的初始化帧或无数据帧。
//   - wireEvent：解析后的事件及其错误码、终止状态；无效 JSON 返回零值。
func (f sseFrame) classify() (bool, bool, wireEvent) {
    if len(f.data) == 0 {
        return false, true, wireEvent{}
    }
    var event wireEvent
    if json.Unmarshal(f.data, &event) != nil {
        return false, false, wireEvent{}
    }
    switch event.Type {
    case "error":
        event.code = eventErrorCode(event.Error)
        switch event.code {
        case overloadCode, "policy_capacity_unavailable", "rate_limit_exceeded", "slow_down":
            event.terminal = true
            return true, false, event
        }
        // 未知的普通 error 事件是通知，只有明确业务拒绝才终止本次响应。
        event.terminal = terminalErrorCode(event.code)
    case "response.failed":
        var response struct {
            // Error 为生成失败事件中的错误对象。
            Error json.RawMessage `json:"error"`
        }
        if json.Unmarshal(event.Response, &response) == nil {
            event.code = eventErrorCode(response.Error)
        }
        event.terminal = true
        // 与官方 failed 默认分支一致，除明确终止性错误外均允许重试。
        if !terminalErrorCode(event.code) {
            return true, false, event
        }
    case "response.completed":
        event.terminal = true
        if !validCompletion(event.Response) {
            return true, false, event
        }
    case "response.incomplete":
        // 服务端明确返回的未完成事件不作为网络中断处理。
        event.terminal = true
    case "response.created", "response.in_progress":
        return false, true, event
    }
    return false, false, event
}

// isOutput 判断事件是否属于模型输出，仅用于记录首次响应时间。
//
// # 返回值
//
//   - bool：模型输出事件为 true，初始化、通知及失败事件为 false。
func (e wireEvent) isOutput() bool {
    return strings.HasPrefix(e.Type, "response.output_") ||
        strings.HasPrefix(e.Type, "response.reasoning_") ||
        strings.HasPrefix(e.Type, "response.function_call_arguments.") ||
        strings.HasPrefix(e.Type, "response.custom_tool_call_input.") ||
        strings.HasPrefix(e.Type, "response.content_part.")
}

// stream 按配置采用缓存或实时模式转发 SSE 响应，仅在尚未向客户端写入响应时允许重试。
//
// # 参数
//
//   - w：客户端响应写入器。
//   - res：包含 SSE 响应头和响应体的上游 HTTP 响应。
//   - canRetry：当前请求是否还有可用的重试次数。
//   - state：用于记录最终响应结果及错误码的请求日志上下文。
//   - mode：本次请求使用的流式处理模式。
//   - ctx：客户端请求上下文。
//
// # 返回值
//
//   - bool：允许重试且尚未提交响应时为 true。
func stream(w http.ResponseWriter, res *http.Response, canRetry bool, state *requestState, mode string, ctx context.Context) bool {
    reader := bufio.NewReader(res.Body)
    var pending bytes.Buffer
    // 一旦提交响应头，后续不能透明重放请求，以免客户端收到重复输出。
    committed := false
    terminal := false
    buffered := mode == "buffered"
    // HTTP 200 仅表示连接成功，必须收到 response.completed 才能记录生成成功。
    state.failure = failureOther
    // 首次刷新时写入响应头，再发送暂存的原始 SSE 字节并立即刷新连接。
    flush := func() bool {
        if !committed {
            writeHeaders(w, res, true)
            committed = true
        }
        if _, err := pending.WriteTo(w); err != nil {
            return false
        }
        return http.NewResponseController(w).Flush() == nil
    }
    for {
        frame, err := readFrame(reader)
        if ctx.Err() != nil {
            return false
        }
        if len(frame.raw) != 0 {
            retry, preamble, event := frame.classify()
            state.observeModel(event.reportedModel())
            if !terminal && (event.isOutput() || event.Type == "response.completed" && !retry) {
                state.markResponse()
            }
            if !terminal && event.terminal {
                terminal = true
                state.code = event.code
                state.failure = failureOther
                if event.Type == "response.completed" && !retry {
                    state.failure, state.code = failureNone, ""
                }
                if retry && canRetry && !committed {
                    return true
                }
            }
            pending.Write(frame.raw)
            // 实时模式仅暂存初始化帧，首个非初始化帧到达后开始持续刷新。
            if !buffered && (committed || !preamble) {
                // 普通输出及成功完成事件可触发模型不一致重试；明确业务失败优先保留。
                if !terminal || event.Type == "response.completed" && state.failure == failureNone {
                    if retry := state.checkModel(canRetry, committed); retry {
                        return retry
                    }
                    state.logResponseStart()
                }
                if !flush() {
                    state.failure = failureOther
                    return false
                }
            }
        }
        if err == nil {
            continue
        }
        // 已收到明确终止事件时，后续 EOF 或连接关闭不能再触发重试。
        if terminal {
            // 缓存模式使用最后一次明确报告的有效模型，在完整成功响应提交前判断。
            if state.failure == failureNone {
                if retry := state.checkModel(canRetry, committed); retry {
                    return retry
                }
                if state.failure == failureNone {
                    state.logResponseStart()
                }
            }
            if !flush() {
                state.failure = failureOther
            }
            return false
        }
        if err == io.EOF {
            state.networkError = "SSE 流提前结束 (EOF)"
            if !committed && canRetry {
                return true
            }
            if !flush() {
                state.failure = failureOther
            }
            return false
        }
        state.failure = failureOther
        state.networkError = networkErrorText(err)
        if !committed && canRetry && retryableTransport(err) {
            return true
        }
        // 已经提交响应时直接中止连接，避免重复发送生成内容。
        if committed {
            res.Body.Close()
            panic(http.ErrAbortHandler)
        }
        state.status = http.StatusBadGateway
        http.Error(w, "upstream stream read failed", http.StatusBadGateway)
        return false
    }
}
