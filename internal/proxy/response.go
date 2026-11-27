package proxy

import (
    "context"
    "encoding/json"
    "io"
    "net/http"
)

// handleResponse 处理普通 HTTP 响应，统一识别 5xx 和响应读取失败。
//
// # 参数
//
//   - w：客户端响应写入器。
//   - res：待处理的上游 HTTP 响应。
//   - canRetry：当前请求是否还有可用的重试次数。
//   - state：记录最终状态及错误码。
//   - ctx：客户端请求上下文。
//
// # 返回值
//
//   - bool：允许重试时为 true。
func handleResponse(w http.ResponseWriter, res *http.Response, canRetry bool, state *requestState, ctx context.Context) bool {
    // 缓存非流式响应，在完整收到响应体之前不向客户端提交数据。
    body, err := io.ReadAll(res.Body)
    if res.StatusCode >= 400 {
        state.failure = failureOther
        var event struct {
            // Error 为 HTTP 响应中的错误对象。
            Error *wireError `json:"error"`
        }
        if json.Unmarshal(body, &event) == nil && event.Error != nil {
            state.code = event.Error.Code
        }
    }
    if ctx.Err() != nil {
        return false
    }
    state.networkError = networkErrorText(err)
    serverError := res.StatusCode >= 500 && res.StatusCode < 600
    clientError := res.StatusCode >= 400 && res.StatusCode < 500
    if serverError {
        if canRetry {
            return true
        }
        state.failure = failureOther
    } else if err != nil && !clientError {
        state.failure = failureOther
        if canRetry && retryableTransport(err) {
            return true
        }
        state.status = http.StatusBadGateway
        http.Error(w, "upstream response read failed", http.StatusBadGateway)
        return false
    }
    if err == nil && res.StatusCode >= 200 && res.StatusCode < 300 {
        state.failure = failureNone
        if retry := state.checkModel(canRetry, false); retry {
            return retry
        }
    }
    if err == nil && (state.failure == failureNone || res.StatusCode >= 300 && res.StatusCode < 400) {
        state.logResponseStart()
    }
    writeHeaders(w, res, false)
    if _, writeErr := w.Write(body); writeErr != nil {
        state.failure = failureOther
        return false
    }
    if err != nil {
        // 4xx 不重试；残缺响应保持原状态并中断连接，避免把部分正文视为成功。
        state.failure = failureOther
        _ = http.NewResponseController(w).Flush()
        res.Body.Close()
        panic(http.ErrAbortHandler)
    }
    if res.StatusCode >= 300 && res.StatusCode < 400 {
        state.failure = failureNone
    }
    return false
}

// relayStream 实时转发非 Codex SSE 流，只在首次提交响应前允许传输异常重试。
//
// # 参数
//
//   - w：客户端响应写入器。
//   - res：上游流式响应。
//   - canRetry：当前请求是否允许重试。
//   - state：请求日志上下文。
//   - ctx：客户端请求上下文。
//
// # 返回值
//
//   - bool：尚未提交响应且允许重试时为 true。
func relayStream(w http.ResponseWriter, res *http.Response, canRetry bool, state *requestState, ctx context.Context) bool {
    buf := make([]byte, 32*1024)
    committed := false
    for {
        n, err := res.Body.Read(buf)
        if ctx.Err() != nil {
            return false
        }
        if err != nil && err != io.EOF {
            state.networkError = networkErrorText(err)
        }
        if err != nil && err != io.EOF && !committed && canRetry && retryableTransport(err) {
            state.failure = failureOther
            return true
        }
        if n > 0 || err == io.EOF {
            if !committed {
                if err == nil || err == io.EOF {
                    state.markResponse()
                    state.logResponseStart()
                }
                writeHeaders(w, res, true)
                committed = true
            }
            if _, writeErr := w.Write(buf[:n]); writeErr != nil || http.NewResponseController(w).Flush() != nil {
                state.failure = failureOther
                return false
            }
        }
        if err == io.EOF {
            state.failure = failureNone
            return false
        }
        if err != nil {
            state.failure = failureOther
            if committed {
                res.Body.Close()
                panic(http.ErrAbortHandler)
            }
            state.status = http.StatusBadGateway
            http.Error(w, "upstream response read failed", http.StatusBadGateway)
            return false
        }
    }
}
