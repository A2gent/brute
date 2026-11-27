package lmstudio

import "testing"

func TestProviderNameForOpenAICompatibleHosts(t *testing.T) {
	tests := map[string]string{
		"https://api.x.ai/v1":          "Grok",
		"https://openrouter.ai/api/v1": "OpenRouter",
		"https://api.openai.com/v1":    "OpenAI",
		"http://localhost:1234/v1":     "LM Studio",
	}
	for baseURL, want := range tests {
		if got := NewClient("", "m", baseURL).providerName(); got != want {
			t.Errorf("providerName(%q) = %q, want %q", baseURL, got, want)
		}
	}
}
