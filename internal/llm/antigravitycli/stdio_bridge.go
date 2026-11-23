package antigravitycli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
)

type stdioRPC struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

// RunStdioBridge proxies newline-delimited MCP JSON-RPC from agy to the Brute
// HTTP bridge. Without a URL (agy started outside Brute) it serves an empty
// tool list so the globally registered server stays harmless.
func RunStdioBridge(ctx context.Context, in io.Reader, out io.Writer, url, token string) error {
	var mu sync.Mutex
	write := func(line []byte) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = out.Write(append(line, '\n'))
	}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), defaultMaxOutputBytes)
	var wg sync.WaitGroup
	for scanner.Scan() {
		line := append([]byte(nil), bytes.TrimSpace(scanner.Bytes())...)
		if len(line) == 0 {
			continue
		}
		var msg stdioRPC
		_ = json.Unmarshal(line, &msg)
		if strings.TrimSpace(url) == "" {
			if resp := offlineResponse(msg); resp != nil {
				write(resp)
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if resp := forward(ctx, url, token, line, msg); resp != nil {
				write(resp)
			}
		}()
	}
	wg.Wait()
	return scanner.Err()
}

func isRequest(msg stdioRPC) bool {
	return len(msg.ID) > 0 && string(msg.ID) != "null"
}

func offlineResponse(msg stdioRPC) []byte {
	if !isRequest(msg) {
		return nil
	}
	switch msg.Method {
	case "initialize":
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(msg.Params, &params)
		return rpcResult(msg.ID, map[string]interface{}{
			"protocolVersion": firstNonEmpty(params.ProtocolVersion, "2024-11-05"),
			"capabilities":    map[string]interface{}{"tools": map[string]interface{}{}},
			"serverInfo":      map[string]string{"name": mcpServerName, "version": "1"},
		})
	case "tools/list":
		return rpcResult(msg.ID, map[string]interface{}{"tools": []interface{}{}})
	default:
		return rpcError(msg.ID, -32601, "A2gent tools are available only when agy is started by A2gent")
	}
}

func forward(ctx context.Context, url, token string, body []byte, msg stdioRPC) []byte {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return requestError(msg, err.Error())
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return requestError(msg, err.Error())
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return requestError(msg, err.Error())
	}
	if resp.StatusCode == http.StatusAccepted || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return requestError(msg, fmt.Sprintf("A2gent bridge returned %d: %s", resp.StatusCode, strings.TrimSpace(string(data))))
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, data); err != nil {
		return requestError(msg, "invalid A2gent bridge response: "+err.Error())
	}
	return compact.Bytes()
}

func requestError(msg stdioRPC, message string) []byte {
	if !isRequest(msg) {
		return nil
	}
	return rpcError(msg.ID, -32603, message)
}

func rpcResult(id json.RawMessage, result interface{}) []byte {
	data, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": id, "result": result})
	return data
}

func rpcError(id json.RawMessage, code int, message string) []byte {
	data, _ := json.Marshal(map[string]interface{}{"jsonrpc": "2.0", "id": id, "error": map[string]interface{}{"code": code, "message": message}})
	return data
}
