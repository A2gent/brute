package antigravitycli

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"time"
)

// agy shortens long string arguments in its step stream (about 512 chars plus "…"),
// so tool cards and show_html widgets lost their input. The in-process MCP bridge
// sees the full arguments; they are kept briefly per session to restore the step input.
const (
	bridgeCallsMaxBytes = 8 * 1024 * 1024
	bridgeCallTTL       = 10 * time.Minute
	bridgeCallMinBytes  = 512
	agyTruncationSuffix = "…"
)

type bridgeCall struct {
	sessionID string
	name      string
	raw       string
	args      interface{}
	at        time.Time
}

var bridgeCalls struct {
	sync.Mutex
	items []bridgeCall
}

func RecordBridgeCall(sessionID, name string, args json.RawMessage) {
	if sessionID == "" || len(args) < bridgeCallMinBytes || len(args) > bridgeCallsMaxBytes {
		return
	}
	var parsed interface{}
	if json.Unmarshal(args, &parsed) != nil {
		return
	}
	now := time.Now()
	bridgeCalls.Lock()
	defer bridgeCalls.Unlock()
	kept := bridgeCalls.items[:0]
	total := 0
	for _, call := range bridgeCalls.items {
		if now.Sub(call.at) < bridgeCallTTL {
			kept = append(kept, call)
			total += len(call.raw)
		}
	}
	for len(kept) > 0 && total+len(args) > bridgeCallsMaxBytes {
		total -= len(kept[0].raw)
		kept = kept[1:]
	}
	bridgeCalls.items = append(kept, bridgeCall{sessionID: sessionID, name: name, raw: string(args), args: parsed, at: now})
}

func restoreTruncatedInput(sessionID, name, input string) string {
	if sessionID == "" || !strings.Contains(input, agyTruncationSuffix) {
		return input
	}
	var truncated interface{}
	if json.Unmarshal([]byte(input), &truncated) != nil {
		return input
	}
	now := time.Now()
	bridgeCalls.Lock()
	defer bridgeCalls.Unlock()
	for i, call := range bridgeCalls.items {
		if call.sessionID != sessionID || call.name != name || now.Sub(call.at) >= bridgeCallTTL || !matchesTruncated(truncated, call.args) {
			continue
		}
		bridgeCalls.items = append(bridgeCalls.items[:i], bridgeCalls.items[i+1:]...)
		return call.raw
	}
	return input
}

func matchesTruncated(truncated, full interface{}) bool {
	switch t := truncated.(type) {
	case string:
		f, ok := full.(string)
		if !ok {
			return false
		}
		if t == f {
			return true
		}
		if !strings.HasSuffix(t, agyTruncationSuffix) {
			return false
		}
		return strings.HasPrefix(f, strings.TrimRight(strings.TrimSuffix(t, agyTruncationSuffix), "\uFFFD"))
	case map[string]interface{}:
		f, ok := full.(map[string]interface{})
		if !ok || len(f) != len(t) {
			return false
		}
		for key, value := range t {
			if !matchesTruncated(value, f[key]) {
				return false
			}
		}
		return true
	case []interface{}:
		f, ok := full.([]interface{})
		if !ok || len(f) != len(t) {
			return false
		}
		for i := range t {
			if !matchesTruncated(t[i], f[i]) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(truncated, full)
	}
}
