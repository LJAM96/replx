# Marker enrichment implementation contract

Proposed only. No runtime change in this documentation PR.

## Scope

TV intros and movie/episode credits only. Preserve all native markers, unknown fields, bookmarks, order and final flags. Presence of any native marker of a type suppresses external additions of that type, independently of other types. Native > manually verified local candidate > permitted version-aligned external candidate. Conflict or uncertainty => unchanged. Recaps, previews and commercial markers require separate client evidence; no relabeling.

## Integration

| Component | Work |
| --- | --- |
| internal/proxy/proxy.go | Bounded transform before WriteHeader on both origin and cache delivery |
| internal/sync/items.go, library.go | Reuse existing GUIDs, hierarchy and variants; queue changed items |
| internal/playback/ | Resolve exact version only where proven |
| internal/cache/, internal/warmer/ | Retain original responses; apply overlay on delivery |
| migrations/, internal/database/ | Source generations, matches, jobs and overrides |
| internal/admin/, web/ | Private settings, coverage and audit |
| cmd/replx-edge/main.go, internal/config/ | Optional wiring, feature switch and budgets |

New internal/markers package: provider interfaces, importer, matcher, repository, validator, XML/JSON transformer, background worker and metrics. No external network calls during request processing.

## Request flow

Only successful authorised GET /library/metadata/{single ratingKey} with a proven complete native marker response (includeMarkers=1 or observed equivalent). Missing data in a summary is not evidence. Any upstream query amendment must be validated and represented in cache keys. HEAD, conditional/range requests, errors, partial responses, browse/search lists, media, artwork, state mutations and unknown routes bypass. Do not modify play queues or decisions unless actual client traces demonstrate need and the ADR is extended.

1. Preserve requesting user's origin token and existing authorisation, policy and media guards.
2. Read original response from origin or authorised user-scoped cache. The owner index is internal lookup only.
3. Before committing headers, inspect exact item/variant/representation. Cap decoded candidate body at 8 MiB or less, bound parsing depth, work and time. Oversize bodies bypass with prefix replay and remaining stream, never unbounded allocation. Unsupported encoding or malformed body returns unchanged.
4. Lookup immutable prevalidated local match keyed by server, item, variant/part fingerprint and source generation. Timeout, stale or ambiguity => original response.
5. Merge absent types only. Preserve unknown XML/JSON fields with token-aware or tested lossless semantic transformation. Learn exact native shape from captured fixtures. Synthetic IDs only if proven necessary, stable and collision-free, never forwarded to mutation routes.
6. Recalculate Content-Length; remove/recompute stale encoding, ETag, Last-Modified and integrity headers. Preserve requested representation. Enriched HTTP responses no-store initially; retain existing CDN no-store/CORS. Bypass preserves original bytes and headers.

Current proxy writes headers before copyBody (streams and tees cache); prepare bounded response before that boundary. serveCache must also transform after grant and generation checks. Store only raw origin metadata; warmer stays raw. Do not reuse raw cache keys for transformed bytes. If enriched cache introduced later, include user, origin and marker generation, representation, request variation, client and settings. Reconcile native marker changes with short freshness TTL or verified invalidation. Native priority applies to latest complete origin response, not instantaneous origin changes. OFF bypasses even warm cache.

## Timing and proposed configuration

Integer milliseconds, 0 <= start < end <= selected runtime. Reject overflow, invalid/overlapping segments, uncertain release and final flags. Never scale time across editions or skip post-credit content based solely on runtime. Equal duration is not proof of same cut. Multiple versions/parts bypass unless exact timeline is proven.

Proposed (not implemented) settings: REPLX_EDGE_MARKERS_ENABLED=false; REPLX_EDGE_MARKERS_MODE=off (off/audit/active); REPLX_EDGE_MARKERS_MAX_BODY_BYTES=8388608; REPLX_EDGE_MARKERS_PROVIDER_INTRODB_ENABLED=false; REPLX_EDGE_MARKERS_PROVIDER_THEINTRODB_ENABLED=false; REPLX_EDGE_MARKERS_REFRESH_INTERVAL=24h; REPLX_EDGE_MARKERS_MAX_LOOKUP_MS=5; REPLX_EDGE_MARKERS_MAX_STALE=72h. Active requires client/version/type allowlist and successful P0. Audit never rewrites. Atomic kill switch, private admin only. Metrics replx_edge_marker_* for outcome, transform time, bytes, backlog and generation age; no user IDs, item keys or credentials in labels. Redacted traces only.
