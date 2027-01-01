package builtins

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// BuiltinInitializer is implemented by each builtin module
type BuiltinInitializer interface {
	// Name returns the module name (e.g., "Array", "String", "Math")
	Name() string

	// Priority returns initialization order (lower = earlier)
	Priority() int

	// InitTypes creates type definitions for the checker
	InitTypes(ctx *TypeContext) error

	// InitRuntime creates runtime values for the VM
	InitRuntime(ctx *RuntimeContext) error
}

// TypeContext provides everything needed for type initialization
type TypeContext struct {
	// Define a global type (constructor, namespace, etc.)
	DefineGlobal func(name string, typ types.Type) error

	// Define a type alias (e.g., "number" -> types.Number)
	DefineTypeAlias func(name string, typ types.Type) error

	// Get a previously defined type
	GetType func(name string) (types.Type, bool)

	// Store prototype types for primitives (for checker's getBuiltinType)
	SetPrimitivePrototype func(primitiveName string, prototypeType *types.ObjectType)

	// looseIteratorReturn: see LooseIteratorReturn.
	looseIteratorReturn bool

	// streams holds the Web Streams typings the stream initializers share.
	streams *streamTypeSet

	// arrayPrototype has the members of Array.prototype, generic in the
	// element type; matchArray and execArray are RegExpMatchArray and
	// RegExpExecArray (see defineMatchTypes).
	arrayPrototype        *types.ObjectType
	objectPrototype       *types.ObjectType // the members of Object.prototype
	objectConstructor     *types.ObjectType
	functionInterface     *types.ObjectType
	matchArray, execArray types.Type

	streamAliasesDefined bool

	instances map[string]*types.ObjectType // see instance
}

// iterators are the iterator types of the built-in collections.
func (ctx *TypeContext) iterators() *types.CollectionIterators {
	if ctx.looseIteratorReturn {
		return types.LooseIterators
	}
	return types.StrictIterators
}

// LooseIteratorReturn, before the other initializers, types the collections'
// iterators as without strictBuiltinIteratorReturn: what they return when
// done is any, not undefined.
type LooseIteratorReturn struct{}

func (LooseIteratorReturn) Name() string  { return "LooseIteratorReturn" }
func (LooseIteratorReturn) Priority() int { return -1 }

func (LooseIteratorReturn) InitTypes(ctx *TypeContext) error {
	ctx.looseIteratorReturn = true
	return nil
}

func (LooseIteratorReturn) InitRuntime(ctx *RuntimeContext) error { return nil }

// RuntimeContext provides everything needed for runtime initialization
type RuntimeContext struct {
	// The VM instance
	VM *vm.VM

	// The driver instance (for Function constructor)
	Driver interface{}

	// Define a global value
	DefineGlobal func(name string, value vm.Value) error

	// Get built-in prototypes (set as initializers run)
	ObjectPrototype   vm.Value
	FunctionPrototype vm.Value
	ArrayPrototype    vm.Value

	// intrinsics holds function objects one initializer creates and a later
	// one must share by identity (e.g. Number.parseInt === parseInt). The
	// context is built per realm, so this is per realm too.
	intrinsics map[string]vm.Value
}

// SetIntrinsic records an intrinsic for initializers that run later.
func (ctx *RuntimeContext) SetIntrinsic(name string, v vm.Value) {
	if ctx.intrinsics == nil {
		ctx.intrinsics = make(map[string]vm.Value)
	}
	ctx.intrinsics[name] = v
}

// Intrinsic returns an intrinsic recorded by an earlier initializer.
func (ctx *RuntimeContext) Intrinsic(name string) (vm.Value, bool) {
	v, ok := ctx.intrinsics[name]
	return v, ok
}

// Priority constants for initialization order
const (
	PriorityObject         = 0   // Object must be first (base prototype)
	PriorityFunction       = 1   // Function second (inherits from Object)
	PriorityIterator       = 2   // Iterator types (needed for iterables)
	PriorityArray          = 3   // Array third (inherits from Object, implements Iterable)
	PriorityArguments      = 4   // Arguments object (array-like)
	PriorityGenerator      = 5   // Generator objects (inherits from Object, implements Iterable)
	PriorityAsyncGenerator = 6   // AsyncGenerator objects (like Generator but returns Promises)
	PriorityString         = 10  // String primitives
	PriorityNumber         = 11  // Number primitives
	PriorityBoolean        = 12  // Boolean primitives
	PriorityRegExp         = 13  // RegExp constructor
	PriorityMath           = 100 // Math object
	PriorityJSON           = 101 // JSON object
	PriorityConsole        = 102 // Console object
	PriorityDate           = 103 // Date constructor
)
