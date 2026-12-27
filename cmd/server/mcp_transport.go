package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// mcpTransport serves both session-based MCP clients and the stateless
// 2026-07-28 protocol over one mcp-go transport.
type mcpTransport struct {
	*server.StreamableHTTPServer
}

// newMCPTransport builds a transport. mcp-go rejects loopback connections whose
// Host is not local, to stop DNS rebinding. That is kept for unauthenticated
// development servers. Authenticated routes do not need it, because a rebound
// browser page has no credential, and it would reject a tunnel or proxy on the
// same host.
func newMCPTransport(srv *server.MCPServer, authenticated bool, opts ...server.StreamableHTTPOption) *mcpTransport {
	opts = append(opts, server.WithDisableLocalhostProtection(authenticated))
	return &mcpTransport{server.NewStreamableHTTPServer(srv, opts...)}
}

// ServeHTTP drops cancellations that carry no session. mcp-go finds the request
// to cancel by session and request ID, so without a session a cancellation would
// hit any other client's request with the same ID. Stateless 2026-07-28 clients
// cancel by closing the response stream, which still works. Older clients on the
// session-less Access route lose explicit cancellation: their calls run to the
// end, which is safer than cancelling someone else's.
func (t *mcpTransport) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost && r.Body != nil {
		body, err := io.ReadAll(r.Body)
		if err == nil && isSessionlessCancellation(r.Header, body) {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		replay := io.Reader(bytes.NewReader(body))
		if err != nil {
			replay = io.MultiReader(replay, failingReader{err})
		}
		r = r.Clone(r.Context())
		r.Body = io.NopCloser(replay)
	}
	t.StreamableHTTPServer.ServeHTTP(w, r)
}

func isSessionlessCancellation(header http.Header, body []byte) bool {
	var message struct {
		Method string `json:"method"`
		Params struct {
			Meta map[string]json.RawMessage `json:"_meta"`
		} `json:"params"`
	}
	// A type error in params still leaves the method decoded.
	_ = json.Unmarshal(body, &message)
	if message.Method != "notifications/cancelled" {
		return false
	}
	if header.Get(server.HeaderKeySessionID) == "" || mcp.IsModernProtocol(header.Get(mcp.HeaderProtocolVersion)) {
		return true
	}
	// The stateless protocol ignores a session header even when one is sent.
	// As in mcp-go, only a known older version in _meta means a session client.
	raw, declared := message.Params.Meta[mcp.MetaKeyProtocolVersion]
	if !declared {
		return false
	}
	var version string
	_ = json.Unmarshal(raw, &version)
	return !mcp.IsValidProtocolVersion(version) || mcp.IsModernProtocol(version)
}

type failingReader struct{ err error }

func (r failingReader) Read([]byte) (int, error) { return 0, r.err }

// shutdownHTTPServer drains ordinary requests. Long-lived MCP streams never end
// on their own, so they are closed repeatedly until the server has stopped; one
// pass could miss a stream that was just being opened.
func shutdownHTTPServer(ctx context.Context, srv *http.Server, transports ...*mcpTransport) error {
	done := make(chan error, 1)
	go func() { done <- srv.Shutdown(ctx) }()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		for _, transport := range transports {
			transport.CloseSessions(ctx)
		}
		select {
		case err := <-done:
			return err
		case <-ticker.C:
		}
	}
}
