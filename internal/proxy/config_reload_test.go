package proxy

import (
    "context"
    "fmt"
    "net/http"
    "net/http/httptest"
    "net/url"
    "os"
    "path/filepath"
    "strings"
    "sync/atomic"
    "testing"
    "time"

    "codex-retry-proxy/internal/config"
)

// TestConfigReload 验证热更新、端口保留、无效配置保留及正在处理的请求使用配置快照。
//
// # 参数
//
//   - t：当前测试对象，用于验证配置监听与代理请求行为。
func TestConfigReload(t *testing.T) {
    path := filepath.Join(t.TempDir(), "config.jsonc")
    original := `{"max_retries":1,"retry_delay_ms":1,"max_retry_delay_ms":1,"debug":false,"config_reload_interval_ms":1000}`
    if err := os.WriteFile(path, []byte(original), 0644); err != nil {
        t.Fatal(err)
    }
    cfg, err := config.Load(path)
    if err != nil {
        t.Fatal(err)
    }
    ctx, cancel := context.WithCancel(context.Background())
    defer cancel()
    started, release := make(chan struct{}), make(chan struct{})
    var calls atomic.Int32
    upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        w.Header().Set("Content-Type", "text/event-stream")
        attempt := calls.Add(1)
        if attempt == 1 {
            close(started)
            select {
            case <-release:
            case <-ctx.Done():
                return
            }
        }
        if attempt < 5 {
            fmt.Fprint(w, overload)
        } else {
            fmt.Fprint(w, success)
        }
    }))
    defer upstream.Close()
    defer cancel()
    target, err := url.Parse(upstream.URL)
    if err != nil {
        t.Fatal(err)
    }
    p := New(target, upstream.Client().Transport, cfg)
    go p.WatchConfig(ctx, path)
    old := httptest.NewRecorder()
    done := make(chan struct{})
    go func() {
        p.ServeHTTP(old, httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader("{}")).WithContext(ctx))
        close(done)
    }()
    select {
    case <-started:
    case <-time.After(3 * time.Second):
        t.Fatal("initial request did not reach upstream")
    }
    changed := `{"port":9876,"stream_mode":"realtime","max_retries":0,"retry_delay_ms":2,"max_retry_delay_ms":4,"debug":true,"config_reload_interval_ms":50}`
    if err := os.WriteFile(path, []byte(changed), 0644); err != nil {
        t.Fatal(err)
    }
    want := config.Config{Port: cfg.Port, StreamMode: "realtime", MaxRetries: 0, RetryDelayMS: 2, MaxRetryDelayMS: 4, Debug: true, ConfigReloadIntervalMS: 50}
    deadline := time.Now().Add(3 * time.Second)
    for *p.cfg.Load() != want {
        if time.Now().After(deadline) {
            t.Fatalf("configuration not reloaded: %+v", *p.cfg.Load())
        }
        time.Sleep(20 * time.Millisecond)
    }
    // 编辑过程中出现无效 JSON 时，保留最新有效配置。
    if err := os.WriteFile(path, []byte("{"), 0644); err != nil {
        t.Fatal(err)
    }
    time.Sleep(2 * time.Duration(want.ConfigReloadIntervalMS) * time.Millisecond)
    if *p.cfg.Load() != want {
        t.Fatal("invalid configuration replaced valid snapshot")
    }
    // 将检查间隔缩短后，新配置须在原一秒周期之前被检查到。
    changed = strings.Replace(changed, `"debug":true`, `"debug":false`, 1)
    if err := os.WriteFile(path, []byte(changed), 0644); err != nil {
        t.Fatal(err)
    }
    want.Debug = false
    deadline = time.Now().Add(500 * time.Millisecond)
    for *p.cfg.Load() != want {
        if time.Now().After(deadline) {
            t.Fatal("new configuration check interval did not take effect")
        }
        time.Sleep(10 * time.Millisecond)
    }
    close(release)
    select {
    case <-done:
    case <-time.After(3 * time.Second):
        t.Fatal("active request did not finish")
    }
    if old.Body.String() != overload || calls.Load() != 2 {
        t.Fatal("active request did not retain original retry limit")
    }
    // 后续请求读取最新配置，继续重试直至成功。
    next := httptest.NewRecorder()
    p.ServeHTTP(next, httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader("{}")).WithContext(ctx))
    if next.Body.String() != success || calls.Load() != 5 {
        t.Fatal("new request did not use reloaded retry limit")
    }
}
