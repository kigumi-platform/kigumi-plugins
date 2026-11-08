package main

import (
	"bytes"
	"encoding/xml"
	"math"
	"strconv"
	"strings"
)

const (
	maxSVGBytes = 1 << 20 // SVGs larger than this are not read for their size
	maxSVGs     = 200     // SVGs a site reads for their size
)

// svgSize is the size an SVG is drawn at when nothing else says: its width
// and height in pixels, or its viewBox's. A browser draws an SVG with only a
// viewBox as wide as its box, however small it is meant to be.
func svgSize(b []byte) (w, h int, ok bool) {
	d := xml.NewDecoder(bytes.NewReader(b))
	for {
		t, err := d.Token()
		if err != nil {
			return 0, 0, false
		}
		el, isStart := t.(xml.StartElement)
		if !isStart {
			continue
		}
		if el.Name.Local != "svg" {
			return 0, 0, false
		}
		var width, height, vbW, vbH float64
		for _, a := range el.Attr {
			switch a.Name.Local {
			case "width":
				width = pixels(a.Value)
			case "height":
				height = pixels(a.Value)
			case "viewBox":
				f := strings.FieldsFunc(a.Value, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' || r == '\n' })
				if len(f) == 4 {
					vbW, vbH = number(f[2]), number(f[3])
				}
			}
		}
		switch {
		case width > 0 && height > 0:
		case vbW > 0 && vbH > 0 && width > 0:
			height = width * vbH / vbW
		case vbW > 0 && vbH > 0 && height > 0:
			width = height * vbW / vbH
		case vbW > 0 && vbH > 0:
			width, height = vbW, vbH
		default:
			return 0, 0, false
		}
		w, h = int(math.Round(width)), int(math.Round(height))
		if w < 1 || h < 1 || w > 10000 || h > 10000 {
			return 0, 0, false
		}
		return w, h, true
	}
}

// pixels is a length in pixels ("120" or "120px"), 0 for any other unit.
func pixels(s string) float64 {
	return number(strings.TrimSuffix(strings.TrimSpace(s), "px"))
}

// number is a positive finite number, 0 otherwise.
func number(s string) float64 {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) || f <= 0 {
		return 0
	}
	return f
}
