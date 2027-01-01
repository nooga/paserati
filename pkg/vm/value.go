package vm

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unsafe"
	"weak"
)

// cleanExponentialFormat removes leading zeros from exponent to match JS format
// e.g., "1e-07" -> "1e-7", "1e+25" -> "1e+25"
func cleanExponentialFormat(s string) string {
	// Find the 'e' or 'E'
	for i := 0; i < len(s); i++ {
		if s[i] == 'e' || s[i] == 'E' {
			// Check if next char is + or -
			if i+1 < len(s) && (s[i+1] == '+' || s[i+1] == '-') {
				sign := s[i+1]
				// Remove leading zeros from exponent
				expStart := i + 2
				j := expStart
				for j < len(s) && s[j] == '0' {
					j++
				}
				// If all zeros or no digits after sign, keep one zero
				if j >= len(s) {
					return s[:i+2] + "0"
				}
				// Reconstruct: mantissa + e + sign + trimmed exponent
				return s[:i+1] + string(sign) + s[j:]
			}
			break
		}
	}
	return s
}

type ValueType uint8

const (
	TypeUndefined ValueType = iota
	TypeNull

	TypeString
	TypeSymbol

	TypeFloatNumber
	TypeIntegerNumber
	TypeBigInt

	TypeBoolean

	TypeFunction
	TypeNativeFunction
	TypeNativeFunctionWithProps
	TypeAsyncNativeFunction
	TypeClosure
	TypeBoundFunction

	TypeObject
	TypeDictObject

	TypeArray
	TypeArguments
	TypeGenerator
	TypeAsyncGenerator
	TypePromise
	TypeRegExp
	TypeMap
	TypeSet
	TypeWeakMap
	TypeWeakSet
	TypeWeakRef
	TypeFinalizationRegistry
	TypeArrayBuffer
	TypeSharedArrayBuffer
	TypeTypedArray
	TypeDataView
	TypeProxy
	TypeHole          // Internal marker for array holes (sparse arrays)
	TypeUninitialized // TDZ marker for let/const before initialization
)

// String returns a human-readable string representation of the ValueType
func (vt ValueType) String() string {
	switch vt {
	case TypeNull:
		return "null"
	case TypeUndefined:
		return "undefined"
	case TypeString:
		return "string"
	case TypeSymbol:
		return "symbol"
	case TypeFloatNumber, TypeIntegerNumber:
		return "number"
	case TypeBigInt:
		return "bigint"
	case TypeBoolean:
		return "boolean"
	case TypeFunction:
		return "function"
	case TypeNativeFunction, TypeNativeFunctionWithProps, TypeAsyncNativeFunction:
		return "native function"
	case TypeClosure:
		return "closure"
	case TypeBoundFunction:
		return "bound function"
	case TypeObject:
		return "object"
	case TypeDictObject:
		return "dict object"
	case TypeArray:
		return "array"
	case TypeArguments:
		return "arguments"
	case TypeGenerator:
		return "generator"
	case TypeAsyncGenerator:
		return "async generator"
	case TypePromise:
		return "promise"
	case TypeRegExp:
		return "regexp"
	case TypeMap:
		return "map"
	case TypeSet:
		return "set"
	case TypeWeakMap:
		return "weakmap"
	case TypeWeakSet:
		return "weakset"
	case TypeWeakRef:
		return "weakref"
	case TypeFinalizationRegistry:
		return "finalizationregistry"
	case TypeArrayBuffer:
		return "arraybuffer"
	case TypeSharedArrayBuffer:
		return "sharedarraybuffer"
	case TypeTypedArray:
		return "typed array"
	case TypeDataView:
		return "dataview"
	case TypeProxy:
		return "proxy"
	default:
		return "unknown"
	}
}

type SymbolObject struct {
	Object
	value          string
	Registered     bool // true for Symbol.for() symbols (cannot be WeakMap/WeakSet keys)
	HasDescription bool // true when Symbol was created with an explicit description argument
}

// CanBeHeldWeakly returns true if this value can be used as a WeakMap/WeakSet
// key or a WeakRef/FinalizationRegistry target. Per ECMAScript spec: objects
// (which functions are too - v.IsObject()'s [TypeObject,TypeProxy] range
// predates the function ValueTypes in the enum, so check IsCallable()
// alongside it) and non-registered symbols can be held weakly.
func (v Value) CanBeHeldWeakly() bool {
	if v.IsObject() || v.IsCallable() {
		return true
	}
	if v.typ == TypeSymbol {
		sym := (*SymbolObject)(v.obj)
		return !sym.Registered
	}
	return false
}

// execResultMeta stores lazy exec/match result metadata.
// Only allocated for arrays returned by RegExp.exec or String.match.
type execResultMeta struct {
	index      int
	input      string
	groups     Value // null-prototype object of named captures, or Undefined
	indices    Value // the d flag's indices array; only meaningful when hasIndices
	hasIndices bool
}

// get returns the exec-result property `name` holds, if it is one of them.
func (m *execResultMeta) get(name string) (Value, bool) {
	switch name {
	case "index":
		return NumberValue(float64(m.index)), true
	case "input":
		return NewString(m.input), true
	case "groups":
		return m.groups, true
	case "indices":
		if m.hasIndices {
			return m.indices, true
		}
	}
	return Undefined, false
}

// keys lists the exec-result properties in their creation order.
func (m *execResultMeta) keys() []string {
	if m.hasIndices {
		return []string{"index", "input", "groups", "indices"}
	}
	return []string{"index", "input", "groups"}
}

type ArrayObject struct {
	Object
	length       int
	elements     []Value
	properties   *namedProps             // Named properties (see namedProps) (e.g., "index", "input" for match results)
	propertyDesc map[string]PropertyDesc // Property descriptors for named properties
	symbolProps  map[*SymbolObject]Value // Symbol-keyed properties (e.g., Symbol.iterator override)
	// symbolPropOrder tracks symbolProps' keys in creation order - a Go map
	// has none, but ECMA-262 10.1.11 OrdinaryOwnPropertyKeys requires
	// symbol-keyed own properties to enumerate in the order they were
	// created (verified against Node: two symbols added to an array
	// enumerate in insertion order via Object.getOwnPropertySymbols and
	// Reflect.ownKeys, and stay after every string key regardless of when
	// each was added relative to the symbols). See OwnSymbolKeys.
	symbolPropOrder []*SymbolObject
	// symbolPropertyDesc/symbolGetters/symbolSetters are the symbol-keyed
	// counterparts of propertyDesc/getters/setters above, backing
	// Object.defineProperty(arr, sym, {...}) - previously a silent no-op for
	// arrays (paserati task_778749f8 follow-up): symbolProps only ever held a
	// bare value with no attribute tracking and no accessor storage at all, so
	// a non-default writable/enumerable/configurable combination, or a
	// get/set pair, defined via Object.defineProperty on a symbol key
	// couldn't be represented and defineProperty quietly dropped it. See
	// DefineSymbolProperty/DefineSymbolAccessorProperty/GetOwnSymbolAccessor
	// and ArrayDefineOwnSymbolProperty (array_props.go).
	symbolPropertyDesc map[*SymbolObject]PropertyDesc
	symbolGetters      map[*SymbolObject]Value
	symbolSetters      map[*SymbolObject]Value
	getters            map[string]Value // Accessor getters for named properties
	setters            map[string]Value // Accessor setters for named properties
	extensible         bool             // When false, no new properties can be added (for Object.freeze/seal)
	frozen             bool             // When true, elements are also non-writable and non-configurable
	sealed             bool             // When true (Object.seal, or frozen), elements are non-configurable
	// lengthNonWritable tracks Object.defineProperty(arr, "length",
	// {writable: false}) - stored inverted (zero value = writable, the ES
	// default) so every existing ArrayObject construction site, which
	// zero-initializes this field, doesn't need updating. See
	// IsLengthWritable/SetLengthWritable.
	lengthNonWritable bool
	execMeta          *execResultMeta // Lazy exec result properties (nil for normal arrays)
	// Subclass prototype override: for `class S extends Array {} new S()` instances,
	// this points at S.prototype (whose own [[Prototype]] chains through Array.prototype).
	// Zero value (TypeUndefined) means use the realm's intrinsic ArrayPrototype.
	prototype Value
	// Properties is the side table holding private fields/methods/accessors
	// for a `class S extends Array {}` instance (see properties_table.go).
	// Ordinary named/symbol properties still go through the fields above -
	// this table exists only so ArrayObject can reuse PlainObject's private-
	// member storage instead of duplicating it. Allocated lazily.
	Properties *PlainObject

	// sparse holds the elements at indices >= len(elements) that a write
	// placed too far past the dense end to grow elements for (see
	// sparseMaxGap; paserati#544). Every key k satisfies
	// len(elements) <= k < length: dense growth absorbs the keys it reaches,
	// and truncating length deletes those past it. Attributes are tracked in
	// propertyDesc exactly as for dense elements. nil when there are none -
	// a single pointer, so ordinary arrays pay 8 bytes for it.
	sparse *sparseElements
}

// sparseElements is an array's sparse element store (ArrayObject.sparse).
type sparseElements struct {
	m map[int]Value
	// max is an upper bound on m's keys (exact until a delete or
	// truncation), used to tell when the array has filled in enough to go
	// back to dense storage.
	max int
}

func (s *sparseElements) len() int {
	if s == nil {
		return 0
	}
	return len(s.m)
}

func (s *sparseElements) get(i int) (Value, bool) {
	if s == nil {
		return Undefined, false
	}
	v, ok := s.m[i]
	return v, ok
}

// entries returns the index->value map, nil for no sparse elements.
func (s *sparseElements) entries() map[int]Value {
	if s == nil {
		return nil
	}
	return s.m
}

// namedProps is an array's string-keyed own data properties that aren't
// held as elements (ArrayObject.properties), plus the creation order of
// every own named key - data or accessor, excluding array indices - which a
// Go map alone can't give Object.keys and friends (paserati#548).
type namedProps struct {
	m     map[string]Value
	order []string
}

// noteNamedKey records name in the creation order if it isn't an own
// property yet. Array-index keys are ordered numerically instead.
func (a *ArrayObject) noteNamedKey(name string) {
	if _, isIndex := tryParseArrayIndex(name); isIndex {
		return
	}
	if a.properties != nil {
		if _, ok := a.properties.m[name]; ok {
			return
		}
	}
	if _, ok := a.getters[name]; ok {
		return
	}
	if _, ok := a.setters[name]; ok {
		return
	}
	if a.properties == nil {
		a.properties = &namedProps{m: make(map[string]Value)}
	}
	a.properties.order = append(a.properties.order, name)
}

// putNamed stores a named data property, noting it in the creation order.
func (a *ArrayObject) putNamed(name string, v Value) {
	a.noteNamedKey(name)
	if a.properties == nil {
		a.properties = &namedProps{m: make(map[string]Value)}
	}
	a.properties.m[name] = v
}

// dropNamed removes a named data property and its place in the creation
// order.
func (a *ArrayObject) dropNamed(name string) {
	if a.properties == nil {
		return
	}
	delete(a.properties.m, name)
	for i, k := range a.properties.order {
		if k == name {
			a.properties.order = append(a.properties.order[:i], a.properties.order[i+1:]...)
			break
		}
	}
}

// dropSparse deletes sparse element i, releasing the store once empty.
func (a *ArrayObject) dropSparse(i int) {
	if a.sparse == nil {
		return
	}
	delete(a.sparse.m, i)
	if len(a.sparse.m) == 0 {
		a.sparse = nil
	}
}

// PropertyDesc stores property descriptor attributes
type PropertyDesc struct {
	Writable     bool
	Enumerable   bool
	Configurable bool
}

type ArgumentsObject struct {
	Object
	length      int
	args        []Value
	callee      Value                   // The function that created this arguments object
	isStrict    bool                    // Whether the arguments object is from strict mode code
	symbolProps map[*SymbolObject]Value // Symbol-keyed properties (e.g., Symbol.iterator)
	namedProps  map[string]Value        // Overflow storage for arbitrary named properties
	mapped      []*Upvalue              // Sloppy-mode mapped parameters: upvalues on the parameter registers (see mappedGet)
	numMapped   int                     // Number of mapped parameters (0 = unmapped)

	// argDescs/deletedProps back the arguments exotic object's own property
	// descriptors (ES 10.4.4) once anything has touched them via
	// Object.defineProperty or delete - see arguments_props.go. Absent from
	// argDescs (and not in deletedProps) means "use the
	// CreateMappedArgumentsObject default for this key": a data property
	// {writable:true, enumerable:true, configurable:true} for numeric
	// indices below the original argument count, live-linked to the
	// parameter register when index < numMapped.
	argDescs     map[string]*ArgDescriptor
	deletedProps map[string]bool

	// The rest backs the arguments object's ordinary-object behavior
	// (paserati#535): creation order for [[OwnPropertyKeys]], symbol
	// attributes, [[Extensible]], and the %ThrowTypeError% that strict-mode
	// callee's accessor uses.
	named         []string                // non-index, non-length/callee keys in creation order
	symOrder      []*SymbolObject         // symbol keys in creation order
	symNonEnum    map[*SymbolObject]bool  // symbol keys created non-enumerable (Symbol.iterator)
	symLocked     map[*SymbolObject]uint8 // 1 = non-configurable (sealed), 2 = also non-writable (frozen)
	nonExtensible bool
	thrower       Value
}

// ArgDescriptor overrides an arguments object's default per-key attributes
// once Object.defineProperty (or an equivalent internal operation) has
// touched that key. See arguments_props.go for how these are resolved,
// applied, and kept in sync with the live parameter binding.
type ArgDescriptor struct {
	IsAccessor bool
	Value      Value // data value; authoritative only once Unmapped (or key was never a live-mapped index)
	Getter     Value
	Setter     Value
	HasGetter  bool
	HasSetter  bool

	Writable     bool // meaningful only when !IsAccessor
	Enumerable   bool
	Configurable bool

	// Unmapped is set once ES 10.4.4.7 [[DefineOwnProperty]] step 6 has
	// severed this index's live binding to the parameter register (by
	// setting writable:false or by converting to an accessor). Only
	// meaningful for numeric-index keys.
	Unmapped bool
}

// GeneratorState represents the execution state of a generator
// This allows the generator to resume execution from where it left off
type GeneratorState int

const (
	GeneratorStart          GeneratorState = iota // Just created, prologue not yet executed
	GeneratorSuspendedStart                       // Prologue executed, ready for first .next()
	GeneratorSuspendedYield                       // Suspended at a yield expression
	GeneratorExecuting                            // Currently executing
	GeneratorCompleted                            // Completed (returned or threw)
)

// String returns a human-readable name for the generator state
func (gs GeneratorState) String() string {
	switch gs {
	case GeneratorStart:
		return "Start"
	case GeneratorSuspendedStart:
		return "SuspendedStart"
	case GeneratorSuspendedYield:
		return "SuspendedYield"
	case GeneratorExecuting:
		return "Executing"
	case GeneratorCompleted:
		return "Completed"
	default:
		return "Unknown"
	}
}

// GeneratorFrame stores the execution state of a suspended generator
// This allows the generator to resume execution from where it left off
// SuspendedFrame stores execution state when a function is suspended
// Used by both generators (yield) and async functions (await)
type SuspendedFrame struct {
	pc         int     // Program counter - next instruction to execute
	registers  []Value // Register state at suspension point
	locals     []Value // Local variable state
	stackBase  int     // Base of this frame's stack
	suspendPC  int     // PC of the suspend instruction (yield/await) for resumption
	outputReg  byte    // Register where sent/resolved value should be stored on resumption
	thisValue  Value   // The 'this' value for this frame (must be preserved across suspensions)
	homeObject Value   // The [[HomeObject]] for super property access (must be preserved for object literal methods)
	// openUpvalues is the head of this frame's open-upvalue list (Upvalue.next
	// chain). Generators/async functions do NOT close their captures on
	// suspend - a suspended closure over a `let` must stay live - so the list
	// must survive the suspend and be restored on resume, then closed when the
	// function finally completes.
	openUpvalues *Upvalue
	// spillSlots preserves this frame's overflow locals (used once a function
	// has more than 255 live registers) across a suspend. Without this, a
	// resumed frame keeps whatever spillSlots array the reused CallFrame slot
	// last had (from some unrelated prior call) instead of this instance's
	// own, so its own direct spill-slot reads/writes after resume would
	// diverge from a closure's still-correctly-aliased view of the original
	// array. This mirrors the register-stack aliasing bug #247's
	// relocateOpenUpvalues fixed - see that function's doc comment, which
	// flagged this exact gap as pre-existing and out of scope there. nil when
	// the function never spills, which is the common case.
	spillSlots []Value
	// withObjects are the frame's own with-statement objects at the suspend
	// point, re-pushed on resume (see with_stack.go).
	withObjects []Value
}

// GeneratorFrame is an alias for backwards compatibility
type GeneratorFrame = SuspendedFrame

// GeneratorObject represents a JavaScript generator instance
// Based on the design from docs/archived/generators-implementation-plan.md
type GeneratorObject struct {
	Object
	Function              Value           // The generator function
	State                 GeneratorState  // Current state (suspended/completed/executing)
	Frame                 *SuspendedFrame // Execution frame (nil if completed)
	YieldedValue          Value           // Last yielded value
	ReturnValue           Value           // Final return value (when completed)
	Done                  bool            // True when generator is exhausted
	Args                  []Value         // Arguments passed when the generator was created
	This                  Value           // The 'this' value for the generator context
	Prototype             Value           // Per-instance [[Prototype]]: the generator function's own .prototype property (resolved eagerly at creation time per ECMAScript 14.4.10/14.5.10), or the intrinsic Generator/AsyncGeneratorPrototype - and, since #418, an arbitrary override via Object.setPrototypeOf (any object-kind Value, or an explicit Null)
	DelegatedIterator     Value           // Iterator being delegated to (for yield* forwarding of .return()/.throw())
	DelegationResult      Value           // Result value when delegation completed via external throw/return with done:true
	DelegationResultReady bool            // Flag indicating DelegationResult is set (needed because result could be undefined)
	Properties            *PlainObject    // Own properties side table, see OwnPropertiesTable (paserati#529)

	// asyncPending is the completion waiting for the finally block the body
	// is suspended in (enterGeneratorBody), for sync generators too.
	asyncPending asyncGenPending

	// Async generator state (async_generator.go). isAsync marks an
	// AsyncGeneratorObject; asyncAwaiting is the promise the body is parked
	// on after an OpAwait (nil when suspended at a yield or not running).
	isAsync       bool
	asyncAwaiting *PromiseObject
	asyncState    asyncGenState
	asyncQueue    []asyncGenRequest
	// asyncDelegating is set while a yield* runs; asyncDelegate is its inner
	// iterator and asyncDelegateNext the cached next method.
	asyncDelegating   bool
	asyncDelegate     Value
	asyncDelegateNext Value
}

type AsyncGeneratorObject GeneratorObject

// SetPrototype overrides the per-instance [[Prototype]] (for subclassing, or
// an explicit Object.setPrototypeOf - #418).
func (g *GeneratorObject) SetPrototype(prototype Value) { g.Prototype = prototype }

// GetPrototype returns the per-instance prototype, or Undefined if unset
// (callers should fall back to the realm's GeneratorPrototype) - in
// practice always set, since call.go resolves it eagerly at creation time.
func (g *GeneratorObject) GetPrototype() Value { return g.Prototype }

// SetPrototype overrides the per-instance [[Prototype]] (for subclassing, or
// an explicit Object.setPrototypeOf - #418).
func (g *AsyncGeneratorObject) SetPrototype(prototype Value) { g.Prototype = prototype }

// GetPrototype returns the per-instance prototype, or Undefined if unset
// (callers should fall back to the realm's AsyncGeneratorPrototype) - in
// practice always set, since call.go resolves it eagerly at creation time.
func (g *AsyncGeneratorObject) GetPrototype() Value { return g.Prototype }

type MapObject struct {
	Object
	size       int
	entries    map[mapKey]Value // key -> value
	keys       map[mapKey]Value // key -> original key (for key iteration)
	order      []mapKey         // insertion order of keys (for deterministic iteration)
	tombstones map[mapKey]bool  // keys that were deleted but still in order (for live iteration)
	Properties *PlainObject     // User-defined properties on the Map object
	prototype  Value            // Map prototype
}

type SetObject struct {
	Object
	size       int
	values     map[mapKey]Value // key -> original value (for value iteration)
	order      []mapKey         // insertion order of values (for deterministic iteration)
	tombstones map[mapKey]bool  // values that were deleted but still in order (for live iteration)
	Properties *PlainObject     // User-defined properties on the Set object
	prototype  Value            // Set prototype
}

// WeakMapEntry holds a weak reference to the key and a strong reference to the value
type WeakMapEntry struct {
	keyWeak weak.Pointer[byte] // Weak reference to check if key is still alive
	value   Value              // Strong reference to the value
}

// WeakMapObject implements ECMAScript WeakMap using Go's weak package.
// Keys must be objects (not primitives) and are held weakly, allowing GC.
type WeakMapObject struct {
	Object
	entries    map[uintptr]*WeakMapEntry // pointer address -> entry
	prototype  Value                     // [[Prototype]] for cross-realm support
	Properties *PlainObject              // Own properties side table, see OwnPropertiesTable (paserati#529)
}

// WeakSetEntry holds a weak reference to a value
type WeakSetEntry struct {
	valueWeak weak.Pointer[byte] // Weak reference to check if value is still alive
}

// WeakSetObject implements ECMAScript WeakSet using Go's weak package.
// Values must be objects and are held weakly, allowing GC.
type WeakSetObject struct {
	Object
	entries    map[uintptr]*WeakSetEntry // pointer address -> entry
	prototype  Value                     // Per-instance [[Prototype]] override for subclassing; Undefined = intrinsic
	Properties *PlainObject              // Own properties side table, see OwnPropertiesTable (paserati#529)
}

func (ws *WeakSetObject) SetPrototype(p Value) { ws.prototype = p }
func (ws *WeakSetObject) GetPrototype() Value  { return ws.prototype }

// WeakRefObject implements ECMAScript WeakRef using Go's weak package.
// A WeakRef holds a weak reference to a target object.
type WeakRefObject struct {
	Object
	targetWeak weak.Pointer[byte] // Weak reference to the target object
	targetType ValueType          // Original ValueType of the target, restored on Deref
	prototype  Value              // [[Prototype]] for cross-realm support
	Properties *PlainObject       // Own properties side table, see OwnPropertiesTable (paserati#529)
}

// finalizationRegistryCell mirrors the spec's per-registration Record:
// { [[WeakRefTarget]], [[HeldValue]], [[UnregisterToken]] }. The target is
// held weakly (via Go's weak package, matching WeakRef/WeakMap/WeakSet)
// though nothing currently dereferences it: this runtime has no host GC
// hook, so cleanupCallback is never invoked - register()/unregister() are a
// pure bookkeeping API per Test262 (no test depends on actual reclamation).
type finalizationRegistryCell struct {
	targetWeak weak.Pointer[byte]
	heldValue  Value
	hasToken   bool
	tokenPtr   uintptr // pointer identity of [[UnregisterToken]], for unregister() matching
}

// FinalizationRegistryObject implements ECMAScript FinalizationRegistry.
type FinalizationRegistryObject struct {
	Object
	cleanupCallback Value
	cells           []*finalizationRegistryCell
	prototype       Value
	Properties      *PlainObject // Own properties side table, see OwnPropertiesTable (paserati#529)
}

func (fr *FinalizationRegistryObject) GetPrototype() Value  { return fr.prototype }
func (fr *FinalizationRegistryObject) SetPrototype(p Value) { fr.prototype = p }

// Register appends a new cell. hasToken/token mirror the optional third
// "unregisterToken" argument (empty when hasToken is false).
func (fr *FinalizationRegistryObject) Register(target, heldValue Value, hasToken bool, token Value) {
	cell := &finalizationRegistryCell{
		targetWeak: weak.Make((*byte)(target.obj)),
		heldValue:  heldValue,
		hasToken:   hasToken,
	}
	if hasToken {
		cell.tokenPtr = uintptr(token.obj)
	}
	fr.cells = append(fr.cells, cell)
}

// Unregister removes every cell whose [[UnregisterToken]] matches token
// (SameValue, via pointer identity), returning true if any were removed.
func (fr *FinalizationRegistryObject) Unregister(token Value) bool {
	tokenPtr := uintptr(token.obj)
	removed := false
	kept := fr.cells[:0]
	for _, cell := range fr.cells {
		if cell.hasToken && cell.tokenPtr == tokenPtr {
			removed = true
			continue
		}
		kept = append(kept, cell)
	}
	fr.cells = kept
	return removed
}

// NewFinalizationRegistry creates a new FinalizationRegistry with the given
// cleanup callback and prototype (never Undefined - callers pass the
// resolved GetPrototypeFromConstructor result, defaulting to the realm's
// FinalizationRegistryPrototype).
func NewFinalizationRegistry(cleanupCallback Value, prototype Value) Value {
	frObj := &FinalizationRegistryObject{cleanupCallback: cleanupCallback, prototype: prototype}
	return Value{typ: TypeFinalizationRegistry, obj: unsafe.Pointer(frObj)}
}

func (v Value) AsFinalizationRegistry() *FinalizationRegistryObject {
	if v.typ != TypeFinalizationRegistry {
		return nil
	}
	return (*FinalizationRegistryObject)(v.obj)
}

type ProxyObject struct {
	Object
	target  Value // The target object being proxied
	handler Value // The handler object with traps
	Revoked bool  // Whether the proxy has been revoked
	// privates holds private elements added to the proxy itself (a proxy
	// returned from a base constructor gets the derived class's fields);
	// they never go through the handler's traps.
	privates *PlainObject
}

// Target returns the proxy's target object
func (p *ProxyObject) Target() Value {
	return p.target
}

// Handler returns the proxy's handler object
func (p *ProxyObject) Handler() Value {
	return p.handler
}

type BigIntObject struct {
	Object
	value *big.Int
}

type Value struct {
	typ     ValueType
	payload uint64
	obj     unsafe.Pointer
}

// newErrorHelper constructs an error exception, clearing currentNewTarget to prevent
// interference from outer ConstructWithNewTarget contexts (e.g., a custom newTarget
// with a throwing prototype getter would prevent the error object from being created).
//
// Guards against unbounded recursion via constructingIntrinsicError (#231):
// if constructing this error's instance is itself what needs the engine to
// raise another intrinsic error (e.g. a reassigned constructor that isn't
// callable as a plain function, or a revoked Proxy's apply trap), that
// nested attempt must not call back out to (possibly the very same) ctor
// again - see constructingIntrinsicError's doc comment on the VM struct.
func (vm *VM) newErrorHelper(name string, message string) error {
	ctor, _ := vm.GetGlobal(name)
	if ctor != Undefined && !vm.constructingIntrinsicError {
		if exc, ok := vm.callIntrinsicErrorCtor(ctor, message); ok {
			return exc
		}
	}
	// Fallback generic error object
	obj := NewObject(Null).AsPlainObject()
	obj.SetOwn("name", NewString(name))
	obj.SetOwn("message", NewString(message))
	return exceptionError{exception: NewValueFromPlainObject(obj)}
}

// callIntrinsicErrorCtor calls ctor(message) to build an intrinsic error's
// instance, guarding constructingIntrinsicError for the duration via defer -
// not a plain assignment before and after the call - so that even a panic
// inside vm.Call (recovered higher up, in vm.run()'s top-level recover())
// can't leave the guard stuck true. Left stuck, every subsequent internal
// error for the rest of the VM's lifetime would silently degrade to the
// prototype-less fallback object below instead of a real error instance.
func (vm *VM) callIntrinsicErrorCtor(ctor Value, message string) (error, bool) {
	vm.constructingIntrinsicError = true
	defer func() { vm.constructingIntrinsicError = false }()

	prevNewTarget := vm.currentNewTarget
	vm.currentNewTarget = Undefined
	errObj, callErr := vm.Call(ctor, Undefined, []Value{NewString(message)})
	vm.currentNewTarget = prevNewTarget
	if callErr != nil {
		return nil, false
	}
	return exceptionError{exception: errObj}, true
}

// NewTypeError constructs a TypeError exception error for builtin helpers to return
// ErrUnwinding is returned by a native function that detected an exception
// already being thrown by the VM (from user code it called into). The call
// boundary drops it in favour of that in-flight exception.
var ErrUnwinding = errors.New("VM unwinding")

func (vm *VM) NewTypeError(message string) error {
	return vm.newErrorHelper("TypeError", message)
}

// NewTypeErrorInRealm constructs a TypeError from a specific realm's TypeError constructor.
// Per ECMAScript, built-in functions throw errors from their own realm (§10.3.1 step 5-6).
func (vm *VM) NewTypeErrorInRealm(realm *Realm, message string) error {
	if realm == nil || realm == vm.currentRealm {
		return vm.NewTypeError(message)
	}
	return vm.newErrorHelperInRealm(realm, "TypeError", message)
}

// newErrorHelperInRealm constructs an error exception using a constructor from the specified realm.
// See newErrorHelper's doc comment for the constructingIntrinsicError guard (#231).
func (vm *VM) newErrorHelperInRealm(realm *Realm, name string, message string) error {
	ctor, ok := realm.GetGlobal(name)
	if ok && ctor != Undefined && !vm.constructingIntrinsicError {
		if exc, ok := vm.callIntrinsicErrorCtor(ctor, message); ok {
			return exc
		}
	}
	// Fallback to current realm
	return vm.newErrorHelper(name, message)
}

// NewReferenceError constructs a ReferenceError exception error for builtin helpers to return
func (vm *VM) NewReferenceError(message string) error {
	return vm.newErrorHelper("ReferenceError", message)
}

// NewRangeError constructs a RangeError exception error for builtin helpers to return
func (vm *VM) NewRangeError(message string) error {
	return vm.newErrorHelper("RangeError", message)
}

// NewSyntaxError constructs a SyntaxError exception error for builtin helpers to return
func (vm *VM) NewSyntaxError(message string) error {
	return vm.newErrorHelper("SyntaxError", message)
}

// NewURIError constructs a URIError exception error for builtin helpers to return
func (vm *VM) NewURIError(message string) error {
	return vm.newErrorHelper("URIError", message)
}

var (
	Undefined     = Value{typ: TypeUndefined}
	Null          = Value{typ: TypeNull}
	Hole          = Value{typ: TypeHole}          // Internal marker for array holes (sparse arrays)
	Uninitialized = Value{typ: TypeUninitialized} // TDZ marker for let/const before initialization
	True          = Value{typ: TypeBoolean, payload: 1}
	False         = Value{typ: TypeBoolean, payload: 0}
	NaN           = Value{typ: TypeFloatNumber, payload: math.Float64bits(math.NaN())}
)

func NumberValue(value float64) Value {
	return Value{typ: TypeFloatNumber, payload: uint64(math.Float64bits(value))}
}

func IntegerValue(value int32) Value {
	return Value{typ: TypeIntegerNumber, payload: uint64(int64(value))}
}

func BooleanValue(value bool) Value {
	if value {
		return True
	}
	return False
}

// CanonicalizeKeyedCollectionKey normalizes keys for Map/Set collections.
// Per ECMAScript spec, -0 is canonicalized to +0.
func CanonicalizeKeyedCollectionKey(key Value) Value {
	if key.typ == TypeFloatNumber {
		f := math.Float64frombits(key.payload)
		if f == 0 && math.Signbit(f) {
			return NumberValue(0)
		}
	}
	return key
}

func NewBigInt(value *big.Int) Value {
	return Value{typ: TypeBigInt, obj: unsafe.Pointer(&BigIntObject{value: value})}
}

// NewString stores the string's header (data pointer + length) directly in the
// Value's obj/payload fields instead of boxing it in a heap-allocated
// StringObject. The Go GC scans the unsafe.Pointer field, so the backing bytes
// stay alive as long as the Value is reachable; AsString reconstructs the
// string without copying via unsafe.String. The empty string stores a nil
// pointer (unsafe.StringData("") is not guaranteed dereferenceable).
func NewString(value string) Value {
	if len(value) == 0 {
		return Value{typ: TypeString}
	}
	return Value{
		typ:     TypeString,
		payload: uint64(len(value)),
		obj:     unsafe.Pointer(unsafe.StringData(value)),
	}
}

func NewSymbol(value string) Value {
	// NewSymbol creates a symbol with HasDescription=true (has an explicit description)
	return Value{typ: TypeSymbol, obj: unsafe.Pointer(&SymbolObject{value: value, HasDescription: true})}
}

// NewSymbolNoDescription creates a symbol with no description (Symbol() with no args)
func NewSymbolNoDescription() Value {
	return Value{typ: TypeSymbol, obj: unsafe.Pointer(&SymbolObject{value: "", HasDescription: false})}
}

func NewRegisteredSymbol(value string) Value {
	return Value{typ: TypeSymbol, obj: unsafe.Pointer(&SymbolObject{value: value, Registered: true, HasDescription: true})}
}

func NewArray() Value {
	return Value{typ: TypeArray, obj: unsafe.Pointer(&ArrayObject{extensible: true})}
}

func NewArguments(args []Value, callee Value, isStrict bool) Value {
	argObj := &ArgumentsObject{
		length:   len(args),
		args:     make([]Value, len(args)),
		callee:   callee,
		isStrict: isStrict,
	}
	copy(argObj.args, args)
	return Value{typ: TypeArguments, obj: unsafe.Pointer(argObj)}
}

// NewGenerator creates a new generator object with the given generator function
func NewGenerator(function Value) Value {
	genObj := &GeneratorObject{
		Function:     function,
		State:        GeneratorStart, // Start state - prologue not yet executed
		Frame:        nil,            // Will be created during prologue execution
		YieldedValue: Undefined,
		ReturnValue:  Undefined,
		Done:         false,
	}
	return Value{typ: TypeGenerator, obj: unsafe.Pointer(genObj)}
}

func NewAsyncGenerator(function Value) Value {
	genObj := &AsyncGeneratorObject{
		Function:     function,
		State:        GeneratorStart,
		Frame:        nil, // Will be created when generator starts
		YieldedValue: Undefined,
		ReturnValue:  Undefined,
		Done:         false,
		isAsync:      true,
	}
	return Value{typ: TypeAsyncGenerator, obj: unsafe.Pointer(genObj)}
}

// NewArrayWithArgs creates an array whose elements are exactly args, in
// order - e.g. NewArrayWithArgs([]Value{v}) is a one-element array [v], even
// when v is a number.
//
// This is NOT `Array(...)` constructor semantics: per ECMAScript 23.1.1.1,
// `new Array(n)` for a single numeric n creates a sparse array of LENGTH n
// (holes, not an array containing n). This function used to implement that
// special case directly, but its only caller that actually needs it - the
// real Array() constructor (pkg/builtins/array_init.go) - already detects
// and handles the single-numeric-argument form itself before ever reaching
// here (see its own `len(args) == 1 && args[0].IsNumber()` branch), so this
// function's special case was dead for that legitimate caller and pure
// poison for every other one, which all just want a literal array built
// from an already-computed slice of elements.
//
// The poison: any such caller whose computed result happened to be exactly
// one element and that element was a number (`[1, 5].slice(1)`, `JSON.parse
// ("[5]")`, ...) silently got back a length-N array of holes instead of the
// intended one-element array - see paserati#452, where this corrupted a
// spread-call's argument list and shifted every argument after it.
func NewArrayWithArgs(args []Value) Value {
	arr := NewArray()
	arrayObj := arr.AsArray()
	arrayObj.SetElements(args)
	return arr
}

// NewArrayWithLength creates an array with the specified length
func NewArrayWithLength(length int) Value {
	arr := NewArray()
	if length > 0 {
		arr.AsArray().SetLength(length)
	}
	return arr
}

// NewArrayWithPrototype creates an empty array whose [[Prototype]] override is
// `prototype`. Used by `new Subclass()` where Subclass extends Array, so that
// instance property lookups walk Subclass.prototype before falling through to
// Array.prototype. Pass Undefined to get the default intrinsic-prototype
// behavior of NewArray().
func NewArrayWithPrototype(prototype Value) Value {
	arr := &ArrayObject{extensible: true}
	if prototype.IsObject() {
		arr.prototype = prototype
	}
	return Value{typ: TypeArray, obj: unsafe.Pointer(arr)}
}

// SetPrototype overrides the per-instance [[Prototype]] (for subclassing).
func (a *ArrayObject) SetPrototype(prototype Value) {
	a.prototype = prototype
}

// GetPrototype returns the per-instance prototype override, or Undefined if
// none is set (callers should fall back to the realm's ArrayPrototype).
func (a *ArrayObject) GetPrototype() Value {
	return a.prototype
}

func NewMap() Value {
	mapObj := &MapObject{
		size:    0,
		entries: make(map[mapKey]Value),
		keys:    make(map[mapKey]Value),
	}
	return Value{typ: TypeMap, obj: unsafe.Pointer(mapObj)}
}

// SetPrototype overrides the per-instance [[Prototype]] (for subclassing).
func (m *MapObject) SetPrototype(prototype Value) { m.prototype = prototype }

// GetPrototype returns the per-instance prototype, or Undefined if unset.
func (m *MapObject) GetPrototype() Value { return m.prototype }

func NewSet() Value {
	setObj := &SetObject{
		size:   0,
		values: make(map[mapKey]Value),
	}
	return Value{typ: TypeSet, obj: unsafe.Pointer(setObj)}
}

// SetPrototype overrides the per-instance [[Prototype]] (for subclassing).
func (s *SetObject) SetPrototype(prototype Value) { s.prototype = prototype }

// GetPrototype returns the per-instance prototype, or Undefined if unset.
func (s *SetObject) GetPrototype() Value { return s.prototype }

func NewProxy(target Value, handler Value) Value {
	proxyObj := &ProxyObject{
		target:  target,
		handler: handler,
		Revoked: false,
	}
	return Value{typ: TypeProxy, obj: unsafe.Pointer(proxyObj)}
}

// NewWeakMap creates a new WeakMap object
func NewWeakMap() Value {
	wmObj := &WeakMapObject{
		entries: make(map[uintptr]*WeakMapEntry),
	}
	return Value{typ: TypeWeakMap, obj: unsafe.Pointer(wmObj)}
}

// NewWeakMapWithPrototype creates a new WeakMap object with a specific prototype
func NewWeakMapWithPrototype(prototype Value) Value {
	wmObj := &WeakMapObject{
		entries:   make(map[uintptr]*WeakMapEntry),
		prototype: prototype,
	}
	return Value{typ: TypeWeakMap, obj: unsafe.Pointer(wmObj)}
}

// GetPrototype returns the WeakMap's [[Prototype]]
func (wm *WeakMapObject) GetPrototype() Value {
	return wm.prototype
}

// SetPrototype overrides the per-instance [[Prototype]] (for subclassing).
func (wm *WeakMapObject) SetPrototype(p Value) { wm.prototype = p }

// NewWeakSet creates a new WeakSet object
func NewWeakSet() Value {
	wsObj := &WeakSetObject{
		entries: make(map[uintptr]*WeakSetEntry),
	}
	return Value{typ: TypeWeakSet, obj: unsafe.Pointer(wsObj)}
}

// NewWeakRef creates a new WeakRef object holding a weak reference to target
func NewWeakRef(target Value) Value {
	wrObj := &WeakRefObject{
		targetWeak: weak.Make((*byte)(target.obj)),
		targetType: target.typ,
	}
	return Value{typ: TypeWeakRef, obj: unsafe.Pointer(wrObj)}
}

// NewWeakRefWithPrototype creates a new WeakRef object with a specific prototype
func NewWeakRefWithPrototype(target Value, prototype Value) Value {
	wrObj := &WeakRefObject{
		targetWeak: weak.Make((*byte)(target.obj)),
		targetType: target.typ,
		prototype:  prototype,
	}
	return Value{typ: TypeWeakRef, obj: unsafe.Pointer(wrObj)}
}

// GetPrototype returns the WeakRef's [[Prototype]]
func (wr *WeakRefObject) GetPrototype() Value {
	return wr.prototype
}

// SetPrototype overrides the per-instance [[Prototype]] (for subclassing).
func (wr *WeakRefObject) SetPrototype(p Value) { wr.prototype = p }

// Deref returns the target object if it's still alive, or undefined if collected.
// The returned Value preserves the target's original ValueType (array, function,
// etc.) — load .Value() exactly once so a concurrent GC between the nil-check
// and the read can't hand us a dangling pointer.
func (wr *WeakRefObject) Deref() Value {
	p := wr.targetWeak.Value()
	if p == nil {
		return Undefined
	}
	return Value{typ: wr.targetType, obj: unsafe.Pointer(p)}
}

// mapKeyKind discriminates the flavor of a Map/Set key so keys of different
// types never collide even when their payloads coincide. mkDead (the zero
// value) matches no real key and marks a revived entry's stale order slot.
type mapKeyKind uint8

const (
	mkDead mapKeyKind = iota
	mkNull
	mkUndefined
	mkBoolFalse
	mkBoolTrue
	mkNumber
	mkString
	mkObject // objects/functions/symbols/bigint - reference identity by pointer
)

// nanKeyBits is the canonical bit pattern all NaN keys collapse to, so
// SameValueZero's NaN === NaN holds (distinct NaN payloads hash the same).
const nanKeyBits uint64 = 0x7FF8000000000001

// mapKey is an allocation-free Map/Set key. It replaces the old string hash
// (which allocated via strconv/fmt on every operation) with a comparable value
// struct: constructing one copies a tag plus a uint64 and, for strings, a
// header that aliases the existing backing - no heap work. Go compares/hashes
// the struct field-wise, giving the same SameValueZero partitioning the string
// keys did.
type mapKey struct {
	kind mapKeyKind
	bits uint64 // number bits (canonical) or pointer address
	str  string // string keys only
}

// hashKey maps a value to its Map/Set key under SameValueZero equality
// (NaN === NaN, +0 === -0). Allocation-free.
func hashKey(v Value) mapKey {
	switch v.Type() {
	case TypeNull:
		return mapKey{kind: mkNull}
	case TypeUndefined:
		return mapKey{kind: mkUndefined}
	case TypeString:
		return mapKey{kind: mkString, str: v.ToString()}
	case TypeBoolean:
		if v.AsBoolean() {
			return mapKey{kind: mkBoolTrue}
		}
		return mapKey{kind: mkBoolFalse}
	case TypeFloatNumber, TypeIntegerNumber:
		f := v.ToFloat()
		var bits uint64
		if math.IsNaN(f) {
			bits = nanKeyBits
		} else if f != 0 { // +0 and -0 collapse to bits 0 (SameValueZero)
			bits = math.Float64bits(f)
		}
		return mapKey{kind: mkNumber, bits: bits}
	default:
		// Objects (and functions/symbols/bigint) key on pointer identity, as
		// before. The Map/Set holds the key Value strongly, so the address
		// stays valid for the entry's lifetime and Go never moves heap objects.
		return mapKey{kind: mkObject, bits: uint64(uintptr(v.obj))}
	}
}

func (v Value) IsNumber() bool {
	return v.typ == TypeFloatNumber || v.typ == TypeIntegerNumber
}

func (v Value) IsFloatNumber() bool {
	return v.typ == TypeFloatNumber
}

func (v Value) IsIntegerNumber() bool {
	return v.typ == TypeIntegerNumber
}

func (v Value) IsBigInt() bool {
	return v.typ == TypeBigInt
}

func (v Value) IsString() bool {
	return v.typ == TypeString
}

func (v Value) IsSymbol() bool {
	return v.typ == TypeSymbol
}

func (v Value) IsBoolean() bool {
	return v.typ == TypeBoolean
}

func (v Value) IsObject() bool {
	// The object ValueTypes form a contiguous span [TypeObject, TypeProxy], so this
	// range check is equivalent to (and much faster than) an 18-way OR-chain — it
	// rejects the common non-object case (numbers) in one comparison instead of 18.
	// TestIsObjectExhaustive locks in the equivalence; if a type is ever inserted
	// mid-enum and breaks contiguity, that test fails.
	return v.typ >= TypeObject && v.typ <= TypeProxy
}

func (v Value) IsDictObject() bool {
	return v.typ == TypeDictObject
}

func (v Value) IsArray() bool {
	return v.typ == TypeArray
}

func (v Value) IsArguments() bool {
	return v.typ == TypeArguments
}

func (v Value) IsGenerator() bool {
	return v.typ == TypeGenerator
}

func (v Value) IsCallable() bool {
	if v.typ == TypeFunction || v.typ == TypeNativeFunction || v.typ == TypeNativeFunctionWithProps || v.typ == TypeClosure || v.typ == TypeBoundFunction {
		return true
	}
	// Proxy is callable if its target is callable
	if v.typ == TypeProxy {
		proxy := v.AsProxy()
		if proxy != nil && !proxy.Revoked {
			return proxy.Target().IsCallable()
		}
	}
	return false
}

func (v Value) IsFunction() bool {
	return v.typ == TypeFunction || v.typ == TypeClosure || v.typ == TypeNativeFunction ||
		v.typ == TypeNativeFunctionWithProps || v.typ == TypeAsyncNativeFunction || v.typ == TypeBoundFunction
}

func (v Value) IsClosure() bool {
	return v.typ == TypeClosure
}

func (v Value) IsNativeFunction() bool {
	return v.typ == TypeNativeFunction || v.typ == TypeNativeFunctionWithProps || v.typ == TypeAsyncNativeFunction
}

func (v Value) Type() ValueType {
	return v.typ
}

func (v Value) TypeName() string {
	switch v.typ {
	case TypeUndefined:
		return "undefined"
	case TypeNull:
		return "null"
	case TypeBoolean:
		return "boolean"
	case TypeFloatNumber, TypeIntegerNumber:
		return "number"
	case TypeBigInt:
		return "bigint"
	case TypeString:
		return "string"
	case TypeSymbol:
		return "symbol"
	case TypeFunction, TypeClosure, TypeNativeFunction, TypeNativeFunctionWithProps, TypeAsyncNativeFunction, TypeBoundFunction:
		return "function"
	case TypeProxy:
		// Proxy typeof depends on whether the target is callable
		proxy := v.AsProxy()
		if proxy.target.IsCallable() {
			return "function"
		}
		return "object"
	case TypeObject, TypeDictObject, TypeArray, TypeArguments, TypeRegExp, TypeTypedArray,
		TypeDataView, TypeGenerator, TypeAsyncGenerator, TypePromise, TypeMap, TypeSet,
		TypeArrayBuffer, TypeSharedArrayBuffer, TypeWeakMap, TypeWeakSet, TypeWeakRef,
		TypeFinalizationRegistry:
		return "object"
	default:
		return fmt.Sprintf("<unknown type: %d>", v.typ)
	}
}

func (v Value) AsFloat() float64 {
	if v.typ != TypeFloatNumber {
		panic("value is not a float")
	}
	return math.Float64frombits(uint64(v.payload))
}

func (v Value) AsInteger() int32 {
	if v.typ != TypeIntegerNumber {
		panic("value is not an integer")
	}
	return int32(v.payload)
}

func (v Value) AsBigInt() *big.Int {
	if v.typ != TypeBigInt {
		panic("value is not a big int")
	}
	return (*BigIntObject)(v.obj).value
}

func (v Value) AsString() string {
	if v.typ != TypeString {
		panic("value is not a string")
	}
	if v.payload == 0 {
		return ""
	}
	return unsafe.String((*byte)(v.obj), int(v.payload))
}

func (v Value) AsSymbol() string {
	if v.typ != TypeSymbol {
		panic("value is not a symbol")
	}
	return (*SymbolObject)(v.obj).value
}

// AsSymbolObject returns the underlying SymbolObject pointer for symbol values
// ObjectIdentity returns an identity for an object-kind value, usable as a
// map key for cycle detection (JSON.stringify).
func (v Value) ObjectIdentity() uintptr { return uintptr(v.obj) }

func (v Value) AsSymbolObject() *SymbolObject {
	if v.typ != TypeSymbol {
		panic("value is not a symbol")
	}
	return (*SymbolObject)(v.obj)
}

func (v Value) AsObject() *Object {
	if v.typ != TypeObject {
		panic("value is not an object")
	}
	return (*Object)(v.obj)
}

func (v Value) AsPlainObject() *PlainObject {
	if v.typ != TypeObject {
		panic("value is not an object")
	}
	return (*PlainObject)(v.obj)
}

func (v Value) AsDictObject() *DictObject {
	if v.typ != TypeDictObject {
		panic("value is not a dict object")
	}
	return (*DictObject)(v.obj)
}

func (v Value) AsArray() *ArrayObject {
	if v.typ != TypeArray {
		panic("value is not an array")
	}
	return (*ArrayObject)(v.obj)
}

func (v Value) AsArguments() *ArgumentsObject {
	if v.typ != TypeArguments {
		panic("value is not an arguments object")
	}
	return (*ArgumentsObject)(v.obj)
}

// NewValueFromArguments wraps an existing *ArgumentsObject back into a
// Value, e.g. to use as the `this` binding when calling an accessor getter/
// setter defined on it via Object.defineProperty.
func NewValueFromArguments(a *ArgumentsObject) Value {
	return Value{typ: TypeArguments, obj: unsafe.Pointer(a)}
}

func (v Value) AsGenerator() *GeneratorObject {
	if v.typ != TypeGenerator {
		panic("value is not a generator")
	}
	return (*GeneratorObject)(v.obj)
}

func (v Value) AsAsyncGenerator() *AsyncGeneratorObject {
	if v.typ != TypeAsyncGenerator {
		panic("value is not an async generator")
	}
	return (*AsyncGeneratorObject)(v.obj)
}

func (v Value) AsPromise() *PromiseObject {
	if v.typ != TypePromise {
		return nil
	}
	return (*PromiseObject)(v.obj)
}

func (v Value) AsMap() *MapObject {
	if v.typ != TypeMap {
		panic("value is not a map")
	}
	return (*MapObject)(v.obj)
}

func (v Value) AsSet() *SetObject {
	if v.typ != TypeSet {
		panic("value is not a set")
	}
	return (*SetObject)(v.obj)
}

func (v Value) AsProxy() *ProxyObject {
	if v.typ != TypeProxy {
		panic("value is not a proxy")
	}
	return (*ProxyObject)(v.obj)
}

func (v Value) AsWeakMap() *WeakMapObject {
	if v.typ != TypeWeakMap {
		panic("value is not a weakmap")
	}
	return (*WeakMapObject)(v.obj)
}

func (v Value) AsWeakSet() *WeakSetObject {
	if v.typ != TypeWeakSet {
		panic("value is not a weakset")
	}
	return (*WeakSetObject)(v.obj)
}

func (v Value) AsWeakRef() *WeakRefObject {
	if v.typ != TypeWeakRef {
		panic("value is not a weakref")
	}
	return (*WeakRefObject)(v.obj)
}

func (v Value) AsFunction() *FunctionObject {
	if v.typ != TypeFunction {
		panic("value is not a function template")
	}
	return (*FunctionObject)(v.obj)
}

func (v Value) AsClosure() *ClosureObject {
	if v.typ != TypeClosure {
		panic("value is not a closure")
	}
	return (*ClosureObject)(v.obj)
}

func (v Value) AsNativeFunction() *NativeFunctionObject {
	if v.typ != TypeNativeFunction {
		panic("value is not a native function")
	}
	return (*NativeFunctionObject)(v.obj)
}

func (v Value) AsNativeFunctionWithProps() *NativeFunctionObjectWithProps {
	if v.typ != TypeNativeFunctionWithProps {
		panic("value is not a native function with props")
	}
	return (*NativeFunctionObjectWithProps)(v.obj)
}

func (v Value) AsAsyncNativeFunction() *AsyncNativeFunctionObject {
	if v.typ != TypeAsyncNativeFunction {
		panic("value is not an async native function")
	}
	return (*AsyncNativeFunctionObject)(v.obj)
}

func (v Value) AsBoundFunction() *BoundFunctionObject {
	if v.typ != TypeBoundFunction {
		panic("value is not a bound function")
	}
	return (*BoundFunctionObject)(v.obj)
}

func (v Value) AsBoolean() bool {
	if v.typ != TypeBoolean {
		panic("value is not a boolean")
	}
	return v.payload == 1
}

func (v Value) ToString() string {
	switch v.typ {
	case TypeString:
		return v.AsString()
	case TypeSymbol:
		return fmt.Sprintf("Symbol(%s)", (*SymbolObject)(v.obj).value)
	case TypeFloatNumber:
		f := v.AsFloat()
		// ECMAScript ToString specification (7.1.12.1):
		// Handle special cases first
		if math.IsNaN(f) {
			return "NaN"
		}
		if math.IsInf(f, 1) {
			return "Infinity"
		}
		if math.IsInf(f, -1) {
			return "-Infinity"
		}
		// Handle -0 (convert to 0)
		if f == 0 && math.Signbit(f) {
			return "0"
		}
		// Use exponential notation for very small or very large numbers
		absF := f
		if absF < 0 {
			absF = -absF
		}
		// If |f| < 1e-6 or |f| >= 1e21, use exponential notation
		// Otherwise use fixed notation
		if absF != 0 && (absF < 1e-6 || absF >= 1e21) {
			// Use exponential notation and clean up format (remove leading zeros from exponent)
			exp := strconv.FormatFloat(f, 'e', -1, 64)
			return cleanExponentialFormat(exp)
		}
		// Use fixed notation
		return strconv.FormatFloat(f, 'f', -1, 64)
	case TypeIntegerNumber:
		return strconv.FormatInt(int64(v.AsInteger()), 10)
	case TypeBigInt:
		return v.AsBigInt().String() // No "n" suffix for string conversion
	case TypeBoolean:
		if v.AsBoolean() {
			return "true"
		}
		return "false"
	case TypeFunction:
		fn := (*FunctionObject)(v.obj)
		if fn.Name != "" {
			return fmt.Sprintf("<function %s>", fn.Name)
		}
		return "<function>"
	case TypeClosure:
		closure := (*ClosureObject)(v.obj)
		if closure.Fn != nil && closure.Fn.Name != "" {
			return fmt.Sprintf("<closure %s>", closure.Fn.Name)
		}
		return "<closure>"
	case TypeNativeFunction:
		nativeFn := (*NativeFunctionObject)(v.obj)
		if nativeFn.Name != "" {
			return fmt.Sprintf("<native function %s>", nativeFn.Name)
		}
		return "<native function>"
	case TypeNativeFunctionWithProps:
		nativeFn := (*NativeFunctionObjectWithProps)(v.obj)
		if nativeFn.Name != "" {
			return fmt.Sprintf("<native function %s>", nativeFn.Name)
		}
		return "<native function>"
	case TypeAsyncNativeFunction:
		asyncFn := (*AsyncNativeFunctionObject)(v.obj)
		if asyncFn.Name != "" {
			return fmt.Sprintf("<async native function %s>", asyncFn.Name)
		}
		return "<async native function>"
	case TypeBoundFunction:
		boundFn := (*BoundFunctionObject)(v.obj)
		if boundFn.Name != "" {
			return fmt.Sprintf("<bound function %s>", boundFn.Name)
		}
		return "<bound function>"
	case TypeObject, TypeDictObject:
		return "[object Object]"
	case TypeArray:
		// JS Array.prototype.toString -> join with commas
		arr := v.AsArray()
		parts := make([]string, len(arr.elements))
		for i, el := range arr.elements {
			parts[i] = el.ToString()
		}
		return strings.Join(parts, ",")
	case TypeArguments:
		// Arguments object toString -> [object Arguments]
		return "[object Arguments]"
	case TypeGenerator:
		// Generator object toString -> [object Generator]
		return "[object Generator]"
	case TypeAsyncGenerator:
		// AsyncGenerator object toString -> [object AsyncGenerator]
		return "[object AsyncGenerator]"
	case TypePromise:
		// Promise object toString -> [object Promise]
		return "[object Promise]"
	case TypeNull:
		return "null"
	case TypeUndefined:
		return "undefined"
	case TypeHole:
		// Hole is never itself a user-observable value - ArrayObject.Get
		// converts it to Undefined before user code ever sees one - so this
		// case exists only to give bytecode disassembly (-bytecode, which
		// calls ToString on every constant, including a Hole emitted for an
		// array-literal elision - see compileArrayLiteralElement,
		// paserati#300) something readable instead of falling into the
		// generic "<unknown type N>" fallback below.
		return "<hole>"
	case TypeRegExp:
		regex := v.AsRegExpObject()
		if regex != nil {
			return "/" + regex.source + "/" + regex.flags
		}
		return "/(?:)/"
	case TypeArrayBuffer:
		return "[object ArrayBuffer]"
	case TypeSharedArrayBuffer:
		return "[object SharedArrayBuffer]"
	case TypeTypedArray:
		ta := v.AsTypedArray()
		if ta != nil {
			switch ta.elementType {
			case TypedArrayInt8:
				return "[object Int8Array]"
			case TypedArrayUint8:
				return "[object Uint8Array]"
			case TypedArrayUint8Clamped:
				return "[object Uint8ClampedArray]"
			case TypedArrayInt16:
				return "[object Int16Array]"
			case TypedArrayUint16:
				return "[object Uint16Array]"
			case TypedArrayInt32:
				return "[object Int32Array]"
			case TypedArrayUint32:
				return "[object Uint32Array]"
			case TypedArrayFloat16:
				return "[object Float16Array]"
			case TypedArrayFloat32:
				return "[object Float32Array]"
			case TypedArrayFloat64:
				return "[object Float64Array]"
			default:
				return "[object TypedArray]"
			}
		}
		return "[object TypedArray]"
	}
	return fmt.Sprintf("<unknown type %d>", v.typ)
}

// parseStringToNumber converts a string to a number following ECMAScript rules
// Handles hex (0x), octal (0o), binary (0b), and decimal (including scientific notation)
func parseStringToNumber(s string) float64 {
	str := strings.TrimSpace(s)
	if str == "" {
		return 0
	}

	// Handle hex (0x or 0X)
	if len(str) >= 2 && (strings.HasPrefix(str, "0x") || strings.HasPrefix(str, "0X")) {
		if i, err := strconv.ParseInt(str[2:], 16, 64); err == nil {
			return float64(i)
		}
		return math.NaN()
	}

	// Handle binary (0b or 0B)
	if len(str) >= 2 && (strings.HasPrefix(str, "0b") || strings.HasPrefix(str, "0B")) {
		if i, err := strconv.ParseInt(str[2:], 2, 64); err == nil {
			return float64(i)
		}
		return math.NaN()
	}

	// Handle octal (0o or 0O)
	if len(str) >= 2 && (strings.HasPrefix(str, "0o") || strings.HasPrefix(str, "0O")) {
		if i, err := strconv.ParseInt(str[2:], 8, 64); err == nil {
			return float64(i)
		}
		return math.NaN()
	}

	// Handle decimal (including scientific notation, Infinity, -Infinity)
	// Per ECMAScript spec, "Infinity" is case-sensitive (unlike Go's ParseFloat)
	if str == "Infinity" || str == "+Infinity" {
		return math.Inf(1)
	}
	if str == "-Infinity" {
		return math.Inf(-1)
	}

	// Check for invalid case variations (e.g., "INFINITY", "infinity")
	// Go's ParseFloat accepts these but ECMAScript does not
	strLower := strings.ToLower(str)
	if strLower == "infinity" || strLower == "+infinity" || strLower == "-infinity" {
		return math.NaN()
	}

	// Try parsing as float
	if f, err := strconv.ParseFloat(str, 64); err == nil {
		return f
	}

	return math.NaN()
}

func (v Value) ToFloat() float64 {
	switch v.typ {
	case TypeIntegerNumber:
		return float64(v.AsInteger())
	case TypeFloatNumber:
		return v.AsFloat()
	case TypeBigInt:
		f, _ := v.AsBigInt().Float64()
		return f
	case TypeNull:
		return 0 // null converts to 0 in JavaScript
	case TypeUndefined:
		return math.NaN() // undefined converts to NaN in JavaScript
	case TypeBoolean:
		if v.AsBoolean() {
			return 1
		}
		return 0
	case TypeString:
		return parseStringToNumber(v.AsString())
	case TypeObject, TypeDictObject, TypeArray, TypeArguments, TypeRegExp, TypeMap, TypeSet, TypeArrayBuffer, TypeSharedArrayBuffer, TypeTypedArray, TypeDataView, TypeProxy:
		// Special case for Date objects - directly get timestamp
		if v.typ == TypeObject {
			if timestampValue, exists := v.AsPlainObject().GetInternal("__timestamp__"); exists {
				return timestampValue.ToFloat()
			}
		}
		// For other objects, try to convert to primitive using valueOf
		if prim := v.ToPrimitive("number"); prim.typ != v.typ {
			// Successfully converted to primitive, now convert that to number
			return prim.ToFloat()
		}
		return math.NaN()
	default:
		return math.NaN()
	}
}

// ToPrimitive converts a value to a primitive type following ECMAScript specification
// hint can be "number", "string", or "default"
func (v Value) ToPrimitive(hint string) Value {
	// If already primitive, return as-is
	if !v.IsObject() && v.typ != TypeArray && v.typ != TypeArguments && v.typ != TypeRegExp && v.typ != TypeMap && v.typ != TypeSet && v.typ != TypeProxy {
		return v
	}

	// For objects, we need to call valueOf/toString methods
	// Since we don't have VM instance here, we use a simplified approach
	// This will be enhanced when we have access to VM in this context
	if v.typ == TypeObject {
		po := v.AsPlainObject()
		// For built-in wrappers, we can extract the primitive value directly
		switch v.typ {
		case TypeBoolean:
			return BooleanValue(v.AsBoolean())
		case TypeFloatNumber, TypeIntegerNumber:
			return NumberValue(v.ToFloat())
		case TypeString:
			return NewString(v.ToString())
		case TypeBigInt:
			// For BigInt object wrappers, extract the primitive value from [[BigIntData]]
			if dataVal, exists := po.GetInternal("[[BigIntData]]"); exists {
				return dataVal
			}
			// If no [[BigIntData]], return as-is (shouldn't happen for valid BigInt objects)
			return v
		}
	}

	// For other objects, return string representation as fallback
	return NewString(v.ToString())
}

func (v Value) ToInteger() int32 {
	// Fast path: already a number — the overwhelmingly common operand for ToInt32
	// coercions (bitwise & | ^ << >> >>> ~, asm.js-style `x | 0`). A number is
	// never an object, so this takes the identical path the switch below would;
	// short-circuiting here skips the object/ToPrimitive guard entirely.
	switch v.typ {
	case TypeIntegerNumber:
		return v.AsInteger()
	case TypeFloatNumber:
		f := v.AsFloat()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0
		}
		return int32(uint32(int64(f)))
	}

	// First apply ToPrimitive if it's an object
	if v.IsObject() || v.typ == TypeArray || v.typ == TypeArguments || v.typ == TypeRegExp || v.typ == TypeMap || v.typ == TypeSet || v.typ == TypeProxy {
		v = v.ToPrimitive("number")
	}

	switch v.typ {
	case TypeIntegerNumber:
		return v.AsInteger()
	case TypeFloatNumber:
		f := v.AsFloat()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return 0
		}
		// Proper 32-bit wrapping instead of clamping
		// Convert to int64 first to avoid overflow, then wrap to 32-bit range
		i64 := int64(f)
		// Use bitwise AND to wrap to 32-bit range (equivalent to modulo 2^32 for unsigned)
		// Then convert to signed int32
		return int32(uint32(i64))
	case TypeBigInt:
		if v.AsBigInt().IsInt64() {
			i64 := v.AsBigInt().Int64()
			// Apply the same wrapping logic for BigInt
			return int32(uint32(i64))
		}
		return 0
	case TypeBoolean:
		if v.AsBoolean() {
			return 1
		}
		return 0
	case TypeString:
		str := strings.TrimSpace(v.AsString())
		if str == "" {
			return 0
		}
		i, err := strconv.ParseInt(str, 0, 32)
		if err == nil {
			return int32(i)
		}
		f, err := strconv.ParseFloat(str, 64)
		if err == nil {
			if math.IsNaN(f) || math.IsInf(f, 0) {
				return 0
			}
			// Apply the same wrapping logic for string-parsed floats
			i64 := int64(f)
			return int32(uint32(i64))
		}
		return 0
	default:
		return 0
	}
}

// Inspect returns a developer-friendly representation of Value, similar to a REPL.
func (v Value) Inspect() string {
	return v.inspectWithDepth(false, 0, 64) // Top-level call, depth-limited to avoid stack overflow
}

// InspectNested is used for nested contexts where strings should be quoted
func (v Value) InspectNested() string {
	return v.inspectWithDepth(true, 0, 64) // Nested call, depth-limited
}

// inspectWithDepth is a depth-limited inspector to prevent runaway recursion in debug prints.
func (v Value) inspectWithDepth(nested bool, depth int, maxDepth int) string {
	if depth >= maxDepth {
		return "<…>"
	}
	switch v.typ {
	case TypeString:
		if nested {
			return fmt.Sprintf(`"%s"`, v.AsString())
		}
		return v.AsString()
	case TypeSymbol:
		return fmt.Sprintf("Symbol(%s)", v.AsSymbol())
	case TypeFloatNumber:
		return strconv.FormatFloat(v.AsFloat(), 'f', -1, 64)
	case TypeIntegerNumber:
		return strconv.FormatInt(int64(v.AsInteger()), 10)
	case TypeBigInt:
		return v.AsBigInt().String() + "n" // Include "n" suffix for display
	case TypeBoolean:
		if v.AsBoolean() {
			return "true"
		}
		return "false"
	case TypeFunction:
		fn := (*FunctionObject)(v.obj)
		if fn.Name != "" {
			return fmt.Sprintf("[Function: %s]", fn.Name)
		}
		return "[Function (anonymous)]"
	case TypeClosure:
		closure := (*ClosureObject)(v.obj)
		if closure.Fn != nil && closure.Fn.Name != "" {
			return fmt.Sprintf("[Function: %s]", closure.Fn.Name)
		}
		return "[Function (anonymous)]"
	case TypeNativeFunction:
		nativeFn := (*NativeFunctionObject)(v.obj)
		if nativeFn.Name != "" {
			return fmt.Sprintf("[Function: %s]", nativeFn.Name)
		}
		return "[Function (anonymous)]"
	case TypeNativeFunctionWithProps:
		nativeFn := (*NativeFunctionObjectWithProps)(v.obj)
		if nativeFn.Name != "" {
			return fmt.Sprintf("[Function: %s]", nativeFn.Name)
		}
		return "[Function (anonymous)]"
	case TypeAsyncNativeFunction:
		asyncFn := (*AsyncNativeFunctionObject)(v.obj)
		if asyncFn.Name != "" {
			return fmt.Sprintf("[Function: %s]", asyncFn.Name)
		}
		return "[Function (anonymous)]"
	case TypeBoundFunction:
		boundFn := (*BoundFunctionObject)(v.obj)
		if boundFn.Name != "" {
			return fmt.Sprintf("[Function: %s]", boundFn.Name)
		}
		return "[Function (anonymous)]"
	case TypeObject:
		obj := v.AsPlainObject()
		if toStringResult := tryBuiltinToString(obj); toStringResult != "" {
			if nested {
				return fmt.Sprintf(`"%s"`, toStringResult)
			}
			return toStringResult
		}
		if toStringMethod := findToStringMethod(obj); toStringMethod.Type() != TypeUndefined && toStringMethod.IsFunction() {
			if dateString := tryFormatAsDate(obj); dateString != "" {
				if nested {
					return fmt.Sprintf(`"%s"`, dateString)
				}
				return dateString
			}
		}
		if obj.errorStack != nil {
			return inspectError(obj, depth, maxDepth)
		}
		var b strings.Builder
		b.WriteString("{")
		for i, field := range obj.shape.fields {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(field.name)
			b.WriteString(": ")
			if field.isAccessor {
				b.WriteString(inspectAccessor(obj, field))
				continue
			}
			b.WriteString(obj.properties[i].inspectWithDepth(true, depth+1, maxDepth))
		}
		b.WriteString("}")
		return b.String()
	case TypeProxy:
		proxy := v.AsProxy()
		if proxy.Revoked {
			return "[Proxy (revoked)]"
		}
		return fmt.Sprintf("[Proxy target=%s handler=%s]", proxy.target.Inspect(), proxy.handler.Inspect())
	case TypeDictObject:
		dict := v.AsDictObject()
		keys := make([]string, 0, len(dict.properties))
		for k := range dict.properties {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			parts[i] = k + ": " + dict.properties[k].inspectWithDepth(true, depth+1, maxDepth)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case TypeArray:
		arr := v.AsArray()
		elems := make([]string, len(arr.elements))
		for i, el := range arr.elements {
			elems[i] = el.inspectWithDepth(true, depth+1, maxDepth)
		}
		return "[" + strings.Join(elems, ", ") + "]"
	case TypeArguments:
		args := v.AsArguments()
		elems := make([]string, len(args.args))
		for i, el := range args.args {
			elems[i] = el.inspectWithDepth(true, depth+1, maxDepth)
		}
		return "[Arguments] { 0: " + strings.Join(elems, ", ") + " }"
	case TypeMap:
		mapObj := v.AsMap()
		if mapObj.Size() == 0 {
			return "Map {}"
		}
		var parts []string
		for keyStr, value := range mapObj.entries {
			key := mapObj.keys[keyStr]
			parts = append(parts, key.inspectWithDepth(true, depth+1, maxDepth)+" => "+value.inspectWithDepth(true, depth+1, maxDepth))
		}
		return "Map { " + strings.Join(parts, ", ") + " }"
	case TypeSet:
		setObj := v.AsSet()
		if setObj.Size() == 0 {
			return "Set {}"
		}
		var parts []string
		for _, value := range setObj.values {
			parts = append(parts, value.inspectWithDepth(true, depth+1, maxDepth))
		}
		return "Set { " + strings.Join(parts, ", ") + " }"
	case TypeNull:
		return "null"
	case TypeUndefined:
		return "undefined"
	case TypeHole:
		// A real sparse hole (`delete arr[i]`, a literal elision like
		// [1,,3], or new Array(n) - paserati#300) reaches this via the
		// TypeArray case above iterating arr.elements directly; unlike a
		// property read (which HasIndex/Get already turn into Undefined
		// before user code sees it), inspecting the array exposes the hole
		// itself. Node/V8 group consecutive holes into "<N empty items>";
		// this is the simpler per-element form, not that compact grouping.
		return "<empty>"
	case TypeRegExp:
		regex := v.AsRegExpObject()
		if regex != nil {
			return "/" + regex.source + "/" + regex.flags
		}
		return "/(?:)/"
	case TypeArrayBuffer:
		buffer := v.AsArrayBuffer()
		if buffer != nil {
			return fmt.Sprintf("ArrayBuffer { [Uint8Contents]: <%d bytes> }", len(buffer.data))
		}
		return "ArrayBuffer {}"
	case TypeTypedArray:
		ta := v.AsTypedArray()
		if ta != nil {
			typeName := ""
			switch ta.elementType {
			case TypedArrayInt8:
				typeName = "Int8Array"
			case TypedArrayUint8:
				typeName = "Uint8Array"
			case TypedArrayUint8Clamped:
				typeName = "Uint8ClampedArray"
			case TypedArrayInt16:
				typeName = "Int16Array"
			case TypedArrayUint16:
				typeName = "Uint16Array"
			case TypedArrayInt32:
				typeName = "Int32Array"
			case TypedArrayUint32:
				typeName = "Uint32Array"
			case TypedArrayFloat16:
				typeName = "Float16Array"
			case TypedArrayFloat32:
				typeName = "Float32Array"
			case TypedArrayFloat64:
				typeName = "Float64Array"
			default:
				typeName = "TypedArray"
			}
			return fmt.Sprintf("%s { length: %d }", typeName, ta.length)
		}
		return "TypedArray {}"
	case TypePromise:
		promise := v.AsPromise()
		if promise != nil {
			// snapshot(), not direct field access: the promise may be
			// settled from a goroutine other than this one (e.g. an
			// in-flight fetch()), and inspecting it - for a console.log,
			// say - is a perfectly ordinary thing to do concurrently with
			// that.
			state, result := promise.snapshot()
			switch state {
			case PromisePending:
				return "Promise { <pending> }"
			case PromiseFulfilled:
				return fmt.Sprintf("Promise { %s }", result.inspectWithDepth(false, depth+1, maxDepth))
			case PromiseRejected:
				return fmt.Sprintf("Promise { <rejected> %s }", result.inspectWithDepth(false, depth+1, maxDepth))
			default:
				return "Promise { <unknown state> }"
			}
		}
		return "Promise {}"
	default:
		return fmt.Sprintf("<unknown %d>", v.typ)
	}
}

// --- Truthiness ---

var bigZero = big.NewInt(0) // Cache zero BigInt

// IsFalsey checks if the value is considered falsey according to ECMAScript rules.
// null, undefined, false, +0, -0, NaN, 0n, "" are falsey. Everything else is truthy.
func (v Value) IsFalsey() bool {
	switch v.typ {
	case TypeNull, TypeUndefined:
		return true
	case TypeBoolean:
		return !v.AsBoolean()
	case TypeFloatNumber:
		f := v.AsFloat()
		return f == 0 || math.IsNaN(f) // Catches +0, -0, NaN
	case TypeIntegerNumber:
		return v.AsInteger() == 0
	case TypeBigInt:
		return v.AsBigInt().Cmp(bigZero) == 0
	case TypeString:
		return v.AsString() == ""
	case TypeHole, TypeUninitialized:
		// Internal markers; these should never reach ToBoolean, but keep them
		// falsey defensively rather than reporting a garbage value as truthy.
		return true
	default:
		// Everything else - every object type (WeakMap/WeakSet/WeakRef/
		// FinalizationRegistry included), every function type, and symbols - is
		// truthy per ECMA-262 ToBoolean. A new object ValueType is truthy here
		// by default instead of silently becoming falsey.
		return false
	}
}

// IsTruthy checks if the value is considered truthy (opposite of IsFalsey).
func (v Value) IsTruthy() bool {
	return !v.IsFalsey()
}

// IsUndefined checks if the value is undefined
func (v Value) IsUndefined() bool {
	return v.typ == TypeUndefined
}

// IsNull checks if the value is null.
func (v Value) IsNull() bool {
	return v.typ == TypeNull
}

// IsTrue checks if the value is the boolean true.
func (v Value) IsTrue() bool {
	return v.IsBoolean() && v.AsBoolean()
}

// --- Equality ---

// Is compares two values for equality based on the ECMAScript SameValueZero algorithm.
// NaN === NaN is true, +0 === -0 is true. Useful for collections.
func (v Value) Is(other Value) bool {
	if v.typ != other.typ {
		// Handle cross-Number type comparisons for SameValueZero
		if v.IsNumber() && other.IsNumber() {
			vf := v.ToFloat() // Coerce both to float for comparison
			of := other.ToFloat()
			if math.IsNaN(vf) && math.IsNaN(of) {
				return true // NaN is NaN
			}
			// Float comparison handles +0/-0 correctly
			return vf == of
		}
		// Note: SameValueZero doesn't coerce between BigInt and Number
		return false
	}

	// Types are the same
	switch v.typ {
	case TypeUndefined, TypeNull, TypeHole:
		// Singleton types are always equal to themselves. TypeHole is
		// included here purely so the constant pool's dedup can compare
		// two Hole constants (emitted for array-literal elisions, see
		// compileArrayLiteralElement, paserati#300) without hitting the
		// panic below - Hole is never itself a user-observable value
		// (ArrayObject.Get converts it to Undefined before user code ever
		// sees it), so this never affects real equality semantics.
		return true
	case TypeBoolean:
		return v.AsBoolean() == other.AsBoolean() // Compare boolean payloads directly
	case TypeIntegerNumber:
		return v.AsInteger() == other.AsInteger() // Compare integer payloads
	case TypeFloatNumber:
		vf := v.AsFloat()
		of := other.AsFloat()
		if math.IsNaN(vf) && math.IsNaN(of) {
			return true // NaN is NaN
		}
		// Standard float comparison handles +0/-0
		return vf == of
	case TypeBigInt:
		return v.AsBigInt().Cmp(other.AsBigInt()) == 0
	case TypeString:
		// String comparison by UTF-16 code units (not raw bytes)
		// This is needed because the same JS string can have different Go representations:
		// - Literal astral chars (e.g., "𐐨") are stored as UTF-8 (4 bytes)
		// - Escape sequences (e.g., "\ud801\udc28") are stored as WTF-8 (6 bytes)
		a, b := v.AsString(), other.AsString()
		// Fast path: if byte strings are equal, they're the same JS string
		if a == b {
			return true
		}
		// Medium path: if lengths are equal, bytes are different, strings are different
		// (same UTF-16 content can only have different byte lengths when mixing UTF-8/WTF-8)
		if len(a) == len(b) {
			return false
		}
		// Check if either string could have surrogates/astral chars that affect comparison
		if !stringNeedsUTF16Comparison(a) && !stringNeedsUTF16Comparison(b) {
			return false
		}
		// Slow path: compare by UTF-16 code units for mixed representations
		return compareStringsUTF16(a, b) == 0
	case TypeSymbol:
		// Symbols are only equal if they are the *same* object (reference)
		return v.obj == other.obj
	case TypeObject, TypeDictObject, TypeArray, TypeArguments, TypeFunction, TypeClosure,
		TypeNativeFunction, TypeNativeFunctionWithProps, TypeAsyncNativeFunction, TypeBoundFunction,
		TypeRegExp, TypeMap, TypeSet, TypeWeakMap, TypeWeakSet, TypeWeakRef, TypeFinalizationRegistry,
		TypeArrayBuffer, TypeSharedArrayBuffer, TypeTypedArray, TypeDataView, TypePromise,
		TypeGenerator, TypeAsyncGenerator, TypeProxy:
		// Every other object-kind ValueType (the two function-kind types plus
		// the whole IsObject() span) is equal only by reference. This list
		// used to cover just a handful of common kinds and panic on the
		// rest - latent until applyExoticPrototype (#418) started calling
		// Is() on arbitrary exotic-kind values (e.g. Object.setPrototypeOf(x,
		// x) on a TypedArray/Promise/WeakMap/.../Generator), which is a
		// completely ordinary thing to compare and must not crash the VM.
		return v.obj == other.obj
	default:
		panic(fmt.Sprintf("Unhandled type in Is comparison: %v", v.typ)) // Should not happen
	}
}

// StrictlyEquals compares two values using the ECMAScript Strict Equality Comparison (`===`).
// Types must match, no coercion. NaN !== NaN. +0 === -0.
func (v Value) StrictlyEquals(other Value) bool {
	// Handle cross-numeric comparison: IntegerNumber and FloatNumber are both JavaScript "number" type
	if v.IsNumber() && other.IsNumber() {
		vf := v.ToFloat()
		of := other.ToFloat()
		// Strict equality: NaN !== NaN
		if math.IsNaN(vf) || math.IsNaN(of) {
			return false
		}
		return vf == of
	}

	if v.typ != other.typ {
		return false // Different types are never strictly equal
	}

	// Types are the same
	switch v.typ {
	case TypeUndefined, TypeNull, TypeHole:
		// Singleton types are always equal to themselves. TypeHole is
		// included defensively for the same reason as in Is() above - a
		// Hole never actually reaches this comparison today (it's only
		// ever live in a register between emitLoadNewConstant and the
		// immediately following OpMakeArray/OpArrayCopy/OpAllocArray), but
		// there's no reason to leave a latent panic here for whoever next
		// puts one somewhere new.
		return true
	case TypeBoolean:
		return v.AsBoolean() == other.AsBoolean()
	case TypeIntegerNumber:
		return v.AsInteger() == other.AsInteger()
	case TypeFloatNumber:
		vf := v.AsFloat()
		of := other.AsFloat()
		// Strict equality: NaN !== NaN
		if math.IsNaN(vf) || math.IsNaN(of) {
			return false
		}
		// Standard float comparison handles +0/-0 correctly
		return vf == of
	case TypeBigInt:
		return v.AsBigInt().Cmp(other.AsBigInt()) == 0
	case TypeString:
		// String comparison by UTF-16 code units (not raw bytes)
		// This is needed because the same JS string can have different Go representations:
		// - Literal astral chars (e.g., "𐐨") are stored as UTF-8 (4 bytes)
		// - Escape sequences (e.g., "\ud801\udc28") are stored as WTF-8 (6 bytes)
		a, b := v.AsString(), other.AsString()
		// Fast path: if byte strings are equal, they're the same JS string
		if a == b {
			return true
		}
		// Medium path: if lengths are equal, bytes are different, strings are different
		// (same UTF-16 content can only have different byte lengths when mixing UTF-8/WTF-8)
		if len(a) == len(b) {
			return false
		}
		// Check if either string could have surrogates/astral chars that affect comparison
		if !stringNeedsUTF16Comparison(a) && !stringNeedsUTF16Comparison(b) {
			return false
		}
		// Slow path: compare by UTF-16 code units for mixed representations
		return compareStringsUTF16(a, b) == 0
	case TypeSymbol:
		// Symbols are only equal if they are the *same* object (reference)
		return v.obj == other.obj
	case TypeFunction, TypeNativeFunction, TypeNativeFunctionWithProps, TypeAsyncNativeFunction, TypeClosure, TypeBoundFunction:
		// Functions (of every internal representation) are Objects per
		// spec, and SameValueNonNumeric on an Object is reference
		// identity, never structural comparison.
		return v.obj == other.obj
	default:
		if v.IsObject() {
			// Every type in the contiguous [TypeObject, TypeProxy] "is
			// object" range (plain/dict objects, Array, Arguments,
			// generators, Promise, RegExp, Map/Set, WeakMap/WeakSet/
			// WeakRef, FinalizationRegistry, ArrayBuffer/
			// SharedArrayBuffer, TypedArray, DataView, Proxy, ...)
			// compares by reference identity - SameValueNonNumeric never
			// does structural comparison on Objects. Using the IsObject()
			// range check instead of enumerating each case keeps this
			// exhaustive by construction as new object subtypes are added
			// to the enum (TestIsObjectExhaustive locks in the range's
			// contiguity, so a type inserted outside it would fail that
			// test rather than silently falling through to the panic
			// below).
			return v.obj == other.obj
		}
		panic(fmt.Sprintf("Unhandled type in StrictlyEquals comparison: %v", v.typ))
	}
}

// Equals compares two values using the ECMAScript Abstract Equality Comparison (`==`).
// Handles type coercion according to the spec (simplified version).
// See: https://tc39.es/ecma262/multipage/abstract-operations.html#sec-abstract-equality-comparison
func (v Value) Equals(other Value) bool {
	// Loop to handle boolean recursion without actual function calls
	for {
		// 1. If Type(x) is the same as Type(y), then return StrictEquality(x, y)
		if v.typ == other.typ {
			return v.StrictlyEquals(other) // Use === logic if types match
		}

		// Check cross-numeric types *before* other coercions
		// (Handles case where boolean was coerced, leading to Number==Number check)
		if v.IsNumber() && other.IsNumber() {
			// Compare Float/Int, Int/Float as numbers (NaN handled by ToFloat)
			return v.ToFloat() == other.ToFloat()
		}
		if v.typ == TypeBigInt && other.IsNumber() {
			return compareBigIntAndNumber(v.AsBigInt(), other)
		}
		if v.IsNumber() && other.typ == TypeBigInt {
			return compareBigIntAndNumber(other.AsBigInt(), v)
		}

		// 2. If x is null and y is undefined, return true.
		// 3. If x is undefined and y is null, return true.
		if (v.typ == TypeNull && other.typ == TypeUndefined) || (v.typ == TypeUndefined && other.typ == TypeNull) {
			return true
		}

		// 4. If Type(x) is Number and Type(y) is String, return x == ToNumber(y).
		// 5. If Type(x) is String and Type(y) is Number, return ToNumber(x) == y.
		if v.IsNumber() && other.typ == TypeString {
			otherNum := other.ToFloat()    // ToNumber(string) -> float
			return v.ToFloat() == otherNum // Handles Int/Float vs String->Float
		}
		if v.typ == TypeString && other.IsNumber() {
			vNum := v.ToFloat()            // ToNumber(string) -> float
			return vNum == other.ToFloat() // Handles String->Float vs Int/Float
		}

		// 6. If Type(x) is BigInt and Type(y) is String, return x == StringToBigInt(y).
		if v.typ == TypeBigInt && other.typ == TypeString {
			otherBig, ok := stringToBigInt(other.AsString())
			if !ok {
				return false
			}
			return v.AsBigInt().Cmp(otherBig) == 0
		}
		// 7. If Type(x) is String and Type(y) is BigInt, return StringToBigInt(x) == y.
		if v.typ == TypeString && other.typ == TypeBigInt {
			vBig, ok := stringToBigInt(v.AsString())
			if !ok {
				return false
			}
			return vBig.Cmp(other.AsBigInt()) == 0
		}

		// 8. If Type(x) is Boolean, return ToNumber(x) == y.
		// 9. If Type(y) is Boolean, return x == ToNumber(y).
		// Use loop instead of recursion: convert boolean and restart comparison
		if v.typ == TypeBoolean {
			v = NumberValue(v.ToFloat()) // Convert v to Number(0 or 1)
			continue                     // Restart loop with converted v
		}
		if other.typ == TypeBoolean {
			other = NumberValue(other.ToFloat()) // Convert other to Number(0 or 1)
			continue                             // Restart loop with converted other
		}

		// 10. If Type(x) is Object and Type(y) is String/Number/BigInt/Symbol, return ToPrimitive(x) == y.
		// 11. If Type(y) is Object and Type(x) is String/Number/BigInt/Symbol, return x == ToPrimitive(y).
		// (Skipping ToPrimitive for now)

		// 12. BigInt/Number handled earlier

		// 13. Return false
		return false
	}
}

// --- VM API Helpers ---
// IsNumber returns true if the value is a JS Number (float or integer).
func IsNumber(v Value) bool { return v.IsNumber() }

// AsNumber returns the numeric value (float64) of a Number value.
// For integer numbers, it converts to float64.
func AsNumber(v Value) float64 { return v.ToFloat() }

// Number creates a Number value from float64.
func Number(f float64) Value { return NumberValue(f) }

// IsString reports whether the value is a String.
func IsString(v Value) bool { return v.IsString() }

// AsString returns the Go string of a String value.
func AsString(v Value) string { return v.AsString() }

// String creates a String value.
func String(s string) Value { return NewString(s) }

// isFalsey returns true if the value is considered falsey.
func isFalsey(v Value) bool { return v.IsFalsey() }

// AsClosure returns the ClosureObject pointer from a Closure value.
func AsClosure(v Value) *ClosureObject { return v.AsClosure() }

// AsPlainObject returns the PlainObject pointer from an Object value.
func AsPlainObject(v Value) *PlainObject { return v.AsPlainObject() }

// AsDictObject returns the DictObject pointer from a DictObject value.
func AsDictObject(v Value) *DictObject { return v.AsDictObject() }

// AsArray returns the ArrayObject pointer from an Array value.
func AsArray(v Value) *ArrayObject { return v.AsArray() }

// AsArguments returns the ArgumentsObject pointer from an Arguments value.
func AsArguments(v Value) *ArgumentsObject { return v.AsArguments() }
func AsMap(v Value) *MapObject             { return v.AsMap() }
func AsSet(v Value) *SetObject             { return v.AsSet() }

// valuesEqual compares two values using ECMAScript SameValueZero (NaN===NaN, +0===-0).
func valuesEqual(a, b Value) bool { return a.Is(b) }

// valuesStrictEqual compares two values using ECMAScript Strict Equality (===).
func valuesStrictEqual(a, b Value) bool { return a.StrictlyEquals(b) }

// valuesAbstractEqual implements the ECMAScript Abstract Equality Comparison (==)
// with a pragmatic subset sufficient for Test262 harness helpers:
// - undefined == null is true
// - number == string performs ToNumber on string
// - boolean == x compares ToNumber(boolean) to x
// - bigint == string parses string as BigInt if possible
// - number == bigint compares only when number is finite integral and within int64 range
// - otherwise falls back to Strict Equality when types match, or false
func valuesAbstractEqual(a, b Value) bool {
	// If types are identical, use strict equality
	if a.Type() == b.Type() {
		return a.StrictlyEquals(b)
	}

	// null/undefined
	if (a.Type() == TypeNull && b.Type() == TypeUndefined) || (a.Type() == TypeUndefined && b.Type() == TypeNull) {
		return true
	}

	// number and string
	if IsNumber(a) && b.Type() == TypeString {
		return AsNumber(a) == b.ToFloat()
	}
	if a.Type() == TypeString && IsNumber(b) {
		return a.ToFloat() == AsNumber(b)
	}

	// boolean compared to anything -> compare ToNumber(boolean) to other via abstract again
	if a.Type() == TypeBoolean {
		num := 0.0
		if a.AsBoolean() {
			num = 1.0
		}
		return valuesAbstractEqual(Number(num), b)
	}
	if b.Type() == TypeBoolean {
		num := 0.0
		if b.AsBoolean() {
			num = 1.0
		}
		return valuesAbstractEqual(a, Number(num))
	}

	// bigint and string
	if a.IsBigInt() && b.Type() == TypeString {
		if bi, ok := stringToBigInt(b.ToString()); ok {
			return a.AsBigInt().Cmp(bi) == 0
		}
		return false
	}
	if b.IsBigInt() && a.Type() == TypeString {
		if bi, ok := stringToBigInt(a.ToString()); ok {
			return b.AsBigInt().Cmp(bi) == 0
		}
		return false
	}

	// number and bigint
	if IsNumber(a) && b.IsBigInt() {
		n := a.ToFloat()
		if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) {
			return false
		}
		// Limit to int64 for now
		if n < math.MinInt64 || n > math.MaxInt64 {
			return false
		}
		ni := int64(n)
		return new(big.Int).SetInt64(ni).Cmp(b.AsBigInt()) == 0
	}
	if a.IsBigInt() && IsNumber(b) {
		n := b.ToFloat()
		if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) {
			return false
		}
		if n < math.MinInt64 || n > math.MaxInt64 {
			return false
		}
		ni := int64(n)
		return a.AsBigInt().Cmp(new(big.Int).SetInt64(ni)) == 0
	}

	// TODO: object-to-primitive cases (ToPrimitive) if needed

	// Default: not equal
	return false
}

// AsNativeFunction returns the NativeFunctionObject pointer from a native function value.
func AsNativeFunction(v Value) *NativeFunctionObject { return v.AsNativeFunction() }

// AsBoundFunction returns the BoundFunctionObject pointer from a bound function value.
func AsBoundFunction(v Value) *BoundFunctionObject { return v.AsBoundFunction() }

// IsFunction reports whether the value is a function (FunctionObject or ClosureObject or NativeFunctionObject).
func IsFunction(v Value) bool { return v.IsFunction() }

// AsFunction returns the FunctionObject pointer from a function template value.
func AsFunction(v Value) *FunctionObject { return v.AsFunction() }

// StringToBigInt is ECMAScript StringToBigInt (7.1.14): surrounding
// whitespace is ignored, an empty string is 0n, and otherwise the text must
// be a decimal integer with an optional sign, or an unsigned 0x/0o/0b
// literal. No numeric separators, fractions or exponents; ok is false for
// anything else.
func StringToBigInt(s string) (*big.Int, bool) {
	return stringToBigInt(s)
}

func stringToBigInt(s string) (*big.Int, bool) {
	// StrWhiteSpaceChar: Unicode spaces and line terminators plus U+FEFF,
	// but not U+0085, which unicode.IsSpace counts.
	s = strings.TrimFunc(s, func(r rune) bool { return (unicode.IsSpace(r) && r != '\u0085') || r == '\uFEFF' })
	if s == "" {
		return big.NewInt(0), true
	}
	base := 10
	digits := s
	if len(s) > 2 && s[0] == '0' {
		switch s[1] {
		case 'x', 'X':
			base, digits = 16, s[2:]
		case 'o', 'O':
			base, digits = 8, s[2:]
		case 'b', 'B':
			base, digits = 2, s[2:]
		}
	}
	neg := false
	if base == 10 && (digits[0] == '+' || digits[0] == '-') {
		neg = digits[0] == '-'
		digits = digits[1:]
	}
	if digits == "" {
		return nil, false
	}
	for i := 0; i < len(digits); i++ {
		c := digits[i]
		var d int
		switch {
		case c >= '0' && c <= '9':
			d = int(c - '0')
		case c >= 'a' && c <= 'f':
			d = int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = int(c-'A') + 10
		default:
			return nil, false
		}
		if d >= base {
			return nil, false
		}
	}
	i, ok := new(big.Int).SetString(digits, base)
	if !ok {
		return nil, false
	}
	if neg {
		i.Neg(i)
	}
	return i, true
}

// Helper for BigInt == Number comparison
func compareBigIntAndNumber(bi *big.Int, numVal Value) bool {
	if numVal.IsIntegerNumber() {
		return bi.Cmp(big.NewInt(int64(numVal.AsInteger()))) == 0
	} else if numVal.IsFloatNumber() {
		f := numVal.AsFloat()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return false
		}
		// Use big.Float comparison for better accuracy
		bf := new(big.Float).SetInt(bi)
		otherBf := new(big.Float).SetFloat64(f)
		return bf.Cmp(otherBf) == 0 // Compare using big.Float
	}
	return false
}

// Length returns the length of the array
func (a *ArrayObject) Length() int {
	return a.length
}

// DenseLength returns the length of the backing elements slice - the bound
// for an O(1)-per-slot dense-index scan (arr[0], arr[1], ... arr[n-1]).
// Unlike Length(), which reports the array's `.length` property, this can
// be far smaller: a huge sparse index defined past maxDenseArrayDefineIndex
// (paserati#176/#178 - see array_props.go) extends `.length` without
// growing `elements` at all, and is tracked in the properties map instead
// (NamedPropertyKeys). Any own-key enumeration (Object.keys/values/
// entries/getOwnPropertyNames, Reflect.ownKeys, Object.assign's array
// source, ...) that iterated `0..Length()` to visit every dense index was
// therefore actually iterating `0..the array's declared length`, an
// attacker- or test262-controllable value up to 2^32-2 - a multi-billion-
// iteration hang for an array that otherwise holds a handful of elements.
// Bound that iteration by DenseLength() instead, and separately walk
// NamedPropertyKeys() for whatever sparse indices (and true named
// properties) live beyond it.
func (a *ArrayObject) DenseLength() int {
	return len(a.elements)
}

// SetLength sets the length of the array, expanding or truncating as needed
func (a *ArrayObject) SetLength(newLength int) {
	if newLength < 0 {
		newLength = 0
	}

	if newLength < len(a.elements) {
		// Truncate array
		a.elements = a.elements[:newLength]
	}
	if newLength < a.length {
		for i := range a.sparse.entries() {
			if i >= newLength {
				a.dropSparse(i)
			}
		}
	}
	// Don't expand elements slice - JavaScript arrays are sparse
	// Elements beyond len(a.elements) will return undefined when accessed

	// ArraySetLength (ECMA-262 10.4.2.4) step 3.l: truncating length also
	// deletes every own property whose key is an array index >= the new
	// length - not just the dense elements just truncated above, but also
	// any index stored in .properties instead (an index beyond
	// maxDenseArraySetIndex/maxDenseArrayDefineIndex - see paserati#176,
	// whose read-path fix is what exposed this: previously such an index
	// always read back as undefined anyway, masking this never having run).
	// The spec's refinement - a non-configurable such property instead
	// clamps newLength rather than being deleted - isn't implemented here,
	// matching this codebase's existing posture of not enforcing per-index
	// non-configurability elsewhere (see ArrayDefineOwnProperty's comment).
	//
	// Only scan .properties when length actually *shrinks*: growing can
	// never delete anything, and SetLength runs on every `arr.length = n`
	// (plus push/pop's own length maintenance) - RegExp match results in
	// particular always have .properties (index/input/groups via SetOwn),
	// so an unconditional scan would tax that hot, unrelated path for
	// every length write instead of only real truncations.
	if newLength < a.length && a.properties != nil {
		for key := range a.properties.m {
			if idx, ok := tryParseArrayIndex(key); ok && idx >= newLength {
				a.DeleteOwn(key)
			}
		}
	}
	// The same truncation removes index accessors and the attribute
	// overrides of truncated elements: without this a later write at one of
	// those indices revived a deleted getter or the old element's
	// non-enumerable/non-writable attributes.
	if newLength < a.length && (a.propertyDesc != nil || a.getters != nil || a.setters != nil) {
		for _, m := range []map[string]Value{a.getters, a.setters} {
			for key := range m {
				if idx, ok := tryParseArrayIndex(key); ok && idx >= newLength {
					delete(m, key)
				}
			}
		}
		for key := range a.propertyDesc {
			if idx, ok := tryParseArrayIndex(key); ok && idx >= newLength {
				delete(a.propertyDesc, key)
			}
		}
	}

	a.length = newLength
}

// Get returns the element at the given index, or Undefined if out of bounds
func (a *ArrayObject) Get(index int) Value {
	if index < 0 {
		return Undefined
	}
	if index >= len(a.elements) {
		if v, ok := a.sparse.get(index); ok {
			return v
		}
		return Undefined
	}
	elem := a.elements[index]
	// Holes should appear as undefined when accessed
	if elem.typ == TypeHole {
		return Undefined
	}
	return elem
}

// sparseMaxGap is how far past the dense end a write may land and still grow
// the elements slice (filling the gap with holes). A write further out goes
// to the sparse map instead, so storage stays proportional to the number of
// elements, never to an index's value (paserati#544) - V8's kMaxGap rule for
// dictionary elements. Relative allowances ("up to the current dense
// length") don't work: writes at 2^k - 2 would double the slice each time
// while holding only k elements.
const sparseMaxGap = 1024

// maxPreallocLength: a write below .length may also grow the dense slice
// when .length is at most this, so new Array(n) (or arr.length = n) filled
// in any order stays dense - V8's kInitialMaxFastElementArray.
const maxPreallocLength = 100000

// Set sets the element at the given index, expanding the array if necessary
func (a *ArrayObject) Set(index int, value Value) {
	if index >= 0 && index < len(a.elements) {
		a.elements[index] = value // index < len(elements) <= length
		return
	}
	a.setSlow(index, value)
}

// setSlow is Set past the dense slice: append, grow with holes, or store in
// the sparse map.
func (a *ArrayObject) setSlow(index int, value Value) {
	if index < 0 {
		return // Ignore negative indices
	}
	n := len(a.elements)
	switch {
	case index < n:
		a.elements[index] = value
	case index == n && a.sparse == nil:
		a.elements = append(a.elements, value)
	case index-n <= sparseMaxGap || (index < a.length && a.length <= maxPreallocLength):
		a.growElements(index + 1)
		a.elements[index] = value
	default:
		if a.sparse == nil {
			a.sparse = &sparseElements{m: make(map[int]Value), max: index}
		} else if index > a.sparse.max {
			a.sparse.max = index
		}
		a.sparse.m[index] = value
		// Once the sparse entries fill at least half of the range between
		// the dense end and sparse.max, growing the dense slice over it at
		// most doubles that range's storage: switch back (e.g. new Array(n)
		// filled from the end), as V8 does for dictionary elements. Holes
		// in elements don't count - see sparseMaxGap.
		if 2*len(a.sparse.m) > a.sparse.max-len(a.elements) {
			a.growElements(a.sparse.max + 1)
		}
	}
	if index >= a.length {
		a.length = index + 1
	}
}

// growElements extends elements to newLen, filling the new slots with holes
// and then moving in any sparse elements they now cover.
func (a *ArrayObject) growElements(newLen int) {
	n := len(a.elements)
	if newLen <= n {
		return
	}
	if cap(a.elements) < newLen {
		grown := make([]Value, n, max(newLen, 2*cap(a.elements)))
		copy(grown, a.elements)
		a.elements = grown
	}
	a.elements = a.elements[:newLen]
	for i := n; i < newLen; i++ {
		a.elements[i] = Hole
	}
	a.absorbSparse(n, newLen)
}

// absorbSparse moves the sparse elements at indices [from, to) - now inside
// the dense slice - into elements. A slot the growing write already filled
// keeps that newer value.
func (a *ArrayObject) absorbSparse(from, to int) {
	if a.sparse == nil {
		return
	}
	m := a.sparse.m
	take := func(i int, v Value) {
		if a.elements[i].typ == TypeHole {
			a.elements[i] = v
		}
		delete(m, i)
	}
	if to-from <= len(m) {
		for i := from; i < to; i++ {
			if v, ok := m[i]; ok {
				take(i, v)
			}
		}
	} else {
		for i, v := range m {
			if i >= from && i < to {
				take(i, v)
			}
		}
	}
	if len(m) == 0 {
		a.sparse = nil
	}
}

// sparseOrNamed is the slow path of an index read that missed the dense
// slice: the sparse store, then an index-keyed entry of the properties map.
func (a *ArrayObject) sparseOrNamed(idx int) (Value, bool) {
	if v, ok := a.sparse.get(idx); ok {
		return v, true
	}
	if a.properties == nil {
		return Undefined, false
	}
	return a.GetOwn(intToString(idx))
}

// SparseIndices returns the indices held in the sparse map, ascending.
func (a *ArrayObject) SparseIndices() []int {
	if a.sparse == nil {
		return nil
	}
	idxs := make([]int, 0, len(a.sparse.m))
	for i := range a.sparse.m {
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	return idxs
}

// SetElements sets all elements at once and updates length
func (a *ArrayObject) SetElements(elements []Value) {
	a.elements = make([]Value, len(elements))
	copy(a.elements, elements)
	a.sparse = nil
	a.length = len(elements)
}

// Append adds a value to the end of the array
func (a *ArrayObject) Append(value Value) {
	if a.length != len(a.elements) || a.sparse != nil {
		a.setSlow(a.length, value)
		return
	}
	a.elements = append(a.elements, value)
	a.length++
}

// HasIndex returns true if the index has an actual value (not a hole in sparse array)
func (a *ArrayObject) HasIndex(index int) bool {
	// Check bounds first
	if index < 0 {
		return false
	}
	if index >= len(a.elements) {
		_, ok := a.sparse.get(index)
		return ok
	}
	// Check if it's a hole (using the special Hole marker)
	return a.elements[index].typ != TypeHole
}

// ArrayHasOwnIndex reports whether an array genuinely has an own property
// at the given index - the correct check for `index in arr` / Reflect.has,
// as opposed to `index < arr.Length()` (a bug that shipped in both: an
// index numerically less than `.length` is NOT necessarily an own
// property - `.length` can be inflated by an unrelated defineProperty call
// at a completely different, possibly huge, index - see paserati#176/#178
// and array_props.go's maxDenseArrayDefineIndex).
//
// Three cases, in order: a dense-range index with a real (non-hole) value
// (HasIndex); an own accessor at that index (DefineAccessorProperty never
// touches `elements` at all - not even for a plain in-bounds index - so
// this must be checked regardless of whether idx is in the dense range);
// and finally a sparse own data property tracked in the properties map for
// an index past the dense range (GetOwnPropertyDescriptor).
func ArrayHasOwnIndex(a *ArrayObject, idx int) bool {
	if idx < 0 {
		return false
	}
	if a.HasIndex(idx) {
		return true
	}
	key := strconv.Itoa(idx)
	if _, _, _, _, isAccessor := a.GetOwnAccessor(key); isAccessor {
		return true
	}
	if _, _, ok := a.GetOwnPropertyDescriptor(key); ok {
		return true
	}
	return false
}

// ArrayHasOwnNamedProperty reports whether an array has an own NAMED
// (non-index) property under the given key - a plain data property
// (`arr.foo = 1`, tracked in the properties map, checked via GetOwn) or an
// own accessor (get/set installed via Object.defineProperty). The latter
// needs its own check: DefineAccessorProperty never writes to `properties`
// at all, for a named key exactly as much as for a numeric one (see
// ArrayHasOwnIndex's identical reasoning) - so GetOwn alone silently
// drops a named accessor property (`Object.defineProperty(arr, "foo",
// {get(){...}})` would report as absent without this).
func ArrayHasOwnNamedProperty(a *ArrayObject, name string) bool {
	if _, ok := a.GetOwn(name); ok {
		return true
	}
	if _, _, _, _, isAccessor := a.GetOwnAccessor(name); isAccessor {
		return true
	}
	return false
}

// SetExecMeta stores exec result metadata for lazy property access.
// This avoids allocating a map for index/input/groups on every exec call.
func (a *ArrayObject) SetExecMeta(index int, input string) {
	a.execMeta = &execResultMeta{index: index, input: input, groups: Undefined}
}

// SetExecGroups records an exec result's `groups`: the null-prototype object
// of named captures, or Undefined when the pattern has no group names.
func (a *ArrayObject) SetExecGroups(groups Value) {
	if a.execMeta != nil {
		a.execMeta.groups = groups
	}
}

// SetExecIndices records the `indices` array a d-flag exec result carries.
func (a *ArrayObject) SetExecIndices(indices Value) {
	if a.execMeta != nil {
		a.execMeta.indices = indices
		a.execMeta.hasIndices = true
	}
}

// materializeExecMeta moves an exec result's lazily held index/input/groups
// (and indices) into ordinary named properties, so that a user write,
// redefinition or delete of one of those keys then behaves as on any other
// array instead of being shadowed by the lazy values.
func (a *ArrayObject) materializeExecMeta() {
	m := a.execMeta
	if m == nil {
		return
	}
	a.execMeta = nil
	var created []string
	for _, k := range m.keys() {
		v, _ := m.get(k)
		a.putNamed(k, v)
		created = append(created, k)
	}
	// The exec-result properties were created before any other named
	// property; putNamed just appended them, so move them to the front.
	order := a.properties.order
	rest := order[:len(order)-len(created)]
	a.properties.order = append(append(make([]string, 0, len(order)), created...), rest...)
}

// isExecMetaKey reports whether name is one of the lazily held exec-result
// properties of this array.
func (a *ArrayObject) isExecMetaKey(name string) bool {
	if a.execMeta == nil {
		return false
	}
	_, ok := a.execMeta.get(name)
	return ok
}

// GetOwn returns a named property from the array (e.g., "index", "input" for match results)
func (a *ArrayObject) GetOwn(name string) (Value, bool) {
	if a.execMeta != nil {
		if v, ok := a.execMeta.get(name); ok {
			return v, true
		}
	}
	if a.properties == nil {
		return Undefined, false
	}
	v, ok := a.properties.m[name]
	return v, ok
}

// SetOwn sets a named property on the array (e.g., "index", "input" for match results)
func (a *ArrayObject) SetOwn(name string, value Value) {
	if a.isExecMetaKey(name) {
		a.materializeExecMeta()
	}
	a.putNamed(name, value)
}

// DeleteOwn removes a named (non-index) property, along with any tracked
// accessor/descriptor state for it - unless propertyDesc marks it
// non-configurable (e.g. Object.freeze/seal - see sealOrFreezeProperties,
// or an explicit Object.defineProperty(..., {configurable: false})), in
// which case it's left alone and this reports failure, matching
// OrdinaryDelete's (10.1.7) [[Configurable]] check. A property with no
// tracked descriptor at all (added via SetOwn, never through
// DefineOwnProperty/DefineAccessorProperty) has the ES default
// configurable: true.
func (a *ArrayObject) DeleteOwn(name string) bool {
	if a.isExecMetaKey(name) {
		a.materializeExecMeta()
	}
	if a.propertyDesc != nil {
		if desc, ok := a.propertyDesc[name]; ok && !desc.Configurable {
			return false
		}
	}
	a.dropNamed(name)
	if a.propertyDesc != nil {
		delete(a.propertyDesc, name)
	}
	if a.getters != nil {
		delete(a.getters, name)
	}
	if a.setters != nil {
		delete(a.setters, name)
	}
	return true
}

// DefineOwnProperty sets a named property with specified descriptor attributes
func (a *ArrayObject) DefineOwnProperty(name string, value Value, writable, enumerable, configurable bool) {
	if a.isExecMetaKey(name) {
		a.materializeExecMeta()
	}
	if a.propertyDesc == nil {
		a.propertyDesc = make(map[string]PropertyDesc)
	}
	a.putNamed(name, value)
	a.propertyDesc[name] = PropertyDesc{
		Writable:     writable,
		Enumerable:   enumerable,
		Configurable: configurable,
	}
}

// GetIndexAttributesOverride returns the writable/enumerable/configurable
// combination ArrayDefineOwnProperty tracked for a dense-element index
// (paserati#178), if any. Unlike GetOwnPropertyDescriptor, this isn't
// gated on the .properties map: a dense index's value lives in .elements,
// never in .properties, so GetOwnPropertyDescriptor would never find an
// entry that lives only in propertyDesc for it. Callers reading a dense
// element's descriptor (Object.getOwnPropertyDescriptor's array path) use
// this to detect a non-default combination instead of assuming the ES
// default.
func (a *ArrayObject) GetIndexAttributesOverride(key string) (PropertyDesc, bool) {
	if a.propertyDesc == nil {
		return PropertyDesc{}, false
	}
	desc, ok := a.propertyDesc[key]
	return desc, ok
}

// GetOwnPropertyDescriptor returns the descriptor for a named property
func (a *ArrayObject) GetOwnPropertyDescriptor(name string) (Value, PropertyDesc, bool) {
	if a.execMeta != nil {
		if v, ok := a.execMeta.get(name); ok {
			return v, PropertyDesc{Writable: true, Enumerable: true, Configurable: true}, true
		}
	}
	if a.properties == nil {
		return Undefined, PropertyDesc{}, false
	}
	v, ok := a.properties.m[name]
	if !ok {
		return Undefined, PropertyDesc{}, false
	}
	// Check if we have a stored descriptor
	if a.propertyDesc != nil {
		if desc, hasDesc := a.propertyDesc[name]; hasDesc {
			return v, desc, true
		}
	}
	// Default descriptor if no explicit one was set
	return v, PropertyDesc{Writable: true, Enumerable: true, Configurable: true}, true
}

// IsFrozen returns whether this array is frozen (elements and named properties)
func (a *ArrayObject) IsFrozen() bool {
	if !a.frozen {
		return false
	}
	// Also check named properties
	if a.propertyDesc != nil {
		for _, desc := range a.propertyDesc {
			if desc.Configurable || desc.Writable {
				return false
			}
		}
	}
	// Check properties that don't have explicit descriptors (default: writable+configurable)
	if a.properties != nil {
		for name := range a.properties.m {
			if a.propertyDesc == nil {
				return false // no descriptors means default (writable/configurable)
			}
			if _, hasDesc := a.propertyDesc[name]; !hasDesc {
				return false
			}
		}
	}
	return true
}

// SetFrozen sets whether this array is frozen (elements non-writable/non-configurable)
func (a *ArrayObject) SetFrozen(frozen bool) {
	a.frozen = frozen
	if frozen {
		a.sealOrFreezeProperties(true)
	}
}

// SealProperties makes all properties non-configurable (but preserves
// writable): named ones via propertyDesc, elements via the sealed flag.
func (a *ArrayObject) SealProperties() {
	a.sealed = true
	a.sealOrFreezeProperties(false)
}

// IndexAttributes returns the writable/enumerable/configurable attributes of
// own element key: the ES defaults, an Object.defineProperty override
// tracked in propertyDesc (paserati#178), then the array-wide seal/freeze
// restrictions, which only ever take capabilities away (paserati#546).
func (a *ArrayObject) IndexAttributes(key string) (writable, enumerable, configurable bool) {
	writable, enumerable, configurable = true, true, true
	if desc, ok := a.propertyDesc[key]; ok {
		writable, enumerable, configurable = desc.Writable, desc.Enumerable, desc.Configurable
	}
	if a.sealed || a.frozen {
		configurable = false
	}
	if a.frozen {
		writable = false
	}
	return writable, enumerable, configurable
}

// TestIntegrity is TestIntegrityLevel(a, sealed|frozen): non-extensible,
// every own property non-configurable, and for frozen every data property -
// length included - non-writable.
func (a *ArrayObject) TestIntegrity(frozen bool) bool {
	if a.extensible {
		return false
	}
	if frozen && a.IsLengthWritable() {
		return false
	}
	elementOK := func(i int) bool {
		key := intToString(i)
		if _, _, _, c, isAccessor := a.GetOwnAccessor(key); isAccessor {
			return !c
		}
		w, _, c := a.IndexAttributes(key)
		return !c && !(frozen && w)
	}
	if !a.frozen && !(a.sealed && !frozen) {
		for i := range a.elements {
			if a.elements[i].typ != TypeHole && !elementOK(i) {
				return false
			}
		}
		for i := range a.sparse.entries() {
			if !elementOK(i) {
				return false
			}
		}
	}
	for _, name := range a.OwnNamedKeys() {
		if _, _, _, c, isAccessor := a.GetOwnAccessor(name); isAccessor {
			if c {
				return false
			}
			continue
		}
		if _, desc, ok := a.GetOwnPropertyDescriptor(name); ok && (desc.Configurable || (frozen && desc.Writable)) {
			return false
		}
	}
	for _, key := range a.AccessorKeys() {
		if _, isIndex := tryParseArrayIndex(key); isIndex {
			if _, _, _, c, _ := a.GetOwnAccessor(key); c {
				return false
			}
		}
	}
	return true
}

func (a *ArrayObject) sealOrFreezeProperties(freeze bool) {
	if a.properties != nil {
		if a.propertyDesc == nil {
			a.propertyDesc = make(map[string]PropertyDesc)
		}
		for name := range a.properties.m {
			desc, hasDesc := a.propertyDesc[name]
			if !hasDesc {
				desc = PropertyDesc{Writable: true, Enumerable: true, Configurable: true}
			}
			desc.Configurable = false
			if freeze {
				desc.Writable = false
			}
			a.propertyDesc[name] = desc
		}
	}

	// Accessor properties (data-less, so absent from .properties) must stop
	// being configurable too, or a frozen/sealed array's accessor could still
	// be redefined and IsFrozen would report false.
	for _, name := range a.AccessorKeys() {
		if a.propertyDesc == nil {
			a.propertyDesc = make(map[string]PropertyDesc)
		}
		desc := a.propertyDesc[name]
		desc.Configurable = false
		a.propertyDesc[name] = desc
	}

	// A dense-element index can also carry its own propertyDesc entry -
	// tracked by ArrayDefineOwnProperty when an explicit Object.defineProperty
	// call requested a non-default writable/enumerable/configurable
	// combination for it (paserati#178). Such an index has no entry in
	// .properties (its value lives in .elements), so the loop above never
	// reaches it. Lock it down the same way, or a leftover
	// writable/configurable:true entry makes IsFrozen()'s own
	// re-validation loop (which walks every propertyDesc entry looking for
	// exactly this) incorrectly report the array as not frozen even though
	// SetFrozen(true) just ran.
	for key, desc := range a.propertyDesc {
		idx, isIndex := tryParseArrayIndex(key)
		if !isIndex || idx >= len(a.elements) || a.elements[idx].typ == TypeHole {
			continue // not a dense-element override - e.g. an accessor's own entry, left alone
		}
		desc.Configurable = false
		if freeze {
			desc.Writable = false
		}
		a.propertyDesc[key] = desc
	}
}

// IsExtensible returns whether new properties can be added to this array
func (a *ArrayObject) IsExtensible() bool {
	return a.extensible
}

// IsLengthWritable reports whether "length" is currently a writable own
// property: false once either Object.freeze (SetFrozen) or an explicit
// Object.defineProperty(arr, "length", {writable: false}) - see
// SetLengthWritable - has been applied. Array.prototype's length-setting
// methods (push/pop/shift/unshift/splice/...) must check this before
// mutating length and throw a TypeError if it's false, per Set(O, "length",
// v, true) -> OrdinarySetWithOwnDescriptor's "IsDataDescriptor(ownDesc) is
// true and ownDesc.[[Writable]] is false -> return false" rule - which
// fires even when v equals the current length (no actual change).
func (a *ArrayObject) IsLengthWritable() bool {
	return !a.frozen && !a.lengthNonWritable
}

// SetLengthWritable implements the "writable" half of
// Object.defineProperty(arr, "length", {writable: ...}) - see
// IsLengthWritable's doc comment. Only the writable bit is tracked here;
// a defineProperty call that also tries to change the length *value* is
// handled by the caller (ArrayDefineOwnProperty's caller in
// objectDefinePropertyWithVM), which still doesn't implement
// ArraySetLength's truncate-from-the-top semantics for an actual value
// change - see that function's doc comment.
func (a *ArrayObject) SetLengthWritable(writable bool) {
	a.lengthNonWritable = !writable
}

// SetExtensible sets whether new properties can be added to this array
func (a *ArrayObject) SetExtensible(extensible bool) {
	a.extensible = extensible
}

// GetSymbolProp returns a symbol-keyed property from the array object
func (a *ArrayObject) GetSymbolProp(sym *SymbolObject) (Value, bool) {
	if a.symbolProps == nil {
		return Undefined, false
	}
	v, ok := a.symbolProps[sym]
	return v, ok
}

// SetSymbolProp sets a symbol-keyed property on the array object. Uses
// noteSymbolPropOrder (which checks all of symbolProps/symbolGetters/
// symbolSetters via HasOwnSymbolProp) rather than a bare `_, existed :=
// a.symbolProps[sym]` check: since DefineSymbolAccessorProperty added a
// second place a symbol key can already "exist" without an entry in
// symbolProps (an accessor-only symbol has its data entry deleted - see
// that method), the bare check alone would have missed that case and
// appended a second symbolPropOrder entry for the same symbol, making
// Object.getOwnPropertySymbols list it twice.
func (a *ArrayObject) SetSymbolProp(sym *SymbolObject, val Value) {
	if a.symbolProps == nil {
		a.symbolProps = make(map[*SymbolObject]Value)
	}
	a.noteSymbolPropOrder(sym)
	a.symbolProps[sym] = val
}

// HasOwnSymbolProp checks if the array object has an own symbol property -
// either a plain data value (symbolProps) or an accessor defined via
// Object.defineProperty (symbolGetters/symbolSetters). Callers like `in`,
// Reflect.has, and hasOwnProperty must see an accessor-only symbol (one
// whose value was replaced entirely by DefineSymbolAccessorProperty, which
// deletes the symbolProps entry) as present too.
func (a *ArrayObject) HasOwnSymbolProp(sym *SymbolObject) bool {
	if a.symbolProps != nil {
		if _, ok := a.symbolProps[sym]; ok {
			return true
		}
	}
	if a.symbolGetters != nil {
		if _, ok := a.symbolGetters[sym]; ok {
			return true
		}
	}
	if a.symbolSetters != nil {
		if _, ok := a.symbolSetters[sym]; ok {
			return true
		}
	}
	return false
}

// OwnSymbolKeys returns every symbol this array has an own property for, in
// creation order - mirrors PlainObject.OwnSymbolKeys's shape/contract
// (pkg/vm/object.go), used by Object.getOwnPropertySymbols and
// Reflect.ownKeys (pkg/builtins). Array symbol-keyed properties previously
// had no enumerator at all despite genuinely being stored (GetSymbolProp/
// SetSymbolProp/HasOwnSymbolProp already worked) - Object.getOwnPropertySymbols
// on an array with a real symbol property silently answered [] before this.
func (a *ArrayObject) OwnSymbolKeys() []Value {
	symbols := make([]Value, 0, len(a.symbolPropOrder))
	for _, sym := range a.symbolPropOrder {
		symbols = append(symbols, Value{typ: TypeSymbol, obj: unsafe.Pointer(sym)})
	}
	return symbols
}

// noteSymbolPropOrder records sym's creation-order position the first time
// it becomes an own property by any means (plain value, attributed data
// property, or accessor) - shared by SetSymbolProp and
// DefineSymbolAccessorProperty so a symbol that starts as one kind and is
// later redefined as the other (Object.defineProperty converting a data
// property to an accessor or back) keeps its original position instead of
// moving to the end, matching ordinary property semantics (redefining a key
// doesn't move it) - the same rule ArrayDefineOwnProperty's named-property
// path already follows.
func (a *ArrayObject) noteSymbolPropOrder(sym *SymbolObject) {
	if a.HasOwnSymbolProp(sym) {
		return
	}
	a.symbolPropOrder = append(a.symbolPropOrder, sym)
}

// DefineSymbolProperty sets a symbol-keyed data property with an explicit
// writable/enumerable/configurable combination - the symbol-keyed
// counterpart of DefineOwnProperty, backing
// Object.defineProperty(arr, sym, {value, writable, enumerable, configurable}).
// Converts an existing accessor at this key back into a data property,
// mirroring DefineOwnProperty's/ArrayDefineOwnProperty's handling of the
// same conversion for named keys.
func (a *ArrayObject) DefineSymbolProperty(sym *SymbolObject, value Value, writable, enumerable, configurable bool) {
	if a.symbolGetters != nil {
		delete(a.symbolGetters, sym)
	}
	if a.symbolSetters != nil {
		delete(a.symbolSetters, sym)
	}
	a.noteSymbolPropOrder(sym)
	if a.symbolProps == nil {
		a.symbolProps = make(map[*SymbolObject]Value)
	}
	a.symbolProps[sym] = value
	if a.symbolPropertyDesc == nil {
		a.symbolPropertyDesc = make(map[*SymbolObject]PropertyDesc)
	}
	a.symbolPropertyDesc[sym] = PropertyDesc{
		Writable:     writable,
		Enumerable:   enumerable,
		Configurable: configurable,
	}
}

// GetSymbolPropertyDescriptor returns the descriptor for a symbol-keyed data
// property - the symbol-keyed counterpart of GetOwnPropertyDescriptor. A
// symbol whose value was set via the plain SetSymbolProp path (`arr[sym] =
// v`, never touched by Object.defineProperty) has no entry in
// symbolPropertyDesc and reports the ES ordinary-property default
// (writable/enumerable/configurable all true), same as GetOwnPropertyDescriptor
// does for a plain named property.
func (a *ArrayObject) GetSymbolPropertyDescriptor(sym *SymbolObject) (Value, PropertyDesc, bool) {
	v, ok := a.GetSymbolProp(sym)
	if !ok {
		return Undefined, PropertyDesc{}, false
	}
	if a.symbolPropertyDesc != nil {
		if desc, hasDesc := a.symbolPropertyDesc[sym]; hasDesc {
			return v, desc, true
		}
	}
	return v, PropertyDesc{Writable: true, Enumerable: true, Configurable: true}, true
}

// DefineSymbolAccessorProperty defines a symbol-keyed accessor property - the
// symbol-keyed counterpart of DefineAccessorProperty, backing
// Object.defineProperty(arr, sym, {get, set, ...}).
func (a *ArrayObject) DefineSymbolAccessorProperty(sym *SymbolObject, getter Value, hasGetter bool, setter Value, hasSetter bool, enumerable *bool, configurable *bool) {
	a.noteSymbolPropOrder(sym)
	if a.symbolGetters == nil {
		a.symbolGetters = make(map[*SymbolObject]Value)
	}
	if a.symbolSetters == nil {
		a.symbolSetters = make(map[*SymbolObject]Value)
	}
	if hasGetter {
		a.symbolGetters[sym] = getter
	}
	if hasSetter {
		a.symbolSetters[sym] = setter
	}

	desc := PropertyDesc{
		Writable:     false, // accessors don't have writable
		Enumerable:   false,
		Configurable: true,
	}
	if enumerable != nil {
		desc.Enumerable = *enumerable
	}
	if configurable != nil {
		desc.Configurable = *configurable
	}
	if a.symbolPropertyDesc == nil {
		a.symbolPropertyDesc = make(map[*SymbolObject]PropertyDesc)
	}
	a.symbolPropertyDesc[sym] = desc

	// Converting a data property into an accessor: drop the plain value,
	// mirroring DefineAccessorProperty's delete(a.properties, name).
	if a.symbolProps != nil {
		delete(a.symbolProps, sym)
	}
}

// HasSymbolAccessors reports whether this array has ever had a symbol-keyed
// accessor property defined on it - the symbol-keyed counterpart of
// HasAccessors, letting hot per-symbol paths (opGetPropSymbol/opSetPropSymbol)
// skip the GetOwnSymbolAccessor map probe on the overwhelmingly common array
// that has never had one.
func (a *ArrayObject) HasSymbolAccessors() bool {
	return a.symbolGetters != nil || a.symbolSetters != nil
}

// GetOwnSymbolAccessor returns the getter and setter for a symbol-keyed
// accessor property - the symbol-keyed counterpart of GetOwnAccessor.
// Returns (getter, setter, enumerable, configurable, isAccessor).
func (a *ArrayObject) GetOwnSymbolAccessor(sym *SymbolObject) (Value, Value, bool, bool, bool) {
	hasGetter := a.symbolGetters != nil && a.symbolGetters[sym].Type() != 0
	hasSetter := a.symbolSetters != nil && a.symbolSetters[sym].Type() != 0

	if !hasGetter && !hasSetter {
		return Undefined, Undefined, false, false, false
	}

	getter := Undefined
	setter := Undefined
	if a.symbolGetters != nil {
		if g, ok := a.symbolGetters[sym]; ok {
			getter = g
		}
	}
	if a.symbolSetters != nil {
		if s, ok := a.symbolSetters[sym]; ok {
			setter = s
		}
	}

	enumerable := false
	configurable := true
	if a.symbolPropertyDesc != nil {
		if desc, ok := a.symbolPropertyDesc[sym]; ok {
			enumerable = desc.Enumerable
			configurable = desc.Configurable
		}
	}

	return getter, setter, enumerable, configurable, true
}

// DefineAccessorProperty defines an accessor property on the array object
func (a *ArrayObject) DefineAccessorProperty(name string, getter Value, hasGetter bool, setter Value, hasSetter bool, enumerable *bool, configurable *bool) {
	noteAccessorKey(name)
	a.noteNamedKey(name)
	// Initialize maps if needed
	if a.getters == nil {
		a.getters = make(map[string]Value)
	}
	if a.setters == nil {
		a.setters = make(map[string]Value)
	}
	if a.propertyDesc == nil {
		a.propertyDesc = make(map[string]PropertyDesc)
	}

	// Store getter/setter
	if hasGetter {
		a.getters[name] = getter
	}
	if hasSetter {
		a.setters[name] = setter
	}

	// Store property descriptor
	desc := PropertyDesc{
		Writable:     false, // accessors don't have writable
		Enumerable:   false,
		Configurable: true,
	}
	if enumerable != nil {
		desc.Enumerable = *enumerable
	}
	if configurable != nil {
		desc.Configurable = *configurable
	}
	a.propertyDesc[name] = desc

	// Remove from regular properties if it was a data property (it keeps
	// its place in the creation order)
	if a.properties != nil {
		delete(a.properties.m, name)
	}
}

// HasAccessors reports whether this array has ever had an accessor property
// defined on it (via Object.defineProperty - see ArrayDefineOwnProperty).
// Cheap nil-map check callers use to skip the GetOwnAccessor lookup (a
// strconv.Itoa + map probe) on the overwhelmingly common array that has
// never had one, on hot per-element paths like arrayLikeGet/Set and
// OpGetIndex/OpSetIndex.
func (a *ArrayObject) HasAccessors() bool {
	return a.getters != nil || a.setters != nil
}

// GetOwnAccessor returns the getter and setter for an accessor property
// Returns (getter, setter, enumerable, configurable, isAccessor)
func (a *ArrayObject) GetOwnAccessor(name string) (Value, Value, bool, bool, bool) {
	// Check if this is an accessor property
	// Presence of the key, not of a callable: {get: undefined} is still an
	// accessor property.
	_, hasGetter := a.getters[name]
	_, hasSetter := a.setters[name]

	if !hasGetter && !hasSetter {
		return Undefined, Undefined, false, false, false
	}

	getter := Undefined
	setter := Undefined
	if a.getters != nil {
		if g, ok := a.getters[name]; ok {
			getter = g
		}
	}
	if a.setters != nil {
		if s, ok := a.setters[name]; ok {
			setter = s
		}
	}

	// Get descriptor
	enumerable := false
	configurable := true
	if a.propertyDesc != nil {
		if desc, ok := a.propertyDesc[name]; ok {
			enumerable = desc.Enumerable
			configurable = desc.Configurable
		}
	}

	return getter, setter, enumerable, configurable, true
}

// AccessorKeys returns every property name this array has an own accessor
// (getter and/or setter) tracked for - the union of the getters and
// setters maps' keys, deduplicated. An accessor property (however it was
// defined - a plain named key, or a numeric index at any position, dense
// or sparse) is never written into `properties` (see DefineAccessorProperty:
// it only ever touches getters/setters/propertyDesc), so NamedPropertyKeys
// alone - which only reads `properties` - misses it entirely. A caller
// enumerating every own key an array has (Object.keys/getOwnPropertyNames,
// Reflect.ownKeys, ...) needs both this and NamedPropertyKeys to see the
// complete set.
func (a *ArrayObject) AccessorKeys() []string {
	if a.getters == nil && a.setters == nil {
		return nil
	}
	seen := make(map[string]bool, len(a.getters)+len(a.setters))
	var keys []string
	for k := range a.getters {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for k := range a.setters {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	return keys
}

// ArraySparseIndices returns, ascending, every own array-index property this
// array holds beyond DenseLength() - i.e. entries too far past
// maxDenseArrayDefineIndex to live in the dense elements slice, tracked
// instead in the properties map (data) or the getters/setters maps
// (accessor) - see ArrayDefineOwnProperty in array_props.go and
// paserati#176/#178. Walking these two maps directly is O(number of sparse
// entries), never O(index value), which is what makes it safe to call from
// a for-in/Object.keys/Reflect.ownKeys style enumeration that would
// otherwise loop 0..Length() and hang for a huge sparse index.
//
// When enumerableOnly is true, only keys whose tracked descriptor reports
// Enumerable are included (for-in, Object.keys/values/entries, Object.
// assign's own-enumerable-properties rule); pass false for an operation
// that wants every own index key regardless of enumerability (Object.
// getOwnPropertyNames, Reflect.ownKeys).
func ArraySparseIndices(a *ArrayObject, enumerableOnly bool) []int {
	dense := a.DenseLength()
	seen := make(map[int]bool)
	var idxs []int
	consider := func(key string) {
		idx, isIndex := tryParseArrayIndex(key)
		if !isIndex || idx < dense || seen[idx] {
			return
		}
		if enumerableOnly {
			if _, _, enumerable, _, isAccessor := a.GetOwnAccessor(key); isAccessor {
				if !enumerable {
					return
				}
			} else if _, desc, ok := a.GetOwnPropertyDescriptor(key); !ok || !desc.Enumerable {
				return
			}
		}
		seen[idx] = true
		idxs = append(idxs, idx)
	}
	for _, key := range a.NamedPropertyKeys() {
		consider(key)
	}
	for _, key := range a.AccessorKeys() {
		consider(key)
	}
	for i := range a.sparse.entries() {
		if seen[i] {
			continue
		}
		if enumerableOnly {
			if desc, ok := a.GetIndexAttributesOverride(intToString(i)); ok && !desc.Enumerable {
				continue
			}
		}
		seen[i] = true
		idxs = append(idxs, i)
	}
	sort.Ints(idxs)
	return idxs
}

// NamedPropertyKeys returns all named (non-numeric) property keys on the array
func (a *ArrayObject) NamedPropertyKeys() []string {
	var keys []string
	if a.execMeta != nil {
		// index, input, groups (and indices) are own enumerable properties
		// of an exec result, created in this order right after the captures.
		keys = append(keys, a.execMeta.keys()...)
	}
	if a.properties != nil {
		for k := range a.properties.m {
			keys = append(keys, k)
		}
	}
	return keys
}

// OwnNamedKeys returns every own string-keyed property that isn't an array
// index - data or accessor - in property creation order, as
// OrdinaryOwnPropertyKeys requires (paserati#548).
func (a *ArrayObject) OwnNamedKeys() []string {
	var keys []string
	if a.execMeta != nil {
		keys = append(keys, a.execMeta.keys()...)
	}
	if a.properties != nil {
		keys = append(keys, a.properties.order...)
	}
	return keys
}

// LooksLikeArrayIndex reports whether key is a canonical array index string
// ("0", "17", but never "01" or "length"), as opposed to a named property.
func LooksLikeArrayIndex(key string) bool {
	if key == "" || (len(key) > 1 && key[0] == '0') {
		return false
	}
	for i := 0; i < len(key); i++ {
		if key[i] < '0' || key[i] > '9' {
			return false
		}
	}
	return true
}

// GetNamedPropertyDescriptor returns the value and descriptor for a named property
func (a *ArrayObject) GetNamedPropertyDescriptor(name string) (Value, bool, bool) {
	if a.execMeta != nil {
		if v, ok := a.execMeta.get(name); ok {
			return v, true, true
		}
	}
	if a.properties == nil {
		return Undefined, false, false
	}
	v, ok := a.properties.m[name]
	if !ok {
		return Undefined, false, false
	}
	// Check if enumerable
	enumerable := true
	if a.propertyDesc != nil {
		if desc, hasDesc := a.propertyDesc[name]; hasDesc {
			enumerable = desc.Enumerable
		}
	}
	return v, enumerable, true
}

// ArgumentsObject methods
func (a *ArgumentsObject) Length() int {
	return a.length
}

func (a *ArgumentsObject) Get(index int) Value {
	// For mapped arguments (sloppy mode), read directly from the register
	if index >= 0 && index < a.numMapped && a.mapped != nil {
		return a.mappedGet(index)
	}
	if index >= 0 && index < len(a.args) {
		return a.args[index]
	}
	// Check namedProps for indices beyond original length
	// (per ECMAScript, arguments objects can have arbitrary properties added)
	if index >= 0 && a.namedProps != nil {
		if v, ok := a.namedProps[strconv.Itoa(index)]; ok {
			return v
		}
	}
	return Undefined
}

func (a *ArgumentsObject) Set(index int, value Value) {
	// For mapped arguments (sloppy mode), write directly to the register
	if index >= 0 && index < a.numMapped && a.mapped != nil {
		a.mappedSet(index, value)
		return
	}
	if index < 0 || index >= len(a.args) {
		return // Arguments object doesn't expand like arrays
	}
	a.args[index] = value
}

// SetIndexed writes value at index, expanding the backing args slice as
// needed - unlike Set (which is a no-op past the current length), this
// mirrors how an arguments object behaves as a plain object with numeric
// keys: `arguments[10] = x` on a 2-argument call creates the property.
// Mapped (sloppy-mode) arguments still write through to the live parameter
// register. Shared by op_setprop.go's OpSetProp handling and VM.SetProperty
// so both stay in sync.
func (a *ArgumentsObject) SetIndexed(index int, value Value) {
	if index < 0 {
		return
	}
	if index < a.numMapped && a.mapped != nil {
		a.mappedSet(index, value)
		return
	}
	for len(a.args) <= index {
		a.args = append(a.args, Undefined)
	}
	a.args[index] = value
}

// Callee returns the function that created this arguments object
func (a *ArgumentsObject) Callee() Value {
	return a.callee
}

// IsStrict returns whether this arguments object is from strict mode code
func (a *ArgumentsObject) IsStrict() bool {
	return a.isStrict
}

// GetSymbolProp returns a symbol-keyed property from the arguments object
func (a *ArgumentsObject) GetSymbolProp(sym *SymbolObject) (Value, bool) {
	if a.symbolProps == nil {
		return Undefined, false
	}
	v, ok := a.symbolProps[sym]
	return v, ok
}

// SetSymbolProp sets a symbol-keyed property on the arguments object
func (a *ArgumentsObject) SetSymbolProp(sym *SymbolObject, val Value) {
	if a.symbolProps == nil {
		a.symbolProps = make(map[*SymbolObject]Value)
	}
	if _, had := a.symbolProps[sym]; !had {
		a.symOrder = append(a.symOrder, sym)
	}
	a.symbolProps[sym] = val
}

// SetSymbolPropNonEnumerable is SetSymbolProp for a property that is created
// non-enumerable (the arguments object's own Symbol.iterator).
func (a *ArgumentsObject) SetSymbolPropNonEnumerable(sym *SymbolObject, val Value) {
	a.SetSymbolProp(sym, val)
	if a.symNonEnum == nil {
		a.symNonEnum = make(map[*SymbolObject]bool)
	}
	a.symNonEnum[sym] = true
}

// SymbolPropAttrs reports a symbol property's attributes.
func (a *ArgumentsObject) SymbolPropAttrs(sym *SymbolObject) (writable, enumerable, configurable bool) {
	lock := a.symLocked[sym]
	return lock < 2, !a.symNonEnum[sym], lock < 1
}

// OwnSymbolKeys returns the own symbol keys in creation order.
func (a *ArgumentsObject) OwnSymbolKeys() []*SymbolObject {
	out := make([]*SymbolObject, 0, len(a.symbolProps))
	for _, sym := range a.symOrder {
		if _, ok := a.symbolProps[sym]; ok {
			out = append(out, sym)
		}
	}
	return out
}

// HasOwnSymbolProp checks if the arguments object has an own symbol property
func (a *ArgumentsObject) HasOwnSymbolProp(sym *SymbolObject) bool {
	if a.symbolProps == nil {
		return false
	}
	_, ok := a.symbolProps[sym]
	return ok
}

// DeleteSymbolProp removes a symbol-keyed property (e.g. Symbol.iterator,
// which is configurable per spec) and reports whether it was present.
func (a *ArgumentsObject) DeleteSymbolProp(sym *SymbolObject) bool {
	if a.symbolProps == nil {
		return false
	}
	_, existed := a.symbolProps[sym]
	if existed && a.symLocked[sym] >= 1 {
		return false
	}
	delete(a.symbolProps, sym)
	return existed
}

// SetCallee sets the callee property on the arguments object
func (a *ArgumentsObject) SetCallee(val Value) {
	a.callee = val
}

// SetLength sets the length property on the arguments object
func (a *ArgumentsObject) SetLength(val int) {
	a.length = val
}

// GetNamedProp returns a named property from the arguments object's overflow storage
func (a *ArgumentsObject) GetNamedProp(name string) (Value, bool) {
	if a.namedProps == nil {
		return Undefined, false
	}
	v, ok := a.namedProps[name]
	return v, ok
}

// SetNamedProp sets a named property on the arguments object's overflow storage
func (a *ArgumentsObject) SetNamedProp(name string, val Value) {
	if a.namedProps == nil {
		a.namedProps = make(map[string]Value)
	}
	if _, had := a.namedProps[name]; !had {
		a.noteNamedKey(name)
	}
	a.namedProps[name] = val
	if a.deletedProps != nil {
		delete(a.deletedProps, name)
	}
}

// HasNamedProp checks if the arguments object has a named property in overflow storage
func (a *ArgumentsObject) HasNamedProp(name string) bool {
	if a.namedProps == nil {
		return false
	}
	_, ok := a.namedProps[name]
	return ok
}

// MapObject methods
func (m *MapObject) Set(key, value Value) {
	keyStr := hashKey(key)
	// fmt.Printf("[DBG Map.set] m=%p key=%s (%s) -> %s\n", m, keyStr, key.TypeName(), value.Inspect())
	if _, exists := m.entries[keyStr]; !exists {
		// Check if this key was deleted (has tombstone)
		if m.tombstones != nil && m.tombstones[keyStr] {
			// Re-adding a deleted key: per ES spec, it goes to END of insertion order.
			// Nullify old positions so they stay dead, then append at end.
			delete(m.tombstones, keyStr)
			for i, k := range m.order {
				if k == keyStr {
					m.order[i] = mapKey{} // dead entry marker (mkDead)
				}
			}
		}
		// Add to end of order (both new and re-added keys)
		m.order = append(m.order, keyStr)
		m.size++
	}
	m.entries[keyStr] = value
	m.keys[keyStr] = key
}

func (m *MapObject) Get(key Value) Value {
	keyStr := hashKey(key)
	// fmt.Printf("[DBG Map.get] m=%p key=%s (%s) -> %v\n", m, keyStr, key.TypeName(), m.entries[keyStr])
	if value, exists := m.entries[keyStr]; exists {
		return value
	}
	return Undefined
}

func (m *MapObject) Has(key Value) bool {
	keyStr := hashKey(key)
	_, exists := m.entries[keyStr]
	return exists
}

func (m *MapObject) Delete(key Value) bool {
	keyStr := hashKey(key)
	if _, exists := m.entries[keyStr]; exists {
		delete(m.entries, keyStr)
		delete(m.keys, keyStr)
		// NOTE: We intentionally do NOT remove from m.order here.
		// Mark this key as a tombstone so live iterators skip it,
		// but re-insertion can revive the entry at its original position.
		if m.tombstones == nil {
			m.tombstones = make(map[mapKey]bool)
		}
		m.tombstones[keyStr] = true
		m.size--
		return true
	}
	return false
}

func (m *MapObject) Clear() {
	m.entries = make(map[mapKey]Value)
	m.keys = make(map[mapKey]Value)
	m.order = nil      // Reset insertion order
	m.tombstones = nil // Clear tombstones
	m.size = 0
}

func (m *MapObject) Size() int {
	return m.size
}

// ForEach calls fn for each entry in the map in insertion order.
// Skips entries that have been deleted (tombstones in order array).
func (m *MapObject) ForEach(fn func(key Value, value Value)) {
	for _, keyStr := range m.order {
		// Check if this entry is a tombstone (deleted)
		if m.tombstones != nil && m.tombstones[keyStr] {
			continue
		}
		value, exists := m.entries[keyStr]
		if !exists {
			continue
		}
		if originalKey, ok := m.keys[keyStr]; ok {
			fn(originalKey, value)
		}
		// keys is always populated alongside entries in Set, so the original
		// key is present; there is no string to synthesize from a mapKey.
	}
}

// OrderLen returns the length of the order array (including tombstones).
// Used by live iterators.
func (m *MapObject) OrderLen() int {
	return len(m.order)
}

// GetEntryAt returns the key-value pair at the given index in insertion order.
// Returns (key, value, true) if the entry exists, or (Undefined, Undefined, false)
// if the index is out of bounds or the entry was deleted.
// Used by live iterators.
func (m *MapObject) GetEntryAt(index int) (Value, Value, bool) {
	if index < 0 || index >= len(m.order) {
		return Undefined, Undefined, false
	}
	keyStr := m.order[index]
	// Check if this entry is a tombstone (deleted)
	if m.tombstones != nil && m.tombstones[keyStr] {
		return Undefined, Undefined, false
	}
	value, exists := m.entries[keyStr]
	if !exists {
		return Undefined, Undefined, false
	}
	if originalKey, ok := m.keys[keyStr]; ok {
		return originalKey, value, true
	}
	// keys is always populated alongside entries in Set; unreachable otherwise.
	return Undefined, Undefined, false
}

// SetObject methods
func (s *SetObject) Add(value Value) {
	keyStr := hashKey(value)
	if _, exists := s.values[keyStr]; !exists {
		// Check if this value was deleted (has tombstone)
		if s.tombstones != nil && s.tombstones[keyStr] {
			// Re-adding a deleted value: per ES spec, it goes to END of insertion order.
			// Nullify old positions so they stay dead, then append at end.
			delete(s.tombstones, keyStr)
			for i, k := range s.order {
				if k == keyStr {
					s.order[i] = mapKey{} // dead entry marker (mkDead)
				}
			}
		}
		// Add to end of order (both new and re-added values)
		s.order = append(s.order, keyStr)
		s.size++
	}
	s.values[keyStr] = value
}

func (s *SetObject) Has(value Value) bool {
	keyStr := hashKey(value)
	_, exists := s.values[keyStr]
	return exists
}

func (s *SetObject) Delete(value Value) bool {
	keyStr := hashKey(value)
	if _, exists := s.values[keyStr]; exists {
		delete(s.values, keyStr)
		// Mark as tombstone for live iteration
		if s.tombstones == nil {
			s.tombstones = make(map[mapKey]bool)
		}
		s.tombstones[keyStr] = true
		s.size--
		return true
	}
	return false
}

func (s *SetObject) Clear() {
	s.values = make(map[mapKey]Value)
	s.order = nil      // Reset insertion order
	s.tombstones = nil // Clear tombstones
	s.size = 0
}

func (s *SetObject) Size() int {
	return s.size
}

// ForEach calls fn for each value in the set in insertion order.
// Skips tombstones (deleted values).
func (s *SetObject) ForEach(fn func(value Value)) {
	for _, keyStr := range s.order {
		// Check if this entry is a tombstone (deleted)
		if s.tombstones != nil && s.tombstones[keyStr] {
			continue
		}
		if val, exists := s.values[keyStr]; exists {
			fn(val)
		}
	}
}

// OrderLen returns the length of the order array (including tombstones).
// Used by live iterators.
func (s *SetObject) OrderLen() int {
	return len(s.order)
}

// GetValueAt returns the value at the given index in insertion order.
// Returns (value, true) if the entry exists, or (Undefined, false)
// if the index is out of bounds or the entry was deleted.
// Used by live iterators.
func (s *SetObject) GetValueAt(index int) (Value, bool) {
	if index < 0 || index >= len(s.order) {
		return Undefined, false
	}
	keyStr := s.order[index]
	// Check if this entry is a tombstone (deleted)
	if s.tombstones != nil && s.tombstones[keyStr] {
		return Undefined, false
	}
	if val, exists := s.values[keyStr]; exists {
		return val, true
	}
	return Undefined, false
}

// WeakMapObject methods - implements ECMAScript WeakMap using Go's weak package
// Keys must be objects or non-registered symbols (CanBeHeldWeakly) and are held weakly.

// Set adds or updates a key-value pair in the WeakMap
// Returns false if the key cannot be held weakly
func (wm *WeakMapObject) Set(key, value Value) bool {
	if !key.CanBeHeldWeakly() {
		return false
	}

	ptr := uintptr(key.obj)
	// Create weak reference - cast to *byte for the weak pointer
	weakPtr := weak.Make((*byte)(key.obj))

	wm.entries[ptr] = &WeakMapEntry{
		keyWeak: weakPtr,
		value:   value,
	}
	return true
}

// Get retrieves a value from the WeakMap by key
// Returns (Undefined, false) if key not found or key has been GC'd
func (wm *WeakMapObject) Get(key Value) (Value, bool) {
	if !key.CanBeHeldWeakly() {
		return Undefined, false
	}

	ptr := uintptr(key.obj)
	entry, exists := wm.entries[ptr]
	if !exists {
		return Undefined, false
	}

	// Check if the key is still alive
	if entry.keyWeak.Value() == nil {
		// Key has been GC'd, clean up the entry
		delete(wm.entries, ptr)
		return Undefined, false
	}

	return entry.value, true
}

// Has checks if a key exists in the WeakMap
func (wm *WeakMapObject) Has(key Value) bool {
	if !key.CanBeHeldWeakly() {
		return false
	}

	ptr := uintptr(key.obj)
	entry, exists := wm.entries[ptr]
	if !exists {
		return false
	}

	// Check if the key is still alive
	if entry.keyWeak.Value() == nil {
		// Key has been GC'd, clean up the entry
		delete(wm.entries, ptr)
		return false
	}

	return true
}

// Delete removes a key-value pair from the WeakMap
// Returns true if the key was found and deleted
func (wm *WeakMapObject) Delete(key Value) bool {
	if !key.CanBeHeldWeakly() {
		return false
	}

	ptr := uintptr(key.obj)
	if _, exists := wm.entries[ptr]; exists {
		delete(wm.entries, ptr)
		return true
	}
	return false
}

// WeakSetObject methods - implements ECMAScript WeakSet using Go's weak package
// Values must be objects or non-registered symbols (CanBeHeldWeakly) and are held weakly.

// Add adds a value to the WeakSet
// Returns false if the value cannot be held weakly
func (ws *WeakSetObject) Add(value Value) bool {
	if !value.CanBeHeldWeakly() {
		return false
	}

	ptr := uintptr(value.obj)
	// Create weak reference
	weakPtr := weak.Make((*byte)(value.obj))

	ws.entries[ptr] = &WeakSetEntry{
		valueWeak: weakPtr,
	}
	return true
}

// Has checks if a value exists in the WeakSet
func (ws *WeakSetObject) Has(value Value) bool {
	if !value.CanBeHeldWeakly() {
		return false
	}

	ptr := uintptr(value.obj)
	entry, exists := ws.entries[ptr]
	if !exists {
		return false
	}

	// Check if the value is still alive
	if entry.valueWeak.Value() == nil {
		// Value has been GC'd, clean up the entry
		delete(ws.entries, ptr)
		return false
	}

	return true
}

// Delete removes a value from the WeakSet
// Returns true if the value was found and deleted
func (ws *WeakSetObject) Delete(value Value) bool {
	if !value.CanBeHeldWeakly() {
		return false
	}

	ptr := uintptr(value.obj)
	if _, exists := ws.entries[ptr]; exists {
		delete(ws.entries, ptr)
		return true
	}
	return false
}

// NewValueFromPlainObject creates a Value from a PlainObject pointer
// This is useful for returning prototype objects from built-in functions
func NewValueFromPlainObject(plainObj *PlainObject) Value {
	return Value{typ: TypeObject, obj: unsafe.Pointer(plainObj)}
}

// GetArity returns the arity (number of parameters) for callable values
func (v Value) GetArity() int {
	switch v.typ {
	case TypeFunction:
		return v.AsFunction().Arity
	case TypeClosure:
		return v.AsClosure().Fn.Arity
	case TypeNativeFunction:
		return v.AsNativeFunction().Arity
	case TypeNativeFunctionWithProps:
		return v.AsNativeFunctionWithProps().Arity
	case TypeAsyncNativeFunction:
		return v.AsAsyncNativeFunction().Arity
	case TypeBoundFunction:
		boundFn := v.AsBoundFunction()
		originalArity := boundFn.OriginalFunction.GetArity()
		newArity := originalArity - len(boundFn.PartialArgs)
		if newArity < 0 {
			newArity = 0
		}
		return newArity
	default:
		panic("value is not callable")
	}
}

// Helper functions for toString() method resolution and built-in object formatting

// tryBuiltinToString checks for specific built-in object patterns and formats them
func tryBuiltinToString(obj *PlainObject) string {
	// Check for Date objects with __timestamp__ property
	if timestampValue, exists := obj.GetInternal("__timestamp__"); exists && timestampValue.IsNumber() {
		return formatDateTimestamp(timestampValue.ToFloat())
	}

	// Add other built-in object patterns here as needed
	// e.g., RegExp, Error objects, etc.

	return ""
}

// findToStringMethod looks for toString method in the prototype chain
func findToStringMethod(obj *PlainObject) Value {
	// Check own properties first
	if toStringMethod, exists := obj.GetOwn("toString"); exists {
		return toStringMethod
	}

	// Walk the prototype chain
	current := obj
	depth := 0

	for current != nil && depth < 10 { // Prevent infinite loops
		// Move up the prototype chain
		protoVal := current.GetPrototype()
		if protoVal.Type() != TypeObject {
			break
		}

		current = protoVal.AsPlainObject()
		if current != nil {
			if toStringMethod, exists := current.GetOwn("toString"); exists {
				return toStringMethod
			}
		}
		depth++
	}

	return Undefined
}

// tryFormatAsDate attempts to format an object as a Date if it has the right structure
func tryFormatAsDate(obj *PlainObject) string {
	if timestampValue, exists := obj.GetInternal("__timestamp__"); exists && timestampValue.IsNumber() {
		return formatDateTimestamp(timestampValue.ToFloat())
	}
	return ""
}

// formatDateTimestamp formats a timestamp like JavaScript Date.toString()
func formatDateTimestamp(timestamp float64) string {
	// Use Go's time package to format the timestamp
	// This should match the format used in date_init.go
	t := time.UnixMilli(int64(timestamp))
	return t.Format("Mon Jan 02 2006 15:04:05 GMT-0700 (MST)")
}

// DeleteSymbolProp removes a symbol-keyed own property from the array
// object and reports whether the delete succeeded. A symbol with no own
// property at all trivially succeeds (OrdinaryDelete 10.1.7 step 2: nothing
// to reject). A symbol-keyed property with no tracked descriptor (a plain
// `arr[sym] = v` assignment, never touched by Object.defineProperty) is an
// ordinary configurable property and always comes off; one explicitly
// defined non-configurable via Object.defineProperty(arr, sym,
// {configurable: false, ...}) - now representable via symbolPropertyDesc,
// see ArrayDefineOwnSymbolProperty (array_props.go) - must be left alone and
// report failure instead, matching OrdinaryDelete's [[Configurable]] check
// the same way DeleteOwn already does for named properties.
func (a *ArrayObject) DeleteSymbolProp(sym *SymbolObject) bool {
	if !a.HasOwnSymbolProp(sym) {
		return true
	}
	if a.symbolPropertyDesc != nil {
		if desc, ok := a.symbolPropertyDesc[sym]; ok && !desc.Configurable {
			return false
		}
	}
	if a.symbolProps != nil {
		delete(a.symbolProps, sym)
	}
	if a.symbolGetters != nil {
		delete(a.symbolGetters, sym)
	}
	if a.symbolSetters != nil {
		delete(a.symbolSetters, sym)
	}
	if a.symbolPropertyDesc != nil {
		delete(a.symbolPropertyDesc, sym)
	}
	// Keep symbolPropOrder in sync - a re-added key after deletion gets a
	// fresh, later creation-order position via noteSymbolPropOrder's own
	// "not already present" check, matching how deleting then redefining an
	// ordinary property moves it to the end too.
	for i, s := range a.symbolPropOrder {
		if s == sym {
			a.symbolPropOrder = append(a.symbolPropOrder[:i], a.symbolPropOrder[i+1:]...)
			break
		}
	}
	return true
}
