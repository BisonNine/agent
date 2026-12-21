/******************************************************************************
 * Copyright © 2026 Bison9 Software                                           *
 * Please see LICENSE file for details.                                       *
 ******************************************************************************/

package untrusted

import "strings"

// Strip returns s with each block Wrap made replaced by its content: the
// notice line, the opening marker line and the end marker line of the block
// are removed, and the text around blocks is kept. s may hold no block, one,
// or several, mixed with other text (a shell result with two blocks and a
// gap line between them, an error message followed by a block). Use it to
// compare or digest output independent of the random ids, or to flatten text
// before wrapping it once: Wrap(source, Strip(s)).
//
// A block is taken out only when Unwrap would accept it on its own: a notice
// Wrap could have written at the start of a line, an opening marker on the
// next line, content that holds no marker and no control token, and the end
// marker with the same id. Anything else (a forged or malformed block, a
// marker without a notice, a stray end marker) is not a block: it stays in
// the text and is neutralised with it, so its markers become Placeholder.
//
// The result is passed through Neutralise as a whole, so it holds no marker
// and no control token, even where removing a block joined the text on its
// two sides. It is still untrusted data: never pass it to a model except
// inside a block Wrap made.
func Strip(s string) string {
	var b strings.Builder
	pos := 0 // s[:pos] is written: text before a block, then its content
	for _, m := range openingMarker.FindAllStringSubmatchIndex(s, -1) {
		markerStart, bodyStart := m[0], m[1]
		if markerStart < pos {
			continue // inside a block already taken out
		}
		start := blockStart(s, markerStart)
		if start == markerStart || start < pos {
			continue // no notice line of its own
		}
		closer := "\n" + endMarker(s[m[2]:m[3]])
		n := strings.Index(s[bodyStart:], closer)
		if n < 0 {
			continue
		}
		content := s[bodyStart : bodyStart+n]
		if !isNeutral(content) {
			continue
		}
		b.WriteString(s[pos:start])
		b.WriteString(content)
		pos = bodyStart + n + len(closer)
	}
	b.WriteString(s[pos:])
	return Neutralise(b.String())
}
