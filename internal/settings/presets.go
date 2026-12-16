package settings

// Preset 是一张「内置模型卡」：开箱即用，用户只需提供对应的环境变量。
// 说明：API key 永远不落盘，只从 apiKeyEnv 指定的环境变量读。
type Preset struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Protocol        string `json:"protocol"`
	BaseURL         string `json:"baseUrl"`
	APIKeyEnv       string `json:"apiKeyEnv"`
	Model           string `json:"model"`
	ContextWindow   int    `json:"contextWindow"`
	MaxOutputTokens int    `json:"maxOutputTokens"`
	Note            string `json:"note"`
	// Verified 是「已用真实调用验证过」的标记（离线可查）。
	Verified string `json:"verified,omitempty"`
}

// Presets 返回内置模型卡。id 用作去重键（ModelCard.ID）。
// 用户点一下就能把卡加进 settings.Models，然后在主模型/对话轨模型里选它。
func Presets() []Preset {
	return []Preset{
		{
			ID: "deepseek-v4.1-flash", Name: "DeepSeek V4.1 Flash",
			Protocol: "openai", BaseURL: "https://direct.wcnmb.fun/v1",
			APIKeyEnv: "POLO_DEEPSEEK_KEY", Model: "deepseek-v4.1-flash",
			ContextWindow: 1048576, MaxOutputTokens: 393216,
			Note:     "1M 上下文 / 384K 最大输出。OpenAI 兼容协议，支持 tools。",
			Verified: "2026-12 实测：chat 路由 → new_run → self_check → 并行 fs_read → 总结，15.8s / 12.5k tokens",
		},
		{
			ID: "openai-gpt-4o-mini", Name: "OpenAI gpt-4o-mini",
			Protocol: "openai", BaseURL: "https://api.openai.com/v1",
			APIKeyEnv: "OPENAI_API_KEY", Model: "gpt-4o-mini",
			ContextWindow: 128000, MaxOutputTokens: 16384,
			Note:     "便宜、快，适合当对话轨模型。",
			Verified: "未实测（需要 OPENAI_API_KEY）",
		},
		{
			ID: "anthropic-claude-sonnet", Name: "Anthropic Claude Sonnet",
			Protocol: "anthropic", BaseURL: "https://api.anthropic.com",
			APIKeyEnv: "ANTHROPIC_API_KEY", Model: "claude-sonnet-4-20250514",
			ContextWindow: 200000, MaxOutputTokens: 64000,
			Note:     "Messages API（tool_result 走 user 消息里的 block）。",
			Verified: "未实测（需要 ANTHROPIC_API_KEY）",
		},
		{
			ID: "local-ollama", Name: "本地 Ollama（qwen2.5）",
			Protocol: "openai", BaseURL: "http://localhost:11434/v1",
			APIKeyEnv: "OLLAMA_API_KEY", Model: "qwen2.5:14b",
			ContextWindow: 32768, MaxOutputTokens: 8192,
			Note:     "完全离线：Ollama 的 OpenAI 兼容端点（key 随便填）。",
			Verified: "未实测（需要本机跑 ollama serve）",
		},
		{
			ID: "fake-scripted", Name: "Fake（确定性测试）",
			Protocol: "fake", BaseURL: "", APIKeyEnv: "", Model: "fake-model",
			ContextWindow: 0, MaxOutputTokens: 0,
			Note:     "不联网，按脚本回话。跑单测 / 演示流程用。",
			Verified: "内置",
		},
	}
}

// ToCard 把内置卡转成可用的模型卡。
func (p Preset) ToCard() ModelCard {
	return ModelCard{
		ID: p.ID, Name: p.Name, Protocol: p.Protocol, BaseURL: p.BaseURL,
		APIKeyEnv: p.APIKeyEnv, Model: p.Model,
		ContextWindow: p.ContextWindow, MaxOutputTokens: p.MaxOutputTokens,
	}
}

// AddPreset 把一张内置卡加进 settings.Models（已存在则覆盖，保留用户改过的字段名）。
// 返回 true 表示是新加的。
func (s *Settings) AddPreset(id string) (bool, bool) {
	for _, p := range Presets() {
		if p.ID != id {
			continue
		}
		card := p.ToCard()
		for i, m := range s.Models {
			if m.ID == card.ID {
				// 已存在：保留用户手改过的值（只补空缺）
				if s.Models[i].BaseURL == "" {
					s.Models[i].BaseURL = card.BaseURL
				}
				if s.Models[i].ContextWindow == 0 {
					s.Models[i].ContextWindow = card.ContextWindow
				}
				if s.Models[i].MaxOutputTokens == 0 {
					s.Models[i].MaxOutputTokens = card.MaxOutputTokens
				}
				return false, true
			}
		}
		s.Models = append(s.Models, card)
		if s.MainModelID == "" {
			s.MainModelID = card.ID
		}
		return true, true
	}
	return false, false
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
