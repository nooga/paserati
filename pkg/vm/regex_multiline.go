package vm

import "strings"

// rewriteMultilineAnchors spells the `m` flag's ^ and $ out as lookarounds.
//
// ECMAScript lets them match next to any LineTerminator (LF, CR, U+2028,
// U+2029), but both RE2's and regexp2's multiline modes only know LF. Outside
// a character class, ^ becomes "start of input or preceded by a terminator"
// and $ becomes "end of input or followed by one". Neither is expressible in
// RE2, so callers must run the result on regexp2, without its Multiline option.
func rewriteMultilineAnchors(pattern string) string {
	const (
		notLT = `[^\n\r\u2028\u2029]` // \uXXXX: regexp2 has no \x{...}
		bol   = "(?<!" + notLT + ")"
		eol   = "(?!" + notLT + ")"
	)
	var b strings.Builder
	b.Grow(len(pattern) + 16)
	inClass := false
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		switch {
		case c == '\\' && i+1 < len(pattern):
			b.WriteByte(c)
			b.WriteByte(pattern[i+1])
			i++
		case c == '[' && !inClass:
			inClass = true
			b.WriteByte(c)
		case c == ']' && inClass:
			inClass = false
			b.WriteByte(c)
		case c == '^' && !inClass:
			b.WriteString(bol)
		case c == '$' && !inClass:
			b.WriteString(eol)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// hasMultilineAnchor reports whether the pattern text could contain an
// anchor for rewriteMultilineAnchors to rewrite (a cheap pre-check).
func hasMultilineAnchor(flags, pattern string) bool {
	if !strings.Contains(flags, "m") || !strings.ContainsAny(pattern, "^$") {
		return false
	}
	// `(?m:...)` / `(?-m:...)` switch the engine's own multiline mode per
	// group, which the rewrite would bypass; those patterns keep the engines'
	// LF-only multiline anchors.
	return !strings.Contains(pattern, "(?") || !inlineMultilineModifier.MatchString(pattern)
}
