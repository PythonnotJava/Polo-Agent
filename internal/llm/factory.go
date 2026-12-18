package llm

import "strings"

// FromCard 依模型卡构建 provider。
// 协议 id 见 settings/protocols.go（兼容旧的 openai / anthropic 别名）。
func FromCard(protocol, baseURL, apiKey, model string) Provider {
	switch NormalizeProto(protocol) {
	case "openai-completions":
		return &OpenAIProvider{BaseURL: baseURL, APIKey: apiKey, Model: model}
	case "openai-responses":
		return &ResponsesProvider{BaseURL: baseURL, APIKey: apiKey, Model: model}
	case "anthropic-messages":
		return &AnthropicProvider{BaseURL: baseURL, APIKey: apiKey, Model: model}
	case "google-generative-ai":
		return &GeminiProvider{BaseURL: baseURL, APIKey: apiKey, Model: model}
	case "fake":
		return NewFake()
	}
	return nil
}

// NormalizeProto 把旧值 / 别名收敛到标准协议 id。
// （settings.NormalizeProtocol 的紧凑副本，避免 llm 反向依赖 settings。）
func NormalizeProto(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "openai", "openai-completions", "openai_chat", "chat", "":
		return "openai-completions"
	case "openai-responses", "openai_responses", "responses":
		return "openai-responses"
	case "anthropic", "anthropic-messages", "claude":
		return "anthropic-messages"
	case "gemini", "google", "google-generative-ai", "generative-ai":
		return "google-generative-ai"
	case "fake":
		return "fake"
	}
	return strings.ToLower(strings.TrimSpace(p))
}

// FamilyOf 把协议归到族（openai / anthropic / google / fake）。
func FamilyOf(protocol string) string {
	switch NormalizeProto(protocol) {
	case "openai-completions", "openai-responses":
		return "openai"
	case "anthropic-messages":
		return "anthropic"
	case "google-generative-ai":
		return "google"
	case "fake":
		return "fake"
	}
	return "unknown"
}
