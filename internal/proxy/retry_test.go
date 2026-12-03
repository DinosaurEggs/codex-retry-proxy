package proxy

import (
    "context"
    "errors"
    "fmt"
    "io"
    "net/http"
    "net/http/httptest"
    "net/url"
    "strings"
    "sync/atomic"
    "testing"
    "time"
)

// TestHTTPRetryAcrossRoutes 验证所有普通 HTTP API 使用同一套状态码重试规则并保留请求。
//
// # 参数
//
//   - t：当前测试对象，用于执行状态码和方法的子测试。
func TestHTTPRetryAcrossRoutes(t *testing.T) {
    for _, status := range []int{400, 401, 403, 404, 408, 429, 499, 500, 501, 502, 503, 504, 505, 529, 599} {
        t.Run(fmt.Sprint(status), func(t *testing.T) {
            var calls atomic.Int32
            const path = "/backend-api/codex/tasks?client=example"
            const payload = `{"value":"original"}`
            const failure = `{"error":{"code":"example"}}`
            server := testProxy(t, testConfig("buffered"), func(w http.ResponseWriter, r *http.Request) {
                body, err := io.ReadAll(r.Body)
                if err != nil || string(body) != payload || r.Method != http.MethodPost ||
                    r.URL.RequestURI() != "/tasks?client=example" || r.Header.Get("Authorization") != "Bearer simulated" {
                    t.Error("request changed during forwarding")
                }
                w.Header().Set("Content-Type", "application/json")
                if calls.Add(1) == 1 {
                    w.WriteHeader(status)
                    fmt.Fprint(w, failure)
                    return
                }
                w.Header().Set("X-Final", "true")
                fmt.Fprint(w, `{"ok":true}`)
            })
            req, err := http.NewRequest(http.MethodPost, server.URL+path, strings.NewReader(payload))
            if err != nil {
                t.Fatal(err)
            }
            req.Header.Set("Authorization", "Bearer simulated")
            server.Client().Timeout = 2 * time.Second
            res, err := server.Client().Do(req)
            if err != nil {
                t.Fatal(err)
            }
            defer res.Body.Close()
            if status >= 500 {
                assertBody(t, res, 200, `{"ok":true}`)
                if calls.Load() != 2 || res.Header.Get("X-Final") != "true" {
                    t.Fatal("HTTP 5xx was not retried correctly")
                }
            } else {
                assertBody(t, res, status, failure)
                if calls.Load() != 1 {
                    t.Fatal("HTTP 4xx was retried")
                }
            }
        })
    }
}

// TestSSEFailureRules 验证所有已确认的 SSE 终止性错误和重试分支。
//
// # 参数
//
//   - t：当前测试对象，用于模拟 SSE 事件及流中断。
func TestSSEFailureRules(t *testing.T) {
    cases := []struct {
        name, mode, first string
        retry bool
    }{
        {"unknown error notification", "buffered", `data: {"type":"error","error":{"code":"unknown_error"}}`+"\n\n"+completed, false},
        {"error without code", "buffered", `data: {"type":"error","error":{}}`+"\n\n"+completed, false},
        {"failed unknown code", "buffered", `data: {"type":"response.failed","response":{"error":{"code":"unknown_error"}}}`+"\n\n", true},
        {"failed missing code", "buffered", `data: {"type":"response.failed","response":{"error":{}}}`+"\n\n", true},
        {"failed missing error", "buffered", `data: {"type":"response.failed","response":{}}`+"\n\n", true},
        {"failed missing response", "buffered", `data: {"type":"response.failed"}`+"\n\n", true},
        {"failed malformed error", "buffered", `data: {"type":"response.failed","response":{"error":"invalid"}}`+"\n\n", true},
        {"buffered premature EOF", "buffered", created+delta, true},
        {"realtime premature EOF before output", "realtime", created, true},
        {"realtime premature EOF after output", "realtime", created+delta, false},
        {"unknown notification then EOF", "buffered", `data: {"type":"error","error":{"code":"unknown_error"}}`+"\n\n", true},
        {"malformed ordinary event", "buffered", "data: {\n\n"+completed, false},
        {"invalid completed missing ID", "buffered", `data: {"type":"response.completed","response":{}}`+"\n\n", true},
        {"invalid completed malformed ID", "buffered", `data: {"type":"response.completed","response":{"id":123}}`+"\n\n", true},
        {"invalid completed usage", "buffered", `data: {"type":"response.completed","response":{"id":"resp","usage":{"input_tokens":1}}}`+"\n\n", true},
        {"valid completed usage", "buffered", `data: {"type":"response.completed","response":{"id":"resp","usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}}`+"\n\n", false},
        {"late invalid completion", "realtime", created+delta+`data: {"type":"response.completed","response":{}}`+"\n\n", false},
    }
    for _, reason := range []string{"interrupted", "max_output_tokens", "content_filter", "other", ""} {
        cases = append(cases, struct {
            name, mode, first string
            retry bool
        }{"incomplete "+reason, "buffered", created+fmt.Sprintf("data: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":%q}}}\n\n", reason), false})
    }
    for _, code := range []string{
        "server_is_overloaded", "policy_capacity_unavailable", "rate_limit_exceeded", "slow_down",
        "insufficient_quota", "credit_balance_exhausted", "organization_usage_limit_exceeded",
        "usage_limit_reached", "usage_not_included", "api_key_spend_limit_exceeded",
        "project_spend_limit_exceeded", "organization_spend_limit_exceeded", "budget_reached",
        "context_length_exceeded", "invalid_prompt", "invalid_access_program",
        "unsupported_access_program", "access_program_not_enabled", "model_not_found",
        "inference_hook_denied", "content_policy_violation", "misalignment_policy_violation",
        "cyber_policy", "bio_policy", "flex_unavailable", "audio_too_large", "audio_too_short",
        "invalid_audio", "invalid_audio_data", "invalid_audio_format", "missing_audio_sample_rate",
    } {
        // 独立列出预期的四个临时错误，其他列出的错误均不得重试。
        retry := code == "server_is_overloaded" || code == "policy_capacity_unavailable" || code == "rate_limit_exceeded" || code == "slow_down"
        for _, event := range []string{"error", "response.failed"} {
            data := fmt.Sprintf("data: {\"type\":\"error\",\"error\":{\"code\":%q}}\n\n", code)
            if event == "response.failed" {
                data = fmt.Sprintf("data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":%q}}}\n\n", code)
            }
            cases = append(cases, struct {
                name, mode, first string
                retry bool
            }{event+" "+code, "buffered", created+delta+data, retry})
        }
    }
    for _, tc := range cases {
        t.Run(tc.name, func(t *testing.T) {
            var calls atomic.Int32
            server := testProxy(t, testConfig(tc.mode), func(w http.ResponseWriter, r *http.Request) {
                w.Header().Set("Content-Type", "text/event-stream")
                if calls.Add(1) == 1 {
                    fmt.Fprint(w, tc.first)
                    return
                }
                fmt.Fprint(w, success)
            })
            server.Client().Timeout = 2 * time.Second
            want, count := tc.first, int32(1)
            if tc.retry {
                want, count = success, 2
            }
            assertBody(t, post(t, server, endpoint), 200, want)
            if calls.Load() != count {
                t.Fatalf("calls = %d, want %d", calls.Load(), count)
            }
        })
    }
}

// TestTransportReplay 验证真实 HTTP 连接断开和读取失败时的重试，以及已提交响应不能重放。
//
// # 参数
//
//   - t：当前测试对象，用于模拟各类上游传输中断。
func TestTransportReplay(t *testing.T) {
    for _, tc := range []struct {
        name, path, mode, partial string
        status int
        abortBeforeHeaders, retry bool
    }{
        {"connection closed before headers", "/backend-api/codex/models", "buffered", "", 200, true, true},
        {"ordinary truncated response", "/backend-api/codex/models", "buffered", "partial", 200, false, true},
        {"HTTP 4xx truncated response", "/backend-api/codex/models", "buffered", "partial", 429, false, false},
        {"SSE buffered truncated response", endpoint, "buffered", created+delta, 200, false, true},
        {"SSE realtime truncated before output", endpoint, "realtime", created, 200, false, true},
        {"SSE realtime truncated after output", endpoint, "realtime", created+delta, 200, false, false},
    } {
        t.Run(tc.name, func(t *testing.T) {
            var calls atomic.Int32
            server := testProxy(t, testConfig(tc.mode), func(w http.ResponseWriter, r *http.Request) {
                if tc.path == endpoint {
                    w.Header().Set("Content-Type", "text/event-stream")
                } else {
                    w.Header().Set("Content-Type", "application/json")
                }
                if calls.Add(1) == 1 {
                    if tc.abortBeforeHeaders {
                        panic(http.ErrAbortHandler)
                    }
                    // 声明超出实际正文的长度，触发真实的上游读取错误。
                    w.Header().Set("Content-Length", fmt.Sprint(len(tc.partial)+100))
                    w.WriteHeader(tc.status)
                    fmt.Fprint(w, tc.partial)
                    return
                }
                if tc.path == endpoint {
                    fmt.Fprint(w, success)
                } else {
                    fmt.Fprint(w, `{"ok":true}`)
                }
            })
            server.Client().Timeout = 2 * time.Second
            res := post(t, server, tc.path)
            if tc.retry {
                want := `{"ok":true}`
                if tc.path == endpoint {
                    want = success
                }
                assertBody(t, res, 200, want)
                if calls.Load() != 2 {
                    t.Fatal("network failure did not trigger retry")
                }
            } else {
                if _, err := io.ReadAll(res.Body); err == nil {
                    t.Fatal("truncated response was reported as complete")
                }
                if calls.Load() != 1 || res.StatusCode != tc.status {
                    t.Fatal("committed response or 4xx was retried")
                }
            }
        })
    }
}

// TestUpstreamIdleTimeout 验证无数据读取超时会取消本次上游请求并解除阻塞。
//
// # 参数
//
//   - t：当前测试对象，用于验证短间隔模拟空闲超时。
func TestUpstreamIdleTimeout(t *testing.T) {
    upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        w.WriteHeader(200)
        w.(http.Flusher).Flush()
        <-r.Context().Done()
    }))
    defer upstream.Close()
    ctx, cancel := context.WithCancel(context.Background())
    defer cancel()
    req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream.URL, nil)
    if err != nil {
        t.Fatal(err)
    }
    res, err := upstream.Client().Do(req)
    if err != nil {
        t.Fatal(err)
    }
    defer res.Body.Close()
    body := idleBody{ReadCloser: res.Body, timeout: 20*time.Millisecond, cancel: cancel}
    var buf [1]byte
    if _, err := body.Read(buf[:]); !errors.Is(err, context.DeadlineExceeded) || !retryableTransport(err) {
        t.Fatalf("incorrect idle timeout: %v", err)
    }
}

// TestCertificateFailure 验证证书校验失败不会触发代理重试。
//
// # 参数
//
//   - t：当前测试对象，用于模拟未受信任的 TLS 上游。
func TestCertificateFailure(t *testing.T) {
    upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        t.Error("untrusted TLS request reached handler")
    }))
    defer upstream.Close()
    target, err := url.Parse(upstream.URL)
    if err != nil {
        t.Fatal(err)
    }
    cfg := testConfig("buffered")
    cfg.MaxRetries = 0
    transport := http.DefaultTransport.(*http.Transport).Clone()
    defer transport.CloseIdleConnections()
    p := newTestProxy(t, target, transport, cfg)
    ctx, cancel := context.WithTimeout(context.Background(), time.Second)
    defer cancel()
    recorder := httptest.NewRecorder()
    p.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/backend-api/codex/models", nil).WithContext(ctx))
    if recorder.Code != http.StatusBadGateway || ctx.Err() != nil {
        t.Fatalf("certificate failure unexpectedly retried: status=%d, context=%v", recorder.Code, ctx.Err())
    }
}
