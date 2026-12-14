package playback

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/LJAM96/replx/internal/identity"
	"github.com/LJAM96/replx/internal/policy"
	"github.com/LJAM96/replx/internal/trace"
)

// PartIDFromPath extracts the origin part ID from /library/parts/<id>/....
func PartIDFromPath(path string) string {
	parts := strings.Split(strings.ToLower(path), "/")
	for i := 0; i+2 < len(parts); i++ {
		if parts[i] == "library" && parts[i+1] == "parts" {
			id := strings.SplitN(parts[i+2], "?", 1)[0]
			if id != "" {
				return id
			}
		}
	}
	return ""
}

// EnforcePart implements the raw-part boundary for the spike redirector.
// It returns a substitute part key when the request targets a prohibited
// part while the active session holds an allowed selection (Jodie rule).
// Without session state it reconstructs policy from user, client and part
// (stateless path below) instead of allowing: a database outage or a
// decision-skipping client must never promote a restricted part.
//
// Manifest requests (empty partID) take the manifest consistency check:
// a direct-play session followed by an explicit transcode manifest fails
// closed when the session policy denies transcoding.
func (e *Engine) EnforcePart(r *http.Request, partID, sessionID string) (substituteKey string, deny bool, reason string) {
	if e == nil || e.Store == nil {
		return "", false, ""
	}
	if partID == "" {
		return e.enforceManifest(r, sessionID)
	}
	if sessionID == "" {
		// No session identifier at all (decision-skipping client, lost
		// state): reconstruct from user+client+part rather than allow.
		return e.enforceStateless(r, partID)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	sess, ok, err := e.Store.FindActive(ctx, sessionID)
	if err != nil || !ok {
		return e.enforceStateless(r, partID)
	}
	if deny, reason := e.checkSessionBinding(r, sess); deny {
		return "", true, reason
	}
	if sess.SelectedPartPlexID != "" && partID == sess.SelectedPartPlexID {
		return "", false, ""
	}
	if sess.SelectedPartPlexID != "" && e.sameVariant(ctx, sess, partID) {
		// Same variant, later part file (multi-part media): not a policy
		// violation, just sequential playback.
		return "", false, ""
	}
	if sess.SelectedPartKey != "" {
		return sess.SelectedPartKey, false, "substituted"
	}
	// The session names no usable selection (live negotiation predating
	// persisted selection columns, or evicted index rows): an arbitrary
	// part must never be permitted. Fail closed and force re-negotiation.
	return "", true, DecisionRequired
}

// SessionIdentityMismatch is denied when the request's identity or client
// does not match the session's bound identity/client: a session identifier
// alone is not a bearer capability. Pre-binding sessions (empty stored
// IDs) are grandfathered, and companion remote control across Replx Edge
// remains unsupported in 1.0.
const SessionIdentityMismatch = "POLICY_SESSION_IDENTITY_MISMATCH"

// checkSessionBinding compares the stored session binding against the
// current request. It reports deny=true with the mismatch code when the
// session names an identity or client the request cannot prove.
func (e *Engine) checkSessionBinding(r *http.Request, sess Session) (bool, string) {
	if sess.IdentityID == "" && sess.ClientUUID == "" {
		return false, ""
	}
	token := trace.ExtractToken(r)
	if token == "" {
		return true, SessionIdentityMismatch
	}
	var curIdentity, curClient string
	if e.Identity != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		res := e.Identity.Resolve(ctx, trace.Fingerprint(e.Secret, token), token,
			identity.FromTrace(trace.ExtractClient(r)))
		curIdentity, curClient = res.IdentityID, res.ClientID
	}
	if bindingMismatch(sess.IdentityID, sess.ClientUUID, curIdentity, curClient) {
		return true, SessionIdentityMismatch
	}
	return false, ""
}

// bindingMismatch is pure for unit testing: a session that names an
// identity or client must be proven by the requester. Unknown current
// identity against a bound session mismatches (fail closed), and so does
// an absent current client against a bound one: the requester proves the
// binding or media does not flow. Unbound sessions (both stored empty,
// e.g. pre-binding history) never mismatch.
func bindingMismatch(storedIdentity, storedClient, curIdentity, curClient string) bool {
	if storedIdentity == "" && storedClient == "" {
		return false
	}
	if storedIdentity != "" && storedIdentity != curIdentity {
		return true
	}
	if storedClient != "" && storedClient != curClient {
		return true
	}
	return false
}

// Stateless decision code: the boundary cannot consult negotiation state,
// so the client must negotiate (or re-negotiate) before media flows.
const DecisionRequired = "POLICY_DECISION_REQUIRED"

// enforceStateless reconstructs policy for a sessionless part request
// from user, client and part. Eligible under the resolved effective
// policy it passes with a stateless-allow trace; anything else fails
// closed with POLICY_DECISION_REQUIRED. Database errors fail closed:
// an outage must not promote Jodie's 4K part.
func (e *Engine) enforceStateless(r *http.Request, partID string) (string, bool, string) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	token := trace.ExtractToken(r)
	if token == "" {
		return "", true, DecisionRequired
	}
	variant, ratingKey, ok := e.lookupPart(ctx, partID)
	if !ok {
		return "", true, DecisionRequired
	}
	var identityID, clientUUID string
	if e.Identity != nil {
		res := e.Identity.Resolve(ctx, trace.Fingerprint(e.Secret, token), token,
			identity.FromTrace(trace.ExtractClient(r)))
		identityID, clientUUID = res.IdentityID, res.ClientID
	}
	load := e.LoadPolicy
	if load == nil {
		load = DefaultPolicyLoader(e.DB)
	}
	pol, scope, err := load(ctx, strOrNil(identityID), strOrNil(clientUUID))
	if err != nil {
		e.logDecision("", ratingKey, "", "part_stateless_deny", map[string]any{
			"reason": "policy unavailable",
		})
		return "", true, DecisionRequired
	}
	if _, err := policy.Evaluate(pol, scope, []policy.Variant{variant.toPolicy()}); err != nil {
		e.logDecision("", ratingKey, "", "part_stateless_deny", map[string]any{
			"reason": "stateless ineligible",
		})
		return "", true, DecisionRequired
	}
	e.logDecision("", ratingKey, "", "part_stateless_allow", map[string]any{
		"index": variant.MediaIndex,
	})
	return "", false, ""
}

// lookupPart resolves a part to its variant plus item rating key from the
// owner index. Absent rows read as unknown, never as permitted.
func (e *Engine) lookupPart(ctx context.Context, partPlexID string) (variantSource, string, bool) {
	var v variantSource
	var ratingKey string
	if e.DB == nil || partPlexID == "" {
		return v, "", false
	}
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	err := e.DB.QueryRow(cctx, `SELECT v.media_index, COALESCE(v.plex_media_id,''), v.width, v.height,
		v.bitrate_kbps, v.normalized_dynamic_range, COALESCE(v.video_codec,''), v.audio_channels,
		v.id::text, p.id::text, COALESCE(p.plex_part_id,''), COALESCE(p.plex_key,''), li.rating_key
		FROM media_parts p
		JOIN media_variants v ON v.id = p.media_variant_id
		JOIN library_items li ON li.id = v.library_item_id
		JOIN plex_servers s ON s.id = li.server_id
		WHERE s.enabled AND p.plex_part_id = $1`,
		partPlexID).Scan(&v.MediaIndex, &v.PlexMediaID, &v.Width, &v.Height, &v.BitrateKbps,
		&v.DynamicRange, &v.VideoCodec, &v.AudioChannels, &v.VariantUUID, &v.PartUUID,
		&v.PartPlexID, &v.PartKey, &ratingKey)
	if err != nil {
		return variantSource{}, "", false
	}
	v.PartAvailable = v.PartKey != ""
	return v, ratingKey, true
}

// enforceManifestStateless reconstructs policy for a manifest request
// with no tracked decision session. Current Plex Web starts universal
// transcodes without a prior decision call, so sessionless manifests
// are the norm for that client, not an attack signal. The fallback
// applies the same policy evaluation as enforceStateless (user, client,
// resolved variant, explicit-transcode permission) to the part the
// request itself names: anything unresolvable or ineligible still
// fails closed. What it cannot do is bind to a negotiated selection —
// session-tracked manifests keep the strict binding below, and a
// request naming a different part than its session selected is still
// substituted or denied there.
func (e *Engine) enforceManifestStateless(r *http.Request) (string, bool, string) {
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	q := r.URL.Query()
	// Malformed mediaIndex fails closed, mirroring the session path.
	n := 0
	if mi := q.Get("mediaIndex"); mi != "" {
		parsed, err := strconv.Atoi(mi)
		if err != nil || parsed < 0 {
			return "", true, policy.OriginMismatch
		}
		n = parsed
	}
	partID := PartIDFromPath(q.Get("path"))
	if partID == "" {
		partID = PartIDFromPath(q.Get("key"))
	}
	token := trace.ExtractToken(r)
	if token == "" || partID == "" {
		return "", true, DecisionRequired
	}
	variant, ratingKey, ok := e.lookupPart(ctx, partID)
	if !ok {
		e.logDecision("", "", "", "manifest_stateless_deny", map[string]any{
			"reason": "unresolvable part",
		})
		return "", true, DecisionRequired
	}
	if n != variant.MediaIndex {
		return "", true, policy.OriginMismatch
	}
	if reqRating := q.Get("ratingKey"); reqRating != "" && reqRating != ratingKey {
		return "", true, policy.OriginMismatch
	}
	var identityID, clientUUID string
	if e.Identity != nil {
		res := e.Identity.Resolve(ctx, trace.Fingerprint(e.Secret, token), token,
			identity.FromTrace(trace.ExtractClient(r)))
		identityID, clientUUID = res.IdentityID, res.ClientID
	}
	load := e.LoadPolicy
	if load == nil {
		load = DefaultPolicyLoader(e.DB)
	}
	pol, scope, err := load(ctx, strOrNil(identityID), strOrNil(clientUUID))
	if err != nil {
		e.logDecision("", ratingKey, "", "manifest_stateless_deny", map[string]any{
			"reason": "policy unavailable",
		})
		return "", true, DecisionRequired
	}
	// Explicit transcode (directPlay=0&directStream=0) under a
	// transcode-denying policy fails closed, as in the session path.
	// Variant Playability is unknown here, so Evaluate alone would
	// not apply the transcode rule.
	if q.Get("directPlay") == "0" && q.Get("directStream") == "0" &&
		pol.AllowTranscode.Normalize() == policy.Deny {
		e.logDecision("", ratingKey, "", "manifest_stateless_deny", map[string]any{
			"reason": "transcode forbidden",
		})
		return "", true, "POLICY_TRANSCODE_FORBIDDEN"
	}
	if _, err := policy.Evaluate(pol, scope, []policy.Variant{variant.toPolicy()}); err != nil {
		e.logDecision("", ratingKey, "", "manifest_stateless_deny", map[string]any{
			"reason": "stateless ineligible",
		})
		return "", true, DecisionRequired
	}
	e.logDecision("", ratingKey, "", "manifest_stateless_allow", map[string]any{
		"index": variant.MediaIndex,
	})
	return "", false, ""
}

// enforceManifest guards the manifest boundary against clients that retry
// around the negotiated decision. Every source-defining parameter is bound
// to the recorded selection:
//   - the manifest's title (path/key rating key) must equal the negotiated
//     rating key;
//   - an explicit transcode request (directPlay=0&directStream=0) fails
//     closed in every session mode when the stored policy denies
//     transcoding;
//   - the media variant must equal the negotiated index; a missing
//     mediaIndex defaults to the PMS default of 0, and a stored index
//     below 0 (unreconstructable selection) denies.
//
// Anything else fails closed. Sessionless manifests take the
// stateless reconstruction in enforceManifestStateless instead.
func (e *Engine) enforceManifest(r *http.Request, sessionID string) (string, bool, string) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	sess, ok, err := e.Store.FindActive(ctx, sessionID)
	if err != nil || !ok {
		// No tracked session (decision-skipping client, evicted or
		// expired state): reconstruct policy statelessly from the
		// request's own part and parameters. Unresolvable or
		// ineligible requests still fail closed there.
		return e.enforceManifestStateless(r)
	}
	if deny, reason := e.checkSessionBinding(r, sess); deny {
		return "", true, reason
	}
	// The manifest must target the negotiated title: a session negotiated
	// for one rating key must never authorize another title's manifest.
	if reqRating := trace.ExtractRatingKey(r); reqRating != "" && reqRating != sess.RatingKey {
		return "", true, policy.OriginMismatch
	}
	// An explicit transcode retry fails closed under a transcode-denying
	// policy in every session mode: a directStream session is not a
	// license to transcode.
	q := r.URL.Query()
	if q.Get("directPlay") == "0" && q.Get("directStream") == "0" {
		var stored struct {
			AllowTranscode string `json:"allowTranscode"`
		}
		if len(sess.EffectivePolicy) > 0 {
			_ = json.Unmarshal(sess.EffectivePolicy, &stored)
		}
		if strings.EqualFold(stored.AllowTranscode, "deny") {
			return "", true, "POLICY_TRANSCODE_FORBIDDEN"
		}
	}
	// The manifest must stay on the negotiated variant: a client that
	// re-requests a different mediaIndex after the decision is retrying
	// around negotiation. A missing mediaIndex defaults to the PMS
	// default of 0; malformed values fail closed too: a policy-critical
	// value that cannot be parsed cannot be proven safe.
	if sess.SelectedMediaIndex < 0 {
		return "", true, DecisionRequired
	}
	n := 0
	if mi := q.Get("mediaIndex"); mi != "" {
		var err error
		n, err = strconv.Atoi(mi)
		if err != nil || n < 0 {
			return "", true, policy.OriginMismatch
		}
	}
	if n != sess.SelectedMediaIndex {
		return "", true, policy.OriginMismatch
	}
	return "", false, ""
}

// sameVariant reports whether a requested part belongs to the session's
// selected variant (multi-part playback), via the owner index. Unknown
// parts read as different: substitution, not silent permission.
// Live-negotiated sessions carry no index UUIDs, so they compare the
// recorded media index and title instead.
func (e *Engine) sameVariant(ctx context.Context, sess Session, partPlexID string) bool {
	if e.DB == nil || partPlexID == "" {
		return false
	}
	if sess.SelectedVariantID != "" {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var variantID string
		err := e.DB.QueryRow(cctx, `SELECT v.id::text FROM media_parts p
		JOIN media_variants v ON v.id = p.media_variant_id
		JOIN library_items li ON li.id = v.library_item_id
		JOIN plex_servers s ON s.id = li.server_id
		WHERE s.enabled AND p.plex_part_id = $1 AND li.rating_key = $2`,
			partPlexID, sess.RatingKey).Scan(&variantID)
		if err != nil {
			return false
		}
		return variantID == sess.SelectedVariantID
	}
	if sess.SelectedMediaIndex < 0 || sess.RatingKey == "" {
		return false
	}
	v, ratingKey, ok := e.lookupPart(ctx, partPlexID)
	if !ok {
		return false
	}
	return ratingKey == sess.RatingKey && v.MediaIndex == sess.SelectedMediaIndex
}

// EndSession closes open playback sessions for a Plex session ID.
// Best-effort: stop verbs must never break the proxied control flow.
func (e *Engine) EndSession(r *http.Request) {
	if e == nil || e.Store == nil {
		return
	}
	sessionID := trace.ExtractSession(r)
	if sessionID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	_ = e.Store.EndSession(ctx, sessionID)
}
