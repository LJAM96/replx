# Marker enrichment delivery and operations

Separate post 1.0 gated extension, no implementation in this PR.

| Work | Dependency | Exit gate |
| --- | --- | --- |
| M0 baseline/private deployment | Existing routing spike | Real client baseline, compliant media path |
| M1 hardcoded single-item P0 | M0 | Native skip UI/seek in Web and physical client; stop on failure |
| M2 bounded transform/interface | M1 go | XML/JSON fixtures, fuzz, fail-safe fallback |
| M3 open snapshot and migrations | M1 go | Import, atomic activation, licence, rollback |
| M4 batch version matching | M3 | Strict identity and version evidence; negative caching |
| M5 proxy/cache/warmer wiring | M2/M4 | Auth isolation, native precedence, generation tests |
| M6 private admin and metrics | M5 | Audit, coverage, kill switch, operator documentation |
| M7 client/scale/security release | M6 | Validation acceptance, version matrix |
| M8 optional second provider | M7 + permission | Approved terms and tested adapter |

Do not implement full feature before M1. M2/M3 may parallelise after agreement on contract. Use small reviewed PRs.

Private authenticated admin API: paginated match/status/coverage, refresh/rematch jobs, settings, verified override/suppression, generation rollback. Existing CSRF, audit, rate limits and single-flight job controls. No public endpoints or secret export. Dashboard separates actual native coverage, external candidates, ambiguous/stale/no data, served enrichment and successful validated client combinations; movies/shows/episodes have separate denominators. Per-item source, timing, variant evidence and reason. Manual overrides expire/review on replacement and never override native markers.

Deploy existing services only. No PMS volume/agent or extra public port. Backup and apply additive migration; OFF initially, import, audit and inspect coverage, activate one validated client/type then expand. Daily refresh with jitter, bounded disk/DB quotas, pause during heavy sync. On failure disable feature/provider/client, retire generation, restore previous good snapshot, preserve original playback. Export redacted traces only. No token in logs or reports. Test restore with encrypted credentials handled by existing backup process.

Out of scope: permanent PMS insertion, fake identity, arbitrary plugin execution, auto-skip without user interaction, unsupported segment types, Cloudflare media proxying, bypass of client restrictions, uploads, title-only matching and universal coverage. Further Pseuplex-style modules require their own ADR.
