package markers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

// The JSON transform is semantic (ADR-allowed): decode with
// json.Number preserved, append Marker objects to the first Video's
// Marker list, and re-encode. Unknown fields survive semantically;
// key order does not, which JSON clients do not depend on.
// Numbers stay exact via UseNumber.

func decodeJSON(body []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var root map[string]any
	if err := dec.Decode(&root); err != nil {
		return nil, err
	}
	// Trailing data after the document means this is not one response.
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("markers: trailing JSON value")
		}
		return nil, err
	}
	return root, nil
}

// videoObject returns MediaContainer and its first Video object.
// Plex emits Video as a list, but a single object form is tolerated.
func videoObject(root map[string]any) (map[string]any, map[string]any, bool) {
	mc, ok := root["MediaContainer"].(map[string]any)
	if !ok {
		return nil, nil, false
	}
	switch v := mc["Video"].(type) {
	case []any:
		if len(v) == 0 {
			return mc, nil, false
		}
		obj, ok := v[0].(map[string]any)
		return mc, obj, ok
	case map[string]any:
		return mc, v, true
	}
	return mc, nil, false
}

// markerList normalises the Marker value (list, single object or
// absent) into a slice view of native marker objects.
func markerList(video map[string]any) []any {
	switch v := video["Marker"].(type) {
	case []any:
		return v
	case map[string]any:
		return []any{v}
	}
	return nil
}

// jsonInt64 reads integer-ish JSON values (number or numeric string).
func jsonInt64(v any) (int64, bool) {
	switch n := v.(type) {
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return i, true
		}
		f, err := n.Float64()
		if err == nil {
			return int64(f), true
		}
	case string:
		if i, err := strconv.ParseInt(n, 10, 64); err == nil {
			return i, true
		}
	}
	return 0, false
}

func inspectJSON(body []byte) (map[string]bool, int64, bool, error) {
	root, err := decodeJSON(body)
	if err != nil {
		return nil, 0, false, err
	}
	_, video, ok := videoObject(root)
	if !ok {
		return nil, 0, false, nil
	}
	existing := map[string]bool{}
	for _, item := range markerList(video) {
		if m, ok := item.(map[string]any); ok {
			if typ, ok := m["type"].(string); ok && typ != "" {
				existing[typ] = true
			}
		}
	}
	var durationMS int64
	if ms, ok := jsonInt64(video["duration"]); ok && ms > 0 {
		durationMS = ms
	}
	return existing, durationMS, true, nil
}

func applyJSON(body []byte, segments []Segment) ([]byte, error) {
	root, err := decodeJSON(body)
	if err != nil {
		return nil, err
	}
	_, video, ok := videoObject(root)
	if !ok {
		return nil, fmt.Errorf("markers: no Video object to enrich")
	}
	markers := markerList(video)
	for _, seg := range segments {
		id := SyntheticID(seg)
		marker := map[string]any{
			"id":              id,
			"type":            seg.Type,
			"startTimeOffset": seg.StartMS,
			"endTimeOffset":   seg.EndMS,
			"Attributes":      map[string]any{"id": id},
		}
		if seg.Final {
			marker["final"] = 1
		}
		markers = append(markers, marker)
	}
	video["Marker"] = markers
	out, err := json.Marshal(root)
	if err != nil {
		return nil, err
	}
	return out, nil
}
