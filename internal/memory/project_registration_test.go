package memory

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/contextcatalog"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
	"github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/mark3labs/mcp-go/server/servertest"
)

func registrationTestArgs(key, tag string) map[string]interface{} {
	return map[string]interface{}{"namespace": "projects", "project_key": key, "name": "Synthetic " + tag, "tag": tag, "summary": "Synthetic project context", "evidence": []map[string]any{{"kind": "client_readme", "text": "A synthetic service with bounded project evidence."}}}
}
func registryTestConfig(t *testing.T) contextcatalog.Config {
	t.Helper()
	return contextcatalog.Config{Enabled: true, CatalogDir: filepath.Join(privateTestRoot(t), "registry")}
}
func ensureTestProject(t *testing.T, s *Server, args map[string]interface{}) contextcatalog.RegistrationResult {
	t.Helper()
	r, err := s.ensureProject(context.Background(), toolRequest(args))
	if err != nil || r.IsError {
		t.Fatalf("registration: %v %#v", err, r)
	}
	out, ok := r.StructuredContent.(contextcatalog.RegistrationResult)
	if !ok {
		t.Fatalf("registration response %T", r.StructuredContent)
	}
	return out
}
func TestRegistrationCapabilityOffAndRegistryOnly(t *testing.T) {
	s := newFactServer(t, &factBackend{})
	tools := server.NewMCPServer("test", "1")
	s.RegisterTools(tools)
	if tools.GetTool("ensure_project") != nil {
		t.Fatal("off exposes registration")
	}
	if got := ensureTestProject(t, s, nil); got.Status != "disabled" {
		t.Fatal(got)
	}
	cfg := registryTestConfig(t)
	s.ConfigureRegistration(cfg)
	if _, err := os.Stat(cfg.CatalogDir); !os.IsNotExist(err) {
		t.Fatal("startup created registry")
	}
	tools = server.NewMCPServer("test", "1")
	s.RegisterTools(tools)
	if tools.GetTool("ensure_project") == nil {
		t.Fatal("registration capability missing")
	}
	first := ensureTestProject(t, s, registrationTestArgs("synthetic-identity", "alpha"))
	if first.Status != "created" {
		t.Fatal(first)
	}
	repeat := ensureTestProject(t, s, registrationTestArgs("synthetic-identity", "alpha"))
	if repeat.Status != "existing" || repeat.ProjectID != first.ProjectID {
		t.Fatal(repeat)
	}
	changed := registrationTestArgs("synthetic-identity", "alpha")
	changed["summary"] = "Changed purpose"
	if got := ensureTestProject(t, s, changed); got.Status != "proposed_update" {
		t.Fatal(got)
	}
}
func TestRegistrationInputStrictAndUnavailableBaseline(t *testing.T) {
	s := newFactServer(t, &factBackend{})
	cfg := registryTestConfig(t)
	s.ConfigureRegistration(cfg)
	for _, change := range []func(map[string]interface{}){
		func(a map[string]interface{}) { a["owner"] = "other" },
		func(a map[string]interface{}) { a["namespace"] = "work" },
		func(a map[string]interface{}) { a["summary"] = strings.Repeat("x", 2049) },
		func(a map[string]interface{}) { a["evidence"] = "[]" },
		func(a map[string]interface{}) {
			a["evidence"] = []map[string]any{{"kind": "client_readme", "text": "safe", "unknown": "bad"}}
		},
		func(a map[string]interface{}) { a["name"] = 1 },
		func(a map[string]interface{}) { a["summary"] = "/Users/example/private-project" },
	} {
		args := registrationTestArgs("synthetic-identity", "alpha")
		change(args)
		r, err := s.ensureProject(context.Background(), toolRequest(args))
		if err != nil || !r.IsError {
			t.Fatalf("invalid input accepted: %#v %#v", args, r)
		}
	}
	if _, err := os.Stat(cfg.CatalogDir); !os.IsNotExist(err) {
		t.Fatal("invalid input wrote registry")
	}
	if err := os.WriteFile(cfg.CatalogDir, []byte("blocked"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := ensureTestProject(t, s, registrationTestArgs("synthetic-identity", "alpha")); got.Status != "unavailable" {
		t.Fatal(got)
	}
	if got := recalledFacts(t, s, map[string]interface{}{"query": "baseline"}); got.Count != 0 {
		t.Fatal(got)
	}
}
func TestRegistrationConcurrentMCPHandlers(t *testing.T) {
	s := newFactServer(t, &factBackend{})
	cfg := registryTestConfig(t)
	s.ConfigureRegistration(cfg)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := s.ensureProject(context.Background(), toolRequest(registrationTestArgs("same-identity", "alpha")))
			if err != nil || r.IsError {
				t.Errorf("concurrent ensure %v %#v", err, r)
			}
		}()
	}
	wg.Wait()
	snap, _, err := contextcatalog.LoadActive(cfg.CatalogDir)
	if err != nil || len(snap.Entries) != 1 {
		t.Fatalf("lost/idempotency %v %#v", err, snap)
	}
}
func TestMCPProjectRegistrationProtocolAndLegacyRecall(t *testing.T) {
	b := &factBackend{points: []qdrant.Point{testPoint("1", .9, "", false)}}
	s := newFactServer(t, b)
	cfg := registryTestConfig(t)
	s.ConfigureRegistration(cfg)
	mcpServer := server.NewMCPServer("isolated-memory", "1", server.WithToolCapabilities(true))
	s.RegisterTools(mcpServer)
	httpServer := servertest.NewTestStreamableHTTPServer(mcpServer)
	defer httpServer.Close()
	c, err := client.NewStreamableHttpClient(httpServer.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.Initialize(ctx, mcp.InitializeRequest{Params: mcp.InitializeParams{ProtocolVersion: mcp.LATEST_PROTOCOL_VERSION, ClientInfo: mcp.Implementation{Name: "synthetic-client", Version: "1"}}})
	if err != nil {
		t.Fatal(err)
	}
	tools, err := c.ListTools(ctx, mcp.ListToolsRequest{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range tools.Tools {
		if tool.Name == "ensure_project" {
			found = true
			if tool.Annotations.IdempotentHint == nil || !*tool.Annotations.IdempotentHint {
				t.Error("missing idempotency hint")
			}
		}
	}
	if !found {
		t.Fatal("registration not advertised")
	}
	request := toolRequest(registrationTestArgs("protocol-identity", "alpha"))
	request.Params.Name = "ensure_project"
	result, err := c.CallTool(ctx, request)
	if err != nil || result.IsError {
		t.Fatalf("protocol ensure %v %#v", err, result)
	}
	raw, _ := json.Marshal(result.StructuredContent)
	var registration contextcatalog.RegistrationResult
	if json.Unmarshal(raw, &registration) != nil || registration.Status != "created" {
		t.Fatalf("wire registration %s", raw)
	}
	before, _, err := contextcatalog.LoadActive(cfg.CatalogDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]interface{}{{"query": "synthetic", "namespace": "projects", "project_context_id": registration.ProjectID}, {"query": "synthetic", "namespace": "projects"}} {
		recall := toolRequest(args)
		recall.Params.Name = "recall_facts"
		result, err = c.CallTool(ctx, recall)
		if err != nil || result.IsError {
			t.Fatalf("protocol recall %v %#v", err, result)
		}
		raw, _ = json.Marshal(result.StructuredContent)
		var got RecallFactsResult
		if json.Unmarshal(raw, &got) != nil || got.Count != 1 {
			t.Fatalf("wire baseline %s", raw)
		}
	}
	after, _, err := contextcatalog.LoadActive(cfg.CatalogDir)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("recall mutated registry")
	}
}
