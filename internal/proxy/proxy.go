package proxy

import (
    "context"
    "io"
    "mime"
    "net/http"
    "net/url"
    "sync/atomic"
    "time"

    "codex-retry-proxy/internal/config"
    "codex-retry-proxy/internal/logging"
)

// Proxy 封装 HTTP 传输层和可热更新的上游转发及重试配置。
//
// # 字段
//
//   - transport：发送上游 HTTP 请求的传输层。
//   - cfg：原子发布的最新有效运行配置。
//   - requestID：并发安全的请求编号计数器。
//   - logger：代理共享的日志实例。
type Proxy struct {
    // transport 负责发送上游 HTTP 请求，并复用底层连接。
    transport   http.RoundTripper
    // cfg 保存最新有效配置，每个请求读取一次快照。
    cfg         atomic.Pointer[config.Config]
    // requestID 为每个客户端请求分配唯一的进程内递增编号。
    requestID atomic.Uint64
    // logger 负责统一日志级别及控制台、文件输出。
    logger *logging.Logger
}

// requestFailure 表示请求的最终结果及需要特殊重试日志的模型不一致状态。
type requestFailure uint8

const (
    // failureNone 表示请求成功。
    failureNone requestFailure = iota
    // failureOther 表示请求尚未成功或发生普通失败。
    failureOther
    // failureModelMismatch 表示本次尝试因模型不一致而需要重试。
    failureModelMismatch
)

// requestState 保存单次客户端请求的业务状态及日志上下文，重试期间复用同一实例。
//
// # 字段
//
//   - id：进程内递增的请求编号。
//   - started：客户端请求进入代理的时间。
//   - method、path：请求方法及不含查询参数的路径。
//   - model：请求中的模型名称，无法解析时为空。
//   - reasoningEffort：请求中的思考等级，未指定或无法解析时为空。
//   - responseModel：上游最近一次明确报告的响应模型。
//   - warnedModel：本次尝试已告警的不一致模型，避免重复告警。
//   - status：最终 HTTP 状态码，未收到响应时为 0。
//   - contentType、contentEncoding：上游响应的媒体类型及内容编码，用于异常诊断。
//   - retries：已发起的重试次数。
//   - code：上游返回的错误码。
//   - networkError：实际传输异常的诊断信息，没有异常时为空。
//   - failure：请求结果，区分成功、普通失败及模型不一致重试。
//   - attempt：当前尝试的调试日志时序，关闭 debug 时为空。
//   - logger：代理共享的日志实例。
//   - startLogged：请求开始日志是否已经输出。
type requestState struct {
    // id 区分并发请求及同一请求的各次重试。
    id uint64
    // started 用于计算包含重试等待时间的总耗时。
    started time.Time
    // method 保存原始 HTTP 请求方法。
    method string
    // path 保存请求路径，不记录查询参数。
    path string
    // model 仅保存模型名称，不记录完整请求体。
    model string
    // reasoningEffort 保存客户端指定的思考等级，重试期间保持不变。
    reasoningEffort string
    // responseModel 保存上游最近一次报告的有效模型标识。
    responseModel string
    // warnedModel 保存已输出告警的响应模型。
    warnedModel string
    // status 保存最终 HTTP 状态码，0 表示尚未收到响应。
    status int
    // contentType 保存上游响应的 Content-Type。
    contentType string
    // contentEncoding 保存上游响应的 Content-Encoding。
    contentEncoding string
    // retries 记录已发起的重试次数，不包含首次请求。
    retries int
    // code 保存上游结构化错误码，不记录错误消息正文。
    code string
    // networkError 保存本次尝试的网络异常信息，与 API 错误码分开记录。
    networkError string
    // failure 保存请求结果，区分成功、普通失败及模型不一致重试。
    failure requestFailure
    // attempt 保存当前尝试的发送及首个有效响应时间，仅调试模式使用。
    attempt *attemptLog
    // logger 为当前请求的日志输出入口。
    logger *logging.Logger
    // startLogged 用于避免在完成日志中重复请求基本信息。
    startLogged bool
}

// resetAttempt 清空上一轮尝试的响应状态，保留整个客户端请求的信息。
//
// # 参数
//
//   - attempt：当前尝试序号，首次为 0。
func (s *requestState) resetAttempt(attempt int) {
    s.retries = attempt
    s.status, s.code, s.failure = 0, "", failureOther
    s.networkError = ""
    s.contentType, s.contentEncoding = "", ""
    s.responseModel, s.warnedModel = "", ""
    s.attempt = nil
}

// New 创建使用统一重试流程的代理实例。
//
// # 参数
//
//   - transport：发送上游 HTTP 请求使用的传输层。
//   - cfg：代理服务的运行配置。
//   - logger：已初始化的日志实例。
//
// # 返回值
//
//   - *Proxy：完成传输层和重试配置初始化的代理实例。
func New(transport http.RoundTripper, cfg config.Config, logger *logging.Logger) *Proxy {
    p := &Proxy{transport: transport, logger: logger}
    p.cfg.Store(&cfg)
    return p
}

// ServeHTTP 接收客户端请求，统一处理 HTTP、网络及 Codex SSE 重试。
//
// # 参数
//
//   - w：向客户端写入 HTTP 状态、响应头及响应体的响应写入器。
//   - r：客户端原始 HTTP 请求，携带认证信息、请求体及取消上下文。
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
    // 单次请求及其全部重试使用同一份业务配置，日志设置由共享日志实例实时管理。
    cfg := *p.cfg.Load()
    state := requestState{
        id: p.requestID.Add(1), started: time.Now(), method: r.Method,
        path: r.URL.Path, failure: failureOther, logger: p.logger,
    }
    // 所有出口统一记录最终结果，包括转发中断及客户端取消。
    defer state.finish(r)
    // 一次性读取原始请求体，使后续每次重试都能发送相同的数据。
    var body []byte
    var err error
    if r.Body != nil {
        body, err = io.ReadAll(r.Body)
    }
    if err != nil {
        state.start()
        state.status, state.failure = http.StatusBadRequest, failureOther
        http.Error(w, "could not read request body", http.StatusBadRequest)
        return
    }
    // 提取请求模型及思考等级用于日志，模型用于一致性判断，解析失败不影响转发。
    generation := r.Method == http.MethodPost && r.URL.Path == codexAPIPath+"/responses"
    compact := r.Method == http.MethodPost && r.URL.Path == codexAPIPath+"/responses/compact"
    if generation || compact {
        state.model, state.reasoningEffort = requestModelMetadata(body, r.Header.Get("Content-Encoding"))
    }
    // 每个客户端请求仅在首次转发前记录一次开始日志，重试时不重复记录。
    state.start()
    upstream, err := cfg.UpstreamURL()
    if err != nil {
        state.status, state.networkError = http.StatusBadGateway, err.Error()
        http.Error(w, "upstream request failed", http.StatusBadGateway)
        return
    }
    for attempt := 0; ; attempt++ {
        if r.Context().Err() != nil {
            return
        }
        state.resetAttempt(attempt)
        // 首次请求不计入重试次数，0 表示不限次数。
        canRetry := cfg.MaxRetries == 0 || attempt < cfg.MaxRetries
        retry := p.executeAttempt(w, r, body, upstream, cfg, &state, generation, compact, canRetry)
        if !retry || r.Context().Err() != nil {
            return
        }
        delay := retryDelay(cfg, attempt)
        state.logRetry(cfg.MaxRetries, attempt+1, delay)
        // 退避等待绑定客户端上下文，取消请求时立即终止重试。
        if !wait(r.Context(), delay) {
            return
        }
    }
}

// executeAttempt 执行一次上游请求，处理响应并在结束时释放本次尝试的资源。
//
// # 参数
//
//   - w：客户端响应写入器。
//   - r：客户端原始请求。
//   - body：原始请求体。
//   - upstream：从本次请求配置快照解析出的上游地址。
//   - cfg：本次请求的配置快照。
//   - state：请求状态及日志上下文。
//   - generation：是否为生成接口。
//   - compact：是否为上下文压缩接口。
//   - canRetry：是否还有可用重试次数。
//
// # 返回值
//
//   - bool：本次尝试需要重试时为 true。
func (p *Proxy) executeAttempt(w http.ResponseWriter, r *http.Request, body []byte, upstream *url.URL, cfg config.Config, state *requestState, generation, compact, canRetry bool) bool {
    attemptCtx, cancel := context.WithCancel(r.Context())
    defer cancel()
    if p.logger.Enabled(logging.Debug) {
        attemptCtx = state.traceAttempt(attemptCtx, generation || compact)
        defer state.attempt.close()
    }
    res, err := p.request(r.WithContext(attemptCtx), body, upstream)
    if err != nil {
        state.failure = failureOther
        if r.Context().Err() != nil {
            return false
        }
        state.networkError = networkErrorText(err)
        if retryableTransport(err) && canRetry {
            return true
        }
        state.status = http.StatusBadGateway
        http.Error(w, "upstream request failed", http.StatusBadGateway)
        return false
    }
    state.status = res.StatusCode
    state.contentType = res.Header.Get("Content-Type")
    state.contentEncoding = res.Header.Get("Content-Encoding")
    if generation || compact {
        state.observeModel(res.Header.Get("OpenAI-Model"))
    }
    res.Body = &idleBody{ReadCloser: res.Body, timeout: UpstreamIdleTimeout, cancel: cancel}
    defer res.Body.Close()
    mediaType, _, _ := mime.ParseMediaType(state.contentType)
    // 生成接口成功响应直接按 SSE 解析；压缩接口以响应类型区分 JSON 与 SSE。
    if res.StatusCode >= 200 && res.StatusCode < 300 {
        if generation || (compact && mediaType == "text/event-stream") {
            return stream(w, res, canRetry, state, cfg.StreamMode, r.Context())
        }
        if mediaType == "text/event-stream" {
            // 普通流式接口保持实时透传，不套用 Codex 生成事件规则。
            return relayStream(w, res, canRetry, state, r.Context())
        }
    }
    // 普通响应在收到响应头时记录时间，完整接收且无需重试后再输出日志。
    state.markResponse()
    return handleResponse(w, res, canRetry, state, r.Context())
}
