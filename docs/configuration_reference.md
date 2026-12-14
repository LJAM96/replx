# Configuration Reference

## Canonical environment variables

| Variable | Required | Description |
| --- | --- | --- |
| `REPLX_EDGE_IMAGE_OWNER` | Yes | Container image owner for `ghcr.io/<owner>/replx-edge` |
| `REPLX_EDGE_VERSION` | Yes | Pinned Replx Edge image version |
| `POSTGRES_VERSION` | Yes | Tested PostgreSQL image version |
| `VALKEY_VERSION` | Yes | Tested Valkey image version |
| `POSTGRES_PASSWORD` | Yes | Database password |
| `REPLX_EDGE_SECRET_KEY` | Yes | Root encryption and HMAC secret |
| `REPLX_EDGE_PUBLIC_URL` | Yes | Cloudflare public Plex connection URL |
| `REPLX_EDGE_ORIGIN_INTERNAL_URL` | Setup | PMS URL reachable from Replex |
| `REPLX_EDGE_INGRESS_MODE` | Yes | `cloudflare_tunnel` or `direct` |
| `TUNNEL_TOKEN` | Tunnel profile | Cloudflare Tunnel token (or use `TUNNEL_TOKEN_FILE`) |
| `TUNNEL_TOKEN_FILE` | Tunnel profile (secret file) | Path to file containing the Tunnel token; Docker secrets compatible |
| `REPLX_EDGE_ADMIN_PORT` | No | Host admin port |
| `REPLX_EDGE_ADMIN_LISTEN` | No | In-container process bind (`127.0.0.1` default; `0.0.0.0` only with `REPLX_EDGE_IN_DOCKER=true`, which Compose sets) |
| `REPLX_EDGE_ADMIN_PUBLISH_BIND` | No | Docker host publish interface (`127.0.0.1`, a Tailscale IP, or other loopback/private address; never `0.0.0.0`) |
| `REPLX_EDGE_IN_DOCKER` | No | `true` inside Compose; gates the wildcard listen opt-in |
| `REPLX_EDGE_ADMIN_BIND` | No | Legacy alias for the listen address on direct (non-Docker) runs |
| `REPLX_EDGE_LOG_LEVEL` | No | Production log level |
| `REPLX_EDGE_CACHE_MAX_GB` | No | General cache budget |
| `REPLX_EDGE_ARTWORK_MAX_GB` | No | Shared artwork payload and metadata admission budget (default 100 GiB); a separate 30 GiB filesystem free-space floor is enforced |
| `REPLX_EDGE_SHARED_ARTWORK_ENABLED` | No | Enable shared artwork caching; default `true`, set `false` to bypass local storage and use authorized PMS passthrough |
| `REPLX_EDGE_DIAGNOSTICS_MAX_GB` | No | Trace file budget |
| `REPLX_EDGE_TRACE_RETENTION_DAYS` | No | Trace retention |
| `REPLX_EDGE_PLAYBACK_RETENTION_DAYS` | No | Playback decision retention |
| `REPLX_EDGE_AUDIT_RETENTION_DAYS` | No | Audit retention |
| `REPLX_EDGE_MEDIA_FALLBACK_ENABLED` | No | Enable optional media gateway |
| `REPLX_EDGE_MEDIA_PUBLIC_URL` | Conditional | DNS only media gateway hostname |
| `POSTGRES_HOST` | No | Postgres host (`postgres` in Compose) |
| `POSTGRES_PORT` | No | Postgres port (`5432`) |
| `POSTGRES_DB` | No | Postgres database (`replx_edge`) |
| `POSTGRES_USER` | No | Postgres user (`replx_edge`) |
| `REPLX_EDGE_POSTGRES_URL` | No | Full Postgres URL override (tests, non-Compose) |
| `POSTGRES_SSLMODE` | No | Explicit libpq sslmode. Empty default: `disable` on the local deployment network (`postgres`, loopback), `require` everywhere else; unknown values fail startup |
| `REPLX_EDGE_VALKEY_ADDR` | No | Valkey `host:port` (`valkey:6379`); down degrades cache, never readiness |
| `REPLX_EDGE_PLEXTV_URL` | No | plex.tv API root override (tests only; default `https://plex.tv`) |
| `REPLX_EDGE_SPIKE_ROUTING` | No | P0 spike 307 media redirects (`false` = fail-closed 403) |
| `REPLX_EDGE_MARKERS_MODE` | No | ADR 002 marker POC: `off` (default), `audit` (log decisions, never rewrite) or `active` (rewrite eligible metadata). Unknown values fail startup. See `docs/marker_enrichment_poc.md` |
| `REPLX_EDGE_MARKERS_MAX_BODY_BYTES` | No | Max decoded metadata body considered for marker overlay (default `8388608`, max `8388608`); larger bodies stream untouched |
| `REPLX_EDGE_MARKERS_POC_RATING_KEY` | POC only | Single rating key the hardcoded overlay applies to |
| `REPLX_EDGE_MARKERS_POC_INTRO_START_MS` / `..._INTRO_END_MS` | POC only | Manually verified intro interval in ms (`0` start and end disables the intro candidate) |
| `REPLX_EDGE_MARKERS_POC_CREDITS_START_MS` / `..._CREDITS_END_MS` | POC only | Manually verified credits interval in ms |
| `REPLX_EDGE_MARKERS_POC_CREDITS_FINAL` | POC only | Set `true` only when the verified credits run to the end of the file (native `final="1"`) |

## Removed ambiguous variable

Do not use `REPLX_EDGE_ORIGIN_URL`.

It incorrectly implies that Replx Edge and Plex clients see the origin through the same URL.

Use `REPLX_EDGE_ORIGIN_INTERNAL_URL` for server to server API traffic. Client reachable media origins are discovered and validated separately.

## Owner credentials

Owner Plex credentials are not passed through a plaintext `REPLX_EDGE_PMS_TOKEN` environment variable in normal production.

The admin onboarding flow obtains owner credentials using Plex PIN and JWT authentication, then stores them encrypted using `REPLX_EDGE_SECRET_KEY`.

A temporary bootstrap token environment variable may be supported only for development and must be clearly marked insecure for long lived production configuration.

## Secret key

`REPLX_EDGE_SECRET_KEY` must be 32 or more random bytes represented as
hex (`openssl rand -hex 32`) or Base64. Human-chosen passphrases are
rejected at startup: entropy estimation of chosen strings is misleading,
so generation is part of deployment.

Key loss means encrypted owner PMS credentials cannot be recovered. Back up this key separately with access controls appropriate for credentials.

## Defaults

```text
REPLX_EDGE_INGRESS_MODE=cloudflare_tunnel
REPLX_EDGE_ADMIN_PORT=8080
REPLX_EDGE_LOG_LEVEL=info
REPLX_EDGE_CACHE_MAX_GB=20
REPLX_EDGE_ARTWORK_MAX_GB=100
REPLX_EDGE_SHARED_ARTWORK_ENABLED=true
REPLX_EDGE_DIAGNOSTICS_MAX_GB=10
REPLX_EDGE_TRACE_RETENTION_DAYS=7
REPLX_EDGE_PLAYBACK_RETENTION_DAYS=30
REPLX_EDGE_AUDIT_RETENTION_DAYS=180
REPLX_EDGE_MEDIA_FALLBACK_ENABLED=false
```

## Runtime editable settings

The admin UI may change safe settings such as cache budgets, retention, sync frequency, global policy and compatibility overrides.

Secrets, listener bindings, ingress mode and database connection settings require environment changes and restart in Production 1.0.
