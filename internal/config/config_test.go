package config

import (
    "os"
    "path/filepath"
    "strings"
    "testing"
)

// TestLoadConfig 验证缺少配置文件时自动生成默认配置，并保留用户已有的配置。
//
// # 参数
//
//   - t：当前测试对象，用于验证默认配置及已有配置读取行为。
func TestLoadConfig(t *testing.T) {
    path := filepath.Join(t.TempDir(), "config.jsonc")
    want := Config{Port: 8765, StreamMode: "buffered", MaxRetries: 0, RetryDelayMS: 100, MaxRetryDelayMS: 500, Debug: true, ConfigReloadIntervalMS: 1000}
    got, err := Load(path)
    if err != nil || got != want {
        t.Fatalf("generated config = %+v, error = %v, want %+v", got, err, want)
    }
    data, err := os.ReadFile(path)
    if err != nil || !strings.Contains(string(data), "//") {
        t.Fatalf("generated JSONC missing comments: %v", err)
    }
    if strings.Count(string(data), "支持热更新") != 6 || strings.Count(string(data), "修改后需重启") != 1 {
        t.Fatal("generated JSONC missing reload annotations")
    }
    got, err = Load(path)
    if err != nil || got != want {
        t.Fatalf("reloaded config = %+v, error = %v", got, err)
    }
    // 已有配置应保持原始字节，省略字段继续采用默认值。
    original := "{\n  // 用户自定义配置\n  \"port\": 9876,\n  \"debug\": false\n}\n"
    if err := os.WriteFile(path, []byte(original), 0644); err != nil {
        t.Fatal(err)
    }
    want.Port, want.Debug = 9876, false
    got, err = Load(path)
    if err != nil || got != want {
        t.Fatalf("existing config = %+v, error = %v", got, err)
    }
    data, err = os.ReadFile(path)
    if err != nil || string(data) != original {
        t.Fatalf("existing config changed: %v", err)
    }
}
