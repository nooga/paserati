package compiler

import "github.com/nooga/paserati/pkg/parser"

// namespaceObject reads the object of a top-level namespace from its global
// slot. An identifier would not do: the namespace's own body may export the
// name it goes by (`namespace A { export const A = 0 }`), and that export is
// itself read through the object.
type namespaceObject struct {
	*parser.Identifier
	global uint16
}
