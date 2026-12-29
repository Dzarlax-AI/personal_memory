package config

import (
	"fmt"
	"log/slog"
	"math"
	"net/mail"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Dzarlax-AI/personal-memory/internal/contextcatalog"
	"github.com/Dzarlax-AI/personal-memory/internal/embeddings"
	"github.com/Dzarlax-AI/personal-memory/internal/qdrant"
)

const (
	defaultEmbedModelID       = "intfloat/multilingual-e5-small"
	defaultEmbedModelRevision = "614241f622f53c4eeff9890bdc4f31cfecc418b3"
)

var immutableModelRevisionPattern = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)

type Config struct {
	Registration contextcatalog.Config

	// Server
	Port              string
	APIKey            string
	AllowInsecureAuth bool

	OAuth  OAuthConfig
	Access AccessConfig

	// Qdrant
	QdrantURL string

	// Embeddings
	EmbeddingProfiles              *EmbeddingProfiles
	MemoryCollection               string
	RAGSearchMode                  string
	RAGWordStemmer                 string
	RAGMergeShortChunks            bool
	EmbedURL                       string
	EmbedModelID                   string
	EmbedModelRevision             string
	EmbedInputProfile              embeddings.InputProfile
	AdoptExistingEmbeddingIdentity bool

	// Memory
	MemoryUser             string
	CacheTTL               time.Duration
	DedupThreshold         float64
	RelatedFactLow         float64
	relatedFactLowSource   string
	MutationMatchThreshold float64
	// VerifyAfterDays maps a namespace to the days after which its facts need
	// verification. Empty disables the feature.
	VerifyAfterDays map[string]int
	// VerifyPermanentAfterDays is the same for permanent facts.
	VerifyPermanentAfterDays map[string]int
	// TemporaryFactDays is how long a fact stored as temporary stays valid.
	TemporaryFactDays int

	// Backup
	BackupInterval time.Duration
	KeepSnapshots  int

	// Viz
	EnableViz              bool
	VizProxySecret         string
	VizSimilarityThreshold float64

	// Domain (for Traefik labels in docker-compose)
	MemoryDomain string

	// RAG
	EnableRAG            bool
	RAGDocumentsDir      string
	RAGChunkMaxBytes     int
	RAGFolderTopK        int
	RAGFolderThreshold   float64
	RAGCollectionChunks  string
	RAGCollectionFolders string
	RAGReindexInterval   time.Duration // 0 disables the in-server auto-rescan
}

// AccessConfig is an independent, default-off Cloudflare Access profile.
// Access MCP and Viz can share a trusted issuer, JWKS URL, and owner email list.
type AccessConfig struct {
	EnableMCP     bool
	EnableViz     bool
	Issuer        string
	JWKSURL       string
	MCPAudience   string
	VizAudience   string
	AllowedEmails []string
}

type OAuthConfig struct {
	Enabled               bool
	Issuer                string
	AdditionalIssuers     []string
	Resource              string
	Audience              string
	JWKSURL               string
	AuthorizationServers  []string
	Scopes                []string
	ResourceDocumentation string
}

func Load() (*Config, error) {
	cacheTTL, err := envDuration("CACHE_TTL", 60*time.Second)
	if err != nil {
		return nil, err
	}
	dedupThreshold, err := envFloat("DEDUP_THRESHOLD", 0.97)
	if err != nil {
		return nil, err
	}
	relatedFactLow, relatedFactLowSource, relatedFactLowWarning, err := loadRelatedFactLow()
	if relatedFactLowWarning != "" {
		slog.Warn(relatedFactLowWarning)
	}
	if err != nil {
		return nil, err
	}
	mutationThreshold, err := envFloat("MUTATION_MATCH_THRESHOLD", 0.90)
	if err != nil {
		return nil, err
	}
	verifyAfterDays, err := envNamespaceDays("VERIFY_AFTER_DAYS")
	if err != nil {
		return nil, err
	}
	verifyPermanentAfterDays, err := envNamespaceDays("VERIFY_PERMANENT_AFTER_DAYS")
	if err != nil {
		return nil, err
	}
	temporaryFactDays, err := envInt("TEMPORARY_FACT_DAYS", 90)
	if err != nil {
		return nil, err
	}
	if temporaryFactDays < 1 || temporaryFactDays > maxFactPeriodDays {
		return nil, fmt.Errorf("TEMPORARY_FACT_DAYS must be from 1 to %d", maxFactPeriodDays)
	}
	backupInterval, err := envDuration("BACKUP_INTERVAL_HOURS", 24*time.Hour)
	if err != nil {
		return nil, err
	}
	keepSnapshots, err := envInt("KEEP_SNAPSHOTS", 7)
	if err != nil {
		return nil, err
	}
	allowInsecureAuth, err := envBool("ALLOW_INSECURE_AUTH")
	if err != nil {
		return nil, err
	}
	enableViz, err := envBool("ENABLE_VIZ")
	if err != nil {
		return nil, err
	}
	access, err := loadAccessConfig()
	if err != nil {
		return nil, err
	}
	vizThreshold, err := envFloat("VIZ_SIMILARITY_THRESHOLD", 0.65)
	if err != nil {
		return nil, err
	}
	enableRAG, err := envBool("ENABLE_RAG")
	if err != nil {
		return nil, err
	}
	adoptExistingEmbeddingIdentity, err := envBool("ADOPT_EXISTING_EMBEDDING_IDENTITY")
	if err != nil {
		return nil, err
	}
	ragChunkMaxBytes, err := envInt("RAG_CHUNK_MAX_BYTES", 1500)
	if err != nil {
		return nil, err
	}
	ragFolderTopK, err := envInt("RAG_FOLDER_TOP_K", 3)
	if err != nil {
		return nil, err
	}
	ragFolderThreshold, err := envFloat("RAG_FOLDER_THRESHOLD", 0.50)
	if err != nil {
		return nil, err
	}
	ragReindexInterval, err := envDuration("RAG_REINDEX_INTERVAL_MINUTES", 0)
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		Port:              envOrDefault("MCP_PORT", "8000"),
		APIKey:            os.Getenv("API_KEY"),
		AllowInsecureAuth: allowInsecureAuth,
		Access:            access,

		QdrantURL:                      envOrDefault("QDRANT_URL", "http://memory-qdrant:6333"),
		EmbedURL:                       envOrDefault("EMBED_URL", "http://memory-embeddings:80"),
		EmbedModelID:                   envOrDefault("EMBED_MODEL", defaultEmbedModelID),
		EmbedModelRevision:             envOrDefault("EMBED_MODEL_REVISION", defaultEmbedModelRevision),
		EmbedInputProfile:              embeddings.InputProfile(envOrDefault("EMBED_INPUT_PROFILE", string(embeddings.LegacyRawV1))),
		AdoptExistingEmbeddingIdentity: adoptExistingEmbeddingIdentity,

		MemoryUser:             envOrDefault("MEMORY_USER", "claude"),
		CacheTTL:               cacheTTL,
		DedupThreshold:         dedupThreshold,
		RelatedFactLow:         relatedFactLow,
		relatedFactLowSource:   relatedFactLowSource,
		MutationMatchThreshold: mutationThreshold,
		VerifyAfterDays:        verifyAfterDays,

		VerifyPermanentAfterDays: verifyPermanentAfterDays,
		TemporaryFactDays:        temporaryFactDays,

		BackupInterval: backupInterval,
		KeepSnapshots:  keepSnapshots,

		EnableViz:              enableViz,
		VizProxySecret:         os.Getenv("VIZ_PROXY_SECRET"),
		VizSimilarityThreshold: vizThreshold,

		MemoryDomain: os.Getenv("MEMORY_DOMAIN"),

		EnableRAG:            enableRAG,
		RAGDocumentsDir:      envOrDefault("RAG_DOCUMENTS_DIR", "/root/documents/personal"),
		RAGChunkMaxBytes:     ragChunkMaxBytes,
		RAGFolderTopK:        ragFolderTopK,
		RAGFolderThreshold:   ragFolderThreshold,
		RAGCollectionChunks:  envOrDefault("RAG_COLLECTION_CHUNKS", "doc_chunks"),
		RAGCollectionFolders: envOrDefault("RAG_COLLECTION_FOLDERS", "doc_folders"),
		RAGReindexInterval:   ragReindexInterval,
	}
	if err := cfg.loadEmbeddingProfiles(); err != nil {
		return nil, err
	}
	cfg.Registration, err = contextcatalog.LoadConfig(os.Getenv("MEMORY_AI_CONFIG_FILE"))
	if err != nil {
		return nil, err
	}
	cfg.OAuth, err = loadOAuthConfig(cfg.MemoryDomain)
	if err != nil {
		return nil, err
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func loadAccessConfig() (AccessConfig, error) {
	enableMCP, err := envBool("ENABLE_ACCESS_MCP")
	if err != nil {
		return AccessConfig{}, err
	}
	enableViz, err := envBool("ENABLE_ACCESS_VIZ")
	if err != nil {
		return AccessConfig{}, err
	}
	allowedEmails, err := nonEmptyEnvCSV("ACCESS_ALLOWED_EMAILS")
	if err != nil {
		return AccessConfig{}, err
	}
	return AccessConfig{
		EnableMCP:     enableMCP,
		EnableViz:     enableViz,
		Issuer:        os.Getenv("ACCESS_ISSUER"),
		JWKSURL:       os.Getenv("ACCESS_JWKS_URL"),
		MCPAudience:   os.Getenv("ACCESS_MCP_AUDIENCE"),
		VizAudience:   os.Getenv("ACCESS_VIZ_AUDIENCE"),
		AllowedEmails: allowedEmails,
	}, nil
}

// LoadIndexer loads only the configuration used by the standalone document
// indexer. Server authentication and optional HTTP features are deliberately
// outside this contract, so a deployment can run the indexer without setting
// API_KEY, OAuth, or visualization variables.
func LoadIndexer() (*Config, error) {
	enableRAG, err := envBool("ENABLE_RAG")
	if err != nil {
		return nil, err
	}
	adoptExistingEmbeddingIdentity, err := envBool("ADOPT_EXISTING_EMBEDDING_IDENTITY")
	if err != nil {
		return nil, err
	}
	ragChunkMaxBytes, err := envInt("RAG_CHUNK_MAX_BYTES", 1500)
	if err != nil {
		return nil, err
	}
	ragFolderTopK, err := envInt("RAG_FOLDER_TOP_K", 3)
	if err != nil {
		return nil, err
	}
	ragFolderThreshold, err := envFloat("RAG_FOLDER_THRESHOLD", 0.50)
	if err != nil {
		return nil, err
	}
	ragReindexInterval, err := envDuration("RAG_REINDEX_INTERVAL_MINUTES", 0)
	if err != nil {
		return nil, err
	}

	cfg := &Config{
		QdrantURL:                      envOrDefault("QDRANT_URL", "http://memory-qdrant:6333"),
		EmbedURL:                       envOrDefault("EMBED_URL", "http://memory-embeddings:80"),
		EmbedModelID:                   envOrDefault("EMBED_MODEL", defaultEmbedModelID),
		EmbedModelRevision:             envOrDefault("EMBED_MODEL_REVISION", defaultEmbedModelRevision),
		EmbedInputProfile:              embeddings.InputProfile(envOrDefault("EMBED_INPUT_PROFILE", string(embeddings.LegacyRawV1))),
		AdoptExistingEmbeddingIdentity: adoptExistingEmbeddingIdentity,
		EnableRAG:                      enableRAG,
		RAGDocumentsDir:                envOrDefault("RAG_DOCUMENTS_DIR", "/root/documents/personal"),
		RAGChunkMaxBytes:               ragChunkMaxBytes,
		RAGFolderTopK:                  ragFolderTopK,
		RAGFolderThreshold:             ragFolderThreshold,
		RAGCollectionChunks:            envOrDefault("RAG_COLLECTION_CHUNKS", "doc_chunks"),
		RAGCollectionFolders:           envOrDefault("RAG_COLLECTION_FOLDERS", "doc_folders"),
		RAGReindexInterval:             ragReindexInterval,
	}
	if err := cfg.loadEmbeddingProfiles(); err != nil {
		return nil, err
	}
	if err := cfg.ValidateIndexer(); err != nil {
		return nil, err
	}
	return cfg, nil
}

func loadOAuthConfig(memoryDomain string) (OAuthConfig, error) {
	resource := os.Getenv("OAUTH_RESOURCE")
	if resource == "" && memoryDomain != "" {
		resource = "https://mcp." + memoryDomain
	}

	issuer := os.Getenv("OAUTH_ISSUER")
	additionalIssuers, err := nonEmptyEnvCSV("OAUTH_ADDITIONAL_ISSUERS")
	if err != nil {
		return OAuthConfig{}, err
	}
	authServers := envCSV("OAUTH_AUTHORIZATION_SERVERS")
	if issuer != "" {
		authServers = append(authServers, issuer)
	}
	authServers = append(authServers, additionalIssuers...)
	authServers = uniqueStrings(authServers)

	scopes := envCSV("OAUTH_SCOPES")
	if len(scopes) == 0 {
		scopes = []string{"memory:mcp"}
	}

	audience := os.Getenv("OAUTH_AUDIENCE")
	if audience == "" {
		audience = resource
	}

	enabled, err := envBool("OAUTH_ENABLED")
	if err != nil {
		return OAuthConfig{}, err
	}
	return OAuthConfig{
		Enabled:               enabled,
		Issuer:                issuer,
		AdditionalIssuers:     additionalIssuers,
		Resource:              resource,
		Audience:              audience,
		JWKSURL:               os.Getenv("OAUTH_JWKS_URL"),
		AuthorizationServers:  authServers,
		Scopes:                scopes,
		ResourceDocumentation: os.Getenv("OAUTH_RESOURCE_DOCUMENTATION"),
	}, nil
}

func (c *Config) Validate() error {
	port, err := strconv.ParseUint(c.Port, 10, 16)
	if err != nil || port == 0 {
		return fmt.Errorf("MCP_PORT must be an integer between 1 and 65535")
	}
	if err := c.validateIndexerSettings(false); err != nil {
		return err
	}
	if c.CacheTTL <= 0 {
		return fmt.Errorf("CACHE_TTL must be greater than zero")
	}
	if err := validateThreshold("DEDUP_THRESHOLD", c.DedupThreshold); err != nil {
		return err
	}
	relatedFactLowSource := c.relatedFactLowSource
	if relatedFactLowSource == "" {
		relatedFactLowSource = "RELATED_FACT_LOW"
	}
	if err := validateThreshold(relatedFactLowSource, c.RelatedFactLow); err != nil {
		return err
	}
	if c.RelatedFactLow >= c.DedupThreshold {
		return fmt.Errorf("%s must be less than DEDUP_THRESHOLD", relatedFactLowSource)
	}
	if err := validateThreshold("MUTATION_MATCH_THRESHOLD", c.MutationMatchThreshold); err != nil {
		return err
	}
	if err := validateThreshold("VIZ_SIMILARITY_THRESHOLD", c.VizSimilarityThreshold); err != nil {
		return err
	}
	if c.BackupInterval <= 0 {
		return fmt.Errorf("BACKUP_INTERVAL_HOURS must be greater than zero")
	}
	if c.KeepSnapshots < 1 {
		return fmt.Errorf("KEEP_SNAPSHOTS must be at least 1")
	}
	if c.APIKey == "" && !c.OAuth.Enabled && !c.AllowInsecureAuth {
		return fmt.Errorf("API_KEY is required when OAUTH_ENABLED=false (set ALLOW_INSECURE_AUTH=true only for isolated development)")
	}
	if c.EnableViz && c.VizProxySecret == "" && (!c.AllowInsecureAuth || c.Access.EnableViz) {
		return fmt.Errorf("VIZ_PROXY_SECRET is required when ENABLE_VIZ=true")
	}
	if err := c.Access.Validate(c.EnableViz); err != nil {
		return err
	}
	if c.OAuth.Enabled {
		if err := validateHTTPSURL("OAUTH_ISSUER", c.OAuth.Issuer); err != nil {
			return err
		}
		seenIssuers := map[string]bool{c.OAuth.Issuer: true}
		for _, issuer := range c.OAuth.AdditionalIssuers {
			if err := validateHTTPSURL("OAUTH_ADDITIONAL_ISSUERS", issuer); err != nil {
				return err
			}
			if seenIssuers[issuer] {
				return fmt.Errorf("OAUTH_ADDITIONAL_ISSUERS must not contain duplicate or primary issuer %q", issuer)
			}
			seenIssuers[issuer] = true
		}
		if err := validateHTTPURL("OAUTH_RESOURCE", c.OAuth.Resource); err != nil {
			return err
		}
		if strings.TrimSpace(c.OAuth.Audience) == "" {
			return fmt.Errorf("OAUTH_AUDIENCE is required when OAUTH_ENABLED=true")
		}
		if len(c.OAuth.AuthorizationServers) == 0 {
			return fmt.Errorf("OAUTH_AUTHORIZATION_SERVERS must contain at least one URL when OAUTH_ENABLED=true")
		}
		for _, server := range c.OAuth.AuthorizationServers {
			if err := validateHTTPURL("OAUTH_AUTHORIZATION_SERVERS", server); err != nil {
				return err
			}
		}
		if c.OAuth.JWKSURL != "" {
			if err := validateHTTPSURL("OAUTH_JWKS_URL", c.OAuth.JWKSURL); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c AccessConfig) Validate(vizEnabled bool) error {
	configured := c.Issuer != "" || c.JWKSURL != "" || c.MCPAudience != "" || c.VizAudience != "" || len(c.AllowedEmails) > 0
	if !c.EnableMCP && !c.EnableViz {
		if configured {
			return fmt.Errorf("ENABLE_ACCESS_MCP or ENABLE_ACCESS_VIZ is required when ACCESS_* settings are configured")
		}
		return nil
	}
	if c.EnableViz && !vizEnabled {
		return fmt.Errorf("ENABLE_VIZ=true is required when ENABLE_ACCESS_VIZ=true")
	}
	for name, value := range map[string]string{"ACCESS_ISSUER": c.Issuer, "ACCESS_JWKS_URL": c.JWKSURL} {
		if err := validateHTTPSURL(name, value); err != nil {
			return err
		}
	}
	issuerURL, _ := url.ParseRequestURI(c.Issuer)
	if issuerURL == nil || issuerURL.User != nil || issuerURL.Path != "" || issuerURL.RawQuery != "" || issuerURL.Fragment != "" {
		return fmt.Errorf("ACCESS_ISSUER must be an HTTPS origin")
	}
	if len(c.AllowedEmails) == 0 {
		return fmt.Errorf("ACCESS_ALLOWED_EMAILS is required when a Cloudflare Access profile is enabled")
	}
	seenEmails := make(map[string]struct{}, len(c.AllowedEmails))
	for _, email := range c.AllowedEmails {
		if !validAccessEmail(email) {
			return fmt.Errorf("ACCESS_ALLOWED_EMAILS must contain exact email addresses")
		}
		if _, exists := seenEmails[email]; exists {
			return fmt.Errorf("ACCESS_ALLOWED_EMAILS must not contain duplicates")
		}
		seenEmails[email] = struct{}{}
	}
	if c.EnableMCP {
		if err := validateAccessAudience("ACCESS_MCP_AUDIENCE", c.MCPAudience); err != nil {
			return err
		}
	} else if c.MCPAudience != "" {
		return fmt.Errorf("ACCESS_MCP_AUDIENCE requires ENABLE_ACCESS_MCP=true")
	}
	if c.EnableViz {
		if err := validateAccessAudience("ACCESS_VIZ_AUDIENCE", c.VizAudience); err != nil {
			return err
		}
	} else if c.VizAudience != "" {
		return fmt.Errorf("ACCESS_VIZ_AUDIENCE requires ENABLE_ACCESS_VIZ=true")
	}
	if c.EnableMCP && c.EnableViz && c.MCPAudience == c.VizAudience {
		return fmt.Errorf("ACCESS_MCP_AUDIENCE and ACCESS_VIZ_AUDIENCE must differ")
	}
	return nil
}

func validateAccessAudience(name, audience string) error {
	if audience == "" || strings.TrimSpace(audience) != audience || strings.ContainsAny(audience, ",\t\r\n") {
		return fmt.Errorf("%s must be one non-empty exact audience value", name)
	}
	return nil
}

func validAccessEmail(value string) bool {
	if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, ",\r\n") {
		return false
	}
	address, err := mail.ParseAddress(value)
	return err == nil && address.Address == value
}

// ValidateIndexer validates the complete standalone indexer contract.
func (c *Config) ValidateIndexer() error {
	return c.validateIndexerSettings(true)
}

func (c *Config) validateIndexerSettings(requireEnabled bool) error {
	if err := validateHTTPURL("QDRANT_URL", c.QdrantURL); err != nil {
		return err
	}
	// Fail at startup rather than on the first Qdrant request.
	if _, err := qdrant.APIKeyFromEnv(); err != nil {
		return err
	}
	if c.EmbeddingProfiles != nil {
		if err := c.validateEmbeddingBindings(requireEnabled); err != nil {
			return err
		}
	} else {
		for name, raw := range map[string]string{"QDRANT_URL": c.QdrantURL, "EMBED_URL": c.EmbedURL} {
			if err := validateHTTPURL(name, raw); err != nil {
				return err
			}
		}
		if strings.TrimSpace(c.EmbedModelID) == "" {
			return fmt.Errorf("EMBED_MODEL cannot be empty")
		}
		if !immutableModelRevisionPattern.MatchString(c.EmbedModelRevision) {
			return fmt.Errorf("EMBED_MODEL_REVISION must be an immutable 40-character hexadecimal commit")
		}
		c.EmbedInputProfile = embeddings.NormalizeInputProfile(c.EmbedInputProfile)
		if err := embeddings.ValidateInputProfile(c.EmbedInputProfile, c.EmbedModelID); err != nil {
			return fmt.Errorf("EMBED_INPUT_PROFILE: %w", err)
		}
		if c.EmbedInputProfile != embeddings.LegacyRawV1 {
			return fmt.Errorf(
				"EMBED_INPUT_PROFILE: production runtime supports only %q until purpose-aware embedding is wired through every memory and RAG path",
				embeddings.LegacyRawV1,
			)
		}
	}
	if requireEnabled && !c.EnableRAG {
		return fmt.Errorf("ENABLE_RAG must be true for the standalone indexer")
	}
	if strings.TrimSpace(c.RAGDocumentsDir) == "" {
		return fmt.Errorf("RAG_DOCUMENTS_DIR cannot be empty")
	}
	if strings.TrimSpace(c.RAGCollectionChunks) == "" {
		return fmt.Errorf("RAG_COLLECTION_CHUNKS cannot be empty")
	}
	if strings.TrimSpace(c.RAGCollectionFolders) == "" {
		return fmt.Errorf("RAG_COLLECTION_FOLDERS cannot be empty")
	}
	if c.RAGChunkMaxBytes < 1 || c.RAGChunkMaxBytes > 1024*1024 {
		return fmt.Errorf("RAG_CHUNK_MAX_BYTES must be between 1 and 1048576")
	}
	if c.RAGFolderTopK < 1 {
		return fmt.Errorf("RAG_FOLDER_TOP_K must be at least 1")
	}
	if err := validateThreshold("RAG_FOLDER_THRESHOLD", c.RAGFolderThreshold); err != nil {
		return err
	}
	if c.RAGReindexInterval < 0 {
		return fmt.Errorf("RAG_REINDEX_INTERVAL_MINUTES cannot be negative")
	}
	return nil
}

func validateHTTPURL(name, raw string) error {
	u, err := url.ParseRequestURI(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%s must be a valid HTTP(S) URL", name)
	}
	return nil
}

func validateHTTPSURL(name, raw string) error {
	u, err := url.ParseRequestURI(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("%s must be a valid HTTPS URL", name)
	}
	return nil
}

func validateThreshold(name string, value float64) error {
	if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 || value > 1 {
		return fmt.Errorf("%s must be greater than 0 and at most 1", name)
	}
	return nil
}

func envOrDefault(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envBool(key string) (bool, error) {
	v := os.Getenv(key)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, fmt.Errorf("%s must be a boolean: %w", key, err)
	}
	return b, nil
}

func envCSV(key string) []string {
	v := os.Getenv(key)
	if v == "" {
		return nil
	}
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func nonEmptyEnvCSV(key string) ([]string, error) {
	raw := os.Getenv(key)
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		value := strings.TrimSpace(part)
		if value == "" {
			return nil, fmt.Errorf("%s must not contain empty values", key)
		}
		out = append(out, value)
	}
	return out, nil
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

func envFloat(key string, def float64) (float64, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("%s must be a number: %w", key, err)
	}
	return f, nil
}

func loadRelatedFactLow() (value float64, source, warning string, err error) {
	relatedRaw, relatedSet := os.LookupEnv("RELATED_FACT_LOW")
	legacyRaw, legacySet := os.LookupEnv("CONTRADICTION_LOW")

	if relatedSet {
		if legacySet {
			warning = "CONTRADICTION_LOW is deprecated and ignored because RELATED_FACT_LOW is set"
		}
		value, err = strconv.ParseFloat(relatedRaw, 64)
		if err != nil {
			return 0, "RELATED_FACT_LOW", warning, fmt.Errorf("RELATED_FACT_LOW must be a number: %w", err)
		}
		return value, "RELATED_FACT_LOW", warning, nil
	}
	if legacySet {
		warning = "CONTRADICTION_LOW is deprecated; use RELATED_FACT_LOW"
		value, err = strconv.ParseFloat(legacyRaw, 64)
		if err != nil {
			return 0, "CONTRADICTION_LOW", warning, fmt.Errorf("CONTRADICTION_LOW must be a number: %w", err)
		}
		return value, "CONTRADICTION_LOW", warning, nil
	}
	return 0.60, "RELATED_FACT_LOW", "", nil
}

const maxFactPeriodDays = 3650

// envNamespaceDays reads "namespace=days" pairs separated by commas.
func envNamespaceDays(key string) (map[string]int, error) {
	value := os.Getenv(key)
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	result := make(map[string]int)
	for _, pair := range strings.Split(value, ",") {
		// The last "=" separates the days, because a namespace may contain one.
		separator := strings.LastIndex(pair, "=")
		if separator < 0 {
			return nil, fmt.Errorf("%s must list namespace=days pairs separated by commas", key)
		}
		namespace := strings.TrimSpace(pair[:separator])
		days, err := strconv.Atoi(strings.TrimSpace(pair[separator+1:]))
		if namespace == "" || err != nil || days < 1 || days > maxFactPeriodDays {
			return nil, fmt.Errorf("%s needs a namespace and a whole number of days from 1 to %d in every pair", key, maxFactPeriodDays)
		}
		if _, duplicate := result[namespace]; duplicate {
			return nil, fmt.Errorf("%s lists namespace %q more than once", key, namespace)
		}
		result[namespace] = days
	}
	return result, nil
}

func envInt(key string, def int) (int, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	i, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", key, err)
	}
	return i, nil
}

func envDuration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	if key == "BACKUP_INTERVAL_HOURS" {
		h, err := strconv.Atoi(v)
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer: %w", key, err)
		}
		return time.Duration(h) * time.Hour, nil
	}
	if key == "RAG_REINDEX_INTERVAL_MINUTES" {
		m, err := strconv.Atoi(v)
		if err != nil {
			return 0, fmt.Errorf("%s must be an integer: %w", key, err)
		}
		return time.Duration(m) * time.Minute, nil
	}
	s, err := strconv.Atoi(v)
	if err != nil {
		return 0, fmt.Errorf("%s must be an integer: %w", key, err)
	}
	return time.Duration(s) * time.Second, nil
}
