package proxy

import (
    "bytes"
    "fmt"
    "io"
    "log"
    "net/http"
    "net/http/httptest"
    "net/url"
    "strings"
    "sync/atomic"
    "testing"
    "time"

    "github.com/klauspost/compress/zstd"
)

// TestModelMismatchRetry 验证官方模型信息来源、重试限制及实时输出边界。
//
// # 参数
//
//   - t：当前测试对象，用于验证各类模型响应。
func TestModelMismatchRetry(t *testing.T) {
    for _, tc := range []struct {
        name, mode, header, first, result string
        limit, calls int
    }{
        {"HTTP mismatch", "buffered", "other", success, success, 2, 2},
        {"HTTP match", "buffered", "example", success, success, 2, 1},
        {"missing model", "buffered", "", success, success, 2, 1},
        {"nested headers", "buffered", "", `data: {"type":"response.created","response":{"headers":{"OpenAI-Model":"other"}}}`+"\n\n"+delta+completed, success, 2, 2},
        {"top-level headers", "buffered", "", `data: {"type":"response.created","headers":{"x-openai-model":["other"]}}`+"\n\n"+delta+completed, success, 2, 2},
        {"nested overrides top-level", "buffered", "", `data: {"type":"response.created","response":{"headers":{"OpenAI-Model":"example"}},"headers":{"OpenAI-Model":"other"}}`+"\n\n"+delta+completed, `data: {"type":"response.created","response":{"headers":{"OpenAI-Model":"example"}},"headers":{"OpenAI-Model":"other"}}`+"\n\n"+delta+completed, 2, 1},
        {"SSE overrides HTTP", "buffered", "other", `data: {"type":"response.created","response":{"headers":{"OpenAI-Model":"example"}}}`+"\n\n"+delta+completed, `data: {"type":"response.created","response":{"headers":{"OpenAI-Model":"example"}}}`+"\n\n"+delta+completed, 2, 1},
        {"ignore body model", "buffered", "", `data: {"type":"response.created","response":{"model":"other"}}`+"\n\n"+delta+completed, `data: {"type":"response.created","response":{"model":"other"}}`+"\n\n"+delta+completed, 2, 1},
        {"terminal error priority", "buffered", "other", `data: {"type":"response.failed","response":{"error":{"code":"insufficient_quota"}}}`+"\n\n", `data: {"type":"response.failed","response":{"error":{"code":"insufficient_quota"}}}`+"\n\n", 2, 1},
        {"explicit incomplete priority", "buffered", "other", `data: {"type":"response.incomplete","response":{}}`+"\n\n", `data: {"type":"response.incomplete","response":{}}`+"\n\n", 2, 1},
        {"realtime before output", "realtime", "other", success, success, 2, 2},
        {"realtime after output", "realtime", "example", created+delta+`data: {"type":"response.completed","response":{"id":"resp-test","headers":{"OpenAI-Model":"other"}}}`+"\n\n", created+delta+`data: {"type":"response.completed","response":{"id":"resp-test","headers":{"OpenAI-Model":"other"}}}`+"\n\n", 2, 1},
        {"exhausted", "buffered", "other", success, success, 1, 2},
    } {
        t.Run(tc.name, func(t *testing.T) {
            cfg := testConfig(tc.mode)
            cfg.MaxRetries = tc.limit
            var calls atomic.Int32
            server := testProxy(t, cfg, func(w http.ResponseWriter, r *http.Request) {
                b, err := io.ReadAll(r.Body)
                if err != nil || string(b) != `{"model":"example","stream":true}` || r.Header.Get("Authorization") != "Bearer simulated-token" {
                    t.Error("original request changed")
                }
                w.Header().Set("Content-Type", "text/event-stream")
                attempt := calls.Add(1)
                if attempt == 1 || tc.name == "exhausted" {
                    if tc.header != "" {
                        w.Header().Set("OpenAI-Model", tc.header)
                    }
                    fmt.Fprint(w, tc.first)
                    return
                }
                w.Header().Set("OpenAI-Model", "example")
                fmt.Fprint(w, success)
            })
            server.Client().Timeout = 2*time.Second
            res := post(t, server, endpoint)
            assertBody(t, res, 200, tc.result)
            if calls.Load() != int32(tc.calls) {
                t.Fatalf("calls=%d, want %d", calls.Load(), tc.calls)
            }
            if tc.calls > 1 && tc.name != "exhausted" && res.Header.Get("OpenAI-Model") != "example" {
                t.Fatal("retained response does not report requested model")
            }
        })
    }
}

// TestModelMismatchCompressed 验证 Zstd 请求模型比较、原始字节重放及模型不一致日志。
//
// # 参数
//
//   - t：当前测试对象，用于验证压缩请求。
func TestModelMismatchCompressed(t *testing.T) {
    encoder, err := zstd.NewWriter(nil)
    if err != nil {
        t.Fatal(err)
    }
    body := encoder.EncodeAll([]byte(`{"model":"example","input":"private-prompt"}`), nil)
    encoder.Close()
    var calls atomic.Int32
    upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        data, err := io.ReadAll(r.Body)
        if err != nil || !bytes.Equal(data, body) || r.Header.Get("Content-Encoding") != "zstd" {
            t.Error("compressed request changed")
        }
        w.Header().Set("Content-Type", "text/event-stream")
        if calls.Add(1) == 1 {
            w.Header().Set("OpenAI-Model", "other")
        } else {
            w.Header().Set("OpenAI-Model", "example")
        }
        fmt.Fprint(w, success)
    }))
    defer upstream.Close()
    target, err := url.Parse(upstream.URL)
    if err != nil {
        t.Fatal(err)
    }
    cfg := testConfig("buffered")
    cfg.LogLevel = "info"
    p := newTestProxy(t, target, upstream.Client().Transport, cfg)
    req := httptest.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
    req.Header.Set("Content-Encoding", "zstd")
    var output bytes.Buffer
    original := log.Writer()
    log.SetOutput(&output)
    defer log.SetOutput(original)
    recorder := httptest.NewRecorder()
    p.ServeHTTP(recorder, req)
    if recorder.Body.String() != success || calls.Load() != 2 {
        t.Fatal("compressed model mismatch not retried")
    }
    raw := output.String()
    for _, field := range []string{"请求模型与响应模型不一致", "请求模型=\"example\"", "响应模型=\"other\"", "响应模型=\"example\"", "重试次数=1"} {
        if !strings.Contains(raw, field) {
            t.Fatalf("missing model log field %q: %s", field, raw)
        }
    }
    if strings.Contains(raw, "private-prompt") {
        t.Fatal("private request body logged")
    }
    if strings.Contains(raw, "来源=") || strings.Contains(raw, "原因=") {
        t.Fatal("log contains removed fields")
    }
}

// TestCompactModelMismatch 验证普通 JSON 压缩响应中的 HTTP 模型信息及 4xx 优先规则。
//
// # 参数
//
//   - t：当前测试对象，用于验证压缩接口响应。
func TestCompactModelMismatch(t *testing.T) {
    for _, status := range []int{200, 429} {
        t.Run(fmt.Sprint(status), func(t *testing.T) {
            var calls atomic.Int32
            server := testProxy(t, testConfig("buffered"), func(w http.ResponseWriter, r *http.Request) {
                w.Header().Set("Content-Type", "application/json")
                if calls.Add(1) == 1 {
                    w.Header().Set("OpenAI-Model", "other")
                    w.WriteHeader(status)
                    fmt.Fprint(w, `{"first":true}`)
                    return
                }
                w.Header().Set("OpenAI-Model", "example")
                fmt.Fprint(w, `{"ok":true}`)
            })
            res := post(t, server, endpoint+"/compact")
            if status == 200 {
                assertBody(t, res, 200, `{"ok":true}`)
                if calls.Load() != 2 {
                    t.Fatal("compact model mismatch not retried")
                }
            } else {
                assertBody(t, res, 429, `{"first":true}`)
                if calls.Load() != 1 {
                    t.Fatal("4xx retried due to model mismatch")
                }
            }
        })
    }
}
