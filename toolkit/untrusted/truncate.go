/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package untrusted

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// openingMarker finds the opening marker of a block at the start of a line,
// with the line break that follows it; group 1 is the id.
var openingMarker = regexp.MustCompile(`(?m)^<<<UNTRUSTED_CONTENT id=([0-9a-f]{16})>>>\n`)

// trailingMarker matches a marker word that a cut has made at the end of the
// content. Content Wrap made can hold "<<<UNTRUSTED_CONTENTS": no marker,
// since a letter follows. Cut after "CONTENT", it would end with one, and the
// kept block would no longer be one Unwrap accepts.
var trailingMarker = regexp.MustCompile(`(?i)<<<(END_)?UNTRUSTED_CONTENT$`)

// Truncate returns s cut to at most maxBytes bytes, keeping the head, for a
// caller that shortens text bound for a model and appends its own note.
// s may be plain text, wrapped blocks, or both (text of the caller's around
// a block). The cut never splits a rune and never leaves a block open:
//
//   - text outside any block is cut as it is;
//   - a block the cut falls inside keeps its notice, opening marker and as
//     much content as fits, and is closed with its own end marker (same
//     id), so the result ends with that marker;
//   - a block whose notice, markers and closing do not fit is dropped whole.
//
// s within maxBytes is returned unchanged. A note the caller appends after
// the result falls outside every block, where the model reads it as the
// caller's text, not as content.
func Truncate(s string, maxBytes int) string {
	maxBytes = max(maxBytes, 0)
	if len(s) <= maxBytes {
		return s
	}
	cut := runeCut(s, maxBytes)
	for _, m := range openingMarker.FindAllStringSubmatchIndex(s, -1) {
		markerStart, bodyStart := m[0], m[1]
		start := blockStart(s, markerStart)
		if start >= cut {
			break
		}
		closer := "\n" + endMarker(s[m[2]:m[3]])
		bodyEnd := len(s) // a block with no end marker runs to the end
		if i := strings.Index(s[bodyStart:], closer); i >= 0 {
			bodyEnd = bodyStart + i
		}
		if cut >= bodyEnd+len(closer) {
			continue // this block is kept whole
		}
		keep := runeCut(s, min(cut, bodyEnd, maxBytes-len(closer)))
		if keep < bodyStart {
			return s[:start]
		}
		if loc := trailingMarker.FindStringIndex(s[bodyStart:keep]); loc != nil {
			keep = bodyStart + loc[0]
		}
		return s[:keep] + closer
	}
	return s[:cut]
}

// blockStart returns where the block whose opening marker starts at
// markerStart begins: at its notice line when the line before the marker is
// one, else at the marker.
func blockStart(s string, markerStart int) int {
	if markerStart == 0 {
		return markerStart
	}
	lineStart := strings.LastIndexByte(s[:markerStart-1], '\n') + 1
	if _, ok := noticeSource(s[lineStart : markerStart-1]); ok {
		return lineStart
	}
	return markerStart
}

// runeCut returns the largest n <= limit (and within s) that does not split a
// rune, backing off at most one rune's worth of continuation bytes.
func runeCut(s string, limit int) int {
	limit = min(max(limit, 0), len(s))
	cut := limit
	for cut > 0 && cut < len(s) && cut > limit-utf8.UTFMax && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return cut
}
