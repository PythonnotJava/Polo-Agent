package settings

import "strings"

// 线路协议（借鉴 deepseek-harness 的四个 schema id，归为三个族）。
const (
	ProtoOpenAIChat        = "openai-completions"
	ProtoOpenAIResponses   = "openai-responses"
	ProtoAnthropicMessages = "anthropic-messages"
	ProtoGoogleGemini      = "google-generative-ai"
	ProtoFake              = "fake"
)

// ProtocolInfo 是给 UI 的协议元数据（下拉里显示 Label，值用 ID）。
type ProtocolInfo struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	Family         string `json:"family"` // openai | anthropic | google | fake
	DefaultBaseURL string `json:"defaultBaseUrl"`
	Hint           string `json:"hint"`
}

// Protocols 返回 supported 协议。
func Protocols() []ProtocolInfo {
	return []ProtocolInfo{
		{
			ID: ProtoOpenAIChat, Label: "OpenAI Chat Completions", Family: "openai",
			DefaultBaseURL: "https://api.openai.com/v1",
			Hint:           "POST /chat/completions —— 最通用的兼容协议（OpenAI、DeepSeek、Ollama、多数中转站都认）",
		},
		{
			ID: ProtoOpenAIResponses, Label: "OpenAI Responses", Family: "openai",
			DefaultBaseURL: "https://api.openai.com/v1",
			Hint:           "POST /responses —— OpenAI 新一代 API（官方新模型推荐）",
		},
		{
			ID: ProtoAnthropicMessages, Label: "Anthropic Messages", Family: "anthropic",
			DefaultBaseURL: "https://api.anthropic.com",
			Hint:           "POST /v1/messages —— Claude 家（tool_result 走 user 消息里的 block）",
		},
		{
			ID: ProtoGoogleGemini, Label: "Google Gemini", Family: "google",
			DefaultBaseURL: "https://generativelanguage.googleapis.com",
			Hint:           "POST /v1beta/models/{model}:generateContent —— Gemini 家",
		},
		{
			ID: ProtoFake, Label: "Fake（不联网）", Family: "fake",
			Hint: "本地假模型，跑演示 / 冒烟用",
		},
	}
}

// NormalizeProtocol 把旧值 / 别名收敛到标准 id（老配置也能读）。
func NormalizeProtocol(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", "openai", "openai-completions", "openai_chat", "chat":
		return ProtoOpenAIChat
	case "openai-responses", "openai_responses", "responses":
		return ProtoOpenAIResponses
	case "anthropic", "anthropic-messages", "claude":
		return ProtoAnthropicMessages
	case "gemini", "google", "google-generative-ai", "generative-ai":
		return ProtoGoogleGemini
	case "fake":
		return ProtoFake
	}
	return strings.ToLower(strings.TrimSpace(p))
}

// RemoveModel 删掉一张模型卡（若是主模型/对话轨模型，则一起清空）。
func (s *Settings) RemoveModel(id string) bool {
	for i, m := range s.Models {
		if m.ID == id {
			s.Models = append(s.Models[:i], s.Models[i+1:]...)
			if s.MainModelID == id {
				s.MainModelID = ""
				if len(s.Models) > 0 {
					s.MainModelID = s.Models[0].ID
				}
			}
			if s.ChatModelID == id {
				s.ChatModelID = ""
			}
			return true
		}
	}
	return false
}

// UpsertModel 新增或更新一张模型卡；返回是否新建。
func (s *Settings) UpsertModel(card ModelCard) bool {
	card.Protocol = NormalizeProtocol(card.Protocol)
	for i, m := range s.Models {
		if m.ID == card.ID {
			s.Models[i] = card
			return false
		}
	}
	s.Models = append(s.Models, card)
	if s.MainModelID == "" {
		s.MainModelID = card.ID
	}
	return true
}
