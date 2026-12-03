package config

import (
    "os"
    "path/filepath"
    "runtime"
    "strings"
    "testing"
)

// TestResolvePath 验证绿色版与安装版的配置路径及已有配置保留行为。
//
// # 参数
//
//   - t：当前测试对象，用于隔离用户配置目录并验证路径选择。
func TestResolvePath(t *testing.T) {
    home := t.TempDir()
    appDir := t.TempDir()
    executable := filepath.Join(appDir, "codex-retry-proxy")
    portable, err := ResolvePath(executable, false)
    if err != nil || portable != filepath.Join(appDir, "config.jsonc") {
        t.Fatalf("portable path = %q, error = %v", portable, err)
    }

    var userDir string
    switch runtime.GOOS {
    case "windows":
        userDir = filepath.Join(home, "AppData", "Roaming")
        t.Setenv("APPDATA", userDir)
    case "darwin":
        userDir = filepath.Join(home, "Library", "Application Support")
        t.Setenv("HOME", home)
    default:
        userDir = filepath.Join(home, "custom-config")
        t.Setenv("HOME", home)
        t.Setenv("XDG_CONFIG_HOME", userDir)
    }
    installed, err := ResolvePath(executable, true)
    want := filepath.Join(userDir, "codex-retry-proxy", "config.jsonc")
    if err != nil || installed != want {
        t.Fatalf("installed path = %q, error = %v, want %q", installed, err, want)
    }
    if _, err := Load(installed); err != nil {
        t.Fatal(err)
    }
    original := []byte("{\n  \"port\": 9876\n}\n")
    if err := os.WriteFile(installed, original, 0644); err != nil {
        t.Fatal(err)
    }
    // 重新安装到其他程序目录仍读取同一份用户配置。
    moved, err := ResolvePath(filepath.Join(t.TempDir(), "codex-retry-proxy"), true)
    if err != nil || moved != installed {
        t.Fatalf("upgraded path = %q, error = %v", moved, err)
    }
    cfg, err := Load(moved)
    if err != nil || cfg.Port != 9876 {
        t.Fatalf("upgraded config = %+v, error = %v", cfg, err)
    }
    data, err := os.ReadFile(moved)
    if err != nil || string(data) != string(original) {
        t.Fatalf("existing config changed: %v", err)
    }
    if runtime.GOOS == "linux" {
        t.Setenv("XDG_CONFIG_HOME", "")
        path, err := ResolvePath(executable, true)
        want := filepath.Join(home, ".config", "codex-retry-proxy", "config.jsonc")
        if err != nil || path != want {
            t.Fatalf("default Linux config path = %q, error = %v, want %q", path, err, want)
        }
    }
}

// TestLoadConfig 验证缺少配置文件时自动生成默认配置，并保留用户已有的配置。
//
// # 参数
//
//   - t：当前测试对象，用于验证默认配置及已有配置读取行为。
func TestLoadConfig(t *testing.T) {
    path := filepath.Join(t.TempDir(), "config.jsonc")
    want := Config{Port: 8765, BaseURL: "https://chatgpt.com/backend-api/codex", StreamMode: "buffered", MaxRetries: 0, RetryDelayMS: 100, MaxRetryDelayMS: 500, LogLevel: "debug", LogToFile: false, LogFilePath: "", ConfigReloadIntervalMS: 1000}
    got, err := Load(path)
    if err != nil || got != want {
        t.Fatalf("generated config = %+v, error = %v, want %+v", got, err, want)
    }
    data, err := os.ReadFile(path)
    if err != nil || !strings.Contains(string(data), "//") {
        t.Fatalf("generated JSONC missing comments: %v", err)
    }
    if strings.Count(string(data), "支持热更新") != 9 || strings.Count(string(data), "修改后需重启") != 1 || strings.Contains(string(data), "\"debug\":") {
        t.Fatal("generated JSONC missing reload annotations")
    }
    baseURLLine := `"base_url": "https://chatgpt.com/backend-api/codex"`
    baseURLIndex := strings.Index(string(data), baseURLLine)
    if baseURLIndex <= strings.Index(string(data), `"port":`) || baseURLIndex >= strings.Index(string(data), `"stream_mode":`) {
        t.Fatal("generated JSONC must include the default base_url directly after port")
    }
    got, err = Load(path)
    if err != nil || got != want {
        t.Fatalf("reloaded config = %+v, error = %v", got, err)
    }
    // 已有配置应保持原始字节，省略字段继续采用默认值。
    original := "{\n  // 用户自定义配置\n  \"port\": 9876,\n  \"log_level\": \"info\"\n}\n"
    if err := os.WriteFile(path, []byte(original), 0644); err != nil {
        t.Fatal(err)
    }
    want.Port, want.LogLevel = 9876, "info"
    got, err = Load(path)
    if err != nil || got != want {
        t.Fatalf("existing config = %+v, error = %v", got, err)
    }
    data, err = os.ReadFile(path)
    if err != nil || string(data) != original {
        t.Fatalf("existing config changed: %v", err)
    }
    if _, err := Parse([]byte(`{"log_level":"invalid"}`)); err == nil {
        t.Fatal("invalid log level accepted")
    }
    for _, invalid := range []string{
        "", "example.com", "ftp://example.com", "https:///prefix", "https://:80", "https://example.com/%zz",
        "https://name:password@example.com", "https://example.com/?a=1", "https://example.com/?", "https://example.com/#",
    } {
        if _, err := Parse([]byte(`{"base_url":"` + invalid + `"}`)); err == nil || !strings.Contains(err.Error(), "base_url") {
            t.Errorf("Parse accepted invalid base_url %q: %v", invalid, err)
        }
    }
}
