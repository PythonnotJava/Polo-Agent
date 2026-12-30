package llm

import "strings"

// Chat Completions reports either the native DeepSeek counters or the
// OpenAI cached_tokens detail. A missing counter is not a reported zero.
type oaUsage struct {
	PromptTokens     int  `json:"prompt_tokens"`
	CompletionTokens int  `json:"completion_tokens"`
	TotalTokens      int  `json:"total_tokens"`
	Hit              *int `json:"prompt_cache_hit_tokens"`
	Miss             *int `json:"prompt_cache_miss_tokens"`
	Details          struct {
		Cached *int `json:"cached_tokens"`
	} `json:"prompt_tokens_details"`
}

func (v oaUsage) usage() Usage {
	u := Usage{PromptTokens: v.PromptTokens, CompletionTokens: v.CompletionTokens, TotalTokens: v.TotalTokens}
	hit := v.Hit
	if hit == nil {
		hit = v.Details.Cached
	}
	if hit != nil && v.Miss != nil && u.PromptTokens == 0 {
		u.PromptTokens = *hit + *v.Miss
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}
	if hit == nil && v.Miss != nil && *v.Miss >= 0 {
		n := u.PromptTokens - *v.Miss
		hit = &n
	}
	u.recordCache(hit)
	return u
}

func (u *Usage) recordCache(hit *int) {
	if hit != nil && *hit >= 0 && *hit <= u.PromptTokens {
		u.CacheHitTokens = *hit
		u.CacheMissTokens = u.PromptTokens - *hit
	}
}

// Messages API input_tokens excludes cache reads and cache writes.
type anUsage struct {
	InputTokens  int  `json:"input_tokens"`
	OutputTokens int  `json:"output_tokens"`
	CacheRead    *int `json:"cache_read_input_tokens"`
	CacheWrite   int  `json:"cache_creation_input_tokens"`
}

func (v anUsage) usage() Usage {
	u := Usage{PromptTokens: v.InputTokens + v.CacheWrite, CompletionTokens: v.OutputTokens}
	if v.CacheRead != nil {
		u.PromptTokens += *v.CacheRead
		u.recordCache(v.CacheRead)
	}
	u.TotalTokens = u.PromptTokens + u.CompletionTokens
	return u
}

// Continuation is private provider protocol state. Never persist it in a
// transcript or expose it through agent events, logs or another model.
type Continuation struct {
	endpoint, model, session, run string
	reasoning                     string
	tokens                        int
}

// EstimateTokens includes the opaque history in context-window accounting.
func (c *Continuation) EstimateTokens() int {
	if c == nil {
		return 0
	}
	return c.tokens
}

func (p *OpenAIProvider) isDeepSeek(model string) bool {
	name := strings.ToLower(model)
	return strings.Contains(name, "deepseek") || strings.HasPrefix(name, "ds4") ||
		strings.HasPrefix(name, "ds-4") || strings.Contains(strings.ToLower(p.BaseURL), "api.deepseek.com")
}

func (p *OpenAIProvider) continuation(req Request, model, reasoning string) *Continuation {
	if reasoning == "" || len(req.Tools) == 0 || !p.isDeepSeek(model) {
		return nil
	}
	return &Continuation{endpoint: p.url(), model: model, session: req.SessionID, run: req.RunID, reasoning: reasoning, tokens: EstimateTextTokens(reasoning)}
}

// EstimateTextTokens approximates context size for compaction only. Cache
// metrics always come directly from the provider's usage fields.
func EstimateTextTokens(s string) int {
	if s == "" {
		return 0
	}
	ascii, other := 0, 0
	for _, r := range s {
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return ascii/4 + other + 1
}
