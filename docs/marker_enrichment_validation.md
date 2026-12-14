# Marker enrichment validation and P0 runbook

No live compatibility established.

Deploy private test Replx, verify current baseline and ADR 001 routing. Choose authorised disposable media and actual verified timings; capture native intro/credits fixtures with redaction. Inspect actual route/query and XML/JSON, native flags/IDs, markers in queues and decisions. Use one test rating key and one test client, hardcoded overlay only; no providers before P0.

| Case | Evidence |
| --- | --- |
| Control | Direct origin missing marker and Replx OFF match |
| Intro | Native skip button, correct seek and no broken autoplay |
| Credits | Correct skip, final/non-final semantics, preserve post-credit scenes |
| Native | No duplicate or alteration of native marker |
| Routing | Metadata via Replx and media via compliant validated path |
| Bypass | Direct PMS unchanged, record discovery selection |
| Access | Restricted second user cannot see denied item |
| Kill switch | Raw baseline immediately restored, warm cache included |

Test Web then Apple TV/physical target. Repeat cold/warm, direct play, supported transcode, resume and autoplay-next. Record exact client/PMS build, protocol, selected variant, requested paths, button and actual seek, redacted traces and PASS/FAIL/NOT TESTED per type. Compare direct PMS before/after. If no compliant working route, stop. Never bypass entitlement or certificate checks.

## Automated coverage

Golden XML/JSON fixtures with unknown fields, native/bookmarks/missing markers, invalid ranges, overflow, duplicate IDs, ambiguous versions, final flags, multipart and episode order. Fuzz parsers; cap resource use. Integration tests for user isolation, denied requests, raw cache hit/miss and warmer equivalence, generation updates, native precedence, stale fallback, kill switch, gzip, oversized/partial body, conditional requests and cancellation. Import tests for corrupt snapshots, atomic generation, concurrent readers, rollback, restart, rate limiting, retention and permissions. Prove no provider network request in hot path. Existing policy, routing, cache, watch-state and media guards must pass.

## Performance and release

Baseline OFF then AUDIT/ACTIVE on reference 2 vCPU/4 GiB and existing synthetic corpus. Existing overall p95 warm <15 ms and uncached overhead <10 ms remain authoritative; proposed added local match+transform p95 <=5 ms, p99 <=15 ms, lookup p95 <=1 ms. Measure rather than assert. Report CPU, allocation, RSS, throughput, DB load, queue lag and body sizes (1 KiB to oversize), p50/p95/p99 under concurrency. Preserve streaming on other routes; no extra proxy media traffic. Return raw if budget exceeded.

Test Web, Apple TV, iOS/iPadOS, Android TV, Android, LG webOS, Samsung Tizen and desktop where available. Untested clients OFF; do not advertise universal support. Release only after P0 sign-off, provider licence review, regression/scale/security gates, migration and rollback tests, kill switch and published client/version/type support. Opt-in experimental first. No native PMS persistence promised.
