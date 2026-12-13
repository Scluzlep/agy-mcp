package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Scluzlep/agy-mcp/internal/agy"
	"github.com/Scluzlep/agy-mcp/internal/audit"
	"github.com/Scluzlep/agy-mcp/internal/auth"
	"github.com/Scluzlep/agy-mcp/internal/config"
)

func TestMCPStreamableHTTPEndpoints(t *testing.T) {
	cfg := config.Config{AllowTurbo: true}
	mgr := agy.NewManager(context.Background(), cfg)
	aud, _ := audit.NewLogger("")

	_, mcpHandler := New("test", mgr, aud)
	verifier := auth.NewVerifier(auth.Options{AccessLocalDev: true})
	defer verifier.Close()

	srv := httptest.NewServer(verifier.Middleware(mcpHandler))
	defer srv.Close()

	callRPC := func(payload map[string]any) map[string]any {
		body, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/mcp", bytes.NewReader(body))
		req.Host = "127.0.0.1"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post /mcp: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200, got %d", resp.StatusCode)
		}
		var out map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		return out
	}

	initRes := callRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-03-26",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test-client", "version": "1.0"},
		},
	})
	if initRes["error"] != nil {
		t.Fatalf("initialize error: %v", initRes["error"])
	}

	toolsRes := callRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/list",
	})
	resultMap := toolsRes["result"].(map[string]any)
	tools := resultMap["tools"].([]any)
	if len(tools) != 8 {
		t.Fatalf("expected 8 tools, got %d", len(tools))
	}

	statusRes := callRPC(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "agy_task_status",
			"arguments": map[string]any{},
		},
	})
	if statusRes["error"] != nil {
		t.Fatalf("agy_task_status error: %v", statusRes["error"])
	}
}
