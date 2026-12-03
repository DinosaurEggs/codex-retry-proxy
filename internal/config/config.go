package config

import (
    "bytes"
    "encoding/json"
    "fmt"
    "net/url"
    "os"
    "path/filepath"
    "strings"
    "time"

    "codex-retry-proxy/internal/logging"
)

// Config 保存代理服务的监听端口、上游地址、流式模式和重试参数。
//
// # 字段
//
//   - Port：本机监听端口。
//   - BaseURL：上游服务的基础 URL，可包含路径前缀。
//   - StreamMode：SSE 流式处理模式，buffered 或 realtime。
//   - MaxRetries：最大重试次数，0 表示不限次数。
//   - RetryDelayMS：初始退避间隔，单位为毫秒。
//   - MaxRetryDelayMS：每次实际重试等待时间上限，单位为毫秒。
//   - LogLevel：最低日志等级。
//   - LogToFile：是否同时写入日志文件。
//   - LogFilePath：自定义日志文件路径，空值采用系统默认路径。
//   - ConfigReloadIntervalMS：配置文件检查间隔，单位为毫秒。
type Config struct {
    // Port 为本地监听端口，服务固定绑定回环地址。
    Port            int    `json:"port"`
    // BaseURL 为上游服务的基础 URL，省略时使用 ChatGPT 官方地址。
    BaseURL         string `json:"base_url"`
    // StreamMode 控制 SSE 响应采用完整缓存或实时转发。
    StreamMode      string `json:"stream_mode"`
    // MaxRetries 为单次请求的重试上限，不包含首次请求；0 表示不限次数。
    MaxRetries      int    `json:"max_retries"`
    // RetryDelayMS 为首次重试前的基础等待时间，单位为毫秒。
    RetryDelayMS    int64  `json:"retry_delay_ms"`
    // MaxRetryDelayMS 限制每次实际重试等待时间，包含随机抖动。
    MaxRetryDelayMS int64  `json:"max_retry_delay_ms"`
    // LogLevel 控制最低输出等级，off 关闭全部日志。
    LogLevel logging.Level `json:"log_level"`
    // LogToFile 控制是否同时将日志追加到文件，默认关闭。
    LogToFile bool `json:"log_to_file"`
    // LogFilePath 保存自定义日志文件路径，空值使用平台默认路径。
    LogFilePath string `json:"log_file_path"`
    // ConfigReloadIntervalMS 控制定期检查配置文件的间隔，单位为毫秒。
    ConfigReloadIntervalMS int64 `json:"config_reload_interval_ms"`
}

// Default 返回配置文件未指定字段时使用的默认配置。
//
// # 返回值
//
//   - Config：包含默认监听端口、上游地址、流式模式、重试次数和退避间隔的配置。
func Default() Config {
    return Config{Port: 8765, BaseURL: "https://chatgpt.com/backend-api/codex", StreamMode: "buffered", MaxRetries: 0, RetryDelayMS: 100, MaxRetryDelayMS: 500, LogLevel: logging.Debug, LogToFile: false, LogFilePath: "", ConfigReloadIntervalMS: 1000}
}

// UpstreamURL 解析上游地址并检查其是否可用作 HTTP 转发的基础 URL。
//
// # 返回值
//
//   - *url.URL：带有协议、主机和可选路径前缀的上游地址。
//   - error：地址无效或包含用户信息、查询参数或片段时返回错误，成功时为 nil。
func (cfg Config) UpstreamURL() (*url.URL, error) {
    upstream, err := url.Parse(cfg.BaseURL)
    if err != nil || (upstream.Scheme != "http" && upstream.Scheme != "https") || upstream.Hostname() == "" ||
        upstream.User != nil || upstream.RawQuery != "" || upstream.ForceQuery || strings.Contains(cfg.BaseURL, "#") {
        return nil, fmt.Errorf("base_url must be an absolute HTTP or HTTPS URL without user info, query, or fragment")
    }
    return upstream, nil
}

// ResolvePath 定位发行形式对应的配置文件，安装版自动创建用户配置目录。
//
// # 参数
//
//   - executable：当前可执行文件的绝对路径。
//   - installed：是否为安装版。
//
// # 返回值
//
//   - string：配置文件的完整路径。
//   - error：获取或创建用户配置目录失败时返回错误。
func ResolvePath(executable string, installed bool) (string, error) {
    dir := filepath.Dir(executable)
    if installed {
        userDir, err := os.UserConfigDir()
        if err != nil {
            return "", err
        }
        dir = filepath.Join(userDir, "codex-retry-proxy")
        if err := os.MkdirAll(dir, 0700); err != nil {
            return "", err
        }
    }
    return filepath.Join(dir, "config.jsonc"), nil
}

// Load 读取指定的 JSONC 配置文件，文件不存在时生成带中文注释的默认配置。
//
// # 参数
//
//   - path：JSONC 配置文件的路径。
//
// # 返回值
//
//   - Config：成功时返回合并默认值后的配置；失败时可能包含默认值或部分解析结果。
//   - error：文件读取、创建、JSON 解析或配置约束检查失败时返回对应错误，成功时为 nil。
func Load(path string) (Config, error) {
    cfg := Default()
    data, err := os.ReadFile(path)
    if os.IsNotExist(err) {
        // 首次启动时使用同一套默认值生成配置，避免代码默认值与生成文件不一致。
        data = []byte(fmt.Sprintf(`{
  // 本机监听端口，固定监听 127.0.0.1（修改后需重启）
  "port": %d,

  // 上游 HTTP(S) API 基础地址，转发时自动拼接 /responses 等接口路径，省略时使用 ChatGPT 官方地址（支持热更新）
  "base_url": %q,

  // 流式模式：buffered（完整缓存，支持流中途过载重试）；realtime（实时输出，仅输出前可重试）（支持热更新）
  "stream_mode": %q,

  // 首次请求之外的最大重试次数：0 不限次数，正整数限制重试次数（支持热更新）
  "max_retries": %d,

  // 初始重试间隔（毫秒），后续采用指数退避和随机抖动（支持热更新）
  "retry_delay_ms": %d,

  // 每次实际重试等待时间上限（毫秒），包含随机抖动（支持热更新）
  "max_retry_delay_ms": %d,

  // 日志等级：debug、info、warn、error、off（关闭全部日志）（支持热更新）
  "log_level": %q,

  // 是否同时将日志写入文件，默认关闭（支持热更新）
  "log_to_file": %t,

  // 自定义日志文件路径，留空使用系统默认位置，相对路径基于配置文件目录（支持热更新）
  "log_file_path": %q,

  // 配置文件检查间隔（毫秒），默认 1000 毫秒（支持热更新）
  "config_reload_interval_ms": %d
}
`, cfg.Port, cfg.BaseURL, cfg.StreamMode, cfg.MaxRetries, cfg.RetryDelayMS, cfg.MaxRetryDelayMS, cfg.LogLevel, cfg.LogToFile, cfg.LogFilePath, cfg.ConfigReloadIntervalMS))
        // 独占创建配置文件，避免覆盖已存在的用户配置。
        file, createErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
        if os.IsExist(createErr) {
            data, err = os.ReadFile(path)
        } else if createErr != nil {
            return cfg, createErr
        } else {
            _, writeErr := file.Write(data)
            closeErr := file.Close()
            if writeErr != nil {
                return cfg, writeErr
            }
            if closeErr != nil {
                return cfg, closeErr
            }
            return cfg, nil
        }
    }
    if err != nil {
        return cfg, err
    }
    return Parse(data)
}

// Parse 解析 JSONC 配置内容，合并默认值并检查现有配置约束。
//
// # 参数
//
//   - data：配置文件原始字节。
//
// # 返回值
//
//   - Config：解析后的配置。
//   - error：JSON 解析或配置约束检查失败时返回错误，成功时为 nil。
func Parse(data []byte) (Config, error) {
    cfg := Default()
    // 移除独占一行的 // 注释，保留其余 JSON 内容及行号。
    lines := bytes.Split(data, []byte("\n"))
    for i, line := range lines {
        if bytes.HasPrefix(bytes.TrimSpace(line), []byte("//")) {
            lines[i] = nil
        }
    }
    // 将配置中的显式字段覆盖到默认配置上，未指定字段保留默认值。
    if err := json.Unmarshal(bytes.Join(lines, []byte("\n")), &cfg); err != nil {
        return cfg, err
    }
    if _, err := cfg.UpstreamURL(); err != nil {
        return cfg, err
    }
    // 仅检查流式模式、重试次数及等待时间所需的基本约束，避免无效的退避计算。
    if cfg.StreamMode != "buffered" && cfg.StreamMode != "realtime" {
        return cfg, fmt.Errorf("stream_mode must be buffered or realtime")
    }
    if !cfg.LogLevel.Valid() {
        return cfg, fmt.Errorf("log_level must be debug, info, warn, error or off")
    }
    if cfg.MaxRetries < 0 || cfg.RetryDelayMS <= 0 || cfg.MaxRetryDelayMS < cfg.RetryDelayMS || cfg.MaxRetryDelayMS > int64((1<<63-1)/time.Millisecond) {
        return cfg, fmt.Errorf("invalid retry settings: max_retries >= 0, 0 < retry_delay_ms <= max_retry_delay_ms within duration range")
    }
    // 定时器要求正数间隔，且毫秒转换不能超出 time.Duration 的范围。
    if cfg.ConfigReloadIntervalMS <= 0 || cfg.ConfigReloadIntervalMS > int64((1<<63-1)/time.Millisecond) {
        return cfg, fmt.Errorf("config_reload_interval_ms must be positive and within duration range")
    }
    return cfg, nil
}
