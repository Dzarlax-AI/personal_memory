package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/accessauth"
	"github.com/Dzarlax-AI/personal-memory/internal/aimaintenance"
	"github.com/Dzarlax-AI/personal-memory/internal/backup"
	"github.com/Dzarlax-AI/personal-memory/internal/config"
	"github.com/Dzarlax-AI/personal-memory/internal/contextcatalog"
	"github.com/Dzarlax-AI/personal-memory/internal/embeddings"
	"github.com/Dzarlax-AI/personal-memory/internal/memory"
	"github.com/Dzarlax-AI/personal-memory/internal/middleware"
	oauthauth "github.com/Dzarlax-AI/personal-memory/internal/oauth"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
	"github.com/Dzarlax-AI/personal-memory/internal/rag"
	"github.com/Dzarlax-AI/personal-memory/internal/readiness"
	"github.com/Dzarlax-AI/personal-memory/internal/todoist"
	"github.com/Dzarlax-AI/personal-memory/internal/viz"
	"github.com/go-chi/chi/v5"
	mcpmiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/mark3labs/mcp-go/server"
)

const (
	httpReadHeaderTimeout = 10 * time.Second
	httpReadTimeout       = 30 * time.Second
	httpIdleTimeout       = 60 * time.Second
	shutdownTimeout       = 15 * time.Second
	mcpRequestBodyLimit   = 4 << 20
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		slog.Error("invalid configuration", "error", err)
		os.Exit(1)
	}
	if cfg.AI.CatalogDir != "" {
		if _, err := contextcatalog.ReconcileOperations(cfg.AI.CatalogDir); err != nil {
			slog.Warn("optional catalog history unavailable; catalog publications remain blocked")
		}
	}

	slog.Info("starting personal-memory server",
		"port", cfg.Port,
		"todoist", cfg.EnableTodoist,
		"viz", cfg.EnableViz,
	)
	var accessVerifier accessauth.TokenVerifier
	if cfg.Access.EnableMCP || cfg.Access.EnableViz {
		accessVerifier, err = accessauth.NewVerifier(accessauth.Config{
			Issuer:        cfg.Access.Issuer,
			JWKSURL:       cfg.Access.JWKSURL,
			AllowedEmails: cfg.Access.AllowedEmails,
		})
		if err != nil {
			slog.Error("invalid Cloudflare Access configuration", "error", err)
			os.Exit(1)
		}
	}

	// Init dependency clients and the complete set of collections that share the
	// active embedding model.
	qc, qcChunks, qcFolders, embeddingCollections := newEmbeddingCollections(cfg)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	ec, ragEC, err := cfg.PrepareEmbeddings(ctx, qc, qcChunks, qcFolders)
	if err != nil {
		slog.Error("embedding identity verification failed", "error", err)
		os.Exit(1)
	}
	slog.Info("embedding identities verified", "collections", collectionNames(embeddingCollections))

	// Init memory server only after the persistent vector-space contract is
	// verified. A failed identity check starts no workers and opens no listener.
	cache := memory.NewCache(cfg.CacheTTL)
	memSrv := memory.NewServer(qc, ec, cache, cfg.MemoryUser, cfg.DedupThreshold, cfg.RelatedFactLow, cfg.MutationMatchThreshold)
	// The recall worker outlives the signal context so active HTTP requests can
	// finish recording recalls during graceful shutdown. It is stopped explicitly
	// after srv.Shutdown has drained handlers.
	memSrv.Start(context.Background())
	// Registry-only mode initializes no model adapters, keys, budget or AI workers.
	if err := memSrv.ConfigureAI(ctx, cfg.AI); err != nil {
		slog.Error("invalid optional AI configuration", "error", err)
		os.Exit(1)
	}
	var aiWorker *aimaintenance.Worker
	if cfg.AI.Maintenance.Enabled && memSrv.AIBudget() != nil {
		profile := cfg.AI.Profiles[cfg.AI.Maintenance.Profile]
		key, err := profile.ReadKey()
		if err != nil {
			slog.Error("invalid maintenance credentials", "error", err)
			os.Exit(1)
		}
		provider, err := aimaintenance.NewProvider(profile, key, nil)
		if err != nil {
			slog.Error("invalid maintenance provider", "error", err)
			os.Exit(1)
		}
		aiWorker, err = aimaintenance.NewWorker(cfg.AI, qc, provider, memSrv.AIBudget())
		if err != nil {
			slog.Warn("optional maintenance unavailable; baseline enabled")
			aiWorker = nil
		} else if err = aiWorker.Start(ctx); err != nil {
			slog.Warn("optional maintenance worker unavailable")
			aiWorker = nil
		}
	}

	// Create MCP server for memory.
	mcpMemory := server.NewMCPServer("personal-memory", "1.0.0",
		server.WithToolCapabilities(true),
	)
	memSrv.RegisterTools(mcpMemory)

	// Main router.
	r := chi.NewRouter()
	r.Use(mcpmiddleware.Logger)
	r.Use(mcpmiddleware.Recoverer)

	// Health check (no auth).
	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("ok"))
	})

	// Readiness probes dependencies; it is unauthenticated, cached, and
	// content-free. The shipped Traefik rule does not route it publicly.
	r.Get("/ready", newReadinessHandler(qc, ec).ServeHTTP)

	var verifier oauthauth.TokenVerifier
	if cfg.OAuth.Enabled {
		verifiers := make([]oauthauth.IssuerTokenVerifier, 0, 1+len(cfg.OAuth.AdditionalIssuers))
		jwksURL := cfg.OAuth.JWKSURL
		if jwksURL == "" {
			discovered, err := oauthauth.DiscoverJWKSURL(ctx, cfg.OAuth.Issuer)
			if err != nil {
				slog.Error("failed to discover OAuth JWKS URL", "error", err)
				os.Exit(1)
			}
			jwksURL = discovered
		}
		primaryVerifier, err := oauthauth.NewJWTVerifier(oauthauth.JWTVerifierConfig{
			Issuer:   cfg.OAuth.Issuer,
			Audience: cfg.OAuth.Audience,
			JWKSURL:  jwksURL,
			Scopes:   cfg.OAuth.Scopes,
		})
		if err != nil {
			slog.Error("failed to configure OAuth verifier", "error", err)
			os.Exit(1)
		}
		verifiers = append(verifiers, primaryVerifier)
		for _, issuer := range cfg.OAuth.AdditionalIssuers {
			additionalJWKSURL, err := oauthauth.DiscoverJWKSURL(ctx, issuer)
			if err != nil {
				slog.Error("failed to discover additional OAuth JWKS URL", "error", err)
				os.Exit(1)
			}
			additionalVerifier, err := oauthauth.NewJWTVerifier(oauthauth.JWTVerifierConfig{
				Issuer: issuer, Audience: cfg.OAuth.Audience, JWKSURL: additionalJWKSURL, Scopes: cfg.OAuth.Scopes,
			})
			if err != nil {
				slog.Error("failed to configure additional OAuth verifier", "error", err)
				os.Exit(1)
			}
			verifiers = append(verifiers, additionalVerifier)
		}
		verifier, err = oauthauth.NewAnyVerifier(verifiers...)
		if err != nil {
			slog.Error("failed to configure OAuth verifier set", "error", err)
			os.Exit(1)
		}
		metadata := oauthauth.NewProtectedResourceMetadata(oauthauth.MetadataConfig{
			Resource:              cfg.OAuth.Resource,
			AuthorizationServers:  cfg.OAuth.AuthorizationServers,
			Scopes:                cfg.OAuth.Scopes,
			ResourceDocumentation: cfg.OAuth.ResourceDocumentation,
		})
		r.Get("/.well-known/oauth-protected-resource", oauthauth.MetadataHandler(metadata))
		slog.Info("OAuth MCP auth enabled", "issuer_count", len(verifiers), "resource", cfg.OAuth.Resource)
	}

	// RAG MCP (optional).
	var ragSrv *rag.Server
	if cfg.EnableRAG {
		ragSrv = rag.NewServer(ctx, qcChunks, qcFolders, ragEC, cfg)
		if err := ragSrv.EnsureIndexes(ctx); err != nil {
			slog.Error("failed to init RAG indexes", "error", err)
			os.Exit(1)
		}
		ragSrv.RegisterTools(mcpMemory)
		ragSrv.StartAutoReindex(ctx)
		slog.Info("RAG enabled",
			"dir", cfg.RAGDocumentsDir,
			"reindex_interval", cfg.RAGReindexInterval)
	}

	// Native API key/OAuth clients and Access clients use separate route handlers.
	// The native transport retains its existing session behavior; the Access
	// transport is stateless and authenticates every request from its assertion.
	authRequired := memoryAuthRequired(cfg.APIKey, cfg.OAuth.Enabled, cfg.AllowInsecureAuth)
	nativeMemory := http.Handler(mcpEndpointHandler(newMCPTransport(mcpMemory, authRequired)))
	var nativeOperational http.Handler = memSrv.OperationalContextHandler()
	if authRequired {
		auth := middleware.Auth(middleware.AuthConfig{
			APIKey:        cfg.APIKey,
			OAuthEnabled:  cfg.OAuth.Enabled,
			OAuthResource: cfg.OAuth.Resource,
			OAuthScopes:   cfg.OAuth.Scopes,
			Verifier:      verifier,
		})
		nativeMemory = auth(nativeMemory)
		nativeOperational = auth(nativeOperational)
	}
	nativeMemory = middleware.RequestBodyLimit(mcpRequestBodyLimit)(nativeMemory)
	nativeOperational = middleware.RequestBodyLimit(mcpRequestBodyLimit)(nativeOperational)
	var accessMemory http.Handler = http.NotFoundHandler()
	if cfg.Access.EnableMCP {
		accessHTTP := newMCPTransport(mcpMemory, true, server.WithStateLess(true))
		accessMemory = middleware.RequestBodyLimit(mcpRequestBodyLimit)(accessauth.MCPAuth(accessVerifier, cfg.Access.MCPAudience, accessHTTP))
	}
	memoryRoutes := memoryRouteHandler(nativeMemory, nativeOperational, accessMemory, cfg.Access.EnableMCP)
	registerMemoryRoutes(r, memoryRoutes)

	// Todoist MCP is registered only when explicitly enabled. Config validation
	// requires its token and API key only behind that feature gate.
	if cfg.EnableTodoist {
		tc := todoist.NewClient(cfg.TodoistToken)
		todoistSrv := todoist.NewServer(tc)
		mcpTodoist := server.NewMCPServer("personal-todoist", "1.0.0",
			server.WithToolCapabilities(true),
		)
		todoistSrv.RegisterTools(mcpTodoist)

		todoistHTTP := newMCPTransport(mcpTodoist, true)
		r.Group(func(r chi.Router) {
			r.Use(middleware.APIKeyAuth(cfg.APIKey))
			r.Use(middleware.RequestBodyLimit(mcpRequestBodyLimit))
			r.Handle("/todoist", todoistHTTP)
			r.Handle("/todoist/", todoistHTTP)
		})

		slog.Info("todoist MCP enabled")
	}

	// Viz dashboard (optional). Cloudflare Access can add a browser-specific
	// signed assertion; the application always retains the proxy-secret factor.
	if cfg.EnableViz {
		vizHandler := viz.NewHandler(qc, cfg.VizSimilarityThreshold).WithFactMutator(memSrv.MutateFact)
		reviewOrigin := ""
		if cfg.MemoryDomain != "" {
			reviewOrigin = "https://mcp." + cfg.MemoryDomain
		}
		vizHandler = vizHandler.WithAIReview(cfg.AI, reviewOrigin)
		if cfg.EmbeddingProfiles != nil {
			vizHandler = vizHandler.WithDuplicateThreshold(cfg.VizSimilarityThreshold)
		}
		if cfg.EnableRAG {
			vizChunks := qdrant.NewClient(cfg.QdrantURL, cfg.RAGCollectionChunks)
			vizHandler = vizHandler.WithDocumentRAG(vizChunks, cfg.RAGDocumentsDir)
		}
		vizRoute := http.Handler(vizHandler.Router())
		if cfg.Access.EnableViz {
			vizRoute = accessauth.VizAuth(accessVerifier, cfg.Access.VizAudience, vizRoute)
		}
		if !(cfg.AllowInsecureAuth && cfg.VizProxySecret == "" && !cfg.Access.EnableViz) {
			vizRoute = middleware.ProxySecretAuth(cfg.VizProxySecret)(vizRoute)
		}
		r.Mount("/viz", vizRoute)
		slog.Info("viz dashboard enabled")
	}

	// Start backup loop.
	bl := backup.NewLoop(qc, cfg.BackupInterval, cfg.KeepSnapshots)
	var backgroundWG sync.WaitGroup
	backgroundWG.Add(1)
	go func() {
		defer backgroundWG.Done()
		bl.Run(ctx)
	}()

	// Start HTTP server.
	addr := fmt.Sprintf(":%s", cfg.Port)
	srv := &http.Server{
		Addr:              addr,
		Handler:           r,
		ReadHeaderTimeout: httpReadHeaderTimeout,
		ReadTimeout:       httpReadTimeout,
		IdleTimeout:       httpIdleTimeout,
	}

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		slog.Info("shutting down server")
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer shutdownCancel()
		if err := shutdownHTTPServer(shutdownCtx, srv); err != nil {
			slog.Error("graceful HTTP shutdown failed", "error", err)
			if closeErr := srv.Close(); closeErr != nil {
				slog.Error("forced HTTP close failed", "error", closeErr)
			}
		}
	}()

	slog.Info("listening", "addr", addr)
	serveErr := srv.ListenAndServe()
	if serveErr != nil && serveErr != http.ErrServerClosed {
		slog.Error("server error", "error", serveErr)
		cancel()
	}
	cancel()
	<-shutdownDone

	workCtx, workCancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer workCancel()
	if aiWorker != nil {
		aiWorker.Stop()
		if err := aiWorker.Wait(workCtx); err != nil {
			slog.Error("AI maintenance shutdown failed")
		}
	}
	if err := memSrv.Shutdown(workCtx); err != nil {
		slog.Error("memory background shutdown failed", "error", err)
	}
	if ragSrv != nil {
		if err := ragSrv.Wait(workCtx); err != nil {
			slog.Error("RAG background shutdown failed", "error", err)
		}
	}
	if err := waitGroup(workCtx, &backgroundWG); err != nil {
		slog.Error("backup background shutdown failed", "error", err)
	}
	if serveErr != nil && serveErr != http.ErrServerClosed {
		os.Exit(1)
	}
}

func registerMemoryRoutes(r chi.Router, handler http.Handler) {
	r.Handle("/memory", handler)
	r.Handle("/memory/", handler)
	r.Handle("/memory/*", handler)
}

func newReadinessHandler(qc *qdrant.Client, embedder embeddings.Embedder) *readiness.Handler {
	return readiness.NewHandler(
		readiness.Check{Name: "qdrant", Run: func(ctx context.Context) error {
			info, err := qc.CollectionInfo(ctx)
			if err == nil && !info.Exists {
				return errors.New("memory collection does not exist")
			}
			return err
		}},
		readiness.Check{Name: "embeddings", Run: func(ctx context.Context) error {
			prober, ok := embedder.(interface {
				Probe(context.Context) (bool, error)
			})
			if !ok {
				return readiness.ErrNotChecked
			}
			checked, err := prober.Probe(ctx)
			if err == nil && !checked {
				return readiness.ErrNotChecked
			}
			return err
		}},
	)
}

func memoryRouteHandler(native, operational, access http.Handler, accessEnabled bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if isMemoryAccessPath(path) {
			if path != "/memory/oauth" || r.URL.EscapedPath() != "/memory/oauth" || !accessEnabled {
				http.NotFound(w, r)
				return
			}
			access.ServeHTTP(w, r)
			return
		}
		if path == "/memory/operational" {
			if r.URL.EscapedPath() != path {
				http.NotFound(w, r)
				return
			}
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
				return
			}
			operational.ServeHTTP(w, r)
			return
		}
		if (path == "/memory" || path == "/memory/") && r.URL.EscapedPath() == path {
			native.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})
}

func isMemoryAccessPath(path string) bool {
	lower := strings.ToLower(path)
	const prefix = "/memory/oauth"
	if lower == prefix || strings.HasPrefix(lower, prefix+"/") {
		return true
	}
	if strings.HasPrefix(lower, "/memory/") {
		remainder := strings.TrimPrefix(lower, "/memory/")
		segment := strings.SplitN(remainder, "/", 2)[0]
		return strings.HasPrefix(segment, "oauth;")
	}
	return false
}

func newEmbeddingCollections(cfg *config.Config) (memoryClient, chunksClient, foldersClient *qdrant.Client, all []*qdrant.Client) {
	memoryClient = qdrant.NewClient(cfg.QdrantURL, cfg.MemoryCollectionName())
	all = []*qdrant.Client{memoryClient}
	if cfg.EnableRAG {
		chunksClient = qdrant.NewClient(cfg.QdrantURL, cfg.RAGCollectionChunks)
		foldersClient = qdrant.NewClient(cfg.QdrantURL, cfg.RAGCollectionFolders)
		all = append(all, chunksClient, foldersClient)
	}
	return memoryClient, chunksClient, foldersClient, all
}

func collectionNames(collections []*qdrant.Client) []string {
	names := make([]string, len(collections))
	for i, collection := range collections {
		names[i] = collection.CollectionName()
	}
	return names
}

func memoryAuthRequired(apiKey string, oauthEnabled, allowInsecure bool) bool {
	return apiKey != "" || oauthEnabled || !allowInsecure
}

// newMCPTransport serves both session-based MCP clients and the stateless
// 2026-07-28 protocol. mcp-go rejects loopback connections whose Host is not
// local, to stop DNS rebinding. That is kept for unauthenticated development
// servers. Authenticated routes do not need it, because a rebound browser page
// has no credential, and it would reject a tunnel or proxy on the same host.
func newMCPTransport(srv *server.MCPServer, authenticated bool, opts ...server.StreamableHTTPOption) *server.StreamableHTTPServer {
	opts = append(opts, server.WithDisableLocalhostProtection(authenticated))
	return server.NewStreamableHTTPServer(srv, opts...)
}

// mcpEndpointHandler answers authenticated HEAD probes without creating an MCP
// session. Some remote MCP clients use HEAD as a final connectivity check after
// OAuth and treat a handler-level 404 as a failed connection even when the MCP
// initialize and tools/list requests succeed.
func mcpEndpointHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func shutdownHTTPServer(ctx context.Context, srv *http.Server) error {
	return srv.Shutdown(ctx)
}

func waitGroup(ctx context.Context, wg *sync.WaitGroup) error {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
