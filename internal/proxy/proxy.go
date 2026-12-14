// Package proxy is the Alpha transparent Plex reverse proxy.
//
// Non-media routes stream through untouched. Bulk media routes fail closed
// with MEDIA_ROUTE_UNAVAILABLE in cloudflare_tunnel ingress mode unless a
// SpikeResolver is configured (P0 spike): resolution upgrades the response
// to an ADR 001 307 redirect, resolution failure still fails closed. Replx
// Edge never silently streams video through the Cloudflare control hostname.
package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LJAM96/replx/internal/artwork"
	"github.com/LJAM96/replx/internal/cache"
	"github.com/LJAM96/replx/internal/capture"
	"github.com/LJAM96/replx/internal/database"
	"github.com/LJAM96/replx/internal/gateway"
	"github.com/LJAM96/replx/internal/identity"
	"github.com/LJAM96/replx/internal/logging"
	"github.com/LJAM96/replx/internal/markers"
	"github.com/LJAM96/replx/internal/metrics"
	"github.com/LJAM96/replx/internal/origin"
	"github.com/LJAM96/replx/internal/playback"
	"github.com/LJAM96/replx/internal/policy"
	"github.com/LJAM96/replx/internal/requestid"
	"github.com/LJAM96/replx/internal/routing"
	"github.com/LJAM96/replx/internal/spike"
	"github.com/LJAM96/replx/internal/trace"
	"github.com/LJAM96/replx/internal/warmer"
)

// RequestIDHeader is returned on every control response. Plex clients
// ignore it; operators use it to join logs and traces.
const RequestIDHeader = "X-Replx-Edge-Request-ID"

// CacheHeader reports the user-scoped browse cache outcome on control
// responses: hit, miss or bypass. Media redirects never carry it.
const CacheHeader = "X-Replx-Edge-Cache"

// MediaRouteUnavailable is the stable diagnostic reason for fail-closed media.
const MediaRouteUnavailable = "MEDIA_ROUTE_UNAVAILABLE"

// hopByHop headers are stripped in both directions per the security model.
// WebSocket Upgrade is denied in Alpha: no route intentionally supports it.
var hopByHop = map[string]bool{
	"Connection":          true,
	"Proxy-Connection":    true,
	"Keep-Alive":          true,
	"Te":                  true,
	"Trailer":             true,
	"Transfer-Encoding":   true,
	"Upgrade":             true,
	"Proxy-Authenticate":  true,
	"Proxy-Authorization": true,
}

// SpikeResolver maps a media request to an ADR 001 redirect target.
// Nil disables spike routing and keeps fail-closed behaviour.
type SpikeResolver interface {
	Resolve(r *http.Request, ctx spike.ResolveContext) (location string, ok bool)
}

// MarkerEnricher overlays synthetic intro/credits markers onto one
// authorised single-item metadata response (ADR 002 POC). Nil disables
// enrichment entirely, including for warm cache entries. Bodies handed
// to Transform are already capped by the proxy; implementations fail
// safe by returning the input unchanged.
type MarkerEnricher interface {
	Transform(ctx context.Context, ratingKey, contentType string, body []byte) markers.Result
}

// PlaybackEngine enforces policy at negotiation and session boundaries.
// Nil preserves transparent proxy behaviour.
type PlaybackEngine interface {
	// HandleDecision intercepts one universal negotiation request. It
	// returns (handled, deny): handled means the response is written;
	// deny non-nil means refuse with the coded 403; (false, nil) means
	// transparent proxy (engine disabled path only).
	HandleDecision(w http.ResponseWriter, r *http.Request, id, fingerprint, sessionID, identityID, clientUUID string) (bool, *playback.Deny)
	// EndSession closes playback sessions on stop verbs. Best-effort:
	// it must never break the proxied control flow.
	EndSession(r *http.Request)
}

// Options configures the proxy handler.
type Options struct {
	// OriginBase is the server-to-server PMS URL, e.g. https://origin:32400.
	OriginBase string
	// IngressMode is cloudflare_tunnel or direct.
	IngressMode string
	Logger      *logging.Logger
	// Secret keys user fingerprinting and playback trace IDs
	// (HMAC-SHA256). Empty disables both; raw tokens are never logged.
	Secret string
	// Metrics receives per-request observations. Nil disables.
	Metrics *metrics.Registry
	// Capture arms targeted protocol capture. Nil disables.
	Capture *capture.Store
	// Cache is the user-scoped browse response store (Zeta). Nil
	// disables caching: every control response falls through to origin.
	Cache cache.Store
	// Warmer tracks freshly stored entries for background refresh. Nil
	// disables tracking; caching still works, entries just expire cold.
	Warmer *warmer.Warmer
	// Playback, when non-nil, intercepts universal negotiation for policy
	// enforcement and closes sessions on stop verbs.
	Playback PlaybackEngine
	// Artwork is the shared filesystem transcode cache (Eta). Nil
	// disables it; artwork falls through to origin uncached.
	Artwork *artwork.Store
	// Identity resolves fingerprints to Plex identities for account
	// scoping and policy levels. Nil keeps token-fingerprint scoping.
	Identity *identity.Resolver
	// Client overrides the origin HTTP client (tests). Nil uses a default
	// client with a 30s response-header timeout.
	Client *http.Client
	// Spike, when non-nil, upgrades fail-closed media to 307 redirects
	// where it resolves. Resolution failures still fail closed.
	Spike SpikeResolver
	// PartPolicy enforces the playback part/manifest boundary. It runs
	// before transport selection in every ingress mode: tunnel mode
	// consults it inside the spike resolver, and direct mode consults it
	// here so a negotiation-skipping client cannot pull a prohibited part
	// through Replx itself. Nil preserves transparent proxy behaviour.
	PartPolicy func(r *http.Request, partID, sessionID string) (substituteKey string, deny bool, reason string)
	// MediaFallbackURL is the optional DNS-only media gateway base URL
	// (e.g. https://media.example.com). When set and spike resolution
	// fails in tunnel mode, media 307-redirects there instead of 403.
	// Empty disables the fallback: requests fail with MEDIA_ROUTE_UNAVAILABLE.
	MediaFallbackURL string
	// SearchDB enables local title search (/hubs/search) with PMS fallback.
	// Nil disables local search: requests fall through to origin.
	SearchDB    database.DBTX
	Generations cache.GenerationStore
	Grants      *identity.ResourceGrants
	// Markers, when non-nil, enables the ADR 002 overlay on eligible
	// metadata responses. The cache always stores raw origin bytes;
	// enrichment is applied on delivery in both paths.
	Markers MarkerEnricher
	// MarkersMaxBodyBytes caps decoded candidate bodies for the
	// marker path (default markers.DefaultMaxBodyBytes). Oversize
	// bodies stream through untouched.
	MarkersMaxBodyBytes int
}

// Handler proxies Plex requests to the origin PMS.
type Handler struct {
	origin        *url.URL
	mode          string
	spike         SpikeResolver
	log           *logging.Logger
	secret        string
	metrics       *metrics.Registry
	capture       *capture.Store
	cache         cache.Store
	warmer        *warmer.Warmer
	playback      PlaybackEngine
	artwork       *artwork.Store
	identity      *identity.Resolver
	client        *http.Client
	mediaFallback *url.URL
	searchDB      database.DBTX
	// partPolicy is the playback boundary hook; see Options.PartPolicy.
	partPolicy func(r *http.Request, partID, sessionID string) (string, bool, string)
	// gens implements namespace cache invalidation; see cache.Generations.
	gens           cache.GenerationStore
	grants         *identity.ResourceGrants
	markers        MarkerEnricher
	markersMaxBody int
	cacheBroken    atomic.Bool
	// flightMu guards in-flight cacheable origin fetches for stampede
	// control: one request refreshes an expired object while concurrent
	// requests for the same key wait bounded for the cache to populate.
	flightMu sync.Mutex
	flight   map[string]struct{}
}

// New validates options and returns a Handler.
func New(opts Options) (*Handler, error) {
	if opts.OriginBase == "" {
		return nil, fmt.Errorf("proxy: origin base is required")
	}
	base, err := url.Parse(opts.OriginBase)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, fmt.Errorf("proxy: invalid origin base")
	}
	if base.Scheme != "http" && base.Scheme != "https" {
		return nil, fmt.Errorf("proxy: origin base must be http or https")
	}
	if opts.IngressMode != "cloudflare_tunnel" && opts.IngressMode != "direct" {
		return nil, fmt.Errorf("proxy: ingress mode must be cloudflare_tunnel or direct")
	}
	client := opts.Client
	if client == nil {
		// Transparent by design: origin 3xx responses pass through to
		// the Plex client untouched instead of being followed (and
		// re-credentialed) by Replx. See internal/origin.
		client = origin.TransparentClient(60 * time.Second)
	}
	var fallback *url.URL
	if opts.MediaFallbackURL != "" {
		fb, err := url.Parse(opts.MediaFallbackURL)
		if err != nil || fb.Scheme == "" || fb.Host == "" {
			return nil, fmt.Errorf("proxy: invalid media fallback URL")
		}
		if fb.Scheme != "https" {
			return nil, fmt.Errorf("proxy: media fallback URL must be https")
		}
		fallback = fb
	}
	gens := opts.Generations
	if gens == nil {
		gens = cache.NewMemoryGenerationStore()
	}
	grants := opts.Grants
	if grants == nil {
		grants = identity.NewResourceGrants()
	}
	markersMaxBody := opts.MarkersMaxBodyBytes
	if opts.Markers != nil && (markersMaxBody <= 0 || markersMaxBody > markers.DefaultMaxBodyBytes) {
		markersMaxBody = markers.DefaultMaxBodyBytes
	}
	return &Handler{origin: base, mode: opts.IngressMode, log: opts.Logger, secret: opts.Secret,
		metrics: opts.Metrics, capture: opts.Capture, cache: opts.Cache, warmer: opts.Warmer,
		playback: opts.Playback, artwork: opts.Artwork, identity: opts.Identity,
		client: client, spike: opts.Spike, mediaFallback: fallback, searchDB: opts.SearchDB,
		partPolicy: opts.PartPolicy, gens: gens, grants: grants,
		markers: opts.Markers, markersMaxBody: markersMaxBody}, nil
}

// obs is the per-request Beta observability identity: fingerprinted user,
// resolved identity scope, client, session/rating correlation and capture
// match. Raw tokens are never stored here.
type obs struct {
	fingerprint string
	scope       string
	identityID  string
	clientUUID  string
	// fresh authorizes long lived locally served responses (artwork):
	// the credential was proven within the validity window. invalid
	// marks definitively rejected credentials: bypass all local serving.
	fresh     bool
	invalid   bool
	client    trace.Client
	session   string
	ratingKey string
	playback  string
	captured  bool
	// Cache lookup outcome for control routes: key/ttl when the route is
	// cacheable and the request carries a user fingerprint, plus the
	// served state (hit, miss or bypass) for logs and headers.
	cacheKey   string
	cacheTTL   time.Duration
	cacheable  bool
	cacheState string
	scopeGen   uint64
	globalGen  uint64
}

func (h *Handler) observe(r *http.Request) obs {
	o := obs{
		client:     trace.ExtractClient(r),
		session:    trace.ExtractSession(r),
		ratingKey:  trace.ExtractRatingKey(r),
		cacheState: "bypass",
	}
	token := trace.ExtractToken(r)
	if token != "" {
		o.fingerprint = trace.Fingerprint(h.secret, token)
		o.scope = "tok:" + o.fingerprint
		if h.identity != nil {
			res := h.identity.Resolve(r.Context(), o.fingerprint, token, identity.FromTrace(o.client))
			if res.IdentityID != "" {
				o.scope = cache.UserScope(res.IdentityID)
			} else if res.Scope != "" {
				o.scope = res.Scope
			}
			o.identityID, o.clientUUID = res.IdentityID, res.ClientID
			o.fresh, o.invalid = res.Fresh, res.Invalid
			if res.Invalid {
				h.grants.Revoke(o.fingerprint)
				if h.warmer != nil {
					h.warmer.ForgetScope(o.scope)
				}
			}
		}
	}
	if trace.IsPlaybackRoute(r.URL.Path) {
		o.playback = trace.PlaybackTraceID(h.secret, o.fingerprint, o.client.ID, o.session, o.ratingKey)
	}
	if h.capture != nil && h.capture.Match(r) {
		o.captured = true
	}
	// User-scoped browse cache: anonymous requests and non-cacheable
	// routes stay bypass so no response is ever shared across users.
	// Resolved accounts share one scope across all their devices. The
	// fingerprint gate (secret+token required) keeps a missing secret
	// from collapsing everyone into one bucket.
	if h.cache != nil && o.fingerprint != "" && o.scope != "" && !o.invalid {
		if ttl, ok := cache.RequestCacheable(r); ok {
			o.cacheable = true
			o.cacheTTL = ttl
			if !h.refreshCacheGeneration(r, &o) || h.cacheBroken.Load() {
				o.cacheable = false
			}
		}
	}
	return o
}

func (h *Handler) refreshCacheGeneration(r *http.Request, o *obs) bool {
	class := cache.ClassOf(r.URL.Path)
	var err error
	o.scopeGen, o.globalGen, err = h.gens.Get(r.Context(), o.scope, class)
	if err != nil {
		return false
	}
	o.cacheKey = cache.RequestKeyGen(o.scope, class, r, o.scopeGen, o.globalGen)
	return true
}

func (h *Handler) currentCacheGeneration(r *http.Request, o obs) bool {
	sg, gg, err := h.gens.Get(r.Context(), o.scope, cache.ClassOf(r.URL.Path))
	return err == nil && sg == o.scopeGen && gg == o.globalGen
}

// A PMS rejection supersedes earlier successful resource proofs, even while
// the identity resolver still considers this credential fresh.
func (h *Handler) revokeRejectedAuthorization(o obs, status int) {
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return
	}
	h.grants.Revoke(o.fingerprint)
	if h.warmer != nil {
		h.warmer.ForgetScope(o.scope)
	}
}

// serveCache attempts a cached control response. It reports whether it
// wrote the response. Misses flip the obs state to miss for logging,
// headers and metrics; store errors read as misses (best-effort cache).
func (h *Handler) serveCache(w http.ResponseWriter, r *http.Request, id string, o *obs, start time.Time) bool {
	if !o.cacheable || o.invalid {
		// Definitively rejected credentials never read local state:
		// PMS answers live (usually 401) instead.
		return false
	}
	// A request may have waited for another fill while a watch write was
	// acknowledged. Recompute before lookup and reject a retired read.
	if h.cacheBroken.Load() || !h.grants.Authorized(o.fingerprint, o.cacheKey) {
		o.cacheState = "miss"
		if h.metrics != nil {
			h.metrics.IncCacheMiss()
		}
		return false
	}
	entry, ok, err := h.cache.Get(r.Context(), o.cacheKey)
	if err != nil || !ok || h.cacheBroken.Load() || !h.currentCacheGeneration(r, *o) {
		o.cacheState = "miss"
		if h.metrics != nil {
			h.metrics.IncCacheMiss()
		}
		return false
	}
	o.cacheState = "hit"
	if h.metrics != nil {
		h.metrics.IncCacheHit()
		h.metrics.ObserveHTTP("control", entry.Status, time.Since(start))
	}
	// Marker overlay applies on delivery after grant and generation
	// checks. The stored entry stays raw; OFF (no enricher) bypasses
	// even a warm entry.
	displayBody := entry.Body
	markerOutcome := ""
	changed := false
	if ratingKey, ok := h.markerEligible(r); ok && entry.Status == http.StatusOK {
		if len(entry.Body) > h.markersMaxBody {
			markerOutcome = markers.OutcomeBypassOversize
			if h.metrics != nil {
				h.metrics.IncMarkerOutcome(markerOutcome)
			}
		} else {
			res := h.applyMarkers(r.Context(), ratingKey, entry.ContentType, entry.Body)
			markerOutcome = res.Outcome
			if res.Changed {
				displayBody = res.Body
				changed = true
			}
		}
	}
	w.Header().Set(RequestIDHeader, id)
	w.Header().Set(CacheHeader, "hit")
	// Cloudflare edge cache stays disabled for Plex API routes in 1.0:
	// Replx Edge owns cache correctness (user-scoped TTLs above).
	w.Header().Set("CDN-Cache-Control", "no-store")
	w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	if entry.ContentType != "" {
		w.Header().Set("Content-Type", entry.ContentType)
	}
	for k, v := range entry.Headers {
		w.Header().Set(k, v)
	}
	if changed {
		fixEnrichedHeaders(w.Header(), len(displayBody))
	}
	w.WriteHeader(entry.Status)
	_, _ = w.Write(displayBody)
	fields := map[string]any{"bodyBytes": len(displayBody)}
	if markerOutcome != "" {
		fields["markers"] = markerOutcome
	}
	h.emit(r, id, *o, "control", entry.Status, start, fields)
	return true
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.warmer != nil {
		releaseForeground := h.warmer.Foreground()
		if releaseForeground != nil {
			defer releaseForeground()
		}
	}
	start := time.Now()
	id := requestid.New()
	w.Header().Set(RequestIDHeader, id)
	o := h.observe(r)
	if o.playback != "" {
		w.Header().Set(trace.PlaybackTraceHeader, o.playback)
	}

	// A request target carrying its own authority (absolute URL or
	// scheme-relative //host/...) must never become an origin fetch or a
	// redirect target. Reject before classification.
	if r.URL.Host != "" || strings.HasPrefix(r.URL.Path, "//") {
		h.writeInvalidPath(w, r, id, o, start)
		return
	}

	routeClass := "control"
	action := gateway.Classify(r.URL.Path)
	switch action {
	case gateway.ActionMediaRedirect:
		routeClass = "media"
	case gateway.ActionDenySessions:
		h.writeSessionsDeny(w, r, id, o, start)
		return
	case gateway.ActionPlayQueueObserve:
		// Observe for correlation; enforcement stays at the decision and
		// part boundaries. Never rewrite queue items in 1.0.
		h.emit(r, id, o, "control", 0, start, map[string]any{
			"playQueue": "observed",
			"uri":       logging.RedactURLString(r.URL.RequestURI()),
		})
		// Fall through to control proxy below.
	case gateway.ActionDenyUnknownMedia:
		if h.mode == "cloudflare_tunnel" {
			// Unknown semantics under a media namespace: deny in tunnel mode
			// (no Cloudflare bytes), pass through in direct mode where no
			// tunnel invariant is at risk.
			h.writeMediaUnavailable(w, r, id, o, start, "denied-unknown-transcode")
			return
		}
	}

	if action == gateway.ActionMediaRedirect && h.mode == "cloudflare_tunnel" {
		if h.spike != nil {
			ctx := spike.ResolveContext{RequestID: id, SessionID: o.session, PlaybackTraceID: o.playback}
			if loc, ok := h.spike.Resolve(r, ctx); ok {
				h.writeMediaRedirect(w, r, id, o, start, loc)
				return
			}
		}
		if h.mediaFallback != nil {
			h.writeMediaGatewayRedirect(w, r, id, o, start)
			return
		}
		h.writeMediaUnavailable(w, r, id, o, start, "unavailable")
		return
	}
	// Media authorization precedes transport selection in direct mode as
	// well: a client that skips negotiation must not pull a prohibited
	// part or trigger a forbidden transcode through Replx itself.
	// Segments stay proxied: their PMS transcode keys only exist after a
	// policy-checked negotiation, and they carry no stable session binding.
	if action == gateway.ActionMediaRedirect && h.mode == "direct" {
		if pol := h.boundaryPolicy(); pol != nil {
			partID := playback.PartIDFromPath(r.URL.Path)
			if partID != "" || gateway.IsManifest(r.URL.Path) {
				sub, deny, reason := pol(r, partID, o.session)
				if deny {
					h.writePartDeny(w, r, id, o, start, reason)
					return
				}
				if sub != "" {
					r = substitutePartRequest(r, sub)
				}
			}
		}
	}
	if h.serveStreaming(w, r, id, o, start) {
		return
	}
	if routeClass == "control" && h.playback != nil {
		if gateway.IsSessionStop(r.URL.Path) {
			h.playback.EndSession(r)
		}
		if gateway.IsDecision(r.URL.Path) {
			handled, deny := h.playback.HandleDecision(w, r, id, o.fingerprint, o.session, o.identityID, o.clientUUID)
			if deny != nil {
				h.writePolicyDeny(w, r, id, o, start, deny)
				return
			}
			if handled {
				return
			}
		}
	}
	if routeClass == "control" && h.serveArtwork(w, r, id, o, start) {
		return
	}
	if routeClass == "control" && h.serveSearch(w, r, id, o, start) {
		return
	}
	if routeClass == "control" && h.serveCache(w, r, id, &o, start) {
		return
	}
	// Stampede control: one request refreshes an expired object while
	// concurrent requests for the same key wait bounded for the cache to
	// populate, then serve the fresh entry instead of churning origin.
	// Acquisition is atomic: exactly one request per key becomes the
	// refresher, the rest wait and re-check.
	if o.cacheable && h.cache != nil {
		if h.waitForFlight(r.Context(), o.cacheKey) {
			if h.serveCache(w, r, id, &o, start) {
				return
			}
		}
		if h.tryBeginFlight(o.cacheKey) {
			defer h.endFlight(o.cacheKey)
		} else {
			// Lost the race after waiting: re-check once, then fall
			// through to origin rather than serialize behind the winner.
			if h.serveCache(w, r, id, &o, start) {
				return
			}
		}
	}
	h.proxy(w, r, id, o, routeClass, start)
}

// isStateWrite recognizes Plex watch mutations, which may use GET verbs.
func isStateWrite(path string) bool {
	p := strings.ToLower(path)
	for _, suffix := range []string{"/:/timeline", "/:/progress", "/:/scrobble", "/:/unscrobble"} {
		if strings.HasSuffix(strings.TrimSuffix(p, "/"), suffix) {
			return true
		}
	}
	return gateway.IsSessionStop(p)
}

// bumpStateGeneration retires all writer responses: details, collections,
// section badges and show/season counts can all carry watch state.
func (h *Handler) bumpStateGeneration(ctx context.Context, scope string) {
	if h.gens == nil || scope == "" {
		return
	}
	if err := h.gens.BumpScope(ctx, scope); err != nil {
		h.cacheBroken.Store(true)
	}
}

// Generations exposes the cache invalidation registry for admin wiring.
func (h *Handler) Generations() cache.GenerationStore {
	if h == nil {
		return nil
	}
	return h.gens
}

// InvalidateCache retires namespaces for the admin invalidation API. Scope
// "all" with a class targets that class server-wide; with no class it retires
// everything. Empty class on a user scope retires that user's whole namespace.
func (h *Handler) InvalidateCache(scope, class string) {
	_ = h.InvalidateCacheContext(context.Background(), scope, class)
}

// InvalidateCacheContext lets sync jobs observe durable invalidation failures
// and keeps cache serving fail-closed until a successful recovery bump.
func (h *Handler) InvalidateCacheContext(ctx context.Context, scope, class string) error {
	if h.gens == nil {
		return nil
	}
	switch {
	case (scope == "all" || scope == "") && class != "":
		if err := h.gens.BumpServerClass(ctx, class); err != nil {
			h.cacheBroken.Store(true)
			return err
		}
		return nil
	case scope == "" || scope == "all":
		if err := h.gens.BumpAll(ctx); err == nil {
			h.cacheBroken.Store(false)
			return nil
		} else {
			h.cacheBroken.Store(true)
			return err
		}
	case class == "":
		if err := h.gens.BumpScope(ctx, scope); err != nil {
			h.cacheBroken.Store(true)
			return err
		}
	default:
		if err := h.gens.Bump(ctx, scope, class); err != nil {
			h.cacheBroken.Store(true)
			return err
		}
	}
	return nil
}

// waitForFlight reports whether another request is already refreshing key.
// When true the caller should re-check the cache after a bounded wait.
func (h *Handler) waitForFlight(ctx context.Context, key string) bool {
	h.flightMu.Lock()
	if h.flight == nil {
		h.flight = map[string]struct{}{}
	}
	_, inflight := h.flight[key]
	h.flightMu.Unlock()
	if !inflight {
		return false
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
		if h.cache == nil {
			return false
		}
		if _, ok, _ := h.cache.Get(ctx, key); ok {
			return true
		}
		h.flightMu.Lock()
		_, still := h.flight[key]
		h.flightMu.Unlock()
		if !still {
			return true
		}
	}
	return false
}

func (h *Handler) tryBeginFlight(key string) bool {
	h.flightMu.Lock()
	defer h.flightMu.Unlock()
	if h.flight == nil {
		h.flight = map[string]struct{}{}
	}
	if _, ok := h.flight[key]; ok {
		return false
	}
	h.flight[key] = struct{}{}
	return true
}

func (h *Handler) endFlight(key string) {
	h.flightMu.Lock()
	defer h.flightMu.Unlock()
	delete(h.flight, key)
}

// serveArtwork serves account-scoped filesystem transcodes. The scope in
// the key means one account's poster can never satisfy another account's
// request; anonymous requests bypass (authorization to reference required).
// A definitively rejected or stale credential (resolver present, not
// fresh) falls through to PMS, which re-authorizes live: the 7-day cache
// must not extend a dead credential. Without a resolver (tests) the gate
// cannot evaluate and artwork caching stays permissive.
func (h *Handler) serveArtwork(w http.ResponseWriter, r *http.Request, id string, o obs, start time.Time) bool {
	if h.artwork == nil || o.fingerprint == "" || o.scope == "" || !artwork.Match(r.URL.Path) {
		return false
	}
	// Transcodes are only reusable for complete, unconditional GET requests.
	// HEAD, ranges, validators and request cache directives have different
	// semantics and must reach PMS without reading or filling the local cache.
	if r.Method != http.MethodGet || r.Header.Get("Range") != "" || r.Header.Get("Cookie") != "" ||
		r.Header.Get("Authorization") != "" || requestHasCondition(r) ||
		strings.Contains(strings.ToLower(r.Header.Get("Cache-Control")), "no-store") ||
		strings.Contains(strings.ToLower(r.Header.Get("Cache-Control")), "no-cache") ||
		strings.Contains(strings.ToLower(r.Header.Get("Pragma")), "no-cache") {
		return false
	}
	if o.invalid || (h.identity != nil && !o.fresh) {
		return false
	}
	// Startup recovery can walk the old cache tree; client requests bypass
	// local artwork until that bounded admission scan has completed.
	if !h.artwork.Ready() {
		return false
	}
	key := artworkCacheKey(o.scope, r)
	if h.grants.Authorized(o.fingerprint, key) {
		if ct, body, ok := h.artwork.GetContext(r.Context(), key); ok {
			o.cacheState = "hit"
			if h.metrics != nil {
				h.metrics.IncCacheHit()
				h.metrics.ObserveHTTP("control", http.StatusOK, time.Since(start))
			}
			w.Header().Set(RequestIDHeader, id)
			w.Header().Set(CacheHeader, "hit")
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
			h.emit(r, id, o, "control", http.StatusOK, start, map[string]any{"bodyBytes": len(body), "artwork": true})
			return true
		}
	}
	target := *h.origin
	target.Path = singleJoin(h.origin.Path, r.URL.Path)
	target.RawPath = ""
	target.RawQuery = r.URL.RawQuery
	out, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), nil)
	if err != nil {
		return false
	}
	copyHeaders(out.Header, r.Header)
	out.Header.Set(RequestIDHeader, id)
	if fwd := forwardedFor(r); fwd != "" {
		out.Header.Set("X-Forwarded-For", fwd)
	}
	out.Host = h.origin.Host
	reservation, reserveErr := h.artwork.Reserve(r.Context(), key, artworkPriority(r))
	if reserveErr != nil || reservation == nil {
		return false
	}
	defer func() {
		cancelCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		reservation.Cancel(cancelCtx)
	}()
	originStart := time.Now()
	resp, err := h.client.Do(out) //nolint:gosec // target is admin-configured origin only
	if h.metrics != nil {
		h.metrics.ObserveOrigin(time.Since(originStart), err != nil)
	}
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	h.revokeRejectedAuthorization(o, resp.StatusCode)
	body, err := io.ReadAll(io.LimitReader(resp.Body, artwork.MaxBodyBytes+1))
	if err != nil || int64(len(body)) > artwork.MaxBodyBytes {
		// Oversize or unreadable: decline the artwork fast path so the
		// normal proxy streams it uncached. Nothing written yet.
		return false
	}
	if resp.StatusCode == http.StatusOK && cache.StorableResponse(resp.Header) &&
		strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "image/") {
		if reservation.Commit(r.Context(), resp.Header.Get("Content-Type"), body) == nil {
			h.grants.Grant(o.fingerprint, key)
		}
	}
	o.cacheState = "miss"
	if h.metrics != nil {
		h.metrics.IncCacheMiss()
		h.metrics.ObserveHTTP("control", resp.StatusCode, time.Since(start))
	}
	copyHeaders(w.Header(), resp.Header)
	w.Header().Set(RequestIDHeader, id)
	w.Header().Set(CacheHeader, "miss")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
	h.emit(r, id, o, "control", resp.StatusCode, start, map[string]any{"bodyBytes": len(body), "artwork": true})
	return true
}

func artworkCacheKey(scope string, r *http.Request) string {
	// Keep transform references isolated by the current Plex scope because
	// the same URL can produce permission-dependent bytes. The payload store
	// deduplicates across scopes by content digest.
	variationKey := cache.RequestKeyGen(scope, "artwork", r, 0, 0)
	sum := sha256.Sum256([]byte(variationKey))
	return hex.EncodeToString(sum[:])
}

func artworkPriority(r *http.Request) artwork.Priority {
	resource := strings.ToLower(r.URL.Query().Get("url"))
	if strings.Contains(resource, "background") || strings.HasSuffix(resource, "/art") {
		return artwork.Low
	}
	if strings.HasSuffix(resource, "/thumb") || strings.HasSuffix(resource, "/poster") || strings.HasSuffix(resource, "/cover") {
		return artwork.High
	}
	return artwork.Normal
}

func requestHasCondition(r *http.Request) bool {
	for name := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "if-") {
			return true
		}
	}
	return false
}

// serveSearch is intentionally a PMS passthrough in Production 1.0: the
// owner index carries no per-user library grants, so serving its
// candidates would bypass Plex visibility controls (any token string,
// valid or not, could read owner-only titles). /hubs/search always falls
// through to PMS until per-user grants are synchronized or candidates are
// PMS-authorized. The search package remains for candidate generation
// behind a future authorized path.
func (h *Handler) serveSearch(w http.ResponseWriter, r *http.Request, id string, o obs, start time.Time) bool {
	_ = w
	_ = r
	_ = id
	_ = o
	_ = start
	return false
}

func (h *Handler) writeMediaRedirect(w http.ResponseWriter, r *http.Request, id string, o obs, start time.Time, location string) {
	routing.WriteMediaRedirect(w, location)
	if h.metrics != nil {
		h.metrics.ObserveHTTP("media", http.StatusTemporaryRedirect, time.Since(start))
		h.metrics.IncMediaRedirect()
	}
	h.emit(r, id, o, "media", http.StatusTemporaryRedirect, start, map[string]any{
		"decision": "redirected",
		"location": routing.RedactedLocation(location),
		"range":    r.Header.Get("Range") != "",
	})
}

func (h *Handler) writeMediaGatewayRedirect(w http.ResponseWriter, r *http.Request, id string, o obs, start time.Time) {
	target := *h.mediaFallback
	target.Path = singleJoin(h.mediaFallback.Path, r.URL.Path)
	target.RawQuery = r.URL.RawQuery
	routing.WriteMediaRedirect(w, target.String())
	if h.metrics != nil {
		h.metrics.ObserveHTTP("media", http.StatusTemporaryRedirect, time.Since(start))
		h.metrics.IncMediaGatewayRoute()
	}
	h.emit(r, id, o, "media", http.StatusTemporaryRedirect, start, map[string]any{
		"decision": "media-gateway",
		"location": routing.RedactedLocation(target.String()),
		"range":    r.Header.Get("Range") != "",
	})
}

// writeSessionsDeny refuses public /status/sessions with an explainable
// 403. Companion control across Replx Edge is unsupported in 1.0;
// operators use GET /api/v1/sessions on the private admin listener.
func (h *Handler) writeSessionsDeny(w http.ResponseWriter, r *http.Request, id string, o obs, start time.Time) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":      "SESSIONS_OWNER_ADMIN_ONLY",
			"message":   "GET /status/sessions is owner-admin only via the private admin API (GET /api/v1/sessions); companion control across Replx Edge is unsupported in 1.0",
			"requestId": id,
		},
	})
	if h.metrics != nil {
		h.metrics.ObserveHTTP("control", http.StatusForbidden, time.Since(start))
	}
	h.emit(r, id, o, "control", http.StatusForbidden, start, map[string]any{"decision": "sessions-deny"})
}

// writeInvalidPath rejects request targets carrying their own authority.
// Such references must never become origin fetches or redirect targets.
func (h *Handler) writeInvalidPath(w http.ResponseWriter, r *http.Request, id string, o obs, start time.Time) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":      "INVALID_PATH",
			"message":   "request target must be an origin-relative path",
			"requestId": id,
		},
	})
	if h.metrics != nil {
		h.metrics.ObserveHTTP("control", http.StatusBadRequest, time.Since(start))
	}
	h.emit(r, id, o, "control", http.StatusBadRequest, start, map[string]any{"decision": "invalid-path"})
}

// writePartDeny renders a playback-boundary refusal in direct mode: the
// negotiated selection forbids this part or manifest.
func (h *Handler) writePartDeny(w http.ResponseWriter, r *http.Request, id string, o obs, start time.Time, reason string) {
	code := reason
	if code == "" {
		code = playback.DecisionRequired
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":      code,
			"message":   "playback policy forbids this media request",
			"requestId": id,
		},
	})
	if h.metrics != nil {
		h.metrics.ObserveHTTP("media", http.StatusForbidden, time.Since(start))
		h.metrics.IncPolicyRejection()
	}
	h.emit(r, id, o, "media", http.StatusForbidden, start, map[string]any{"decision": "part-deny", "code": code})
}

// boundaryPolicy returns the playback boundary hook: the explicitly wired
// PartPolicy first, else the spike store's hook (tunnel wiring) so media
// authorization runs before transport selection in every ingress mode.
func (h *Handler) boundaryPolicy() func(r *http.Request, partID, sessionID string) (string, bool, string) {
	if h.partPolicy != nil {
		return h.partPolicy
	}
	if bp, ok := h.spike.(interface {
		BoundaryPolicy() func(*http.Request, string, string) (string, bool, string)
	}); ok && bp != nil {
		return bp.BoundaryPolicy()
	}
	return nil
}

// substitutePartRequest rewrites a prohibited part request to the session's
// selected allowed part. The substitute is a part key path; the original
// query is preserved unless the substitute carries its own.
func substitutePartRequest(r *http.Request, substitute string) *http.Request {
	path, query := substitute, r.URL.RawQuery
	if i := strings.Index(substitute, "?"); i >= 0 {
		path, query = substitute[:i], substitute[i+1:]
	}
	if !strings.HasPrefix(path, "/") {
		return r
	}
	r2 := r.Clone(r.Context())
	u2 := *r2.URL
	u2.Path, u2.RawPath, u2.RawQuery = path, "", query
	r2.URL = &u2
	r2.RequestURI = ""
	return r2
}

func (h *Handler) writeMediaUnavailable(w http.ResponseWriter, r *http.Request, id string, o obs, start time.Time, decision string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":      MediaRouteUnavailable,
			"message":   "bulk media must not traverse the Cloudflare control hostname; use direct origin routing or the media gateway",
			"requestId": id,
		},
	})
	if h.metrics != nil {
		h.metrics.ObserveHTTP("media", http.StatusForbidden, time.Since(start))
		h.metrics.IncMediaFailure(decision)
	}
	h.emit(r, id, o, "media", http.StatusForbidden, start, map[string]any{"decision": decision})
}

// writePolicyDeny renders an engine fail-closed refusal: a known playback
// decision endpoint that could not be policy-checked never degrades to
// transparent proxy.
func (h *Handler) writePolicyDeny(w http.ResponseWriter, r *http.Request, id string, o obs, start time.Time, deny *playback.Deny) {
	rendered := make([]string, 0, len(deny.Rejected))
	for _, rj := range deny.Rejected {
		rendered = append(rendered, policy.RenderReason(rj))
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":      deny.Code,
			"message":   deny.Message,
			"rejected":  rendered,
			"requestId": id,
		},
	})
	if h.metrics != nil {
		h.metrics.ObserveHTTP("control", http.StatusForbidden, time.Since(start))
		h.metrics.IncPlaybackDecision()
		h.metrics.IncPolicyRejection()
	}
	h.emit(r, id, o, "control", http.StatusForbidden, start,
		map[string]any{"decision": "deny", "code": deny.Code})
}

func (h *Handler) proxy(w http.ResponseWriter, r *http.Request, id string, o obs, routeClass string, start time.Time) {
	target := *h.origin
	target.Path = singleJoin(h.origin.Path, r.URL.Path)
	target.RawPath = ""
	target.RawQuery = r.URL.RawQuery
	// ForceRequestURI etc. must not leak; ForceQuery is dropped by design.

	out, err := http.NewRequestWithContext(r.Context(), r.Method, target.String(), r.Body)
	if err != nil {
		h.writeBadGateway(w, r, id, o, routeClass, start)
		return
	}
	copyHeaders(out.Header, r.Header)
	out.Header.Set(RequestIDHeader, id)
	// Cacheable origin requests are normalized to the identity encoding:
	// Go's transport then fetches (and transparently decodes) gzip
	// itself, so stored bytes are always servable regardless of what
	// Accept-Encoding the client sent. Non-cacheable traffic keeps the
	// client's encoding untouched.
	if o.cacheable {
		out.Header.Del("Accept-Encoding")
	}
	// The origin gets an informational client IP for its own logs, never
	// for auth; see forwardedFor for the trust model.
	if fwd := forwardedFor(r); fwd != "" {
		out.Header.Set("X-Forwarded-For", fwd)
	}
	out.Host = h.origin.Host

	originStart := time.Now()
	resp, err := h.client.Do(out) //nolint:gosec // target is admin-configured origin only
	if h.metrics != nil {
		h.metrics.ObserveOrigin(time.Since(originStart), err != nil)
	}
	if err != nil {
		h.writeBadGateway(w, r, id, o, routeClass, start)
		return
	}
	defer resp.Body.Close()
	h.revokeRejectedAuthorization(o, resp.StatusCode)

	// Retire reads fetched before successful origin acknowledgement. A
	// failed write never invents a local watch-state transition.
	if r.Method != http.MethodHead && r.Method != http.MethodOptions && resp.StatusCode >= 200 && resp.StatusCode < 300 && isStateWrite(r.URL.Path) {
		h.bumpStateGeneration(r.Context(), o.scope)
	}

	// Response-side media guard: in tunnel mode a control-classified route
	// that returns bulk media bytes must fail closed BEFORE streaming.
	// This covers unknown large-body media the path classifier could not
	// predict. Artwork (image/*) and small XML/JSON stay control.
	if h.mode == "cloudflare_tunnel" && routeClass == "control" && isBulkMediaResponse(resp.Header) {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		h.writeMediaUnavailable(w, r, id, o, start, "response-media-guard")
		return
	}

	// ADR 002 marker overlay: eligible single-item metadata is read
	// bounded BEFORE headers commit so enrichment can rewrite the
	// body. Everything else keeps the streaming path untouched.
	if ratingKey, ok := h.markerEligible(r); ok && resp.StatusCode == http.StatusOK &&
		markerRepresentation(resp.Header) {
		h.proxyMarkerCandidate(w, r, id, o, routeClass, start, resp, ratingKey)
		return
	}

	copyHeaders(w.Header(), resp.Header)
	w.Header().Set(RequestIDHeader, id)
	if routeClass == "control" {
		w.Header().Set(CacheHeader, o.cacheState)
		// Disable Cloudflare edge caching for Plex API routes.
		w.Header().Set("CDN-Cache-Control", "no-store")
		w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	}
	w.WriteHeader(resp.StatusCode)
	n := h.copyBody(w, r, o, resp)
	if h.metrics != nil {
		h.metrics.ObserveHTTP(routeClass, resp.StatusCode, time.Since(start))
	}
	h.emit(r, id, o, routeClass, resp.StatusCode, start, map[string]any{"bodyBytes": n})
}

// copyBody streams the origin body to the client while tee-storing
// cacheable 200s. Only cleanly completed bodies within the cap are
// stored: a mid-stream origin failure must never persist a truncated
// response for replay, and oversize bodies stream through uncached. The
// client always receives whatever the origin produced either way.
func (h *Handler) copyBody(w http.ResponseWriter, r *http.Request, o obs, resp *http.Response) int64 {
	if !o.cacheable || resp.StatusCode != http.StatusOK || !cache.StorableResponse(resp.Header) {
		n, _ := io.Copy(w, resp.Body)
		return n
	}
	var buf bytes.Buffer
	n, copyErr := io.CopyN(io.MultiWriter(w, &buf), resp.Body, cache.MaxEntryBytes+1)
	// io.CopyN reports EOF when the body ends before the cap: that IS a
	// clean, complete body. Any other error means the origin died
	// mid-stream and the partial bytes must never be cached.
	if copyErr != nil && copyErr != io.EOF {
		return n
	}
	if n > cache.MaxEntryBytes {
		rest, _ := io.Copy(w, resp.Body)
		return n + rest
	}
	h.storeCacheEntry(r, o, resp, buf.Bytes())
	return n
}

// storeCacheEntry persists a complete raw origin body under the
// request's user-scoped key. Callers own the admission checks (status,
// storable headers, size cap); generation freshness is rechecked here
// so a write acknowledged mid-fill retires the read.
func (h *Handler) storeCacheEntry(r *http.Request, o obs, resp *http.Response, body []byte) {
	if h.cacheBroken.Load() || !h.currentCacheGeneration(r, o) {
		return
	}
	stored := false
	if err := h.cache.Set(r.Context(), o.cacheKey, cache.Entry{
		Status:      resp.StatusCode,
		ContentType: resp.Header.Get("Content-Type"),
		Headers:     cache.SafeHeaders(resp.Header),
		Body:        body,
	}, o.cacheTTL); err == nil {
		h.grants.Grant(o.fingerprint, o.cacheKey)
		stored = true
	}
	// Snapshots currently reproduce only query and Accept. Header variants
	// remain cacheable on demand, but must not be refreshed without them.
	if stored && h.warmer != nil && cache.HeaderVariation(r.Header) == "" {
		h.warmer.TrackAuthorized(o.cacheKey, warmer.Snapshot{
			Method:   r.Method,
			Path:     r.URL.Path,
			RawQuery: r.URL.RawQuery,
			Accept:   r.Header.Get("Accept"),
			Scope:    o.scope,
			Class:    cache.ClassOf(r.URL.Path),
			TTL:      o.cacheTTL,
		}, trace.ExtractToken(r))
	}
}

// markerEligible gates the ADR 002 overlay: an enricher must be wired
// and the request must be a complete-marker-view single-item GET.
func (h *Handler) markerEligible(r *http.Request) (string, bool) {
	if h.markers == nil {
		return "", false
	}
	return markers.Eligible(r)
}

// applyMarkers runs the overlay and records its bounded outcome label.
func (h *Handler) applyMarkers(ctx context.Context, ratingKey, contentType string, body []byte) markers.Result {
	res := h.markers.Transform(ctx, ratingKey, contentType, body)
	if h.metrics != nil {
		h.metrics.IncMarkerOutcome(res.Outcome)
	}
	return res
}

// markerRepresentation reports whether the origin response is a
// candidate: identity-encoded XML/JSON (an absent Content-Type is
// sniffed later by the transformer). Compressed bodies bypass so the
// client keeps the exact origin bytes.
func markerRepresentation(h http.Header) bool {
	if ce := strings.TrimSpace(strings.ToLower(h.Get("Content-Encoding"))); ce != "" && ce != "identity" {
		return false
	}
	ct := strings.ToLower(h.Get("Content-Type"))
	return ct == "" || strings.Contains(ct, "xml") || strings.Contains(ct, "json")
}

// fixEnrichedHeaders rewrites validators for a transformed body:
// length is recomputed, stale validators/encoding are dropped, and
// enriched responses are no-store (ADR 002 initial rule).
func fixEnrichedHeaders(h http.Header, bodyLen int) {
	h.Del("ETag")
	h.Del("Last-Modified")
	h.Del("Content-Encoding")
	h.Set("Content-Length", strconv.Itoa(bodyLen))
	h.Set("Cache-Control", "no-store")
}

// proxyMarkerCandidate serves one eligible metadata response: bounded
// read, optional overlay, raw cache store, headers last. Oversize or
// unreadable bodies replay the prefix and stream the remainder
// untouched with original headers; they are not cached on this path.
func (h *Handler) proxyMarkerCandidate(w http.ResponseWriter, r *http.Request, id string, o obs, routeClass string, start time.Time, resp *http.Response, ratingKey string) {
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, int64(h.markersMaxBody)+1))
	if readErr != nil || len(raw) > h.markersMaxBody {
		outcome := markers.OutcomeBypassOversize
		if readErr != nil {
			outcome = markers.OutcomeBypassReadError
		}
		if h.metrics != nil {
			h.metrics.IncMarkerOutcome(outcome)
		}
		copyHeaders(w.Header(), resp.Header)
		w.Header().Set(RequestIDHeader, id)
		if routeClass == "control" {
			w.Header().Set(CacheHeader, o.cacheState)
			w.Header().Set("CDN-Cache-Control", "no-store")
			w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
		}
		w.WriteHeader(resp.StatusCode)
		n, _ := w.Write(raw)
		rest, _ := io.Copy(w, resp.Body)
		if h.metrics != nil {
			h.metrics.ObserveHTTP(routeClass, resp.StatusCode, time.Since(start))
		}
		h.emit(r, id, o, routeClass, resp.StatusCode, start, map[string]any{
			"bodyBytes": int64(n) + rest, "markers": outcome})
		return
	}

	res := h.applyMarkers(r.Context(), ratingKey, resp.Header.Get("Content-Type"), raw)
	display := raw
	if res.Changed {
		display = res.Body
	}
	// Only raw origin bytes enter the cache, under the ordinary key;
	// the overlay is re-applied per delivery. Warmer stays raw too.
	if o.cacheable && cache.StorableResponse(resp.Header) && len(raw) <= cache.MaxEntryBytes {
		h.storeCacheEntry(r, o, resp, raw)
	}
	copyHeaders(w.Header(), resp.Header)
	w.Header().Set(RequestIDHeader, id)
	if routeClass == "control" {
		w.Header().Set(CacheHeader, o.cacheState)
		w.Header().Set("CDN-Cache-Control", "no-store")
		w.Header().Set("Cloudflare-CDN-Cache-Control", "no-store")
	}
	if res.Changed {
		fixEnrichedHeaders(w.Header(), len(display))
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(display)
	if h.metrics != nil {
		h.metrics.ObserveHTTP(routeClass, resp.StatusCode, time.Since(start))
	}
	h.emit(r, id, o, routeClass, resp.StatusCode, start, map[string]any{
		"bodyBytes": len(display), "markers": res.Outcome})
}

func (h *Handler) writeBadGateway(w http.ResponseWriter, r *http.Request, id string, o obs, routeClass string, start time.Time) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusBadGateway)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{
			"code":      "ORIGIN_UNAVAILABLE",
			"message":   "PMS origin unreachable; retry or inspect origin health",
			"requestId": id,
		},
	})
	if h.metrics != nil {
		h.metrics.ObserveHTTP(routeClass, http.StatusBadGateway, time.Since(start))
	}
	h.emit(r, id, o, routeClass, http.StatusBadGateway, start, nil)
}

func (h *Handler) emit(r *http.Request, id string, o obs, routeClass string, status int, start time.Time, fields map[string]any) {
	if h.log == nil {
		return
	}
	if fields == nil {
		fields = map[string]any{}
	}
	// Beta identity: fingerprinted user, client and playback correlation.
	// Raw tokens never reach fields; see trace.Fingerprint.
	if o.fingerprint != "" {
		fields["userFingerprint"] = o.fingerprint
	}
	if o.identityID != "" {
		fields["identityId"] = o.identityID
	}
	if o.clientUUID != "" {
		fields["clientInstanceId"] = o.clientUUID
	}
	if o.client.ID != "" {
		fields["client"] = o.client.ID
	}
	if o.client.Product != "" {
		fields["clientProduct"] = o.client.Product
	}
	if o.client.Platform != "" {
		fields["clientPlatform"] = o.client.Platform
	}
	if o.client.Version != "" {
		fields["clientVersion"] = o.client.Version
	}
	if o.playback != "" {
		fields["playbackTraceId"] = o.playback
	}
	if o.ratingKey != "" {
		fields["ratingKey"] = o.ratingKey
	}
	h.log.Log(logging.Entry{
		Level:     "info",
		Component: "gateway",
		RequestID: id,
		Method:    r.Method,
		Path:      logging.RedactURLString(r.URL.RequestURI()),
		Status:    status,
		Duration:  time.Since(start).Milliseconds(),
		Route:     routeClass,
		Cache:     o.cacheState,
		Fields:    fields,
	})
	if o.captured {
		h.capture.Record(capture.Event{
			RequestID:       id,
			PlaybackTraceID: o.playback,
			Method:          r.Method,
			Path:            logging.RedactURLString(r.URL.RequestURI()),
			Client:          o.client.ID,
			ClientProduct:   o.client.Product,
			RatingKey:       o.ratingKey,
		})
		h.log.Log(logging.Entry{
			Level:     "debug",
			Component: "diagnostics.protocol",
			RequestID: id,
			Method:    r.Method,
			Path:      logging.RedactURLString(r.URL.RequestURI()),
			Status:    status,
			Duration:  time.Since(start).Milliseconds(),
			Route:     routeClass,
			Fields: map[string]any{
				"capture":         true,
				"playbackTraceId": o.playback,
				"client":          o.client.ID,
				"clientProduct":   o.client.Product,
				"clientPlatform":  o.client.Platform,
				"clientVersion":   o.client.Version,
				"ratingKey":       o.ratingKey,
				"session":         o.session != "",
				"range":           r.Header.Get("Range") != "",
			},
		})
	}
}

// copyHeaders copies src to dst minus hop-by-hop headers and any header
// named in the Connection token list.
func copyHeaders(dst, src http.Header) {
	connected := map[string]bool{}
	for _, token := range strings.Split(src.Get("Connection"), ",") {
		if t := strings.TrimSpace(token); t != "" {
			connected[strings.ToLower(t)] = true
		}
	}
	for k, vv := range src {
		if hopByHop[textprotoCanonical(k)] {
			continue
		}
		if connected[strings.ToLower(k)] {
			continue
		}
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

func textprotoCanonical(k string) string {
	for hop := range hopByHop {
		if strings.EqualFold(k, hop) {
			return hop
		}
	}
	return k
}

// isBulkMediaResponse reports origin responses carrying bulk media bytes:
// video/*, audio/* (artwork image/* stays control), HLS/DASH manifests.
// Checked BEFORE streaming in tunnel mode so unknown large-body media
// fails closed with MEDIA_ROUTE_UNAVAILABLE instead of traversing Cloudflare.
func isBulkMediaResponse(h http.Header) bool {
	ct := strings.ToLower(strings.TrimSpace(strings.SplitN(h.Get("Content-Type"), ";", 2)[0]))
	switch {
	case strings.HasPrefix(ct, "video/"):
		return true
	case strings.HasPrefix(ct, "audio/"):
		return true
	case ct == "application/vnd.apple.mpegurl" || ct == "application/x-mpegurl":
		return true
	case ct == "application/dash+xml":
		return true
	default:
		return false
	}
}

func singleJoin(a, b string) string {
	return strings.TrimSuffix(a, "/") + "/" + strings.TrimPrefix(b, "/")
}

// tailscaleRange mirrors the admin bind policy: the CGNAT overlay is an
// explicitly permitted private route. See internal/config.
var tailscaleRange = netip.MustParsePrefix("100.64.0.0/10")

// forwardedFor builds the X-Forwarded-For value for origin requests under
// a defined trusted-peer model. The immediate peer address is parsed with
// net.SplitHostPort (never a naive colon split) and always recorded.
// Inbound history is preserved only when the immediate peer is
// infrastructure Replx terminates behind (loopback, private, Tailscale
// CGNAT, link-local): any other peer could have forged the leftmost
// entries, so the value is replaced with just the observed address.
// Informational for origin logs only, never authentication.
func forwardedFor(r *http.Request) string {
	observed := peerIP(r)
	if observed == "" {
		return ""
	}
	if prior := r.Header.Get("X-Forwarded-For"); prior != "" && trustedPeer(observed) {
		return prior + ", " + observed
	}
	return observed
}

// peerIP parses the immediate peer address from RemoteAddr.
func peerIP(r *http.Request) string {
	if r == nil || r.RemoteAddr == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return strings.TrimSpace(host)
	}
	// No port present: accept a bare IP literally, reject anything else.
	if ip, err := netip.ParseAddr(strings.TrimSpace(r.RemoteAddr)); err == nil {
		return ip.String()
	}
	return ""
}

// trustedPeer reports whether forwarding history arriving from ip may be
// preserved: only infrastructure peers, never arbitrary clients.
func trustedPeer(ip string) bool {
	parsed, err := netip.ParseAddr(ip)
	if err != nil || parsed.Zone() != "" {
		return false
	}
	return parsed.IsLoopback() || parsed.IsPrivate() || parsed.IsLinkLocalUnicast() ||
		tailscaleRange.Contains(parsed)
}
