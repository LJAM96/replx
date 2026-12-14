package markers

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
)

// Native PMS marker shape (captured from real responses):
//
//	<Marker id="64557" type="credits" startTimeOffset="6549536" endTimeOffset="6995040" final="1">
//	  <Attributes id="64557" version="4"/>
//	</Marker>
//
// The final attribute is absent unless the marker is final. Markers are
// direct children of the item's Video element.
//
// The XML transform is a byte splice: the decoder only locates the
// first Video element, its direct Marker children and the insertion
// point. Every other byte (unknown elements and attributes included)
// is preserved exactly.
type xmlScan struct {
	existing   map[string]bool
	durationMS int64
	found      bool
	emptyVideo bool
	insertAt   int
	videoStart int // offset just past the Video start tag, empty case
}

// scanXML validates the whole document token stream and records where
// synthetic Marker elements belong.
func scanXML(body []byte) (xmlScan, error) {
	scan := xmlScan{existing: map[string]bool{}, insertAt: -1, videoStart: -1}
	dec := xml.NewDecoder(bytes.NewReader(body))
	depth := 0
	videoDepth := -1
	videoDone := false
	prevWasVideoStart := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return xmlScan{}, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			isVideoStart := false
			if t.Name.Local == "Video" && !scan.found {
				scan.found = true
				videoDepth = depth
				isVideoStart = true
				scan.videoStart = int(dec.InputOffset())
				for _, attr := range t.Attr {
					if attr.Name.Local == "duration" {
						if ms, perr := strconv.ParseInt(attr.Value, 10, 64); perr == nil && ms > 0 {
							scan.durationMS = ms
						}
					}
				}
			}
			if t.Name.Local == "Marker" && scan.found && !videoDone && depth == videoDepth+1 {
				for _, attr := range t.Attr {
					if attr.Name.Local == "type" && attr.Value != "" {
						scan.existing[attr.Value] = true
					}
				}
			}
			prevWasVideoStart = isVideoStart
		case xml.EndElement:
			if t.Name.Local == "Video" && scan.found && !videoDone && depth == videoDepth {
				endOff := int(dec.InputOffset())
				switch {
				case prevWasVideoStart:
					// <Video .../> : expand the empty element.
					scan.emptyVideo = true
					scan.insertAt = scan.videoStart - 2 // at '/' of '/>'
					if scan.insertAt < 0 || scan.insertAt+2 > len(body) ||
						body[scan.insertAt] != '/' || body[scan.insertAt+1] != '>' {
						return xmlScan{}, fmt.Errorf("markers: malformed empty Video element")
					}
				default:
					idx := bytes.LastIndex(body[:endOff], []byte("</"))
					if idx < 0 {
						return xmlScan{}, fmt.Errorf("markers: Video end tag not found")
					}
					scan.insertAt = idx
				}
				videoDone = true
			}
			depth--
			prevWasVideoStart = false
		default:
			prevWasVideoStart = false
		}
	}
	if scan.found && !videoDone {
		return xmlScan{}, fmt.Errorf("markers: unterminated Video element")
	}
	return scan, nil
}

func inspectXML(body []byte) (map[string]bool, int64, bool, error) {
	scan, err := scanXML(body)
	if err != nil {
		return nil, 0, false, err
	}
	return scan.existing, scan.durationMS, scan.found, nil
}

func applyXML(body []byte, segments []Segment) ([]byte, error) {
	scan, err := scanXML(body)
	if err != nil {
		return nil, err
	}
	if !scan.found || scan.insertAt < 0 {
		return nil, fmt.Errorf("markers: no Video element to enrich")
	}
	var markersXML bytes.Buffer
	for _, seg := range segments {
		id := SyntheticID(seg)
		fmt.Fprintf(&markersXML, `<Marker id="%s" type="%s" startTimeOffset="%d" endTimeOffset="%d"`, id, seg.Type, seg.StartMS, seg.EndMS)
		if seg.Final {
			markersXML.WriteString(` final="1"`)
		}
		fmt.Fprintf(&markersXML, `><Attributes id="%s"/></Marker>`, id)
	}
	var out bytes.Buffer
	out.Grow(len(body) + markersXML.Len() + 16)
	if scan.emptyVideo {
		out.Write(body[:scan.insertAt])
		out.WriteByte('>')
		out.Write(markersXML.Bytes())
		out.WriteString("</Video>")
		out.Write(body[scan.insertAt+2:])
		return out.Bytes(), nil
	}
	out.Write(body[:scan.insertAt])
	out.Write(markersXML.Bytes())
	out.Write(body[scan.insertAt:])
	return out.Bytes(), nil
}
