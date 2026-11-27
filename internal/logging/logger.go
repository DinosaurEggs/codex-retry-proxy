package logging

import (
    "fmt"
    "log"
    "os"
    "path/filepath"
    "runtime"
    "strings"
    "sync"
)

// Level 表示可配置的最低日志级别。
type Level string

const (
    // Debug 输出所有调试及以上级别日志。
    Debug Level = "debug"
    // Info 输出普通信息、警告和错误。
    Info Level = "info"
    // Warn 仅输出警告和错误。
    Warn Level = "warn"
    // Error 仅输出错误。
    Error Level = "error"
    // Off 关闭所有日志。
    Off Level = "off"
)

// priority 返回日志级别的比较顺序，无效值返回 -1。
func (l Level) priority() int {
    switch l {
    case Debug:
        return 0
    case Info:
        return 1
    case Warn:
        return 2
    case Error:
        return 3
    case Off:
        return 4
    default:
        return -1
    }
}

// Valid 判断当前日志级别是否受支持。
//
// # 返回值
//
//   - bool：受支持的日志级别返回 true。
func (l Level) Valid() bool {
    return l.priority() >= 0
}

// Logger 管理控制台和可选文件日志，支持并发输出及运行期间切换配置。
type Logger struct {
    // mu 保证日志写入、配置更新及文件关闭不会并发冲突。
    mu sync.Mutex
    // level 为当前最低日志级别。
    level Level
    // file 保存当前打开的追加写入文件，未启用时为空。
    file *os.File
    // fileLogger 复用标准日志格式化器，避免每次写入重新创建。
    fileLogger *log.Logger
    // path 保存当前文件的绝对路径，用于避免重复打开。
    path string
}

// New 创建使用指定级别和文件配置的日志实例。
//
// # 参数
//
//   - level：最低日志级别。
//   - toFile：是否将日志同时写入文件。
//   - path：自定义文件路径，空值表示平台默认位置。
//   - configPath：配置文件路径，用于解析相对日志路径。
//
// # 返回值
//
//   - *Logger：初始化后的日志实例。
//   - error：无法打开日志文件时返回错误。
func New(level Level, toFile bool, path, configPath string) (*Logger, error) {
    l := &Logger{}
    if err := l.Configure(level, toFile, path, configPath); err != nil {
        return nil, err
    }
    return l, nil
}

// defaultPath 返回当前用户的平台默认日志文件路径。
//
// # 返回值
//
//   - string：默认日志文件路径。
//   - error：无法获取用户目录时返回错误。
func defaultPath() (string, error) {
    var dir string
    switch runtime.GOOS {
    case "windows":
        dir = os.Getenv("LOCALAPPDATA")
        if dir == "" {
            home, err := os.UserHomeDir()
            if err != nil {
                return "", err
            }
            dir = filepath.Join(home, "AppData", "Local")
        }
        dir = filepath.Join(dir, "codex-retry-proxy", "logs")
    case "darwin":
        home, err := os.UserHomeDir()
        if err != nil {
            return "", err
        }
        dir = filepath.Join(home, "Library", "Logs", "codex-retry-proxy")
    default:
        dir = os.Getenv("XDG_STATE_HOME")
        if dir == "" {
            home, err := os.UserHomeDir()
            if err != nil {
                return "", err
            }
            dir = filepath.Join(home, ".local", "state")
        }
        dir = filepath.Join(dir, "codex-retry-proxy", "logs")
    }
    return filepath.Join(dir, "codex-retry-proxy.log"), nil
}

// Configure 切换日志级别与文件输出，失败时保留原有日志设置。
//
// # 参数
//
//   - level：最低日志级别。
//   - toFile：是否启用文件输出。
//   - path：自定义文件路径，空值表示平台默认位置。
//   - configPath：配置文件路径，相对日志路径以其目录为基准。
//
// # 返回值
//
//   - error：解析路径或打开文件失败时返回错误。
func (l *Logger) Configure(level Level, toFile bool, path, configPath string) error {
    if !level.Valid() {
        return fmt.Errorf("invalid log_level: %q", level)
    }
    l.mu.Lock()
    defer l.mu.Unlock()

    if !toFile || level == Off {
        path = ""
    } else {
        var err error
        if path == "" {
            path, err = defaultPath()
        } else if !filepath.IsAbs(path) {
            path = filepath.Join(filepath.Dir(configPath), path)
        }
        if err != nil {
            return err
        }
        path, err = filepath.Abs(path)
        if err != nil {
            return err
        }
        configFile, err := filepath.Abs(configPath)
        if err != nil {
            return err
        }
        if path == configFile || runtime.GOOS == "windows" && strings.EqualFold(path, configFile) {
            return fmt.Errorf("log_file_path must not point to the configuration file")
        }
    }

    if path != l.path {
        var file *os.File
        if path != "" {
            if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
                return err
            }
            var err error
            file, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
            if err != nil {
                return err
            }
        }
        if l.file != nil {
            l.file.Close()
        }
        l.file, l.path = file, path
        l.fileLogger = nil
        if file != nil {
            l.fileLogger = log.New(file, "", log.LstdFlags)
        }
    }
    l.level = level
    return nil
}

// Enabled 判断当前是否允许输出指定级别的日志。
//
// # 参数
//
//   - level：待输出的日志级别。
//
// # 返回值
//
//   - bool：允许输出时返回 true。
func (l *Logger) Enabled(level Level) bool {
    l.mu.Lock()
    defer l.mu.Unlock()
    return l.level != Off && level.priority() >= l.level.priority()
}

// Printf 输出指定级别的日志，启用文件输出时同时追加到文件。
//
// # 参数
//
//   - level：本条日志的级别。
//   - format：日志格式字符串。
//   - args：格式化参数。
//
// # 返回值
//
//   - bool：本条日志未被级别过滤时为 true。
func (l *Logger) Printf(level Level, format string, args ...any) bool {
    l.mu.Lock()
    defer l.mu.Unlock()
    if l.level == Off || level.priority() < l.level.priority() {
        return false
    }
    message := "[" + strings.ToUpper(string(level)) + "] " + fmt.Sprintf(format, args...)
    log.Print(message)
    if l.fileLogger != nil {
        // 使用与控制台相同的时间戳格式，文件写入失败时在控制台报告错误。
        if err := l.fileLogger.Output(2, message); err != nil {
            log.Printf("[ERROR] 写入日志文件失败，错误=%v", err)
        }
    }
    return true
}

// Close 关闭日志文件并停止日志输出。
func (l *Logger) Close() {
    l.mu.Lock()
    defer l.mu.Unlock()
    if l.file != nil {
        l.file.Close()
    }
    l.file, l.fileLogger, l.path, l.level = nil, nil, "", Off
}

// httpErrorWriter 将 HTTP 服务内部错误纳入统一日志等级及输出目标。
type httpErrorWriter struct {
    // logger 为代理使用的日志实例。
    logger *Logger
}

// Write 将 HTTP 服务日志转为 error 级别。
//
// # 参数
//
//   - data：标准 HTTP 服务的日志字节。
//
// # 返回值
//
//   - int：已处理的字节数。
//   - error：始终为 nil。
func (w httpErrorWriter) Write(data []byte) (int, error) {
    w.logger.Printf(Error, "%s", strings.TrimSuffix(string(data), "\n"))
    return len(data), nil
}

// HTTPErrorLog 返回遵循代理日志配置的标准 HTTP 服务错误日志器。
//
// # 返回值
//
//   - *log.Logger：用于 http.Server.ErrorLog 的日志器。
func (l *Logger) HTTPErrorLog() *log.Logger {
    return log.New(httpErrorWriter{logger: l}, "", 0)
}
