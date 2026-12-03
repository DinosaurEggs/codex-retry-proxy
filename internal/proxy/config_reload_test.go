package proxy

import (
    "context"
    "fmt"
    "net/http"
    "net/http/httptest"
    "os"
    "path/filepath"
    "strings"
    "sync/atomic"
    "testing"
    "time"

    "codex-retry-proxy/internal/config"
)

// TestConfigReload 验证上游和重试设置热更新、端口及无效配置处理，以及进行中请求使用配置快照。
//
// # 参数
//
//   - t：当前测试对象，用于验证配置监听与代理请求行为。
func TestConfigReload(t *testing.T) {
    path := filepath.Join(t.TempDir(), "config.jsonc")
    ctx, cancel := context.WithCancel(context.Background())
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
        if _, err := fmt.Fprint(w, overload); err != nil {
            t.Errorf("write original upstream response: %v", err)
        }
    }))
    defer upstream.Close()
    defer cancel()

    const prefix = "/gateway%2F/"
    const query = "id=a%2Fb&flag"
    var nextCalls atomic.Int32
    nextUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        if r.URL.EscapedPath() != strings.TrimSuffix(prefix, "/")+"/responses" || r.URL.RawQuery != query {
            t.Errorf("unexpected upstream request URI: %s", r.RequestURI)
        }
        w.Header().Set("Content-Type", "text/event-stream")
        response := success
        if nextCalls.Add(1) < 3 {
            response = overload
        }
        if _, err := fmt.Fprint(w, response); err != nil {
            t.Errorf("write new upstream response: %v", err)
        }
    }))
    defer nextUpstream.Close()

    original := fmt.Sprintf(`{"base_url":%q,"max_retries":1,"retry_delay_ms":1,"max_retry_delay_ms":1,"log_level":"info","config_reload_interval_ms":1000}`, upstream.URL)
    if err := os.WriteFile(path, []byte(original), 0644); err != nil {
        t.Fatal(err)
    }
    cfg, err := config.Load(path)
    if err != nil {
        t.Fatal(err)
    }
    p := newTestProxy(t, nil, upstream.Client().Transport, cfg)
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
    changed := fmt.Sprintf(`{"port":9876,"base_url":%q,"stream_mode":"realtime","max_retries":0,"retry_delay_ms":2,"max_retry_delay_ms":4,"log_level":"debug","config_reload_interval_ms":50}`, nextUpstream.URL+prefix)
    if err := os.WriteFile(path, []byte(changed), 0644); err != nil {
        t.Fatal(err)
    }
    want := config.Config{Port: cfg.Port, BaseURL: nextUpstream.URL + prefix, StreamMode: "realtime", MaxRetries: 0, RetryDelayMS: 2, MaxRetryDelayMS: 4, LogLevel: "debug", ConfigReloadIntervalMS: 50}
    deadline := time.Now().Add(3 * time.Second)
    for *p.cfg.Load() != want {
        if time.Now().After(deadline) {
            t.Fatalf("configuration not reloaded: %+v", *p.cfg.Load())
        }
        time.Sleep(20 * time.Millisecond)
    }
    // 无效 JSON 或上游地址均不得覆盖最新有效配置。
    for _, invalid := range []string{"{", `{"base_url":"invalid"}`} {
        if err := os.WriteFile(path, []byte(invalid), 0644); err != nil {
            t.Fatal(err)
        }
        time.Sleep(2 * time.Duration(want.ConfigReloadIntervalMS) * time.Millisecond)
        if *p.cfg.Load() != want {
            t.Fatalf("invalid configuration replaced valid snapshot: %q", invalid)
        }
    }
    // 将检查间隔缩短后，新配置须在原一秒周期之前被检查到。
    changed = strings.Replace(changed, `"log_level":"debug"`, `"log_level":"info"`, 1)
    if err := os.WriteFile(path, []byte(changed), 0644); err != nil {
        t.Fatal(err)
    }
    want.LogLevel = "info"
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
    if old.Body.String() != overload || calls.Load() != 2 || nextCalls.Load() != 0 {
        t.Fatal("active request did not retain original upstream and retry limit")
    }
    // 后续请求使用新上游，按新配置继续重试直至成功。
    next := httptest.NewRecorder()
    requestCtx, cancelRequest := context.WithTimeout(ctx, 3*time.Second)
    defer cancelRequest()
    p.ServeHTTP(next, httptest.NewRequest(http.MethodPost, endpoint+"?"+query, strings.NewReader("{}")).WithContext(requestCtx))
    if next.Body.String() != success || calls.Load() != 2 || nextCalls.Load() != 3 {
        t.Fatal("new request did not use reloaded upstream and retry limit")
    }
}

// TestLogConfigReload 验证文件日志与等级通过配置监听实时切换，不影响请求处理。
//
// # 参数
//
//   - t：测试对象，用于隔离配置文件及日志文件。
func TestLogConfigReload(t *testing.T) {
    dir := t.TempDir()
    path := filepath.Join(dir, "config.jsonc")
    cfg := config.Default()
    cfg.ConfigReloadIntervalMS = 20
    p := newTestProxy(t, nil, http.DefaultTransport, cfg)
    ctx, cancel := context.WithCancel(context.Background())
    done := make(chan struct{})
    go func() {
        defer close(done)
        p.WatchConfig(ctx, path)
    }()
    defer func() {
        cancel()
        <-done
    }()
    for _, tc := range []struct {
        data string
        level string
        file bool
        name string
    }{
        {`{"log_level":"warn","log_to_file":true,"log_file_path":"first.log","config_reload_interval_ms":20}`, "warn", true, "first.log"},
        {`{"log_level":"debug","log_to_file":true,"log_file_path":"second.log","config_reload_interval_ms":20}`, "debug", true, "second.log"},
        {`{"log_level":"off","log_to_file":true,"log_file_path":"disabled.log","config_reload_interval_ms":20}`, "off", true, "disabled.log"},
        {`{"log_level":"info","log_to_file":false,"log_file_path":"disabled.log","config_reload_interval_ms":20}`, "info", false, "disabled.log"},
    } {
        if err := os.WriteFile(path, []byte(tc.data), 0644); err != nil {
            t.Fatal(err)
        }
        deadline := time.Now().Add(2 * time.Second)
        for {
            got := p.cfg.Load()
            if string(got.LogLevel) == tc.level && got.LogToFile == tc.file && got.LogFilePath == tc.name {
                break
            }
            if time.Now().After(deadline) {
                t.Fatalf("log configuration not reloaded: %+v", got)
            }
            time.Sleep(10 * time.Millisecond)
        }
        p.logger.Printf("warn", "reload test %s", tc.level)
    }
    for _, name := range []string{"first.log", "second.log"} {
        data, err := os.ReadFile(filepath.Join(dir, name))
        if err != nil || !strings.Contains(string(data), "[WARN] reload test") || strings.Contains(string(data), "reload test off") || strings.Contains(string(data), "reload test info") {
            t.Fatalf("unexpected log file %s: %s, error=%v", name, data, err)
        }
    }
    if _, err := os.Stat(filepath.Join(dir, "disabled.log")); !os.IsNotExist(err) {
        t.Fatalf("disabled file log created: %v", err)
    }
}
