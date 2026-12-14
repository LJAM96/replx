package markers

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

const xmlBase = `<?xml version="1.0" encoding="UTF-8"?>` +
	`<MediaContainer size="1" custom="keepme">` +
	`<Video ratingKey="42" duration="3600000" title="Test">` +
	`<Media id="7" duration="3600000"><Part id="8" file="/x.mkv"/></Media>` +
	`<Extras size="0"></Extras></Video></MediaContainer>`

const jsonBase = `{"MediaContainer":{"size":1,"Video":[` +
	`{"ratingKey":"42","duration":3600000,"title":"Test","CustomKeep":123,` +
	`"Media":[{"id":7}]}]}}`

func pocService(mode string) *Service {
	return NewService(StaticOverlay("42", 1000, 61000, 3500000, 3599000, true), mode)
}

func assertWellFormedXML(t *testing.T, body []byte) {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(body))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("transformed XML is malformed: %v\n%s", err, body)
		}
	}
}

func TestTransformXMLEmbedsSyntheticMarkers(t *testing.T) {
	res := pocService(ModeActive).Transform(context.Background(), "42", "text/xml", []byte(xmlBase))
	if !res.Changed || res.Outcome != OutcomeEnriched {
		t.Fatalf("outcome=%s changed=%v", res.Outcome, res.Changed)
	}
	body := string(res.Body)
	for _, want := range []string{
		`<Marker id="replx-intro-1000-61000" type="intro" startTimeOffset="1000" endTimeOffset="61000"><Attributes id="replx-intro-1000-61000"/></Marker>`,
		`<Marker id="replx-credits-3500000-3599000" type="credits" startTimeOffset="3500000" endTimeOffset="3599000" final="1">`,
		`custom="keepme"`, `<Media id="7"`, `<Extras size="0"></Extras>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q in:\n%s", want, body)
		}
	}
	assertWellFormedXML(t, res.Body)
	if len(res.Added) != 2 || res.Added[0] != TypeIntro || res.Added[1] != TypeCredits {
		t.Fatalf("added=%v", res.Added)
	}
}

func TestTransformXMLNativeSuppressesPerType(t *testing.T) {
	native := `<Marker id="99" type="intro" startTimeOffset="500" endTimeOffset="60000"><Attributes id="99" version="4"/></Marker>`
	body := strings.Replace(xmlBase, `<Extras`, native+`<Extras`, 1)
	res := pocService(ModeActive).Transform(context.Background(), "42", "text/xml", []byte(body))
	if !res.Changed {
		t.Fatalf("credits should still be added: outcome=%s", res.Outcome)
	}
	out := string(res.Body)
	if !strings.Contains(out, native) {
		t.Errorf("native intro altered:\n%s", out)
	}
	if n := strings.Count(out, `type="intro"`); n != 1 {
		t.Errorf("intro markers=%d, want exactly the native one", n)
	}
	if n := strings.Count(out, `type="credits"`); n != 1 {
		t.Errorf("credits markers=%d, want 1 synthetic", n)
	}
	assertWellFormedXML(t, res.Body)
}

func TestTransformXMLAllNativeUnchanged(t *testing.T) {
	body := strings.Replace(xmlBase, `<Extras`,
		`<Marker id="1" type="intro" startTimeOffset="1" endTimeOffset="2"></Marker>`+
			`<Marker id="2" type="credits" startTimeOffset="3" endTimeOffset="4" final="1"></Marker><Extras`, 1)
	res := pocService(ModeActive).Transform(context.Background(), "42", "text/xml", []byte(body))
	if res.Changed || res.Outcome != OutcomeNativePresent || string(res.Body) != body {
		t.Fatalf("outcome=%s changed=%v", res.Outcome, res.Changed)
	}
}

func TestTransformXMLEmptyVideo(t *testing.T) {
	body := `<MediaContainer><Video ratingKey="42" duration="5000"/></MediaContainer>`
	svc := NewService(NewStaticSource("42", Segment{Type: TypeIntro, StartMS: 100, EndMS: 1000}), ModeActive)
	res := svc.Transform(context.Background(), "42", "text/xml", []byte(body))
	if !res.Changed {
		t.Fatalf("outcome=%s", res.Outcome)
	}
	out := string(res.Body)
	if !strings.Contains(out, `<Video ratingKey="42" duration="5000"><Marker`) ||
		!strings.Contains(out, `</Marker></Video></MediaContainer>`) {
		t.Fatalf("empty Video not expanded:\n%s", out)
	}
	assertWellFormedXML(t, res.Body)
}

func TestTransformXMLDurationRejectsOverrun(t *testing.T) {
	svc := NewService(NewStaticSource("42",
		Segment{Type: TypeCredits, StartMS: 3500000, EndMS: 3600001, Final: true}), ModeActive)
	res := svc.Transform(context.Background(), "42", "text/xml", []byte(xmlBase))
	if res.Changed || res.Outcome != OutcomeInvalidSegment || string(res.Body) != xmlBase {
		t.Fatalf("outcome=%s changed=%v", res.Outcome, res.Changed)
	}
}

func TestTransformXMLMalformedUnchanged(t *testing.T) {
	body := `<MediaContainer><Video ratingKey="42">`
	res := pocService(ModeActive).Transform(context.Background(), "42", "text/xml", []byte(body))
	if res.Changed || res.Outcome != OutcomeInvalidResponse || string(res.Body) != body {
		t.Fatalf("outcome=%s changed=%v", res.Outcome, res.Changed)
	}
}

func decodeJSONBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		t.Fatalf("transformed JSON is malformed: %v", err)
	}
	return root
}

func firstVideo(t *testing.T, root map[string]any) map[string]any {
	t.Helper()
	mc := root["MediaContainer"].(map[string]any)
	videos := mc["Video"].([]any)
	return videos[0].(map[string]any)
}

func TestTransformJSONEmbedsSyntheticMarkers(t *testing.T) {
	res := pocService(ModeActive).Transform(context.Background(), "42", "application/json", []byte(jsonBase))
	if !res.Changed || res.Outcome != OutcomeEnriched {
		t.Fatalf("outcome=%s changed=%v", res.Outcome, res.Changed)
	}
	video := firstVideo(t, decodeJSONBody(t, res.Body))
	if video["CustomKeep"] != float64(123) {
		t.Fatalf("unknown field lost: %v", video["CustomKeep"])
	}
	markers, ok := video["Marker"].([]any)
	if !ok || len(markers) != 2 {
		t.Fatalf("Marker=%v", video["Marker"])
	}
	intro := markers[0].(map[string]any)
	if intro["id"] != "replx-intro-1000-61000" || intro["type"] != TypeIntro ||
		intro["startTimeOffset"] != float64(1000) || intro["endTimeOffset"] != float64(61000) {
		t.Fatalf("intro=%v", intro)
	}
	if _, present := intro["final"]; present {
		t.Fatalf("non-final intro must omit final, got %v", intro["final"])
	}
	credits := markers[1].(map[string]any)
	if credits["type"] != TypeCredits || credits["final"] != float64(1) {
		t.Fatalf("credits=%v", credits)
	}
}

func TestTransformJSONNativePrecedence(t *testing.T) {
	body := strings.Replace(jsonBase, `"Media"`,
		`"Marker":[{"id":"99","type":"intro","startTimeOffset":500,"endTimeOffset":60000}],"Media"`, 1)
	res := pocService(ModeActive).Transform(context.Background(), "42", "application/json", []byte(body))
	if !res.Changed {
		t.Fatalf("outcome=%s", res.Outcome)
	}
	video := firstVideo(t, decodeJSONBody(t, res.Body))
	markers := video["Marker"].([]any)
	if len(markers) != 2 {
		t.Fatalf("markers=%v", markers)
	}
	if markers[0].(map[string]any)["id"] != "99" {
		t.Fatalf("native intro must stay first/unchanged: %v", markers[0])
	}
	if markers[1].(map[string]any)["type"] != TypeCredits {
		t.Fatalf("second must be synthetic credits: %v", markers[1])
	}
}

func TestTransformJSONMalformedUnchanged(t *testing.T) {
	body := `{"MediaContainer":`
	res := pocService(ModeActive).Transform(context.Background(), "42", "application/json", []byte(body))
	if res.Changed || res.Outcome != OutcomeInvalidResponse || string(res.Body) != body {
		t.Fatalf("outcome=%s changed=%v", res.Outcome, res.Changed)
	}
}

func TestAuditModeReturnsOriginal(t *testing.T) {
	res := pocService(ModeAudit).Transform(context.Background(), "42", "text/xml", []byte(xmlBase))
	if res.Changed || res.Outcome != OutcomeAuditWouldEnrich || string(res.Body) != xmlBase {
		t.Fatalf("outcome=%s changed=%v", res.Outcome, res.Changed)
	}
}

func TestTransformNoMatchAndDisabled(t *testing.T) {
	res := pocService(ModeActive).Transform(context.Background(), "999", "text/xml", []byte(xmlBase))
	if res.Changed || res.Outcome != OutcomeNoMatch {
		t.Fatalf("outcome=%s", res.Outcome)
	}
	res = pocService(ModeOff).Transform(context.Background(), "42", "text/xml", []byte(xmlBase))
	if res.Changed || res.Outcome != OutcomeDisabled {
		t.Fatalf("outcome=%s", res.Outcome)
	}
	res = pocService("bogus").Transform(context.Background(), "42", "text/xml", []byte(xmlBase))
	if res.Changed || res.Outcome != OutcomeDisabled {
		t.Fatalf("unknown mode must degrade to off: outcome=%s changed=%v", res.Outcome, res.Changed)
	}
}

func TestStaticOverlayFiltersInvalid(t *testing.T) {
	// Intro end <= start is dropped; the valid credits segment remains.
	src := StaticOverlay("42", 5000, 1000, 2000, 3000, false)
	overlay, ok := src.Lookup(context.Background(), "42")
	if !ok || len(overlay.Segments) != 1 || overlay.Segments[0].Type != TypeCredits {
		t.Fatalf("overlay=%+v ok=%v", overlay, ok)
	}
	if _, ok := src.Lookup(context.Background(), "43"); ok {
		t.Fatal("mismatched rating key must not resolve")
	}
}

func TestSegmentValidate(t *testing.T) {
	bad := []Segment{
		{Type: "recap", StartMS: 0, EndMS: 10},
		{Type: TypeIntro, StartMS: -1, EndMS: 10},
		{Type: TypeIntro, StartMS: 10, EndMS: 10},
		{Type: TypeIntro, StartMS: 0, EndMS: 10, Final: true},
	}
	for i, seg := range bad {
		if err := seg.Validate(); err == nil {
			t.Errorf("case %d must be invalid: %+v", i, seg)
		}
	}
	good := Segment{Type: TypeCredits, StartMS: 0, EndMS: 10, Final: true}
	if err := good.Validate(); err != nil {
		t.Errorf("valid credits rejected: %v", err)
	}
}

func TestEligible(t *testing.T) {
	cases := []struct {
		name       string
		method     string
		target     string
		rangeHdr   bool
		condHdr    bool
		wantOK     bool
		wantRating string
	}{
		{"complete marker view", "GET", "/library/metadata/42?includeMarkers=1", false, false, true, "42"},
		{"trailing slash", "GET", "/library/metadata/42/?includeMarkers=1", false, false, true, "42"},
		{"missing includeMarkers", "GET", "/library/metadata/42", false, false, false, ""},
		{"includeMarkers=0", "GET", "/library/metadata/42?includeMarkers=0", false, false, false, ""},
		{"head", "HEAD", "/library/metadata/42?includeMarkers=1", false, false, false, ""},
		{"range", "GET", "/library/metadata/42?includeMarkers=1", true, false, false, ""},
		{"conditional", "GET", "/library/metadata/42?includeMarkers=1", false, true, false, ""},
		{"subresource", "GET", "/library/metadata/42/thumb/9?includeMarkers=1", false, false, false, ""},
		{"scrobble", "GET", "/library/metadata/42/:/scrobble?includeMarkers=1", false, false, false, ""},
		{"multi id", "GET", "/library/metadata/42,43?includeMarkers=1", false, false, false, ""},
		{"browse list", "GET", "/library/metadata/?includeMarkers=1", false, false, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.target, nil)
			if tc.rangeHdr {
				r.Header.Set("Range", "bytes=0-1")
			}
			if tc.condHdr {
				r.Header.Set("If-None-Match", `"x"`)
			}
			id, ok := Eligible(r)
			if ok != tc.wantOK || id != tc.wantRating {
				t.Fatalf("Eligible=%q,%v want %q,%v", id, ok, tc.wantRating, tc.wantOK)
			}
		})
	}
}
