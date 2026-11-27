package proxy

import (
    "bytes"
    "encoding/json"
    "io"
    "strings"

    "codex-retry-proxy/internal/logging"

    "github.com/klauspost/compress/zstd"
)

// requestModelMetadata 从 Codex 的原始 JSON 或 Zstd 压缩 JSON 请求中提取模型名称和思考等级。
// 用于日志和模型一致性判断，不修改原始请求体及编码信息。
//
// # 参数
//
//   - body：客户端请求的原始字节。
//   - encoding：客户端请求的 Content-Encoding。
//
// # 返回值
//
//   - string：请求中的模型名称，无法解析或未指定时返回空字符串。
//   - string：请求中的 reasoning.effort，无法解析或未指定时返回空字符串。
func requestModelMetadata(body []byte, encoding string) (string, string) {
    var reader io.Reader = bytes.NewReader(body)
    if strings.EqualFold(encoding, "zstd") {
        // Codex 使用 Zstd 压缩请求体，解压后的数据仅供读取模型元数据。
        decoder, err := zstd.NewReader(reader)
        if err != nil {
            return "", ""
        }
        defer decoder.Close()
        reader = decoder
    }
    var metadata struct {
        // Model 为客户端指定的模型名称。
        Model string `json:"model"`
        // Reasoning 保存原始思考配置，独立解析以免异常字段影响模型提取。
        Reasoning json.RawMessage `json:"reasoning"`
    }
    if json.NewDecoder(reader).Decode(&metadata) != nil {
        return "", ""
    }
    var reasoning struct {
        // Effort 为客户端指定的思考等级。
        Effort string `json:"effort"`
    }
    if json.Unmarshal(metadata.Reasoning, &reasoning) != nil {
        return metadata.Model, ""
    }
    return metadata.Model, reasoning.Effort
}

// modelHeaderValue 按 Codex 官方规则从 JSON 字符串或数组首元素提取模型标识。
//
// # 参数
//
//   - value：SSE 响应头中保存模型标识的 JSON 值。
//
// # 返回值
//
//   - string：明确报告的模型标识，缺失或无法读取时为空。
func modelHeaderValue(value json.RawMessage) string {
    var model string
    if json.Unmarshal(value, &model) == nil {
        return model
    }
    var values []json.RawMessage
    if json.Unmarshal(value, &values) == nil && len(values) > 0 {
        return modelHeaderValue(values[0])
    }
    return ""
}

// modelFromHeaders 从 SSE 的 JSON 响应头提取官方模型字段，忽略头部名称大小写。
//
// # 参数
//
//   - data：保存响应头的 JSON 对象。
//
// # 返回值
//
//   - string：服务端明确报告的模型标识，缺失时为空。
func modelFromHeaders(data json.RawMessage) string {
    var headers map[string]json.RawMessage
    if json.Unmarshal(data, &headers) != nil {
        return ""
    }
    for name, value := range headers {
        if strings.EqualFold(name, "OpenAI-Model") || strings.EqualFold(name, "X-OpenAI-Model") {
            if model := modelHeaderValue(value); model != "" {
                return model
            }
        }
    }
    return ""
}

// reportedModel 按官方优先级读取 SSE 中的有效模型，嵌套响应头优先于顶层响应头。
//
// # 返回值
//
//   - string：模型标识，缺失时为空。
func (e wireEvent) reportedModel() string {
    var response struct {
        // Headers 保存标准 Responses 事件中的嵌套响应头。
        Headers json.RawMessage `json:"headers"`
    }
    if json.Unmarshal(e.Response, &response) == nil {
        if model := modelFromHeaders(response.Headers); model != "" {
            return model
        }
    }
    if model := modelFromHeaders(e.Headers); model != "" {
        return model
    }
    return ""
}

// observeModel 更新本次尝试的有效响应模型，缺失信息不覆盖已有记录。
//
// # 参数
//
//   - model：服务端明确报告的模型标识。
func (s *requestState) observeModel(model string) {
    if model != "" {
        s.responseModel = model
    }
}

// checkModel 判断本次请求的模型一致性，在允许重放时返回重试原因。
// 已提交响应或重试次数耗尽时保留原始响应并告警，不覆盖其他业务失败原因。
//
// # 参数
//
//   - canRetry：当前请求是否还有可用的重试次数。
//   - committed：是否已经向客户端提交响应。
//
// # 返回值
//
//   - bool：模型不一致且可以重放时为 true。
func (s *requestState) checkModel(canRetry, committed bool) bool {
    if s.model == "" || s.responseModel == "" || s.model == s.responseModel {
        return false
    }
    if canRetry && !committed {
        s.failure = failureModelMismatch
        return true
    }
    if s.warnedModel != s.responseModel {
        s.logger.Printf(logging.Warn, "[%06d] 请求模型与响应模型不一致，请求模型=%q，响应模型=%q", s.id, s.model, s.responseModel)
        s.warnedModel = s.responseModel
    }
    if s.failure == failureNone {
        s.failure = failureOther
    }
    return false
}
