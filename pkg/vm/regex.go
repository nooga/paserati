package vm

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
	"unsafe"

	"github.com/dlclark/regexp2"

	"github.com/nooga/paserati/pkg/jsregex"
)

// cachedCompiledRegex holds the compiled regex engines that can be shared
// across multiple RegExpObject instances. The compiled engines are immutable
// so sharing is safe.
type cachedCompiledRegex struct {
	compiledRegex  *regexp.Regexp  // Go's RE2 engine (fast path)
	compiledRegex2 *regexp2.Regexp // regexp2 fallback (full ECMAScript)
	compileError   string          // Error if both engines failed
	groupNames     []string        // capture names by number; nil without named groups
	captureCount   int
}

// RegExpObject represents a JavaScript RegExp object backed by Go's regexp package
// Uses Go's standard regexp (RE2) for simple patterns, falls back to regexp2 for
// advanced features like lookahead and backreferences.
type RegExpObject struct {
	Object                         // Embed the base Object for properties and prototype
	compiledRegex  *regexp.Regexp  // Go's compiled regex engine (fast, RE2)
	compiledRegex2 *regexp2.Regexp // Fallback regex engine (slower, full ECMAScript support)
	source         string          // Original pattern string (without slashes)
	flags          string          // JavaScript flags (d, g, i, m, s, u, v, y)
	global         bool            // Cached global flag for performance
	ignoreCase     bool            // Cached ignoreCase flag
	multiline      bool            // Cached multiline flag
	dotAll         bool            // Cached dotAll flag
	sticky         bool            // Cached sticky flag for performance
	lastIndex      Value           // JS-visible lastIndex: any value, ToLength'd by exec (zero Value = never set = 0)
	lastIndexSet   bool            // lastIndex holds a real value; false means the initial 0
	lastIndexRO    bool            // lastIndex made non-writable via defineProperty/freeze
	Properties     *PlainObject    // Storage for user-defined properties
	compileError   string          // If non-empty, regex couldn't be compiled by either engine
	prototype      Value           // Per-instance [[Prototype]] override for subclassing; Undefined = intrinsic
	groupNames     []string        // Capture names by number (0 = whole match); nil without named groups
	captureCount   int             // Number of capture groups
	// LegacyFeaturesDisabled is the negation of [[LegacyFeaturesEnabled]]
	// (Annex B legacy RegExp features): set for subclass instances.
	LegacyFeaturesDisabled bool
}

// Reinitialize recompiles r in place with a new pattern and flags (the
// RegExpInitialize step of Annex B RegExp.prototype.compile). Identity,
// own properties, prototype and lastIndex are kept; on error r is unchanged.
func (r *RegExpObject) Reinitialize(pattern, flags string) error {
	v, err := NewRegExp(pattern, flags)
	if err != nil {
		return err
	}
	n := v.AsRegExpObject()
	r.compiledRegex, r.compiledRegex2 = n.compiledRegex, n.compiledRegex2
	r.source, r.flags = n.source, n.flags
	r.global, r.ignoreCase, r.multiline, r.dotAll, r.sticky = n.global, n.ignoreCase, n.multiline, n.dotAll, n.sticky
	r.compileError = n.compileError
	r.groupNames, r.captureCount = n.groupNames, n.captureCount
	return nil
}

func (re *RegExpObject) GetPrototype() Value  { return re.prototype }
func (re *RegExpObject) SetPrototype(p Value) { re.prototype = p }

// NewRegExp creates a new RegExp object from pattern and flags
func NewRegExp(pattern, flags string) (Value, error) {
	if err := ValidateRegExpFlags(flags); err != nil {
		return Undefined, err
	}
	if err := jsregex.Validate(pattern, flags); err != nil {
		return Undefined, err
	}
	// The engines are only ever handed a pattern jsregex has accepted, so
	// the constructor and regex literals (validated by the parser) agree on
	// every SyntaxError, and either engine may run any valid pattern.
	cached := compileRegexEngines(pattern, flags)
	if cached.compileError != "" {
		return Undefined, fmt.Errorf("Invalid regular expression: /%s/%s: %s", pattern, flags, cached.compileError)
	}
	compiledRegex, compiledRegex2 := cached.compiledRegex, cached.compiledRegex2

	// Parse individual flags
	global := strings.Contains(flags, "g")
	ignoreCase := strings.Contains(flags, "i")
	multiline := strings.Contains(flags, "m")
	dotAll := strings.Contains(flags, "s")
	sticky := strings.Contains(flags, "y")

	regexObj := &RegExpObject{
		Object:         Object{}, // Initialize base object
		compiledRegex:  compiledRegex,
		compiledRegex2: compiledRegex2,
		source:         pattern,
		flags:          flags,
		global:         global,
		ignoreCase:     ignoreCase,
		multiline:      multiline,
		dotAll:         dotAll,
		sticky:         sticky,
		groupNames:     cached.groupNames,
		captureCount:   cached.captureCount,
	}

	return RegExpValue(regexObj), nil
}

// regexp2ECMAScriptOptions builds regexp2's option set for the given
// JavaScript flags, shared by every call site that compiles with it.
func regexp2ECMAScriptOptions(flags string) regexp2.RegexOptions {
	opts := regexp2.RegexOptions(regexp2.ECMAScript)
	if strings.Contains(flags, "i") {
		opts |= regexp2.RegexOptions(regexp2.IgnoreCase)
	}
	if strings.Contains(flags, "m") {
		opts |= regexp2.RegexOptions(regexp2.Multiline)
	}
	if strings.Contains(flags, "s") {
		opts |= regexp2.RegexOptions(regexp2.Singleline) // In regexp2, Singleline makes . match \n
	}
	return opts
}

// compileRegexEngines compiles the regex pattern with both engines and returns a cached result.
// This is called once per unique (pattern, flags) combination.
func compileRegexEngines(pattern, flags string) *cachedCompiledRegex {
	var compiledRegex *regexp.Regexp
	var compiledRegex2 *regexp2.Regexp
	var compileError string

	// The engines run jsregex's respelling of the pattern, in which every
	// capture group is unnamed: both then number captures in source order,
	// as ECMAScript does, and never see a group name they can't spell. Under
	// the v flag every class is also evaluated to a plain one (see
	// regex_classset.go).
	var rewrite jsregex.ClassSetRewriter
	if strings.Contains(flags, "v") {
		rewrite = rewriteClassSet(strings.Contains(flags, "i"))
	}
	analysis, err := jsregex.AnalyzeForEngine(pattern, flags, rewrite)
	if err != nil {
		return &cachedCompiledRegex{compileError: err.Error()}
	}
	groupNames, captureCount := analysis.CaptureNames, analysis.CaptureCount
	pattern = analysis.Engine

	// Neither engine's multiline mode knows CR, U+2028 or U+2029 as line
	// terminators, so the m flag's anchors are respelled as lookarounds,
	// which only regexp2 can run (see regex_multiline.go).
	needRegexp2 := false
	if hasMultilineAnchor(flags, pattern) {
		pattern = rewriteMultilineAnchors(pattern)
		flags = strings.ReplaceAll(flags, "m", "")
		needRegexp2 = true
	}

	// Try Go's standard regexp (RE2) first - it's faster
	if !needRegexp2 {
		goPattern, err := translateJSFlagsToGo(pattern, flags)
		if err == nil {
			compiledRegex, _ = regexp.Compile(goPattern)
		}
	}

	// If RE2 failed, try regexp2 (full ECMAScript support). The fallback is
	// unconditional: callers validate the pattern with jsregex first, so RE2
	// refusing a pattern only ever means it can't express it (lookaround,
	// backreferences), never that the pattern is a SyntaxError.
	if compiledRegex == nil {
		compiledRegex2, err = regexp2.Compile(expandUnicodePropertyEscapes(pattern, flags), regexp2ECMAScriptOptions(flags))
		if err != nil {
			compileError = err.Error()
		}
	} else if strings.Contains(pattern, "^") || strings.Contains(pattern, `\b`) || strings.Contains(pattern, `\B`) {
		// RE2 can only search from a non-zero lastIndex by slicing the input,
		// which makes ^, \b and \B see a false start of input. Keep a regexp2
		// compilation for those searches (see FindStringSubmatchIndexAt).
		compiledRegex2, _ = regexp2.Compile(expandUnicodePropertyEscapes(pattern, flags), regexp2ECMAScriptOptions(flags))
	}

	return &cachedCompiledRegex{
		compiledRegex:  compiledRegex,
		compiledRegex2: compiledRegex2,
		compileError:   compileError,
		groupNames:     groupNames,
		captureCount:   captureCount,
	}
}

// getOrCompileRegex returns a cached compiled regex or compiles a new one.
// The compiled engines are shared across RegExpObject instances for performance.
// Uses the VM's per-instance cache instead of a global cache.
func (vm *VM) getOrCompileRegex(pattern, flags string) *cachedCompiledRegex {
	key := pattern + "\x00" + flags

	// Fast path: check if already cached
	if vm.regexCache != nil {
		if cached, ok := vm.regexCache[key]; ok {
			return cached
		}
	}

	// Slow path: compile and cache
	compiled := compileRegexEngines(pattern, flags)
	if vm.regexCache == nil {
		vm.regexCache = make(map[string]*cachedCompiledRegex)
	}
	vm.regexCache[key] = compiled
	return compiled
}

// NewRegExpDeferred creates a RegExp object, trying Go's fast RE2 engine first,
// then falling back to regexp2 for advanced features like lookahead/backreferences.
// The compiled regex engines are cached and shared across instances for performance,
// but each call returns a distinct RegExpObject (per ECMAScript spec requirement
// that each evaluation of a regex literal creates a new object).
func (vm *VM) NewRegExpDeferred(pattern, flags string) Value {
	// ECMAScript forbids line terminators (U+2028, U+2029) in regex literals
	if strings.ContainsRune(pattern, '\u2028') || strings.ContainsRune(pattern, '\u2029') {
		regexObj := &RegExpObject{
			Object:       Object{},
			source:       pattern,
			flags:        flags,
			compileError: "Invalid regular expression: line terminator in pattern",
		}
		return RegExpValue(regexObj)
	}

	// ECMAScript forbids lone surrogates (unpaired high/low surrogates) in regex patterns
	// In UTF-8, surrogates are encoded as: ED [A0-BF] [80-BF]
	// High surrogates (U+D800-U+DBFF): ED [A0-AF] [80-BF]
	// Low surrogates (U+DC00-U+DFFF): ED [B0-BF] [80-BF]
	patternBytes := []byte(pattern)
	for i := 0; i < len(patternBytes)-2; i++ {
		if patternBytes[i] == 0xED && patternBytes[i+1] >= 0xA0 && patternBytes[i+1] <= 0xBF {
			regexObj := &RegExpObject{
				Object:       Object{},
				source:       pattern,
				flags:        flags,
				compileError: "Invalid regular expression: lone surrogate in pattern",
			}
			return RegExpValue(regexObj)
		}
	}

	// Get cached compiled engines (or compile if first time)
	cached := vm.getOrCompileRegex(pattern, flags)

	// Parse individual flags for this instance
	global := strings.Contains(flags, "g")
	ignoreCase := strings.Contains(flags, "i")
	multiline := strings.Contains(flags, "m")
	dotAll := strings.Contains(flags, "s")
	sticky := strings.Contains(flags, "y")

	// Create a NEW RegExpObject wrapper each time (per ECMAScript spec)
	// but share the compiled engines from cache for performance
	regexObj := &RegExpObject{
		Object:         Object{},
		compiledRegex:  cached.compiledRegex,  // Shared from cache
		compiledRegex2: cached.compiledRegex2, // Shared from cache
		source:         pattern,
		flags:          flags,
		global:         global,
		ignoreCase:     ignoreCase,
		multiline:      multiline,
		dotAll:         dotAll,
		sticky:         sticky,
		compileError:   cached.compileError, // Shared from cache
		groupNames:     cached.groupNames,
		captureCount:   cached.captureCount,
	}

	return RegExpValue(regexObj)
}

// HasCompileError returns true if this regex has a deferred compilation error
func (r *RegExpObject) HasCompileError() bool {
	return r.compileError != ""
}

// GetCompileError returns the compilation error message, or empty string if no error
func (r *RegExpObject) GetCompileError() string {
	return r.compileError
}

// UsesRegexp2 returns true if this regex uses the regexp2 fallback engine
func (r *RegExpObject) UsesRegexp2() bool {
	return r.compiledRegex == nil && r.compiledRegex2 != nil
}

// MatchString returns true if the pattern matches the string
func (r *RegExpObject) MatchString(s string) bool {
	if r.compiledRegex != nil {
		return r.compiledRegex.MatchString(s)
	}
	if r.compiledRegex2 != nil {
		match, _ := r.compiledRegex2.MatchString(s)
		return match
	}
	return false
}

// FindStringSubmatch returns the leftmost match and any captured submatches
func (r *RegExpObject) FindStringSubmatch(s string) []string {
	if r.compiledRegex != nil {
		return r.compiledRegex.FindStringSubmatch(s)
	}
	if r.compiledRegex2 != nil {
		match, err := r.compiledRegex2.FindStringMatch(s)
		if err != nil || match == nil {
			return nil
		}
		groups := match.Groups()
		result := make([]string, len(groups))
		for i, g := range groups {
			result[i] = g.String()
		}
		return result
	}
	return nil
}

// runeIndexToByteIndex converts rune indices to byte indices for a string.
// This is needed because regexp2 returns rune indices, but Go strings are byte-indexed.
func runeIndexToByteIndex(s string, runeIndices []int) []int {
	if len(runeIndices) == 0 {
		return runeIndices
	}

	// Build a mapping of rune index -> byte index
	// We only need to build up to the max rune index we need to convert
	maxRuneIdx := 0
	for _, idx := range runeIndices {
		if idx > maxRuneIdx {
			maxRuneIdx = idx
		}
	}

	// Create rune-to-byte mapping
	runeToByteMap := make([]int, maxRuneIdx+1)
	byteIdx := 0
	runeIdx := 0
	for byteIdx < len(s) && runeIdx <= maxRuneIdx {
		runeToByteMap[runeIdx] = byteIdx
		_, size := utf8.DecodeRuneInString(s[byteIdx:])
		byteIdx += size
		runeIdx++
	}
	// Handle the case where we need the end position (one past the last rune)
	if runeIdx <= maxRuneIdx {
		// Fill remaining with the final byte position
		for i := runeIdx; i <= maxRuneIdx; i++ {
			runeToByteMap[i] = byteIdx
		}
	}

	// Convert the indices
	result := make([]int, len(runeIndices))
	for i, runePos := range runeIndices {
		if runePos == -1 {
			result[i] = -1
		} else if runePos >= 0 && runePos < len(runeToByteMap) {
			result[i] = runeToByteMap[runePos]
		} else if runePos == len(runeToByteMap) {
			// Position is at the very end
			result[i] = len(s)
		} else {
			result[i] = len(s) // Clamp to end of string
		}
	}
	return result
}

// FindStringSubmatchIndex returns the index pairs for the leftmost match
func (r *RegExpObject) FindStringSubmatchIndex(s string) []int {
	if r.compiledRegex != nil {
		return r.compiledRegex.FindStringSubmatchIndex(s)
	}
	if r.compiledRegex2 != nil {
		match, err := r.compiledRegex2.FindStringMatch(s)
		if err != nil || match == nil {
			return nil
		}
		return r.matchToByteIndices(s, match)
	}
	return nil
}

// FindStringSubmatchIndexAt returns the index pairs for the first match starting at or after byteStartAt.
// Unlike searching a substring, this preserves lookbehind context.
func (r *RegExpObject) FindStringSubmatchIndexAt(s string, byteStartAt int) []int {
	if r.compiledRegex != nil && (byteStartAt == 0 || r.compiledRegex2 == nil) {
		// stdlib regexp doesn't support lookbehinds, so substring is fine
		sub := s[byteStartAt:]
		loc := r.compiledRegex.FindStringSubmatchIndex(sub)
		if loc == nil {
			return nil
		}
		// Adjust indices to original string
		for i := range loc {
			if loc[i] >= 0 {
				loc[i] += byteStartAt
			}
		}
		return loc
	}
	if r.compiledRegex2 != nil {
		match, err := r.compiledRegex2.FindStringMatchStartingAt(s, byteStartAt)
		if err != nil || match == nil {
			return nil
		}
		return r.matchToByteIndices(s, match)
	}
	return nil
}

// matchToByteIndices converts a regexp2 Match to byte index pairs, in
// ECMAScript capture order, with -1/-1 for a group that did not participate.
func (r *RegExpObject) matchToByteIndices(s string, match *regexp2.Match) []int {
	groups := match.Groups()
	runeIndices := make([]int, 0, (r.captureCount+1)*2)
	for gi := 0; gi <= r.captureCount; gi++ {
		// A group that took part in the match has a capture, even an empty
		// one; only a group with no capture at all is unmatched.
		if gi < 0 || gi >= len(groups) || len(groups[gi].Captures) == 0 {
			runeIndices = append(runeIndices, -1, -1)
			continue
		}
		g := groups[gi]
		runeIndices = append(runeIndices, g.Index, g.Index+g.Length)
	}
	// Convert rune indices to byte indices
	return runeIndexToByteIndex(s, runeIndices)
}

// GroupNames returns the pattern's capture-group names by ECMAScript capture
// number (element 0 is the whole match, an unnamed group is ""), or nil when
// the pattern has no named group at all.
func (r *RegExpObject) GroupNames() []string {
	return r.groupNames
}

// ValidateRegExpFlags is the RegExp constructor's flag check: each flag must
// be one of d g i m s u v y, none may repeat, and u and v are mutually
// exclusive (a pattern is in Unicode mode or UnicodeSets mode, never both).
func ValidateRegExpFlags(flags string) error {
	var seen [256]bool
	for i := 0; i < len(flags); i++ {
		f := flags[i]
		if !strings.ContainsRune("dgimsuvy", rune(f)) || seen[f] {
			return fmt.Errorf("Invalid flags supplied to RegExp constructor '%s'", flags)
		}
		seen[f] = true
	}
	if seen['u'] && seen['v'] {
		return fmt.Errorf("Invalid flags supplied to RegExp constructor '%s'", flags)
	}
	return nil
}

// FindAllStringSubmatchIndex returns all matches with their indices
func (r *RegExpObject) FindAllStringSubmatchIndex(s string, n int) [][]int {
	if r.compiledRegex != nil {
		return r.compiledRegex.FindAllStringSubmatchIndex(s, n)
	}
	if r.compiledRegex2 != nil {
		var results [][]int
		match, err := r.compiledRegex2.FindStringMatch(s)
		for err == nil && match != nil && (n < 0 || len(results) < n) {
			groups := match.Groups()
			runeIndices := make([]int, len(groups)*2)
			for i, g := range groups {
				// A group took part in the match iff it recorded a capture;
				// an empty capture (or an empty whole match, e.g. a bare
				// lookbehind) still has a valid position.
				if i == 0 || len(g.Captures) > 0 {
					runeIndices[i*2] = g.Index
					runeIndices[i*2+1] = g.Index + g.Length
				} else {
					runeIndices[i*2] = -1
					runeIndices[i*2+1] = -1
				}
			}
			// Convert rune indices to byte indices
			results = append(results, runeIndexToByteIndex(s, runeIndices))
			match, err = r.compiledRegex2.FindNextMatch(match)
		}
		return results
	}
	return nil
}

// FindAllString returns all successive matches
func (r *RegExpObject) FindAllString(s string, n int) []string {
	if r.compiledRegex != nil {
		return r.compiledRegex.FindAllString(s, n)
	}
	if r.compiledRegex2 != nil {
		var results []string
		match, err := r.compiledRegex2.FindStringMatch(s)
		for err == nil && match != nil && (n < 0 || len(results) < n) {
			results = append(results, match.String())
			match, err = r.compiledRegex2.FindNextMatch(match)
		}
		return results
	}
	return nil
}

// FindStringIndex returns the index of the leftmost match
func (r *RegExpObject) FindStringIndex(s string) []int {
	if r.compiledRegex != nil {
		return r.compiledRegex.FindStringIndex(s)
	}
	if r.compiledRegex2 != nil {
		match, err := r.compiledRegex2.FindStringMatch(s)
		if err != nil || match == nil {
			return nil
		}
		// Convert rune indices to byte indices
		runeIndices := []int{match.Index, match.Index + match.Length}
		return runeIndexToByteIndex(s, runeIndices)
	}
	return nil
}

// ReplaceAllLiteralString replaces all matches with a literal replacement string (no $ expansion)
func (r *RegExpObject) ReplaceAllLiteralString(src, repl string) string {
	if r.compiledRegex != nil {
		return r.compiledRegex.ReplaceAllLiteralString(src, repl)
	}
	if r.compiledRegex2 != nil {
		result, _ := r.compiledRegex2.Replace(src, regexp2.Escape(repl), -1, -1)
		return result
	}
	return src
}

// ReplaceAllString replaces all matches with the replacement string
func (r *RegExpObject) ReplaceAllString(src, repl string) string {
	if r.compiledRegex != nil {
		return r.compiledRegex.ReplaceAllString(src, repl)
	}
	if r.compiledRegex2 != nil {
		result, _ := r.compiledRegex2.Replace(src, repl, -1, -1)
		return result
	}
	return src
}

// ReplaceAllStringFunc replaces all matches using a function
func (r *RegExpObject) ReplaceAllStringFunc(src string, repl func(string) string) string {
	if r.compiledRegex != nil {
		return r.compiledRegex.ReplaceAllStringFunc(src, repl)
	}
	if r.compiledRegex2 != nil {
		// regexp2 doesn't have a direct equivalent, so we implement it manually
		var result strings.Builder
		lastEnd := 0
		match, err := r.compiledRegex2.FindStringMatch(src)
		for err == nil && match != nil {
			// Convert rune indices to byte indices
			byteIndices := runeIndexToByteIndex(src, []int{match.Index, match.Index + match.Length})
			byteStart, byteEnd := byteIndices[0], byteIndices[1]
			result.WriteString(src[lastEnd:byteStart])
			result.WriteString(repl(match.String()))
			lastEnd = byteEnd
			match, err = r.compiledRegex2.FindNextMatch(match)
		}
		result.WriteString(src[lastEnd:])
		return result.String()
	}
	return src
}

// Split splits the string by the regex pattern
func (r *RegExpObject) Split(s string, n int) []string {
	if r.compiledRegex != nil {
		return r.compiledRegex.Split(s, n)
	}
	if r.compiledRegex2 != nil {
		// Implement split for regexp2
		if n == 0 {
			return nil
		}
		var results []string
		lastEnd := 0
		match, err := r.compiledRegex2.FindStringMatch(s)
		for err == nil && match != nil && (n < 0 || len(results) < n-1) {
			// Convert rune indices to byte indices
			byteIndices := runeIndexToByteIndex(s, []int{match.Index, match.Index + match.Length})
			byteStart, byteEnd := byteIndices[0], byteIndices[1]
			results = append(results, s[lastEnd:byteStart])
			lastEnd = byteEnd
			match, err = r.compiledRegex2.FindNextMatch(match)
		}
		results = append(results, s[lastEnd:])
		return results
	}
	return []string{s}
}

// preprocessUnicodeEscapes converts JavaScript \uXXXX and \xXX escapes to actual Unicode characters
// This is needed because Go's regexp doesn't support \u escapes
func preprocessUnicodeEscapes(pattern string) string {
	result := strings.Builder{}
	i := 0
	for i < len(pattern) {
		if i+1 < len(pattern) && pattern[i] == '\\' {
			switch pattern[i+1] {
			case 'u':
				// Handle \uXXXX (4 hex digits)
				if i+5 < len(pattern) {
					hex := pattern[i+2 : i+6]
					if isValidHex(hex) {
						codePoint := parseHex(hex)
						result.WriteRune(rune(codePoint))
						i += 6
						continue
					}
				}
				// Handle \u{XXXXX} (1-6 hex digits, for unicode flag)
				if i+3 < len(pattern) && pattern[i+2] == '{' {
					end := strings.Index(pattern[i+3:], "}")
					if end != -1 && end <= 6 {
						hex := pattern[i+3 : i+3+end]
						if isValidHex(hex) {
							codePoint := parseHex(hex)
							result.WriteRune(rune(codePoint))
							i += 4 + end
							continue
						}
					}
				}
			case 'x':
				// Handle \xXX (2 hex digits)
				if i+3 < len(pattern) {
					hex := pattern[i+2 : i+4]
					if isValidHex(hex) {
						codePoint := parseHex(hex)
						result.WriteRune(rune(codePoint))
						i += 4
						continue
					}
				}
			}
		}
		result.WriteByte(pattern[i])
		i++
	}
	return result.String()
}

// isValidHex checks if a string contains only valid hex digits
func isValidHex(s string) bool {
	if len(s) == 0 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// parseHex parses a hex string to an integer
func parseHex(s string) int {
	result := 0
	for _, c := range s {
		result *= 16
		switch {
		case c >= '0' && c <= '9':
			result += int(c - '0')
		case c >= 'a' && c <= 'f':
			result += int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			result += int(c-'A') + 10
		}
	}
	return result
}

// translateJSFlagsToGo converts JavaScript regex flags to Go inline flag syntax
// ECMAScript WhiteSpace ∪ LineTerminator, spelled as RE2 character-class
// members. \p{Zs} carries SP, U+00A0 and the rest of the Unicode space
// separators; the explicit codepoints are the members outside that category.
const ecmaSpaceMembers = `\t\n\v\f\r\x{2028}\x{2029}\x{feff}\p{Zs}`

// The complement of ecmaSpaceMembers, written out as ranges. RE2 has no set
// complement INSIDE a character class, so `[a\S]` cannot be spelled with a
// negation and needs the ranges enumerated instead. Kept adjacent to the set
// above: the two must be edited together.
const ecmaNonSpaceMembers = `\x{0}-\x{8}\x{e}-\x{1f}\x{21}-\x{9f}\x{a1}-\x{167f}` +
	`\x{1681}-\x{1fff}\x{200b}-\x{2027}\x{202a}-\x{202e}\x{2030}-\x{205e}` +
	`\x{2060}-\x{2fff}\x{3001}-\x{fefe}\x{ff00}-\x{10ffff}`

// LineTerminator — the set `.` must never match unless the s flag is set.
const ecmaLineTerminators = `\n\r\x{2028}\x{2029}`

// modifierRun reads an inline modifier run starting at the '(' of a `(?...`
// construct: `(?s:`, `(?ims:`, `(?s-i:`, `(?-s)`. It returns the run's letters,
// whether the construct opens a group (the `:` form rather than the `)` form),
// and the run's length, or ok=false when this is some other `(?` construct —
// `(?:`, `(?=`, `(?!`, `(?<name>`.
//
// `(?:` reads as an empty run that opens a group, which is exactly right: a
// plain non-capturing group changes no modifiers and still scopes the ones
// inside it.
func modifierRun(pattern string, i int) (run string, opensGroup bool, n int, ok bool) {
	if i+1 >= len(pattern) || pattern[i] != '(' || pattern[i+1] != '?' {
		return "", false, 0, false
	}
	j := i + 2
	for j < len(pattern) {
		c := pattern[j]
		if c >= 'a' && c <= 'z' || c == '-' {
			j++
			continue
		}
		if c == ':' || c == ')' {
			return pattern[i+2 : j], c == ':', j - i + 1, true
		}
		return "", false, 0, false
	}
	return "", false, 0, false
}

// applyModifiers folds one `add-remove` run into the current dotAll state.
// Only `s` is read: `i` and `m` reach RE2 unchanged and mean the same thing
// there, while `s` is the one whose meaning this file has to correct.
func applyModifiers(run string, dotAll bool) bool {
	add, remove, _ := strings.Cut(run, "-")
	if strings.ContainsRune(add, 's') {
		dotAll = true
	}
	if strings.ContainsRune(remove, 's') {
		dotAll = false
	}
	return dotAll
}

// rewriteECMAClasses gives \s, \S and . their ECMAScript meanings under RE2.
//
// Go's \s is [\t\n\f\r ] and Go's . is "anything but \n". ECMAScript's \s also
// carries U+00A0, U+FEFF and every Zs, and its . additionally excludes U+2028
// and U+2029. The danger is that RE2 ACCEPTS such a pattern and compiles it to
// the wrong language silently, so this rewrites rather than rejects.
//
// The rewrite is total — it never rejects — because this path has no fallback
// engine: RE2 refusing a pattern is how the caller reports a SyntaxError, so a
// rewrite that gave up here would turn a valid regex into a thrown error.
//
// Operates on bytes: every construct it inspects is ASCII, and UTF-8
// continuation bytes are >= 0x80, so multi-byte runes copy through untouched.
// dotAll is the state the `s` FLAG establishes; inline `(?s:...)` and
// `(?-s:...)` groups move it per scope from there.
//
// Scope tracking is what makes `.` correct in the presence of a modifier, and it
// used to be skipped: any inline `s` anywhere disabled the rewrite for the whole
// pattern, so a `.` outside the group fell back to Go's meaning and matched \r,
// U+2028 and U+2029 — the exact characters this function exists to exclude.
//
// The rewrite is what makes the tracking safe. A `.` in a dotAll-OFF scope
// becomes an explicit class, and a class cannot be widened by a surrounding
// `(?s)`; only a bare `.` can. So the two states end up independent, which is
// why the caller can set `(?s)` globally without reaching the dots that must
// stay narrow.
func rewriteECMAClasses(pattern string, dotAll bool) string {
	var b strings.Builder
	b.Grow(len(pattern))
	inClass := false
	// One entry per open group, holding the state to restore when it closes.
	var scopes []bool
	for i := 0; i < len(pattern); i++ {
		c := pattern[i]
		if c == '\\' && i+1 < len(pattern) {
			switch pattern[i+1] {
			case 's':
				if inClass {
					b.WriteString(ecmaSpaceMembers)
				} else {
					b.WriteString("[" + ecmaSpaceMembers + "]")
				}
			case 'S':
				if inClass {
					b.WriteString(ecmaNonSpaceMembers)
				} else {
					b.WriteString("[^" + ecmaSpaceMembers + "]")
				}
			default:
				// Any other escape passes through with its operand, which is
				// also what keeps \\ from being read as an escaping backslash.
				b.WriteByte(c)
				b.WriteByte(pattern[i+1])
			}
			i++
			continue
		}
		switch {
		case c == '[' && !inClass:
			inClass = true
			b.WriteByte(c)
		case c == ']' && inClass:
			inClass = false
			b.WriteByte(c)
		case c == '(' && !inClass:
			// Parens inside a class are literal, which is why this is gated on
			// !inClass: `[(]` must not open a scope that never closes.
			if run, opensGroup, n, ok := modifierRun(pattern, i); ok {
				if opensGroup {
					scopes = append(scopes, dotAll)
					dotAll = applyModifiers(run, dotAll)
				} else {
					// The `(?flags)` form sets modifiers for the REST of the
					// enclosing group rather than opening one, so it changes the
					// state without pushing. The enclosing `)` restores it.
					dotAll = applyModifiers(run, dotAll)
				}
				b.WriteString(pattern[i : i+n])
				i += n - 1
				continue
			}
			scopes = append(scopes, dotAll)
			b.WriteByte(c)
		case c == ')' && !inClass:
			if len(scopes) > 0 {
				dotAll = scopes[len(scopes)-1]
				scopes = scopes[:len(scopes)-1]
			}
			b.WriteByte(c)
		case c == '.' && !inClass && !dotAll:
			b.WriteString("[^" + ecmaLineTerminators + "]")
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

func translateJSFlagsToGo(pattern, flags string) (string, error) {
	// Preprocess Unicode escapes (\uXXXX, \xXX) that Go's regexp doesn't support
	pattern = preprocessUnicodeEscapes(pattern)

	// Expand property escapes, whose names neither engine knows (paserati#190).
	// After preprocessUnicodeEscapes on purpose: the expansion
	// spells ASCII members as \xHH so class metacharacters stay escaped, and
	// that pass would otherwise turn them back into bare syntax.
	pattern = expandUnicodePropertyEscapes(pattern, flags)

	// Check for JavaScript features that Go's regexp doesn't support
	// Go's regexp library doesn't support numbered backreferences like \1, \2, etc.
	for i := 1; i <= 9; i++ {
		backref := fmt.Sprintf(`\%d`, i)
		if strings.Contains(pattern, backref) {
			return "", fmt.Errorf("numbered backreferences like %s are not supported (Go regexp limitation)", backref)
		}
	}

	// Give \s, \S and . ECMAScript semantics before RE2 sees them. The rewrite
	// tracks inline `(?s:)` / `(?-s:)` scopes itself, so it takes the s FLAG as
	// the starting state rather than a pattern-wide verdict.
	goPattern := rewriteECMAClasses(pattern, strings.Contains(flags, "s"))

	// Apply flags as Go inline flags (prepended to pattern)
	var flagPrefixes []string

	if strings.Contains(flags, "i") {
		flagPrefixes = append(flagPrefixes, "(?i)")
	}
	if strings.Contains(flags, "m") {
		flagPrefixes = append(flagPrefixes, "(?m)")
	}
	// Unconditional, where this used to follow the s flag. Every `.` that must
	// stay narrow is now an explicit class, which `(?s)` cannot widen, so the
	// only dots left for it to reach are the ones a modifier group turned on —
	// including inside `(?s:...)` in a pattern carrying no s flag at all.
	flagPrefixes = append(flagPrefixes, "(?s)")

	// Note: 'g' (global), 'y' (sticky) and 'd' (hasIndices) are handled at
	// the JavaScript level, not in Go's regex engine. 'u' (unicode) is the
	// default in Go, and 'v' (unicodeSets) is a superset of it whose extra
	// class-set syntax has already been evaluated away (regex_classset.go).

	// Prepend all flag prefixes to the pattern
	if len(flagPrefixes) > 0 {
		goPattern = strings.Join(flagPrefixes, "") + goPattern
	}

	return goPattern, nil
}

// AsRegExp extracts a RegExpObject from a Value
func AsRegExp(v Value) *RegExpObject {
	return (*RegExpObject)(v.obj)
}

// RegExpValue creates a Value from a RegExpObject
func RegExpValue(r *RegExpObject) Value {
	return Value{
		typ: TypeRegExp,
		obj: unsafe.Pointer(r),
	}
}

// IsRegExp checks if a Value is a RegExp
func (v Value) IsRegExp() bool {
	return v.typ == TypeRegExp
}

// AsRegExpObject safely converts a Value to a RegExpObject, returns nil if not a regex
func (v Value) AsRegExpObject() *RegExpObject {
	if v.typ != TypeRegExp {
		return nil
	}
	return AsRegExp(v)
}

// Getter methods for RegExpObject
func (r *RegExpObject) GetSource() string {
	return r.source
}

func (r *RegExpObject) GetFlags() string {
	return r.flags
}

func (r *RegExpObject) GetCompiledRegex() *regexp.Regexp {
	return r.compiledRegex
}

func (r *RegExpObject) IsGlobal() bool {
	return r.global
}

func (r *RegExpObject) IsSticky() bool {
	return r.sticky
}

func (r *RegExpObject) IsIgnoreCase() bool {
	return r.ignoreCase
}

func (r *RegExpObject) IsMultiline() bool {
	return r.multiline
}

func (r *RegExpObject) IsDotAll() bool {
	return r.dotAll
}

// HasIndices reports the d flag: exec results carry an `indices` array.
func (r *RegExpObject) HasIndices() bool {
	return strings.Contains(r.flags, "d")
}

// IsUnicodeSets reports the v flag (UnicodeSets mode).
func (r *RegExpObject) IsUnicodeSets() bool {
	return strings.Contains(r.flags, "v")
}

// GetLastIndex returns lastIndex as a clamped integer without running any
// user code (ToLength over a primitive; objects read as 0). Callers that
// must honour valueOf go through LastIndexValue and the VM's ToLength.
func (r *RegExpObject) GetLastIndex() int {
	if !r.lastIndexSet {
		return 0
	}
	n := r.lastIndex.ToFloat()
	if n != n || n <= 0 {
		return 0
	}
	if n > 9007199254740991 {
		n = 9007199254740991
	}
	return int(n)
}

// SetLastIndex stores an integer lastIndex. It ignores writability: callers
// that implement the spec's Set(R, "lastIndex", v, true) check
// LastIndexWritable first.
func (r *RegExpObject) SetLastIndex(index int) {
	if index < 0 {
		index = 0
	}
	r.lastIndex = NumberValue(float64(index))
	r.lastIndexSet = true
}

// LastIndexValue is the JS-visible lastIndex, exactly as last assigned.
func (r *RegExpObject) LastIndexValue() Value {
	if !r.lastIndexSet {
		return NumberValue(0)
	}
	return r.lastIndex
}

// SetLastIndexValue stores v as lastIndex without coercion (the spec's
// lastIndex is an ordinary data property holding any value).
func (r *RegExpObject) SetLastIndexValue(v Value) {
	r.lastIndex = v
	r.lastIndexSet = true
}

// LastIndexWritable reports the [[Writable]] attribute of lastIndex.
func (r *RegExpObject) LastIndexWritable() bool { return !r.lastIndexRO }

// SetLastIndexWritable sets the [[Writable]] attribute of lastIndex.
func (r *RegExpObject) SetLastIndexWritable(w bool) { r.lastIndexRO = !w }
