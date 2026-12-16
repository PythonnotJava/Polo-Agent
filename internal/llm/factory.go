package llm

// FromCard 依模型卡构建 provider（协议协议名 / baseUrl / apiKey / model）。
func FromCard(protocol, baseURL, apiKey, model string) Provider {
	switch protocol {
	case "openai":
		return &OpenAIProvider{BaseURL: baseURL, APIKey: apiKey, Model: model}
	case "anthropic":
		return &AnthropicProvider{BaseURL: baseURL, APIKey: apiKey, Model: model}
	case "fake":
		return NewFake()
	}
	return nil
}
