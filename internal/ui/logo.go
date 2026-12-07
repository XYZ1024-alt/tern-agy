package ui

import (
	"bytes"
	"fmt"
)

// agyPixelGrid encodes the exact 12x10 pixel-art rainbow 'A' mark from native `agy` CLI.
var agyPixelGrid = [10][12]string{
	{"", "", "", "", "", "#f2922e", "#f07236", "", "", "", "", ""},
	{"", "", "", "", "#dbb131", "#f6912e", "#f37337", "#f0583b", "", "", "", ""},
	{"", "", "", "#9ec345", "#b5b43e", "#e2993d", "#f67a34", "#f86a35", "#ef5442", "", "", ""},
	{"", "", "", "#86c64e", "#75b45e", "#cc954d", "#ef7947", "#e16652", "#e14f59", "", "", ""},
	{"", "", "#7cc251", "#71c25c", "#5ca98f", "#5c91b3", "#8373b0", "#746fc3", "#995da8", "#9c5b97", "", ""},
	{"", "", "#80c654", "#54b881", "#4097de", "", "", "#4a7ee4", "#706ece", "#8f64b4", "", ""},
	{"", "", "#61c37d", "#43aeab", "", "", "", "", "#4a80ea", "#6c73d8", "", ""},
	{"", "#6dc694", "#62bad5", "#47a8dc", "", "", "", "", "#3d89fb", "#4a81f0", "#6579e1", ""},
	{"", "#6bc7a3", "#64b6f6", "", "", "", "", "", "", "#3886fb", "#4881f4", ""},
	{"#67b9f4", "#64b6f6", "", "", "", "", "", "", "", "", "#3883f9", "#3d85fc"},
}

// AgyRainbowLogoSVG returns a crisp, transparent 60x50 SVG rendering of the
// native `agy` 12x10 rainbow pixel-art 'A' icon (each cell on an exact 5x5 integer grid).
func AgyRainbowLogoSVG() []byte {
	const cell = 5
	var buf bytes.Buffer
	buf.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" width="60" height="50" viewBox="0 0 60 50" shape-rendering="crispEdges">`)
	for r, row := range agyPixelGrid {
		for c, hexColor := range row {
			if hexColor == "" {
				continue
			}
			fmt.Fprintf(&buf, `<rect x="%d" y="%d" width="%d" height="%d" fill="%s"/>`, c*cell, r*cell, cell, cell, hexColor)
		}
	}
	buf.WriteString(`</svg>`)
	return buf.Bytes()
}
