package proxy

import (
    "bytes"
    "context"
    "io"
    "net/http"
    "net/url"
    "strings"
    "time"
)

// codexAPIPath 为 Codex CLI 配置使用的本地 API 路径前缀。
const codexAPIPath = "/backend-api/codex"

// request 根据原始请求构造上游请求，保留认证信息、查询参数和请求体，并绑定客户端取消信号。
//
// # 参数
//
//   - in：待转发的原始客户端请求。
//   - body：提前读取并缓存的原始请求体字节，用于每次重试。
//   - upstream：上游基础 URL，可带路径前缀。
//
// # 返回值
//
//   - *http.Response：上游 HTTP 响应，调用方负责关闭响应体。
//   - error：传输失败或请求被取消时返回错误，成功时为 nil。
func (p *Proxy) request(in *http.Request, body []byte, upstream *url.URL) (*http.Response, error) {
    // 复制原始请求，仅调整连接上游所需的地址、请求体及传输相关字段。
    req := in.Clone(in.Context())
    req.URL.Scheme = upstream.Scheme
    req.URL.Host = upstream.Host
    req.URL.User = nil
    path, escapedPath := req.URL.Path, req.URL.EscapedPath()
    // 只移除完整的本地 API 前缀，使不同上游可以使用自己的 API 根路径。
    if escapedPath == codexAPIPath || strings.HasPrefix(escapedPath, codexAPIPath+"/") {
        path = strings.TrimPrefix(path, codexAPIPath)
        escapedPath = strings.TrimPrefix(escapedPath, codexAPIPath)
    }
    // 同时拼接解码和转义路径，仅合并交界处的普通斜杠。
    prefix, escapedPrefix := upstream.Path, upstream.EscapedPath()
    if strings.HasSuffix(escapedPrefix, "/") && strings.HasPrefix(escapedPath, "/") {
        prefix = strings.TrimSuffix(prefix, "/")
        escapedPrefix = strings.TrimSuffix(escapedPrefix, "/")
    }
    req.URL.Path = prefix + path
    req.URL.RawPath = escapedPrefix + escapedPath
    req.Host = upstream.Host
    req.RequestURI = ""
    req.Body = http.NoBody
    if len(body) > 0 {
        req.Body = io.NopCloser(bytes.NewReader(body))
    }
    req.ContentLength = int64(len(body))
    req.GetBody = nil
    req.TransferEncoding = nil
    req.Trailer = nil
    removeHopHeaders(req.Header)
    // 要求上游返回未压缩的响应，便于解析 SSE 和 JSON，同时保持原始请求体不变。
    req.Header.Set("Accept-Encoding", "identity")
    return p.transport.RoundTrip(req)
}

// UpstreamIdleTimeout 与 Codex 官方默认流式空闲超时一致，限制上游无数据等待时间。
const UpstreamIdleTimeout = 300 * time.Second

// idleBody 为上游响应体的每次读取设置空闲超时。
//
// # 字段
//
//   - ReadCloser：上游响应体。
//   - timeout：单次无数据读取的最大等待时间。
//   - cancel：取消本次上游请求以中断阻塞读取。
type idleBody struct {
    // ReadCloser 保存需要读取及关闭的原始响应体。
    io.ReadCloser
    // timeout 为读取无数据时的超时。
    timeout time.Duration
    // cancel 取消本次上游请求，不影响客户端请求或后续重试。
    cancel context.CancelFunc
}

// Read 在上游持续无数据时取消本次上游请求，使读取能够退出并进入重试流程。
//
// # 参数
//
//   - data：目标读取缓冲区。
//
// # 返回值
//
//   - int：读取的字节数。
//   - error：读取错误或空闲超时错误，成功时为 nil。
func (b *idleBody) Read(data []byte) (int, error) {
    done := make(chan struct{})
    timer := time.AfterFunc(b.timeout, func() {
        b.cancel()
        close(done)
    })
    n, err := b.ReadCloser.Read(data)
    if !timer.Stop() {
        <-done
        return n, context.DeadlineExceeded
    }
    return n, err
}

// removeHopHeaders 删除仅适用于当前连接的逐跳 HTTP 请求头或响应头。
//
// # 参数
//
//   - h：需要清理的 HTTP 请求头或响应头集合，将直接修改该集合。
func removeHopHeaders(h http.Header) {
    // Connection 字段也可能声明其他逐跳头部，先移除这些字段。
    for _, value := range h.Values("Connection") {
        for _, name := range strings.Split(value, ",") {
            h.Del(strings.TrimSpace(name))
        }
    }
    for _, name := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "TE", "Trailer", "Transfer-Encoding", "Upgrade"} {
        h.Del(name)
    }
}

// writeHeaders 向客户端写入上游响应状态和响应头，SSE 模式下移除固定的内容长度。
//
// # 参数
//
//   - w：客户端响应写入器。
//   - res：提供原始响应状态码和响应头的上游响应。
//   - sse：是否为 SSE 响应；为 true 时移除 Content-Length。
func writeHeaders(w http.ResponseWriter, res *http.Response, sse bool) {
    h := res.Header.Clone()
    removeHopHeaders(h)
    if sse {
        h.Del("Content-Length")
    }
    for name, values := range h {
        w.Header()[name] = values
    }
    w.WriteHeader(res.StatusCode)
}
