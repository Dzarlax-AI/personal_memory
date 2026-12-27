package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Dzarlax-AI/personal-memory/internal/accessauth"
	"github.com/Dzarlax-AI/personal-memory/internal/middleware"
	"github.com/go-chi/chi/v5"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

const modernProtocol = "2026-07-28"

// newTransportFixture wires the three MCP routes the way main does.
func newTransportFixture(t *testing.T) string {
	t.Helper()
	srv := server.NewMCPServer("fixture", "1", server.WithToolCapabilities(true))
	srv.AddTool(mcp.NewTool("echo", mcp.WithString("text")), func(_ context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return mcp.NewToolResultText("echo:" + req.GetString("text", "")), nil
	})
	apiKey := middleware.APIKeyAuth("key")
	native := apiKey(mcpEndpointHandler(newMCPTransport(srv, true)))
	access := accessauth.MCPAuth(accessFixtureVerifier{}, "mcp-audience", newMCPTransport(srv, true, server.WithStateLess(true)))
	r := chi.NewRouter()
	registerMemoryRoutes(r, memoryRouteHandler(native, http.NotFoundHandler(), access, true))
	r.Handle("/todoist", apiKey(newMCPTransport(srv, true)))
	ts := httptest.NewServer(r)
	t.Cleanup(ts.Close)
	return ts.URL
}

func postMCP(t *testing.T, url, body string, headers map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if strings.HasSuffix(url, "/memory/oauth") {
		req.Header.Set(accessauth.AssertionHeader, "signed-fixture")
	} else {
		req.Header.Set("X-API-Key", "key")
	}
	for name, value := range headers {
		if name == "Host" {
			req.Host = value
			continue
		}
		req.Header.Set(name, value)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(data)
}

func modernRequest(method, params string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":{` + params +
		`"_meta":{"io.modelcontextprotocol/protocolVersion":"` + modernProtocol + `","io.modelcontextprotocol/clientCapabilities":{}}}}`
}

func TestModernClientsNeedNoSession(t *testing.T) {
	base := newTransportFixture(t)
	for _, path := range []string{"/memory", "/memory/oauth", "/todoist"} {
		t.Run(path, func(t *testing.T) {
			resp, body := postMCP(t, base+path, modernRequest("server/discover", ""), map[string]string{
				"MCP-Protocol-Version": modernProtocol, "Mcp-Method": "server/discover",
			})
			var discovered struct {
				Result struct {
					SupportedVersions []string `json:"supportedVersions"`
				} `json:"result"`
			}
			if err := json.Unmarshal([]byte(body), &discovered); err != nil {
				t.Fatalf("status=%d body=%s: %v", resp.StatusCode, body, err)
			}
			for _, version := range []string{modernProtocol, "2025-11-25", "2025-03-26"} {
				if !slices.Contains(discovered.Result.SupportedVersions, version) {
					t.Errorf("discover does not offer %s: %s", version, body)
				}
			}

			resp, body = postMCP(t, base+path, modernRequest("tools/call", `"name":"echo","arguments":{"text":"hi"},`), map[string]string{
				"MCP-Protocol-Version": modernProtocol, "Mcp-Method": "tools/call", "Mcp-Name": "echo",
			})
			if resp.StatusCode != http.StatusOK || !strings.Contains(body, "echo:hi") {
				t.Fatalf("status=%d body=%s", resp.StatusCode, body)
			}
			if resp.Header.Get("Mcp-Session-Id") != "" {
				t.Error("modern request created a session")
			}
		})
	}
}

func TestLegacyClientsKeepSessions(t *testing.T) {
	base := newTransportFixture(t)
	for _, path := range []string{"/memory", "/todoist"} {
		for _, version := range []string{"2025-03-26", "2025-11-25"} {
			t.Run(path+" "+version, func(t *testing.T) {
				resp, body := postMCP(t, base+path, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"`+version+`","capabilities":{},"clientInfo":{"name":"c","version":"1"}}}`, nil)
				session := resp.Header.Get("Mcp-Session-Id")
				if resp.StatusCode != http.StatusOK || session == "" || !strings.Contains(body, `"protocolVersion":"`+version+`"`) {
					t.Fatalf("initialize status=%d session=%q body=%s", resp.StatusCode, session, body)
				}
				headers := map[string]string{"Mcp-Session-Id": session, "MCP-Protocol-Version": version}
				if resp, body = postMCP(t, base+path, `{"jsonrpc":"2.0","method":"notifications/initialized"}`, headers); resp.StatusCode != http.StatusAccepted {
					t.Fatalf("initialized status=%d body=%s", resp.StatusCode, body)
				}
				if _, body = postMCP(t, base+path, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`, headers); !strings.Contains(body, `"name":"echo"`) {
					t.Fatalf("tools/list body=%s", body)
				}
				if _, body = postMCP(t, base+path, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"echo","arguments":{"text":"hi"}}}`, headers); !strings.Contains(body, "echo:hi") {
					t.Fatalf("tools/call body=%s", body)
				}
			})
		}
	}
}

func TestAccessRouteStaysStrictForModernRequests(t *testing.T) {
	base := newTransportFixture(t)
	discover := modernRequest("server/discover", "")
	headers := map[string]string{"MCP-Protocol-Version": modernProtocol, "Mcp-Method": "server/discover"}
	for name, value := range map[string]string{"Origin": "https://example.com", "X-API-Key": "key"} {
		withExtra := map[string]string{name: value}
		for k, v := range headers {
			withExtra[k] = v
		}
		if resp, body := postMCP(t, base+"/memory/oauth", discover, withExtra); resp.StatusCode < 400 {
			t.Errorf("%s accepted: status=%d body=%s", name, resp.StatusCode, body)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		req, _ := http.NewRequest(method, base+"/memory/oauth", nil)
		req.Header.Set(accessauth.AssertionHeader, "signed-fixture")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s status = %d", method, resp.StatusCode)
		}
	}
}

func TestLoopbackHostCheckOnlyGuardsUnauthenticatedServers(t *testing.T) {
	headers := map[string]string{"Host": "mcp.example.com", "MCP-Protocol-Version": modernProtocol, "Mcp-Method": "server/discover"}
	for authenticated, want := range map[bool]int{true: http.StatusOK, false: http.StatusForbidden} {
		ts := httptest.NewServer(newMCPTransport(server.NewMCPServer("fixture", "1"), authenticated))
		resp, body := postMCP(t, ts.URL, modernRequest("server/discover", ""), headers)
		ts.Close()
		if resp.StatusCode != want {
			t.Errorf("authenticated=%v status = %d, want %d: %s", authenticated, resp.StatusCode, want, body)
		}
	}
}
