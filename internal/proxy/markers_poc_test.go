package proxy

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/LJAM96/replx/internal/cache"
	"github.com/LJAM96/replx/internal/logging"
	"github.com/LJAM96/replx/internal/markers"
	"github.com/LJAM96/replx/internal/metrics"
	"github.com/LJAM96/replx/internal/trace"
)

const markerXMLBody = `<?xml version="1.0" encoding="UTF-8"?>` +
	`<MediaContainer size="1"><Video ratingKey="42" duration="3600000">` +
	`<Media id="7" duration="3600000"></Media></Video></MediaContainer>`

const markerJSONBody = `{"MediaContainer":{"size":1,"Video":[` +
	`{"ratingKey":"42","duration":3600000,"Media":[{"id":7}]}]}}`

func markerPOCService(mode string) *markers.Service {
	return markers.NewService(
		markers.StaticOverlay("42", 1000, 61000, 3500000, 3599000, true), mode)
}

func markerOrigin(t *testing.T, hits *int, contentType, body string) *httptest.Server {
	t.Helper()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*hits++
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(origin.Close)
	return origin
}

func markerRequest() *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/library/metadata/42?includeMarkers=1", nil)
	req.Header.Set("X-Plex-Token", "user-a-token")
	return req
}

// TestMarkerPOCOriginAndCacheDelivery is the M1 wiring gate: the origin
// path enriches before headers commit, the cache stores only raw bytes,
// and a cache hit re-applies the overlay on delivery.
func TestMarkerPOCOriginAndCacheDelivery(t *testing.T) {
	const secret = "test-secret-key-for-beta-slice-0123456789"
	hits := 0
	origin := markerOrigin(t, &hits, "text/xml", markerXMLBody)
	mem := cache.NewMemory()
	var logs bytes.Buffer
	var reg metrics.Registry
	h, err := New(Options{OriginBase: origin.URL, IngressMode: "direct",
		Logger: logging.New(&logs), Secret: secret, Metrics: &reg, Cache: mem,
		Markers: markerPOCService(markers.ModeActive)})
	if err != nil {
		t.Fatal(err)
	}
	get := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, markerRequest())
		return rec
	}

	first := get()
	body := first.Body.String()
	if !strings.Contains(body, `type="intro"`) || !strings.Contains(body, `type="credits"`) {
		t.Fatalf("origin response not enriched:\n%s", body)
	}
	if first.Header().Get(CacheHeader) != "miss" || hits != 1 {
		t.Fatalf("first must miss: cache=%s hits=%d", first.Header().Get(CacheHeader), hits)
	}
	if got := first.Header().Get("ETag"); got != "" {
		t.Fatalf("stale ETag survived enrichment: %q", got)
	}
	if got := first.Header().Get("Content-Length"); got != strconv.Itoa(len(body)) {
		t.Fatalf("Content-Length=%q want %d", got, len(body))
	}
	if got := first.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("enriched response must be no-store, got %q", got)
	}

	// The cache entry must hold raw origin bytes only.
	fp := trace.Fingerprint(secret, "user-a-token")
	key := cache.RequestKeyGen("tok:"+fp, "metadata", markerRequest(), 0, 0)
	entry, ok, err := mem.Get(context.Background(), key)
	if err != nil || !ok {
		t.Fatalf("cache entry missing: ok=%v err=%v key=%s", ok, err, key)
	}
	if string(entry.Body) != markerXMLBody {
		t.Fatalf("cache must store raw bytes, got:\n%s", entry.Body)
	}

	second := get()
	if second.Header().Get(CacheHeader) != "hit" || hits != 1 {
		t.Fatalf("second must hit without origin: cache=%s hits=%d", second.Header().Get(CacheHeader), hits)
	}
	if second.Body.String() != body {
		t.Fatalf("warm hit must re-apply overlay:\n%s", second.Body.String())
	}
	if got := reg.Snapshot().MarkerOutcomes[markers.OutcomeEnriched]; got != 2 {
		t.Fatalf("enriched outcomes=%d want 2", got)
	}
	if strings.Contains(logs.String(), "user-a-token") {
		t.Fatal("raw token leaked to logs")
	}
}

func TestMarkerPOCAuditAndOffLeaveBytesUntouched(t *testing.T) {
	const secret = "test-secret-key-for-beta-slice-0123456789"
	for _, tc := range []struct {
		name    string
		service *markers.Service
		outcome string
	}{
		{"audit", markerPOCService(markers.ModeAudit), markers.OutcomeAuditWouldEnrich},
		{"off", markerPOCService(markers.ModeOff), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits := 0
			origin := markerOrigin(t, &hits, "text/xml", markerXMLBody)
			var reg metrics.Registry
			h, err := New(Options{OriginBase: origin.URL, IngressMode: "direct",
				Secret: secret, Metrics: &reg, Cache: cache.NewMemory(), Markers: tc.service})
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, markerRequest())
			if rec.Body.String() != markerXMLBody {
				t.Fatalf("body altered:\n%s", rec.Body.String())
			}
			if got := reg.Snapshot().MarkerOutcomes[tc.outcome]; tc.outcome != "" && got != 1 {
				t.Fatalf("outcome %s count=%d want 1", tc.outcome, got)
			}
		})
	}
}

func TestMarkerPOCOversizeBypassesWithFullBody(t *testing.T) {
	const secret = "test-secret-key-for-beta-slice-0123456789"
	hits := 0
	origin := markerOrigin(t, &hits, "text/xml", markerXMLBody)
	var reg metrics.Registry
	h, err := New(Options{OriginBase: origin.URL, IngressMode: "direct",
		Secret: secret, Metrics: &reg, Cache: cache.NewMemory(),
		Markers: markerPOCService(markers.ModeActive), MarkersMaxBodyBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, markerRequest())
	if rec.Body.String() != markerXMLBody {
		t.Fatalf("oversize body must stream untouched:\n%s", rec.Body.String())
	}
	if got := reg.Snapshot().MarkerOutcomes[markers.OutcomeBypassOversize]; got != 1 {
		t.Fatalf("oversize outcome=%d want 1", got)
	}
}

func TestMarkerPOCRequiresCompleteMarkerView(t *testing.T) {
	const secret = "test-secret-key-for-beta-slice-0123456789"
	hits := 0
	origin := markerOrigin(t, &hits, "text/xml", markerXMLBody)
	h, err := New(Options{OriginBase: origin.URL, IngressMode: "direct",
		Secret: secret, Cache: cache.NewMemory(), Markers: markerPOCService(markers.ModeActive)})
	if err != nil {
		t.Fatal(err)
	}
	// No includeMarkers: a summary without markers proves nothing.
	req := httptest.NewRequest(http.MethodGet, "/library/metadata/42", nil)
	req.Header.Set("X-Plex-Token", "user-a-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Body.String() != markerXMLBody {
		t.Fatalf("request without includeMarkers must bypass:\n%s", rec.Body.String())
	}
}

// TestMarkerPOCCacheOversizeBypasses primes a raw cache entry larger
// than the configured cap: delivery must serve it untouched.
func TestMarkerPOCCacheOversizeBypasses(t *testing.T) {
	const secret = "test-secret-key-for-beta-slice-0123456789"
	hits := 0
	origin := markerOrigin(t, &hits, "text/xml", markerXMLBody)
	mem := cache.NewMemory()
	var reg metrics.Registry
	h, err := New(Options{OriginBase: origin.URL, IngressMode: "direct",
		Secret: secret, Metrics: &reg, Cache: mem,
		Markers: markerPOCService(markers.ModeActive), MarkersMaxBodyBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	fp := trace.Fingerprint(secret, "user-a-token")
	key := cache.RequestKeyGen("tok:"+fp, "metadata", markerRequest(), 0, 0)
	if err := mem.Set(context.Background(), key, cache.Entry{
		Status: http.StatusOK, ContentType: "text/xml", Body: []byte(markerXMLBody),
	}, time.Minute); err != nil {
		t.Fatal(err)
	}
	h.grants.Grant(fp, key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, markerRequest())
	if rec.Body.String() != markerXMLBody {
		t.Fatalf("oversize cache entry must serve raw:\n%s", rec.Body.String())
	}
	if hits != 0 {
		t.Fatalf("origin hits=%d want 0 (cache delivery)", hits)
	}
	if got := reg.Snapshot().MarkerOutcomes[markers.OutcomeBypassOversize]; got != 1 {
		t.Fatalf("oversize outcome=%d want 1", got)
	}
}

func TestMarkerPOCJSONOrigin(t *testing.T) {
	const secret = "test-secret-key-for-beta-slice-0123456789"
	hits := 0
	origin := markerOrigin(t, &hits, "application/json", markerJSONBody)
	h, err := New(Options{OriginBase: origin.URL, IngressMode: "direct",
		Secret: secret, Cache: cache.NewMemory(), Markers: markerPOCService(markers.ModeActive)})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, markerRequest())
	body := rec.Body.String()
	if !strings.Contains(body, `"Marker"`) || !strings.Contains(body, `"type":"intro"`) {
		t.Fatalf("JSON response not enriched:\n%s", body)
	}
	if got := rec.Header().Get("Content-Length"); got != strconv.Itoa(len(body)) {
		t.Fatalf("Content-Length=%q want %d", got, len(body))
	}
}
