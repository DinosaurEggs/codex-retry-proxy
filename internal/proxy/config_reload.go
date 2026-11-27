package proxy

import (
    "bytes"
    "context"
    "os"
    "time"

    "codex-retry-proxy/internal/config"
    "codex-retry-proxy/internal/logging"
)

// WatchConfig 定期检查配置文件，文件内容变化时解析并原子发布新的有效配置。
// 已开始的请求继续使用原业务配置；日志设置实时切换，监听端口保留启动时的值。
//
// # 参数
//
//   - ctx：用于停止配置监听的上下文。
//   - path：配置文件路径。
func (p *Proxy) WatchConfig(ctx context.Context, path string) {
    ticker := time.NewTicker(time.Duration(p.cfg.Load().ConfigReloadIntervalMS) * time.Millisecond)
    defer ticker.Stop()
    var previous []byte
    var readError string
    for {
        select {
        case <-ctx.Done():
            return
        case <-ticker.C:
        }
        data, err := os.ReadFile(path)
        if err != nil {
            if readError != err.Error() {
                p.logger.Printf(logging.Warn, "读取热更新配置失败，保留当前配置，错误=%v", err)
                readError = err.Error()
            }
            continue
        }
        readError = ""
        if previous != nil && bytes.Equal(data, previous) {
            continue
        }
        previous = data
        next, err := config.Parse(data)
        if err != nil {
            p.logger.Printf(logging.Warn, "配置热更新失败，保留当前配置，错误=%v", err)
            continue
        }
        current := *p.cfg.Load()
        if next.Port != current.Port {
            p.logger.Printf(logging.Warn, "监听端口变更为 %d，重启后生效，当前端口=%d", next.Port, current.Port)
            next.Port = current.Port
        }
        if next != current {
            if next.LogLevel != current.LogLevel || next.LogToFile != current.LogToFile || next.LogFilePath != current.LogFilePath {
                if err := p.logger.Configure(next.LogLevel, next.LogToFile, next.LogFilePath, path); err != nil {
                    p.logger.Printf(logging.Warn, "日志配置热更新失败，保留当前配置，错误=%v", err)
                    continue
                }
            }
            p.cfg.Store(&next)
            // 检查间隔本身也可热更新，变更后立即重置定时器。
            if next.ConfigReloadIntervalMS != current.ConfigReloadIntervalMS {
                ticker.Reset(time.Duration(next.ConfigReloadIntervalMS) * time.Millisecond)
            }
            p.logger.Printf(logging.Info, "配置热更新成功，新请求将使用最新配置，模式=%s，最大重试次数=%d（0为不限），初始间隔=%dms，等待上限=%dms，日志等级=%s，文件日志=%t，配置检查间隔=%dms", next.StreamMode, next.MaxRetries, next.RetryDelayMS, next.MaxRetryDelayMS, next.LogLevel, next.LogToFile, next.ConfigReloadIntervalMS)
        }
    }
}
