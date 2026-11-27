package main

import (
    "context"
    "fmt"
    "log"
    "net/http"
    "net/url"
    "os"

    "codex-retry-proxy/internal/config"
    "codex-retry-proxy/internal/logging"
    "codex-retry-proxy/internal/proxy"
)

// officialOrigin 为 Codex 官方上游服务地址。
const officialOrigin = "https://chatgpt.com"

// installMode 默认为绿色版，安装包构建时通过链接参数设为 installed。
var installMode = "portable"

func main() {
    executable, err := os.Executable()
    if err != nil {
        log.Fatal(err)
    }
    path, err := config.ResolvePath(executable, installMode == "installed")
    if err != nil {
        log.Fatalf("[ERROR] 定位配置文件失败，错误=%v", err)
    }
    cfg, err := config.Load(path)
    if err != nil {
        log.Fatalf("[ERROR] 加载配置失败，路径=%s，错误=%v", path, err)
    }
    logger, err := logging.New(cfg.LogLevel, cfg.LogToFile, cfg.LogFilePath, path)
    if err != nil {
        log.Fatalf("[ERROR] 初始化日志失败，错误=%v", err)
    }
    defer logger.Close()
    logger.Printf(logging.Info, "配置文件路径=%s", path)
    upstream, err := url.Parse(officialOrigin)
    if err != nil {
        logger.Printf(logging.Error, "解析上游地址失败，错误=%v", err)
        os.Exit(1)
    }
    transport := http.DefaultTransport.(*http.Transport).Clone()
    // 上游响应头长期未返回时结束本次尝试，使用同一套重试策略。
    transport.ResponseHeaderTimeout = proxy.UpstreamIdleTimeout
    handler := proxy.New(upstream, transport, cfg, logger)
    go handler.WatchConfig(context.Background(), path)
    address := fmt.Sprintf("127.0.0.1:%d", cfg.Port)
    limit := fmt.Sprint(cfg.MaxRetries)
    if cfg.MaxRetries == 0 {
        limit = "不限"
    }
    logger.Printf(logging.Info, "代理已启动，地址=http://%s/backend-api/codex，模式=%s，最大重试次数=%s，日志等级=%s，文件日志=%t，配置检查间隔=%dms", address, cfg.StreamMode, limit, cfg.LogLevel, cfg.LogToFile, cfg.ConfigReloadIntervalMS)
    server := &http.Server{Addr: address, Handler: handler, ErrorLog: logger.HTTPErrorLog()}
    if err := server.ListenAndServe(); err != nil {
        logger.Printf(logging.Error, "代理服务退出，错误=%v", err)
        os.Exit(1)
    }
}
