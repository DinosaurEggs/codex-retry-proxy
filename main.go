package main

import (
    "context"
    "fmt"
    "log"
    "net/http"
    "net/url"
    "os"
    "path/filepath"

    "codex-retry-proxy/internal/config"
    "codex-retry-proxy/internal/proxy"
)

// officialOrigin 为 Codex 官方上游服务地址。
const officialOrigin = "https://chatgpt.com"

func main() {
    executable, err := os.Executable()
    if err != nil {
        log.Fatal(err)
    }
    // 从可执行文件所在目录定位配置，不依赖当前工作目录。
    path := filepath.Join(filepath.Dir(executable), "config.jsonc")
    cfg, err := config.Load(path)
    if err != nil {
        log.Fatalf("[ERROR] 加载配置失败，路径=%s，错误=%v", path, err)
    }
    upstream, err := url.Parse(officialOrigin)
    if err != nil {
        log.Fatal(err)
    }
    transport := http.DefaultTransport.(*http.Transport).Clone()
    // 上游响应头长期未返回时结束本次尝试，使用同一套重试策略。
    transport.ResponseHeaderTimeout = proxy.UpstreamIdleTimeout
    handler := proxy.New(upstream, transport, cfg)
    go handler.WatchConfig(context.Background(), path)
    address := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
    limit := fmt.Sprint(cfg.MaxRetries)
    if cfg.MaxRetries == 0 {
        limit = "不限"
    }
    log.Printf("[INFO] 代理已启动，地址=http://%s/backend-api/codex，模式=%s，最大重试次数=%s，调试日志=%t，配置检查间隔=%dms", address, cfg.StreamMode, limit, cfg.Debug, cfg.ConfigReloadIntervalMS)
    log.Fatal(http.ListenAndServe(address, handler))
}
