package logging

import (
    "bytes"
    "log"
    "os"
    "path/filepath"
    "runtime"
    "strings"
    "testing"
)

// TestLogger 验证日志等级、文件开关、追加写入及配置切换行为。
//
// # 参数
//
//   - t：测试对象，用于隔离日志文件和控制台输出。
func TestLogger(t *testing.T) {
    var output bytes.Buffer
    original := log.Writer()
    log.SetOutput(&output)
    defer log.SetOutput(original)
    dir := t.TempDir()
    configPath := filepath.Join(dir, "config.jsonc")
    first := filepath.Join(dir, "logs", "first.log")
    second := filepath.Join(dir, "logs", "second.log")
    logger, err := New(Debug, false, first, configPath)
    if err != nil {
        t.Fatal(err)
    }
    defer logger.Close()
    logger.Printf(Debug, "console only")
    if _, err := os.Stat(filepath.Dir(first)); !os.IsNotExist(err) {
        t.Fatalf("disabled logging created files: %v", err)
    }

    for _, tc := range []struct {
        level Level
        want string
    }{
        {Debug, "[DEBUG] debug,[INFO] info,[WARN] warn,[ERROR] error"},
        {Info, "[INFO] info,[WARN] warn,[ERROR] error"},
        {Warn, "[WARN] warn,[ERROR] error"},
        {Error, "[ERROR] error"},
        {Off, ""},
    } {
        output.Reset()
        if err := logger.Configure(tc.level, false, "", configPath); err != nil {
            t.Fatal(err)
        }
        for _, level := range []Level{Debug, Info, Warn, Error} {
            logger.Printf(level, "%s", level)
        }
        var got []string
        for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
            if i := strings.Index(line, "["); i >= 0 {
                got = append(got, line[i:])
            }
        }
        if strings.Join(got, ",") != tc.want {
            t.Fatalf("level %s: got %q, want %q", tc.level, got, tc.want)
        }
    }

    // 相对路径以配置文件目录为基准，并自动创建日志目录。
    if err := logger.Configure(Info, true, filepath.Join("logs", "first.log"), configPath); err != nil {
        t.Fatal(err)
    }
    logger.Printf(Debug, "hidden")
    logger.Printf(Info, "first message")
    if err := logger.Configure(Warn, true, second, configPath); err != nil {
        t.Fatal(err)
    }
    logger.Printf(Info, "hidden")
    logger.Printf(Warn, "second message")
    // 不可用的文件路径不得破坏现有日志配置。
    if err := logger.Configure(Debug, true, filepath.Join(second, "invalid.log"), configPath); err == nil {
        t.Fatal("invalid file path accepted")
    }
    logger.Printf(Warn, "still second")
    if err := logger.Configure(Off, true, first, configPath); err != nil {
        t.Fatal(err)
    }
    output.Reset()
    logger.Printf(Error, "hidden")
    logger.HTTPErrorLog().Print("hidden HTTP error")
    if output.Len() != 0 || logger.file != nil {
        t.Fatal("off did not silence console or close file")
    }
    if err := logger.Configure(Info, true, first, configPath); err != nil {
        t.Fatal(err)
    }
    logger.Printf(Info, "append message")
    logger.HTTPErrorLog().Print("HTTP error")
    if err := logger.Configure(Debug, true, configPath, configPath); err == nil {
        t.Fatal("configuration file accepted as log target")
    }
    if err := logger.Configure(Info, false, first, configPath); err != nil {
        t.Fatal(err)
    }
    logger.Printf(Info, "console after disable")
    data, err := os.ReadFile(first)
    if err != nil {
        t.Fatal(err)
    }
    for _, message := range []string{"[INFO] first message", "[INFO] append message", "[ERROR] HTTP error"} {
        if !strings.Contains(string(data), message) {
            t.Fatalf("missing %q: %s", message, data)
        }
    }
    if strings.Contains(string(data), "hidden") || strings.Contains(string(data), "second") || strings.Contains(string(data), "console after disable") {
        t.Fatalf("unexpected first file data: %s", data)
    }
    data, err = os.ReadFile(second)
    if err != nil || !strings.Contains(string(data), "[WARN] second message") || !strings.Contains(string(data), "[WARN] still second") || strings.Contains(string(data), "hidden") {
        t.Fatalf("unexpected second file data: %s, error=%v", data, err)
    }
}

// TestDefaultPath 验证各操作系统的默认用户日志位置。
//
// # 参数
//
//   - t：测试对象，用于隔离系统目录环境变量。
func TestDefaultPath(t *testing.T) {
    home := t.TempDir()
    var want string
    switch runtime.GOOS {
    case "windows":
        t.Setenv("LOCALAPPDATA", home)
        want = filepath.Join(home, "codex-retry-proxy", "logs", "codex-retry-proxy.log")
    case "darwin":
        t.Setenv("HOME", home)
        want = filepath.Join(home, "Library", "Logs", "codex-retry-proxy", "codex-retry-proxy.log")
    default:
        t.Setenv("HOME", home)
        t.Setenv("XDG_STATE_HOME", "")
        want = filepath.Join(home, ".local", "state", "codex-retry-proxy", "logs", "codex-retry-proxy.log")
    }
    got, err := defaultPath()
    if err != nil || got != want {
        t.Fatalf("default path = %q, error = %v, want %q", got, err, want)
    }
    if runtime.GOOS == "linux" {
        state := filepath.Join(home, "state")
        t.Setenv("XDG_STATE_HOME", state)
        got, err = defaultPath()
        want = filepath.Join(state, "codex-retry-proxy", "logs", "codex-retry-proxy.log")
        if err != nil || got != want {
            t.Fatalf("XDG state path = %q, error = %v, want %q", got, err, want)
        }
    }
    logger, err := New(Debug, true, "", filepath.Join(home, "config.jsonc"))
    if err != nil {
        t.Fatal(err)
    }
    defer logger.Close()
    logger.Printf(Info, "default path")
    if data, err := os.ReadFile(want); err != nil || !strings.Contains(string(data), "default path") {
        t.Fatalf("default log not created: %s, error=%v", data, err)
    }
}
