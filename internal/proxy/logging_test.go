package proxy

import (
    "bytes"
    "context"
    "errors"
    "fmt"
    "io"
    "log"
    "net"
    "net/http"
    "net/http/httptest"
    "net/url"
    "strings"
    "syscall"
    "testing"
    "time"

    "codex-retry-proxy/internal/logging"

    "github.com/klauspost/compress/zstd"
)

// TestRequestLogging 验证日志开关、请求开始与结束、重试关联编号及实际失败结果。
//
// # 参数
//
//   - t：当前测试对象，用于执行日志场景子测试。
func TestRequestLogging(t *testing.T) {
    for _, tc := range []struct {
        name, method, path, first, second, mode, firstModel string
        reasoning, wantEffort string
        status, maxRetries int
        debug, cancelled, compressed bool
        level logging.Level
        abort, truncate bool
        want []string
    }{
        {name: "success disabled", method: "POST", path: endpoint, first: success, status: 200},
        {name: "warn retry success", method: "POST", path: endpoint, first: overload, second: success, status: 200, maxRetries: 1, level: logging.Warn,
            want: []string{"[WARN] [000001] 模型过载"}},
        {name: "error exhausted", method: "POST", path: endpoint, first: overload, status: 200, maxRetries: 1, level: logging.Error,
            want: []string{"[ERROR] [000001] 请求失败"}},
        {name: "off exhausted", method: "POST", path: endpoint, first: overload, status: 200, maxRetries: 1, level: logging.Off},
        {name: "off retry success", method: "POST", path: endpoint, first: overload, second: success, status: 200, maxRetries: 1, level: logging.Off},
        {name: "success enabled", method: "POST", path: endpoint, first: success, status: 200, debug: true,
            want: []string{"[DEBUG] [000001] 请求开始，方法=POST，路径=\"/backend-api/codex/responses\"，请求模型=\"test-model\"", "[DEBUG] [000001] 请求发送成功，耗时=", "[DEBUG] [000001] 模型开始响应，状态码=200，耗时=", "[DEBUG] [000001] 响应完成，重试次数=0"}},
        {name: "reasoning effort", method: "POST", path: endpoint, first: success, status: 200, debug: true, reasoning: `{"effort":"high"}`, wantEffort: "high",
            want: []string{"[DEBUG] [000001] 请求开始，方法=POST，路径=\"/backend-api/codex/responses\"，请求模型=\"test-model\"，思考等级=\"high\"", "[DEBUG] [000001] 请求发送成功，耗时=", "[DEBUG] [000001] 模型开始响应，状态码=200，耗时=", "[DEBUG] [000001] 响应完成，重试次数=0"}},
        {name: "invalid reasoning effort", method: "POST", path: endpoint, first: success, status: 200, debug: true, reasoning: `{"effort":123}`,
            want: []string{"[DEBUG] [000001] 请求开始，方法=POST，路径=\"/backend-api/codex/responses\"，请求模型=\"test-model\"", "[DEBUG] [000001] 请求发送成功，耗时=", "[DEBUG] [000001] 模型开始响应，状态码=200，耗时=", "[DEBUG] [000001] 响应完成，重试次数=0"}},
        {name: "retry success disabled", method: "POST", path: endpoint, first: overload, second: success, status: 200, maxRetries: 1, reasoning: `{"effort":"medium"}`, wantEffort: "medium",
            want: []string{"[WARN] [000001] 模型过载", "[INFO] [000001] 响应完成，方法=POST，路径=\"/backend-api/codex/responses\"，请求模型=\"test-model\"，思考等级=\"medium\""}},
        {name: "retry success enabled", method: "POST", path: endpoint, first: overload, second: success, status: 200, maxRetries: 0, debug: true,
            want: []string{"[DEBUG] [000001] 请求开始", "[DEBUG] [000001] 请求发送成功，耗时=", "[WARN] [000001] 模型过载", "[DEBUG] [000001] 请求发送成功，耗时=", "[DEBUG] [000001] 模型开始响应，状态码=200，耗时=", "[INFO] [000001] 响应完成，重试次数=1"}},
        {name: "compressed request and missing content type", method: "POST", path: endpoint, first: overload, second: success, status: 200, maxRetries: 1, debug: true, compressed: true, reasoning: `{"effort":"xhigh"}`, wantEffort: "xhigh",
            want: []string{"请求模型=\"test-model\"，思考等级=\"xhigh\"", "[DEBUG] [000001] 请求发送成功，耗时=", "[WARN] [000001] 模型过载", "[DEBUG] [000001] 请求发送成功，耗时=", "[DEBUG] [000001] 模型开始响应，状态码=200，耗时=", "[INFO] [000001] 响应完成，重试次数=1"}},
        {name: "buffered overload after output", method: "POST", path: endpoint, first: created+delta+overload, second: success, status: 200, maxRetries: 1, debug: true,
            want: []string{"[DEBUG] [000001] 请求开始", "[DEBUG] [000001] 请求发送成功", "[WARN] [000001] 模型过载", "[DEBUG] [000001] 请求发送成功", "[DEBUG] [000001] 模型开始响应，状态码=200，耗时=", "[INFO] [000001] 响应完成，重试次数=1"}},
        {name: "model mismatch after buffered output", method: "POST", path: endpoint, first: success, second: success, firstModel: "other-model", status: 200, maxRetries: 1, debug: true,
            want: []string{"[DEBUG] [000001] 请求开始", "[DEBUG] [000001] 请求发送成功", "[WARN] [000001] 请求模型与响应模型不一致", "[DEBUG] [000001] 请求发送成功", "[DEBUG] [000001] 模型开始响应，状态码=200，响应模型=\"test-model\"，耗时=", "[INFO] [000001] 响应完成，重试次数=1"}},
        {name: "realtime retry before output", method: "POST", path: endpoint, first: created+overload, second: success, mode: "realtime", status: 200, maxRetries: 1, debug: true,
            want: []string{"[DEBUG] [000001] 请求开始", "[DEBUG] [000001] 请求发送成功", "[WARN] [000001] 模型过载", "[DEBUG] [000001] 请求发送成功", "[DEBUG] [000001] 模型开始响应，状态码=200，耗时=", "[INFO] [000001] 响应完成，重试次数=1"}},
        {name: "completion without output", method: "POST", path: endpoint, first: created+completed, status: 200, debug: true,
            want: []string{"[DEBUG] [000001] 请求开始", "[DEBUG] [000001] 请求发送成功", "[DEBUG] [000001] 模型开始响应，状态码=200，耗时=", "[DEBUG] [000001] 响应完成，重试次数=0"}},
        {name: "exhausted", method: "POST", path: endpoint, first: overload, status: 200, maxRetries: 1,
            want: []string{"[WARN] [000001] 模型过载", "[ERROR] [000001] 请求失败，状态码=200，错误码=\"server_is_overloaded\"，重试次数=1"}},
        {name: "http error", method: "POST", path: endpoint, first: `{"error":{"code":"insufficient_quota"}}`, status: 429,
            want: []string{"错误码=\"insufficient_quota\""}},
        {name: "http error enabled", method: "POST", path: endpoint, first: `{"error":{"code":"insufficient_quota"}}`, status: 429, debug: true,
            want: []string{"[DEBUG] [000001] 请求开始", "[DEBUG] [000001] 请求发送成功，耗时=", "[ERROR] [000001] 请求失败，状态码=429，错误码=\"insufficient_quota\""}},
        {name: "http overload exhausted", method: "POST", path: endpoint, first: `{"error":{"code":"server_is_overloaded"}}`, status: 503, maxRetries: 1,
            want: []string{"[WARN] [000001] 模型过载", "[ERROR] [000001] 请求失败，状态码=503，错误码=\"server_is_overloaded\"，重试次数=1"}},
        {name: "sse failed", method: "POST", path: endpoint, first: `data: {"type":"response.failed","response":{"error":{"code":"invalid_prompt"}}}` + "\n\n", status: 200,
            want: []string{"错误码=\"invalid_prompt\"，重试次数=0"}},
        {name: "sse incomplete", method: "POST", path: endpoint, first: created + delta, second: success, status: 200, maxRetries: 1, debug: true,
            want: []string{"[DEBUG] [000001] 请求开始", "[DEBUG] [000001] 请求发送成功，耗时=", "[WARN] [000001] SSE 流提前结束 (EOF)，状态码=200，重试次数=1/1，等待时间=", "[DEBUG] [000001] 请求发送成功，耗时=", "[DEBUG] [000001] 模型开始响应，状态码=200，耗时=", "[INFO] [000001] 响应完成，重试次数=1"}},
        {name: "connection closed", method: "POST", path: endpoint, second: success, status: 200, maxRetries: 1, abort: true,
            want: []string{"[WARN] [000001] 连接提前关闭 (EOF)，状态码=0", "[INFO] [000001] 响应完成"}},
        {name: "truncated response", method: "GET", path: "/backend-api/codex/models", first: "partial", second: `{"ok":true}`, status: 200, maxRetries: 1, truncate: true,
            want: []string{"[WARN] [000001] 连接意外中断 (unexpected EOF)，状态码=200", "[INFO] [000001] 响应完成"}},
        {name: "network retries exhausted", method: "POST", path: endpoint, first: created, status: 200, maxRetries: 1,
            want: []string{"[WARN] [000001] SSE 流提前结束 (EOF)，状态码=200", "[ERROR] [000001] SSE 流提前结束 (EOF)，状态码=200，重试次数=1"}},
        {name: "passthrough", method: "GET", path: "/backend-api/codex/models", first: `{"ok":true}`, status: 200, debug: true,
            want: []string{"[DEBUG] [000001] 请求开始，方法=GET，路径=\"/backend-api/codex/models\"", "[DEBUG] [000001] 请求发送成功，耗时=", "[DEBUG] [000001] 开始响应，状态码=200，耗时=", "[DEBUG] [000001] 响应完成，重试次数=0"}},
        {name: "cancel enabled", method: "POST", path: endpoint, cancelled: true, debug: true,
            want: []string{"[DEBUG] [000001] 请求开始", "[DEBUG] [000001] 请求取消，重试次数=0"}},
        {name: "cancel disabled", method: "POST", path: endpoint, cancelled: true},
    } {
        t.Run(tc.name, func(t *testing.T) {
            requestBody := []byte(`{"model":"test-model","input":"private-prompt"}`)
            if tc.reasoning != "" {
                requestBody = []byte(fmt.Sprintf(`{"model":"test-model","input":"private-prompt","reasoning":%s}`, tc.reasoning))
            }
            if tc.compressed {
                encoder, err := zstd.NewWriter(nil)
                if err != nil {
                    t.Fatal(err)
                }
                requestBody = encoder.EncodeAll(requestBody, nil)
                encoder.Close()
            }
            calls := 0
            upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
                // 验证压缩请求在首次转发及重试时均保留编码和原始字节。
                if tc.compressed {
                    actual, err := io.ReadAll(r.Body)
                    if err != nil || !bytes.Equal(actual, requestBody) || r.Header.Get("Content-Encoding") != "zstd" {
                        t.Error("compressed request changed")
                    }
                }
                calls++
                if calls == 1 && tc.abort {
                    panic(http.ErrAbortHandler)
                }
                body, status := tc.first, tc.status
                if tc.firstModel != "" {
                    model := tc.firstModel
                    if calls > 1 {
                        model = "test-model"
                    }
                    w.Header().Set("OpenAI-Model", model)
                }
                if calls > 1 && tc.second != "" {
                    body, status = tc.second, http.StatusOK
                }
                if tc.compressed {
                    w.Header()["Content-Type"] = nil
                } else if strings.HasPrefix(body, "data:") {
                    w.Header().Set("Content-Type", "text/event-stream")
                } else {
                    w.Header().Set("Content-Type", "application/json")
                }
                if calls == 1 && tc.truncate {
                    w.Header().Set("Content-Length", fmt.Sprint(len(body)+100))
                }
                w.WriteHeader(status)
                fmt.Fprint(w, body)
            }))
            defer upstream.Close()
            target, err := url.Parse(upstream.URL)
            if err != nil {
                t.Fatal(err)
            }
            cfg := testConfig("buffered")
            cfg.LogLevel, cfg.MaxRetries = "info", tc.maxRetries
            if tc.debug {
                cfg.LogLevel = "debug"
            }
            if tc.level != "" {
                cfg.LogLevel = tc.level
            }
            if tc.mode != "" {
                cfg.StreamMode = tc.mode
            }
            p := newTestProxy(t, target, upstream.Client().Transport, cfg)
            req := httptest.NewRequest(tc.method, tc.path+"?token=private-query", bytes.NewReader(requestBody))
            req.Header.Set("Authorization", "Bearer private-token")
            if tc.compressed {
                req.Header.Set("Content-Encoding", "zstd")
            }
            if tc.cancelled {
                ctx, cancel := context.WithCancel(req.Context())
                cancel()
                req = req.WithContext(ctx)
            }
            // 直接执行代理处理函数，确保日志在断言前全部写入。
            var output bytes.Buffer
            original := log.Writer()
            log.SetOutput(&output)
            defer log.SetOutput(original)
            p.ServeHTTP(httptest.NewRecorder(), req)
            raw := strings.TrimSpace(output.String())
            var lines []string
            if raw != "" {
                lines = strings.Split(raw, "\n")
            }
            if len(lines) != len(tc.want) {
                t.Fatalf("got %d log lines, want %d: %s", len(lines), len(tc.want), raw)
            }
            for i, expected := range tc.want {
                if !strings.Contains(lines[i], expected) {
                    t.Fatalf("log %d does not contain %q: %s", i, expected, lines[i])
                }
            }
            // 开启调试日志时，结束日志不得重复开始日志中的请求信息。
            if tc.debug && len(lines) > 0 {
                last := lines[len(lines)-1]
                if strings.Contains(last, "方法=") || strings.Contains(last, "路径=") || strings.Contains(last, "请求模型=") || strings.Contains(last, "思考等级=") {
                    t.Fatalf("duplicated request details: %s", last)
                }
            }
            if tc.wantEffort == "" {
                if strings.Contains(raw, "思考等级=") {
                    t.Fatalf("unexpected reasoning effort: %s", raw)
                }
            } else if strings.Count(raw, "思考等级=") != 1 || !strings.Contains(raw, fmt.Sprintf("思考等级=%q", tc.wantEffort)) {
                t.Fatalf("incorrect reasoning effort: %s", raw)
            }
            if strings.Contains(raw, "private-") {
                t.Fatalf("log contains private request content: %s", raw)
            }
            if strings.Contains(raw, "=\"\"") {
                t.Fatalf("log contains empty fields: %s", raw)
            }
            if strings.Contains(raw, "来源=") || strings.Contains(raw, "原因=") || strings.Contains(raw, "异常=") {
                t.Fatalf("log contains removed fields: %s", raw)
            }
            for _, line := range lines {
                if strings.Contains(line, "响应完成") && strings.Contains(line, "EOF") {
                    t.Fatalf("successful retry retained previous exception: %s", line)
                }
                if strings.Contains(line, "[WARN]") {
                    expected := "重试次数=1，等待时间="
                    if tc.maxRetries > 0 {
                        expected = fmt.Sprintf("重试次数=1/%d，等待时间=", tc.maxRetries)
                    }
                    if !strings.Contains(line, expected) {
                        t.Fatalf("incorrect retry count format: %s", line)
                    }
                }
            }
        })
    }
}

// TestResponseTotalDuration 验证响应完成日志包含首次请求、所有重试等待及最终响应的总耗时。
//
// # 参数
//
//   - t：当前测试对象，用于验证两种流式模式下的请求总耗时。
func TestResponseTotalDuration(t *testing.T) {
    for _, mode := range []string{"buffered", "realtime"} {
        t.Run(mode, func(t *testing.T) {
            cfg := testConfig(mode)
            cfg.LogLevel = "debug"
            cfg.MaxRetries, cfg.RetryDelayMS, cfg.MaxRetryDelayMS = 2, 100, 100
            calls := 0
            upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
                calls++
                w.Header().Set("Content-Type", "text/event-stream")
                time.Sleep(50 * time.Millisecond)
                if calls <= 2 {
                    fmt.Fprint(w, overload)
                    return
                }
                fmt.Fprint(w, success)
            }))
            defer upstream.Close()
            target, err := url.Parse(upstream.URL)
            if err != nil {
                t.Fatal(err)
            }
            p := newTestProxy(t, target, upstream.Client().Transport, cfg)
            req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"model":"test-model"}`))
            recorder := httptest.NewRecorder()
            var output bytes.Buffer
            original := log.Writer()
            log.SetOutput(&output)
            defer log.SetOutput(original)

            started := time.Now()
            p.ServeHTTP(recorder, req)
            elapsed := time.Since(started)
            if recorder.Code != http.StatusOK || recorder.Body.String() != success {
                t.Fatal("unexpected final response")
            }
            lines := strings.Split(strings.TrimSpace(output.String()), "\n")
            _, value, ok := strings.Cut(lines[len(lines)-1], "响应完成，重试次数=2，耗时=")
            if !ok {
                t.Fatalf("missing completion log: %s", output.String())
            }
            duration, err := time.ParseDuration(value)
            // 三次上游处理各 50ms，两次固定重试等待各 100ms。
            if err != nil || duration < 350*time.Millisecond || duration > elapsed.Round(time.Millisecond) {
                t.Fatalf("total duration = %q, actual elapsed = %s, want at least 350ms and no more than elapsed", value, elapsed)
            }
            t.Logf("响应完成耗时=%s，实际请求耗时=%s", duration, elapsed.Round(time.Millisecond))
        })
    }
}

// TestNetworkErrorText 验证真实错误链的诊断信息及未知异常不泄露原始文本。
//
// # 参数
//
//   - t：当前测试对象，用于断言异常描述。
func TestNetworkErrorText(t *testing.T) {
    for _, tc := range []struct {
        err error
        want string
    }{
        {nil, ""},
        {io.EOF, "连接提前关闭 (EOF)"},
        {io.ErrUnexpectedEOF, "连接意外中断 (unexpected EOF)"},
        {context.DeadlineExceeded, "网络超时"},
        {&net.DNSError{IsTimeout: true}, "DNS 解析超时"},
        {&net.DNSError{IsNotFound: true}, "DNS 无法解析域名"},
        {&net.OpError{Op: "read", Err: syscall.ECONNRESET}, syscall.ECONNRESET.Error()},
        {&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, syscall.ECONNREFUSED.Error()},
        {errors.New("private-response"), "*errors.errorString"},
    } {
        if got := networkErrorText(tc.err); got != tc.want {
            t.Fatalf("exception = %q, want %q", got, tc.want)
        }
    }
}
