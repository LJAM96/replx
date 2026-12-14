// Package markers implements the bounded metadata response overlay from
// ADR 002 (docs/adr_002_marker_enrichment.md).
//
// This is the M1 proof-of-concept slice only: a hardcoded, manually
// verified overlay for one rating key, merged into authorised
// single-item metadata responses that already carry a complete native
// marker view (includeMarkers=1). There is no provider, importer,
// matcher, persistence or admin surface yet; those milestones (M3-M6)
// stay gated on this POC passing against a real client.
//
// Fail-safe contract: every failure returns the original body unchanged.
// Native markers always win per type. No network access happens here.
package markers

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
)

// Segment types eligible for enrichment. Recaps, previews and commercial
// markers are out of scope until separate client evidence exists.
const (
	TypeIntro   = "intro"
	TypeCredits = "credits"
)

// Modes mirror the proposed configuration in
// docs/marker_enrichment_implementation.md.
const (
	ModeOff    = "off"
	ModeAudit  = "audit"
	ModeActive = "active"
)

// Outcomes are the bounded label set for the replx_edge_marker_outcomes_total
// counter and the gateway log field. Never label with user or item data.
const (
	OutcomeDisabled          = "disabled"
	OutcomeEnriched          = "enriched"
	OutcomeAuditWouldEnrich  = "audit_would_enrich"
	OutcomeNativePresent     = "native_present"
	OutcomeNoMatch           = "no_match"
	OutcomeInvalidSegment    = "invalid_segment"
	OutcomeInvalidResponse   = "invalid_response"
	OutcomeUnsupported       = "unsupported_representation"
	OutcomeBypassOversize    = "bypass_oversize"
	OutcomeBypassReadError   = "bypass_read_error"
	OutcomeBypassUnsupported = "bypass_unsupported_encoding"
)

// DefaultMaxBodyBytes caps the decoded candidate body considered for
// transformation (ADR: 8 MiB or less). Larger bodies bypass untouched.
const DefaultMaxBodyBytes = 8 << 20

// Segment is one candidate intro/credits interval in milliseconds,
// matching the native Marker startTimeOffset/endTimeOffset shape.
type Segment struct {
	Type    string
	StartMS int64
	EndMS   int64
	// Final mirrors the native final flag (credits running to the end
	// of the file). Intros are never final.
	Final bool
}

// Validate enforces 0 <= start < end and the POC type rules.
func (s Segment) Validate() error {
	switch s.Type {
	case TypeIntro:
		if s.Final {
			return fmt.Errorf("markers: intro segment must not be final")
		}
	case TypeCredits:
	default:
		return fmt.Errorf("markers: unsupported segment type %q", s.Type)
	}
	if s.StartMS < 0 {
		return fmt.Errorf("markers: segment start %d is negative", s.StartMS)
	}
	if s.EndMS <= s.StartMS {
		return fmt.Errorf("markers: segment end %d must exceed start %d", s.EndMS, s.StartMS)
	}
	return nil
}

// SyntheticID is the stable, collision-free ID carried by overlaid
// markers. PMS ids are numeric, so the prefix can never collide with a
// native marker. Synthetic markers are a local response overlay only;
// they are never forwarded to mutation routes.
func SyntheticID(s Segment) string {
	return fmt.Sprintf("replx-%s-%d-%d", s.Type, s.StartMS, s.EndMS)
}

// Overlay is the prevalidated candidate set for one item.
type Overlay struct {
	RatingKey string
	Segments  []Segment
}

// Source resolves prevalidated overlays. Implementations must be local
// and bounded: no external network calls during request processing.
type Source interface {
	Lookup(ctx context.Context, ratingKey string) (Overlay, bool)
}

// StaticSource serves one hardcoded overlay (the M1 POC).
type StaticSource struct {
	overlay Overlay
}

// NewStaticSource returns a source for ratingKey holding only the
// segments that pass Segment.Validate.
func NewStaticSource(ratingKey string, segments ...Segment) *StaticSource {
	valid := make([]Segment, 0, len(segments))
	for _, seg := range segments {
		if err := seg.Validate(); err == nil {
			valid = append(valid, seg)
		}
	}
	return &StaticSource{overlay: Overlay{RatingKey: ratingKey, Segments: valid}}
}

// StaticOverlay builds the POC source from the REPLX_EDGE_MARKERS_POC_*
// settings. Zero/unset intervals fail validation inside NewStaticSource
// and are dropped, so configuring only an intro leaves credits empty.
func StaticOverlay(ratingKey string, introStartMS, introEndMS, creditsStartMS, creditsEndMS int64, creditsFinal bool) *StaticSource {
	return NewStaticSource(ratingKey,
		Segment{Type: TypeIntro, StartMS: introStartMS, EndMS: introEndMS},
		Segment{Type: TypeCredits, StartMS: creditsStartMS, EndMS: creditsEndMS, Final: creditsFinal},
	)
}

// Lookup returns the overlay when ratingKey matches exactly.
func (s *StaticSource) Lookup(ctx context.Context, ratingKey string) (Overlay, bool) {
	if s == nil || ctx.Err() != nil || s.overlay.RatingKey == "" ||
		s.overlay.RatingKey != ratingKey || len(s.overlay.Segments) == 0 {
		return Overlay{}, false
	}
	return s.overlay, true
}

// Result is the outcome of one Transform call. Body is always safe to
// serve: on any failure it is the untouched input.
type Result struct {
	Body    []byte
	Changed bool
	Outcome string
	Added   []string
}

// Service applies overlays to metadata response bodies.
type Service struct {
	source Source
	mode   string
}

// NewService returns a Service for mode. Unknown modes degrade to off.
func NewService(source Source, mode string) *Service {
	switch mode {
	case ModeAudit, ModeActive:
	default:
		mode = ModeOff
	}
	return &Service{source: source, mode: mode}
}

// Mode reports the effective mode.
func (s *Service) Mode() string {
	if s == nil {
		return ModeOff
	}
	return s.mode
}

// Transform merges absent marker types from the overlay for ratingKey
// into body. Audit mode computes the same merge decision but always
// returns the original body.
func (s *Service) Transform(ctx context.Context, ratingKey, contentType string, body []byte) Result {
	unchanged := func(outcome string) Result {
		return Result{Body: body, Outcome: outcome}
	}
	if s == nil || s.mode == ModeOff || s.source == nil {
		return unchanged(OutcomeDisabled)
	}
	overlay, ok := s.source.Lookup(ctx, ratingKey)
	if !ok || ctx.Err() != nil {
		return unchanged(OutcomeNoMatch)
	}

	rep, ok := representation(contentType, body)
	if !ok {
		return unchanged(OutcomeUnsupported)
	}
	inspect := inspectXML
	apply := applyXML
	if rep == "json" {
		inspect = inspectJSON
		apply = applyJSON
	}
	existing, durationMS, found, err := inspect(body)
	if err != nil || !found {
		return unchanged(OutcomeInvalidResponse)
	}

	candidates, nativeSuppressed := filterSegments(overlay.Segments, existing, durationMS)
	if len(candidates) == 0 {
		if nativeSuppressed {
			return unchanged(OutcomeNativePresent)
		}
		return unchanged(OutcomeInvalidSegment)
	}
	if s.mode == ModeAudit {
		return unchanged(OutcomeAuditWouldEnrich)
	}
	merged, err := apply(body, candidates)
	if err != nil {
		return unchanged(OutcomeInvalidResponse)
	}
	added := make([]string, 0, len(candidates))
	for _, seg := range candidates {
		added = append(added, seg.Type)
	}
	return Result{Body: merged, Changed: true, Outcome: OutcomeEnriched, Added: added}
}

// filterSegments keeps valid candidates whose type has no native marker,
// that fit the item duration when known, and that do not overlap an
// already accepted candidate. The second result reports whether a
// native marker suppressed at least one candidate.
func filterSegments(segments []Segment, existing map[string]bool, durationMS int64) ([]Segment, bool) {
	var out []Segment
	nativeSuppressed := false
	for _, seg := range segments {
		if err := seg.Validate(); err != nil {
			continue
		}
		if existing[seg.Type] {
			nativeSuppressed = true
			continue
		}
		if durationMS > 0 && seg.EndMS > durationMS {
			continue
		}
		overlap := false
		for _, kept := range out {
			if seg.StartMS < kept.EndMS && kept.StartMS < seg.EndMS {
				overlap = true
				break
			}
		}
		if overlap {
			continue
		}
		out = append(out, seg)
	}
	return out, nativeSuppressed
}

// representation resolves json vs xml from Content-Type, falling back
// to sniffing the first non-space byte when the header is absent.
func representation(contentType string, body []byte) (string, bool) {
	ct := strings.ToLower(contentType)
	switch {
	case strings.Contains(ct, "json"):
		return "json", true
	case strings.Contains(ct, "xml"):
		return "xml", true
	case ct != "":
		return "", false
	}
	trimmed := bytes.TrimLeft(body, " \t\r\n")
	switch {
	case len(trimmed) == 0:
		return "", false
	case trimmed[0] == '{':
		return "json", true
	case trimmed[0] == '<':
		return "xml", true
	}
	return "", false
}

// Eligible reports whether r is an authorised single-item metadata
// request carrying a complete native marker view. Only GET
// /library/metadata/{single ratingKey} with includeMarkers=1 qualifies:
// browse lists, sub-resources (thumb, scrobble, ...), HEAD, conditional
// and range requests all bypass. A missing marker section in a summary
// response is not evidence, hence the includeMarkers requirement.
func Eligible(r *http.Request) (string, bool) {
	if r == nil || r.Method != http.MethodGet {
		return "", false
	}
	if r.Header.Get("Range") != "" {
		return "", false
	}
	for name := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "if-") {
			return "", false
		}
	}
	if r.URL.Query().Get("includeMarkers") != "1" {
		return "", false
	}
	parts := strings.Split(strings.TrimSuffix(r.URL.Path, "/"), "/")
	if len(parts) != 4 || parts[0] != "" ||
		!strings.EqualFold(parts[1], "library") || !strings.EqualFold(parts[2], "metadata") {
		return "", false
	}
	id := parts[3]
	if id == "" || strings.Contains(id, ",") {
		return "", false
	}
	return id, true
}
