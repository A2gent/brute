package claudecli

import (
	"encoding/json"
	"testing"
)

func TestUsageFromRawReportsCacheTTL(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want int
	}{
		"hour-long write":    {`{"input_tokens":3,"cache_creation_input_tokens":900,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":900}}`, 3600},
		"five minute write":  {`{"input_tokens":3,"cache_creation_input_tokens":900,"cache_creation":{"ephemeral_5m_input_tokens":900,"ephemeral_1h_input_tokens":0}}`, 300},
		"cache read only":    {`{"input_tokens":3,"cache_read_input_tokens":900,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0}}`, 0},
		"no breakdown field": {`{"input_tokens":3}`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			if got := usageFromRaw(json.RawMessage(tc.raw)).CacheTTLSeconds; got != tc.want {
				t.Fatalf("CacheTTLSeconds = %d, want %d", got, tc.want)
			}
		})
	}
	merged := mergeUsage(usageFromRaw(json.RawMessage(`{"cache_creation":{"ephemeral_1h_input_tokens":5}}`)), usageFromRaw(json.RawMessage(`{"cache_read_input_tokens":9}`)))
	if merged.CacheTTLSeconds != 3600 {
		t.Fatalf("a later cache-read-only event must keep the reported TTL, got %d", merged.CacheTTLSeconds)
	}
}
