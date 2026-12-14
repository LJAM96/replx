// Package config loads Replx Edge runtime configuration.
//
// Canonical env prefix is REPLX_EDGE_. The legacy REPLEX_ prefix is not
// accepted: it conflated product naming and hid misconfiguration.
package config

import (
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// Config is the minimal Alpha runtime configuration. Secrets, listener
// bindings, ingress mode and database settings require environment change
// and restart in Production 1.0; safe tunables are editable via admin API.
//
// The Cloudflare Tunnel token is deliberately absent: only the cloudflared
// sidecar needs it. Replx Edge never receives nor requires it.
type Config struct {
	ImageOwner        string
	Version           string
	PublicURL         string
	OriginInternalURL string
	IngressMode       string
	AdminPort         int
	// AdminBind is the legacy single admin address knob, kept for direct
	// (non-Docker) runs: it feeds AdminListen when REPLX_EDGE_ADMIN_LISTEN
	// is unset. New deployments should set the two explicit knobs below.
	AdminBind string
	// AdminListen is the in-container process listen address. Only
	// loopback or the unspecified address are permitted: unspecified is
	// safe solely inside the container network namespace, where Docker
	// publish controls exposure. Bare-metal runs must use loopback.
	AdminListen string
	// AdminPublishBind is the Docker host interface published to the
	// container port. Loopback, RFC 1918/ULA private space, Tailscale
	// CGNAT and link-local are permitted; never the wildcard.
	AdminPublishBind string
	// InDocker marks the container network namespace, where the
	// unspecified listen address is safe because Docker publish controls
	// exposure. Compose sets it; bare-metal runs must leave it false.
	InDocker             bool
	LogLevel             string
	SecretKey            string
	MediaFallbackEnabled bool
	MediaPublicURL       string
	MediaPort            int
	// Postgres connection. POSTGRES_HOST defaults to the Compose service
	// name; REPLX_EDGE_POSTGRES_URL overrides all components when set
	// (used by tests and non-Compose deployments).
	PostgresHost string
	PostgresPort int
	PostgresDB   string
	PostgresUser string
	PostgresPass string
	PostgresURL  string
	// PostgresSSLMode is the explicit libpq sslmode. Empty selects the
	// safe default: disable on the local deployment network, require
	// everywhere else. Accepted: disable, allow, prefer, require,
	// verify-ca, verify-full.
	PostgresSSLMode string
	// Valkey address as host:port. Cache is best-effort: Valkey down
	// degrades to PMS fall-through, never to failed readiness.
	ValkeyAddr string
	// PlexTVBase is the plex.tv API root (override for tests only).
	PlexTVBase string
	// SpikeRouting enables the P0 307 media spike. Default off: media
	// fails closed in tunnel mode until the matrix validates a client.
	SpikeRouting bool
	// ArtworkDir is the filesystem artwork cache. ArtworkMaxGB bounds it;
	// the janitor deletes oldest files first.
	ArtworkDir   string
	ArtworkMaxGB int
	// SharedArtworkEnabled allows rollback to authorized PMS passthrough.
	SharedArtworkEnabled bool
	// CacheMaxGB and DiagnosticsMaxGB bound filesystem/valkey budgets.
	// Enforced by janitors; zero disables enforcement for that class.
	CacheMaxGB       int
	DiagnosticsMaxGB int
	// Retention bounds for high-volume records (days). The janitor
	// enforces them daily; zero disables a class.
	TraceRetentionDays    int
	PlaybackRetentionDays int
	AuditRetentionDays    int
	// Marker enrichment (ADR 002). Default off. The POC fields below
	// hold one manually verified overlay for a single rating key;
	// provider-backed matching is a later, separately gated milestone.
	MarkersMode            string
	MarkersMaxBodyBytes    int
	MarkersPOCRatingKey    string
	MarkersPOCIntroStartMS int
	MarkersPOCIntroEndMS   int
	// MarkersPOCCreditsFinal mirrors the native final flag: set it only
	// when the verified credits run to the end of the file.
	MarkersPOCCreditsStartMS int
	MarkersPOCCreditsEndMS   int
	MarkersPOCCreditsFinal   bool
}

func getenv(key, def string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return def
}

// intEnv reads an integer env with a fallback default. Unparseable values
// fall back silently: retention bounds are safe tunables, not fail-fast
// startup checks.
func intEnv(key string, def int) int {
	v, ok := os.LookupEnv(key)
	if !ok {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

// Load reads configuration from the environment. TUNNEL_TOKEN may be
// supplied directly or via TUNNEL_TOKEN_FILE (Docker secret compatible).
func Load() (Config, error) {
	cfg := Config{
		ImageOwner:           getenv("REPLX_EDGE_IMAGE_OWNER", ""),
		Version:              getenv("REPLX_EDGE_VERSION", "dev"),
		PublicURL:            getenv("REPLX_EDGE_PUBLIC_URL", ""),
		OriginInternalURL:    getenv("REPLX_EDGE_ORIGIN_INTERNAL_URL", ""),
		IngressMode:          getenv("REPLX_EDGE_INGRESS_MODE", "cloudflare_tunnel"),
		AdminBind:            getenv("REPLX_EDGE_ADMIN_BIND", "127.0.0.1"),
		AdminListen:          getenv("REPLX_EDGE_ADMIN_LISTEN", ""),
		AdminPublishBind:     getenv("REPLX_EDGE_ADMIN_PUBLISH_BIND", "127.0.0.1"),
		InDocker:             strings.EqualFold(getenv("REPLX_EDGE_IN_DOCKER", "false"), "true"),
		LogLevel:             getenv("REPLX_EDGE_LOG_LEVEL", "info"),
		SecretKey:            getenv("REPLX_EDGE_SECRET_KEY", ""),
		MediaPublicURL:       getenv("REPLX_EDGE_MEDIA_PUBLIC_URL", ""),
		PostgresHost:         getenv("POSTGRES_HOST", "postgres"),
		PostgresDB:           getenv("POSTGRES_DB", "replx_edge"),
		PostgresUser:         getenv("POSTGRES_USER", "replx_edge"),
		PostgresPass:         getenv("POSTGRES_PASSWORD", ""),
		PostgresURL:          getenv("REPLX_EDGE_POSTGRES_URL", ""),
		PostgresSSLMode:      strings.ToLower(strings.TrimSpace(getenv("POSTGRES_SSLMODE", ""))),
		ValkeyAddr:           getenv("REPLX_EDGE_VALKEY_ADDR", getenv("VALKEY_ADDR", "valkey:6379")),
		PlexTVBase:           getenv("REPLX_EDGE_PLEXTV_URL", "https://plex.tv"),
		SpikeRouting:         strings.EqualFold(getenv("REPLX_EDGE_SPIKE_ROUTING", "false"), "true"),
		ArtworkDir:           getenv("REPLX_EDGE_ARTWORK_DIR", "/data/artwork"),
		SharedArtworkEnabled: strings.EqualFold(getenv("REPLX_EDGE_SHARED_ARTWORK_ENABLED", "true"), "true"),
	}
	artGB, err := strconv.Atoi(getenv("REPLX_EDGE_ARTWORK_MAX_GB", "100"))
	if err != nil || artGB <= 0 || artGB > 10000 {
		return Config{}, fmt.Errorf("invalid REPLX_EDGE_ARTWORK_MAX_GB")
	}
	cfg.ArtworkMaxGB = artGB
	cfg.CacheMaxGB = intEnv("REPLX_EDGE_CACHE_MAX_GB", 20)
	cfg.DiagnosticsMaxGB = intEnv("REPLX_EDGE_DIAGNOSTICS_MAX_GB", 10)
	if cfg.CacheMaxGB < 0 || cfg.DiagnosticsMaxGB < 0 {
		return Config{}, fmt.Errorf("cache/diagnostics budgets must not be negative")
	}
	cfg.MarkersMode = strings.ToLower(strings.TrimSpace(getenv("REPLX_EDGE_MARKERS_MODE", "off")))
	if cfg.MarkersMode == "" {
		cfg.MarkersMode = "off"
	}
	cfg.MarkersMaxBodyBytes = intEnv("REPLX_EDGE_MARKERS_MAX_BODY_BYTES", 8388608)
	cfg.MarkersPOCRatingKey = getenv("REPLX_EDGE_MARKERS_POC_RATING_KEY", "")
	cfg.MarkersPOCIntroStartMS = intEnv("REPLX_EDGE_MARKERS_POC_INTRO_START_MS", 0)
	cfg.MarkersPOCIntroEndMS = intEnv("REPLX_EDGE_MARKERS_POC_INTRO_END_MS", 0)
	cfg.MarkersPOCCreditsStartMS = intEnv("REPLX_EDGE_MARKERS_POC_CREDITS_START_MS", 0)
	cfg.MarkersPOCCreditsEndMS = intEnv("REPLX_EDGE_MARKERS_POC_CREDITS_END_MS", 0)
	cfg.MarkersPOCCreditsFinal = strings.EqualFold(getenv("REPLX_EDGE_MARKERS_POC_CREDITS_FINAL", "false"), "true")
	cfg.TraceRetentionDays = intEnv("REPLX_EDGE_TRACE_RETENTION_DAYS", 7)
	cfg.PlaybackRetentionDays = intEnv("REPLX_EDGE_PLAYBACK_RETENTION_DAYS", 30)
	cfg.AuditRetentionDays = intEnv("REPLX_EDGE_AUDIT_RETENTION_DAYS", 180)
	if cfg.TraceRetentionDays < 0 || cfg.PlaybackRetentionDays < 0 || cfg.AuditRetentionDays < 0 {
		return Config{}, fmt.Errorf("retention days must not be negative")
	}
	adminPort, err := strconv.Atoi(getenv("REPLX_EDGE_ADMIN_PORT", "8080"))
	if err != nil || adminPort <= 0 || adminPort > 65535 {
		return Config{}, fmt.Errorf("invalid REPLX_EDGE_ADMIN_PORT")
	}
	cfg.AdminPort = adminPort
	mediaPort, err := strconv.Atoi(getenv("REPLX_EDGE_MEDIA_PORT", "443"))
	if err != nil || mediaPort <= 0 || mediaPort > 65535 {
		return Config{}, fmt.Errorf("invalid REPLX_EDGE_MEDIA_PORT")
	}
	cfg.MediaPort = mediaPort
	pgPort, err := strconv.Atoi(getenv("POSTGRES_PORT", "5432"))
	if err != nil || pgPort <= 0 || pgPort > 65535 {
		return Config{}, fmt.Errorf("invalid POSTGRES_PORT")
	}
	cfg.PostgresPort = pgPort
	cfg.MediaFallbackEnabled = strings.EqualFold(getenv("REPLX_EDGE_MEDIA_FALLBACK_ENABLED", "false"), "true")

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// Validate enforces fail-fast startup checks. PMS reachability and owner
// auth are validated asynchronously after admin readiness (see runbook).
func (c Config) Validate() error {
	if err := checkSecretEntropy(c.SecretKey); err != nil {
		return err
	}
	if c.IngressMode != "cloudflare_tunnel" && c.IngressMode != "direct" {
		return fmt.Errorf("REPLX_EDGE_INGRESS_MODE must be cloudflare_tunnel or direct")
	}
	if c.PublicURL == "" {
		return fmt.Errorf("REPLX_EDGE_PUBLIC_URL is required")
	}
	if err := checkAdminListen(c.EffectiveAdminListen(), c.InDocker); err != nil {
		return err
	}
	if err := checkAdminPublishBind(c.AdminPublishBind); err != nil {
		return err
	}
	if c.MediaFallbackEnabled && c.MediaPublicURL == "" {
		return fmt.Errorf("REPLX_EDGE_MEDIA_PUBLIC_URL is required when media fallback is enabled")
	}
	switch c.PostgresSSLMode {
	case "", "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
	default:
		return fmt.Errorf("POSTGRES_SSLMODE must be disable, allow, prefer, require, verify-ca or verify-full")
	}
	// Empty mode and zero cap are the unset defaults (off / 8 MiB):
	// Load always fills them, struct literals may omit them.
	switch c.MarkersMode {
	case "", "off", "audit", "active":
	default:
		return fmt.Errorf("REPLX_EDGE_MARKERS_MODE must be off, audit or active")
	}
	if c.MarkersMaxBodyBytes < 0 || c.MarkersMaxBodyBytes > 8388608 {
		return fmt.Errorf("REPLX_EDGE_MARKERS_MAX_BODY_BYTES must be between 0 and 8388608")
	}
	return nil
}

// EffectiveAdminListen resolves the process listen address: the explicit
// REPLX_EDGE_ADMIN_LISTEN wins, otherwise the legacy ADMIN_BIND applies.
func (c Config) EffectiveAdminListen() string {
	if c.AdminListen != "" {
		return c.AdminListen
	}
	return c.AdminBind
}

// tailscaleRange is the Tailscale CGNAT overlay: not covered by
// netip.IsPrivate but an explicitly permitted private route for the admin
// panel (never the wildcard).
var tailscaleRange = netip.MustParsePrefix("100.64.0.0/10")

// checkAdminListen permits loopback and explicitly private interfaces
// (RFC 1918/ULA, Tailscale CGNAT, link-local): binding a specific local
// interface is an explicit operator choice. The wildcard is permitted
// solely inside the container network namespace, gated on an explicit
// opt-in the Compose file sets; anywhere else it fails closed.
func checkAdminListen(addr string, inDocker bool) error {
	ip, err := netip.ParseAddr(strings.TrimSpace(addr))
	if err != nil || ip.Zone() != "" {
		return fmt.Errorf("admin listen address %q must be a literal IP", addr)
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || tailscaleRange.Contains(ip) {
		return nil
	}
	if ip.IsUnspecified() {
		if inDocker {
			return nil
		}
		return fmt.Errorf("admin listen address must never be the wildcard outside Docker: bind loopback or an explicit private address")
	}
	return fmt.Errorf("admin listen address %q is not loopback or explicitly private (RFC 1918/ULA, Tailscale, link-local)", addr)
}

// checkAdminPublishBind permits only loopback, private, Tailscale CGNAT or
// link-local addresses for Docker host publication. Empty and wildcard
// values (which publish on every host interface) are rejected.
func checkAdminPublishBind(addr string) error {
	ip, err := netip.ParseAddr(strings.TrimSpace(addr))
	if err != nil || ip.Zone() != "" {
		return fmt.Errorf("admin publish bind %q must be a literal private IP (loopback, RFC 1918/ULA, Tailscale, or link-local)", addr)
	}
	if ip.IsUnspecified() {
		return fmt.Errorf("admin publish bind must never be the wildcard: use loopback or an explicit private address")
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || tailscaleRange.Contains(ip) {
		return nil
	}
	return fmt.Errorf("admin publish bind %q is not loopback, private, Tailscale or link-local", addr)
}

// checkSecretEntropy requires generated secret material: 32 or more
// random bytes represented as hex (64+ chars) or Base64 (44+ chars).
// Empirical entropy estimation of human-chosen strings is misleading —
// a complicated-looking deterministic phrase can pass while remaining
// guessable — so passphrases are rejected outright. Generate with:
// openssl rand -hex 32
func checkSecretEntropy(secret string) error {
	s := strings.TrimSpace(secret)
	if b, err := hex.DecodeString(s); err == nil && len(b) >= 32 {
		return nil
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) >= 32 {
			return nil
		}
	}
	return fmt.Errorf("REPLX_EDGE_SECRET_KEY must be 32+ random bytes as hex (openssl rand -hex 32) or Base64: human-chosen passphrases are rejected")
}

// DatabaseURL returns the Postgres connection URL, honouring an explicit
// REPLX_EDGE_POSTGRES_URL override. The password is URL-escaped. TLS is
// explicit: POSTGRES_SSLMODE wins when set; otherwise the local Compose
// network stays plaintext while any other host requires TLS. A silent
// plaintext default for externally hosted databases is a credential
// exposure footgun, so non-local hosts fail closed instead.
func (c Config) DatabaseURL() string {
	if c.PostgresURL != "" {
		return c.PostgresURL
	}
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(c.PostgresUser, c.PostgresPass),
		Host:   fmt.Sprintf("%s:%d", c.PostgresHost, c.PostgresPort),
		Path:   "/" + c.PostgresDB,
	}
	q := u.Query()
	q.Set("sslmode", c.effectiveSSLMode())
	u.RawQuery = q.Encode()
	return u.String()
}

// effectiveSSLMode resolves the libpq sslmode: explicit configuration
// first, then local-plaintext versus remote-required.
func (c Config) effectiveSSLMode() string {
	switch c.PostgresSSLMode {
	case "disable", "allow", "prefer", "require", "verify-ca", "verify-full":
		return c.PostgresSSLMode
	case "":
		host := strings.ToLower(strings.TrimSpace(c.PostgresHost))
		// Local deployment network (Compose service, loopback): the
		// previous default, preserved to avoid breaking Compose.
		if host == "" || host == "postgres" || host == "localhost" ||
			host == "127.0.0.1" || host == "::1" {
			return "disable"
		}
		// Anything else carries credentials over a network we do not
		// control: require TLS unless explicitly downgraded.
		return "require"
	default:
		return "require"
	}
}
