# ADR 002: Remote marker enrichment

Status: proposed; gated post Production 1.0 extension. Existing ADR 001 and production acceptance remain unchanged.

A remote PMS owner may have only HTTPS/API access. A live experiment on PMS 1.43.6.11212 returned HTTP 400 for an intro marker POST but HTTP 200 for a bookmark, subsequently visible in metadata. This does not establish that undocumented alternatives are impossible; it does establish that we cannot depend on native marker creation. Existing [Plex Sync](https://github.com/TheIntroDB/plex-sync) and [MarkerEditorForPlex](https://github.com/danrahn/MarkerEditorForPlex) write the Plex database.

## Decision

Implement an optional, bounded metadata response enrichment module in Go. [Pseuplex](https://github.com/lufinkey/pseuplex) is architectural inspiration, not a dependency or proof of marker compatibility. No second proxy/runtime, arbitrary plugin execution, origin DB writes, host agent, native marker POST or owner-token substitution. Plex remains authoritative for identity, authorisation, media, native markers and watch state. Synthetic markers are local response overlays, not persistent PMS changes. Clients bypassing Replx receive original data. Custom Server Access URLs may advertise the proxy if owner settings permit; cannot guarantee selection. Retain direct-origin media routing and existing Cloudflare bulk-media restrictions. No entitlement bypass.

Primary source IntroDB.app open snapshots. TheIntroDB.org is distinct; disabled for shared deployments until documented permission for scale, caching and distribution. No uploads. Default OFF.

## Go/no-go

Prove native skip UI and accurate seek using one authorised disposable item and manually verified timestamps, through Plex Web and a target physical client. Capture actual native marker shapes and requested routes. Test intro and final/non-final credits independently; never infer compatibility from HTTP success. Record compliant media routing, bypass, native precedence and watch/next-episode behaviour. If only some clients/types work, restrict support. If none work, stop native-client enrichment. See [validation](marker_enrichment_validation.md). Custom player/browser extension is a separate fallback. Existing origin and security failures retain their semantics; enrichment failures return original authorised metadata.
