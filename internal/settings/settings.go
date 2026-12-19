// Package settings 是应用级配置（os.UserConfigDir()/PoloAgent/config.json）。
// 工作区级配置在 .agent/config.json（由 workspace 包管理）。
package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ModelCard 是一张「模型卡」：用户自己加的，包含协议、供应商、鉴权、模型、窗口、头像。
type ModelCard struct {
	ID       string `json:"id"`
	Name     string `json:"name"`     // 卡片展示名（可改）
	Provider string `json:"provider"` // 模型供应商（显示用，如 OpenAI / Anthropic / Google / DeepSeek）
	// Protocol 是线路协议，见 protocols.go 的 4 个 id。
	Protocol string `json:"protocol"`
	BaseURL  string `json:"baseUrl"`
	// APIKey 是明文 key（只写本机 config.json，权限 0600）。优先级高于 APIKeyEnv。
	APIKey string `json:"apiKey,omitempty"`
	// APIKeyEnv 是环境变量名（向后兼容 / 不想把 key 落盘时用）。
	APIKeyEnv string `json:"apiKeyEnv,omitempty"`
	Model     string `json:"model"`
	// Avatar 是模型头像：data URL（用户上传）或空 —— 空则用 Name 首字符当头像。
	Avatar          string `json:"avatar,omitempty"`
	ContextWindow   int    `json:"contextWindow"`
	MaxOutputTokens int    `json:"maxOutputTokens"`
}

// ResolveKey 取这张卡的 API key：优先 apiKey，其次环境变量。
func (m ModelCard) ResolveKey() string {
	if s := strings.TrimSpace(m.APIKey); s != "" {
		return s
	}
	if m.APIKeyEnv != "" {
		return os.Getenv(m.APIKeyEnv)
	}
	return ""
}

// KeySource 说明 key 从哪来（UI 上显示）。
func (m ModelCard) KeySource() string {
	if strings.TrimSpace(m.APIKey) != "" {
		return "已填写"
	}
	if m.APIKeyEnv != "" && os.Getenv(m.APIKeyEnv) != "" {
		return "环境变量 " + m.APIKeyEnv
	}
	return ""
}

// AvatarChar 是没上传头像时用的首字符（拿 Name，退到 Model，再退到 "?"）。
func (m ModelCard) AvatarChar() string {
	for _, s := range []string{m.Name, m.Model} {
		for _, r := range strings.TrimSpace(s) {
			if r != ' ' && r != '\t' {
				return strings.ToUpper(string(r))
			}
		}
	}
	return "?"
}

// Settings 是应用级配置。
type Settings struct {
	Version        int         `json:"version"`
	Models         []ModelCard `json:"models"`
	ChatModelID    string      `json:"chatModelId"`  // 对话轨模型（空=沿用主模型，D13）
	MainModelID    string      `json:"mainModelId"`
	ApprovalMode   string      `json:"approvalMode"` // manual | auto（默认 auto）
	Language       string      `json:"language"`
	MaxConcurrentRuns int      `json:"maxConcurrentRuns"` // D11，默认 2
	ChatSlots      int         `json:"chatSlots"`      // 预留对话轨槽位，默认 2
	OtherSlots     int         `json:"otherSlots"`     // 其它共享槽位，默认 4
	MaxSubAgents   int         `json:"maxSubAgents"`   // 默认 3
	UICollapsed    bool        `json:"uiCollapsed"`
	// Theme 是界面主题：retro（默认，羊皮纸）| terminal（终端风）
	Theme string `json:"theme"`
}

// Default 返回默认配置。
func Default() *Settings {
	return &Settings{
		Version:           1,
		Models:            []ModelCard{},
		ApprovalMode:      "auto",
		Language:          "zh-CN",
		MaxConcurrentRuns: 2,
		ChatSlots:         2,
		OtherSlots:        4,
		MaxSubAgents:      3,
		Theme:             ThemeRetro,
	}
}

// 可选主题。
const (
	ThemeRetro    = "retro"
	ThemeTerminal = "terminal"
)

// ValidThemes 是所有合法主题。
func ValidThemes() []string { return []string{ThemeRetro, ThemeTerminal} }

// NormalizeTheme 把未知/空主题退回 retro。
func NormalizeTheme(t string) string {
	switch t {
	case ThemeTerminal, ThemeRetro:
		return t
	}
	return ThemeRetro
}

// Dir 返回应用配置目录。
// 可用 POLO_CONFIG_DIR 覆盖（测试隔离用；不影响用户真实配置）。
func Dir() string {
	if d := os.Getenv("POLO_CONFIG_DIR"); d != "" {
		return d
	}
	d, err := os.UserConfigDir()
	if err != nil {
		d = os.TempDir()
	}
	return filepath.Join(d, "PoloAgent")
}

// Path 返回 config.json 路径。
func Path() string { return filepath.Join(Dir(), "config.json") }

// SnarksPath 返回反驳卡开场白配置（骂人的话，可自行编辑）。
func SnarksPath() string { return filepath.Join(Dir(), "snarks.json") }

// Load 读配置；不存在则返回默认（不写盘）。
func Load() (*Settings, error) {
	raw, err := os.ReadFile(Path())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Default(), nil
		}
		return nil, err
	}
	// 去掉 UTF-8 BOM：记事本 / PowerShell Set-Content -Encoding UTF8 会写 BOM，
	// 而 Go 的 json.Unmarshal 不接受 BOM 前缀（会直接报 invalid character）。
	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	s := Default()
	if err := json.Unmarshal(raw, s); err != nil {
		return nil, err
	}
	if s.MaxConcurrentRuns <= 0 {
		s.MaxConcurrentRuns = 2
	}
	if s.ChatSlots <= 0 {
		s.ChatSlots = 2
	}
	if s.OtherSlots <= 0 {
		s.OtherSlots = 4
	}
	if s.MaxSubAgents <= 0 {
		s.MaxSubAgents = 3
	}
	if s.ApprovalMode == "" {
		s.ApprovalMode = "auto"
	}
	if s.ApprovalMode != "manual" && s.ApprovalMode != "auto" {
		s.ApprovalMode = "auto"
	}
	s.Theme = NormalizeTheme(s.Theme)
	for i := range s.Models {
		s.Models[i].Protocol = NormalizeProtocol(s.Models[i].Protocol)
	}
	return s, nil
}

// Save 写配置（原子）。
func Save(s *Settings) error {
	if err := os.MkdirAll(Dir(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	tmp := Path() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, Path())
}

// ModelByID 按 id 找模型卡。
func (s *Settings) ModelByID(id string) (ModelCard, bool) {
	for _, m := range s.Models {
		if m.ID == id {
			return m, true
		}
	}
	return ModelCard{}, false
}

// MainModel 返回主模型卡（没有就返回第一张；没有卡返回 false）。
func (s *Settings) MainModel() (ModelCard, bool) {
	if m, ok := s.ModelByID(s.MainModelID); ok {
		return m, true
	}
	if len(s.Models) > 0 {
		return s.Models[0], true
	}
	return ModelCard{}, false
}

// ChatModel 返回对话轨模型（空则沿用主模型）。
func (s *Settings) ChatModel() (ModelCard, bool) {
	if s.ChatModelID != "" {
		if m, ok := s.ModelByID(s.ChatModelID); ok {
			return m, true
		}
	}
	return s.MainModel()
}
