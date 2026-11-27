package proxy

import (
    "context"
    "crypto/tls"
    "crypto/x509"
    "errors"
    "fmt"
    "io"
    "net"
    "net/http"
    "net/http/httptrace"
    "strconv"
    "sync"
    "syscall"
    "time"

    "codex-retry-proxy/internal/logging"
)

// attemptLog 保存单次上游请求的发送时间及首个有效响应时间。
//
// # 字段
//
//   - mu：同步传输层回调及发送日志关闭操作。
//   - started：本次尝试开始时间。
//   - sent：请求成功写入上游连接的时间。
//   - closed：是否已停止接收发送完成回调。
//   - first：首次有效响应到达时间。
//   - modelRequest：是否为模型生成或压缩请求。
//   - logged：是否已经输出开始响应日志。
//   - reportedModel：开始响应日志中已记录的模型标识。
type attemptLog struct {
    // mu 保护可能从 HTTP 传输层并发调用的发送回调。
    mu sync.Mutex
    // started 为本次上游请求开始时间。
    started time.Time
    // sent 为本次请求首次成功写入连接的时间，未确认时为零值。
    sent time.Time
    // closed 阻止已结束尝试的迟到回调输出日志。
    closed bool
    // first 保存首个有效响应事件的实际接收时间。
    first time.Time
    // modelRequest 标记模型接口，其他 HTTP 接口使用普通响应描述。
    modelRequest bool
    // logged 标记响应开始日志已经输出。
    logged bool
    // reportedModel 保存开始响应时已输出的模型信息。
    reportedModel string
}

// traceAttempt 为单次尝试安装 HTTP 发送完成回调，仅在 debug 模式下调用。
//
// # 参数
//
//   - ctx：本次上游请求上下文。
//   - modelRequest：是否为模型生成或压缩接口。
//
// # 返回值
//
//   - context.Context：附加发送完成观测的上下文。
func (s *requestState) traceAttempt(ctx context.Context, modelRequest bool) context.Context {
    a := &attemptLog{started: time.Now(), modelRequest: modelRequest}
    s.attempt = a
    id := s.id
    return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
        WroteRequest: func(info httptrace.WroteRequestInfo) {
            now := time.Now()
            a.mu.Lock()
            defer a.mu.Unlock()
            if info.Err != nil || a.closed || !a.sent.IsZero() {
                return
            }
            a.sent = now
            s.logger.Printf(logging.Debug, "[%06d] 请求发送成功，耗时=%s", id, now.Sub(a.started).Round(time.Millisecond))
        },
    })
}

// close 停止本次尝试的发送日志回调，避免失败重试后出现迟到的发送日志。
func (a *attemptLog) close() {
    a.mu.Lock()
    a.closed = true
    a.mu.Unlock()
}

// markResponse 保存首次有效响应的接收时间，缓存模式暂不输出日志。
func (s *requestState) markResponse() {
    if a := s.attempt; a != nil && a.first.IsZero() {
        a.first = time.Now()
    }
}

// logResponseStart 输出最终保留响应的开始日志，耗时采用实际首个有效响应时间。
func (s *requestState) logResponseStart() {
    a := s.attempt
    if a == nil || a.logged || a.first.IsZero() {
        return
    }
    a.mu.Lock()
    defer a.mu.Unlock()
    a.closed = true
    a.reportedModel = s.responseModel
    message := "开始响应"
    if a.modelRequest {
        message = "模型开始响应"
    }
    details := ""
    if s.responseModel != "" {
        details = fmt.Sprintf("，响应模型=%q", s.responseModel)
    }
    // 未观测到完整请求发送时不推测耗时；提前响应时也不输出负数。
    if !a.sent.IsZero() && !a.first.Before(a.sent) {
        details += fmt.Sprintf("，耗时=%s", a.first.Sub(a.sent).Round(time.Millisecond))
    }
    a.logged = s.logger.Printf(logging.Debug, "[%06d] %s，状态码=%d%s", s.id, message, s.status, details)
}

// networkErrorText 从真实传输错误中提取异常描述，避免记录可能包含请求地址、认证信息或响应正文的任意错误文本。
//
// # 参数
//
//   - err：实际发生的传输错误。
//
// # 返回值
//
//   - string：已识别的网络异常描述、系统错误信息或实际错误类型；无错误时为空。
func networkErrorText(err error) string {
    if err == nil {
        return ""
    }
    switch {
    case errors.Is(err, io.ErrUnexpectedEOF):
        return "连接意外中断 (unexpected EOF)"
    case errors.Is(err, io.EOF):
        return "连接提前关闭 (EOF)"
    case errors.Is(err, net.ErrClosed):
        return "网络连接已关闭"
    case errors.Is(err, context.Canceled):
        return "请求已取消"
    }
    var dns *net.DNSError
    if errors.As(err, &dns) {
        if dns.IsTimeout {
            return "DNS 解析超时"
        }
        if dns.IsNotFound {
            return "DNS 无法解析域名"
        }
        return "DNS 解析失败"
    }
    var errno syscall.Errno
    if errors.As(err, &errno) {
        return errno.Error()
    }
    var timeout net.Error
    if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout() {
        return "网络超时"
    }
    var cert *tls.CertificateVerificationError
    var authority x509.UnknownAuthorityError
    var hostname x509.HostnameError
    var invalid x509.CertificateInvalidError
    if errors.As(err, &cert) || errors.As(err, &authority) || errors.As(err, &hostname) || errors.As(err, &invalid) {
        return "TLS 证书验证失败"
    }
    return fmt.Sprintf("%T", err)
}

// errorDetails 格式化真实 API 错误码，省略不存在的字段。
//
// # 返回值
//
//   - string：用于日志的错误信息。
func (s *requestState) errorDetails() string {
    details := ""
    if s.code != "" {
        details += fmt.Sprintf("，错误码=%q", s.code)
    }
    return details
}

// requestDetails 生成请求基本信息，未提供的模型及思考等级字段不输出。
//
// # 返回值
//
//   - string：带分隔符的请求方法、路径、模型名称及思考等级。
func (s *requestState) requestDetails() string {
    details := fmt.Sprintf("，方法=%s，路径=%q", s.method, s.path)
    if s.model != "" {
        details += fmt.Sprintf("，请求模型=%q", s.model)
    }
    if s.reasoningEffort != "" {
        details += fmt.Sprintf("，思考等级=%q", s.reasoningEffort)
    }
    return details
}

// start 在首次转发前输出请求开始日志，并记录是否实际输出。
func (s *requestState) start() {
    s.startLogged = s.logger.Printf(logging.Debug, "[%06d] 请求开始%s", s.id, s.requestDetails())
}

// logRetry 输出当前尝试的重试日志。
//
// # 参数
//
//   - maxRetries：最大重试次数，0 表示不限。
//   - count：即将执行的重试次数。
//   - delay：本次重试前的实际等待时间。
func (s *requestState) logRetry(maxRetries, count int, delay time.Duration) {
    retryCount := strconv.Itoa(count)
    if maxRetries > 0 {
        retryCount += "/" + strconv.Itoa(maxRetries)
    }
    message := "请求重试"
    if s.code == overloadCode {
        message = "模型过载"
    }
    if s.networkError != "" {
        message = s.networkError
    }
    code := s.errorDetails()
    if s.failure == failureModelMismatch {
        message = "请求模型与响应模型不一致"
        code = fmt.Sprintf("，请求模型=%q，响应模型=%q", s.model, s.responseModel)
    }
    s.logger.Printf(logging.Warn, "[%06d] %s，状态码=%d%s，重试次数=%s，等待时间=%s", s.id, message, s.status, code, retryCount, delay.Round(time.Millisecond))
}

// finish 根据请求最终结果输出一行日志，省略已记录的请求信息。
//
// # 参数
//
//   - r：原始客户端请求，用于识别客户端取消。
func (s *requestState) finish(r *http.Request) {
    duration := time.Since(s.started).Round(time.Millisecond)
    // 记录上游实际提供的错误码及真实传输异常，不输出空字段。
    code := s.errorDetails()
    diagnostics := ""
    responseModel := ""
    if s.responseModel != "" {
        responseModel = fmt.Sprintf("，响应模型=%q", s.responseModel)
    }
    debug := s.logger.Enabled(logging.Debug)
    if debug && s.contentType != "" {
        diagnostics += fmt.Sprintf("，响应类型=%q", s.contentType)
    }
    if debug && s.contentEncoding != "" {
        diagnostics += fmt.Sprintf("，响应编码=%q", s.contentEncoding)
    }
    if s.failure != failureNone && r.Context().Err() != nil {
        if debug {
            // 取消可能发生在上游已经返回错误之后，保留已取得的诊断信息。
            message := "请求取消"
            if s.networkError != "" {
                message += "（" + s.networkError + "）"
            }
            s.logger.Printf(logging.Debug, "[%06d] %s，重试次数=%d，状态码=%d%s，耗时=%s%s%s", s.id, message, s.retries, s.status, code, duration, responseModel, diagnostics)
        }
        return
    }
    // 关闭 debug 时没有开始日志，最终结果仍需保留请求基本信息。
    details := ""
    if !s.startLogged {
        details = s.requestDetails()
    }
    if s.failure != failureNone {
        message := "请求失败"
        if s.networkError != "" {
            message = s.networkError
        }
        s.logger.Printf(logging.Error, "[%06d] %s，状态码=%d%s，重试次数=%d，耗时=%s%s%s%s", s.id, message, s.status, code, s.retries, duration, details, responseModel, diagnostics)
        return
    }
    level := logging.Debug
    if s.retries > 0 {
        level = logging.Info
    } else if !debug {
        return
    }
    // 已记录开始响应时不重复状态码及相同的响应模型，模型后续发生变化时仍保留最终值。
    status := fmt.Sprintf("，状态码=%d", s.status)
    if a := s.attempt; a != nil && a.logged {
        status = ""
        if a.reportedModel == s.responseModel {
            responseModel = ""
        }
    }
    s.logger.Printf(level, "[%06d] 响应完成%s%s，重试次数=%d，耗时=%s%s", s.id, details, status, s.retries, duration, responseModel)
}
