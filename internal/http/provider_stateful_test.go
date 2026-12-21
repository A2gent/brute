package http

import (
	"testing"

	"github.com/A2gent/brute/internal/config"
)

func TestProviderStatefulResponsesForConfig_DisablesOpenAICodex(t *testing.T) {
	server := &Server{}
	enabled := true

	if got := server.providerStatefulResponsesForConfig(config.ProviderOpenAICodex, nil); got {
		t.Fatalf("OpenAI Codex default stateful responses = true, want false")
	}
	if got := server.providerStatefulResponsesForConfig(config.ProviderOpenAICodex, &enabled); got {
		t.Fatalf("OpenAI Codex configured stateful responses = true, want false")
	}
}

func TestProviderSessionPersistenceForConfig_DefaultsAnthropicTrue(t *testing.T) {
	server := &Server{}

	if got := server.providerSessionPersistenceForConfig(config.ProviderAnthropic, nil); !got {
		t.Fatalf("Anthropic default provider session persistence = false, want true")
	}
}

func TestProviderSessionPersistenceForConfig_ExplicitFalseDisablesAnthropic(t *testing.T) {
	server := &Server{}
	disabled := false

	if got := server.providerSessionPersistenceForConfig(config.ProviderAnthropic, &disabled); got {
		t.Fatalf("Anthropic explicit stateful_responses=false keeps provider session persistence enabled")
	}
}

func TestProviderSessionPersistenceForConfig_AntigravityMode(t *testing.T) {
	disabled := false
	apiKeyServer := &Server{config: &config.Config{Providers: map[string]config.Provider{
		string(config.ProviderGoogle): {AuthMode: config.GoogleAuthModeAPIKey},
	}}}
	if got := apiKeyServer.providerSessionPersistenceForConfig(config.ProviderGoogle, nil); got {
		t.Fatalf("Google api_key provider session persistence = true, want false")
	}

	agyServer := &Server{config: &config.Config{Providers: map[string]config.Provider{
		string(config.ProviderGoogle): {AuthMode: config.GoogleAuthModeAntigravity},
	}}}
	if got := agyServer.providerSessionPersistenceForConfig(config.ProviderGoogle, nil); !got {
		t.Fatalf("Google antigravity provider session persistence = false, want true")
	}
	if got := agyServer.providerSessionPersistenceForConfig(config.ProviderGoogle, &disabled); got {
		t.Fatalf("Google antigravity explicit stateful_responses=false should disable persistence")
	}
}

func TestProviderStatefulResponsesForConfig_OpenAIOptIn(t *testing.T) {
	server := &Server{}
	enabled, disabled := true, false
	for _, tc := range []struct {
		configured *bool
		want       bool
	}{{nil, false}, {&disabled, false}, {&enabled, true}} {
		if got := server.providerStatefulResponsesForConfig(config.ProviderOpenAI, tc.configured); got != tc.want {
			t.Errorf("stateful = %v, want %v", got, tc.want)
		}
	}
}
