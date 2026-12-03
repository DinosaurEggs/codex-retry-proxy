package proxy

import (
    "bufio"
    "context"
    "fmt"
    "io"
    "net/http"
    "net/http/httptest"
    "net/url"
    "strings"
    "sync/atomic"
    "testing"
    "time"

    "codex-retry-proxy/internal/config"
    "codex-retry-proxy/internal/logging"
)

// endpoint 为测试使用的 Codex 生成接口路径。
const endpoint = "/backend-api/codex/responses"
// created 模拟 SSE 响应创建事件。
const created = "data: {\"type\":\"response.created\"}\n\n"
// delta 模拟模型生成的文本增量事件。
const delta = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"
// failed 模拟响应失败事件，包含官方过载错误码及 CRLF 换行。
const failed = "event: response.failed\r\ndata: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_is_overloaded\"}}}\r\n\r\n"
// overload 模拟 SSE error 事件中的模型过载错误。
const overload = "data: {\"type\":\"error\",\"error\":{\"type\":\"service_unavailable_error\",\"code\":\"server_is_overloaded\"}}\n\n"
// completed 模拟 SSE 响应正常完成事件。
const completed = "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp-test\"}}\n\n"
// success 为测试使用的一次完整成功 SSE 响应。
const success = created + delta + completed

// testConfig 创建指定流式模式的测试配置，并缩短等待间隔以加快测试。
//
// # 参数
//
//   - mode：待测试的流式处理模式，buffered 或 realtime。
//
// # 返回值
//
//   - config.Config：使用指定流式模式及缩短的重试间隔的测试配置。
func testConfig(mode string) config.Config {
    cfg := config.Default()
    cfg.StreamMode, cfg.MaxRetries, cfg.RetryDelayMS, cfg.MaxRetryDelayMS = mode, 2, 1, 1
    return cfg
}

// newTestProxy 创建使用测试配置及隔离日志输出的代理实例。
//
// # 参数
//
//   - t：测试对象，用于注册日志清理。
//   - target：模拟上游地址；为 nil 时使用 cfg 中的地址。
//   - transport：测试 HTTP 传输层。
//   - cfg：测试配置。
//
// # 返回值
//
//   - *Proxy：初始化后的代理实例。
func newTestProxy(t *testing.T, target *url.URL, transport http.RoundTripper, cfg config.Config) *Proxy {
    t.Helper()
    logger, err := logging.New(cfg.LogLevel, cfg.LogToFile, cfg.LogFilePath, "")
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(logger.Close)
    if target != nil {
        cfg.BaseURL = target.String()
    }
    return New(transport, cfg, logger)
}

// testProxy 启动本地模拟上游和代理服务，并在测试结束时释放资源。
//
// # 参数
//
//   - t：当前测试对象，用于报告错误和注册清理函数。
//   - cfg：模拟代理服务使用的运行配置。
//   - handler：模拟上游服务的 HTTP 请求处理函数。
//
// # 返回值
//
//   - *httptest.Server：启动完成的本地代理测试服务器。
func testProxy(t *testing.T, cfg config.Config, handler http.HandlerFunc) *httptest.Server {
    t.Helper()
    upstream := httptest.NewServer(handler)
    t.Cleanup(upstream.Close)
    target, err := url.Parse(upstream.URL)
    if err != nil {
        t.Fatal(err)
    }
    server := httptest.NewServer(newTestProxy(t, target, upstream.Client().Transport, cfg))
    t.Cleanup(server.Close)
    return server
}

// post 使用模拟认证信息向指定代理路径发送 POST 请求，并注册响应体清理操作。
//
// # 参数
//
//   - t：当前测试对象，用于报告错误并注册响应体清理函数。
//   - server：接收请求的本地代理测试服务器。
//   - path：要访问的接口路径，可包含查询参数。
//
// # 返回值
//
//   - *http.Response：代理服务器返回的 HTTP 响应，响应体在测试清理时关闭。
func post(t *testing.T, server *httptest.Server, path string) *http.Response {
    t.Helper()
    req, err := http.NewRequest(http.MethodPost, server.URL+path, strings.NewReader(`{"model":"example","stream":true}`))
    if err != nil {
        t.Fatal(err)
    }
    req.Header.Set("Authorization", "Bearer simulated-token")
    req.Header.Set("ChatGPT-Account-ID", "simulated-account")
    req.Header.Set("Content-Type", "application/json")
    res, err := server.Client().Do(req)
    if err != nil {
        t.Fatal(err)
    }
    t.Cleanup(func() { res.Body.Close() })
    return res
}

// assertBody 校验 HTTP 响应状态码和原始响应体是否符合预期。
//
// # 参数
//
//   - t：当前测试对象，用于报告断言失败。
//   - res：需要读取并校验的 HTTP 响应。
//   - status：预期的 HTTP 状态码。
//   - expected：预期的完整响应体字符串。
func assertBody(t *testing.T, res *http.Response, status int, expected string) {
    t.Helper()
    b, err := io.ReadAll(res.Body)
    if err != nil {
        t.Fatal(err)
    }
    if res.StatusCode != status || string(b) != expected {
        t.Fatalf("got status %d body %q; want status %d body %q", res.StatusCode, b, status, expected)
    }
}

// TestOverloadReplay 验证 HTTP 5xx 和 SSE 重试、终止性错误透传及原始请求信息保留。
//
// # 参数
//
//   - t：当前测试对象，用于运行错误识别及请求重放子测试。
func TestOverloadReplay(t *testing.T) {
    for _, tc := range []struct {
        name, mode, first string
        status, calls     int
        result            string
    }{
        {"http error", "buffered", `{"error":{"code":"server_is_overloaded"}}`, 503, 2, success},
        {"529", "buffered", `busy`, 529, 2, success},
        {"529 with overload code", "buffered", `{"error":{"code":"server_is_overloaded"}}`, 529, 2, success},
        {"top-level type", "buffered", `{"type":"overloaded_error"}`, 503, 2, success},
        {"internal codex code", "buffered", `{"error":{"code":"server_overloaded"}}`, 503, 2, success},
        {"message only", "buffered", `{"error":{"code":"server_error","message":"Selected model is at capacity"}}`, 503, 2, success},
        {"slow_down", "buffered", `{"error":{"code":"slow_down","message":"Our servers are currently overloaded"}}`, 503, 2, success},
        {"policy capacity", "buffered", `{"error":{"code":"policy_capacity_unavailable"}}`, 503, 2, success},
        {"buffered late error", "buffered", created + delta + failed, 200, 2, success},
        {"buffered error event", "buffered", overload, 200, 2, success},
        {"realtime early error", "realtime", created + overload, 200, 2, success},
        {"realtime late error", "realtime", created + delta + failed, 200, 1, created + delta + failed},
        {"non-overload quota", "buffered", `{"error":{"code":"insufficient_quota"}}`, 429, 1, `{"error":{"code":"insufficient_quota"}}`},
        {"non-overload HTTP 503", "buffered", `{"error":{"code":"server_error"}}`, 503, 2, success},
        {"non-overload SSE", "buffered", `data: {"type":"error","error":{"code":"invalid_prompt"}}` + "\n\n", 200, 1, `data: {"type":"error","error":{"code":"invalid_prompt"}}` + "\n\n"},
        {"ordinary model output", "buffered", `data: {"type":"response.output_text.delta","delta":"server_is_overloaded"}` + "\n\n" + completed, 200, 1, `data: {"type":"response.output_text.delta","delta":"server_is_overloaded"}` + "\n\n" + completed},
    } {
        t.Run(tc.name, func(t *testing.T) {
            var calls atomic.Int32
            server := testProxy(t, testConfig(tc.mode), func(w http.ResponseWriter, r *http.Request) {
                b, _ := io.ReadAll(r.Body)
                if r.URL.RequestURI() != "/responses?client=example" || r.Header.Get("Authorization") != "Bearer simulated-token" || r.Header.Get("ChatGPT-Account-ID") != "simulated-account" || string(b) != `{"model":"example","stream":true}` {
                    t.Error("request was not forwarded unchanged")
                }
                // 首次请求返回当前用例指定的响应，后续请求返回成功的 SSE 响应。
                if calls.Add(1) == 1 {
                    if tc.status == 200 {
                        w.Header().Set("Content-Type", "text/event-stream")
                    } else {
                        w.Header().Set("Content-Type", "application/json")
                    }
                    w.WriteHeader(tc.status)
                    fmt.Fprint(w, tc.first)
                    return
                }
                w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
                w.Header().Set("X-Codex-Plan-Type", "plus")
                fmt.Fprint(w, success)
            })
            res := post(t, server, endpoint+"?client=example")
            status := tc.status
            if tc.calls > 1 {
                status = 200
                if res.Header.Get("X-Codex-Plan-Type") != "plus" {
                    t.Error("final response header missing")
                }
            }
            assertBody(t, res, status, tc.result)
            if int(calls.Load()) != tc.calls {
                t.Fatalf("calls = %d, want %d", calls.Load(), tc.calls)
            }
        })
    }
}

// TestOverloadWithoutContentType 验证生成接口缺少 Content-Type 时仍按 SSE 协议识别过载并重试。
//
// # 参数
//
//   - t：当前测试对象，用于验证缓存模式及实时模式的请求重放。
func TestOverloadWithoutContentType(t *testing.T) {
    for _, mode := range []string{"buffered", "realtime"} {
        t.Run(mode, func(t *testing.T) {
            var calls atomic.Int32
            server := testProxy(t, testConfig(mode), func(w http.ResponseWriter, r *http.Request) {
                // 禁止 Go 自动推断 Content-Type，复现真实上游缺少该响应头的情况。
                w.Header()["Content-Type"] = nil
                w.WriteHeader(http.StatusOK)
                if calls.Add(1) == 1 {
                    fmt.Fprint(w, created+overload)
                    return
                }
                fmt.Fprint(w, success)
            })
            assertBody(t, post(t, server, endpoint), http.StatusOK, success)
            if calls.Load() != 2 {
                t.Fatalf("calls = %d, want 2", calls.Load())
            }
        })
    }
}

// TestRetryLimit 验证有限次数重试和无限次数重试的行为。
//
// # 参数
//
//   - t：当前测试对象，用于运行不同重试次数限制的子测试。
func TestRetryLimit(t *testing.T) {
    for _, limit := range []int{0, 1, 2} {
        t.Run(fmt.Sprint(limit), func(t *testing.T) {
            cfg := testConfig("buffered")
            cfg.MaxRetries = limit
            var calls atomic.Int32
            server := testProxy(t, cfg, func(w http.ResponseWriter, r *http.Request) {
                w.Header().Set("Content-Type", "text/event-stream")
                if calls.Add(1) < 5 {
                    fmt.Fprint(w, overload)
                    return
                }
                fmt.Fprint(w, success)
            })
            want, count := overload, limit+1
            if limit == 0 {
                want, count = success, 5
            }
            assertBody(t, post(t, server, endpoint), 200, want)
            if calls.Load() != int32(count) {
                t.Fatalf("calls = %d, want %d", calls.Load(), count)
            }
        })
    }
}

// TestCancellationDuringRetry 验证客户端取消请求后代理能够立即结束等待，不再请求上游。
//
// # 参数
//
//   - t：当前测试对象，用于检查取消行为及等待是否及时结束。
func TestCancellationDuringRetry(t *testing.T) {
    cfg := testConfig("buffered")
    cfg.MaxRetries, cfg.RetryDelayMS, cfg.MaxRetryDelayMS = 0, 5000, 5000
    first := make(chan struct{})
    var calls atomic.Int32
    server := testProxy(t, cfg, func(w http.ResponseWriter, r *http.Request) {
        if calls.Add(1) == 1 {
            close(first)
        }
        w.Header().Set("Content-Type", "text/event-stream")
        fmt.Fprint(w, overload)
    })
    ctx, cancel := context.WithCancel(context.Background())
    defer cancel()
    req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+endpoint, strings.NewReader("{}"))
    done := make(chan error, 1)
    go func() {
        res, err := server.Client().Do(req)
        if res != nil {
            res.Body.Close()
        }
        done <- err
    }()
    select {
    case <-first:
    case <-time.After(2 * time.Second):
        t.Fatal("request did not reach upstream")
    }
    // 等待首次请求到达上游后取消客户端请求，验证长时间退避可被中断。
    cancel()
    select {
    case err := <-done:
        if err == nil {
            t.Fatal("expected cancellation")
        }
    case <-time.After(time.Second):
        t.Fatal("client did not cancel")
    }
    if calls.Load() != 1 {
        t.Fatal("unexpected retry")
    }
    start := time.Now()
    server.Close()
    if time.Since(start) > time.Second {
        t.Fatal("proxy did not stop waiting after cancellation")
    }
}

// TestRealtimeFlush 验证实时模式能够在上游响应结束之前向客户端刷新 SSE 数据。
//
// # 参数
//
//   - t：当前测试对象，用于检查 SSE 数据是否及时刷新。
func TestRealtimeFlush(t *testing.T) {
    finish := make(chan struct{})
    server := testProxy(t, testConfig("realtime"), func(w http.ResponseWriter, r *http.Request) {
        w.Header().Set("Content-Type", "text/event-stream")
        fmt.Fprint(w, created+delta)
        // 先发送部分数据，再阻塞剩余响应，以确认代理能够实时转发。
        w.(http.Flusher).Flush()
        select {
        case <-finish:
        case <-r.Context().Done():
            return
        }
        fmt.Fprint(w, completed)
    })
    defer close(finish)
    server.Client().Timeout = 2 * time.Second
    res := post(t, server, endpoint)
    b := make([]byte, len(created+delta))
    if _, err := io.ReadFull(res.Body, b); err != nil || string(b) != created+delta {
        t.Fatalf("initial SSE not flushed: %s, %v", b, err)
    }
}

// TestUpstreamAPIPath 验证上游基础地址拼接接口路径，以及转义路径和查询参数透传。
//
// # 参数
//
//   - t：当前测试对象，用于检查不同基础地址下的请求路径。
func TestUpstreamAPIPath(t *testing.T) {
    const officialPath = "/backend-api/codex"
    for _, tc := range []struct {
        name, basePath, incoming, want string
    }{
        {"ChatGPT response", officialPath, endpoint, endpoint},
        {"ChatGPT compact", officialPath + "/", endpoint + "/compact", endpoint + "/compact"},
        {"third party root", "", endpoint, "/responses"},
        {"third party prefix", "/v1", endpoint, "/v1/responses"},
        {"encoded suffix", "/v1/", endpoint + "/id%2Fpart?flag&q=a%2Fb", "/v1/responses/id%2Fpart?flag&q=a%2Fb"},
        {"direct endpoint", "/v1", "/models", "/v1/models"},
        {"prefix boundary", "/v1", "/backend-api/codex-tools/models", "/v1/backend-api/codex-tools/models"},
    } {
        t.Run(tc.name, func(t *testing.T) {
            upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
                if r.RequestURI != tc.want {
                    t.Errorf("upstream request URI = %q, want %q", r.RequestURI, tc.want)
                }
                w.WriteHeader(http.StatusNoContent)
            }))
            defer upstream.Close()
            cfg := testConfig("buffered")
            cfg.BaseURL = upstream.URL + tc.basePath
            p := newTestProxy(t, nil, upstream.Client().Transport, cfg)
            rec := httptest.NewRecorder()
            p.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.incoming, nil))
            if rec.Code != http.StatusNoContent {
                t.Fatalf("status = %d, want %d", rec.Code, http.StatusNoContent)
            }
        })
    }
}

// TestOtherRoutesAndCompact 验证上下文压缩接口支持过载重试，普通路由正常转发。
//
// # 参数
//
//   - t：当前测试对象，用于检查普通路由及上下文压缩接口的请求结果。
func TestOtherRoutesAndCompact(t *testing.T) {
    var calls atomic.Int32
    server := testProxy(t, testConfig("buffered"), func(w http.ResponseWriter, r *http.Request) {
        if r.URL.Path == "/responses/compact" && calls.Add(1) == 1 {
            w.WriteHeader(503)
            fmt.Fprint(w, `{"error":{"code":"server_is_overloaded"}}`)
            return
        }
        w.Header().Set("Content-Type", "application/json")
        fmt.Fprint(w, `{"ok":true}`)
    })
    assertBody(t, post(t, server, endpoint+"/compact"), 200, `{"ok":true}`)
    res, err := server.Client().Get(server.URL + "/backend-api/codex/models?client_version=1")
    if err != nil {
        t.Fatal(err)
    }
    defer res.Body.Close()
    assertBody(t, res, 200, `{"ok":true}`)
    if calls.Load() != 2 {
        t.Fatal("compact retry missing")
    }
}

// TestLargeAndMultilineFrame 验证大尺寸、多行 SSE 事件的解析及原始字节保留。
//
// # 参数
//
//   - t：当前测试对象，用于断言大尺寸、多行 SSE 事件解析及原始字节保留。
func TestLargeAndMultilineFrame(t *testing.T) {
    raw := "event: response.failed\r\ndata: {\"type\":\"response.failed\",\r\ndata: \"response\":{\"error\":{\"code\":\"server_is_overloaded\",\"message\":\"" + strings.Repeat("x", 100000) + "\"}}}\r\n\r\n"
    f, err := readFrame(bufio.NewReader(strings.NewReader(raw)))
    overloaded, _, _ := f.classify()
    if err != nil || !overloaded || string(f.raw) != raw {
        t.Fatal("large multiline frame was not parsed and preserved")
    }
}

// TestRetryDelay 验证指数退避、随机抖动及每次等待时间的配置上限。
//
// # 参数
//
//   - t：当前测试对象，用于断言各次重试的等待时间。
func TestRetryDelay(t *testing.T) {
    cfg := testConfig("buffered")
    cfg.RetryDelayMS, cfg.MaxRetryDelayMS = 500, 3000
    for _, tc := range []struct {
        attempt int
        lower, upper time.Duration
    }{
        {0, 500*time.Millisecond, 625*time.Millisecond},
        {1, time.Second, 1250*time.Millisecond},
        {2, 2*time.Second, 2500*time.Millisecond},
        {3, 3*time.Second, 3*time.Second},
        {20, 3*time.Second, 3*time.Second},
    } {
        // 多次计算以覆盖随机抖动，所有结果均须处于预期区间。
        for i := 0; i < 100; i++ {
            if got := retryDelay(cfg, tc.attempt); got < tc.lower || got > tc.upper {
                t.Fatalf("attempt %d: delay %v outside [%v, %v]", tc.attempt, got, tc.lower, tc.upper)
            }
        }
    }
}

// TestIgnoreRetryAfter 验证 HTTP 和 SSE 错误中的上游等待建议不会影响本地重试间隔。
//
// # 参数
//
//   - t：当前测试对象，用于执行不同上游错误格式的回归测试。
func TestIgnoreRetryAfter(t *testing.T) {
    for _, tc := range []struct {
        name string
        status int
        body string
    }{
        {"HTTP header", http.StatusServiceUnavailable, `{"error":{"code":"server_is_overloaded"}}`},
        {"SSE error headers", http.StatusOK, "data: " + `{"type":"error","error":{"code":"server_is_overloaded","headers":{"Retry-After":"318"}}}` + "\n\n"},
        {"SSE event headers", http.StatusOK, "data: " + `{"type":"error","error":{"code":"server_is_overloaded"},"headers":{"retry-after":318}}` + "\n\n"},
        {"SSE failed headers", http.StatusOK, "data: " + `{"type":"response.failed","response":{"error":{"code":"server_is_overloaded","headers":{"retry-after":"318"}}}}` + "\n\n"},
    } {
        t.Run(tc.name, func(t *testing.T) {
            var calls atomic.Int32
            server := testProxy(t, testConfig("buffered"), func(w http.ResponseWriter, r *http.Request) {
                if calls.Add(1) == 1 {
                    w.Header().Set("Retry-After", "318")
                    if tc.status == http.StatusOK {
                        w.Header().Set("Content-Type", "text/event-stream")
                    } else {
                        w.Header().Set("Content-Type", "application/json")
                    }
                    w.WriteHeader(tc.status)
                    fmt.Fprint(w, tc.body)
                    return
                }
                w.Header().Set("Content-Type", "text/event-stream")
                fmt.Fprint(w, success)
            })
            // 测试配置的等待时间为 1ms，若采用上游 318 秒建议则请求超时。
            server.Client().Timeout = 2 * time.Second
            assertBody(t, post(t, server, endpoint), http.StatusOK, success)
            if calls.Load() != 2 {
                t.Fatalf("calls = %d, want 2", calls.Load())
            }
        })
    }
}
