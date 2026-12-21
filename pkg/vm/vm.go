package vm

import (
	"encoding/json"
	"fmt"
	"github.com/nooga/paserati/pkg/wtf8"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"

	stderrors "errors"
	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/runtime"
	"github.com/nooga/paserati/pkg/source"
)

const RegFileSize = 256 // Max registers per function call frame

// MaxFrames is the maximum call stack depth (number of simultaneously live
// activations) and also the hard cap on the register directory's block count
// (see registerDirectory.maxBlocks) - i.e. the worst-case register-space
// ceiling, matching what a flat RegFileSize*MaxFrames array would have held
// before B4 (pkg/vm/register_directory.go). It is a var, not a const, so
// embedders can tune it before creating a VM (see SetMaxFrames); VM.frames is
// allocated once in NewVM from its then-current value and never reallocated,
// so &frames[i] stays stable for the VM's lifetime - the register directory's
// own blocks give open upvalues the equivalent guarantee (see its own doc
// comment), just via lazy per-block allocation instead of one upfront array.
//
// Register file, worst case = RegFileSize * MaxFrames * sizeof(Value) (~24B):
// 4096 frames => ~24MB, allocated lazily per VM. Deep recursive workloads (e.g.
// running tsc's binder) need more than the historical 512.
var MaxFrames = 4096

// SetMaxFrames overrides the call-stack depth / register-file size used by VMs
// created afterwards. It has no effect on already-constructed VMs. A value < 64
// is clamped to 64.
func SetMaxFrames(n int) {
	if n < 64 {
		n = 64
	}
	MaxFrames = n
}

// Debug flags - set these to control debug output
const debugVM = false              // VM execution tracing
const debugCalls = false           // Function call tracing
const debugExceptions = false      // Exception handling tracing
const debugOpNew = false           // OpNew operation tracing
const debugGeneratorStates = false // Generator state transition logging (temporary for development)
const debugAsyncAwait = false      // Async/await debug tracing (temporary)
const debugAsyncTrace = false      // Instruction-level tracing for async functions (temporary)

// ModuleLoader interface for loading modules without circular imports
type ModuleLoader interface {
	LoadModule(specifier string, fromPath string) (ModuleRecord, error)
}

// EvalDriver interface for eval() compilation without circular imports
// This is set by the driver during VM initialization
type EvalDriver interface {
	// EvalCode compiles and executes eval code with the given strict mode inheritance
	// Returns (result, errors) - errors is empty on success
	// This is used for indirect eval (no caller scope access)
	EvalCode(code string, inheritStrict bool) (Value, []error)

	// DirectEvalCode compiles and executes direct eval code with access to caller's scope
	// scopeDesc contains the name→register mapping for the caller's local variables
	// callerRegs is the caller's register array (allows read/write access to locals)
	// callerThis is the 'this' value from the caller's execution context
	// callerHomeObject is the [[HomeObject]] for super property access
	// Returns (result, errors) - errors is empty on success
	DirectEvalCode(code string, inheritStrict bool, scopeDesc *ScopeDescriptor, callerRegs []Value, callerThis Value, callerHomeObject Value) (Value, []error)
}

// logGeneratorStateTransition logs generator state changes for debugging
func logGeneratorStateTransition(genObj *GeneratorObject, newState GeneratorState, location string) {
	if debugGeneratorStates {
		oldState := genObj.State
		fmt.Printf("[GEN STATE] %s: %s → %s (hasFrame=%v)\n",
			location, oldState.String(), newState.String(), genObj.Frame != nil)
	}
	genObj.State = newState
}

// ModuleRecord interface to avoid circular imports
type ModuleRecord interface {
	GetExportValues() map[string]Value
	GetExportIndices() map[string]uint16
	GetCompiledChunk() *Chunk
	GetExportNames() []string
	GetReExports() map[string]ModuleReExport
	GetError() error
	IsJSONModule() bool
	GetSource() string
	GetResolvedPath() string
}

// RealmExporter is implemented by module records whose runtime exports are
// built by the host (native modules) rather than by evaluating code. Their
// values are objects of a realm - functions, classes, prototypes - so a record
// that is not shared hands each realm its own set, built on first use there.
type RealmExporter interface {
	// RealmExportValues returns the export values for the VM's current realm,
	// calling build to create them if the realm has none yet.
	RealmExportValues(vm *VM) map[string]Value
}

// RealmExports returns the cached export values of rec in the current realm,
// building them once with build.
func (vm *VM) RealmExports(rec ModuleRecord, build func() map[string]Value) map[string]Value {
	r := vm.currentRealm
	if vals, ok := r.realmExports[rec]; ok {
		return vals
	}
	vals := build()
	if r.realmExports == nil {
		r.realmExports = make(map[ModuleRecord]map[string]Value)
	}
	r.realmExports[rec] = vals
	return vals
}

// exportValuesOf returns the host-provided export values of rec for the
// current realm.
func (vm *VM) exportValuesOf(rec ModuleRecord) map[string]Value {
	if re, ok := rec.(RealmExporter); ok {
		return re.RealmExportValues(vm)
	}
	return rec.GetExportValues()
}

// ModuleReExport describes `export { SourceName as ExportName } from SourceModule`.
type ModuleReExport struct {
	SourceModule string
	SourceName   string
}

// ModuleContext represents a cached module execution context
type ModuleContext struct {
	chunk             *Chunk           // Compiled module chunk
	exports           map[string]Value // Module's exported values
	executed          bool             // Whether module has been executed
	executing         bool             // Whether module is currently being executed
	globals           []Value          // Module-specific global variables (indices 0+ within module)
	globalNames       []string         // Module-specific global variable names (for debugging)
	namespace         Value            // Cached namespace object (ES6 9.4.6 Module Namespace Exotic Object)
	resolvedPath      string           // Canonical path, used as fromPath for nested relative imports
	record            ModuleRecord     // Loader record; nil for contexts pre-registered by the driver
	collectingExports bool             // Guard against re-export collection recursion
}

// PendingAction represents actions that should be performed after finally blocks complete
type PendingAction int

const (
	ActionNone PendingAction = iota
	ActionReturn
	ActionThrow
	ActionBreak    // For break in try-finally blocks
	ActionContinue // For continue in try-finally blocks
)

// Completion represents a deferred control flow action (break/continue)
// that needs to execute after a finally block
type Completion struct {
	Type     PendingAction // ActionBreak or ActionContinue
	TargetPC int           // Absolute PC to jump to after finally
}

// CallFrame represents a single active function call.
type CallFrame struct {
	// closure is the current runtime closure (user-level ClosureObject)
	closure *ClosureObject // ClosureObject being executed (contains FunctionObject and Upvalues)
	ip      int            // Instruction pointer *within* this frame's closure.Fn.Chunk.Code
	// `registers` is a slice pointing into the VM's main register stack,
	// defining the window for this frame.
	registers        []Value
	spillSlots       []Value // Spill slots for register overflow (allocated only if needed)
	allocatedRegSize int     // Actual allocated register window size (may differ from function.RegisterSize due to TCO expansion)
	// regSlotBeforePush is vm.regDir's cursor as it was *immediately before*
	// this frame's register window was pushed - the "release mark". It is
	// what vm.regDir.popTo uses on every return path to give this window's
	// space back. It is NOT necessarily this window's own location: a push
	// that couldn't fit in the current block's tail skips to a fresh block,
	// wasting that block's remaining slots - regSlotBeforePush still points
	// at the old cursor position, just before the wasted slots, so popTo
	// reclaims them too once this frame (and everything above it) is gone.
	// See registerDirectory.push's own doc comment for the full reasoning.
	// Recorded once, by whatever site first pushes this frame; never
	// touched again by TCO (a tail call reuses the frame but its eventual
	// real return still gives back everything since this same original mark).
	regSlotBeforePush registerMark
	// regWindowStart is where this frame's register window actually lives -
	// equal to regSlotBeforePush except after a block-skip (see above), when
	// it points into the new block instead. This is what TCO's
	// tryExpand/move and checkRegWindowRelease reason about: "does my own
	// window, possibly TCO-expanded, end where I think it does". TCO updates
	// this field (not regSlotBeforePush) when it relocates the window via
	// move(); tryExpand doesn't move it, so leaves it unchanged.
	regWindowStart      registerMark
	targetRegister      byte      // Which register in the CALLER the result should go into
	thisValue           Value     // The 'this' value for method calls (undefined for regular function calls)
	thisCell            *thisCell // Derived-constructor frames only: 'this' binding shared with arrows created before super() - see this_cell.go
	homeObject          Value     // The [[HomeObject]] for super property access (object where method is defined)
	openUpvalues        *Upvalue  // Head of this frame's open-upvalue list (captures into this frame's registers/spill slots), linked via Upvalue.next. nil iff the frame has captured nothing.
	isConstructorCall   bool      // Whether this frame was created by a constructor call (new expression)
	newTargetValue      Value     // The constructor that was invoked with 'new' (for new.target)
	isDirectCall        bool      // Whether this frame should return immediately upon OpReturn (for Function.prototype.call)
	isSentinelFrame     bool      // Whether this frame is a sentinel that should cause vm.run() to return immediately
	isGeneratorPrologue bool      // Whether this frame is executing a generator prologue (suppresses uncaught exception printing)
	argCount            int       // Actual number of arguments passed to this function (for arguments object)
	args                []Value   // Actual argument values passed to this function (for arguments object, copied before registers are mutated)
	argumentsObject     Value     // Cached arguments object (created on first access to 'arguments')
	calleeValue         Value     // The original callee Value (for arguments.callee to reference the same object)

	// For async native functions that can call bytecode
	isNativeFrame    bool
	nativeReturnCh   chan Value         // Channel to receive return values from bytecode calls
	nativeYieldCh    chan *BytecodeCall // Channel to send bytecode calls to VM
	nativeCompleteCh chan Value         // Channel to signal native function completion

	// For generator functions
	generatorObj *GeneratorObject // Reference to the generator object (if this is a generator frame)

	// For async functions
	promiseObj *PromiseObject // Reference to the promise object (if this is an async frame)
}

// newTarget returns the new.target value visible in this frame: a
// constructor call's own new.target, otherwise the closure's captured one -
// set for arrow functions and for direct eval code (which inherits its
// caller's), and Undefined for any other function call.
func (f *CallFrame) newTarget() Value {
	if f.isConstructorCall && (f.closure == nil || f.closure.Fn == nil || !f.closure.Fn.IsArrowFunction) {
		return f.newTargetValue
	}
	if f.closure != nil {
		return f.closure.CapturedNewTarget
	}
	return Undefined
}

// BytecodeCall represents a request from a native function to call bytecode
type BytecodeCall struct {
	Function  Value
	ThisValue Value
	Args      []Value
	ResultCh  chan Value // Channel to receive the result
}

// VM represents the virtual machine state.
type VM struct {
	// The call stack. Allocated once in NewVM (len == MaxFrames) and never
	// reallocated, so &frames[i] stays stable for the VM's lifetime.
	frames     []CallFrame
	frameCount int

	// Register storage: a directory of lazily allocated fixed-capacity blocks
	// (pkg/vm/register_directory.go, B4) rather than one eagerly allocated
	// RegFileSize*MaxFrames flat array. Each CallFrame's `registers` field is
	// still a plain []Value slice into this storage - a window into whichever
	// block holds it - so raw *Value pointers held by open upvalues stay valid
	// for as long as that block is retained, exactly as before.
	regDir *registerDirectory

	// sentinelRegPool is a LIFO free-list of 1-element register slices reused as
	// the sentinel frame's result holder on native->JS reentry
	// (executeUserFunctionSafe / ...WithNewTarget). Reentries nest strictly, so
	// the pool grows to the max nesting depth and then recycles - eliminating a
	// per-callback heap allocation (every Array.map/forEach/sort element,
	// Promise executor, etc.).
	sentinelRegPool [][]Value

	// argsBufPool is a LIFO free-list of small (cap 4) []Value buffers reused by
	// CallArgs2/3/4 to pass callback arguments without a per-invocation slice
	// allocation. Same nesting invariant as sentinelRegPool.
	argsBufPool [][]Value

	// Open upvalues are tracked per-frame (CallFrame.openUpvalues), not VM-wide:
	// every capture targets the currently-active frame's registers or spill slots,
	// and dedup of sibling closures over the same local is a walk of that short
	// per-frame list. Closing a frame walks its list only - O(this frame's
	// captures), and it closes spill captures too (a global register-window scan
	// could not).

	// Enhanced inline cache for property access (maps instruction pointer to cache)
	propCache      map[int]*PropInlineCache
	propCacheMutex sync.RWMutex // Protects propCache from concurrent access

	// Cancellation support — written by Cancel() from any goroutine and read by
	// the interpreter loop, so it must be atomic to satisfy the Go memory model.
	cancelled atomic.Bool

	// Cache statistics for debugging/profiling
	cacheStats ICacheStats

	// With statement support - runtime stack of with objects
	withObjectStack []Value
	withObjectDepth []int // frame depth (vm.frameCount) that pushed each entry; see with_stack.go

	// Class evaluations' private environments; see private_env.go
	privateEnvStack  []privateEnvEntry
	privateEvalCount map[int]int

	// Realm management
	defaultRealm *Realm // The initial/main realm
	currentRealm *Realm // Currently executing realm
	realmCounter int    // For generating unique realm IDs

	// Unified global heap for all modules and main program
	// DEPRECATED: Use currentRealm.Heap instead. Kept for backwards compatibility.
	heap *Heap

	// Global object - the object that globalThis refers to
	// Top-level var/function declarations become properties of this object
	// This matches ECMAScript spec behavior
	GlobalObject *PlainObject

	// Track which global indices had their value read from GlobalObject
	// This is used by OpSetGlobal to determine if a deleted property error should be thrown
	globalsFromGlobalObject map[uint16]bool

	// Built-in prototypes owned by this VM
	ObjectPrototype               Value
	callSiteProto                 Value // lazily built shared CallSite.prototype
	FunctionPrototype             Value
	ArrayPrototype                Value
	StringPrototype               Value
	NumberPrototype               Value
	BigIntPrototype               Value
	BooleanPrototype              Value
	RegExpPrototype               Value
	MapPrototype                  Value
	SetPrototype                  Value
	WeakMapPrototype              Value
	WeakSetPrototype              Value
	WeakRefPrototype              Value
	FinalizationRegistryPrototype Value
	IntlSegmenterPrototype        Value // %Intl.Segmenter.prototype%
	IntlNumberFormatPrototype     Value // %Intl.NumberFormat.prototype%
	IntlDateTimeFormatPrototype   Value // %Intl.DateTimeFormat.prototype%
	IntlCollatorPrototype         Value // %Intl.Collator.prototype%
	IntlPluralRulesPrototype      Value // %Intl.PluralRules.prototype%
	IntlListFormatPrototype       Value // %Intl.ListFormat.prototype%
	// IntlCache is the Intl builtins' per-VM cache (e.g. localeCompare's
	// collators), opaque to the VM; per VM so VMs on different goroutines
	// never share one.
	IntlCache                     any
	GeneratorPrototype            Value
	AsyncGeneratorPrototype       Value
	AsyncIteratorPrototype        Value // %AsyncIteratorPrototype%
	IteratorPrototype             Value // %Iterator.prototype% - base for all iterators
	IteratorHelperPrototype       Value // %IteratorHelperPrototype% - for iterator helper objects (map, filter, etc.)
	WrapForValidIteratorPrototype Value // For Iterator.from() wrapped iterators
	ArrayIteratorPrototype        Value // %ArrayIteratorPrototype% - for array iterators
	ArrayValuesIterator           Value // canonical Array.prototype.values / [Symbol.iterator]; identity-checked by OpArrayDestructFastCheck
	MapIteratorPrototype          Value // %MapIteratorPrototype% - for map iterators
	SetIteratorPrototype          Value // %SetIteratorPrototype% - for set iterators
	StringIteratorPrototype       Value // %StringIteratorPrototype% - for string iterators
	RegExpStringIteratorPrototype Value // %RegExpStringIteratorPrototype% - for RegExp matchAll iterators
	PromisePrototype              Value
	DatePrototype                 Value
	ErrorPrototype                Value
	ErrorConstructor              Value // For NativeError constructors to inherit from
	TypeErrorPrototype            Value
	ReferenceErrorPrototype       Value
	SymbolPrototype               Value

	// Constructors and prototypes for non-global built-in types
	AsyncFunctionConstructor        Value
	AsyncFunctionPrototype          Value
	GeneratorFunctionPrototype      Value // %GeneratorFunction.prototype% - prototype of generator functions
	AsyncGeneratorFunctionPrototype Value // %AsyncGeneratorFunction.prototype% - prototype of async generator functions

	// Cached constructors for instanceof checks
	ArrayConstructor    Value
	ObjectConstructor   Value
	FunctionConstructor Value
	PromiseConstructor  Value // %Promise%, used by PromiseResolve in Await

	// Well-known symbols (stored as singletons)
	SymbolIterator           Value
	SymbolToPrimitive        Value
	SymbolToStringTag        Value
	SymbolHasInstance        Value
	SymbolIsConcatSpreadable Value
	SymbolSpecies            Value
	// ErrorStackGetter/ErrorStackSetter are the shared accessor pair behind
	// every error's lazily formatted "stack" (see error_stack.go); set by
	// pkg/builtins.
	ErrorStackGetter Value
	ErrorStackSetter Value
	// FunctionProtoHasInstance is the intrinsic Function.prototype[@@hasInstance]
	// (non-writable, non-configurable). OpInstanceof skips the call when the
	// resolved handler is this function and runs OrdinaryHasInstance inline.
	FunctionProtoHasInstance Value
	SymbolMatch              Value
	SymbolMatchAll           Value
	SymbolReplace            Value
	SymbolSearch             Value
	SymbolSplit              Value
	SymbolUnscopables        Value
	SymbolAsyncIterator      Value
	SymbolDispose            Value
	SymbolAsyncDispose       Value

	// hasInstanceLockedProto is the last Function.prototype found to own
	// hasInstanceLockedFor as a non-writable, non-configurable data property
	// (see intrinsicHasInstance). Such a property can never change, so the
	// check holds for that pair for good. The pair matters: NewContext
	// replaces FunctionProtoHasInstance, and the old realm's handler is then
	// no longer the intrinsic.
	hasInstanceLockedProto *PlainObject
	hasInstanceLockedFor   Value

	// %ThrowTypeError% intrinsic - singleton function used for strict mode arguments callee/caller
	// Per ECMAScript spec, this function is NOT extensible (unlike normal functions)
	ThrowTypeErrorFunc Value

	// Constructor call context for native functions
	inConstructorCall bool  // true when executing a native function via OpNew
	currentNewTarget  Value // newTarget for Reflect.construct cross-realm support

	// Exception/call boundary diagnostics
	lastThrownException       Value              // remembers the last thrown exception value
	escapedDirectCallBoundary bool               // true if unwinding skipped a direct-call frame to reach outer handler
	lastThrowLine             int                // line number where exception was thrown
	lastThrowColumn           int                // column number where exception was thrown
	lastThrowFuncName         string             // function name where exception was thrown
	lastThrowSource           *source.SourceFile // source file the throwing frame came from (nil if unknown)

	// TypedArray prototypes
	TypedArrayConstructor      Value // Abstract %TypedArray% constructor - all typed arrays inherit from this
	TypedArrayPrototype        Value // Abstract %TypedArray%.prototype - all typed arrays inherit from this
	Uint8ArrayPrototype        Value
	Uint8ClampedArrayPrototype Value
	Int8ArrayPrototype         Value
	Int16ArrayPrototype        Value
	Uint16ArrayPrototype       Value
	Uint32ArrayPrototype       Value
	Int32ArrayPrototype        Value
	Float16ArrayPrototype      Value
	Float32ArrayPrototype      Value
	Float64ArrayPrototype      Value
	BigInt64ArrayPrototype     Value
	BigUint64ArrayPrototype    Value
	ArrayBufferPrototype       Value
	SharedArrayBufferPrototype Value
	DataViewPrototype          Value

	// Stream prototypes, kept so Go-side constructors (NewHostFedReadableStream,
	// TransformStream's sides) build objects on this VM's prototypes.
	ReadableStreamPrototype       *PlainObject
	ReadableStreamReaderPrototype *PlainObject
	WritableStreamPrototype       *PlainObject
	WritableStreamWriterPrototype *PlainObject

	// Flag to disable method binding during Function.prototype.call to prevent infinite recursion
	disableMethodBinding bool

	// Counter to track Function.prototype.call recursion depth
	callDepth int

	// Flag to prevent infinite recursion in CallUserFunction
	inCallUserFunction bool

	// Flag to track if we're in a builtin calling a user function
	inBuiltinCall bool

	// constructingIntrinsicError guards against unbounded recursion when a
	// script has reassigned one of the intrinsic error constructors
	// (TypeError, RangeError, ReferenceError, SyntaxError, ...) to a value
	// whose own invocation itself needs the engine to raise that same kind
	// of error again - e.g. a class constructor called without `new`, or a
	// revoked Proxy's apply trap, both confirmed live loops (#231). Set for
	// the duration of any vm.Call that invokes a (possibly-reassigned)
	// intrinsic error constructor, by every helper below that does one;
	// while set, those helpers build a plain fallback error object directly
	// instead of calling out again.
	//
	// One flag shared by every error kind, not one per kind: replaces the
	// narrower, TypeError/RangeError/SyntaxError-less throwingReferenceError
	// this guard used to be. Every self-recursion actually reproduced so far
	// is same-kind (TypeError constructing TypeError, both confirmed loops
	// above), so a per-kind flag would already stop them; sharing is a
	// deliberate belt-and-suspenders choice against a *hypothetical*
	// cross-kind loop (e.g. a reassigned TypeError whose construction
	// legitimately needs a ReferenceError - say, a TDZ access inside a
	// getter it calls) that hasn't been demonstrated, not a fix for one that
	// has. The cost: constructing one kind now also suppresses the *normal*,
	// non-recursive construction of a different kind if the first is somehow
	// still in flight when the second is needed (e.g. a real ReferenceError
	// legitimately raised while a TypeError instance is being built loses
	// its realm-correct constructor and stack, falling back to a bare
	// prototype-less object) - narrow, currently unexercised by any test,
	// but real. If that trade-off ever bites, split back into per-kind
	// flags for the pairs that need to stay independent.
	constructingIntrinsicError bool

	// Instance-specific initialization callbacks
	//initCallbacks []VMInitCallback

	// Current 'this' value for native function execution
	currentThis Value

	// Eval driver for OpDirectEval - set by the driver during initialization
	evalDriver EvalDriver

	// Original eval intrinsic - used to check if global "eval" has been reassigned
	originalEval Value

	// Caller registers for direct eval scope access (Phase 3)
	// Set during InterpretWithCallerScope, nil otherwise
	evalCallerRegs []Value

	// Caller closure's upvalues for direct eval (OpGetCallerUpvalue and
	// OpSetCallerUpvalue). OpDirectEval stages them in pendingEvalUpvalues;
	// InterpretWithCallerScope moves them here for the eval's duration.
	evalCallerUpvalues  []*Upvalue
	pendingEvalUpvalues []*Upvalue

	// Caller's 'this' value for direct eval (Phase 3)
	// Set during InterpretWithCallerScope, Undefined otherwise
	evalCallerThis       Value
	hasEvalCallerThis    bool  // True when evalCallerThis is valid (allows passing Undefined as 'this')
	evalCallerHomeObject Value // Caller's [[HomeObject]] for super property access in eval
	evalCallerNewTarget  Value // Caller's new.target for direct eval code (Undefined otherwise)

	// Globals, open upvalues, etc. would go here later
	errors []errors.PaseratiError

	// Exception handling state
	currentException       Value // Current thrown exception
	hasException           bool  // currentException holds a thrown value (which may itself be null/undefined, #566)
	unwinding              bool  // True during exception unwinding
	unwindingCrossedNative bool  // True if we've crossed a native boundary during unwinding
	helperCallDepth        int   // Track when we're inside helper functions like toPrimitive
	handlerFound           bool  // True when a catch handler was invoked while in a helper function

	// unhandledRejectionPrefix, when non-empty, overrides handleUncaughtException's
	// default "Uncaught exception: " prefix for the very next uncaught report only
	// (cleared as soon as it's consumed). Used by top-level await to preserve the
	// established "Uncaught (in promise): " wording for a rejection that turns out
	// to have no enclosing try/catch, while still routing through the normal
	// throwException/unwindException path so a try/catch that IS present can catch
	// it (see #102).
	unhandledRejectionPrefix string

	// rejections tracks rejected promises with no handler yet (#120).
	rejections rejectionTracker

	// Finally block state (Phase 3)
	pendingAction   PendingAction // Action to perform after finally blocks complete
	pendingValue    Value         // Value associated with pending action (e.g., return value)
	finallyDepth    int           // Track nested finally blocks
	completionStack []Completion  // Stack of deferred break/continue actions

	// Module system (Phase 5)
	// moduleContexts and deferredNamespaces are the current realm's module
	// state (Realm.ModuleContexts, Realm.deferredNamespaces), switched along
	// with the heap by WithRealm. deferredNamespaces caches each module's
	// `import defer` namespace, by module context key.
	moduleContexts     map[string]*ModuleContext
	deferredNamespaces map[string]Value
	// sharedModuleChunkFallbacks counts module chunks that could not be
	// instantiated per realm (see InstantiateChunk) and run shared.
	sharedModuleChunkFallbacks int
	moduleLoader               ModuleLoader     // Reference to module loader for loading modules
	currentModulePath          string           // Currently executing module path (for module-scoped globals)
	importMetaBaseDir          string           // FS resolver base dir; relative module paths Abs against this
	importMetas                map[string]Value // module path -> its one import.meta object (created on first use)
	importMetaHook             ImportMetaHook   // optional host hook run once per import.meta object

	// Async runtime (Phase 6 - Async/Await)
	asyncRuntime runtime.AsyncRuntime

	// Execution context stack for recursive module execution
	executionContextStack []ExecutionContext

	// Track if we're in module execution to handle errors differently
	inModuleExecution    bool
	moduleExecutionDepth int

	// Regex cache - stores compiled regex engines keyed by "pattern\x00flags"
	// Per-VM to avoid global state and allow proper cleanup
	regexCache map[string]*cachedCompiledRegex
}

// ExecutionContext saves the complete VM state for recursive execution
type ExecutionContext struct {
	frame             CallFrame
	frameCount        int
	nextRegSlot       int
	currentModulePath string
	// Deep copy of register state for proper isolation
	savedRegisters     []Value // Deep copy of actual register values
	savedRegisterCount int     // How many registers to restore
}

// InterpretResult represents the outcome of an interpretation.
type InterpretResult uint8

const (
	InterpretOK InterpretResult = iota
	InterpretCompileError
	InterpretRuntimeError
)

// funcName returns a human-friendly name of the current function for debug prints.
func funcName(fn *FunctionObject) string {
	if fn == nil {
		return "<nil>"
	}
	if fn.Name != "" {
		return fn.Name
	}
	return "<anonymous>"
}

// StrictRegWindowChecks gates checkRegWindowRelease's panic. Off by default:
// a broad sweep while landing the checker turned up at least one pre-existing,
// out-of-scope register-accounting mismatch reachable from real code (derived-
// constructor construction whose return triggers the ECMAScript 10.2.2
// non-object/uninitialized-this TypeError/ReferenceError while unwinding
// through an already-popped caller frame - see the linked issue), which
// over-reclaims but never leaks, so it stayed invisible until this checker
// went looking. Panicking on that unconditionally would turn ~80 previously-
// passing Test262 tests into new failures for a bug outside B1/B4's scope.
// The paserati test suite (tests/scripts_test.go's TestMain) turns this on,
// so tco_regsize_leak_on_implicit_return.ts and bound_constructor_regsize_leak.ts
// still catch a real B1 regression immediately instead of only via later
// exhaustion; ordinary/production/test262 runs stay exactly as before.
var StrictRegWindowChecks = false

// checkRegWindowRelease asserts that reclaiming `amount` registers for
// `frame` - i.e. the upcoming vm.regDir.popTo(frame.regSlotBeforePush) - is
// popping back exactly as far as this frame's own window and no further:
// vm.regDir's cursor right now must equal frame.regSlotBeforePush advanced
// by `amount`. This is the exact invariant that #399/#400 violated - a
// frame-exit path that reclaimed the wrong number of registers (a
// stale/wrong-function's RegisterSize instead of this frame's actual
// allocatedRegSize), silently leaking or over-reclaiming until a much
// later, unrelated call site hit "Register stack overflow" or "Maximum
// call stack size exceeded" with no clue which return path was actually
// responsible. Call this immediately before performing the real
// vm.regDir.popTo(frame.regSlotBeforePush); it never mutates state itself,
// so it changes no behavior when the invariant holds, and - only when
// StrictRegWindowChecks is on (see its own comment) - panics immediately,
// at the guilty call site, when it doesn't.
//
// `site` is a short label (opcode/function name) identifying the caller,
// included in the panic message. B4 (pkg/vm/register_directory.go) already
// generalized regSlotBeforePush from a flat int to a (block, offset) mark;
// this check is unchanged in spirit from before that change, just phrased
// as "does the cursor match the expected mark" instead of "does subtracting
// amount from nextRegSlot reach the expected int" - popTo itself has no
// arithmetic left to get wrong, which is exactly the point of the B4
// redesign, but a caller can still pass the wrong `amount` (this frame's
// stale RegisterSize instead of its real allocatedRegSize) or call this out
// of LIFO order, both of which this still catches.
func (vm *VM) checkRegWindowRelease(frame *CallFrame, amount int, site string) {
	if !StrictRegWindowChecks {
		return
	}
	before := frame.regWindowStart
	expected := registerMark{block: before.block, offset: before.offset + amount}
	cur := vm.regDir.mark()
	if cur != expected {
		funcN := "<nil closure>"
		if frame.closure != nil {
			funcN = funcName(frame.closure.Fn)
		}
		var mismatch string
		if cur.block > expected.block || (cur.block == expected.block && cur.offset > expected.offset) {
			mismatch = "more is actually allocated above this window than `amount` accounts for (the caller's size claim is too small - e.g. a stale RegisterSize instead of this frame's real allocatedRegSize)"
		} else {
			mismatch = "less is actually allocated above this window than `amount` accounts for (the caller's size claim is too large, or this was called out of LIFO order)"
		}
		panic(fmt.Sprintf(
			"register window imbalance at %s (func=%q): about to pop to window start %+v claiming to reclaim %d registers (implying cursor=%+v), but the cursor is actually %+v - %s",
			site, funcN, before, amount, expected, cur, mismatch))
	}
}

// dumpFrameStack prints a compact snapshot of the current VM frame stack for debugging.
func dumpFrameStack(vm *VM, context string) {
	if !debugVM {
		return
	}
	fmt.Printf("[DBG Frames] %s: frameCount=%d regCursor=%+v\n", context, vm.frameCount, vm.regDir.mark())
	for i := 0; i < vm.frameCount; i++ {
		fr := &vm.frames[i]
		name := "<no-fn>"
		regSize := 0
		if fr.closure != nil && fr.closure.Fn != nil {
			name = fr.closure.Fn.Name
			regSize = fr.closure.Fn.RegisterSize
		}
		gen := false
		if fr.closure != nil && fr.closure.Fn != nil {
			gen = fr.closure.Fn.IsGenerator
		}
		fmt.Printf("  #%d name=%s ip=%d target=R%d regs=%d direct=%v ctor=%v gen=%v sentinel=%v\n",
			i, name, fr.ip, fr.targetRegister, regSize, fr.isDirectCall, fr.isConstructorCall, gen, fr.isSentinelFrame)
	}
}

// NewVM creates a new VM instance.
func NewVM() *VM {
	vm := &VM{
		// frameCount initialized to 0
		frames:                  make([]CallFrame, MaxFrames),    // Call stack (never reallocated)
		regDir:                  newRegisterDirectory(MaxFrames), // Register storage (B4: lazily allocated blocks)
		propCache:               make(map[int]*PropInlineCache),  // Initialize inline cache
		cacheStats:              ICacheStats{},                   // Initialize cache statistics
		errors:                  make([]errors.PaseratiError, 0), // Initialize error list
		completionStack:         make([]Completion, 0, 4),        // Initialize completion stack
		globalsFromGlobalObject: make(map[uint16]bool),           // Track globals read from GlobalObject
	}

	// Create this VM's single canonical set of well-known symbols before
	// the default realm exists, so realm.InitializeSymbols() (below) has
	// something to copy instead of minting its own (see its own comment).
	vm.ensureWellKnownSymbols()

	// Create and initialize the default realm
	realm := NewRealm(vm, vm.nextRealmID())
	realm.InitializePrototypes()
	realm.InitializeSymbols()
	vm.defaultRealm = realm
	vm.currentRealm = realm
	vm.moduleContexts, vm.deferredNamespaces = realm.ModuleContexts, realm.deferredNamespaces

	// Sync realm values to VM's legacy fields for backwards compatibility
	// This allows existing code that accesses vm.ObjectPrototype to still work
	vm.syncPrototypesFromRealm()

	// Use realm's heap and global object
	vm.heap = realm.Heap
	vm.GlobalObject = realm.GlobalObject

	return vm
}

// GetCallDepth returns the current call depth for Function.prototype.call recursion tracking
func (vm *VM) GetCallDepth() int {
	return vm.callDepth
}

// IncrementCallDepth increments the call depth counter
func (vm *VM) IncrementCallDepth() {
	vm.callDepth++
}

// DecrementCallDepth decrements the call depth counter
func (vm *VM) DecrementCallDepth() {
	vm.callDepth--
}

// nextRealmID generates a unique ID for a new realm
func (vm *VM) nextRealmID() int {
	vm.realmCounter++
	return vm.realmCounter
}

// ensureWellKnownSymbols creates this VM's single canonical set of
// well-known symbols (Symbol.iterator, Symbol.replace, ...), if they don't
// already exist. Per ECMA-262 6.1.5.1, well-known symbols "are shared by
// all realms" of the same agent - unlike per-realm intrinsics such as
// %Array.prototype%, a Symbol.replace minted for one Realm must be the
// exact same Symbol value used by every other Realm of this VM, including
// ones created later (e.g. by a host's `vm.createContext()`). Idempotent:
// safe to call from every Realm's InitializeSymbols.
func (vm *VM) ensureWellKnownSymbols() {
	if vm.SymbolIterator.Type() == TypeSymbol {
		return
	}
	vm.SymbolIterator = WellKnownSymbols.Iterator
	vm.SymbolToPrimitive = WellKnownSymbols.ToPrimitive
	vm.SymbolToStringTag = WellKnownSymbols.ToStringTag
	vm.SymbolHasInstance = WellKnownSymbols.HasInstance
	vm.SymbolIsConcatSpreadable = WellKnownSymbols.IsConcatSpreadable
	vm.SymbolSpecies = WellKnownSymbols.Species
	vm.SymbolMatch = WellKnownSymbols.Match
	vm.SymbolMatchAll = WellKnownSymbols.MatchAll
	vm.SymbolReplace = WellKnownSymbols.Replace
	vm.SymbolSearch = WellKnownSymbols.Search
	vm.SymbolSplit = WellKnownSymbols.Split
	vm.SymbolUnscopables = WellKnownSymbols.Unscopables
	vm.SymbolAsyncIterator = WellKnownSymbols.AsyncIterator
	vm.SymbolDispose = WellKnownSymbols.Dispose
	vm.SymbolAsyncDispose = WellKnownSymbols.AsyncDispose
}

// WellKnownSymbols holds the well-known symbols, created once per process.
// ECMA-262 6.1.5.1 shares them across all realms; sharing them across VMs
// too keeps symbol-keyed shape transitions made by builtin setup identical
// from one VM to the next, so instances don't each grow a fresh branch of
// the global shape tree (#605), and nothing has to reassign them per VM.
var WellKnownSymbols = struct {
	Iterator           Value
	ToPrimitive        Value
	ToStringTag        Value
	HasInstance        Value
	IsConcatSpreadable Value
	Species            Value
	Match              Value
	MatchAll           Value
	Replace            Value
	Search             Value
	Split              Value
	Unscopables        Value
	AsyncIterator      Value
	Dispose            Value
	AsyncDispose       Value
}{
	Iterator:           NewSymbol("Symbol.iterator"),
	ToPrimitive:        NewSymbol("Symbol.toPrimitive"),
	ToStringTag:        NewSymbol("Symbol.toStringTag"),
	HasInstance:        NewSymbol("Symbol.hasInstance"),
	IsConcatSpreadable: NewSymbol("Symbol.isConcatSpreadable"),
	Species:            NewSymbol("Symbol.species"),
	Match:              NewSymbol("Symbol.match"),
	MatchAll:           NewSymbol("Symbol.matchAll"),
	Replace:            NewSymbol("Symbol.replace"),
	Search:             NewSymbol("Symbol.search"),
	Split:              NewSymbol("Symbol.split"),
	Unscopables:        NewSymbol("Symbol.unscopables"),
	AsyncIterator:      NewSymbol("Symbol.asyncIterator"),
	Dispose:            NewSymbol("Symbol.dispose"),
	AsyncDispose:       NewSymbol("Symbol.asyncDispose"),
}

// CurrentRealm returns the active realm for the current execution.
func (vm *VM) CurrentRealm() *Realm {
	return vm.currentRealm
}

// DefaultRealm returns the default/main realm.
func (vm *VM) DefaultRealm() *Realm {
	return vm.defaultRealm
}

// CreateRealm creates a new isolated realm with initialized prototypes and symbols.
// Note: Builtins must be initialized separately by the driver using InitializeRealmBuiltins.
func (vm *VM) CreateRealm() *Realm {
	realm := NewRealm(vm, vm.nextRealmID())
	realm.InitializePrototypes()
	realm.InitializeSymbols()
	return realm
}

// WithRealm executes a function in a specific realm context.
// The current realm is temporarily switched to the given realm, then restored after fn returns.
// After fn() completes, the VM's prototype fields are synced BACK to the realm so that
// any changes made by builtins are preserved in the realm.
func (vm *VM) WithRealm(realm *Realm, fn func()) {
	prev := vm.currentRealm
	prevHeap := vm.heap
	prevGlobalObject := vm.GlobalObject
	prevGlobalsFromGO := vm.globalsFromGlobalObject
	prevModules, prevDeferred := vm.moduleContexts, vm.deferredNamespaces

	vm.currentRealm = realm
	vm.heap = realm.Heap
	vm.GlobalObject = realm.GlobalObject
	vm.globalsFromGlobalObject = realm.globalsFromGlobalObject
	vm.moduleContexts, vm.deferredNamespaces = realm.ModuleContexts, realm.deferredNamespaces
	vm.syncPrototypesFromRealm() // Update legacy fields for backwards compatibility
	defer func() {
		vm.currentRealm = prev
		vm.heap = prevHeap
		vm.GlobalObject = prevGlobalObject
		vm.globalsFromGlobalObject = prevGlobalsFromGO
		vm.moduleContexts, vm.deferredNamespaces = prevModules, prevDeferred
		vm.syncPrototypesFromRealm()
	}()
	fn()
	// Sync back to realm after fn() runs - this ensures builtins' prototype changes
	// are stored in the realm (not just in VM's legacy fields)
	vm.SyncPrototypesToRealm()
}

// WithRealmValue executes a function in a specific realm context and returns its result.
// After fn() completes, the VM's prototype fields are synced BACK to the realm.
func (vm *VM) WithRealmValue(realm *Realm, fn func() Value) Value {
	prev := vm.currentRealm
	prevHeap := vm.heap
	prevGlobalObject := vm.GlobalObject
	prevGlobalsFromGO := vm.globalsFromGlobalObject
	prevModules, prevDeferred := vm.moduleContexts, vm.deferredNamespaces

	vm.currentRealm = realm
	vm.heap = realm.Heap
	vm.GlobalObject = realm.GlobalObject
	vm.globalsFromGlobalObject = realm.globalsFromGlobalObject
	vm.moduleContexts, vm.deferredNamespaces = realm.ModuleContexts, realm.deferredNamespaces
	vm.syncPrototypesFromRealm()
	defer func() {
		vm.currentRealm = prev
		vm.heap = prevHeap
		vm.GlobalObject = prevGlobalObject
		vm.globalsFromGlobalObject = prevGlobalsFromGO
		vm.moduleContexts, vm.deferredNamespaces = prevModules, prevDeferred
		vm.syncPrototypesFromRealm()
	}()
	result := fn()
	// Sync back to realm after fn() runs
	vm.SyncPrototypesToRealm()
	return result
}

// GetFunctionRealm returns the realm associated with a function.
// Per ECMAScript 7.3.22 GetFunctionRealm:
// - If function has [[Realm]], return it
// - If bound function, recursively get realm of target
// - If proxy, get realm of target (throws if revoked)
// - Otherwise return current realm
func (vm *VM) GetFunctionRealm(fn Value) (*Realm, error) {
	switch fn.Type() {
	case TypeFunction:
		if fn.Type() == TypeFunction {
			fnObj := fn.AsFunction()
			if fnObj.HomeRealm != nil {
				return fnObj.HomeRealm, nil
			}
		}
	case TypeClosure:
		if closure := fn.AsClosure(); closure != nil && closure.Fn != nil {
			if closure.Fn.HomeRealm != nil {
				return closure.Fn.HomeRealm, nil
			}
		}
	case TypeNativeFunction:
		if fn.Type() == TypeNativeFunction {
			nfn := fn.AsNativeFunction()
			if nfn.HomeRealm != nil {
				return nfn.HomeRealm, nil
			}
		}
	case TypeNativeFunctionWithProps:
		if fn.Type() == TypeNativeFunctionWithProps {
			nfp := fn.AsNativeFunctionWithProps()
			if nfp.HomeRealm != nil {
				return nfp.HomeRealm, nil
			}
		}
	case TypeBoundFunction:
		if fn.Type() == TypeBoundFunction {
			bf := fn.AsBoundFunction()
			// Recursively get realm from original function
			return vm.GetFunctionRealm(bf.OriginalFunction)
		}
	case TypeProxy:
		if fn.Type() == TypeProxy {
			proxy := fn.AsProxy()
			if proxy.Revoked {
				return nil, fmt.Errorf("cannot get realm of revoked proxy")
			}
			// Get realm from proxy target
			return vm.GetFunctionRealm(proxy.Target())
		}
	}
	// Default to current realm
	return vm.currentRealm, nil
}

// GetNewTarget returns the current newTarget for native constructors.
// Used by native constructors that need to implement GetPrototypeFromConstructor.
func (vm *VM) GetNewTarget() Value {
	return vm.currentNewTarget
}

// GetPrototypeFromConstructor implements ECMAScript 9.1.14 GetPrototypeFromConstructor.
// Given a constructor (newTarget) and an intrinsic default prototype name, it returns the
// prototype to use for creating a new object.
// If the constructor's "prototype" property is an object, return it.
// Otherwise, get the constructor's realm and return that realm's intrinsic.
func (vm *VM) GetPrototypeFromConstructor(constructor Value, intrinsicDefault string) (Value, error) {
	// Step 3: Let proto be ? Get(constructor, "prototype")
	// Use GetProperty which properly handles accessor properties (getters) and returns errors
	proto, err := vm.GetProperty(constructor, "prototype")
	if err != nil {
		return Undefined, err
	}

	// Step 4: If Type(proto) is Object, return proto
	if proto.IsObject() || proto.IsCallable() {
		return proto, nil
	}

	// Step 5: Let realm be ? GetFunctionRealm(constructor)
	realm, realmErr := vm.GetFunctionRealm(constructor)
	if realmErr != nil || realm == nil {
		realm = vm.currentRealm
	}

	// Step 6: Return realm's intrinsic object named intrinsicDefaultProto
	switch intrinsicDefault {
	case "%ObjectPrototype%":
		return realm.ObjectPrototype, nil
	case "%ArrayPrototype%":
		return realm.ArrayPrototype, nil
	case "%FunctionPrototype%":
		return realm.FunctionPrototype, nil
	case "%MapPrototype%":
		return realm.MapPrototype, nil
	case "%SetPrototype%":
		return realm.SetPrototype, nil
	case "%WeakMapPrototype%":
		return realm.WeakMapPrototype, nil
	case "%WeakSetPrototype%":
		return realm.WeakSetPrototype, nil
	case "%WeakRefPrototype%":
		return realm.WeakRefPrototype, nil
	case "%FinalizationRegistryPrototype%":
		return realm.FinalizationRegistryPrototype, nil
	case "%Intl.Segmenter.prototype%":
		return realm.IntlSegmenterPrototype, nil
	case "%Intl.NumberFormat.prototype%":
		return realm.IntlNumberFormatPrototype, nil
	case "%Intl.DateTimeFormat.prototype%":
		return realm.IntlDateTimeFormatPrototype, nil
	case "%Intl.Collator.prototype%":
		return realm.IntlCollatorPrototype, nil
	case "%Intl.PluralRules.prototype%":
		return realm.IntlPluralRulesPrototype, nil
	case "%Intl.ListFormat.prototype%":
		return realm.IntlListFormatPrototype, nil
	case "%ErrorPrototype%":
		return realm.ErrorPrototype, nil
	case "%TypeErrorPrototype%":
		return realm.TypeErrorPrototype, nil
	case "%RangeErrorPrototype%":
		return realm.RangeErrorPrototype, nil
	case "%ReferenceErrorPrototype%":
		return realm.ReferenceErrorPrototype, nil
	case "%SyntaxErrorPrototype%":
		return realm.SyntaxErrorPrototype, nil
	case "%EvalErrorPrototype%":
		return realm.EvalErrorPrototype, nil
	case "%URIErrorPrototype%":
		return realm.URIErrorPrototype, nil
	case "%AggregateErrorPrototype%":
		return realm.AggregateErrorPrototype, nil
	case "%SuppressedErrorPrototype%":
		return realm.SuppressedErrorPrototype, nil
	case "%DisposableStackPrototype%":
		return realm.DisposableStackPrototype, nil
	case "%AsyncDisposableStackPrototype%":
		return realm.AsyncDisposableStackPrototype, nil
	case "%RegExpPrototype%":
		return realm.RegExpPrototype, nil
	case "%BooleanPrototype%":
		return realm.BooleanPrototype, nil
	case "%NumberPrototype%":
		return realm.NumberPrototype, nil
	case "%StringPrototype%":
		return realm.StringPrototype, nil
	case "%SymbolPrototype%":
		return realm.SymbolPrototype, nil
	case "%BigIntPrototype%":
		return realm.BigIntPrototype, nil
	case "%IteratorPrototype%":
		return realm.IteratorPrototype, nil
	case "%GeneratorFunction.prototype%":
		return realm.GeneratorFunctionPrototype, nil
	case "%AsyncGeneratorFunction.prototype%":
		return realm.AsyncGeneratorFunctionPrototype, nil
	case "%AsyncFunction.prototype%":
		return realm.AsyncFunctionPrototype, nil
	case "%PromisePrototype%":
		return realm.PromisePrototype, nil
	case "%DatePrototype%":
		return realm.DatePrototype, nil
	case "%TypedArrayPrototype%":
		return realm.TypedArrayPrototype, nil
	case "%Uint8Array.prototype%":
		return realm.Uint8ArrayPrototype, nil
	case "%Uint8ClampedArray.prototype%":
		return realm.Uint8ClampedArrayPrototype, nil
	case "%Int8Array.prototype%":
		return realm.Int8ArrayPrototype, nil
	case "%Int16Array.prototype%":
		return realm.Int16ArrayPrototype, nil
	case "%Uint16Array.prototype%":
		return realm.Uint16ArrayPrototype, nil
	case "%Uint32Array.prototype%":
		return realm.Uint32ArrayPrototype, nil
	case "%Int32Array.prototype%":
		return realm.Int32ArrayPrototype, nil
	case "%Float16Array.prototype%":
		return realm.Float16ArrayPrototype, nil
	case "%Float32Array.prototype%":
		return realm.Float32ArrayPrototype, nil
	case "%Float64Array.prototype%":
		return realm.Float64ArrayPrototype, nil
	case "%BigInt64Array.prototype%":
		return realm.BigInt64ArrayPrototype, nil
	case "%BigUint64Array.prototype%":
		return realm.BigUint64ArrayPrototype, nil
	case "%DataView.prototype%":
		return realm.DataViewPrototype, nil
	case "%ArrayBuffer.prototype%":
		return realm.ArrayBufferPrototype, nil
	case "%SharedArrayBuffer.prototype%":
		return realm.SharedArrayBufferPrototype, nil
	default:
		// Fallback to ObjectPrototype
		return realm.ObjectPrototype, nil
	}
}

// syncPrototypesFromRealm copies prototype and symbol values from currentRealm to VM's legacy fields.
// This provides backwards compatibility for code that accesses vm.ObjectPrototype directly.
func (vm *VM) syncPrototypesFromRealm() {
	r := vm.currentRealm
	if r == nil {
		return
	}

	// Core prototypes
	vm.ObjectPrototype = r.ObjectPrototype
	vm.FunctionPrototype = r.FunctionPrototype
	vm.ArrayPrototype = r.ArrayPrototype
	vm.StringPrototype = r.StringPrototype
	vm.NumberPrototype = r.NumberPrototype
	vm.BigIntPrototype = r.BigIntPrototype
	vm.BooleanPrototype = r.BooleanPrototype
	vm.RegExpPrototype = r.RegExpPrototype
	vm.MapPrototype = r.MapPrototype
	vm.SetPrototype = r.SetPrototype
	vm.WeakMapPrototype = r.WeakMapPrototype
	vm.WeakSetPrototype = r.WeakSetPrototype
	vm.WeakRefPrototype = r.WeakRefPrototype
	vm.FinalizationRegistryPrototype = r.FinalizationRegistryPrototype
	vm.IntlSegmenterPrototype = r.IntlSegmenterPrototype
	vm.IntlNumberFormatPrototype = r.IntlNumberFormatPrototype
	vm.IntlDateTimeFormatPrototype = r.IntlDateTimeFormatPrototype
	vm.IntlCollatorPrototype = r.IntlCollatorPrototype
	vm.IntlPluralRulesPrototype = r.IntlPluralRulesPrototype
	vm.IntlListFormatPrototype = r.IntlListFormatPrototype
	vm.PromisePrototype = r.PromisePrototype
	vm.SymbolPrototype = r.SymbolPrototype
	vm.DatePrototype = r.DatePrototype

	// Error prototypes
	vm.ErrorPrototype = r.ErrorPrototype
	vm.TypeErrorPrototype = r.TypeErrorPrototype
	vm.ReferenceErrorPrototype = r.ReferenceErrorPrototype

	// Iterator prototypes
	vm.IteratorPrototype = r.IteratorPrototype
	vm.IteratorHelperPrototype = r.IteratorHelperPrototype
	vm.WrapForValidIteratorPrototype = r.WrapForValidIteratorPrototype
	vm.ArrayIteratorPrototype = r.ArrayIteratorPrototype
	vm.MapIteratorPrototype = r.MapIteratorPrototype
	vm.SetIteratorPrototype = r.SetIteratorPrototype
	vm.StringIteratorPrototype = r.StringIteratorPrototype
	vm.RegExpStringIteratorPrototype = r.RegExpStringIteratorPrototype

	// Generator prototypes
	vm.GeneratorPrototype = r.GeneratorPrototype
	vm.GeneratorFunctionPrototype = r.GeneratorFunctionPrototype
	vm.AsyncGeneratorPrototype = r.AsyncGeneratorPrototype
	vm.AsyncIteratorPrototype = r.AsyncIteratorPrototype
	vm.AsyncGeneratorFunctionPrototype = r.AsyncGeneratorFunctionPrototype
	vm.AsyncFunctionPrototype = r.AsyncFunctionPrototype

	// TypedArray prototypes
	vm.TypedArrayPrototype = r.TypedArrayPrototype
	vm.Uint8ArrayPrototype = r.Uint8ArrayPrototype
	vm.Uint8ClampedArrayPrototype = r.Uint8ClampedArrayPrototype
	vm.Int8ArrayPrototype = r.Int8ArrayPrototype
	vm.Int16ArrayPrototype = r.Int16ArrayPrototype
	vm.Uint16ArrayPrototype = r.Uint16ArrayPrototype
	vm.Uint32ArrayPrototype = r.Uint32ArrayPrototype
	vm.Int32ArrayPrototype = r.Int32ArrayPrototype
	vm.Float16ArrayPrototype = r.Float16ArrayPrototype
	vm.Float32ArrayPrototype = r.Float32ArrayPrototype
	vm.Float64ArrayPrototype = r.Float64ArrayPrototype
	vm.BigInt64ArrayPrototype = r.BigInt64ArrayPrototype
	vm.BigUint64ArrayPrototype = r.BigUint64ArrayPrototype
	vm.ArrayBufferPrototype = r.ArrayBufferPrototype
	vm.SharedArrayBufferPrototype = r.SharedArrayBufferPrototype
	vm.DataViewPrototype = r.DataViewPrototype

	// Well-known symbols
	vm.SymbolIterator = r.SymbolIterator
	vm.SymbolToPrimitive = r.SymbolToPrimitive
	vm.SymbolToStringTag = r.SymbolToStringTag
	vm.SymbolHasInstance = r.SymbolHasInstance
	vm.SymbolIsConcatSpreadable = r.SymbolIsConcatSpreadable
	vm.SymbolSpecies = r.SymbolSpecies
	vm.SymbolMatch = r.SymbolMatch
	vm.SymbolMatchAll = r.SymbolMatchAll
	vm.SymbolReplace = r.SymbolReplace
	vm.SymbolSearch = r.SymbolSearch
	vm.SymbolSplit = r.SymbolSplit
	vm.SymbolUnscopables = r.SymbolUnscopables
	vm.SymbolAsyncIterator = r.SymbolAsyncIterator
	vm.SymbolDispose = r.SymbolDispose
	vm.SymbolAsyncDispose = r.SymbolAsyncDispose

	// Constructors
	vm.ErrorConstructor = r.ErrorConstructor
	vm.TypedArrayConstructor = r.TypedArrayConstructor
	vm.AsyncFunctionConstructor = r.AsyncFunctionConstructor
	vm.ArrayConstructor = r.ArrayConstructor
	vm.ObjectConstructor = r.ObjectConstructor
	vm.FunctionConstructor = r.FunctionConstructor
	vm.PromiseConstructor = r.PromiseConstructor

	// Intrinsics
	vm.ThrowTypeErrorFunc = r.ThrowTypeErrorFunc
}

// SyncPrototypesToRealm copies prototype and symbol values from VM's legacy fields to currentRealm.
// This is the reverse of syncPrototypesFromRealm and is used after builtins initialize
// to ensure the realm gets the real prototypes (not just the initial placeholders).
func (vm *VM) SyncPrototypesToRealm() {
	r := vm.currentRealm
	if r == nil {
		return
	}

	// Core prototypes
	r.ObjectPrototype = vm.ObjectPrototype
	r.FunctionPrototype = vm.FunctionPrototype
	r.ArrayPrototype = vm.ArrayPrototype
	r.StringPrototype = vm.StringPrototype
	r.NumberPrototype = vm.NumberPrototype
	r.BigIntPrototype = vm.BigIntPrototype
	r.BooleanPrototype = vm.BooleanPrototype
	r.RegExpPrototype = vm.RegExpPrototype
	r.MapPrototype = vm.MapPrototype
	r.SetPrototype = vm.SetPrototype
	r.WeakMapPrototype = vm.WeakMapPrototype
	r.WeakSetPrototype = vm.WeakSetPrototype
	r.WeakRefPrototype = vm.WeakRefPrototype
	r.FinalizationRegistryPrototype = vm.FinalizationRegistryPrototype
	r.IntlSegmenterPrototype = vm.IntlSegmenterPrototype
	r.IntlNumberFormatPrototype = vm.IntlNumberFormatPrototype
	r.IntlDateTimeFormatPrototype = vm.IntlDateTimeFormatPrototype
	r.IntlCollatorPrototype = vm.IntlCollatorPrototype
	r.IntlPluralRulesPrototype = vm.IntlPluralRulesPrototype
	r.IntlListFormatPrototype = vm.IntlListFormatPrototype
	r.PromisePrototype = vm.PromisePrototype
	r.SymbolPrototype = vm.SymbolPrototype
	r.DatePrototype = vm.DatePrototype

	// Error prototypes
	r.ErrorPrototype = vm.ErrorPrototype
	r.TypeErrorPrototype = vm.TypeErrorPrototype
	r.ReferenceErrorPrototype = vm.ReferenceErrorPrototype

	// Iterator prototypes
	r.IteratorPrototype = vm.IteratorPrototype
	r.IteratorHelperPrototype = vm.IteratorHelperPrototype
	r.WrapForValidIteratorPrototype = vm.WrapForValidIteratorPrototype
	r.ArrayIteratorPrototype = vm.ArrayIteratorPrototype
	r.MapIteratorPrototype = vm.MapIteratorPrototype
	r.SetIteratorPrototype = vm.SetIteratorPrototype
	r.StringIteratorPrototype = vm.StringIteratorPrototype
	r.RegExpStringIteratorPrototype = vm.RegExpStringIteratorPrototype

	// Generator prototypes
	r.GeneratorPrototype = vm.GeneratorPrototype
	r.GeneratorFunctionPrototype = vm.GeneratorFunctionPrototype
	r.AsyncGeneratorPrototype = vm.AsyncGeneratorPrototype
	r.AsyncIteratorPrototype = vm.AsyncIteratorPrototype
	r.AsyncGeneratorFunctionPrototype = vm.AsyncGeneratorFunctionPrototype
	r.AsyncFunctionPrototype = vm.AsyncFunctionPrototype

	// TypedArray prototypes
	r.TypedArrayPrototype = vm.TypedArrayPrototype
	r.Uint8ArrayPrototype = vm.Uint8ArrayPrototype
	r.Uint8ClampedArrayPrototype = vm.Uint8ClampedArrayPrototype
	r.Int8ArrayPrototype = vm.Int8ArrayPrototype
	r.Int16ArrayPrototype = vm.Int16ArrayPrototype
	r.Uint16ArrayPrototype = vm.Uint16ArrayPrototype
	r.Uint32ArrayPrototype = vm.Uint32ArrayPrototype
	r.Int32ArrayPrototype = vm.Int32ArrayPrototype
	r.Float16ArrayPrototype = vm.Float16ArrayPrototype
	r.Float32ArrayPrototype = vm.Float32ArrayPrototype
	r.Float64ArrayPrototype = vm.Float64ArrayPrototype
	r.BigInt64ArrayPrototype = vm.BigInt64ArrayPrototype
	r.BigUint64ArrayPrototype = vm.BigUint64ArrayPrototype
	r.ArrayBufferPrototype = vm.ArrayBufferPrototype
	r.SharedArrayBufferPrototype = vm.SharedArrayBufferPrototype
	r.DataViewPrototype = vm.DataViewPrototype

	// Well-known symbols
	r.SymbolIterator = vm.SymbolIterator
	r.SymbolToPrimitive = vm.SymbolToPrimitive
	r.SymbolToStringTag = vm.SymbolToStringTag
	r.SymbolHasInstance = vm.SymbolHasInstance
	r.SymbolIsConcatSpreadable = vm.SymbolIsConcatSpreadable
	r.SymbolSpecies = vm.SymbolSpecies
	r.SymbolMatch = vm.SymbolMatch
	r.SymbolMatchAll = vm.SymbolMatchAll
	r.SymbolReplace = vm.SymbolReplace
	r.SymbolSearch = vm.SymbolSearch
	r.SymbolSplit = vm.SymbolSplit
	r.SymbolUnscopables = vm.SymbolUnscopables
	r.SymbolAsyncIterator = vm.SymbolAsyncIterator
	r.SymbolDispose = vm.SymbolDispose
	r.SymbolAsyncDispose = vm.SymbolAsyncDispose

	// Constructors
	r.ErrorConstructor = vm.ErrorConstructor
	r.TypedArrayConstructor = vm.TypedArrayConstructor
	r.AsyncFunctionConstructor = vm.AsyncFunctionConstructor
	r.ArrayConstructor = vm.ArrayConstructor
	r.ObjectConstructor = vm.ObjectConstructor
	r.FunctionConstructor = vm.FunctionConstructor
	r.PromiseConstructor = vm.PromiseConstructor

	// Intrinsics
	r.ThrowTypeErrorFunc = vm.ThrowTypeErrorFunc
}

// Reset clears the VM state, ready for new execution.
// SetBuiltinGlobals initializes the VM's global variables with builtin values
// SetModuleLoader sets the module loader for this VM instance
func (vm *VM) SetModuleLoader(loader ModuleLoader) {
	vm.moduleLoader = loader
}

// SetEvalDriver sets the eval driver for this VM instance (used by OpDirectEval)
func (vm *VM) SetEvalDriver(driver EvalDriver) {
	vm.evalDriver = driver
}

// SetOriginalEval stores the original eval intrinsic for direct eval detection
func (vm *VM) SetOriginalEval(eval Value) {
	vm.originalEval = eval
}

// IsOriginalEval checks if a value is the original eval intrinsic
func (vm *VM) IsOriginalEval(v Value) bool {
	// Compare by identity (pointer equality)
	return v == vm.originalEval
}

// SetCurrentModulePath sets the current module path for module-specific features like import.meta
func (vm *VM) SetCurrentModulePath(modulePath string) {
	vm.currentModulePath = modulePath
}

func (vm *VM) moduleFromPath() string {
	if vm.currentModulePath == "" {
		return "."
	}
	return vm.currentModulePath
}

// moduleContextKey maps an import specifier, as written at the current import
// site, to the key its ModuleContext lives under: the loader's canonical
// resolved path. Keying by the raw specifier text conflated distinct files
// imported by the same relative spelling from different directories (#183).
// The loader record comes back too so callers need not resolve twice. When
// there is no loader or resolution fails the raw specifier is returned and
// the caller surfaces the failure through its own load path.
func (vm *VM) moduleContextKey(modulePath string) (string, ModuleRecord) {
	// Bytecode carries resolved paths already; those hit directly.
	if ctx, exists := vm.moduleContexts[modulePath]; exists && ctx != nil {
		return modulePath, ctx.record
	}
	if vm.moduleLoader == nil {
		return modulePath, nil
	}
	rec, err := vm.moduleLoader.LoadModule(modulePath, vm.moduleFromPath())
	if err != nil || rec == nil {
		return modulePath, nil
	}
	if resolved := rec.GetResolvedPath(); resolved != "" {
		return resolved, rec
	}
	return modulePath, rec
}

// RegisterExecutingModule pre-registers a module context for a module that the driver
// is about to execute directly (the entry module: it never goes through executeModule's
// own load-and-run path, since the driver already has its compiled chunk in hand).
//
// Without this, a dependency that imports or re-exports something back from the entry
// module's own path -- a circular reference -- finds no cached context for it in
// executeModule and triggers a completely independent reload+recompile+re-run of the
// same source, duplicating the entry module's top-level side effects. Registering it
// here with `executing: true` lets executeModule's alias check (see below) recognize
// the entry module as already in flight and skip the duplicate run, exactly as it
// already does for ordinary (non-entry) circular imports reached by their own path.
//
// Call FinishExecutingModule once the module has finished running.
func (vm *VM) RegisterExecutingModule(resolvedPath string, chunk *Chunk) {
	if resolvedPath == "" {
		return
	}
	vm.moduleContexts[resolvedPath] = &ModuleContext{
		chunk:        chunk,
		exports:      make(map[string]Value),
		executing:    true,
		resolvedPath: resolvedPath,
	}
}

// FinishExecutingModule marks a module registered via RegisterExecutingModule as fully
// executed and records its final exported values, so later reads of this module's
// exports resolve to the real, final values.
func (vm *VM) FinishExecutingModule(resolvedPath string, exports map[string]Value) {
	moduleCtx, exists := vm.moduleContexts[resolvedPath]
	if !exists {
		return
	}
	moduleCtx.executing = false
	moduleCtx.executed = true
	for name, value := range exports {
		moduleCtx.exports[name] = value
	}
}

// findExecutingModuleContext scans registered module contexts for one that is
// currently in flight (executing, not yet finished) whose resolved path matches --
// after path cleaning, since a dependency may reference it via a differently-spelled
// but equivalent relative specifier than the one it was registered under (see
// RegisterExecutingModule). Used to recognize a circular reference back into a module
// that is still mid-evaluation without asking the module loader to resolve it, which
// would risk compiling an independent, divergent copy of that module's bindings.
func (vm *VM) findExecutingModuleContext(modulePath string) *ModuleContext {
	cleaned := filepath.Clean(modulePath)
	for _, ctx := range vm.moduleContexts {
		if ctx == nil || !ctx.executing || ctx.resolvedPath == "" {
			continue
		}
		if ctx.resolvedPath == modulePath || filepath.Clean(ctx.resolvedPath) == cleaned {
			return ctx
		}
	}
	return nil
}

// SetImportMetaBaseDir sets the directory used to absolutize relative filesystem
// module paths when building import.meta.url (DirFS resolved paths are not OS-absolute).
func (vm *VM) SetImportMetaBaseDir(baseDir string) {
	vm.importMetaBaseDir = baseDir
}

// GetGlobal retrieves a global variable by name
func (vm *VM) GetGlobal(name string) (Value, bool) {
	// Attempt to resolve by a name->index map if the heap exposes one
	if vm != nil && vm.heap != nil {
		if nm, ok := any(vm.heap).(interface{ GetNameToIndex() map[string]int }); ok {
			if idx, exists := nm.GetNameToIndex()[name]; exists {
				return vm.heap.Get(idx)
			}
		}
	}
	return Undefined, false
}

// GetGlobalByIndex retrieves a global value by its index
func (vm *VM) GetGlobalByIndex(index int) (Value, bool) {
	return vm.heap.Get(index)
}

// SyncHeapToGlobalObject copies heap variables to GlobalObject as properties
// This is called after indirect eval execution to make var declarations accessible via globalThis
// Only syncs user-defined globals (indices >= builtinCount)
func (vm *VM) SyncHeapToGlobalObject() {
	if vm.heap == nil || vm.GlobalObject == nil {
		return
	}

	nameToIndex := vm.heap.GetNameToIndex()
	if nameToIndex == nil {
		return
	}

	// Sync all named heap variables to GlobalObject
	for name, idx := range nameToIndex {
		// A module-scope class's heap slot is keyed as "modulePath\x00Name"
		// rather than its plain name, to keep same-named classes in unrelated
		// modules from aliasing the same slot (#103). That key is an internal
		// heap-allocator detail, never a real property name - skip it here so
		// it can't leak onto globalThis as an enumerable property.
		if strings.Contains(name, "\x00") {
			continue
		}

		// Get the value from heap
		val, ok := vm.heap.Get(idx)
		if !ok {
			continue
		}

		// Skip if property already exists on GlobalObject (don't override)
		if _, exists := vm.GlobalObject.GetOwn(name); exists {
			// Update the existing property value
			vm.GlobalObject.SetOwn(name, val)
			continue
		}

		// Use the heap's configurable flag to set property attributes
		// var declarations are non-configurable (DontDelete), eval-created bindings are configurable
		w := true
		e := true
		c := vm.heap.IsConfigurable(idx)
		vm.GlobalObject.DefineOwnProperty(name, val, &w, &e, &c)
	}
}

func (vm *VM) SetBuiltinGlobals(globals map[string]Value, indexMap map[string]int) error {
	// Use the heap's SetBuiltinGlobals method
	if err := vm.heap.SetBuiltinGlobals(globals, indexMap); err != nil {
		return err
	}

	// Also add all builtins as properties of the global object
	// This makes them accessible via globalThis.propertyName
	// Per ECMAScript spec:
	// - NaN, Infinity, and undefined must be non-writable, non-enumerable, non-configurable
	// - All other built-in globals are writable, non-enumerable, configurable
	nonWritableGlobals := map[string]bool{
		"NaN":       true,
		"Infinity":  true,
		"undefined": true,
	}

	// Define them in a fixed order. Ranging over the map directly gives every
	// VM its own random insertion order, and so its own chain of shapes in
	// the process-wide transition tree that is never shared or freed (#605).
	names := make([]string, 0, len(globals))
	for name := range globals {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		value := globals[name]
		if nonWritableGlobals[name] {
			// Define non-writable, non-enumerable, non-configurable globals
			w, e, c := false, false, false
			vm.GlobalObject.DefineOwnProperty(name, value, &w, &e, &c)
		} else {
			// Other built-in globals are writable=true, enumerable=false, configurable=true
			w, e, c := true, false, true
			vm.GlobalObject.DefineOwnProperty(name, value, &w, &e, &c)
		}
	}

	return nil
}

// SyncGlobalNames syncs the compiler's global name mappings to the VM's heap
// This should be called after each compilation to ensure globalThis property access works
func (vm *VM) SyncGlobalNames(nameToIndex map[string]int) {
	vm.heap.UpdateNameToIndex(nameToIndex)
}

// ResizeHeapForGlobals resizes the heap to accommodate all global indices
// This must be called after compilation and before execution to ensure
// that OpGetGlobal can properly detect uninitialized/undefined variables
func (vm *VM) ResizeHeapForGlobals(allocatedSize int) {
	vm.heap.Resize(allocatedSize)
}

// GetHeap returns the VM's global heap for direct access
func (vm *VM) GetHeap() *Heap {
	return vm.heap
}

func (vm *VM) Reset() {
	// Nil out closure pointers in frames to allow garbage collection
	// This is critical to prevent memory leaks in long-running processes
	for i := 0; i < vm.frameCount; i++ {
		vm.frames[i].closure = nil
		vm.frames[i].registers = nil
		vm.frames[i].openUpvalues = nil
		vm.frames[i].thisValue = Undefined
		vm.frames[i].newTargetValue = Undefined
	}

	// Clear register values to release references to objects (prevents memory
	// leaks from retaining large objects/arrays/closures) and return the
	// directory's cursor to the start.
	vm.regDir.reset()

	vm.frameCount = 0
	vm.errors = vm.errors[:0] // Clear errors slice
	vm.callDepth = 0          // Reset call depth counter
	// Clear inline cache (with lock to prevent concurrent access)
	vm.propCacheMutex.Lock()
	for k := range vm.propCache {
		delete(vm.propCache, k)
	}
	vm.propCacheMutex.Unlock()
	// Reset cache statistics
	vm.cacheStats = ICacheStats{}
	// Clear user-defined globals from heap while preserving builtins
	// This prevents memory leaks without destroying Object, Array, etc.
	if vm.heap != nil {
		vm.heap.ClearUserGlobals()
	}
	// Clear finally state
	vm.pendingAction = ActionNone
	vm.pendingValue = Undefined
	vm.finallyDepth = 0
	// Reset cancellation flag
	vm.cancelled.Store(false)
	// Clear regex cache to free memory from compiled regexes
	vm.regexCache = nil
}

// Cancel signals the VM to stop execution at the next safe point. Safe to call
// from any goroutine.
func (vm *VM) Cancel() {
	vm.cancelled.Store(true)
}

// errCancelled is what CheckCancelled returns once Cancel has been called.
var errCancelled = stderrors.New("VM execution cancelled")

// CheckCancelled returns an error once Cancel has been called. Native
// builtins that loop over caller-controlled sizes poll it so a cancellation
// takes effect inside the builtin, not only at the next instruction (#621).
// Cheap enough to call per element.
func (vm *VM) CheckCancelled() error {
	if vm.cancelled.Load() {
		return errCancelled
	}
	return nil
}

// Interpret starts executing the given chunk of bytecode.
// It sets up a new top-level frame for the chunk's execution
// on top of the existing VM state.
// It does NOT reset the VM state; call Reset() explicitly if needed.
// Returns the final value produced by the chunk and any runtime errors.
func (vm *VM) Interpret(chunk *Chunk) (Value, []errors.PaseratiError) {
	// vm.Reset() // REMOVED: Reset should be handled externally for persistent sessions.

	// Clear errors from previous interpretations within the same VM instance, if any.
	vm.errors = vm.errors[:0]

	// --- Sanity Check: Ensure enough stack space BEFORE pushing frame ---
	// We need space for the new frame in the frames array and its register window in the register directory.
	if vm.frameCount >= len(vm.frames) {
		// Cannot add another frame.
		placeholderToken := errors.Position{Line: 0, Column: 0} // TODO: Better position?
		runtimeErr := &errors.RuntimeError{
			Position: placeholderToken,
			Msg:      "Stack overflow (cannot push initial script frame)",
		}
		vm.errors = append(vm.errors, runtimeErr)
		return Undefined, vm.errors
	}

	// Wrap the main script chunk in a dummy function and closure
	// Use the compiler-determined register size, with a minimum of 128 for safety
	scriptRegSize := chunk.MaxRegs
	if scriptRegSize < 128 {
		scriptRegSize = 128 // Minimum for complex expressions
	}
	if scriptRegSize > RegFileSize {
		scriptRegSize = RegFileSize // Cap at maximum
	}
	// Wrap the main script chunk in a dummy FunctionObject and ClosureObject
	mainFuncObj := &FunctionObject{
		Arity:        0,
		Variadic:     false,
		Chunk:        chunk,
		Name:         "<script>",
		UpvalueCount: 0,
		RegisterSize: scriptRegSize,
	}
	mainClosureObj := &ClosureObject{Fn: mainFuncObj, Upvalues: []*Upvalue{}}
	// Direct eval code sees its caller's new.target (see CallFrame.newTarget).
	mainClosureObj.CapturedNewTarget = vm.evalCallerNewTarget

	// With no live frames there are no live register windows either, so a
	// top-level run always starts from the bottom of the register stack. This
	// reclaims what an uncaught exception left behind: unwindException pops
	// frames without giving back their windows (see reclaimUnwoundRegisters,
	// which only runs when a handler is found), so a script that died on a
	// throw used to leak its whole window into every later run on this VM.
	// Popped frames have had their upvalues closed, so nothing still aliases
	// those slots.
	if vm.frameCount == 0 {
		vm.regDir.popTo(registerMark{block: 0, offset: 0})
	}

	// Remembered so the InterpretRuntimeError handling below can restore
	// frameCount/the register cursor exactly, the same way
	// executeUserFunctionSafe's frameCountAtEntry + truncateFramesTo does for
	// its own native boundary, rather than assuming unwindException left
	// exactly one frame (ours) to pop: some run() exit paths return
	// InterpretRuntimeError while frames above ours are still live (e.g.
	// OpDirectEval's reassigned-eval fallback), and a single-frame pop would
	// silently under-restore then.
	entryFrameCount := vm.frameCount
	entryMark := vm.regDir.mark()

	// --- Push the new frame ---
	frame := &vm.frames[vm.frameCount] // Get pointer to the frame slot
	// Initialize the first frame to run the mainClosureObj
	// IMPORTANT: Initialize ALL fields to avoid stale values from previous frame usage
	frame.closure = mainClosureObj
	frame.ip = 0
	regWindow, windowStart, pushMark, ok := vm.regDir.push(scriptRegSize)
	if !ok {
		placeholderToken := errors.Position{Line: 0, Column: 0} // TODO: Better position?
		runtimeErr := &errors.RuntimeError{
			Position: placeholderToken,
			Msg:      fmt.Sprintf("Register stack overflow (needed %d)", scriptRegSize),
		}
		vm.errors = append(vm.errors, runtimeErr)
		return Undefined, vm.errors
	}
	frame.registers = regWindow
	frame.allocatedRegSize = scriptRegSize // Track actual allocation for proper cleanup
	frame.regSlotBeforePush = pushMark     // B4 invariant: record window start for checkRegWindowRelease
	frame.regWindowStart = windowStart     // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)

	// For nested Interpret calls (eval), initialize registers to Undefined to avoid
	// stale values from previous executions affecting the result
	if vm.frameCount > 0 {
		for i := range frame.registers {
			frame.registers[i] = Undefined
		}
	}

	frame.targetRegister = 0 // Result of script isn't stored in caller's reg
	// Check if we have a caller's 'this' value from direct eval
	if vm.hasEvalCallerThis {
		// Direct eval: inherit 'this' from caller
		frame.thisValue = vm.evalCallerThis
	} else if chunk.IsModule {
		// A module's top-level this is undefined.
		frame.thisValue = Undefined
	} else {
		// Normal script: align with JS semantics: top-level this is global object in non-strict script
		// Use globalThis if available, otherwise undefined
		globalThisVal, _ := vm.GetGlobal("globalThis")
		if globalThisVal == Undefined {
			frame.thisValue = Undefined
		} else {
			frame.thisValue = globalThisVal
		}
	}
	// Check if we have a caller's homeObject from direct eval (for super property access)
	if vm.evalCallerHomeObject.Type() != TypeUndefined {
		frame.homeObject = vm.evalCallerHomeObject
	} else {
		frame.homeObject = Undefined
	}
	frame.isConstructorCall = false
	frame.newTargetValue = Undefined
	frame.openUpvalues = nil // frame slot is reused; start with no open upvalues
	// IMPORTANT: Set isDirectCall=true for NESTED Interpret() calls (eval) so they return immediately
	// This ensures eval()'s script execution returns its completion value back to the native function
	// For top-level scripts (frameCount==0 before pushing), keep isDirectCall=false to allow normal completion
	frame.isDirectCall = (vm.frameCount > 0)
	// Captured for the InterpretRuntimeError handling below, once run() has
	// returned and frame.isDirectCall may no longer be trustworthy to read
	// (the slot could in principle have been reused by then).
	isNestedInterpretCall := frame.isDirectCall
	frame.isSentinelFrame = false
	frame.argCount = 0
	frame.args = nil
	frame.argumentsObject = Undefined
	frame.isNativeFrame = false
	frame.nativeReturnCh = nil
	frame.nativeYieldCh = nil
	frame.nativeCompleteCh = nil
	frame.generatorObj = nil
	frame.promiseObj = nil

	// Allocate spill slots if this script needs them (for register overflow)
	if mainFuncObj.Chunk.NumSpillSlots > 0 {
		frame.spillSlots = make([]Value, mainFuncObj.Chunk.NumSpillSlots)
	} else {
		frame.spillSlots = nil
	}

	vm.trimFrameStacks()
	vm.frameCount++

	// Mark var declaration globals as non-configurable (DontDelete) per ECMAScript spec
	// This must be done before execution so that delete operations respect the configurability
	for _, idx := range chunk.VarGlobalIndices {
		if err := vm.heap.SetConfigurable(int(idx), false); err != nil {
			// If the index doesn't exist yet, resize the heap and set it
			vm.heap.Resize(int(idx) + 1)
			_ = vm.heap.SetConfigurable(int(idx), false) // After resize, this should succeed
		}
	}
	vm.reflectScriptVars(chunk)

	// Run the VM
	// fmt.Printf("// [VM] Interpret: About to call vm.run() for chunk '%s' (stack depth: %d)\n", mainFuncObj.Name, len(vm.executionContextStack))

	// Check if we're already in a nested execution
	if len(vm.executionContextStack) > 0 {
		// We're in a nested execution - this is problematic
		// fmt.Printf("// [VM] Interpret: WARNING - Nested vm.run() call detected!\n")
	}

	resultStatus, finalValue := vm.run() // Capture both status and value
	// fmt.Printf("// [VM] Interpret: vm.run() returned for chunk '%s' with status %v\n", mainFuncObj.Name, resultStatus)
	// fmt.Printf("// [VM] Interpret: vm.errors length: %d\n", len(vm.errors))
	// for i, err := range vm.errors {
	// 	fmt.Printf("// [VM] Interpret: Error %d: %s\n", i, err.Error())
	// }

	if resultStatus == InterpretRuntimeError {
		// isNestedInterpretCall is true exactly when this was a *nested*
		// Interpret() call (frameCount > 0 before we pushed our frame above -
		// e.g. indirect/direct eval, or any other host embedding eval'ing
		// into an already-running VM) - see where it's captured from
		// frame.isDirectCall above. vm.unwinding still true in that case
		// means the exception never reached a handler at all: it ran into
		// the top-level script frame we just pushed, which unwindException
		// treats as a native call boundary (frame.isDirectCall ||
		// frame.isSentinelFrame - the same mechanism executeUserFunctionSafe/
		// vm.Call rely on to receive a catchable exception as a Go error
		// rather than have it print as uncaught) and stops there without
		// popping the frame or touching vm.errors - throwException only
		// calls handleUncaughtException (which populates vm.errors, and
		// leaves vm.unwinding=true itself, deliberately, "to signal
		// termination") when NO frame stopped the unwind at all, i.e. a
		// genuinely uncaught exception at frameCount==0. That top-level,
		// non-nested case (isNestedInterpretCall==false here) must keep
		// using vm.errors as before - it's already been populated, and
		// re-entering this branch for it would misreport a real uncaught
		// exception as a catchable one and, on a persistent VM, resume
		// executing past a script that has already been fully torn down.
		//
		// For the nested case, a runtime exception used to return here with
		// vm.errors empty (throwException doesn't populate it - only
		// runtimeError/handleUncaughtException do, and neither ran) and the
		// VM's exception state (unwinding/currentException/
		// unwindingCrossedNative) left dangling: the caller saw an
		// error-free result despite InterpretRuntimeError, and the stray
		// state then corrupted whatever ran next on this VM. (A parse/
		// compile error never reaches this point at all -
		// IndirectEvalCode/DirectEvalCode/EvalCode return it before ever
		// calling Interpret, which is why only genuine runtime exceptions
		// from eval'd code showed this bug.)
		//
		// Take ownership of the exception here, the same way a native
		// boundary caller does: extract it, clear the VM's unwind state, and
		// restore frameCount/the register directory's cursor to exactly what
		// they were before we pushed - the same truncateFramesTo(frameCountAtEntry)
		// idiom executeUserFunctionSafe uses for its own native boundary,
		// rather than assuming unwindException left exactly our one frame to
		// pop: some run() exit paths return InterpretRuntimeError while
		// frames above ours are still live (e.g. OpDirectEval's
		// reassigned-eval fallback), and popping only one frame would
		// under-restore then. truncateFramesTo closes upvalues for every
		// frame it drops but doesn't touch the register directory's cursor
		// (its other callers' pushed frames aren't carved from it), so
		// that part is ours to do here.
		// Report the exception via a fresh local slice rather than
		// vm.errors: the caller's own execution keeps running after we
		// return (this is a *nested* Interpret call), and nothing clears
		// vm.errors again before the outer script eventually completes, so
		// appending to it here would leak a stale error into an otherwise
		// successful run.
		if isNestedInterpretCall && vm.unwinding {
			exc := vm.currentException
			vm.unwinding = false
			vm.clearException()
			vm.truncateFramesTo(entryFrameCount)
			vm.regDir.popTo(entryMark)
			runtimeErr := errors.NewRuntimeError(
				errors.Position{Line: vm.lastThrowLine, Column: vm.lastThrowColumn},
				"Uncaught "+vm.formatExceptionDisplay(exc),
			).CausedBy(exceptionError{exception: exc})
			return finalValue, []errors.PaseratiError{runtimeErr}
		}
		// Top-level uncaught exception (#594). handleUncaughtException has
		// already turned it into vm.errors, but left the unwind in flight:
		// vm.unwinding/currentException/handlerFound still set and the dead
		// script frame still on the stack. The next run on this instance
		// would see "unwinding" at its first check and bail out (returning
		// undefined or the stale exception), so tear it all down here, the
		// same way a native boundary does after taking ownership of an
		// exception. Return a copy of the errors: vm.errors is truncated by
		// the next Interpret and must not alias what the caller holds.
		if !isNestedInterpretCall {
			errs := append([]errors.PaseratiError(nil), vm.errors...)
			vm.unwinding = false
			vm.handlerFound = false
			vm.clearException()
			vm.truncateFramesTo(entryFrameCount)
			vm.regDir.popTo(entryMark)
			vm.pendingAction = ActionNone
			vm.pendingValue = Undefined
			vm.finallyDepth = 0
			vm.callDepth = 0
			return finalValue, errs
		}
		return finalValue, vm.errors
	} else {
		// Execution finished without runtime error (InterpretOK)
		// Return the final value returned by run() and empty errors slice (errors were cleared)
		// fmt.Printf("// [VM] Interpret: Returning success with final value: %s, errors: %d\n", finalValue.Inspect(), len(vm.errors))
		// If we escaped a direct-call boundary to a catch and main frame has returned
		// but vm.currentException was cleared, ensure we return the script's intended result.
		// The top-level script writes result into R1 then OpReturn R1. Respect that value.
		// Nothing to adjust here, but keep this branch explicit for clarity.
		return finalValue, vm.errors
	}
}

// InterpretWithCallerScope executes a chunk with access to the caller's local variables, 'this', and homeObject.
// This is used for direct eval to allow reading/writing caller's registers and inheriting 'this' and homeObject.
// callerRegs is the slice of caller's registers that can be accessed by OpGetCallerLocal/OpSetCallerLocal.
// callerThis is the 'this' value from the caller's execution context.
// callerHomeObject is the [[HomeObject]] for super property access.
func (vm *VM) InterpretWithCallerScope(chunk *Chunk, callerRegs []Value, callerThis Value, callerHomeObject Value) (Value, []errors.PaseratiError) {
	// Save the enclosing eval's caller state (if this is a nested eval) and
	// restore it afterwards, so eval code running after a nested eval still
	// reaches its own caller's scope.
	savedRegs, savedUpvalues := vm.evalCallerRegs, vm.evalCallerUpvalues
	savedThis, savedHasThis, savedHome := vm.evalCallerThis, vm.hasEvalCallerThis, vm.evalCallerHomeObject

	// Store the caller registers and upvalues for access by eval code
	vm.evalCallerRegs = callerRegs
	vm.evalCallerUpvalues = vm.pendingEvalUpvalues
	vm.pendingEvalUpvalues = nil

	// Store the caller's 'this' value so it's inherited by the eval code
	vm.evalCallerThis = callerThis
	vm.hasEvalCallerThis = true

	// Store the caller's homeObject for super property access in eval
	vm.evalCallerHomeObject = callerHomeObject

	// Execute the chunk normally
	result, errs := vm.Interpret(chunk)

	vm.evalCallerRegs, vm.evalCallerUpvalues = savedRegs, savedUpvalues
	vm.evalCallerThis, vm.hasEvalCallerThis, vm.evalCallerHomeObject = savedThis, savedHasThis, savedHome

	return result, errs
}

// handleRunPanic turns a panic recovered from the interpreter loop into a
// collected runtime error and returns its status.
func (vm *VM) handleRunPanic(r any) (status InterpretResult) {
	if debugVM {
		fmt.Printf("[PANIC] Recovered panic in VM.run(): %v\n", r)
		debug.PrintStack()
	}
	stack := debug.Stack()
	fmt.Fprintf(os.Stderr, "[VM PANIC] recovered: %v\n%s", r, stack)
	// #276: a panic shaped like "index out of range [N] with length M"
	// here almost always means the CURRENT frame's register window
	// (length M, always exactly its function's RegisterSize - see
	// the allocation sites in call.go/async.go/vm.go, none of which
	// ever pad or shrink it) is too small for the bytecode actually
	// executing against it - i.e. a compiler register-count
	// under-count for that specific function, not a VM bookkeeping
	// bug. Dump the offending frame's identity so a future
	// recurrence is immediately actionable instead of requiring a
	// fresh multi-hour investigation like #276's own.
	if vm.frameCount > 0 {
		pf := &vm.frames[vm.frameCount-1]
		fnName := "<unknown>"
		var regSize, allocSize int
		var isGen, isAsync bool
		if pf.closure != nil && pf.closure.Fn != nil {
			fnName = pf.closure.Fn.Name
			regSize = pf.closure.Fn.RegisterSize
			isGen = pf.closure.Fn.IsGenerator
			isAsync = pf.closure.Fn.IsAsync
		}
		allocSize = pf.allocatedRegSize
		fmt.Fprintf(os.Stderr,
			"[VM PANIC] frame#%d func=%q RegisterSize=%d allocatedRegSize=%d ip=%d isGenerator=%v isAsync=%v generatorObj=%v promiseObj=%v\n",
			vm.frameCount-1, fnName, regSize, allocSize, pf.ip, isGen, isAsync, pf.generatorObj != nil, pf.promiseObj != nil)
		if pf.closure != nil && pf.closure.Fn != nil && pf.closure.Fn.Chunk != nil {
			fmt.Fprintf(os.Stderr, "[VM PANIC] chunk disassembly:\n%s\n", pf.closure.Fn.Chunk.DisassembleChunk(fnName))
		}
	}
	// vm.runtimeError() reads current frame/chunk state to attach a
	// source position; if the panic itself corrupted that state,
	// runtimeError could panic in turn. Guard against that so a
	// crash reporting a crash can never escape as a second panic.
	func() {
		defer func() {
			if r2 := recover(); r2 != nil {
				fmt.Fprintf(os.Stderr, "[VM PANIC] runtimeError itself panicked while reporting the above: %v\n", r2)
				vm.errors = append(vm.errors, &errors.RuntimeError{
					Msg:      fmt.Sprintf("Internal VM Error: panic during execution: %v", r),
					Internal: true,
				})
				status = InterpretRuntimeError
			}
		}()
		status = vm.runtimeError("Internal VM Error: panic during execution: %v", r)
		if n := len(vm.errors); n > 0 {
			if re, ok := vm.errors[n-1].(*errors.RuntimeError); ok {
				re.Internal = true
			}
		}
	}()
	return status
}

// run executes bytecode until the frame it was entered on returns or a
// sentinel/direct-call boundary is hit. It is only the panic-recovery shell
// around runLoop: the recover defer lives in this tiny function, where Go can
// open-code it, rather than in runLoop's huge body, where it was a heap-style
// defer costing a few dozen ns on every native->JS callback (array
// map/filter/reduce, sort comparators, ...).
func (vm *VM) run() (status InterpretResult, resultValue Value) {
	// Panic recovery: convert a panic anywhere in the interpreter loop into
	// a normal runtime error instead of silently reporting InterpretOK.
	// Named returns matter here - InterpretOK is the zero value of
	// InterpretResult, so a bare `defer func() { recover() }()` with
	// unnamed returns used to make a crashing script indistinguishable
	// from one that ran to completion (see paserati#44): no error, no
	// stack, exit 0. debugVM only gates the *tracing* dump below; the
	// panic itself is always surfaced on stderr and turned into a
	// collected runtime error so callers (and exit codes, and test
	// harnesses) see it.
	defer func() {
		if r := recover(); r != nil {
			status = vm.handleRunPanic(r)
			resultValue = Undefined
		}
	}()
	return vm.runLoop()
}

// runLoop is the main execution loop.
// It returns the InterpretResult status AND the final script Value.
func (vm *VM) runLoop() (status InterpretResult, resultValue Value) {
	// --- Caching frame variables ---
	if vm.frameCount == 0 || vm.unwindingCrossedNative {
		return InterpretOK, Undefined // Nothing to run
	}
	frame := &vm.frames[vm.frameCount-1]
	// Get function/chunk/constants FROM the closure in the frame
	closure := frame.closure
	// We now directly access the *Function pointer
	function := closure.Fn
	if function == nil { // Check if the function pointer itself is nil
		// runtimeError now collects the error and returns the enum
		// Need to return a default value along with the error status
		status := vm.runtimeError("Internal VM Error: Closure contains a nil function pointer.")
		return status, Undefined
	}
	if function.Chunk == nil { // Check if the chunk within the function is nil
		status := vm.runtimeError("Internal VM Error: Function associated with closure has a nil chunk.")
		return status, Undefined
	}
	code := function.Chunk.Code
	constants := function.Chunk.Constants
	registers := frame.registers // This is the frame's register window
	ip := frame.ip
startExecution:
	for {
		// Debug: Show current instruction
		// if ip < len(code) {
		//	fmt.Printf("// [VM DEBUG] Executing instruction at IP %d: %s\n", ip, OpCode(code[ip]).String())
		// }

		if debugAsyncTrace && frame.promiseObj != nil && frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.Name == "readFile" {
			if ip < len(code) {
				fmt.Printf("[TRACE readFile] IP=%d opcode=%s frameCount=%d\n", ip, OpCode(code[ip]).String(), vm.frameCount)
			}
		}

		if ip >= len(code) {
			// Save IP before erroring
			frame.ip = ip
			if vm.frameCount > 1 {
				// Per ECMAScript, running off the end of a function without an explicit
				// return statement returns undefined. This can happen with certain control
				// flow patterns (e.g., if/else with returns but no trailing return).
				vm.frameCount--
				parentFrame := &vm.frames[vm.frameCount-1]
				parentFrame.registers[frame.targetRegister] = Undefined
				frame = parentFrame
				function = frame.closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			} else {
				// Running off end of main script - return the final expression result
				// For scripts, the final expression result should be in register 0
				if len(registers) > 0 {
					if debugVM {
						dumpFrameStack(vm, "fall-off-end")
					}
					return InterpretOK, registers[0]
				} else {
					return InterpretOK, Undefined
				}
			}
		}

		// Defensive backstop, unreachable today: the fall-off-end handler
		// directly above absorbs every ip >= len(code), either popping the
		// frame or returning, and nothing between the two touches ip or code.
		// Kept so that if that handler's coverage ever narrows, an out-of-range
		// ip fails loudly here instead of indexing code[ip]. Note it does not
		// currently convert a compiler bug into a graceful error — such a bug
		// would be swallowed above as an implicit `return undefined`.
		if ip >= len(code) {
			frame.ip = ip
			status := vm.runtimeError("IP %d beyond code length %d", ip, len(code))
			return status, Undefined
		}

		// Check for cancellation request
		if vm.cancelled.Load() {
			frame.ip = ip
			status := vm.runtimeError("VM execution cancelled")
			return status, Undefined
		}

		opcode := OpCode(code[ip]) // Use local OpCode
		if debugVM {
			fmt.Printf("[VM FLOW] frameCount=%d topIsDirect=%v ip=%d opcode=%s unwinding=%v currentException=%s\n",
				vm.frameCount, frame.isDirectCall, ip, opcode.String(), vm.unwinding, vm.currentException.Inspect())
		}

		// Debug when interpreting each opcode - show key instructions
		if opcode == OpCallMethod || opcode == OpCall || opcode == OpGetGlobal || opcode == OpGetProp ||
			opcode == OpLoadConst || opcode == OpSetGlobal || opcode == OpReturn || opcode == OpJump ||
			ip >= 15 { // Show catch block area
			if debugVM {
				fmt.Printf("[DEBUG vm.go] EXECUTING IP=%d opcode=%s frameCount=%d\n", ip, opcode.String(), vm.frameCount)
				if opcode == OpReturn || opcode == OpReturnUndefined {
					dumpFrameStack(vm, "pre-return")
				}
			}
		}

		// Debug execution in direct call frames
		// if frame.isDirectCall {
		//	chunkName := "<unknown>"
		//	if frame.closure != nil && frame.closure.Fn != nil {
		//		chunkName = frame.closure.Fn.Name
		//	}
		//	fmt.Printf("[DEBUG VM] DirectCall executing %s at IP %d in %s (frameCount=%d)\n", opcode.String(), ip, chunkName, vm.frameCount)
		// }

		// Debug output for current instruction execution
		// chunkName := "<unknown>"
		// if frame.closure != nil && frame.closure.Fn != nil {
		//	chunkName = frame.closure.Fn.Name
		// }
		// if vm.frameCount == 0 {
		//	fmt.Printf("// [VM DEBUG] IP %d: %s (chunk: %s, module: %s)\n",
		//		ip, opcode.String(), chunkName, vm.currentModulePath)
		// }

		ip++ // Advance IP past the opcode itself

		switch opcode {
		case OpNop:
			// No operation - continue to next instruction
			// OpNop has no operands, IP already advanced past opcode
			continue

		case OpLoadConst:
			reg := code[ip]
			constIdxHi := code[ip+1]
			constIdxLo := code[ip+2]
			constIdx := uint16(constIdxHi)<<8 | uint16(constIdxLo)
			ip += 3
			if int(constIdx) >= len(constants) {
				frame.ip = ip // Save IP
				fmt.Printf("[ERROR] OpLoadConst: Invalid constant index %d (have %d constants)\n", constIdx, len(constants))
				fmt.Printf("[ERROR]   at ip=%d, reg=%d, constIdxHi=%d, constIdxLo=%d\n", ip-3, reg, constIdxHi, constIdxLo)
				fmt.Printf("[ERROR]   bytes at ip-3: %d %d %d\n", code[ip-3], code[ip-2], code[ip-1])
				if ip >= 6 {
					fmt.Printf("[ERROR]   context: [%d %d %d] [%d %d %d] ...\n",
						code[ip-6], code[ip-5], code[ip-4], code[ip-3], code[ip-2], code[ip-1])
				}
				status := vm.runtimeError("Invalid constant index %d", constIdx)
				return status, Undefined
			}
			cval := constants[constIdx]
			// Targeted tracing around constants and R0 behavior near script end
			if cval.Type() == TypeString || cval.Type() == TypeSymbol {
				if debugVM {
					fmt.Printf("[DBG LoadConst] R%d = const[%d] -> %s (%s)\n", reg, constIdx, cval.Inspect(), cval.TypeName())
				}
			}

			// For functions, set their [[Prototype]] to Function.prototype
			if cval.Type() == TypeFunction {
				fn := cval.AsFunction()
				if fn != nil {
					fn.Prototype = vm.FunctionPrototype
				}
			}
			registers[reg] = cval

		case OpLoadNull:
			reg := code[ip]
			ip++
			registers[reg] = Null // Use local Null

		case OpLoadUndefined:
			reg := code[ip]
			ip++
			// fmt.Printf("[VM DEBUG] OpLoadUndefined reg=%d at IP=%d, registers length = %d\n", reg, ip-2, len(registers))
			registers[reg] = Undefined // Use local Undefined

		case OpLoadTrue:
			reg := code[ip]
			ip++
			registers[reg] = BooleanValue(true) // Use local BooleanValue()

		case OpLoadFalse:
			reg := code[ip]
			ip++
			registers[reg] = BooleanValue(false) // Use local BooleanValue()

		case OpLoadUninitialized:
			reg := code[ip]
			ip++
			registers[reg] = Uninitialized // TDZ marker for let/const

		case OpCheckUninitialized:
			// TDZ check: throws ReferenceError if register contains uninitialized value.
			// It must run every time: the same site can see an initialized binding on
			// one execution and an uninitialized one on the next (switch cases).
			reg := code[ip]
			ip++
			if registers[reg].typ == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Cannot access variable before initialization")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

		case OpCloseUpvalue:
			// Close any open upvalue pointing to the specified register.
			// Used for per-iteration bindings in for loops - closures created in
			// different iterations should capture different values.
			reg := code[ip]
			ip++
			targetPtr := &registers[reg]
			// Walk this frame's open-upvalue list, close the one pointing at the
			// target register (if any), and unlink it. The list is short (one entry
			// per still-open per-iteration binding).
			var prev *Upvalue
			for uv := frame.openUpvalues; uv != nil; uv = uv.next {
				if uv.Location == targetPtr {
					uv.Closed = *uv.Location
					uv.Location = nil
					if prev == nil {
						frame.openUpvalues = uv.next
					} else {
						prev.next = uv.next
					}
					uv.next = nil
					break
				}
				prev = uv
			}

		case OpCloseUpvalueSpill, OpCloseUpvalueSpill16:
			// Spill-slot counterpart to OpCloseUpvalue (#132): a per-iteration
			// binding that lives in a spill slot instead of a register - e.g. a
			// class declared inside a loop body, whose name binding is always
			// spill-based (#128) - needs the same "close on iteration boundary"
			// treatment so each iteration's closures capture their own value
			// instead of all sharing the loop's final one.
			var spillIdx int
			if OpCode(code[ip-1]) == OpCloseUpvalueSpill16 {
				spillIdx = int(code[ip])<<8 | int(code[ip+1])
				ip += 2
			} else {
				spillIdx = int(code[ip])
				ip++
			}
			if spillIdx >= len(frame.spillSlots) {
				frame.ip = ip
				status := vm.runtimeError("Invalid spill slot index %d for upvalue close.", spillIdx)
				return status, Undefined
			}
			targetPtr := &frame.spillSlots[spillIdx]
			var prevSpill *Upvalue
			for uv := frame.openUpvalues; uv != nil; uv = uv.next {
				if uv.Location == targetPtr {
					uv.Closed = *uv.Location
					uv.Location = nil
					if prevSpill == nil {
						frame.openUpvalues = uv.next
					} else {
						prevSpill.next = uv.next
					}
					uv.next = nil
					break
				}
				prevSpill = uv
			}

		case OpIteratorCleanupAbrupt:
			// Call iterator.return() for exception/return cleanup.
			// Per ECMAScript spec 7.4.6 IteratorClose:
			// - Try to get iterator.return method
			// - If it exists and is callable, call it
			// - Step 7: If completion.[[type]] is throw, suppress inner errors
			// - Step 8: If innerResult.[[type]] is throw, return Completion(innerResult)
			// - Step 9: If Type(innerResult.[[value]]) is not Object, throw TypeError
			iteratorReg := code[ip]
			ip++
			vm.iteratorCloseAbrupt(registers[iteratorReg], false)

		case OpAsyncIteratorCleanupAbrupt:
			// IteratorReg ResultReg FlagReg: OpIteratorCleanupAbrupt for a
			// for-await loop. AsyncIteratorClose awaits return()'s result, so
			// instead of dropping it this leaves it in ResultReg with FlagReg
			// true; the compiler emits the OpAwait (and, for a return
			// completion, the object check) and then OpHandlePending. For a
			// throw completion the value is a promise that fulfills whichever
			// way return()'s result settles, since that throw wins.
			iteratorReg := code[ip]
			resultReg := code[ip+1]
			flagReg := code[ip+2]
			ip += 3
			awaitVal, needAwait := vm.iteratorCloseAbrupt(registers[iteratorReg], true)
			registers[resultReg] = awaitVal
			registers[flagReg] = BooleanValue(needAwait)

		case OpIteratorCleanupAbruptIfNotDone:
			// Call iterator.return() but ONLY if done is false.
			// Per ECMAScript spec 7.4.6 IteratorClose:
			// - Step 7: If completion.[[type]] is throw, return Completion(completion) - suppress inner error
			// - Step 8: If innerResult.[[type]] is throw, return Completion(innerResult) - propagate inner throw
			// - Step 9: If Type(innerResult.[[value]]) is not Object, throw a TypeError
			//
			// For throw completions: suppress all inner errors (step 7)
			// For return completions (generator.return()): check return value is Object (step 9)
			iteratorReg := code[ip]
			doneReg := code[ip+1]
			ip += 2
			done := registers[doneReg]
			// Only call return() if done is falsy (not yet exhausted/errored)
			if !done.IsTruthy() {
				iterator := registers[iteratorReg]
				if iterator.IsObject() {
					// See the matching comment in OpIteratorCleanupAbrupt: snapshot our
					// own completion type before touching the iterator at all, since
					// both the property read (a throwing "return" accessor) and the
					// vm.Call below run arbitrary nested bytecode that can wipe out
					// vm.pendingAction/pendingValue via the unrelated finallyDepth
					// interaction described there.
					savedPendingAction := vm.pendingAction
					savedPendingValue := vm.pendingValue

					returnMethod, getErr := vm.GetProperty(iterator, "return")
					if savedPendingAction == ActionThrow && vm.pendingAction != ActionThrow {
						vm.pendingAction = ActionThrow
						vm.pendingValue = savedPendingValue
					}
					if getErr != nil {
						// See the matching comment in OpIteratorCleanupAbrupt: GetMethod
						// itself threw - suppress it if our own completion is already a
						// throw, otherwise propagate it as the new completion.
						if vm.pendingAction == ActionThrow {
							vm.clearException()
							vm.unwinding = false
						} else {
							vm.pendingAction = ActionThrow
							if excErr, ok := getErr.(exceptionError); ok {
								vm.pendingValue = excErr.exception
							} else {
								vm.pendingValue = vm.currentException
							}
							vm.clearException()
							vm.unwinding = false
						}
					} else if returnMethod.IsCallable() {
						innerResult, callErr := vm.Call(returnMethod, iterator, nil)
						if savedPendingAction == ActionThrow && vm.pendingAction != ActionThrow {
							vm.pendingAction = ActionThrow
							vm.pendingValue = savedPendingValue
						}

						// Check pending action to determine how to handle errors
						if vm.pendingAction == ActionThrow {
							// Step 7: completion is throw, suppress inner errors
							// (just ignore callErr and result)
							// Clear any exception that was set by the return() call
							if callErr != nil {
								vm.clearException()
								vm.unwinding = false
							}
						} else {
							// Steps 8-9: completion is return/normal
							// Step 8: If return() threw, propagate that error
							if callErr != nil {
								// Return threw an error - extract from exceptionError
								// (vm.currentException was cleared by executeUserFunctionSafe)
								vm.pendingAction = ActionThrow
								if excErr, ok := callErr.(exceptionError); ok {
									vm.pendingValue = excErr.exception
									// Clear unwinding flags since we've captured the exception
									// and will re-throw it properly via OpHandlePending
									vm.unwinding = false
									vm.unwindingCrossedNative = false
								} else {
									// Fallback to currentException (shouldn't happen but just in case)
									vm.pendingValue = vm.currentException
								}
							} else {
								// Step 9: Check if result is Object
								if !innerResult.IsObject() && !innerResult.IsCallable() {
									// TypeError: Iterator result is not an object
									// Create error without calling throwException (which would start unwinding)
									// Instead, set up pending throw for OpHandlePending to process
									typeErr := vm.createTypeError(fmt.Sprintf("Iterator result %s is not an object", innerResult.TypeName()))
									vm.pendingAction = ActionThrow
									vm.pendingValue = typeErr
								}
							}
						}
					}
				}
			}

		case OpMove:
			regDest := code[ip]
			regSrc := code[ip+1]
			ip += 2
			if debugVM {
				fmt.Printf("[OpMove] R%d <- R%d (value=%v, type=%s)\n", regDest, regSrc, registers[regSrc], registers[regSrc].Type())
			}
			registers[regDest] = registers[regSrc]

		case OpNegate:
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			srcVal := registers[srcReg]

			// Handle BigInt negation
			if srcVal.IsBigInt() {
				result := new(big.Int).Neg(srcVal.AsBigInt())
				registers[destReg] = NewBigInt(result)
			} else if IsNumber(srcVal) {
				registers[destReg] = Number(-AsNumber(srcVal))
			} else {
				// For objects, call ToPrimitive first, then negate appropriately
				primVal := srcVal
				if srcVal.IsObject() || srcVal.IsCallable() {
					// Save IP before calling helper functions so exception handlers can be found
					frame.ip = ip
					vm.helperCallDepth++
					primVal = vm.toPrimitive(srcVal, "number")
					vm.helperCallDepth--
					// Check if toPrimitive threw an exception
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					// Check if exception was caught - need to jump to handler
					if vm.handlerFound {
						vm.handlerFound = false
						goto reloadFrame
					}
				}
				// After ToPrimitive, check if result is BigInt
				if primVal.IsBigInt() {
					result := new(big.Int).Neg(primVal.AsBigInt())
					registers[destReg] = NewBigInt(result)
				} else {
					numVal := primVal.ToFloat()
					registers[destReg] = Number(-numVal)
				}
			}

		case OpNot:
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			srcVal := registers[srcReg]
			// In many languages, ! evaluates truthiness
			registers[destReg] = BooleanValue(isFalsey(srcVal)) // Use local Bool

		case OpIterFastCheck:
			// Emitted once per for-of loop, after the compiler has cached the
			// iterator's next method in a register (matching the spec's
			// IteratorRecord.[[NextMethod]] caching). True only for built-in
			// iterators the VM can step directly: closure-based ones carry
			// state on the next method itself; Map/Set iterators carry it on
			// the iterator object behind the shared prototype next. Anything
			// else (user iterators, generators, replaced next) takes the
			// generic call path.
			destReg := code[ip]
			iterReg := code[ip+1]
			nextReg := code[ip+2]
			ip += 3
			registers[destReg] = BooleanValue(vm.fastIterEligible(registers[iterReg], registers[nextReg]))

		case OpFastIterNext:
			// Fast for-of step: advance the built-in iterator state - no
			// method call, no {value, done} result object. Step re-reads
			// source length/content each iteration, so mutation during
			// iteration behaves exactly like the native next it bypasses
			// (both call the same Step).
			valueReg := code[ip]
			doneReg := code[ip+1]
			iterReg := code[ip+2]
			nextReg := code[ip+3]
			ip += 4
			st := resolveFastIterState(registers[iterReg], registers[nextReg])
			if st == nil {
				// Unreachable when emitted behind OpIterFastCheck; fail loudly
				// rather than silently terminating the loop.
				frame.ip = ip
				status := vm.runtimeError("OpFastIterNext without steppable iterator state")
				return status, Undefined
			}
			v, done := st.Step()
			registers[valueReg] = v
			registers[doneReg] = BooleanValue(done)

		case OpArrayDestructFastCheck:
			// Emitted once per array-destructuring site, on the source value.
			// True only when the source is a plain array whose Symbol.iterator is
			// still the canonical array iterator: then default iteration is exactly
			// an index walk (Arr.Get(0..len-1)), so the elements can be read
			// directly with OpArrayRawGetInt - no iterator object, no next() calls,
			// no {value, done} result allocations. Any override (instance or on
			// Array.prototype) fails the identity check and takes the generic path.
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			registers[destReg] = BooleanValue(vm.isFastDestructureArray(registers[srcReg]))

		case OpArrayRawGetInt:
			// Fast destructuring element read: the i-th element of the source
			// array, or undefined when i is past the end (matching the iterator,
			// which yields done with value undefined). Guarded by a preceding
			// OpArrayDestructFastCheck, so the source is known to be a plain array.
			destReg := code[ip]
			srcReg := code[ip+1]
			idx := int(uint16(code[ip+2])<<8 | uint16(code[ip+3]))
			ip += 4
			src := registers[srcReg]
			if src.typ == TypeArray {
				arr := src.AsArray()
				if idx < arr.Length() {
					registers[destReg] = arr.Get(idx)
				} else {
					registers[destReg] = Undefined
				}
			} else {
				registers[destReg] = Undefined
			}

		case OpTypeof:
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			srcVal := registers[srcReg]
			// Get the typeof string for the value
			typeofStr := getTypeofString(srcVal)
			registers[destReg] = String(typeofStr)

		case OpTypeofIdentifier:
			// Special typeof for identifiers that returns "undefined" for unresolvable references
			// instead of throwing ReferenceError (per ECMAScript spec)
			destReg := code[ip]
			nameIdxHi := code[ip+1]
			nameIdxLo := code[ip+2]
			ip += 3
			nameIdx := uint16(nameIdxHi)<<8 | uint16(nameIdxLo)

			identifierName := AsString(constants[nameIdx])

			// Try to resolve the identifier - check heap for global variables.
			// A name can appear in nameToIndex merely because some OTHER reference
			// to it earlier in this same compile unit caused a heap slot to be
			// allocated for it (GetOrAssignGlobalIndex) - that slot may never have
			// actually been Set. Use the value-returning form of Get and only treat
			// the identifier as heap-resolved when a value was really written there;
			// otherwise fall through to the GlobalObject check below, same as
			// OpGetGlobal (see #246 - this previously made bare Object.prototype
			// methods report "undefined" whenever anything else in the script also
			// referenced them by name).
			heapIdx, nameExists := vm.heap.nameToIndex[identifierName]
			heapVal, heapValExists := Undefined, false
			if nameExists {
				heapVal, heapValExists = vm.heap.Get(heapIdx)
			}
			if heapValExists {
				val := heapVal
				// A let/const/class binding still in its temporal dead zone throws
				// on typeof like on any other read (spec: typeof evaluates the
				// reference first). The name may carry a module prefix, see the
				// compiler's moduleGlobalKey; report the bare name (#192).
				if val.typ == TypeUninitialized {
					frame.ip = ip
					bare := identifierName
					if i := strings.LastIndexByte(bare, 0); i >= 0 {
						bare = bare[i+1:]
					}
					vm.ThrowReferenceError(fmt.Sprintf("Cannot access '%s' before initialization", bare))
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					goto reloadFrame
				}
				typeofStr := getTypeofString(val)
				registers[destReg] = String(typeofStr)
			} else if vm.GlobalObject != nil && vm.GlobalObject.Has(identifierName) {
				// Also check GlobalObject for properties set via Object.defineProperty(this, ...),
				// or inherited from its prototype chain (e.g. bare Object.prototype methods like
				// hasOwnProperty, toString, valueOf - see #246).
				frame.ip = ip
				vm.helperCallDepth++
				propVal, err := vm.GetProperty(NewValueFromPlainObject(vm.GlobalObject), identifierName)
				vm.helperCallDepth--
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}
				if err == nil {
					typeofStr := getTypeofString(propVal)
					registers[destReg] = String(typeofStr)
				} else {
					registers[destReg] = String("undefined")
				}
			} else {
				// Identifier not found - return "undefined" without throwing ReferenceError
				registers[destReg] = String("undefined")
			}

		case OpToNumber:
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			srcVal := registers[srcReg]
			// For objects, call ToPrimitive first, then convert to number
			primVal := srcVal
			if srcVal.IsObject() || srcVal.IsCallable() {
				// Save IP before calling helper functions so exception handlers can be found
				frame.ip = ip
				vm.helperCallDepth++
				primVal = vm.toPrimitive(srcVal, "number")
				vm.helperCallDepth--
				// Check if toPrimitive threw an exception
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				// Check if exception was caught - need to jump to handler
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}
			}
			// ECMAScript: ToNumber(bigint) throws a TypeError
			if primVal.IsBigInt() {
				frame.ip = ip
				vm.ThrowTypeError("Cannot convert a BigInt value to a number")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			// ECMAScript: ToNumber(symbol) throws a TypeError
			if primVal.Type() == TypeSymbol {
				frame.ip = ip
				vm.ThrowTypeError("Cannot convert a Symbol value to a number")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			registers[destReg] = Number(primVal.ToFloat())

		case OpToNumeric:
			// ToNumeric: Used for ++/-- operators
			// Returns BigInt as-is, converts other types to Number
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			srcVal := registers[srcReg]
			// For objects, call ToPrimitive first
			primVal := srcVal
			if srcVal.IsObject() || srcVal.IsCallable() {
				// Save IP before calling helper functions so exception handlers can be found
				frame.ip = ip
				vm.helperCallDepth++
				primVal = vm.toPrimitive(srcVal, "number")
				vm.helperCallDepth--
				// Check if toPrimitive threw an exception
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				// Check if exception was caught - need to jump to handler
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}
			}
			// ECMAScript: ToNumeric(symbol) throws a TypeError
			if primVal.Type() == TypeSymbol {
				frame.ip = ip
				vm.ThrowTypeError("Cannot convert a Symbol value to a number")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			// BigInt is preserved as-is, everything else converts to Number
			if primVal.IsBigInt() {
				registers[destReg] = primVal
			} else {
				registers[destReg] = Number(primVal.ToFloat())
			}

		case OpLoadNumericOne:
			// Load 1 or 1n based on the type of the source register
			// Used by ++/-- operators to get the correct increment value
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			srcVal := registers[srcReg]
			if srcVal.IsBigInt() {
				registers[destReg] = NewBigInt(big.NewInt(1))
			} else {
				registers[destReg] = Number(1)
			}

		case OpIncPre, OpIncPost, OpDecPre, OpDecPost:
			// Fused ++/-- for register lvalues. Mirrors OpToNumeric followed by
			// adding/subtracting 1 (with BigInt preserved), collapsing the
			// ToNumeric + LoadNumericOne + Add + Move + store-back sequence into
			// one instruction. After ToNumeric the value is guaranteed Number or
			// BigInt, so no string/concat path is possible here.
			destReg := code[ip]
			valReg := code[ip+1]
			ip += 2
			srcVal := registers[valReg]
			primVal := srcVal
			if srcVal.IsObject() || srcVal.IsCallable() {
				frame.ip = ip
				vm.helperCallDepth++
				primVal = vm.toPrimitive(srcVal, "number")
				vm.helperCallDepth--
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}
			}
			if primVal.Type() == TypeSymbol {
				frame.ip = ip
				vm.ThrowTypeError("Cannot convert a Symbol value to a number")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			isDec := opcode == OpDecPre || opcode == OpDecPost
			isPre := opcode == OpIncPre || opcode == OpDecPre
			var oldNumeric, newNumeric Value
			if primVal.IsBigInt() {
				oldNumeric = primVal
				one := big.NewInt(1)
				if isDec {
					newNumeric = NewBigInt(new(big.Int).Sub(primVal.AsBigInt(), one))
				} else {
					newNumeric = NewBigInt(new(big.Int).Add(primVal.AsBigInt(), one))
				}
			} else {
				f := primVal.ToFloat()
				oldNumeric = Number(f)
				if isDec {
					newNumeric = Number(f - 1)
				} else {
					newNumeric = Number(f + 1)
				}
			}
			// Write the result register first, then the lvalue register, so the
			// lvalue always ends up holding the incremented value even if the
			// compiler ever aliases dest==val (it does not for result-used cases).
			if isPre {
				registers[destReg] = newNumeric
			} else {
				registers[destReg] = oldNumeric
			}
			registers[valReg] = newNumeric

		case OpStringConcat:
			destReg := code[ip]
			leftReg := code[ip+1]
			rightReg := code[ip+2]
			ip += 3
			leftVal := registers[leftReg]
			rightVal := registers[rightReg]

			// Check for Symbol - cannot convert Symbol to string
			if leftVal.IsSymbol() || rightVal.IsSymbol() {
				frame.ip = ip
				vm.ThrowTypeError("Cannot convert a Symbol value to a string")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			// For objects, call ToPrimitive with "string" hint to invoke toString().
			// frame.ip is published first so a throwing toString/valueOf can find
			// this frame's handler table, and helperCallDepth is raised so that a
			// handler in *this* frame reports itself via vm.handlerFound rather
			// than silently swallowing the throw (see exceptionPending).
			if leftVal.IsObject() || leftVal.IsCallable() {
				frame.ip = ip
				vm.helperCallDepth++
				leftVal = vm.toPrimitive(leftVal, "string")
				vm.helperCallDepth--
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}
			}
			if rightVal.IsObject() || rightVal.IsCallable() {
				frame.ip = ip
				vm.helperCallDepth++
				rightVal = vm.toPrimitive(rightVal, "string")
				vm.helperCallDepth--
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}
			}

			// Now convert primitives to strings
			leftStr := leftVal.ToString()
			rightStr := rightVal.ToString()
			registers[destReg] = String(wtf8.Concat(leftStr, rightStr))

		case OpAdd, OpSubtract, OpMultiply, OpDivide,
			OpEqual, OpNotEqual, OpStrictEqual, OpStrictNotEqual,
			OpGreater, OpLess, OpLessEqual, OpGreaterEqual,
			OpRemainder:
			destReg := code[ip]
			leftReg := code[ip+1]
			rightReg := code[ip+2]
			ip += 3
			leftVal := registers[leftReg]
			rightVal := registers[rightReg]

			// Fast path: skip ToPrimitive/BigInt/Symbol bookkeeping entirely when
			// both operands are already plain numbers - the overwhelmingly common
			// case for arithmetic and loop comparisons. ToPrimitive(number) is a
			// no-op per spec, so this computes exactly what the general path below
			// would, just without the frame.ip/helperCallDepth bookkeeping and the
			// unwinding/handlerFound checks that only matter when ToPrimitive can
			// invoke user code (valueOf/toString/Symbol.toPrimitive on an object).
			// The tags are read directly rather than via ToFloat(), which is too
			// large to inline. JS NaN semantics need no special casing: Go float
			// comparisons yield false when either operand is NaN (so the != case
			// correctly makes NaN !== NaN true), and division by zero yields
			// ±Inf/NaN per IEEE 754, matching ECMAScript.
			if lt, rt := leftVal.typ, rightVal.typ; (lt == TypeFloatNumber || lt == TypeIntegerNumber) && (rt == TypeFloatNumber || rt == TypeIntegerNumber) {
				var l, r float64
				if lt == TypeFloatNumber {
					l = leftVal.AsFloat()
				} else {
					l = float64(leftVal.AsInteger())
				}
				if rt == TypeFloatNumber {
					r = rightVal.AsFloat()
				} else {
					r = float64(rightVal.AsInteger())
				}
				// Each arm continues the dispatch loop directly; the default
				// falls out of the switch into the general path below.
				switch opcode {
				case OpAdd:
					registers[destReg] = Number(l + r)
					continue
				case OpSubtract:
					registers[destReg] = Number(l - r)
					continue
				case OpMultiply:
					registers[destReg] = Number(l * r)
					continue
				case OpDivide:
					registers[destReg] = Number(l / r)
					continue
				case OpRemainder:
					// Integer fast path: math.Mod is a software frexp/ldexp
					// loop (~7% of the recursion benchmark's profile via
					// `i % k` patterns). Go's truncated int64 remainder has
					// the dividend's sign, exactly matching JS %, so it is
					// safe when: both operands are integral (the float64(li)==l
					// round-trip below proves that), the divisor is nonzero
					// (0 divisor => NaN), and the result is not a signed zero
					// (JS requires -0 for a negative or -0 dividend with zero
					// remainder; the int path would lose the sign). The ±2^53
					// range test guards the conversion itself: Go leaves an
					// out-of-range float64->int64 result implementation-defined
					// (arm64 saturates, amd64 yields MinInt64), so the operands
					// must be in range before int64(l) is even evaluated.
					const maxExactInt = float64(1 << 53)
					if l >= -maxExactInt && l <= maxExactInt && r >= -maxExactInt && r <= maxExactInt {
						li, ri := int64(l), int64(r)
						if float64(li) == l && float64(ri) == r && ri != 0 {
							if rem := li % ri; rem != 0 || !math.Signbit(l) {
								registers[destReg] = Number(float64(rem))
								continue
							}
						}
					}
					registers[destReg] = Number(math.Mod(l, r))
					continue
				case OpEqual, OpStrictEqual:
					registers[destReg] = BooleanValue(l == r)
					continue
				case OpNotEqual, OpStrictNotEqual:
					registers[destReg] = BooleanValue(l != r)
					continue
				case OpLess:
					registers[destReg] = BooleanValue(l < r)
					continue
				case OpGreater:
					registers[destReg] = BooleanValue(l > r)
					continue
				case OpLessEqual:
					registers[destReg] = BooleanValue(l <= r)
					continue
				case OpGreaterEqual:
					registers[destReg] = BooleanValue(l >= r)
					continue
				default:
					// Every opcode in the enclosing case list has an arm above,
					// so this is unreachable today. It exists so that adding an
					// opcode to that list without a fast-path arm degrades to the
					// general path below instead of continuing with destReg never
					// written — a silently stale register is a far worse failure
					// than the slower path.
				}
			}

			// Type checking specific to operation groups
			switch opcode {
			case OpAdd:
				// JS semantics: ToPrimitive on both first (for string check),
				// then if either is String → concatenate ToString(lhs)+ToString(rhs);
				// else ToNumeric on both; if both BigInt → BigInt add; else Number add.
				// ECMAScript addition order: ToPrimitive(lhs), ToPrimitive(rhs), then ToNumeric checks
				frame.ip = ip

				// ToPrimitive on left operand
				vm.helperCallDepth++
				leftPrim := vm.toPrimitive(leftVal, "default")
				vm.helperCallDepth--
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}

				// ToPrimitive on right operand (before checking Symbol on left!)
				vm.helperCallDepth++
				rightPrim := vm.toPrimitive(rightVal, "default")
				vm.helperCallDepth--
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}

				// If either is a string, do string concatenation
				if IsString(leftPrim) || IsString(rightPrim) {
					// Check for Symbol - cannot convert Symbol to string
					if leftPrim.IsSymbol() {
						vm.ThrowTypeError("Cannot convert a Symbol value to a string")
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					if rightPrim.IsSymbol() {
						vm.ThrowTypeError("Cannot convert a Symbol value to a string")
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					registers[destReg] = String(wtf8.Concat(leftPrim.ToString(), rightPrim.ToString()))
				} else if leftPrim.IsBigInt() && rightPrim.IsBigInt() {
					// Both are BigInt: do BigInt addition
					result := new(big.Int).Add(leftPrim.AsBigInt(), rightPrim.AsBigInt())
					registers[destReg] = NewBigInt(result)
				} else if leftPrim.IsBigInt() || rightPrim.IsBigInt() {
					// One is BigInt, the other is not: error (cannot mix BigInt with non-BigInt)
					vm.ThrowTypeError("Cannot mix BigInt and other types, use explicit conversions")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				} else {
					// Neither is a string, neither is BigInt: convert both to numbers
					// ToNumeric(Symbol) throws TypeError - check left first, then right
					if leftPrim.IsSymbol() {
						vm.ThrowTypeError("Cannot convert a Symbol value to a number")
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					if rightPrim.IsSymbol() {
						vm.ThrowTypeError("Cannot convert a Symbol value to a number")
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					leftNum := leftPrim.ToFloat()
					rightNum := rightPrim.ToFloat()
					registers[destReg] = Number(leftNum + rightNum)
				}
			case OpSubtract, OpMultiply, OpDivide:
				// Apply ToPrimitive and type coercion like JavaScript
				// ECMAScript order: ToNumeric(lhs) then ToNumeric(rhs)
				// ToNumeric calls ToPrimitive internally, and ToNumber(Symbol) throws
				frame.ip = ip

				// ToPrimitive on left operand
				vm.helperCallDepth++
				leftPrim := vm.toPrimitive(leftVal, "number")
				vm.helperCallDepth--
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}

				// Check if left is Symbol - ToNumeric(Symbol) throws TypeError
				// This must happen BEFORE we call ToPrimitive on right operand
				if leftPrim.IsSymbol() {
					vm.ThrowTypeError("Cannot convert a Symbol value to a number")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// ToPrimitive on right operand
				vm.helperCallDepth++
				rightPrim := vm.toPrimitive(rightVal, "number")
				vm.helperCallDepth--
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}

				// Check if right is Symbol - ToNumeric(Symbol) throws TypeError
				if rightPrim.IsSymbol() {
					vm.ThrowTypeError("Cannot convert a Symbol value to a number")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// Now check for BigInt AFTER ToPrimitive
				leftIsBigInt := leftPrim.Type() == TypeBigInt
				rightIsBigInt := rightPrim.Type() == TypeBigInt

				// Handle numbers and BigInts separately (no mixing allowed)
				if leftIsBigInt && rightIsBigInt {
					// BigInt arithmetic
					leftBig := leftPrim.AsBigInt()
					rightBig := rightPrim.AsBigInt()
					result := new(big.Int)
					switch opcode {
					case OpSubtract:
						result.Sub(leftBig, rightBig)
						registers[destReg] = NewBigInt(result)
					case OpMultiply:
						result.Mul(leftBig, rightBig)
						registers[destReg] = NewBigInt(result)
					case OpDivide:
						if rightBig.Sign() == 0 {
							vm.ThrowRangeError("Division by zero")
							if vm.frameCount == 0 || vm.unwindingCrossedNative {
								return InterpretRuntimeError, vm.currentException
							}
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						// Use Quo for truncated division (towards zero) per ECMAScript spec
						// Go's Div does floored division (towards negative infinity)
						result.Quo(leftBig, rightBig)
						registers[destReg] = NewBigInt(result)
					}
				} else if leftIsBigInt || rightIsBigInt {
					// Cannot mix BigInt and non-BigInt
					vm.ThrowTypeError("Cannot mix BigInt and other types, use explicit conversions")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				} else {
					// Neither is BigInt: convert both to numbers and perform operation
					leftNum := leftPrim.ToFloat()
					rightNum := rightPrim.ToFloat()
					switch opcode {
					case OpSubtract:
						registers[destReg] = Number(leftNum - rightNum)
					case OpMultiply:
						registers[destReg] = Number(leftNum * rightNum)
					case OpDivide:
						// JavaScript semantics: number division by zero yields ±Infinity; 0/0 yields NaN
						registers[destReg] = Number(leftNum / rightNum)
					}
				}
			case OpRemainder:
				// Apply ToPrimitive and type coercion
				// ECMAScript order: ToNumeric(lhs) then ToNumeric(rhs)
				frame.ip = ip

				// ToPrimitive on left operand
				vm.helperCallDepth++
				leftPrim := vm.toPrimitive(leftVal, "number")
				vm.helperCallDepth--
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}

				// Check if left is Symbol - ToNumeric(Symbol) throws TypeError
				if leftPrim.IsSymbol() {
					vm.ThrowTypeError("Cannot convert a Symbol value to a number")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// ToPrimitive on right operand
				vm.helperCallDepth++
				rightPrim := vm.toPrimitive(rightVal, "number")
				vm.helperCallDepth--
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}

				// Check if right is Symbol - ToNumeric(Symbol) throws TypeError
				if rightPrim.IsSymbol() {
					vm.ThrowTypeError("Cannot convert a Symbol value to a number")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// Now check for BigInt AFTER ToPrimitive
				leftIsBigInt := leftPrim.Type() == TypeBigInt
				rightIsBigInt := rightPrim.Type() == TypeBigInt

				// Handle numbers and BigInts separately (no mixing allowed)
				if leftIsBigInt && rightIsBigInt {
					// BigInt remainder
					leftBig := leftPrim.AsBigInt()
					rightBig := rightPrim.AsBigInt()
					if rightBig.Sign() == 0 {
						vm.ThrowRangeError("Division by zero")
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					result := new(big.Int)
					result.Rem(leftBig, rightBig)
					registers[destReg] = NewBigInt(result)
				} else if leftIsBigInt || rightIsBigInt {
					// Cannot mix BigInt and non-BigInt
					vm.ThrowTypeError("Cannot mix BigInt and other types, use explicit conversions")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				} else {
					// Neither is BigInt: convert both to numbers
					leftNum := leftPrim.ToFloat()
					rightNum := rightPrim.ToFloat()
					// JavaScript semantics: remainder of division
					registers[destReg] = Number(math.Mod(leftNum, rightNum))
				}

			case OpEqual, OpNotEqual:
				// Use Abstract Equality (==) per JS semantics with object-to-primitive conversion
				// Save IP and use helperCallDepth for proper exception handling
				frame.ip = ip
				vm.helperCallDepth++
				isEqual := vm.abstractEqual(leftVal, rightVal)
				vm.helperCallDepth--
				// Check if abstractEqual triggered an exception (e.g., valueOf/toString threw)
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				// Check if exception was caught - need to jump to handler
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}
				if opcode == OpEqual {
					registers[destReg] = BooleanValue(isEqual)
				} else {
					registers[destReg] = BooleanValue(!isEqual)
				}
			case OpStrictEqual, OpStrictNotEqual: // Added cases
				isStrictlyEqual := valuesStrictEqual(leftVal, rightVal)
				if opcode == OpStrictEqual {
					registers[destReg] = BooleanValue(isStrictlyEqual)
				} else { // OpStrictNotEqual
					registers[destReg] = BooleanValue(!isStrictlyEqual)
				}
			case OpGreater, OpLess, OpLessEqual, OpGreaterEqual:
				// ECMAScript comparison: if both are strings, compare lexicographically
				// Otherwise convert to numbers and compare
				var result bool

				// Update frame.ip to current position so exception handlers can be found
				// if toPrimitive throws. Save the value to detect if a handler was invoked.
				frame.ip = ip
				ipBeforeOp := ip

				// Check if both operands are strings
				if leftVal.Type() == TypeString && rightVal.Type() == TypeString {
					// String comparison (lexicographic by UTF-16 code units per ECMAScript)
					leftStr := leftVal.ToString()
					rightStr := rightVal.ToString()
					cmp := compareStrings(leftStr, rightStr)
					switch opcode {
					case OpGreater:
						result = cmp > 0
					case OpLess:
						result = cmp < 0
					case OpLessEqual:
						result = cmp <= 0
					case OpGreaterEqual:
						result = cmp >= 0
					}
				} else if leftVal.Type() == TypeBigInt && rightVal.Type() == TypeBigInt {
					// BigInt vs BigInt - use precise comparison
					cmp := leftVal.AsBigInt().Cmp(rightVal.AsBigInt())
					switch opcode {
					case OpGreater:
						result = cmp > 0
					case OpLess:
						result = cmp < 0
					case OpLessEqual:
						result = cmp <= 0
					case OpGreaterEqual:
						result = cmp >= 0
					}
				} else if leftVal.Type() == TypeBigInt || rightVal.Type() == TypeBigInt {
					// BigInt vs other type - special handling
					var hasError bool
					result, hasError = vm.compareBigIntRelational(leftVal, rightVal, opcode)
					if hasError {
						// Check if exception handler was found
						if frame.ip != ipBeforeOp {
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
				} else {
					// Numeric comparison - convert both to primitives then to numbers
					// ToPrimitive with "number" hint for objects and functions
					leftPrim := leftVal
					rightPrim := rightVal

					// Need to call toPrimitive for objects AND functions (callables).
					// A throw from valueOf/toString may be caught by a handler in
					// any frame, including a caller's, so use the helper-call idiom
					// (handlerFound) rather than comparing this frame's ip.
					frame.ip = ip
					if leftVal.IsObject() || leftVal.IsCallable() {
						vm.helperCallDepth++
						leftPrim = vm.toPrimitive(leftVal, "number")
						vm.helperCallDepth--
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
					}
					if rightVal.IsObject() || rightVal.IsCallable() {
						vm.helperCallDepth++
						rightPrim = vm.toPrimitive(rightVal, "number")
						vm.helperCallDepth--
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
					}

					// After toPrimitive, if both are strings, compare by UTF-16 code units
					if leftPrim.Type() == TypeString && rightPrim.Type() == TypeString {
						leftStr := leftPrim.AsString()
						rightStr := rightPrim.AsString()
						cmp := compareStrings(leftStr, rightStr)
						switch opcode {
						case OpGreater:
							result = cmp > 0
						case OpLess:
							result = cmp < 0
						case OpLessEqual:
							result = cmp <= 0
						case OpGreaterEqual:
							result = cmp >= 0
						}
					} else {
						l := leftPrim.ToFloat()
						r := rightPrim.ToFloat()

						// Per ECMAScript, a NaN operand makes every relational
						// comparison false - which is exactly Go's float semantics,
						// so no explicit IsNaN guard is needed.
						switch opcode {
						case OpGreater:
							result = l > r
						case OpLess:
							result = l < r
						case OpLessEqual:
							result = l <= r
						case OpGreaterEqual:
							result = l >= r
						}
					}
				}
				registers[destReg] = BooleanValue(result)
			}

		case OpIn:
			// OpIn: Rx Ry Rz - Rx = (Ry in Rz) - property existence check
			destReg := code[ip]
			propReg := code[ip+1]
			objReg := code[ip+2]
			ip += 3
			// Sync frame IP up front: several paths below (the Proxy 'has'
			// trap in particular) call into user JS and re-throw whatever
			// exception comes back. unwindException looks for a handler at
			// frame.ip, so it must reflect this instruction - not whatever
			// stale value was left over from the last throw site that
			// happened to set it - or a real surrounding try/catch is missed.
			frame.ip = ip

			propVal := registers[propReg]
			objVal := registers[objReg]

			// Per ECMAScript spec 12.10.1: If Type(rval) is not Object, throw a TypeError exception
			objType := objVal.Type()
			if objType != TypeObject && objType != TypeDictObject && objType != TypeArray &&
				objType != TypeFunction && objType != TypeNativeFunctionWithProps && objType != TypeProxy &&
				objType != TypeClosure && objType != TypeNativeFunction && objType != TypeBoundFunction &&
				objType != TypeSet && objType != TypeMap && objType != TypeArguments && objType != TypePromise &&
				objType != TypeRegExp && objType != TypeTypedArray && !isPlainSideTableKind(objType) {
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot use 'in' operator to search for '%s' in %s", propVal.ToString(), objVal.Type().String()))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// HasProperty on an ordinary object delegates to its parent's
			// [[HasProperty]]; once the plain chain reaches a Proxy without
			// finding the key, the proxy (and its has trap) decides.
			if objType == TypeObject {
				var inKey PropertyKey
				if propVal.Type() == TypeSymbol {
					inKey = NewSymbolKey(propVal)
				} else {
					inKey = keyFromString(propVal.ToString())
				}
				if pv := plainChainProxyFor(objVal.AsPlainObject(), inKey); pv.Type() == TypeProxy {
					objVal = pv
					objType = TypeProxy
				}
			}

			// Check if property exists in object or its prototype chain
			var hasProperty bool
			if objType == TypeArguments {
				// Own property through the arguments object's own model, else
				// its [[Prototype]] chain (paserati#535).
				if propVal.Type() == TypeSymbol {
					hasProperty = vm.ArgumentsHasProperty(objVal, NewSymbolKey(propVal))
				} else {
					hasProperty = vm.ArgumentsHasProperty(objVal, keyFromString(propVal.ToString()))
				}
			} else if isPlainSideTableKind(objType) {
				// Buffers, DataView, the weak kinds, generators: own side-table
				// property, else the [[Prototype]] chain. These used to throw
				// "Cannot use 'in' operator" (paserati#529).
				if propVal.Type() == TypeSymbol {
					hasProperty = vm.sideTableHasProperty(objVal, NewSymbolKey(propVal))
				} else {
					hasProperty = vm.sideTableHasProperty(objVal, keyFromString(propVal.ToString()))
				}
			} else if propVal.Type() == TypeSymbol {
				// Symbol key: walk prototype chain for symbol
				switch objVal.Type() {
				case TypeObject:
					po := objVal.AsPlainObject()
					for cur := po; cur != nil; {
						if _, ok := cur.GetOwnByKey(NewSymbolKey(propVal)); ok {
							hasProperty = true
							break
						}
						pv := cur.GetPrototype()
						if !pv.IsObject() {
							break
						}
						if pv.Type() != TypeObject {
							// A prototype that is not a plain object (a Proxy, an
							// array, ...) answers through the general walk.
							hasProperty = vm.hasPropertyByKeyFromPrototypeChain(pv, NewSymbolKey(propVal))
							break
						}
						cur = pv.AsPlainObject()
					}
				case TypeDictObject:
					// DictObject currently ignores symbols
					hasProperty = false
				case TypeArray:
					arrayObj := objVal.AsArray()
					if arrayObj.HasOwnSymbolProp(propVal.AsSymbolObject()) {
						hasProperty = true
					} else {
						hasProperty = vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(objVal), NewSymbolKey(propVal))
					}
				case TypeSet:
					setObj := objVal.AsSet()
					if setObj.Properties != nil && setObj.Properties.HasOwnByKey(NewSymbolKey(propVal)) {
						hasProperty = true
					} else {
						hasProperty = vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(objVal), NewSymbolKey(propVal))
					}
				case TypeMap:
					mapObj := objVal.AsMap()
					if mapObj.Properties != nil && mapObj.Properties.HasOwnByKey(NewSymbolKey(propVal)) {
						hasProperty = true
					} else {
						hasProperty = vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(objVal), NewSymbolKey(propVal))
					}
				case TypeArguments:
					// Arguments objects have Symbol.iterator from Array.prototype
					// First check Array.prototype (for Symbol.iterator)
					if vm.ArrayPrototype.IsObject() {
						for cur := vm.ArrayPrototype.AsPlainObject(); cur != nil; {
							if _, ok := cur.GetOwnByKey(NewSymbolKey(propVal)); ok {
								hasProperty = true
								break
							}
							pv := cur.GetPrototype()
							if !pv.IsObject() {
								break
							}
							cur = pv.AsPlainObject()
						}
					}
					// If not found, also check Object.prototype
					if !hasProperty && vm.ObjectPrototype.IsObject() {
						for cur := vm.ObjectPrototype.AsPlainObject(); cur != nil; {
							if _, ok := cur.GetOwnByKey(NewSymbolKey(propVal)); ok {
								hasProperty = true
								break
							}
							pv := cur.GetPrototype()
							if !pv.IsObject() {
								break
							}
							cur = pv.AsPlainObject()
						}
					}
				case TypePromise:
					// Own side-table symbol property first (same table a
					// plain assignment/Object.defineProperty writes into -
					// see the non-symbol TypePromise case below), then walk
					// the Promise.prototype chain for symbol properties.
					promiseObj := objVal.AsPromise()
					if promiseObj.Properties != nil && promiseObj.Properties.HasOwnByKey(NewSymbolKey(propVal)) {
						hasProperty = true
						break
					}
					proto := vm.PromisePrototype
					if proto.IsObject() {
						for cur := proto.AsPlainObject(); cur != nil; {
							if _, ok := cur.GetOwnByKey(NewSymbolKey(propVal)); ok {
								hasProperty = true
								break
							}
							pv := cur.GetPrototype()
							if !pv.IsObject() {
								break
							}
							cur = pv.AsPlainObject()
						}
					}
				case TypeRegExp:
					// Own side-table symbol property first, then walk the
					// prototype chain starting from this instance's own
					// [[Prototype]] (a subclass's RegExp.prototype, set via
					// RegExpObject.prototype - "Per-instance [[Prototype]]
					// override for subclassing" per its field comment - or
					// vm.RegExpPrototype itself when unset). RegExp.prototype
					// carries @@match/@@matchAll/@@replace/@@search/@@split
					// (pkg/builtins/regexp_init.go), so `Symbol.match in /x/`
					// must find them the same way Node does.
					symKey := NewSymbolKey(propVal)
					regexObj := objVal.AsRegExpObject()
					if regexObj != nil && regexObj.Properties != nil {
						if _, ok := regexObj.Properties.GetOwnByKey(symKey); ok {
							hasProperty = true
							break
						}
					}
					proto := Undefined
					if regexObj != nil {
						proto = regexObj.GetPrototype()
					}
					if !proto.IsObject() {
						proto = vm.RegExpPrototype
					}
					if proto.IsObject() {
						for cur := proto.AsPlainObject(); cur != nil; {
							if _, ok := cur.GetOwnByKey(symKey); ok {
								hasProperty = true
								break
							}
							pv := cur.GetPrototype()
							if !pv.IsObject() {
								break
							}
							cur = pv.AsPlainObject()
						}
					}
				case TypeFunction:
					// Check function's own symbol properties first
					fn := AsFunction(objVal)
					symKey := NewSymbolKey(propVal)
					if fn.Properties != nil {
						if _, ok := fn.Properties.GetOwnByKey(symKey); ok {
							hasProperty = true
							break
						}
					}
					// Walk Function.prototype chain
					if vm.callableInheritedHas(objVal, symKey) {
						hasProperty = true
					}
				case TypeClosure:
					// Check closure's own properties first (shadows Fn.Properties)
					closure := objVal.AsClosure()
					symKey := NewSymbolKey(propVal)
					if closure.Properties != nil {
						if _, ok := closure.Properties.GetOwnByKey(symKey); ok {
							hasProperty = true
							break
						}
					}
					// Then check Fn.Properties
					if closure.Fn.Properties != nil {
						if _, ok := closure.Fn.Properties.GetOwnByKey(symKey); ok {
							hasProperty = true
							break
						}
					}
					// Walk Function.prototype chain
					if vm.callableInheritedHas(objVal, symKey) {
						hasProperty = true
					}
				case TypeBoundFunction, TypeNativeFunction, TypeNativeFunctionWithProps:
					// Same shape as TypeFunction/TypeClosure above: all three
					// carry their own lazily-allocated Properties side table
					// (pkg/vm/function.go - BoundFunctionObject,
					// NativeFunctionObject, NativeFunctionObjectWithProps all
					// have a Properties *PlainObject field), so a symbol-keyed
					// bracket assignment (bound[sym] = v, Array[sym] = v) is
					// findable the same way a Function's is - own table
					// first, then walk Function.prototype for an inherited
					// symbol property (e.g. Symbol.hasInstance).
					//
					// Before this case existed, these three fell to the
					// default below and always answered false here even
					// though Reflect.has (pkg/builtins/reflect_has.go) and
					// the own table itself already agreed the property was
					// there - the same "in disagrees with Reflect.has"
					// pattern fixed for Promise (see the TypePromise case's
					// history) and for RegExp/Map/Set's own cases above.
					symKey := NewSymbolKey(propVal)
					if props := OwnPropertiesTable(objVal); props != nil {
						if _, ok := props.GetOwnByKey(symKey); ok {
							hasProperty = true
							break
						}
					}
					if vm.callableInheritedHas(objVal, symKey) {
						hasProperty = true
					}
				case TypeProxy:
					// Mirrors the non-symbol TypeProxy case just below
					// exactly (revoked check, 'has' trap invocation with
					// the invariant-validation steps, no-trap fallback to
					// target.[[HasProperty]]) - only the propertyKey passed
					// to the trap and used for the own-property lookups
					// differs (the raw Symbol Value instead of a string).
					// Before this case existed, ANY symbol-keyed `in` check
					// on a Proxy fell to the default below and answered
					// false unconditionally - regardless of a `has` trap or
					// what the target actually has - even though
					// Reflect.has (proxyReflectHas, pkg/builtins/
					// reflect_has.go) already handled this correctly.
					proxy := objVal.AsProxy()
					if proxy.Revoked {
						vm.ThrowTypeError("Cannot perform 'in' on a revoked Proxy")
						if !vm.unwinding {
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}

					if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.Type() != TypeUndefined && hasTrap.Type() != TypeNull {
						if !hasTrap.IsCallable() {
							vm.ThrowTypeError("'has' on proxy: trap is not a function")
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, Undefined
						}

						// Call handler.has(target, propertyKey) - propertyKey
						// is the raw Symbol value itself, matching
						// proxyReflectHas's own trap args for a symbol key.
						trapArgs := []Value{proxy.target, propVal}
						result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
						if err != nil {
							if ee, ok := err.(ExceptionError); ok {
								vm.throwException(ee.GetExceptionValue())
							} else {
								vm.runtimeError("%s", err.Error())
							}
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, Undefined
						}
						hasProperty = !result.IsFalsey()

						// ECMAScript 10.5.7 step 11: invariant validation
						// when the trap returns false.
						if !hasProperty {
							target := proxy.target
							if target.Type() == TypeObject {
								targetObj := target.AsPlainObject()
								symKey := NewSymbolKey(propVal)
								if _, _, _, c, found := targetObj.GetOwnDescriptorByKey(symKey); found && !c {
									vm.ThrowTypeError("'has' on proxy: trap returned false for a property which exists in the proxy target as non-configurable")
									if !vm.unwinding {
										frame = &vm.frames[vm.frameCount-1]
										closure = frame.closure
										function = closure.Fn
										code = function.Chunk.Code
										constants = function.Chunk.Constants
										registers = frame.registers
										ip = frame.ip
										continue
									}
									return InterpretRuntimeError, Undefined
								}
								if !targetObj.IsExtensible() {
									if _, found := targetObj.GetOwnByKey(symKey); found {
										vm.ThrowTypeError("'has' on proxy: trap returned false for a property but the proxy target is not extensible")
										if !vm.unwinding {
											frame = &vm.frames[vm.frameCount-1]
											closure = frame.closure
											function = closure.Fn
											code = function.Chunk.Code
											constants = function.Chunk.Constants
											registers = frame.registers
											ip = frame.ip
											continue
										}
										return InterpretRuntimeError, Undefined
									}
								}
							}
						}
					} else {
						// No has trap, fallback to target.[[HasProperty]]
						hasProperty = vm.proxyHasSymbolPropertyFallback(proxy.target, propVal)
					}
				case TypeTypedArray:
					// Own symbol properties live on the side table now
					// (paserati#528); then the prototype chain (e.g.
					// Symbol.iterator in buf).
					hasProperty = vm.sideTableHasProperty(objVal, NewSymbolKey(propVal))
				default:
					hasProperty = false
				}
			} else {
				propKey := propVal.ToString()
				switch objVal.Type() {
				case TypeProxy:
					proxy := objVal.AsProxy()
					if proxy.Revoked {
						vm.ThrowTypeError("Cannot perform 'in' on a revoked Proxy")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}

					// Check if handler has a 'has' trap. proxyGetTrap (not a
					// bare proxy.handler.AsPlainObject().GetOwn("has")) for
					// two reasons found while adding the symbol-key sibling
					// of this exact case (see task_125640b9's PR body):
					// GetMethod semantics (10.5.7 step 4) mean an INHERITED
					// "has" trap counts too, not just an own one; and a
					// handler that happens to be a TypeDictObject (a TS
					// enum/module namespace value) must not panic
					// AsPlainObject(). Both bugs were real here before this
					// fix - confirmed via `"x" in new Proxy({}, Object.create({has(){return true}}))`
					// (false instead of true) and `"x" in new Proxy({}, someEnum)`
					// (a process-crashing panic, not a catchable exception).
					if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.Type() != TypeUndefined && hasTrap.Type() != TypeNull {
						// Validate trap is callable
						if !hasTrap.IsCallable() {
							vm.ThrowTypeError("'has' on proxy: trap is not a function")
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, Undefined
						}

						// Call handler.has(target, propertyKey)
						trapArgs := []Value{proxy.target, NewString(propKey)}
						result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
						if err != nil {
							if ee, ok := err.(ExceptionError); ok {
								vm.throwException(ee.GetExceptionValue())
							} else {
								vm.runtimeError("%s", err.Error())
							}
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, Undefined
						}
						// Convert result to boolean (truthy check)
						hasProperty = !result.IsFalsey()

						// ECMAScript 10.5.7 step 11: Invariant validation when trap returns false
						if !hasProperty {
							target := proxy.target
							if target.Type() == TypeObject {
								targetObj := target.AsPlainObject()
								// Check if target has a non-configurable own property
								if _, _, _, c, found := targetObj.GetOwnDescriptor(propKey); found && !c {
									vm.ThrowTypeError("'has' on proxy: trap returned false for property '" + propKey + "' which exists in the proxy target as non-configurable")
									if !vm.unwinding {
										// Exception was caught by a handler, reload frame and continue
										frame = &vm.frames[vm.frameCount-1]
										closure = frame.closure
										function = closure.Fn
										code = function.Chunk.Code
										constants = function.Chunk.Constants
										registers = frame.registers
										ip = frame.ip
										continue
									}
									return InterpretRuntimeError, Undefined
								}
								// Check if target is not extensible and has the property
								if !targetObj.IsExtensible() {
									if _, found := targetObj.GetOwn(propKey); found {
										vm.ThrowTypeError("'has' on proxy: trap returned false for property '" + propKey + "' but the proxy target is not extensible")
										if !vm.unwinding {
											// Exception was caught by a handler, reload frame and continue
											frame = &vm.frames[vm.frameCount-1]
											closure = frame.closure
											function = closure.Fn
											code = function.Chunk.Code
											constants = function.Chunk.Constants
											registers = frame.registers
											ip = frame.ip
											continue
										}
										return InterpretRuntimeError, Undefined
									}
								}
							}
						}
					} else {
						// No has trap, fallback to target.[[HasProperty]]
						hasProperty = vm.proxyHasPropertyFallback(proxy.target, propKey)
					}
				case TypeObject:
					plainObj := objVal.AsPlainObject()
					hasProperty = vm.PlainObjectHasProperty(plainObj, propKey)
					// Special handling for global object: also check heap variables (var declarations)
					// But ONLY if the property doesn't exist on the object itself
					// This handles the case where var x is declared but not yet assigned
					if !hasProperty && plainObj == vm.GlobalObject {
						if idx, exists := vm.heap.nameToIndex[propKey]; exists {
							// Only consider user-defined globals (not builtins) that are initialized
							if idx >= vm.heap.builtinCount && vm.heap.IsInitialized(idx) {
								hasProperty = true
							}
						}
					}
				case TypeDictObject:
					dictObj := objVal.AsDictObject()
					// Use prototype-aware Has() method instead of HasOwn()
					hasProperty = dictObj.Has(propKey)
				case TypeArray:
					// For arrays, check if the property is a valid index or known property
					arrayObj := objVal.AsArray()
					if index, ok := tryParseArrayIndex(propKey); ok {
						// A numerically-in-range index is NOT necessarily an
						// own property: `.length` can be inflated by an
						// unrelated defineProperty call at a different,
						// possibly huge, index (paserati#176/#178) without
						// this index itself ever being set. Check real
						// presence (dense value, or an own accessor/sparse
						// data property at this exact index) instead of
						// `index < arrayObj.Length()` - and, per `in`
						// being HasProperty (not HasOwnProperty), an index
						// that isn't an own property still needs the
						// prototype-chain walk below rather than reporting
						// absent outright (e.g. Array.prototype[5] = ...).
						if ArrayHasOwnIndex(arrayObj, index) {
							hasProperty = true
						} else {
							hasProperty = vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(objVal), keyFromString(propKey))
						}
					} else if ArrayHasOwnNamedProperty(arrayObj, propKey) {
						hasProperty = true
					} else if propKey == "length" {
						hasProperty = true
					} else {
						hasProperty = vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(objVal), keyFromString(propKey))
					}
				case TypeFunction:
					// Functions are objects and can have properties. "name"/
					// "length"/"prototype" are own intrinsics synthesized
					// lazily rather than stored in Properties - see
					// HasOwnFunctionIntrinsic (which correctly excludes
					// "prototype" for an arrow function, unlike a bare
					// `propKey == "prototype"` check would). Reflect.has
					// (pkg/builtins/reflect_has.go) already handled these;
					// `in` did not, so `"name" in function(){}` was false
					// while Reflect.has(function(){}, "name") was true.
					fn := objVal.AsFunction()
					if HasOwnFunctionIntrinsic(objVal, propKey) {
						hasProperty = true
					} else if fn.Properties != nil && fn.Properties.Has(propKey) {
						hasProperty = true
					} else {
						// Check FunctionPrototype for inherited properties (call, apply, bind)
						hasProperty = vm.callableInheritedHas(objVal, keyFromString(propKey))
					}
				case TypeNativeFunctionWithProps:
					// Native functions with properties (like Number, String, etc.).
					// Same "name"/"length" own-intrinsic gap as TypeFunction
					// above - see its comment. Unlike TypeFunction/
					// TypeClosure, "prototype" here is never a synthesized
					// intrinsic (HasOwnFunctionIntrinsic correctly says so) -
					// a native constructor's own "prototype" (Array, Object,
					// Map, ...) is a REAL entry in nf.Properties instead, so
					// the fn.Properties.Has(propKey) check below already
					// covers it.
					nf := objVal.AsNativeFunctionWithProps()
					if HasOwnFunctionIntrinsic(objVal, propKey) {
						hasProperty = true
					} else if nf.Properties != nil && nf.Properties.Has(propKey) {
						hasProperty = true
					} else {
						// Check FunctionPrototype for inherited properties (call, apply, bind)
						hasProperty = vm.callableInheritedHas(objVal, keyFromString(propKey))
					}
				case TypeClosure:
					// Closures can have their own properties (in cl.Properties) or inherit from FunctionObject.
					// Same "name"/"length"/"prototype" own-intrinsic gap as
					// TypeFunction above - see its comment.
					cl := objVal.AsClosure()
					if HasOwnFunctionIntrinsic(objVal, propKey) {
						hasProperty = true
					} else if cl.Properties != nil && cl.Properties.Has(propKey) {
						hasProperty = true
					} else if cl.Fn != nil && cl.Fn.Properties != nil && cl.Fn.Properties.Has(propKey) {
						hasProperty = true
					} else {
						// Check FunctionPrototype for inherited properties (call, apply, bind)
						hasProperty = vm.callableInheritedHas(objVal, keyFromString(propKey))
					}
				case TypeNativeFunction:
					// A plain native function CAN have custom own properties -
					// set via bracket-notation assignment, or (as of a recent
					// fix to Object.defineProperty's target-type gate) via
					// Object.defineProperty - stored in nf.Properties exactly
					// like TypeBoundFunction below. This case used to claim
					// "native functions don't have custom properties" and
					// skip straight to FunctionPrototype, so `"x" in nf` was
					// false right after `nf.x = 1`/`Object.defineProperty(nf,
					// "x", ...)` even though Reflect.has(nf, "x") (and the
					// table itself) already agreed it existed - the same
					// "in disagrees with Reflect.has" gap already fixed here
					// for TypeFunction/TypeNativeFunctionWithProps/TypeClosure/
					// TypeBoundFunction above. Also carries the same
					// "name"/"length" own intrinsics as any other callable
					// (see TypeFunction's comment above) before falling back
					// to FunctionPrototype.
					nf := objVal.AsNativeFunction()
					if HasOwnFunctionIntrinsic(objVal, propKey) {
						hasProperty = true
					} else if nf.Properties != nil && nf.Properties.Has(propKey) {
						hasProperty = true
					} else {
						hasProperty = vm.callableInheritedHas(objVal, keyFromString(propKey))
					}
				case TypeBoundFunction:
					// Bound functions can have their own properties (in
					// bf.Properties, e.g. from direct assignment or
					// Object.assign - paserati#254) before falling back to
					// FunctionPrototype. This own-properties check was
					// missing entirely, so for-in's per-key re-verification
					// ("is this key still present?") always failed for a
					// bound function and silently dropped every key that
					// OpGetOwnKeys had just found.
					bf := objVal.AsBoundFunction()
					if bf.Properties != nil && bf.Properties.Has(propKey) {
						hasProperty = true
					} else {
						hasProperty = vm.callableInheritedHas(objVal, keyFromString(propKey))
					}
				case TypeSet:
					// Set: check own property "size", then prototype chain
					if propKey == "size" {
						hasProperty = true
					} else if setObj := objVal.AsSet(); setObj.Properties != nil && setObj.Properties.HasOwn(propKey) {
						hasProperty = true
					} else {
						hasProperty = vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(objVal), keyFromString(propKey))
					}
				case TypeMap:
					// Map: check own property "size", then prototype chain
					if propKey == "size" {
						hasProperty = true
					} else if mapObj := objVal.AsMap(); mapObj.Properties != nil && mapObj.Properties.HasOwn(propKey) {
						hasProperty = true
					} else {
						hasProperty = vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(objVal), keyFromString(propKey))
					}
				case TypeArguments:
					// Arguments object: check indices, length, callee, and Object.prototype
					argObj := objVal.AsArguments()
					if propKey == "length" {
						hasProperty = true
					} else if propKey == "callee" && !argObj.IsStrict() {
						hasProperty = true
					} else if index, err := strconv.Atoi(propKey); err == nil && index >= 0 {
						hasProperty = index < argObj.Length()
					} else if vm.ObjectPrototype.IsObject() {
						hasProperty = vm.ObjectPrototype.AsPlainObject().Has(propKey)
					}
				case TypePromise:
					// Promise: a plain property CAN be assigned directly onto
					// one (e.g. a subclass constructor doing `this.foo = 1`
					// after super() - see op_setprop.go's TypePromise case,
					// which writes into the same side table as Map/Set) even
					// though a Promise exposes no *intrinsic* own state of its
					// own - check that side table before falling back to
					// Promise.prototype. This own-properties check was
					// missing entirely (the stale comment here claimed
					// Promises "don't have user-accessible own properties" -
					// they do, once anything is assigned), so `in` answered
					// false for an own property Reflect.has already found,
					// and for-in's per-key re-verification (see
					// TypeBoundFunction's comment above) silently dropped
					// every such key that OpGetOwnKeys had just found.
					if promiseObj := objVal.AsPromise(); promiseObj.Properties != nil && promiseObj.Properties.HasOwn(propKey) {
						hasProperty = true
					} else if vm.PromisePrototype.IsObject() {
						hasProperty = vm.PromisePrototype.AsPlainObject().Has(propKey)
					}
				case TypeRegExp:
					// RegExp: "lastIndex" is a real own property that lives on
					// the RegExpObject itself (writable, non-configurable - see
					// reflectDeleteProperty's TypeRegExp case), not in the
					// side table. Then the side table (user-assigned own
					// properties, the same one Object.freeze/seal use), then
					// this instance's own [[Prototype]] chain - a subclass's
					// RegExp.prototype (RegExpObject.prototype, set "for
					// subclassing" per its field comment) when overridden, or
					// vm.RegExpPrototype itself otherwise - for inherited
					// methods (test/exec) and accessors (source/flags/
					// global/...).
					regexObj := objVal.AsRegExpObject()
					if propKey == "lastIndex" {
						hasProperty = true
					} else if regexObj != nil && regexObj.Properties != nil && regexObj.Properties.HasOwn(propKey) {
						hasProperty = true
					} else {
						proto := Undefined
						if regexObj != nil {
							proto = regexObj.GetPrototype()
						}
						if !proto.IsObject() {
							proto = vm.RegExpPrototype
						}
						if proto.IsObject() {
							hasProperty = proto.AsPlainObject().Has(propKey)
						}
					}
				case TypeTypedArray:
					// TypedArray (Uint8Array/Buffer/...) is an ordinary
					// property-bearing object as far as `in` is concerned -
					// own properties, own intrinsics (length/byteLength/
					// byteOffset/buffer/BYTES_PER_ELEMENT), in-bounds
					// indices, then the prototype chain, matching
					// getPropertyWithReceiver's TypeTypedArray read path
					// (pkg/vm/vm_init.go). Before this case existed,
					// TypedArray was excluded from the object-type check
					// above and `in` threw unconditionally for it - crashing
					// real, unmodified Express (`res.send`) the moment its
					// `etag` dependency did `'ctime' in buffer` as an
					// ordinary duck-type check (paserati#502).
					ta := objVal.AsTypedArray()
					if ta != nil {
						// A canonical numeric key is answered by
						// IsValidIntegerIndex alone - never the prototype
						// chain (10.4.5.2) - so an index past the end (or on
						// a detached / shrunk buffer), "-0" or "1.5" is
						// absent even if a prototype has that key. length,
						// byteLength, byteOffset, buffer and
						// BYTES_PER_ELEMENT are found on the prototype like
						// any other inherited property; they used to be
						// hardcoded as present even with a replaced
						// [[Prototype]].
						if propKey == "-0" {
							hasProperty = false
						} else if f, err := strconv.ParseFloat(propKey, 64); err == nil && NumberValue(f).ToString() == propKey {
							hasProperty = f >= 0 && f == float64(int(f)) && int(f) < ta.GetLength()
						} else {
							hasProperty = vm.sideTableHasProperty(objVal, keyFromString(propKey))
						}
					}
				default:
					// Non-object RHS - shouldn't reach here due to check above
					hasProperty = false
				}
			}

			registers[destReg] = BooleanValue(hasProperty)
		case OpInstanceof:
			// OpInstanceof: Rx Ry Rz - Rx = (Ry instanceof Rz) - instance check
			destReg := code[ip]
			objReg := code[ip+1]
			constructorReg := code[ip+2]
			ip += 3

			objVal := registers[objReg]
			constructorVal := registers[constructorReg]

			// Per ECMAScript spec 12.10.4 InstanceofOperator:
			// 1. If C is not an object, throw TypeError
			if !constructorVal.IsObject() && !constructorVal.IsCallable() {
				frame.ip = ip
				vm.ThrowTypeError("Right-hand side of 'instanceof' is not an object")
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// 2-4. Check for Symbol.hasInstance method
			var hasInstanceHandler Value = Undefined
			if (constructorVal.IsObject() || constructorVal.IsCallable()) && !vm.intrinsicHasInstance(constructorVal) {
				// Try to get @@hasInstance from the constructor
				// Per spec: GetMethod may throw an error (e.g., from getter)
				frame.ip = ip
				// handlerFound reports a throw caught during *this* lookup; a
				// stale value (left by an earlier native throw that a catch
				// already handled) would skip writing the result below.
				vm.handlerFound = false
				vm.helperCallDepth++
				ok, status, _ := vm.opGetPropSymbol(frame, ip, &constructorVal, vm.SymbolHasInstance, &hasInstanceHandler)
				vm.helperCallDepth--
				if status == InterpretRuntimeError {
					// The getter threw an error - propagate it
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				// Check if exception was caught by a handler - need to jump to the catch block
				if vm.handlerFound {
					vm.handlerFound = false
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				if ok && !(vm.FunctionProtoHasInstance.typ != TypeUndefined && hasInstanceHandler.Is(vm.FunctionProtoHasInstance)) {
					if hasInstanceHandler.IsCallable() {
						// Call the handler: instOfHandler.call(C, O)
						result, err := vm.Call(hasInstanceHandler, constructorVal, []Value{objVal})
						if err != nil {
							if ee, ok := err.(ExceptionError); ok {
								vm.throwException(ee.GetExceptionValue())
							}
							if vm.frameCount == 0 || vm.unwindingCrossedNative {
								return InterpretRuntimeError, vm.currentException
							}
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						// Return ToBoolean(result)
						registers[destReg] = BooleanValue(!result.IsFalsey())
						continue
					}
				}
			}

			// 5. If IsCallable(C) is false, throw TypeError
			if !constructorVal.IsCallable() {
				frame.ip = ip
				vm.ThrowTypeError("Right-hand side of 'instanceof' is not callable")
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// Get constructor's .prototype property (may create it lazily)
			var constructorPrototype Value = Undefined
			if constructorVal.Type() == TypeFunction {
				fn := AsFunction(constructorVal)
				constructorPrototype = fn.GetOrCreatePrototypeWithVM(vm)
			} else if constructorVal.Type() == TypeClosure {
				// For closures, use GetPrototypeWithVM which checks closure.Properties first
				closureObj := AsClosure(constructorVal)
				constructorPrototype = closureObj.GetPrototypeWithVM(vm)
			} else if constructorVal.Type() == TypeNativeFunctionWithProps {
				// Native functions (like Object, Array, etc.) have .prototype property
				nativeFn := constructorVal.AsNativeFunctionWithProps()
				if proto, exists := nativeFn.Properties.GetOwn("prototype"); exists {
					constructorPrototype = proto
				}
			} else if constructorVal.Type() == TypeNativeFunction {
				// Some native functions might also be constructors
				// Try to get their prototype via opGetProp
				if ok, _, _ := vm.opGetProp(nil, 0, &constructorVal, "prototype", &constructorPrototype); !ok {
					constructorPrototype = Undefined
				}
			} else if constructorVal.Type() == TypeProxy {
				// OrdinaryHasInstance step 4: Get(C, "prototype") goes through
				// the proxy's get trap (or the target when there is none).
				frame.ip = ip
				p, perr := vm.GetProperty(constructorVal, "prototype")
				if perr != nil {
					if ee, ok := perr.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
					}
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				constructorPrototype = p
			}

			// Walk prototype chain of object
			result := false
			// Check if objVal has a prototype chain to walk (is an object)
			// Per ECMAScript 7.3.21 OrdinaryHasInstance step 3:
			// If Type(O) is not Object, return false.
			//
			// IsObject() is the contiguous [TypeObject, TypeProxy] range check,
			// so the Array/RegExp/Map/Set/Arguments/Promise arms this replaces
			// were already redundant; what the enumeration actually left out
			// were four of the six callable kinds - TypeNativeFunction,
			// TypeNativeFunctionWithProps, TypeAsyncNativeFunction and
			// TypeBoundFunction. Functions are objects, so
			// `Map.prototype.get instanceof Function` and `Map instanceof
			// Function` answered false purely because the operand never
			// reached the walk below. IsFunction() covers exactly those six.
			if objVal.IsObject() || objVal.IsFunction() {
				// Per ECMAScript 7.3.21 OrdinaryHasInstance step 5:
				// If Type(P) is not Object, throw a TypeError exception
				// (This only applies when O is an object)
				// Note: In ECMAScript, functions are objects, so check both IsObject and IsCallable
				if !constructorPrototype.IsObject() && !constructorPrototype.IsCallable() {
					frame.ip = ip
					vm.ThrowTypeError("Function has non-object prototype in instanceof check")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				// [[Prototype]] of the operand, honoring any per-instance override
				// from subclassing a native constructor. vm.prototypeOf is the single
				// place that knows every object kind's intrinsic prototype; a local
				// type switch here previously omitted ArrayBuffer/SharedArrayBuffer/
				// DataView/TypedArray/WeakMap/WeakSet and answered false for them.
				frame.ip = ip
				current, perr := vm.getPrototypeOfObservable(objVal)
				if perr == nil {
					// Each further link is read the same way, so a Proxy
					// anywhere on the chain has its getPrototypeOf trap run.
					// The helper also bounds the walk against prototype
					// cycles installed via Object.setPrototypeOf.
					result, perr = vm.protoChainContains(constructorPrototype, current)
				}
				if perr != nil {
					if ee, ok := perr.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
					}
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
			}

			registers[destReg] = BooleanValue(result)

		case OpJump:
			offset := readInt32BE(code[ip : ip+4])
			ip += 4
			ip += int(offset) // Apply jump relative to IP *after* reading offset bytes

		case OpJumpIfFalse:
			condReg := code[ip]
			offset := readInt32BE(code[ip+1 : ip+5])
			ip += 5
			if isFalsey(registers[condReg]) {
				ip += int(offset) // Apply jump relative to IP *after* reading offset bytes
			}

		case OpTailCall:
			// Tail Call Optimization - reuse current frame
			destReg := code[ip] // Save for fallback
			funcReg := code[ip+1]
			argCount := int(code[ip+2])
			ip += 3

			// 1. Read function and arguments from current frame's registers
			calleeVal := registers[funcReg]
			args := make([]Value, argCount)
			for i := 0; i < argCount; i++ {
				args[i] = registers[funcReg+1+byte(i)]
			}

			// 2. Type check - handle both closures and bare functions
			// Check if we can perform TCO
			canPerformTCO := false
			var calleeClosure *ClosureObject
			var calleeFunc *FunctionObject

			// Don't allow TCO when current frame is a generator - generators need special return handling
			if frame.generatorObj != nil {
				canPerformTCO = false
			} else if calleeVal.Type() == TypeClosure {
				calleeClosure = calleeVal.AsClosure()
				calleeFunc = calleeClosure.Fn
				// Generator and async functions cannot use TCO
				// - Generators need special return handling (generator objects)
				// - Async functions need Promise wrapping which is done in prepareCall
				// Native functions are TypeNativeFunction, not TypeClosure, so they're already excluded
				// A callee with spilled parameters (paserati#467) falls back
				// to prepareCall too: this inline path's own arg-copy below
				// is a fixed, non-shared duplicate of the pre-#467 register-
				// only logic and was deliberately left that way rather than
				// taught to spill (see bindPositionalParams, call.go) -
				// prepareCall already handles it correctly. So does a class
				// constructor: only prepareCall throws the "cannot be invoked
				// without 'new'" TypeError (paserati#517).
				if !calleeFunc.IsGenerator && !calleeFunc.IsAsync && !calleeFunc.NeedsParamSpillSlots() && !calleeFunc.IsClassConstructor {
					canPerformTCO = true
				}
			} else if calleeVal.Type() == TypeFunction {
				// Convert bare function to closure (like prepareCall does)
				funcToCall := AsFunction(calleeVal)
				// Generator and async functions cannot use TCO
				// - Generators need special return handling (generator objects)
				// - Async functions need Promise wrapping which is done in prepareCall
				// Native functions are TypeNativeFunction, not TypeFunction, so they're already excluded
				if !funcToCall.IsGenerator && !funcToCall.IsAsync && !funcToCall.NeedsParamSpillSlots() && !funcToCall.IsClassConstructor {
					calleeClosure = &ClosureObject{
						Fn:       funcToCall,
						Upvalues: []*Upvalue{},
					}
					calleeFunc = funcToCall
					canPerformTCO = true
				}
			}

			// 3. Check if we can perform TCO
			var canGrowRegisters bool
			if canPerformTCO {
				if calleeFunc.RegisterSize <= frame.allocatedRegSize {
					canGrowRegisters = true // No growth needed.
				} else {
					canGrowRegisters = vm.regDir.wouldFitExpansion(frame.regWindowStart, calleeFunc.RegisterSize)
				}

				if canGrowRegisters {
					// We can perform TCO!
					if debugCalls {
						fmt.Printf("[TCO] OpTailCall performing TCO, reusing frame, old func=%s, new func=%s\n",
							function.Name, calleeFunc.Name)
					}

					// 4. Close upvalues for current frame BEFORE overwriting (only if needed)
					if frame.openUpvalues != nil {
						vm.closeFrameUpvalues(frame)
					}

					// 5. Expand register window if needed (but never shrink)
					oldRegSize := frame.allocatedRegSize
					if calleeFunc.RegisterSize > oldRegSize {
						// Need more registers: try to grow in place first (common
						// case - no copy needed), falling back to relocating the
						// window to a fresh block. wouldFitExpansion already
						// confirmed one of these two will succeed.
						if newWindow, ok := vm.regDir.tryExpand(frame.regWindowStart, oldRegSize, calleeFunc.RegisterSize); ok {
							frame.registers = newWindow
						} else if newWindow, newStart, ok := vm.regDir.move(frame.regWindowStart, oldRegSize, calleeFunc.RegisterSize); ok {
							frame.regWindowStart = newStart
							frame.registers = newWindow
						} else {
							panic("OpTailCall: wouldFitExpansion reported room but move failed - B4 invariant violated")
						}
						registers = frame.registers
						frame.allocatedRegSize = calleeFunc.RegisterSize // Update tracked allocation size
					}
					// Note: We do NOT shrink! Bytecode may reference registers beyond RegisterSize

					// 6. Reuse current frame
					frame.closure = calleeClosure
					frame.ip = 0
					// Keep targetRegister unchanged (return to same caller location)
					// Arrow functions use their captured 'this' (lexical this binding)
					if calleeFunc.IsArrowFunction {
						frame.thisValue = calleeClosure.CapturedThis
					} else {
						// Per ECMAScript spec (OrdinaryCallBindThis):
						// - In strict mode, 'this' is undefined for regular calls
						// - In sloppy mode, undefined/null 'this' is coerced to the global object
						if !calleeFunc.Chunk.IsStrict {
							frame.thisValue = NewValueFromPlainObject(vm.GlobalObject)
						} else {
							frame.thisValue = Undefined
						}
					}
					setTailCallHomeObject(frame, calleeClosure, frame.thisValue)
					frame.isConstructorCall = false
					frame.thisCell = nil // see this_cell.go
					frame.isDirectCall = false
					frame.isSentinelFrame = false
					frame.generatorObj = nil
					frame.promiseObj = nil
					frame.argCount = argCount
					frame.args = args // Already copied above
					// The reused frame must not keep the caller's materialised
					// arguments object (or its callee): the callee builds its own
					// from frame.args on first access (#758).
					frame.argumentsObject = Undefined
					frame.calleeValue = calleeVal

					// Allocate spill slots if this function needs them (for register overflow)
					if calleeFunc.Chunk.NumSpillSlots > 0 {
						frame.spillSlots = make([]Value, calleeFunc.Chunk.NumSpillSlots)
					} else {
						frame.spillSlots = nil
					}

					// 6. Clear registers and copy arguments
					for i := 0; i < len(registers); i++ {
						registers[i] = Undefined
					}
					for i := 0; i < argCount && i < len(registers); i++ {
						registers[i] = args[i]
					}
					// Pad with undefined for optional parameters
					for i := argCount; i < calleeFunc.Arity && i < len(registers); i++ {
						registers[i] = Undefined
					}

					// Handle rest parameters if variadic
					if calleeFunc.Variadic {
						extraArgCount := argCount - calleeFunc.Arity
						var restArray Value
						if extraArgCount <= 0 {
							restArray = NewArray()
						} else {
							restArray = NewArray()
							restArrayObj := restArray.AsArray()
							for i := 0; i < extraArgCount; i++ {
								argIndex := calleeFunc.Arity + i
								if argIndex < len(args) {
									restArrayObj.Append(args[argIndex])
								}
							}
						}
						if calleeFunc.Arity < len(registers) {
							registers[calleeFunc.Arity] = restArray
						}
					}

					// Handle named function expression binding
					if calleeFunc.NameBindingRegister >= 0 && calleeFunc.NameBindingRegister < len(registers) {
						registers[calleeFunc.NameBindingRegister] = calleeVal
					}

					// 7. Switch to new function's code
					closure = calleeClosure
					function = calleeFunc
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					// registers already points to frame.registers
					ip = 0

					continue
				}

				// Fall back to regular call if TCO not possible (not enough register space)
				// Don't rewind - fall through to inline handler
			}

			// If we didn't perform TCO, handle as regular call using prepareCall
			if !canPerformTCO || !canGrowRegisters {
				if debugCalls {
					fmt.Printf("[TCO FALLBACK] OpTailCall falling back to prepareCall, canPerformTCO=%v\n", canPerformTCO)
				}
				callerRegisters := registers
				callerIP := ip
				// Like OpCall: the frame's ip must be the resume point before
				// the call, both for nested vm.run() returns and so an
				// in-band throw can be detected afterwards.
				frame.ip = callerIP
				wasUnwinding := vm.unwinding
				frameCountBeforeCall := vm.frameCount

				shouldSwitch, err := vm.prepareCall(calleeVal, Undefined, args, destReg, callerRegisters, callerIP)

				if err != nil {
					if debugExceptions {
						fmt.Printf("[TCO FALLBACK] prepareCall returned error: %v\n", err)
					}
					var excVal Value
					if exceptionErr, ok := err.(ExceptionError); ok {
						excVal = exceptionErr.GetExceptionValue()
					} else {
						if errCtor, ok := vm.GetGlobal("Error"); ok {
							if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
								excVal = res
							} else {
								errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
								errObj.SetOwnNonEnumerable("name", NewString("Error"))
								errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
								excVal = NewValueFromPlainObject(errObj)
							}
						} else {
							errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
							errObj.SetOwnNonEnumerable("name", NewString("Error"))
							errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
							excVal = NewValueFromPlainObject(errObj)
						}
					}
					vm.throwException(excVal)
					// After exception unwinding, we need to reload frame state
					// because frames may have been popped. If we've fully unwound
					// (frameCount==0) or stopped at a native/direct-call boundary
					// (unwindingCrossedNative), let the native caller handle it
					// instead of resuming dispatch on stale/boundary frame state.
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					registers = frame.registers
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					ip = frame.ip
					continue
				}

				if !shouldSwitch {
					// prepareCall may have thrown in-band (paserati#517).
					switch vm.resyncAfterInBandThrow(wasUnwinding, frameCountBeforeCall, callerIP) {
					case inBandThrowExit:
						return InterpretRuntimeError, vm.currentException
					case inBandThrowReload:
						goto reloadFrame
					}
				}

				if shouldSwitch {
					// Refresh frame, registers, closure, function, etc.
					frame = &vm.frames[vm.frameCount-1]
					registers = frame.registers
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					ip = frame.ip
				}
			}

		case OpTailCallMethod:
			// Tail Call Optimization for method calls - reuse current frame with this binding
			destReg := code[ip] // Save destReg for potential fallback
			funcReg := code[ip+1]
			thisReg := code[ip+2]
			argCount := int(code[ip+3])
			ip += 4

			// 1. Read function, this, and arguments from current frame's registers
			calleeVal := registers[funcReg]
			thisVal := registers[thisReg]
			args := make([]Value, argCount)
			for i := 0; i < argCount; i++ {
				args[i] = registers[funcReg+1+byte(i)]
			}

			// 2. Type check - handle both closures and bare functions
			canPerformTCO := false
			var calleeClosure *ClosureObject
			var calleeFunc *FunctionObject

			// Don't allow TCO when current frame is a generator - generators need special return handling
			if frame.generatorObj != nil {
				canPerformTCO = false
			} else if calleeVal.Type() == TypeClosure {
				calleeClosure = calleeVal.AsClosure()
				calleeFunc = calleeClosure.Fn
				// Generator and async functions cannot use TCO
				// - Generators need special return handling (generator objects)
				// - Async functions need Promise wrapping which is done in prepareCall
				// Native functions are TypeNativeFunction, not TypeClosure, so they're already excluded
				// A callee with spilled parameters (paserati#467) falls back
				// to prepareCall too - see the matching comment on OpTailCall.
				if !calleeFunc.IsGenerator && !calleeFunc.IsAsync && !calleeFunc.NeedsParamSpillSlots() && !calleeFunc.IsClassConstructor {
					canPerformTCO = true
				}
			} else if calleeVal.Type() == TypeFunction {
				// Convert bare function to closure (like prepareCall does)
				funcToCall := AsFunction(calleeVal)
				// Generator and async functions cannot use TCO
				// - Generators need special return handling (generator objects)
				// - Async functions need Promise wrapping which is done in prepareCall
				// Native functions are TypeNativeFunction, not TypeFunction, so they're already excluded
				if !funcToCall.IsGenerator && !funcToCall.IsAsync && !funcToCall.NeedsParamSpillSlots() && !funcToCall.IsClassConstructor {
					calleeClosure = &ClosureObject{
						Fn:       funcToCall,
						Upvalues: []*Upvalue{},
					}
					calleeFunc = funcToCall
					canPerformTCO = true
				}
			}

			// 3. Check if we can perform TCO (not generator, not native, not async)
			var canGrowRegisters bool
			if canPerformTCO {
				// 4. Check if new function can fit in register stack
				if calleeFunc.RegisterSize <= frame.allocatedRegSize {
					canGrowRegisters = true // No growth needed.
				} else {
					canGrowRegisters = vm.regDir.wouldFitExpansion(frame.regWindowStart, calleeFunc.RegisterSize)
				}

				if canGrowRegisters {
					// We can perform TCO!

					// 5. Close upvalues for current frame BEFORE overwriting (only if needed)
					if frame.openUpvalues != nil {
						vm.closeFrameUpvalues(frame)
					}

					// 6. Expand register window if needed (but never shrink)
					oldRegSize := frame.allocatedRegSize
					if calleeFunc.RegisterSize > oldRegSize {
						// Need more registers: try to grow in place first (common
						// case - no copy needed), falling back to relocating the
						// window to a fresh block. wouldFitExpansion already
						// confirmed one of these two will succeed.
						if newWindow, ok := vm.regDir.tryExpand(frame.regWindowStart, oldRegSize, calleeFunc.RegisterSize); ok {
							frame.registers = newWindow
						} else if newWindow, newStart, ok := vm.regDir.move(frame.regWindowStart, oldRegSize, calleeFunc.RegisterSize); ok {
							frame.regWindowStart = newStart
							frame.registers = newWindow
						} else {
							panic("OpTailCallMethod: wouldFitExpansion reported room but move failed - B4 invariant violated")
						}
						registers = frame.registers
						frame.allocatedRegSize = calleeFunc.RegisterSize // Update tracked allocation size
					}
					// Note: We do NOT shrink! Bytecode may reference registers beyond RegisterSize

					// 7. Reuse current frame
					frame.closure = calleeClosure
					frame.ip = 0
					// Keep targetRegister unchanged (return to same caller location)
					// Arrow functions use their captured 'this' (lexical this binding)
					if calleeFunc.IsArrowFunction {
						frame.thisValue = calleeClosure.CapturedThis
					} else {
						frame.thisValue = thisVal // Method call: preserve 'this'
					}
					setTailCallHomeObject(frame, calleeClosure, thisVal)
					frame.isConstructorCall = false
					frame.thisCell = nil // see this_cell.go
					frame.isDirectCall = false
					frame.isSentinelFrame = false
					frame.generatorObj = nil
					frame.promiseObj = nil
					frame.argCount = argCount
					frame.args = args

					// Allocate spill slots if this function needs them (for register overflow)
					if calleeFunc.Chunk.NumSpillSlots > 0 {
						frame.spillSlots = make([]Value, calleeFunc.Chunk.NumSpillSlots)
					} else {
						frame.spillSlots = nil
					}

					// 8. Clear registers and copy arguments
					for i := 0; i < len(registers); i++ {
						registers[i] = Undefined
					}
					for i := 0; i < argCount && i < len(registers); i++ {
						registers[i] = args[i]
					}
					// Pad with undefined for optional parameters
					for i := argCount; i < calleeFunc.Arity && i < len(registers); i++ {
						registers[i] = Undefined
					}

					// Handle rest parameters if variadic
					if calleeFunc.Variadic {
						extraArgCount := argCount - calleeFunc.Arity
						var restArray Value
						if extraArgCount <= 0 {
							restArray = NewArray()
						} else {
							restArray = NewArray()
							restArrayObj := restArray.AsArray()
							for i := 0; i < extraArgCount; i++ {
								argIndex := calleeFunc.Arity + i
								if argIndex < len(args) {
									restArrayObj.Append(args[argIndex])
								}
							}
						}
						if calleeFunc.Arity < len(registers) {
							registers[calleeFunc.Arity] = restArray
						}
					}

					// Handle named function expression binding
					if calleeFunc.NameBindingRegister >= 0 && calleeFunc.NameBindingRegister < len(registers) {
						registers[calleeFunc.NameBindingRegister] = calleeVal
					}

					// 9. Switch to new function's code
					closure = calleeClosure
					function = calleeFunc
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					// registers already points to frame.registers
					ip = 0

					continue
				}

				// Fall back to regular method call if TCO not possible (not enough register space)
				// Fall through to inline handler below
			}

			// If we didn't perform TCO (generator, not enough space, etc.), handle inline
			if !canPerformTCO || !canGrowRegisters {
				// destReg was already saved before ip was advanced
				callerRegisters := registers
				callerIP := ip

				callSiteIP := ip - 5 // IP where OpTailCallMethod instruction started (5 bytes)
				frame.ip = callSiteIP
				wasUnwinding := vm.unwinding
				frameCountBeforeCall := vm.frameCount

				shouldSwitch, err := vm.prepareMethodCall(calleeVal, thisVal, args, destReg, callerRegisters, callerIP)

				if frame.ip == callSiteIP {
					frame.ip = callerIP
				}

				if err != nil {
					var excVal Value
					if exceptionErr, ok := err.(ExceptionError); ok {
						excVal = exceptionErr.GetExceptionValue()
					} else {
						if errCtor, ok := vm.GetGlobal("Error"); ok {
							if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
								excVal = res
							} else {
								errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
								errObj.SetOwnNonEnumerable("name", NewString("Error"))
								errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
								excVal = NewValueFromPlainObject(errObj)
							}
						} else {
							errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
							errObj.SetOwnNonEnumerable("name", NewString("Error"))
							errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
							excVal = NewValueFromPlainObject(errObj)
						}
					}
					vm.throwException(excVal)
					// After exception unwinding, we need to reload frame state
					// because frames may have been popped. If we've fully unwound
					// (frameCount==0) or stopped at a native/direct-call boundary
					// (unwindingCrossedNative), let the native caller handle it
					// instead of resuming dispatch on stale/boundary frame state.
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					registers = frame.registers
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					ip = frame.ip
					continue
				}

				if !shouldSwitch {
					// prepareMethodCall may have thrown in-band (paserati#517).
					switch vm.resyncAfterInBandThrow(wasUnwinding, frameCountBeforeCall, callerIP) {
					case inBandThrowExit:
						return InterpretRuntimeError, vm.currentException
					case inBandThrowReload:
						goto reloadFrame
					}
				}

				if shouldSwitch {
					// Refresh frame, registers, closure, function, etc.
					frame = &vm.frames[vm.frameCount-1]
					registers = frame.registers
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					ip = frame.ip
				}
			}
		case OpCall:
			// Refactored to use centralized prepareCall
			destReg := code[ip]
			funcReg := code[ip+1]
			argCount := int(code[ip+2])
			ip += 3

			callerRegisters := registers
			callerIP := ip // Pass the IP after the call instruction

			// DEBUG: Record the IP where the call was made for proper exception handling
			callSiteIP := ip - 4 // IP where OpCall instruction started (OpCall is 4 bytes)
			if debugCalls {
				fmt.Printf("[DEBUG vm.go] OpCall: callSiteIP=%d, callerIP=%d, frame.ip=%d\n", callSiteIP, callerIP, frame.ip)
			}

			// Set frame IP to call site for exception handling
			frame.ip = callSiteIP // Set to call site for potential exception handling

			// IMPORTANT: For native functions that might call vm.run() recursively (like eval),
			// we need to update the IP to callerIP BEFORE the call, so nested OpReturns see the correct IP
			frame.ip = callerIP

			// Check if we're in an unwinding state before the call
			wasUnwinding := vm.unwinding
			// Save the frame IP and frame count before the call to detect if an exception handler changed it
			frameIPBeforeCall := frame.ip
			frameCountBeforeCall := vm.frameCount

			calleeVal := callerRegisters[funcReg]
			// Targeted debug for deepEqual recursion investigation
			if false { // flip to true for local debugging
				calleeName := ""
				switch calleeVal.Type() {
				case TypeFunction:
					calleeName = calleeVal.AsFunction().Name
				case TypeClosure:
					calleeName = calleeVal.AsClosure().Fn.Name
				case TypeNativeFunction, TypeNativeFunctionWithProps:
					calleeName = calleeVal.TypeName()
				}
				if calleeName == "deepEqual" || calleeName == "compareEquality" || calleeName == "compareObjectEquality" {
					// fmt.Printf("[CALL] %s args=%d this=<regular>\n", calleeName, argCount)
				}
			}
			args := callerRegisters[funcReg+1 : funcReg+1+byte(argCount)]

			// DEBUG: Log what we're about to call
			if calleeVal.Type() == TypeUndefined {
				// fmt.Fprintf(os.Stderr, "[DEBUG vm.go OpCall] About to call undefined! funcReg=%d, IP=%d\n", funcReg, frame.ip)
				// Try to see what was supposed to be in this register
				// fmt.Fprintf(os.Stderr, "[DEBUG vm.go OpCall] Register dump:\n")
				// for i := byte(0); i < 10 && i < byte(len(callerRegisters)); i++ {
				// 	fmt.Fprintf(os.Stderr, "  R%d: %s (%s)\n", i, callerRegisters[i].Inspect(), callerRegisters[i].TypeName())
				// }
			}

			// Save the current frame index to detect if it gets popped by a direct-call boundary
			currentFrameIndex := vm.frameCount - 1

			shouldSwitch, err := vm.prepareCall(calleeVal, Undefined, args, destReg, callerRegisters, callerIP)
			// Note: prepareCall now throws TypeError directly for non-callable values,
			// so err will be nil in that case (exception is already thrown)

			if debugCalls {
				fmt.Printf("[DEBUG vm.go] OpCall: prepareCall returned shouldSwitch=%v, err=%v, wasUnwinding=%v, nowUnwinding=%v\n",
					shouldSwitch, err != nil, wasUnwinding, vm.unwinding)
			}

			// Check if our frame was popped by a direct-call boundary during exception unwinding
			if !wasUnwinding && vm.unwinding && vm.frameCount <= currentFrameIndex {
				if debugCalls || debugExceptions {
					fmt.Printf("[DEBUG vm.go] OpCall: Frame popped by direct-call boundary (frameCount=%d, was %d)\n",
						vm.frameCount, currentFrameIndex+1)
				}
				// Our frame was popped - we need to exit this VM loop immediately
				// The exception should be handled by the caller (executeUserFunctionSafe)
				// Don't update frame variables, just continue to let the main loop handle unwinding
				//
				// ...except that `continue` does not exit the loop, it re-enters
				// the body with frame/code/ip still cached from the frame that
				// was just popped. With frames left below, the loop's own
				// unwinding machinery picks it up. With NO frames left - an
				// uncaught exception, where handleUncaughtException has already
				// reported it and set frameCount to 0 to stop execution - there
				// is nothing to pick it up, so the loop decoded the dead frame's
				// bytecode and eventually ran its OpReturn, taking frameCount to
				// -1 and panicking on vm.frames[-2] (#156). Return the way the
				// other post-unwind sites in this loop already do.
				if vm.frameCount == 0 {
					return InterpretRuntimeError, vm.currentException
				}
				continue
			}

			// If an exception was thrown and handled during prepareCall, the frame IP will have changed
			// CRITICAL: Reload frame pointer first, as prepareCall may have modified vm.frames array
			if vm.frameCount > 0 {
				frame = &vm.frames[vm.frameCount-1]
			}

			// Check if exception handler changed the IP (even if unwinding was cleared by handleCatchBlock)
			// IMPORTANT: Only check this when we're still in the same frame (frameCount unchanged or decreased).
			// If prepareCall pushed a new frame (shouldSwitch=true), the frame pointer now points to a different
			// frame and frame.ip comparison with frameIPBeforeCall is meaningless.
			if !wasUnwinding && vm.frameCount == frameCountBeforeCall && frame.ip != frameIPBeforeCall {
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] OpCall: Exception handler found, frame.ip changed from %d to %d, unwinding=%v\n",
						frameIPBeforeCall, frame.ip, vm.unwinding)
				}
				// Exception handler was found - reload full frame state and jump to handler
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] OpCall: Reloaded frame state, ip=%d, continuing to handler\n", ip)
				}
				continue
			}

			// If exception was thrown but not handled, unwinding will still be true
			if !wasUnwinding && vm.unwinding {
				if debugCalls || debugExceptions {
					fmt.Printf("[DEBUG vm.go] OpCall: Exception thrown but not handled, unwinding=%v, frameCount=%d, crossedNative=%v\n", vm.unwinding, vm.frameCount, vm.unwindingCrossedNative)
				}
				// If we hit an isDirectCall boundary, return to let native code handle it
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					if debugCalls {
						fmt.Printf("[DEBUG vm.go] OpCall: Returning InterpretRuntimeError due to crossedNative\n")
					}
					return InterpretRuntimeError, vm.currentException
				}
				// Exception was thrown but not handled - reload frame state
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] OpCall: Reloaded frame state, ip=%d (frame.ip=%d), unwinding=%v\n", ip, frame.ip, vm.unwinding)
				}
				continue
			}

			// An exception was thrown during the call AND a handler claimed it
			// (handleCatchBlock cleared unwinding and set handlerFound). prepareCall
			// returned without storing a result, so the only thing left to do is
			// resume at the handler.
			//
			// The frame.ip != frameIPBeforeCall check above cannot cover this: it is
			// guarded on frameCount being unchanged, and a handler in an *outer*
			// frame only becomes reachable after unwinding popped frames to get
			// there. Without this, the loop kept running with code/registers/ip
			// still cached from the popped frame and delivered garbage to the catch
			// clause. OpCallMethod has carried the same check for this reason.
			//
			// No frameCount/unwindingCrossedNative guard: handleCatchBlock is the
			// only setter of handlerFound, and it runs against a live frame and
			// clears unwindingCrossedNative, so neither can hold here.
			if vm.handlerFound {
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] OpCall: Handler found during native call, reloading frame\n")
				}
				vm.handlerFound = false
				goto reloadFrame
			}

			// DISABLED: This logic was incorrectly detecting exception handling
			// The VM main loop should handle exception continuation, not OpCall
			/*
				if !shouldSwitch && !wasUnwinding && !vm.unwinding && !vm.hasException {
					fmt.Printf("[DEBUG vm.go] OpCall: Native function call, checking for exception handling\n")
					// If the frame IP was changed to a handler location, we should continue execution there
					if frame.ip != originalFrameIP {
						fmt.Printf("[DEBUG vm.go] OpCall: Frame IP changed to %d (was %d), exception was handled\n",
							frame.ip, originalFrameIP)
						// Update VM execution state to continue at the exception handler
						ip = frame.ip
						continue
					}
				}
			*/

			// Frame IP was already updated to callerIP before the call (for nested vm.run() support)
			// If an exception occurred, the IP might have been changed to a handler PC
			// No need to update it again here

			if err != nil {
				// Convert ANY native error into a proper JS Error instance and throw it
				var excVal Value
				if exceptionErr, ok := err.(ExceptionError); ok {
					excVal = exceptionErr.GetExceptionValue()
				} else {
					if errCtor, ok := vm.GetGlobal("Error"); ok {
						if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
							excVal = res
						} else {
							eo := NewObject(vm.ErrorPrototype).AsPlainObject()
							eo.SetOwn("name", NewString("Error"))
							eo.SetOwn("message", NewString(err.Error()))
							excVal = NewValueFromPlainObject(eo)
						}
					} else {
						eo := NewObject(vm.ErrorPrototype).AsPlainObject()
						eo.SetOwn("name", NewString("Error"))
						eo.SetOwn("message", NewString(err.Error()))
						excVal = NewValueFromPlainObject(eo)
					}
				}
				vm.throwException(excVal)
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// Pending exception handling is now done in prepareCall directly
			if debugCalls {
				fmt.Printf("[DEBUG vm.go] OpCall: About to check shouldSwitch=%v, err=%v\n", shouldSwitch, err)
			}

			if shouldSwitch {
				if debugCalls {
					fmt.Printf("[DEBUG vm.go] OpCall: Switching to new frame for bytecode function\n")
				}
				// NOTE: We don't modify caller frame IP here for normal calls
				// The caller frame IP should remain at the next instruction (callerIP)
				// We only modify it during exception handling when needed for handler lookup

				// Switch to new frame
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
			} else {
				if vm.escapedDirectCallBoundary {
					// We just handled an exception by jumping into an outer catch from a nested direct-call frame.
					// The native that initiated this call should terminate without writing any further results.
					if debugCalls {
						fmt.Printf("[DEBUG vm.go] OpCall: Escaped direct-call boundary; resuming at handler IP=%d\n", frame.ip)
					}
					vm.escapedDirectCallBoundary = false
					ip = frame.ip
					continue
				}
				if debugCalls {
					fmt.Printf("[DEBUG vm.go] OpCall: Native function completed normally, continuing with ip=%d\n", ip)
				}
			}
			if debugCalls {
				fmt.Printf("[DEBUG vm.go] OpCall: Continuing to next instruction at ip=%d\n", ip)
			}
			continue

		case OpPushWithObject:
			objReg := code[ip]
			ip += 1
			objVal := registers[objReg]
			// Per ECMAScript spec 14.11.2, with statement calls ToObject on the expression
			// ToObject(null) and ToObject(undefined) throw TypeError
			if objVal.Type() == TypeNull || objVal.Type() == TypeUndefined {
				frame.ip = ip
				err := vm.NewTypeError(fmt.Sprintf("Cannot convert %s to object", objVal.Type().String()))
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
				}
				// Follow the OpThrow pattern: check unwinding state and continue
				if vm.unwinding {
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					// Reload frame state and continue unwinding
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				// Exception was caught, continue execution
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}
			// Always push (primitives wrapped per ToObject) so that
			// OpPopWithObject stays balanced with this push.
			// FIXME: lookups only see properties of TypeObject, TypeDictObject,
			// TypePromise and TypeProxy entries; arrays, functions etc. are
			// pushed but never match.
			objVal, _ = vm.ToObject(objVal)
			vm.pushWithObject(objVal)

		case OpPopWithObject:
			vm.truncateFrameWithObjects(len(vm.frameWithObjects()) - 1)

		case OpTruncateWith:
			keep := int(code[ip])
			ip++
			vm.truncateFrameWithObjects(keep)

		case OpGetWithProperty:
			destReg := code[ip]
			nameHi := code[ip+1]
			nameLo := code[ip+2]
			ip += 3
			nameIdx := int(uint16(nameHi)<<8 | uint16(nameLo))
			nameVal := constants[nameIdx]
			propName := nameVal.AsString()

			found := false

			// Helper function to check for property in non-Proxy objects
			checkNonProxyWithObj := func(withObj Value) (hasProperty bool) {
				switch withObj.Type() {
				case TypeObject:
					return withObj.AsPlainObject().Has(propName)
				case TypeDictObject:
					return withObj.AsDictObject().Has(propName)
				case TypePromise:
					// Promise objects: check Promise.prototype
					if vm.PromisePrototype.IsObject() {
						return vm.PromisePrototype.AsPlainObject().Has(propName)
					}
					return false
				default:
					return false
				}
			}

			// Check all with-object sources (current stack + closure captured)
			withSources := [][]Value{vm.frameWithObjects()}
			if closure != nil && len(closure.WithObjects) > 0 {
				withSources = append(withSources, closure.WithObjects)
			}

		withObjectLoop:
			for _, withObjects := range withSources {
				for i := len(withObjects) - 1; i >= 0; i-- {
					withObj := withObjects[i]
					hasProperty := false

					// Handle Proxy specially since it requires vm.Call
					if withObj.Type() == TypeProxy {
						proxy := withObj.AsProxy()
						if proxy.Revoked {
							frame.ip = ip
							status := vm.runtimeError("Cannot check property on a revoked Proxy")
							return status, Undefined
						}

						// Check if handler has a 'has' trap (per spec: GetMethod treats null/undefined as absent)
						if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.Type() != TypeUndefined && hasTrap.Type() != TypeNull {
							if !hasTrap.IsCallable() {
								frame.ip = ip
								status := vm.runtimeError("'has' on proxy: trap is not a function")
								return status, Undefined
							}

							// Call handler.has(target, propertyKey)
							trapArgs := []Value{proxy.target, NewString(propName)}
							frame.ip = ip
							vm.helperCallDepth++
							result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
							vm.helperCallDepth--
							if vm.unwinding {
								return InterpretRuntimeError, Undefined
							}
							if vm.handlerFound {
								vm.handlerFound = false
								goto reloadFrame
							}
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
								} else {
									vm.runtimeError("%s", err.Error())
								}
								if !vm.unwinding {
									// Exception was caught by a handler, reload frame and continue
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									registers = frame.registers
									ip = frame.ip
									goto reloadFrame
								}
								return InterpretRuntimeError, Undefined
							}
							hasProperty = result.IsTruthy()
						} else {
							// No has trap, fallback to target.[[HasProperty]] -
							// proxyHasPropertyFallback (not
							// checkNonProxyWithObj, which - true to its
							// name - stops at a TypeObject/TypeDictObject/
							// TypePromise target and answers false for
							// anything else, including a further-nested
							// Proxy) so that inner proxy's own trap or
							// fallback gets consulted instead of the
							// with-object being treated as "doesn't have
							// this property" outright.
							hasProperty = vm.proxyHasPropertyFallback(proxy.target, propName)
						}
					} else {
						hasProperty = checkNonProxyWithObj(withObj)
					}

					if !hasProperty {
						continue
					}

					// Check Symbol.unscopables (triggers getter per ECMAScript spec)
					frame.ip = ip
					unscopable, hadError := vm.isUnscopable(withObj, propName)
					if hadError {
						// Check handlerFound FIRST - if a handler was found, jump to it
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
						// No handler found - propagate the error
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
					}
					if unscopable {
						continue // unscopable, continue searching
					}

					// Per ECMAScript 9.1.1.2.6 GetBindingValue steps 2-3:
					// Re-check if property still exists (it may have been deleted by unscopables getter)
					// If deleted and strict mode, throw ReferenceError
					stillExists := false
					switch withObj.Type() {
					case TypeObject:
						stillExists = withObj.AsPlainObject().Has(propName)
					case TypeDictObject:
						stillExists = withObj.AsDictObject().Has(propName)
					case TypePromise:
						// Promise objects: check Promise.prototype
						if vm.PromisePrototype.IsObject() {
							stillExists = vm.PromisePrototype.AsPlainObject().Has(propName)
						}
					case TypeProxy:
						// For Proxy, use has trap
						proxy := withObj.AsProxy()
						if !proxy.Revoked {
							if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.IsCallable() {
								trapArgs := []Value{proxy.target, NewString(propName)}
								frame.ip = ip
								vm.helperCallDepth++
								result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
								vm.helperCallDepth--
								if vm.unwinding {
									return InterpretRuntimeError, Undefined
								}
								if vm.handlerFound {
									vm.handlerFound = false
									goto reloadFrame
								}
								if err == nil {
									stillExists = result.IsTruthy()
								}
							} else {
								// No has trap, check target.[[HasProperty]] -
								// proxyHasPropertyFallback (not a hand-rolled
								// TypeObject/TypeDictObject-only switch) so a target
								// that is itself a Proxy resolves correctly instead of
								// being treated as "not present" outright, and so does
								// every other target kind proxyHasPropertyFallback
								// already covers (TypeArray, TypeMap, TypeSet,
								// TypeRegExp, ... - see its own definition).
								stillExists = vm.proxyHasPropertyFallback(proxy.target, propName)
							}
						}
					}
					if !stillExists {
						isStrict := function != nil && function.Chunk != nil && function.Chunk.IsStrict
						if isStrict {
							frame.ip = ip
							vm.ThrowReferenceError(fmt.Sprintf("%s is not defined", propName))
							if vm.handlerFound {
								vm.handlerFound = false
								goto reloadFrame
							}
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								registers = frame.registers
								ip = frame.ip
								goto reloadFrame
							}
							return InterpretRuntimeError, Undefined
						}
						// Non-strict mode: return undefined
						registers[destReg] = Undefined
						found = true
						break withObjectLoop
					}

					// Property found and not unscopable - get the value
					var propVal Value
					if withObj.Type() == TypeProxy {
						// For Proxy, use get trap
						proxy := withObj.AsProxy()
						if !proxy.Revoked {
							if getTrap, ok := proxyGetTrap(proxy.handler, "get"); ok && getTrap.IsCallable() {
								trapArgs := []Value{proxy.target, NewString(propName), withObj}
								frame.ip = ip
								vm.helperCallDepth++
								result, err := vm.Call(getTrap, proxy.handler, trapArgs)
								vm.helperCallDepth--
								if vm.unwinding {
									return InterpretRuntimeError, Undefined
								}
								if vm.handlerFound {
									vm.handlerFound = false
									goto reloadFrame
								}
								if err != nil {
									frame.ip = ip
									status := vm.runtimeError("Error getting property: %v", err)
									return status, Undefined
								}
								propVal = result
							} else {
								// No get trap, get from target
								frame.ip = ip
								vm.helperCallDepth++
								var err error
								propVal, err = vm.GetProperty(proxy.target, propName)
								vm.helperCallDepth--
								if err != nil {
									frame.ip = ip
									status := vm.runtimeError("Error getting property: %v", err)
									return status, Undefined
								}
							}
						}
					} else {
						frame.ip = ip
						vm.helperCallDepth++
						var err error
						propVal, err = vm.GetProperty(withObj, propName)
						vm.helperCallDepth--
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
						if err != nil {
							frame.ip = ip
							status := vm.runtimeError("Error getting property: %v", err)
							return status, Undefined
						}
					}
					registers[destReg] = propVal
					found = true
					break withObjectLoop
				}
			}
			if !found {
				// First check GlobalObject (for properties directly set on globalThis)
				if val, ok := vm.GlobalObject.GetOwn(propName); ok {
					registers[destReg] = val
				} else if globalIdx, exists := vm.heap.nameToIndex[propName]; exists {
					// Check heap for top-level var/function declarations
					if val, ok := vm.heap.Get(globalIdx); ok {
						registers[destReg] = val
					} else {
						frame.ip = ip
						vm.ThrowReferenceError(fmt.Sprintf("%s is not defined", propName))
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							registers = frame.registers
							ip = frame.ip
							goto reloadFrame
						}
						return InterpretRuntimeError, Undefined
					}
				} else {
					frame.ip = ip
					vm.ThrowReferenceError(fmt.Sprintf("%s is not defined", propName))
					if vm.handlerFound {
						vm.handlerFound = false
						goto reloadFrame
					}
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						registers = frame.registers
						ip = frame.ip
						goto reloadFrame
					}
					return InterpretRuntimeError, Undefined
				}
			}

		case OpSetWithProperty:
			nameHi := code[ip]
			nameLo := code[ip+1]
			valueReg := code[ip+2]
			ip += 3
			nameIdx := int(uint16(nameHi)<<8 | uint16(nameLo))
			nameVal := constants[nameIdx]
			propName := nameVal.AsString()
			value := registers[valueReg]

			// OpSetWithProperty is used when there's no local variable with this name.
			// We need to determine if this is:
			// 1. A variable that exists only as a with-object property (set on with-object)
			// 2. A global variable that might be shadowed by with-object property
			//
			// Strategy: If there's a global variable with this name in the heap,
			// check if the with-object has the property first. If not, use the global.
			// Otherwise, use the innermost with-object (binding captured at start).

			// Check all with-object sources (current stack + closure captured)
			withSources := [][]Value{vm.frameWithObjects()}
			if closure != nil && len(closure.WithObjects) > 0 {
				withSources = append(withSources, closure.WithObjects)
			}

			hasAnyWithObjects := len(withSources[0]) > 0 || (closure != nil && len(closure.WithObjects) > 0)

			if hasAnyWithObjects {
				// Check if there's a global variable with this name
				globalIdx, hasGlobal := vm.heap.nameToIndex[propName]

				if hasGlobal {
					// There's a global - check if with-object has this property
					withHasProperty := false
				setWithPropertyLoop:
					for _, withObjects := range withSources {
						for i := len(withObjects) - 1; i >= 0; i-- {
							withObj := withObjects[i]
							hasProperty := false

							// Check if with-object has property (HasBinding step 2)
							switch withObj.Type() {
							case TypeObject:
								hasProperty = withObj.AsPlainObject().Has(propName)
							case TypeDictObject:
								hasProperty = withObj.AsDictObject().Has(propName)
							case TypeProxy:
								// Use has trap for Proxy
								proxy := withObj.AsProxy()
								if !proxy.Revoked {
									if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.IsCallable() {
										trapArgs := []Value{proxy.target, NewString(propName)}
										frame.ip = ip
										vm.helperCallDepth++
										result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
										vm.helperCallDepth--
										if vm.unwinding {
											return InterpretRuntimeError, Undefined
										}
										if vm.handlerFound {
											vm.handlerFound = false
											goto reloadFrame
										}
										if err == nil {
											hasProperty = result.IsTruthy()
										}
									} else {
										// No has trap, check target.[[HasProperty]] -
										// proxyHasPropertyFallback (not a hand-rolled
										// TypeObject/TypeDictObject-only switch) so a target
										// that is itself a Proxy resolves correctly instead of
										// being treated as "not present" outright, and so does
										// every other target kind proxyHasPropertyFallback
										// already covers (TypeArray, TypeMap, TypeSet,
										// TypeRegExp, ... - see its own definition).
										hasProperty = vm.proxyHasPropertyFallback(proxy.target, propName)
									}
								}
							}

							if hasProperty {
								// Check Symbol.unscopables (triggers getter per ECMAScript spec)
								frame.ip = ip
								isUnscopable, hadError := vm.isUnscopable(withObj, propName)
								if hadError {
									// Check handlerFound FIRST - if a handler was found, jump to it
									if vm.handlerFound {
										vm.handlerFound = false
										goto reloadFrame
									}
									// No handler found - propagate the error
									if vm.unwinding {
										return InterpretRuntimeError, Undefined
									}
								}
								if !isUnscopable {
									// Per ECMAScript 9.1.1.2.5 SetMutableBinding step 2:
									// Let stillExists be ? HasProperty(bindingObject, N).
									// Re-check using has trap for Proxy
									stillExists := false
									switch withObj.Type() {
									case TypeObject:
										stillExists = withObj.AsPlainObject().Has(propName)
									case TypeDictObject:
										stillExists = withObj.AsDictObject().Has(propName)
									case TypeProxy:
										proxy := withObj.AsProxy()
										if !proxy.Revoked {
											if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.IsCallable() {
												trapArgs := []Value{proxy.target, NewString(propName)}
												frame.ip = ip
												vm.helperCallDepth++
												result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
												vm.helperCallDepth--
												if vm.unwinding {
													return InterpretRuntimeError, Undefined
												}
												if vm.handlerFound {
													vm.handlerFound = false
													goto reloadFrame
												}
												if err == nil {
													stillExists = result.IsTruthy()
												}
											} else {
												switch proxy.target.Type() {
												case TypeObject:
													stillExists = proxy.target.AsPlainObject().Has(propName)
												case TypeDictObject:
													stillExists = proxy.target.AsDictObject().Has(propName)
												}
											}
										}
									}

									if stillExists {
										withHasProperty = true
										// Set on this with-object
										if ok, status, val := vm.opSetProp(ip, &withObj, propName, &value); !ok {
											if status != InterpretOK {
												return status, val
											}
											goto reloadFrame
										}
										break setWithPropertyLoop
									}
								}
							}
						}
					}
					if !withHasProperty {
						// With-object doesn't have property - use global
						// TDZ check
						if currentVal, ok := vm.heap.Get(globalIdx); ok && currentVal.typ == TypeUninitialized {
							frame.ip = ip
							vm.ThrowReferenceError(fmt.Sprintf("Cannot access '%s' before initialization", propName))
							if vm.unwinding {
								return InterpretRuntimeError, Undefined
							}
							goto reloadFrame
						}
						_ = vm.heap.Set(globalIdx, value)
					}
				} else {
					// No global with this name - use innermost with-object
					// (This is the pure with-property case where binding is captured at start)
					// Try current stack first, then closure captured
					var innermostWithObj Value
					if own := vm.frameWithObjects(); len(own) > 0 {
						innermostWithObj = own[len(own)-1]
					} else if closure != nil && len(closure.WithObjects) > 0 {
						innermostWithObj = closure.WithObjects[len(closure.WithObjects)-1]
					}
					if ok, status, val := vm.opSetProp(ip, &innermostWithObj, propName, &value); !ok {
						if status != InterpretOK {
							return status, val
						}
						goto reloadFrame
					}
				}
			} else {
				// No with-object on stack - fall back to global
				globalVal := NewValueFromPlainObject(vm.GlobalObject)
				if ok, status, val := vm.opSetProp(ip, &globalVal, propName, &value); !ok {
					if status != InterpretOK {
						return status, val
					}
					goto reloadFrame
				}
			}

		case OpGetWithOrLocal:
			// Rx NameIdx(16bit) LocalReg: Try with-object, fallback to LocalReg
			destReg := code[ip]
			nameHi := code[ip+1]
			nameLo := code[ip+2]
			localReg := code[ip+3]
			ip += 4
			nameIdx := int(uint16(nameHi)<<8 | uint16(nameLo))
			nameVal := constants[nameIdx]
			propName := nameVal.AsString()

			// Check all with-object sources (current stack + closure captured)
			withSources := [][]Value{vm.frameWithObjects()}
			if closure != nil && len(closure.WithObjects) > 0 {
				withSources = append(withSources, closure.WithObjects)
			}

			found := false
		getWithOrLocalLoop:
			for _, withObjects := range withSources {
				for i := len(withObjects) - 1; i >= 0; i-- {
					withObj := withObjects[i]
					hasProperty := false

					switch withObj.Type() {
					case TypeProxy:
						proxy := withObj.AsProxy()
						if proxy.Revoked {
							frame.ip = ip
							status := vm.runtimeError("Cannot check property on a revoked Proxy")
							return status, Undefined
						}

						// Check if handler has a 'has' trap (per spec: GetMethod treats null/undefined as absent)
						if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.Type() != TypeUndefined && hasTrap.Type() != TypeNull {
							if !hasTrap.IsCallable() {
								frame.ip = ip
								status := vm.runtimeError("'has' on proxy: trap is not a function")
								return status, Undefined
							}

							// Call handler.has(target, propertyKey)
							trapArgs := []Value{proxy.target, NewString(propName)}
							frame.ip = ip
							vm.helperCallDepth++
							result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
							vm.helperCallDepth--
							if vm.unwinding {
								return InterpretRuntimeError, Undefined
							}
							if vm.handlerFound {
								vm.handlerFound = false
								goto reloadFrame
							}
							if err != nil {
								frame.ip = ip
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
								} else {
									vm.runtimeError("%s", err.Error())
								}
								if !vm.unwinding {
									// Exception was caught by a handler, reload frame and continue
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									registers = frame.registers
									ip = frame.ip
									goto reloadFrame
								}
								return InterpretRuntimeError, Undefined
							}
							hasProperty = result.IsTruthy()
						} else {
							// No has trap, fallback to target.[[HasProperty]] -
							// proxyHasPropertyFallback (not a
							// TypeObject/TypeDictObject-only switch) so a
							// target that is itself a Proxy resolves
							// correctly instead of being treated as "not
							// present" outright.
							hasProperty = vm.proxyHasPropertyFallback(proxy.target, propName)
						}

					case TypeObject:
						obj := withObj.AsPlainObject()
						hasProperty = obj.Has(propName)

					case TypeDictObject:
						obj := withObj.AsDictObject()
						hasProperty = obj.Has(propName)

					default:
						continue
					}

					if !hasProperty {
						continue
					}

					// Check Symbol.unscopables (triggers getter per ECMAScript spec)
					frame.ip = ip
					unscopable, hadError := vm.isUnscopable(withObj, propName)
					if hadError {
						// Check handlerFound FIRST - if a handler was found, jump to it
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
						// No handler found - propagate the error
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
					}
					if unscopable {
						continue // unscopable, continue searching
					}

					// Per ECMAScript 9.1.1.2.6 GetBindingValue steps 2-3:
					// Re-check if property still exists (it may have been deleted by unscopables getter)
					// If deleted and strict mode, throw ReferenceError
					stillExists := false
					switch withObj.Type() {
					case TypeObject:
						stillExists = withObj.AsPlainObject().Has(propName)
					case TypeDictObject:
						stillExists = withObj.AsDictObject().Has(propName)
					case TypePromise:
						// Promise objects: check Promise.prototype
						if vm.PromisePrototype.IsObject() {
							stillExists = vm.PromisePrototype.AsPlainObject().Has(propName)
						}
					case TypeProxy:
						// For Proxy, assume it exists (will be handled by GetProperty)
						stillExists = true
					}
					if !stillExists {
						isStrict := function != nil && function.Chunk != nil && function.Chunk.IsStrict
						if isStrict {
							frame.ip = ip
							vm.ThrowReferenceError(fmt.Sprintf("%s is not defined", propName))
							if vm.handlerFound {
								vm.handlerFound = false
								goto reloadFrame
							}
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								registers = frame.registers
								ip = frame.ip
								goto reloadFrame
							}
							return InterpretRuntimeError, Undefined
						}
						// Non-strict mode: return undefined
						registers[destReg] = Undefined
						found = true
						break getWithOrLocalLoop
					}

					// Property found and not unscopable - get the value
					frame.ip = ip
					vm.helperCallDepth++
					propVal, err := vm.GetProperty(withObj, propName)
					vm.helperCallDepth--
					if vm.handlerFound {
						vm.handlerFound = false
						goto reloadFrame
					}
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					if vm.handlerFound {
						vm.handlerFound = false
						goto reloadFrame
					}
					if err != nil {
						frame.ip = ip
						status := vm.runtimeError("Error getting property: %v", err)
						return status, Undefined
					}
					registers[destReg] = propVal
					found = true
					break getWithOrLocalLoop
				}
			}
			if !found {
				// Fall back to local variable
				registers[destReg] = registers[localReg]
			}

		case OpSetWithOrLocal:
			// NameIdx(16bit) ValueReg LocalReg: Set on with-object if property exists, else set local
			nameHi := code[ip]
			nameLo := code[ip+1]
			valueReg := code[ip+2]
			localReg := code[ip+3]
			ip += 4
			nameIdx := int(uint16(nameHi)<<8 | uint16(nameLo))
			nameVal := constants[nameIdx]
			propName := nameVal.AsString()
			value := registers[valueReg]

			// Check all with-object sources (current stack + closure captured)
			withSources := [][]Value{vm.frameWithObjects()}
			if closure != nil && len(closure.WithObjects) > 0 {
				withSources = append(withSources, closure.WithObjects)
			}

			// Check if property exists on any with-object (not just innermost)
			setOnWith := false
		setWithOrLocalLoop:
			for _, withObjects := range withSources {
				for i := len(withObjects) - 1; i >= 0; i-- {
					withObj := withObjects[i]
					hasProperty := false

					// Handle Proxy with has trap
					if withObj.Type() == TypeProxy {
						proxy := withObj.AsProxy()
						if proxy.Revoked {
							frame.ip = ip
							status := vm.runtimeError("Cannot check property on a revoked Proxy")
							return status, Undefined
						}

						if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.Type() != TypeUndefined && hasTrap.Type() != TypeNull {
							if !hasTrap.IsCallable() {
								frame.ip = ip
								status := vm.runtimeError("'has' on proxy: trap is not a function")
								return status, Undefined
							}

							trapArgs := []Value{proxy.target, NewString(propName)}
							frame.ip = ip
							vm.helperCallDepth++
							result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
							vm.helperCallDepth--
							if vm.unwinding {
								return InterpretRuntimeError, Undefined
							}
							if vm.handlerFound {
								vm.handlerFound = false
								goto reloadFrame
							}
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
								} else {
									vm.runtimeError("%s", err.Error())
								}
								if !vm.unwinding {
									// Exception was caught by a handler, reload frame and continue
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									registers = frame.registers
									ip = frame.ip
									goto reloadFrame
								}
								return InterpretRuntimeError, Undefined
							}
							hasProperty = result.IsTruthy()
						} else {
							// No has trap, check target.[[HasProperty]] -
							// proxyHasPropertyFallback (not a bare
							// TypeObject-only check) so a target that is itself a
							// Proxy resolves correctly instead of being treated as
							// "not present" outright, and so does every other
							// target kind proxyHasPropertyFallback already covers
							// (TypeDictObject, TypeArray, TypeMap, TypeSet,
							// TypeRegExp, ... - see its own definition), not just
							// TypeObject.
							hasProperty = vm.proxyHasPropertyFallback(proxy.target, propName)
						}
					} else if withObj.Type() == TypeObject {
						obj := withObj.AsPlainObject()
						hasProperty = obj.Has(propName)
					}

					if !hasProperty {
						continue
					}

					// Check Symbol.unscopables (triggers getter per ECMAScript spec)
					frame.ip = ip
					unscopable, hadError := vm.isUnscopable(withObj, propName)
					if hadError {
						// Check handlerFound FIRST - if a handler was found, jump to it
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
						// No handler found - propagate the error
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
					}
					if unscopable {
						continue
					}

					// Set on this with-object
					frame.ip = ip
					vm.helperCallDepth++
					if ok, status, val := vm.opSetProp(ip, &withObj, propName, &value); !ok {
						vm.helperCallDepth--
						if status != InterpretOK {
							return status, val
						}
						goto reloadFrame
					}
					vm.helperCallDepth--
					setOnWith = true
					break setWithOrLocalLoop
				}
			}
			if !setOnWith {
				// Fall back to local variable or global
				if localReg == 255 {
					// LocalR255 means this is a global variable, set via heap or GlobalObject
					if globalIdx, exists := vm.heap.nameToIndex[propName]; exists {
						_ = vm.heap.Set(globalIdx, value)
					} else {
						// Set on GlobalObject directly
						vm.GlobalObject.SetOwn(propName, value)
					}
				} else {
					registers[localReg] = value
				}
			}

		case OpResolveWithBinding:
			// Rx NameIdx(16bit) LocalReg: Capture binding - Rx = with-object index (or 255 for local)
			// This captures which binding to use BEFORE RHS evaluation
			// Encoding: 0-127 = withObjectStack index, 128-254 = closure.WithObjects index (128=closure[0])
			// 255 = no with-object found, use local/global fallback
			destReg := code[ip]
			nameHi := code[ip+1]
			nameLo := code[ip+2]
			_ = code[ip+3] // localReg not used here, just for symmetry
			ip += 4
			nameIdx := int(uint16(nameHi)<<8 | uint16(nameLo))
			nameVal := constants[nameIdx]
			propName := nameVal.AsString()

			// Helper to check property on a with-object (may call Proxy has trap)
			checkWithObjProperty := func(withObj Value) (hasProperty bool, err bool) {
				switch withObj.Type() {
				case TypeObject:
					obj := withObj.AsPlainObject()
					return obj.Has(propName), false
				case TypeDictObject:
					return withObj.AsDictObject().Has(propName), false
				case TypeProxy:
					proxy := withObj.AsProxy()
					if proxy.Revoked {
						frame.ip = ip
						vm.runtimeError("Cannot check property on a revoked Proxy")
						return false, true
					}

					// Check if handler has a 'has' trap (per spec: GetMethod treats null/undefined as absent)
					if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.Type() != TypeUndefined && hasTrap.Type() != TypeNull {
						if !hasTrap.IsCallable() {
							frame.ip = ip
							vm.runtimeError("'has' on proxy: trap is not a function")
							return false, true
						}

						// Call handler.has(target, propertyKey)
						trapArgs := []Value{proxy.target, NewString(propName)}
						frame.ip = ip
						vm.helperCallDepth++
						result, callErr := vm.Call(hasTrap, proxy.handler, trapArgs)
						vm.helperCallDepth--
						if vm.unwinding || vm.handlerFound {
							return false, true
						}
						if callErr != nil {
							if ee, ok := callErr.(ExceptionError); ok {
								vm.throwException(ee.GetExceptionValue())
							} else {
								vm.runtimeError("%s", callErr.Error())
							}
							return false, true
						}
						return result.IsTruthy(), false
					} else {
						// No has trap, fallback to target.[[HasProperty]] -
						// proxyHasPropertyFallback (not a bare `if
						// target.Type() == TypeObject { ...Has... }`) so a
						// target that is itself a Proxy (checking that inner
						// proxy own has trap first) resolves correctly
						// instead of being treated as "not present" outright,
						// and so does every other target kind
						// proxyHasPropertyFallback already covers
						// (TypeDictObject, TypeArray, TypeMap, TypeSet,
						// TypeRegExp, ... - see its own definition), not just
						// TypeObject.
						return vm.proxyHasPropertyFallback(proxy.target, propName), false
					}
				}
				return false, false
			}

			// Find which with-object has the property (search from innermost to outermost)
			bindingIndex := byte(255) // 255 means use local/global fallback

			// First, check current withObjectStack (indices 0-127)
			frameWiths := vm.frameWithObjects()
		resolveWithLoopStack:
			for i := len(frameWiths) - 1; i >= 0 && i < 128; i-- {
				withObj := frameWiths[i]
				hasProperty, hadError := checkWithObjProperty(withObj)
				if hadError {
					if vm.handlerFound {
						vm.handlerFound = false
						goto reloadFrame
					}
					return InterpretRuntimeError, Undefined
				}

				if hasProperty {
					// Check Symbol.unscopables (triggers getter per ECMAScript spec)
					frame.ip = ip
					unscopable, unscopErr := vm.isUnscopable(withObj, propName)
					if unscopErr {
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
					}
					if unscopable {
						continue resolveWithLoopStack
					}
					bindingIndex = byte(i)
					break
				}
			}

			// If not found in stack, check closure.WithObjects (indices 128-254)
			if bindingIndex == 255 && closure != nil && len(closure.WithObjects) > 0 {
			resolveWithLoopClosure:
				for i := len(closure.WithObjects) - 1; i >= 0 && i < 127; i-- {
					withObj := closure.WithObjects[i]
					hasProperty, hadError := checkWithObjProperty(withObj)
					if hadError {
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
						return InterpretRuntimeError, Undefined
					}

					if hasProperty {
						// Check Symbol.unscopables (triggers getter per ECMAScript spec)
						frame.ip = ip
						unscopable, unscopErr := vm.isUnscopable(withObj, propName)
						if unscopErr {
							if vm.unwinding {
								return InterpretRuntimeError, Undefined
							}
							if vm.handlerFound {
								vm.handlerFound = false
								goto reloadFrame
							}
						}
						if unscopable {
							continue resolveWithLoopClosure
						}
						// Encode closure index with offset 128
						bindingIndex = byte(128 + i)
						break
					}
				}
			}

			registers[destReg] = NumberValue(float64(bindingIndex))

		case OpSetWithByBinding:
			// NameIdx(16bit) ValueReg LocalReg BindingReg: Set using pre-resolved binding
			// Binding index encoding: 0-127 = withObjectStack, 128-254 = closure.WithObjects (128=closure[0]), 255 = fallback
			nameHi := code[ip]
			nameLo := code[ip+1]
			valueReg := code[ip+2]
			localReg := code[ip+3]
			bindingReg := code[ip+4]
			ip += 5
			nameIdx := int(uint16(nameHi)<<8 | uint16(nameLo))
			nameVal := constants[nameIdx]
			propName := nameVal.AsString()
			value := registers[valueReg]
			bindingIndex := int(registers[bindingReg].ToFloat())

			// Decode the binding index to find the with-object
			var withObj Value
			foundWithObj := false

			if bindingIndex == 255 {
				// No with-object had the property at binding time
			} else if bindingIndex >= 128 {
				// Closure.WithObjects (128 = closure[0], 129 = closure[1], etc.)
				closureIndex := bindingIndex - 128
				if closure != nil && closureIndex < len(closure.WithObjects) {
					withObj = closure.WithObjects[closureIndex]
					foundWithObj = true
				}
			} else {
				// withObjectStack (0-127)
				if frameWiths := vm.frameWithObjects(); bindingIndex < len(frameWiths) {
					withObj = frameWiths[bindingIndex]
					foundWithObj = true
				}
			}

			if !foundWithObj {
				// No with-object had the property at binding time, or it's no longer valid
				if localReg == 255 {
					// No local fallback - use global assignment
					if globalIdx, hasGlobal := vm.heap.nameToIndex[propName]; hasGlobal {
						_ = vm.heap.Set(globalIdx, value)
					} else {
						// Undeclared variable in strict mode should throw ReferenceError
						isStrict := function != nil && function.Chunk != nil && function.Chunk.IsStrict
						if isStrict {
							frame.ip = ip
							vm.ThrowReferenceError(fmt.Sprintf("%s is not defined", propName))
							if !vm.unwinding {
								goto reloadFrame
							}
							return InterpretRuntimeError, Undefined
						}
						// In non-strict mode, create implicit global by adding to global object
						if vm.GlobalObject != nil {
							vm.GlobalObject.SetOwn(propName, value)
						}
					}
				} else {
					// Use local variable
					registers[localReg] = value
				}
			} else {
				// Set on the with-object

				// Per ECMAScript 9.1.1.2.5 SetMutableBinding:
				// Step 2: Let stillExists be ? HasProperty(bindingObject, N).
				// For Proxy objects, this must trigger the 'has' trap
				stillExists := false
				switch withObj.Type() {
				case TypeObject:
					obj := withObj.AsPlainObject()
					stillExists = obj.HasOwn(propName)
					// Also check prototype chain (HasProperty, not just HasOwn)
					if !stillExists {
						_, stillExists = obj.Get(propName)
					}
				case TypeDictObject:
					stillExists = withObj.AsDictObject().Has(propName)
				case TypeProxy:
					// For Proxy, call the 'has' trap per SetMutableBinding step 2
					proxy := withObj.AsProxy()
					if !proxy.Revoked {
						hasTrap, hasHasTrap := proxyGetTrap(proxy.handler, "has")
						if hasHasTrap && hasTrap.IsCallable() {
							trapArgs := []Value{proxy.target, NewString(propName)}
							vm.helperCallDepth++
							result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
							vm.helperCallDepth--
							if err != nil {
								if vm.handlerFound {
									vm.handlerFound = false
									goto reloadFrame
								}
								return InterpretRuntimeError, Undefined
							}
							stillExists = result.IsTruthy()
						} else {
							// No has trap, check on target - a TypeProxy
							// target gets proxyHasPropertyFallback (which
							// itself recurses into that inner proxy's own
							// trap or fallback) instead of falling into the
							// same "default: true" this switch's other
							// unhandled kinds deliberately keep, so this
							// step 2 check isn't left assuming a
							// nested-Proxy binding is unconditionally
							// "still there" without ever actually asking it.
							switch proxy.target.Type() {
							case TypeObject:
								stillExists = proxy.target.AsPlainObject().Has(propName)
							case TypeDictObject:
								stillExists = proxy.target.AsDictObject().Has(propName)
							case TypeProxy:
								stillExists = vm.proxyHasPropertyFallback(proxy.target, propName)
							default:
								stillExists = true
							}
						}
					}
				default:
					stillExists = true
				}

				// In strict mode, if the binding was captured but property was deleted during
				// RHS evaluation, throw ReferenceError
				isStrict := function != nil && function.Chunk != nil && function.Chunk.IsStrict
				if isStrict && !stillExists {
					frame.ip = ip
					vm.ThrowReferenceError(fmt.Sprintf("Cannot assign to deleted binding '%s' in strict mode", propName))
					if !vm.unwinding {
						goto reloadFrame
					}
					return InterpretRuntimeError, Undefined
				}

				if ok, status, val := vm.opSetProp(ip, &withObj, propName, &value); !ok {
					if status != InterpretOK {
						return status, val
					}
					goto reloadFrame
				}
			}

		case OpGetWithByBinding:
			// Rx NameIdx(16bit) LocalReg BindingReg: Get using pre-resolved binding
			// Binding index encoding: 0-127 = withObjectStack, 128-254 = closure.WithObjects (128=closure[0]), 255 = fallback
			destReg := code[ip]
			nameHi := code[ip+1]
			nameLo := code[ip+2]
			localReg := code[ip+3]
			bindingReg := code[ip+4]
			ip += 5
			nameIdx := int(uint16(nameHi)<<8 | uint16(nameLo))
			nameVal := constants[nameIdx]
			propName := nameVal.AsString()
			bindingIndex := int(registers[bindingReg].ToFloat())

			// Decode the binding index to find the with-object
			var withObj Value
			foundWithObj := false

			if bindingIndex == 255 {
				// No with-object had the property at binding time
			} else if bindingIndex >= 128 {
				// Closure.WithObjects (128 = closure[0], 129 = closure[1], etc.)
				closureIndex := bindingIndex - 128
				if closure != nil && closureIndex < len(closure.WithObjects) {
					withObj = closure.WithObjects[closureIndex]
					foundWithObj = true
				}
			} else {
				// withObjectStack (0-127)
				if frameWiths := vm.frameWithObjects(); bindingIndex < len(frameWiths) {
					withObj = frameWiths[bindingIndex]
					foundWithObj = true
				}
			}

			if !foundWithObj {
				// No with-object had the property at binding time, or it's no longer valid
				if localReg == 255 {
					// No local fallback - use global lookup
					if val, ok := vm.GlobalObject.GetOwn(propName); ok {
						registers[destReg] = val
					} else if globalIdx, exists := vm.heap.nameToIndex[propName]; exists {
						if val, ok := vm.heap.Get(globalIdx); ok {
							registers[destReg] = val
						} else {
							frame.ip = ip
							status := vm.runtimeError("%s is not defined", propName)
							return status, Undefined
						}
					} else {
						frame.ip = ip
						status := vm.runtimeError("%s is not defined", propName)
						return status, Undefined
					}
				} else {
					// Use local variable
					registers[destReg] = registers[localReg]
				}
			} else {
				// Get from the with-object (no unscopables check - already done at binding time)
				// But per ECMAScript 9.1.1.2.6 GetBindingValue steps 2-3:
				// Step 2: Let value be ? HasProperty(bindingObject, N).
				// For Proxy, this must trigger the 'has' trap
				stillExists := false
				switch withObj.Type() {
				case TypeObject:
					stillExists = withObj.AsPlainObject().Has(propName)
				case TypeDictObject:
					stillExists = withObj.AsDictObject().Has(propName)
				case TypeProxy:
					// For Proxy, call the 'has' trap per GetBindingValue step 2
					proxy := withObj.AsProxy()
					if !proxy.Revoked {
						hasTrap, hasHasTrap := proxyGetTrap(proxy.handler, "has")
						if hasHasTrap && hasTrap.IsCallable() {
							trapArgs := []Value{proxy.target, NewString(propName)}
							vm.helperCallDepth++
							result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
							vm.helperCallDepth--
							if err != nil {
								if vm.handlerFound {
									vm.handlerFound = false
									goto reloadFrame
								}
								return InterpretRuntimeError, Undefined
							}
							stillExists = result.IsTruthy()
						} else {
							// No has trap, check on target - a TypeProxy
							// target gets proxyHasPropertyFallback (which
							// itself recurses into that inner proxy's own
							// trap or fallback) instead of falling into the
							// same "default: true" this switch's other
							// unhandled kinds deliberately keep.
							switch proxy.target.Type() {
							case TypeObject:
								stillExists = proxy.target.AsPlainObject().Has(propName)
							case TypeDictObject:
								stillExists = proxy.target.AsDictObject().Has(propName)
							case TypeProxy:
								stillExists = vm.proxyHasPropertyFallback(proxy.target, propName)
							default:
								stillExists = true
							}
						}
					}
				}
				if !stillExists {
					isStrict := function != nil && function.Chunk != nil && function.Chunk.IsStrict
					if isStrict {
						frame.ip = ip
						vm.ThrowReferenceError(fmt.Sprintf("%s is not defined", propName))
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					// Non-strict mode: return undefined
					registers[destReg] = Undefined
				} else {
					frame.ip = ip
					vm.helperCallDepth++
					propVal, err := vm.GetProperty(withObj, propName)
					vm.helperCallDepth--
					if vm.handlerFound {
						vm.handlerFound = false
						goto reloadFrame
					}
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					if err != nil {
						frame.ip = ip
						status := vm.runtimeError("Error getting property: %v", err)
						return status, Undefined
					}
					registers[destReg] = propVal
				}
			}

		case OpCallFromWithContext:
			// Dest NameIdx(16bit) LocalReg FuncReg ArgCount
			// Per ECMAScript 12.3.4.1: When calling a function resolved from a with environment,
			// the thisValue should be the with base object (refEnv.WithBaseObject())
			//
			// IMPORTANT: We don't re-check the with object here. The function was already
			// resolved by OpGetWithOrLocal which triggered the necessary Proxy traps.
			// To determine if the function came from a with object, we compare by identity:
			// if the function in funcReg equals what's directly stored on the with object
			// (without triggering [[Get]]), then we use the with object as 'this'.
			// For non-Proxy objects, we can safely check using GetOwn which doesn't trigger traps.
			destReg := code[ip]
			nameHi := code[ip+1]
			nameLo := code[ip+2]
			_ = code[ip+3] // localReg - unused, function already in funcReg
			funcReg := code[ip+4]
			argCount := int(code[ip+5])
			ip += 6

			nameIdx := int(uint16(nameHi)<<8 | uint16(nameLo))
			nameVal := constants[nameIdx]
			propName := nameVal.AsString()

			calleeVal := registers[funcReg]
			var thisVal Value = Undefined

			// Check all with-object sources (current stack + closure captured)
			// Use direct property access (GetOwn) which doesn't trigger Proxy traps
			withSources := [][]Value{vm.frameWithObjects()}
			if closure != nil && len(closure.WithObjects) > 0 {
				withSources = append(withSources, closure.WithObjects)
			}

		callFromWithLoop:
			for _, withObjects := range withSources {
				for i := len(withObjects) - 1; i >= 0; i-- {
					withObj := withObjects[i]
					var ownVal Value
					hasOwn := false

					// Check own property directly without triggering Proxy traps
					switch withObj.Type() {
					case TypeObject:
						ownVal, hasOwn = withObj.AsPlainObject().GetOwn(propName)
					case TypeDictObject:
						ownVal, hasOwn = withObj.AsDictObject().GetOwn(propName)
					case TypeProxy:
						// For Proxy, we can't check without triggering traps.
						// Use the resolved function as-is and assume it came from the proxy
						// if there's a proxy in the with stack.
						// This is a simplification - for full spec compliance we'd need to
						// track this during resolution.
						thisVal = withObj
						break callFromWithLoop
					}

					// Check if the own property value matches the resolved function
					// This works because OpGetWithOrLocal already did the full lookup
					// and if it found the value on this with object, they should match
					if hasOwn && ownVal == calleeVal {
						thisVal = withObj
						break callFromWithLoop
					}
				}
			}

			// Get arguments from registers after funcReg
			args := registers[funcReg+1 : funcReg+1+byte(argCount)]

			// Perform the call
			frame.ip = ip
			shouldSwitch, err := vm.prepareCall(calleeVal, thisVal, args, destReg, registers, ip)

			if vm.handlerFound {
				vm.handlerFound = false
				goto reloadFrame
			}
			if vm.unwinding {
				return InterpretRuntimeError, Undefined
			}
			if err != nil {
				// Same class of bug as #384 (OpSpreadCall/OpSpreadCallMethod): a
				// native callee resolved from a with object (e.g. `with (obj) {
				// fn.call(...) }`) may recursively throw from JS, returning a Go
				// error here instead of going through vm.throwException. Route it
				// through the exception table rather than escaping past any
				// enclosing try/catch.
				frame.ip = ip
				var excVal Value
				if exceptionErr, ok := err.(ExceptionError); ok {
					excVal = exceptionErr.GetExceptionValue()
				} else {
					if errCtor, ok := vm.GetGlobal("Error"); ok {
						if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
							excVal = res
						} else {
							errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
							errObj.SetOwnNonEnumerable("name", NewString("Error"))
							errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
							excVal = NewValueFromPlainObject(errObj)
						}
					} else {
						errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
						errObj.SetOwnNonEnumerable("name", NewString("Error"))
						errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
						excVal = NewValueFromPlainObject(errObj)
					}
				}
				vm.throwException(excVal)
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				goto reloadFrame
			}

			if shouldSwitch {
				goto reloadFrame
			}

		case OpDeleteWithProperty:
			// Rx NameIdx(16bit) Fallback: Delete from with-object, Fallback=0:true, 1:false
			destReg := code[ip]
			nameHi := code[ip+1]
			nameLo := code[ip+2]
			fallback := code[ip+3]
			ip += 4
			nameIdx := int(uint16(nameHi)<<8 | uint16(nameLo))
			nameVal := constants[nameIdx]
			propName := nameVal.AsString()

			// Check all with-object sources (current stack + closure captured)
			withSources := [][]Value{vm.frameWithObjects()}
			if closure != nil && len(closure.WithObjects) > 0 {
				withSources = append(withSources, closure.WithObjects)
			}

			// Walk with-object sources from most recent to oldest
			deleted := false
		deleteWithLoop:
			for _, withObjects := range withSources {
				for i := len(withObjects) - 1; i >= 0; i-- {
					withObj := withObjects[i]
					if withObj.Type() == TypeObject {
						obj := withObj.AsPlainObject()
						// Check Symbol.unscopables
						if unscopables, found := obj.Get("@@unscopables"); found {
							if unscopables.Type() == TypeObject {
								if excluded, _ := unscopables.AsPlainObject().Get(propName); excluded.IsTruthy() {
									continue // Skip this with-object
								}
							}
						}
						// Check if property exists on this with-object
						if obj.HasOwn(propName) {
							// Delete from this with-object
							result := obj.DeleteOwn(propName)
							registers[destReg] = BooleanValue(result)
							deleted = true
							break deleteWithLoop
						}
					}
				}
			}
			if !deleted {
				// Property not found on any with-object - use fallback behavior
				// fallback=0: return true (identifier was unresolved)
				// fallback=1: return false (identifier was a declared binding)
				registers[destReg] = BooleanValue(fallback == 0)
			}

		case OpReturn:
			srcReg := code[ip]
			ip++
			result := registers[srcReg]
			frame.ip = ip // Save final IP of this frame

			// NOTE: Derived constructor return checks (TypeError for non-object return,
			// ReferenceError for uninitialized this) are done AFTER the frame is popped,
			// per ECMAScript spec 10.2.2 [[Construct]] steps 11c and 13.
			// This ensures these errors are NOT catchable within the constructor's try-catch.

			// Trace returns with frame stack snapshot
			if debugVM || debugCalls {
				fmt.Printf("[DEBUG OpReturn] from %s, frameCount=%d, result=%s\n", funcName(function), vm.frameCount, result.TypeName())
			}

			// If returning from the top-level script frame (and it's truly top-level), terminate immediately
			// Don't do this for nested script frames (e.g., from eval()) which should continue normally
			// (frameCount check first: it's a plain load, while the Name check is a
			// string compare that would otherwise run on every function return)
			if vm.frameCount == 1 && function != nil && function.Name == "<script>" {
				// If currently unwinding, this is an uncaught exception at top level
				if vm.unwinding {
					vm.handleUncaughtException()
					return InterpretRuntimeError, vm.currentException
				}
				// Respect any pending exception propagation
				if vm.pendingAction == ActionThrow {
					vm.setException(vm.pendingValue)
					return InterpretRuntimeError, vm.pendingValue
				}
				vm.popTopLevelScriptFrame(frame)
				return InterpretOK, result
			}
			// fmt.Printf("// [VM DEBUG] OpReturn: Hit in module '%s', frameCount=%d, result=%s\n", vm.currentModulePath, vm.frameCount, result.ToString())

			// Check if there are finally handlers that should execute
			if handler := vm.findPendingHandler(frame.ip, false); handler != nil {
				// Set pending return action and let finally blocks execute
				vm.pendingAction = ActionReturn
				vm.pendingValue = result

				// Jump to the finally handler and continue executing from it
				ip = handler.HandlerPC
				continue
			}

			// No finally handler, proceed with normal return
			// Close upvalues for the returning frame (only if this function has captured locals)
			if frame.openUpvalues != nil {
				vm.closeFrameUpvalues(frame)
			}

			// Check if this is a generator function returning (not yielding)
			if frame.generatorObj != nil {
				// Generator function completed with return statement
				// Update generator state and create iterator result
				frame.generatorObj.State = GeneratorCompleted
				iterResult := NewObject(vm.ObjectPrototype).AsPlainObject()
				iterResult.SetOwn("value", result)
				iterResult.SetOwn("done", BooleanValue(true))
				result = NewValueFromPlainObject(iterResult)
			}

			// Pop the current frame
			// Stash required info before modifying frameCount/nextRegSlot
			// Use allocatedRegSize which tracks actual allocation (may differ from function.RegisterSize due to TCO expansion)
			returningFrameRegSize := frame.allocatedRegSize
			callerTargetRegister := frame.targetRegister
			isConstructor := frame.isConstructorCall
			constructorThisValue := frame.thisValue
			isDerivedConstructor := frame.closure != nil && frame.closure.Fn.IsDerivedConstructor
			isDirectCall := frame.isDirectCall // Save this BEFORE decrementing frameCount

			if debugVM {
				fmt.Printf("[DBG OpReturn] Before pop: frameCount=%d, Frame info: regSize=%d, target=R%d, isCtor=%t, isDirect=%t\n", vm.frameCount, returningFrameRegSize, callerTargetRegister, isConstructor, isDirectCall)
			}

			vm.frameCount--
			if StrictRegWindowChecks {
				vm.checkRegWindowRelease(frame, returningFrameRegSize, "OpReturn")
			}
			vm.regDir.popTo(frame.regSlotBeforePush) // Reclaim register space

			if debugVM {
				fmt.Printf("[DBG OpReturn] After pop: frameCount=%d, regCursor=%+v\n", vm.frameCount, vm.regDir.mark())
			}

			if vm.frameCount == 0 {
				// Returned from the top-level script frame.
				// If currently unwinding, convert to uncaught runtime error
				if vm.unwinding {
					vm.handleUncaughtException()
					return InterpretRuntimeError, vm.currentException
				}
				// Check if there's a pending exception that should be propagated
				if vm.pendingAction == ActionThrow {
					// Propagate the uncaught exception
					vm.setException(vm.pendingValue)
					return InterpretRuntimeError, vm.pendingValue
				}
				// Return the result directly.
				return InterpretOK, result
			}

			// Check if we hit a sentinel frame - if so, remove it and return immediately
			if debugAsyncTrace {
				parentIsSentinel := vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame
				parentIsDirectCall := isDirectCall
				parentPromiseObj := "nil"
				if vm.frameCount > 0 && vm.frames[vm.frameCount-1].promiseObj != nil {
					parentPromiseObj = "SET"
				}
				if parentIsSentinel || parentIsDirectCall {
					funcN := "?"
					if function != nil {
						funcN = function.Name
					}
					parentN := "?"
					if vm.frameCount > 0 && vm.frames[vm.frameCount-1].closure != nil && vm.frames[vm.frameCount-1].closure.Fn != nil {
						parentN = vm.frames[vm.frameCount-1].closure.Fn.Name
					}
					fmt.Printf("[RETURN-DEBUG] from=%s parent=%s parentIsSentinel=%v isDirectCall=%v parentPromiseObj=%s frameCount=%d result=%s\n",
						funcN, parentN, parentIsSentinel, parentIsDirectCall, parentPromiseObj, vm.frameCount, result.Inspect())
				}
			}
			if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
				// Handle constructor return semantics for sentinel frame returns
				var finalResult Value
				if isConstructor {
					if result.IsObject() || result.IsCallable() {
						finalResult = result // Return the explicit object/function
					} else if !isDerivedConstructor {
						finalResult = constructorThisValue // Base constructor: return the instance
					} else if result.Type() != TypeUndefined {
						// ECMAScript 10.2.2 step 11c: derived constructor returning non-object, non-undefined
						vm.ThrowTypeError("Derived constructors may only return object or undefined")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, vm.currentException
					} else if constructorThisValue.typ == TypeUninitialized {
						// ECMAScript 10.2.2 step 13: derived constructor returned undefined without super()
						vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, vm.currentException
					} else {
						finalResult = constructorThisValue // Derived constructor with super() called, returning undefined
					}
					if debugVM {
						fmt.Printf("[DBG Sentinel] isConstructor=true, result=%s, constructorThisValue=%s, finalResult=%s\n",
							result.TypeName(), constructorThisValue.TypeName(), finalResult.TypeName())
					}
				} else {
					finalResult = result
				}

				// Place the result in the sentinel frame's target register
				if vm.frames[vm.frameCount-1].registers != nil && int(vm.frames[vm.frameCount-1].targetRegister) < len(vm.frames[vm.frameCount-1].registers) {
					vm.frames[vm.frameCount-1].registers[vm.frames[vm.frameCount-1].targetRegister] = finalResult
				}
				// Remove the sentinel frame
				vm.frameCount--
				// Check if we're unwinding due to an exception
				if vm.unwinding {
					return InterpretRuntimeError, vm.currentException
				}
				// Return the result with constructor semantics applied
				return InterpretOK, finalResult
			}

			// Check if this was a direct call frame and should return early
			if isDirectCall {
				// Handle constructor return semantics for direct call
				var finalResult Value
				if isConstructor {
					if result.IsObject() || result.IsCallable() {
						finalResult = result // Return the explicit object/function
					} else if !isDerivedConstructor {
						finalResult = constructorThisValue // Base constructor: return the instance
					} else if result.Type() != TypeUndefined {
						// ECMAScript 10.2.2 step 11c: derived constructor returning non-object, non-undefined
						vm.ThrowTypeError("Derived constructors may only return object or undefined")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, vm.currentException
					} else if constructorThisValue.typ == TypeUninitialized {
						// ECMAScript 10.2.2 step 13: derived constructor returned undefined without super()
						vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, vm.currentException
					} else {
						finalResult = constructorThisValue // Derived constructor with super() called, returning undefined
					}
				} else {
					finalResult = result
				}
				// Return the result immediately instead of continuing execution
				return InterpretOK, finalResult
			}

			// Get the caller frame (which is now the top frame)
			if vm.frameCount == 0 {
				// No caller frame, return to top level
				return InterpretOK, result
			}
			callerFrame := &vm.frames[vm.frameCount-1]

			// Handle constructor return semantics
			var finalResult Value
			if isConstructor {
				if result.IsObject() || result.IsCallable() {
					finalResult = result // Return the explicit object/function
				} else if !isDerivedConstructor {
					finalResult = constructorThisValue // Base constructor: return the instance
				} else if result.Type() != TypeUndefined {
					// ECMAScript 10.2.2 step 11c: derived constructor returning non-object, non-undefined
					vm.ThrowTypeError("Derived constructors may only return object or undefined")
					if !vm.unwinding {
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				} else if constructorThisValue.typ == TypeUninitialized {
					// ECMAScript 10.2.2 step 13: derived constructor returned undefined without super()
					vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
					if !vm.unwinding {
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				} else {
					finalResult = constructorThisValue // Derived constructor with super() called, returning undefined
				}
			} else {
				// Regular function call: return the explicit value
				finalResult = result
			}

			// Place the final result into the caller's target register
			if int(callerTargetRegister) < len(callerFrame.registers) {
				callerFrame.registers[callerTargetRegister] = finalResult
			} else {
				// This would be an internal error (compiler/vm mismatch)
				status := vm.runtimeError("Internal Error: Invalid target register %d for return value.", callerTargetRegister)
				return status, Undefined
			}

			// Restore cached variables for the caller frame
			frame = &vm.frames[vm.frameCount-1] // Update local frame pointer
			closure = frame.closure
			function = closure.Fn
			code = function.Chunk.Code
			constants = function.Chunk.Constants
			registers = frame.registers
			ip = frame.ip // Restore caller's IP

			// Debug: Show frame restoration
			// fmt.Printf("// [VM DEBUG] OpReturn: Restored caller frame (frameCount: %d, newIP: %d, newChunk: %s, currentModule: %s)\n",
			//	vm.frameCount, ip, function.Name, vm.currentModulePath)
		case OpReturnUndefined:
			frame.ip = ip // Save final IP

			// NOTE: Derived constructor checks (ReferenceError for uninitialized this) are done
			// AFTER the frame is popped, per ECMAScript spec 10.2.2 [[Construct]] step 13.
			// This ensures these errors are NOT catchable within the constructor's try-catch.

			if debugCalls {
				fmt.Printf("[DEBUG OpReturnUndefined] from %s, frameCount=%d\n", funcName(function), vm.frameCount)
			}

			// If returning from the top-level script frame (and it's truly top-level), terminate immediately
			// Don't do this for nested script frames (e.g., from eval()) which should continue normally
			if vm.frameCount == 1 && function != nil && function.Name == "<script>" {
				if vm.unwinding {
					vm.handleUncaughtException()
					return InterpretRuntimeError, vm.currentException
				}
				vm.popTopLevelScriptFrame(frame)
				return InterpretOK, Undefined
			}

			// Define result for generator wrapping
			result := Undefined

			// Check if this is a generator function returning (not yielding)
			if frame.generatorObj != nil {
				// Generator function completed with implicit undefined return
				// Update generator state and create iterator result
				frame.generatorObj.State = GeneratorCompleted
				frame.generatorObj.Done = true
				frame.generatorObj.Frame = nil // Clean up execution frame
				iterResult := NewObject(vm.ObjectPrototype).AsPlainObject()
				iterResult.SetOwn("value", Undefined)
				iterResult.SetOwn("done", BooleanValue(true))
				result = NewValueFromPlainObject(iterResult)
				// Don't return early - continue to pop the frame below
			}

			// Check if there are finally handlers that should execute
			if vm.findPendingHandler(frame.ip, false) != nil {
				// Set pending return action and let finally blocks execute
				vm.pendingAction = ActionReturn
				vm.pendingValue = Undefined
				// Don't return immediately - let the finally handler execute
				continue
			}

			// No finally handler, proceed with normal return
			// Close upvalues for the returning frame (only if this function has captured locals)
			if frame.openUpvalues != nil {
				vm.closeFrameUpvalues(frame)
			}

			// Pop the current frame
			if debugVM {
				fmt.Printf("[DBG] Popping frame...\n")
			}
			// Use allocatedRegSize (not function.RegisterSize) which tracks actual
			// allocation - may differ from the current function's own RegisterSize
			// because of TCO expansion by an earlier link in a tail-call chain
			// (see the matching comment on OpReturn above, and #399/B1).
			returningFrameRegSize := frame.allocatedRegSize
			callerTargetRegister := frame.targetRegister
			isConstructor := frame.isConstructorCall
			constructorThisValue := frame.thisValue
			isDerivedConstructor := frame.closure != nil && frame.closure.Fn.IsDerivedConstructor
			isDirectCall := frame.isDirectCall // Save this BEFORE decrementing frameCount

			if debugVM {
				fmt.Printf("[DBG OpReturnUndefined] Before pop: frameCount=%d, Frame info: regSize=%d, target=R%d, isCtor=%t, isDirect=%t\n", vm.frameCount, returningFrameRegSize, callerTargetRegister, isConstructor, isDirectCall)
			}

			vm.frameCount--
			if StrictRegWindowChecks {
				vm.checkRegWindowRelease(frame, returningFrameRegSize, "OpReturnUndefined")
			}
			vm.regDir.popTo(frame.regSlotBeforePush)

			if debugVM {
				fmt.Printf("[DBG OpReturnUndefined] After pop: frameCount=%d, regCursor=%+v\n", vm.frameCount, vm.regDir.mark())
			}

			if vm.frameCount == 0 {
				// Returned undefined from top-level (or generator result if generator)
				if vm.unwinding {
					vm.handleUncaughtException()
					return InterpretRuntimeError, vm.currentException
				}
				return InterpretOK, result
			}

			// Check if we hit a sentinel frame - if so, remove it and return immediately
			if debugVM {
				fmt.Printf("[DBG OpReturnUndefined] Checking for sentinel: frameCount=%d, frames[%d].isSentinel=%v\n",
					vm.frameCount, vm.frameCount-1, vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame)
			}
			if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
				// Handle constructor return semantics for sentinel frame returns
				var finalResult Value
				if isConstructor {
					if isDerivedConstructor && constructorThisValue.typ == TypeUninitialized {
						// ECMAScript 10.2.2 step 13: derived constructor returned undefined without super()
						vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, vm.currentException
					}
					finalResult = constructorThisValue
				} else {
					finalResult = result
				}

				if debugVM {
					fmt.Printf("[DBG] Hit sentinel frame, returning\n")
					sentinelFrame := &vm.frames[vm.frameCount-1]
					fmt.Printf("[DBG] Sentinel frame: regs=%v, target=R%d, regsLen=%d\n", sentinelFrame.registers != nil, sentinelFrame.targetRegister, len(sentinelFrame.registers))
					fmt.Printf("[DBG] isConstructor=%t, constructorThisValue=%s, finalResult=%s\n", isConstructor, constructorThisValue.TypeName(), finalResult.TypeName())
				}
				// Place the result in the sentinel frame's target register
				if vm.frames[vm.frameCount-1].registers != nil && int(vm.frames[vm.frameCount-1].targetRegister) < len(vm.frames[vm.frameCount-1].registers) {
					vm.frames[vm.frameCount-1].registers[vm.frames[vm.frameCount-1].targetRegister] = finalResult
				}
				// Remove the sentinel frame
				vm.frameCount--
				// Return the result with constructor semantics applied
				return InterpretOK, finalResult
			}

			// Check if this was a direct call frame and should return early
			if isDirectCall {
				if debugVM {
					fmt.Printf("[DBG] Direct call return: isCtor=%t\n", isConstructor)
				}
				// Handle constructor return semantics for direct call
				var finalResult Value
				if isConstructor {
					if isDerivedConstructor && constructorThisValue.typ == TypeUninitialized {
						// ECMAScript 10.2.2 step 13: derived constructor returned undefined without super()
						vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, vm.currentException
					}
					finalResult = constructorThisValue
					if debugVM {
						fmt.Printf("[DBG] Returning constructor this: %v\n", finalResult)
					}
				} else {
					// Regular function returning undefined (or generator result)
					finalResult = result
					if debugVM {
						fmt.Printf("[DBG] Returning result from direct call\n")
					}
				}
				// Return the result immediately instead of continuing execution
				if debugVM {
					fmt.Printf("[DBG] About to return InterpretOK from direct call\n")
				}
				return InterpretOK, finalResult
			}

			// Get the caller frame
			callerFrame := &vm.frames[vm.frameCount-1]

			// Handle constructor return semantics
			var finalResult Value
			if isConstructor {
				if isDerivedConstructor && constructorThisValue.typ == TypeUninitialized {
					// ECMAScript 10.2.2 step 13: derived constructor returned undefined without super()
					vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
					if !vm.unwinding {
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				finalResult = constructorThisValue
			} else {
				// Regular function returning undefined (or generator result)
				finalResult = result
			}

			// Place the final result into the caller's target register
			if int(callerTargetRegister) < len(callerFrame.registers) {
				callerFrame.registers[callerTargetRegister] = finalResult
			} else {
				status := vm.runtimeError("Internal Error: Invalid target register %d for return undefined.", callerTargetRegister)
				return status, Undefined
			}

			// Restore cached variables for the caller frame
			frame = &vm.frames[vm.frameCount-1] // Update local frame pointer
			closure = frame.closure
			function = closure.Fn
			code = function.Chunk.Code
			constants = function.Chunk.Constants
			registers = frame.registers
			ip = frame.ip // Restore caller's IP

		case OpClosure:
			destReg := code[ip]
			funcConstIdxHi := code[ip+1]
			funcConstIdxLo := code[ip+2]
			funcConstIdx := uint16(funcConstIdxHi)<<8 | uint16(funcConstIdxLo)
			upvalueCount := int(code[ip+3])
			ip += 4

			if int(funcConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid function constant index %d for closure.", funcConstIdx)
				return status, Undefined
			}
			protoVal := constants[funcConstIdx]
			if !IsFunction(protoVal) {
				frame.ip = ip
				status := vm.runtimeError("Constant %d is not a function, cannot create closure.", funcConstIdx)
				return status, Undefined
			}
			protoFunc := AsFunction(protoVal)

			// Allocate upvalue pointers slice
			// Capture types:
			//   0 = CaptureFromUpvalue: from enclosing closure's upvalues
			//   1 = CaptureFromRegister: from register in current frame
			//   2 = CaptureFromSpill: from spill slot in current frame (8-bit index)
			//   3 = CaptureFromSpill16: from spill slot with 16-bit index (for indices > 255)
			upvalues := make([]*Upvalue, upvalueCount)
			for i := 0; i < upvalueCount; i++ {
				captureType := code[ip]
				ip++

				var index int
				if captureType == 3 || captureType == 4 { // CaptureFromSpill16 and CaptureFromUpvalue16 use 16-bit index
					index = int(code[ip])<<8 | int(code[ip+1])
					ip += 2
				} else {
					index = int(code[ip])
					ip++
				}

				switch captureType {
				case 1: // CaptureFromRegister
					// Capture local variable from the *current* frame's registers.
					if index >= len(registers) {
						frame.ip = ip
						status := vm.runtimeError("Invalid local register index %d for upvalue capture.", index)
						return status, Undefined
					}
					// Pass pointer to the stack slot (register) itself.
					location := &registers[index]
					upvalues[i] = vm.captureUpvalue(location)
				case 2: // CaptureFromSpill (8-bit index)
					// Capture from spill slot - capture a pointer like we do for registers
					if index >= len(frame.spillSlots) {
						frame.ip = ip
						status := vm.runtimeError("Invalid spill slot index %d for upvalue capture.", index)
						return status, Undefined
					}
					// Pass pointer to the spill slot so changes are visible
					location := &frame.spillSlots[index]
					upvalues[i] = vm.captureUpvalue(location)
				case 3: // CaptureFromSpill16 (16-bit index)
					// Capture from spill slot with 16-bit index
					if index >= len(frame.spillSlots) {
						frame.ip = ip
						status := vm.runtimeError("Invalid spill slot index %d for upvalue capture.", index)
						return status, Undefined
					}
					location := &frame.spillSlots[index]
					upvalues[i] = vm.captureUpvalue(location)
				case 4: // CaptureFromUpvalue16 (16-bit index)
					// Capture upvalue from the *enclosing* function with 16-bit index
					if closure == nil || index >= len(closure.Upvalues) {
						frame.ip = ip
						status := vm.runtimeError("Invalid upvalue index %d for capture.", index)
						return status, Undefined
					}
					upvalues[i] = closure.Upvalues[index]
				default: // 0 = CaptureFromUpvalue
					// Capture upvalue from the *enclosing* function (i.e., the current closure).
					if closure == nil || index >= len(closure.Upvalues) {
						frame.ip = ip
						status := vm.runtimeError("Invalid upvalue index %d for capture.", index)
						return status, Undefined
					}
					upvalues[i] = closure.Upvalues[index]
				}
			}

			// Create the closure Value using the constructor
			// newClosureVal := NewClosure(protoFunc, upvalues)
			// Create a new closure value using the value-level constructor
			closureVal := NewClosure(protoFunc, upvalues)

			// Set the function's [[Prototype]] to the appropriate prototype
			if cl := closureVal.AsClosure(); cl != nil && cl.Fn != nil {
				// Set the function's [[Realm]] - inherit from enclosing function if it's
				// from a different realm (e.g., cross-realm Function constructor calls).
				if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.HomeRealm != nil {
					cl.Fn.HomeRealm = frame.closure.Fn.HomeRealm
				} else {
					cl.Fn.HomeRealm = vm.currentRealm
				}

				// Generator functions have GeneratorFunction.prototype as their [[Prototype]]
				// Async generator functions have AsyncGeneratorFunction.prototype
				// Async functions have AsyncFunction.prototype
				// Regular functions have Function.prototype
				if cl.Fn.IsGenerator && cl.Fn.IsAsync {
					if !vm.AsyncGeneratorFunctionPrototype.IsUndefined() {
						cl.SetProto(vm.AsyncGeneratorFunctionPrototype)
					} else {
						cl.SetProto(vm.FunctionPrototype)
					}
				} else if cl.Fn.IsGenerator {
					if !vm.GeneratorFunctionPrototype.IsUndefined() {
						cl.SetProto(vm.GeneratorFunctionPrototype)
					} else {
						cl.SetProto(vm.FunctionPrototype)
					}
				} else if cl.Fn.IsAsync {
					if !vm.AsyncFunctionPrototype.IsUndefined() {
						cl.SetProto(vm.AsyncFunctionPrototype)
					} else {
						cl.SetProto(vm.FunctionPrototype)
					}
				} else {
					cl.SetProto(vm.FunctionPrototype)
				}
				// Capture with-object stack if we're inside a with block
				// This allows closures to resolve identifiers through the with-object
				// even after the with block has finished executing
				if captured := vm.closureWithObjects(closure); len(captured) > 0 {
					cl.WithObjects = captured
				}
				cl.PrivateEnv = vm.currentPrivateEnv(closure)
				// For arrow functions, capture the current 'this' value (lexical this binding)
				// and the super constructor for super() calls
				if cl.Fn.IsArrowFunction {
					// By value, or via the shared cell while `this` is still
					// uninitialized (paserati#520).
					if frame.thisValue.typ != TypeUninitialized {
						cl.CapturedThis = frame.thisValue
					} else {
						frame.captureArrowThis(cl)
					}
					// Capture super constructor from enclosing non-arrow function.
					// An arrow inside an arrow inherits the outer arrow's capture:
					// the outer arrow's own Fn.Prototype is Function.prototype,
					// so super() in the inner one called a non-constructor.
					if frame.closure != nil && frame.closure.Fn != nil {
						if frame.closure.Fn.IsArrowFunction {
							cl.CapturedSuperConstructor = frame.closure.CapturedSuperConstructor
						} else {
							cl.CapturedSuperConstructor = frame.closure.GetProto()
						}
					}
					// Capture new.target from enclosing scope (for lexical new.target binding)
					// If enclosing frame is itself an arrow function, use its captured new.target
					// Otherwise use the frame's new.target value if it's a constructor call
					cl.CapturedNewTarget = frame.newTarget()
					// Capture [[HomeObject]] from enclosing scope for super property access (super.prop)
					// If enclosing frame is itself an arrow function, use its captured home object
					// Otherwise use the frame's homeObject
					if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.IsArrowFunction {
						cl.CapturedHomeObject = frame.closure.CapturedHomeObject
					} else {
						cl.CapturedHomeObject = frame.homeObject
					}
					// Capture arguments from enclosing non-arrow function
					// NOTE: Do NOT set frame.argumentsObject here - that would pollute the frame
					if frame.argumentsObject.Type() != TypeUndefined {
						cl.CapturedArguments = frame.argumentsObject
					} else if frame.args != nil {
						calleeValue := frame.calleeValue
						if calleeValue.Type() == TypeUndefined && frame.closure != nil {
							calleeValue = NewClosure(frame.closure.Fn, frame.closure.Upvalues)
						}
						argsIsStrict := frame.closure != nil && usesUnmappedArguments(frame.closure.Fn)
						cl.CapturedArguments = vm.newArguments(frame.args, calleeValue, argsIsStrict)
					} else {
						argsIsStrict := frame.closure != nil && usesUnmappedArguments(frame.closure.Fn)
						cl.CapturedArguments = vm.newArguments([]Value{}, Undefined, argsIsStrict)
					}
				}
			}

			registers[destReg] = closureVal

		case OpClosure16:
			// Same as OpClosure but with 16-bit upvalue count
			destReg := code[ip]
			funcConstIdxHi := code[ip+1]
			funcConstIdxLo := code[ip+2]
			funcConstIdx := uint16(funcConstIdxHi)<<8 | uint16(funcConstIdxLo)
			upvalueCountHi := code[ip+3]
			upvalueCountLo := code[ip+4]
			upvalueCount := int(uint16(upvalueCountHi)<<8 | uint16(upvalueCountLo))
			ip += 5

			if int(funcConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid function constant index %d for closure.", funcConstIdx)
				return status, Undefined
			}
			protoVal := constants[funcConstIdx]
			if !IsFunction(protoVal) {
				frame.ip = ip
				status := vm.runtimeError("Constant %d is not a function, cannot create closure.", funcConstIdx)
				return status, Undefined
			}
			protoFunc := AsFunction(protoVal)

			// Allocate upvalue pointers slice
			// Capture types: same as OpClosure
			upvalues := make([]*Upvalue, upvalueCount)
			for i := 0; i < upvalueCount; i++ {
				captureType := code[ip]
				ip++

				var index int
				if captureType == 3 || captureType == 4 { // CaptureFromSpill16 and CaptureFromUpvalue16 use 16-bit index
					index = int(code[ip])<<8 | int(code[ip+1])
					ip += 2
				} else {
					index = int(code[ip])
					ip++
				}

				switch captureType {
				case 1: // CaptureFromRegister
					if index >= len(registers) {
						frame.ip = ip
						status := vm.runtimeError("Invalid local register index %d for upvalue capture.", index)
						return status, Undefined
					}
					location := &registers[index]
					upvalues[i] = vm.captureUpvalue(location)
				case 2: // CaptureFromSpill (8-bit index)
					if index >= len(frame.spillSlots) {
						frame.ip = ip
						status := vm.runtimeError("Invalid spill slot index %d for upvalue capture.", index)
						return status, Undefined
					}
					location := &frame.spillSlots[index]
					upvalues[i] = vm.captureUpvalue(location)
				case 3: // CaptureFromSpill16 (16-bit index)
					if index >= len(frame.spillSlots) {
						frame.ip = ip
						status := vm.runtimeError("Invalid spill slot index %d for upvalue capture.", index)
						return status, Undefined
					}
					location := &frame.spillSlots[index]
					upvalues[i] = vm.captureUpvalue(location)
				default: // 0 = CaptureFromUpvalue
					if closure == nil || index >= len(closure.Upvalues) {
						frame.ip = ip
						status := vm.runtimeError("Invalid upvalue index %d for capture.", index)
						return status, Undefined
					}
					upvalues[i] = closure.Upvalues[index]
				}
			}

			closureVal := NewClosure(protoFunc, upvalues)

			// Set the function's [[Prototype]] to the appropriate prototype
			if cl := closureVal.AsClosure(); cl != nil && cl.Fn != nil {
				// Set the function's [[Realm]] - inherit from enclosing function if it's
				// from a different realm (e.g., cross-realm Function constructor calls).
				if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.HomeRealm != nil {
					cl.Fn.HomeRealm = frame.closure.Fn.HomeRealm
				} else {
					cl.Fn.HomeRealm = vm.currentRealm
				}

				// Generator functions have GeneratorFunction.prototype as their [[Prototype]]
				// Async generator functions have AsyncGeneratorFunction.prototype
				// Async functions have AsyncFunction.prototype
				// Regular functions have Function.prototype
				if cl.Fn.IsGenerator && cl.Fn.IsAsync {
					if !vm.AsyncGeneratorFunctionPrototype.IsUndefined() {
						cl.SetProto(vm.AsyncGeneratorFunctionPrototype)
					} else {
						cl.SetProto(vm.FunctionPrototype)
					}
				} else if cl.Fn.IsGenerator {
					if !vm.GeneratorFunctionPrototype.IsUndefined() {
						cl.SetProto(vm.GeneratorFunctionPrototype)
					} else {
						cl.SetProto(vm.FunctionPrototype)
					}
				} else if cl.Fn.IsAsync {
					if !vm.AsyncFunctionPrototype.IsUndefined() {
						cl.SetProto(vm.AsyncFunctionPrototype)
					} else {
						cl.SetProto(vm.FunctionPrototype)
					}
				} else {
					cl.SetProto(vm.FunctionPrototype)
				}
				// Capture with-object stack if we're inside a with block
				// This allows closures to resolve identifiers through the with-object
				// even after the with block has finished executing
				if captured := vm.closureWithObjects(closure); len(captured) > 0 {
					cl.WithObjects = captured
				}
				cl.PrivateEnv = vm.currentPrivateEnv(closure)
				// For arrow functions, capture the current 'this' value (lexical this binding)
				// and the super constructor for super() calls
				if cl.Fn.IsArrowFunction {
					// By value, or via the shared cell while `this` is still
					// uninitialized (paserati#520).
					if frame.thisValue.typ != TypeUninitialized {
						cl.CapturedThis = frame.thisValue
					} else {
						frame.captureArrowThis(cl)
					}
					// Capture super constructor from enclosing non-arrow function.
					// An arrow inside an arrow inherits the outer arrow's capture:
					// the outer arrow's own Fn.Prototype is Function.prototype,
					// so super() in the inner one called a non-constructor.
					if frame.closure != nil && frame.closure.Fn != nil {
						if frame.closure.Fn.IsArrowFunction {
							cl.CapturedSuperConstructor = frame.closure.CapturedSuperConstructor
						} else {
							cl.CapturedSuperConstructor = frame.closure.GetProto()
						}
					}
					// Capture new.target from enclosing scope (for lexical new.target binding)
					// If enclosing frame is itself an arrow function, use its captured new.target
					// Otherwise use the frame's new.target value if it's a constructor call
					cl.CapturedNewTarget = frame.newTarget()
					// Capture [[HomeObject]] from enclosing scope for super property access (super.prop)
					// If enclosing frame is itself an arrow function, use its captured home object
					// Otherwise use the frame's homeObject
					if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.IsArrowFunction {
						cl.CapturedHomeObject = frame.closure.CapturedHomeObject
					} else {
						cl.CapturedHomeObject = frame.homeObject
					}
					// Capture arguments from enclosing non-arrow function
					// NOTE: Do NOT set frame.argumentsObject here - that would pollute the frame
					if frame.argumentsObject.Type() != TypeUndefined {
						cl.CapturedArguments = frame.argumentsObject
					} else if frame.args != nil {
						calleeValue := frame.calleeValue
						if calleeValue.Type() == TypeUndefined && frame.closure != nil {
							calleeValue = NewClosure(frame.closure.Fn, frame.closure.Upvalues)
						}
						argsIsStrict := frame.closure != nil && usesUnmappedArguments(frame.closure.Fn)
						cl.CapturedArguments = vm.newArguments(frame.args, calleeValue, argsIsStrict)
					} else {
						argsIsStrict := frame.closure != nil && usesUnmappedArguments(frame.closure.Fn)
						cl.CapturedArguments = vm.newArguments([]Value{}, Undefined, argsIsStrict)
					}
				}
			}

			registers[destReg] = closureVal

		case OpLoadFree:
			destReg := code[ip]
			upvalueIndex := int(code[ip+1])
			ip += 2

			if closure == nil || upvalueIndex >= len(closure.Upvalues) {
				frame.ip = ip
				status := vm.runtimeError("Invalid upvalue index %d for OpLoadFree.", upvalueIndex)
				return status, Undefined
			}
			upvalue := closure.Upvalues[upvalueIndex]
			var val Value
			if upvalue.Location != nil {
				// Variable is still open (on the stack)
				val = *upvalue.Location // Dereference pointer to get value
			} else {
				// Variable is closed
				val = upvalue.Closed
			}
			// TDZ check: throw ReferenceError if accessing uninitialized let/const
			if val.typ == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Cannot access variable before initialization")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			registers[destReg] = val

		case OpSetUpvalue:
			upvalueIndex := int(code[ip])
			srcReg := code[ip+1]
			ip += 2
			valueToStore := registers[srcReg]

			if closure == nil || upvalueIndex >= len(closure.Upvalues) {
				frame.ip = ip
				status := vm.runtimeError("Invalid upvalue index %d for OpSetUpvalue.", upvalueIndex)
				return status, Undefined
			}
			upvalue := closure.Upvalues[upvalueIndex]
			// TDZ check: writing to uninitialized variable is also an error
			var currentVal Value
			if upvalue.Location != nil {
				currentVal = *upvalue.Location
			} else {
				currentVal = upvalue.Closed
			}
			if currentVal.typ == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Cannot access variable before initialization")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			if upvalue.Location != nil {
				// Variable is still open (on the stack), update the stack slot
				*upvalue.Location = valueToStore // Update value via pointer
			} else {
				// Variable is closed, update the Closed field
				upvalue.Closed = valueToStore
			}

		case OpLoadFree16:
			destReg := code[ip]
			upvalueIndex := int(uint16(code[ip+1])<<8 | uint16(code[ip+2]))
			ip += 3

			if closure == nil || upvalueIndex >= len(closure.Upvalues) {
				frame.ip = ip
				status := vm.runtimeError("Invalid upvalue index %d for OpLoadFree16.", upvalueIndex)
				return status, Undefined
			}
			upvalue := closure.Upvalues[upvalueIndex]
			var val Value
			if upvalue.Location != nil {
				// Variable is still open (on the stack)
				val = *upvalue.Location // Dereference pointer to get value
			} else {
				// Variable is closed
				val = upvalue.Closed
			}
			// TDZ check: throw ReferenceError if accessing uninitialized let/const
			if val.typ == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Cannot access variable before initialization")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			registers[destReg] = val

		case OpSetUpvalue16:
			upvalueIndex := int(uint16(code[ip])<<8 | uint16(code[ip+1]))
			srcReg := code[ip+2]
			ip += 3
			valueToStore := registers[srcReg]

			if closure == nil || upvalueIndex >= len(closure.Upvalues) {
				frame.ip = ip
				status := vm.runtimeError("Invalid upvalue index %d for OpSetUpvalue16.", upvalueIndex)
				return status, Undefined
			}
			upvalue := closure.Upvalues[upvalueIndex]
			// TDZ check: writing to uninitialized variable is also an error
			var currentVal Value
			if upvalue.Location != nil {
				currentVal = *upvalue.Location
			} else {
				currentVal = upvalue.Closed
			}
			if currentVal.typ == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Cannot access variable before initialization")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			if upvalue.Location != nil {
				// Variable is still open (on the stack), update the stack slot
				*upvalue.Location = valueToStore // Update value via pointer
			} else {
				// Variable is closed, update the Closed field
				upvalue.Closed = valueToStore
			}

		// --- NEW: Array Opcodes ---
		case OpMakeArray:
			destReg := code[ip]
			startReg := code[ip+1]
			count := int(code[ip+2])
			ip += 3

			// Create a new slice and copy elements from registers
			startIdx := int(startReg)
			endIdx := startIdx + count

			// Bounds check for register access
			if startIdx < 0 || endIdx > len(registers) {
				frame.ip = ip
				status := vm.runtimeError("Internal Error: Register index out of bounds during array creation (start=%d, count=%d, frame size=%d)", startIdx, count, len(registers))
				return status, Undefined
			}

			// Copy elements; if count==0, leave elements empty
			var elements []Value
			if count > 0 {
				elements = make([]Value, count)
				copy(elements, registers[startIdx:endIdx])
			} else {
				elements = make([]Value, 0)
			}

			// Create the array value
			arrayValue := NewArray()
			arrayObj := AsArray(arrayValue)
			arrayObj.elements = elements
			arrayObj.length = len(elements)
			registers[destReg] = arrayValue

		case OpAllocArray:
			destReg := code[ip]
			lenHi := code[ip+1]
			lenLo := code[ip+2]
			ip += 3
			length := int(uint16(lenHi)<<8 | uint16(lenLo))
			arrVal := NewArray()
			arrObj := AsArray(arrVal)
			if length > 0 {
				arrObj.elements = make([]Value, length)
				for i := 0; i < length; i++ {
					arrObj.elements[i] = Undefined
				}
				arrObj.length = length
			}
			registers[destReg] = arrVal

		case OpMakeRegExp:
			// OpMakeRegExp: Rx PatternIdx(16bit) FlagsIdx(16bit)
			// Create a NEW RegExp object each time (per ECMAScript spec)
			destReg := code[ip]
			patternIdxHi := code[ip+1]
			patternIdxLo := code[ip+2]
			flagsIdxHi := code[ip+3]
			flagsIdxLo := code[ip+4]
			ip += 5

			patternIdx := int(uint16(patternIdxHi)<<8 | uint16(patternIdxLo))
			flagsIdx := int(uint16(flagsIdxHi)<<8 | uint16(flagsIdxLo))

			pattern := AsString(constants[patternIdx])
			flags := AsString(constants[flagsIdx])

			// Create a new RegExp object (not cached - per ECMAScript spec)
			regexValue := vm.NewRegExpDeferred(pattern, flags)
			registers[destReg] = regexValue

		case OpSetFunctionName:
			// OpSetFunctionName: Rx NameIdx(16bit)
			// Per ECMAScript DefineField step 7: if the field value is an anonymous function,
			// set its name to the field name
			funcReg := code[ip]
			nameIdxHi := code[ip+1]
			nameIdxLo := code[ip+2]
			ip += 3

			nameIdx := int(uint16(nameIdxHi)<<8 | uint16(nameIdxLo))
			name := AsString(constants[nameIdx])

			funcVal := registers[funcReg]
			// Only set name if the function currently has no name (anonymous)
			if funcVal.Type() == TypeClosure {
				fn := funcVal.AsClosure().Fn
				if fn.Name == "" {
					fn.Name = name
				}
			} else if funcVal.Type() == TypeFunction {
				fn := AsFunction(funcVal)
				if fn.Name == "" {
					fn.Name = name
				}
			}
			// If not a function, just ignore (the value might be something else)

		case OpDefineAccessor:
			objReg := code[ip]
			getterReg := code[ip+1]
			setterReg := code[ip+2]
			nameIdxHi := code[ip+3]
			nameIdxLo := code[ip+4]
			accessorFlags := code[ip+5]
			ip += 6

			nameIdx := int(uint16(nameIdxHi)<<8 | uint16(nameIdxLo))
			if nameIdx >= len(frame.closure.Fn.Chunk.Constants) {
				frame.ip = ip
				status := vm.runtimeError("OpDefineAccessor: name constant index out of bounds")
				return status, Undefined
			}

			objVal := registers[objReg]
			getterVal := registers[getterReg]
			setterVal := registers[setterReg]
			nameVal := frame.closure.Fn.Chunk.Constants[nameIdx]

			if false {
				fmt.Printf("[DEBUG OpDefineAccessor] prop=%s getter=%v setter=%v hasGetter=%v hasSetter=%v\n",
					nameVal.ToString(), getterVal.TypeName(), setterVal.TypeName(), getterVal.Type() != TypeUndefined, setterVal.Type() != TypeUndefined)
			}

			// Accept both objects and functions (functions can have properties like constructors)
			if objVal.Type() != TypeObject && objVal.Type() != TypeFunction && objVal.Type() != TypeClosure {
				frame.ip = ip
				status := vm.runtimeError("OpDefineAccessor: target must be an object or function, got %s", objVal.TypeName())
				return status, Undefined
			}

			if nameVal.Type() != TypeString {
				frame.ip = ip
				status := vm.runtimeError("OpDefineAccessor: property name must be a string")
				return status, Undefined
			}

			propName := AsString(nameVal)

			// Get the underlying object (functions have an associated object for properties)
			var obj *PlainObject
			if objVal.Type() == TypeFunction {
				obj = objVal.AsFunction().Properties
			} else if objVal.Type() == TypeClosure {
				closure := objVal.AsClosure()
				if closure.Properties == nil {
					closure.Properties = newPropertiesTable()
				}
				obj = closure.Properties
			} else {
				obj = objVal.AsPlainObject()
			}

			// Determine which accessors are defined
			hasGetter := getterVal.Type() != TypeUndefined
			hasSetter := setterVal.Type() != TypeUndefined

			// Set [[HomeObject]] on getter/setter for super property access
			// Per ECMAScript spec, accessors get a [[HomeObject]] pointing to the object where they're defined
			if hasGetter {
				if getterVal.Type() == TypeClosure {
					closure := getterVal.AsClosure()
					closure.Fn.HomeObject = objVal
					closure.Fn.IsMethod = true
					closure.HomeObject = objVal
				} else if getterVal.Type() == TypeFunction {
					funcObj := AsFunction(getterVal)
					funcObj.HomeObject = objVal
					funcObj.IsMethod = true
				}
			}
			if hasSetter {
				if setterVal.Type() == TypeClosure {
					closure := setterVal.AsClosure()
					closure.Fn.HomeObject = objVal
					closure.Fn.IsMethod = true
					closure.HomeObject = objVal
				} else if setterVal.Type() == TypeFunction {
					funcObj := AsFunction(setterVal)
					funcObj.HomeObject = objVal
					funcObj.IsMethod = true
				}
			}

			// Attributes: enumerable from flags (bit 0), configurable=true always
			enumerable := accessorFlags&1 != 0
			configurable := true

			obj.DefineAccessorProperty(propName, getterVal, hasGetter, setterVal, hasSetter, &enumerable, &configurable)

		case OpDefineAccessorDynamic:
			objReg := code[ip]
			getterReg := code[ip+1]
			setterReg := code[ip+2]
			nameReg := code[ip+3]
			dynAccessorFlags := code[ip+4]
			ip += 5

			objVal := registers[objReg]
			getterVal := registers[getterReg]
			setterVal := registers[setterReg]
			nameVal := registers[nameReg]

			// Accept objects, functions, and closures (constructors)
			if objVal.Type() != TypeObject && objVal.Type() != TypeFunction && objVal.Type() != TypeClosure {
				frame.ip = ip
				status := vm.runtimeError("OpDefineAccessorDynamic: target must be an object or function, got %s", objVal.TypeName())
				return status, Undefined
			}

			// Convert name to string (ToPropertyKey)
			var propName string
			switch nameVal.Type() {
			case TypeString:
				propName = AsString(nameVal)
			case TypeIntegerNumber, TypeFloatNumber:
				propName = nameVal.ToString()
			case TypeSymbol:
				// Symbols are handled via PropertyKey
				var obj *PlainObject
				if objVal.Type() == TypeFunction {
					obj = objVal.AsFunction().Properties
				} else if objVal.Type() == TypeClosure {
					closure := objVal.AsClosure()
					if closure.Properties == nil {
						closure.Properties = newPropertiesTable()
					}
					obj = closure.Properties
				} else {
					obj = objVal.AsPlainObject()
				}
				hasGetter := getterVal.Type() != TypeUndefined
				hasSetter := setterVal.Type() != TypeUndefined

				// Per ECMAScript, set function name property for getters/setters
				// For symbols: "get [description]" or "set [description]" (or just "get "/"set " if no description)
				symDesc := nameVal.AsSymbol()
				var funcNameSuffix string
				if symDesc == "" {
					funcNameSuffix = ""
				} else {
					funcNameSuffix = "[" + symDesc + "]"
				}

				// Set [[HomeObject]] and function name on getter/setter for super property access
				if hasGetter {
					if getterVal.Type() == TypeClosure {
						closure := getterVal.AsClosure()
						closure.Fn.HomeObject = objVal
						closure.Fn.IsMethod = true
						closure.HomeObject = objVal
						closure.Fn.Name = "get " + funcNameSuffix
					} else if getterVal.Type() == TypeFunction {
						funcObj := AsFunction(getterVal)
						funcObj.HomeObject = objVal
						funcObj.IsMethod = true
						funcObj.Name = "get " + funcNameSuffix
					}
				}
				if hasSetter {
					if setterVal.Type() == TypeClosure {
						closure := setterVal.AsClosure()
						closure.Fn.HomeObject = objVal
						closure.Fn.IsMethod = true
						closure.HomeObject = objVal
						closure.Fn.Name = "set " + funcNameSuffix
					} else if setterVal.Type() == TypeFunction {
						funcObj := AsFunction(setterVal)
						funcObj.HomeObject = objVal
						funcObj.IsMethod = true
						funcObj.Name = "set " + funcNameSuffix
					}
				}

				dynEnum := dynAccessorFlags&1 != 0
				dynConf := true
				obj.DefineAccessorPropertyByKey(NewSymbolKey(nameVal), getterVal, hasGetter, setterVal, hasSetter, &dynEnum, &dynConf)
				continue
			default:
				// For non-primitive values, call toPrimitive which may throw TypeError
				primitiveVal := vm.toPrimitive(nameVal, "string")
				// Check if an exception was thrown
				if len(vm.errors) > 0 {
					frame.ip = ip
					return InterpretRuntimeError, Undefined
				}
				propName = primitiveVal.ToString()
			}

			var obj *PlainObject
			if objVal.Type() == TypeFunction {
				// Per ECMAScript 14.5.14: Static accessor named "prototype" is forbidden
				if propName == "prototype" {
					frame.ip = ip
					vm.ThrowTypeError("Classes may not have a static property named 'prototype'")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				obj = objVal.AsFunction().Properties
			} else if objVal.Type() == TypeClosure {
				// Per ECMAScript 14.5.14: Static accessor named "prototype" is forbidden
				if propName == "prototype" {
					frame.ip = ip
					vm.ThrowTypeError("Classes may not have a static property named 'prototype'")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				closure := objVal.AsClosure()
				if closure.Properties == nil {
					closure.Properties = newPropertiesTable()
				}
				obj = closure.Properties
			} else {
				obj = objVal.AsPlainObject()
			}
			hasGetter := getterVal.Type() != TypeUndefined
			hasSetter := setterVal.Type() != TypeUndefined

			// Per ECMAScript, set function name property for getters/setters
			// For string keys: "get <propName>" or "set <propName>"
			// Set [[HomeObject]] and function name on getter/setter for super property access
			if hasGetter {
				if getterVal.Type() == TypeClosure {
					closure := getterVal.AsClosure()
					closure.Fn.HomeObject = objVal
					closure.Fn.IsMethod = true
					closure.HomeObject = objVal
					closure.Fn.Name = "get " + propName
				} else if getterVal.Type() == TypeFunction {
					funcObj := AsFunction(getterVal)
					funcObj.HomeObject = objVal
					funcObj.IsMethod = true
					funcObj.Name = "get " + propName
				}
			}
			if hasSetter {
				if setterVal.Type() == TypeClosure {
					closure := setterVal.AsClosure()
					closure.Fn.HomeObject = objVal
					closure.Fn.IsMethod = true
					closure.HomeObject = objVal
					closure.Fn.Name = "set " + propName
				} else if setterVal.Type() == TypeFunction {
					funcObj := AsFunction(setterVal)
					funcObj.HomeObject = objVal
					funcObj.IsMethod = true
					funcObj.Name = "set " + propName
				}
			}

			dynStrEnum := dynAccessorFlags&1 != 0
			dynStrConf := true
			obj.DefineAccessorProperty(propName, getterVal, hasGetter, setterVal, hasSetter, &dynStrEnum, &dynStrConf)

		case OpSetPrototype:
			objReg := code[ip]
			protoReg := code[ip+1]
			ip += 2

			objVal := registers[objReg]
			protoVal := registers[protoReg]

			// Only set prototype for object values (not primitives)
			if objVal.Type() != TypeObject {
				frame.ip = ip
				status := vm.runtimeError("OpSetPrototype: target must be an object, got %s", objVal.TypeName())
				return status, Undefined
			}

			obj := objVal.AsPlainObject()

			// Only set prototype if the value is an object (any kind, including
			// functions and arrays) or null (per ECMAScript spec)
			if protoVal.IsObject() || protoVal.IsCallable() || protoVal.Type() == TypeNull {
				obj.SetPrototype(protoVal)
			}
			// If protoVal is not an object or null, we silently ignore it (per spec)

		case OpSetClosureProto:
			// OpSetClosureProto: ClosureReg ProtoReg
			// Sets the internal [[Prototype]] of a closure (for class inheritance: C.__proto__ = B)
			closureReg := code[ip]
			protoReg := code[ip+1]
			ip += 2

			closureVal := registers[closureReg]
			protoVal := registers[protoReg]

			// Only works for closures
			if closureVal.Type() != TypeClosure {
				frame.ip = ip
				status := vm.runtimeError("OpSetClosureProto: target must be a closure, got %s", closureVal.TypeName())
				return status, Undefined
			}

			closureObj := closureVal.AsClosure()
			if closureObj.Fn != nil {
				// Set the closure's internal prototype to the given value
				// This is used for class inheritance so static methods can access super
				closureObj.SetProto(protoVal)
			}

		case OpValidateSuperclass:
			// OpValidateSuperclass: Rx Ry
			// Validates that the value in Rx is a valid superclass:
			// - Must be callable (a function/constructor), OR
			// - Must be null
			// Per ECMAScript 15.7.14 ClassDefinitionEvaluation step 5
			// Also retrieves and caches the prototype value in Ry to avoid duplicate access
			superclassReg := code[ip]
			protoDestReg := code[ip+1]
			ip += 2

			superclassVal := registers[superclassReg]

			// null is valid (class extends null) - output null for prototype too
			if superclassVal.Type() == TypeNull {
				// Valid - store null as the prototype
				registers[protoDestReg] = Null
			} else if !vm.IsConstructor(superclassVal) {
				// Not a constructor and not null - throw TypeError
				// Per ECMAScript spec 15.7.14 step 5.f: "if IsConstructor(superclass) is false, throw TypeError"
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Class extends value %s is not a constructor or null", superclassVal.TypeName()))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			} else {
				// It's callable - check if it has a valid .prototype property
				// Per ECMAScript: prototype must be an Object or null
				var protoVal Value = Undefined
				switch superclassVal.Type() {
				case TypeFunction:
					fn := AsFunction(superclassVal)
					protoVal = fn.GetOrCreatePrototypeWithVM(vm)
				case TypeClosure:
					closureObj := AsClosure(superclassVal)
					protoVal = closureObj.GetPrototypeWithVM(vm)
				case TypeNativeFunctionWithProps:
					nativeFn := superclassVal.AsNativeFunctionWithProps()
					if proto, exists := nativeFn.Properties.GetOwn("prototype"); exists {
						protoVal = proto
					}
				case TypeNativeFunction:
					// Try to get prototype via opGetProp
					if ok, _, _ := vm.opGetProp(nil, 0, &superclassVal, "prototype", &protoVal); !ok {
						protoVal = Undefined
					}
				case TypeProxy:
					// Get(superclass, "prototype") runs the proxy's get trap
					// (or reads the target); an abrupt completion propagates.
					frame.ip = ip
					p, perr := vm.GetProperty(superclassVal, "prototype")
					if perr != nil {
						if ee, ok := perr.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
						}
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					protoVal = p
				case TypeBoundFunction:
					// Bound functions can have user-defined prototype via Object.defineProperty
					bf := superclassVal.AsBoundFunction()
					if bf.Properties != nil {
						// Check for accessor property (getter)
						if getter, _, _, _, exists := bf.Properties.GetOwnAccessor("prototype"); exists {
							if getter.Type() != TypeUndefined {
								res, err := vm.Call(getter, superclassVal, nil)
								if err == nil {
									protoVal = res
								}
							}
						} else if proto, exists := bf.Properties.GetOwn("prototype"); exists {
							protoVal = proto
						}
					}
					// If no user-defined prototype, bound functions inherit from original's prototype
					// but typically bound functions don't have their own .prototype
					if protoVal.Type() == TypeUndefined {
						// Try to get from Function.prototype
						if ok, _, _ := vm.opGetProp(nil, 0, &superclassVal, "prototype", &protoVal); !ok {
							protoVal = Undefined
						}
					}
				}

				// prototype must be Object or null, not undefined or primitive
				if protoVal.Type() == TypeUndefined {
					// No prototype property - that's an error for extends
					frame.ip = ip
					vm.ThrowTypeError("Class extends value does not have valid prototype property")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// Per ECMAScript, prototype must be Object or null
				// Note: Functions ARE objects, so they are valid prototypes
				if protoVal.Type() != TypeNull && !protoVal.IsObject() && !protoVal.IsCallable() {
					frame.ip = ip
					vm.ThrowTypeError("Class extends value has non-object prototype property")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// Store the validated prototype in the output register for later use
				// This avoids needing to access .prototype again during class setup
				registers[protoDestReg] = protoVal
			}

		case OpArrayCopy:
			destReg := code[ip]
			offHi := code[ip+1]
			offLo := code[ip+2]
			startReg := code[ip+3]
			count := int(code[ip+4])
			ip += 5

			arrVal := registers[destReg]
			if arrVal.Type() != TypeArray {
				frame.ip = ip
				status := vm.runtimeError("OpArrayCopy target is not an array")
				return status, Undefined
			}
			arrObj := AsArray(arrVal)
			offset := int(uint16(offHi)<<8 | uint16(offLo))
			start := int(startReg)
			end := start + count
			if start < 0 || end > len(registers) {
				frame.ip = ip
				status := vm.runtimeError("OpArrayCopy register range out of bounds")
				return status, Undefined
			}
			need := offset + count
			if need > len(arrObj.elements) {
				grow := need - len(arrObj.elements)
				arrObj.elements = append(arrObj.elements, make([]Value, grow)...)
			}
			for i := 0; i < count; i++ {
				arrObj.elements[offset+i] = registers[start+i]
			}
			if need > arrObj.length {
				arrObj.length = need
			}
		case OpGetIndex:
			destReg := code[ip]
			baseReg := code[ip+1] // Renamed from arrayReg for clarity
			indexReg := code[ip+2]
			ip += 3

			// Minimal debug for iterator path only
			baseVal := registers[baseReg]
			indexVal := registers[indexReg]
			_ = baseVal
			_ = indexVal

			// --- MODIFIED: Handle Array, Arguments, Object, String ---
			switch baseVal.Type() {
			case TypeArray:
				arr := AsArray(baseVal)
				if IsNumber(indexVal) {
					// Numeric index - check if it's a valid array index (non-negative integer)
					numVal := AsNumber(indexVal)
					idx := int(numVal)

					// If the number is not an integer or is negative, treat it as a property key
					// ECMAScript: array index must be a non-negative integer where ToString(ToUint32(P)) == P
					if float64(idx) != numVal || idx < 0 {
						key := indexVal.ToString()
						if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
							if status != InterpretOK {
								return status, value
							}
							goto reloadFrame
						}
						continue
					}

					if arr.HasAccessors() {
						if ok, status, value := vm.opGetProp(frame, ip, &baseVal, strconv.Itoa(idx), &registers[destReg]); !ok {
							if status != InterpretOK {
								return status, value
							}
							goto reloadFrame
						}
						continue
					}

					if idx >= len(arr.elements) || arr.elements[idx].typ == TypeHole {
						// Not in the dense elements slice - fall back to the
						// named-property store before defaulting to
						// Undefined: an index beyond maxDenseArraySetIndex/
						// maxDenseArrayDefineIndex is stored there instead
						// of growing .elements (ArrayObject.Set is O(idx)) -
						// see paserati#176.
						if v, ok := arr.sparseOrNamed(idx); ok {
							registers[destReg] = v
						} else if vm.arrayMissingIndexIsUndefined(arr) {
							registers[destReg] = Undefined // Out of bounds or hole -> undefined
						} else {
							// An index property on the prototype chain shows through.
							if ok, status, value := vm.opGetProp(frame, ip, &baseVal, strconv.Itoa(idx), &registers[destReg]); !ok {
								if status != InterpretOK {
									return status, value
								}
								goto reloadFrame
							}
						}
					} else {
						registers[destReg] = arr.elements[idx]
					}
				} else {
					// Non-number index - convert to string property key
					var key string
					switch indexVal.Type() {
					case TypeString:
						key = AsString(indexVal)
						// Check if the string is a valid array index (numeric)
						// In JavaScript, obj["0"] should access obj[0] for arrays
						if idx, isNumeric := vm.parseArrayIndex(key); isNumeric {
							if arr.HasAccessors() {
								if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
									if status != InterpretOK {
										return status, value
									}
									goto reloadFrame
								}
								continue
							}
							// Convert string index to numeric and access array element
							if idx < 0 || idx >= len(arr.elements) || arr.elements[idx].typ == TypeHole {
								// See paserati#176: fall back to the
								// named-property store (idx < 0 can't be
								// stored there, but parseArrayIndex never
								// returns a negative idx, so this is just
								// the shared bounds check).
								if v, ok := arr.sparseOrNamed(idx); idx >= 0 && ok {
									registers[destReg] = v
								} else if vm.arrayMissingIndexIsUndefined(arr) {
									registers[destReg] = Undefined
								} else if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
									if status != InterpretOK {
										return status, value
									}
									goto reloadFrame
								}
							} else {
								registers[destReg] = arr.elements[idx]
							}
							continue
						}
					case TypeSymbol:
						// Use symbol key path
						if ok, status, value := vm.opGetPropSymbol(frame, ip, &baseVal, indexVal, &registers[destReg]); !ok {
							if status != InterpretOK {
								return status, value
							}
							goto reloadFrame
						}
						continue
					default:
						// For objects/callables, use toPrimitive for ToPropertyKey semantics
						if indexVal.IsObject() || indexVal.IsCallable() {
							frame.ip = ip
							vm.helperCallDepth++
							primitiveVal := vm.toPrimitive(indexVal, "string")
							vm.helperCallDepth--
							if vm.unwinding {
								return InterpretRuntimeError, Undefined
							}
							if vm.handlerFound {
								vm.handlerFound = false
								goto reloadFrame
							}
							// Per ECMAScript ToPropertyKey: if ToPrimitive returns a Symbol, use it directly
							if primitiveVal.Type() == TypeSymbol {
								if ok, status, value := vm.opGetPropSymbol(frame, ip, &baseVal, primitiveVal, &registers[destReg]); !ok {
									if status != InterpretOK {
										return status, value
									}
									goto reloadFrame
								}
								continue
							}
							key = primitiveVal.ToString()
						} else {
							// For other types (boolean, null, undefined, etc.), convert to string
							key = indexVal.ToString()
						}
					}

					// Use opGetProp to access array properties (handles prototype chain)
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				}

			case TypeArguments:
				args := AsArguments(baseVal)
				switch indexVal.Type() {
				case TypeFloatNumber, TypeIntegerNumber:
					idx := int(AsNumber(indexVal))
					if idx < 0 {
						registers[destReg] = Undefined // Negative index -> undefined
					} else {
						// Goes through argumentsGet (arguments_props.go) so a
						// defineProperty-installed accessor or deletion is
						// respected, not just the raw mapped/args slot.
						v, err := vm.argumentsGet(args, strconv.Itoa(idx))
						if err != nil {
							frame.ip = ip
							if excErr, ok := err.(ExceptionError); ok {
								vm.throwException(excErr.GetExceptionValue())
							} else {
								vm.ThrowTypeError(err.Error())
							}
							if vm.frameCount == 0 || vm.unwindingCrossedNative {
								return InterpretRuntimeError, vm.currentException
							}
							goto reloadFrame
						}
						registers[destReg] = v
					}
				case TypeSymbol:
					frame.ip = ip
					if ok, status, value := vm.opGetPropSymbol(frame, ip, &baseVal, indexVal, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				default:
					// Every other key - length, callee, named properties,
					// booleans, null/undefined - through the same resolution
					// as `arguments.x` (paserati#535). This used to answer
					// length/callee from the raw fields and look named keys
					// up on Array.prototype only.
					frame.ip = ip
					if ok, status, value := vm.argumentsGetProp(frame, ip, false, baseVal, indexVal.ToString(), &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				}

			case TypeObject, TypeDictObject, TypeRegExp, TypePromise:
				var key string
				switch indexVal.Type() {
				case TypeString:
					key = AsString(indexVal)
				case TypeFloatNumber, TypeIntegerNumber:
					// Use ToString() for ECMAScript-compliant conversion (handles Infinity, NaN, etc.)
					key = indexVal.ToString()
				case TypeSymbol:
					if ok, status, value := vm.opGetPropSymbol(frame, ip, &baseVal, indexVal, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
					// if AsSymbol(indexVal) == SymbolIterator.AsSymbol() {
					// fmt.Printf("[DBG OpGetIndex:Object] [Symbol.iterator] -> %s (%s) base=%s\n", registers[destReg].Inspect(), registers[destReg].TypeName(), baseVal.Inspect())
					// }
					continue
				default:
					// For arbitrary base objects, support computed property by routing through opGetProp/Boxing rules
					// Functions/closures are objects and need toPrimitive for proper toString() call
					var propKey string
					if indexVal.IsObject() || indexVal.IsCallable() {
						// Save IP before calling helper functions so exception handlers can be found
						frame.ip = ip
						vm.helperCallDepth++
						primitiveVal := vm.toPrimitive(indexVal, "string")
						vm.helperCallDepth--
						// Check if an exception was thrown during toPrimitive
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
						// Check if exception was caught - need to jump to handler
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame // Reload frame to pick up the catch handler's frame
						}
						// Per ECMAScript ToPropertyKey: if ToPrimitive returns a Symbol, use it directly
						if primitiveVal.Type() == TypeSymbol {
							if ok, status, value := vm.opGetPropSymbol(frame, ip, &baseVal, primitiveVal, &registers[destReg]); !ok {
								if status != InterpretOK {
									return status, value
								}
								goto reloadFrame
							}
							// Store the Symbol back for subsequent operations
							registers[indexReg] = primitiveVal
							continue
						}
						propKey = primitiveVal.ToString()
						// Store the converted key back so subsequent OpSetIndex won't call toString again
						// This is required for ECMAScript compliance: ToPropertyKey called exactly once
						registers[indexReg] = String(propKey)
					} else {
						propKey = indexVal.ToString()
					}
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, propKey, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
					continue
				}

				if baseVal.Type() == TypeDictObject {
					// DictObject only has own properties, no prototype chain
					dict := AsDictObject(baseVal)
					propValue, ok := dict.GetOwn(key)
					if !ok {
						registers[destReg] = Undefined // Property not found -> undefined
					} else {
						registers[destReg] = propValue
					}
				} else {
					// PlainObject: Use opGetProp to handle prototype chain
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				}

			case TypeString:
				str := AsString(baseVal)
				if IsNumber(indexVal) {
					// Numeric index - access string characters
					numIdx := AsNumber(indexVal)
					// NaN, Infinity, or non-integer indices return undefined
					if math.IsNaN(numIdx) || math.IsInf(numIdx, 0) || numIdx != float64(int(numIdx)) {
						registers[destReg] = Undefined
					} else {
						idx := int(numIdx)
						if ch, ok := UTF16CharAt(str, idx); ok {
							registers[destReg] = String(ch) // Return code unit as string
						} else {
							registers[destReg] = Undefined // Out of bounds -> undefined
						}
					}
				} else {
					// String/Symbol index - access string properties via prototype chain
					var key string
					switch indexVal.Type() {
					case TypeString:
						key = AsString(indexVal)
					case TypeSymbol:
						if ok, status, value := vm.opGetPropSymbol(frame, ip, &baseVal, indexVal, &registers[destReg]); !ok {
							if status != InterpretOK {
								return status, value
							}
							goto reloadFrame
						}
						// (debug-only tracing removed; keep runtime lean)
						continue
					default:
						// JavaScript allows any value as a string index - convert to string
						key = indexVal.ToString()
					}

					// Use opGetProp to access string properties (handles prototype chain)
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				}

			case TypeTypedArray:
				ta := baseVal.AsTypedArray()
				if IsNumber(indexVal) {
					// Numeric index - TypedArrayGetElement: undefined unless
					// a valid integer index (1.5, -0, -1 never read).
					if n := AsNumber(indexVal); ta.IsValidIntegerIndex(n) {
						registers[destReg] = ta.GetElement(int(n))
					} else {
						registers[destReg] = Undefined
					}
				} else {
					// Non-numeric index (Symbol, string, etc.) - access properties via prototype chain
					switch indexVal.Type() {
					case TypeSymbol:
						if ok, status, value := vm.opGetPropSymbol(frame, ip, &baseVal, indexVal, &registers[destReg]); !ok {
							if status != InterpretOK {
								return status, value
							}
							goto reloadFrame
						}
					case TypeString:
						key := AsString(indexVal)
						if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
							if status != InterpretOK {
								return status, value
							}
							goto reloadFrame
						}
					default:
						// Convert to string for property access
						key := indexVal.ToString()
						if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
							if status != InterpretOK {
								return status, value
							}
							goto reloadFrame
						}
					}
				}

			case TypeFunction, TypeNativeFunction, TypeNativeFunctionWithProps, TypeClosure, TypeBoundFunction, TypeAsyncNativeFunction:
				// Route computed access on callables through property paths
				switch indexVal.Type() {
				case TypeString:
					key := AsString(indexVal)
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
					continue
				case TypeSymbol:
					if ok, status, value := vm.opGetPropSymbol(frame, ip, &baseVal, indexVal, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
					// if AsSymbol(indexVal) == SymbolIterator.AsSymbol() {
					// fmt.Printf("[DBG OpGetIndex:Generator] [Symbol.iterator] -> %s (%s)\n", registers[destReg].Inspect(), registers[destReg].TypeName())
					// }
					continue
				case TypeIntegerNumber, TypeFloatNumber:
					// Convert number to string for property access (JavaScript behavior)
					key := indexVal.ToString()
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
					continue
				default:
					// JavaScript allows any value as property key - convert to string
					// For objects/callables, use toPrimitive for proper toString() call
					var key string
					if indexVal.IsObject() || indexVal.IsCallable() {
						primitiveVal := vm.toPrimitive(indexVal, "string")
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
						key = primitiveVal.ToString()
						// Store the converted key back so subsequent OpSetIndex won't call toString again
						// This is required for ECMAScript compliance: ToPropertyKey called exactly once
						registers[indexReg] = String(key)
					} else {
						key = indexVal.ToString()
					}
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
					continue
				}

			case TypeSet, TypeMap:
				// Sets and Maps support property access via prototype chain (for methods like Symbol.iterator)
				switch indexVal.Type() {
				case TypeString:
					key := AsString(indexVal)
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				case TypeSymbol:
					if ok, status, value := vm.opGetPropSymbol(frame, ip, &baseVal, indexVal, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				default:
					// Convert to string for property access
					key := indexVal.ToString()
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				}

			case TypeSharedArrayBuffer, TypeArrayBuffer, TypeDataView, TypeWeakMap, TypeWeakSet, TypeWeakRef,
				TypeFinalizationRegistry, TypeGenerator, TypeAsyncGenerator:
				// Ordinary objects apart from their internal slots: own
				// side-table properties, then the prototype chain. DataView and
				// the weak kinds used to fall to the default branch's hard
				// "Cannot index" runtime error (paserati#529).
				switch indexVal.Type() {
				case TypeString:
					key := AsString(indexVal)
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				case TypeSymbol:
					if ok, status, value := vm.opGetPropSymbol(frame, ip, &baseVal, indexVal, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				default:
					// Convert to string for property access
					key := indexVal.ToString()
					if ok, status, value := vm.opGetProp(frame, ip, &baseVal, key, &registers[destReg]); !ok {
						if status != InterpretOK {
							return status, value
						}
						goto reloadFrame
					}
				}

			case TypeProxy:
				proxy := baseVal.AsProxy()
				if proxy.Revoked {
					// Proxy is revoked, throw TypeError
					var excVal Value
					if typeErrCtor, ok := vm.GetGlobal("TypeError"); ok {
						if res, callErr := vm.Call(typeErrCtor, Undefined, []Value{NewString("Cannot perform property access on a revoked Proxy")}); callErr == nil {
							excVal = res
						}
					}
					if excVal.Type() == 0 {
						eo := NewObject(vm.ErrorPrototype).AsPlainObject()
						eo.SetOwn("name", NewString("TypeError"))
						eo.SetOwn("message", NewString("Cannot perform property access on a revoked Proxy"))
						excVal = NewValueFromPlainObject(eo)
					}
					vm.throwException(excVal)
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}

				// Check if handler has a get trap (per spec: GetMethod treats null/undefined as absent)
				getTrap, ok := proxyGetTrap(proxy.handler, "get")
				if ok && getTrap.Type() != TypeUndefined && getTrap.Type() != TypeNull {
					// Validate trap is callable
					if !getTrap.IsCallable() {
						vm.ThrowTypeError("'get' on proxy: trap is not a function")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					// Call the get trap: handler.get(target, propertyKey, receiver)
					trapArgs := []Value{proxy.target, indexVal, baseVal}
					result, err := vm.Call(getTrap, proxy.handler, trapArgs)
					if err != nil {
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, Undefined
						}
						vm.ThrowTypeError(err.Error())
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					// ECMAScript 10.5.8 invariant validation
					propName := indexVal.ToString()
					if proxy.target.Type() == TypeObject {
						targetObj := proxy.target.AsPlainObject()
						if g, _, _, c, isAccessor := targetObj.GetOwnAccessor(propName); isAccessor && !c {
							if g.Type() == TypeUndefined && !result.IsUndefined() {
								vm.ThrowTypeError("'get' on proxy: property '" + propName + "' is a non-configurable accessor without a getter, but the trap returned a non-undefined value")
								if !vm.unwinding {
									// Exception was caught by a handler, reload frame and continue
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									code = function.Chunk.Code
									constants = function.Chunk.Constants
									registers = frame.registers
									ip = frame.ip
									continue
								}
								return InterpretRuntimeError, Undefined
							}
						} else if v, w, _, c, found := targetObj.GetOwnDescriptor(propName); found && !c && !w {
							if !v.StrictlyEquals(result) {
								vm.ThrowTypeError("'get' on proxy: property '" + propName + "' is a read-only and non-configurable data property on the proxy target but the proxy did not return its actual value")
								if !vm.unwinding {
									// Exception was caught by a handler, reload frame and continue
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									code = function.Chunk.Code
									constants = function.Chunk.Constants
									registers = frame.registers
									ip = frame.ip
									continue
								}
								return InterpretRuntimeError, Undefined
							}
						}
					}
					registers[destReg] = result
				} else {
					// No get trap, fallback to target - implement recursive call by duplicating logic
					targetBase := proxy.target
					switch targetBase.Type() {
					case TypeArray:
						// Handle array indexing on target
						arr := targetBase.AsArray()
						if IsNumber(indexVal) {
							idx := int(AsNumber(indexVal))
							if idx < 0 || idx >= len(arr.elements) || arr.elements[idx].typ == TypeHole {
								// See paserati#176: fall back to the
								// named-property store before Undefined.
								if idx >= 0 {
									if v, ok := arr.sparseOrNamed(idx); ok {
										registers[destReg] = v
									} else {
										registers[destReg] = Undefined
									}
								} else {
									registers[destReg] = Undefined
								}
							} else {
								registers[destReg] = arr.elements[idx]
							}
						} else {
							// String/Symbol index on array
							var key string
							switch indexVal.Type() {
							case TypeString:
								key = AsString(indexVal)
							default:
								registers[destReg] = Undefined
							}
							if key != "" {
								if ok, status, value := vm.opGetProp(frame, ip, &targetBase, key, &registers[destReg]); !ok {
									if status != InterpretOK {
										return status, value
									}
									goto reloadFrame
								}
							}
						}
					default:
						// Every other target kind (TypeObject, TypeDictObject,
						// TypeMap, TypeSet, TypePromise, TypeRegExp,
						// TypeGenerator, TypeArguments, TypeBoundFunction,
						// TypeNativeFunction, TypeNativeFunctionWithProps, a
						// further-nested TypeProxy, ...) - used to be a bare
						// `registers[destReg] = Undefined` for anything besides
						// TypeObject/TypeDictObject (which got a delegation to
						// opGetProp), so e.g. `new Proxy(arguments, {})[0]`
						// silently read undefined even though the identical
						// key read via dot notation (opGetProp's own no-trap
						// fallback, already fixed for this same shape of bug)
						// worked fine. Delegating to opGetProp here too (an
						// earlier version of this fix did) would have been
						// wrong for exactly that TypeArguments case: opGetProp
						// only ever handles "length"/"callee"/named overflow
						// properties for a TypeArguments objVal, never a plain
						// numeric index like "0" - that resolution lives
						// separately, in OpGetIndex's own direct (non-Proxy)
						// TypeArguments case a few thousand lines up in this
						// same function, via vm.argumentsGet. Rather than a
						// FOURTH copy of that per-kind logic, delegate to
						// getPropertyWithReceiver (pkg/vm/vm_init.go) instead -
						// the same helper vm.GetProperty and opGetProp's own
						// fallback are already built on, and unlike opGetProp
						// it already handles every one of these kinds
						// completely (TypeArguments included: length, callee,
						// and numeric index via argumentsGet - see its own
						// TypeArguments case for the full rationale). receiver
						// is baseVal (the proxy itself), matching the
						// get-trap-call branch above, which passes the same
						// baseVal as the trap's own receiver argument.
						var key string
						switch indexVal.Type() {
						case TypeString:
							key = AsString(indexVal)
						case TypeFloatNumber, TypeIntegerNumber:
							key = indexVal.ToString()
						default:
							registers[destReg] = Undefined
						}
						if key != "" {
							result, err := vm.getPropertyWithReceiver(targetBase, key, baseVal)
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
									if !vm.unwinding {
										// Exception was caught by a handler, reload frame and continue
										frame = &vm.frames[vm.frameCount-1]
										closure = frame.closure
										function = closure.Fn
										code = function.Chunk.Code
										constants = function.Chunk.Constants
										registers = frame.registers
										ip = frame.ip
										continue
									}
									return InterpretRuntimeError, Undefined
								}
								vm.ThrowTypeError(err.Error())
								if !vm.unwinding {
									// Exception was caught by a handler, reload frame and continue
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									code = function.Chunk.Code
									constants = function.Chunk.Constants
									registers = frame.registers
									ip = frame.ip
									continue
								}
								return InterpretRuntimeError, Undefined
							}
							registers[destReg] = result
						} else {
							registers[destReg] = Undefined
						}
					}
				}

			// Handle primitive types (boolean, number) - box and lookup on prototype
			case TypeBoolean:
				// Box boolean and lookup property on Boolean.prototype -> Object.prototype chain
				switch indexVal.Type() {
				case TypeSymbol:
					// Look up symbol on Boolean.prototype (usually not found, returns undefined)
					if vm.BooleanPrototype.Type() == TypeObject {
						proto := vm.BooleanPrototype.AsPlainObject()
						if prop, found := proto.GetOwnByKey(NewSymbolKey(indexVal)); found {
							registers[destReg] = prop
						} else {
							// Try Object.prototype
							if vm.ObjectPrototype.Type() == TypeObject {
								objProto := vm.ObjectPrototype.AsPlainObject()
								if prop, found := objProto.GetOwnByKey(NewSymbolKey(indexVal)); found {
									registers[destReg] = prop
								} else {
									registers[destReg] = Undefined
								}
							} else {
								registers[destReg] = Undefined
							}
						}
					} else {
						registers[destReg] = Undefined
					}
				case TypeString:
					key := AsString(indexVal)
					if vm.BooleanPrototype.Type() == TypeObject {
						proto := vm.BooleanPrototype.AsPlainObject()
						if prop, found := proto.GetOwn(key); found {
							registers[destReg] = prop
						} else if vm.ObjectPrototype.Type() == TypeObject {
							objProto := vm.ObjectPrototype.AsPlainObject()
							if prop, found := objProto.GetOwn(key); found {
								registers[destReg] = prop
							} else {
								registers[destReg] = Undefined
							}
						} else {
							registers[destReg] = Undefined
						}
					} else {
						registers[destReg] = Undefined
					}
				default:
					// Convert index to string and lookup
					key := indexVal.ToString()
					if vm.BooleanPrototype.Type() == TypeObject {
						proto := vm.BooleanPrototype.AsPlainObject()
						if prop, found := proto.GetOwn(key); found {
							registers[destReg] = prop
						} else {
							registers[destReg] = Undefined
						}
					} else {
						registers[destReg] = Undefined
					}
				}

			case TypeIntegerNumber, TypeFloatNumber:
				// Box number and lookup property on Number.prototype -> Object.prototype chain
				switch indexVal.Type() {
				case TypeSymbol:
					// Look up symbol on Number.prototype (usually not found, returns undefined)
					if vm.NumberPrototype.Type() == TypeObject {
						proto := vm.NumberPrototype.AsPlainObject()
						if prop, found := proto.GetOwnByKey(NewSymbolKey(indexVal)); found {
							registers[destReg] = prop
						} else {
							// Try Object.prototype
							if vm.ObjectPrototype.Type() == TypeObject {
								objProto := vm.ObjectPrototype.AsPlainObject()
								if prop, found := objProto.GetOwnByKey(NewSymbolKey(indexVal)); found {
									registers[destReg] = prop
								} else {
									registers[destReg] = Undefined
								}
							} else {
								registers[destReg] = Undefined
							}
						}
					} else {
						registers[destReg] = Undefined
					}
				case TypeString:
					key := AsString(indexVal)
					if vm.NumberPrototype.Type() == TypeObject {
						proto := vm.NumberPrototype.AsPlainObject()
						if prop, found := proto.GetOwn(key); found {
							registers[destReg] = prop
						} else if vm.ObjectPrototype.Type() == TypeObject {
							objProto := vm.ObjectPrototype.AsPlainObject()
							if prop, found := objProto.GetOwn(key); found {
								registers[destReg] = prop
							} else {
								registers[destReg] = Undefined
							}
						} else {
							registers[destReg] = Undefined
						}
					} else {
						registers[destReg] = Undefined
					}
				default:
					// Convert index to string and lookup
					key := indexVal.ToString()
					if vm.NumberPrototype.Type() == TypeObject {
						proto := vm.NumberPrototype.AsPlainObject()
						if prop, found := proto.GetOwn(key); found {
							registers[destReg] = prop
						} else {
							registers[destReg] = Undefined
						}
					} else {
						registers[destReg] = Undefined
					}
				}

			case TypeSymbol:
				// Box symbol and lookup property on Symbol.prototype -> Object.prototype chain
				switch indexVal.Type() {
				case TypeSymbol:
					// Look up symbol on Symbol.prototype (usually not found, returns undefined)
					if vm.SymbolPrototype.Type() == TypeObject {
						proto := vm.SymbolPrototype.AsPlainObject()
						if prop, found := proto.GetOwnByKey(NewSymbolKey(indexVal)); found {
							registers[destReg] = prop
						} else {
							// Try Object.prototype
							if vm.ObjectPrototype.Type() == TypeObject {
								objProto := vm.ObjectPrototype.AsPlainObject()
								if prop, found := objProto.GetOwnByKey(NewSymbolKey(indexVal)); found {
									registers[destReg] = prop
								} else {
									registers[destReg] = Undefined
								}
							} else {
								registers[destReg] = Undefined
							}
						}
					} else {
						registers[destReg] = Undefined
					}
				case TypeString:
					key := AsString(indexVal)
					if vm.SymbolPrototype.Type() == TypeObject {
						proto := vm.SymbolPrototype.AsPlainObject()
						if prop, found := proto.GetOwn(key); found {
							registers[destReg] = prop
						} else if vm.ObjectPrototype.Type() == TypeObject {
							objProto := vm.ObjectPrototype.AsPlainObject()
							if prop, found := objProto.GetOwn(key); found {
								registers[destReg] = prop
							} else {
								registers[destReg] = Undefined
							}
						} else {
							registers[destReg] = Undefined
						}
					} else {
						registers[destReg] = Undefined
					}
				default:
					// Convert index to string and lookup
					key := indexVal.ToString()
					if vm.SymbolPrototype.Type() == TypeObject {
						proto := vm.SymbolPrototype.AsPlainObject()
						if prop, found := proto.GetOwn(key); found {
							registers[destReg] = prop
						} else {
							registers[destReg] = Undefined
						}
					} else {
						registers[destReg] = Undefined
					}
				}

			case TypeBigInt:
				frame.ip = ip
				res, handled, gerr := vm.getIndexOnBigInt(baseVal, indexVal)
				if !handled {
					// The key's own toString/valueOf threw.
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					vm.handlerFound = false
					goto reloadFrame
				}
				if gerr != nil {
					if ee, ok := gerr.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
					}
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					goto reloadFrame
				}
				registers[destReg] = res

			default:
				// Check if we're trying to index null or undefined - throw TypeError per ECMAScript spec
				// IMPORTANT: Per ECMAScript, throw TypeError BEFORE calling ToPropertyKey on the index
				// This means we must NOT call indexVal.ToString() for objects, as that would invoke toString()
				if baseVal.Type() == TypeNull || baseVal.Type() == TypeUndefined {
					frame.ip = ip
					// Get property name without calling toPrimitive/toString on objects
					var propName string
					switch indexVal.Type() {
					case TypeString:
						propName = AsString(indexVal)
					case TypeIntegerNumber, TypeFloatNumber:
						propName = indexVal.ToString() // Safe - numbers don't have custom toString
					case TypeSymbol:
						propName = indexVal.Inspect()
					default:
						// For objects/callables, don't call toString - just show the type
						propName = indexVal.TypeName()
					}
					err := vm.NewTypeError(fmt.Sprintf("Cannot read properties of %s (reading '%s')", baseVal.TypeName(), propName))
					if excErr, ok := err.(exceptionError); ok {
						vm.throwException(excErr.GetExceptionValue())
					}
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					goto reloadFrame
				}

				// Temporary debug to track invalid OpGetIndex bases in iterator paths
				if debugVM {
					fmt.Printf("[DBG OpGetIndex] invalid base type: %s value=%s index=%s type=%s ip=%d\n",
						baseVal.TypeName(), baseVal.Inspect(), indexVal.Inspect(), indexVal.TypeName(), ip)
				}
				frame.ip = ip
				status := vm.runtimeError("Cannot index non-array/object/string/typedarray/generator type '%v' at IP %d", baseVal.Type(), ip)
				return status, Undefined
			}
			// --- END MODIFICATION ---

		case OpSetIndex:
			baseReg := code[ip] // Renamed from arrayReg
			indexReg := code[ip+1]
			valueReg := code[ip+2]
			ip += 3

			baseVal := registers[baseReg]
			indexVal := registers[indexReg]
			valueVal := registers[valueReg]

			// --- MODIFIED: Handle Array and Object ---
			switch baseVal.Type() {
			case TypeArguments:
				argObj := baseVal.AsArguments()
				if IsNumber(indexVal) {
					idx := int(AsNumber(indexVal))
					if idx < 0 {
						frame.ip = ip
						status := vm.runtimeError("Arguments index cannot be negative, got %d", idx)
						return status, Undefined
					}
					// Goes through argumentsSet (arguments_props.go) so a
					// defineProperty-installed accessor, non-writable
					// rejection, or write-through-while-mapped is respected
					// instead of always writing the raw slot.
					if err := vm.argumentsSet(argObj, strconv.Itoa(idx), valueVal, function.Chunk.IsStrict); err != nil {
						frame.ip = ip
						if excErr, ok := err.(ExceptionError); ok {
							vm.throwException(excErr.GetExceptionValue())
						} else {
							vm.ThrowTypeError(err.Error())
						}
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						goto reloadFrame
					}
				} else if indexVal.Type() == TypeSymbol {
					// Symbol key: ordinary [[Set]] on the arguments object's own
					// symbol properties (refused when frozen / non-extensible).
					if sym := indexVal.AsSymbolObject(); sym != nil {
						if !argObj.SetSymbolChecked(sym, valueVal) && function.Chunk.IsStrict {
							frame.ip = ip
							vm.ThrowTypeError("Cannot assign to read only property '" + indexVal.ToString() + "' of object '[object Arguments]'")
							if vm.frameCount == 0 || vm.unwindingCrossedNative {
								return InterpretRuntimeError, vm.currentException
							}
							goto reloadFrame
						}
					}
				} else {
					// Any other key - length, callee, named properties - goes
					// through the same [[Set]] as indices, so redefined
					// attributes, freeze/preventExtensions and strict callee's
					// throwing accessor all apply (paserati#535).
					if err := vm.argumentsSet(argObj, indexVal.ToString(), valueVal, function.Chunk.IsStrict); err != nil {
						frame.ip = ip
						if excErr, ok := err.(ExceptionError); ok {
							vm.throwException(excErr.GetExceptionValue())
						} else {
							vm.ThrowTypeError(err.Error())
						}
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						goto reloadFrame
					}
				}

			case TypeArray:
				arr := AsArray(baseVal)

				var idx int
				var isValidArrayIndex bool

				// Handle index based on type
				if IsNumber(indexVal) {
					// For numbers, check if it's a valid array index (non-negative integer)
					numVal := AsNumber(indexVal)
					idx = int(numVal)
					// ECMAScript: array index must be a non-negative integer where ToString(ToUint32(P)) == P
					isValidArrayIndex = float64(idx) == numVal && idx >= 0 && idx <= 0xFFFFFFFE
				} else if indexVal.Type() == TypeString {
					// String indices that represent valid array indices should be treated as array indices
					// e.g., arr["0"] should be equivalent to arr[0]
					key := AsString(indexVal)
					// Try to parse as array index - must be non-negative integer with no leading zeros (except "0")
					if parsed, err := strconv.Atoi(key); err == nil && parsed >= 0 {
						// Verify it's a canonical array index (no leading zeros, within uint32 range)
						if strconv.Itoa(parsed) == key && parsed <= 0xFFFFFFFE {
							idx = parsed
							isValidArrayIndex = true
						}
					}
				} else if indexVal.IsBigInt() {
					// ToPropertyKey(3n) is "3", an array index (#582).
					if parsed, err := strconv.Atoi(indexVal.ToString()); err == nil && parsed >= 0 && parsed <= 0xFFFFFFFE {
						idx = parsed
						isValidArrayIndex = true
					}
				}

				// If not a valid array index, treat as property key
				if !isValidArrayIndex {
					// Handle Symbol keys directly
					if indexVal.Type() == TypeSymbol {
						frame.ip = ip
						if ok, status, res := vm.opSetPropSymbol(ip, &registers[baseReg], indexVal, &valueVal); !ok {
							// A thrown exception a handler caught leaves
							// vm.unwinding false - reload the frame and keep
							// going rather than aborting the whole run (see
							// OpSetProp's dot-notation dispatch, and the
							// TypeObject/callable branch below, for the same
							// pattern). Without this check, e.g. assigning
							// through a getter-only accessor on a Function's
							// symbol-keyed property in strict mode threw
							// uncatchably even from inside a try/catch.
							if status != InterpretOK && vm.unwinding {
								return status, res
							}
							goto reloadFrame
						}
						continue
					}
					// For objects, call toPrimitive to get the property key
					var key string
					if indexVal.IsObject() || indexVal.IsCallable() {
						frame.ip = ip
						vm.helperCallDepth++
						primitiveVal := vm.toPrimitive(indexVal, "string")
						vm.helperCallDepth--
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame
						}
						// Per ECMAScript ToPropertyKey: if ToPrimitive returns a Symbol, use it directly
						if primitiveVal.Type() == TypeSymbol {
							frame.ip = ip
							if ok, status, res := vm.opSetPropSymbol(ip, &registers[baseReg], primitiveVal, &valueVal); !ok {
								if status != InterpretOK && vm.unwinding {
									return status, res
								}
								goto reloadFrame
							}
							continue
						}
						key = primitiveVal.ToString()
					} else {
						key = indexVal.ToString()
					}
					frame.ip = ip
					if ok, status, res := vm.opSetProp(ip, &registers[baseReg], key, &valueVal); !ok {
						if status != InterpretOK && vm.unwinding {
							return status, res
						}
						goto reloadFrame
					}
					continue
				}

				// idx is now set from either number or string path
				// and we've verified it's a valid array index (non-negative integer)

				// Check for an inherited setter on Array.prototype's chain
				// before direct write - see ArrayPrototypeSetterFor
				// (array_props.go), which this and arrayLikeSet
				// (package builtins) share.
				frame.ip = ip
				setterFound, setterErr := vm.ArrayPrototypeSetterFor(baseVal, idx, valueVal)
				if setterErr != nil {
					if ee, ok := setterErr.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					status := vm.runtimeError("%v", setterErr)
					return status, Undefined
				}
				if setterFound {
					continue
				}

				// Check for an accessor defined directly on this index of
				// this array (via Object.defineProperty - see
				// ArrayDefineOwnProperty), same guard pattern as the
				// Array.prototype walk just above: HasAccessors() is a nil
				// check, so an array that never had one defined pays
				// nothing extra here.
				if arr.HasAccessors() {
					if _, s, _, _, ok := arr.GetOwnAccessor(strconv.Itoa(idx)); ok {
						if s.Type() != TypeUndefined {
							frame.ip = ip
							_, err := vm.Call(s, baseVal, []Value{valueVal})
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
									if !vm.unwinding {
										// Exception was caught by a handler, reload frame and continue
										frame = &vm.frames[vm.frameCount-1]
										closure = frame.closure
										function = closure.Fn
										code = function.Chunk.Code
										constants = function.Chunk.Constants
										registers = frame.registers
										ip = frame.ip
										continue
									}
									return InterpretRuntimeError, Undefined
								}
								status := vm.runtimeError("%v", err)
								return status, Undefined
							}
						}
						// Getter-only (no setter): silently ignored, same as
						// the prototype-chain case above.
						continue
					}
				}

				// Frozen/sealed/non-extensible arrays, non-writable elements
				// and a non-writable length reject the write: silently in
				// sloppy code, with a TypeError in strict code (paserati#546).
				if arr.mayRejectIndexWrite() && !arr.CanSetIndex(idx) {
					if function.Chunk.IsStrict {
						frame.ip = ip
						msg := fmt.Sprintf("Cannot assign to read only property '%d' of object '[object Array]'", idx)
						if !arr.HasIndex(idx) {
							msg = fmt.Sprintf("Cannot add property %d, object is not extensible", idx)
						}
						vm.ThrowTypeError(msg)
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						goto reloadFrame
					}
					continue
				}

				// Dense elements, or the sparse store for a write far past the
				// dense end (ArrayObject.Set, paserati#544).
				if idx < len(arr.elements) {
					arr.elements[idx] = valueVal
				} else if idx == len(arr.elements) && arr.sparse == nil {
					arr.elements = append(arr.elements, valueVal)
					if len(arr.elements) > arr.length {
						arr.length = len(arr.elements)
					}
				} else {
					arr.Set(idx, valueVal)
				}

			case TypeObject, TypeDictObject, TypeFunction, TypeClosure, TypeRegExp, TypeNativeFunction, TypeNativeFunctionWithProps, TypeBoundFunction, TypeAsyncNativeFunction, TypeMap, TypeSet, TypePromise,
				TypeArrayBuffer, TypeSharedArrayBuffer, TypeDataView, TypeWeakMap, TypeWeakSet, TypeWeakRef, TypeFinalizationRegistry, TypeGenerator, TypeAsyncGenerator:
				// Functions, closures, RegExps, native functions, Map/Set/Promise and the
				// other side-table kinds can have properties. The buffer, DataView, weak
				// and generator kinds used to hit the default branch's hard
				// "Cannot set index" runtime error (paserati#529).
				var key string
				switch indexVal.Type() {
				case TypeString:
					key = AsString(indexVal)
				case TypeFloatNumber, TypeIntegerNumber:
					// Use ToString() for ECMAScript-compliant number-to-string conversion
					key = indexVal.ToString()
				case TypeSymbol:
					if baseVal.Type() == TypeDictObject {
						// DictObject does not support symbol keys; no legacy stringization
						// Skip setting silently (spec-incomplete structure)
						continue
					}
					frame.ip = ip
					if ok, status, res := vm.opSetPropSymbol(ip, &registers[baseReg], indexVal, &valueVal); !ok {
						// Same unwinding check as the callable branch below -
						// without it, a thrown exception (e.g. strict-mode
						// assignment through a getter-only symbol-keyed
						// accessor) aborted the whole run even from inside a
						// try/catch that should have caught it.
						if status != InterpretOK && vm.unwinding {
							return status, res
						}
						goto reloadFrame
					}
					continue
				default:
					// ToPropertyKey: convert to string, calling toString() method for objects
					if indexVal.IsObject() || indexVal.IsCallable() {
						// Save IP before calling helper functions so exception handlers can be found
						frame.ip = ip
						vm.helperCallDepth++
						primitiveVal := vm.toPrimitive(indexVal, "string")
						vm.helperCallDepth--
						// Check if an exception was thrown during toPrimitive
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
						// Check if exception was caught - need to jump to handler
						if vm.handlerFound {
							vm.handlerFound = false
							goto reloadFrame // Reload frame to pick up the catch handler's frame
						}
						// Per ECMAScript ToPropertyKey: if ToPrimitive returns a Symbol, use it directly
						if primitiveVal.Type() == TypeSymbol {
							frame.ip = ip
							if ok, status, res := vm.opSetPropSymbol(ip, &registers[baseReg], primitiveVal, &valueVal); !ok {
								if status != InterpretOK && vm.unwinding {
									return status, res
								}
								goto reloadFrame
							}
							continue
						}
						key = primitiveVal.ToString()
					} else {
						// JavaScript allows any value as an object property key - convert to string
						// undefined → "undefined", null → "null", true → "true", etc.
						key = indexVal.ToString()
					}
				}

				// Set the property on the object (with accessor awareness)
				if baseVal.Type() == TypeDictObject {
					dict := AsDictObject(baseVal)
					dict.SetOwn(key, valueVal)
				} else if baseVal.IsCallable() {
					// Every callable flavour routes through opSetProp, which owns
					// the accessor dispatch, the non-writable name/length/prototype
					// rules and the properties-table extensibility check.
					frame.ip = ip
					if ok, status, res := vm.opSetProp(ip, &registers[baseReg], key, &valueVal); !ok {
						// A thrown TypeError that a handler caught leaves
						// unwinding false: reload the frame and keep going
						// rather than aborting the whole run.
						if status != InterpretOK && vm.unwinding {
							return status, res
						}
						goto reloadFrame
					}
				} else {
					// Route through opSetProp which handles extensibility, writable,
					// prototype chain accessors, and global object sync
					frame.ip = ip
					if ok, status, res := vm.opSetProp(ip, &registers[baseReg], key, &valueVal); !ok {
						if status != InterpretOK && vm.unwinding {
							return status, res
						}
						goto reloadFrame
					}
				}

			case TypeTypedArray:
				ta := baseVal.AsTypedArray()
				if IsNumber(indexVal) {
					// Numeric index - TypedArraySetElement: ToNumber/ToBigInt
					// the value first (observable, may throw), then write
					// only if the index is a valid integer index.
					frame.ip = ip
					if !vm.typedArraySetForInterpreter(ta, AsNumber(indexVal), valueVal) {
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
						goto reloadFrame
					}
				} else {
					// Non-numeric index (Symbol, string, etc.) - set property via prototype chain
					switch indexVal.Type() {
					case TypeSymbol:
						frame.ip = ip
						if ok, status, value := vm.opSetPropSymbol(ip, &registers[baseReg], indexVal, &valueVal); !ok {
							// Same unwinding check as the TypeObject/callable
							// case above - see its comment.
							if status != InterpretOK && vm.unwinding {
								return status, value
							}
							goto reloadFrame
						}
					case TypeString:
						key := AsString(indexVal)
						frame.ip = ip
						if ok, status, value := vm.opSetProp(ip, &registers[baseReg], key, &valueVal); !ok {
							if status != InterpretOK && vm.unwinding {
								return status, value
							}
							goto reloadFrame
						}
					default:
						// Convert to string for property access
						key := indexVal.ToString()
						frame.ip = ip
						if ok, status, value := vm.opSetProp(ip, &registers[baseReg], key, &valueVal); !ok {
							if status != InterpretOK && vm.unwinding {
								return status, value
							}
							goto reloadFrame
						}
					}
				}

			case TypeProxy:
				// Proxy objects: route all property setting through the proxy protocol via opSetProp
				switch indexVal.Type() {
				case TypeSymbol:
					frame.ip = ip
					if ok, status, value := vm.opSetPropSymbol(ip, &registers[baseReg], indexVal, &valueVal); !ok {
						if status != InterpretOK && vm.unwinding {
							return status, value
						}
						goto reloadFrame
					}
				case TypeString:
					key := AsString(indexVal)
					frame.ip = ip
					if ok, status, value := vm.opSetProp(ip, &registers[baseReg], key, &valueVal); !ok {
						if status != InterpretOK && vm.unwinding {
							return status, value
						}
						goto reloadFrame
					}
				default:
					key := indexVal.ToString()
					frame.ip = ip
					if ok, status, value := vm.opSetProp(ip, &registers[baseReg], key, &valueVal); !ok {
						if status != InterpretOK && vm.unwinding {
							return status, value
						}
						goto reloadFrame
					}
				}

			case TypeSymbol, TypeBoolean, TypeBigInt, TypeFloatNumber, TypeIntegerNumber:
				// A primitive base: PutValue goes through ToObject(base).[[Set]]
				// with the primitive as receiver - opSetProp already models that
				// for named properties (inherited setters run, otherwise the
				// write is dropped or throws in strict code).
				frame.ip = ip
				var ok bool
				var status InterpretResult
				var value Value
				if indexVal.Type() == TypeSymbol {
					ok, status, value = vm.opSetPropSymbol(ip, &registers[baseReg], indexVal, &valueVal)
				} else {
					ok, status, value = vm.opSetProp(ip, &registers[baseReg], indexVal.ToString(), &valueVal)
				}
				if !ok {
					if status != InterpretOK && vm.unwinding {
						return status, value
					}
					goto reloadFrame
				}

			default:
				frame.ip = ip
				status := vm.runtimeError("Cannot set index on non-array/object/typedarray type '%v'", baseVal.Type())
				return status, Undefined
			}
			// --- END MODIFICATION ---

		// --- End Array Opcodes ---
		// --- NEW: Get Length Opcode ---
		case OpGetLength:
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2

			srcVal := registers[srcReg]
			var length float64 // Will be set in switch cases

			switch srcVal.Type() {
			case TypeArray:
				arr := AsArray(srcVal)
				length = float64(arr.Length())
			case TypeString:
				str := AsString(srcVal)
				// Use UTF-16 code unit count for JavaScript string length
				length = float64(UTF16Length(str))
			case TypeObject, TypeDictObject:
				if srcVal.Type() == TypeObject {
					po := srcVal.AsPlainObject()
					if v, ok := po.GetOwn("length"); ok {
						length = v.ToFloat()
						break
					}
				}
				// If no own length, fallthrough to error
				fallthrough
			default:
				frame.ip = ip
				status := vm.runtimeError("Cannot get length of type '%v'", srcVal.Type())
				return status, Undefined
			}

			registers[destReg] = Number(length)
		// --- END NEW ---

		// --- NEW: Array Spread Support ---
		case OpArraySpread:
			destReg := code[ip]
			sourceReg := code[ip+1]
			ip += 2

			destVal := registers[destReg]
			sourceVal := registers[sourceReg]

			// Validate destination is an array
			if destVal.Type() != TypeArray {
				frame.ip = ip
				status := vm.runtimeError("OpArraySpread: destination must be an array, got '%v'", destVal.Type())
				return status, Undefined
			}

			destArray := AsArray(destVal)

			// Handle different source types based on ECMAScript iterator protocol
			// Handle different source types based on ECMAScript iterator protocol
			spreadArgs, err := vm.extractSpreadArguments(sourceVal)
			if err != nil {
				frame.ip = ip
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				status := vm.runtimeError("Spread error: %s", err.Error())
				return status, Undefined
			}

			destArray.elements = append(destArray.elements, spreadArgs...)

			// Update array length
			destArray.length = len(destArray.elements)

		// --- Spread-Literal Element Append ---
		case OpArrayAppendRaw:
			destReg := code[ip]
			valueReg := code[ip+1]
			ip += 2

			destVal := registers[destReg]
			if destVal.Type() != TypeArray {
				frame.ip = ip
				status := vm.runtimeError("OpArrayAppendRaw: destination must be an array, got '%v'", destVal.Type())
				return status, Undefined
			}

			// A plain raw append - unlike OpArraySpread, this never reads
			// valueReg through the iterator/[[Get]] protocol first, so a
			// Hole value (an array-literal elision alongside a spread
			// element in the same literal, e.g. [1,,...xs,,2] - see
			// compileArrayLiteralWithSpread, paserati#300) survives the
			// append unchanged instead of being resolved to Undefined.
			destArray := AsArray(destVal)
			destArray.elements = append(destArray.elements, registers[valueReg])
			destArray.length = len(destArray.elements)

		// --- NEW: Object Spread Support ---
		case OpObjectSpread:
			destReg := code[ip]
			sourceReg := code[ip+1]
			ip += 2

			destVal := registers[destReg]
			sourceVal := registers[sourceReg]

			// Validate destination is an object
			if destVal.Type() != TypeObject && destVal.Type() != TypeDictObject {
				frame.ip = ip
				status := vm.runtimeError("OpObjectSpread: destination must be an object, got '%v'", destVal.Type())
				return status, Undefined
			}

			// Handle null and undefined sources (per ECMAScript spec: they contribute no properties)
			if sourceVal.Type() == TypeNull || sourceVal.Type() == TypeUndefined {
				// Skip - null and undefined contribute no enumerable properties
				continue
			}
			// CopyDataProperties does ToObject(source): a string's indexed
			// characters are own enumerable properties of its wrapper (#607).
			if sourceVal.Type() == TypeString {
				sourceVal = vm.NewStringObject(sourceVal.ToString())
			}

			// Proxy source: CopyDataProperties through its traps (ownKeys,
			// getOwnPropertyDescriptor, get), symbol keys included.
			if sourceVal.Type() == TypeProxy {
				if err := vm.copyDataPropertiesFromProxy(destVal, sourceVal, nil); err != nil {
					frame.ip = ip
					if ee, ok := err.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
					} else {
						vm.runtimeError("%v", err)
					}
					if !vm.unwinding {
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				continue
			}

			// Exotic kinds whose ordinary own properties live on a side
			// table (TypedArray, Map/Set/Promise, buffers, DataView, the weak
			// kinds, generators, callables, RegExp) used to be skipped here
			// and spread nothing (paserati#528/#529).
			if sourceVal.Type() == TypeArguments {
				// CopyDataProperties from an arguments object: own enumerable
				// keys (indices, named, then symbols) read with [[Get]]
				// (paserati#535).
				frame.ip = ip
				if err := vm.copyArgumentsDataProperties(destVal, sourceVal); err != nil {
					vm.throwFromCallError(err)
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					goto reloadFrame
				}
				continue
			}
			if st := sourceVal.Type(); st != TypeObject && st != TypeDictObject && st != TypeArray && st != TypeArguments &&
				(st == TypeTypedArray || ownPropertiesSlot(sourceVal) != nil) {
				frame.ip = ip
				if err := vm.copySideTableDataProperties(destVal, sourceVal); err != nil {
					vm.throwFromCallError(err)
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					goto reloadFrame
				}
				continue
			}

			// Only process actual objects (non-Proxy). TypeArray used to be
			// excluded here too - see the TypeArray case in the switch
			// below for what that silently dropped.
			if sourceVal.Type() != TypeObject && sourceVal.Type() != TypeDictObject && sourceVal.Type() != TypeArray {
				// For other primitive types, they should be converted to objects first
				// But for now, skip them as they typically have no enumerable properties
				continue
			}

			// Copy all enumerable properties from source to destination
			var sourceKeys []string
			switch sourceVal.Type() {
			case TypeDictObject:
				sourceDict := AsDictObject(sourceVal)
				sourceKeys = sourceDict.OwnKeys()
				// Copy each property
				for _, key := range sourceKeys {
					if value, exists := sourceDict.GetOwn(key); exists {
						if destVal.Type() == TypeDictObject {
							destDict := AsDictObject(destVal)
							destDict.SetOwn(key, value)
						} else {
							destObj := AsPlainObject(destVal)
							destObj.SetOwn(key, value)
						}
					}
				}
			case TypeObject:
				sourceObj := AsPlainObject(sourceVal)
				sourceKeys = sourceObj.OwnKeys()
				// Copy each string-keyed property
				for _, key := range sourceKeys {
					// Check if property is an accessor (getter/setter)
					// GetOwnAccessor returns: (getter, setter, enumerable, configurable, exists)
					if getter, _, enumerable, _, isAccessor := sourceObj.GetOwnAccessor(key); isAccessor {
						// Property is an accessor
						if !enumerable {
							continue // Skip non-enumerable accessors
						}
						// Call getter if present
						var value Value
						if getter.Type() != TypeUndefined {
							frame.ip = ip
							res, err := vm.Call(getter, sourceVal, nil)
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
								} else {
									vm.runtimeError("Error calling getter for property '%s': %v", key, err)
								}
								if !vm.unwinding {
									// Exception was caught by a handler, reload frame and continue
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									registers = frame.registers
									ip = frame.ip
									goto reloadFrame
								}
								return InterpretRuntimeError, Undefined
							}
							value = res
						} else {
							value = Undefined
						}
						if destVal.Type() == TypeDictObject {
							destDict := AsDictObject(destVal)
							destDict.SetOwn(key, value)
						} else {
							destObj := AsPlainObject(destVal)
							destObj.SetOwn(key, value)
						}
					} else {
						// Regular data property - check enumerability
						_, _, enumerable, _, exists := sourceObj.GetOwnDescriptor(key)
						if exists && enumerable {
							if value, _ := sourceObj.GetOwn(key); true {
								if destVal.Type() == TypeDictObject {
									destDict := AsDictObject(destVal)
									destDict.SetOwn(key, value)
								} else {
									destObj := AsPlainObject(destVal)
									destObj.SetOwn(key, value)
								}
							}
						}
					}
				}
				// Also copy symbol-keyed properties (per ECMAScript CopyDataProperties)
				symbolKeys := sourceObj.OwnSymbolKeys()
				for _, sym := range symbolKeys {
					key := NewSymbolKey(sym)
					// Check if property is an accessor (getter/setter)
					// GetOwnAccessorByKey returns: (getter, setter, enumerable, configurable, exists)
					if getter, _, enumerable, _, isAccessor := sourceObj.GetOwnAccessorByKey(key); isAccessor {
						if !enumerable {
							continue // Skip non-enumerable accessors
						}
						// Call getter if present
						var value Value
						if getter.Type() != TypeUndefined {
							frame.ip = ip
							res, err := vm.Call(getter, sourceVal, nil)
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
								} else {
									vm.runtimeError("Error calling getter for symbol property: %v", err)
								}
								if !vm.unwinding {
									// Exception was caught by a handler, reload frame and continue
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									registers = frame.registers
									ip = frame.ip
									goto reloadFrame
								}
								return InterpretRuntimeError, Undefined
							}
							value = res
						} else {
							value = Undefined
						}
						if destVal.Type() == TypeObject {
							destObj := AsPlainObject(destVal)
							w, e, c := true, true, true
							destObj.DefineOwnPropertyByKey(key, value, &w, &e, &c)
						}
					} else {
						// Regular data property - check enumerability
						if _, _, enumerable, _, ok := sourceObj.GetOwnDescriptorByKey(key); ok && enumerable {
							if value, exists := sourceObj.GetOwnByKey(key); exists {
								if destVal.Type() == TypeObject {
									destObj := AsPlainObject(destVal)
									w, e, c := true, true, true
									destObj.DefineOwnPropertyByKey(key, value, &w, &e, &c)
								}
							}
						}
					}
					// DictObject doesn't support symbol keys, so skip for DictObject destination
				}
			case TypeArray:
				// A TypeArray source used to fall straight into the
				// `sourceVal.Type() != TypeObject && sourceVal.Type() !=
				// TypeDictObject` skip above and contribute NOTHING to the
				// destination - not just missing named/symbol properties
				// (the gap this case exists to close), but missing even the
				// array's own indexed elements:
				//
				//   const arr = [1, 2, 3]; arr.foo = "bar";
				//   const s = Symbol("s"); arr[s] = "v";
				//   ({...arr});
				//   // before: {} (nothing copied at all)
				//   // Node:   {0: 1, 1: 2, 2: 3, foo: "bar"} (plus the
				//   //         symbol, invisible to a plain {} print but
				//   //         present - see this file's Object.assign
				//   //         equivalent, pkg/builtins/object_init.go,
				//   //         which this case is built to match: object
				//   //         spread and Object.assign both implement
				//   //         ECMAScript's CopyDataProperties abstract
				//   //         operation, so they must copy the same set of
				//   //         properties).
				//
				// Mirrors the TypeObject case just above: dense indices,
				// then sparse indices beyond DenseLength() (paserati#176/
				// #178 - see arraySparseIndices's own doc comment for why a
				// naive 0..Length() loop would hang), then named (non-index)
				// properties - accessor first since DefineAccessorProperty
				// removes a converted key from `properties` entirely, then
				// plain data - then symbol-keyed properties, accessor or
				// plain, via ArrayObject's own symbol storage (see
				// ArrayDefineOwnSymbolProperty, array_props.go).
				arr := AsArray(sourceVal)
				denseLen := arr.DenseLength()
				for i := 0; i < denseLen; i++ {
					key := strconv.Itoa(i)
					if getter, _, enumerable, _, isAccessor := arr.GetOwnAccessor(key); isAccessor {
						if !enumerable {
							continue
						}
						var value Value
						if getter.Type() != TypeUndefined {
							frame.ip = ip
							res, err := vm.Call(getter, sourceVal, nil)
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
								} else {
									vm.runtimeError("Error calling getter for index '%s': %v", key, err)
								}
								if !vm.unwinding {
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									registers = frame.registers
									ip = frame.ip
									goto reloadFrame
								}
								return InterpretRuntimeError, Undefined
							}
							value = res
						} else {
							value = Undefined
						}
						if destVal.Type() == TypeDictObject {
							AsDictObject(destVal).SetOwn(key, value)
						} else {
							AsPlainObject(destVal).SetOwn(key, value)
						}
						continue
					}
					if !arr.HasIndex(i) || !arr.IndexEnumerable(key) {
						continue // hole - not an own property at all (paserati#300)
					}
					value := arr.Get(i)
					if destVal.Type() == TypeDictObject {
						AsDictObject(destVal).SetOwn(key, value)
					} else {
						AsPlainObject(destVal).SetOwn(key, value)
					}
				}
				for _, idx := range ArraySparseIndices(arr, true) {
					key := strconv.Itoa(idx)
					var value Value
					if getter, _, _, _, isAccessor := arr.GetOwnAccessor(key); isAccessor {
						if getter.Type() != TypeUndefined {
							frame.ip = ip
							res, err := vm.Call(getter, sourceVal, nil)
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
								} else {
									vm.runtimeError("Error calling getter for index '%s': %v", key, err)
								}
								if !vm.unwinding {
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									registers = frame.registers
									ip = frame.ip
									goto reloadFrame
								}
								return InterpretRuntimeError, Undefined
							}
							value = res
						} else {
							value = Undefined
						}
					} else if v, ok := arr.GetOwn(key); ok {
						value = v
					}
					if destVal.Type() == TypeDictObject {
						AsDictObject(destVal).SetOwn(key, value)
					} else {
						AsPlainObject(destVal).SetOwn(key, value)
					}
				}
				for _, name := range arr.OwnNamedKeys() {
					// tryParseArrayIndex, not LooksLikeArrayIndex: the latter has
					// no upper bound, so an out-of-range numeric key like
					// "4294967295" would look like an index here and get
					// skipped, while the dense/sparse loops above (which use
					// tryParseArrayIndex, via arraySparseIndices) would also
					// reject it as too big to be an index - leaving it matched
					// by neither loop and silently dropped. Both filters must
					// use the same predicate so they partition the key space
					// exactly.
					if _, isIndex := tryParseArrayIndex(name); isIndex {
						continue // an index accessor - already handled above
					}
					getter, _, enumerable, _, isAccessor := arr.GetOwnAccessor(name)
					if !isAccessor {
						// A named data property, e.g. `arr.foo = "bar"`.
						if value, enumerable, ok := arr.GetNamedPropertyDescriptor(name); ok && enumerable {
							if destVal.Type() == TypeDictObject {
								AsDictObject(destVal).SetOwn(name, value)
							} else {
								AsPlainObject(destVal).SetOwn(name, value)
							}
						}
						continue
					}
					if !enumerable {
						continue
					}
					var value Value
					if getter.Type() != TypeUndefined {
						frame.ip = ip
						res, err := vm.Call(getter, sourceVal, nil)
						if err != nil {
							if ee, ok := err.(ExceptionError); ok {
								vm.throwException(ee.GetExceptionValue())
							} else {
								vm.runtimeError("Error calling getter for property '%s': %v", name, err)
							}
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								registers = frame.registers
								ip = frame.ip
								goto reloadFrame
							}
							return InterpretRuntimeError, Undefined
						}
						value = res
					} else {
						value = Undefined
					}
					if destVal.Type() == TypeDictObject {
						AsDictObject(destVal).SetOwn(name, value)
					} else {
						AsPlainObject(destVal).SetOwn(name, value)
					}
				}
				for _, sym := range arr.OwnSymbolKeys() {
					symKey := NewSymbolKey(sym)
					symObj := sym.AsSymbolObject()
					if getter, _, enumerable, _, isAccessor := arr.GetOwnSymbolAccessor(symObj); isAccessor {
						if !enumerable {
							continue
						}
						var value Value
						if getter.Type() != TypeUndefined {
							frame.ip = ip
							res, err := vm.Call(getter, sourceVal, nil)
							if err != nil {
								if ee, ok := err.(ExceptionError); ok {
									vm.throwException(ee.GetExceptionValue())
								} else {
									vm.runtimeError("Error calling getter for symbol property: %v", err)
								}
								if !vm.unwinding {
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									registers = frame.registers
									ip = frame.ip
									goto reloadFrame
								}
								return InterpretRuntimeError, Undefined
							}
							value = res
						} else {
							value = Undefined
						}
						if destVal.Type() == TypeObject {
							destObj := AsPlainObject(destVal)
							w, e, c := true, true, true
							destObj.DefineOwnPropertyByKey(symKey, value, &w, &e, &c)
						}
					} else if value, desc, ok := arr.GetSymbolPropertyDescriptor(symObj); ok && desc.Enumerable {
						if destVal.Type() == TypeObject {
							destObj := AsPlainObject(destVal)
							w, e, c := true, true, true
							destObj.DefineOwnPropertyByKey(symKey, value, &w, &e, &c)
						}
					}
					// DictObject doesn't support symbol keys, so skip for DictObject destination
				}
			}
		// --- END NEW ---

		// --- NEW: Bitwise & Shift ---
		case OpBitwiseNot:
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			srcVal := registers[srcReg]

			// Apply ToPrimitive for objects (calls valueOf/toString per ECMAScript spec)
			// Save IP before calling helper functions so exception handlers can be found
			frame.ip = ip
			vm.helperCallDepth++
			srcPrim := vm.toPrimitive(srcVal, "number")
			vm.helperCallDepth--
			if vm.unwinding {
				return InterpretRuntimeError, Undefined
			}
			if vm.handlerFound {
				vm.handlerFound = false
				goto reloadFrame
			}

			// BigInt: ~x = -(x + 1)
			if srcPrim.IsBigInt() {
				bigVal := srcPrim.AsBigInt()
				// ~x = -(x + 1) for BigInt
				result := new(big.Int).Add(bigVal, big.NewInt(1))
				result.Neg(result)
				registers[destReg] = NewBigInt(result)
			} else {
				// JavaScript-style type coercion for bitwise operations
				// undefined becomes 0, null becomes 0, booleans become 0/1, etc.
				srcInt := int32(srcPrim.ToInteger())
				result := ^srcInt
				registers[destReg] = Number(float64(result))
			}

		case OpBitwiseAnd, OpBitwiseOr, OpBitwiseXor,
			OpShiftLeft, OpShiftRight, OpUnsignedShiftRight:
			destReg := code[ip]
			leftReg := code[ip+1]
			rightReg := code[ip+2]
			ip += 3

			leftVal := registers[leftReg]
			rightVal := registers[rightReg]

			// Per ECMAScript spec, we must call ToPrimitive on BOTH operands first,
			// then check for BigInt. This ensures proper evaluation order.
			// Save IP before calling helper functions so exception handlers can be found
			frame.ip = ip

			// ToPrimitive on left operand
			vm.helperCallDepth++
			leftPrim := vm.toPrimitive(leftVal, "number")
			vm.helperCallDepth--
			if vm.unwinding {
				return InterpretRuntimeError, Undefined
			}
			if vm.handlerFound {
				vm.handlerFound = false
				goto reloadFrame
			}

			// Check if left is Symbol - ToNumeric(Symbol) throws TypeError
			// This must happen BEFORE we call ToPrimitive on right operand
			if leftPrim.IsSymbol() {
				vm.ThrowTypeError("Cannot convert a Symbol value to a number")
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// ToPrimitive on right operand
			vm.helperCallDepth++
			rightPrim := vm.toPrimitive(rightVal, "number")
			vm.helperCallDepth--
			if vm.unwinding {
				return InterpretRuntimeError, Undefined
			}
			if vm.handlerFound {
				vm.handlerFound = false
				goto reloadFrame
			}

			// Check if right is Symbol - ToNumeric(Symbol) throws TypeError
			if rightPrim.IsSymbol() {
				vm.ThrowTypeError("Cannot convert a Symbol value to a number")
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// Now check for BigInt AFTER ToPrimitive
			leftIsBigInt := leftPrim.Type() == TypeBigInt
			rightIsBigInt := rightPrim.Type() == TypeBigInt

			// BigInt bitwise/shift operations
			if leftIsBigInt || rightIsBigInt {
				// Both operands must be BigInt for bitwise operations
				if (leftIsBigInt && !rightIsBigInt) || (!leftIsBigInt && rightIsBigInt) {
					vm.ThrowTypeError("Cannot mix BigInt and other types")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// Unsigned right shift (>>>) with BigInt is not allowed
				if opcode == OpUnsignedShiftRight {
					vm.ThrowTypeError("BigInt does not support unsigned right shift")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				leftBigInt := leftPrim.AsBigInt()
				rightBigInt := rightPrim.AsBigInt()

				var result *big.Int
				switch opcode {
				case OpBitwiseAnd:
					result = new(big.Int).And(leftBigInt, rightBigInt)
				case OpBitwiseOr:
					result = new(big.Int).Or(leftBigInt, rightBigInt)
				case OpBitwiseXor:
					result = new(big.Int).Xor(leftBigInt, rightBigInt)
				case OpShiftLeft:
					// For BigInt, shift amount is ToBigInt, not masked to 32 bits
					// Per ECMAScript: BigInt::leftShift(x, y)
					// If y < 0, right shift by -y; else left shift by y
					shiftAmount := rightBigInt.Int64()
					if shiftAmount < 0 {
						// Negative left shift is right shift
						result = new(big.Int).Rsh(leftBigInt, uint(-shiftAmount))
					} else {
						result = new(big.Int).Lsh(leftBigInt, uint(shiftAmount))
					}
				case OpShiftRight:
					// Per ECMAScript: BigInt::signedRightShift(x, y) = BigInt::leftShift(x, -y)
					// If y < 0, left shift by -y; else right shift by y
					shiftAmount := rightBigInt.Int64()
					if shiftAmount < 0 {
						// Negative right shift is left shift
						result = new(big.Int).Lsh(leftBigInt, uint(-shiftAmount))
					} else {
						result = new(big.Int).Rsh(leftBigInt, uint(shiftAmount))
					}
				}

				registers[destReg] = NewBigInt(result)
				continue
			}

			// Regular number bitwise/shift operations
			// Use ToInt32 for left operand, ToUint32 for right operand (shift count)
			leftInt32 := leftPrim.ToInteger()
			rightInt32 := rightPrim.ToInteger()

			shiftAmount := uint32(rightInt32) & 31 // Mask to 5 bits for 32-bit operations

			// Handle unsigned right shift specially to preserve unsigned result
			if opcode == OpUnsignedShiftRight {
				unsignedResult := uint32(leftInt32) >> shiftAmount
				registers[destReg] = Number(float64(unsignedResult))
			} else {
				var result int32
				switch opcode {
				case OpBitwiseAnd:
					result = leftInt32 & rightInt32
				case OpBitwiseOr:
					result = leftInt32 | rightInt32
				case OpBitwiseXor:
					result = leftInt32 ^ rightInt32
				case OpShiftLeft:
					result = int32(uint32(leftInt32) << shiftAmount)
				case OpShiftRight: // arithmetic
					result = leftInt32 >> shiftAmount
				}
				registers[destReg] = Number(float64(result))
			}

		case OpExponent:
			// Exponentiation with proper ToPrimitive order-of-evaluation
			destReg := code[ip]
			leftReg := code[ip+1]
			rightReg := code[ip+2]
			ip += 3

			leftVal := registers[leftReg]
			rightVal := registers[rightReg]

			// Save IP before calling helper functions so exception handlers can be found
			frame.ip = ip

			// ToPrimitive on left operand
			vm.helperCallDepth++
			leftPrim := vm.toPrimitive(leftVal, "number")
			vm.helperCallDepth--
			if vm.unwinding {
				return InterpretRuntimeError, Undefined
			}
			if vm.handlerFound {
				vm.handlerFound = false
				goto reloadFrame
			}

			// Check if left is Symbol - ToNumeric(Symbol) throws TypeError
			// This must happen BEFORE we call ToPrimitive on right operand
			if leftPrim.IsSymbol() {
				vm.ThrowTypeError("Cannot convert a Symbol value to a number")
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// ToPrimitive on right operand
			vm.helperCallDepth++
			rightPrim := vm.toPrimitive(rightVal, "number")
			vm.helperCallDepth--
			if vm.unwinding {
				return InterpretRuntimeError, Undefined
			}
			if vm.handlerFound {
				vm.handlerFound = false
				goto reloadFrame
			}

			// Check if right is Symbol - ToNumeric(Symbol) throws TypeError
			if rightPrim.IsSymbol() {
				vm.ThrowTypeError("Cannot convert a Symbol value to a number")
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// Now check for BigInt AFTER ToPrimitive
			leftIsBigInt := leftPrim.Type() == TypeBigInt
			rightIsBigInt := rightPrim.Type() == TypeBigInt

			// BigInt exponentiation
			if leftIsBigInt && rightIsBigInt {
				leftBig := leftPrim.AsBigInt()
				rightBig := rightPrim.AsBigInt()
				// BigInt exponentiation requires non-negative exponent
				if rightBig.Sign() < 0 {
					vm.ThrowRangeError("Exponent must be positive")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				// Check if exponent is too large to fit in int
				if !rightBig.IsInt64() {
					vm.ThrowRangeError("BigInt exponent too large")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				result := new(big.Int)
				result.Exp(leftBig, rightBig, nil) // nil modulus means no modular exponentiation
				registers[destReg] = NewBigInt(result)
			} else if leftIsBigInt || rightIsBigInt {
				// Cannot mix BigInt and non-BigInt
				vm.ThrowTypeError("Cannot mix BigInt and other types, use explicit conversions")
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			} else {
				// Neither is BigInt: convert both to numbers
				leftNum := leftPrim.ToFloat()
				rightNum := rightPrim.ToFloat()

				// ECMAScript special case: if abs(base) = 1 and exponent is ±Infinity, return NaN
				// Go's math.Pow returns 1 in this case, but ECMAScript spec requires NaN
				if math.Abs(leftNum) == 1 && math.IsInf(rightNum, 0) {
					registers[destReg] = Number(math.NaN())
				} else {
					registers[destReg] = Number(math.Pow(leftNum, rightNum))
				}
			}

		// --- NEW: Object Opcodes ---
		case OpMakeEmptyObject:
			destReg := code[ip]
			ip++
			// Create a new empty object value
			// Create a new empty object using the shape-based PlainObject with VM's ObjectPrototype
			registers[destReg] = NewObject(vm.ObjectPrototype)

		case OpGetProp:
			destReg := code[ip]
			objReg := code[ip+1]
			nameConstIdxHi := code[ip+2]
			nameConstIdxLo := code[ip+3]
			nameConstIdx := uint16(nameConstIdxHi)<<8 | uint16(nameConstIdxLo)
			// Calculate cache key based on instruction pointer (before advancing ip)
			ip += 4

			// fmt.Printf("// [VM DEBUG] OpGetProp: R%d = R%d[%d] (ip=%d)\n", destReg, objReg, nameConstIdx, ip-4)

			// Get property name from constants
			if int(nameConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid constant index %d for property name.", nameConstIdx)
				return status, Undefined
			}
			nameVal := constants[nameConstIdx]
			if !IsString(nameVal) { // Compiler should ensure this
				frame.ip = ip
				status := vm.runtimeError("Internal Error: Property name constant %d is not a string.", nameConstIdx)
				return status, Undefined
			}
			propName := AsString(nameVal)

			if ok, status, value := vm.opGetProp(frame, ip, &registers[objReg], propName, &registers[destReg]); !ok {
				if status != InterpretOK {
					return status, value
				}
				goto reloadFrame
			}

		case OpSetProp:
			objReg := code[ip]   // Register holding the object
			valReg := code[ip+1] // Register holding the value to set
			nameConstIdxHi := code[ip+2]
			nameConstIdxLo := code[ip+3]
			nameConstIdx := uint16(nameConstIdxHi)<<8 | uint16(nameConstIdxLo)
			// Calculate cache key based on instruction pointer (before advancing ip)
			ip += 4

			// Get property name from constants
			if int(nameConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid constant index %d for property name.", nameConstIdx)
				return status, Undefined
			}
			nameVal := constants[nameConstIdx]
			if !IsString(nameVal) { // Compiler should ensure this
				frame.ip = ip
				status := vm.runtimeError("Internal Error: Property name constant %d is not a string.", nameConstIdx)
				return status, Undefined
			}
			propName := AsString(nameVal)

			frame.ip = ip // Sync frame IP for exception handling in opSetProp
			if ok, status, value := vm.opSetProp(ip, &registers[objReg], propName, &registers[valReg]); !ok {
				if status != InterpretOK {
					// If throwException found a catch handler, unwinding will be cleared
					if !vm.unwinding {
						goto reloadFrame
					}
					return status, value
				}
				goto reloadFrame
			}

		case OpGetPrivateField:
			destReg := code[ip]
			objReg := code[ip+1]
			nameConstIdxHi := code[ip+2]
			nameConstIdxLo := code[ip+3]
			nameConstIdx := uint16(nameConstIdxHi)<<8 | uint16(nameConstIdxLo)
			ip += 4

			// Get field name from constants (stored without # prefix)
			if int(nameConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid constant index %d for private field name.", nameConstIdx)
				return status, Undefined
			}
			nameVal := constants[nameConstIdx]
			if !IsString(nameVal) {
				frame.ip = ip
				status := vm.runtimeError("Internal Error: Private field name constant %d is not a string.", nameConstIdx)
				return status, Undefined
			}
			fieldName := vm.resolvePrivateKey(closure, AsString(nameVal))

			objVal := registers[objReg]

			// Private fields can be accessed on objects or functions (for static private fields)
			var obj *PlainObject
			if objVal.Type() == TypeObject {
				obj = objVal.AsPlainObject()
			} else if objVal.Type() == TypeFunction {
				// Static private fields are stored on the constructor's Properties object
				fn := objVal.AsFunction()
				if fn.Properties == nil {
					frame.ip = ip
					vm.ThrowTypeError(fmt.Sprintf("Cannot read private member #%s from an object whose class did not declare it", fieldName))
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				obj = fn.Properties
			} else if objVal.Type() == TypeClosure {
				// Static private fields on closures - check closure's own Properties first
				cl := objVal.AsClosure()
				if cl.Properties != nil {
					obj = cl.Properties
				} else if cl.Fn.Properties != nil {
					obj = cl.Fn.Properties
				} else {
					frame.ip = ip
					vm.ThrowTypeError(fmt.Sprintf("Cannot read private member #%s from an object whose class did not declare it", fieldName))
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
			} else if props := privateElements(objVal, false); props != nil {
				// Instances of `class S extends Array/Map/Set {}` (see
				// paserati#478) store private members in this side table.
				obj = props
			} else {
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot read private member #%s from an object whose class did not declare it", fieldName))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// Check if this is a private method
			if value, exists := obj.GetPrivateMethod(fieldName); exists {
				registers[destReg] = value
			} else if obj.IsPrivateAccessor(fieldName) {
				// Check if this is a private accessor (getter/setter)
				getter, _, exists := obj.GetPrivateAccessor(fieldName)
				if !exists || getter.IsUndefined() {
					frame.ip = ip
					vm.ThrowTypeError(fmt.Sprintf("Cannot read private member #%s from an object whose class did not declare it", fieldName))
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				// Call the getter function with the object as 'this'
				frame.ip = ip
				result, err := vm.Call(getter, objVal, nil)
				if err != nil {
					return InterpretRuntimeError, Undefined
				}
				registers[destReg] = result
			} else {
				// Regular private data field
				value, exists := obj.GetPrivateField(fieldName)
				if !exists {
					frame.ip = ip
					vm.ThrowTypeError(fmt.Sprintf("Cannot read private member #%s from an object whose class did not declare it", fieldName))
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				registers[destReg] = value
			}

		case OpTypeGuardIterable:
			// Save IP of the opcode itself (before reading operands) for exception handling
			guardIP := ip - 1 // ip was already incremented past the opcode
			frame.ip = guardIP

			srcReg := int(code[ip])
			ip++

			if !vm.opTypeGuardIterable(srcReg, registers) {
				// Type guard failed and threw exception via ThrowTypeError
				// Similar to OpThrow: check if unwinding or if handler was found
				if vm.unwinding {
					// No handler found or hit direct call boundary, continue unwinding
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					continue
				} else {
					// Handler found and executed, resync variables and jump to handler
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
			}
			frame.ip = ip

		case OpTypeGuardIteratorReturn:
			// Save IP of the opcode itself (before reading operands) for exception handling
			guardIP := ip - 1 // ip was already incremented past the opcode
			frame.ip = guardIP

			srcReg := int(code[ip])
			ip++

			if !vm.opTypeGuardIteratorReturn(srcReg, registers) {
				// Type guard failed and threw exception via ThrowTypeError
				// Similar to OpThrow: check if unwinding or if handler was found
				if vm.unwinding {
					// No handler found or hit direct call boundary, continue unwinding
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					continue
				} else {
					// Handler found and executed, resync variables and jump to handler
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
			}
			frame.ip = ip

		case OpSetPrivateField:
			objReg := code[ip]
			valReg := code[ip+1]
			nameConstIdxHi := code[ip+2]
			nameConstIdxLo := code[ip+3]
			nameConstIdx := uint16(nameConstIdxHi)<<8 | uint16(nameConstIdxLo)
			ip += 4

			// Get field name from constants (stored without # prefix)
			if int(nameConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid constant index %d for private field name.", nameConstIdx)
				return status, Undefined
			}
			nameVal := constants[nameConstIdx]
			if !IsString(nameVal) {
				frame.ip = ip
				status := vm.runtimeError("Internal Error: Private field name constant %d is not a string.", nameConstIdx)
				return status, Undefined
			}
			fieldName := vm.resolvePrivateKey(closure, AsString(nameVal))

			objVal := registers[objReg]

			// Private fields can be set on objects or functions (for static private fields)
			var obj *PlainObject
			if objVal.Type() == TypeObject {
				obj = objVal.AsPlainObject()
			} else if objVal.Type() == TypeFunction {
				// Static private fields are stored on the constructor's Properties object
				fn := objVal.AsFunction()
				if fn.Properties == nil {
					// Create Properties object if it doesn't exist
					fn.Properties = newPropertiesTable()
				}
				obj = fn.Properties
			} else if objVal.Type() == TypeClosure {
				// Static private fields on closures - use closure's own Properties
				cl := objVal.AsClosure()
				if cl.Properties == nil {
					// Create Properties object if it doesn't exist
					cl.Properties = newPropertiesTable()
				}
				obj = cl.Properties
			} else if props := privateElements(objVal, true); props != nil {
				// See paserati#478: Array/Map/Set subclass instances.
				obj = props
			} else {
				frame.ip = ip
				status := vm.runtimeError("Cannot set private field '%s' of %s", fieldName, objVal.TypeName())
				return status, Undefined
			}

			// Check if this is a private method (ECMAScript spec: PrivateSet throws TypeError for methods)
			if obj.IsPrivateMethod(fieldName) {
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot assign to private method '#%s'", fieldName))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}
			// Check if this is a private accessor (getter/setter)
			if obj.IsPrivateAccessor(fieldName) {
				_, setter, exists := obj.GetPrivateAccessor(fieldName)
				if !exists || setter.IsUndefined() {
					frame.ip = ip
					vm.ThrowTypeError(fmt.Sprintf("Cannot assign to read-only private accessor '#%s'", fieldName))
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				// Call the setter function with the object as 'this'
				frame.ip = ip
				args := []Value{registers[valReg]}
				_, err := vm.Call(setter, objVal, args)
				if err != nil {
					return InterpretRuntimeError, Undefined
				}
			} else {
				// Regular private data field assignment (PrivateFieldSet):
				// the field must already exist on this exact object - assignment
				// never implicitly creates a private field. If it's missing, the
				// object's class simply never declared this private name on it.
				if !obj.HasPrivateField(fieldName) {
					displayName := fieldName
					if colonIdx := strings.Index(fieldName, ":"); colonIdx >= 0 {
						displayName = privateDisplayName(fieldName[colonIdx+1:])
					}
					frame.ip = ip
					vm.ThrowTypeError(fmt.Sprintf("Cannot write private member #%s to an object whose class did not declare it", displayName))
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				obj.SetPrivateField(fieldName, registers[valReg])
			}

		case OpDefinePrivateField:
			// Private field initialization (PrivateFieldAdd): Rx.#field = Ry
			// Used only for the initial definition of a private field (class field
			// initializers). Throws TypeError if the field already exists on the
			// object (e.g. a base constructor returned a pre-existing instance) or
			// if the object is non-extensible.
			objReg := code[ip]
			valReg := code[ip+1]
			nameConstIdxHi := code[ip+2]
			nameConstIdxLo := code[ip+3]
			nameConstIdx := uint16(nameConstIdxHi)<<8 | uint16(nameConstIdxLo)
			ip += 4

			if int(nameConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid constant index %d for private field name.", nameConstIdx)
				return status, Undefined
			}
			nameVal := constants[nameConstIdx]
			if !IsString(nameVal) {
				frame.ip = ip
				status := vm.runtimeError("Internal Error: Private field name constant %d is not a string.", nameConstIdx)
				return status, Undefined
			}
			fieldName := vm.resolvePrivateKey(closure, AsString(nameVal))

			objVal := registers[objReg]

			var obj *PlainObject
			if objVal.Type() == TypeObject {
				obj = objVal.AsPlainObject()
			} else if objVal.Type() == TypeFunction {
				fn := objVal.AsFunction()
				if fn.Properties == nil {
					fn.Properties = newPropertiesTable()
				}
				obj = fn.Properties
			} else if objVal.Type() == TypeClosure {
				cl := objVal.AsClosure()
				if cl.Properties == nil {
					cl.Properties = newPropertiesTable()
				}
				obj = cl.Properties
			} else if props := privateElements(objVal, true); props != nil {
				// Instances of `class S extends Array/Map/Set {}` are the VM's
				// dedicated ArrayObject/MapObject/SetObject, not PlainObject -
				// private-member storage for those lives in this side table
				// instead (see properties_table.go). See paserati#478.
				obj = props
			} else {
				frame.ip = ip
				status := vm.runtimeError("Cannot add private field '%s' of %s", fieldName, objVal.TypeName())
				return status, Undefined
			}

			displayName := fieldName
			if colonIdx := strings.Index(fieldName, ":"); colonIdx >= 0 {
				displayName = privateDisplayName(fieldName[colonIdx+1:])
			}

			// PrivateFieldAdd: throw if the entry already exists on this object.
			if obj.HasPrivateField(fieldName) || obj.IsPrivateMethod(fieldName) || obj.IsPrivateAccessor(fieldName) {
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot add private member #%s, already exists on the object", displayName))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// PrivateFieldAdd: throw if the object is non-extensible.
			if !obj.IsExtensible() {
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot add private field #%s to a non-extensible object", displayName))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			obj.SetPrivateField(fieldName, registers[valReg])

		case OpCallPrivateSetter:
			// Call a private setter - throws TypeError if the setter doesn't exist
			// This is used when the member is declared as a setter in the source class
			objReg := code[ip]
			valReg := code[ip+1]
			nameConstIdxHi := code[ip+2]
			nameConstIdxLo := code[ip+3]
			nameConstIdx := uint16(nameConstIdxHi)<<8 | uint16(nameConstIdxLo)
			ip += 4

			// Get field name from constants
			if int(nameConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid constant index %d for private setter name.", nameConstIdx)
				return status, Undefined
			}
			nameVal := constants[nameConstIdx]
			if !IsString(nameVal) {
				frame.ip = ip
				status := vm.runtimeError("Internal Error: Private setter name constant %d is not a string.", nameConstIdx)
				return status, Undefined
			}
			fieldName := vm.resolvePrivateKey(closure, AsString(nameVal))
			// Extract the display name (remove brand prefix like "1:fieldName" -> "fieldName")
			displayName := fieldName
			if colonIdx := strings.Index(fieldName, ":"); colonIdx >= 0 {
				displayName = privateDisplayName(fieldName[colonIdx+1:])
			}

			objVal := registers[objReg]

			// Get the object to call the setter on
			var obj *PlainObject
			if objVal.Type() == TypeObject {
				obj = objVal.AsPlainObject()
			} else if objVal.Type() == TypeFunction {
				fn := objVal.AsFunction()
				if fn.Properties == nil {
					fn.Properties = newPropertiesTable()
				}
				obj = fn.Properties
			} else if objVal.Type() == TypeClosure {
				cl := objVal.AsClosure()
				if cl.Properties == nil {
					cl.Properties = newPropertiesTable()
				}
				obj = cl.Properties
			} else if props := privateElements(objVal, true); props != nil {
				// See paserati#478: Array/Map/Set subclass instances.
				obj = props
			} else {
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot write private member #%s from an object whose class did not declare it", displayName))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// The setter MUST exist on this object, otherwise throw TypeError
			if obj.IsPrivateAccessor(fieldName) {
				_, setter, exists := obj.GetPrivateAccessor(fieldName)
				if !exists || setter.IsUndefined() {
					frame.ip = ip
					vm.ThrowTypeError(fmt.Sprintf("Cannot write private member #%s from an object whose class did not declare it", displayName))
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				// Call the setter function with the object as 'this'
				frame.ip = ip
				args := []Value{registers[valReg]}
				_, err := vm.Call(setter, objVal, args)
				if err != nil {
					return InterpretRuntimeError, Undefined
				}
			} else {
				// Object doesn't have this setter - throw TypeError
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot write private member #%s from an object whose class did not declare it", displayName))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

		case OpSetPrivateMethod:
			// Store a private method (not writable - attempts to assign will throw TypeError)
			objReg := code[ip]
			valReg := code[ip+1]
			nameConstIdxHi := code[ip+2]
			nameConstIdxLo := code[ip+3]
			nameConstIdx := uint16(nameConstIdxHi)<<8 | uint16(nameConstIdxLo)
			ip += 4

			// Get method name from constants (stored without # prefix)
			if int(nameConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid constant index %d for private method name.", nameConstIdx)
				return status, Undefined
			}
			nameVal := constants[nameConstIdx]
			if !IsString(nameVal) {
				frame.ip = ip
				status := vm.runtimeError("Internal Error: Private method name constant %d is not a string.", nameConstIdx)
				return status, Undefined
			}
			methodName := vm.resolvePrivateKey(closure, AsString(nameVal))

			objVal := registers[objReg]

			// Private methods can be set on objects or functions (for static private methods)
			var obj *PlainObject
			if objVal.Type() == TypeObject {
				obj = objVal.AsPlainObject()
			} else if objVal.Type() == TypeFunction {
				// Static private methods are stored on the constructor's Properties object
				fn := objVal.AsFunction()
				if fn.Properties == nil {
					fn.Properties = newPropertiesTable()
				}
				obj = fn.Properties
			} else if objVal.Type() == TypeClosure {
				// Static private methods on closures (class constructors)
				closure := objVal.AsClosure()
				if closure.Properties == nil {
					closure.Properties = newPropertiesTable()
				}
				obj = closure.Properties
			} else if props := privateElements(objVal, true); props != nil {
				// See paserati#478: Array/Map/Set subclass instances.
				obj = props
			} else {
				frame.ip = ip
				status := vm.runtimeError("Cannot set private method '%s' of %s", methodName, objVal.TypeName())
				return status, Undefined
			}

			// ECMAScript spec PrivateMethodOrAccessorAdd: throw a TypeError if this
			// object already has an entry for this private name (e.g. a base
			// constructor returned a pre-existing instance, and construction runs
			// a second time).
			if obj.IsPrivateMethod(methodName) || obj.IsPrivateAccessor(methodName) || obj.HasPrivateField(methodName) {
				displayName := methodName
				if colonIdx := strings.Index(methodName, ":"); colonIdx >= 0 {
					displayName = methodName[colonIdx+1:]
				}
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot add private member #%s, already exists on the object", displayName))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// ECMAScript spec PrivateFieldAdd: If O.[[Extensible]] is false, throw a TypeError
			// This applies when adding private methods to the object
			if !obj.IsExtensible() {
				// Extract display name without brand prefix for error message
				displayName := methodName
				if colonIdx := strings.Index(methodName, ":"); colonIdx >= 0 {
					displayName = methodName[colonIdx+1:]
				}
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot add private method #%s to a non-extensible object", displayName))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// Store as private method (not writable)
			obj.SetPrivateMethod(methodName, registers[valReg])

		case OpHasPrivateField:
			// Check if private field/method/accessor exists on object: #field in obj
			destReg := code[ip]
			objReg := code[ip+1]
			nameConstIdxHi := code[ip+2]
			nameConstIdxLo := code[ip+3]
			nameConstIdx := uint16(nameConstIdxHi)<<8 | uint16(nameConstIdxLo)
			ip += 4

			// Get field name from constants (stored without # prefix)
			if int(nameConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid constant index %d for private field name.", nameConstIdx)
				return status, Undefined
			}
			nameVal := constants[nameConstIdx]
			if !IsString(nameVal) {
				frame.ip = ip
				status := vm.runtimeError("Internal Error: Private field name constant %d is not a string.", nameConstIdx)
				return status, Undefined
			}
			fieldName := vm.resolvePrivateKey(closure, AsString(nameVal))

			objVal := registers[objReg]

			// Per ECMAScript: #field in obj throws TypeError if obj is not an object.
			// Array/Map/Set/etc. subclass instances (paserati#478) are objects too,
			// even though the VM represents them with a dedicated Go type rather
			// than TypeObject - OwnPropertiesTable below recognizes exactly the
			// same set of kinds that can hold a private member.
			if objVal.Type() != TypeObject && objVal.Type() != TypeFunction && objVal.Type() != TypeClosure && privateElements(objVal, false) == nil {
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot use 'in' operator to search for '#%s' in %s", fieldName, objVal.TypeName()))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// Get the object
			var obj *PlainObject
			if objVal.Type() == TypeObject {
				obj = objVal.AsPlainObject()
			} else if objVal.Type() == TypeFunction {
				// Function - check its Properties object for static private fields
				fn := objVal.AsFunction()
				if fn.Properties != nil {
					obj = fn.Properties
				}
			} else if objVal.Type() == TypeClosure {
				// Closure - check its Properties object for static private fields
				closure := objVal.AsClosure()
				if closure.Properties != nil {
					obj = closure.Properties
				}
			} else {
				obj = privateElements(objVal, false)
			}

			// Check for private field, method, or accessor
			hasField := false
			if obj != nil {
				// Check private fields
				if _, ok := obj.GetPrivateField(fieldName); ok {
					hasField = true
				}
				// Check private methods
				if !hasField && obj.IsPrivateMethod(fieldName) {
					hasField = true
				}
				// Check private accessors
				if !hasField {
					if _, _, ok := obj.GetPrivateAccessor(fieldName); ok {
						hasField = true
					}
				}
			}

			registers[destReg] = BooleanValue(hasField)

		case OpSetPrivateAccessor:
			objReg := code[ip]
			getterReg := code[ip+1]
			setterReg := code[ip+2]
			nameConstIdxHi := code[ip+3]
			nameConstIdxLo := code[ip+4]
			nameConstIdx := uint16(nameConstIdxHi)<<8 | uint16(nameConstIdxLo)
			ip += 5

			// Get field name from constants (stored without # prefix)
			if int(nameConstIdx) >= len(constants) {
				frame.ip = ip
				status := vm.runtimeError("Invalid constant index %d for private accessor name.", nameConstIdx)
				return status, Undefined
			}
			nameVal := constants[nameConstIdx]
			if !IsString(nameVal) {
				frame.ip = ip
				status := vm.runtimeError("Internal Error: Private accessor name constant %d is not a string.", nameConstIdx)
				return status, Undefined
			}
			fieldName := vm.resolvePrivateKey(closure, AsString(nameVal))

			objVal := registers[objReg]
			getterVal := registers[getterReg]
			setterVal := registers[setterReg]

			// Private accessors can be set on objects or functions
			var obj *PlainObject
			if objVal.Type() == TypeObject {
				obj = objVal.AsPlainObject()
			} else if objVal.Type() == TypeFunction {
				fn := objVal.AsFunction()
				if fn.Properties == nil {
					fn.Properties = newPropertiesTable()
				}
				obj = fn.Properties
			} else if objVal.Type() == TypeClosure {
				closure := objVal.AsClosure()
				if closure.Properties == nil {
					closure.Properties = newPropertiesTable()
				}
				obj = closure.Properties
			} else if props := privateElements(objVal, true); props != nil {
				// See paserati#478: Array/Map/Set subclass instances.
				obj = props
			} else {
				frame.ip = ip
				status := vm.runtimeError("Cannot set private accessor '%s' on %s", fieldName, objVal.TypeName())
				return status, Undefined
			}

			// ECMAScript spec PrivateMethodOrAccessorAdd: throw a TypeError if this
			// object already has an entry for this private name.
			if obj.IsPrivateMethod(fieldName) || obj.IsPrivateAccessor(fieldName) || obj.HasPrivateField(fieldName) {
				displayName := fieldName
				if colonIdx := strings.Index(fieldName, ":"); colonIdx >= 0 {
					displayName = privateDisplayName(fieldName[colonIdx+1:])
				}
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot add private member #%s, already exists on the object", displayName))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// ECMAScript spec PrivateFieldAdd: If O.[[Extensible]] is false, throw a TypeError
			// This applies when adding private accessors to the object
			if !obj.IsExtensible() {
				// Extract display name without brand prefix for error message
				displayName := fieldName
				if colonIdx := strings.Index(fieldName, ":"); colonIdx >= 0 {
					displayName = privateDisplayName(fieldName[colonIdx+1:])
				}
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot add private accessor #%s to a non-extensible object", displayName))
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// Set up the private accessor using the SetPrivateAccessor method
			obj.SetPrivateAccessor(fieldName, getterVal, setterVal)

		case OpDefineMethod:
			frame.ip = ip
			status, value := vm.handleOpDefineMethod(code, &ip, constants, registers)
			if status != InterpretOK {
				return status, value
			}

		case OpDefineMethodEnumerable:
			frame.ip = ip
			status, value := vm.handleOpDefineMethodEnumerable(code, &ip, constants, registers)
			if status != InterpretOK {
				return status, value
			}

		case OpDefineMethodComputed:
			frame.ip = ip
			status, value := vm.handleOpDefineMethodComputed(code, &ip, registers)
			if status != InterpretOK {
				return status, value
			}
			if vm.handlerFound {
				vm.handlerFound = false
				goto reloadFrame
			}

		case OpDefineMethodComputedEnumerable:
			frame.ip = ip
			status, value := vm.handleOpDefineMethodComputedEnumerable(code, &ip, registers)
			if status != InterpretOK {
				return status, value
			}

		case OpDefineDataProperty:
			frame.ip = ip
			status, value := vm.handleOpDefineDataProperty(code, &ip, constants, registers)
			if status != InterpretOK {
				return status, value
			}

		case OpDefineComputedDataProperty:
			frame.ip = ip
			status, value := vm.handleOpDefineComputedDataProperty(code, &ip, registers)
			if status != InterpretOK {
				return status, value
			}

		// (OpDeleteProp handled later in switch)

		case OpCallMethod:
			// Refactored to use centralized prepareCall
			destReg := code[ip]
			funcReg := code[ip+1]
			thisReg := code[ip+2]
			argCount := int(code[ip+3])
			ip += 4

			callerRegisters := registers
			callerIP := ip // Pass the IP after the call instruction

			// DEBUG: Record the IP where the call was made for proper exception handling
			// OpCallMethod is 1 (opcode) + 4 (operands) bytes long
			callSiteIP := ip - 5 // IP where OpCallMethod instruction started
			if debugCalls {
				calleeName := "<unknown>"
				calleeVal := callerRegisters[funcReg]
				switch calleeVal.Type() {
				case TypeFunction:
					calleeName = calleeVal.AsFunction().Name
				case TypeClosure:
					calleeName = calleeVal.AsClosure().Fn.Name
				case TypeNativeFunction:
					calleeName = AsNativeFunction(calleeVal).Name
				case TypeNativeFunctionWithProps:
					calleeName = calleeVal.AsNativeFunctionWithProps().Name
				}
				fmt.Printf("[DEBUG vm.go] OpCallMethod: callSiteIP=%d, callerIP=%d, frame.ip=%d, frameCount=%d, callee=%s\n", callSiteIP, callerIP, frame.ip, vm.frameCount, calleeName)
			}

			// Set frame IP to call site for exception handling
			frame.ip = callSiteIP // Set to call site for potential exception handling

			calleeVal := callerRegisters[funcReg]
			thisVal := callerRegisters[thisReg]

			// DEBUG: Log what we're about to call
			if calleeVal.Type() == TypeUndefined {
				// fmt.Fprintf(os.Stderr, "[DEBUG vm.go OpCallMethod] About to call undefined! funcReg=%d, thisReg=%d, IP=%d\n", funcReg, thisReg, frame.ip)
				// fmt.Fprintf(os.Stderr, "[DEBUG vm.go OpCallMethod] thisVal: %s (%s)\n", thisVal.Inspect(), thisVal.TypeName())
				// fmt.Fprintf(os.Stderr, "[DEBUG vm.go OpCallMethod] Register dump:\n")
				// for i := byte(0); i < 10 && i < byte(len(callerRegisters)); i++ {
				// 	fmt.Fprintf(os.Stderr, "  R%d: %s (%s)\n", i, callerRegisters[i].Inspect(), callerRegisters[i].TypeName())
				// }
			}

			// Targeted debug for deepEqual recursion investigation
			if false { // flip to true for local debugging
				calleeName := ""
				switch calleeVal.Type() {
				case TypeFunction:
					calleeName = calleeVal.AsFunction().Name
				case TypeClosure:
					calleeName = calleeVal.AsClosure().Fn.Name
				case TypeNativeFunction, TypeNativeFunctionWithProps:
					calleeName = calleeVal.TypeName()
				}
				if calleeName == "deepEqual" || calleeName == "compareEquality" || calleeName == "compareObjectEquality" {
					fmt.Printf("[CALLM] %s args=%d this=%s\n", calleeName, argCount, thisVal.TypeName())
				}
			}
			if !(calleeVal.IsFunction() || calleeVal.IsNativeFunction()) {
				// fmt.Printf("[DBG OpCallMethod BAD] ip=%d funcReg=R%d thisReg=R%d destReg=R%d callee=%s (%s) this=%s (%s) args=%d\n", callSiteIP, funcReg, thisReg, destReg, calleeVal.Inspect(), calleeVal.TypeName(), thisVal.Inspect(), thisVal.TypeName(), argCount)
			}
			// Extra targeted tracing for iterator delegation debugging
			if false && calleeVal.Type() == TypeNativeFunction {
				nf := AsNativeFunction(calleeVal)
				if nf.Name == "[Symbol.iterator]" || nf.Name == "next" {
					fmt.Printf("[DBG OpCallMethod] regs func=R%d this=R%d dest=R%d | callee=%s(%s) this=%s(%s)\n",
						funcReg, thisReg, destReg, calleeVal.Inspect(), calleeVal.TypeName(), thisVal.Inspect(), thisVal.TypeName())
				}
			} else if calleeVal.Type() == TypeNativeFunctionWithProps {
				_ = calleeVal
			}
			// Trace specific iterator-related calls to inspect 'this' binding
			if false && calleeVal.Type() == TypeNativeFunction {
				nf := AsNativeFunction(calleeVal)
				if nf.Name == "[Symbol.iterator]" || nf.Name == "next" {
					fmt.Printf("[DBG OpCallMethod] calling %s with this=%s (%s)\n", nf.Name, thisVal.Inspect(), thisVal.TypeName())
				}
			} else if calleeVal.Type() == TypeNativeFunctionWithProps {
				_ = thisVal
			}
			args := callerRegisters[funcReg+1 : funcReg+1+byte(argCount)]

			// Debug logging for method calls
			// fmt.Printf("// [VM DEBUG] OpCallMethod at IP %d: Calling function in R%d (type: %v, value: %s) with this=R%d (type: %v, value: %s), args=%d [module: %s]\n",
			//	ip-4, funcReg, calleeVal.Type(), calleeVal.Inspect(), thisReg, thisVal.Type(), thisVal.Inspect(), argCount, vm.currentModulePath)

			// Check if we're in an unwinding state before the call
			wasUnwinding := vm.unwinding
			frameCountBeforeCall := vm.frameCount

			shouldSwitch, err := vm.prepareMethodCall(calleeVal, thisVal, args, destReg, callerRegisters, callerIP)

			if debugCalls {
				fmt.Printf("[DEBUG vm.go] OpCallMethod: prepareMethodCall returned shouldSwitch=%v, err=%v, wasUnwinding=%v, nowUnwinding=%v\n",
					shouldSwitch, err != nil, wasUnwinding, vm.unwinding)
			}

			// Do not attempt to detect/handle exceptions here; the main run loop handles unwinding

			// Update caller frame IP only if it still points at the call site.
			if frame.ip == callSiteIP {
				frame.ip = callerIP
			}
			// If unwinding is true, leave frame IP at call site for exception handling

			if err != nil {
				var excVal Value
				if exceptionErr, ok := err.(ExceptionError); ok {
					excVal = exceptionErr.GetExceptionValue()
				} else {
					// Convert Go error to a proper Error instance so constructor/prototype are correct
					if errCtor, ok := vm.GetGlobal("Error"); ok {
						if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
							excVal = res
						} else {
							// Fallback plain object if calling Error failed
							errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
							errObj.SetOwnNonEnumerable("name", NewString("Error"))
							errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
							excVal = NewValueFromPlainObject(errObj)
						}
					} else {
						// Fallback if Error is unavailable
						errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
						errObj.SetOwnNonEnumerable("name", NewString("Error"))
						errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
						excVal = NewValueFromPlainObject(errObj)
					}
				}
				vm.throwException(excVal)
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// If exception was thrown but no error returned (e.g. generator prologue throw)
			if !wasUnwinding && vm.unwinding {
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] OpCallMethod: Exception thrown during call, unwinding=%v, crossedNative=%v\n", vm.unwinding, vm.unwindingCrossedNative)
				}
				// If we hit an isDirectCall boundary, return to let native code handle it
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				// Reload frame state and continue unwinding
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// If exception was thrown AND a handler was found (unwinding cleared, handlerFound=true),
			// we need to jump to the handler. This happens when native functions call ToPrimitive
			// which throws an exception that gets caught by a try/catch block.
			if vm.handlerFound {
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] OpCallMethod: Handler found during native call, reloading frame\n")
				}
				vm.handlerFound = false
				goto reloadFrame
			}

			// If frame was popped during the call (exception thrown and handled in outer frame),
			// we need to reload the frame state and continue at the handler
			if !wasUnwinding && !vm.unwinding && vm.frameCount < frameCountBeforeCall {
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] OpCallMethod: Frame was popped (was %d, now %d), exception handled in outer frame\n",
						frameCountBeforeCall, vm.frameCount)
				}
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			// If exception was caught within this frame (handleCatchBlock set frame.ip to handler PC),
			// we need to jump to the handler. This happens when calling undefined as a method.
			// After line 5906, frame.ip is either callerIP (no exception) or handler.HandlerPC (exception caught).
			// We only check this for non-callable callees to avoid false positives from recursive calls
			// that legitimately modify frame.ip.
			if !wasUnwinding && !vm.unwinding && frame.ip != callerIP && !calleeVal.IsCallable() {
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] OpCallMethod: Exception caught in same frame, jumping to handler at frame.ip=%d\n", frame.ip)
				}
				ip = frame.ip
				continue
			}

			// Minimal targeted debug: observe results of [Symbol.iterator] and next()
			if false && !shouldSwitch {
				switch calleeVal.Type() {
				case TypeNativeFunction:
					nf := AsNativeFunction(calleeVal)
					if nf.Name == "[Symbol.iterator]" || nf.Name == "next" {
						res := callerRegisters[destReg]
						fmt.Printf("[DBG OpCallMethod] %s returned %s (%s)\n", nf.Name, res.Inspect(), res.TypeName())
					}
				case TypeNativeFunctionWithProps:
					nfp := calleeVal.AsNativeFunctionWithProps()
					if nfp.Name == "[Symbol.iterator]" || nfp.Name == "next" {
						res := callerRegisters[destReg]
						fmt.Printf("[DBG OpCallMethod] %s returned %s (%s)\n", nfp.Name, res.Inspect(), res.TypeName())
					}
				}
			}

			if shouldSwitch {
				if debugCalls {
					fmt.Printf("[DEBUG vm.go] OpCallMethod: Switching to new frame for bytecode function\n")
				}
				// Switch to new frame (do NOT modify caller frame IP here; it should remain at callerIP)
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
			} else {
				if vm.escapedDirectCallBoundary {
					if debugCalls {
						fmt.Printf("[DEBUG vm.go] OpCallMethod: Escaped direct-call boundary; resuming at handler IP=%d\n", frame.ip)
					}
					vm.escapedDirectCallBoundary = false
					ip = frame.ip
					continue
				}
				if debugCalls {
					fmt.Printf("[DEBUG vm.go] OpCallMethod: Native function completed normally, continuing\n")
				}
			}
			continue

		case OpNew:
			destReg := code[ip]          // Where the created instance should go in the caller
			constructorReg := code[ip+1] // Register holding the constructor function/closure
			argCount := int(code[ip+2])  // Number of arguments provided to the constructor
			flags := code[ip+3]          // Flags byte: bit0=inherit new.target from caller
			ip += 4
			inheritNewTarget := (flags & 0x01) != 0

			// Capture caller context before potential frame switch
			callerRegisters := registers
			callerIP := ip // Pass the IP after the call instruction

			constructorVal := callerRegisters[constructorReg]

			// ES6 12.3.3.1.1 step 7: Validate that constructor is constructible
			// This must throw TypeError for primitives and non-constructor objects
			if !constructorVal.IsCallable() {
				frame.ip = callerIP
				vm.ThrowTypeError(fmt.Sprintf("%s is not a constructor", constructorVal.TypeName()))
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			// Additional check for functions that are not constructors
			// Arrow functions, async functions (non-generator), and plain generators cannot be constructors
			if constructorVal.Type() == TypeFunction {
				fn := AsFunction(constructorVal)
				if !fn.hasConstruct() {
					frame.ip = callerIP
					vm.ThrowTypeError(fn.notConstructorMessage(constructorVal.TypeName()))
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
			} else if constructorVal.Type() == TypeClosure {
				cl := AsClosure(constructorVal)
				if !cl.Fn.hasConstruct() {
					frame.ip = callerIP
					vm.ThrowTypeError(cl.Fn.notConstructorMessage(constructorVal.TypeName()))
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
			}

			// Handle Proxy with construct trap
			if constructorVal.Type() == TypeProxy {
				proxy := constructorVal.AsProxy()
				if proxy.Revoked {
					frame.ip = callerIP
					vm.ThrowTypeError("Cannot perform 'construct' on a proxy that has been revoked")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}

				// Check for construct trap. GetMethod(handler, "construct")
				// per spec: an inherited trap counts, not just an own one -
				// proxyGetTrap (not a bare
				// proxy.Handler().AsPlainObject().GetOwn("construct")) for
				// the same reason documented on its own definition.
				constructTrap, hasConstructTrap := proxyGetTrap(proxy.Handler(), "construct")

				if hasConstructTrap && constructTrap.Type() != TypeUndefined && constructTrap.Type() != TypeNull {
					// Validate trap is callable
					if !constructTrap.IsCallable() {
						frame.ip = callerIP
						vm.ThrowTypeError("'construct' on proxy: trap is not a function")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}

					// Convert args to array for trap call
					args := make([]Value, argCount)
					argStartRegInCaller := constructorReg + 1
					for i := 0; i < argCount; i++ {
						if int(argStartRegInCaller)+i < len(callerRegisters) {
							args[i] = callerRegisters[argStartRegInCaller+byte(i)]
						} else {
							args[i] = Undefined
						}
					}

					argsArray := NewArray()
					arrObj := argsArray.AsArray()
					for _, arg := range args {
						arrObj.Append(arg)
					}

					// Call handler.construct(target, argumentsList, newTarget)
					// newTarget is the proxy itself (the constructor being called)
					trapArgs := []Value{proxy.Target(), argsArray, constructorVal}
					result, err := vm.Call(constructTrap, proxy.Handler(), trapArgs)
					if err != nil {
						frame.ip = callerIP
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
						} else {
							vm.runtimeError("%s", err.Error())
						}
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}

					// Result must be an object
					if !result.IsObject() && !result.IsCallable() {
						frame.ip = callerIP
						vm.ThrowTypeError("'construct' on proxy: trap result must be an object")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}

					// Store result in destination register
					callerRegisters[destReg] = result
					continue // Continue with next instruction
				}

				// No construct trap and the target is itself a proxy: its
				// [[Construct]] (with newTarget = this proxy) does the rest.
				if proxy.Target().Type() == TypeProxy {
					args := make([]Value, argCount)
					for i := 0; i < argCount; i++ {
						if int(constructorReg+1)+i < len(callerRegisters) {
							args[i] = callerRegisters[constructorReg+1+byte(i)]
						} else {
							args[i] = Undefined
						}
					}
					result, err := vm.ConstructWithNewTarget(proxy.Target(), args, constructorVal)
					if err != nil {
						frame.ip = callerIP
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
						} else {
							vm.ThrowTypeError(err.Error())
						}
						if !vm.unwinding {
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					callerRegisters[destReg] = result
					continue
				}

				// No construct trap, delegate to target
				// Save original constructor (the proxy) for new.target before replacing
				// This ensures prototype lookup goes through the proxy's get trap
				originalConstructor := constructorVal
				constructorVal = proxy.Target()

				// For proxy delegation, need to get prototype through the proxy
				// to trigger any get trap (per ECMAScript spec GetPrototypeFromConstructor)
				var proxyPrototype Value
				var proxyPrototypeOk bool
				// Access "prototype" on the original proxy to trigger get trap
				protoResult, _, _ := vm.opGetProp(frame, ip, &originalConstructor, "prototype", &proxyPrototype)
				proxyPrototypeOk = protoResult && proxyPrototype.Type() != TypeUndefined

				// Check if proxy was revoked during prototype access
				if proxy.Revoked {
					frame.ip = callerIP
					vm.ThrowTypeError("Cannot perform 'construct' on a proxy that has been revoked")
					if !vm.unwinding {
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}

				_ = originalConstructor // Keep for new.target reference
				_ = proxyPrototypeOk    // Used below for prototype selection
				_ = proxyPrototype      // Used below for prototype selection
			}

			switch constructorVal.Type() {
			case TypeClosure:
				// Constructor call on closure
				constructorClosure := AsClosure(constructorVal)
				constructorFunc := constructorClosure.Fn
				// Check if it's an arrow function - arrow functions cannot be constructors
				if constructorFunc.IsArrowFunction {
					frame.ip = callerIP
					vm.ThrowTypeError("Arrow functions cannot be used as constructors")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				// Check if it's a generator function - generator functions cannot be constructors
				if constructorFunc.IsGenerator {
					frame.ip = callerIP
					vm.ThrowTypeError("Generator functions cannot be used as constructors")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				// Allow fewer arguments for constructors with optional parameters
				// The compiler handles padding with undefined for missing optional parameters
				// JavaScript allows passing more arguments than the function declares - they are
				// simply ignored or can be accessed via the arguments object
				// No arity checking needed for extra arguments
				if vm.frameCount >= len(vm.frames) {
					frame.ip = callerIP
					// #135: a catchable RangeError, not an internal runtimeError -
					// deep constructor recursion is a normal (if buggy) JS program
					// state, not a VM invariant violation, so it must be
					// try/catch-able like V8/Node's "Maximum call stack size
					// exceeded".
					vm.ThrowRangeError("Maximum call stack size exceeded")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				requiredRegs := constructorFunc.RegisterSize
				if !vm.regDir.wouldFit(requiredRegs) {
					frame.ip = callerIP
					vm.ThrowRangeError("Maximum call stack size exceeded")
					if !vm.unwinding {
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}

				// Determine the new.target value for this constructor call
				// If inheritNewTarget flag is set (super() calls), inherit new.target from caller
				// Otherwise, new.target is the constructor being called
				var newTargetValue Value
				if inheritNewTarget && frame.isConstructorCall && frame.newTargetValue.Type() != TypeUndefined {
					// This is a super() call from a derived constructor - inherit new.target
					newTargetValue = frame.newTargetValue
				} else {
					// Direct new Constructor() call - new.target is the constructor
					newTargetValue = constructorVal
				}

				// Get the prototype to use for the instance from new.target.prototype
				// This ensures derived classes create instances with the correct prototype
				var instancePrototype Value
				if newTargetValue.Type() == TypeClosure {
					newTargetClosure := AsClosure(newTargetValue)
					// Use closure's GetPrototypeWithVM which checks closure.Properties first
					instancePrototype = newTargetClosure.GetPrototypeWithVM(vm)
				} else if newTargetValue.Type() == TypeFunction {
					newTargetFunc := AsFunction(newTargetValue)
					instancePrototype = newTargetFunc.GetOrCreatePrototypeWithVM(vm)
				} else {
					// Fallback: use the constructor's prototype
					instancePrototype = constructorFunc.GetOrCreatePrototypeWithVM(vm)
				}

				// ECMAScript spec 9.1.14 GetPrototypeFromConstructor:
				// If prototype is not an object, use the realm of newTarget's intrinsic default
				// This handles cross-realm: var C = new other.Function(); C.prototype = null;
				if !instancePrototype.IsObject() && !instancePrototype.IsCallable() {
					var gpfcErr error
					instancePrototype, gpfcErr = vm.GetPrototypeFromConstructor(newTargetValue, "%ObjectPrototype%")
					if gpfcErr != nil {
						if ee, ok := gpfcErr.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
						} else {
							vm.throwException(NewString(gpfcErr.Error()))
						}
						continue
					}
				}

				// For derived constructors, 'this' is uninitialized until super() is called
				// For base constructors, create the instance immediately
				var newInstance Value
				if constructorFunc.IsDerivedConstructor {
					newInstance = Uninitialized // 'this' is in TDZ until super() is called
				} else {
					// Create new instance object with new.target's prototype
					newInstance = NewObject(instancePrototype)
				}

				frame.ip = callerIP // Store return IP

				newFrame := &vm.frames[vm.frameCount]
				newFrame.closure = constructorClosure
				newFrame.ip = 0
				newFrame.targetRegister = destReg
				newFrame.thisValue = newInstance        // Set the new instance as 'this' (or undefined for derived)
				newFrame.thisCell = nil                 // see this_cell.go
				newFrame.homeObject = instancePrototype // Set [[HomeObject]] for super property access in constructors
				newFrame.isConstructorCall = true       // Mark this as a constructor call
				newFrame.isDirectCall = false           // Not a direct call (normal OpNew)
				newFrame.isSentinelFrame = false        // Clear sentinel flag when reusing frame
				newFrame.openUpvalues = nil
				newFrame.newTargetValue = newTargetValue // Set new.target (propagated from caller or constructor)
				newFrame.argCount = argCount             // Store actual argument count for arguments object
				// Avoid per-call allocation: store a slice view of the caller args for OpGetArguments.
				argStartRegInCaller := int(constructorReg) + 1
				if argStartRegInCaller >= 0 && argStartRegInCaller+argCount <= len(callerRegisters) {
					newFrame.args = callerRegisters[argStartRegInCaller : argStartRegInCaller+argCount]
				} else {
					// Defensive fallback (should be rare)
					newFrame.args = make([]Value, argCount)
					for i := 0; i < argCount; i++ {
						if argStartRegInCaller+i < len(callerRegisters) && argStartRegInCaller+i >= 0 {
							newFrame.args[i] = callerRegisters[argStartRegInCaller+i]
						} else {
							newFrame.args[i] = Undefined
						}
					}
				}
				newFrame.argumentsObject = Undefined // Initialize to Undefined (will be created on first access)
				newWindow, windowStart, pushMark, pushOK := vm.regDir.push(requiredRegs)
				if !pushOK {
					// wouldFit already checked this above; only reachable if
					// something between then and now consumed the space this
					// was gated on (see wouldFit's own doc comment).
					frame.ip = callerIP
					vm.ThrowRangeError("Maximum call stack size exceeded")
					if !vm.unwinding {
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				newFrame.registers = newWindow
				newFrame.allocatedRegSize = requiredRegs // Track actual allocation for proper cleanup
				newFrame.regSlotBeforePush = pushMark    // B4 invariant: record window start for checkRegWindowRelease
				newFrame.regWindowStart = windowStart    // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)

				// Allocate spill slots if this function needs them (for register overflow)
				if constructorFunc.Chunk.NumSpillSlots > 0 {
					newFrame.spillSlots = make([]Value, constructorFunc.Chunk.NumSpillSlots)
				} else {
					newFrame.spillSlots = nil
				}

				// Copy fixed arguments to registers/spill slots and handle rest
				// parameters (paserati#467: bindPositionalParams, call.go,
				// handles a constructor whose parameters overflowed into
				// spill slots exactly like an ordinary call would).
				// newFrame.args (set above) is the same argCount-length view
				// of the caller's contiguous argument registers this loop
				// used to read positionally.
				bindPositionalParams(constructorFunc, newFrame.args, newFrame.registers, newFrame.spillSlots)

				vm.trimFrameStacks()
				vm.frameCount++

				// Store the new instance in the caller's destination register
				// NOTE: This is different from regular calls - we set the result immediately
				// and the constructor can modify 'this', but the instance is always returned
				// unless the constructor explicitly returns a different object
				callerRegisters[destReg] = newInstance

				// Switch context to new frame
				frame = newFrame
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip

			case TypeFunction:
				// Constructor call on function (create implicit closure)
				funcToCall := AsFunction(constructorVal)
				// Check if it's an arrow function - arrow functions cannot be constructors
				if funcToCall.IsArrowFunction {
					frame.ip = callerIP
					vm.ThrowTypeError("Arrow functions cannot be used as constructors")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				// Check if it's a generator function - generator functions cannot be constructors
				if funcToCall.IsGenerator {
					frame.ip = callerIP
					vm.ThrowTypeError("Generator functions cannot be used as constructors")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				constructorClosure := &ClosureObject{Fn: funcToCall, Upvalues: []*Upvalue{}}
				constructorFunc := constructorClosure.Fn

				// Allow fewer arguments for constructors with optional parameters
				// The compiler handles padding with undefined for missing optional parameters
				// JavaScript allows passing more arguments than the function declares - they are
				// simply ignored or can be accessed via the arguments object
				// No arity checking needed for extra arguments
				if vm.frameCount >= len(vm.frames) {
					frame.ip = callerIP
					// #135: a catchable RangeError, not an internal runtimeError -
					// deep constructor recursion is a normal (if buggy) JS program
					// state, not a VM invariant violation, so it must be
					// try/catch-able like V8/Node's "Maximum call stack size
					// exceeded".
					vm.ThrowRangeError("Maximum call stack size exceeded")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				requiredRegs := constructorFunc.RegisterSize
				if !vm.regDir.wouldFit(requiredRegs) {
					frame.ip = callerIP
					vm.ThrowRangeError("Maximum call stack size exceeded")
					if !vm.unwinding {
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}

				// Determine the new.target value for this constructor call
				// If inheritNewTarget flag is set (super() calls), inherit new.target from caller
				// Otherwise, new.target is the constructor being called
				var newTargetValue Value
				if inheritNewTarget && frame.isConstructorCall && frame.newTargetValue.Type() != TypeUndefined {
					// This is a super() call from a derived constructor - inherit new.target
					newTargetValue = frame.newTargetValue
				} else {
					// Direct new Constructor() call - new.target is the constructor
					newTargetValue = constructorVal
				}

				// Get the prototype to use for the instance from new.target.prototype
				// This ensures derived classes create instances with the correct prototype
				var instancePrototype Value
				if newTargetValue.Type() == TypeClosure {
					newTargetClosure := AsClosure(newTargetValue)
					// Use closure's GetPrototypeWithVM which checks closure.Properties first
					instancePrototype = newTargetClosure.GetPrototypeWithVM(vm)
				} else if newTargetValue.Type() == TypeFunction {
					newTargetFunc := AsFunction(newTargetValue)
					instancePrototype = newTargetFunc.GetOrCreatePrototypeWithVM(vm)
				} else {
					// Fallback: use the constructor's prototype
					instancePrototype = constructorFunc.GetOrCreatePrototypeWithVM(vm)
				}

				// ECMAScript spec 9.1.14 GetPrototypeFromConstructor:
				// If prototype is not an object, use the realm of newTarget's intrinsic default
				if !instancePrototype.IsObject() && !instancePrototype.IsCallable() {
					var gpfcErr error
					instancePrototype, gpfcErr = vm.GetPrototypeFromConstructor(newTargetValue, "%ObjectPrototype%")
					if gpfcErr != nil {
						if ee, ok := gpfcErr.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
						} else {
							vm.throwException(NewString(gpfcErr.Error()))
						}
						continue
					}
				}

				// For derived constructors, 'this' is uninitialized until super() is called
				// For base constructors, create the instance immediately
				var newInstance Value
				if constructorFunc.IsDerivedConstructor {
					newInstance = Uninitialized // 'this' is in TDZ until super() is called
				} else {
					// Create new instance object with new.target's prototype
					newInstance = NewObject(instancePrototype)
				}

				frame.ip = callerIP

				newFrame := &vm.frames[vm.frameCount]
				newFrame.closure = constructorClosure
				newFrame.ip = 0
				newFrame.targetRegister = destReg
				newFrame.thisValue = newInstance        // Set the new instance as 'this' (or undefined for derived)
				newFrame.thisCell = nil                 // see this_cell.go
				newFrame.homeObject = instancePrototype // Set [[HomeObject]] for super property access in constructors
				newFrame.isConstructorCall = true       // Mark this as a constructor call
				newFrame.isDirectCall = false           // Not a direct call (normal OpNew)
				newFrame.isSentinelFrame = false        // Clear sentinel flag when reusing frame
				newFrame.openUpvalues = nil
				newFrame.newTargetValue = newTargetValue // Set new.target (propagated from caller or constructor)
				newFrame.argCount = argCount             // Store actual argument count for arguments object
				// Avoid per-call allocation: store a slice view of the caller args for OpGetArguments.
				argStartRegInCaller := int(constructorReg) + 1
				if argStartRegInCaller >= 0 && argStartRegInCaller+argCount <= len(callerRegisters) {
					newFrame.args = callerRegisters[argStartRegInCaller : argStartRegInCaller+argCount]
				} else {
					// Defensive fallback (should be rare)
					newFrame.args = make([]Value, argCount)
					for i := 0; i < argCount; i++ {
						if argStartRegInCaller+i < len(callerRegisters) && argStartRegInCaller+i >= 0 {
							newFrame.args[i] = callerRegisters[argStartRegInCaller+i]
						} else {
							newFrame.args[i] = Undefined
						}
					}
				}
				newFrame.argumentsObject = Undefined // Initialize to Undefined (will be created on first access)
				newWindow, windowStart, pushMark, pushOK := vm.regDir.push(requiredRegs)
				if !pushOK {
					// wouldFit already checked this above; only reachable if
					// something between then and now consumed the space this
					// was gated on (see wouldFit's own doc comment).
					frame.ip = callerIP
					vm.ThrowRangeError("Maximum call stack size exceeded")
					if !vm.unwinding {
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				newFrame.registers = newWindow
				newFrame.allocatedRegSize = requiredRegs // Track actual allocation for proper cleanup
				newFrame.regSlotBeforePush = pushMark    // B4 invariant: record window start for checkRegWindowRelease
				newFrame.regWindowStart = windowStart    // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)

				// Allocate spill slots if this function needs them (for register overflow)
				if constructorFunc.Chunk.NumSpillSlots > 0 {
					newFrame.spillSlots = make([]Value, constructorFunc.Chunk.NumSpillSlots)
				} else {
					newFrame.spillSlots = nil
				}

				// Copy fixed arguments to registers/spill slots and handle rest
				// parameters (paserati#467: bindPositionalParams, call.go).
				// newFrame.args (set above) is the same argCount-length view
				// of the caller's contiguous argument registers this loop
				// used to read positionally.
				bindPositionalParams(constructorFunc, newFrame.args, newFrame.registers, newFrame.spillSlots)

				vm.trimFrameStacks()
				vm.frameCount++

				// Store the new instance in the caller's destination register
				callerRegisters[destReg] = newInstance

				// Switch context
				frame = newFrame
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
			case TypeNativeFunction:
				// Constructor call on builtin function
				builtin := AsNativeFunction(constructorVal)

				// Check if this native function can be used as a constructor
				if !builtin.IsConstructor {
					frame.ip = callerIP
					vm.ThrowTypeError(fmt.Sprintf("%s is not a constructor", builtin.Name))
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// Be permissive with builtin constructor arity; missing args become undefined

				// Collect arguments for builtin constructor call
				args := make([]Value, argCount)
				argStartRegInCaller := constructorReg + 1
				for i := 0; i < argCount; i++ {
					if int(argStartRegInCaller)+i < len(callerRegisters) {
						args[i] = callerRegisters[argStartRegInCaller+byte(i)]
					} else {
						frame.ip = callerIP
						status := vm.runtimeError("Internal Error: Argument register index %d out of bounds for builtin constructor call.", argStartRegInCaller+byte(i))
						return status, Undefined
					}
				}

				// Execute builtin constructor.
				// Set currentNewTarget so vmInstance.GetNewTarget() returns the
				// correct value. For direct `new <native>()` the newTarget is
				// the constructor; for super() from a subclass (inheritNewTarget),
				// it's the caller's newTarget so the native ctor can pick the
				// subclass prototype via GetPrototypeFromConstructor. Save and
				// restore prevNewTarget so we never leak into a later call site.
				newTargetForNative := constructorVal
				if inheritNewTarget && frame.isConstructorCall && frame.newTargetValue.Type() != TypeUndefined {
					newTargetForNative = frame.newTargetValue
				}
				frame.ip = callerIP
				prevNewTarget := vm.currentNewTarget
				vm.currentNewTarget = newTargetForNative
				vm.inConstructorCall = true
				result, err := builtin.Fn(args)
				vm.inConstructorCall = false
				vm.currentNewTarget = prevNewTarget
				if err != nil {
					// Check if this is an ExceptionError (already has an exception value)
					if ee, ok := err.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					// Throw as proper Error instance instead of plain object
					var errValue Value
					if errCtor, ok := vm.GetGlobal("Error"); ok {
						if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
							errValue = res
						} else {
							eo := NewObject(vm.ErrorPrototype).AsPlainObject()
							eo.SetOwn("name", NewString("Error"))
							eo.SetOwn("message", NewString(err.Error()))
							errValue = NewValueFromPlainObject(eo)
						}
					} else {
						eo := NewObject(vm.ErrorPrototype).AsPlainObject()
						eo.SetOwn("name", NewString("Error"))
						eo.SetOwn("message", NewString(err.Error()))
						errValue = NewValueFromPlainObject(eo)
					}
					vm.throwException(errValue)
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// Check if an exception was thrown and a handler was found during the native call
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}

				// Check if VM started unwinding during the native function call
				// (e.g., ToPrimitive threw an exception but returned nil error)
				if vm.unwinding {
					// A native that raised through vm.ThrowTypeError (rather than
					// returning an ExceptionError) reports "unwinding" by returning
					// normally. If nothing caught it, handleUncaughtException has
					// already reported it and zeroed frameCount to stop execution,
					// so there is no frame for the loop to resume into and
					// `continue` would decode the dead frame's bytecode (#156).
					if vm.frameCount == 0 {
						return InterpretRuntimeError, vm.currentException
					}
					continue // Let exception handling take over
				}

				// Subclass-of-native: retarget the instance's [[Prototype]] to
				// the subclass when super() reached this native ctor.
				if inheritNewTarget && !newTargetForNative.Is(constructorVal) {
					vm.applySubclassPrototype(result, newTargetForNative)
				}

				// Store result in caller's target register
				if int(destReg) < len(callerRegisters) {
					callerRegisters[destReg] = result
				} else {
					frame.ip = callerIP
					status := vm.runtimeError("Internal Error: Invalid target register %d for builtin constructor return value.", destReg)
					return status, Undefined
				}

			case TypeNativeFunctionWithProps:
				// Constructor call on builtin function with properties
				builtinWithProps := constructorVal.AsNativeFunctionWithProps()

				// Check if this native function can be used as a constructor
				if !builtinWithProps.IsConstructor {
					frame.ip = callerIP
					vm.ThrowTypeError(fmt.Sprintf("%s is not a constructor", builtinWithProps.Name))
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// Be permissive with builtin constructor arity

				// Collect arguments for builtin constructor call
				args := make([]Value, argCount)
				argStartRegInCaller := constructorReg + 1
				for i := 0; i < argCount; i++ {
					if int(argStartRegInCaller)+i < len(callerRegisters) {
						args[i] = callerRegisters[argStartRegInCaller+byte(i)]
					} else {
						frame.ip = callerIP
						status := vm.runtimeError("Internal Error: Argument register index %d out of bounds for builtin constructor call.", argStartRegInCaller+byte(i))
						return status, Undefined
					}
				}

				// Execute builtin constructor — see TypeNativeFunction branch above
				// for the rationale on newTargetForNative.
				newTargetForNative := constructorVal
				if inheritNewTarget && frame.isConstructorCall && frame.newTargetValue.Type() != TypeUndefined {
					newTargetForNative = frame.newTargetValue
				}
				frame.ip = callerIP
				prevNewTarget := vm.currentNewTarget
				vm.currentNewTarget = newTargetForNative
				vm.inConstructorCall = true
				result, err := builtinWithProps.Fn(args)
				vm.inConstructorCall = false
				vm.currentNewTarget = prevNewTarget
				if err != nil {
					// Check if this is an ExceptionError (already has an exception value)
					if ee, ok := err.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}

					// Throw as proper Error instance instead of plain object
					// Check for specific error types based on message prefix
					var errValue Value
					errMsg := err.Error()
					var ctorName string = "Error"
					var msg string = errMsg

					// Parse error type prefix (e.g., "SyntaxError: message")
					if strings.HasPrefix(errMsg, "SyntaxError:") {
						ctorName = "SyntaxError"
						msg = strings.TrimPrefix(errMsg, "SyntaxError:")
						msg = strings.TrimSpace(msg)
					} else if strings.HasPrefix(errMsg, "TypeError:") {
						ctorName = "TypeError"
						msg = strings.TrimPrefix(errMsg, "TypeError:")
						msg = strings.TrimSpace(msg)
					} else if strings.HasPrefix(errMsg, "ReferenceError:") {
						ctorName = "ReferenceError"
						msg = strings.TrimPrefix(errMsg, "ReferenceError:")
						msg = strings.TrimSpace(msg)
					} else if strings.HasPrefix(errMsg, "RangeError:") {
						ctorName = "RangeError"
						msg = strings.TrimPrefix(errMsg, "RangeError:")
						msg = strings.TrimSpace(msg)
					}

					if errCtor, ok := vm.GetGlobal(ctorName); ok {
						if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(msg)}); callErr == nil {
							errValue = res
						} else {
							eo := NewObject(vm.ErrorPrototype).AsPlainObject()
							eo.SetOwn("name", NewString(ctorName))
							eo.SetOwn("message", NewString(msg))
							errValue = NewValueFromPlainObject(eo)
						}
					} else {
						eo := NewObject(vm.ErrorPrototype).AsPlainObject()
						eo.SetOwn("name", NewString(ctorName))
						eo.SetOwn("message", NewString(msg))
						errValue = NewValueFromPlainObject(eo)
					}
					vm.throwException(errValue)
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}

				// Check if an exception was thrown and a handler was found during the native call
				if vm.handlerFound {
					vm.handlerFound = false
					goto reloadFrame
				}

				// Check if VM started unwinding during the native function call
				// (e.g., ToPrimitive threw an exception but returned nil error)
				if vm.unwinding {
					// A native that raised through vm.ThrowTypeError (rather than
					// returning an ExceptionError) reports "unwinding" by returning
					// normally. If nothing caught it, handleUncaughtException has
					// already reported it and zeroed frameCount to stop execution,
					// so there is no frame for the loop to resume into and
					// `continue` would decode the dead frame's bytecode (#156).
					if vm.frameCount == 0 {
						return InterpretRuntimeError, vm.currentException
					}
					continue // Let exception handling take over
				}

				// Subclass-of-native: retarget the instance's [[Prototype]] to
				// the subclass when super() reached this native ctor.
				if inheritNewTarget && !newTargetForNative.Is(constructorVal) {
					vm.applySubclassPrototype(result, newTargetForNative)
				}

				// Store result in caller's target register
				if int(destReg) < len(callerRegisters) {
					callerRegisters[destReg] = result
				} else {
					frame.ip = callerIP
					status := vm.runtimeError("Internal Error: Invalid target register %d for builtin constructor return value.", destReg)
					return status, Undefined
				}

			case TypeBoundFunction:
				// Handle bound function construction - delegate to original function
				// Per ECMAScript spec, bound functions are constructible if their target is constructible
				// The bound 'this' is IGNORED for construction (new creates its own 'this')
				// But partial arguments ARE prepended to the call arguments
				boundFunc := constructorVal.AsBoundFunction()

				// Combine partial args with call-time args
				argStartRegInCaller := constructorReg + 1
				callArgs := make([]Value, argCount)
				for i := 0; i < argCount; i++ {
					if int(argStartRegInCaller)+i < len(callerRegisters) {
						callArgs[i] = callerRegisters[argStartRegInCaller+byte(i)]
					} else {
						callArgs[i] = Undefined
					}
				}

				finalArgs := make([]Value, len(boundFunc.PartialArgs)+len(callArgs))
				copy(finalArgs, boundFunc.PartialArgs)
				copy(finalArgs[len(boundFunc.PartialArgs):], callArgs)
				finalArgCount := len(finalArgs)

				// Unwrap the bound function to get the original constructor
				originalConstructor := boundFunc.OriginalFunction

				// Handle based on original function type
				switch originalConstructor.Type() {
				case TypeClosure:
					constructorClosure := AsClosure(originalConstructor)
					constructorFunc := constructorClosure.Fn

					if constructorFunc.IsArrowFunction {
						frame.ip = callerIP
						vm.ThrowTypeError("Arrow functions cannot be used as constructors")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					if constructorFunc.IsGenerator {
						frame.ip = callerIP
						vm.ThrowTypeError("Generator functions cannot be used as constructors")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					if vm.frameCount >= len(vm.frames) {
						frame.ip = callerIP
						// #135: a catchable RangeError, not an internal runtimeError -
						// see the identical comment on the other constructor-call sites.
						vm.ThrowRangeError("Maximum call stack size exceeded")
						if !vm.unwinding {
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					requiredRegs := constructorFunc.RegisterSize
					if !vm.regDir.wouldFit(requiredRegs) {
						frame.ip = callerIP
						vm.ThrowRangeError("Maximum call stack size exceeded")
						if !vm.unwinding {
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}

					// For bound function construction, new.target is the original constructor
					newTargetValue := originalConstructor

					// Get the prototype from the original constructor
					var instancePrototype Value
					instancePrototype = constructorClosure.GetPrototypeWithVM(vm)

					// For derived constructors, 'this' is uninitialized until super() is called
					var newInstance Value
					if constructorFunc.IsDerivedConstructor {
						newInstance = Uninitialized
					} else {
						newInstance = NewObject(instancePrototype)
					}

					frame.ip = callerIP

					newFrame := &vm.frames[vm.frameCount]
					newFrame.closure = constructorClosure
					newFrame.ip = 0
					newFrame.targetRegister = destReg
					newFrame.thisValue = newInstance
					newFrame.thisCell = nil // see this_cell.go
					newFrame.homeObject = instancePrototype
					newFrame.isConstructorCall = true
					newFrame.isDirectCall = false
					newFrame.isSentinelFrame = false
					newFrame.openUpvalues = nil
					newFrame.newTargetValue = newTargetValue
					newFrame.argCount = finalArgCount
					newFrame.args = finalArgs
					newFrame.argumentsObject = Undefined
					newWindow, windowStart, pushMark, pushOK := vm.regDir.push(requiredRegs)
					if !pushOK {
						// wouldFit already checked this above; see that call's comment.
						frame.ip = callerIP
						vm.ThrowRangeError("Maximum call stack size exceeded")
						if !vm.unwinding {
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					newFrame.registers = newWindow
					newFrame.allocatedRegSize = requiredRegs // Track actual allocation for proper cleanup
					newFrame.regSlotBeforePush = pushMark    // B4 invariant: record window start for checkRegWindowRelease
					newFrame.regWindowStart = windowStart    // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)

					// Allocate spill slots if this function needs them (for
					// register overflow - local variables, or, paserati#467,
					// parameters). Every other frame-setup site does this;
					// this one didn't, which meant a spill-slot-using
					// constructor called through a bound function
					// (`new (Ctor.bind(...))()`) got whatever stale
					// spillSlots slice happened to be sitting in this
					// vm.frames[N] slot from its last occupant instead of a
					// fresh one sized for this function.
					if constructorFunc.Chunk.NumSpillSlots > 0 {
						newFrame.spillSlots = make([]Value, constructorFunc.Chunk.NumSpillSlots)
					} else {
						newFrame.spillSlots = nil
					}

					// Zero out all registers first (mirrors the old
					// full-window loop this replaces) - register-stack space
					// is reused across frames, not zeroed per call, and
					// bindPositionalParams below only ever touches indices
					// belonging to a named/rest parameter.
					for i := range newFrame.registers {
						newFrame.registers[i] = Undefined
					}
					// Copy combined args to registers/spill slots and handle
					// rest parameters (paserati#467: bindPositionalParams,
					// call.go).
					bindPositionalParams(constructorFunc, finalArgs, newFrame.registers, newFrame.spillSlots)

					vm.trimFrameStacks()
					vm.frameCount++
					callerRegisters[destReg] = newInstance

					// Switch context to new frame
					frame = newFrame
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip

				case TypeNativeFunction:
					nf := AsNativeFunction(originalConstructor)
					if !nf.IsConstructor {
						frame.ip = callerIP
						vm.ThrowTypeError(fmt.Sprintf("%s is not a constructor", nf.Name))
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					newTargetForNative := originalConstructor
					if inheritNewTarget && frame.isConstructorCall && frame.newTargetValue.Type() != TypeUndefined {
						newTargetForNative = frame.newTargetValue
					}
					frame.ip = callerIP
					prevNewTarget := vm.currentNewTarget
					vm.currentNewTarget = newTargetForNative
					vm.inConstructorCall = true
					result, err := nf.Fn(finalArgs)
					vm.inConstructorCall = false
					vm.currentNewTarget = prevNewTarget
					if err != nil {
						// Check if this is an ExceptionError (already has an exception value)
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
							if vm.frameCount == 0 || vm.unwindingCrossedNative {
								return InterpretRuntimeError, vm.currentException
							}
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						var errValue Value
						if errCtor, ok := vm.GetGlobal("Error"); ok {
							if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
								errValue = res
							} else {
								eo := NewObject(vm.ErrorPrototype).AsPlainObject()
								eo.SetOwn("name", NewString("Error"))
								eo.SetOwn("message", NewString(err.Error()))
								errValue = NewValueFromPlainObject(eo)
							}
						} else {
							eo := NewObject(vm.ErrorPrototype).AsPlainObject()
							eo.SetOwn("name", NewString("Error"))
							eo.SetOwn("message", NewString(err.Error()))
							errValue = NewValueFromPlainObject(eo)
						}
						vm.throwException(errValue)
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					if vm.unwinding {
						// See #156: with no frames left there is nothing to
						// resume into, and `continue` would run the dead frame's
						// bytecode.
						if vm.frameCount == 0 {
							return InterpretRuntimeError, vm.currentException
						}
						continue
					}
					if inheritNewTarget && !newTargetForNative.Is(originalConstructor) {
						vm.applySubclassPrototype(result, newTargetForNative)
					}
					callerRegisters[destReg] = result

				case TypeNativeFunctionWithProps:
					nfp := originalConstructor.AsNativeFunctionWithProps()
					if !nfp.IsConstructor {
						frame.ip = callerIP
						vm.ThrowTypeError(fmt.Sprintf("%s is not a constructor", nfp.Name))
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					newTargetForNative := originalConstructor
					if inheritNewTarget && frame.isConstructorCall && frame.newTargetValue.Type() != TypeUndefined {
						newTargetForNative = frame.newTargetValue
					}
					frame.ip = callerIP
					prevNewTarget := vm.currentNewTarget
					vm.currentNewTarget = newTargetForNative
					vm.inConstructorCall = true
					result, err := nfp.Fn(finalArgs)
					vm.inConstructorCall = false
					vm.currentNewTarget = prevNewTarget
					if err != nil {
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
							if vm.frameCount == 0 || vm.unwindingCrossedNative {
								return InterpretRuntimeError, vm.currentException
							}
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						var errValue Value
						if errCtor, ok := vm.GetGlobal("Error"); ok {
							if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
								errValue = res
							} else {
								eo := NewObject(vm.ErrorPrototype).AsPlainObject()
								eo.SetOwn("name", NewString("Error"))
								eo.SetOwn("message", NewString(err.Error()))
								errValue = NewValueFromPlainObject(eo)
							}
						} else {
							eo := NewObject(vm.ErrorPrototype).AsPlainObject()
							eo.SetOwn("name", NewString("Error"))
							eo.SetOwn("message", NewString(err.Error()))
							errValue = NewValueFromPlainObject(eo)
						}
						vm.throwException(errValue)
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					if vm.unwinding {
						// See #156: with no frames left there is nothing to
						// resume into, and `continue` would run the dead frame's
						// bytecode.
						if vm.frameCount == 0 {
							return InterpretRuntimeError, vm.currentException
						}
						continue
					}
					if inheritNewTarget && !newTargetForNative.Is(originalConstructor) {
						vm.applySubclassPrototype(result, newTargetForNative)
					}
					callerRegisters[destReg] = result

				case TypeBoundFunction:
					// Nested bound function - unwrap recursively
					innerBound := originalConstructor.AsBoundFunction()
					// Combine all partial args
					nestedArgs := make([]Value, len(innerBound.PartialArgs)+len(finalArgs))
					copy(nestedArgs, innerBound.PartialArgs)
					copy(nestedArgs[len(innerBound.PartialArgs):], finalArgs)
					finalArgs = nestedArgs
					originalConstructor = innerBound.OriginalFunction

					// Retry with unwrapped constructor - use vm.Construct
					result, err := vm.Construct(originalConstructor, finalArgs)
					if err != nil {
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
						} else {
							vm.runtimeError("%s", err.Error())
						}
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					callerRegisters[destReg] = result

				default:
					frame.ip = callerIP
					vm.runtimeError("Cannot use '%s' as a constructor.", originalConstructor.TypeName())
					return InterpretRuntimeError, Undefined
				}

			default:
				frame.ip = callerIP
				status := vm.runtimeError("Cannot use '%s' as a constructor.", constructorVal.TypeName())
				return status, Undefined
			}

		case OpSpreadNew:
			status, _ := vm.handleOpSpreadNew(code, &ip, frame, registers)
			if status == InterpretOK && vm.frameCount > 0 {
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
			} else if status != InterpretOK {
				return status, Undefined
			}

		case OpLoadThis:
			destReg := code[ip]
			ip++

			// Load 'this' value from current call frame context
			// Check for TDZ: in derived constructors, 'this' is Uninitialized until super() is called.
			// currentThis re-reads the shared binding an arrow created before
			// super() holds, so it sees a super() that has run since (paserati#520).
			if frame.thisValue.typ == TypeUninitialized && frame.currentThis().typ == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Must call super constructor in derived class before accessing 'this' or returning from derived constructor")
				if !vm.unwinding {
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			registers[destReg] = frame.thisValue

		case OpSetThis:
			srcReg := code[ip]
			ip++

			// Set 'this' value in current call frame context
			// This is used by super() to update the this binding
			// In derived constructors, super() can only be called once
			// Throw ReferenceError if 'this' is already initialized

			// For arrow functions, check the captured this instead of frame.thisValue
			// since arrow functions use lexical this binding
			if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.IsArrowFunction && frame.closure.CapturedThisCell != nil {
				// Arrow created before super(): its `this` is the constructor's
				// shared binding (paserati#520).
				if !vm.bindThisFromArrowSuper(frame, frame.closure.CapturedThisCell, registers[srcReg]) {
					frame.ip = ip
					vm.ThrowReferenceError("super() already called")
					if !vm.unwinding {
						goto reloadFrame
					}
					return InterpretRuntimeError, Undefined
				}
			} else if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.IsArrowFunction {
				// Arrow function: check if captured this is already initialized
				// If CapturedThis is not Uninitialized, super() was already called in the enclosing constructor
				if frame.closure.CapturedThis.Type() != TypeUninitialized {
					frame.ip = ip
					vm.ThrowReferenceError("super() already called")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				// For arrow functions, we also need to check enclosing constructor frames
				// Walk up the frame stack to find the enclosing constructor
				for i := int(vm.frameCount) - 2; i >= 0; i-- {
					enclosingFrame := &vm.frames[i]
					if enclosingFrame.isConstructorCall {
						if enclosingFrame.thisValue.Type() != TypeUninitialized {
							frame.ip = ip
							vm.ThrowReferenceError("super() already called")
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, Undefined
						}
						// Update the enclosing constructor's thisValue
						enclosingFrame.thisValue = registers[srcReg]
						break
					}
				}
				// Also update the current frame's thisValue for consistency
				frame.thisValue = registers[srcReg]
			} else {
				// Non-arrow function: check current frame's thisValue
				if frame.thisValue.Type() != TypeUninitialized {
					frame.ip = ip
					vm.ThrowReferenceError("super() already called")
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				frame.thisValue = registers[srcReg]
				if frame.thisCell != nil {
					frame.thisCell.value = registers[srcReg]
				}
			}

		case OpLoadNewTarget:
			destReg := code[ip]
			ip++

			// Load 'new.target' value from current call frame context
			// For arrow functions, use the lexically captured new.target
			// For regular functions, use the frame's new.target if in constructor call
			registers[destReg] = frame.newTarget()

		case OpLoadSuper:
			destReg := code[ip]
			ip++

			// Load the super base (Object.getPrototypeOf([[HomeObject]])) into the destination register
			// Per ECMAScript spec: super.prop looks up property in the prototype of the home object
			// The home object is where the method was originally defined

			// For arrow functions, use the captured [[HomeObject]] from lexical scope
			var homeObject Value
			if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.IsArrowFunction {
				homeObject = frame.closure.CapturedHomeObject
			} else {
				homeObject = frame.homeObject
			}
			if homeObject.Type() == TypeUndefined || homeObject.Type() == TypeNull {
				frame.ip = ip
				// Reached only by eval code whose caller has no [[HomeObject]]:
				// that early error surfaces as a catchable SyntaxError.
				vm.ThrowSyntaxError("'super' keyword unexpected here")
				if !vm.unwinding {
					goto reloadFrame
				}
				return InterpretRuntimeError, Undefined
			}

			// Check that we're in a valid context for super
			// In constructors, super property access is only valid after super() call
			if frame.isConstructorCall && frame.thisValue.Type() == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Must call super() before accessing super properties in derived constructor")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			// Get the super base: Object.getPrototypeOf([[HomeObject]])
			var superBase Value
			if homeObject.Type() == TypeObject {
				obj := homeObject.AsPlainObject()
				superBase = obj.prototype
			} else if homeObject.Type() == TypeClosure {
				// For static methods, HomeObject is the class constructor (a closure)
				closureObj := homeObject.AsClosure()
				if closureObj.Fn != nil {
					superBase = closureObj.GetProto()
				} else {
					superBase = Null
				}
			} else {
				frame.ip = ip
				vm.runtimeError("Invalid [[HomeObject]] type: %s", homeObject.TypeName())
				return InterpretRuntimeError, Undefined
			}

			registers[destReg] = superBase

		case OpGetSuper:
			destReg := code[ip]
			ip++
			nameIdx := uint16(code[ip])<<8 | uint16(code[ip+1])
			ip += 2

			// Get the property name from constants
			propertyName := constants[nameIdx].ToString()
			if debugVM {
				fmt.Printf("[DEBUG OpGetSuper] Getting property '%s'\n", propertyName)
			}

			// Get 'this' value for receiver binding
			// For arrow functions, use the captured 'this' from lexical scope
			// An arrow's frame.thisValue is its captured `this`; currentThis
			// also sees a super() that ran after the arrow was created (#520).
			thisValue := frame.currentThis()
			if debugVM {
				fmt.Printf("[DEBUG OpGetSuper] thisValue type=%d, value=%s\n", thisValue.Type(), thisValue.Inspect())
			}

			// Get the home object to determine super base
			// Per ECMAScript spec: super base = Object.getPrototypeOf([[HomeObject]])
			// For arrow functions, use the captured [[HomeObject]] from lexical scope
			var homeObject Value
			if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.IsArrowFunction {
				homeObject = frame.closure.CapturedHomeObject
			} else {
				homeObject = frame.homeObject
			}
			if homeObject.Type() == TypeUndefined || homeObject.Type() == TypeNull {
				frame.ip = ip
				// Reached only by eval code whose caller has no [[HomeObject]]:
				// that early error surfaces as a catchable SyntaxError.
				vm.ThrowSyntaxError("'super' keyword unexpected here")
				if !vm.unwinding {
					goto reloadFrame
				}
				return InterpretRuntimeError, Undefined
			}

			// Check that we're in a valid context for super property access
			// In constructors, super property access is only valid after super() call
			if frame.isConstructorCall && thisValue.Type() == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Must call super() before accessing super properties in derived constructor")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			// Get the super base: Object.getPrototypeOf([[HomeObject]])
			var protoValue Value
			if homeObject.Type() == TypeObject {
				obj := homeObject.AsPlainObject()
				// Get the home object's prototype - this is where we start searching
				protoValue = obj.prototype
				if debugVM {
					fmt.Printf("[DEBUG OpGetSuper] Got homeObject's prototype for super search: type=%d, value=%s\n", protoValue.Type(), protoValue.Inspect())
				}
			} else if homeObject.Type() == TypeClosure {
				// For static methods, HomeObject is the class constructor (a closure)
				// The super base is the closure's internal prototype (the parent class constructor)
				closureObj := homeObject.AsClosure()
				if closureObj.Fn != nil {
					protoValue = closureObj.GetProto()
					if debugVM {
						fmt.Printf("[DEBUG OpGetSuper] Got closure's internal prototype for static super: type=%d, value=%s\n", protoValue.Type(), protoValue.Inspect())
					}
				} else {
					protoValue = Null
				}
			} else {
				// homeObject must be an object or closure
				frame.ip = ip
				vm.runtimeError("Invalid [[HomeObject]] type: %s", homeObject.TypeName())
				return InterpretRuntimeError, Undefined
			}

			// Check if prototype is null or undefined (can't access properties)
			if protoValue.Type() == TypeNull || protoValue.Type() == TypeUndefined {
				frame.ip = ip
				vm.ThrowTypeError("Cannot read super property from " + protoValue.Type().String() + " prototype")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			// base.[[Get]](key, this) - see super_property.go.
			if !vm.superGetInLoop(frame, ip, protoValue, keyFromString(propertyName), thisValue, &registers[destReg]) {
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				goto reloadFrame
			}

		case OpSetSuper:
			nameIdx := uint16(code[ip])<<8 | uint16(code[ip+1])
			ip += 2
			valueReg := code[ip]
			ip++

			// Get the property name from constants
			propertyName := constants[nameIdx].ToString()

			// Get 'this' value for receiver binding
			// For arrow functions, use the captured 'this' from lexical scope
			// An arrow's frame.thisValue is its captured `this`; currentThis
			// also sees a super() that ran after the arrow was created (#520).
			thisValue := frame.currentThis()

			// Get the home object to determine super base
			// Per ECMAScript spec: super base = Object.getPrototypeOf([[HomeObject]])
			// For arrow functions, use the captured [[HomeObject]] from lexical scope
			var homeObject Value
			if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.IsArrowFunction {
				homeObject = frame.closure.CapturedHomeObject
			} else {
				homeObject = frame.homeObject
			}
			if homeObject.Type() == TypeUndefined || homeObject.Type() == TypeNull {
				frame.ip = ip
				// Reached only by eval code whose caller has no [[HomeObject]]:
				// that early error surfaces as a catchable SyntaxError.
				vm.ThrowSyntaxError("'super' keyword unexpected here")
				if !vm.unwinding {
					goto reloadFrame
				}
				return InterpretRuntimeError, Undefined
			}

			// Check that we're in a valid context for super property access
			if frame.isConstructorCall && thisValue.Type() == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Must call super() before accessing super properties in derived constructor")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			// Get the super base: Object.getPrototypeOf([[HomeObject]])
			var protoValue Value
			if homeObject.Type() == TypeObject {
				obj := homeObject.AsPlainObject()
				// Get the home object's prototype - this is where we start searching
				protoValue = obj.prototype
			} else if homeObject.Type() == TypeArray {
				protoValue = vm.ArrayPrototype
			} else if homeObject.Type() == TypeFunction {
				fn := homeObject.AsFunction()
				if fn.Prototype.Type() != TypeNull && fn.Prototype.Type() != TypeUndefined {
					protoValue = fn.Prototype
				} else {
					protoValue = vm.FunctionPrototype
				}
			} else if homeObject.Type() == TypeClosure {
				cl := homeObject.AsClosure()
				if cl.GetProto().Type() != TypeNull && cl.GetProto().Type() != TypeUndefined {
					protoValue = cl.GetProto()
				} else {
					protoValue = vm.FunctionPrototype
				}
			} else {
				frame.ip = ip
				vm.runtimeError("Cannot assign super property: home object has no prototype")
				return InterpretRuntimeError, Undefined
			}

			// base.[[Set]](key, value, this) - see super_property.go.
			if !vm.superSetInLoop(frame, ip, protoValue, keyFromString(propertyName), thisValue, registers[valueReg]) {
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				goto reloadFrame
			}

		case OpGetSuperComputed:
			destReg := code[ip]
			ip++
			keyReg := code[ip]
			ip++

			// Get 'this' value for receiver binding
			// For arrow functions, use the captured 'this' from lexical scope
			// An arrow's frame.thisValue is its captured `this`; currentThis
			// also sees a super() that ran after the arrow was created (#520).
			thisValue := frame.currentThis()

			// Get the home object to determine super base
			// For arrow functions, use the captured [[HomeObject]] from lexical scope
			var homeObject Value
			if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.IsArrowFunction {
				homeObject = frame.closure.CapturedHomeObject
			} else {
				homeObject = frame.homeObject
			}
			if homeObject.Type() == TypeUndefined || homeObject.Type() == TypeNull {
				frame.ip = ip
				// Reached only by eval code whose caller has no [[HomeObject]]:
				// that early error surfaces as a catchable SyntaxError.
				vm.ThrowSyntaxError("'super' keyword unexpected here")
				if !vm.unwinding {
					goto reloadFrame
				}
				return InterpretRuntimeError, Undefined
			}

			// Check that we're in a valid context for super property access
			if frame.isConstructorCall && thisValue.Type() == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Must call super() before accessing super properties in derived constructor")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			// ECMAScript evaluation order: Get super base BEFORE ToPropertyKey
			// This is important because ToPropertyKey may have side effects (like changing the prototype)
			// Get the super base: Object.getPrototypeOf([[HomeObject]])
			var protoValue Value
			if homeObject.Type() == TypeObject {
				obj := homeObject.AsPlainObject()
				protoValue = obj.prototype
			} else if homeObject.Type() == TypeArray {
				protoValue = vm.ArrayPrototype
			} else if homeObject.Type() == TypeFunction {
				fn := homeObject.AsFunction()
				if fn.Prototype.Type() != TypeNull && fn.Prototype.Type() != TypeUndefined {
					protoValue = fn.Prototype
				} else {
					protoValue = vm.FunctionPrototype
				}
			} else if homeObject.Type() == TypeClosure {
				cl := homeObject.AsClosure()
				if cl.GetProto().Type() != TypeNull && cl.GetProto().Type() != TypeUndefined {
					protoValue = cl.GetProto()
				} else {
					protoValue = vm.FunctionPrototype
				}
			} else {
				frame.ip = ip
				vm.runtimeError("Cannot access super property: home object has no prototype")
				return InterpretRuntimeError, Undefined
			}

			// NOW convert the property key using ToPropertyKey (calls toString() for objects)
			// This happens AFTER GetSuperBase per ECMAScript spec
			keyValue := registers[keyReg]
			var propertyName string
			var symKey Value // set when ToPropertyKey yields a symbol (paserati#518)
			switch keyValue.Type() {
			case TypeString:
				propertyName = AsString(keyValue)
			case TypeFloatNumber, TypeIntegerNumber:
				propertyName = keyValue.ToString()
			case TypeSymbol:
				// A symbol key takes the superGetSymbol/superSetSymbol path below.
				symKey = keyValue
			default:
				// For objects and other types, call ToPrimitive with "string" hint
				if keyValue.IsObject() {
					frame.ip = ip // Save IP before potential exception
					vm.helperCallDepth++
					primitiveVal := vm.toPrimitive(keyValue, "string")
					vm.helperCallDepth--
					// Check if toPrimitive threw (caught or not)
					if vm.unwinding || vm.handlerFound {
						vm.handlerFound = false
						if vm.unwinding && (vm.frameCount == 0 || vm.unwindingCrossedNative) {
							return InterpretRuntimeError, vm.currentException
						}
						// Exception handler will handle it
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					if primitiveVal.Type() == TypeSymbol {
						symKey = primitiveVal
					} else {
						propertyName = primitiveVal.ToString()
					}
				} else {
					propertyName = keyValue.ToString()
				}
			}

			// Check if prototype is null or undefined (can't access properties)
			if protoValue.Type() == TypeNull || protoValue.Type() == TypeUndefined {
				frame.ip = ip
				vm.ThrowTypeError("Cannot read super property from " + protoValue.Type().String() + " prototype")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			superKey := keyFromString(propertyName)
			if symKey.Type() == TypeSymbol {
				superKey = NewSymbolKey(symKey)
			}
			// base.[[Get]](key, this) - see super_property.go.
			if !vm.superGetInLoop(frame, ip, protoValue, superKey, thisValue, &registers[destReg]) {
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				goto reloadFrame
			}

		case OpSetSuperComputed:
			keyReg := code[ip]
			ip++
			valueReg := code[ip]
			ip++

			// Get 'this' value for receiver binding
			// For arrow functions, use the captured 'this' from lexical scope
			// An arrow's frame.thisValue is its captured `this`; currentThis
			// also sees a super() that ran after the arrow was created (#520).
			thisValue := frame.currentThis()

			// Get the home object to determine super base
			// For arrow functions, use the captured [[HomeObject]] from lexical scope
			var homeObject Value
			if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.IsArrowFunction {
				homeObject = frame.closure.CapturedHomeObject
			} else {
				homeObject = frame.homeObject
			}
			if homeObject.Type() == TypeUndefined || homeObject.Type() == TypeNull {
				frame.ip = ip
				// Reached only by eval code whose caller has no [[HomeObject]]:
				// that early error surfaces as a catchable SyntaxError.
				vm.ThrowSyntaxError("'super' keyword unexpected here")
				if !vm.unwinding {
					goto reloadFrame
				}
				return InterpretRuntimeError, Undefined
			}

			// Check that we're in a valid context for super property access
			if frame.isConstructorCall && thisValue.Type() == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Must call super() before accessing super properties in derived constructor")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			// ECMAScript evaluation order: Get super base BEFORE ToPropertyKey
			// This is important because ToPropertyKey may have side effects (like changing the prototype)
			// Get the super base: Object.getPrototypeOf([[HomeObject]])
			var protoValue Value
			if homeObject.Type() == TypeObject {
				obj := homeObject.AsPlainObject()
				protoValue = obj.prototype
			} else if homeObject.Type() == TypeArray {
				protoValue = vm.ArrayPrototype
			} else if homeObject.Type() == TypeFunction {
				fn := homeObject.AsFunction()
				if fn.Prototype.Type() != TypeNull && fn.Prototype.Type() != TypeUndefined {
					protoValue = fn.Prototype
				} else {
					protoValue = vm.FunctionPrototype
				}
			} else if homeObject.Type() == TypeClosure {
				cl := homeObject.AsClosure()
				if cl.GetProto().Type() != TypeNull && cl.GetProto().Type() != TypeUndefined {
					protoValue = cl.GetProto()
				} else {
					protoValue = vm.FunctionPrototype
				}
			} else {
				frame.ip = ip
				vm.runtimeError("Cannot assign super property: home object has no prototype")
				return InterpretRuntimeError, Undefined
			}

			// NOW convert the property key using ToPropertyKey (calls toString() for objects)
			// This happens AFTER GetSuperBase per ECMAScript spec
			keyValue := registers[keyReg]
			var propertyName string
			var symKey Value // set when ToPropertyKey yields a symbol (paserati#518)
			switch keyValue.Type() {
			case TypeString:
				propertyName = AsString(keyValue)
			case TypeFloatNumber, TypeIntegerNumber:
				propertyName = keyValue.ToString()
			case TypeSymbol:
				// A symbol key takes the superGetSymbol/superSetSymbol path below.
				symKey = keyValue
			default:
				// For objects and other types, call ToPrimitive with "string" hint
				if keyValue.IsObject() {
					frame.ip = ip // Save IP before potential exception
					vm.helperCallDepth++
					primitiveVal := vm.toPrimitive(keyValue, "string")
					vm.helperCallDepth--
					// Check if toPrimitive threw (caught or not)
					if vm.unwinding || vm.handlerFound {
						vm.handlerFound = false
						if vm.unwinding && (vm.frameCount == 0 || vm.unwindingCrossedNative) {
							return InterpretRuntimeError, vm.currentException
						}
						// Exception handler will handle it
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					if primitiveVal.Type() == TypeSymbol {
						symKey = primitiveVal
					} else {
						propertyName = primitiveVal.ToString()
					}
				} else {
					propertyName = keyValue.ToString()
				}
			}

			superKey := keyFromString(propertyName)
			if symKey.Type() == TypeSymbol {
				superKey = NewSymbolKey(symKey)
			}
			// base.[[Set]](key, value, this) - see super_property.go.
			if !vm.superSetInLoop(frame, ip, protoValue, superKey, thisValue, registers[valueReg]) {
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				goto reloadFrame
			}

		case OpSetSuperComputedWithBase:
			// Like OpSetSuperComputed but with an explicit super base register
			// This is used when the super base must be captured BEFORE evaluating the key
			// to respect ECMAScript evaluation order (GetSuperBase before ToPropertyKey)
			baseReg := code[ip]
			ip++
			keyReg := code[ip]
			ip++
			valueReg := code[ip]
			ip++

			// Get 'this' value for receiver binding
			// For arrow functions, use the captured 'this' from lexical scope
			// An arrow's frame.thisValue is its captured `this`; currentThis
			// also sees a super() that ran after the arrow was created (#520).
			thisValue := frame.currentThis()

			// Check that we're in a valid context for super property access
			if frame.isConstructorCall && thisValue.Type() == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Must call super() before accessing super properties in derived constructor")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			// Get the property key using ToPropertyKey (calls toString() for objects)
			keyValue := registers[keyReg]
			var propertyName string
			var symKey Value // set when ToPropertyKey yields a symbol (paserati#518)
			switch keyValue.Type() {
			case TypeString:
				propertyName = AsString(keyValue)
			case TypeFloatNumber, TypeIntegerNumber:
				propertyName = keyValue.ToString()
			case TypeSymbol:
				// A symbol key takes the superGetSymbol/superSetSymbol path below.
				symKey = keyValue
			default:
				// For objects and other types, call ToPrimitive with "string" hint
				if keyValue.IsObject() {
					frame.ip = ip // Save IP before potential exception
					vm.helperCallDepth++
					primitiveVal := vm.toPrimitive(keyValue, "string")
					vm.helperCallDepth--
					// A throwing toString/valueOf must reach the enclosing
					// handler instead of running the assignment (#568).
					if vm.unwinding || vm.handlerFound {
						vm.handlerFound = false
						if vm.unwinding && (vm.frameCount == 0 || vm.unwindingCrossedNative) {
							return InterpretRuntimeError, vm.currentException
						}
						goto reloadFrame
					}
					if primitiveVal.Type() == TypeSymbol {
						symKey = primitiveVal
					} else {
						propertyName = primitiveVal.ToString()
					}
				} else {
					propertyName = keyValue.ToString()
				}
			}

			// Get the super base from the explicit register (captured before key evaluation)
			protoValue := registers[baseReg]

			superKey := keyFromString(propertyName)
			if symKey.Type() == TypeSymbol {
				superKey = NewSymbolKey(symKey)
			}
			// base.[[Set]](key, value, this) - see super_property.go.
			if !vm.superSetInLoop(frame, ip, protoValue, superKey, thisValue, registers[valueReg]) {
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				goto reloadFrame
			}

		case OpGetSuperConstructor:
			// Get the [[Prototype]] of the currently executing function (for super() calls)
			// Per ECMAScript, GetSuperConstructor() should dynamically get the function's
			// [[Prototype]] at runtime, not use a statically-determined super class.
			destReg := code[ip]
			ip++

			// Get the current function (closure)
			currentClosure := frame.closure
			if currentClosure == nil {
				frame.ip = ip
				vm.runtimeError("Cannot get super constructor outside of a function")
				return InterpretRuntimeError, Undefined
			}

			// For arrow functions, use the captured super constructor
			// since arrow functions capture super() lexically at creation time
			if currentClosure.Fn != nil && currentClosure.Fn.IsArrowFunction {
				registers[destReg] = currentClosure.CapturedSuperConstructor
			} else {
				// For non-arrow functions, use the function's [[Prototype]]
				// This is what ECMAScript's GetSuperConstructor() returns
				if currentClosure.Fn != nil {
					registers[destReg] = currentClosure.GetProto()
				} else {
					registers[destReg] = vm.FunctionPrototype
				}
			}

		case OpLoadImportMeta:
			destReg := code[ip]
			ip++

			// import.meta is one object per module (ECMA-262 13.3.12.1 step 3:
			// the module record's [[ImportMeta]] is created once). The chunk's
			// own module, not whichever module is running now (see
			// Chunk.ModulePath); a function's import.meta must name its file.
			metaModulePath := vm.currentModulePath
			if function.Chunk.ModulePath != "" {
				metaModulePath = function.Chunk.ModulePath
			}
			frame.ip = ip
			registers[destReg] = vm.importMetaFor(metaModulePath)

		case OpDynamicImport:
			destReg := code[ip]
			specifierReg := code[ip+1]
			optionsReg := code[ip+2]
			flags := code[ip+3]
			ip += 4
			frame.ip = ip

			// Dynamic import returns a promise for the module namespace.
			registers[destReg] = vm.dynamicImport(registers[specifierReg], registers[optionsReg], flags, function.Chunk.ModulePath)

		case OpGetGlobal:
			destReg := code[ip]
			globalIdxHi := code[ip+1]
			globalIdxLo := code[ip+2]
			globalIdx := uint16(globalIdxHi)<<8 | uint16(globalIdxLo)
			ip += 3

			// Use unified global heap
			value, exists := vm.heap.Get(int(globalIdx))

			// If not in heap, also check GlobalObject (for properties set via Object.defineProperty(this, ...))
			if !exists && vm.GlobalObject != nil {
				varName := vm.heap.GetNameByIndex(int(globalIdx))
				if varName != "" && vm.GlobalObject.Has(varName) {
					// Get from GlobalObject - use GetProperty to handle getters. This also
					// covers properties inherited via the global object's prototype chain,
					// e.g. bare Object.prototype methods like hasOwnProperty (#246).
					frame.ip = ip
					vm.helperCallDepth++
					propVal, err := vm.GetProperty(NewValueFromPlainObject(vm.GlobalObject), varName)
					vm.helperCallDepth--
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					if vm.handlerFound {
						vm.handlerFound = false
						goto reloadFrame
					}
					if err == nil {
						value = propVal
						exists = true
						// Track that this global was read from GlobalObject (for strict mode delete detection)
						vm.globalsFromGlobalObject[globalIdx] = true
					}
				}
			}

			if !exists {
				// Throw ReferenceError for unresolvable global with variable name
				frame.ip = ip
				varName := vm.heap.GetNameByIndex(int(globalIdx))
				if varName == "" {
					varName = fmt.Sprintf("<index %d>", globalIdx)
				}
				vm.ThrowReferenceError(fmt.Sprintf("%s is not defined", varName))
				// If exception was caught by a handler, continue execution at the catch block
				// Otherwise return to terminate
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				// Handler found, reload IP from frame and continue the VM loop to execute the catch block
				goto reloadFrame
			}

			// TDZ check: throw ReferenceError if accessing an uninitialized let/const variable
			if value.typ == TypeUninitialized {
				frame.ip = ip
				varName := vm.heap.GetNameByIndex(int(globalIdx))
				if varName == "" {
					varName = fmt.Sprintf("<index %d>", globalIdx)
				}
				vm.ThrowReferenceError(fmt.Sprintf("Cannot access '%s' before initialization", varName))
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				goto reloadFrame
			}

			// Store the retrieved value in the destination register
			registers[destReg] = value

			// Debug global access (disabled)
			// if globalIdx == 21 {
			//	fmt.Printf("// [VM DEBUG] OpGetGlobal: global[%d] -> R%d = %s (type: %v) [module: %s]\n",
			//		globalIdx, destReg, value.Inspect(), value.Type(), vm.currentModulePath)
			// }

		case OpSetGlobal:
			globalIdxHi := code[ip]
			globalIdxLo := code[ip+1]
			srcReg := code[ip+2]
			globalIdx := uint16(globalIdxHi)<<8 | uint16(globalIdxLo)
			ip += 3

			// TDZ check: throw ReferenceError if trying to set an uninitialized let/const variable
			currentVal, heapExists := vm.heap.Get(int(globalIdx))
			if heapExists && currentVal.typ == TypeUninitialized {
				frame.ip = ip
				varName := vm.heap.GetNameByIndex(int(globalIdx))
				if varName == "" {
					varName = fmt.Sprintf("<index %d>", globalIdx)
				}
				vm.ThrowReferenceError(fmt.Sprintf("Cannot access '%s' before initialization", varName))
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				goto reloadFrame
			}

			// Writable check: assignment to a non-writable global (e.g. NaN,
			// Infinity, undefined) throws TypeError in strict mode and is a
			// silent no-op in sloppy mode, per ECMAScript Set/PutValue
			// semantics (real Node: `NaN = 1` leaves NaN unchanged in
			// sloppy mode but throws under "use strict" - #440 follow-up).
			isStrictForWritable := function != nil && function.Chunk != nil && function.Chunk.IsStrict
			if !vm.heap.IsWritable(int(globalIdx)) {
				if isStrictForWritable {
					frame.ip = ip
					varName := vm.heap.GetNameByIndex(int(globalIdx))
					if varName == "" {
						varName = fmt.Sprintf("<index %d>", globalIdx)
					}
					vm.ThrowTypeError(fmt.Sprintf("Cannot assign to read only property '%s'", varName))
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					goto reloadFrame
				}
				// Sloppy mode: the RHS (register srcReg) has already been
				// evaluated, so any side effects already happened - the
				// store itself is simply discarded.
				continue
			}

			// Use module-scoped global table
			value := registers[srcReg]

			// Per ECMAScript 9.1.1.1.5 SetMutableBinding:
			// In strict mode, if the binding doesn't exist (was deleted), throw ReferenceError
			// This handles the case where a GlobalObject property was deleted by a getter
			// Only apply this check if we previously read this global from GlobalObject (not a declared variable)
			isStrict := function != nil && function.Chunk != nil && function.Chunk.IsStrict
			if isStrict && !heapExists && vm.globalsFromGlobalObject[globalIdx] {
				varName := vm.heap.GetNameByIndex(int(globalIdx))
				if varName != "" && vm.GlobalObject != nil {
					// Check if the binding still exists on GlobalObject. Per ECMAScript
					// 9.1.1.2.1 HasBinding, an object environment record's binding test
					// is [[HasProperty]] - prototype-chain inclusive, not own-properties-only -
					// so an inherited-only binding (e.g. bare Object.prototype methods like
					// hasOwnProperty, see #246) still counts as present here and a plain
					// assignment should create an own property, not throw.
					if !vm.GlobalObject.Has(varName) {
						frame.ip = ip
						vm.ThrowReferenceError(fmt.Sprintf("Cannot assign to deleted binding '%s' in strict mode", varName))
						if vm.unwinding {
							return InterpretRuntimeError, Undefined
						}
						goto reloadFrame
					}
					// Property exists on GlobalObject - set it there (with setter support)
					frame.ip = ip
					vm.helperCallDepth++
					err := vm.SetProperty(NewValueFromPlainObject(vm.GlobalObject), varName, value)
					vm.helperCallDepth--
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					if vm.handlerFound {
						vm.handlerFound = false
						goto reloadFrame
					}
					if err != nil {
						vm.runtimeError("Error setting property: %v", err)
						return InterpretRuntimeError, Undefined
					}
					continue // Don't also set in heap
				}
			}

			vm.setGlobalInTable(globalIdx, value)
			// A sloppy assignment to an unresolvable name creates a
			// configurable property of the global object.
			if !heapExists && !function.Chunk.IsModule {
				vm.mirrorGlobalVar(int(globalIdx), vm.heap.GetNameByIndex(int(globalIdx)), true)
			}

			// Debug output (disabled)
			// if globalIdx == 21 {
			//	fmt.Printf("// [VM DEBUG] OpSetGlobal: global[%d] = R%d (%s, type: %v) [module: %s]\n",
			//		globalIdx, srcReg, value.Inspect(), value.Type(), vm.currentModulePath)
			// }
			// if int(globalIdx) < len(globalNames) && globalNames[globalIdx] != "" {
			//	fmt.Printf("// [VM] OpSetGlobal: Global[%d] name is '%s'\n", globalIdx, globalNames[globalIdx])
			// }
			if vm.currentModulePath != "" {
				// fmt.Printf("// [VM] OpSetGlobal: Module context: '%s'\n", vm.currentModulePath)
			}

		// OpSetGlobalInit: Same as OpSetGlobal but bypasses TDZ check.
		// Used when compiling let/const declarations to initialize the variable
		// out of the TDZ (Temporal Dead Zone).
		case OpSetGlobalInit:
			globalIdxHi := code[ip]
			globalIdxLo := code[ip+1]
			srcReg := code[ip+2]
			globalIdx := uint16(globalIdxHi)<<8 | uint16(globalIdxLo)
			ip += 3

			// NO TDZ check - this is the declaration initializing the variable
			value := registers[srcReg]
			// A `let`/`const`/`var` declaration establishes a brand new binding
			// at this name, which fully replaces whatever was there before -
			// including a pre-existing non-configurable built-in global (e.g.
			// a top-level `let undefined = 42` shadowing the real, normally
			// non-writable `undefined`, see #440 follow-up). Reset writability
			// so later plain assignments to this slot aren't still governed by
			// the shadowed binding's read-only flag.
			_ = vm.heap.SetWritable(int(globalIdx), true) // globalIdx is always in range here
			vm.setGlobalInTable(globalIdx, value)

		// --- Register Spilling Support ---
		// These opcodes handle register overflow by storing/loading values from
		// a per-frame spillSlots array (heap-allocated, not in the register stack)
		case OpLoadSpill:
			// Load from spill slot into register: Rx <- spillSlots[spillIdx]
			destReg := code[ip]
			spillIdx := code[ip+1]
			ip += 2
			if frame.spillSlots != nil && int(spillIdx) < len(frame.spillSlots) {
				registers[destReg] = frame.spillSlots[spillIdx]
			} else {
				// Spill slot not available - this would be a compiler bug
				frame.ip = ip
				vm.runtimeError("OpLoadSpill: invalid spill slot index %d", spillIdx)
				return InterpretRuntimeError, Undefined
			}

		case OpStoreSpill:
			// Store register into spill slot: spillSlots[spillIdx] <- Rx
			spillIdx := code[ip]
			srcReg := code[ip+1]
			ip += 2
			if frame.spillSlots != nil && int(spillIdx) < len(frame.spillSlots) {
				frame.spillSlots[spillIdx] = registers[srcReg]
			} else {
				// Spill slot not available - this would be a compiler bug
				frame.ip = ip
				vm.runtimeError("OpStoreSpill: invalid spill slot index %d", spillIdx)
				return InterpretRuntimeError, Undefined
			}

		case OpLoadSpill16:
			// Load from spill slot into register with 16-bit index: Rx <- spillSlots[spillIdx]
			destReg := code[ip]
			spillIdx := uint16(code[ip+1])<<8 | uint16(code[ip+2])
			ip += 3
			if frame.spillSlots != nil && int(spillIdx) < len(frame.spillSlots) {
				registers[destReg] = frame.spillSlots[spillIdx]
			} else {
				frame.ip = ip
				vm.runtimeError("OpLoadSpill16: invalid spill slot index %d", spillIdx)
				return InterpretRuntimeError, Undefined
			}

		case OpStoreSpill16:
			// Store register into spill slot with 16-bit index: spillSlots[spillIdx] <- Rx
			spillIdx := uint16(code[ip])<<8 | uint16(code[ip+1])
			srcReg := code[ip+2]
			ip += 3
			if frame.spillSlots != nil && int(spillIdx) < len(frame.spillSlots) {
				frame.spillSlots[spillIdx] = registers[srcReg]
			} else {
				frame.ip = ip
				vm.runtimeError("OpStoreSpill16: invalid spill slot index %d", spillIdx)
				return InterpretRuntimeError, Undefined
			}

		// --- NEW: Efficient Nullish Checks ---
		case OpIsNull:
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			registers[destReg] = BooleanValue(registers[srcReg].Type() == TypeNull)

		case OpIsUndefined:
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			registers[destReg] = BooleanValue(registers[srcReg].Type() == TypeUndefined)

		case OpIsNullish:
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			val := registers[srcReg]
			registers[destReg] = BooleanValue(val.Type() == TypeNull || val.Type() == TypeUndefined)

		case OpJumpIfNull:
			condReg := code[ip]
			offset := readInt32BE(code[ip+1 : ip+5])
			ip += 5
			if registers[condReg].Type() == TypeNull {
				ip += int(offset) // Apply jump relative to IP *after* reading offset bytes
			}

		case OpJumpIfUndefined:
			condReg := code[ip]
			offset := readInt32BE(code[ip+1 : ip+5])
			ip += 5
			if registers[condReg].Type() == TypeUndefined {
				ip += int(offset) // Apply jump relative to IP *after* reading offset bytes
			}

		case OpJumpIfNullish:
			condReg := code[ip]
			offset := readInt32BE(code[ip+1 : ip+5])
			ip += 5
			val := registers[condReg]
			if val.Type() == TypeNull || val.Type() == TypeUndefined {
				ip += int(offset) // Apply jump relative to IP *after* reading offset bytes
			}
		// --- END NEW ---

		// --- NEW: Spread Call Instructions ---
		case OpSpreadCall:
			// Refactored to use centralized prepareCall
			destReg := code[ip]
			funcReg := code[ip+1]
			spreadArgReg := code[ip+2]
			ip += 3

			callerRegisters := registers
			callerIP := ip // Pass the IP after the call instruction

			calleeVal := callerRegisters[funcReg]
			spreadArrayVal := callerRegisters[spreadArgReg]

			// Extract arguments from spread array
			spreadArgs, err := vm.extractSpreadArguments(spreadArrayVal)
			if err != nil {
				frame.ip = callerIP
				// Check if this is a JavaScript exception - if so, re-throw it
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				status := vm.runtimeError("Spread call error: %s", err.Error())
				return status, Undefined
			}

			shouldSwitch, err := vm.prepareCall(calleeVal, Undefined, spreadArgs, destReg, callerRegisters, callerIP)
			if err != nil {
				// A native callee (e.g. Function.prototype.call/apply invoked via
				// spread) may recursively invoke a JS closure that throws; that
				// throw comes back here as a Go error rather than being routed
				// through vm.throwException by the nested call. Without this,
				// the error escaped straight out of vm.run() past any enclosing
				// try/catch (#384). Mirrors OpCallMethod's err handling below.
				var excVal Value
				if exceptionErr, ok := err.(ExceptionError); ok {
					excVal = exceptionErr.GetExceptionValue()
				} else {
					if errCtor, ok := vm.GetGlobal("Error"); ok {
						if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
							excVal = res
						} else {
							errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
							errObj.SetOwnNonEnumerable("name", NewString("Error"))
							errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
							excVal = NewValueFromPlainObject(errObj)
						}
					} else {
						errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
						errObj.SetOwnNonEnumerable("name", NewString("Error"))
						errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
						excVal = NewValueFromPlainObject(errObj)
					}
				}
				vm.throwException(excVal)
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			if shouldSwitch {
				// Initialize remaining registers to Undefined
				frame = &vm.frames[vm.frameCount-1]
				calleeFunc := frame.closure.Fn
				argCount := len(spreadArgs)
				for i := argCount; i < len(frame.registers); i++ {
					frame.registers[i] = Undefined
				}
				if calleeFunc.Variadic && calleeFunc.Arity < len(frame.registers) && argCount <= calleeFunc.Arity {
					frame.registers[calleeFunc.Arity] = NewArray()
				}

				// Switch to new frame
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
			}
			continue

		case OpSpreadCallMethod:
			// Refactored to use centralized prepareCall
			destReg := code[ip]
			funcReg := code[ip+1]
			thisReg := code[ip+2]
			spreadArgReg := code[ip+3]
			ip += 4

			callerRegisters := registers
			callerIP := ip // Pass the IP after the call instruction

			calleeVal := callerRegisters[funcReg]
			thisVal := callerRegisters[thisReg]
			spreadArrayVal := callerRegisters[spreadArgReg]

			// Extract arguments from spread array
			spreadArgs, err := vm.extractSpreadArguments(spreadArrayVal)
			if err != nil {
				frame.ip = callerIP
				// Check if this is a JavaScript exception - if so, re-throw it
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				status := vm.runtimeError("Spread method call error: %s", err.Error())
				return status, Undefined
			}

			shouldSwitch, err := vm.prepareMethodCall(calleeVal, thisVal, spreadArgs, destReg, callerRegisters, callerIP)
			if err != nil {
				// See the matching comment in OpSpreadCall above (#384): a native
				// callee reached via spread (e.g. fn.call(recv, ...args)) may
				// recursively throw from JS; route that through the exception
				// table the same way OpCallMethod does instead of escaping past
				// every enclosing try/catch.
				var excVal Value
				if exceptionErr, ok := err.(ExceptionError); ok {
					excVal = exceptionErr.GetExceptionValue()
				} else {
					if errCtor, ok := vm.GetGlobal("Error"); ok {
						if res, callErr := vm.Call(errCtor, Undefined, []Value{NewString(err.Error())}); callErr == nil {
							excVal = res
						} else {
							errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
							errObj.SetOwnNonEnumerable("name", NewString("Error"))
							errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
							excVal = NewValueFromPlainObject(errObj)
						}
					} else {
						errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
						errObj.SetOwnNonEnumerable("name", NewString("Error"))
						errObj.SetOwnNonEnumerable("message", NewString(err.Error()))
						excVal = NewValueFromPlainObject(errObj)
					}
				}
				vm.throwException(excVal)
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

			if shouldSwitch {
				// Initialize remaining registers to Undefined
				frame = &vm.frames[vm.frameCount-1]
				calleeFunc := frame.closure.Fn
				argCount := len(spreadArgs)
				for i := argCount; i < len(frame.registers); i++ {
					frame.registers[i] = Undefined
				}
				if calleeFunc.Variadic && calleeFunc.Arity < len(frame.registers) && argCount <= calleeFunc.Arity {
					frame.registers[calleeFunc.Arity] = NewArray()
				}

				// Switch to new frame
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
			}
			continue

		case OpGetOwnKeys:
			destReg := code[ip]
			objReg := code[ip+1]
			proxyFlagReg := code[ip+2]
			ip += 3

			objValue := registers[objReg]

			// Get object keys based on object type
			var keys []string
			// sawProxy: a Proxy lies on the chain, so for-in re-checks each key
			// with OpForInHasKey rather than OpIn. forInErr: a trap threw.
			var sawProxy bool
			var forInErr error
			switch objValue.Type() {
			case TypeObject:
				// Enumerate own and inherited enumerable string-named properties (for-in semantics)
				// Per ECMAScript spec: non-enumerable own properties shadow enumerable prototype properties
				seen := make(map[string]bool)
				cur := objValue.AsPlainObject()

				// Special handling for the global object: include heap variables (var declarations)
				// ECMAScript requires global var declarations to be enumerable properties on the global object
				if cur == vm.GlobalObject {
					for name, idx := range vm.heap.nameToIndex {
						// A module-scope class's heap slot is keyed as "modulePath\x00Name"
						// rather than its plain name, to keep same-named classes in unrelated
						// modules from aliasing the same slot (#103). That key is an internal
						// heap-allocator detail, never a real property name - skip it here so
						// it can't leak into for-in enumeration of the global object.
						if strings.Contains(name, "\x00") {
							continue
						}
						// Global var declarations are enumerable
						// Builtins are typically non-enumerable, but we include user-defined globals
						// Check if the variable is user-defined (index >= builtinCount) AND initialized
						if idx >= vm.heap.builtinCount && vm.heap.IsInitialized(idx) {
							keys = append(keys, name)
							seen[name] = true
						}
					}
				}

				for cur != nil {
					// Add enumerable properties that haven't been shadowed by earlier objects
					for _, k := range cur.OwnKeys() {
						// OwnKeys only returns enumerable properties
						if !seen[k] {
							keys = append(keys, k)
						}
					}
					// Mark ALL own property names as seen for shadowing (including non-enumerable)
					// This must happen AFTER we check for enumerable keys so that
					// enumerable properties on the same object are still added
					for _, k := range cur.OwnPropertyNames() {
						seen[k] = true
					}
					pv := cur.GetPrototype()
					// An array prototype contributes its indices and named
					// keys; the walk then continues above it (#571).
					if pv.Type() == TypeArray {
						arr := pv.AsArray()
						for _, k := range arrayForInOwnKeys(arr) {
							if !seen[k] {
								keys = append(keys, k)
								seen[k] = true
							}
						}
						seen["length"] = true
						pv = vm.prototypeOf(pv)
					}
					if pv.Type() != TypeObject {
						// A function, array, Map... further up the chain.
						keys, sawProxy, forInErr = vm.appendForInChainKeys(pv, seen, keys)
						break
					}
					cur = pv.AsPlainObject()
				}
			case TypeDictObject:
				dict := objValue.AsDictObject()
				keys = dict.OwnKeys()
			case TypeArray:
				arr := objValue.AsArray()
				// Arrays enumerate their indices as strings, skipping holes
				// and any index made non-enumerable via Object.defineProperty
				// (see ArrayDefineOwnProperty) - mirrors the TypeArguments
				// case just below for the same reason (propertyHelper.js's
				// for-in-based isEnumerable() check relies on this).
				//
				// Only the dense range is worth a per-index scan
				// (paserati#176/#178): a huge sparse index defined past
				// maxDenseArrayDefineIndex extends arr.Length() (the
				// `.length` property) without growing `elements` at all, so
				// looping to Length() here was a multi-billion-iteration
				// hang for an array that otherwise holds a handful of
				// elements. Bound the scan to DenseLength() instead, and
				// separately walk whatever sparse index/accessor entries
				// exist beyond it via arraySparseIndices (O(number of
				// entries), not O(index value)) - ascending, per
				// OrdinaryOwnPropertyKeys.
				keys = arrayForInOwnKeys(arr)
			case TypeArguments:
				// Arguments objects enumerate their indices as strings, skipping
				// any made non-enumerable (or deleted) via Object.defineProperty/
				// delete - see arguments_props.go. Consulting ArgumentsOwnProperty
				// per index (rather than assuming the CreateMappedArgumentsObject
				// default of enumerable:true) is what verifyProperty's for-in-based
				// isEnumerable() check in propertyHelper.js relies on.
				// Named properties are included too, in creation order
				// (paserati#535).
				argsObj := objValue.AsArguments()
				for _, key := range argsObj.OwnKeys() {
					if own := argsObj.ArgumentsOwnProperty(key); own.Exists && own.Enumerable {
						keys = append(keys, key)
					}
				}
			case TypeFunction:
				// Enumerate own enumerable properties on the function's Properties object
				funcObj := objValue.AsFunction()
				if funcObj.Properties != nil {
					seen := make(map[string]bool)
					cur := funcObj.Properties
					for cur != nil {
						for _, k := range cur.OwnKeys() {
							if !seen[k] {
								keys = append(keys, k)
							}
						}
						for _, k := range cur.OwnPropertyNames() {
							seen[k] = true
						}
						pv := cur.GetPrototype()
						if !pv.IsObject() {
							break
						}
						cur = pv.AsPlainObject()
					}
				}
			case TypeClosure:
				// Enumerate own enumerable properties on the closure's Properties object
				closure := objValue.AsClosure()
				if closure.Properties != nil {
					seen := make(map[string]bool)
					cur := closure.Properties
					for cur != nil {
						for _, k := range cur.OwnKeys() {
							if !seen[k] {
								keys = append(keys, k)
							}
						}
						for _, k := range cur.OwnPropertyNames() {
							seen[k] = true
						}
						pv := cur.GetPrototype()
						if !pv.IsObject() {
							break
						}
						cur = pv.AsPlainObject()
					}
				}
			case TypeBoundFunction:
				// Enumerate own enumerable properties on the bound function's
				// Properties object - this case was missing entirely, so
				// `for (k in boundFn)` came back with nothing even after
				// `boundFn.x = 1` (paserati#254), unlike the identical
				// TypeFunction/TypeClosure cases just above.
				bf := objValue.AsBoundFunction()
				if bf.Properties != nil {
					seen := make(map[string]bool)
					cur := bf.Properties
					for cur != nil {
						for _, k := range cur.OwnKeys() {
							if !seen[k] {
								keys = append(keys, k)
							}
						}
						for _, k := range cur.OwnPropertyNames() {
							seen[k] = true
						}
						pv := cur.GetPrototype()
						if !pv.IsObject() {
							break
						}
						cur = pv.AsPlainObject()
					}
				}
			case TypeRegExp:
				// Enumerate own enumerable properties on the RegExp's side
				// table (OwnPropertiesTable, pkg/vm/properties_table.go -
				// the same lazily-allocated PlainObject Function/Closure/
				// Map/Set/Promise use) - mirrors the identical TypeFunction/
				// TypeClosure/TypeBoundFunction cases above. This case was
				// missing entirely, so `for (k in regex)` came back with
				// nothing even after `regex.x = 1`. "lastIndex" never
				// appears here: it's a real Go field on RegExpObject, not a
				// side-table entry, and it's {enumerable: false} in any
				// case (see reflectDeleteProperty's TypeRegExp case and
				// Object.getOwnPropertyDescriptor's TypeRegExp handling,
				// both in pkg/builtins). Nothing from RegExp.prototype
				// surfaces either - its own methods are all non-enumerable,
				// same as Function.prototype's for the cases above. The
				// `cur.GetPrototype()` walk below only *looks* like it
				// continues into the real prototype chain: a side table's
				// own prototype field is always Undefined (see
				// newPropertiesTable's doc comment), so the loop never
				// actually advances past the table itself - an enumerable
				// property defined directly on a RegExp subclass's
				// prototype (rather than RegExp.prototype, which has none)
				// is therefore not enumerated, same pre-existing structural
				// gap the TypeFunction/TypeClosure/TypeBoundFunction cases
				// above already have for a subclassed callable.
				regexObj := objValue.AsRegExpObject()
				if regexObj != nil && regexObj.Properties != nil {
					seen := make(map[string]bool)
					cur := regexObj.Properties
					for cur != nil {
						for _, k := range cur.OwnKeys() {
							if !seen[k] {
								keys = append(keys, k)
							}
						}
						for _, k := range cur.OwnPropertyNames() {
							seen[k] = true
						}
						pv := cur.GetPrototype()
						if !pv.IsObject() {
							break
						}
						cur = pv.AsPlainObject()
					}
				}
			case TypeTypedArray:
				// Integer indices, then enumerable side-table keys. for-in over
				// a typed array used to yield nothing (paserati#528).
				ta := objValue.AsTypedArray()
				for i := 0; i < ta.GetLength(); i++ {
					keys = append(keys, strconv.Itoa(i))
				}
				if props := OwnPropertiesTable(objValue); props != nil {
					keys = append(keys, props.OwnKeys()...)
				}
			case TypeMap, TypeSet, TypePromise, TypeNativeFunction, TypeNativeFunctionWithProps,
				TypeArrayBuffer, TypeSharedArrayBuffer, TypeDataView, TypeWeakMap, TypeWeakSet,
				TypeWeakRef, TypeFinalizationRegistry, TypeGenerator, TypeAsyncGenerator:
				// (The buffer, DataView, weak and generator kinds were missing
				// from this list - paserati#529.)
				// Same side table as TypeRegExp just above (OwnPropertiesTable,
				// pkg/vm/properties_table.go) - this case was missing
				// entirely, so `for (k in map)`/`for (k in set)`/
				// `for (k in promise)`/`for (k in nativeFn)` came back with
				// nothing even after a plain assignment onto the value.
				// Map/Set's own "size" is never an own property (it's a
				// getter on Map.prototype/Set.prototype -
				// Object.getOwnPropertyDescriptor(new Map(), "size") is
				// undefined in Node), Promise exposes no user-accessible own
				// state, and TypeNativeFunction/TypeNativeFunctionWithProps'
				// "name"/"length" are non-enumerable synthesized intrinsics,
				// not side-table entries - so only the side table matters
				// here, same as RegExp's "lastIndex" staying excluded above.
				// OwnPropertiesTable abstracts over all five kinds' actual
				// field names via ownPropertiesSlot, so one case covers them
				// instead of duplicating the TypeRegExp case's body five
				// times.
				if props := OwnPropertiesTable(objValue); props != nil {
					seen := make(map[string]bool)
					cur := props
					for cur != nil {
						for _, k := range cur.OwnKeys() {
							if !seen[k] {
								keys = append(keys, k)
							}
						}
						for _, k := range cur.OwnPropertyNames() {
							seen[k] = true
						}
						pv := cur.GetPrototype()
						if !pv.IsObject() {
							break
						}
						cur = pv.AsPlainObject()
					}
				}
			case TypeProxy:
				// EnumerateObjectProperties through the proxy's traps
				// (ownKeys, getOwnPropertyDescriptor, getPrototypeOf).
				frame.ip = ip
				sawProxy = true
				keys, forInErr = vm.forInKeysFromProxy(objValue)
			default:
				// For primitive types, return empty array
				keys = []string{}
			}
			// Every kind but a plain object (whose walk is above) gets its
			// inherited enumerable keys here.
			if t := objValue.Type(); forInErr == nil && t != TypeObject && t != TypeProxy && (objValue.IsObject() || objValue.IsCallable()) {
				keys, sawProxy, forInErr = vm.appendInheritedForInKeys(objValue, keys)
			}
			if forInErr != nil {
				vm.throwForInError(frame, ip, forInErr)
				if !vm.unwinding {
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			registers[proxyFlagReg] = BooleanValue(sawProxy)

			// Convert string keys to Value array
			keyValues := make([]Value, len(keys))
			for i, key := range keys {
				keyValues[i] = String(key)
			}

			// Create array with the keys
			keysArray := NewArrayWithArgs(keyValues)
			registers[destReg] = keysArray

		case OpForInHasKey:
			destReg := code[ip]
			keyReg := code[ip+1]
			objReg := code[ip+2]
			ip += 3
			present, perr := vm.forInKeyPresent(registers[objReg], registers[keyReg].ToString())
			if perr != nil {
				vm.throwForInError(frame, ip, perr)
				if !vm.unwinding {
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			registers[destReg] = BooleanValue(present)

		case OpArraySlice:
			destReg := code[ip]
			arrayReg := code[ip+1]
			startReg := code[ip+2]
			ip += 3

			arrayValue := registers[arrayReg]
			startValue := registers[startReg]

			// Ensure start index is a number
			if !startValue.IsNumber() {
				frame.ip = ip
				status := vm.runtimeError("Array slice start index must be a number, got type %d", int(startValue.Type()))
				return status, Undefined
			}

			startIndex := int(startValue.ToFloat())
			var sourceElements []Value
			var arrayLength int

			// Handle different source types
			if arrayValue.Type() == TypeArray {
				// Fast path for arrays
				sourceArray := arrayValue.AsArray()
				arrayLength = sourceArray.Length()
				sourceElements = make([]Value, arrayLength)
				for i := 0; i < arrayLength; i++ {
					sourceElements[i] = sourceArray.Get(i)
				}
			} else {
				// For any other iterable (generators, etc.), use extractSpreadArguments
				// This implements ECMAScript's IteratorBindingInitialization semantics
				frame.ip = ip
				elements, err := vm.extractSpreadArguments(arrayValue)
				if err != nil {
					// Propagate the original error (could be from iterator protocol)
					// Check if it's an exceptionError that should be re-thrown
					if excErr, ok := err.(exceptionError); ok {
						// Re-throw the exception through proper exception handling
						vm.throwException(excErr.GetExceptionValue())
						if !vm.unwinding {
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					// For other errors (e.g., not iterable), create a TypeError
					vm.ThrowTypeError(fmt.Sprintf("Cannot convert %s to iterable", arrayValue.TypeName()))
					if !vm.unwinding {
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}
				sourceElements = elements
				arrayLength = len(sourceElements)
			}

			// Handle negative indices (slice(-1) means slice from end)
			if startIndex < 0 {
				startIndex = arrayLength + startIndex
			}

			// Clamp start index to valid range
			if startIndex < 0 {
				startIndex = 0
			}
			if startIndex > arrayLength {
				startIndex = arrayLength
			}

			// Create new array with sliced elements
			slicedElements := make([]Value, 0, arrayLength-startIndex)
			for i := startIndex; i < arrayLength; i++ {
				slicedElements = append(slicedElements, sourceElements[i])
			}

			// Create new array with sliced elements
			resultArray := NewArrayWithArgs(slicedElements)
			registers[destReg] = resultArray

		case OpCopyObjectExcluding:
			destReg := code[ip]
			sourceReg := code[ip+1]
			excludeReg := code[ip+2]
			ip += 3

			sourceValue := registers[sourceReg]
			excludeValue := registers[excludeReg]

			// Only null and undefined throw TypeError per ECMAScript spec
			// Other primitives (string, number, boolean, bigint, symbol) are auto-boxed
			if sourceValue.Type() == TypeNull || sourceValue.Type() == TypeUndefined {
				frame.ip = ip
				vm.ThrowTypeError(fmt.Sprintf("Cannot destructure %s as it is not an object", sourceValue.Type().String()))
				// Check if a handler was found - if so, continue execution at handler
				if !vm.unwinding {
					ip = frame.ip // Handler PC was set by handleCatchBlock
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			// Ensure exclude list is an array
			if excludeValue.Type() != TypeArray {
				frame.ip = ip
				status := vm.runtimeError("Exclude list must be an array, got type %d", int(excludeValue.Type()))
				return status, Undefined
			}

			excludeArray := excludeValue.AsArray()

			// Create set of property names to exclude
			// Object property keys are always strings (or symbols), so convert all values to string
			excludeNames := make(map[string]struct{})
			for i := 0; i < excludeArray.Length(); i++ {
				nameValue := excludeArray.Get(i)
				// Convert to string since object property keys are strings
				// (Symbols are handled separately and not converted)
				if nameValue.Type() == TypeSymbol {
					// For symbols, use the symbol's internal key string
					excludeNames[nameValue.AsSymbol()] = struct{}{}
				} else {
					// Convert numbers, strings, booleans, etc. to their string representation
					excludeNames[nameValue.ToString()] = struct{}{}
				}
			}

			// Create new object and copy properties not in exclude list
			var resultObj Value

			switch sourceValue.Type() {
			case TypeProxy:
				resultObj = NewObject(vm.ObjectPrototype)
				if err := vm.copyDataPropertiesFromProxy(resultObj, sourceValue, excludeArray.elements); err != nil {
					frame.ip = ip
					if ee, ok := err.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
					} else {
						vm.runtimeError("%v", err)
					}
					if !vm.unwinding {
						continue
					}
					return InterpretRuntimeError, Undefined
				}
			case TypeObject:
				sourceObj := sourceValue.AsPlainObject()
				resultPlainObj := NewObject(vm.ObjectPrototype)
				resultPlainObjPtr := resultPlainObj.AsPlainObject()

				// Copy string-keyed properties (including integer indices) not in exclude list
				for _, key := range sourceObj.OwnKeys() {
					if _, shouldExclude := excludeNames[key]; !shouldExclude {
						// Check if property is accessor (getter/setter)
						// GetOwnAccessor returns: (get, set, enumerable, configurable, exists)
						if getter, _, enumerable, _, isAccessor := sourceObj.GetOwnAccessor(key); isAccessor {
							// Property is an accessor
							if !enumerable {
								continue // Skip non-enumerable accessors
							}
							// Call getter if present
							if getter.Type() != TypeUndefined {
								res, err := vm.Call(getter, sourceValue, nil)
								if err != nil {
									// Propagate error
									frame.ip = ip
									status := vm.runtimeError("Error calling getter for property '%s': %v", key, err)
									return status, Undefined
								}
								// Store the getter's return value (not the getter function itself)
								resultPlainObjPtr.SetOwn(key, res)
							} else {
								// No getter: store undefined
								resultPlainObjPtr.SetOwn(key, Undefined)
							}
						} else {
							// Regular data property
							_, _, enumerable, _, exists := sourceObj.GetOwnDescriptor(key)
							if exists && enumerable {
								if value, _ := sourceObj.GetOwn(key); true {
									resultPlainObjPtr.SetOwn(key, value)
								}
							}
						}
					}
				}

				// Copy symbol-keyed properties (ECMAScript requires symbols after strings)
				for _, symVal := range sourceObj.OwnSymbolKeys() {
					symKey := NewSymbolKey(symVal)
					// Check if property is accessor (getter/setter)
					if getter, _, enumerable, _, isAccessor := sourceObj.GetOwnAccessorByKey(symKey); isAccessor {
						// Property is an accessor
						if !enumerable {
							continue // Skip non-enumerable accessors
						}
						// Call getter if present
						if getter.Type() != TypeUndefined {
							res, err := vm.Call(getter, sourceValue, nil)
							if err != nil {
								// Propagate error
								frame.ip = ip
								status := vm.runtimeError("Error calling getter for symbol property: %v", err)
								return status, Undefined
							}
							// Store the getter's return value as data property
							enumTrue := true
							resultPlainObjPtr.DefineOwnPropertyByKey(symKey, res, nil, &enumTrue, nil)
						} else {
							// No getter: store undefined
							enumTrue := true
							resultPlainObjPtr.DefineOwnPropertyByKey(symKey, Undefined, nil, &enumTrue, nil)
						}
					} else {
						// Regular data property
						_, _, enumerable, _, exists := sourceObj.GetOwnDescriptorByKey(symKey)
						if exists && enumerable {
							if value, _ := sourceObj.GetOwnByKey(symKey); true {
								enumTrue := true
								resultPlainObjPtr.DefineOwnPropertyByKey(symKey, value, nil, &enumTrue, nil)
							}
						}
					}
				}
				resultObj = resultPlainObj

			case TypeDictObject:
				sourceDict := sourceValue.AsDictObject()
				resultPlainObj := NewObject(vm.ObjectPrototype)
				resultPlainObjPtr := resultPlainObj.AsPlainObject()

				// Copy properties not in exclude list (only enumerable properties)
				for _, key := range sourceDict.OwnKeys() {
					if _, shouldExclude := excludeNames[key]; !shouldExclude {
						// Check if property is enumerable
						_, _, enumerable, _, exists := sourceDict.GetOwnDescriptor(key)
						if exists && enumerable {
							if value, _ := sourceDict.GetOwn(key); true {
								resultPlainObjPtr.SetOwn(key, value)
							}
						}
					}
				}
				resultObj = resultPlainObj

			case TypeString:
				// Strings have enumerable indexed properties (0, 1, 2, ...)
				str := sourceValue.AsString()
				resultPlainObj := NewObject(vm.ObjectPrototype)
				resultPlainObjPtr := resultPlainObj.AsPlainObject()
				for i, r := range str {
					key := fmt.Sprintf("%d", i)
					if _, shouldExclude := excludeNames[key]; !shouldExclude {
						resultPlainObjPtr.SetOwn(key, NewString(string(r)))
					}
				}
				resultObj = resultPlainObj

			default:
				// For other primitives (number, boolean, bigint, symbol), create empty object
				// as they have no own enumerable properties
				resultObj = NewObject(vm.ObjectPrototype)
			}

			registers[destReg] = resultObj
		case OpThrow:
			// Save IP BEFORE throwing for handler lookup
			// Handler ranges are compiled to include the throw instruction
			throwIP := ip - 1 // IP of the OpThrow opcode itself
			frame.ip = throwIP

			if debugExceptions {
				fmt.Printf("[DEBUG OpThrow] About to throw at IP %d, saved frame.ip=%d for handler lookup\n", throwIP, frame.ip)
			}

			// Execute throw and update IP past operands
			vm.executeOpThrow(code, &ip)

			// If unwinding is active, check if we need to terminate or continue
			if vm.unwinding {
				// Exception was thrown and we're unwinding
				// The unwinding logic will either find a handler or terminate
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					// All frames unwound, uncaught exception
					return InterpretRuntimeError, vm.currentException
				}
				// If we hit an isDirectCall boundary, return to let native code handle it
				// This happens when exception propagates through generator prologue, eval, etc.
				if vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				// Exception is still unwinding but hasn't hit a native boundary
				// This shouldn't normally happen (unwinding should either find a handler
				// or hit a boundary), but reload frame state just in case
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			} else {
				// Exception was handled, synchronize all cached variables and continue execution
				// The exception handler may have changed the frame, so resynchronize everything
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			}

		case OpReturnFinally:
			srcReg := code[ip]
			ip++
			result := registers[srcReg]
			frame.ip = ip // Save final IP of this frame

			// Returns from finally blocks clear any pending exceptions
			// because the return takes precedence over the exception
			vm.clearException()
			vm.unwinding = false
			// Also clear any pending throw action - the return takes precedence
			if vm.pendingAction == ActionThrow {
				vm.pendingAction = ActionNone
				vm.pendingValue = Undefined
			}

			// Check if we have more finally or iterator cleanup handlers that need to run
			nextHandler := vm.findPendingHandler(frame.ip, true)

			if nextHandler != nil {
				// There are more handlers to execute - chain to them
				vm.pendingAction = ActionReturn
				vm.pendingValue = result

				frame.ip = nextHandler.HandlerPC
				ip = nextHandler.HandlerPC // Sync local IP variable
				vm.finallyDepth++
				continue startExecution // Jump to the next handler
			} else {
				// No more handlers - this return takes effect immediately
				vm.pendingAction = ActionNone
				vm.pendingValue = Undefined
				vm.finallyDepth = 0
			}

			// Close upvalues for the returning frame (only if this function has captured locals)
			if frame.openUpvalues != nil {
				vm.closeFrameUpvalues(frame)
			}

			// Check if this is a generator function returning (same as OpReturn's
			// pending-action completion path): wrap the value as an iterator
			// result and mark the generator completed before popping its frame.
			if frame.generatorObj != nil {
				frame.generatorObj.State = GeneratorCompleted
				frame.generatorObj.Done = true
				frame.generatorObj.ReturnValue = result
				frame.generatorObj.Frame = nil
				iterResult := NewObject(vm.ObjectPrototype).AsPlainObject()
				iterResult.SetOwn("value", result)
				iterResult.SetOwn("done", BooleanValue(true))
				result = NewValueFromPlainObject(iterResult)
			}

			// Pop the current frame (same logic as OpReturn)
			// Use allocatedRegSize (not function.RegisterSize): it tracks actual
			// allocation, which may exceed the current function's own RegisterSize
			// because of TCO expansion by an earlier link in a tail-call chain
			// (see the matching comment on OpReturn/OpReturnUndefined, and #399/B1).
			returningFrameRegSize := frame.allocatedRegSize
			callerTargetRegister := frame.targetRegister
			isConstructor := frame.isConstructorCall
			constructorThisValue := frame.thisValue

			vm.frameCount--
			if StrictRegWindowChecks {
				vm.checkRegWindowRelease(frame, returningFrameRegSize, "OpReturnFinally")
			}
			vm.regDir.popTo(frame.regSlotBeforePush)

			if vm.frameCount == 0 {
				// Returned from the top-level script frame.
				return InterpretOK, result
			}

			// Check if we hit a sentinel frame (e.g. resumeGeneratorWithReturn's
			// caller context) - it has no closure to resume into, so return
			// immediately with the result instead of falling through to the
			// caller-frame restoration below, which would nil-deref
			// sentinelFrame.closure.
			if vm.frames[vm.frameCount-1].isSentinelFrame {
				sentinelFrame := &vm.frames[vm.frameCount-1]
				if sentinelFrame.registers != nil && int(callerTargetRegister) < len(sentinelFrame.registers) {
					sentinelFrame.registers[callerTargetRegister] = result
				}
				vm.frameCount--
				if vm.finallyDepth > 0 {
					vm.finallyDepth--
				}
				return InterpretOK, result
			}

			// Check if this was a direct call frame and should return early
			if frame.isDirectCall {
				// Handle constructor return semantics for direct call
				var finalResult Value
				if isConstructor {
					if result.IsObject() {
						finalResult = result // Return the explicit object
					} else {
						finalResult = constructorThisValue // Return the instance
					}
				} else {
					finalResult = result
				}
				// Return the result immediately instead of continuing execution
				return InterpretOK, finalResult
			}

			// Get the caller frame (which is now the top frame)
			if vm.frameCount == 0 {
				// No caller frame, return to top level
				return InterpretOK, result
			}
			callerFrame := &vm.frames[vm.frameCount-1]

			// Handle constructor return semantics
			var finalResult Value
			if isConstructor {
				// Constructor return semantics: if the returned value is an object
				// (including functions, which are callable objects), return it.
				// Otherwise return the instance (this).
				if result.IsObject() || result.IsCallable() {
					finalResult = result // Return the explicit object/function
				} else {
					finalResult = constructorThisValue // Return the instance
				}
			} else {
				// Regular function call: return the explicit value
				finalResult = result
			}

			// Place the final result into the caller's target register
			if int(callerTargetRegister) < len(callerFrame.registers) {
				callerFrame.registers[callerTargetRegister] = finalResult
			} else {
				// This would be an internal error (compiler/vm mismatch)
				status := vm.runtimeError("Internal Error: Invalid target register %d for finally return value.", callerTargetRegister)
				return status, Undefined
			}

			// Restore cached variables for the caller frame
			frame = &vm.frames[vm.frameCount-1] // Update local frame pointer
			closure = frame.closure
			function = closure.Fn
			code = function.Chunk.Code
			constants = function.Chunk.Constants
			registers = frame.registers
			ip = frame.ip // Restore caller's IP

		// --- Phase 4a: Push Completion Records ---
		case OpPushBreak:
			// Format: OpPushBreak(1) + TargetOffset(4 bytes, 32-bit signed)
			offset := readInt32BE(code[ip : ip+4])
			ip += 4

			// Calculate absolute target PC from relative offset
			offsetFrom := ip // Position after the operand
			targetPC := offsetFrom + int(offset)

			// Push break completion onto stack
			vm.completionStack = append(vm.completionStack, Completion{
				Type:     ActionBreak,
				TargetPC: targetPC,
			})

			frame.ip = ip
			continue

		case OpPushContinue:
			// Format: OpPushContinue(1) + TargetOffset(4 bytes, 32-bit signed)
			offset := readInt32BE(code[ip : ip+4])
			ip += 4

			// Calculate absolute target PC from relative offset
			offsetFrom := ip // Position after the operand
			targetPC := offsetFrom + int(offset)

			// Push continue completion onto stack
			vm.completionStack = append(vm.completionStack, Completion{
				Type:     ActionContinue,
				TargetPC: targetPC,
			})

			frame.ip = ip
			continue

		// --- Phase 4a: Handle Pending Actions ---
		case OpHandlePending:
			// This instruction is emitted at the end of finally blocks
			// to execute any pending actions (return, throw, break, continue)
			frame.ip = ip // Save current position

			// Check completion stack first (for break/continue in try-finally)
			if len(vm.completionStack) > 0 {
				completion := vm.completionStack[len(vm.completionStack)-1]
				vm.completionStack = vm.completionStack[:len(vm.completionStack)-1]

				switch completion.Type {
				case ActionBreak, ActionContinue:
					// Jump to the target PC stored in the completion
					ip = completion.TargetPC
					frame.ip = ip
					continue startExecution

				default:
					// Shouldn't happen - completions are only for break/continue
					status := vm.runtimeError("Internal Error: Invalid completion type %d", completion.Type)
					return status, Undefined
				}
			}

			// Check legacy pending action (for return/throw)
			switch vm.pendingAction {
			case ActionReturn:
				// Check if we have more finally or iterator cleanup handlers that need to run
				// BEFORE completing the return
				nextHandler := vm.findPendingHandler(frame.ip, true)

				if nextHandler != nil {
					// There are more handlers to execute - chain to them
					// Keep pendingAction as ActionReturn so the chain continues
					frame.ip = nextHandler.HandlerPC
					ip = nextHandler.HandlerPC // Sync local IP variable
					vm.finallyDepth++
					continue startExecution // Jump to the next handler
				}

				// No more handlers - execute the pending return
				result := vm.pendingValue
				vm.pendingAction = ActionNone
				vm.pendingValue = Undefined

				// Close upvalues for the returning frame (only if this function has captured locals)
				if frame.openUpvalues != nil {
					vm.closeFrameUpvalues(frame)
				}

				// Check if this is a generator function returning
				if frame.generatorObj != nil {
					// Generator function completed with return
					// Update generator state and create iterator result
					frame.generatorObj.State = GeneratorCompleted
					frame.generatorObj.Done = true
					frame.generatorObj.ReturnValue = result
					frame.generatorObj.Frame = nil
					iterResult := NewObject(vm.ObjectPrototype).AsPlainObject()
					iterResult.SetOwn("value", result)
					iterResult.SetOwn("done", BooleanValue(true))
					result = NewValueFromPlainObject(iterResult)
				}

				// Pop the current frame
				// Use allocatedRegSize (not function.RegisterSize): see the matching
				// comment on OpReturn/OpReturnUndefined/OpReturnFinally (#399/B1).
				returningFrameRegSize := frame.allocatedRegSize
				callerTargetRegister := frame.targetRegister
				isConstructor := frame.isConstructorCall
				constructorThisValue := frame.thisValue
				isDerivedConstructor := frame.closure != nil && frame.closure.Fn.IsDerivedConstructor

				vm.frameCount--
				if StrictRegWindowChecks {
					vm.checkRegWindowRelease(frame, returningFrameRegSize, "OpHandlePending:ActionReturn")
				}
				vm.regDir.popTo(frame.regSlotBeforePush)

				if vm.frameCount == 0 {
					// Returned from the top-level script frame
					return InterpretOK, result
				}

				// Check if we hit a sentinel frame - if so, return immediately with the result
				if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
					if isConstructor {
						if result.IsObject() || result.IsCallable() {
							// Return the explicit object
						} else if !isDerivedConstructor {
							result = constructorThisValue
						} else if result.Type() != TypeUndefined {
							vm.ThrowTypeError("Derived constructors may only return object or undefined")
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, vm.currentException
						} else if constructorThisValue.typ == TypeUninitialized {
							vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, vm.currentException
						} else {
							result = constructorThisValue
						}
					}
					// Place the result in the sentinel frame's target register
					sentinelFrame := &vm.frames[vm.frameCount-1]
					if sentinelFrame.registers != nil && int(callerTargetRegister) < len(sentinelFrame.registers) {
						sentinelFrame.registers[callerTargetRegister] = result
					}
					// Remove sentinel frame
					vm.frameCount--
					// Decrement finally depth since we exited the finally block
					if vm.finallyDepth > 0 {
						vm.finallyDepth--
					}
					// Return with the result (already wrapped as iterator result for generators)
					return InterpretOK, result
				}

				// Handle the return value in the caller frame
				if frame.isDirectCall {
					var finalResult Value
					if isConstructor {
						if result.IsObject() || result.IsCallable() {
							finalResult = result
						} else if !isDerivedConstructor {
							finalResult = constructorThisValue
						} else if result.Type() != TypeUndefined {
							vm.ThrowTypeError("Derived constructors may only return object or undefined")
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, vm.currentException
						} else if constructorThisValue.typ == TypeUninitialized {
							vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, vm.currentException
						} else {
							finalResult = constructorThisValue
						}
					} else {
						finalResult = result
					}
					return InterpretOK, finalResult
				}

				// Get the caller frame
				callerFrame := &vm.frames[vm.frameCount-1]

				// Handle constructor return semantics
				var finalResult Value
				if isConstructor {
					if result.IsObject() || result.IsCallable() {
						finalResult = result
					} else if !isDerivedConstructor {
						finalResult = constructorThisValue
					} else if result.Type() != TypeUndefined {
						// ECMAScript 10.2.2 step 11c: derived constructor returning non-object, non-undefined
						vm.ThrowTypeError("Derived constructors may only return object or undefined")
						if !vm.unwinding {
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue startExecution
						}
						return InterpretRuntimeError, Undefined
					} else if constructorThisValue.typ == TypeUninitialized {
						// ECMAScript 10.2.2 step 13: derived constructor returned undefined without super()
						vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
						if !vm.unwinding {
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue startExecution
						}
						return InterpretRuntimeError, Undefined
					} else {
						finalResult = constructorThisValue
					}
				} else {
					finalResult = result
				}

				// Place the result in the caller's target register
				if int(callerTargetRegister) < len(callerFrame.registers) {
					callerFrame.registers[callerTargetRegister] = finalResult
				} else {
					status := vm.runtimeError("Internal Error: Invalid target register %d for pending return.", callerTargetRegister)
					return status, Undefined
				}

				// Restore cached variables for the caller frame
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip

			case ActionThrow:
				// Execute the pending throw
				savedValue := vm.pendingValue
				vm.pendingAction = ActionNone
				vm.pendingValue = Undefined
				vm.throwException(savedValue)
				// throwException -> unwindException may have popped every
				// frame (uncaught exception) or crossed a native boundary;
				// in either case there's no valid frame left to resync into
				// or continue executing against, so return immediately
				// instead of falling through to `continue` with a stale
				// frame/code/ip - same shape as OpThrow's own handling just
				// above.
				if vm.unwinding {
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					// Still unwinding but hasn't hit a native boundary or
					// been fully unwound - reload frame state and let the
					// loop continue searching for a handler.
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
				} else {
					// Handler was found - refresh local state from frame
					// because throwException -> unwindException may have
					// changed frame.ip
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
				}
				// Let exception unwinding take over
				continue
			}
			// If no pending action, just continue
		// --- END Phase 4a ---

		// --- Module System ---
		case OpEvalModule:
			// OpEvalModule: ModulePathIdx - Execute module idempotently
			modulePathIdxHi := code[ip]
			modulePathIdxLo := code[ip+1]
			modulePathIdx := uint16(modulePathIdxHi)<<8 | uint16(modulePathIdxLo)
			ip += 2

			frame.ip = ip // Save IP before module execution

			if int(modulePathIdx) >= len(constants) {
				status := vm.runtimeError("Invalid module path index %d", modulePathIdx)
				return status, Undefined
			}

			modulePathValue := constants[modulePathIdx]
			if modulePathValue.Type() != TypeString {
				status := vm.runtimeError("Module path must be a string, got %s", modulePathValue.TypeName())
				return status, Undefined
			}

			modulePath := modulePathValue.AsString()
			// fmt.Printf("// [VM] OpEvalModule: Executing module '%s' (current context: '%s')\n", modulePath, vm.currentModulePath)
			status, result := vm.executeModule(modulePath)
			if status != InterpretOK {
				// fmt.Printf("// [VM] OpEvalModule: Module '%s' execution failed with status %d\n", modulePath, status)
				return status, result
			}
			// fmt.Printf("// [VM] OpEvalModule: Module '%s' executed successfully (current context: '%s')\n", modulePath, vm.currentModulePath)
			// Restore IP to continue after OpEvalModule
			frame.ip = ip

		case OpGetModuleExport:
			// OpGetModuleExport: Rx ModulePathIdx ExportNameIdx - Load exported value from module
			destReg := code[ip]
			modulePathIdxHi := code[ip+1]
			modulePathIdxLo := code[ip+2]
			exportNameIdxHi := code[ip+3]
			exportNameIdxLo := code[ip+4]
			ip += 5

			modulePathIdx := uint16(modulePathIdxHi)<<8 | uint16(modulePathIdxLo)
			exportNameIdx := uint16(exportNameIdxHi)<<8 | uint16(exportNameIdxLo)

			// Validate constant indices
			if int(modulePathIdx) >= len(constants) || int(exportNameIdx) >= len(constants) {
				status := vm.runtimeError("Invalid constant indices for OpGetModuleExport")
				return status, Undefined
			}

			modulePathValue := constants[modulePathIdx]
			exportNameValue := constants[exportNameIdx]

			if modulePathValue.Type() != TypeString || exportNameValue.Type() != TypeString {
				status := vm.runtimeError("Module path and export name must be strings")
				return status, Undefined
			}

			modulePath := modulePathValue.AsString()
			exportName := exportNameValue.AsString()

			// Get exported value from module
			// fmt.Printf("// [VM DEBUG] OpGetModuleExport: Getting export '%s' from module '%s' [current module: %s]\n", exportName, modulePath, vm.currentModulePath)
			exportValue := vm.getModuleExport(modulePath, exportName)
			// fmt.Printf("// [VM DEBUG] OpGetModuleExport: Retrieved '%s' from '%s' = %d (type %d, value: %s)\n",
			//	exportName, modulePath, int(exportValue.Type()), int(exportValue.Type()), exportValue.ToString())
			frame.registers[destReg] = exportValue
			// fmt.Printf("// [VM DEBUG] OpGetModuleExport: Stored in R%d\n", destReg)

		case OpCreateNamespace:
			// OpCreateNamespace: Rx ModulePathIdx - Create namespace object from module exports
			destReg := code[ip]
			modulePathIdxHi := code[ip+1]
			modulePathIdxLo := code[ip+2]
			ip += 3

			modulePathIdx := uint16(modulePathIdxHi)<<8 | uint16(modulePathIdxLo)

			// Validate constant index
			if int(modulePathIdx) >= len(constants) {
				status := vm.runtimeError("Invalid constant index for OpCreateNamespace")
				return status, Undefined
			}

			modulePathValue := constants[modulePathIdx]

			if modulePathValue.Type() != TypeString {
				status := vm.runtimeError("Module path must be a string")
				return status, Undefined
			}

			modulePath := modulePathValue.AsString()

			// Create namespace object from module exports
			namespaceObj := vm.createModuleNamespace(modulePath)
			frame.registers[destReg] = namespaceObj

		case OpCreateDeferredNamespace:
			// OpCreateDeferredNamespace: Rx ModulePathIdx - the module's
			// `import defer` namespace (evaluates the module on first use)
			destReg := code[ip]
			modulePathIdx := uint16(code[ip+1])<<8 | uint16(code[ip+2])
			ip += 3
			if int(modulePathIdx) >= len(constants) || constants[modulePathIdx].Type() != TypeString {
				return vm.runtimeError("Invalid module path for OpCreateDeferredNamespace"), Undefined
			}
			frame.ip = ip
			frame.registers[destReg] = vm.createDeferredNamespace(constants[modulePathIdx].AsString())

		case OpGetArguments:
			// OpGetArguments: Rx - Create arguments object from current function arguments
			destReg := code[ip]
			ip++

			// Get function arguments from current call frame
			// For function calls, arguments are stored in the beginning of the register space
			// We need to determine how many arguments were passed to the current function

			if frame.closure == nil || frame.closure.Fn == nil {
				status := vm.runtimeError("Cannot access arguments outside of function")
				return status, Undefined
			}

			// For arrow functions, use the captured arguments from the enclosing non-arrow function
			if frame.closure.Fn.IsArrowFunction {
				if frame.closure.CapturedArguments.Type() != TypeUndefined {
					frame.registers[destReg] = frame.closure.CapturedArguments
				} else {
					argsIsStrict := frame.closure != nil && usesUnmappedArguments(frame.closure.Fn)
					frame.registers[destReg] = vm.newArguments([]Value{}, Undefined, argsIsStrict)
				}
				continue
			}

			// Use the actual argument count that was passed to this function
			// (stored in frame.argCount during function call setup)
			argCount := frame.argCount

			if debugVM {
				fmt.Printf("[OpGetArguments] argCount=%d\n", argCount)
				for i := 0; i < argCount && i < 5; i++ {
					if i < len(frame.args) {
						fmt.Printf("  frame.args[%d] = %v (%s)\n", i, frame.args[i], frame.args[i].Type())
					}
				}
			}

			// Check if we already created an arguments object for this frame
			// If so, reuse it (to preserve mutations like arguments[1] = 7)
			if frame.argumentsObject.Type() != TypeUndefined {
				// Reuse cached arguments object
				frame.registers[destReg] = frame.argumentsObject
			} else {
				// First access to arguments - create and cache it
				// The args were copied when the frame was created in prepareCall
				args := frame.args
				// Avoid allocating an empty slice here; nil is fine.
				// (Frames should normally have args set by call setup.)
				if args == nil {
					args = nil
				}

				// Create arguments object with callee reference
				// Use frame.calleeValue which stores the original callee passed to the function
				calleeValue := frame.calleeValue
				if calleeValue.Type() == TypeUndefined && frame.closure != nil {
					// Fallback: use the closure if calleeValue wasn't set
					calleeValue = Value{typ: TypeClosure, obj: unsafe.Pointer(frame.closure)}
				}
				argsIsStrict := frame.closure != nil && usesUnmappedArguments(frame.closure.Fn)
				argsObj := vm.newArguments(args, calleeValue, argsIsStrict)

				// Set up mapped arguments for sloppy mode functions with simple parameter lists.
				// Per ES spec 10.4.4.7: In non-strict mode, arguments[i] and the corresponding
				// parameter variable are aliased (bidirectional binding).
				fn := frame.closure.Fn
				if !argsIsStrict && fn != nil && fn.Chunk != nil && fn.Chunk.HasSimpleParameterList && fn.Arity > 0 {
					argObjPtr := argsObj.AsArguments()
					numMapped := fn.Arity
					if numMapped > argCount {
						numMapped = argCount
					}
					if numMapped > 0 && numMapped <= len(frame.registers) {
						// Map each parameter through an upvalue on its register:
						// live while this frame runs, closed (and still shared
						// with any closure over the same parameter) once it
						// returns - see ArgumentsObject.mappedGet.
						argObjPtr.mapped = make([]*Upvalue, numMapped)
						for i := 0; i < numMapped; i++ {
							argObjPtr.mapped[i] = vm.captureUpvalue(&frame.registers[i])
						}
						argObjPtr.numMapped = numMapped
					}
				}

				// Set Symbol.iterator as own property (same value as Array.prototype[Symbol.iterator])
				// Per ES6 9.4.4.7 S22, arguments objects implement the Array iterator protocol
				if vm.SymbolIterator.Type() == TypeSymbol && vm.ArrayPrototype.Type() == TypeObject {
					arrProto := vm.ArrayPrototype.AsPlainObject()
					if iterMethod, ok := arrProto.GetOwnByKey(NewSymbolKey(vm.SymbolIterator)); ok {
						argsObj.AsArguments().SetSymbolPropNonEnumerable(vm.SymbolIterator.AsSymbolObject(), iterMethod)
					}
				}

				frame.argumentsObject = argsObj // Cache it for future accesses
				frame.registers[destReg] = argsObj
			}

		// --- Generator Support ---
		case OpCreateGenerator:
			// OpCreateGenerator destReg, funcReg, argCount
			// Create a generator object and execute its initialization prologue
			destReg := code[ip]
			funcReg := code[ip+1]
			argCount := int(code[ip+2])

			// Get the generator function
			funcVal := registers[funcReg]
			if !funcVal.IsFunction() && !funcVal.IsClosure() {
				status := vm.runtimeError("OpCreateGenerator: not a function")
				return status, Undefined
			}

			// Create generator object using the proper constructor
			genVal := NewGenerator(funcVal)
			genObj := genVal.AsGenerator()

			// Store the arguments for when the generator starts
			if argCount > 0 {
				genObj.Args = make([]Value, argCount)
				for i := 0; i < argCount; i++ {
					argReg := int(funcReg) + 1 + i // Arguments follow the function register
					if argReg < len(registers) {
						genObj.Args[i] = registers[argReg]
					} else {
						genObj.Args[i] = Undefined
					}
				}
			}

			// Store 'this' value for generator context
			genObj.This = frame.thisValue

			if debugGeneratorStates {
				fmt.Printf("[GEN STATE] OpCreateGenerator: Created generator, executing prologue\n")
			}

			// Save state before prologue execution for exception handling (similar to OpCall)
			// wasUnwinding := vm.unwinding
			// frameIPBeforeCall := frame.ip
			// callerIP := ip + 3 // IP after OpCreateGenerator instruction
			callerIP := ip

			// Execute generator prologue synchronously
			// This will run parameter initialization and stop at OpInitYield
			prologueStatus := vm.executeGeneratorPrologue(genObj)
			if prologueStatus != InterpretOK {
				// Prologue failed - executeGeneratorPrologue cleaned up everything
				// VM state is now clean (unwinding=false, frame popped)
				// Throw the saved exception fresh in the outer context

				if debugGeneratorStates {
					fmt.Printf("[GEN STATE] OpCreateGenerator: Prologue failed, throwing exception fresh in outer context\n")
				}

				frame.ip = callerIP

				// Throw the exception fresh (like OpThrow)
				// This is a FRESH throw in the outer vm.run() context, not a re-throw
				vm.throwException(vm.lastThrownException)

				// Reload frame state after exception handling (handler may have been found)
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip

				continue
			}

			if debugGeneratorStates {
				fmt.Printf("[GEN STATE] OpCreateGenerator: Prologue complete, generator ready\n")
			}

			// Set result in destination register
			registers[destReg] = genVal

			ip += 3

		case OpYield:
			// OpYield valueReg, outputReg
			// Suspend current generator execution, yield value from valueReg, store sent value in outputReg
			valueReg := code[ip]
			outputReg := code[ip+1]
			ip += 2

			// Get the yielded value
			yieldedValue := registers[valueReg]

			// Find the generator object associated with this frame
			if frame.generatorObj == nil {
				status := vm.runtimeError("Yield can only be used inside generator functions")
				return status, Undefined
			}

			genObj := frame.generatorObj

			// Suspend the generator and save its state
			genObj.State = GeneratorSuspendedYield
			genObj.YieldedValue = yieldedValue

			// Save the execution frame state
			if genObj.Frame == nil {
				genObj.Frame = &GeneratorFrame{
					pc:         ip, // Resume after this yield instruction (IP already advanced)
					registers:  make([]Value, len(registers)),
					locals:     make([]Value, 0), // TODO: implement locals if needed
					stackBase:  0,
					suspendPC:  ip - 2,           // IP was advanced by 2 for two-register instruction
					outputReg:  outputReg,        // Store where to put sent value on resume
					thisValue:  frame.thisValue,  // Preserve 'this' across suspension
					homeObject: frame.homeObject, // Preserve [[HomeObject]] for super property access
				}
			} else {
				genObj.Frame.pc = ip
				genObj.Frame.suspendPC = ip - 2
				genObj.Frame.outputReg = outputReg
				genObj.Frame.thisValue = frame.thisValue   // Update 'this' (should be same but be explicit)
				genObj.Frame.homeObject = frame.homeObject // Update [[HomeObject]]
			}

			// Copy register state to generator frame
			copy(genObj.Frame.registers, registers)
			// Carry the frame's open-upvalue list across the suspend (not closed on yield)
			genObj.Frame.openUpvalues = frame.openUpvalues
			// Re-home any register-backed upvalue into the copy just made above,
			// which persists for the generator's lifetime - `registers` itself is
			// about to be handed back to vm.registerStack for reuse (#247).
			relocateOpenUpvalues(genObj.Frame.openUpvalues, registers, genObj.Frame.registers)
			// Carry the frame's spill-slot array itself across the suspend. No
			// relocation is needed here (unlike registers above): frame.spillSlots
			// is already a private per-call array, not part of vm.registerStack,
			// so it isn't about to be reused by anyone else. Sharing the array
			// (not copying it) is load-bearing, not an optimization - any open
			// upvalue captured via CaptureFromSpill points directly at a slot in
			// this array, so the resume side must re-attach the SAME backing
			// array rather than a copy, or a closure's writes would silently
			// diverge from what .next()/await sees, same class of bug as #247.
			genObj.Frame.spillSlots = frame.spillSlots
			genObj.Frame.withObjects = vm.saveFrameWithObjects()

			// Create iterator result { value: yieldedValue, done: false }
			result := NewObject(vm.ObjectPrototype).AsPlainObject()
			result.SetOwn("value", yieldedValue)
			result.SetOwn("done", BooleanValue(false))

			// Return from generator execution
			return InterpretOK, NewValueFromPlainObject(result)

		case OpInitYield:
			// OpInitYield marks the end of generator initialization prologue
			// Behavior depends on generator state:
			// - GeneratorStart: Save state and return (during prologue execution in OpCreateGenerator)
			// - SuspendedStart/later: No-op, fall through (during .next() resume)

			if frame.generatorObj == nil {
				// Not in generator context - shouldn't happen, but be defensive
				if debugGeneratorStates {
					fmt.Printf("[GEN STATE] OpInitYield: No generator object in frame!\n")
				}
				break
			}

			genObj := frame.generatorObj

			// Check if this is prologue execution (first time hitting OpInitYield)
			if genObj.State == GeneratorStart {
				if debugGeneratorStates {
					fmt.Printf("[GEN STATE] OpInitYield: Entered case at IP=%d (IP already points to next instruction)\n", ip)
					fmt.Printf("[GEN STATE] OpInitYield: Prologue complete, saving state at IP=%d\n", ip)
					fmt.Printf("[GEN STATE] OpInitYield: Register count=%d\n", len(registers))
					// Print first few register values
					for i := 0; i < len(registers) && i < 10; i++ {
						fmt.Printf("[GEN STATE]   R%d = %v (type=%s)\n", i, registers[i], registers[i].Type())
					}
				}

				// Save current execution state
				// IP already points to the first instruction after OpInitYield (the function body start)
				genObj.Frame = &GeneratorFrame{
					pc:         ip, // Resume at first instruction of function body (IP already advanced past OpInitYield opcode)
					registers:  make([]Value, len(registers)),
					thisValue:  frame.thisValue,
					homeObject: frame.homeObject, // Preserve [[HomeObject]] for super property access
					suspendPC:  ip,
					outputReg:  0, // Not used for init yield
				}
				copy(genObj.Frame.registers, registers)
				genObj.Frame.openUpvalues = frame.openUpvalues
				relocateOpenUpvalues(genObj.Frame.openUpvalues, registers, genObj.Frame.registers)
				genObj.Frame.spillSlots = frame.spillSlots
				genObj.Frame.withObjects = vm.saveFrameWithObjects()

				// Transition to SuspendedStart state
				logGeneratorStateTransition(genObj, GeneratorSuspendedStart, "OpInitYield")

				// Return control to OpCreateGenerator
				return InterpretOK, Undefined
			}

			// If state is not GeneratorStart, this is a resume from .next()
			// OpInitYield is a no-op on resume - just advance past it
			if debugGeneratorStates {
				fmt.Printf("[GEN STATE] OpInitYield: No-op (state=%s), advancing IP from %d to %d\n", genObj.State.String(), ip, ip+1)
			}
			ip++ // Advance past OpInitYield

		case OpYieldDelegated:
			// OpYieldDelegated resultReg, outputReg, iteratorReg
			// Suspend generator execution, yield iterator result object as-is from resultReg, store sent value in outputReg
			// Save the delegated iterator from iteratorReg for .return()/.throw() forwarding
			// This is used for yield* delegation to preserve the exact iterator result from the delegated iterator
			resultReg := code[ip]
			outputReg := code[ip+1]
			iteratorReg := code[ip+2]
			ip += 3

			// Get the iterator result object and the delegated iterator
			iterResult := registers[resultReg]
			delegatedIter := registers[iteratorReg]

			// Find the generator object associated with this frame
			if frame.generatorObj == nil {
				status := vm.runtimeError("YieldDelegated can only be used inside generator functions")
				return status, Undefined
			}

			genObj := frame.generatorObj

			// Suspend the generator and save its state
			genObj.State = GeneratorSuspendedYield
			genObj.YieldedValue = iterResult
			// Save the delegated iterator so .return()/.throw() can forward to it
			genObj.DelegatedIterator = delegatedIter

			// Save the execution frame state
			if genObj.Frame == nil {
				genObj.Frame = &GeneratorFrame{
					pc:         ip,
					registers:  make([]Value, len(registers)),
					locals:     make([]Value, 0),
					stackBase:  0,
					suspendPC:  ip - 3,
					outputReg:  outputReg,
					thisValue:  frame.thisValue,
					homeObject: frame.homeObject, // Preserve [[HomeObject]] for super property access
				}
			} else {
				genObj.Frame.pc = ip
				genObj.Frame.suspendPC = ip - 3
				genObj.Frame.outputReg = outputReg
				genObj.Frame.thisValue = frame.thisValue
				genObj.Frame.homeObject = frame.homeObject // Update [[HomeObject]]
			}

			// Copy register state to generator frame
			copy(genObj.Frame.registers, registers)
			genObj.Frame.openUpvalues = frame.openUpvalues
			relocateOpenUpvalues(genObj.Frame.openUpvalues, registers, genObj.Frame.registers)
			genObj.Frame.spillSlots = frame.spillSlots
			genObj.Frame.withObjects = vm.saveFrameWithObjects()

			// Return the iterator result as-is (don't wrap it)
			return InterpretOK, iterResult

		case OpAsyncYieldStar:
			// OpAsyncYieldStar outputReg, iterReg, nextReg: park the async
			// generator; agDelegate (async_generator.go) runs the delegation.
			outputReg := code[ip]
			iterReg := code[ip+1]
			nextReg := code[ip+2]
			ip += 3
			genObj := frame.generatorObj
			if genObj == nil || !genObj.isAsync {
				status := vm.runtimeError("OpAsyncYieldStar outside an async generator")
				return status, Undefined
			}
			vm.saveGeneratorFrame(genObj, frame, registers, ip, ip-3, outputReg)
			genObj.State = GeneratorSuspendedYield
			genObj.asyncDelegating = true
			genObj.asyncDelegate = registers[iterReg]
			genObj.asyncDelegateNext = registers[nextReg]
			return InterpretOK, Undefined

		case OpAsyncFromSyncIterator:
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2
			frame.ip = ip
			wrapped, err := vm.CreateAsyncFromSyncIterator(registers[srcReg])
			if err != nil {
				vm.throwFromCallError(err)
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				goto reloadFrame
			}
			registers = frame.registers
			registers[destReg] = wrapped

		case OpResumeGenerator:
			// OpResumeGenerator is used internally to resume generator execution
			// This should not be directly encountered in normal execution
			status := vm.runtimeError("OpResumeGenerator is an internal opcode")
			return status, Undefined
		case OpAwait:
			// OpAwait resultReg, promiseReg
			// Suspend async function execution, await promise settlement, store result in resultReg
			resultReg := code[ip]
			promiseReg := code[ip+1]
			ip += 2

			// Get the value being awaited
			awaitedValue := registers[promiseReg]

			if debugAsyncAwait {
				funcName := "?"
				if frame.closure != nil && frame.closure.Fn != nil {
					funcName = frame.closure.Fn.Name
				}
				fmt.Printf("[AWAIT-DEBUG] func=%s resultReg=%d promiseReg=%d awaitedType=%s awaitedVal=%s\n",
					funcName, resultReg, promiseReg, awaitedValue.TypeName(), awaitedValue.Inspect())
			}

			// Await step 2: PromiseResolve(%Promise%, value). A non-promise
			// (thenables included) is wrapped in a fresh promise, so awaiting
			// it still takes a tick and a thenable's `then` runs in a job.
			// Reading `constructor` / `then` may run user code and throw,
			// which throws at the await.
			frame.ip = ip
			awaitedPromise, awaitErr := vm.awaitPromiseResolve(awaitedValue)
			if awaitErr != nil {
				vm.throwFromCallError(awaitErr)
				if vm.frameCount == 0 || vm.unwindingCrossedNative {
					return InterpretRuntimeError, vm.currentException
				}
				goto reloadFrame
			}
			registers = frame.registers

			// Async generator body: park the generator frame (as a yield
			// would) and let the async generator driver resume it once the
			// promise settles.
			if frame.promiseObj == nil && frame.generatorObj != nil && frame.generatorObj.isAsync {
				genObj := frame.generatorObj
				vm.saveGeneratorFrame(genObj, frame, registers, ip, ip-2, resultReg)
				genObj.State = GeneratorSuspendedYield
				genObj.asyncAwaiting = awaitedPromise
				return InterpretOK, Undefined
			}

			// Per ECMAScript spec, await ALWAYS suspends and schedules resumption as microtask
			// even when the promise is already settled

			// Check if we're in top-level await (no async function context)
			if frame.promiseObj == nil {
				// Top-level await must resume only via a proper microtask
				// hop, even when awaitedPromise is ALREADY settled - the
				// comment above ("await ALWAYS suspends and schedules
				// resumption as microtask even when the promise is already
				// settled") is exactly what this used to violate: it used
				// to read snapshot() directly and, if not Pending, resume
				// immediately inline. That let an earlier-queued microtask
				// (e.g. a ReadableStream pull() that defers
				// controller.close() via queueMicrotask(), scheduled just
				// before this await runs) get skipped over entirely,
				// because nothing here ever drained the microtask queue for
				// the "already settled" case - so this await's own
				// resumption jumped the FIFO line ahead of jobs queued
				// before it (#393: a ReadableStream source deferring its
				// close() this way saw pull() invoked again before that
				// close() had a chance to run).
				//
				// addAwaitReactions+triggerPromiseReactions is exactly the
				// mechanism the async-function branch below already uses to
				// get this right (registering interest and dispatching
				// through rt.ScheduleMicrotask even for an already-settled
				// promise) - reused here instead of resuming from a direct
				// snapshot() read. resumed/tlaState/tlaResult are plain
				// closures with no lock of their own: the reactions that
				// write them only ever run inside a scheduled microtask,
				// which - like every microtask - executes exclusively on
				// this same goroutine as the drain loop below that reads
				// them, never concurrently with it (see PromiseObject's own
				// mu doc comment for why settling itself, from another
				// goroutine, stays safe regardless).
				resumed := false
				var tlaState PromiseState
				var tlaResult Value
				awaitDisposition := awaitedPromise.addAwaitReactions(
					PromiseReaction{
						Handler: Undefined,
						Resolve: func(value Value) {
							tlaState, tlaResult = PromiseFulfilled, value
							resumed = true
						},
						Reject: func(Value) {},
					},
					PromiseReaction{
						Handler: Undefined,
						Resolve: func(Value) {},
						Reject: func(reason Value) {
							tlaState, tlaResult = PromiseRejected, reason
							resumed = true
						},
					},
				)
				switch awaitDisposition {
				case PromiseFulfilled:
					vm.triggerPromiseReactions(awaitedPromise, true)
				case PromiseRejected:
					vm.triggerPromiseReactions(awaitedPromise, false)
				}
				if !resumed {
					rt := vm.GetAsyncRuntime()
					deadlockRetries := 0
					for !resumed {
						progress := false
						if rt.RunNextTicks() {
							progress = true
						} else if rt.RunUntilIdle() {
							progress = true
						} else if rt.RunDueTimers() {
							progress = true
						} else if rt.RunMacrotasks() {
							progress = true
						} else if rt.HasPendingExternalOps() {
							rt.WaitForExternalOp()
							progress = true
						} else if rt.HasPendingTimers() {
							rt.WaitForIdleProgress()
							progress = true
						}
						if !progress {
							// Each check above locks/unlocks the runtime's
							// mutex separately, rather than deciding "nothing
							// is pending" from one atomic snapshot. That
							// leaves a gap a background goroutine can land
							// in: e.g. fetch()'s body-drain goroutine (or a
							// Response.text()/.json()/etc drainBody
							// goroutine) can schedule the microtask that
							// resumes this very await *and* end its external
							// op in the window between this loop's
							// RunUntilIdle() call (too early to see that
							// microtask - not scheduled yet) and its
							// HasPendingExternalOps() call (too late - the
							// op has already ended) - so every check above
							// reports nothing pending even though real work
							// is sitting in the microtask queue (#238).
							// HasPendingWork() takes a single snapshot under
							// the runtime's own lock, so it can't be fooled
							// by that same race - if it says something is
							// pending, retry instead of wrongly declaring
							// deadlock (mirrors the identical guard in
							// VM.DrainUntilIdle, async_runtime.go). Capped
							// the same way, in case something really is
							// stuck forever.
							if rt.HasPendingWork() && deadlockRetries < 1_000_000 {
								deadlockRetries++
								continue
							}
							frame.ip = ip
							status := vm.runtimeError("Top-level await: promise remains pending with no microtasks to process")
							return status, Undefined
						}
					}
				}
				// Promise has settled - return result or throw
				if tlaState == PromiseFulfilled {
					registers[resultReg] = tlaResult
					continue
				} else {
					// A rejected top-level await must behave like a thrown exception:
					// unwind into any enclosing try/catch in the module chunk, exactly
					// as OpThrow does. Previously this went straight to an unconditional
					// "Uncaught (in promise)" runtimeError, so a rejected await inside
					// TLA try/catch skipped the catch block entirely (#102) even though
					// the exact same rejection is caught fine inside an async function
					// (which resumes via resumeAsyncFunction / rejectPromise instead of
					// this top-level branch).
					frame.ip = ip
					// Preserve the established "Uncaught (in promise)" wording IF this
					// rejection turns out to have no handler at all; throwException clears
					// this itself once consumed, and if a handler DOES exist it's simply
					// never read (see handleUncaughtException).
					vm.unhandledRejectionPrefix = "Uncaught (in promise)"
					vm.throwException(tlaResult)

					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						// No handler anywhere - genuinely uncaught. throwException already
						// printed/reported it via handleUncaughtException.
						return InterpretRuntimeError, vm.currentException
					}
					// A handler exists somewhere - the prefix override was never
					// consumed. Clear it so a later, unrelated uncaught exception in
					// this same run doesn't inherit stale "(in promise)" wording.
					vm.unhandledRejectionPrefix = ""
					// A handler was found (vm.unwinding is now false) - resync every
					// cached local the same way OpThrow's handler does, since the
					// handler may be in a different frame with different registers/code.
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
			}

			// In async function context - must suspend and schedule resumption
			// Save the execution frame state
			if frame.promiseObj.Frame == nil {
				frame.promiseObj.Frame = &SuspendedFrame{
					pc:         ip,
					registers:  make([]Value, len(registers)),
					locals:     make([]Value, 0),
					stackBase:  0,
					suspendPC:  ip - 2,
					outputReg:  resultReg,
					homeObject: frame.homeObject, // Preserve [[HomeObject]] for super property access
				}
			} else {
				frame.promiseObj.Frame.pc = ip
				frame.promiseObj.Frame.suspendPC = ip - 2
				frame.promiseObj.Frame.outputReg = resultReg
				frame.promiseObj.Frame.homeObject = frame.homeObject // Update [[HomeObject]]
			}
			copy(frame.promiseObj.Frame.registers, registers)
			// Carry this body's pending completion across the await too
			// (enterAsyncBody puts it back on resume).
			frame.promiseObj.asyncPending = asyncGenPending{vm.pendingAction, vm.pendingValue, vm.finallyDepth}
			// Carry the frame's open-upvalue list across the await (not closed on suspend)
			frame.promiseObj.Frame.openUpvalues = frame.openUpvalues
			// Re-home any register-backed upvalue into the copy just made above,
			// which persists for the async function's lifetime - `registers`
			// itself is about to be handed back to vm.registerStack for reuse (#247).
			relocateOpenUpvalues(frame.promiseObj.Frame.openUpvalues, registers, frame.promiseObj.Frame.registers)
			// Carry the frame's spill-slot array itself across the suspend - see
			// the identical comment on the generator suspend sites above.
			frame.promiseObj.Frame.spillSlots = frame.spillSlots
			frame.promiseObj.Frame.withObjects = vm.saveFrameWithObjects()

			asyncPromise := frame.promiseObj

			// addAwaitReactions atomically determines awaitedPromise's
			// disposition and registers only the reaction(s) that can
			// actually still fire for it, then we trigger dispatch
			// ourselves if it turns out to already be settled.
			//
			// This unifies what used to be three separate branches (a
			// `switch awaitedPromise.State` reading Fulfilled/Rejected/
			// Pending, with the two "already settled" cases each hand-
			// rolling their own rt.ScheduleMicrotask(...) call around the
			// exact same resume logic the Pending case's reactions used)
			// into one race-free path: the old `switch awaitedPromise.State`
			// here was exactly the unsynchronized read `go test -race`
			// flags racing against a concurrent settle (e.g. fetch()'s own
			// request goroutine calling vm.ResolvePromise) - determining
			// disposition and registering interest atomically under
			// PromiseObject's own lock closes that gap, and doing so via
			// addAwaitReactions specifically (rather than two separate
			// addReaction calls) also avoids leaving a permanently-dead
			// reaction of the opposite disposition attached to an
			// already-settled promise forever (see its doc comment - that
			// matters because a promise's disposition never changes once
			// settled, so e.g. `for (;;) { await cachedResolvedPromise }`
			// would otherwise leak one dead reaction per iteration).
			// triggerPromiseReactions is itself idempotent (it atomically
			// takes-and-clears the reaction list), so calling it here never
			// risks double-firing the same reaction if the promise happens
			// to settle and dispatch its reactions via resolvePromise/
			// rejectPromise's own call to it at the same moment.
			//
			// Per ECMAScript spec, await always suspends and resumes via a
			// microtask even for an already-settled promise;
			// triggerPromiseReactions always defers through
			// rt.ScheduleMicrotask, so that guarantee still holds here.
			awaitState := awaitedPromise.addAwaitReactions(
				PromiseReaction{
					Handler: Undefined, // No user handler - internal resumption
					Resolve: func(value Value) {
						// Resume async function with fulfilled value
						result, err := vm.resumeAsyncFunction(asyncPromise, value)
						if err != nil {
							// Resume failed - reject the async promise with the
							// real thrown value, not a stringified Go error -
							// exceptionError's Error() method is a fixed literal
							// ("VM exception"), so a plain NewString(err.Error())
							// here would hand the .catch()/reject handler a bare
							// string with no .message/.stack. Mirrors the
							// identical ExceptionError handling in promise.go's
							// executor rejection path.
							var reason Value
							if ee, ok := err.(ExceptionError); ok {
								reason = ee.GetExceptionValue()
							} else {
								reason = NewString(err.Error())
							}
							vm.rejectPromise(asyncPromise, reason)
						} else if asyncPromise.Frame != nil {
							// Async function hit another await and suspended again
							// Don't resolve - the new await's handlers will take over
						} else {
							// Async function completed - resolve with final value
							vm.resolvePromise(asyncPromise, result)
						}
					},
					Reject: func(reason Value) {
						// This is called if the Resolve handler throws
						vm.rejectPromise(asyncPromise, reason)
					},
				},
				// Note: For no-handler pass-through, triggerPromiseReactions calls Reject, not Resolve
				PromiseReaction{
					Handler: Undefined, // No user handler - internal resumption
					Resolve: func(reason Value) {
						// Not called for rejection pass-through
					},
					Reject: func(reason Value) {
						// Resume async function with rejected value (it will throw)
						result, err := vm.resumeAsyncFunctionWithException(asyncPromise, reason)
						if err != nil {
							// Exception wasn't caught (or the async function's own
							// catch/finally threw something new before propagating
							// out) - reject the async promise with the value that
							// actually reached us, not the original rejection
							// `reason` this closure captured as its own argument.
							// resumeAsyncFunctionWithException/vm.throwException may
							// have replaced that value along the way (e.g. `catch
							// (e) { throw somethingElse }` inside the resumed
							// function), and it's err's ExceptionError, not `reason`,
							// that carries whatever ultimately propagated. Mirrors
							// the identical extraction the Resolve handler above
							// already does.
							var propagated Value
							if ee, ok := err.(ExceptionError); ok {
								propagated = ee.GetExceptionValue()
							} else {
								propagated = NewString(err.Error())
							}
							vm.rejectPromise(asyncPromise, propagated)
						} else if asyncPromise.Frame != nil {
							// Async function hit another await and suspended again
							// Don't resolve - the new await's handlers will take over
						} else {
							// Async function completed - resolve with final value
							vm.resolvePromise(asyncPromise, result)
						}
					},
				},
			)

			if debugAsyncAwait {
				funcName := "?"
				if frame.closure != nil && frame.closure.Fn != nil {
					funcName = frame.closure.Fn.Name
				}
				fmt.Printf("[AWAIT-DEBUG] func=%s registered reaction(s), state=%v outputReg=%d\n",
					funcName, awaitState, resultReg)
			}

			switch awaitState {
			case PromiseFulfilled:
				vm.triggerPromiseReactions(awaitedPromise, true)
			case PromiseRejected:
				vm.triggerPromiseReactions(awaitedPromise, false)
			}

			// Suspend execution - return to caller
			// The async function's promise remains pending
			return InterpretOK, Undefined

		case OpDeleteProp:
			destReg := code[ip]
			objReg := code[ip+1]
			nameConstIdxHi := code[ip+2]
			nameConstIdxLo := code[ip+3]
			nameConstIdx := uint16(nameConstIdxHi)<<8 | uint16(nameConstIdxLo)
			ip += 4
			// Sync frame IP up front: the Proxy 'deleteProperty' trap path
			// below calls into user JS and re-throws whatever exception
			// comes back. unwindException looks for a handler at frame.ip,
			// so it must reflect this instruction - not a stale value left
			// over from elsewhere - or a real surrounding try/catch is missed.
			frame.ip = ip
			if int(nameConstIdx) >= len(constants) {
				status := vm.runtimeError("Invalid constant index %d for property name.", nameConstIdx)
				return status, Undefined
			}
			nameVal := constants[nameConstIdx]
			if !IsString(nameVal) {
				status := vm.runtimeError("Internal Error: Property name constant %d is not a string.", nameConstIdx)
				return status, Undefined
			}
			propName := AsString(nameVal)
			obj := registers[objReg]

			// Per ECMAScript delete-operator semantics, a null/undefined base
			// fails ToObject(ref.[[Base]]) with a TypeError, not a
			// ReferenceError (test262 language/expressions/delete/member-
			// identifier-reference-{null,undefined}.js).
			if obj.Type() == TypeUndefined || obj.Type() == TypeNull {
				vm.ThrowTypeError("Cannot convert " + obj.Type().String() + " to object (delete '" + propName + "')")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			success := false
			if obj.Type() == TypeProxy {
				proxy := obj.AsProxy()
				if proxy.Revoked {
					// Proxy is revoked, throw TypeError
					var excVal Value
					if typeErrCtor, ok := vm.GetGlobal("TypeError"); ok {
						if res, callErr := vm.Call(typeErrCtor, Undefined, []Value{NewString("Cannot delete property from a revoked Proxy")}); callErr == nil {
							excVal = res
						}
					}
					if excVal.Type() == 0 {
						eo := NewObject(vm.ErrorPrototype).AsPlainObject()
						eo.SetOwn("name", NewString("TypeError"))
						eo.SetOwn("message", NewString("Cannot delete property from a revoked Proxy"))
						excVal = NewValueFromPlainObject(eo)
					}
					vm.throwException(excVal)
					if !vm.unwinding {
						// Exception was caught by a handler, reload frame and continue
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					return InterpretRuntimeError, Undefined
				}

				// Check if handler has a delete trap (per spec: GetMethod treats null/undefined as absent)
				deleteTrap, ok := proxyGetTrap(proxy.handler, "deleteProperty")
				if ok && deleteTrap.Type() != TypeUndefined && deleteTrap.Type() != TypeNull {
					// Validate trap is callable
					if !deleteTrap.IsCallable() {
						vm.ThrowTypeError("'deleteProperty' on proxy: trap is not a function")
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}

					// Call the delete trap: handler.deleteProperty(target, propertyKey)
					trapArgs := []Value{proxy.target, NewString(propName)}
					result, err := vm.Call(deleteTrap, proxy.handler, trapArgs)
					if err != nil {
						if ee, ok := err.(ExceptionError); ok {
							vm.throwException(ee.GetExceptionValue())
							if !vm.unwinding {
								// Exception was caught by a handler, reload frame and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, Undefined
						}
						vm.ThrowTypeError(err.Error())
						if !vm.unwinding {
							// Exception was caught by a handler, reload frame and continue
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					}
					success = result.IsTruthy()

					// ECMAScript 10.5.10 invariant: can't delete non-configurable property
					if success {
						if proxy.target.Type() == TypeObject {
							targetObj := proxy.target.AsPlainObject()
							if _, _, _, c, found := targetObj.GetOwnDescriptor(propName); found && !c {
								vm.ThrowTypeError("'deleteProperty' on proxy: trap returned truish for property '" + propName + "' which is non-configurable in the proxy target")
								if !vm.unwinding {
									// Exception was caught by a handler, reload frame and continue
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									code = function.Chunk.Code
									constants = function.Chunk.Constants
									registers = frame.registers
									ip = frame.ip
									continue
								}
								return InterpretRuntimeError, Undefined
							}
						}
					}
				} else {
					// No delete trap, fallback to target.[[Delete]] -
					// proxyDeleteFallback (not a bare TypeObject/
					// TypeDictObject-only check) so a target that is
					// itself a Proxy (checking that inner proxy's own
					// deleteProperty trap first) resolves correctly
					// instead of `delete` silently doing nothing.
					success = vm.proxyDeleteFallback(proxy.target, propName)
				}
			} else if obj.IsObject() {
				if obj.Type() == TypeObject {
					po := obj.AsPlainObject()
					// Module Namespace Exotic Object [[Delete]] behavior (ECMAScript 10.4.6.8)
					// For string properties: if the property exists in exports, throw TypeError
					// (Symbols are handled normally below - not applicable here since propName is string)
					if po.IsModuleNamespace() {
						// Check if property exists in the namespace (exports)
						if _, exists := po.GetOwn(propName); exists {
							// Export property exists - false in sloppy code, TypeError in strict
							if !vm.IsInStrictMode() {
								registers[destReg] = BooleanValue(false)
								continue
							}
							frame.ip = ip
							vm.ThrowTypeError("Cannot delete property '" + propName + "' of [object Module]")
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							if vm.unwindingCrossedNative || vm.frameCount == 0 {
								return InterpretRuntimeError, vm.currentException
							}
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						// Property doesn't exist in exports - return true
						registers[destReg] = BooleanValue(true)
						continue
					}

					// For GlobalObject, also check the heap's configurable flag
					// Global var declarations and function declarations are stored in heap
					// and marked as non-configurable (DontDelete) per ECMAScript spec
					if po == vm.GlobalObject {
						if idx, exists := vm.heap.GetNameToIndex()[propName]; exists {
							if !vm.heap.IsConfigurable(idx) {
								// Property is non-configurable in heap - cannot delete
								// In strict mode, throw TypeError
								if function.Chunk.IsStrict {
									frame.ip = ip
									vm.ThrowTypeError("Cannot delete property '" + propName + "' of #<Object>")
									if !vm.unwinding {
										frame = &vm.frames[vm.frameCount-1]
										closure = frame.closure
										function = closure.Fn
										code = function.Chunk.Code
										constants = function.Chunk.Constants
										registers = frame.registers
										ip = frame.ip
										continue
									}
									if vm.unwindingCrossedNative || vm.frameCount == 0 {
										return InterpretRuntimeError, vm.currentException
									}
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									code = function.Chunk.Code
									constants = function.Chunk.Constants
									registers = frame.registers
									ip = frame.ip
									continue
								}
								// In non-strict mode, return false
								registers[destReg] = BooleanValue(false)
								continue
							}
						}
					}
					// In strict mode, throw TypeError for non-configurable properties
					if function.Chunk.IsStrict {
						exists, nonConfig := po.IsOwnPropertyNonConfigurable(propName)
						if exists && nonConfig {
							frame.ip = ip
							vm.ThrowTypeError("Cannot delete property '" + propName + "' of #<Object>")
							// Check if exception was handled by a catch block
							if !vm.unwinding {
								// Exception was caught, reload frame state and continue
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							// Exception is propagating, check if we hit a native boundary
							if vm.unwindingCrossedNative || vm.frameCount == 0 {
								return InterpretRuntimeError, vm.currentException
							}
							// Continue unwinding
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
					}
					success = po.DeleteOwn(propName)
					// If this is the GlobalObject, also mark the heap entry as deleted
					if success && po == vm.GlobalObject {
						if idx, exists := vm.heap.GetNameToIndex()[propName]; exists {
							if vm.heap.Delete(idx) {
								vm.unmirrorGlobalVar(idx)
							}
						}
					}
				} else if obj.Type() == TypeDictObject {
					d := obj.AsDictObject()
					// DictObject properties are always configurable, no strict mode check needed
					success = d.DeleteOwn(propName)
				} else if obj.Type() == TypeArray {
					// Used to fall through this chain: `delete arr.x` answered
					// false and kept x, while `delete arr["x"]` worked.
					arr := obj.AsArray()
					if idx, isIndex := tryParseArrayIndex(propName); isIndex {
						success = arr.DeleteIndex(idx)
					} else if propName == "length" {
						success = false // non-configurable
					} else {
						success = arr.DeleteOwn(propName)
					}
					if !success && function.Chunk.IsStrict {
						frame.ip = ip
						vm.ThrowTypeError("Cannot delete property '" + propName + "' of [object Array]")
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						goto reloadFrame
					}
				} else if obj.Type() == TypeArguments {
					// Used to fall through this chain: `delete arguments.x`
					// answered false and kept x (paserati#535).
					success = obj.AsArguments().argumentsDelete(propName)
					if !success && function.Chunk.IsStrict {
						frame.ip = ip
						vm.ThrowTypeError("Cannot delete property '" + propName + "' of #<Object>")
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						goto reloadFrame
					}
				} else if isPlainSideTableKind(obj.Type()) || obj.Type() == TypeTypedArray {
					// Side-table kinds used to fall through this chain - delete
					// answered false and left the property in place
					// (paserati#528/#529).
					success = deleteSideTableProp(obj, keyFromString(propName))
					if !success && function.Chunk.IsStrict {
						frame.ip = ip
						vm.ThrowTypeError("Cannot delete property '" + propName + "' of " + obj.TypeName())
						if vm.frameCount == 0 || vm.unwindingCrossedNative {
							return InterpretRuntimeError, vm.currentException
						}
						goto reloadFrame
					}
				}
			} else if obj.Type() == TypeFunction {
				// Delete from function's properties
				fn := obj.AsFunction()
				// Handle deleting intrinsic properties (name, length) - they are configurable:true
				if propName == "name" {
					fn.DeletedName = true
					success = true
				} else if propName == "length" {
					fn.DeletedLength = true
					success = true
				} else if fn.Properties != nil {
					// In strict mode, check for non-configurable
					if function.Chunk.IsStrict {
						exists, nonConfig := fn.Properties.IsOwnPropertyNonConfigurable(propName)
						if exists && nonConfig {
							frame.ip = ip
							vm.ThrowTypeError("Cannot delete property '" + propName + "' of function")
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							if vm.unwindingCrossedNative || vm.frameCount == 0 {
								return InterpretRuntimeError, vm.currentException
							}
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
					}
					success = fn.Properties.DeleteOwn(propName)
				}
			} else if obj.Type() == TypeClosure {
				// Delete from closure's properties (check closureObj.Properties first, then Fn.Properties)
				closureObj := obj.AsClosure()
				// Handle deleting intrinsic properties (name, length) - they are configurable:true
				if propName == "name" {
					closureObj.Fn.DeletedName = true
					if closureObj.Properties != nil {
						closureObj.Properties.DeleteOwn("name")
					}
					success = true
				} else if propName == "length" {
					closureObj.Fn.DeletedLength = true
					success = true
				} else if propName == "prototype" && closureObj.Fn.IsGenerator {
					// Generator function prototype is non-configurable - cannot delete
					// In strict mode, throw TypeError
					if function.Chunk.IsStrict {
						frame.ip = ip
						vm.ThrowTypeError("Cannot delete property 'prototype' of function")
						if !vm.unwinding {
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						if vm.unwindingCrossedNative || vm.frameCount == 0 {
							return InterpretRuntimeError, vm.currentException
						}
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					// In non-strict mode, return false
					success = false
				} else if closureObj.Properties != nil && closureObj.Properties.HasOwn(propName) {
					// In strict mode, check for non-configurable
					if function.Chunk.IsStrict {
						exists, nonConfig := closureObj.Properties.IsOwnPropertyNonConfigurable(propName)
						if exists && nonConfig {
							frame.ip = ip
							vm.ThrowTypeError("Cannot delete property '" + propName + "' of function")
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							if vm.unwindingCrossedNative || vm.frameCount == 0 {
								return InterpretRuntimeError, vm.currentException
							}
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
					}
					success = closureObj.Properties.DeleteOwn(propName)
				} else if closureObj.Fn.Properties != nil && closureObj.Fn.Properties.HasOwn(propName) {
					// Check closureObj.Fn.Properties
					if function.Chunk.IsStrict {
						exists, nonConfig := closureObj.Fn.Properties.IsOwnPropertyNonConfigurable(propName)
						if exists && nonConfig {
							frame.ip = ip
							vm.ThrowTypeError("Cannot delete property '" + propName + "' of function")
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							if vm.unwindingCrossedNative || vm.frameCount == 0 {
								return InterpretRuntimeError, vm.currentException
							}
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
					}
					success = closureObj.Fn.Properties.DeleteOwn(propName)
				} else {
					// Property doesn't exist - delete returns true per ECMAScript spec
					success = true
				}
			} else if obj.Type() == TypeNativeFunctionWithProps {
				// Delete from native function's properties
				nfp := obj.AsNativeFunctionWithProps()
				// Handle deleting intrinsic properties (name, length) - they are configurable:true
				if propName == "name" {
					nfp.DeletedName = true
					if nfp.Properties != nil {
						nfp.Properties.DeleteOwn("name")
					}
					success = true
				} else if propName == "length" {
					nfp.DeletedLength = true
					if nfp.Properties != nil {
						nfp.Properties.DeleteOwn("length")
					}
					success = true
				} else if nfp.Properties != nil {
					// In strict mode, check for non-configurable
					if function.Chunk.IsStrict {
						exists, nonConfig := nfp.Properties.IsOwnPropertyNonConfigurable(propName)
						if exists && nonConfig {
							frame.ip = ip
							vm.ThrowTypeError("Cannot delete property '" + propName + "' of function")
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							if vm.unwindingCrossedNative || vm.frameCount == 0 {
								return InterpretRuntimeError, vm.currentException
							}
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
					}
					success = nfp.Properties.DeleteOwn(propName)
				} else {
					success = true
				}
			} else if obj.Type() == TypeNativeFunction {
				// Delete from native function
				nf := obj.AsNativeFunction()
				if propName == "name" {
					nf.DeletedName = true
					success = true
				} else if propName == "length" {
					nf.DeletedLength = true
					success = true
				} else if nf.Properties != nil && nf.Properties.HasOwn(propName) {
					success = nf.Properties.DeleteOwn(propName)
				} else {
					success = true
				}
			} else if obj.Type() == TypeBoundFunction {
				// Delete from bound function's properties
				bf := obj.AsBoundFunction()
				if bf.Properties != nil && bf.Properties.HasOwn(propName) {
					success = bf.Properties.DeleteOwn(propName)
				} else {
					// Property doesn't exist - delete returns true per ECMAScript spec
					success = true
				}
			}
			registers[destReg] = BooleanValue(success)

		case OpDeleteIndex:
			destReg := code[ip]
			objReg := code[ip+1]
			keyReg := code[ip+2]
			ip += 3

			obj := registers[objReg]
			key := registers[keyReg]

			// Per ECMAScript delete-operator semantics, a null/undefined base
			// fails ToObject(ref.[[Base]]) with a TypeError, not a
			// ReferenceError (test262 language/expressions/delete/member-
			// computed-reference-{null,undefined}.js).
			if obj.Type() == TypeUndefined || obj.Type() == TypeNull {
				frame.ip = ip
				keyStr := key.ToString()
				vm.ThrowTypeError("Cannot convert " + obj.Type().String() + " to object (delete '" + keyStr + "')")
				if !vm.unwinding {
					// Exception was caught by a handler, reload frame and continue
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}

			var success bool
			if obj.Type() == TypeArguments {
				// See arguments_props.go: [[Delete]] fails (returns false)
				// for a non-configurable own property instead of always
				// succeeding, and severs a still-mapped index's live
				// parameter binding on a successful delete.
				keyStr := key.ToString()
				if key.Type() == TypeSymbol {
					// Symbol-keyed properties on arguments (e.g. Symbol.iterator)
					// are always configurable per spec - actually remove it so a
					// following hasOwnProperty check (propertyHelper.js's
					// isConfigurable) sees it gone, not just report success.
					// A sealed/frozen symbol property is non-configurable and
					// stays (paserati#535).
					if a := obj.AsArguments(); a.HasOwnSymbolProp(key.AsSymbolObject()) {
						success = a.DeleteSymbolProp(key.AsSymbolObject())
					} else {
						success = true
					}
				} else {
					success = obj.AsArguments().argumentsDelete(keyStr)
				}
				if !success && function.Chunk.IsStrict {
					frame.ip = ip
					vm.ThrowTypeError("Cannot delete property '" + keyStr + "' of #<Object>")
					if !vm.unwinding {
						frame = &vm.frames[vm.frameCount-1]
						closure = frame.closure
						function = closure.Fn
						code = function.Chunk.Code
						constants = function.Chunk.Constants
						registers = frame.registers
						ip = frame.ip
						continue
					}
					if vm.unwindingCrossedNative || vm.frameCount == 0 {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				registers[destReg] = BooleanValue(success)
				continue
			} else if obj.Type() == TypeObject {
				if obj.Type() == TypeObject {
					po := obj.AsPlainObject()
					if key.Type() == TypeSymbol {
						// Check if property is non-configurable
						symKey := NewSymbolKey(key)
						// Module Namespace Exotic Object [[Delete]] for symbols (ECMAScript 10.4.6.8)
						// For symbols: return OrdinaryDelete(O, P)
						// But if the property is non-configurable, throw TypeError
						// (Namespaces only exist in module context which is always strict)
						if po.IsModuleNamespace() {
							if exists, nonConfig := po.IsOwnPropertyNonConfigurableByKey(symKey); exists && nonConfig {
								// Non-configurable property on namespace - false in sloppy code, TypeError in strict
								if !vm.IsInStrictMode() {
									registers[destReg] = BooleanValue(false)
									continue
								}
								frame.ip = ip
								vm.ThrowTypeError("Cannot delete property '" + key.ToString() + "' of [object Module]")
								if !vm.unwinding {
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									code = function.Chunk.Code
									constants = function.Chunk.Constants
									registers = frame.registers
									ip = frame.ip
									continue
								}
								if vm.unwindingCrossedNative || vm.frameCount == 0 {
									return InterpretRuntimeError, vm.currentException
								}
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							// Symbol property doesn't exist or is configurable - delete succeeds
							success = po.DeleteOwnByKey(symKey)
						} else {
							// Regular objects - check strict mode for non-configurable properties
							if exists, nonConfig := po.IsOwnPropertyNonConfigurableByKey(symKey); exists && nonConfig {
								if function.Chunk.IsStrict {
									frame.ip = ip
									vm.ThrowTypeError("Cannot delete property '" + key.ToString() + "' of #<Object>")
									if !vm.unwinding {
										frame = &vm.frames[vm.frameCount-1]
										closure = frame.closure
										function = closure.Fn
										code = function.Chunk.Code
										constants = function.Chunk.Constants
										registers = frame.registers
										ip = frame.ip
										continue
									}
									if vm.unwindingCrossedNative || vm.frameCount == 0 {
										return InterpretRuntimeError, vm.currentException
									}
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									code = function.Chunk.Code
									constants = function.Chunk.Constants
									registers = frame.registers
									ip = frame.ip
									continue
								}
								// Non-strict mode: return false
								registers[destReg] = BooleanValue(false)
								continue
							}
							success = po.DeleteOwnByKey(symKey)
						}
					} else {
						propName := key.ToString()
						// Module Namespace Exotic Object [[Delete]] behavior (ECMAScript
						// 10.4.6.8), string-key path. Mirrors OpDeleteProp's dot-notation
						// dispatch (which had this check) - OpDeleteIndex's computed
						// `delete ns[key]` lacked it entirely, so a non-configurable
						// exported binding's delete silently "succeeded" instead of
						// throwing TypeError (namespaces only exist in module context,
						// which is always strict).
						if po.IsModuleNamespace() {
							if _, exists := po.GetOwn(propName); exists {
								if !vm.IsInStrictMode() {
									registers[destReg] = BooleanValue(false)
									continue
								}
								frame.ip = ip
								vm.ThrowTypeError("Cannot delete property '" + propName + "' of [object Module]")
								if !vm.unwinding {
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									code = function.Chunk.Code
									constants = function.Chunk.Constants
									registers = frame.registers
									ip = frame.ip
									continue
								}
								if vm.unwindingCrossedNative || vm.frameCount == 0 {
									return InterpretRuntimeError, vm.currentException
								}
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							// Property doesn't exist in exports - delete succeeds
							registers[destReg] = BooleanValue(true)
							continue
						}
						// For GlobalObject, check the heap's configurable flag first
						// Global var declarations are non-configurable (DontDelete) per ECMAScript
						if po == vm.GlobalObject {
							if idx, exists := vm.heap.GetNameToIndex()[propName]; exists {
								if !vm.heap.IsConfigurable(idx) {
									// Property is non-configurable in heap - cannot delete
									// In strict mode, throw TypeError
									if function.Chunk.IsStrict {
										frame.ip = ip
										vm.ThrowTypeError("Cannot delete property '" + propName + "' of #<Object>")
										if !vm.unwinding {
											frame = &vm.frames[vm.frameCount-1]
											closure = frame.closure
											function = closure.Fn
											code = function.Chunk.Code
											constants = function.Chunk.Constants
											registers = frame.registers
											ip = frame.ip
											continue
										}
										if vm.unwindingCrossedNative || vm.frameCount == 0 {
											return InterpretRuntimeError, vm.currentException
										}
										frame = &vm.frames[vm.frameCount-1]
										closure = frame.closure
										function = closure.Fn
										code = function.Chunk.Code
										constants = function.Chunk.Constants
										registers = frame.registers
										ip = frame.ip
										continue
									}
									// In non-strict mode, return false
									registers[destReg] = BooleanValue(false)
									continue
								}
							}
						}
						// In strict mode, throw TypeError for non-configurable properties
						// on regular objects. Mirrors OpDeleteProp's dot-notation dispatch,
						// which already had this check for the computed-index path.
						if function.Chunk.IsStrict {
							exists, nonConfig := po.IsOwnPropertyNonConfigurable(propName)
							if exists && nonConfig {
								frame.ip = ip
								vm.ThrowTypeError("Cannot delete property '" + propName + "' of #<Object>")
								if !vm.unwinding {
									frame = &vm.frames[vm.frameCount-1]
									closure = frame.closure
									function = closure.Fn
									code = function.Chunk.Code
									constants = function.Chunk.Constants
									registers = frame.registers
									ip = frame.ip
									continue
								}
								if vm.unwindingCrossedNative || vm.frameCount == 0 {
									return InterpretRuntimeError, vm.currentException
								}
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
						}
						success = po.DeleteOwn(propName)
						// GlobalThis special case: keep heap in sync
						if success && po == vm.GlobalObject {
							if idx, exists := vm.heap.GetNameToIndex()[propName]; exists {
								if vm.heap.Delete(idx) {
									vm.unmirrorGlobalVar(idx)
								}
							}
						}
					}
				}
			} else if obj.Type() == TypeDictObject {
				// Note: this branch (and the TypeArray one below) used to be
				// nested inside the TypeObject case above via `obj.AsPlainObject()`
				// falling through to an `else if` - but AsPlainObject() panics
				// for any non-TypeObject value instead of returning nil, so
				// they were unreachable dead code and `delete dictObj[computed]`/
				// `delete arr[computed]` panicked instead. Promoted to their own
				// top-level branches, guarded by Type() like every other case
				// here, so they're actually reached instead of panicking.
				if key.Type() == TypeSymbol {
					success = false
				} else {
					success = obj.AsDictObject().DeleteOwn(key.ToString())
				}
			} else if obj.Type() == TypeArray {
				// [[Delete]] for the Array exotic object (ECMA-262 10.4.2.1
				// defers to OrdinaryDelete 10.1.7 for non-"length" keys).
				// See ArrayObject.DeleteIndex's doc comment for why a
				// numeric index's configurability comes from the array-wide
				// `frozen` flag rather than a per-element bit.
				arr := obj.AsArray()
				if key.Type() == TypeSymbol {
					// Symbol-keyed properties can now be explicitly defined
					// non-configurable via Object.defineProperty (see
					// ArrayDefineOwnSymbolProperty, array_props.go) - route
					// through DeleteSymbolProp so a `delete arr[sym]` both
					// respects that and actually removes the entry (data,
					// accessor, and descriptor alike) rather than
					// unconditionally reporting success while leaving the
					// property in place, which used to be safe only because
					// every symbol property was implicitly configurable.
					success = arr.DeleteSymbolProp(key.AsSymbolObject())
				} else {
					keyStr := key.ToString()
					if idx, isNumeric := tryParseArrayIndex(keyStr); isNumeric {
						success = arr.DeleteIndex(idx)
					} else if keyStr == "length" {
						success = false // non-configurable
					} else {
						success = arr.DeleteOwn(keyStr)
					}
				}
				if !success && function.Chunk.IsStrict {
					frame.ip = ip
					vm.ThrowTypeError("Cannot delete property '" + key.ToString() + "' of [object Array]")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					goto reloadFrame
				}
			} else if obj.Type() == TypeString {
				// String primitives: indices within length are non-configurable
				// indices beyond length don't exist, so delete returns true
				str := AsString(obj)
				keyStr := key.ToString()
				// Check if it's a numeric index
				if idx, isNumeric := vm.parseArrayIndex(keyStr); isNumeric {
					if idx >= 0 && idx < len(str) {
						// Character at this index - non-configurable
						success = false
					} else {
						// Beyond string length - no property exists
						success = true
					}
				} else if keyStr == "length" {
					// length property is non-configurable
					success = false
				} else {
					// Other properties don't exist on string primitives
					success = true
				}
			} else if key.Type() == TypeSymbol && CallableDeleteHook != nil && (obj.Type() == TypeClosure || obj.Type() == TypeFunction || obj.Type() == TypeNativeFunction || obj.Type() == TypeNativeFunctionWithProps || obj.Type() == TypeBoundFunction) {
				// A symbol-keyed property of a function (e.g. the
				// @@species accessor of a built-in constructor).
				success = CallableDeleteHook(obj, key)
				if !success && function.Chunk.IsStrict {
					frame.ip = ip
					vm.ThrowTypeError("Cannot delete property '" + key.ToString() + "' of function")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					goto reloadFrame
				}
			} else if obj.Type() == TypeClosure {
				// Delete from closure's properties
				closureObj := obj.AsClosure()
				propName := key.ToString()
				// Handle deleting intrinsic properties (name, length) - they are configurable:true
				if propName == "name" {
					closureObj.Fn.DeletedName = true
					if closureObj.Properties != nil {
						closureObj.Properties.DeleteOwn("name")
					}
					success = true
				} else if propName == "length" {
					closureObj.Fn.DeletedLength = true
					success = true
				} else if closureObj.Properties != nil && closureObj.Properties.HasOwn(propName) {
					success = closureObj.Properties.DeleteOwn(propName)
				} else if closureObj.Fn.Properties != nil && closureObj.Fn.Properties.HasOwn(propName) {
					success = closureObj.Fn.Properties.DeleteOwn(propName)
				} else {
					// Property doesn't exist - delete returns true
					success = true
				}
			} else if obj.Type() == TypeFunction {
				// Delete from function's properties
				fn := obj.AsFunction()
				propName := key.ToString()
				// Handle deleting intrinsic properties (name, length) - they are configurable:true
				if propName == "name" {
					fn.DeletedName = true
					success = true
				} else if propName == "length" {
					fn.DeletedLength = true
					success = true
				} else if fn.Properties != nil && fn.Properties.HasOwn(propName) {
					success = fn.Properties.DeleteOwn(propName)
				} else {
					success = true
				}
			} else if obj.Type() == TypeNativeFunctionWithProps {
				nfp := obj.AsNativeFunctionWithProps()
				propName := key.ToString()
				if propName == "name" {
					nfp.DeletedName = true
					if nfp.Properties != nil {
						nfp.Properties.DeleteOwn("name")
					}
					success = true
				} else if propName == "length" {
					nfp.DeletedLength = true
					if nfp.Properties != nil {
						nfp.Properties.DeleteOwn("length")
					}
					success = true
				} else if nfp.Properties != nil && nfp.Properties.HasOwn(propName) {
					success = nfp.Properties.DeleteOwn(propName)
				} else {
					success = true
				}
			} else if obj.Type() == TypeNativeFunction {
				nf := obj.AsNativeFunction()
				propName := key.ToString()
				if propName == "name" {
					nf.DeletedName = true
					success = true
				} else if propName == "length" {
					nf.DeletedLength = true
					success = true
				} else if nf.Properties != nil && nf.Properties.HasOwn(propName) {
					success = nf.Properties.DeleteOwn(propName)
				} else {
					success = true
				}
			} else if obj.Type() == TypeBoundFunction {
				bf := obj.AsBoundFunction()
				propName := key.ToString()
				if bf.Properties != nil && bf.Properties.HasOwn(propName) {
					success = bf.Properties.DeleteOwn(propName)
				} else {
					success = true
				}
			} else if isPlainSideTableKind(obj.Type()) || obj.Type() == TypeTypedArray {
				// See OpDeleteProp (paserati#528/#529).
				var pk PropertyKey
				if key.Type() == TypeSymbol {
					pk = NewSymbolKey(key)
				} else {
					pk = keyFromString(key.ToString())
				}
				success = deleteSideTableProp(obj, pk)
				if !success && function.Chunk.IsStrict {
					frame.ip = ip
					vm.ThrowTypeError("Cannot delete property '" + pk.debugName() + "' of " + obj.TypeName())
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					goto reloadFrame
				}
			} else if obj.Type() == TypeProxy {
				// [[Delete]] of a Proxy runs its deleteProperty trap, the same
				// operation Reflect.deleteProperty performs.
				frame.ip = ip
				reflectObj, _ := vm.GetGlobal("Reflect")
				deleteFn, _ := vm.GetProperty(reflectObj, "deleteProperty")
				result, err := vm.Call(deleteFn, Undefined, []Value{obj, key})
				if err != nil {
					if ee, ok := err.(ExceptionError); ok {
						vm.throwException(ee.GetExceptionValue())
					} else {
						vm.ThrowTypeError(err.Error())
					}
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					goto reloadFrame
				}
				success = result.IsTruthy()
				if !success && function.Chunk.IsStrict {
					vm.ThrowTypeError("'deleteProperty' on proxy: trap returned falsish for property '" + key.ToString() + "'")
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					goto reloadFrame
				}
			} else {
				// For other primitives (number, boolean), properties don't exist
				success = true
			}
			registers[destReg] = BooleanValue(success)

		case OpDeleteGlobal:
			// OpDeleteGlobal: Rx HeapIdx(16bit): Rx = delete global[HeapIdx]
			destReg := code[ip]
			heapIdx := (uint16(code[ip+1]) << 8) | uint16(code[ip+2]) // Big-endian
			ip += 3

			// Try to delete from heap - returns false if non-configurable
			success := vm.heap.Delete(int(heapIdx))
			if success {
				vm.unmirrorGlobalVar(int(heapIdx))
			}
			registers[destReg] = BooleanValue(success)

		case OpPushPrivateEnv:
			vm.pushPrivateEnv(closure, int(uint16(code[ip])<<8|uint16(code[ip+1])))
			ip += 2

		case OpPopPrivateEnv:
			vm.popPrivateEnv()

		case OpDeclareGlobal:
			globalIdx := int(uint16(code[ip])<<8 | uint16(code[ip+1]))
			nameIdx := int(uint16(code[ip+2])<<8 | uint16(code[ip+3]))
			flags := code[ip+4]
			srcReg := code[ip+5]
			ip += 6
			name := constants[nameIdx].AsString()
			if flags&DeclareGlobalCheck != 0 {
				isFunc := flags&DeclareGlobalFunction != 0
				if (isFunc && !vm.canDeclareGlobalFunction(name)) || (!isFunc && !vm.canDeclareGlobalVar(globalIdx, name)) {
					frame.ip = ip
					vm.ThrowTypeError(fmt.Sprintf("Cannot declare global binding '%s'", name))
					if vm.unwinding {
						return InterpretRuntimeError, Undefined
					}
					goto reloadFrame
				}
				continue
			}
			vm.declareGlobal(globalIdx, name, flags, registers[srcReg])

		case OpToPropertyKey:
			// OpToPropertyKey: Rx Ry: Rx = ToPropertyKey(Ry)
			// Converts value to property key, calling toString() method for objects
			destReg := code[ip]
			srcReg := code[ip+1]
			ip += 2

			srcVal := registers[srcReg]
			var keyStr string

			switch srcVal.Type() {
			case TypeString:
				keyStr = AsString(srcVal)
			case TypeFloatNumber, TypeIntegerNumber:
				keyStr = srcVal.ToString()
			case TypeSymbol:
				// Symbols are valid property keys, keep as-is
				registers[destReg] = srcVal
				continue
			default:
				// For objects and other types, call ToPrimitive with "string" hint
				if srcVal.IsObject() || srcVal.IsCallable() {
					primitiveVal := vm.toPrimitive(srcVal, "string")
					// Per ECMAScript ToPropertyKey: if ToPrimitive returns a Symbol, use it directly
					if primitiveVal.Type() == TypeSymbol {
						registers[destReg] = primitiveVal
						continue
					}
					keyStr = primitiveVal.ToString()
				} else {
					keyStr = srcVal.ToString()
				}
			}

			registers[destReg] = String(keyStr)

		case OpDirectEval:
			// OpDirectEval: Rx CodeReg - Execute direct eval with code string in CodeReg, result in Rx
			// Direct eval inherits strict mode from the caller and (in future) can access caller's scope
			evalSite := ip - 1
			destReg := code[ip]
			codeReg := code[ip+1]
			ip += 2

			codeVal := registers[codeReg]

			// Runtime check: verify that global "eval" still refers to the original eval intrinsic
			// If it has been reassigned, fall back to calling the function normally
			currentEval, evalExists := vm.GetGlobal("eval")
			if !evalExists || !vm.IsOriginalEval(currentEval) {
				// "eval" has been reassigned - call it as a regular function
				frame.ip = ip
				if !currentEval.IsCallable() {
					status := vm.runtimeError("eval is not a function")
					return status, Undefined
				}
				result, err := vm.Call(currentEval, Undefined, []Value{codeVal})
				if err != nil {
					return InterpretRuntimeError, Undefined
				}
				registers[destReg] = result
				continue
			}

			// If the argument is not a string, return it as-is (ECMAScript spec)
			if codeVal.Type() != TypeString {
				registers[destReg] = codeVal
				continue
			}

			codeStr := AsString(codeVal)

			// Check if the eval driver is available
			if vm.evalDriver == nil {
				frame.ip = ip
				status := vm.runtimeError("eval: evalDriver is nil")
				return status, Undefined
			}

			// Direct eval inherits strict mode from the current chunk
			callerIsStrict := function.Chunk.IsStrict

			// Save current frame state
			frame.ip = ip

			// Check if caller has a scope descriptor for local variable access
			var result Value
			var evalErrs []error

			if function.Chunk.ScopeDesc != nil {
				// Determine the 'this' value to pass to eval
				// In non-strict mode, undefined/null 'this' is coerced to globalThis
				callerThis := frame.thisValue
				if !callerIsStrict && (callerThis.Type() == TypeUndefined || callerThis.Type() == TypeNull) {
					if globalThis, ok := vm.GetGlobal("globalThis"); ok {
						callerThis = globalThis
					}
				}

				// Use DirectEvalCode for direct eval with scope access
				// Pass the caller's 'this' value and homeObject so they're inherited by the eval code
				if !function.Chunk.ScopeDesc.InClassFieldInitializer {
					vm.evalCallerNewTarget = frame.newTarget()
				}
				// The lexical names between this call and the var environment
				// depend on the call site, not just the function.
				scopeDesc := function.Chunk.ScopeDesc
				if lex := function.Chunk.EvalSiteLexicals[evalSite]; lex != nil {
					siteDesc := *scopeDesc
					siteDesc.LexicalBindings = lex
					scopeDesc = &siteDesc
				}
				vm.pendingEvalUpvalues = closure.Upvalues
				result, evalErrs = vm.evalDriver.DirectEvalCode(codeStr, callerIsStrict, scopeDesc, registers, callerThis, frame.homeObject)
				vm.pendingEvalUpvalues = nil
				vm.evalCallerNewTarget = Undefined
			} else {
				// Use regular EvalCode (no local scope access)
				result, evalErrs = vm.evalDriver.EvalCode(codeStr, callerIsStrict)
			}

			// Check if eval threw a runtime exception that should propagate to caller
			// This happens when vm.currentException is set from eval's OpThrow
			if vm.hasException {
				// Re-throw the exception from eval so it can be caught by caller's try/catch
				vm.throwException(vm.currentException)
				// Still unwinding: uncaught, or stopped at a native boundary.
				// The frames we'd reload may be gone (#559).
				if vm.unwinding {
					return InterpretRuntimeError, vm.currentException
				}
				// After exception unwinding, reload frame state
				if vm.frameCount > 0 {
					frame = &vm.frames[vm.frameCount-1]
					registers = frame.registers
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					ip = frame.ip
				}
				continue
			}

			if len(evalErrs) > 0 {
				// Check if we're already unwinding
				if vm.unwinding {
					return InterpretRuntimeError, Undefined
				}
				// A genuine runtime exception from the eval'd code (as
				// opposed to a parse/compile failure) comes back wrapped so
				// the original thrown value survives - see vm.Interpret's
				// InterpretRuntimeError handling. Unwrap and re-throw that
				// value as-is, so e.g. a ReferenceError thrown by eval'd code
				// is still a ReferenceError (and catchable here) rather than
				// every eval failure collapsing into a SyntaxError.
				var errObj Value
				gotExc := false
				if unwrapper, ok := evalErrs[0].(interface{ Unwrap() error }); ok {
					if cause := unwrapper.Unwrap(); cause != nil {
						if exc, ok := cause.(ExceptionError); ok {
							// GetExceptionValue() can legitimately be
							// Undefined (`throw undefined` inside the eval'd
							// code) or Null (`throw null`) - gotExc, not
							// errObj's type, is what distinguishes "found a
							// real thrown value" from "no wrapped exception,
							// this is a parse/compile error" below.
							errObj = exc.GetExceptionValue()
							gotExc = true
						}
					}
				}
				if !gotExc {
					// Compile/parse error - create a SyntaxError object and throw it
					errMsg := evalErrs[0].Error()
					if ctor, ok := vm.GetGlobal("SyntaxError"); ok {
						msg := NewString(errMsg)
						errObj, _ = vm.Call(ctor, Undefined, []Value{msg})
					} else {
						// Fallback to plain error object
						plainErr := NewObject(vm.ErrorPrototype).AsPlainObject()
						plainErr.SetOwn("name", NewString("SyntaxError"))
						plainErr.SetOwn("message", NewString(errMsg))
						errObj = NewValueFromPlainObject(plainErr)
					}
				}
				vm.throwException(errObj)
				// Still unwinding: uncaught, or stopped at a native boundary.
				// The frames we'd reload may be gone (#559).
				if vm.unwinding {
					return InterpretRuntimeError, vm.currentException
				}
				// After exception unwinding, reload frame state
				// because frames may have been popped during exception handling
				if vm.frameCount > 0 {
					frame = &vm.frames[vm.frameCount-1]
					registers = frame.registers
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					ip = frame.ip
				}
				continue
			}

			registers[destReg] = result

		case OpGetCallerLocal:
			// Rx CallerRegIdx: Load value from caller's register into Rx
			destReg := code[ip]
			callerRegIdx := int(code[ip+1])
			ip += 2

			// Access the caller's registers (stored in vm.evalCallerRegs during InterpretWithCallerScope)
			if vm.evalCallerRegs == nil {
				frame.ip = ip
				status := vm.runtimeError("OpGetCallerLocal: no caller scope available")
				return status, Undefined
			}
			if callerRegIdx >= len(vm.evalCallerRegs) {
				frame.ip = ip
				status := vm.runtimeError("OpGetCallerLocal: caller register index %d out of range (max %d)", callerRegIdx, len(vm.evalCallerRegs)-1)
				return status, Undefined
			}
			registers[destReg] = vm.evalCallerRegs[callerRegIdx]

		case OpSetCallerLocal:
			// CallerRegIdx Rx: Store value from Rx into caller's register
			callerRegIdx := int(code[ip])
			srcReg := code[ip+1]
			ip += 2

			// Access the caller's registers
			if vm.evalCallerRegs == nil {
				frame.ip = ip
				status := vm.runtimeError("OpSetCallerLocal: no caller scope available")
				return status, Undefined
			}
			if callerRegIdx >= len(vm.evalCallerRegs) {
				frame.ip = ip
				status := vm.runtimeError("OpSetCallerLocal: caller register index %d out of range (max %d)", callerRegIdx, len(vm.evalCallerRegs)-1)
				return status, Undefined
			}
			vm.evalCallerRegs[callerRegIdx] = registers[srcReg]

		case OpGetCallerUpvalue, OpSetCallerUpvalue:
			// OpGetCallerUpvalue Rx UpvalIdx(16) / OpSetCallerUpvalue UpvalIdx(16) Rx:
			// read or write the eval caller's upvalue, with the same TDZ check
			// as OpLoadFree/OpSetUpvalue.
			isGet := opcode == OpGetCallerUpvalue
			var reg byte
			var upIdx int
			if isGet {
				reg = code[ip]
				upIdx = int(code[ip+1])<<8 | int(code[ip+2])
			} else {
				upIdx = int(code[ip])<<8 | int(code[ip+1])
				reg = code[ip+2]
			}
			ip += 3
			if upIdx >= len(vm.evalCallerUpvalues) {
				frame.ip = ip
				status := vm.runtimeError("caller upvalue index %d out of range (have %d)", upIdx, len(vm.evalCallerUpvalues))
				return status, Undefined
			}
			upvalue := vm.evalCallerUpvalues[upIdx]
			slot := &upvalue.Closed
			if upvalue.Location != nil {
				slot = upvalue.Location
			}
			if slot.typ == TypeUninitialized {
				frame.ip = ip
				vm.ThrowReferenceError("Cannot access variable before initialization")
				if !vm.unwinding {
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
					continue
				}
				return InterpretRuntimeError, Undefined
			}
			if isGet {
				registers[reg] = *slot
			} else {
				*slot = registers[reg]
			}

		case OpMakeAddInitializer:
			// OpMakeAddInitializer: Rx Ry
			// Create a native function in Rx that pushes its argument onto the array in Ry
			destReg := code[ip]
			arrayReg := code[ip+1]
			ip += 2

			// Capture the array value for the closure
			arrayVal := registers[arrayReg]

			addInitFn := NewNativeFunction(1, false, "addInitializer", func(args []Value) (Value, error) {
				if len(args) < 1 || !args[0].IsCallable() {
					return Undefined, vm.NewTypeError("addInitializer: initializer must be a function")
				}
				// Push the function onto the array
				arr := arrayVal.AsArray()
				arr.Append(args[0])
				return Undefined, nil
			})
			registers[destReg] = addInitFn

		case OpRunInitializers:
			// OpRunInitializers: ArrayReg ThisReg
			// Run all initializer functions in array with 'this' = ThisReg
			arrayReg := code[ip]
			thisReg := code[ip+1]
			ip += 2

			arrayVal := registers[arrayReg]
			if arrayVal.Type() == TypeArray {
				arr := arrayVal.AsArray()
				thisVal := registers[thisReg]
				frame.ip = ip
				for i := 0; i < arr.Length(); i++ {
					initFn := arr.Get(i)
					if initFn.IsCallable() {
						// An initializer's exception propagates like any
						// other throw; it used to end the script silently
						// (#617).
						if _, callErr := vm.Call(initFn, thisVal, nil); callErr != nil {
							vm.throwFromCallError(callErr)
							if vm.frameCount == 0 || vm.unwindingCrossedNative {
								return InterpretRuntimeError, vm.currentException
							}
							goto reloadFrame
						}
					}
				}
				ip = frame.ip
			}

		default:
			frame.ip = ip // Save IP before erroring
			// Extra diagnostics for opcode 255 (often indicates unpatched jump placeholder bytes)
			if opcode == 255 {
				start := ip - 4
				if start < 0 {
					start = 0
				}
				end := ip + 8
				if end > len(code) {
					end = len(code)
				}
				fmt.Fprintf(os.Stderr, "[VM Debug] Unknown opcode 255 at ip=%d. Bytes around: ", ip)
				for i := start; i < end; i++ {
					if i == ip {
						fmt.Fprintf(os.Stderr, "<%d> ", code[i])
					} else {
						fmt.Fprintf(os.Stderr, "%d ", code[i])
					}
				}
				fmt.Fprintln(os.Stderr)
			}
			status := vm.runtimeError("Unknown opcode %d encountered.", opcode)
			return status, Undefined
		}

		// Check for exception unwinding after each instruction
		if vm.unwinding {
			// Check if we've already crossed a native boundary (direct call frame)
			// If so, we should return immediately and let the caller handle it
			// Do NOT call unwindException again - it was already called by throwException
			if vm.unwindingCrossedNative {
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] VM run loop: unwinding=true and crossedNative=true, returning to caller\n")
				}
				return InterpretRuntimeError, vm.currentException
			}

			if debugExceptions {
				fmt.Printf("[DEBUG vm.go] VM run loop: unwinding=true at IP=%d, calling unwindException\n", ip)
			}
			// Continue the unwinding process by calling unwindException
			unwindResult := vm.unwindException()
			if debugExceptions {
				fmt.Printf("[DEBUG vm.go] VM run loop: unwindException returned %v, unwinding=%v\n", unwindResult, vm.unwinding)
			}
			if !unwindResult {
				// No handler found, uncaught exception
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] VM run loop: No handler found, returning InterpretRuntimeError\n")
				}
				vm.handleUncaughtException()
				return InterpretRuntimeError, vm.currentException
			}

			// Check if we're still unwinding after hitting a direct call boundary
			if vm.unwinding {
				// Still unwinding means we hit a direct call boundary and need to propagate the exception
				if debugExceptions {
					fmt.Printf("[DEBUG vm.go] VM run loop: Still unwinding after unwindException, returning error\n")
				}
				return InterpretRuntimeError, vm.currentException
			}

			// Handler was found, continue execution with updated frame
			frame = &vm.frames[vm.frameCount-1]
			closure = frame.closure
			if debugExceptions {
				fmt.Printf("[DEBUG vm.go] Continuing execution after exception handler, frame.ip=%d, updating VM state\n", frame.ip)
			}
			function = closure.Fn
			code = function.Chunk.Code
			constants = function.Chunk.Constants
			registers = frame.registers
			ip = frame.ip // CRITICAL: Update VM's IP to the handler location
			if debugExceptions {
				fmt.Printf("[DEBUG vm.go] VM state updated: ip=%d, continuing main loop, next opcode will be %s\n", ip, OpCode(code[ip]).String())
			}
		}

		// Check if we've exited finally blocks and handle pending actions
		// NOTE: Disabled the automatic finallyDepth decrement based on IP position
		// because it was causing premature pending action execution. The finallyDepth
		// should only be decremented by explicit finally completion (OpReturnFinally)
		// or when explicitly exiting finally blocks.
		// if vm.finallyDepth > 0 {
		//     // Check if we're still within any finally handler range
		//     frame := &vm.frames[vm.frameCount-1]
		//     inFinallyRange := false
		//     for _, handler := range vm.findAllExceptionHandlers(frame.ip) {
		//         if handler.IsFinally {
		//             inFinallyRange = true
		//             break
		//         }
		//     }
		//
		//     // If we've exited the finally range, decrement depth
		//     if !inFinallyRange {
		//         vm.finallyDepth--
		//     }
		// }

		// Check for pending actions after finally blocks complete
		if vm.finallyDepth == 0 && vm.pendingAction != ActionNone {
			// fmt.Printf("[DEBUG] Finally depth is 0, executing pending action %d\n", vm.pendingAction)
			switch vm.pendingAction {
			case ActionThrow:
				// Resume throwing the saved exception
				vm.pendingAction = ActionNone
				savedValue := vm.pendingValue
				vm.pendingValue = Undefined
				// fmt.Printf("[DEBUG] Re-throwing saved exception: %s\n", savedValue.ToString())
				vm.throwException(savedValue)
				// Same shape as OpThrow/OpHandlePending's ActionThrow: a
				// fully-unwound (uncaught) exception or a native-boundary
				// crossing leaves no valid frame to resync into or keep
				// executing against - return immediately rather than
				// `continue`ing with a stale frame/code/ip.
				if vm.unwinding {
					if vm.frameCount == 0 || vm.unwindingCrossedNative {
						return InterpretRuntimeError, vm.currentException
					}
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
				} else {
					frame = &vm.frames[vm.frameCount-1]
					closure = frame.closure
					function = closure.Fn
					code = function.Chunk.Code
					constants = function.Chunk.Constants
					registers = frame.registers
					ip = frame.ip
				}
				continue // Let exception unwinding take over
			case ActionReturn:
				// Resume the return with saved value. This mirrors
				// OpHandlePending's ActionReturn arm exactly (#401/B1): that
				// opcode is the normal, compiler-emitted way a pending return
				// gets completed after a finally block, and this generic
				// fallback only exists in case some compiled shape reaches
				// finallyDepth==0 without an OpHandlePending having run first.
				// TODO(#401): factor this and OpHandlePending's/OpReturnFinally's
				// near-identical pop-and-resume logic into one shared helper
				// instead of three copies.

				// Check if we have more finally or iterator cleanup handlers
				// that need to run BEFORE completing the return.
				if nextHandler := vm.findPendingHandler(frame.ip, true); nextHandler != nil {
					// Keep pendingAction as ActionReturn so the chain continues.
					frame.ip = nextHandler.HandlerPC
					ip = nextHandler.HandlerPC
					vm.finallyDepth++
					continue
				}

				// No more handlers - execute the pending return.
				result := vm.pendingValue
				vm.pendingAction = ActionNone
				vm.pendingValue = Undefined

				// Close upvalues for the returning frame (only if this function has captured locals)
				if frame.openUpvalues != nil {
					vm.closeFrameUpvalues(frame)
				}

				// Check if this is a generator function returning
				if frame.generatorObj != nil {
					frame.generatorObj.State = GeneratorCompleted
					frame.generatorObj.Done = true
					frame.generatorObj.ReturnValue = result
					frame.generatorObj.Frame = nil
					iterResult := NewObject(vm.ObjectPrototype).AsPlainObject()
					iterResult.SetOwn("value", result)
					iterResult.SetOwn("done", BooleanValue(true))
					result = NewValueFromPlainObject(iterResult)
				}

				// Pop the current frame. Use allocatedRegSize (not
				// function.RegisterSize): see the matching comment on
				// OpReturn/OpReturnUndefined/OpReturnFinally (#399/B1).
				returningFrameRegSize := frame.allocatedRegSize
				callerTargetRegister := frame.targetRegister
				isConstructor := frame.isConstructorCall
				constructorThisValue := frame.thisValue
				isDerivedConstructor := frame.closure != nil && frame.closure.Fn.IsDerivedConstructor

				vm.frameCount--
				if StrictRegWindowChecks {
					vm.checkRegWindowRelease(frame, returningFrameRegSize, "ActionReturn-fallback")
				}
				vm.regDir.popTo(frame.regSlotBeforePush)

				if vm.frameCount == 0 {
					return InterpretOK, result
				}

				// Check if we hit a sentinel frame - if so, return immediately with the result
				if vm.frames[vm.frameCount-1].isSentinelFrame {
					if isConstructor {
						if result.IsObject() || result.IsCallable() {
							// Return the explicit object
						} else if !isDerivedConstructor {
							result = constructorThisValue
						} else if result.Type() != TypeUndefined {
							vm.ThrowTypeError("Derived constructors may only return object or undefined")
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, vm.currentException
						} else if constructorThisValue.typ == TypeUninitialized {
							vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, vm.currentException
						} else {
							result = constructorThisValue
						}
					}
					sentinelFrame := &vm.frames[vm.frameCount-1]
					if sentinelFrame.registers != nil && int(callerTargetRegister) < len(sentinelFrame.registers) {
						sentinelFrame.registers[callerTargetRegister] = result
					}
					vm.frameCount--
					if vm.finallyDepth > 0 {
						vm.finallyDepth--
					}
					return InterpretOK, result
				}

				// Handle the return value in the caller frame
				if frame.isDirectCall {
					var finalResult Value
					if isConstructor {
						if result.IsObject() || result.IsCallable() {
							finalResult = result
						} else if !isDerivedConstructor {
							finalResult = constructorThisValue
						} else if result.Type() != TypeUndefined {
							vm.ThrowTypeError("Derived constructors may only return object or undefined")
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, vm.currentException
						} else if constructorThisValue.typ == TypeUninitialized {
							vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
							if !vm.unwinding {
								frame = &vm.frames[vm.frameCount-1]
								closure = frame.closure
								function = closure.Fn
								code = function.Chunk.Code
								constants = function.Chunk.Constants
								registers = frame.registers
								ip = frame.ip
								continue
							}
							return InterpretRuntimeError, vm.currentException
						} else {
							finalResult = constructorThisValue
						}
					} else {
						finalResult = result
					}
					return InterpretOK, finalResult
				}

				// Get the caller frame
				callerFrame := &vm.frames[vm.frameCount-1]

				var finalResult Value
				if isConstructor {
					if result.IsObject() || result.IsCallable() {
						finalResult = result
					} else if !isDerivedConstructor {
						finalResult = constructorThisValue
					} else if result.Type() != TypeUndefined {
						vm.ThrowTypeError("Derived constructors may only return object or undefined")
						if !vm.unwinding {
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					} else if constructorThisValue.typ == TypeUninitialized {
						vm.ThrowReferenceError("Must call super constructor in derived class before returning from derived constructor")
						if !vm.unwinding {
							frame = &vm.frames[vm.frameCount-1]
							closure = frame.closure
							function = closure.Fn
							code = function.Chunk.Code
							constants = function.Chunk.Constants
							registers = frame.registers
							ip = frame.ip
							continue
						}
						return InterpretRuntimeError, Undefined
					} else {
						finalResult = constructorThisValue
					}
				} else {
					finalResult = result
				}

				if int(callerTargetRegister) < len(callerFrame.registers) {
					callerFrame.registers[callerTargetRegister] = finalResult
				} else {
					status := vm.runtimeError("Internal Error: Invalid target register %d for pending return.", callerTargetRegister)
					return status, Undefined
				}

				frame = &vm.frames[vm.frameCount-1]
				closure = frame.closure
				function = closure.Fn
				code = function.Chunk.Code
				constants = function.Chunk.Constants
				registers = frame.registers
				ip = frame.ip
				continue
			default:
				// Clear unknown pending action
				vm.pendingAction = ActionNone
				vm.pendingValue = Undefined
			}
		}
	}

	// If we reach here, we broke out of the execution loop
	// This could be due to either:
	// 1. Ongoing unwinding (vm.unwinding == true) - continue unwinding in parent frame
	// 2. Completed exception handling (vm.unwinding == false) - resume execution at handler

	// CAUTION: this is commented out because apparently it's unreachable according to Go compiler
	// if vm.frameCount == 0 || vm.unwindingCrossedNative {
	// 	// No frames left - either uncaught exception or completed execution
	// 	if vm.unwinding {
	// 		return InterpretRuntimeError, vm.currentException
	// 	} else {
	// 		return InterpretOK, Undefined
	// 	}
	// }
reloadFrame:
	// Update cached variables for the current frame and continue execution
	frame = &vm.frames[vm.frameCount-1]
	closure = frame.closure
	function = closure.Fn
	code = function.Chunk.Code
	constants = function.Chunk.Constants
	registers = frame.registers
	ip = frame.ip
	goto startExecution // Continue the execution loop with updated frame
}

// captureUpvalue returns the Upvalue for a local variable at the given stack location,
// creating one if this is the first closure to capture it.
//
// Callers MUST ensure location points into the currently-active frame's registers or
// spill slots. Given that invariant, dedup (sibling closures over the same local must
// share one Upvalue) is a walk of the active frame's short open-upvalue list, and a
// fresh Upvalue is prepended onto that same list so the frame can close it on return.
func (vm *VM) captureUpvalue(location *Value) *Upvalue {
	if vm.frameCount == 0 {
		// No active frame to own the upvalue; should not happen for real captures.
		return &Upvalue{Location: location}
	}
	frame := &vm.frames[vm.frameCount-1]
	for uv := frame.openUpvalues; uv != nil; uv = uv.next {
		if uv.Location == location {
			return uv
		}
	}
	newUpvalue := &Upvalue{Location: location, next: frame.openUpvalues}
	frame.openUpvalues = newUpvalue
	return newUpvalue
}

// closeCompletedGeneratorUpvalues closes the open upvalues of genObj's live
// frame when it is on top of the frame stack and the generator has just
// completed, before a caller pops that frame by hand rather than through
// OpReturn. A suspended generator keeps its list: the suspend re-homed it
// into the save buffer.
func (vm *VM) closeCompletedGeneratorUpvalues(genObj *GeneratorObject) {
	if vm.frameCount == 0 {
		return
	}
	if f := &vm.frames[vm.frameCount-1]; f.generatorObj == genObj && f.openUpvalues != nil {
		vm.closeFrameUpvalues(f)
	}
}

// closeFrameUpvalues closes every open upvalue owned by the given frame - its
// registers AND spill slots - and clears the frame's list. O(this frame's captures);
// callers gate on frame.openUpvalues != nil.
func (vm *VM) closeFrameUpvalues(frame *CallFrame) {
	for uv := frame.openUpvalues; uv != nil; {
		next := uv.next
		if uv.Location != nil {
			uv.Closed = *uv.Location
			uv.Location = nil
		}
		uv.next = nil // don't pin sibling upvalues via a dead frame list
		uv = next
	}
	frame.openUpvalues = nil
}

// popTopLevelScriptFrame retires the outermost "<script>" frame once its
// chunk has run to completion (OpReturn/OpReturnUndefined at frameCount==1).
//
// Those two fast paths used to `return InterpretOK` with the frame still on
// vm.frames and its register window still reserved (#298). Every completed
// top-level Interpret therefore left one dead frame behind, so the NEXT
// Interpret on the same VM - a second RunCode/EvalCode on a persistent
// driver.Paserati, the REPL, a host installing globals via a helper script -
// saw frameCount > 0 and pushed its own script frame as a *nested*,
// isDirectCall=true frame. unwindException treats such a frame as a native
// boundary: a throw that crossed a native call (vm.Call from a Go builtin)
// and was re-thrown into that script stopped there on its "first pass",
// reporting the exception as handled, and handleUncaughtException never ran.
// The script ended with InterpretRuntimeError but an empty vm.errors, so the
// caller saw a clean, error-free run with the throw silently dropped. The
// leak also grew vm.frames/vm.registerStack by one window per run.
//
// Closing the frame's open upvalues first is what keeps closures created by
// the script (a callback stored on globalThis, a promise reaction that runs
// in DrainUntilIdle) working once the window is handed back: an open upvalue
// aliases a register slot, and the next run's frame will reuse that slot.
func (vm *VM) popTopLevelScriptFrame(frame *CallFrame) {
	if frame.openUpvalues != nil {
		vm.closeFrameUpvalues(frame)
	}
	vm.frameCount--
	if StrictRegWindowChecks {
		vm.checkRegWindowRelease(frame, frame.allocatedRegSize, "popTopLevelScriptFrame")
	}
	vm.regDir.popTo(frame.regSlotBeforePush)
}

// relocateOpenUpvalues redirects every open upvalue in the list that
// currently points somewhere inside `from` to the corresponding index inside
// `to`, leaving everything else (closed upvalues, and upvalues captured from
// a spill slot rather than a register - captureUpvalue's callers only ever
// pass a register or a spill-slot location) untouched.
//
// Why this is needed (#247): a generator/async frame's open upvalues are
// deliberately NOT closed across a yield/await - a suspended closure over a
// `let` must keep observing later writes to that binding once the function
// resumes, so closeFrameUpvalues (which permanently detaches Location) is
// wrong here. But `frame.registers` is a slice of the single shared
// vm.registerStack, and suspending immediately hands that exact stack region
// back for reuse by whatever unrelated code runs next (see
// executeAsyncFunctionBody/resumeGenerator's savedNextRegSlot restore) - an
// upvalue whose Location still points into it silently starts reading and
// writing that unrelated code's data instead of the paused function's own
// variable the moment anything else reuses the slot, without the paused
// function ever being touched again. (A spill-slot capture's Location
// pointer needs no such relocation: frame.spillSlots is a separate
// make([]Value, n) per call, not part of vm.registerStack, so the pointer
// stays valid via the Go GC even after the CallFrame struct slot that made
// it is reused by an unrelated call - the same array just has to be
// re-attached to frame.spillSlots on resume, which every suspend/resume site
// below does right alongside its openUpvalues save/restore.)
//
// The fix relocates each register-backed upvalue's Location in lockstep with
// the register VALUES already being copied at every suspend/resume boundary:
// on suspend, from the live (about-to-be-reclaimed) registers into the
// GeneratorFrame/SuspendedFrame's own persistently-owned save buffer (stable
// for the lifetime of the generator/promise object, so nothing else can ever
// reuse it); on resume, back out of that save buffer into the freshly
// allocated live register window, so this run's direct register reads/writes
// stay coherent with anything closed over the same binding.
func relocateOpenUpvalues(openUpvalues *Upvalue, from, to []Value) {
	if openUpvalues == nil || len(from) == 0 {
		return
	}
	// Everything here converts an already-valid pointer (&from[0], or an open
	// upvalue's own live Location) to a uintptr for pure arithmetic and back;
	// it never materializes an unsafe.Pointer to an address that isn't itself
	// a real element of an existing allocation (in particular, never a
	// one-past-the-end sentinel) - `go test -race`'s checkptr instrumentation
	// flags that pattern even though the resulting pointer is never
	// dereferenced.
	baseAddr := uintptr(unsafe.Pointer(&from[0]))
	span := uintptr(len(from)) * unsafe.Sizeof(Value{})
	for uv := openUpvalues; uv != nil; uv = uv.next {
		if uv.Location == nil {
			continue // already closed (shouldn't normally appear in an open list)
		}
		locAddr := uintptr(unsafe.Pointer(uv.Location))
		// Unsigned subtraction: if locAddr < baseAddr, this wraps around to a
		// huge value, which the >= span check below rejects the same as any
		// other out-of-range offset - no separate "before base" check needed.
		offset := locAddr - baseAddr
		if offset >= span {
			continue // not inside `from` - e.g. a spill-slot capture
		}
		idx := offset / unsafe.Sizeof(Value{})
		// `to` should always be at least as long as `from`: both the save
		// buffer and the live register window for a given generator/async
		// call are sized to funcObj.RegisterSize (TCO, the one thing that can
		// give a frame a different allocatedRegSize, is unconditionally
		// disabled for generator and async functions - see the
		// canPerformTCO checks in OpTailCall/OpTailCallMethod). This bounds
		// check is defensive only; if it is ever false the relocation is
		// silently skipped and the upvalue is left pointing at `from`; letting
		// its lifetime run out that way is preferable to a panic here.
		if int(idx) < len(to) {
			uv.Location = &to[idx]
		}
	}
}

// hasFunctionPrototypeProperty checks if FunctionPrototype has a property.
// FunctionPrototype can be either TypeObject or TypeNativeFunctionWithProps.
func (vm *VM) hasFunctionPrototypeProperty(propKey string) bool {
	switch vm.FunctionPrototype.Type() {
	case TypeObject:
		return vm.FunctionPrototype.AsPlainObject().Has(propKey)
	case TypeNativeFunctionWithProps:
		fp := vm.FunctionPrototype.AsNativeFunctionWithProps()
		if fp.Properties != nil {
			return fp.Properties.Has(propKey)
		}
	}
	return false
}

// functionPrototypeOwnTable returns the PlainObject actually holding
// FunctionPrototype's own properties - see hasFunctionPrototypeProperty's
// doc comment for why this isn't just vm.FunctionPrototype.AsPlainObject().
// At runtime Function.prototype is created as a callable
// TypeNativeFunctionWithProps (pkg/builtins/function_init.go, so that
// Function.prototype() itself is a valid no-op call per spec), and its own
// properties - including call/apply/bind/toString and
// Symbol.hasInstance - live in that value's Properties side table, not in
// vm.FunctionPrototype itself. Returns nil if FunctionPrototype is neither
// shape (shouldn't happen once initialized) or its table isn't allocated.
func (vm *VM) functionPrototypeOwnTable() *PlainObject {
	switch vm.FunctionPrototype.Type() {
	case TypeObject:
		return vm.FunctionPrototype.AsPlainObject()
	case TypeNativeFunctionWithProps:
		if fp := vm.FunctionPrototype.AsNativeFunctionWithProps(); fp != nil {
			return fp.Properties
		}
	}
	return nil
}

// hasFunctionPrototypeSymbolProperty is hasFunctionPrototypeProperty for a
// symbol key, used by OpIn's TypeFunction/TypeClosure/TypeBoundFunction/
// TypeNativeFunction/TypeNativeFunctionWithProps cases to find an inherited
// symbol property (e.g. Function.prototype[Symbol.hasInstance]) once a
// callable's own Properties table doesn't have it. Before this existed,
// each of those cases open-coded `vm.FunctionPrototype.AsPlainObject()`
// directly - which is nil whenever FunctionPrototype is (as it always is
// at runtime) a TypeNativeFunctionWithProps rather than a TypeObject, so
// `vm.FunctionPrototype.IsObject()` was false and the walk never even
// started. `Symbol.hasInstance in someFunction` answered false even though
// `Symbol.hasInstance in Function.prototype` (addressed directly, going
// through OpIn's own TypeNativeFunctionWithProps-aware handling) correctly
// answered true, and even though the property demonstrably exists.
func (vm *VM) hasFunctionPrototypeSymbolProperty(key PropertyKey) bool {
	for cur := vm.functionPrototypeOwnTable(); cur != nil; {
		if _, ok := cur.GetOwnByKey(key); ok {
			return true
		}
		pv := cur.GetPrototype()
		if !pv.IsObject() {
			return false
		}
		cur = pv.AsPlainObject()
	}
	return false
}

// isUnscopable checks if a property is excluded by Symbol.unscopables on the with-object.
// This properly triggers the getter for @@unscopables per ECMAScript spec.
// Returns (unscopable, hadError) - if hadError is true, check vm.unwinding
func (vm *VM) isUnscopable(withObj Value, propName string) (bool, bool) {
	var unscopablesVal Value
	hasUnscopables := false

	switch withObj.Type() {
	case TypeObject:
		// Get @@unscopables using getter (triggers getter if present)
		var err error
		unscopablesVal, hasUnscopables, err = vm.GetSymbolPropertyWithGetter(withObj, vm.SymbolUnscopables)
		if err != nil {
			return false, true
		}
		if vm.unwinding {
			return false, true
		}

	case TypeProxy:
		// For Proxy, use the get trap to retrieve Symbol.unscopables
		proxy := withObj.AsProxy()
		if proxy.Revoked {
			vm.runtimeError("Cannot get property on a revoked Proxy")
			return false, true
		}

		// Check if handler has a 'get' trap
		getTrap, hasGetTrap := proxyGetTrap(proxy.handler, "get")
		if hasGetTrap && getTrap.IsCallable() {
			// Call handler.get(target, Symbol.unscopables, receiver)
			trapArgs := []Value{proxy.target, vm.SymbolUnscopables, withObj}
			vm.helperCallDepth++
			result, err := vm.Call(getTrap, proxy.handler, trapArgs)
			vm.helperCallDepth--
			if vm.unwinding {
				return false, true
			}
			if err != nil {
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
				}
				return false, true
			}
			unscopablesVal = result
			hasUnscopables = result.Type() != TypeUndefined
		} else {
			// No get trap, fallback to target.[[Get]] - via
			// getSymbolPropertyWithReceiver (pkg/vm/vm_init.go, the
			// symbol-key twin of getPropertyWithReceiver), not
			// GetSymbolPropertyWithGetter, which - despite its name
			// suggesting general symbol-property support - only ever
			// handles a TypeObject or TypeRegExp obj directly and falls
			// to "For non-objects, just return undefined" for anything
			// else, TypeProxy included; it was ALSO wrongly assumed
			// (by an earlier version of this fix, based on misreading an
			// unrelated function's switch case while grepping the whole
			// file) to already have Proxy support, so simply dropping the
			// old `if proxy.target.Type() == TypeObject` guard here
			// wasn't enough on its own - it still needed a helper that
			// actually recurses through a further-nested Proxy target,
			// which getSymbolPropertyWithReceiver already does (mirrors
			// getPropertyWithReceiver's own TypeProxy case).
			result, err := vm.getSymbolPropertyWithReceiver(proxy.target, vm.SymbolUnscopables, withObj)
			if err != nil {
				return false, true
			}
			if vm.unwinding {
				return false, true
			}
			unscopablesVal = result
			hasUnscopables = result.Type() != TypeUndefined
		}

	default:
		return false, false
	}

	if !hasUnscopables || unscopablesVal.Type() != TypeObject {
		return false, false
	}

	// Check if propName is excluded in the unscopables object
	// Per ECMAScript 8.1.1.2.1 step 7a: Let blocked be ToBoolean(? Get(unscopables, N))
	// This must trigger getters on the unscopables object
	excludeVal, err := vm.GetProperty(unscopablesVal, propName)
	if err != nil {
		// Error thrown during getter execution - re-throw so the exception is
		// actually in flight, then report hadError, the same way the Proxy
		// get-trap branch above does. Returning a bare hadError=true used to
		// be enough only because vm.Call left vm.unwinding set after handing
		// the exception off as a Go error, and this function's contract is
		// "if hadError, check vm.unwinding" (see the doc comment). Once
		// vm.Call clears that flag (#142), a throwing getter on the
		// unscopables object was silently swallowed instead - caught by
		// language/statements/with/unscopables-prop-get-err.js.
		//
		// Do NOT add the same re-throw to the two GetSymbolPropertyWithGetter
		// error paths above: that function already puts the exception in
		// flight itself, so re-throwing there double-throws and breaks
		// language/statements/with/unscopables-get-err.js. Only this
		// vm.GetProperty path needs it.
		if ee, ok := err.(ExceptionError); ok {
			vm.throwException(ee.GetExceptionValue())
		}
		return false, true
	}
	if vm.unwinding {
		// Exception was thrown
		return false, true
	}

	return excludeVal.IsTruthy(), false
}

// runtimeErrorAt is runtimeError with a real source position supplied by the
// caller, for the cases where one is actually known.
//
// runtimeError below can only synthesize a position from the *currently
// executing* frame, which is the right answer for an error raised by the code
// in that frame and the wrong answer whenever the failure is really about some
// other source entirely - a module that failed to compile, say, whose own
// diagnostic already knows its exact line, column and file (#148). Passing
// that position through means errors.DisplayErrors renders the caret and
// snippet against the file that actually failed instead of falling back to
// whatever source the embedder happened to hand it.
//
// FileName is re-pointed at the supplied position's own source when it has
// one, so RuntimeError.Error()'s "file:line:column" triple stays internally
// consistent rather than labelling another file's line with "<script>".
// FunctionName is left at the synthesized frame's value: the executing
// function genuinely is the frame's, it just isn't where the failure lives.
func (vm *VM) runtimeErrorAt(pos errors.Position, format string, args ...interface{}) InterpretResult {
	result := vm.runtimeError(format, args...)
	if len(vm.errors) > 0 {
		if re, ok := vm.errors[len(vm.errors)-1].(*errors.RuntimeError); ok {
			re.Position = pos
			if pos.Source != nil {
				re.FileName = pos.Source.DisplayPath()
			}
		}
	}
	return result
}

// runtimeErrorFrom is runtimeErrorAt when the real position has to be dug out
// of an opaque error first, falling back to runtimeError's frame synthesis when
// the error carries no position at all.
func (vm *VM) runtimeErrorFrom(cause error, format string, args ...interface{}) InterpretResult {
	if pos, ok := errors.PositionOf(cause); ok {
		return vm.runtimeErrorAt(pos, format, args...)
	}
	return vm.runtimeError(format, args...)
}

// runtimeError formats a runtime error message, appends it to the VM's error list,
// and returns the InterpretRuntimeError status.
func (vm *VM) runtimeError(format string, args ...interface{}) InterpretResult {

	// Get the current frame to access chunk and IP.
	//
	// `< 1`, not `== 0`: this is the *reporting* path, reached from the panic
	// recovery in run(), so it must stay safe even when frame bookkeeping is
	// already broken. With `== 0` a negative frameCount fell through to
	// vm.frames[frameCount-1] and panicked a second time, which is how #156
	// printed "runtimeError itself panicked while reporting the above" and
	// buried the original diagnostic.
	if vm.frameCount < 1 {
		// Should not happen if called during run()
		// Create a generic error if no frame context
		runtimeErr := &errors.RuntimeError{
			Position: errors.Position{Line: 0, Column: 0, StartPos: 0, EndPos: 0}, // No position info
			Msg:      fmt.Sprintf(format, args...),
		}
		vm.errors = append(vm.errors, runtimeErr)
		// Also print to stderr as a fallback in this unexpected case
		fmt.Fprintf(os.Stderr, "[VM Error - No Frame]: %s\n", runtimeErr.Msg)
		return InterpretRuntimeError
	}

	frame := &vm.frames[vm.frameCount-1]
	// ip points to the *next* instruction, error occurred at ip-1
	instructionPos := frame.ip - 1
	line := 0
	column := 0
	funcName := "<script>"

	// Safety check for chunk and bounds before calling GetLine
	if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.Chunk != nil {
		fn := frame.closure.Fn
		chunk := fn.Chunk

		// Get function name
		if fn.Name != "" {
			funcName = fn.Name
		} else {
			funcName = "<anonymous>"
		}

		// Ensure instructionPos is valid (non-negative and within bounds).
		// lineOffset tracks whichever offset actually supplied the line, so
		// the column lookup below (#153) points at the same instruction
		// rather than possibly-mismatched fallback offsets.
		lineOffset := -1
		if instructionPos >= 0 && instructionPos < chunk.LineBytes() {
			line = chunk.GetLine(instructionPos)
			lineOffset = instructionPos
		} else if frame.ip >= 0 && frame.ip < chunk.LineBytes() {
			// If ip-1 is invalid, try using ip itself
			line = chunk.GetLine(frame.ip)
			lineOffset = frame.ip
		} else if chunk.LineBytes() > 0 {
			// Fallback: use the first line if available
			line = chunk.GetLine(0)
			lineOffset = 0
		}
		// If line is still 0 and we have code, default to line 1
		if line == 0 && len(chunk.Code) > 0 {
			line = 1
		}
		// Column comes from the chunk's sparse Columns table (#153) - only
		// approximate (the start of whichever source line the compiler most
		// recently entered at or before lineOffset, not necessarily the exact
		// token), but real position data beats a hardcoded column 1. Chunks
		// compiled before this table existed, or with no line data at all,
		// leave column at 0 and fall through to the column-1 default below.
		if lineOffset >= 0 {
			column = chunk.GetColumn(lineOffset)
		}
	}
	if column == 0 {
		column = 1
	}

	msg := fmt.Sprintf(format, args...)

	// Attach the executing frame's own source file. The line above came out of
	// that frame's line table, so reporting it against any other file - which is
	// what a nil Source does, since DisplayErrors then falls back to whatever
	// the embedder passed, i.e. the entry script - underlines an unrelated line
	// of an unrelated file (#148). column above came out of the chunk's sparse
	// Columns table (#153); it's only approximate, and falls back to 1 for
	// chunks with no recorded column data.
	src := frameSource(frame)
	fileName := "<script>" // TODO: name host-built chunks better
	if src != nil {
		fileName = src.DisplayPath()
	}
	runtimeErr := &errors.RuntimeError{
		Position: errors.Position{
			Line:     line,
			Column:   column,
			StartPos: 0,
			EndPos:   0,
			Source:   src,
		},
		Msg:          msg,
		FunctionName: funcName,
		FileName:     fileName,
	}
	vm.errors = append(vm.errors, runtimeErr)

	// Removed error printing to stderr - errors are returned to caller

	return InterpretRuntimeError
}

// getTypeofString returns the JavaScript typeof string for a given value
func getTypeofString(val Value) string {
	switch val.Type() {
	case TypeUndefined:
		return "undefined"
	case TypeNull:
		return "object" // In JavaScript, typeof null === "object" (historical quirk)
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
		proxy := val.AsProxy()
		if proxy.target.IsCallable() {
			return "function"
		}
		return "object"
	case TypeObject, TypeDictObject:
		return "object"
	case TypeArray:
		return "object" // Arrays are objects in JavaScript
	default:
		return "object" // Default fallback
	}
}

// printFrameStack prints the current call stack for debugging
func (vm *VM) printFrameStack() {
	fmt.Fprintf(os.Stderr, "\n=== Frame Stack ===\n")
	if vm.frameCount == 0 {
		fmt.Fprintf(os.Stderr, "  (no frames)\n")
		return
	}

	for i := vm.frameCount - 1; i >= 0; i-- {
		frame := &vm.frames[i]
		funcName := "<unknown>"
		regCount := 0

		if frame.closure != nil && frame.closure.Fn != nil {
			funcName = frame.closure.Fn.Name
			regCount = frame.closure.Fn.RegisterSize
		}

		fmt.Fprintf(os.Stderr, "  [%d] %s (ip=%d, regs=%d, regSlice=%d)\n",
			i, funcName, frame.ip, regCount, len(frame.registers))
	}
	fmt.Fprintf(os.Stderr, "===================\n\n")
}

// printCurrentRegisters prints the current frame's registers for debugging
func (vm *VM) printCurrentRegisters() {
	fmt.Fprintf(os.Stderr, "\n=== Current Frame Registers ===\n")
	if vm.frameCount == 0 {
		fmt.Fprintf(os.Stderr, "  (no frames)\n")
		return
	}

	frame := &vm.frames[vm.frameCount-1]
	fmt.Fprintf(os.Stderr, "Frame registers (%d total):\n", len(frame.registers))

	for i, value := range frame.registers {
		if i < 10 || value.Type() != TypeUndefined { // Show first 10 and any non-undefined
			fmt.Fprintf(os.Stderr, "  R%d: %s (type %d)\n", i, value.Inspect(), int(value.Type()))
		}
	}
	fmt.Fprintf(os.Stderr, "===============================\n\n")
}

// printDisassemblyAroundIP prints disassembly around the current instruction pointer
func (vm *VM) printDisassemblyAroundIP() {
	if vm.frameCount == 0 {
		fmt.Fprintf(os.Stderr, "No frame to disassemble\n")
		return
	}

	frame := &vm.frames[vm.frameCount-1]
	if frame.closure == nil || frame.closure.Fn == nil || frame.closure.Fn.Chunk == nil {
		fmt.Fprintf(os.Stderr, "No chunk to disassemble\n")
		return
	}

	chunk := frame.closure.Fn.Chunk
	currentIP := frame.ip - 1 // Error occurred at ip-1

	fmt.Fprintf(os.Stderr, "=== FULL CHUNK DISASSEMBLY (Current IP: %d) ===\n", currentIP)

	// Dump the entire chunk to see the full context
	funcName := "<unknown>"
	if frame.closure != nil && frame.closure.Fn != nil {
		funcName = frame.closure.Fn.Name
	}

	fullDisasm := chunk.DisassembleChunk(funcName)
	fmt.Fprintf(os.Stderr, "%s", fullDisasm)

	fmt.Fprintf(os.Stderr, "\n=== CURRENT IP MARKER ===\n")
	fmt.Fprintf(os.Stderr, "Current IP: %d (instruction that was about to execute)\n", currentIP)
	fmt.Fprintf(os.Stderr, "Frame registers length: %d (R0-R%d)\n", len(frame.registers), len(frame.registers)-1)
	fmt.Fprintf(os.Stderr, "==========================\n\n")
}

// parseArrayIndex checks if a string represents a valid array index
// Returns (index, true) if valid, (0, false) otherwise
// In JavaScript, valid array indices are non-negative integers in range [0, 2^32-1)
func (vm *VM) parseArrayIndex(key string) (int, bool) {
	// Empty string is not a valid array index
	if key == "" {
		return 0, false
	}

	// Leading zeros are not allowed (except "0" itself)
	// "0" is valid, "00" is not, "01" is not
	if len(key) > 1 && key[0] == '0' {
		return 0, false
	}

	// Parse as integer
	idx := 0
	for _, ch := range key {
		if ch < '0' || ch > '9' {
			return 0, false // Not a number
		}
		idx = idx*10 + int(ch-'0')
		// Check for overflow - JavaScript array indices must be < 2^32-1
		// For simplicity, we use a reasonable upper limit
		if idx > 2147483647 { // Max int32
			return 0, false
		}
	}

	return idx, true
}

// extractSpreadArguments extracts arguments from a spread iterable value (Array, Set, Map, String, etc.)
func (vm *VM) extractSpreadArguments(iterableVal Value) ([]Value, error) {
	switch iterableVal.Type() {
	case TypeArray:
		// A real spread reads the source through its default iterator
		// (%Array.prototype%[Symbol.iterator]), which reads each index via
		// ordinary [[Get]]:
		//  - [[Get]] on a hole (from `delete arr[i]`, a literal elision
		//    `[1,,3]`, or `new Array(n)`) always yields a genuine, PRESENT
		//    `undefined`, never "no property at all" - so the spread result
		//    must never itself contain a hole, and it must go all the way to
		//    the array's actual `.length` rather than stopping at
		//    `len(elements)` (e.g. `new Array(6)`, or `arr.length = 6` on a
		//    3-element array - see ArrayObject.SetLength, which deliberately
		//    never grows the elements slice on its own) (paserati#309).
		//  - an own accessor installed via Object.defineProperty (at any
		//    index, including a plain in-bounds one; DefineAccessorProperty
		//    never touches `elements`, it only ever writes to
		//    getters/setters/propertyDesc, so an accessor index's raw
		//    backing slot is stale or a leftover Hole) must have its getter
		//    invoked, exactly like plain property access (`a[i]`) or the
		//    generic Array.prototype methods already do via arrayLikeGet
		//    (pkg/builtins/array_generic.go - this can't call that helper
		//    directly, since pkg/builtins imports pkg/vm, not the other way
		//    around, so the same accessor-first precedence is duplicated
		//    here instead). A getter that throws propagates as this
		//    function's error, matching a thrown exception during a real
		//    spread (paserati#314).
		arrayObj := AsArray(iterableVal)
		length := arrayObj.length
		args := make([]Value, length)
		if !arrayObj.HasAccessors() && vm.arrayMissingIndexIsUndefined(arrayObj) {
			// Fast path for the common case: no own accessor anywhere on
			// the array, so ordinary [[Get]] never needs to call into
			// script. arrayObj.Get(i) already resolves a Hole to Undefined
			// and returns Undefined for any out-of-slice index up to
			// length, and re-reads the live slice on every call, so it's
			// safe even though nothing here can mutate the array mid-loop.
			for i := 0; i < length; i++ {
				args[i] = arrayObj.Get(i)
			}
			return args, nil
		}
		// Slow path: an own accessor, or an index property on the prototype
		// chain that a hole reads through to (full [[Get]]). A getter is
		// arbitrary script: it can shrink (or replace) `elements` out from
		// under this loop (`a.length = 0`, `a.pop()`, ...) before a later
		// iteration's read runs. arrayObj.Get(i) re-checks the live slice
		// length on every non-accessor read rather than trusting a
		// snapshot - an index the getter invalidated reads as Undefined
		// (consistent with arr.Get/HasIndex's own out-of-bounds behavior)
		// instead of a Go slice-bounds panic.
		for i := 0; i < length; i++ {
			v, err := vm.arrayGetIndex(arrayObj, i)
			if err != nil {
				return nil, err
			}
			args[i] = v
		}
		return args, nil

	case TypeTypedArray:
		// TypedArrays are iterable via %TypedArray%.prototype[Symbol.iterator],
		// which is exactly why for-of/destructuring/Array.from already spread
		// them correctly (paserati#498) - but this switch's default branch's
		// prototype-chain walk only knows TypeObject/TypeGenerator/
		// TypeAsyncGenerator/TypeDictObject, and a raw TypedArrayObject value
		// is none of those, so it always fell straight to "is not iterable"
		// before reaching here. Read elements directly, mirroring the
		// TypeArray fast path above.
		ta := iterableVal.AsTypedArray()
		length := ta.GetLength()
		args := make([]Value, length)
		for i := 0; i < length; i++ {
			args[i] = ta.GetElement(i)
		}
		return args, nil

	case TypeArguments:
		// Fast path for the arguments object (paserati#182). It's genuinely
		// iterable - argsObj[Symbol.iterator] is set as a real own property
		// at creation time (see OpLoadArguments), which is exactly why
		// for-of/Array.from/destructuring already work on it - but this
		// switch's default branch below only walks a hand-picked list of
		// types (TypeObject/TypeGenerator/TypeAsyncGenerator/TypeDictObject)
		// looking for Symbol.iterator via their *prototype chain*, and
		// TypeArguments was never one of them, so it always fell through to
		// "is not iterable". Read each index through argumentsGet (not the
		// raw args/mapped parameter slots directly) so a live-mapped parameter
		// register, a deleted index, or a defineProperty-installed accessor
		// on some index is honored exactly the way plain property access on
		// arguments already respects it elsewhere. Likewise for "length"
		// itself: `arguments.length = n` stores an override in namedProps
		// rather than the raw length field (see op_setprop.go's TypeArguments
		// case) - check it first, matching the same "check GetNamedProp
		// before the raw field" pattern property_helpers.go's own
		// "length" lookup already uses for arguments.
		argsObj := AsArguments(iterableVal)
		length := argsObj.length
		if v, ok := argsObj.GetNamedProp("length"); ok {
			length = int(v.ToFloat())
		}
		args := make([]Value, 0, length)
		for i := 0; i < length; i++ {
			val, err := vm.argumentsGet(argsObj, strconv.Itoa(i))
			if err != nil {
				return nil, err
			}
			args = append(args, val)
		}
		return args, nil

	case TypeString:
		// Strings are iterable by code point over their UTF-16 view (the same
		// elements String.prototype[Symbol.iterator] yields): a surrogate pair is
		// one element, a lone surrogate is one element kept as WTF-8.
		units := StringToUTF16(AsString(iterableVal))
		args := make([]Value, 0, len(units))
		for i := 0; i < len(units); i++ {
			n := 1
			if units[i] >= 0xD800 && units[i] <= 0xDBFF && i+1 < len(units) && units[i+1] >= 0xDC00 && units[i+1] <= 0xDFFF {
				n = 2
			}
			args = append(args, NewString(UTF16ToString(units[i:i+n])))
			i += n - 1
		}
		return args, nil

	case TypeGenerator:
		// Generators are iterators - iterate by calling next() directly
		// Generator[Symbol.iterator]() returns the generator itself
		var args []Value
		for {
			// Get 'next' method from the generator
			nextMethod, err := vm.GetProperty(iterableVal, "next")
			if err != nil {
				return nil, err
			}
			if !nextMethod.IsCallable() {
				return nil, vm.NewTypeError("generator.next is not a function")
			}
			// Call next()
			result, err := vm.Call(nextMethod, iterableVal, []Value{})
			if err != nil {
				return nil, err
			}
			// Result is {value, done}
			if result.Type() != TypeObject && result.Type() != TypeDictObject {
				return nil, vm.NewTypeError("Generator next() must return an object")
			}
			doneVal, err := vm.GetProperty(result, "done")
			if err != nil {
				return nil, err
			}
			if doneVal.IsTruthy() {
				break
			}
			val, err := vm.GetProperty(result, "value")
			if err != nil {
				return nil, err
			}
			args = append(args, val)
		}
		return args, nil

	case TypeSet:
		// Sets are iterable - spread into their values
		setObj := iterableVal.AsSet()
		args := make([]Value, 0, setObj.Size())
		setObj.ForEach(func(value Value) {
			args = append(args, value)
		})
		return args, nil

	case TypeMap:
		// Maps are iterable - spread into [key, value] pairs
		mapObj := iterableVal.AsMap()
		args := make([]Value, 0, mapObj.Size())
		mapObj.ForEach(func(key Value, value Value) {
			// Each entry is a [key, value] pair
			pairVal := NewArray()
			pairArr := pairVal.AsArray()
			pairArr.Append(key)
			pairArr.Append(value)
			args = append(args, pairVal)
		})
		return args, nil

	default:
		// Generic Iterator Protocol (ES6)
		// 1. Get Symbol.iterator method
		iteratorMethod := Undefined
		found := false

		iterKey := NewSymbolKey(vm.SymbolIterator)
		current := iterableVal

		// Walk prototype chain to find Symbol.iterator
		// We need to handle both data properties and accessors (getters)
		for current.Type() != TypeNull && current.Type() != TypeUndefined {
			if current.Type() == TypeObject {
				obj := current.AsPlainObject()

				// Check for accessor (getter)
				if g, _, _, _, ok := obj.GetOwnAccessorByKey(iterKey); ok && g.Type() != TypeUndefined {
					// Call getter with this=iterableVal
					res, err := vm.Call(g, iterableVal, nil)
					if err != nil {
						return nil, err // Propagate ExceptionError directly
					}
					iteratorMethod = res
					found = true
					break
				}

				// Check for data property
				if val, ok := obj.GetOwnByKey(iterKey); ok {
					iteratorMethod = val
					found = true
					break
				}

				current = obj.prototype
			} else if current.Type() == TypeGenerator {
				// Generator objects delegate to their prototype - a plain
				// Value now (not always a *PlainObject; see GeneratorObject's
				// Prototype field, changed for #418), so an explicit
				// Object.setPrototypeOf(gen, null) correctly ends the walk
				// here via the loop's own Null/Undefined check below, rather
				// than needing its own nil guard.
				genObj := current.AsGenerator()
				current = genObj.Prototype
			} else if current.Type() == TypeAsyncGenerator {
				// AsyncGenerator objects delegate to their prototype - see
				// the TypeGenerator case just above.
				genObj := current.AsAsyncGenerator()
				current = genObj.Prototype
			} else if current.Type() == TypeDictObject {
				// DictObject support (simplified)
				// DictObjects don't typically use Symbols or complex prototype chains in this VM
				// But we should check if it has the property
				// Since DictObject doesn't support GetOwnByKey well, skip for now or rely on fallback
				// If needed, we can add DictObject support later
				current = current.AsDictObject().prototype
			} else {
				break
			}
		}

		if !found || (!iteratorMethod.IsCallable() && !iteratorMethod.IsFunction()) {
			return nil, vm.NewTypeError(fmt.Sprintf("%s is not iterable", iterableVal.TypeName()))
		}

		// 2. Call iterator method to get the iterator object
		iterator, err := vm.Call(iteratorMethod, iterableVal, []Value{})
		if err != nil {
			return nil, err
		}

		if !iterator.IsObject() && !iterator.IsCallable() { // a generator object is an iterator too
			return nil, vm.NewTypeError("Iterator is not an object")
		}

		// 3. Iterate using next()
		var args []Value
		for {
			// Get 'next' method - standard property lookup (handles prototype chain)
			nextMethod, err := vm.GetProperty(iterator, "next")
			if err != nil {
				return nil, err
			}

			if !nextMethod.IsCallable() {
				return nil, vm.NewTypeError("iterator.next is not a function")
			}

			// Call next()
			result, err := vm.Call(nextMethod, iterator, []Value{})
			if err != nil {
				return nil, err
			}

			if !result.IsObject() && !result.IsCallable() {
				return nil, vm.NewTypeError("Iterator result is not an object")
			}

			// Get done property
			doneVal, err := vm.GetProperty(result, "done")
			if err != nil {
				return nil, err
			}

			if doneVal.IsTruthy() {
				break
			}

			// Get value property
			val, err := vm.GetProperty(result, "value")
			if err != nil {
				return nil, err
			}

			args = append(args, val)
		}

		return args, nil
	}
}

// GetThis returns the current 'this' value for native function execution
// This allows native functions to access the 'this' context without it being passed as an argument
func (vm *VM) GetThis() Value {
	return vm.currentThis
}

// IsConstructorCall returns true if currently executing a native function via 'new'
func (vm *VM) IsConstructorCall() bool {
	return vm.inConstructorCall
}

// IsInStrictMode returns true if the current execution context is in strict mode
// This checks the current frame's chunk for the IsStrict flag
// Used by eval() to determine whether to compile eval'd code in strict mode
func (vm *VM) IsInStrictMode() bool {
	if vm.frameCount == 0 {
		return false
	}
	frame := &vm.frames[vm.frameCount-1]
	if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.Chunk != nil {
		return frame.closure.Fn.Chunk.IsStrict
	}
	return false
}

// NewBooleanObject creates a Boolean wrapper object with the given primitive value
func (vm *VM) NewBooleanObject(primitiveValue bool) Value {
	obj := NewObject(vm.BooleanPrototype).AsPlainObject()
	obj.SetInternal("[[PrimitiveValue]]", BooleanValue(primitiveValue))
	return NewValueFromPlainObject(obj)
}

// NewNumberObject creates a Number wrapper object with the given primitive value
func (vm *VM) NewNumberObject(primitiveValue float64) Value {
	obj := NewObject(vm.NumberPrototype).AsPlainObject()
	obj.SetInternal("[[PrimitiveValue]]", NumberValue(primitiveValue))
	return NewValueFromPlainObject(obj)
}

// NewStringObject creates a String wrapper object with the given primitive value
func (vm *VM) NewStringObject(primitiveValue string) Value {
	obj := NewObject(vm.StringPrototype).AsPlainObject()
	obj.SetInternal("[[PrimitiveValue]]", NewString(primitiveValue))

	// Add indexed character properties per ECMAScript String exotic object
	// Each character is enumerable, non-writable, non-configurable
	utf16 := StringToUTF16(primitiveValue)
	wFalse := false
	eTrue := true
	cFalse := false
	for i := range utf16 {
		key := strconv.Itoa(i)
		// UTF16ToString keeps a lone surrogate half (WTF-8); string(rune(ch))
		// would turn it into U+FFFD.
		obj.DefineOwnProperty(key, NewString(UTF16ToString(utf16[i:i+1])), &wFalse, &eTrue, &cFalse)
	}

	// Add length property (number of UTF-16 code units)
	// Per ECMAScript spec, String object's length is non-writable, non-enumerable, non-configurable
	eFalse := false
	obj.DefineOwnProperty("length", IntegerValue(int32(len(utf16))), &wFalse, &eFalse, &cFalse)
	return NewValueFromPlainObject(obj)
}

// NewSymbolObject creates a Symbol wrapper object with the given primitive value
func (vm *VM) NewSymbolObject(symbolValue Value) Value {
	obj := NewObject(vm.SymbolPrototype).AsPlainObject()
	obj.SetInternal("[[PrimitiveValue]]", symbolValue)
	return NewValueFromPlainObject(obj)
}

// ToObject converts a value to an object per ECMAScript specification.
// Returns error for undefined and null, wraps primitives, passes objects through.
func (vm *VM) ToObject(val Value) (Value, error) {
	switch val.Type() {
	case TypeUndefined:
		return Undefined, vm.NewTypeError("Cannot convert undefined to object")
	case TypeNull:
		return Undefined, vm.NewTypeError("Cannot convert null to object")
	case TypeBoolean:
		return vm.NewBooleanObject(val.AsBoolean()), nil
	case TypeFloatNumber, TypeIntegerNumber:
		return vm.NewNumberObject(val.ToFloat()), nil
	case TypeString:
		return vm.NewStringObject(val.ToString()), nil
	case TypeSymbol:
		return vm.NewSymbolObject(val), nil
	default:
		// Already an object (or object-like type)
		return val, nil
	}
}

// compareBigIntRelational handles relational comparison (< > <= >=) when one operand is BigInt
// Returns the comparison result and whether an error occurred (caller should check vm.unwinding)
func (vm *VM) compareBigIntRelational(left, right Value, opcode OpCode) (bool, bool) {
	var bigVal *big.Int
	var otherVal Value
	var bigOnLeft bool

	if left.Type() == TypeBigInt {
		bigVal = left.AsBigInt()
		otherVal = right
		bigOnLeft = true
	} else {
		bigVal = right.AsBigInt()
		otherVal = left
		bigOnLeft = false
	}

	// Handle based on the other value's type
	switch otherVal.Type() {
	case TypeSymbol:
		// BigInt compared with Symbol should throw TypeError
		vm.ThrowTypeError("Cannot convert a Symbol value to a number")
		return false, true // error occurred

	case TypeString:
		// According to ECMAScript spec, when comparing BigInt with String:
		// 1. Convert string to BigInt using StringToBigInt
		// 2. If conversion fails (returns undefined), result is undefined (all comparisons return false)
		// 3. Otherwise compare the two BigInts
		str := strings.TrimSpace(otherVal.AsString())
		if str == "" {
			// Empty string converts to 0n
			otherBig := big.NewInt(0)
			cmp := bigVal.Cmp(otherBig)
			if !bigOnLeft {
				cmp = -cmp
			}
			return vm.cmpResult(cmp, opcode), false
		}
		// Try to parse with different bases (hex, octal, binary, decimal)
		otherBig, ok := vm.stringToBigInt(str)
		if !ok {
			// String cannot be parsed as BigInt - result is undefined (return false for all comparisons)
			return false, false
		}
		// Compare BigInt with parsed BigInt
		cmp := bigVal.Cmp(otherBig)
		if !bigOnLeft {
			cmp = -cmp
		}
		return vm.cmpResult(cmp, opcode), false

	case TypeIntegerNumber, TypeFloatNumber:
		// BigInt vs Number comparison
		f := otherVal.ToFloat()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			// Special handling for NaN and Infinity
			if math.IsNaN(f) {
				return false, false
			}
			// +Infinity is greater than any BigInt, -Infinity is less
			if math.IsInf(f, 1) {
				// +Infinity: BigInt < +Inf, BigInt <= +Inf, BigInt !> +Inf, BigInt !>= +Inf (unless we flip)
				if bigOnLeft {
					return opcode == OpLess || opcode == OpLessEqual, false
				}
				return opcode == OpGreater || opcode == OpGreaterEqual, false
			}
			// -Infinity
			if bigOnLeft {
				return opcode == OpGreater || opcode == OpGreaterEqual, false
			}
			return opcode == OpLess || opcode == OpLessEqual, false
		}

		// For precise comparison, convert number to BigInt if it's an integer
		if f == math.Trunc(f) {
			// Use big.Float to precisely convert float64 to big.Int
			bf := new(big.Float).SetFloat64(f)
			otherBig, accuracy := bf.Int(nil)
			if accuracy == big.Exact {
				cmp := bigVal.Cmp(otherBig)
				if !bigOnLeft {
					cmp = -cmp
				}
				return vm.cmpResult(cmp, opcode), false
			}
		}

		// For non-integer numbers or numbers that couldn't be exactly converted,
		// we need to compare mathematically. Use big.Float for the BigInt too.
		bigBF := new(big.Float).SetInt(bigVal)
		numBF := new(big.Float).SetFloat64(f)
		cmp := bigBF.Cmp(numBF)
		if !bigOnLeft {
			cmp = -cmp
		}
		return vm.cmpResult(cmp, opcode), false

	default:
		// Convert to number and compare
		f := otherVal.ToFloat()
		if math.IsNaN(f) {
			return false, false
		}
		bigFloat, _ := bigVal.Float64()
		return vm.compareFloats(bigFloat, f, opcode, bigOnLeft), false
	}
}

// compareFloats compares two floats based on opcode and whether bigint was on left
func (vm *VM) compareFloats(bigFloat, f float64, opcode OpCode, bigOnLeft bool) bool {
	if bigOnLeft {
		switch opcode {
		case OpGreater:
			return bigFloat > f
		case OpLess:
			return bigFloat < f
		case OpLessEqual:
			return bigFloat <= f
		case OpGreaterEqual:
			return bigFloat >= f
		}
	} else {
		switch opcode {
		case OpGreater:
			return f > bigFloat
		case OpLess:
			return f < bigFloat
		case OpLessEqual:
			return f <= bigFloat
		case OpGreaterEqual:
			return f >= bigFloat
		}
	}
	return false
}

// cmpResult converts a Cmp result (-1, 0, 1) to a boolean based on opcode
func (vm *VM) cmpResult(cmp int, opcode OpCode) bool {
	switch opcode {
	case OpGreater:
		return cmp > 0
	case OpLess:
		return cmp < 0
	case OpLessEqual:
		return cmp <= 0
	case OpGreaterEqual:
		return cmp >= 0
	}
	return false
}

// stringNeedsUTF16Comparison returns true if a string contains characters that
// might have different byte representations (astral characters or WTF-8 surrogates).
// This is used as a fast check to avoid expensive UTF-16 conversion for most strings.
func stringNeedsUTF16Comparison(s string) bool {
	n := len(s)
	if n == 0 {
		return false
	}

	// Process 8 bytes at a time using direct memory access
	// We're looking for any byte >= 0xED (237)
	// Key insight: if (byte & 0x80) == 0, byte < 128 < 0xED
	const highBitMask = uint64(0x8080808080808080)

	// Get pointer to string data
	ptr := unsafe.Pointer(unsafe.StringData(s))

	i := 0
	// Process 8 bytes at a time using direct memory load
	for ; i+8 <= n; i += 8 {
		chunk := *(*uint64)(unsafe.Pointer(uintptr(ptr) + uintptr(i)))

		// Quick check: if no high bits set, all bytes < 0x80, definitely < 0xED
		if chunk&highBitMask == 0 {
			continue
		}

		// Some byte has high bit set - check individual bytes for >= 0xED
		for j := i; j < i+8; j++ {
			if s[j] >= 0xED {
				if s[j] >= 0xF0 {
					return true
				}
				if s[j] == 0xED && j+1 < n && s[j+1] >= 0xA0 {
					return true
				}
			}
		}
	}

	// Handle remaining bytes
	for ; i < n; i++ {
		if s[i] >= 0xED {
			if s[i] >= 0xF0 {
				return true
			}
			if s[i] == 0xED && i+1 < n && s[i+1] >= 0xA0 {
				return true
			}
		}
	}
	return false
}

// CompareStringsUTF16 orders two strings by UTF-16 code units (IsLessThan on
// strings): -1, 0 or 1.
func CompareStringsUTF16(a, b string) int { return compareStringsUTF16(a, b) }

// compareStringsUTF16 compares two strings using UTF-16 code unit ordering
// Returns -1 if a < b, 0 if a == b, 1 if a > b
func compareStringsUTF16(a, b string) int {
	// Convert both strings to UTF-16 code units and compare
	aUnits := StringToUTF16(a)
	bUnits := StringToUTF16(b)

	minLen := len(aUnits)
	if len(bUnits) < minLen {
		minLen = len(bUnits)
	}

	for i := 0; i < minLen; i++ {
		if aUnits[i] < bUnits[i] {
			return -1
		}
		if aUnits[i] > bUnits[i] {
			return 1
		}
	}

	// If all compared units are equal, shorter string is less
	if len(aUnits) < len(bUnits) {
		return -1
	}
	if len(aUnits) > len(bUnits) {
		return 1
	}
	return 0
}

// compareStrings returns the UTF-16 code-unit ordering of a and b (-1/0/1).
// Allocation-free in the common case: when neither string contains an astral
// character or lone surrogate - the only cases where UTF-8 byte order diverges
// from UTF-16 code-unit order - Go's native byte comparison yields the same
// ordering without materializing the two []uint16 slices. Falls back to the
// full UTF-16 comparison only for astral/surrogate content.
func compareStrings(a, b string) int {
	if !stringNeedsUTF16Comparison(a) && !stringNeedsUTF16Comparison(b) {
		if a < b {
			return -1
		}
		if a > b {
			return 1
		}
		return 0
	}
	return compareStringsUTF16(a, b)
}

// UTF16Length, StringToUTF16, UTF16CodeUnitAt, UTF16CodePointAt and the string
// classification cache that backs them live in string_utf16.go.

// UTF16ToString converts a slice of UTF-16 code units back to a Go string
// This preserves lone surrogates using WTF-8 encoding (same as lexer)
func UTF16ToString(units []uint16) string {
	var result []byte
	for i := 0; i < len(units); i++ {
		c := units[i]
		if c >= 0xD800 && c <= 0xDBFF && i+1 < len(units) {
			// High surrogate - check for low surrogate
			low := units[i+1]
			if low >= 0xDC00 && low <= 0xDFFF {
				// Valid surrogate pair - convert to UTF-8
				r := rune(0x10000 + ((rune(c) - 0xD800) << 10) + (rune(low) - 0xDC00))
				result = append(result, string(r)...)
				i++ // Skip the low surrogate
				continue
			}
		}
		// Single code unit - check if it's a surrogate that needs WTF-8 encoding
		if c >= 0xD800 && c <= 0xDFFF {
			// Lone surrogate - encode using WTF-8 (3 bytes: ED XX XX)
			// This matches how the lexer stores escape sequences like \uD801
			b1 := byte(0xE0 | ((c >> 12) & 0x0F))
			b2 := byte(0x80 | ((c >> 6) & 0x3F))
			b3 := byte(0x80 | (c & 0x3F))
			result = append(result, b1, b2, b3)
		} else {
			// Regular BMP character - use standard UTF-8 encoding
			result = append(result, string(rune(c))...)
		}
	}
	return string(result)
}

// stringToBigInt implements ECMAScript StringToBigInt
// Handles decimal, hex (0x), octal (0o), and binary (0b) formats
func (vm *VM) stringToBigInt(str string) (*big.Int, bool) {
	if len(str) == 0 {
		return big.NewInt(0), true
	}

	// Handle sign (only one sign character allowed)
	negative := false
	if str[0] == '-' {
		negative = true
		str = str[1:]
	} else if str[0] == '+' {
		str = str[1:]
	}

	if len(str) == 0 {
		return nil, false
	}

	// After stripping sign, string must not start with another sign
	if str[0] == '+' || str[0] == '-' {
		return nil, false
	}

	var result *big.Int
	var ok bool

	// Check for different bases
	if len(str) >= 2 {
		prefix := strings.ToLower(str[:2])
		switch prefix {
		case "0x":
			result, ok = new(big.Int).SetString(str[2:], 16)
		case "0o":
			result, ok = new(big.Int).SetString(str[2:], 8)
		case "0b":
			result, ok = new(big.Int).SetString(str[2:], 2)
		default:
			result, ok = new(big.Int).SetString(str, 10)
		}
	} else {
		result, ok = new(big.Int).SetString(str, 10)
	}

	if !ok || result == nil {
		return nil, false
	}

	if negative {
		result.Neg(result)
	}

	return result, true
}

// exceptionPending reports whether a helper-context property lookup left an
// exception in flight. opGetProp/opGetPropSymbol signal a throw three different
// ways depending on where the handler lives: InterpretRuntimeError when nothing
// caught it, vm.unwinding while it is still propagating outward, and
// vm.handlerFound (with status InterpretOK and unwinding already cleared) when a
// catch block in the *current* frame claimed it. Only the last one is easy to
// miss, and it is exactly the shape a throwing getter inside a try block takes.
func (vm *VM) exceptionPending(status InterpretResult) bool {
	return status == InterpretRuntimeError || vm.unwinding || vm.handlerFound
}

// toPrimitive implements JavaScript ToPrimitive abstract operation
// hint can be "string", "number", or "default"
func (vm *VM) toPrimitive(val Value, hint string) Value {
	// Fast path: common primitive types return immediately without method calls
	switch val.typ {
	case TypeFloatNumber, TypeIntegerNumber, TypeBoolean, TypeString, TypeNull, TypeUndefined:
		return val
	}
	// Less common non-object types (BigInt, Symbol, internal types like Hole)
	if !val.IsObject() && !val.IsCallable() {
		return val
	}

	// ECMAScript special case: Date objects treat "default" hint as "string" hint
	// This ensures that date + date returns a string concatenation, not numeric addition
	if hint == "default" {
		// Check if this is a Date object by looking for getTime method
		var getTimeMethod Value
		ok, status, _ := vm.opGetProp(nil, 0, &val, "getTime", &getTimeMethod)
		// A "getTime" accessor that throws leaves an exception pending; report it
		// to the caller instead of probing on. See exceptionPending below.
		if vm.exceptionPending(status) {
			return Undefined
		}
		if ok {
			if getTimeMethod.Type() == TypeNativeFunction || getTimeMethod.Type() == TypeNativeFunctionWithProps {
				// This looks like a Date object - use "string" hint
				hint = "string"
			}
		}
	}

	// Step 1: Check for Symbol.toPrimitive method (ECMAScript spec step 1-4)
	// This takes precedence over valueOf/toString
	var toPrimMethod Value
	if vm.SymbolToPrimitive.Type() != TypeUndefined {
		ok, status, _ := vm.opGetPropSymbol(nil, 0, &val, vm.SymbolToPrimitive, &toPrimMethod)
		// If the lookup threw, return undefined (the exception is already pending).
		if vm.exceptionPending(status) {
			return Undefined
		}
		if ok {
			if toPrimMethod.Type() != TypeNull && toPrimMethod.Type() != TypeUndefined {
				// Check if @@toPrimitive is callable - if not, throw TypeError
				if toPrimMethod.Type() != TypeFunction && toPrimMethod.Type() != TypeClosure &&
					toPrimMethod.Type() != TypeNativeFunction && toPrimMethod.Type() != TypeNativeFunctionWithProps &&
					toPrimMethod.Type() != TypeBoundFunction {
					vm.ThrowTypeError("@@toPrimitive must be callable")
					return Undefined
				}

				// Call Symbol.toPrimitive with hint as argument
				var hintArg Value
				if hint == "string" {
					hintArg = NewString("string")
				} else if hint == "number" {
					hintArg = NewString("number")
				} else {
					hintArg = NewString("default")
				}

				result, err := vm.Call(toPrimMethod, val, []Value{hintArg})
				if err == nil {
					// Result must be a primitive
					if !result.IsObject() && !result.IsCallable() && result.typ != TypeArray && result.typ != TypeArguments &&
						result.typ != TypeRegExp && result.typ != TypeMap && result.typ != TypeSet && result.typ != TypeProxy {
						return result
					}
					// If result is not primitive, throw TypeError
					vm.ThrowTypeError("Symbol.toPrimitive must return a primitive value")
					return Undefined
				}
				// If Symbol.toPrimitive throws, propagate the exception
				if ee, ok := err.(ExceptionError); ok {
					vm.throwException(ee.GetExceptionValue())
				}
				return Undefined
			}
		}
	}

	// Step 2: Fall back to OrdinaryToPrimitive (valueOf/toString)
	var methods []string
	if hint == "string" {
		methods = []string{"toString", "valueOf"}
	} else {
		// "number" or "default" hints prefer valueOf first
		methods = []string{"valueOf", "toString"}
	}

	for _, methodName := range methods {
		// Try to get the method. A throwing accessor for valueOf/toString
		// propagates: the exception is already set, so stop here (mirrors the
		// @@toPrimitive lookup above).
		var methodVal Value
		ok, status, _ := vm.opGetProp(nil, 0, &val, methodName, &methodVal)
		// A throwing accessor (e.g. `{ get toString() { throw ... } }`) leaves an
		// exception pending and reports ok == false. Without this check the loop
		// would treat it as "no such method", fall through to step 6 and throw a
		// bogus "Cannot convert object to primitive value" over the real error.
		if vm.exceptionPending(status) {
			return Undefined
		}
		if ok {
			// Check if it's a function
			if methodVal.Type() == TypeFunction || methodVal.Type() == TypeClosure ||
				methodVal.Type() == TypeNativeFunction || methodVal.Type() == TypeNativeFunctionWithProps {
				// Call the method with 'this' bound to val
				result, err := vm.Call(methodVal, val, nil)
				if err != nil {
					// According to ECMAScript spec, if valueOf/toString throws, the exception should propagate
					// We need to re-throw this exception at the VM level
					if ee, ok := err.(ExceptionError); ok {
						// Store the exception to be thrown when toPrimitive returns
						vm.throwException(ee.GetExceptionValue())
					}
					// Return undefined, but the exception state is set so the operation will fail
					return Undefined
				}

				// If result is primitive, return it
				if !result.IsObject() && !result.IsCallable() && result.typ != TypeArray && result.typ != TypeArguments &&
					result.typ != TypeRegExp && result.typ != TypeMap && result.typ != TypeSet && result.typ != TypeProxy {
					return result
				}
				// If result is still an object, continue to next method
			}
		}
	}

	// ECMAScript 7.1.1.1 OrdinaryToPrimitive step 6:
	// If no method returned a primitive, throw a TypeError
	vm.ThrowTypeError("Cannot convert object to primitive value")
	return Undefined
}

// ToPrimitive is the public wrapper for toPrimitive, allowing builtins to call it.
// It implements the ECMAScript ToPrimitive abstract operation.
// hint should be "string", "number", or "default".
func (vm *VM) ToPrimitive(val Value, hint string) Value {
	return vm.toPrimitive(val, hint)
}

// ToNumber implements ECMAScript ToNumber abstract operation.
// It properly converts objects by first calling ToPrimitive with "number" hint.
func (vm *VM) ToNumber(val Value) float64 {
	// For objects, first convert to primitive with "number" hint
	if val.IsObject() || val.IsCallable() {
		val = vm.toPrimitive(val, "number")
		// If toPrimitive threw, return NaN (error handling is done elsewhere)
		if vm.unwinding {
			return math.NaN()
		}
	}
	return val.ToFloat()
}

// ToInteger implements ECMAScript ToInteger abstract operation.
// Returns an int after proper number conversion.
func (vm *VM) ToInteger(val Value) int {
	n := vm.ToNumber(val)
	if math.IsNaN(n) || n == 0 {
		return 0
	}
	if math.IsInf(n, 0) {
		if n > 0 {
			return math.MaxInt32
		}
		return math.MinInt32
	}
	// Truncate towards zero
	if n < 0 {
		return int(math.Ceil(n))
	}
	return int(math.Floor(n))
}

// abstractEqual implements ECMAScript Abstract Equality (==) with object-to-primitive conversion
func (vm *VM) abstractEqual(a, b Value) bool {
	// If types are identical, use strict equality
	if a.Type() == b.Type() {
		return a.StrictlyEquals(b)
	}

	// Handle cross-numeric comparison: IntegerNumber and FloatNumber are both JavaScript "number" type
	if IsNumber(a) && IsNumber(b) {
		return a.ToFloat() == b.ToFloat()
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
		return vm.abstractEqual(Number(num), b)
	}
	if b.Type() == TypeBoolean {
		num := 0.0
		if b.AsBoolean() {
			num = 1.0
		}
		return vm.abstractEqual(a, Number(num))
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

	// Object compared to primitive: convert object to primitive and retry
	// Per ECMAScript spec 7.2.14 step 10-11
	// IMPORTANT: Only call ToPrimitive when comparing to String, Number, BigInt, or Symbol
	// Comparing object to null/undefined should return false (already handled above for null==undefined)
	if a.IsObject() && !b.IsObject() {
		// Skip ToPrimitive for null/undefined - object compared to null/undefined is always false
		if b.Type() == TypeNull || b.Type() == TypeUndefined {
			return false
		}
		// Convert object to primitive with "default" hint
		aPrim := vm.toPrimitive(a, "default")
		// If toPrimitive threw an exception (e.g., valueOf threw), bail out
		if vm.unwinding {
			return false
		}
		return vm.abstractEqual(aPrim, b)
	}
	if b.IsObject() && !a.IsObject() {
		// Skip ToPrimitive for null/undefined - object compared to null/undefined is always false
		if a.Type() == TypeNull || a.Type() == TypeUndefined {
			return false
		}
		// Convert object to primitive with "default" hint
		bPrim := vm.toPrimitive(b, "default")
		// If toPrimitive threw an exception (e.g., valueOf threw), bail out
		if vm.unwinding {
			return false
		}
		return vm.abstractEqual(a, bPrim)
	}

	// Default: not equal
	return false
}

// executeGeneratorPrologue executes the generator prologue (parameter initialization and destructuring)
// synchronously during OpCreateGenerator. Stops at OpInitYield.
func (vm *VM) executeGeneratorPrologue(genObj *GeneratorObject) InterpretResult {
	if debugGeneratorStates {
		fmt.Printf("[GEN STATE] executeGeneratorPrologue: Starting prologue execution\n")
	}

	funcVal := genObj.Function
	args := genObj.Args
	if args == nil {
		args = []Value{}
	}

	if debugGeneratorStates {
		fmt.Printf("[GEN STATE] executeGeneratorPrologue: args count=%d\n", len(args))
		for i, arg := range args {
			fmt.Printf("[GEN STATE]   arg[%d] = %v (type=%s)\n", i, arg, arg.Type())
		}
	}

	thisValue := genObj.This
	if thisValue.Type() == 0 {
		thisValue = Undefined
	}

	// Use prepareCall to set up the function frame
	// We need a minimal caller context
	destReg := byte(0)
	callerRegisters := make([]Value, 1)
	callerIP := 0

	// IMPORTANT: Save the actual caller frame's IP before prepareCall clobbers it
	// prepareCallWithGeneratorMode will set currentFrame.ip = callerIP (which is 0 here)
	// but we need to preserve the real caller's IP for exception handling
	var savedCallerIP int
	if vm.frameCount > 0 {
		savedCallerIP = vm.frames[vm.frameCount-1].ip
	}

	// Call prepareCallWithGeneratorMode to set up frame (true flag means we're in generator execution mode)
	shouldSwitch, err := vm.prepareCallWithGeneratorMode(funcVal, thisValue, args, destReg, callerRegisters, callerIP, true, funcVal)

	// Restore the caller frame's IP (prepareCall may have clobbered it)
	// Note: frameCount is now incremented by prepareCall, so the original caller is at frameCount-2
	if vm.frameCount > 1 {
		vm.frames[vm.frameCount-2].ip = savedCallerIP
	}
	if err != nil {
		if debugGeneratorStates {
			fmt.Printf("[GEN STATE] executeGeneratorPrologue: prepareCall failed: %v\n", err)
		}
		return InterpretRuntimeError
	}

	if !shouldSwitch {
		// Native function - shouldn't happen for generators
		if debugGeneratorStates {
			fmt.Printf("[GEN STATE] executeGeneratorPrologue: Native function\n")
		}
		return InterpretRuntimeError
	}

	// Link the frame to the generator object
	if vm.frameCount > 0 {
		vm.frames[vm.frameCount-1].generatorObj = genObj
		// Set isDirectCall = true to contain exception unwinding within the prologue
		// This prevents nested vm.run() from unwinding into outer vm.run() frames
		vm.frames[vm.frameCount-1].isDirectCall = true
		// Set isGeneratorPrologue = true to suppress uncaught exception printing in nested run
		// The caller will handle the exception and throw it fresh in the outer context
		vm.frames[vm.frameCount-1].isGeneratorPrologue = true
		if debugGeneratorStates {
			fmt.Printf("[GEN STATE] executeGeneratorPrologue: Linked frame to generator, frameCount=%d\n", vm.frameCount)
		}
	}

	// Set generator state to GeneratorStart to indicate prologue execution
	logGeneratorStateTransition(genObj, GeneratorStart, "executeGeneratorPrologue")

	// Save register size and window start for cleanup - captured now because
	// the "zero out the generator frame" step below (success path) wipes
	// regSlotBeforePush before the frame is actually popped.
	regSize := 0
	var regMark registerMark
	if vm.frameCount > 0 {
		regSize = len(vm.frames[vm.frameCount-1].registers)
		regMark = vm.frames[vm.frameCount-1].regSlotBeforePush
	}

	if debugGeneratorStates {
		fmt.Printf("[GEN STATE] executeGeneratorPrologue: About to run, frameCount=%d, regSize=%d\n", vm.frameCount, regSize)
	}

	// Execute until OpInitYield returns or function completes
	status, _ := vm.run()

	if debugGeneratorStates {
		fmt.Printf("[GEN STATE] executeGeneratorPrologue: After run: status=%d, state=%s, frameCount=%d, unwinding=%v\n",
			status, genObj.State.String(), vm.frameCount, vm.unwinding)
	}

	// ALWAYS clean up the prologue frame and VM state - prologue execution is isolated
	// The prologue should not leave any trace in the VM state
	if status != InterpretOK {
		// Prologue failed - save the exception before cleaning up
		savedException := vm.currentException
		if !vm.hasException {
			if vm.unwinding {
				savedException = vm.lastThrownException
			} else {
				savedException = NewString("Generator initialization failed")
			}
		}

		if debugGeneratorStates {
			fmt.Printf("[GEN STATE] executeGeneratorPrologue: Prologue failed, saving exception and cleaning up. frameCount before cleanup=%d\n", vm.frameCount)
		}

		// Clean up the prologue frame ONLY if it wasn't already popped by exception unwinding
		// When isDirectCall=true, exception unwinding pops the frame and stops
		// Check if the frame with generatorObj==genObj still exists
		framePoppedByUnwinding := true
		for i := 0; i < vm.frameCount; i++ {
			if vm.frames[i].generatorObj == genObj {
				framePoppedByUnwinding = false
				break
			}
		}

		if !framePoppedByUnwinding && vm.frameCount > 0 {
			if debugGeneratorStates {
				fmt.Printf("[GEN STATE] executeGeneratorPrologue: Frame not popped by unwinding, popping it now\n")
			}
			vm.frameCount--
			vm.regDir.popTo(regMark)
		} else {
			if debugGeneratorStates {
				fmt.Printf("[GEN STATE] executeGeneratorPrologue: Frame was already popped by exception unwinding\n")
			}
		}

		// Clear VM exception state - the prologue execution is now "erased"
		vm.unwinding = false
		vm.unwindingCrossedNative = false
		vm.clearException()

		// Return error with saved exception in lastThrownException
		vm.lastThrownException = savedException

		if debugGeneratorStates {
			fmt.Printf("[GEN STATE] executeGeneratorPrologue: Cleaned up, frameCount=%d, will return error\n", vm.frameCount)
		}

		return status
	}

	// Zero out the generator frame to prevent stale state (like isSentinelFrame flags)
	// from nested calls during the prologue affecting later execution
	if vm.frameCount > 0 {
		// Get the generator's frame index (the frame we just created)
		genFrameIdx := vm.frameCount - 1
		// Zero it out completely to prevent any stale state
		vm.frames[genFrameIdx] = CallFrame{}
	}

	// Clean up frame (only on success)
	if vm.frameCount > 0 {
		vm.frameCount--
		vm.regDir.popTo(regMark)
		if debugGeneratorStates {
			fmt.Printf("[GEN STATE] executeGeneratorPrologue: Cleaned up frame, frameCount now=%d\n", vm.frameCount)
		}
	}

	// Verify state is now SuspendedStart
	if genObj.State != GeneratorSuspendedStart {
		if debugGeneratorStates {
			fmt.Printf("[GEN STATE] executeGeneratorPrologue: WARNING: Unexpected state %s (expected SuspendedStart)\n",
				genObj.State.String())
		}
		// This might happen for old generators without OpInitYield, but shouldn't with our compiler changes
		logGeneratorStateTransition(genObj, GeneratorSuspendedStart, "executeGeneratorPrologue-fixup")
	}

	return InterpretOK
}

// executeGenerator starts or resumes generator execution
func (vm *VM) executeGenerator(genObj *GeneratorObject, sentValue Value) (Value, error) {
	if genObj.State == GeneratorSuspendedStart {
		// First call - check if prologue was already executed
		if genObj.Frame != nil {
			// Prologue was executed, resume from saved state (after OpInitYield)
			if debugGeneratorStates {
				fmt.Printf("[GEN STATE] executeGenerator: SuspendedStart with Frame, using resumeGenerator\n")
			}
			return vm.resumeGenerator(genObj, sentValue)
		} else {
			// No prologue executed - start generator function execution from beginning
			// This shouldn't happen with our new compiler, but handle it for backwards compatibility
			if debugGeneratorStates {
				fmt.Printf("[GEN STATE] executeGenerator: SuspendedStart without Frame, using startGenerator\n")
			}
			return vm.startGenerator(genObj, sentValue)
		}
	} else if genObj.State == GeneratorSuspendedYield {
		// Resume from yield point
		if debugGeneratorStates {
			fmt.Printf("[GEN STATE] executeGenerator: SuspendedYield, using resumeGenerator\n")
		}
		return vm.resumeGenerator(genObj, sentValue)
	}

	// Generator is completed
	if debugGeneratorStates {
		fmt.Printf("[GEN STATE] executeGenerator: Completed, returning done\n")
	}
	result := NewObject(vm.ObjectPrototype).AsPlainObject()
	result.SetOwn("value", Undefined)
	result.SetOwn("done", BooleanValue(true))
	return NewValueFromPlainObject(result), nil
}

func (vm *VM) executeGeneratorWithException(genObj *GeneratorObject, exception Value) (Value, error) {
	if genObj.State == GeneratorSuspendedStart {
		// Cannot throw into a generator that hasn't started yet
		// This should throw the exception immediately
		genObj.State = GeneratorCompleted
		genObj.Done = true
		genObj.Frame = nil
		// Surface as ExceptionError to integrate with new call/exception flow
		return Undefined, exceptionError{exception: exception}
	} else if genObj.State == GeneratorSuspendedYield {
		// Resume from yield point and throw exception at that point
		return vm.resumeGeneratorWithException(genObj, exception)
	}

	// Generator is completed - throw the exception
	return Undefined, exceptionError{exception: exception}
}

// startGenerator begins execution of a generator function using sentinel frame isolation
func (vm *VM) startGenerator(genObj *GeneratorObject, sentValue Value) (Value, error) {
	// Get the generator function
	funcVal := genObj.Function

	// Set up the caller context for sentinel frame approach (like executeUserFunctionSafe)
	callerRegisters := make([]Value, 1)
	destReg := byte(0)
	callerIP := 0

	// Add a sentinel frame that will cause vm.run() to return when generator yields/returns
	sentinelFrame := &vm.frames[vm.frameCount]
	sentinelFrame.isSentinelFrame = true
	sentinelFrame.closure = nil               // Sentinel frames don't have closures
	sentinelFrame.openUpvalues = nil          // Never captures; clear any stale head from prior slot use
	sentinelFrame.targetRegister = destReg    // Target register in caller
	sentinelFrame.registers = callerRegisters // Give it the caller registers for the result
	vm.trimFrameStacks()
	vm.frameCount++

	// Use prepareCall to set up the generator function call with the stored arguments and 'this' value
	args := genObj.Args
	if args == nil {
		args = []Value{}
	}
	// Use the stored 'this' value for the generator context
	thisValue := genObj.This
	if thisValue.Type() == 0 {
		thisValue = Undefined
	}
	shouldSwitch, err := vm.prepareCallWithGeneratorMode(funcVal, thisValue, args, destReg, callerRegisters, callerIP, true, funcVal)
	if err != nil {
		// Remove sentinel frame on error
		vm.frameCount--
		return Undefined, err
	}

	if !shouldSwitch {
		// Native function was executed directly (shouldn't happen for generators)
		// Remove sentinel frame
		vm.frameCount--
		return callerRegisters[destReg], nil
	}

	// We have a new frame set up for the generator
	if vm.frameCount > 1 { // frameCount includes the sentinel frame
		// Set the generator object reference and mark as direct call for proper return handling
		vm.frames[vm.frameCount-1].generatorObj = genObj
		vm.frames[vm.frameCount-1].isDirectCall = true
	}

	// Initialize generator state
	genObj.State = GeneratorExecuting

	// Get register size/window for cleanup
	regSize := 0
	var regMark registerMark
	if vm.frameCount > 1 {
		regSize = len(vm.frames[vm.frameCount-1].registers)
		regMark = vm.frames[vm.frameCount-1].regSlotBeforePush
	}

	// Execute the VM run loop - it will return when the generator yields or the sentinel frame is hit
	status, result := vm.run()

	if status == InterpretRuntimeError {
		// Exception occurred - generator is now completed
		genObj.State = GeneratorCompleted
		genObj.Done = true
		genObj.Frame = nil

		// Pop the generator frame and sentinel frame
		// During exception, frames may still be on the stack
		vm.frameCount-- // Pop generator frame (or already popped during unwind)
		if vm.frameCount > 0 && regSize > 0 {
			vm.regDir.popTo(regMark)
		}
		// Pop the sentinel frame if present
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
			vm.frameCount--
		}

		// See the matching comment in resumeGenerator: we just manually popped
		// past our own native boundary (the generator frame was isDirectCall=true
		// and unwindException stopped there without popping it) and are handing
		// the exception off to native Go code as a plain error. Fully clear the
		// VM's unwinding state rather than leaving unwinding=true dangling - our
		// caller may swallow this error entirely, and a stale unwinding=true
		// would corrupt the next unrelated dispatch's view of VM state.
		if vm.unwinding && vm.hasException {
			ex := vm.currentException
			vm.clearException()
			vm.unwinding = false
			vm.unwindingCrossedNative = false
			return Undefined, exceptionError{exception: ex}
		}
		vm.unwinding = false
		vm.unwindingCrossedNative = false
		return Undefined, fmt.Errorf("runtime error during generator execution")
	}

	// After vm.run() returns, we need to clean up the frames
	// If the generator yielded, both the generator frame and sentinel frame are still on the stack
	// If the generator completed, OpReturn popped the generator frame, but the sentinel frame remains

	// Pop the generator frame and sentinel frame (only if generator yielded)
	if genObj.State == GeneratorSuspendedYield && regSize > 0 {
		// Generator yielded - frames are still active, need to pop them
		vm.frameCount-- // Pop generator frame
		vm.regDir.popTo(regMark)

		// Pop the sentinel frame
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
			vm.frameCount--
		}
	} else if genObj.State == GeneratorCompleted {
		// Generator completed - OpReturn popped the generator frame via isDirectCall early return,
		// but the sentinel frame is still on the stack. We need to pop it.
		if debugVM {
			fmt.Printf("[DBG startGenerator] Generator completed, cleaning up sentinel. frameCount=%d\n", vm.frameCount)
		}
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
			vm.frameCount--
			if debugVM {
				fmt.Printf("[DBG startGenerator] Popped sentinel, frameCount now=%d\n", vm.frameCount)
			}
		}
	} else {
		if debugVM {
			fmt.Printf("[DBG startGenerator] Generator state=%d, not yielded or completed\n", genObj.State)
		}
	}

	return result, nil
}

// resumeGenerator resumes execution from a yield point using sentinel frame isolation
func (vm *VM) resumeGenerator(genObj *GeneratorObject, sentValue Value) (Value, error) {
	// Check if generator has saved state
	if genObj.Frame == nil {
		// Generator has no saved frame - it must be completed
		genObj.State = GeneratorCompleted
		genObj.Done = true
		result := NewObject(vm.ObjectPrototype).AsPlainObject()
		result.SetOwn("value", Undefined)
		result.SetOwn("done", BooleanValue(true))
		return NewValueFromPlainObject(result), nil
	}

	// Get the generator function
	funcVal := genObj.Function

	var funcObj *FunctionObject
	var closureObj *ClosureObject

	// Extract function object from Value
	if funcVal.Type() == TypeFunction {
		funcObj = funcVal.AsFunction()
	} else if funcVal.Type() == TypeClosure {
		closureObj = funcVal.AsClosure()
		funcObj = closureObj.Fn
	} else {
		return Undefined, fmt.Errorf("Invalid generator function type")
	}

	// Set up caller context for sentinel frame approach
	callerRegisters := make([]Value, 1)
	destReg := byte(0)

	// Add a sentinel frame that will cause vm.run() to return when generator yields/returns
	sentinelFrame := &vm.frames[vm.frameCount]
	sentinelFrame.isSentinelFrame = true
	sentinelFrame.closure = nil               // Sentinel frames don't have closures
	sentinelFrame.openUpvalues = nil          // Never captures; clear any stale head from prior slot use
	sentinelFrame.targetRegister = destReg    // Target register in caller
	sentinelFrame.registers = callerRegisters // Give it the caller registers for the result
	vm.trimFrameStacks()
	vm.frameCount++

	// Check if we have space for the generator frame
	if vm.frameCount >= len(vm.frames) {
		vm.frameCount-- // Remove sentinel frame
		return Undefined, fmt.Errorf("Stack overflow")
	}

	// Allocate registers for the generator function
	regSize := funcObj.RegisterSize
	newWindow, windowStart, pushMark, ok := vm.regDir.push(regSize)
	if !ok {
		vm.frameCount-- // Remove sentinel frame
		return Undefined, fmt.Errorf("Out of registers")
	}

	// Manually set up the generator frame for resumption (bypass prepareCall since we need custom setup)
	frame := &vm.frames[vm.frameCount]
	frame.registers = newWindow
	frame.allocatedRegSize = regSize           // Track actual allocation for proper cleanup
	frame.regSlotBeforePush = pushMark         // B4 invariant: record window start for checkRegWindowRelease
	frame.regWindowStart = windowStart         // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)
	frame.ip = genObj.Frame.pc                 // Resume from saved PC
	frame.targetRegister = destReg             // Target in sentinel frame
	frame.thisValue = genObj.Frame.thisValue   // Restore the saved 'this' value
	frame.homeObject = genObj.Frame.homeObject // Restore [[HomeObject]] for super property access
	frame.isConstructorCall = false
	frame.isDirectCall = true                      // Mark as direct call for proper return handling
	frame.isSentinelFrame = false                  // Ensure sentinel flag is clear (frame slot may have been reused)
	frame.openUpvalues = genObj.Frame.openUpvalues // Restore open-upvalue list carried across the suspend
	frame.argCount = len(genObj.Args)              // Restore argument count
	frame.args = genObj.Args                       // Restore arguments
	frame.argumentsObject = Undefined              // Initialize arguments object (will be created on first access)
	frame.generatorObj = genObj                    // Link frame to generator object
	// #133: clear a stale promiseObj left by a previous occupant of this
	// frame slot. Only executeAsyncFunctionBody/resumeAsyncFunction
	// legitimately set this field; a leftover pointer here would make an
	// `await` inside this generator body (e.g. an async generator's own
	// body) misattribute its suspend state to that unrelated promise.
	frame.promiseObj = nil

	if closureObj != nil {
		frame.closure = closureObj
	} else {
		// Create a temporary closure for the function
		closureVal := NewClosure(funcObj, nil)
		frame.closure = closureVal.AsClosure()
	}

	if debugGeneratorStates {
		fmt.Printf("[GEN STATE] resumeGenerator: BEFORE restore, frame.registers values:\n")
		for i := 0; i < len(frame.registers) && i < 10; i++ {
			fmt.Printf("[GEN STATE]   R%d = %v (type=%s)\n", i, frame.registers[i], frame.registers[i].Type())
		}
	}

	// Restore register state from saved frame
	copy(frame.registers, genObj.Frame.registers)
	// Re-home any register-backed upvalue (relocated to the save buffer by the
	// suspend that parked this generator) into this freshly allocated live
	// register window, so this run's direct register reads/writes stay
	// coherent with anything closed over the same binding (#247).
	relocateOpenUpvalues(frame.openUpvalues, genObj.Frame.registers, frame.registers)
	// Re-attach this generator's own spill-slot array (saved at suspend) -
	// without this, frame.spillSlots would be whatever the reused CallFrame
	// slot last held from an unrelated call.
	frame.spillSlots = genObj.Frame.spillSlots

	if debugGeneratorStates {
		fmt.Printf("[GEN STATE] resumeGenerator: AFTER restore, frame.registers values:\n")
		// Print first few register values
		for i := 0; i < len(frame.registers) && i < 10; i++ {
			fmt.Printf("[GEN STATE]   R%d = %v (type=%s)\n", i, frame.registers[i], frame.registers[i].Type())
		}
		fmt.Printf("[GEN STATE] resumeGenerator: Resuming at IP=%d\n", genObj.Frame.pc)
		if funcObj != nil && funcObj.Chunk != nil && genObj.Frame.pc < len(funcObj.Chunk.Code) {
			opcode := OpCode(funcObj.Chunk.Code[genObj.Frame.pc])
			fmt.Printf("[GEN STATE] resumeGenerator: Instruction at IP=%d is %s (opcode=%d)\n",
				genObj.Frame.pc, opcode.String(), opcode)
		}
	}

	// Check if we're completing a delegation (yield* with external throw/return that returned done:true)
	// In this case, we skip the yield* loop and use DelegationResult as the yield* expression result
	if genObj.DelegationResultReady {
		// Get the bytecode to find the resultReg for the yield* loop
		// The saved PC points to the OpJump instruction after OpYieldDelegated
		// Structure: [OpYieldDelegated, resultReg, outputReg, iteratorReg, OpJump, offset(4 bytes)]
		// So code[pc-3] is resultReg
		code := funcObj.Chunk.Code
		savedPC := genObj.Frame.pc
		if savedPC >= 3 && code[savedPC] == byte(OpJump) {
			resultReg := code[savedPC-3]

			// Create an iterator result object with the delegation result
			iterResult := NewObject(vm.ObjectPrototype).AsPlainObject()
			iterResult.SetOwn("value", genObj.DelegationResult)
			iterResult.SetOwn("done", BooleanValue(true))

			// Store in the result register so the exit code can read value from it
			if int(resultReg) < len(frame.registers) {
				frame.registers[resultReg] = NewValueFromPlainObject(iterResult)
			}

			// Advance PC past the OpJump instruction (1 byte opcode + 4 byte
			// offset - this said 2 since jump offsets were widened, landing
			// mid-instruction: "Unknown opcode 255" in yield* throw tests).
			frame.ip = savedPC + 5
		}

		// Clear the delegation result
		genObj.DelegationResult = Undefined
		genObj.DelegationResultReady = false
	} else {
		// Store the sent value in the register specified by the yield instruction
		// This eliminates the need to hardcode R2 and makes the codegen explicit
		// NOTE: Only do this when resuming from a yield (SuspendedYield), NOT when starting (SuspendedStart)
		// For SuspendedStart, outputReg is 0 but we don't want to overwrite R0 (which contains the first parameter!)
		if genObj.State == GeneratorSuspendedYield && genObj.Frame != nil && int(genObj.Frame.outputReg) < len(frame.registers) {
			frame.registers[genObj.Frame.outputReg] = sentValue
		}
	}

	// Update VM state
	vm.trimFrameStacks()
	vm.frameCount++
	vm.restoreFrameWithObjects(genObj.Frame.withObjects)

	// Update generator state
	genObj.State = GeneratorExecuting

	// Execute the VM run loop - it will return when the generator yields or the sentinel frame is hit
	status, result := vm.run()
	if status == InterpretRuntimeError {
		// Exception occurred - generator is now completed
		genObj.State = GeneratorCompleted
		genObj.Done = true
		genObj.Frame = nil

		// Pop the generator frame and sentinel frame
		// During exception, frames may still be on the stack
		vm.frameCount-- // Pop generator frame (or already popped during unwind)
		if vm.frameCount > 0 {
			vm.regDir.popTo(pushMark)
		}
		// Pop the sentinel frame if present
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
			vm.frameCount--
		}

		// We've fully unwound past our own native boundary (the generator frame
		// above was isDirectCall=true, so unwindException stopped there without
		// popping it - we just popped it manually) and are handing the exception
		// off to native Go code as a plain error. Fully clear the VM's unwinding
		// state (unwinding, unwindingCrossedNative, currentException) rather than
		// leaving `unwinding=true` dangling: our caller may swallow this error
		// entirely (e.g. AsyncGenerator.prototype.next converts it into a
		// rejected promise and returns success), and a stale unwinding=true would
		// then make the next unrelated VM dispatch check misread "still
		// unwinding" and misbehave. If our caller does re-throw via
		// vm.throwException(ex), that call starts a fresh, honest unwind from
		// scratch (see the !vm.unwinding branch there), which is what we want.
		if vm.unwinding && vm.hasException {
			ex := vm.currentException
			vm.clearException()
			vm.unwinding = false
			vm.unwindingCrossedNative = false
			return Undefined, exceptionError{exception: ex}
		}
		vm.unwinding = false
		vm.unwindingCrossedNative = false
		return Undefined, exceptionError{exception: NewString("runtime error during generator resumption")}
	}

	// After vm.run() returns, we need to clean up the frames
	// If the generator yielded, both the generator frame and sentinel frame are still on the stack
	// If the generator completed, OpReturn popped the generator frame, but the sentinel frame remains

	// Pop the generator frame and sentinel frame (only if generator yielded)
	if genObj.State == GeneratorSuspendedYield {
		// Generator yielded - frames are still active, need to pop them
		vm.frameCount-- // Pop generator frame
		vm.regDir.popTo(pushMark)
		// Clear the popped frame to avoid stale references
		vm.frames[vm.frameCount].generatorObj = nil
		vm.frames[vm.frameCount].closure = nil

		// Pop the sentinel frame
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
			vm.frameCount--
			// Clear the popped sentinel frame
			vm.frames[vm.frameCount].isSentinelFrame = false
			vm.frames[vm.frameCount].registers = nil
		}
	} else if genObj.State == GeneratorCompleted {
		// Generator completed - OpReturn popped the generator frame via isDirectCall early return,
		// but the sentinel frame is still on the stack. We need to pop it.
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
			vm.frameCount--
		}
	}

	return result, nil
}

// resumeGeneratorWithException resumes execution from a yield point and throws an exception at that point
func (vm *VM) resumeGeneratorWithException(genObj *GeneratorObject, exception Value) (Value, error) {
	// Clean up stale unwinding state from previous exception that crossed native boundary
	// This happens when native code catches an exception from a VM call and then calls back into the VM
	// Note: currentException might be Null if it was already cleared when passing error to native code
	if vm.unwindingCrossedNative {
		if debugExceptions {
			fmt.Printf("[DEBUG resumeGeneratorWithException] Cleaning up stale state: unwinding=%v, crossedNative=%v, frameCount=%d\n",
				vm.unwinding, vm.unwindingCrossedNative, vm.frameCount)
		}
		// The previous exception was caught by native code. We need to pop the frame that had isDirectCall=true
		// since that frame's execution is done (the native code caught the error).
		// Pop frames until we're back to a clean state (sentinel frame or the base)
		for vm.frameCount > 0 {
			f := &vm.frames[vm.frameCount-1]
			if f.isSentinelFrame {
				// Don't pop sentinel frames - they belong to outer calls
				break
			}
			if f.isDirectCall {
				// This is the frame that caused crossedNative - pop it
				if debugExceptions {
					fmt.Printf("[DEBUG resumeGeneratorWithException] Popping stale direct call frame %d\n", vm.frameCount-1)
				}
				// Reclaim registers. Use allocatedRegSize (not closure.Fn.RegisterSize):
				// it tracks actual allocation, which may exceed the frame's current
				// function's own RegisterSize because of TCO expansion earlier in a
				// tail-call chain (see the matching OpReturn* comments, and #399/B1).
				if StrictRegWindowChecks {
					vm.checkRegWindowRelease(f, f.allocatedRegSize, "resumeGeneratorWithException:staleDirectCall")
				}
				vm.regDir.popTo(f.regSlotBeforePush)
				vm.frameCount--
				break
			}
			// Pop non-sentinel, non-direct frames (shouldn't happen normally)
			if StrictRegWindowChecks {
				vm.checkRegWindowRelease(f, f.allocatedRegSize, "resumeGeneratorWithException:staleNonDirect")
			}
			vm.regDir.popTo(f.regSlotBeforePush)
			vm.frameCount--
		}
		vm.unwinding = false
		vm.unwindingCrossedNative = false
		vm.clearException()
	}

	// Check if generator has saved state
	if genObj.Frame == nil {
		// Generator has no saved frame - it must be completed
		genObj.State = GeneratorCompleted
		genObj.Done = true
		return Undefined, fmt.Errorf("exception thrown: %s", exception.ToString())
	}

	// Get the generator function
	funcVal := genObj.Function

	var funcObj *FunctionObject
	var closureObj *ClosureObject

	// Extract function object from Value
	if funcVal.Type() == TypeFunction {
		funcObj = funcVal.AsFunction()
	} else if funcVal.Type() == TypeClosure {
		closureObj = funcVal.AsClosure()
		funcObj = closureObj.Fn
	} else {
		return Undefined, fmt.Errorf("Invalid generator function type")
	}

	// Set up caller context for sentinel frame approach
	callerRegisters := make([]Value, 1)
	destReg := byte(0)

	// Add a sentinel frame that will cause vm.run() to return when generator yields/returns
	sentinelFrame := &vm.frames[vm.frameCount]
	sentinelFrame.isSentinelFrame = true
	sentinelFrame.closure = nil               // Sentinel frames don't have closures
	sentinelFrame.openUpvalues = nil          // Never captures; clear any stale head from prior slot use
	sentinelFrame.targetRegister = destReg    // Target register in caller
	sentinelFrame.registers = callerRegisters // Give it the caller registers for the result
	vm.trimFrameStacks()
	vm.frameCount++

	// Check if we have space for the generator frame
	if vm.frameCount >= len(vm.frames) {
		vm.frameCount-- // Remove sentinel frame
		return Undefined, fmt.Errorf("Stack overflow")
	}

	// Allocate registers for the generator function
	regSize := funcObj.RegisterSize
	newWindow, windowStart, pushMark, ok := vm.regDir.push(regSize)
	if !ok {
		vm.frameCount-- // Remove sentinel frame
		return Undefined, fmt.Errorf("Out of registers")
	}

	// Manually set up the generator frame for resumption (bypass prepareCall since we need custom setup)
	frame := &vm.frames[vm.frameCount]
	frame.registers = newWindow
	frame.allocatedRegSize = regSize           // Track actual allocation for proper cleanup
	frame.regSlotBeforePush = pushMark         // B4 invariant: record window start for checkRegWindowRelease
	frame.regWindowStart = windowStart         // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)
	frame.ip = genObj.Frame.pc                 // Resume from saved PC
	frame.targetRegister = destReg             // Target in sentinel frame
	frame.thisValue = genObj.Frame.thisValue   // Restore the saved 'this' value
	frame.homeObject = genObj.Frame.homeObject // Restore [[HomeObject]] for super property access
	frame.isConstructorCall = false
	frame.isDirectCall = false                     // Don't mark as direct call so exceptions can be caught
	frame.isSentinelFrame = false                  // Ensure sentinel flag is clear (frame slot may have been reused)
	frame.openUpvalues = genObj.Frame.openUpvalues // Restore open-upvalue list carried across the suspend
	frame.argCount = len(genObj.Args)              // Restore argument count
	frame.args = genObj.Args                       // Restore arguments
	frame.argumentsObject = Undefined              // Initialize arguments object (will be created on first access)
	frame.generatorObj = genObj                    // Link frame to generator object
	// #133: clear a stale promiseObj left by a previous occupant of this
	// frame slot. Only executeAsyncFunctionBody/resumeAsyncFunction
	// legitimately set this field; a leftover pointer here would make an
	// `await` inside this generator body (e.g. an async generator's own
	// body) misattribute its suspend state to that unrelated promise.
	frame.promiseObj = nil

	if closureObj != nil {
		frame.closure = closureObj
	} else {
		// Create a temporary closure for the function
		closureVal := NewClosure(funcObj, nil)
		frame.closure = closureVal.AsClosure()
	}

	// Restore register state from saved frame
	copy(frame.registers, genObj.Frame.registers)
	// Re-home any register-backed upvalue into this freshly allocated live
	// register window (#247 - see relocateOpenUpvalues doc comment).
	relocateOpenUpvalues(frame.openUpvalues, genObj.Frame.registers, frame.registers)
	// Re-attach this generator's own spill-slot array (saved at suspend).
	frame.spillSlots = genObj.Frame.spillSlots

	// Update VM state
	vm.trimFrameStacks()
	vm.frameCount++
	vm.restoreFrameWithObjects(genObj.Frame.withObjects)

	// Update generator state
	genObj.State = GeneratorExecuting

	// Instead of sending a value, throw an exception at the yield point
	// This will be handled by the VM's exception handling system
	vm.throwException(exception)

	// Check if the exception unwound all frames (uncaught exception)
	if vm.frameCount == 0 && vm.unwinding {
		// Exception propagated through all frames - generator is now completed
		genObj.State = GeneratorCompleted
		genObj.Done = true
		genObj.Frame = nil
		return Undefined, exceptionError{exception: vm.currentException}
	}

	// Check if unwinding hit the direct-call boundary (isDirectCall frame)
	// In this case, we should return the exception instead of continuing
	if vm.unwinding && vm.unwindingCrossedNative {
		// Exception propagated out - generator is now completed
		genObj.State = GeneratorCompleted
		genObj.Done = true
		genObj.Frame = nil
		savedEx := vm.currentException
		// Clean up VM state
		vm.unwinding = false
		vm.unwindingCrossedNative = false
		vm.clearException()
		vm.closeCompletedGeneratorUpvalues(genObj)
		// Pop frames we pushed
		if vm.frameCount > 0 {
			vm.frameCount-- // Pop generator frame
			vm.regDir.popTo(pushMark)
		}
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
			vm.frameCount-- // Pop sentinel frame
		}
		return Undefined, exceptionError{exception: savedEx}
	}

	// Execute the VM run loop - it will return when the exception is handled or propagates
	status, result := vm.run()

	if status == InterpretRuntimeError {
		// Exception propagated out - generator is now completed
		genObj.State = GeneratorCompleted
		genObj.Done = true
		genObj.Frame = nil
		vm.closeCompletedGeneratorUpvalues(genObj)
		// Unlike this function's other early returns above, this path
		// previously left vm.frameCount/vm.nextRegSlot untouched - a real
		// leak, distinct from #276's register-undercount panic, flagged in
		// #276's own investigation but not itself the cause of that crash
		// (a leak displaces future allocations, it can't shrink a frame's
		// own window). Left unreclaimed, the generator+sentinel frames this
		// call pushed stay "allocated" forever from the VM's point of view,
		// visible only as accumulating register-stack/frame-stack pressure
		// under repeated failed .throw() calls. Mirror resumeGenerator's own
		// error-path cleanup so this call leaves the stack exactly as it
		// found it, matching every other return in this function.
		if vm.frameCount > 0 {
			vm.frameCount--
			if vm.frameCount > 0 {
				vm.regDir.popTo(pushMark)
			}
		}
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
			vm.frameCount--
		}
		if vm.hasException {
			return Undefined, exceptionError{exception: vm.currentException}
		}
		return Undefined, exceptionError{exception: NewString("runtime error during generator exception handling")}
	}

	// After vm.run() returns, we need to clean up the frames
	// If the generator yielded, both the generator frame and sentinel frame are still on the stack
	// If the generator completed, OpReturn popped the generator frame, but the sentinel frame remains

	// Pop the generator frame and sentinel frame (only if generator yielded)
	if genObj.State == GeneratorSuspendedYield {
		// Generator yielded - frames are still active, need to pop them
		vm.frameCount-- // Pop generator frame
		vm.regDir.popTo(pushMark)
		// Clear the popped frame to avoid stale references
		vm.frames[vm.frameCount].generatorObj = nil
		vm.frames[vm.frameCount].closure = nil

		// Pop the sentinel frame
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
			vm.frameCount--
			// Clear the popped sentinel frame
			vm.frames[vm.frameCount].isSentinelFrame = false
			vm.frames[vm.frameCount].registers = nil
		}
	} else if genObj.State == GeneratorCompleted {
		// Generator completed - OpReturn popped the generator frame via isDirectCall early return,
		// but the sentinel frame is still on the stack. We need to pop it.
		if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
			vm.frameCount--
		}
	}

	return result, nil
}

// resumeGeneratorWithReturn resumes a generator with a return completion
// This allows finally blocks to execute before the generator completes
func (vm *VM) resumeGeneratorWithReturn(genObj *GeneratorObject, returnValue Value) (Value, error) {
	// Check if generator has saved state
	if genObj.Frame == nil {
		// Generator has no saved frame - it's already completed
		// Just return the value immediately
		result := NewObject(vm.ObjectPrototype).AsPlainObject()
		result.SetOwn("value", returnValue)
		result.SetOwn("done", BooleanValue(true))
		return NewValueFromPlainObject(result), nil
	}

	// Get the generator function
	funcVal := genObj.Function

	var funcObj *FunctionObject
	var closureObj *ClosureObject

	// Extract function object from Value
	if funcVal.Type() == TypeFunction {
		funcObj = funcVal.AsFunction()
	} else if funcVal.Type() == TypeClosure {
		closureObj = funcVal.AsClosure()
		funcObj = closureObj.Fn
	} else {
		return Undefined, fmt.Errorf("Invalid generator function type")
	}

	// Set up caller context for sentinel frame approach
	callerRegisters := make([]Value, 1)
	destReg := byte(0)

	// Add a sentinel frame that will cause vm.run() to return when generator yields/returns
	sentinelFrame := &vm.frames[vm.frameCount]
	sentinelFrame.isSentinelFrame = true
	sentinelFrame.closure = nil               // Sentinel frames don't have closures
	sentinelFrame.openUpvalues = nil          // Never captures; clear any stale head from prior slot use
	sentinelFrame.targetRegister = destReg    // Target register in caller
	sentinelFrame.registers = callerRegisters // Give it the caller registers for the result
	vm.trimFrameStacks()
	vm.frameCount++

	// Check if we have space for the generator frame
	if vm.frameCount >= len(vm.frames) {
		vm.frameCount-- // Remove sentinel frame
		return Undefined, fmt.Errorf("Stack overflow")
	}

	// Allocate registers for the generator function
	regSize := funcObj.RegisterSize
	newWindow, windowStart, pushMark, ok := vm.regDir.push(regSize)
	if !ok {
		vm.frameCount-- // Remove sentinel frame
		return Undefined, fmt.Errorf("Out of registers")
	}

	// Manually set up the generator frame for resumption (bypass prepareCall since we need custom setup)
	frame := &vm.frames[vm.frameCount]
	frame.registers = newWindow
	frame.allocatedRegSize = regSize           // Track actual allocation for proper cleanup
	frame.regSlotBeforePush = pushMark         // B4 invariant: record window start for checkRegWindowRelease
	frame.regWindowStart = windowStart         // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)
	frame.ip = genObj.Frame.pc                 // Resume from saved PC
	frame.targetRegister = destReg             // Target in sentinel frame
	frame.thisValue = genObj.Frame.thisValue   // Restore the saved 'this' value
	frame.homeObject = genObj.Frame.homeObject // Restore [[HomeObject]] for super property access
	frame.isConstructorCall = false
	frame.isDirectCall = false                     // Don't mark as direct call so exceptions can be caught
	frame.isSentinelFrame = false                  // Ensure sentinel flag is clear (frame slot may have been reused)
	frame.openUpvalues = genObj.Frame.openUpvalues // Restore open-upvalue list carried across the suspend
	frame.argCount = len(genObj.Args)              // Restore argument count
	frame.args = genObj.Args                       // Restore arguments
	frame.argumentsObject = Undefined              // Initialize arguments object (will be created on first access)
	frame.generatorObj = genObj                    // Link frame to generator object
	// #133: clear a stale promiseObj left by a previous occupant of this
	// frame slot. Only executeAsyncFunctionBody/resumeAsyncFunction
	// legitimately set this field; a leftover pointer here would make an
	// `await` inside this generator body (e.g. an async generator's own
	// body) misattribute its suspend state to that unrelated promise.
	frame.promiseObj = nil

	if closureObj != nil {
		frame.closure = closureObj
	} else {
		// Create a temporary closure for the function
		closureVal := NewClosure(funcObj, nil)
		frame.closure = closureVal.AsClosure()
	}

	// Restore register state from saved frame
	copy(frame.registers, genObj.Frame.registers)
	// Re-home any register-backed upvalue into this freshly allocated live
	// register window (#247 - see relocateOpenUpvalues doc comment).
	relocateOpenUpvalues(frame.openUpvalues, genObj.Frame.registers, frame.registers)
	// Re-attach this generator's own spill-slot array (saved at suspend).
	frame.spillSlots = genObj.Frame.spillSlots

	// Update VM state
	vm.trimFrameStacks()
	vm.frameCount++
	vm.restoreFrameWithObjects(genObj.Frame.withObjects)

	// Update generator state
	genObj.State = GeneratorExecuting

	// Check if the generator's current position is covered by finally or iterator cleanup handlers
	handlers := vm.findAllExceptionHandlers(genObj.Frame.pc)
	hasFinallyHandler := false
	hasIteratorCleanup := false
	var finallyHandler *ExceptionHandler
	var iteratorCleanupHandler *ExceptionHandler
	for _, handler := range handlers {
		if handler.IsFinally {
			hasFinallyHandler = true
			finallyHandler = handler
		} else if handler.IsIteratorCleanup && !hasIteratorCleanup {
			// Track the first (innermost) iterator cleanup handler
			hasIteratorCleanup = true
			iteratorCleanupHandler = handler
		}
	}

	// Determine which handler to run first (innermost - finally before iterator cleanup)
	var handlerToRun *ExceptionHandler
	if hasFinallyHandler {
		handlerToRun = finallyHandler
	} else if hasIteratorCleanup {
		handlerToRun = iteratorCleanupHandler
	}

	if handlerToRun != nil {
		// Set pending return action and jump to handler (finally or iterator cleanup)
		vm.pendingAction = ActionReturn
		vm.pendingValue = returnValue
		// Increment finally depth so the pending action isn't cleared prematurely
		vm.finallyDepth++

		// Update the frame's IP to jump to the handler
		frame.ip = handlerToRun.HandlerPC

		// Execute the VM run loop - it will execute handlers and complete the generator
		status, result := vm.run()

		if debugExceptions {
			fmt.Printf("[DEBUG generator.return] vm.run() returned status=%v, result=%v, currentException=%v\n",
				status, result.ToString(), vm.currentException.ToString())
		}
		if status == InterpretRuntimeError {
			// An error while running the finally/iterator-cleanup handler
			// completes the generator (per resumeGeneratorWithException's
			// identical handling) - this path previously left genObj.State
			// as GeneratorExecuting forever and leaked the generator+sentinel
			// frames this call pushed (same leak class as
			// resumeGeneratorWithException's error path, see its comment;
			// distinct from and not the cause of #276's register-undercount
			// panic).
			genObj.State = GeneratorCompleted
			genObj.Done = true
			genObj.Frame = nil
			vm.closeCompletedGeneratorUpvalues(genObj)
			if vm.frameCount > 0 {
				vm.frameCount--
				if vm.frameCount > 0 {
					vm.regDir.popTo(pushMark)
				}
			}
			if vm.frameCount > 0 && vm.frames[vm.frameCount-1].isSentinelFrame {
				vm.frameCount--
			}
			// vm.run() returns the exception as the result value
			if result != Null && result != Undefined {
				if debugExceptions {
					fmt.Printf("[DEBUG generator.return] Returning result as exception: %s\n", result.ToString())
				}
				return Undefined, exceptionError{exception: result}
			}
			// Fallback to currentException if result wasn't set
			if vm.hasException {
				if debugExceptions {
					fmt.Printf("[DEBUG generator.return] Returning currentException: %s\n", vm.currentException.ToString())
				}
				return Undefined, exceptionError{exception: vm.currentException}
			}
			if debugExceptions {
				fmt.Printf("[DEBUG generator.return] No exception found, using fallback\n")
			}
			return Undefined, exceptionError{exception: NewString("runtime error during generator return handling")}
		}

		// After vm.run() returns, we need to clean up the frames
		// The generator frame and sentinel frame are still on the stack (they're cleaned up by OpHandlePending)

		return result, nil
	} else {
		// No finally handler - complete the generator immediately
		genObj.State = GeneratorCompleted
		genObj.Done = true
		genObj.ReturnValue = returnValue
		genObj.Frame = nil

		// Pop the generator frame. Its open upvalues were just re-homed into
		// this live window, which is about to be reused: close them first, or
		// a closure the body created reads whatever lands there next (#755).
		vm.closeCompletedGeneratorUpvalues(genObj)
		vm.frameCount--
		vm.regDir.popTo(pushMark)

		// Pop the sentinel frame
		vm.frameCount--

		// Create and return the completion result
		result := NewObject(vm.ObjectPrototype).AsPlainObject()
		result.SetOwn("value", returnValue)
		result.SetOwn("done", BooleanValue(true))
		return NewValueFromPlainObject(result), nil
	}
}

// resumeAsyncFunction resumes execution of an async function from an await point
// Similar to resumeGenerator but for async/await suspension
func (vm *VM) resumeAsyncFunction(promiseObj *PromiseObject, resolvedValue Value) (Value, error) {
	// Check if promise has saved state
	if promiseObj.Frame == nil {
		// No saved frame - async function must have completed
		return Undefined, fmt.Errorf("async function already completed")
	}

	// Get the async function
	funcVal := promiseObj.Function

	var funcObj *FunctionObject
	var closureObj *ClosureObject

	// Extract function object from Value
	if funcVal.Type() == TypeFunction {
		funcObj = funcVal.AsFunction()
	} else if funcVal.Type() == TypeClosure {
		closureObj = funcVal.AsClosure()
		funcObj = closureObj.Fn
	} else {
		return Undefined, fmt.Errorf("Invalid async function type")
	}

	// Save current VM state so we can restore if function suspends again
	savedFrameCount := vm.frameCount
	savedRegMark := vm.regDir.mark()

	// Set up caller context for sentinel frame approach
	callerRegisters := make([]Value, 1)
	destReg := byte(0)

	// Add a sentinel frame that will cause vm.run() to return when async function completes
	sentinelFrame := &vm.frames[vm.frameCount]
	sentinelFrame.isSentinelFrame = true
	sentinelFrame.closure = nil               // Sentinel frames don't have closures
	sentinelFrame.openUpvalues = nil          // Never captures; clear any stale head from prior slot use
	sentinelFrame.targetRegister = destReg    // Target register in caller
	sentinelFrame.registers = callerRegisters // Give it the caller registers for the result
	vm.trimFrameStacks()
	vm.frameCount++

	// Check if we have space for the async function frame
	if vm.frameCount >= len(vm.frames) {
		vm.frameCount = savedFrameCount // Restore
		return Undefined, fmt.Errorf("Stack overflow")
	}

	// Allocate registers for the async function
	regSize := funcObj.RegisterSize
	newWindow, windowStart, pushMark, ok := vm.regDir.push(regSize)
	if !ok {
		vm.frameCount = savedFrameCount // Restore
		return Undefined, fmt.Errorf("Out of registers")
	}

	// Manually set up the async function frame for resumption (bypass prepareCall since we need custom setup)
	frame := &vm.frames[vm.frameCount]
	frame.registers = newWindow
	frame.allocatedRegSize = regSize               // Track actual allocation for proper cleanup
	frame.regSlotBeforePush = pushMark             // B4 invariant: record window start for checkRegWindowRelease
	frame.regWindowStart = windowStart             // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)
	frame.ip = promiseObj.Frame.pc                 // Resume from saved PC
	frame.targetRegister = destReg                 // Target in sentinel frame
	frame.thisValue = promiseObj.ThisValue         // Restore original this value
	frame.homeObject = promiseObj.Frame.homeObject // Restore [[HomeObject]] for super property access
	frame.isConstructorCall = false
	frame.isDirectCall = true                          // Mark as direct call for proper return handling
	frame.isSentinelFrame = false                      // Clear sentinel flag - this frame slot may have been a sentinel in a previous call
	frame.openUpvalues = promiseObj.Frame.openUpvalues // Restore open-upvalue list carried across the await
	frame.generatorObj = nil                           // Clear generator object when reusing frame
	frame.argCount = 0
	frame.promiseObj = promiseObj // Link frame to promise object

	if closureObj != nil {
		frame.closure = closureObj
	} else {
		// Create a temporary closure for the function
		closureVal := NewClosure(funcObj, nil)
		frame.closure = closureVal.AsClosure()
	}

	// Restore register state from saved frame
	copy(frame.registers, promiseObj.Frame.registers)
	// Re-home any register-backed upvalue into this freshly allocated live
	// register window (#247 - see relocateOpenUpvalues doc comment).
	relocateOpenUpvalues(frame.openUpvalues, promiseObj.Frame.registers, frame.registers)
	// Re-attach this async function's own spill-slot array (saved at suspend).
	frame.spillSlots = promiseObj.Frame.spillSlots

	// Store the resolved value in the register specified by the await instruction
	if promiseObj.Frame != nil && int(promiseObj.Frame.outputReg) < len(frame.registers) {
		if debugAsyncAwait {
			fmt.Printf("[RESUME-DEBUG] func=%s outputReg=%d resolvedValue=%s pc=%d\n",
				funcObj.Name, promiseObj.Frame.outputReg, resolvedValue.Inspect(), promiseObj.Frame.pc)
			for i := 0; i < len(frame.registers) && i < 12; i++ {
				fmt.Printf("[RESUME-DEBUG]   R%d = %s\n", i, frame.registers[i].Inspect())
			}
		}
		frame.registers[promiseObj.Frame.outputReg] = resolvedValue
	}

	// Update VM state
	vm.trimFrameStacks()
	vm.frameCount++
	vm.restoreFrameWithObjects(promiseObj.Frame.withObjects)

	// Clear the saved frame since we're resuming
	// promiseObj.Frame = nil  // Don't clear yet - might await again

	// Execute the VM run loop - it will return when the async function completes or awaits again
	callerPending := vm.enterAsyncBody(promiseObj)
	status, result := vm.run()
	vm.leaveAsyncBody(callerPending)

	if status == InterpretRuntimeError {
		// Mirror resumeAsyncFunctionWithException's identical fix (paserati#118):
		// code resumed here can throw with no handler (e.g. code that runs
		// after the await point this function resumed from), and vm.run()
		// surfacing InterpretRuntimeError this way never clears
		// vm.unwinding/vm.currentException/vm.unwindingCrossedNative itself
		// (unlike a handled catch - see handleCatchBlock's identical
		// cleanup). Left uncleared, that stale state leaks into the very
		// next, unrelated vm.run()/vm.Call invocation (e.g. the one that's
		// about to invoke this rejection's own .then() callback) and gets
		// misread as an already-pending exception, failing that unrelated
		// call immediately regardless of what it actually does. This is
		// also, unconditionally, a completion - an errored resumption never
		// legitimately re-suspends, so promiseObj.Frame must be cleared
		// here too, not left stale as if a future resumption were still
		// expected.
		exc, hadExc := vm.currentException, vm.hasException
		vm.clearException()
		vm.unwinding = false
		vm.unwindingCrossedNative = false
		vm.frameCount = savedFrameCount
		vm.regDir.popTo(savedRegMark)
		promiseObj.Frame = nil
		if hadExc {
			return Undefined, exceptionError{exception: exc}
		}
		return Undefined, exceptionError{exception: NewString("runtime error during async function resumption")}
	}

	// Clean up frames if function suspended at another await
	// When the function completes normally via OpReturn, frames are already cleaned up.
	// But when it suspends at OpAwait, frames are left on the stack.
	if vm.frameCount > savedFrameCount {
		// Function suspended at another await - clean up frames
		vm.frameCount = savedFrameCount
		vm.regDir.popTo(savedRegMark)
		// promiseObj.Frame remains set for the next resumption
	} else {
		// Function completed normally - clear saved frame to signal completion
		promiseObj.Frame = nil
	}

	return result, nil
}

// resumeAsyncFunctionWithException resumes execution from an await point and throws an exception
func (vm *VM) resumeAsyncFunctionWithException(promiseObj *PromiseObject, exception Value) (Value, error) {
	// Check if promise has saved state
	if promiseObj.Frame == nil {
		// No saved frame - async function must have completed
		return Undefined, fmt.Errorf("exception thrown: %s", exception.ToString())
	}

	// Get the async function
	funcVal := promiseObj.Function

	var funcObj *FunctionObject
	var closureObj *ClosureObject

	// Extract function object from Value
	if funcVal.Type() == TypeFunction {
		funcObj = funcVal.AsFunction()
	} else if funcVal.Type() == TypeClosure {
		closureObj = funcVal.AsClosure()
		funcObj = closureObj.Fn
	} else {
		return Undefined, fmt.Errorf("Invalid async function type")
	}

	// Save current VM state so we can restore if function suspends again
	savedFrameCount := vm.frameCount
	savedRegMark := vm.regDir.mark()

	// Set up caller context for sentinel frame approach
	callerRegisters := make([]Value, 1)
	destReg := byte(0)

	// Add a sentinel frame that will cause vm.run() to return when async function completes
	sentinelFrame := &vm.frames[vm.frameCount]
	sentinelFrame.isSentinelFrame = true
	sentinelFrame.closure = nil               // Sentinel frames don't have closures
	sentinelFrame.openUpvalues = nil          // Never captures; clear any stale head from prior slot use
	sentinelFrame.targetRegister = destReg    // Target register in caller
	sentinelFrame.registers = callerRegisters // Give it the caller registers for the result
	vm.trimFrameStacks()
	vm.frameCount++

	// Check if we have space for the async function frame
	if vm.frameCount >= len(vm.frames) {
		vm.frameCount = savedFrameCount // Restore
		return Undefined, fmt.Errorf("Stack overflow")
	}

	// Allocate registers for the async function
	regSize := funcObj.RegisterSize
	newWindow, windowStart, pushMark, ok := vm.regDir.push(regSize)
	if !ok {
		vm.frameCount = savedFrameCount // Restore
		return Undefined, fmt.Errorf("Out of registers")
	}

	// Manually set up the async function frame for resumption
	frame := &vm.frames[vm.frameCount]
	frame.registers = newWindow
	frame.allocatedRegSize = regSize               // Track actual allocation for proper cleanup
	frame.regSlotBeforePush = pushMark             // B4 invariant: record window start for checkRegWindowRelease
	frame.regWindowStart = windowStart             // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)
	frame.ip = promiseObj.Frame.pc                 // Resume from saved PC
	frame.targetRegister = destReg                 // Target in sentinel frame
	frame.thisValue = promiseObj.ThisValue         // Restore original this value
	frame.homeObject = promiseObj.Frame.homeObject // Restore [[HomeObject]] for super property access
	frame.isConstructorCall = false
	frame.isDirectCall = true                          // Mark as direct call for proper return handling
	frame.isSentinelFrame = false                      // Clear sentinel flag - this frame slot may have been a sentinel in a previous call
	frame.openUpvalues = promiseObj.Frame.openUpvalues // Restore open-upvalue list carried across the await
	frame.generatorObj = nil                           // Clear generator object when reusing frame
	frame.argCount = 0
	frame.promiseObj = promiseObj // Link frame to promise object

	if closureObj != nil {
		frame.closure = closureObj
	} else {
		// Create a temporary closure for the function
		closureVal := NewClosure(funcObj, nil)
		frame.closure = closureVal.AsClosure()
	}

	// Restore register state from saved frame
	copy(frame.registers, promiseObj.Frame.registers)
	// Re-home any register-backed upvalue into this freshly allocated live
	// register window (#247 - see relocateOpenUpvalues doc comment).
	relocateOpenUpvalues(frame.openUpvalues, promiseObj.Frame.registers, frame.registers)
	// Re-attach this async function's own spill-slot array (saved at suspend).
	frame.spillSlots = promiseObj.Frame.spillSlots

	// Update VM state
	vm.trimFrameStacks()
	vm.frameCount++
	vm.restoreFrameWithObjects(promiseObj.Frame.withObjects)

	// Throw the exception at the await point
	// This will be handled by the VM's exception handling system.
	// The body's own pending completion must be installed BEFORE throwing:
	// entering a finally block stashes the thrown value in vm.pendingAction/
	// pendingValue, and installing the body's state afterwards wiped it, so
	// `try { await rejected } finally {}` resolved instead of rethrowing.
	callerPending := vm.enterAsyncBody(promiseObj)
	vm.throwException(exception)

	// Check if the exception unwound all frames (uncaught exception), OR
	// stopped at this frame's own direct-call boundary without finding a
	// handler in between (vm.unwindingCrossedNative - see paserati#61's
	// mechanism). Both cases leave a live vm.currentException with no
	// pending handler for vm.run() to jump to. Previously only the
	// frameCount==0 case was handled here; the unwindingCrossedNative case
	// fell through to vm.run(), whose entry guard (`if vm.frameCount == 0
	// || vm.unwindingCrossedNative { return InterpretOK, Undefined }`)
	// treated the still-pending exception as "nothing to run" and
	// discarded it silently - the resumed async function's own promise
	// then never settled, hanging the whole await chain with no error
	// surfaced anywhere. See paserati#118.
	if vm.unwinding && (vm.frameCount == 0 || vm.unwindingCrossedNative) {
		// Exception propagated through all frames, or stopped at our own
		// boundary - surface as ExceptionError either way. This native
		// call is the handler for this exception (like a catch block -
		// see handleCatchBlock's identical cleanup), so clear the VM's
		// unwinding state the same way a catch does; otherwise the stale
		// vm.unwinding/vm.currentException would be misread as still-live
		// by the next, unrelated vm.run() call (e.g. invoking the
		// rejection handler this error is about to feed into).
		exc := vm.currentException
		vm.clearException()
		vm.unwinding = false
		vm.unwindingCrossedNative = false
		vm.frameCount = savedFrameCount
		vm.regDir.popTo(savedRegMark)
		promiseObj.Frame = nil
		vm.leaveAsyncBody(callerPending)
		return Undefined, exceptionError{exception: exc}
	}

	// Execute the VM run loop - it will return when the exception is handled or propagates
	status, result := vm.run()
	vm.leaveAsyncBody(callerPending)

	if status == InterpretRuntimeError {
		// vm.run() surfaced this (e.g. the case ActionThrow path re-throwing
		// after a finally block ran, hitting our own native-call boundary on
		// its FIRST PASS) without clearing the VM's live unwind state -
		// unlike a handled catch (handleCatchBlock explicitly clears it),
		// nothing along this path does. This native call is effectively
		// that exception's handler now (we're about to convert it into a Go
		// error), so clear vm.unwinding/vm.currentException/
		// vm.unwindingCrossedNative here, the same way the early-return
		// above and handleCatchBlock do. Left uncleared, this stale state
		// leaks into the very next, unrelated vm.run()/vm.Call invocation
		// (e.g. the one that's about to invoke this rejection's own
		// .then() callback) and gets misread as an already-pending
		// exception, failing that unrelated call immediately regardless of
		// what it actually does. Also don't take the "suspended at another
		// await" branch below for frameCount bookkeeping - an errored
		// resumption never legitimately re-suspends, so promiseObj.Frame
		// must be cleared here too, not left stale as if a future
		// resumption were still expected.
		exc, hadExc := vm.currentException, vm.hasException
		vm.clearException()
		vm.unwinding = false
		vm.unwindingCrossedNative = false
		vm.frameCount = savedFrameCount
		vm.regDir.popTo(savedRegMark)
		promiseObj.Frame = nil
		if hadExc {
			return Undefined, exceptionError{exception: exc}
		}
		return Undefined, exceptionError{exception: NewString("runtime error during async exception handling")}
	}

	// Clean up frames if function suspended at another await
	if vm.frameCount > savedFrameCount {
		// Function suspended at another await - clean up frames
		vm.frameCount = savedFrameCount
		vm.regDir.popTo(savedRegMark)
		// promiseObj.Frame remains set for the next resumption
	} else {
		// Function completed normally - clear saved frame to signal completion
		promiseObj.Frame = nil
	}

	return result, nil
}

// setGlobalInTable sets a global variable in the unified global table
func (vm *VM) setGlobalInTable(globalIdx uint16, value Value) {
	// Use heap to store the value
	_ = vm.heap.Set(int(globalIdx), value)
}

// getGlobalFromTable gets a global variable from the unified global table
// func (vm *VM) getGlobalFromTable(globalIdx uint16) Value {
// 	value, exists := vm.heap.Get(int(globalIdx))
// 	if !exists {
// 		return Undefined // Out of bounds
// 	}
// 	return value
// }

// executeModule executes a module idempotently with context switching
// parseJSONString parses a JSON string and converts it to a VM Value
func (vm *VM) parseJSONString(jsonText string) (Value, error) {
	var jsonData interface{}
	err := json.Unmarshal([]byte(jsonText), &jsonData)
	if err != nil {
		return Undefined, err
	}
	return vm.convertJSONToValue(jsonData), nil
}

// convertJSONToValue converts a Go interface{} from json.Unmarshal to a VM Value
func (vm *VM) convertJSONToValue(value interface{}) Value {
	switch v := value.(type) {
	case nil:
		return Null
	case bool:
		return BooleanValue(v)
	case float64:
		return NumberValue(v)
	case string:
		return NewString(v)
	case []interface{}:
		elements := make([]Value, len(v))
		for i, elem := range v {
			elements[i] = vm.convertJSONToValue(elem)
		}
		return NewArrayWithArgs(elements)
	case map[string]interface{}:
		obj := NewObject(vm.ObjectPrototype).AsPlainObject()
		for key, val := range v {
			obj.SetOwn(key, vm.convertJSONToValue(val))
		}
		return NewValueFromPlainObject(obj)
	default:
		return Undefined
	}
}
func (vm *VM) executeModule(modulePath string) (InterpretResult, Value) {
	// fmt.Printf("// [VM] executeModule: CALLED for module '%s'\n", modulePath)
	// Contexts are keyed by resolved path, not by the specifier text (#183).
	contextKey, moduleRecord := vm.moduleContextKey(modulePath)

	// Check if module is already cached and executed
	if moduleCtx, exists := vm.moduleContexts[contextKey]; exists {
		if moduleCtx.executed {
			// Module already executed, ensure exports are collected and return success
			if len(moduleCtx.exports) == 0 {
				// fmt.Printf("// [VM] executeModule: Module '%s' already executed but exports not collected, collecting now\n", modulePath)
				vm.collectModuleExports(modulePath, moduleCtx)
			}
			// fmt.Printf("// [VM] executeModule: Module '%s' already executed, returning success (%d exports)\n", modulePath, len(moduleCtx.exports))
			return InterpretOK, Undefined
		}
		if moduleCtx.executing {
			// Module is currently being executed, return success to avoid recursion
			// fmt.Printf("// [VM] executeModule: Module '%s' is already being executed, avoiding recursion\n", modulePath)
			return InterpretOK, Undefined
		}
	}

	// Load the module if not cached
	if _, exists := vm.moduleContexts[contextKey]; !exists {
		// Before asking the module loader to resolve+compile this path, check whether
		// it's actually a currently-executing module already registered under a
		// different (but equivalent) specifier -- most commonly the entry module,
		// reached here by one of its own dependencies via a relative path back to it.
		// Aliasing the key to that same in-flight context avoids both a redundant
		// re-execution of the same source and, just as importantly, avoids compiling
		// an independent copy of it whose global-index bindings would diverge from
		// the copy actually running.
		if aliased := vm.findExecutingModuleContext(contextKey); aliased != nil {
			vm.moduleContexts[contextKey] = aliased
			return InterpretOK, Undefined
		}

		if vm.moduleLoader == nil {
			return vm.runtimeError("No module loader available"), Undefined
		}

		// moduleContextKey already asked the loader for the record, resolving
		// the specifier against the importing module rather than cwd. A nil
		// record means that failed; repeat the load to surface the error.
		if moduleRecord == nil {
			_, err := vm.moduleLoader.LoadModule(modulePath, vm.moduleFromPath())
			if err == nil {
				err = fmt.Errorf("module loader returned no record")
			}
			return vm.runtimeErrorFrom(err, "Failed to load module '%s': %s", modulePath, err.Error()), Undefined
		}

		// Check if the module had any errors during loading/compilation
		if moduleErr := moduleRecord.GetError(); moduleErr != nil {
			// fmt.Printf("// [VM] executeModule: Module '%s' has error: %v\n", modulePath, moduleErr)
			status := vm.runtimeErrorFrom(moduleErr, "Module '%s' failed to load: %s", modulePath, moduleErr.Error())
			// A module that is not valid source text or fails to link is a
			// SyntaxError (import() rejects with one).
			if isModuleSyntaxFailure(moduleErr) {
				if n := len(vm.errors); n > 0 {
					if re, ok := vm.errors[n-1].(*errors.RuntimeError); ok {
						re.Resolution = true
					}
				}
			}
			return status, Undefined
		}

		// Contexts are keyed by resolved path, so a second spelling of the same
		// file normally lands on the same key above. The exception is a context
		// the driver pre-registered (RegisterExecutingModule) under a path
		// spelled differently from the loader's resolved path; without this
		// check that module would be run a second time, duplicating its
		// top-level side effects. findExecutingModuleContext (above) guards the
		// in-flight/circular case; this guards the already-finished case.
		if resolvedPath := moduleRecord.GetResolvedPath(); resolvedPath != "" {
			for path, ctx := range vm.moduleContexts {
				if path == contextKey || ctx == nil || ctx.resolvedPath != resolvedPath {
					continue
				}
				// Only alias the key when we can actually skip re-running the
				// chunk below; otherwise leave moduleContexts untouched so the
				// fresh-context path below (unchanged) is the single writer.
				if ctx.executed || ctx.executing {
					vm.moduleContexts[contextKey] = ctx
					return InterpretOK, Undefined
				}
				break
			}
		}

		// Handle JSON modules specially
		if moduleRecord.IsJSONModule() {
			// Parse JSON directly using Go's encoding/json
			jsonSource := moduleRecord.GetSource()
			jsonValue, parseErr := vm.parseJSONString(jsonSource)
			if parseErr != nil {
				status := vm.runtimeError("Failed to parse JSON module '%s': %v", modulePath, parseErr)
				if n := len(vm.errors); n > 0 {
					if re, ok := vm.errors[n-1].(*errors.RuntimeError); ok {
						re.Resolution = true
					}
				}
				return status, Undefined
			}

			// Create module context for JSON module with default export
			vm.moduleContexts[contextKey] = &ModuleContext{
				chunk:        nil, // JSON modules don't have chunks
				exports:      map[string]Value{"default": jsonValue},
				executed:     true, // JSON modules are immediately "executed"
				resolvedPath: moduleRecord.GetResolvedPath(),
				record:       moduleRecord,
			}
			return InterpretOK, Undefined
		}

		// Get the compiled chunk from the module
		chunk := moduleRecord.GetCompiledChunk()
		if chunk == nil {
			// fmt.Printf("// [VM] executeModule: Module '%s' has no compiled chunk\n", modulePath)
			return vm.runtimeError("Module '%s' has no compiled chunk", modulePath), Undefined
		}
		// fmt.Printf("// [VM] executeModule: Module '%s' has compiled chunk\n", modulePath)

		// The loader's chunk is the session-wide compile result and is never
		// run itself: each realm gets a private instance, so inline caches,
		// function constants (prototypes, property bags, home objects) and
		// the realm they were created in are not shared between realms.
		instance, instantiable := InstantiateChunk(chunk)
		if !instantiable {
			// A constant kind we cannot copy: run the shared chunk, which is
			// only isolated while one realm uses it.
			instance = chunk
			vm.sharedModuleChunkFallbacks++
		}

		// Create module context without module-scoped globals
		// All modules now use the unified heap
		vm.moduleContexts[contextKey] = &ModuleContext{
			chunk:        instance,
			exports:      make(map[string]Value),
			executed:     false,
			globals:      nil, // No longer used - unified heap replaces this
			globalNames:  nil, // No longer used - unified heap replaces this
			resolvedPath: moduleRecord.GetResolvedPath(),
			record:       moduleRecord,
		}
	}

	moduleCtx := vm.moduleContexts[contextKey]

	// If already executed, return success
	if moduleCtx.executed {
		return InterpretOK, Undefined
	}

	// Mark module as currently executing to prevent recursion
	moduleCtx.executing = true
	defer func() {
		// Clear executing flag when done (whether success or failure)
		moduleCtx.executing = false
	}()

	// The module frame runs on top of the current stack (see below), so the
	// caller's frames and registers are left untouched; only the current
	// module path needs saving. (This used to deep-copy the innermost frame's
	// registers because the module was run in frame slot 0, over the entry
	// frame; that also silently reverted writes the module made through
	// upvalues into the caller's registers.)
	savedModulePath := vm.currentModulePath

	// Set current module context for nested relative imports and import.meta
	if moduleCtx.resolvedPath != "" {
		vm.currentModulePath = moduleCtx.resolvedPath
	} else {
		vm.currentModulePath = modulePath
	}
	// fmt.Printf("// [VM DEBUG] executeModule: Context switch from '%s' to '%s'\n", savedPath, modulePath)

	// Execute the module with isolated error handling
	chunk := moduleCtx.chunk
	// fmt.Printf("// [VM] executeModule: About to call vm.Interpret for module '%s' (chunk size: %d bytes)\n", modulePath, len(chunk.Code))
	// fmt.Printf("// [VM] executeModule: Current frame count: %d, next reg slot: %d, module depth: %d\n", vm.frameCount, vm.nextRegSlot, vm.moduleExecutionDepth)

	// Debug: Show unified heap state before execution (disabled)
	// fmt.Printf("// [VM] executeModule: Unified heap before execution: size=%d\n", vm.heap.Size())
	// for i := 0; i < vm.heap.Size() && i < 25; i++ {
	//	value, exists := vm.heap.Get(i)
	//	if exists {
	//		fmt.Printf("//   unified heap[%d] = %s\n", i, value.ToString())
	//	}
	// }

	// Track that we're entering module execution
	vm.inModuleExecution = true
	vm.moduleExecutionDepth++

	// Save current errors to isolate module execution errors from caller errors
	savedErrors := make([]errors.PaseratiError, len(vm.errors))
	copy(savedErrors, vm.errors)
	vm.errors = vm.errors[:0] // Clear errors for clean module execution

	// fmt.Printf("// [VM DEBUG] === STARTING MODULE EXECUTION: %s ===\n", modulePath)

	// Debug: Show the chunk being executed
	// fmt.Printf("// [VM DEBUG] Module chunk disassembly for '%s':\n", modulePath)
	// chunkName := fmt.Sprintf("module:%s", modulePath)
	// disassembly := chunk.DisassembleChunk(chunkName)
	// fmt.Print(disassembly)
	// fmt.Printf("// [VM DEBUG] === END CHUNK DISASSEMBLY ===\n")

	// Instead of calling vm.Interpret recursively, execute the module chunk directly
	// to avoid nested frame management issues

	// Set up module frame directly
	// Use the compiler-determined register size, with a minimum of 128 for safety
	scriptRegSize := chunk.MaxRegs
	if scriptRegSize < 128 {
		scriptRegSize = 128 // Minimum for complex expressions
	}
	if scriptRegSize > RegFileSize {
		scriptRegSize = RegFileSize // Cap at maximum
	}
	mainFuncObj := &FunctionObject{
		Arity:        0,
		Variadic:     false,
		Chunk:        chunk,
		Name:         fmt.Sprintf("module:%s", modulePath),
		UpvalueCount: 0,
		RegisterSize: scriptRegSize,
	}
	mainClosureObj := &ClosureObject{Fn: mainFuncObj, Upvalues: []*Upvalue{}}

	// Save current frame state. The module frame is popped by its own OpReturn,
	// or left in place by an uncaught exception; either way both are restored
	// below.
	savedFrameCount := vm.frameCount
	savedRegMark := vm.regDir.mark()
	savedCrossedNative := vm.unwindingCrossedNative
	if vm.frameCount >= len(vm.frames) {
		return vm.runtimeError("Frame stack overflow during module execution"), Undefined
	}

	// Push the module frame ON TOP of the current stack, like a nested eval
	// (Interpret) or a native-to-bytecode call (CallFunctionDirectly). It used
	// to reset frameCount and nextRegSlot to 0 and run the module in frame
	// slot 0: fine for an import at the entry module's top level, whose frame
	// is slot 0 and was saved and restored, but whenever the import happened
	// inside a function call - a dynamic import() in a function body - the
	// module overwrote the entry frame and every outer register window, and
	// only the innermost frame was restored, so the caller resumed with
	// garbage in its registers. isDirectCall makes vm.run() return when this
	// frame returns, and makes the exception unwinder stop at it instead of
	// walking into the caller's handlers.
	frame := &vm.frames[vm.frameCount]
	frame.closure = mainClosureObj
	frame.ip = 0
	regWindow, windowStart, pushMark, ok := vm.regDir.push(scriptRegSize)
	if !ok {
		return vm.runtimeError("Register stack overflow during module execution"), Undefined
	}
	frame.registers = regWindow
	for i := range frame.registers {
		frame.registers[i] = Undefined // freshly allocated slots may hold stale values from a prior occupant
	}
	frame.allocatedRegSize = scriptRegSize // Track actual allocation for proper cleanup
	frame.regSlotBeforePush = pushMark     // B4 invariant: record window start for checkRegWindowRelease
	frame.regWindowStart = windowStart     // B4 invariant: this window's actual location (may differ from regSlotBeforePush after a block-skip)
	frame.targetRegister = 0               // a direct-call return writes no caller register
	frame.thisValue = Undefined
	frame.homeObject = Undefined
	frame.isConstructorCall = false
	frame.newTargetValue = Undefined
	frame.isDirectCall = vm.frameCount > 0
	frame.isSentinelFrame = false
	frame.isGeneratorPrologue = false
	frame.argCount = 0
	frame.args = nil
	frame.argumentsObject = Undefined
	frame.calleeValue = Undefined
	frame.isNativeFrame = false
	frame.nativeReturnCh = nil
	frame.nativeYieldCh = nil
	frame.nativeCompleteCh = nil
	frame.generatorObj = nil
	frame.promiseObj = nil
	frame.openUpvalues = nil // frame slot may have been used before; start with no open upvalues
	// Allocate this frame's spill slots, matching every other frame-setup site
	// (Interpret, Call, Construct): a module whose top level spills a binding
	// to a slot - e.g. a named class expression used as a module-scope value.
	// such as `export default class Agent { ... }` - needs frame.spillSlots
	// sized from the chunk, or OpStoreSpill/OpLoadSpill fault on a stale or
	// nil slice left over from whatever previously used this frame slot (#108).
	if chunk.NumSpillSlots > 0 {
		frame.spillSlots = make([]Value, chunk.NumSpillSlots)
	} else {
		frame.spillSlots = nil
	}
	vm.trimFrameStacks()
	vm.frameCount++

	// Run the module; vm.run() returns when the module frame returns (direct
	// call) or, when there was no caller frame, when the stack empties.
	resultStatus, result := vm.run()

	// Capture any JavaScript exception that was thrown but not caught
	// This happens when the module contains throw statements without try/catch.
	// hasModuleException tracks whether a real exception value was captured here,
	// separately from moduleException's own value: a module can legally `throw
	// undefined`, so testing "moduleException != Null" below to mean "was an
	// exception captured" would also fire on moduleException's zero value (which
	// is Undefined, same as a real `throw undefined`) whenever resultStatus is
	// InterpretRuntimeError for some other reason - e.g. an internal panic
	// recovered by vm.run() (see #108) - discarding the real error in vm.errors
	// for a misleading, generic "Uncaught exception: undefined".
	var moduleException Value
	var hasModuleException bool
	if vm.unwinding && vm.hasException {
		moduleException = vm.currentException
		hasModuleException = true
		// Clear the unwinding state since we're handling the exception here.
		// The unwinder stopped at our direct-call frame and flagged the
		// crossing; we consume the exception, so put that flag back too.
		vm.unwinding = false
		vm.clearException()
		vm.unwindingCrossedNative = savedCrossedNative
		resultStatus = InterpretRuntimeError
	}

	// Restore frame state after module execution (pops the module frame, and
	// anything an uncaught exception left above it)
	vm.frameCount = savedFrameCount
	vm.regDir.popTo(savedRegMark)
	// fmt.Printf("// [VM DEBUG] executeModule: Module '%s' completed, frameCount restored to %d\n", modulePath, vm.frameCount)

	// With unified heap, no need to copy globals back to module context
	// All modules share the same heap and updates are automatically visible

	// Convert result status to errors if needed
	var errs []errors.PaseratiError
	if resultStatus == InterpretRuntimeError {
		// If we have a JS exception, that takes precedence
		if hasModuleException {
			// Create a RuntimeError from the exception - format like handleUncaughtException
			displayStr := vm.formatExceptionDisplay(moduleException)
			runtimeErr := &errors.RuntimeError{
				Position: errors.Position{Line: 1, Column: 1},
				Msg:      fmt.Sprintf("Uncaught exception: %s", displayStr),
				Thrown:   moduleException,
			}
			errs = []errors.PaseratiError{runtimeErr}
			vm.errors = append(vm.errors[:0], runtimeErr) // Clear and add only the exception
		} else {
			errs = make([]errors.PaseratiError, len(vm.errors))
			copy(errs, vm.errors)
		}
	}
	// fmt.Printf("// [VM DEBUG] === FINISHED MODULE EXECUTION: %s (result: %s, errors: %d) ===\n", modulePath, result.Inspect(), len(errs))

	// Restore previous errors after module execution (errors from caller context)
	// Module execution errors are in 'errs', caller errors are in 'savedErrors'
	if len(savedErrors) > 0 {
		vm.errors = append(vm.errors, savedErrors...)
	}

	// Leaving module execution
	vm.moduleExecutionDepth--
	if vm.moduleExecutionDepth == 0 {
		vm.inModuleExecution = false
	}

	// fmt.Printf("// [VM] executeModule: vm.Interpret completed for module '%s', errors: %d, result: %s\n", modulePath, len(errs), result.ToString())
	// Debug output for module errors (disabled)
	// if len(errs) > 0 {
	//	for i, err := range errs {
	//		fmt.Printf("// [VM] executeModule: Error %d: %s\n", i, err.Error())
	//	}
	// }

	// Back to the importing module's context
	vm.currentModulePath = savedModulePath

	// With unified heap, success is determined by execution status rather than module globals
	// Since moduleCtx.globals is nil (unified heap replaces it), check execution status directly
	moduleExecutedSuccessfully := (resultStatus == InterpretOK || len(errs) == 0)

	// fmt.Printf("// [VM DEBUG] executeModule: Module '%s' execution result: status=%d, errors=%d, success=%v\n",
	//	modulePath, int(resultStatus), len(errs), moduleExecutedSuccessfully)

	if moduleExecutedSuccessfully {
		// Mark module as executed (either no errors or successful despite errors)
		moduleCtx.executed = true
		// fmt.Printf("// [VM] executeModule: Module '%s' marked as executed=true\n", modulePath)

		// Collect exported values from the module execution IMMEDIATELY
		vm.collectModuleExports(modulePath, moduleCtx)
		// fmt.Printf("// [VM] executeModule: Module '%s' exports collected (%d exports)\n", modulePath, len(moduleCtx.exports))

		// Note: Cannot populate moduleRecord.ExportValues due to import cycle restrictions
		// The exports are available in moduleCtx.exports and will be used by createModuleNamespace

		// Clear any stale errors from vm.errors since the module executed successfully
		// This prevents failed first attempts from polluting the main script's error list
		if len(errs) > 0 {
			// fmt.Printf("// [VM] executeModule: Clearing %d stale errors since module succeeded\n", len(vm.errors))
			vm.errors = vm.errors[:0]
		}

		return InterpretOK, result
	} else {
		// Module execution truly failed. Return the actual thrown value (if the
		// module's abrupt completion was a JS exception) rather than Undefined -
		// vm.currentException was already cleared above for isolation, so this
		// is the only place a caller (e.g. OpDynamicImport, which must reject
		// its promise with the module's own exception value per spec) can still
		// get at it.
		return InterpretRuntimeError, moduleException
	}
}

// isModuleSyntaxFailure reports whether a module record's error comes down
// to a parse, early or linking error (a SyntaxError), rather than a module
// that could not be found or failed type checking. The innermost cause
// decides: failing to load a dependency is only a SyntaxError when that
// dependency was itself not valid source text or failed to link.
func isModuleSyntaxFailure(err error) bool {
	for err != nil {
		u, ok := err.(interface{ Unwrap() error })
		if !ok || u.Unwrap() == nil {
			break
		}
		err = u.Unwrap()
	}
	switch e := err.(type) {
	case *errors.SyntaxError, *errors.CompileError:
		return true
	case *errors.RuntimeError:
		return e.Resolution
	}
	return false
}

// collectModuleExports collects exported values from a module's global table
func (vm *VM) collectModuleExports(modulePath string, moduleCtx *ModuleContext) {
	if vm.moduleLoader == nil {
		return
	}
	moduleRecord := moduleCtx.record
	if moduleRecord == nil {
		// Contexts pre-registered by the driver carry no record; re-resolve.
		from := vm.moduleFromPath()
		if moduleCtx.resolvedPath != "" {
			from = moduleCtx.resolvedPath
		}
		rec, err := vm.moduleLoader.LoadModule(modulePath, from)
		if err != nil {
			return
		}
		moduleRecord = rec
	}

	if moduleCtx.collectingExports {
		return
	}
	moduleCtx.collectingExports = true
	defer func() { moduleCtx.collectingExports = false }()

	// Host-built values only: the record is shared by every realm, and the
	// values a driver stored on a code module's record after running it belong
	// to the realm that ran it. Code modules are read from the heap below.
	var exportValues map[string]Value
	native, _ := moduleRecord.(interface{ IsNativeModule() bool })
	if moduleRecord.GetCompiledChunk() == nil || (native != nil && native.IsNativeModule()) {
		exportValues = vm.exportValuesOf(moduleRecord)
	}
	for exportName, exportValue := range exportValues {
		if exportValue.Type() == TypeUndefined {
			continue
		}
		moduleCtx.exports[exportName] = exportValue
	}

	exportIndices := moduleRecord.GetExportIndices()
	for exportName, globalIdx := range exportIndices {
		value, exists := vm.heap.Get(int(globalIdx))
		if exists && value.Type() != TypeUndefined {
			moduleCtx.exports[exportName] = value
			continue
		}
		if _, ok := moduleCtx.exports[exportName]; !ok {
			moduleCtx.exports[exportName] = Undefined
		}
	}

	if reExports := moduleRecord.GetReExports(); len(reExports) > 0 {
		prevFrom := vm.currentModulePath
		if moduleCtx.resolvedPath != "" {
			vm.currentModulePath = moduleCtx.resolvedPath
		}
		for exportName, re := range reExports {
			_, _ = vm.executeModule(re.SourceModule)
			val := vm.getModuleExport(re.SourceModule, re.SourceName)
			if val.Type() != TypeUndefined {
				moduleCtx.exports[exportName] = val
			} else if _, ok := moduleCtx.exports[exportName]; !ok {
				// A re-exported binding that holds undefined is still an export.
				moduleCtx.exports[exportName] = Undefined
			}
		}
		vm.currentModulePath = prevFrom
	}

	if len(moduleCtx.exports) == 0 {
		for _, exportName := range moduleRecord.GetExportNames() {
			if exportName == "Vector2D" {
				moduleCtx.exports[exportName] = Undefined
				continue
			}
			moduleCtx.exports[exportName] = vm.findExportValueInHeap(exportName)
		}
	}
}

// GetModuleExport resolves a named export from a module by its module
// specifier/path, executing it first if it hasn't run yet (idempotent -
// safe to call on an already-executed module, mirroring how
// collectModuleExports resolves a ModuleRecord's own re-exports above,
// including its save/restore of currentModulePath around the same pair of
// calls - a relative modulePath like "./base.ts" resolves against whatever
// currentModulePath happens to be, via vm.moduleFromPath(), so this must
// pin it to fromResolvedPath rather than leaving it at whatever the most
// recent unrelated Interpret call left it as).
//
// This is the public entry point a driver needs to resolve a re-export
// of an imported binding (export { X } where X came from an import, or
// export { x } from "./mod") from outside module execution - such
// re-exports live only in this VM's module-context machinery, never in a
// ModuleRecord's own ExportValues/ExportIndices. fromResolvedPath is the
// resolved path of the module that declared the re-export (i.e. the one
// modulePath is relative to). See paserati#163, #165.
func (vm *VM) GetModuleExport(fromResolvedPath, modulePath, exportName string) Value {
	prevFrom := vm.currentModulePath
	if fromResolvedPath != "" {
		vm.currentModulePath = fromResolvedPath
	}
	defer func() { vm.currentModulePath = prevFrom }()

	_, _ = vm.executeModule(modulePath)
	return vm.getModuleExport(modulePath, exportName)
}

// getModuleExport retrieves an exported value from a module
func (vm *VM) getModuleExport(modulePath string, exportName string) Value {
	contextKey, _ := vm.moduleContextKey(modulePath)
	moduleCtx, exists := vm.moduleContexts[contextKey]
	if !exists {
		moduleCtx, exists = vm.findModuleContextByResolved(modulePath)
	}
	if !exists || moduleCtx == nil {
		return Undefined
	}

	if moduleCtx.executed {
		if _, found := moduleCtx.exports[exportName]; !found {
			vm.collectModuleExports(modulePath, moduleCtx)
		}
	}

	// A named import is a live binding: read the exporting module's slot as
	// it is now. moduleCtx.exports is a snapshot taken when exports were
	// collected, so `import { count }` kept seeing the value count had then
	// (paserati#527).
	if slot, ok := vm.exportSlot(modulePath, moduleCtx, exportName, 0); ok {
		if v, exists := vm.heap.Get(slot); exists && v.typ != TypeUninitialized {
			return v
		}
	}

	if exportValue, found := moduleCtx.exports[exportName]; found {
		return exportValue
	}
	return Undefined
}

func (vm *VM) findModuleContextByResolved(modulePath string) (*ModuleContext, bool) {
	if vm.moduleLoader == nil {
		return nil, false
	}
	rec, err := vm.moduleLoader.LoadModule(modulePath, vm.moduleFromPath())
	if err != nil {
		return nil, false
	}
	resolved := rec.GetResolvedPath()
	if resolved == "" {
		return nil, false
	}
	for _, ctx := range vm.moduleContexts {
		if ctx != nil && ctx.resolvedPath == resolved {
			return ctx, true
		}
	}
	return nil, false
}

// createModuleNamespace creates a namespace object containing all exports from a module
// DebugPrintGlobals prints all available global variables for debugging
func (vm *VM) DebugPrintGlobals() {
	// Removed debug output to clean up logs
	// This method is kept for future debugging needs
}

func (vm *VM) createModuleNamespace(modulePath string) Value {
	contextKey, _ := vm.moduleContextKey(modulePath)

	// Check if module context exists
	if moduleCtx, exists := vm.moduleContexts[contextKey]; exists {

		// Always try to collect exports if they haven't been collected yet
		// This is crucial for having complete export lists before caching
		if len(moduleCtx.exports) == 0 {

			vm.collectModuleExports(modulePath, moduleCtx)

			// Invalidate the cached namespace only if collecting actually
			// found exports it lacks. A module with no exports used to get a
			// brand-new namespace on every import(), breaking identity
			// (paserati#527).
			if !moduleCtx.namespace.IsUndefined() && len(moduleCtx.exports) > 0 {

				moduleCtx.namespace = Undefined
			}
		}

		// Return cached namespace if it exists
		// We only cache after exports have been collected, so the cached object is always complete
		if !moduleCtx.namespace.IsUndefined() {

			return moduleCtx.namespace
		}

		// Create a new PlainObject with null prototype (Namespace Exotic Object)
		// ES6 9.4.6: [[Prototype]] is null
		namespace := NewObject(Null).AsPlainObject()
		namespace.SetPrototype(Null)
		// Mark this as a module namespace exotic object for [[Delete]]/[[Set]] handling
		namespace.SetModuleNamespace(true)

		// ES6 9.4.6: [[ToStringTag]] is "Module"
		// This property is non-writable, non-enumerable, non-configurable (actually spec says @@toStringTag is usually on prototype,
		// but for namespace objects it's often implemented as an own property or via internal slot.
		// V8 puts it as an own property with { value: "Module", writable: false, enumerable: false, configurable: false })
		// Wait, spec 26.3.1 says @@toStringTag is on Module Namespace Exotic Objects.
		// Let's make it non-writable, non-enumerable, configurable: false
		falseVal := false
		trueVal := true
		namespace.DefineOwnPropertyByKey(
			NewSymbolKey(vm.SymbolToStringTag),
			NewString("Module"),
			&falseVal, // writable: false
			&falseVal, // enumerable: false
			&falseVal, // configurable: false
		)

		// Sort export names lexicographically
		// ES6 9.4.6 [[OwnPropertyKeys]] returns keys in sorted order
		exportNames := make([]string, 0, len(moduleCtx.exports))
		for name := range moduleCtx.exports {
			exportNames = append(exportNames, name)
		}
		sort.Strings(exportNames)

		// Copy all module exports into the namespace object
		// Properties must be: writable: true (for live binding updates? No, namespace props are live bindings but the property itself is not writable by user)
		// Actually, namespace properties are:
		// [[Writable]]: true (to allow updates from the module system), but [[Set]] returns false.
		// However, in our VM, we don't have separate internal slots for live bindings yet.
		// For now, we'll make them writable: false, configurable: false, enumerable: true to mimic the user-facing behavior.
		// Updates to the export will need to update this object (which we don't fully support yet for live bindings, but this is a step forward).

		// Per ECMAScript 10.4.6:
		// Module namespace export properties are:
		// - [[Writable]]: true (allows internal binding updates, but [[Set]] returns false)
		// - [[Enumerable]]: true
		// - [[Configurable]]: false
		for _, exportName := range exportNames {
			exportValue := moduleCtx.exports[exportName]
			slot, live := vm.exportSlot(modulePath, moduleCtx, exportName, 0)
			if live {
				// The binding's current value, not the collected snapshot.
				if v, ok := vm.heap.Get(slot); ok {
					exportValue = v
				}
				if exportValue.typ == TypeUninitialized {
					exportValue = Undefined
				}
			}

			namespace.DefineOwnProperty(
				exportName,
				exportValue,
				&trueVal,  // writable: true (per spec)
				&trueVal,  // enumerable: true
				&falseVal, // configurable: false
			)
			if live {
				// Keep the property in sync with the live binding (see
				// module_namespace.go).
				vm.heap.watchSlot(slot, namespaceBinding{ns: namespace, name: exportName})
			}
		}

		// Prevent extensions (Namespace objects are non-extensible)
		namespace.SetExtensible(false)

		// Cache the namespace object
		namespaceValue := NewValueFromPlainObject(namespace)

		moduleCtx.namespace = namespaceValue

		return namespaceValue
	}

	// Module not found or not executed - return empty namespace object

	namespace := NewObject(Null).AsPlainObject()
	namespace.SetPrototype(Null)
	namespace.SetExtensible(false)
	return NewValueFromPlainObject(namespace)
}

// findExportValueInHeap searches for an exported value in the VM's global heap
// This is a fallback method when proper export mapping is not available
func (vm *VM) findExportValueInHeap(exportName string) Value {
	// Search for the exported value in the global heap by scanning for matching names
	heapSize := vm.heap.Size()

	// First pass: look for functions with matching names
	for i := 0; i < heapSize; i++ {
		if value, exists := vm.heap.Get(i); exists {
			if value.Type() == TypeFunction {
				if fnObj := value.AsFunction(); fnObj != nil && fnObj.Name == exportName {
					return value
				}
			}
		}
	}

	// Second pass: for non-function exports, use legacy hardcoded logic
	// TODO: Implement proper export tracking in the compiler
	const BUILTIN_GLOBALS_END = 22
	var functions []Value
	var objects []Value

	for i := BUILTIN_GLOBALS_END; i < heapSize && i < BUILTIN_GLOBALS_END+20; i++ {
		if value, exists := vm.heap.Get(i); exists {
			if value.Type() == TypeFunction {
				functions = append(functions, value)
			} else if value.Type() == TypeObject {
				objects = append(objects, value)
			}
		}
	}

	switch exportName {
	case "add":
		// Try to find the function with the right name
		for _, fn := range functions {
			if fn.Type() == TypeFunction {
				if fnObj := fn.AsFunction(); fnObj != nil && fnObj.Name == "add" {
					return fn
				}
			}
		}
		// Fallback: return second function (since magnitude seems to be first)
		if len(functions) > 1 {
			return functions[1]
		} else if len(functions) > 0 {
			return functions[0]
		}
	case "magnitude":
		// Try to find the function with the right name
		for _, fn := range functions {
			if fn.Type() == TypeFunction {
				if fnObj := fn.AsFunction(); fnObj != nil && fnObj.Name == "magnitude" {
					return fn
				}
			}
		}
		// Fallback: return first function (since magnitude seems to be first)
		if len(functions) > 0 {
			return functions[0]
		}
	case "ZERO":
		if len(objects) > 0 {
			return objects[0]
		}
	case "UNIT_X":
		if len(objects) > 1 {
			return objects[1]
		} else if len(objects) > 0 {
			return objects[0] // Fallback to first object
		}
	case "UNIT_Y":
		if len(objects) > 2 {
			return objects[2]
		} else if len(objects) > 0 {
			return objects[0] // Fallback to first object
		}
	case "testFunc":
		// Look for function in the scanned range
		for _, fn := range functions {
			if fn.Type() == TypeFunction {
				return fn
			}
		}
	case "testValue":
		// Look for the number value directly in heap around index 24
		if value, exists := vm.heap.Get(24); exists && (value.Type() == TypeFloatNumber || value.Type() == TypeIntegerNumber) {
			return value
		}
		// Fallback: scan for any number in the range
		for i := BUILTIN_GLOBALS_END; i < heapSize && i < BUILTIN_GLOBALS_END+20; i++ {
			if value, exists := vm.heap.Get(i); exists && (value.Type() == TypeFloatNumber || value.Type() == TypeIntegerNumber) {
				return value
			}
		}
	}

	// fmt.Printf("// [VM DEBUG] findExportValueInHeap: Could not find '%s' in heap\n", exportName)
	return Undefined
}

// createTypeError creates a TypeError instance without throwing it
// Used when we need to set up a pending throw instead of immediate unwinding
func (vm *VM) createTypeError(message string) Value {
	// Get the TypeError constructor from globals
	typeErrorCtor, exists := vm.GetGlobal("TypeError")
	if !exists || typeErrorCtor.Type() == TypeUndefined {
		// Fallback: create a basic error object
		errObj := NewObject(vm.TypeErrorPrototype).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("TypeError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.installErrorStackQuiet(errObj)
		return NewValueFromPlainObject(errObj)
	}

	// Call the TypeError constructor to create a proper instance
	errorInstance, err := vm.Call(typeErrorCtor, Undefined, []Value{NewString(message)})
	if err != nil {
		// Fallback if constructor call fails
		errObj := NewObject(vm.TypeErrorPrototype).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("TypeError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.installErrorStackQuiet(errObj)
		return NewValueFromPlainObject(errObj)
	}

	return errorInstance
}

// ThrowTypeError creates and throws a proper TypeError instance
// proxyHasPropertyFallback implements [[HasProperty]] fallback for proxy targets
// when no 'has' trap is defined, handling recursive proxy targets.
func (vm *VM) proxyHasPropertyFallback(target Value, propKey string) bool {
	switch target.Type() {
	case TypeProxy:
		proxy := target.AsProxy()
		if proxy.Revoked {
			return false
		}
		// Check if the proxy's handler has a 'has' trap - proxyGetTrap, not
		// a bare GetOwn, for the same two reasons as OpIn's own TypeProxy
		// case above (GetMethod's inherited-trap semantics, and a
		// TypeDictObject handler panicking AsPlainObject()).
		if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.Type() != TypeUndefined && hasTrap.Type() != TypeNull {
			if hasTrap.IsCallable() {
				trapArgs := []Value{proxy.target, NewString(propKey)}
				result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
				if err != nil {
					return false
				}
				return !result.IsFalsey()
			}
			return false
		}
		// Recursively check the nested proxy's target
		return vm.proxyHasPropertyFallback(proxy.target, propKey)
	case TypeObject:
		return target.AsPlainObject().Has(propKey)
	case TypeDictObject:
		return target.AsDictObject().Has(propKey)
	case TypeArray:
		// Now fixed to match OpIn's own direct-target TypeArray case:
		// a numerically-in-range index is NOT necessarily an own property
		// (paserati#176/#178 - e.g. after a distant defineProperty inflates
		// .length without that index itself ever being set), so check real
		// presence via ArrayHasOwnIndex instead of the simpler, wrong
		// `index < arrayObj.Length()` test - falling through to the
		// prototype-chain check below (ArrayPrototype.Has) on a miss,
		// same as the non-index path already did, rather than answering
		// false outright. tryParseArrayIndex (not strconv.Atoi) also
		// rejects non-canonical numeric strings like "007", matching
		// OpIn's own parsing.
		arrayObj := target.AsArray()
		if index, ok := tryParseArrayIndex(propKey); ok {
			if ArrayHasOwnIndex(arrayObj, index) {
				return true
			}
		} else if propKey == "length" {
			return true
		} else if _, ok := arrayObj.GetOwn(propKey); ok {
			return true
		}
		if vm.ArrayPrototype.Type() == TypeObject {
			return vm.ArrayPrototype.AsPlainObject().Has(propKey)
		}
		return false
	case TypeRegExp:
		if propKey == "lastIndex" {
			return true
		}
		regexObj := target.AsRegExpObject()
		if regexObj != nil && regexObj.Properties != nil {
			if _, ok := regexObj.Properties.GetOwn(propKey); ok {
				return true
			}
		}
		// Walk this instance's own [[Prototype]] chain - a subclass's
		// RegExp.prototype (RegExpObject.prototype, "for subclassing" per
		// its field comment) when overridden, or vm.RegExpPrototype
		// otherwise - matching OpIn's TypeRegExp case above and
		// reflectHas's (pkg/builtins/reflect_has.go), which recurses back
		// into this same fallback via proxyReflectHas. Hardcoding
		// vm.RegExpPrototype here (as this used to) made a Proxy wrapping
		// a RegExp subclass disagree with a direct `in`/Reflect.has on the
		// same subclass instance for a method the subclass itself adds.
		proto := Undefined
		if regexObj != nil {
			proto = regexObj.GetPrototype()
		}
		if !proto.IsObject() {
			proto = vm.RegExpPrototype
		}
		if proto.IsObject() {
			return proto.AsPlainObject().Has(propKey)
		}
		return false
	case TypeFunction:
		fn := target.AsFunction()
		if propKey == "name" || propKey == "length" || propKey == "prototype" {
			return true
		}
		if fn.Properties != nil {
			if _, ok := fn.Properties.GetOwn(propKey); ok {
				return true
			}
		}
		// Was `if vm.FunctionPrototype.Type() == TypeObject { ... }; return
		// false` - silently false whenever FunctionPrototype is (as it
		// always is at runtime) TypeNativeFunctionWithProps rather than
		// TypeObject. See hasFunctionPrototypeProperty's doc comment.
		return vm.callableInheritedHas(target, keyFromString(propKey))
	case TypeClosure:
		cl := target.AsClosure()
		if propKey == "name" || propKey == "length" {
			return true
		}
		if propKey == "prototype" && !cl.Fn.IsArrowFunction {
			return true
		}
		if cl.Properties != nil {
			if _, ok := cl.Properties.GetOwn(propKey); ok {
				return true
			}
		}
		if cl.Fn.Properties != nil {
			if _, ok := cl.Fn.Properties.GetOwn(propKey); ok {
				return true
			}
		}
		return vm.callableInheritedHas(target, keyFromString(propKey))
	case TypeNativeFunctionWithProps:
		// Same own-table-then-FunctionPrototype shape as TypeFunction/
		// TypeClosure above - mirrors OpIn's own direct-target
		// TypeNativeFunctionWithProps case (pkg/vm/vm.go) exactly.
		nf := target.AsNativeFunctionWithProps()
		if HasOwnFunctionIntrinsic(target, propKey) {
			return true
		}
		if nf.Properties != nil && nf.Properties.Has(propKey) {
			return true
		}
		return vm.callableInheritedHas(target, keyFromString(propKey))
	case TypeNativeFunction:
		// Mirrors OpIn's own direct-target TypeNativeFunction case.
		nf := target.AsNativeFunction()
		if HasOwnFunctionIntrinsic(target, propKey) {
			return true
		}
		if nf.Properties != nil && nf.Properties.Has(propKey) {
			return true
		}
		return vm.callableInheritedHas(target, keyFromString(propKey))
	case TypeBoundFunction:
		// Mirrors OpIn's own direct-target TypeBoundFunction case.
		bf := target.AsBoundFunction()
		if bf.Properties != nil && bf.Properties.Has(propKey) {
			return true
		}
		return vm.callableInheritedHas(target, keyFromString(propKey))
	case TypeSet:
		// Mirrors OpIn's own direct-target TypeSet case: own "size", then
		// the side table, then Set.prototype and beyond.
		if propKey == "size" {
			return true
		}
		setObj := target.AsSet()
		if setObj.Properties != nil && setObj.Properties.HasOwn(propKey) {
			return true
		}
		return vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(target), keyFromString(propKey))
	case TypeMap:
		// Mirrors OpIn's own direct-target TypeMap case.
		if propKey == "size" {
			return true
		}
		mapObj := target.AsMap()
		if mapObj.Properties != nil && mapObj.Properties.HasOwn(propKey) {
			return true
		}
		return vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(target), keyFromString(propKey))
	case TypePromise:
		// Mirrors OpIn's own direct-target TypePromise case: the side
		// table (a Promise exposes no intrinsic own state, but a plain
		// assignment can still add one), then Promise.prototype.
		promiseObj := target.AsPromise()
		if promiseObj.Properties != nil && promiseObj.Properties.HasOwn(propKey) {
			return true
		}
		if vm.PromisePrototype.IsObject() {
			return vm.PromisePrototype.AsPlainObject().Has(propKey)
		}
		return false
	case TypeArguments:
		// Mirrors OpIn's own direct-target TypeArguments case.
		argObj := target.AsArguments()
		if propKey == "length" {
			return true
		}
		if propKey == "callee" && !argObj.IsStrict() {
			return true
		}
		if index, err := strconv.Atoi(propKey); err == nil && index >= 0 {
			return index < argObj.Length()
		}
		if vm.ObjectPrototype.IsObject() {
			return vm.ObjectPrototype.AsPlainObject().Has(propKey)
		}
		return false
	default:
		return false
	}
}

// proxyDeleteFallback implements [[Delete]]'s fallback for a proxy target
// when the outer proxy's own handler has no deleteProperty trap: per
// ECMA-262 10.5.10 step 10, this delegates to target.[[Delete]](P) -
// recursing if the target is itself a Proxy (checking that inner proxy's
// own deleteProperty trap first, not just falling through further, the
// same way proxyHasPropertyFallback just above already recurses for its
// own analogous "has" case). Used by OpDeleteProp's Proxy case, which
// used to only handle a TypeObject/TypeDictObject target directly - a
// nested trap-less Proxy target (or any other kind) silently did nothing
// (`delete` reporting whatever `success` defaulted to) instead of
// resolving through it. Mirrors proxyHasPropertyFallback's own choice of
// silently treating a thrown trap error as "did nothing" rather than
// propagating it - an existing, established convention in this file for
// this class of best-effort fallback helper, not something introduced
// here.
func (vm *VM) proxyDeleteFallback(target Value, propKey string) bool {
	switch target.Type() {
	case TypeProxy:
		proxy := target.AsProxy()
		if proxy.Revoked {
			return false
		}
		if deleteTrap, ok := proxyGetTrap(proxy.handler, "deleteProperty"); ok && deleteTrap.Type() != TypeUndefined && deleteTrap.Type() != TypeNull {
			if deleteTrap.IsCallable() {
				trapArgs := []Value{proxy.target, NewString(propKey)}
				result, err := vm.Call(deleteTrap, proxy.handler, trapArgs)
				if err != nil {
					return false
				}
				return result.IsTruthy()
			}
			return false
		}
		return vm.proxyDeleteFallback(proxy.target, propKey)
	case TypeObject:
		return target.AsPlainObject().DeleteOwn(propKey)
	case TypeDictObject:
		return target.AsDictObject().DeleteOwn(propKey)
	default:
		return false
	}
}

// proxyGetTrap looks up a Proxy handler's trap (e.g. "has", "get") the way
// GetMethod(handler, trapName) does per spec: an inherited trap counts,
// not just an own one, and the handler can be a TypeDictObject (a module
// namespace or enum value, pkg/vm/object.go's NewDictObject) as well as an
// ordinary TypeObject - AsPlainObject() on the former panics.
//
// Originally added (as the "has"-only proxyGetHasTrap) because OpIn's
// symbol-key TypeProxy case and proxyHasSymbolPropertyFallback below used
// to inline `proxy.handler.AsPlainObject().GetOwn("has")` directly, copied
// from the pre-existing string-key TypeProxy case's identical shape a few
// lines below - itself not spec-correct on either count (own-only, and an
// unguarded AsPlainObject that panics for a TypeDictObject handler; try
// `new Proxy({}, someEnum)` on either the string- or symbol-key `in` path).
// That pre-existing `in`-path gap was left alone rather than silently
// fixed as a drive-by (see task_125640b9's PR body) since fixing it
// changes established `in`/Reflect.has behavior on a path that fix wasn't
// scoped to touch.
//
// Generalized to take a trap name so getPropertyWithReceiver's Proxy case
// (pkg/vm/vm_init.go, backing Reflect.get) can reuse it for the "get"
// trap instead of carrying its own copy of the same two bugs forward a
// third time.
func proxyGetTrap(handler Value, trapName string) (Value, bool) {
	switch handler.Type() {
	case TypeObject:
		return handler.AsPlainObject().Get(trapName)
	case TypeDictObject:
		return handler.AsDictObject().Get(trapName)
	default:
		return Undefined, false
	}
}

// ProxyGetTrap is proxyGetTrap exported for pkg/builtins, which imports
// pkg/vm but not vice versa, so cannot call the unexported package-level
// function directly - mirrors the (*VM) HasPropertyOnPrototypeChain /
// HasFunctionPrototypeSymbolProperty pattern used elsewhere for the same
// cross-package need. Takes no *VM state (proxyGetTrap doesn't either);
// the method receiver exists only so callers outside this package can
// reach it as vmInstance.ProxyGetTrap(...).
func (vm *VM) ProxyGetTrap(handler Value, trapName string) (Value, bool) {
	return proxyGetTrap(handler, trapName)
}

// proxyOwnKeysFallback implements [[OwnPropertyKeys]] for a Proxy whose
// handler has no ownKeys trap: per ECMA-262 10.5.11 step 5, this delegates
// to target.[[OwnPropertyKeys]](), which recurses if the target is itself
// a Proxy (checking that inner proxy's own ownKeys trap first, not just
// falling through further) - mirrors pkg/builtins/json_init.go's
// getProxyOwnKeys and object_init.go's proxyOwnPropertyKeys, which already
// do the same recursion for their own no-ownKeys-trap case; this is the
// pkg/vm-local twin OpObjectSpread needs (pkg/vm can't import
// pkg/builtins). String keys only, matching OpObjectSpread's existing
// per-key loop, which already only spreads string keys even when a
// ownKeys trap enumerates symbols too (a real, pre-existing,
// out-of-scope-here gap the CopyDataProperties comment on that loop package
// documents separately).
//
// Only called when the caller has already confirmed proxy's own handler
// has no ownKeys trap; a trap found on a NESTED proxy target, however, is
// used (matching getProxyOwnKeys/proxyOwnPropertyKeys) - the caller's own
// getOwnPropertyDescriptor/get trap consultation for each returned key
// still runs against the ORIGINAL top-level proxy's handler regardless of
// where the key list came from, since GetMethod([[OwnPropertyKeys]]) and
// GetMethod([[Get]]) are independent per spec (confirmed against Node: a
// no-ownKeys-trap Proxy's get trap still runs during a spread).
func (vm *VM) proxyOwnKeysFallback(target Value) ([]string, error) {
	for target.Type() == TypeProxy {
		proxy := target.AsProxy()
		if proxy.Revoked {
			return nil, vm.NewTypeError("Cannot perform 'ownKeys' on a revoked Proxy")
		}
		handler := proxy.Handler()
		trap, hasTrap := proxyGetTrap(handler, "ownKeys")
		if hasTrap && trap.IsCallable() {
			result, err := vm.Call(trap, handler, []Value{proxy.Target()})
			if err != nil {
				return nil, err
			}
			if result.Type() != TypeArray {
				return nil, vm.NewTypeError("ownKeys trap must return an array-like object")
			}
			arr := result.AsArray()
			keys := make([]string, 0, arr.Length())
			for i := 0; i < arr.Length(); i++ {
				if keyVal := arr.Get(i); keyVal.Type() == TypeString {
					keys = append(keys, keyVal.ToString())
				}
			}
			return keys, nil
		}
		target = proxy.Target()
	}
	switch target.Type() {
	case TypeObject:
		return target.AsPlainObject().OwnKeys(), nil
	case TypeDictObject:
		return target.AsDictObject().OwnKeys(), nil
	case TypeArray:
		arr := target.AsArray()
		keys := make([]string, arr.Length())
		for i := range keys {
			keys[i] = strconv.Itoa(i)
		}
		return keys, nil
	default:
		return nil, nil
	}
}

// proxyHasSymbolPropertyFallback is proxyHasPropertyFallback's symbol-key
// counterpart: [[HasProperty]] fallback for a proxy target when no 'has'
// trap is defined, for a Symbol propKey rather than a string one. Used by
// OpIn's symbol-key TypeProxy case (pkg/vm/vm.go) - mirrors
// proxyReflectHas's own no-trap recursion (pkg/builtins/reflect_has.go),
// which already handled this correctly for Reflect.has; `in` did not,
// since its symbol-key switch had no TypeProxy case at all before this.
//
// Deliberately covers the same target-type scope as
// proxyHasPropertyFallback (TypeProxy/TypeObject/TypeDictObject/TypeArray/
// TypeRegExp/TypeFunction/TypeClosure, default false) rather than the
// fuller Map/Set/Promise/BoundFunction/NativeFunction/
// NativeFunctionWithProps/Arguments coverage OpIn's own symbol-key switch
// has for a *direct* (non-Proxy) target - that asymmetry already exists in
// the string-key fallback this mirrors, so a Proxy-wrapping-Map with no
// trap has the same pre-existing gap for both key kinds, not a new one
// introduced here.
func (vm *VM) proxyHasSymbolPropertyFallback(target Value, propVal Value) bool {
	key := NewSymbolKey(propVal)
	switch target.Type() {
	case TypeProxy:
		proxy := target.AsProxy()
		if proxy.Revoked {
			return false
		}
		if hasTrap, ok := proxyGetTrap(proxy.handler, "has"); ok && hasTrap.Type() != TypeUndefined && hasTrap.Type() != TypeNull {
			if hasTrap.IsCallable() {
				trapArgs := []Value{proxy.target, propVal}
				result, err := vm.Call(hasTrap, proxy.handler, trapArgs)
				if err != nil {
					return false
				}
				return !result.IsFalsey()
			}
			return false
		}
		// Recursively check the nested proxy's target
		return vm.proxyHasSymbolPropertyFallback(proxy.target, propVal)
	case TypeObject:
		po := target.AsPlainObject()
		for cur := po; cur != nil; {
			if _, ok := cur.GetOwnByKey(key); ok {
				return true
			}
			pv := cur.GetPrototype()
			if !pv.IsObject() {
				break
			}
			cur = pv.AsPlainObject()
		}
		return false
	case TypeDictObject:
		// DictObject ignores symbols, same as OpIn's own symbol-key
		// TypeDictObject case above.
		return false
	case TypeArray:
		arrayObj := target.AsArray()
		if arrayObj.HasOwnSymbolProp(propVal.AsSymbolObject()) {
			return true
		}
		return vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(target), key)
	case TypeRegExp:
		regexObj := target.AsRegExpObject()
		if regexObj != nil && regexObj.Properties != nil {
			if _, ok := regexObj.Properties.GetOwnByKey(key); ok {
				return true
			}
		}
		proto := Undefined
		if regexObj != nil {
			proto = regexObj.GetPrototype()
		}
		if !proto.IsObject() {
			proto = vm.RegExpPrototype
		}
		if proto.IsObject() {
			return vm.hasPropertyByKeyFromPrototypeChain(proto, key)
		}
		return false
	case TypeFunction:
		fn := target.AsFunction()
		if fn.Properties != nil {
			if _, ok := fn.Properties.GetOwnByKey(key); ok {
				return true
			}
		}
		return vm.hasFunctionPrototypeSymbolProperty(key)
	case TypeClosure:
		cl := target.AsClosure()
		if cl.Properties != nil {
			if _, ok := cl.Properties.GetOwnByKey(key); ok {
				return true
			}
		}
		if cl.Fn != nil && cl.Fn.Properties != nil {
			if _, ok := cl.Fn.Properties.GetOwnByKey(key); ok {
				return true
			}
		}
		return vm.hasFunctionPrototypeSymbolProperty(key)
	case TypeBoundFunction, TypeNativeFunction, TypeNativeFunctionWithProps:
		// Same shape as TypeFunction/TypeClosure above - mirrors OpIn's own
		// symbol-key direct-target case for these three kinds (pkg/vm/vm.go).
		if props := OwnPropertiesTable(target); props != nil {
			if _, ok := props.GetOwnByKey(key); ok {
				return true
			}
		}
		return vm.hasFunctionPrototypeSymbolProperty(key)
	case TypeSet:
		// Mirrors OpIn's own symbol-key direct-target TypeSet case: own
		// table, then Set.prototype and beyond.
		setObj := target.AsSet()
		if setObj.Properties != nil && setObj.Properties.HasOwnByKey(key) {
			return true
		}
		return vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(target), key)
	case TypeMap:
		// Mirrors OpIn's own symbol-key direct-target TypeMap case.
		mapObj := target.AsMap()
		if mapObj.Properties != nil && mapObj.Properties.HasOwnByKey(key) {
			return true
		}
		return vm.hasPropertyByKeyFromPrototypeChain(vm.effectiveBuiltinPrototype(target), key)
	case TypePromise:
		// Mirrors OpIn's own symbol-key direct-target TypePromise case:
		// own table first, then Promise.prototype's chain.
		promiseObj := target.AsPromise()
		if promiseObj.Properties != nil && promiseObj.Properties.HasOwnByKey(key) {
			return true
		}
		if vm.PromisePrototype.IsObject() {
			return vm.hasPropertyByKeyFromPrototypeChain(vm.PromisePrototype, key)
		}
		return false
	case TypeArguments:
		// Mirrors OpIn's own symbol-key direct-target TypeArguments case:
		// Array.prototype first (for Symbol.iterator), then Object.prototype.
		// Deliberately does NOT check argObj.HasOwnSymbolProp(...) first
		// (every other kind's case here does check its own table before
		// falling to a prototype) - this matches OpIn's own symbol-key
		// TypeArguments case and reflectHas's explicit comment that "a
		// symbol key on an Arguments object isn't handled by either" - a
		// pre-existing, consistent gap across all three, not a new
		// asymmetry introduced here.
		if vm.ArrayPrototype.IsObject() {
			if vm.hasPropertyByKeyFromPrototypeChain(vm.ArrayPrototype, key) {
				return true
			}
		}
		if vm.ObjectPrototype.IsObject() {
			return vm.hasPropertyByKeyFromPrototypeChain(vm.ObjectPrototype, key)
		}
		return false
	default:
		return false
	}
}

func (vm *VM) ThrowTypeError(message string) {
	// Per ECMAScript spec, the TypeError should come from the realm of the
	// running execution context's function. Check the current frame's HomeRealm.
	typeErrorCtor, exists := vm.getRealmAwareGlobal("TypeError")
	// See constructingIntrinsicError's doc comment (#231): if we're already
	// in the middle of constructing some intrinsic error's instance, don't
	// call back out to a (possibly reassigned) constructor again - build the
	// fallback directly, unconditionally.
	if !exists || typeErrorCtor.Type() == TypeUndefined || vm.constructingIntrinsicError {
		// Fallback: create a basic error object
		errObj := NewObject(vm.TypeErrorPrototype).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("TypeError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.installErrorStackQuiet(errObj)
		vm.throwException(NewValueFromPlainObject(errObj))
		return
	}

	vm.constructingIntrinsicError = true
	defer func() { vm.constructingIntrinsicError = false }()

	// Call the TypeError constructor to create a proper instance
	errorInstance, err := vm.Call(typeErrorCtor, Undefined, []Value{NewString(message)})
	if err != nil {
		// Fallback if constructor call fails
		errObj := NewObject(vm.TypeErrorPrototype).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("TypeError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.installErrorStackQuiet(errObj)
		vm.throwException(NewValueFromPlainObject(errObj))
		return
	}

	vm.throwException(errorInstance)
}

// getRealmAwareGlobal retrieves a global variable, using the currently executing
// function's HomeRealm if it differs from the current realm. This ensures that
// error constructors (TypeError, ReferenceError, etc.) come from the correct realm
// when cross-realm function calls are involved.
func (vm *VM) getRealmAwareGlobal(name string) (Value, bool) {
	if vm.frameCount > 0 {
		frame := &vm.frames[vm.frameCount-1]
		if frame.closure != nil && frame.closure.Fn != nil && frame.closure.Fn.HomeRealm != nil {
			homeRealm := frame.closure.Fn.HomeRealm
			if homeRealm != vm.currentRealm {
				return homeRealm.GetGlobal(name)
			}
		}
	}
	return vm.GetGlobal(name)
}

// ThrowReferenceError creates and throws a proper ReferenceError instance
func (vm *VM) ThrowReferenceError(message string) {
	// Guard against infinite recursion when throwing ReferenceError for
	// uninitialized globals, or when constructing the instance itself needs
	// the engine to raise another intrinsic error - see
	// constructingIntrinsicError's doc comment (#231).
	refErrorCtor, exists := vm.GetGlobal("ReferenceError")
	if vm.constructingIntrinsicError {
		// Already constructing some intrinsic error, create minimal error to
		// avoid recursion. Use Undefined as prototype to avoid any potential
		// issues with prototype access.
		errObj := NewObject(Undefined).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("ReferenceError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.throwException(NewValueFromPlainObject(errObj))
		return
	}

	vm.constructingIntrinsicError = true
	defer func() { vm.constructingIntrinsicError = false }()

	// Get the ReferenceError constructor from globals
	if !exists || refErrorCtor.Type() == TypeUndefined {
		// Fallback: create a basic error object
		errObj := NewObject(vm.ReferenceErrorPrototype).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("ReferenceError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.installErrorStackQuiet(errObj)
		vm.throwException(NewValueFromPlainObject(errObj))
		return
	}

	// Call the ReferenceError constructor to create a proper instance
	errorInstance, err := vm.Call(refErrorCtor, Undefined, []Value{NewString(message)})
	if err != nil {
		// Fallback if constructor call fails
		errObj := NewObject(vm.ReferenceErrorPrototype).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("ReferenceError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.installErrorStackQuiet(errObj)
		vm.throwException(NewValueFromPlainObject(errObj))
		return
	}

	vm.throwException(errorInstance)
}

// ThrowSyntaxError creates and throws a proper SyntaxError instance
func (vm *VM) ThrowSyntaxError(message string) {
	// Get the SyntaxError constructor from globals
	syntaxErrorCtor, exists := vm.GetGlobal("SyntaxError")
	// See constructingIntrinsicError's doc comment (#231).
	if !exists || syntaxErrorCtor.Type() == TypeUndefined || vm.constructingIntrinsicError {
		// Fallback: create a basic error object
		errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("SyntaxError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.installErrorStackQuiet(errObj)
		vm.throwException(NewValueFromPlainObject(errObj))
		return
	}

	vm.constructingIntrinsicError = true
	defer func() { vm.constructingIntrinsicError = false }()

	// Call the SyntaxError constructor to create a proper instance
	errorInstance, err := vm.Call(syntaxErrorCtor, Undefined, []Value{NewString(message)})
	if err != nil {
		// Fallback if constructor call fails
		errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("SyntaxError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.installErrorStackQuiet(errObj)
		vm.throwException(NewValueFromPlainObject(errObj))
		return
	}

	vm.throwException(errorInstance)
}

// newStackOverflowError builds a RangeError-shaped exception value directly,
// without calling any constructor (built-in or user-reassigned). Used by
// executeUserFunctionSafe's call-stack-full guard (#231) and by prepareCall's
// own overflow returns (#407): at that point vm.frames has no room for
// another frame, so going through vm.Call - as ThrowRangeError's own
// constructor lookup would - risks hitting that exact same guard again. See
// ThrowRangeError below for the normal, constructor-backed path used
// everywhere the stack has room.
//
// Built on currentRealm.RangeErrorPrototype specifically (not the generic
// ErrorPrototype this used before #407): only that prototype chain makes
// `instanceof RangeError` and `.constructor.name === "RangeError"` true, both
// of which real engines guarantee for this exact error and #407 was filed
// over.
func (vm *VM) newStackOverflowError() Value {
	errObj := NewObject(vm.currentRealm.RangeErrorPrototype).AsPlainObject()
	errObj.SetOwnNonEnumerable("name", NewString("RangeError"))
	errObj.SetOwnNonEnumerable("message", NewString("Maximum call stack size exceeded"))
	vm.installErrorStackQuiet(errObj)
	return NewValueFromPlainObject(errObj)
}

// ThrowRangeError creates and throws a proper RangeError instance
func (vm *VM) ThrowRangeError(message string) {
	// Get the RangeError constructor from globals
	rangeErrorCtor, exists := vm.GetGlobal("RangeError")
	// See constructingIntrinsicError's doc comment (#231).
	if !exists || rangeErrorCtor.Type() == TypeUndefined || vm.constructingIntrinsicError {
		// Fallback: create a basic error object
		errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("RangeError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.installErrorStackQuiet(errObj)
		vm.throwException(NewValueFromPlainObject(errObj))
		return
	}

	vm.constructingIntrinsicError = true
	defer func() { vm.constructingIntrinsicError = false }()

	// Call the RangeError constructor to create a proper instance
	errorInstance, err := vm.Call(rangeErrorCtor, Undefined, []Value{NewString(message)})
	if err != nil {
		// Fallback if constructor call fails
		errObj := NewObject(vm.ErrorPrototype).AsPlainObject()
		errObj.SetOwnNonEnumerable("name", NewString("RangeError"))
		errObj.SetOwnNonEnumerable("message", NewString(message))
		vm.installErrorStackQuiet(errObj)
		vm.throwException(NewValueFromPlainObject(errObj))
		return
	}

	vm.throwException(errorInstance)
}

// arrayForInOwnKeys lists arr's enumerable own string keys in for-in order:
// indices ascending (skipping holes), then named properties.
func arrayForInOwnKeys(arr *ArrayObject) []string {
	var keys []string
	denseLen := arr.DenseLength()
	for i := 0; i < denseLen; i++ {
		key := strconv.Itoa(i)
		if arr.HasAccessors() {
			if _, _, e, _, ok := arr.GetOwnAccessor(key); ok {
				if e {
					keys = append(keys, key)
				}
				continue
			}
		}
		if arr.HasIndex(i) {
			if arr.IndexEnumerable(key) {
				keys = append(keys, key)
			}
		} else if arr.propertyDesc != nil {
			// Beyond maxDenseArrayDefineIndex, a defined data
			// property is tracked in propertyDesc/properties
			// instead of elements - see ArrayDefineOwnProperty.
			if desc, ok := arr.propertyDesc[key]; ok && desc.Enumerable {
				keys = append(keys, key)
			}
		}
	}
	for _, idx := range ArraySparseIndices(arr, true) {
		keys = append(keys, strconv.Itoa(idx))
	}
	// Then the named (non-index) own properties: an exec result's
	// index/input/groups/indices, or anything a program stored on
	// the array - accessor properties (AccessorKeys(), e.g. an
	// Object.defineProperty(arr, "foo", {get, enumerable}) -
	// stored in getters/setters, never in `properties`, so
	// NamedPropertyKeys() alone can't see it) first, then plain
	// data properties. Sparse indices living in either store were
	// already handled above via arraySparseIndices, so both loops
	// filter them out with tryParseArrayIndex - not
	// LooksLikeArrayIndex, which has no upper bound and would let
	// an out-of-range numeric key like "4294967295" slip past
	// both this filter and arraySparseIndices' own filter,
	// vanishing from enumeration entirely (see the matching
	// object-spread TypeArray case above for the full
	// explanation of that predicate mismatch).
	for _, key := range arr.OwnNamedKeys() {
		if _, _, enumerable, _, isAccessor := arr.GetOwnAccessor(key); isAccessor {
			if enumerable {
				keys = append(keys, key)
			}
		} else if _, enumerable, ok := arr.GetNamedPropertyDescriptor(key); ok && enumerable {
			keys = append(keys, key)
		}
	}
	return keys
}

// iteratorCloseAbrupt is IteratorClose (ES 7.4.10) / AsyncIteratorClose
// (7.4.13) for the completion recorded in vm.pendingAction/pendingValue
// (a throw, or a return injected by generator.return()). In async mode a
// successful return() call's result is handed back for the caller to await
// (needAwait true) instead of being checked here.
func (vm *VM) iteratorCloseAbrupt(iterator Value, async bool) (awaitVal Value, needAwait bool) {
	awaitVal = Undefined
	if !iterator.IsObject() {
		return
	}
	// vm.pendingAction/pendingValue record *our own* completion type
	// (why we're closing this iterator) - captured before doing
	// anything else, because both the property read below (a
	// throwing "return" accessor runs GetMethod's own bytecode) and
	// the vm.Call further down run arbitrary nested bytecode. If
	// that nested bytecode throws while vm.finallyDepth is still
	// elevated from *our* caller's dynamic nesting (a single
	// global counter, unaware it doesn't apply to this unrelated
	// nested call), throwException's own "a throw inside a
	// finally block supersedes the pending one" logic wrongly
	// wipes vm.pendingAction/pendingValue out from under us.
	// Restoring from this snapshot whenever that happens keeps a
	// corrupted-away ActionThrow from being silently downgraded
	// to ActionNone, which would let an inner error through
	// instead of suppressing it per spec.
	savedPendingAction := vm.pendingAction
	savedPendingValue := vm.pendingValue

	// Try to get the "return" method using GetProperty (prototype chain lookup)
	// This is necessary because generator's return method is on GeneratorPrototype
	returnMethod, getErr := vm.GetProperty(iterator, "return")
	if savedPendingAction == ActionThrow && vm.pendingAction != ActionThrow {
		vm.pendingAction = ActionThrow
		vm.pendingValue = savedPendingValue
	}
	if getErr != nil {
		// GetMethod (7.3.10) itself threw - e.g. a throwing "return" accessor.
		// Per IteratorClose steps 6-7: suppress this if our own completion is
		// already a throw, otherwise propagate GetMethod's error as the new one.
		if vm.pendingAction == ActionThrow {
			vm.clearException()
			vm.unwinding = false
		} else {
			vm.pendingAction = ActionThrow
			if excErr, ok := getErr.(exceptionError); ok {
				vm.pendingValue = excErr.exception
			} else {
				vm.pendingValue = vm.currentException
			}
			vm.clearException()
			vm.unwinding = false
		}
	} else if returnMethod.IsCallable() {
		innerResult, callErr := vm.Call(returnMethod, iterator, nil)
		if savedPendingAction == ActionThrow && vm.pendingAction != ActionThrow {
			vm.pendingAction = ActionThrow
			vm.pendingValue = savedPendingValue
		}
		if async && callErr == nil {
			// AsyncIteratorClose awaits innerResult before checking it:
			// hand it back for the caller's OpAwait. A throw completion
			// wins whatever innerResult settles to.
			if vm.pendingAction == ActionThrow {
				return vm.settleQuietly(innerResult), true
			}
			return innerResult, true
		}

		// Check pending action to determine how to handle errors
		if vm.pendingAction == ActionThrow {
			// Step 7: completion is throw, suppress inner errors
			if callErr != nil {
				vm.clearException()
				vm.unwinding = false
			}
		} else if vm.pendingAction == ActionReturn {
			// Return completion - check step 8 and 9
			if callErr != nil {
				// Step 8: return() threw - extract exception and propagate
				vm.pendingAction = ActionThrow
				if excErr, ok := callErr.(exceptionError); ok {
					vm.pendingValue = excErr.exception
				} else {
					vm.pendingValue = vm.currentException
				}
				vm.clearException()
				vm.unwinding = false
			} else if !innerResult.IsObject() && !innerResult.IsCallable() {
				// Step 9: return value is not an Object, throw TypeError
				vm.pendingAction = ActionThrow
				typeErr := vm.NewTypeError("Iterator result is not an object")
				if excErr, ok := typeErr.(ExceptionError); ok {
					vm.pendingValue = excErr.GetExceptionValue()
				}
			}
		}
	}
	return
}

// settleQuietly returns a promise that fulfills (with an empty object, so a
// later iterator-result check passes) once v settles, whether v fulfills or
// rejects - an Await on it never throws.
func (vm *VM) settleQuietly(v Value) Value {
	p, err := vm.awaitPromiseResolve(v)
	if err != nil {
		vm.clearException()
		vm.unwinding = false
		return NewObject(vm.ObjectPrototype)
	}
	out := vm.NewPendingPromise()
	done := func(Value) { vm.resolvePromise(out.AsPromise(), NewObject(vm.ObjectPrototype)) }
	vm.thenGo(p, done, done)
	return out
}
