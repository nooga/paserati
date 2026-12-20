package vm

import "regexp"

// inlineMultilineModifier matches an inline modifier group, `(?ms-i:` and the
// like, whose flag letters include m.
var inlineMultilineModifier = regexp.MustCompile(`\(\?[ims]*m[ims]*(-[ims]*)?:|\(\?[ims]*-[ims]*m[ims]*:`)
