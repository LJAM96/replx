# Marker enrichment POC (M1) runbook

Status: experimental proof of concept for ADR 002 milestone M1. Default off. This is not a production feature: no provider, importer, matcher, persistence or admin surface exists yet, and none may be built until this POC passes in a real client (see [delivery plan](marker_enrichment_delivery.md)).

## What the POC does

With `REPLX_EDGE_MARKERS_MODE=active`, Replx Edge overlays manually verified intro/credits markers onto authorised single-item metadata responses (`GET /library/metadata/{ratingKey}`) that carry a complete native marker view (`includeMarkers=1`). The overlay is a local response transformation only: Plex is never written to, synthetic markers are never forwarded to mutation routes, and the user cache always stores the raw origin response (the overlay is re-applied per delivery, so `off` bypasses even a warm entry).

Rules enforced in `internal/markers` and the proxy:

- Native markers always win, per type: a native intro suppresses the synthetic intro but not synthetic credits, and vice versa. Bookmarks and unknown fields are preserved (XML byte-for-byte outside the splice point; JSON semantically, numbers exact).
- Candidates must satisfy `0 <= start < end <= duration` when the item duration is known, must not overlap each other, and intros are never final. Invalid, malformed, oversize (> `REPLX_EDGE_MARKERS_MAX_BODY_BYTES`, default 8 MiB) or unsupported-encoding bodies are served byte-for-byte unchanged.
- HEAD, conditional/range requests, browse/search lists, sub-resources (`thumb`, `:/scrobble`, ...), multi-id requests, errors and non-200 responses bypass entirely.
- Enriched responses get a recomputed `Content-Length`, stale `ETag`/`Last-Modified`/`Content-Encoding` removed, and `Cache-Control: no-store`.
- Synthetic marker ids are deterministic (`replx-<type>-<start>-<end>`) and cannot collide with numeric PMS ids. They are visible in View XML; that is expected for the POC.

Every eligible delivery records a bounded outcome in the gateway log field `markers=` and the `replx_edge_marker_outcomes_total{outcome}` counter: `enriched`, `audit_would_enrich`, `native_present`, `no_match`, `invalid_segment`, `invalid_response`, `unsupported_representation`, `bypass_oversize`, `bypass_read_error`.

## Configuration

Set in `.env` (see `deploy/.env.example`) and restart the service. Times are integer milliseconds; convert `mm:ss.mmm` by hand (e.g. `01:02.500` = `62500`).

| Variable | Meaning |
| --- | --- |
| `REPLX_EDGE_MARKERS_MODE` | `off` (default), `audit` or `active` |
| `REPLX_EDGE_MARKERS_POC_RATING_KEY` | The one item rating key (from View XML or the metadata request URL) |
| `REPLX_EDGE_MARKERS_POC_INTRO_START_MS` / `_INTRO_END_MS` | Verified intro interval; leave `0`/`0` to disable |
| `REPLX_EDGE_MARKERS_POC_CREDITS_START_MS` / `_CREDITS_END_MS` | Verified credits interval |
| `REPLX_EDGE_MARKERS_POC_CREDITS_FINAL` | `true` only if credits run to the end of the file |

## Test procedure (Plex Web)

Prerequisites: a private Replx deployment routing a real PMS, baseline playback working with markers off, one authorised disposable item whose intro and credits timestamps you have verified by playing it (players report position; write the times down before configuring anything).

1. Baseline (mode `off`): play the item in Plex Web. Confirm no skip button appears for the missing marker and direct/manual seek behaves normally.
2. Audit (mode `audit`, restart): play the item again. Confirm playback is unchanged, then check the gateway logs for `markers=audit_would_enrich` (or `native_present` if PMS already has that marker). If no `markers=` line appears at all, inspect the browser devtools Network tab: the POC only engages when the metadata request carries `includeMarkers=1`. Record whether Plex Web sends it — that is a required M1 finding, not a bug to work around by rewriting queries yet.
3. Active (mode `active`, restart): play from the beginning. Expect the native Skip Intro button at the configured intro start; activating it must seek to the configured intro end. Near the end, expect Skip Credits; if `CREDITS_FINAL=true`, Web may offer next-episode/autoplay behaviour instead of a plain seek — record which. Repeat once from cache (second play) to confirm identical behaviour.
4. Native precedence: if PMS has a native marker for the item (or use a second item for the same rating key slot after reconfiguring), confirm it is unchanged and not duplicated in View XML.
5. Kill switch: set mode `off`, restart, play again (including a repeat play that hits the warm cache). Confirm the exact baseline behaviour returns.

## Evidence to report back

Record PASS/FAIL per case with exact Plex Web and PMS build versions: baseline, intro button + seek landing point, credits button/final behaviour, native precedence, warm-cache repeat, kill switch. Note whether the metadata request carried `includeMarkers=1`, the selected media version, and any redacted `Marker` elements from View XML (ids/times only; no tokens or URLs with credentials). If the skip button never appears, report the audit outcome line and the devtools finding from step 2 — that decides the next design step (query amendment vs stopping native-client enrichment per ADR 002).

## Limitations and gates

- One hardcoded rating key, Web client only, intros/credits only. Untested clients and types stay off; do not advertise support beyond what M1 proves.
- The XML splice appends markers just before `</Video>`; if a client proves order-sensitive, that is an M2 transformer fix informed by the capture, not a reason to guess now.
- No IntroDB/TheIntroDB.org polling, uploads, scraping or licence work happens in this milestone (M3/M8 remain gated on M1 plus licence review).
- Kill switch is configuration + restart. There is deliberately no runtime toggle or admin endpoint until M6.
