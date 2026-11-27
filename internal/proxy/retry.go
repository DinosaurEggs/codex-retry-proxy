package proxy

import (
    "context"
    "crypto/tls"
    "crypto/x509"
    "errors"
    "math/rand/v2"
    "net"
    "net/http"
    "time"

    "codex-retry-proxy/internal/config"
)

// retryableTransport 判断已构造的上游请求发生的传输错误是否可以重试。
//
// # 参数
//
//   - err：上游传输错误。
//
// # 返回值
//
//   - bool：网络、连接、超时及协议传输中断时为 true；证书、无效地址及取消错误为 false。
func retryableTransport(err error) bool {
    var cert *tls.CertificateVerificationError
    var authority x509.UnknownAuthorityError
    var hostname x509.HostnameError
    var invalid x509.CertificateInvalidError
    var record tls.RecordHeaderError
    var alert tls.AlertError
    var addr net.InvalidAddrError
    var addrErr *net.AddrError
    var protocol *http.ProtocolError
    // 入站请求已由 HTTP 服务解析，目标地址固定；排除确定无法通过重试恢复的传输配置错误。
    return err != nil && !errors.Is(err, context.Canceled) &&
        !errors.As(err, &cert) && !errors.As(err, &authority) &&
        !errors.As(err, &hostname) && !errors.As(err, &invalid) &&
        !errors.As(err, &record) && !errors.As(err, &alert) &&
        !errors.As(err, &addr) && !errors.As(err, &addrErr) && !errors.As(err, &protocol)
}

// retryDelay 根据重试次数计算指数退避和随机抖动，等待时间始终不超过配置上限。
//
// # 参数
//
//   - cfg：本次请求的配置快照。
//   - attempt：从 0 开始的尝试序号，0 表示首次重试前的等待。
//
// # 返回值
//
//   - time.Duration：本次重试需要等待的时长，不超过 MaxRetryDelayMS。
func retryDelay(cfg config.Config, attempt int) time.Duration {
    delay := time.Duration(cfg.RetryDelayMS) * time.Millisecond
    capDelay := time.Duration(cfg.MaxRetryDelayMS) * time.Millisecond
    // 每次重试将基础等待时间翻倍，达到配置上限后停止增长。
    for i := 0; i < attempt && delay < capDelay; i++ {
        if delay > capDelay/2 {
            delay = capDelay
        } else {
            delay *= 2
        }
    }
    // 增加最多 25% 的随机抖动，且不超过配置的实际等待时间上限。
    delay += min(capDelay-delay, time.Duration(rand.Int64N(int64(delay/4)+1)))
    return delay
}

// wait 等待指定的重试间隔，客户端取消请求时立即返回 false。
//
// # 参数
//
//   - ctx：客户端请求上下文，用于接收取消信号。
//   - delay：重试前需要等待的时间。
//
// # 返回值
//
//   - true：等待结束，可以继续执行重试。
//   - false：客户端已取消请求，应终止重试。
func wait(ctx context.Context, delay time.Duration) bool {
    timer := time.NewTimer(delay)
    defer timer.Stop()
    select {
    case <-ctx.Done():
        return false
    case <-timer.C:
        return true
    }
}
