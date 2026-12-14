# Providers, storage and matching

## Source contracts

[IntroDB.app](https://introdb.app/) offers open data under ODbL; see [open data documentation](https://api.introdb.app/open-data/). Validate live manifest, export fields, segment vocabulary, licence and attribution before implementation. Snapshot identity/offset/confidence does not itself establish exact edition; runtime evidence may be absent. Keep source and derived records separable, honour attribution and applicable share-alike obligations. No API scraping.

[TheIntroDB.org](https://theintrodb.org/) is distinct. Review current API terms, especially shared library use, caching, quota and distribution; obtain permission before enabling for multiple users. No restricted records in distributable datasets. No third-party calls in playback path, no credentials or library inventory uploads. Adapter carries source version, identity and numbering scheme, segment, interval, evidence, runtime/edition where supplied, update time and explicit absence. Unknown is not no-segment.

## Ingestion

Fetch official manifest and compressed snapshot over TLS from allowlisted host; verify documented hashes and sizes where provided, bound compressed/decompressed size and rows, validate schema, intervals and duplicates. Stream into staged generation using batched DB writes; atomically activate only after validation and index creation. Failed/truncated download retains last good generation. Keep previous generation for rollback; stale beyond configured limit => raw PMS. Daily refresh with jitter; Retry-After and backoff; no quota bypass. Unexpected shrinkage requires review.

## Logical PostgreSQL contract

| Relation | Required fields |
| --- | --- |
| marker_provider_generation | provider, generation ID, manifest hash, imported/source timestamps, licence, count, state |
| marker_provider_segment | generation FK, namespace/ID, movie flag, season/episode/order, type, ordinal, start/end, confidence, submissions, runtime/edition, provenance |
| marker_provider_absence | generation, identity/order/type, explicit absence evidence |
| marker_match | server/item/variant/part key, generation, type, status, candidate FK, source fingerprint, reason, matcher version |
| marker_override | exact item/version/type, verified interval or suppress, audit ref, revision, expiry |
| marker_job | server, job kind, cursor, generation, lease, status, attempt, retry and progress |

Follow existing migration conventions and FKs. Index identity/type/generation and match key. Immutable generations, batched joins, bounded retention; Valkey optional local result cache, PostgreSQL authoritative. Reuse library_items, item_guids, media_variants, media_parts. Prune only local records for deleted/rematched items. No duplicated full library.

## Matching and scale

Movies: exact external identifier, media type and edition evidence. Episodes: provider-defined show ID plus season/episode/order or supported episode ID; resolve parent/grandparent GUIDs, reject ambiguous specials/order, title-only matches and remakes. Validate selected stable media/part IDs, duration and revision. Confidence in timing is not confidence in edition. Snapshot without version evidence defaults audit-only unless independently aligned or manually verified. Single-part/single-version and runtime agreement are necessary checks but not sufficient proof. No linear scaling or combining sources' unrelated starts/ends. Thresholds documented per provider; conflict suppresses. Explicit absence applies only to provider/type and never native data.

Match states: pending, native_present, missing_source, explicit_absence, ambiguous_identity, ambiguous_version, conflict, invalid_interval, eligible, suppressed, stale. Re-evaluate on source generation, item/version change, settings, overrides and matcher revision. Negative caching tied to generation. Incremental jobs, restart-safe cursors, bounded batches, prioritise changed identities without blocking foreground. Full benchmark existing 100k movies, 25k shows, 500k episodes. Distinguish shows from episodes in coverage. No GPU or media downloads.
