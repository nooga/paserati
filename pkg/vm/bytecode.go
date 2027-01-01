package vm

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"

	"github.com/nooga/paserati/pkg/source"
)

// OpCode defines the type for bytecode instructions.
type OpCode uint8

// Enum for Opcodes (Register Machine)
const (
	// Format: OpCode <DestReg> <Operand1> <Operand2> ...
	// Operands can be registers or immediate values (like constant indices)

	// OpNop MUST be 0 - used for self-modifying TDZ checks (rewrite to 0 = no-op)
	OpNop           OpCode = 0 // No operation - skip to next instruction
	OpLoadConst     OpCode = 1 // Rx ConstIdx: Load constant Constants[ConstIdx] into register Rx.
	OpLoadNull      OpCode = 2 // Rx: Load null value into register Rx.
	OpLoadUndefined OpCode = 3 // Rx: Load undefined value into register Rx.
	OpLoadTrue      OpCode = 4 // Rx: Load boolean true into register Rx.
	OpLoadFalse     OpCode = 5 // Rx: Load boolean false into register Rx.
	OpMove          OpCode = 6 // Rx Ry: Move value from register Ry into register Rx.

	// Arithmetic (Dest, Left, Right)
	OpAdd      OpCode = 7  // Rx Ry Rz: Rx = Ry + Rz
	OpSubtract OpCode = 8  // Rx Ry Rz: Rx = Ry - Rz
	OpMultiply OpCode = 9  // Rx Ry Rz: Rx = Ry * Rz
	OpDivide   OpCode = 10 // Rx Ry Rz: Rx = Ry / Rz

	// --- NEW: String Operations ---
	OpStringConcat OpCode = 49 // Rx Ry Rz: Rx = Ry + Rz (optimized string concatenation)

	// Unary
	OpNegate         OpCode = 11  // Rx Ry: Rx = -Ry
	OpNot            OpCode = 12  // Rx Ry: Rx = !Ry (logical not)
	OpTypeof         OpCode = 48  // Rx Ry: Rx = typeof Ry (returns string)
	OpToNumber       OpCode = 50  // Rx Ry: Rx = Number(Ry) (unary plus conversion)
	OpToNumeric      OpCode = 123 // Rx Ry: Rx = ToNumeric(Ry) (preserves BigInt, converts others to Number)
	OpLoadNumericOne OpCode = 124 // Rx Ry: If Ry is BigInt, Rx = 1n; else Rx = 1 (for ++/-- operators)

	// Comparison (Result Dest, Left, Right) -> Result is boolean
	OpEqual          OpCode = 13 // Rx Ry Rz: Rx = (Ry == Rz)
	OpNotEqual       OpCode = 14 // Rx Ry Rz: Rx = (Ry != Rz)
	OpStrictEqual    OpCode = 15 // Rx Ry Rz: Rx = (Ry === Rz)
	OpStrictNotEqual OpCode = 16 // Rx Ry Rz: Rx = (Ry !== Rz)
	OpGreater        OpCode = 17 // Rx Ry Rz: Rx = (Ry > Rz)
	OpLess           OpCode = 18 // Rx Ry Rz: Rx = (Ry < Rz)
	OpLessEqual      OpCode = 19 // Rx Ry Rz: Rx = (Ry <= Rz)
	OpGreaterEqual   OpCode = 89 // Rx Ry Rz: Rx = (Ry >= Rz)
	OpDefineMethod   OpCode = 90 // ObjReg ValueReg NameIdx(16bit): Define non-enumerable method on object
	OpIn             OpCode = 59 // Rx Ry Rz: Rx = (Ry in Rz) - property existence check
	OpInstanceof     OpCode = 61 // Rx Ry Rz: Rx = (Ry instanceof Rz) - instance check

	// --- NEW: Remainder and Exponent Opcodes ---
	OpRemainder OpCode = 31 // Rx Ry Rz: Rx = Ry % Rz (Assuming next available number)
	OpExponent  OpCode = 32 // Rx Ry Rz: Rx = Ry ** Rz (Assuming next available number)

	// Function/Call related
	OpCall                     OpCode = 20  // Rx FuncReg ArgCount: Call function in FuncReg with ArgCount args, result in Rx
	OpReturn                   OpCode = 21  // Rx: Return value from register Rx.
	OpNew                      OpCode = 45  // Rx ConstructorReg ArgCount Flags: Create new instance, Flags bit0=inherit new.target
	OpSpreadNew                OpCode = 83  // Rx ConstructorReg SpreadArgReg Flags: Create new instance, Flags bit0=inherit new.target
	OpAsyncIteratorCloseFailed OpCode = 108 // ErrorReg KindReg ValueReg: awaiting a for-await iterator's return() threw; a pending throw wins over it
	OpTailCall                 OpCode = 109 // Rx FuncReg ArgCount: Tail call (frame reuse)
	OpTailCallMethod           OpCode = 110 // Rx FuncReg ThisReg ArgCount: Tail call method (frame reuse with this)

	// Closure related
	OpClosure         OpCode = 22 // Rx FuncConstIdx UpvalueCount [IsLocal1 Index1 IsLocal2 Index2 ...]: Create closure for function Const[FuncConstIdx] with UpvalueCount upvalues, store in Rx.
	OpLoadFree        OpCode = 23 // Rx UpvalueIndex: Load free variable (upvalue) at index UpvalueIndex into register Rx.
	OpSetUpvalue      OpCode = 24 // UpvalueIndex Ry: Store value from register Ry into upvalue at index UpvalueIndex.
	OpReturnUndefined OpCode = 25 // No operands: Return undefined value from current function.

	// Control Flow
	OpJumpIfFalse OpCode = 26 // Rx Offset(32bit): Jump by Offset if Rx is falsey.
	OpJump        OpCode = 27 // Offset(32bit): Unconditionally jump by Offset.

	// Array Operations (NEW)
	OpMakeArray OpCode = 28 // DestReg StartReg Count: Create array in DestReg from Count values starting at StartReg.
	OpGetIndex  OpCode = 29 // DestReg ArrayReg IndexReg: DestReg = ArrayReg[IndexReg]
	OpSetIndex  OpCode = 30 // ArrayReg IndexReg ValueReg: ArrayReg[IndexReg] = ValueReg

	OpGetLength OpCode = 140 // DestReg SrcReg: DestReg = length(SrcReg)

	// Add comparison operators as needed
	// OpLessEqual // Rx Ry Rz: Rx = (Ry <= Rz)

	// --- NEW: Bitwise & Shift ---
	OpBitwiseNot         OpCode = 33 // Rx Ry: Rx = ~Ry
	OpBitwiseAnd         OpCode = 34 // Rx Ry Rz: Rx = Ry & Rz
	OpBitwiseOr          OpCode = 35 // Rx Ry Rz: Rx = Ry | Rz
	OpBitwiseXor         OpCode = 36 // Rx Ry Rz: Rx = Ry ^ Rz
	OpShiftLeft          OpCode = 37 // Rx Ry Rz: Rx = Ry << Rz
	OpShiftRight         OpCode = 38 // Rx Ry Rz: Rx = Ry >> Rz (Arithmetic Shift)
	OpUnsignedShiftRight OpCode = 39 // Rx Ry Rz: Rx = Ry >>> Rz (Logical Shift)
	// --- END NEW ---

	// --- NEW: Object Operations ---
	OpMakeEmptyObject  OpCode = 40 // Rx: Creates an empty object in Rx
	OpGetProp          OpCode = 41 // Rx Ry NameIdx(16bit): Rx = Ry[NameIdx]
	OpSetProp          OpCode = 42 // Rx Ry NameIdx(16bit): Rx[NameIdx] = Ry (Object in Rx, Value in Ry)
	OpDeleteProp       OpCode = 62 // Rx Ry NameIdx(16bit): Rx = delete Ry[NameIdx] (returns boolean)
	OpDeleteIndex      OpCode = 79 // Rx Ry Rz: Rx = delete Ry[Rz] (returns boolean)
	OpDeleteGlobal     OpCode = 86 // Rx HeapIdx(16bit): Rx = delete global[HeapIdx] (returns boolean)
	OpToPropertyKey    OpCode = 87 // Rx Ry: Rx = ToPropertyKey(Ry) - converts value to property key (string), calling toString() if needed
	OpTypeofIdentifier OpCode = 88 // Rx NameIdx(16bit): Rx = typeof identifier - returns "undefined" if identifier doesn't exist (no ReferenceError)

	// --- Private Field Operations (ECMAScript # fields) ---
	OpGetPrivateField    OpCode = 91  // Rx Ry NameIdx(16bit): Rx = Ry.#field (private field access)
	OpSetPrivateField    OpCode = 92  // Rx Ry NameIdx(16bit): Rx.#field = Ry (private field assignment)
	OpSetPrivateMethod   OpCode = 98  // Rx Ry NameIdx(16bit): Rx.#method = Ry (private method - not writable)
	OpHasPrivateField    OpCode = 99  // Rx Ry NameIdx(16bit): Rx = #field in Ry (check private field presence)
	OpSetPrivateAccessor OpCode = 106 // Rx GetterReg SetterReg NameIdx(16bit): Set up private getter/setter on Rx
	OpCallPrivateSetter  OpCode = 161 // Rx Ry NameIdx(16bit): Rx.#setter = Ry (calls setter, throws if not exist)

	// --- Type Guards for Runtime Validation ---
	OpTypeGuardIterable       OpCode = 93 // Rx: Throw TypeError if Rx is not iterable
	OpTypeGuardIteratorReturn OpCode = 94 // Rx: Throw TypeError if Rx (iterator.return() result) is not an object
	// --- END Type Guards ---

	// --- NEW: Method Calls and This Context ---
	OpCallMethod                     OpCode = 43  // Rx FuncReg ThisReg ArgCount: Call method in FuncReg with ThisReg as 'this', result in Rx
	OpLoadThis                       OpCode = 44  // Rx: Load 'this' value from current call context into register Rx
	OpLoadSuper                      OpCode = 111 // Rx: Load super base (homeObject.prototype) into register Rx (for super property access)
	OpGetSuper                       OpCode = 112 // Rx NameIdx(16bit): Rx = super.propertyName (super property access with static name)
	OpSetSuper                       OpCode = 113 // NameIdx(16bit) ValueReg: super.propertyName = ValueReg (super property assignment with static name)
	OpGetSuperComputed               OpCode = 114 // Rx KeyReg: Rx = super[KeyReg] (super property access with computed key)
	OpSetSuperComputed               OpCode = 115 // KeyReg ValueReg: super[KeyReg] = ValueReg (super property assignment with computed key)
	OpSetSuperComputedWithBase       OpCode = 137 // BaseReg KeyReg ValueReg: super[KeyReg] = ValueReg with explicit super base (for correct evaluation order)
	OpGetSuperConstructor            OpCode = 138 // Rx: Get the [[Prototype]] of the current function (for super() calls)
	OpLoadUninitialized              OpCode = 139 // Rx: Load TDZ uninitialized marker into register Rx (for let/const before initialization)
	OpCheckUninitialized             OpCode = 141 // Rx: Check if register Rx is uninitialized (TDZ), throw ReferenceError if so. Self-rewrites to OpNop on success.
	OpCloseUpvalue                   OpCode = 142 // Rx: Close any open upvalue pointing to register Rx (for per-iteration bindings in for loops)
	OpIteratorCleanupAbrupt          OpCode = 143 // IteratorReg KindReg ValueReg: Call iterator.return() with error suppression (for exception cleanup per ECMAScript IteratorClose with throw completion)
	OpAsyncIteratorCleanupAbrupt     OpCode = 220 // IteratorReg ResultReg FlagReg KindReg ValueReg: OpIteratorCleanupAbrupt for for-await; leaves return()'s result to await in ResultReg (FlagReg: whether to await)
	OpIteratorCleanupAbruptIfNotDone OpCode = 155 // IteratorReg DoneReg KindReg ValueReg: Only call iterator.return() if done is false (per spec: don't close if iteration itself threw)
	OpDefineMethodComputed           OpCode = 116 // ObjReg ValueReg KeyReg: Define non-enumerable method on object with computed key (sets [[HomeObject]])
	OpDefineMethodEnumerable         OpCode = 117 // ObjReg ValueReg NameIdx(16bit): Define enumerable method on object (for object literals, sets [[HomeObject]])
	OpDefineMethodComputedEnumerable OpCode = 122 // ObjReg ValueReg KeyReg: Define enumerable method on object with computed key (sets [[HomeObject]], for object literals)
	OpDefineDataProperty             OpCode = 125 // ObjReg ValueReg NameIdx(16bit): Define enumerable data property on object (uses DefineOwnProperty, for object literals)
	OpDefineComputedDataProperty     OpCode = 146 // ObjReg ValueReg KeyReg: Define enumerable data property on object with computed key (uses DefineOwnProperty, for object literals)

	// --- Direct Eval Support ---
	OpDirectEval OpCode = 126 // Rx CodeReg: Execute direct eval with code string in CodeReg, result in Rx (inherits caller's strict mode and scope)
	// --- END Direct Eval ---

	// --- Caller Scope Access (for direct eval) ---
	OpGetCallerLocal OpCode = 127 // Rx CallerRegIdx: Load value from caller's register into Rx
	OpSetCallerLocal OpCode = 128 // CallerRegIdx Rx: Store value from Rx into caller's register
	// Direct eval access to the calling closure's upvalues (ScopeDescriptor.UpvalueNames).
	OpGetCallerUpvalue OpCode = 183 // Rx UpvalIdx(16bit): Load the caller's upvalue into Rx (TDZ-checked)
	OpSetCallerUpvalue OpCode = 184 // UpvalIdx(16bit) Rx: Store Rx into the caller's upvalue (TDZ-checked)
	// --- END Caller Scope Access ---

	// --- With Statement Support ---
	OpPushWithObject  OpCode = 118 // ObjReg: Push object onto VM's with-object stack
	OpPopWithObject   OpCode = 119 // No operands: Pop object from VM's with-object stack
	OpGetWithProperty OpCode = 120 // Rx NameIdx(16bit): Try to get property from with-object stack, fallback to global lookup
	OpSetWithProperty OpCode = 121 // NameIdx(16bit) ValueReg: Try to set property on with-object stack, fallback to global assignment
	OpGetWithOrLocal  OpCode = 156 // Rx NameIdx(16bit) LocalReg: Try with-object, fallback to LocalReg (for shadowed locals)
	OpSetWithOrLocal  OpCode = 157 // NameIdx(16bit) ValueReg LocalReg: Set on with-object if exists, else set LocalReg
	// Reference binding capture (for correct assignment semantics - binding captured BEFORE RHS evaluation)
	OpResolveWithBinding OpCode = 158 // Rx NameIdx(16bit) LocalReg: Capture binding - Rx = the with object that has the name, or undefined
	OpSetWithByBinding   OpCode = 159 // NameIdx(16bit) ValueReg LocalReg BindingReg: Set using pre-resolved binding
	OpGetWithByBinding   OpCode = 162 // Rx NameIdx(16bit) LocalReg BindingReg: Get using pre-resolved binding
	OpDeleteWithProperty OpCode = 160 // Rx NameIdx(16bit) Fallback: Delete from with-object, Fallback=0:true, 1:false
	// --- END With Statement ---

	// --- RegExp Creation ---
	OpMakeRegExp OpCode = 163 // Rx PatternIdx(16bit) FlagsIdx(16bit): Create new RegExp from pattern and flags constants

	// --- Function Name Setting ---
	// Per ECMAScript DefineField step 7: set name of anonymous function assigned to field
	OpSetFunctionName OpCode = 164 // Rx NameIdx(16bit): If Rx is a function without a name, set its name to constants[NameIdx]

	// --- With Statement Call Support ---
	// Per ECMAScript 12.3.4.1: When calling a function resolved from a with environment,
	// the thisValue should be the with base object (refEnv.WithBaseObject())
	OpCallFromWithContext OpCode = 165 // Dest NameIdx(16bit) LocalReg FuncReg ArgCount: Call with proper 'this' based on with context

	OpSetThis       OpCode = 82 // Ry: Set 'this' value in current call context from register Ry
	OpLoadNewTarget OpCode = 81 // Rx: Load 'new.target' value from current call context into register Rx

	// --- Decorator Support ---
	OpMakeAddInitializer OpCode = 166 // Rx Ry: Create addInitializer function in Rx that pushes to array in Ry
	OpRunInitializers    OpCode = 167 // Rx ThisReg: Run all initializer functions in array Rx with 'this' = ThisReg
	// --- END Decorator Support ---
	// --- END NEW ---

	// --- Fused increment/decrement (++/--) for register lvalues ---
	// Dst ValReg: n = ToNumeric(ValReg); ValReg = n+1; Dst = n+1 (prefix new value)
	OpIncPre OpCode = 168
	// Dst ValReg: n = ToNumeric(ValReg); Dst = n; ValReg = n+1 (postfix old value)
	OpIncPost OpCode = 169
	// Dst ValReg: n = ToNumeric(ValReg); ValReg = n-1; Dst = n-1 (prefix new value)
	OpDecPre OpCode = 170
	// Dst ValReg: n = ToNumeric(ValReg); Dst = n; ValReg = n-1 (postfix old value)
	OpDecPost OpCode = 171

	// --- Iterator fast path (for-of over plain arrays) ---
	// Rx Ry: Rx = true if Ry is the built-in array-iterator next method (carries ArrayIterState)
	OpIterFastCheck OpCode = 172
	// Rx Ry Rz: step the built-in iterator behind next-method Rz: Rx = value, Ry = done. No call, no result object.
	OpFastIterNext OpCode = 173

	// --- Array-destructuring fast path (const [a,b] = arr, for-of element patterns) ---
	// Rx Ry: Rx = true if Ry is a plain array whose Symbol.iterator is still the
	// canonical array iterator - so destructuring can read elements by index
	// directly instead of building an iterator object and calling next() per element.
	OpArrayDestructFastCheck OpCode = 174
	// Rx Ry Idx(16bit): Rx = Ry.AsArray().Get(Idx), or undefined if out of range /
	// Ry is not an array. Bit-identical to what the built-in array iterator's Step
	// yields, so it stands in for one next() on the fast destructuring path.
	OpArrayRawGetInt OpCode = 175
	// Rx Ry NameIdx(16bit): Rx.#field = Ry (private field initialization / PrivateFieldAdd -
	// throws TypeError if the private field already exists on Rx; unlike OpSetPrivateField,
	// which requires the field to already exist)
	OpDefinePrivateField OpCode = 176
	// SpillIdx: Close any open upvalue pointing at spillSlots[SpillIdx] (8-bit
	// index). Spill-slot counterpart to OpCloseUpvalue, needed for per-iteration
	// bindings that live in a spill slot instead of a register - e.g. a class
	// declared inside a loop body, whose name binding is always spill-based (#128).
	OpCloseUpvalueSpill OpCode = 177
	// SpillIdxHi SpillIdxLo: Like OpCloseUpvalueSpill but with a 16-bit spill index.
	OpCloseUpvalueSpill16 OpCode = 178

	// --- NEW: Global Variable Operations ---
	OpGetGlobal     OpCode = 46  // Rx GlobalIdx(16bit): Rx = Globals[GlobalIdx] (direct indexed access)
	OpSetGlobal     OpCode = 47  // GlobalIdx(16bit) Ry: Globals[GlobalIdx] = Ry (direct indexed access)
	OpSetGlobalInit OpCode = 145 // GlobalIdx(16bit) Ry: Globals[GlobalIdx] = Ry (init at declaration, bypasses TDZ check)
	// --- END NEW ---

	// --- NEW: Efficient Nullish Checks ---
	OpIsNull      OpCode = 51 // Rx Ry: Rx = (Ry === null) - efficient null check
	OpIsUndefined OpCode = 52 // Rx Ry: Rx = (Ry === undefined) - efficient undefined check
	OpIsNullish   OpCode = 53 // Rx Ry: Rx = (Ry === null || Ry === undefined) - efficient nullish check

	// Jump variants for control flow optimization
	OpJumpIfNull      OpCode = 54 // Ry Offset(32bit): Jump if Ry === null
	OpJumpIfUndefined OpCode = 55 // Ry Offset(32bit): Jump if Ry === undefined
	OpJumpIfNullish   OpCode = 56 // Ry Offset(32bit): Jump if Ry is null or undefined

	// --- NEW: Spread Call Support ---
	OpSpreadCall       OpCode = 57 // Rx FuncReg SpreadArgReg: Call function with spread array as arguments, result in Rx
	OpSpreadCallMethod OpCode = 58 // Rx FuncReg ThisReg SpreadArgReg: Call method with spread array as arguments, result in Rx
	// --- END NEW ---

	// --- NEW: Object Enumeration Support ---
	OpGetOwnKeys OpCode = 60 // Rx Ry Rz: Get own enumerable property names of object in Ry, store array in Rx; Rz = whether a Proxy lies on its prototype chain (for-in)
	// OpForInHasKey Rx Ry Rz: Rx = key Ry is still an own property somewhere along Rz's
	// prototype chain ([[GetOwnProperty]] at each link, so Proxy traps are used). for-in
	// emits it instead of OpIn when OpGetOwnKeys reported a Proxy on the chain.
	OpForInHasKey OpCode = 221

	// OpGetWithPropertyOrUndefined is OpGetWithProperty for the operand of
	// typeof: undefined if the name is unresolvable.
	OpGetWithPropertyOrUndefined OpCode = 222

	// OpDeclareLexical makes a global slot a new binding of the declarative
	// record: not a property of the global object. Its value is undefined.
	OpDeclareLexical OpCode = 223 // GlobalIdx(16bit)

	// OpDeclareConst is OpDeclareLexical for a const, which only its own
	// declaration (OpSetGlobalInit) can set.
	OpDeclareConst OpCode = 224 // GlobalIdx(16bit)

	// OpHasGlobal is HasBinding of the global environment, for a name that
	// strict code is about to assign to.
	OpHasGlobal OpCode = 225 // Rx GlobalIdx(16bit): Rx = the global exists
	// --- END NEW ---

	// --- NEW: Array Slice Support for Rest Elements ---
	OpArraySlice OpCode = 63 // Rx Ry Rz: Rx = Ry.slice(Rz) - slice array from start index
	// --- END NEW ---

	// --- NEW: Array Spread Support ---
	OpArraySpread OpCode = 68 // Rx Ry: Append all elements from array in Ry to array in Rx
	// --- END NEW ---

	// --- NEW: Object Spread Support ---
	OpObjectSpread OpCode = 69 // Rx Ry: Copy all enumerable properties from object in Ry to object in Rx
	// --- END NEW ---

	// --- NEW: Object Copy Support for Rest Properties ---
	OpCopyObjectExcluding OpCode = 64 // Rx Ry Rz: Rx = copy Ry excluding properties in array Rz
	// --- END NEW ---

	// --- Exception Handling ---
	OpThrow OpCode = 65 // Rx: Throw exception in register Rx
	// --- END Exception Handling ---

	// --- Finally blocks (see finally.go) ---
	OpReturnFinally OpCode = 66  // Rx: return Rx through the finally blocks around it
	OpHandlePending OpCode = 67  // KindReg ValueReg: go on with a completion at the end of a finally block
	OpEnterFinally  OpCode = 107 // KindReg ValueReg Offset(32bit): run the finally block at Offset, then go on here
	// --- END Phase 4a ---

	// --- Module System ---
	OpEvalModule      OpCode = 70 // ModulePathIdx: Execute module idempotently, switch execution context
	OpGetModuleExport OpCode = 71 // Rx ModulePathIdx ExportNameIdx: Rx = module[exportName]
	OpCreateNamespace OpCode = 72 // Rx ModulePathIdx: Create namespace object from module exports, store in Rx

	// --- Arguments Object ---
	OpGetArguments OpCode = 73 // Rx: Create arguments object from current function arguments, store in Rx

	// --- Generator Support ---
	OpCreateGenerator OpCode = 74  // Rx FuncReg: Create generator object from function in FuncReg, store in Rx
	OpYield           OpCode = 75  // Rx, Ry: Suspend generator execution, yield value in Rx, store sent value in Ry
	OpResumeGenerator OpCode = 76  // Internal: Resume generator execution (used by .next() calls)
	OpYieldDelegated  OpCode = 100 // ResultReg, OutputReg, IteratorReg: Suspend generator for yield*, yield result as-is, store sent value in OutputReg, save iterator in IteratorReg for .return()/.throw() forwarding
	OpInitYield       OpCode = 101 // No operands: Mark end of generator initialization prologue (executed during construction)

	// --- Async/Await Support ---
	OpAwait OpCode = 95 // Rx, PromiseReg: Await promise in PromiseReg, store result in Rx when resolved

	// --- Module Support ---
	OpLoadImportMeta OpCode = 96 // Rx: Load 'import.meta' object from current module context into register Rx
	OpDynamicImport  OpCode = 97 // Rx SpecifierReg OptionsReg Flags: import() the module named in SpecifierReg (phase and whether OptionsReg holds options in Flags), store the promise in Rx

	// --- Large Literal Support ---
	OpAllocArray OpCode = 77 // Rx Len(16bit): Preallocate array of length Len into Rx, filled with undefined
	OpArrayCopy  OpCode = 78 // Rx DestOffset(16bit) StartReg Count: Copy Count registers starting at StartReg into Rx at DestOffset

	// --- Spread-Literal Element Append ---
	// OpArrayAppendRaw appends the raw value in Ry to the end of the array in
	// Rx (growing .length by 1), the same plain slice-append ArrayObject.Append
	// already does in Go - unlike OpArraySpread, it never reads Ry through the
	// iterator protocol first, so a Hole value (an array-literal elision - see
	// compileArrayLiteralElement, paserati#300) survives the append unchanged
	// instead of being resolved to Undefined. compileArrayLiteralWithSpread
	// uses this for every regular (non-spread) element in a literal that also
	// has a spread element, since the destination array's length at that
	// point is only known at runtime (a prior spread may have contributed a
	// variable number of items), ruling out OpArrayCopy's compile-time offset.
	OpArrayAppendRaw OpCode = 179 // Rx Ry: Rx.elements = append(Rx.elements, Ry); Rx.length++

	// --- Async iteration ---
	// OpAsyncFromSyncIterator wraps the sync iterator in Ry as
	// CreateAsyncFromSyncIterator does (reading its next method), for
	// for-await and yield* over an iterable with no Symbol.asyncIterator.
	OpAsyncFromSyncIterator OpCode = 180 // Rx Ry: Rx = CreateAsyncFromSyncIterator(Ry)
	// OpAsyncYieldStar suspends an async generator for yield*: the async
	// generator driver runs the delegation over the iterator in IterReg
	// (next method in NextReg) and resumes the body with the result, or with
	// a throw/return completion, storing a normal result in OutputReg.
	OpAsyncYieldStar          OpCode = 181 // OutputReg IterReg NextReg
	OpCreateDeferredNamespace OpCode = 182 // Rx ModulePathIdx: the module's deferred (import defer) namespace, store in Rx
	// OpTruncateWith drops the current frame's with objects beyond the first
	// N, for control leaving `with` bodies by break/continue or exception.
	OpTruncateWith OpCode = 185 // N
	// OpDeclareGlobal creates an eval-declared global var or function binding
	// (flags: DeclareGlobal*), leaving an existing var binding untouched and
	// reflecting it on the global object; Ry is the function's value.
	OpDeclareGlobal OpCode = 186 // GlobalIdx(16bit) NameIdx(16bit) Flags Ry
	// OpPushPrivateEnv / OpPopPrivateEnv bracket one evaluation of a class
	// declaring private names (see private_env.go).
	OpPushPrivateEnv OpCode = 187 // BrandID(16bit)
	OpPopPrivateEnv  OpCode = 188 // No operands

	// --- Accessor Property Support ---
	OpDefineAccessor        OpCode = 80 // ObjReg GetterReg SetterReg NameIdx(16bit): Define accessor property on object
	OpDefineAccessorDynamic OpCode = 84 // ObjReg GetterReg SetterReg NameReg: Define accessor property with dynamic name

	// --- Prototype Support ---
	OpSetPrototype    OpCode = 85  // ObjReg ProtoReg: Set object's prototype to ProtoReg value (for __proto__ in object literals)
	OpSetClosureProto OpCode = 129 // ClosureReg ProtoReg: Set closure's internal [[Prototype]] (for class inheritance, C.__proto__ = B)

	// --- Register Spilling Support ---
	// When a function has more local variables than available registers (255 limit),
	// some variables are "spilled" to a spillSlots array. These opcodes load/store spilled values.
	OpLoadSpill  OpCode = 130 // Rx SpillIdx: Load from spillSlots[SpillIdx] into register Rx (8-bit index)
	OpStoreSpill OpCode = 131 // SpillIdx Rx: Store register Rx into spillSlots[SpillIdx] (8-bit index)

	// 16-bit spill slot opcodes for functions with more than 255 spilled variables
	OpLoadSpill16  OpCode = 132 // Rx SpillIdxHi SpillIdxLo: Load from spillSlots[SpillIdx] into register Rx (16-bit index)
	OpStoreSpill16 OpCode = 133 // SpillIdxHi SpillIdxLo Rx: Store register Rx into spillSlots[SpillIdx] (16-bit index)

	// 16-bit upvalue count for closures with more than 255 captured variables
	OpClosure16 OpCode = 134 // Rx FuncConstIdx UpvalueCountHi UpvalueCountLo [CaptureType Index...]: Like OpClosure but with 16-bit upvalue count

	// 16-bit upvalue index for functions with more than 255 captured variables
	OpLoadFree16   OpCode = 135 // Rx UpvalueIdxHi UpvalueIdxLo: Load free variable (upvalue) at 16-bit index into register Rx
	OpSetUpvalue16 OpCode = 136 // UpvalueIdxHi UpvalueIdxLo Ry: Store value from register Ry into upvalue at 16-bit index

	// --- Class Validation ---
	OpValidateSuperclass OpCode = 144 // Rx: Validate that Rx is a valid superclass (callable constructor or null), throws TypeError if not
)

// String returns a human-readable name for the OpCode.
func (op OpCode) String() string {
	switch op {
	case OpNop:
		return "OpNop"
	case OpLoadConst:
		return "OpLoadConst"
	case OpLoadNull:
		return "OpLoadNull"
	case OpLoadUndefined:
		return "OpLoadUndefined"
	case OpLoadTrue:
		return "OpLoadTrue"
	case OpLoadFalse:
		return "OpLoadFalse"
	case OpMove:
		return "OpMove"
	case OpAdd:
		return "OpAdd"
	case OpSubtract:
		return "OpSubtract"
	case OpMultiply:
		return "OpMultiply"
	case OpDivide:
		return "OpDivide"
	case OpStringConcat:
		return "OpStringConcat"
	case OpNegate:
		return "OpNegate"
	case OpNot:
		return "OpNot"
	case OpTypeof:
		return "OpTypeof"
	case OpToNumber:
		return "OpToNumber"
	case OpToNumeric:
		return "OpToNumeric"
	case OpLoadNumericOne:
		return "OpLoadNumericOne"
	case OpIncPre:
		return "OpIncPre"
	case OpIncPost:
		return "OpIncPost"
	case OpDecPre:
		return "OpDecPre"
	case OpDecPost:
		return "OpDecPost"
	case OpIterFastCheck:
		return "OpIterFastCheck"
	case OpFastIterNext:
		return "OpFastIterNext"
	case OpArrayDestructFastCheck:
		return "OpArrayDestructFastCheck"
	case OpArrayRawGetInt:
		return "OpArrayRawGetInt"
	case OpEqual:
		return "OpEqual"
	case OpNotEqual:
		return "OpNotEqual"
	case OpStrictEqual:
		return "OpStrictEqual"
	case OpStrictNotEqual:
		return "OpStrictNotEqual"
	case OpGreater:
		return "OpGreater"
	case OpLess:
		return "OpLess"
	case OpCall:
		return "OpCall"
	case OpTailCall:
		return "OpTailCall"
	case OpTailCallMethod:
		return "OpTailCallMethod"
	case OpReturn:
		return "OpReturn"
	case OpClosure:
		return "OpClosure"
	case OpClosure16:
		return "OpClosure16"
	case OpLoadFree:
		return "OpLoadFree"
	case OpSetUpvalue:
		return "OpSetUpvalue"
	case OpLoadFree16:
		return "OpLoadFree16"
	case OpSetUpvalue16:
		return "OpSetUpvalue16"
	case OpReturnUndefined:
		return "OpReturnUndefined"
	case OpJumpIfFalse:
		return "OpJumpIfFalse"
	case OpJump:
		return "OpJump"
	case OpLessEqual:
		return "OpLessEqual"
	case OpGreaterEqual:
		return "OpGreaterEqual"
	case OpDefineMethod:
		return "OpDefineMethod"
	case OpIn:
		return "OpIn"
	case OpRemainder:
		return "OpRemainder"
	case OpExponent:
		return "OpExponent"
	case OpMakeArray:
		return "OpMakeArray"
	case OpGetIndex:
		return "OpGetIndex"
	case OpSetIndex:
		return "OpSetIndex"
	case OpGetLength:
		return "OpGetLength"
	case OpBitwiseNot:
		return "OpBitwiseNot"
	case OpBitwiseAnd:
		return "OpBitwiseAnd"
	case OpBitwiseOr:
		return "OpBitwiseOr"
	case OpBitwiseXor:
		return "OpBitwiseXor"
	case OpShiftLeft:
		return "OpShiftLeft"
	case OpShiftRight:
		return "OpShiftRight"
	case OpUnsignedShiftRight:
		return "OpUnsignedShiftRight"

	// --- NEW Object Op Cases ---
	case OpMakeEmptyObject:
		return "OpMakeEmptyObject"
	case OpGetProp:
		return "OpGetProp"
	case OpSetProp:
		return "OpSetProp"
	case OpDeleteProp:
		return "OpDeleteProp"
	case OpDeleteIndex:
		return "OpDeleteIndex"
	case OpDeleteGlobal:
		return "OpDeleteGlobal"
	case OpToPropertyKey:
		return "OpToPropertyKey"
	case OpTypeofIdentifier:
		return "OpTypeofIdentifier"
	case OpGetPrivateField:
		return "OpGetPrivateField"
	case OpSetPrivateField:
		return "OpSetPrivateField"
	case OpDefinePrivateField:
		return "OpDefinePrivateField"
	case OpSetPrivateMethod:
		return "OpSetPrivateMethod"
	case OpHasPrivateField:
		return "OpHasPrivateField"
	case OpSetPrivateAccessor:
		return "OpSetPrivateAccessor"
	case OpCallPrivateSetter:
		return "OpCallPrivateSetter"
	case OpCallMethod:
		return "OpCallMethod"
	case OpLoadThis:
		return "OpLoadThis"
	case OpSetThis:
		return "OpSetThis"
	case OpLoadNewTarget:
		return "OpLoadNewTarget"
	case OpLoadSuper:
		return "OpLoadSuper"
	case OpGetSuper:
		return "OpGetSuper"
	case OpSetSuper:
		return "OpSetSuper"
	case OpGetSuperComputed:
		return "OpGetSuperComputed"
	case OpSetSuperComputed:
		return "OpSetSuperComputed"
	case OpSetSuperComputedWithBase:
		return "OpSetSuperComputedWithBase"
	case OpGetSuperConstructor:
		return "OpGetSuperConstructor"
	case OpLoadUninitialized:
		return "OpLoadUninitialized"
	case OpCheckUninitialized:
		return "OpCheckUninitialized"
	case OpCloseUpvalue:
		return "OpCloseUpvalue"
	case OpCloseUpvalueSpill:
		return "OpCloseUpvalueSpill"
	case OpCloseUpvalueSpill16:
		return "OpCloseUpvalueSpill16"
	case OpIteratorCleanupAbrupt:
		return "OpIteratorCleanupAbrupt"
	case OpAsyncIteratorCleanupAbrupt:
		return "OpAsyncIteratorCleanupAbrupt"
	case OpAsyncIteratorCloseFailed:
		return "OpAsyncIteratorCloseFailed"
	case OpIteratorCleanupAbruptIfNotDone:
		return "OpIteratorCleanupAbruptIfNotDone"
	case OpValidateSuperclass:
		return "OpValidateSuperclass"
	case OpDefineMethodComputed:
		return "OpDefineMethodComputed"
	case OpDefineMethodEnumerable:
		return "OpDefineMethodEnumerable"
	case OpDefineMethodComputedEnumerable:
		return "OpDefineMethodComputedEnumerable"
	case OpDefineDataProperty:
		return "OpDefineDataProperty"
	case OpDefineComputedDataProperty:
		return "OpDefineComputedDataProperty"
	case OpPushWithObject:
		return "OpPushWithObject"
	case OpPopWithObject:
		return "OpPopWithObject"
	case OpGetWithProperty:
		return "OpGetWithProperty"
	case OpGetWithPropertyOrUndefined:
		return "OpGetWithPropertyOrUndefined"
	case OpSetWithProperty:
		return "OpSetWithProperty"
	case OpGetWithOrLocal:
		return "OpGetWithOrLocal"
	case OpSetWithOrLocal:
		return "OpSetWithOrLocal"
	case OpResolveWithBinding:
		return "OpResolveWithBinding"
	case OpSetWithByBinding:
		return "OpSetWithByBinding"
	case OpGetWithByBinding:
		return "OpGetWithByBinding"
	case OpDeleteWithProperty:
		return "OpDeleteWithProperty"
	case OpMakeRegExp:
		return "OpMakeRegExp"
	case OpSetFunctionName:
		return "OpSetFunctionName"
	case OpCallFromWithContext:
		return "OpCallFromWithContext"
	case OpMakeAddInitializer:
		return "OpMakeAddInitializer"
	case OpRunInitializers:
		return "OpRunInitializers"
	case OpNew:
		return "OpNew"
	case OpSpreadNew:
		return "OpSpreadNew"
	// --- END NEW ---

	// --- NEW: Global Variable Op Cases ---
	case OpGetGlobal:
		return "OpGetGlobal"
	case OpSetGlobal:
		return "OpSetGlobal"
	case OpSetGlobalInit:
		return "OpSetGlobalInit"
	// --- END NEW ---

	// --- NEW: Nullish Check Op Cases ---
	case OpIsNull:
		return "OpIsNull"
	case OpIsUndefined:
		return "OpIsUndefined"
	case OpIsNullish:
		return "OpIsNullish"
	case OpJumpIfNull:
		return "OpJumpIfNull"
	case OpJumpIfUndefined:
		return "OpJumpIfUndefined"
	case OpJumpIfNullish:
		return "OpJumpIfNullish"
	case OpSpreadCall:
		return "OpSpreadCall"
	case OpSpreadCallMethod:
		return "OpSpreadCallMethod"
	case OpGetOwnKeys:
		return "OpGetOwnKeys"
	case OpForInHasKey:
		return "OpForInHasKey"
	case OpArraySlice:
		return "OpArraySlice"
	case OpArraySpread:
		return "OpArraySpread"
	case OpObjectSpread:
		return "OpObjectSpread"
	case OpCopyObjectExcluding:
		return "OpCopyObjectExcluding"
	// --- END NEW ---

	// --- Exception Handling ---
	case OpThrow:
		return "OpThrow"
	// --- END Exception Handling ---

	// --- Phase 4a: Return in Finally ---
	case OpReturnFinally:
		return "OpReturnFinally"
	// --- END Phase 4a ---

	// --- Phase 4a: Handle Pending Actions ---
	case OpHandlePending:
		return "OpHandlePending"
	case OpEnterFinally:
		return "OpEnterFinally"
	// --- END Phase 4a ---

	// --- Module System ---
	case OpEvalModule:
		return "OpEvalModule"
	case OpGetModuleExport:
		return "OpGetModuleExport"
	case OpCreateNamespace:
		return "OpCreateNamespace"
	case OpCreateDeferredNamespace:
		return "OpCreateDeferredNamespace"
	case OpTruncateWith:
		return "OpTruncateWith"
	case OpDeclareGlobal:
		return "OpDeclareGlobal"
	case OpDeclareLexical:
		return "OpDeclareLexical"
	case OpDeclareConst:
		return "OpDeclareConst"
	case OpHasGlobal:
		return "OpHasGlobal"
	case OpPushPrivateEnv:
		return "OpPushPrivateEnv"
	case OpPopPrivateEnv:
		return "OpPopPrivateEnv"

	// --- Arguments Object ---
	case OpGetArguments:
		return "OpGetArguments"

	// --- Generator Support ---
	case OpCreateGenerator:
		return "OpCreateGenerator"
	case OpYield:
		return "OpYield"
	case OpResumeGenerator:
		return "OpResumeGenerator"
	case OpYieldDelegated:
		return "OpYieldDelegated"
	case OpInitYield:
		return "OpInitYield"

	// --- Async/Await Support ---
	case OpAwait:
		return "OpAwait"

	// --- Module Support ---
	case OpLoadImportMeta:
		return "OpLoadImportMeta"
	case OpDynamicImport:
		return "OpDynamicImport"

	// --- Large Literal Support ---
	case OpAllocArray:
		return "OpAllocArray"
	case OpArrayCopy:
		return "OpArrayCopy"
	case OpArrayAppendRaw:
		return "OpArrayAppendRaw"
	case OpAsyncFromSyncIterator:
		return "OpAsyncFromSyncIterator"
	case OpAsyncYieldStar:
		return "OpAsyncYieldStar"
	case OpDefineAccessor:
		return "OpDefineAccessor"
	case OpDefineAccessorDynamic:
		return "OpDefineAccessorDynamic"
	case OpSetPrototype:
		return "OpSetPrototype"
	case OpSetClosureProto:
		return "OpSetClosureProto"

	// Spill support
	case OpLoadSpill:
		return "OpLoadSpill"
	case OpStoreSpill:
		return "OpStoreSpill"
	case OpLoadSpill16:
		return "OpLoadSpill16"
	case OpStoreSpill16:
		return "OpStoreSpill16"

	// Type guards
	case OpTypeGuardIterable:
		return "OpTypeGuardIterable"
	case OpTypeGuardIteratorReturn:
		return "OpTypeGuardIteratorReturn"

	// Direct eval
	case OpDirectEval:
		return "OpDirectEval"

	// Caller scope access (for direct eval)
	case OpGetCallerLocal:
		return "OpGetCallerLocal"
	case OpSetCallerLocal:
		return "OpSetCallerLocal"
	case OpGetCallerUpvalue:
		return "OpGetCallerUpvalue"
	case OpSetCallerUpvalue:
		return "OpSetCallerUpvalue"

	default:
		return fmt.Sprintf("UnknownOpcode(%d)", op)
	}
}

// ExceptionHandler represents an entry in the exception table
type ExceptionHandler struct {
	TryStart          int  // PC where try block starts (inclusive)
	TryEnd            int  // PC where try block ends (exclusive)
	HandlerPC         int  // Where to jump when exception caught
	CatchReg          int  // Register for the exception; for the other kinds of handler, the value of the completion (see finally.go)
	IsCatch           bool // true for catch, false for finally
	IsFinally         bool // true for finally blocks (Phase 3)
	IsIteratorCleanup bool // true for the handlers that close an iterator on a throw or a return
	FinallyReg        int  // Register for the kind of the completion (-1 for catch)
}

// PrivateMemberKindVM is the VM's representation of private member kinds.
// This mirrors the compiler's PrivateMemberKind for use in eval compilation.
type PrivateMemberKindVM int

const (
	PrivateMemberFieldVM    PrivateMemberKindVM = iota // Regular data field
	PrivateMemberMethodVM                              // Private method
	PrivateMemberGetterVM                              // Private getter
	PrivateMemberSetterVM                              // Private setter
	PrivateMemberAccessorVM                            // Private getter+setter
)

// PrivateBrandInfoVM stores brand info for passing to eval compilation.
// This is the VM's representation of the compiler's PrivateBrandInfo.
type PrivateBrandInfoVM struct {
	BrandID        int
	DeclaredFields map[string]bool
	MemberKinds    map[string]PrivateMemberKindVM
}

// ScopeDescriptor stores name-to-register mappings for functions that contain direct eval.
// This allows direct eval to resolve variable names to caller's registers at runtime.
// Only populated for functions marked as containing direct eval - nil otherwise for efficiency.
type ScopeDescriptor struct {
	// LocalNames maps register index to variable name.
	// LocalNames[i] is the name of the variable in register i, or "" if not a named local.
	LocalNames []string

	// UpvalueNames maps the calling closure's upvalue index to the name it
	// captures. A function containing direct eval captures every binding
	// visible to it, so eval code can reach outer-function variables too.
	UpvalueNames []string

	// EvalEnvNames lists, innermost first, the names (among LocalNames and
	// UpvalueNames) of the eval env objects visible at the eval: hidden
	// bindings that hold the vars sloppy direct evals create in their
	// callers' variable environments.
	EvalEnvNames []string

	// HasArgumentsBinding indicates that the caller is in a function (or an
	// arrow in one) and so has an implicit arguments object.
	HasArgumentsBinding bool

	// InDefaultParameterScope indicates if direct eval is called from a default parameter expression.
	// In this context, var declarations in eval would hoist to the function's varEnv, which
	// already contains the function's implicit 'arguments' binding, causing a conflict.
	InDefaultParameterScope bool

	// ParamScopeHasArguments: the function's parameter scope binds
	// 'arguments' (implicit arguments object, or a parameter so named).
	ParamScopeHasArguments bool

	// HasLexicalArguments: the function declares a let/const 'arguments'.
	HasLexicalArguments bool

	// ParameterNames are the calling function's parameter names, recorded
	// when it has a direct eval in a parameter initializer: there the
	// parameters live in an environment between the eval and the var
	// environment its vars land in, so `var <parameter>` is a SyntaxError
	// (EvalDeclarationInstantiation step 3).
	ParameterNames []string

	// ImmutableNames maps the immutable bindings visible at the eval (a named
	// function expression's own name, a class's inner name) to whether an
	// assignment to them throws even in sloppy code (true for class names;
	// a sloppy assignment to a function expression's name is ignored).
	ImmutableNames map[string]bool

	// LexicalBindings contains names of let/const bindings in the caller's scope chain
	// between the eval and the variable environment. Used to reject var declarations
	// that would conflict with these lexical bindings (per 19.2.1.3 step 5.d).
	LexicalBindings []string

	// HasSuperBinding indicates if the caller context has a [[HomeObject]] binding,
	// meaning super property access is valid. This is true when eval is called from
	// within a method (class method or object method with concise syntax).
	HasSuperBinding bool

	// NewTargetAvailable indicates the caller is function code (or an arrow
	// nested in function code), so eval code may reference new.target.
	NewTargetAvailable bool

	// InClassFieldInitializer indicates if direct eval is called from a class field initializer.
	// Per ECMAScript, accessing 'arguments' in eval inside a class field initializer is a SyntaxError
	// ("Additional Early Error Rules for Eval Inside Initializer" - ContainsArguments rule).
	InClassFieldInitializer bool

	// PrivateBrandStack contains the private brand context from enclosing classes.
	// This allows direct eval to access private fields from the enclosing class.
	PrivateBrandStack []PrivateBrandInfoVM

	// CurrentPrivateBrand is the brand ID of the innermost class containing the eval.
	CurrentPrivateBrand int

	// CurrentPrivateBrandInfo is the brand info for the current class.
	CurrentPrivateBrandInfo *PrivateBrandInfoVM
}

// ColumnEntry records the source column in effect starting at Offset, in a
// Chunk's sparse Columns table. See Chunk.Columns.
type ColumnEntry struct {
	Offset int // Byte offset into Chunk.Code where this column starts applying
	Column int // 1-based column number (rune index within the line)
}

// Chunk represents a sequence of bytecode instructions and associated data.
type Chunk struct {
	Code      []byte  // The bytecode instructions (OpCodes and operands)
	Constants []Value // Constant pool (Now uses Value from vm package)
	// lineRuns records the source line of each byte of Code as runs of equal
	// lines (a run starts at the offset where the line changes): a byte of code
	// costs a fraction of a byte here rather than a whole int, which is most of
	// a compiled module's size otherwise. Read it through GetLine.
	lineRuns  []lineRun
	lineBytes int // bytes of Code with a recorded line
	// Columns is a sparse, offset-ordered side table of column numbers, unlike
	// Lines: recording one entry per source line the compiler crosses while
	// emitting this chunk (see Compiler.markPosition) rather than one per byte
	// of Code. GetColumn recovers the column in effect at a given offset by
	// finding the latest entry at or before it - approximate (the start of
	// whatever line was most recently entered, not necessarily the exact
	// token at that offset) but enough to point a runtime error's caret at
	// more than column 1 (#153). Empty for chunks compiled before this table
	// existed and for hand-assembled chunks; GetColumn degrades to 0 (caller
	// falls back to column 1) in that case.
	Columns []ColumnEntry
	// Source is the file this chunk was compiled from, so a runtime error can
	// name and quote the right file. Without it every VM-raised error's
	// Position.Source stayed nil and errors.DisplayErrors fell back to whatever
	// source the embedder passed - the entry script - printing a line of the
	// wrong file underneath an otherwise-correct line number (#148). Nil for
	// hand-assembled chunks and any compile path that has no source file.
	Source *source.SourceFile
	// ModulePath is the module this chunk was compiled as part of (the loader's
	// resolved path, or the driver's entry-module name), inherited by nested
	// function chunks. Dynamic import() and import.meta inside a function body
	// resolve against it, because the function may run long after its module
	// finished, called from code in another module: the VM's "current module"
	// is then the caller's, not the one containing the code (#183 follow-up).
	// Empty for script (non-module) compiles.
	ModulePath string
	// ModuleRequests are the modules a module's top-level code depends on, by
	// canonical path and in source order ([[RequestedModules]]). They are all
	// evaluated before the code runs; see module_evaluation.go.
	ModuleRequests []string
	// HasAwait: this code itself (not a function inside it) awaits. For a
	// module's top-level code that is [[HasTLA]].
	HasAwait       bool
	ExceptionTable []ExceptionHandler // Exception handlers for try/catch blocks
	// CallSiteNames names the callee of call instructions for error messages
	// ("o.run is not a function"), keyed by the offset just past the
	// instruction. Read-only once compiled; nil when nothing was recorded.
	CallSiteNames map[int]string
	// BuiltinGlobalNames and GlobalNames record the compiler's indexed global
	// layout. InterpretChunk consumers use them to reject incompatible VMs before
	// bytecode can read or overwrite a different binding at the same index.
	// Empty metadata denotes a legacy chunk whose layout is unknown.
	BuiltinGlobalNames     []string
	GlobalNames            []string
	IsStrict               bool             // Whether this chunk runs in strict mode
	IsModule               bool             // A module's top-level code (its top-level this is undefined)
	HasSimpleParameterList bool             // True if all params are plain identifiers (no defaults, rest, or destructuring)
	ScopeDesc              *ScopeDescriptor // Scope info for direct eval (nil if not needed)
	MaxRegs                int              // Maximum registers needed to execute this chunk
	NumSpillSlots          int              // Number of spill slots needed (for register overflow)
	currentLine            int              // Current line for operand bytes (internal use)
	// Inline caches for property access sites within this chunk, indexed by bytecode offset
	// (the IP where the opcode starts). This avoids a global map lookup per property access.
	propInlineCaches []*PropInlineCache
	// VarGlobalIndices tracks global indices that are var declarations (non-configurable per ECMAScript)
	// These indices should have their heap slots marked as non-configurable (DontDelete)
	VarGlobalIndices []uint16
	// EvalSiteLexicals maps the offset of an OpDirectEval to the let/const/class
	// names between that call and its variable environment (ScopeDescriptor's
	// LexicalBindings for that call). Sites with none are absent.
	EvalSiteLexicals map[int][]string
	// ModuleEnv describes the module's top-level bindings; nil for other code.
	ModuleEnv *ModuleEnvironment
	// ImportNames maps the offset of an OpGetModuleExport to the name the
	// import has here, where that is not the export's name.
	ImportNames map[int]string
	// Constant deduplication caches for O(1) lookup (avoids O(n) linear search)
	stringConstCache map[string]uint16 // Cache for string constants
	intConstCache    map[int64]uint16  // Cache for integer constants
	// floatConstCache is keyed by the constant's raw IEEE-754 bit pattern,
	// not the float64 itself: Go's built-in float equality (and so its map
	// key equality) treats +0.0 == -0.0 as true and NaN == NaN as always
	// false. A plain float64 key would therefore alias -0 constants onto an
	// existing +0 entry (a silent wrong-value bug - see A5's dedup
	// acceptance criteria) while making every NaN constant uncacheable
	// (harmless before the pool had a hard cap; now it needlessly spends
	// slots against constantPoolCapacity). Bit-pattern keys make both
	// distinctions exact and let repeated identical NaN literals dedup
	// normally.
	floatConstCache map[uint64]uint16
}

type lineRun struct {
	start int32 // first code offset of the run
	line  int32
}

// addLine records the line of the next byte of Code.
func (c *Chunk) addLine(line int) {
	if n := len(c.lineRuns); n == 0 || c.lineRuns[n-1].line != int32(line) {
		c.lineRuns = append(c.lineRuns, lineRun{int32(c.lineBytes), int32(line)})
	}
	c.lineBytes++
}

// SetLines records the line of each byte of Code, for hand-assembled chunks.
func (c *Chunk) SetLines(lines ...int) {
	c.lineRuns, c.lineBytes = nil, 0
	for _, l := range lines {
		c.addLine(l)
	}
}

// LineBytes is the number of bytes of code that have a recorded line.
func (c *Chunk) LineBytes() int { return c.lineBytes }

// GetLine returns the source line number corresponding to a given bytecode
// offset, or 0 for an offset without line information.
func (c *Chunk) GetLine(offset int) int {
	if offset < 0 || offset >= c.lineBytes {
		return 0
	}
	runs := c.lineRuns
	i := sort.Search(len(runs), func(i int) bool { return int(runs[i].start) > offset })
	return int(runs[i-1].line)
}

// compact releases the spare capacity append left on the chunk's buffers. A
// compiled chunk is never appended to again, and a session keeps every module
// it compiled.
func (c *Chunk) compact() {
	c.Code = slices.Clip(c.Code)
	c.Constants = slices.Clip(c.Constants)
	c.lineRuns = slices.Clip(c.lineRuns)
}

// Compact trims the chunk and the function chunks in its constants.
func (c *Chunk) Compact() {
	c.compact()
	for _, k := range c.Constants {
		if k.Type() == TypeFunction {
			if fn := k.AsFunction(); fn != nil && fn.Chunk != nil {
				fn.Chunk.Compact()
			}
		}
	}
}

// GetColumn returns the column in effect at a given bytecode offset, per the
// sparse Columns table (see Chunk.Columns) - the column of the latest entry
// at or before offset. Returns 0 (not a valid 1-based column) when Columns is
// empty or offset precedes every entry, so callers can tell "no data" apart
// from a genuine column and fall back accordingly.
func (c *Chunk) GetColumn(offset int) int {
	entries := c.Columns
	lo, hi := 0, len(entries)-1
	result := 0
	for lo <= hi {
		mid := (lo + hi) / 2
		if entries[mid].Offset <= offset {
			result = entries[mid].Column
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	return result
}

// MarkColumn records that, starting at the given bytecode offset, source
// column applies. Called by the compiler at the same points it tracks the
// current line (Compiler.markPosition) with offset always len(chunk.Code) at
// that moment, so across the calls building up one chunk, offset is always
// non-decreasing (Code only grows by appending, never truncated) and can
// repeat only immediately - GetColumn's binary search relies on that
// ordering. A call at the same offset as the table's current last entry
// (e.g. two line changes with no code emitted between them) overwrites that
// entry rather than appending a sibling one, so the table never carries two
// entries for the same offset; only the last entry is ever checked for a
// repeat; an out-of-order offset older than the last entry is a caller bug,
// not something this method can safely paper over.
func (c *Chunk) MarkColumn(offset, column int) {
	if n := len(c.Columns); n > 0 && c.Columns[n-1].Offset == offset {
		c.Columns[n-1].Column = column
		return
	}
	c.Columns = append(c.Columns, ColumnEntry{Offset: offset, Column: column})
}

// SetCallSiteName records the callee description of the call instruction
// ending at offset.
func (c *Chunk) SetCallSiteName(offset int, name string) {
	if c.CallSiteNames == nil {
		c.CallSiteNames = make(map[int]string)
	}
	c.CallSiteNames[offset] = name
}

// NewChunk creates a new, empty Chunk.
func NewChunk() *Chunk {
	return &Chunk{
		Code:             make([]byte, 0),
		Constants:        make([]Value, 0),
		ExceptionTable:   make([]ExceptionHandler, 0),
		VarGlobalIndices: make([]uint16, 0),
	}
}

// AddVarGlobalIndex registers a global index as a var declaration (non-configurable)
func (c *Chunk) AddVarGlobalIndex(idx uint16) {
	// Avoid duplicates
	for _, existing := range c.VarGlobalIndices {
		if existing == idx {
			return
		}
	}
	c.VarGlobalIndices = append(c.VarGlobalIndices, idx)
}

// WriteOpCode adds an opcode to the chunk.
// The line number is tracked for error reporting.
func (c *Chunk) WriteOpCode(op OpCode, line int) {
	c.Code = append(c.Code, byte(op))
	c.addLine(line)
	c.currentLine = line // Track for subsequent operand bytes
}

// EmitByte adds a raw byte (operand) to the chunk.
// Uses the line number from the most recent WriteOpCode call.
// Note: Named EmitByte instead of WriteByte to avoid conflict with io.ByteWriter interface.
func (c *Chunk) EmitByte(b byte) {
	c.Code = append(c.Code, b)
	c.addLine(c.currentLine)
}

// WriteUint16 adds a 16-bit unsigned integer operand (e.g., for larger constant indices or jump offsets).
// Encoded as Big Endian. Uses the line number from the most recent WriteOpCode call.
func (c *Chunk) WriteUint16(val uint16) {
	c.Code = append(c.Code, byte(val>>8))
	c.addLine(c.currentLine)
	c.Code = append(c.Code, byte(val&0xff))
	c.addLine(c.currentLine)
}

// WriteUint32 adds a 32-bit unsigned integer operand (used for jump/branch
// offsets, which need a wider range than 16 bits can hold for very large
// compiled functions - see #482). Encoded as Big Endian. Uses the line number
// from the most recent WriteOpCode call.
func (c *Chunk) WriteUint32(val uint32) {
	c.Code = append(c.Code, byte(val>>24))
	c.addLine(c.currentLine)
	c.Code = append(c.Code, byte(val>>16))
	c.addLine(c.currentLine)
	c.Code = append(c.Code, byte(val>>8))
	c.addLine(c.currentLine)
	c.Code = append(c.Code, byte(val&0xff))
	c.addLine(c.currentLine)
}

// readInt32BE decodes a signed 32-bit Big Endian value from the first 4 bytes
// of b (used to decode jump/branch offsets in the VM's dispatch loop).
func readInt32BE(b []byte) int32 {
	return int32(uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3]))
}

// constantPoolCapacity is the number of distinct constants a chunk can hold:
// LoadConst and friends address the pool with a uint16 operand, so indices
// 0..65535 are representable and a 65,537th distinct entry is not (A5).
const constantPoolCapacity = 65536

// ConstantPoolExhaustionPanic is the panic value AddConstant raises when a
// chunk's constant pool is already at constantPoolCapacity and a genuinely
// new (non-duplicate) constant is requested. It is a distinct, exported type
// so a caller in another package - the compiler's top-level recover in
// Compile() - can identify it specifically and turn it into a normal,
// catchable errors.PaseratiError instead of either crashing the process or
// (the bug this replaces) silently narrowing the overflowed index back into
// uint16 range and returning the wrong existing constant. AddConstant is
// called from well over a hundred unchecked compiler call sites, so
// panicking here - rather than threading an error return through all of
// them - mirrors regalloc.go's registerExhaustionPanic for the same reason.
type ConstantPoolExhaustionPanic struct {
	// Capacity is the pool's fixed capacity (constantPoolCapacity) at the
	// time of the panic, included so callers don't need to import the
	// unexported constant to report a useful message.
	Capacity int
}

func (p ConstantPoolExhaustionPanic) Error() string {
	return fmt.Sprintf("too many distinct constants in one chunk: exceeds the %d-entry limit addressable by a constant-pool index", p.Capacity)
}

// AddConstant adds a value to the chunk's constant pool and returns its index.
// Returns a uint16 as we might need more than 256 constants.
// Deduplicates constants to avoid storing the same value multiple times: an
// already-present constant is always returned from cache/scan, even once the
// pool is at capacity, so filling the pool cannot break code that only
// re-references constants it already emitted.
// Uses type-specific caches for O(1) lookup of common types (strings, integers, floats).
// Panics with ConstantPoolExhaustionPanic (see above) if a genuinely new
// constant would push the pool past constantPoolCapacity.
func (c *Chunk) AddConstant(v Value) uint16 {
	// Fast path: use type-specific caches for common types
	switch v.Type() {
	case TypeString:
		s := v.AsString()
		if c.stringConstCache == nil {
			c.stringConstCache = make(map[string]uint16)
		} else if idx, exists := c.stringConstCache[s]; exists {
			return idx
		}
		c.checkConstantPoolCapacity()
		// Add new constant
		c.Constants = append(c.Constants, v)
		idx := uint16(len(c.Constants) - 1)
		c.stringConstCache[s] = idx
		return idx

	case TypeIntegerNumber:
		i := int64(v.AsInteger())
		if c.intConstCache == nil {
			c.intConstCache = make(map[int64]uint16)
		} else if idx, exists := c.intConstCache[i]; exists {
			return idx
		}
		c.checkConstantPoolCapacity()
		c.Constants = append(c.Constants, v)
		idx := uint16(len(c.Constants) - 1)
		c.intConstCache[i] = idx
		return idx

	case TypeFloatNumber:
		bits := math.Float64bits(v.AsFloat())
		if c.floatConstCache == nil {
			c.floatConstCache = make(map[uint64]uint16)
		} else if idx, exists := c.floatConstCache[bits]; exists {
			return idx
		}
		c.checkConstantPoolCapacity()
		c.Constants = append(c.Constants, v)
		idx := uint16(len(c.Constants) - 1)
		c.floatConstCache[bits] = idx
		return idx

	case TypeDictObject:
		// Skip deduplication for DictObject to avoid memory corruption issues
		// (DictObjects like enums are typically unique anyway)
		c.checkConstantPoolCapacity()
		c.Constants = append(c.Constants, v)
		return uint16(len(c.Constants) - 1)
	}

	// Fallback: linear search for other types (functions, objects, etc.)
	for i, existing := range c.Constants {
		if existing.Is(v) {
			return uint16(i)
		}
	}

	// Constant doesn't exist, add it
	c.checkConstantPoolCapacity()
	c.Constants = append(c.Constants, v)
	return uint16(len(c.Constants) - 1)
}

// checkConstantPoolCapacity panics with ConstantPoolExhaustionPanic if the
// pool is already full. Call immediately before appending a confirmed-new
// constant - never after, which would let a 65,537th entry get appended (and
// so be observably reachable by a stale index range) before the check fires.
func (c *Chunk) checkConstantPoolCapacity() {
	if len(c.Constants) >= constantPoolCapacity {
		panic(ConstantPoolExhaustionPanic{Capacity: constantPoolCapacity})
	}
}

// --- Disassembly ---

// DisassembleChunk returns a human-readable string representation of the chunk.
func (c *Chunk) DisassembleChunk(name string) string {
	return c.DisassembleChunkFiltered(name, "")
}

// DisassembleChunkFiltered returns a human-readable string representation of the chunk,
// optionally filtering by function name. It recurses into nested functions.
func (c *Chunk) DisassembleChunkFiltered(name string, filter string) string {
	var builder strings.Builder

	// Determine if this chunk matches the filter
	// If filter is empty, everything matches.
	// If filter is set, we check if the name contains the filter string.
	matches := filter == "" || strings.Contains(name, filter)

	if matches {
		builder.WriteString(fmt.Sprintf("== %s ==\n", name))
		offset := 0
		for offset < len(c.Code) {
			offset = c.disassembleInstruction(&builder, offset)
		}

		// Add exception table information
		if len(c.ExceptionTable) > 0 {
			builder.WriteString("\n=== Exception Table ===\n")
			for i, handler := range c.ExceptionTable {
				builder.WriteString(fmt.Sprintf("Handler %d: TryStart=%d, TryEnd=%d, HandlerPC=%d, IsCatch=%t, IsFinally=%t\n",
					i, handler.TryStart, handler.TryEnd, handler.HandlerPC, handler.IsCatch, handler.IsFinally))
			}
			builder.WriteString("=======================\n")
		}
	}

	// Recursively disassemble functions found in constants
	// We do this regardless of whether the current chunk matched,
	// because a matching function might be nested inside a non-matching one.
	for _, constant := range c.Constants {
		if constant.IsFunction() {
			fn := constant.AsFunction()
			if fn != nil && fn.Chunk != nil {
				fnName := fn.Name
				if fnName == "" {
					fnName = "<anonymous>"
				}
				subOutput := fn.Chunk.DisassembleChunkFiltered(fnName, filter)
				if subOutput != "" {
					if matches && builder.Len() > 0 {
						builder.WriteString("\n")
					}
					builder.WriteString(subOutput)
				}
			}
		}
	}

	return builder.String()
}

// disassembleInstruction appends the string representation of a single instruction
// to the builder and returns the offset of the next instruction.
func (c *Chunk) disassembleInstruction(builder *strings.Builder, offset int) int {
	builder.WriteString(fmt.Sprintf("%04d      ", offset))

	// Safety check for empty code or offset out of bounds
	if offset >= len(c.Code) {
		builder.WriteString("Attempt to disassemble beyond code boundary\n")
		return offset + 1 // Avoid infinite loop if offset is already bad
	}

	instruction := OpCode(c.Code[offset])
	switch instruction {
	case OpNop:
		builder.WriteString(fmt.Sprintf("%04d    OpNop\n", offset))
		return offset + 1 // OpNop has no operands
	case OpLoadConst:
		return c.registerConstantInstruction(builder, instruction.String(), offset, true)
	case OpLoadNull, OpLoadUndefined, OpLoadTrue, OpLoadFalse, OpReturn, OpMakeEmptyObject, OpLoadUninitialized, OpCheckUninitialized, OpCloseUpvalue, OpValidateSuperclass:
		return c.registerInstruction(builder, instruction.String(), offset) // Rx
	case OpMakeAddInitializer, OpRunInitializers:
		return c.registerRegisterInstruction(builder, instruction.String(), offset) // Rx Ry
	case OpNegate, OpNot, OpTypeof, OpToNumber, OpToNumeric, OpLoadNumericOne, OpBitwiseNot, OpGetLength, OpIsNull, OpIsUndefined, OpIsNullish, OpHandlePending,
		OpIncPre, OpIncPost, OpDecPre, OpDecPost:
		return c.registerRegisterInstruction(builder, instruction.String(), offset) // Rx, Ry
	case OpMove:
		return c.registerRegisterInstruction(builder, instruction.String(), offset) // Rx, Ry
	case OpAdd, OpSubtract, OpMultiply, OpDivide, OpStringConcat, OpEqual, OpNotEqual, OpStrictEqual, OpStrictNotEqual, OpGreater, OpLess, OpLessEqual, OpGreaterEqual,
		OpRemainder, OpExponent,
		OpIn, OpInstanceof,
		OpBitwiseAnd, OpBitwiseOr, OpBitwiseXor,
		OpShiftLeft, OpShiftRight, OpUnsignedShiftRight,
		OpIterFastCheck, OpIteratorCleanupAbrupt:
		return c.registerRegisterRegisterInstruction(builder, instruction.String(), offset) // Rx, Ry, Rz

	case OpFastIterNext, OpIteratorCleanupAbruptIfNotDone:
		return c.registerRegisterRegisterRegisterInstruction(builder, instruction.String(), offset) // Rx, Ry, Rz, Rw

	case OpArrayDestructFastCheck:
		return c.registerRegisterInstruction(builder, instruction.String(), offset) // Rx, Ry
	case OpArrayRawGetInt:
		return c.registerRegisterUint16Instruction(builder, instruction.String(), offset, "Idx") // Rx, Ry, Idx(16bit)

	case OpCall, OpTailCall:
		return c.callInstruction(builder, instruction.String(), offset)
	case OpCallMethod, OpTailCallMethod:
		return c.callMethodInstruction(builder, instruction.String(), offset) // Rx, FuncReg, ArgCount

	// Closure instructions
	case OpLoadFree:
		return c.registerByteInstruction(builder, instruction.String(), offset, "UpvalueIdx") // Rx, UpvalueIndex
	case OpSetUpvalue:
		return c.byteRegisterInstruction(builder, instruction.String(), offset, "UpvalueIdx") // UpvalueIndex, Ry
	case OpClosure:
		return c.closureInstruction(builder, instruction.String(), offset, false)
	case OpClosure16:
		return c.closureInstruction(builder, instruction.String(), offset, true)
	case OpLoadFree16:
		// Rx UpvalueIdxHi UpvalueIdxLo: Load free variable (upvalue) at 16-bit index into register Rx
		if offset+3 >= len(c.Code) {
			builder.WriteString("OpLoadFree16 (missing operands)\n")
			return offset + 1
		}
		destReg := c.Code[offset+1]
		upvalueIdx := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
		builder.WriteString(fmt.Sprintf("%-16s R%d, UpvalueIdx %d\n", "OpLoadFree16", destReg, upvalueIdx))
		return offset + 4
	case OpSetUpvalue16:
		// UpvalueIdxHi UpvalueIdxLo Ry: Store value from register Ry into upvalue at 16-bit index
		if offset+3 >= len(c.Code) {
			builder.WriteString("OpSetUpvalue16 (missing operands)\n")
			return offset + 1
		}
		upvalueIdx := uint16(c.Code[offset+1])<<8 | uint16(c.Code[offset+2])
		srcReg := c.Code[offset+3]
		builder.WriteString(fmt.Sprintf("%-16s UpvalueIdx %d, R%d\n", "OpSetUpvalue16", upvalueIdx, srcReg))
		return offset + 4

	case OpReturnUndefined:
		return c.simpleInstruction(builder, instruction.String(), offset)

	// Control Flow
	case OpJumpIfFalse:
		return c.jumpInstruction(builder, instruction.String(), offset, true) // Has register operand
	case OpJump:
		return c.jumpInstruction(builder, instruction.String(), offset, false) // No register operand
	case OpJumpIfNull, OpJumpIfUndefined, OpJumpIfNullish:
		return c.jumpInstruction(builder, instruction.String(), offset, true) // Has register operand

	// Array Operations
	case OpMakeArray:
		return c.makeArrayInstruction(builder, instruction.String(), offset)
	case OpGetIndex:
		return c.getIndexInstruction(builder, instruction.String(), offset)
	case OpSetIndex:
		return c.setIndexInstruction(builder, instruction.String(), offset)
	case OpArraySlice:
		return c.registerRegisterRegisterInstruction(builder, instruction.String(), offset)
	case OpArraySpread:
		return c.registerRegisterInstruction(builder, instruction.String(), offset)
	case OpArrayAppendRaw:
		return c.registerRegisterInstruction(builder, instruction.String(), offset)
	case OpAsyncFromSyncIterator:
		return c.registerRegisterInstruction(builder, instruction.String(), offset)
	case OpAsyncYieldStar:
		return c.registerRegisterRegisterInstruction(builder, instruction.String(), offset)
	case OpObjectSpread:
		return c.registerRegisterInstruction(builder, instruction.String(), offset)

	// --- NEW: Object Operations Disassembly ---
	case OpGetProp:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "NameIdx")
	case OpSetProp:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "NameIdx")
	case OpDeleteProp:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "NameIdx")
	case OpDeleteGlobal:
		return c.registerConstantInstruction(builder, instruction.String(), offset, true)
	case OpToPropertyKey:
		return c.simpleInstruction(builder, instruction.String(), offset)
	case OpTypeofIdentifier:
		// Rx NameIdx(16bit): a 1-byte register operand followed by a 2-byte
		// constant index (see the VM's execution case), not the 1-byte
		// constant index isUint16Const=false would decode (#109).
		return c.registerConstantInstruction(builder, instruction.String(), offset, true)
	case OpGetPrivateField:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "NameIdx")
	case OpSetPrivateField:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "NameIdx")
	case OpDefinePrivateField:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "NameIdx")
	case OpSetPrivateMethod:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "NameIdx")
	case OpHasPrivateField:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "NameIdx")
	case OpSetPrivateAccessor:
		return c.registerRegisterRegisterConstantInstruction(builder, instruction.String(), offset, "NameIdx")
	case OpCallPrivateSetter:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "NameIdx")
	case OpTypeGuardIterable:
		return c.registerInstruction(builder, instruction.String(), offset)
	case OpTypeGuardIteratorReturn:
		return c.registerInstruction(builder, instruction.String(), offset)
	case OpSpreadCall:
		return c.spreadCallInstruction(builder, instruction.String(), offset)
	case OpSpreadCallMethod:
		return c.spreadCallMethodInstruction(builder, instruction.String(), offset)
	case OpLoadThis:
		return c.loadThisInstruction(builder, instruction.String(), offset)
	case OpSetThis:
		return c.loadThisInstruction(builder, instruction.String(), offset) // Same format as OpLoadThis: one register operand
	case OpLoadNewTarget:
		return c.loadThisInstruction(builder, instruction.String(), offset) // Same format as OpLoadThis
	case OpLoadSuper:
		return c.loadThisInstruction(builder, instruction.String(), offset) // Same format as OpLoadThis: one register operand
	case OpGetSuper:
		return c.registerConstantInstruction(builder, instruction.String(), offset, true) // Rx NameIdx(16bit)
	case OpSetSuper:
		return c.constantRegisterInstruction(builder, instruction.String(), offset, "NameIdx") // NameIdx(16bit) ValueReg
	case OpGetSuperComputed:
		return c.registerRegisterInstruction(builder, instruction.String(), offset) // Rx KeyReg
	case OpSetSuperComputed:
		return c.registerRegisterInstruction(builder, instruction.String(), offset) // KeyReg ValueReg
	case OpSetSuperComputedWithBase:
		return c.registerRegisterRegisterInstruction(builder, instruction.String(), offset) // BaseReg KeyReg ValueReg
	case OpGetSuperConstructor:
		return c.registerInstruction(builder, instruction.String(), offset) // Rx
	case OpDefineMethod:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "method") // ObjReg ValueReg NameIdx(16bit)
	case OpDefineMethodComputed:
		return c.registerRegisterRegisterInstruction(builder, instruction.String(), offset) // ObjReg ValueReg KeyReg
	case OpDefineMethodEnumerable:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "method") // ObjReg ValueReg NameIdx(16bit)
	case OpDefineMethodComputedEnumerable:
		return c.registerRegisterRegisterInstruction(builder, instruction.String(), offset) // ObjReg ValueReg KeyReg
	case OpDefineDataProperty:
		return c.registerRegisterConstantInstruction(builder, instruction.String(), offset, "property") // ObjReg ValueReg NameIdx(16bit)
	case OpDefineComputedDataProperty:
		return c.registerRegisterRegisterInstruction(builder, instruction.String(), offset) // ObjReg ValueReg KeyReg
	case OpPushWithObject:
		return c.registerInstruction(builder, instruction.String(), offset) // ObjReg
	case OpPopWithObject:
		return c.simpleInstruction(builder, instruction.String(), offset) // No operands
	case OpTruncateWith:
		return c.byteOperandInstruction(builder, instruction.String(), offset) // N
	case OpGetWithProperty, OpGetWithPropertyOrUndefined:
		return c.registerConstantInstruction(builder, instruction.String(), offset, true) // Rx NameIdx(16bit)
	case OpSetWithProperty:
		return c.constantRegisterInstruction(builder, instruction.String(), offset, "property") // NameIdx(16bit) ValueReg
	case OpGetWithOrLocal:
		return c.getWithOrLocalInstruction(builder, instruction.String(), offset) // Rx NameIdx(16bit) LocalReg
	case OpSetWithOrLocal:
		return c.setWithOrLocalInstruction(builder, instruction.String(), offset) // NameIdx(16bit) ValueReg LocalReg
	case OpResolveWithBinding:
		return c.resolveWithBindingInstruction(builder, instruction.String(), offset) // Rx NameIdx(16bit) LocalReg
	case OpSetWithByBinding:
		return c.setWithByBindingInstruction(builder, instruction.String(), offset) // NameIdx(16bit) ValueReg LocalReg BindingReg
	case OpGetWithByBinding:
		return c.getWithByBindingInstruction(builder, instruction.String(), offset) // Rx NameIdx(16bit) LocalReg BindingReg
	case OpDeleteWithProperty:
		return c.deleteWithPropertyInstruction(builder, instruction.String(), offset) // Rx NameIdx(16bit) Fallback
	case OpMakeRegExp:
		return c.registerConstantConstantInstruction(builder, instruction.String(), offset) // Rx PatternIdx(16bit) FlagsIdx(16bit)
	case OpSetFunctionName:
		return c.registerConstantInstruction(builder, instruction.String(), offset, true) // Rx NameIdx(16bit)
	case OpCallFromWithContext:
		return c.callFromWithContextInstruction(builder, instruction.String(), offset) // Dest NameIdx(16bit) LocalReg FuncReg ArgCount
	case OpNew:
		return c.newInstruction(builder, instruction.String(), offset)
	case OpSpreadNew:
		return c.spreadNewInstruction(builder, instruction.String(), offset) // Rx ConstructorReg SpreadArgReg Flags
	case OpGetOwnKeys, OpForInHasKey:
		return c.registerRegisterRegisterInstruction(builder, instruction.String(), offset)
	// --- END NEW ---

	// --- NEW: Global Variable Operations Disassembly ---
	case OpGetGlobal:
		return c.registerGlobalInstruction(builder, instruction.String(), offset) // Rx, GlobalIdx(16bit)
	case OpSetGlobal:
		return c.globalRegisterInstruction(builder, instruction.String(), offset) // GlobalIdx(16bit), Ry
	case OpSetGlobalInit:
		return c.globalRegisterInstruction(builder, instruction.String(), offset) // GlobalIdx(16bit), Ry
	// --- END NEW ---

	// --- Exception Handling Disassembly ---
	case OpThrow:
		return c.registerInstruction(builder, instruction.String(), offset) // Rx
	// --- END Exception Handling ---

	// --- Phase 4a: Return in Finally Disassembly ---
	case OpReturnFinally:
		return c.registerInstruction(builder, instruction.String(), offset) // Rx
	// --- END Phase 4a ---

	case OpAsyncIteratorCleanupAbrupt:
		if offset+5 >= len(c.Code) {
			builder.WriteString(fmt.Sprintf("%s (missing operands)\n", instruction))
			return offset + 1
		}
		r := c.Code[offset+1 : offset+6]
		builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, R%d, R%d, R%d\n", instruction, r[0], r[1], r[2], r[3], r[4]))
		return offset + 6
	case OpAsyncIteratorCloseFailed:
		return c.registerRegisterRegisterInstruction(builder, instruction.String(), offset)
	case OpEnterFinally:
		return c.enterFinallyInstruction(builder, offset)

	// --- Module System ---
	case OpEvalModule:
		return c.constantInstruction16(builder, "OpEvalModule", offset)
	case OpGetModuleExport:
		return c.registerConstantConstantInstruction(builder, "OpGetModuleExport", offset)
	case OpCreateNamespace:
		return c.registerConstantInstruction(builder, "OpCreateNamespace", offset, true)
	case OpCreateDeferredNamespace:
		return c.registerConstantInstruction(builder, "OpCreateDeferredNamespace", offset, true)
	case OpPushPrivateEnv:
		if offset+2 >= len(c.Code) {
			builder.WriteString("OpPushPrivateEnv (missing operand)\n")
			return offset + 1
		}
		builder.WriteString(fmt.Sprintf("%-16s brand %d\n", "OpPushPrivateEnv", uint16(c.Code[offset+1])<<8|uint16(c.Code[offset+2])))
		return offset + 3
	case OpPopPrivateEnv:
		return c.simpleInstruction(builder, "OpPopPrivateEnv", offset)
	case OpDeclareLexical, OpDeclareConst:
		if offset+2 >= len(c.Code) {
			builder.WriteString(instruction.String() + " (missing operand)\n")
			return offset + 1
		}
		builder.WriteString(fmt.Sprintf("%-16s G%d\n", instruction.String(), uint16(c.Code[offset+1])<<8|uint16(c.Code[offset+2])))
		return offset + 3
	case OpHasGlobal:
		if offset+3 >= len(c.Code) {
			builder.WriteString("OpHasGlobal (missing operands)\n")
			return offset + 1
		}
		builder.WriteString(fmt.Sprintf("%-16s R%d, G%d\n", "OpHasGlobal", c.Code[offset+1], uint16(c.Code[offset+2])<<8|uint16(c.Code[offset+3])))
		return offset + 4
	case OpDeclareGlobal:
		if offset+6 >= len(c.Code) {
			builder.WriteString("OpDeclareGlobal (missing operands)\n")
			return offset + 1
		}
		gi := uint16(c.Code[offset+1])<<8 | uint16(c.Code[offset+2])
		ni := uint16(c.Code[offset+3])<<8 | uint16(c.Code[offset+4])
		builder.WriteString(fmt.Sprintf("%-16s G%d %s flags=%d R%d\n", "OpDeclareGlobal", gi, c.Constants[ni].Inspect(), c.Code[offset+5], c.Code[offset+6]))
		return offset + 7

	// --- Arguments Object ---
	case OpGetArguments:
		return c.registerInstruction(builder, instruction.String(), offset)

	// --- Generator Support ---
	case OpCreateGenerator:
		return c.callInstruction(builder, "OpCreateGenerator", offset)
	case OpYield:
		return c.registerRegisterInstruction(builder, "OpYield", offset)
	case OpResumeGenerator:
		return c.simpleInstruction(builder, "OpResumeGenerator", offset)
	case OpYieldDelegated:
		return c.registerRegisterRegisterInstruction(builder, "OpYieldDelegated", offset)

	case OpInitYield:
		return c.simpleInstruction(builder, "OpInitYield", offset)

	// --- Async/Await Support ---
	case OpAwait:
		return c.registerRegisterInstruction(builder, "OpAwait", offset)

	// --- Module Support ---
	case OpLoadImportMeta:
		return c.loadThisInstruction(builder, instruction.String(), offset) // Same format as OpLoadThis: one register operand
	case OpDynamicImport:
		return c.registerRegisterRegisterRegisterInstruction(builder, "OpDynamicImport", offset) // Rx SpecifierReg OptionsReg Flags

	// --- Large Literal Support ---
	case OpAllocArray:
		// Rx, Len(16)
		if offset+3 >= len(c.Code) {
			builder.WriteString("OpAllocArray (missing operands)\n")
			return offset + 1
		}
		destReg := c.Code[offset+1]
		lenVal := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
		builder.WriteString(fmt.Sprintf("%-16s R%d, Len %d\n", "OpAllocArray", destReg, lenVal))
		return offset + 4
	case OpDefineAccessor:
		// ObjReg, GetterReg, SetterReg, NameIdx(16bit), Flags
		if offset+6 >= len(c.Code) {
			builder.WriteString("OpDefineAccessor (missing operands)\n")
			return offset + 1
		}
		objReg := c.Code[offset+1]
		getterReg := c.Code[offset+2]
		setterReg := c.Code[offset+3]
		nameIdx := uint16(c.Code[offset+4])<<8 | uint16(c.Code[offset+5])
		flags := c.Code[offset+6]
		name := "[unknown]"
		if int(nameIdx) < len(c.Constants) && c.Constants[nameIdx].Type() == TypeString {
			name = c.Constants[nameIdx].ToString()
		}
		enumStr := "non-enumerable"
		if flags&1 != 0 {
			enumStr = "enumerable"
		}
		builder.WriteString(fmt.Sprintf("%-20s R%d R%d R%d %d (%s) [%s]\n",
			"OpDefineAccessor", objReg, getterReg, setterReg, nameIdx, name, enumStr))
		return offset + 7

	case OpDefineAccessorDynamic:
		// ObjReg, GetterReg, SetterReg, NameReg, Flags
		if offset+5 >= len(c.Code) {
			builder.WriteString("OpDefineAccessorDynamic (missing operands)\n")
			return offset + 1
		}
		objReg := c.Code[offset+1]
		getterReg := c.Code[offset+2]
		setterReg := c.Code[offset+3]
		nameReg := c.Code[offset+4]
		flags := c.Code[offset+5]
		enumStr := "non-enumerable"
		if flags&1 != 0 {
			enumStr = "enumerable"
		}
		builder.WriteString(fmt.Sprintf("%-20s R%d R%d R%d R%d [%s]\n",
			"OpDefineAccessorDynamic", objReg, getterReg, setterReg, nameReg, enumStr))
		return offset + 6

	case OpSetPrototype:
		// ObjReg, ProtoReg
		if offset+2 >= len(c.Code) {
			builder.WriteString("OpSetPrototype (missing operands)\n")
			return offset + 1
		}
		objReg := c.Code[offset+1]
		protoReg := c.Code[offset+2]
		builder.WriteString(fmt.Sprintf("%-20s R%d R%d\n", "OpSetPrototype", objReg, protoReg))
		return offset + 3

	case OpSetClosureProto:
		// ClosureReg, ProtoReg
		if offset+2 >= len(c.Code) {
			builder.WriteString("OpSetClosureProto (missing operands)\n")
			return offset + 1
		}
		closureReg := c.Code[offset+1]
		protoReg := c.Code[offset+2]
		builder.WriteString(fmt.Sprintf("%-20s R%d R%d\n", "OpSetClosureProto", closureReg, protoReg))
		return offset + 3

	case OpLoadSpill:
		// Rx SpillIdx: Load from spillSlots[SpillIdx] into register Rx
		if offset+2 >= len(c.Code) {
			builder.WriteString("OpLoadSpill (missing operands)\n")
			return offset + 1
		}
		destReg := c.Code[offset+1]
		spillIdx := c.Code[offset+2]
		builder.WriteString(fmt.Sprintf("%-16s R%d, Spill[%d]\n", "OpLoadSpill", destReg, spillIdx))
		return offset + 3

	case OpStoreSpill:
		// SpillIdx Rx: Store register Rx into spillSlots[SpillIdx]
		if offset+2 >= len(c.Code) {
			builder.WriteString("OpStoreSpill (missing operands)\n")
			return offset + 1
		}
		spillIdx := c.Code[offset+1]
		srcReg := c.Code[offset+2]
		builder.WriteString(fmt.Sprintf("%-16s Spill[%d], R%d\n", "OpStoreSpill", spillIdx, srcReg))
		return offset + 3

	case OpLoadSpill16:
		// Rx SpillIdxHi SpillIdxLo: Load from spillSlots[SpillIdx] into register Rx (16-bit index)
		if offset+3 >= len(c.Code) {
			builder.WriteString("OpLoadSpill16 (missing operands)\n")
			return offset + 1
		}
		destReg := c.Code[offset+1]
		spillIdx := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
		builder.WriteString(fmt.Sprintf("%-16s R%d, Spill[%d]\n", "OpLoadSpill16", destReg, spillIdx))
		return offset + 4

	case OpStoreSpill16:
		// SpillIdxHi SpillIdxLo Rx: Store register Rx into spillSlots[SpillIdx] (16-bit index)
		if offset+3 >= len(c.Code) {
			builder.WriteString("OpStoreSpill16 (missing operands)\n")
			return offset + 1
		}
		spillIdx := uint16(c.Code[offset+1])<<8 | uint16(c.Code[offset+2])
		srcReg := c.Code[offset+3]
		builder.WriteString(fmt.Sprintf("%-16s Spill[%d], R%d\n", "OpStoreSpill16", spillIdx, srcReg))
		return offset + 4

	case OpCloseUpvalueSpill:
		// SpillIdx: Close any open upvalue pointing at spillSlots[SpillIdx]
		if offset+1 >= len(c.Code) {
			builder.WriteString("OpCloseUpvalueSpill (missing operands)\n")
			return offset + 1
		}
		spillIdx := c.Code[offset+1]
		builder.WriteString(fmt.Sprintf("%-16s Spill[%d]\n", "OpCloseUpvalueSpill", spillIdx))
		return offset + 2

	case OpCloseUpvalueSpill16:
		// SpillIdxHi SpillIdxLo: Close any open upvalue pointing at spillSlots[SpillIdx] (16-bit index)
		if offset+2 >= len(c.Code) {
			builder.WriteString("OpCloseUpvalueSpill16 (missing operands)\n")
			return offset + 1
		}
		spillIdx := uint16(c.Code[offset+1])<<8 | uint16(c.Code[offset+2])
		builder.WriteString(fmt.Sprintf("%-16s Spill[%d]\n", "OpCloseUpvalueSpill16", spillIdx))
		return offset + 3

	case OpArrayCopy:
		// Rx, DestOffset(16), StartReg, Count
		if offset+5 >= len(c.Code) {
			builder.WriteString("OpArrayCopy (missing operands)\n")
			return offset + 1
		}
		destReg := c.Code[offset+1]
		off := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
		startReg := c.Code[offset+4]
		count := c.Code[offset+5]
		builder.WriteString(fmt.Sprintf("%-16s R%d, Off %d, R%d, Count %d\n", "OpArrayCopy", destReg, off, startReg, count))
		return offset + 6

	case OpDirectEval:
		// Rx CodeReg: Execute direct eval with code string in CodeReg, result in Rx
		if offset+2 >= len(c.Code) {
			builder.WriteString("OpDirectEval (missing operands)\n")
			return offset + 1
		}
		destReg := c.Code[offset+1]
		codeReg := c.Code[offset+2]
		builder.WriteString(fmt.Sprintf("%-20s R%d R%d\n", "OpDirectEval", destReg, codeReg))
		return offset + 3

	case OpGetCallerLocal:
		// Rx CallerRegIdx: Load value from caller's register into Rx
		if offset+2 >= len(c.Code) {
			builder.WriteString("OpGetCallerLocal (missing operands)\n")
			return offset + 1
		}
		destReg := c.Code[offset+1]
		callerReg := c.Code[offset+2]
		builder.WriteString(fmt.Sprintf("%-20s R%d CallerR%d\n", "OpGetCallerLocal", destReg, callerReg))
		return offset + 3

	case OpSetCallerLocal:
		// CallerRegIdx Rx: Store value from Rx into caller's register
		if offset+2 >= len(c.Code) {
			builder.WriteString("OpSetCallerLocal (missing operands)\n")
			return offset + 1
		}
		callerReg := c.Code[offset+1]
		srcReg := c.Code[offset+2]
		builder.WriteString(fmt.Sprintf("%-20s CallerR%d R%d\n", "OpSetCallerLocal", callerReg, srcReg))
		return offset + 3

	case OpGetCallerUpvalue, OpSetCallerUpvalue:
		if offset+3 >= len(c.Code) {
			builder.WriteString(OpCode(c.Code[offset]).String() + " (missing operands)\n")
			return offset + 1
		}
		if OpCode(c.Code[offset]) == OpGetCallerUpvalue {
			idx := int(c.Code[offset+2])<<8 | int(c.Code[offset+3])
			builder.WriteString(fmt.Sprintf("%-20s R%d CallerU%d\n", "OpGetCallerUpvalue", c.Code[offset+1], idx))
		} else {
			idx := int(c.Code[offset+1])<<8 | int(c.Code[offset+2])
			builder.WriteString(fmt.Sprintf("%-20s CallerU%d R%d\n", "OpSetCallerUpvalue", idx, c.Code[offset+3]))
		}
		return offset + 4

	default:
		builder.WriteString(fmt.Sprintf("Unknown opcode %d\n", instruction))
		return offset + 1 // Advance by 1 for unknown opcodes
	}
}

// registerInstruction handles disassembly of instructions like OpCode Rx
func (c *Chunk) registerInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+1 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing register operand)\n", name))
		return offset + 1
	}
	reg := c.Code[offset+1]
	builder.WriteString(fmt.Sprintf("%-16s R%d\n", name, reg))
	return offset + 2
}

// byteOperandInstruction handles disassembly of instructions like OpCode N
func (c *Chunk) byteOperandInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+1 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operand)\n", name))
		return offset + 1
	}
	builder.WriteString(fmt.Sprintf("%-16s %d\n", name, c.Code[offset+1]))
	return offset + 2
}

// registerRegisterInstruction handles disassembly of instructions like OpCode Rx, Ry
func (c *Chunk) registerRegisterInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+2 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing register operands)\n", name))
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	regX := c.Code[offset+1]
	regY := c.Code[offset+2]
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d\n", name, regX, regY))
	return offset + 3
}

// registerRegisterRegisterInstruction handles disassembly of instructions like OpCode Rx, Ry, Rz
func (c *Chunk) registerRegisterRegisterInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+3 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing register operands)\n", name))
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	regX := c.Code[offset+1]
	regY := c.Code[offset+2]
	regZ := c.Code[offset+3]
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, R%d\n", name, regX, regY, regZ))
	return offset + 4 // Opcode + 3 register bytes
}

// registerRegisterRegisterRegisterInstruction handles OpCode Rx, Ry, Rz, Rw
func (c *Chunk) registerRegisterRegisterRegisterInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing register operands)\n", name))
		next := offset + 5
		if next > len(c.Code) {
			next = len(c.Code)
		}
		return next
	}
	regX := c.Code[offset+1]
	regY := c.Code[offset+2]
	regZ := c.Code[offset+3]
	regW := c.Code[offset+4]
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, R%d, R%d\n", name, regX, regY, regZ, regW))
	return offset + 5 // Opcode + 4 register bytes
}

// registerConstantInstruction handles OpCode Rx, ConstIdx
// If isUint16Const is true, reads a 2-byte constant index.
func (c *Chunk) registerConstantInstruction(builder *strings.Builder, name string, offset int, isUint16Const bool) int {
	operandSize := 1
	if isUint16Const {
		operandSize = 2
	}

	if offset+1+operandSize >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}

	reg := c.Code[offset+1]
	var constantIndex uint16
	if isUint16Const {
		constantIndex = uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
	} else {
		constantIndex = uint16(c.Code[offset+2])
	}

	if int(constantIndex) >= len(c.Constants) {
		builder.WriteString(fmt.Sprintf("%-16s R%d, %d (invalid constant index)\n", name, reg, constantIndex))
	} else {
		constantValue := c.Constants[constantIndex]
		builder.WriteString(fmt.Sprintf("%-16s R%d, %d ('%s')\n", name, reg, constantIndex, constantValue.ToString()))
	}
	return offset + 1 + 1 + operandSize
}

// deleteWithPropertyInstruction handles OpDeleteWithProperty: Rx NameIdx(16bit) Fallback
func (c *Chunk) deleteWithPropertyInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}

	reg := c.Code[offset+1]
	constantIndex := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
	fallback := c.Code[offset+4]

	fallbackStr := "true"
	if fallback == 1 {
		fallbackStr = "false"
	}

	if int(constantIndex) >= len(c.Constants) {
		builder.WriteString(fmt.Sprintf("%-16s R%d, %d (invalid), fallback=%s\n", name, reg, constantIndex, fallbackStr))
	} else {
		constantValue := c.Constants[constantIndex]
		builder.WriteString(fmt.Sprintf("%-16s R%d, %d ('%s'), fallback=%s\n", name, reg, constantIndex, constantValue.Inspect(), fallbackStr))
	}
	return offset + 5 // opcode + reg + 2 byte idx + fallback
}

func (c *Chunk) enterFinallyInstruction(builder *strings.Builder, offset int) int {
	end := offset + 7 // OpCode + 2 registers + 32-bit offset
	if end > len(c.Code) {
		builder.WriteString("OpEnterFinally (missing operands)\n")
		return offset + 1
	}
	jump := int(readInt32BE(c.Code[offset+3 : end]))
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, %d (to %04d)\n", OpEnterFinally, c.Code[offset+1], c.Code[offset+2], jump, end+jump))
	return end
}

// constantInstruction16 handles OpCode ConstIdx(16bit) - for instructions that only take a constant index
func (c *Chunk) constantInstruction16(builder *strings.Builder, name string, offset int) int {
	if offset+2 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}

	constantIndex := uint16(c.Code[offset+1])<<8 | uint16(c.Code[offset+2])

	if int(constantIndex) >= len(c.Constants) {
		builder.WriteString(fmt.Sprintf("%-16s %d (invalid constant index)\n", name, constantIndex))
	} else {
		constantValue := c.Constants[constantIndex]
		builder.WriteString(fmt.Sprintf("%-16s %d ('%s')\n", name, constantIndex, constantValue.ToString()))
	}
	return offset + 3 // Opcode + 2 bytes for constant index
}

// registerConstantConstantInstruction handles OpCode Rx, ConstIdx1(16bit), ConstIdx2(16bit)
func (c *Chunk) registerConstantConstantInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+5 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}

	reg := c.Code[offset+1]
	constantIndex1 := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
	constantIndex2 := uint16(c.Code[offset+4])<<8 | uint16(c.Code[offset+5])

	const1Valid := int(constantIndex1) < len(c.Constants)
	const2Valid := int(constantIndex2) < len(c.Constants)

	if !const1Valid || !const2Valid {
		builder.WriteString(fmt.Sprintf("%-16s R%d, %d, %d (invalid constant indices)\n",
			name, reg, constantIndex1, constantIndex2))
	} else {
		constantValue1 := c.Constants[constantIndex1]
		constantValue2 := c.Constants[constantIndex2]
		builder.WriteString(fmt.Sprintf("%-16s R%d, %d ('%s'), %d ('%s')\n",
			name, reg, constantIndex1, constantValue1.ToString(),
			constantIndex2, constantValue2.ToString()))
	}
	return offset + 6 // Opcode + register + 2*2 bytes for constant indices
}

// --- New Disassembly Helpers ---

// callInstruction handles OpCall Rx, FuncReg, ArgCount
func (c *Chunk) callInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+3 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	destReg := c.Code[offset+1]
	funcReg := c.Code[offset+2]
	argCount := c.Code[offset+3]
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, Args %d\n", name, destReg, funcReg, argCount))
	return offset + 4 // Opcode + Rx + Ry + ArgCount
}

// registerByteInstruction handles OpCode Rx, ByteVal (e.g., OpLoadFree Rx, UpvalueIndex)
func (c *Chunk) registerByteInstruction(builder *strings.Builder, name string, offset int, operandName string) int {
	if offset+2 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	regX := c.Code[offset+1]
	byteVal := c.Code[offset+2]
	builder.WriteString(fmt.Sprintf("%-16s R%d, %s %d\n", name, regX, operandName, byteVal))
	return offset + 3
}

// byteRegisterInstruction handles OpCode ByteVal, Ry (e.g., OpSetUpvalue UpvalueIndex, Ry)
func (c *Chunk) byteRegisterInstruction(builder *strings.Builder, name string, offset int, operandName string) int {
	if offset+2 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	byteVal := c.Code[offset+1]
	regY := c.Code[offset+2]
	builder.WriteString(fmt.Sprintf("%-16s %s %d, R%d\n", name, operandName, byteVal, regY))
	return offset + 3
}

// closureInstruction handles OpClosure/OpClosure16 Rx FuncConstIdx UpvalueCount [CaptureType Idx ...]
// is16Bit indicates whether this is OpClosure16 with a 16-bit upvalue count
func (c *Chunk) closureInstruction(builder *strings.Builder, name string, offset int, is16Bit bool) int {
	// OpClosure: Opcode + Rx + FuncConstIdx(2 bytes) + UpvalueCount(1 byte) = 5 bytes minimum
	// OpClosure16: Opcode + Rx + FuncConstIdx(2 bytes) + UpvalueCount(2 bytes) = 6 bytes minimum
	minBytes := 5
	if is16Bit {
		minBytes = 6
	}

	if offset+minBytes-1 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		// Determine how many bytes we actually read before failing
		if offset+3 < len(c.Code) {
			return offset + 4
		}
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}

	destReg := c.Code[offset+1]
	funcConstIdx := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])

	var upvalueCount int
	var headerSize int // Total bytes for opcode + operands before upvalue data
	if is16Bit {
		upvalueCount = int(uint16(c.Code[offset+4])<<8 | uint16(c.Code[offset+5]))
		headerSize = 6
	} else {
		upvalueCount = int(c.Code[offset+4])
		headerSize = 5
	}

	// Check if function constant is valid
	funcProtoStr := "invalid const idx"
	if int(funcConstIdx) < len(c.Constants) {
		funcVal := c.Constants[funcConstIdx]
		if IsFunction(funcVal) { // Check type first (uses local IsFunction)
			fn := AsFunction(funcVal) // Use local AsFunction, returns *Function
			if fn != nil {
				funcProtoStr = fn.Name
				if funcProtoStr == "" {
					funcProtoStr = "<script>" // Or maybe just <fn>?
				}
			} else {
				// Should not happen if IsFunction is true and AsFunction doesn't panic
				funcProtoStr = "<nil func>"
			}
		} else {
			funcProtoStr = "not a function"
		}
	}

	builder.WriteString(fmt.Sprintf("%-16s R%d, FnConst %d (%s), Upvalues %d\n",
		name, destReg, funcConstIdx, funcProtoStr, upvalueCount))

	// Print upvalue details - each upvalue is CaptureType + Index
	// CaptureFromSpill16 (type 3) uses a 2-byte index, others use 1-byte index
	currentOffset := offset + headerSize
	for i := 0; i < upvalueCount; i++ {
		if currentOffset >= len(c.Code) {
			builder.WriteString(fmt.Sprintf("  %04d      (missing upvalue data)\n", currentOffset))
			return len(c.Code) // Consume rest of bytecode as invalid
		}

		captureType := c.Code[currentOffset]
		var index uint16
		var location string
		var bytesConsumed int

		switch captureType {
		case 0: // CaptureFromUpvalue
			location = "Upvalue"
			if currentOffset+1 >= len(c.Code) {
				builder.WriteString(fmt.Sprintf("  %04d      (missing upvalue index)\n", currentOffset))
				return len(c.Code)
			}
			index = uint16(c.Code[currentOffset+1])
			bytesConsumed = 2
		case 1: // CaptureFromRegister
			location = "LocalReg"
			if currentOffset+1 >= len(c.Code) {
				builder.WriteString(fmt.Sprintf("  %04d      (missing upvalue index)\n", currentOffset))
				return len(c.Code)
			}
			index = uint16(c.Code[currentOffset+1])
			bytesConsumed = 2
		case 2: // CaptureFromSpill
			location = "Spill"
			if currentOffset+1 >= len(c.Code) {
				builder.WriteString(fmt.Sprintf("  %04d      (missing upvalue index)\n", currentOffset))
				return len(c.Code)
			}
			index = uint16(c.Code[currentOffset+1])
			bytesConsumed = 2
		case 3: // CaptureFromSpill16
			location = "Spill16"
			if currentOffset+2 >= len(c.Code) {
				builder.WriteString(fmt.Sprintf("  %04d      (missing upvalue index)\n", currentOffset))
				return len(c.Code)
			}
			index = uint16(c.Code[currentOffset+1])<<8 | uint16(c.Code[currentOffset+2])
			bytesConsumed = 3
		default:
			location = fmt.Sprintf("Unknown(%d)", captureType)
			if currentOffset+1 >= len(c.Code) {
				builder.WriteString(fmt.Sprintf("  %04d      (missing upvalue index)\n", currentOffset))
				return len(c.Code)
			}
			index = uint16(c.Code[currentOffset+1])
			bytesConsumed = 2
		}

		builder.WriteString(fmt.Sprintf("  %04d      | %-8s %d\n", currentOffset, location, index))
		currentOffset += bytesConsumed
	}

	return currentOffset // Return offset of the next instruction
}

// simpleInstruction handles instructions with no operands.
func (c *Chunk) simpleInstruction(builder *strings.Builder, name string, offset int) int {
	builder.WriteString(fmt.Sprintf("%s\n", name))
	return offset + 1 // Only consume the opcode byte
}

// jumpInstruction handles disassembly of jump instructions.
func (c *Chunk) jumpInstruction(builder *strings.Builder, name string, offset int, hasRegister bool) int {
	operandOffset := 1
	if hasRegister {
		operandOffset = 2
	}

	// Need 4 bytes for the jump offset (see #482 - widened from 16 to 32 bits)
	if offset+operandOffset+3 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing jump offset)\n", name))
		// Approximate return offset
		if offset+operandOffset < len(c.Code) {
			return offset + operandOffset + 1
		}
		if offset+operandOffset-1 < len(c.Code) {
			return offset + operandOffset
		}
		return offset + 1
	}

	jumpOffset := readInt32BE(c.Code[offset+operandOffset : offset+operandOffset+4])
	jumpTarget := offset + operandOffset + 4 + int(jumpOffset) // Offset relative to *after* this instruction
	if hasRegister {
		reg := c.Code[offset+1]
		builder.WriteString(fmt.Sprintf("%-16s R%d, %d (to %04d)\n", name, reg, jumpOffset, jumpTarget))
		return offset + 6 // Op + Reg + Offset(4)
	} else {
		builder.WriteString(fmt.Sprintf("%-16s %d (to %04d)\n", name, jumpOffset, jumpTarget))
		return offset + 5 // Op + Offset(4)
	}
}

// makeArrayInstruction handles OpMakeArray DestReg StartReg Count
func (c *Chunk) makeArrayInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+3 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	destReg := c.Code[offset+1]
	startReg := c.Code[offset+2]
	count := c.Code[offset+3]
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, Count %d\n", name, destReg, startReg, count))
	return offset + 4 // Opcode + 3 register bytes
}

// getIndexInstruction handles OpGetIndex DestReg ArrayReg IndexReg
func (c *Chunk) getIndexInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+3 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	destReg := c.Code[offset+1]
	arrayReg := c.Code[offset+2]
	indexReg := c.Code[offset+3]
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, R%d\n", name, destReg, arrayReg, indexReg))
	return offset + 4 // Opcode + 3 register bytes
}

// setIndexInstruction handles OpSetIndex ArrayReg IndexReg ValueReg
func (c *Chunk) setIndexInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+3 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	arrayReg := c.Code[offset+1]
	indexReg := c.Code[offset+2]
	valueReg := c.Code[offset+3]
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, R%d\n", name, arrayReg, indexReg, valueReg))
	return offset + 4 // Opcode + 3 register bytes
}

// registerRegisterConstantInstruction handles OpCode Rx, Ry, ConstIdx(16bit)
func (c *Chunk) registerRegisterConstantInstruction(builder *strings.Builder, name string, offset int, constName string) int {
	// Need Rx + Ry + ConstIdx(2 bytes) = 4 bytes total operands
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+3 < len(c.Code) {
			return offset + 4
		}
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}

	regX := c.Code[offset+1]
	regY := c.Code[offset+2]
	constIdx := uint16(c.Code[offset+3])<<8 | uint16(c.Code[offset+4])

	// Try to get the constant value for prettier display
	constValue := "invalid"
	if int(constIdx) < len(c.Constants) {
		v := c.Constants[constIdx]
		if v.IsString() {
			constValue = fmt.Sprintf("\"%s\"", v.AsString())
		} else if v.IsNumber() {
			constValue = fmt.Sprintf("%g", v.ToFloat())
		} else {
			constValue = v.ToString()
		}
	}

	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, %s %d (%s)\n", name, regX, regY, constName, constIdx, constValue))
	return offset + 5 // Opcode + Rx + Ry + ConstIdx(2 bytes)
}

// registerRegisterUint16Instruction handles OpCode Rx Ry Imm(16bit) where the
// 16-bit operand is a raw immediate (not a constant-pool index).
func (c *Chunk) registerRegisterUint16Instruction(builder *strings.Builder, name string, offset int, immName string) int {
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 5
	}
	regX := c.Code[offset+1]
	regY := c.Code[offset+2]
	imm := uint16(c.Code[offset+3])<<8 | uint16(c.Code[offset+4])
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, %s %d\n", name, regX, regY, immName, imm))
	return offset + 5 // Opcode + Rx + Ry + Imm(2 bytes)
}

// registerRegisterRegisterConstantInstruction handles OpCode Rx Ry Rz ConstIdx(16bit)
func (c *Chunk) registerRegisterRegisterConstantInstruction(builder *strings.Builder, name string, offset int, constName string) int {
	// Need Rx + Ry + Rz + ConstIdx(2 bytes) = 5 bytes total operands
	if offset+5 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+4 < len(c.Code) {
			return offset + 5
		}
		if offset+3 < len(c.Code) {
			return offset + 4
		}
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}

	regX := c.Code[offset+1]
	regY := c.Code[offset+2]
	regZ := c.Code[offset+3]
	constIdx := uint16(c.Code[offset+4])<<8 | uint16(c.Code[offset+5])

	// Try to get the constant value for prettier display
	constValue := "invalid"
	if int(constIdx) < len(c.Constants) {
		v := c.Constants[constIdx]
		if v.IsString() {
			constValue = fmt.Sprintf("\"%s\"", v.AsString())
		} else if v.IsNumber() {
			constValue = fmt.Sprintf("%g", v.ToFloat())
		} else {
			constValue = v.ToString()
		}
	}

	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, R%d, %s %d (%s)\n", name, regX, regY, regZ, constName, constIdx, constValue))
	return offset + 6 // Opcode + Rx + Ry + Rz + ConstIdx(2 bytes)
}

// constantRegisterInstruction handles OpCode ConstIdx(16bit), Ry
func (c *Chunk) constantRegisterInstruction(builder *strings.Builder, name string, offset int, constName string) int {
	// Need ConstIdx(2 bytes) + Ry = 3 bytes total operands
	if offset+3 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}

	constIdx := uint16(c.Code[offset+1])<<8 | uint16(c.Code[offset+2])
	regY := c.Code[offset+3]

	// Try to get the constant value for prettier display
	constValue := "invalid"
	if int(constIdx) < len(c.Constants) {
		v := c.Constants[constIdx]
		if v.IsString() {
			constValue = fmt.Sprintf("\"%s\"", v.AsString())
		} else if v.IsNumber() {
			constValue = fmt.Sprintf("%g", v.ToFloat())
		} else {
			constValue = v.ToString()
		}
	}

	fmt.Fprintf(builder, "%-16s %s %d (%s), R%d\n", name, constName, constIdx, constValue, regY)
	return offset + 4 // Opcode + ConstIdx(2 bytes) + Ry
}

// getWithOrLocalInstruction handles OpGetWithOrLocal Rx NameIdx(16bit) LocalReg
func (c *Chunk) getWithOrLocalInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}

	destReg := c.Code[offset+1]
	nameIdx := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
	localReg := c.Code[offset+4]

	constValue := "invalid"
	if int(nameIdx) < len(c.Constants) {
		v := c.Constants[nameIdx]
		constValue = v.Inspect()
	}

	fmt.Fprintf(builder, "%-16s R%d, NameIdx %d (%s), LocalR%d\n", name, destReg, nameIdx, constValue, localReg)
	return offset + 5 // Opcode + Rx + NameIdx(2 bytes) + LocalReg
}

// setWithOrLocalInstruction handles OpSetWithOrLocal NameIdx(16bit) ValueReg LocalReg
func (c *Chunk) setWithOrLocalInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}

	nameIdx := uint16(c.Code[offset+1])<<8 | uint16(c.Code[offset+2])
	valueReg := c.Code[offset+3]
	localReg := c.Code[offset+4]

	constValue := "invalid"
	if int(nameIdx) < len(c.Constants) {
		v := c.Constants[nameIdx]
		constValue = v.Inspect()
	}

	fmt.Fprintf(builder, "%-16s NameIdx %d (%s), R%d, LocalR%d\n", name, nameIdx, constValue, valueReg, localReg)
	return offset + 5 // Opcode + NameIdx(2 bytes) + ValueReg + LocalReg
}

// resolveWithBindingInstruction handles OpResolveWithBinding Rx NameIdx(16bit) LocalReg
func (c *Chunk) resolveWithBindingInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}

	destReg := c.Code[offset+1]
	nameIdx := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
	localReg := c.Code[offset+4]

	constValue := "invalid"
	if int(nameIdx) < len(c.Constants) {
		v := c.Constants[nameIdx]
		constValue = v.Inspect()
	}

	fmt.Fprintf(builder, "%-16s R%d, NameIdx %d (%s), LocalR%d\n", name, destReg, nameIdx, constValue, localReg)
	return offset + 5 // Opcode + Rx + NameIdx(2 bytes) + LocalReg
}

// setWithByBindingInstruction handles OpSetWithByBinding NameIdx(16bit) ValueReg LocalReg BindingReg
func (c *Chunk) setWithByBindingInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+5 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}

	nameIdx := uint16(c.Code[offset+1])<<8 | uint16(c.Code[offset+2])
	valueReg := c.Code[offset+3]
	localReg := c.Code[offset+4]
	bindingReg := c.Code[offset+5]

	constValue := "invalid"
	if int(nameIdx) < len(c.Constants) {
		v := c.Constants[nameIdx]
		constValue = v.Inspect()
	}

	fmt.Fprintf(builder, "%-16s NameIdx %d (%s), R%d, LocalR%d, BindingR%d\n", name, nameIdx, constValue, valueReg, localReg, bindingReg)
	return offset + 6 // Opcode + NameIdx(2 bytes) + ValueReg + LocalReg + BindingReg
}

// getWithByBindingInstruction handles OpGetWithByBinding Rx NameIdx(16bit) LocalReg BindingReg
func (c *Chunk) getWithByBindingInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+5 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}

	destReg := c.Code[offset+1]
	nameIdx := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
	localReg := c.Code[offset+4]
	bindingReg := c.Code[offset+5]

	constValue := "invalid"
	if int(nameIdx) < len(c.Constants) {
		v := c.Constants[nameIdx]
		constValue = v.Inspect()
	}

	fmt.Fprintf(builder, "%-16s R%d, NameIdx %d (%s), LocalR%d, BindingR%d\n", name, destReg, nameIdx, constValue, localReg, bindingReg)
	return offset + 6 // Opcode + DestReg + NameIdx(2 bytes) + LocalReg + BindingReg
}

// callMethodInstruction handles OpCallMethod Rx, FuncReg, ThisReg, ArgCount
func (c *Chunk) callMethodInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+3 < len(c.Code) {
			return offset + 4
		}
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	destReg := c.Code[offset+1]
	funcReg := c.Code[offset+2]
	thisReg := c.Code[offset+3]
	argCount := c.Code[offset+4]
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, R%d, Args %d\n", name, destReg, funcReg, thisReg, argCount))
	return offset + 5 // Opcode + Rx + FuncReg + ThisReg + ArgCount
}

// callFromWithContextInstruction handles OpCallFromWithContext Dest NameIdx(16bit) LocalReg FuncReg ArgCount
func (c *Chunk) callFromWithContextInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+6 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}
	destReg := c.Code[offset+1]
	nameIdx := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])
	localReg := c.Code[offset+4]
	funcReg := c.Code[offset+5]
	argCount := c.Code[offset+6]

	constValue := "invalid"
	if int(nameIdx) < len(c.Constants) {
		v := c.Constants[nameIdx]
		constValue = v.Inspect()
	}

	fmt.Fprintf(builder, "%-16s R%d, NameIdx %d (%s), LocalR%d, FuncR%d, Args %d\n",
		name, destReg, nameIdx, constValue, localReg, funcReg, argCount)
	return offset + 7 // Opcode + Dest + NameIdx(2 bytes) + LocalReg + FuncReg + ArgCount
}

// loadThisInstruction handles OpLoadThis Rx
func (c *Chunk) loadThisInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+1 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing register operand)\n", name))
		return offset + 1
	}
	reg := c.Code[offset+1]
	builder.WriteString(fmt.Sprintf("%-16s R%d\n", name, reg))
	return offset + 2
}

// newInstruction handles OpNew Rx ConstructorReg ArgCount Flags
func (c *Chunk) newInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}
	destReg := c.Code[offset+1]
	constructorReg := c.Code[offset+2]
	argCount := c.Code[offset+3]
	flags := c.Code[offset+4]
	inheritNewTarget := (flags & 0x01) != 0
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, Args %d, Inherit=%v\n", name, destReg, constructorReg, argCount, inheritNewTarget))
	return offset + 5 // Opcode + Rx + ConstructorReg + ArgCount + Flags
}

// spreadNewInstruction handles OpSpreadNew Rx ConstructorReg SpreadArgReg Flags
func (c *Chunk) spreadNewInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		return offset + 1
	}
	destReg := c.Code[offset+1]
	constructorReg := c.Code[offset+2]
	spreadArgReg := c.Code[offset+3]
	flags := c.Code[offset+4]
	inheritNewTarget := (flags & 0x01) != 0
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, R%d, Inherit=%v\n", name, destReg, constructorReg, spreadArgReg, inheritNewTarget))
	return offset + 5 // Opcode + Rx + ConstructorReg + SpreadArgReg + Flags
}

// spreadCallInstruction handles OpSpreadCall Rx, FuncReg, SpreadArgReg
func (c *Chunk) spreadCallInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+3 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	destReg := c.Code[offset+1]
	funcReg := c.Code[offset+2]
	spreadArgReg := c.Code[offset+3]
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, SpreadR%d\n", name, destReg, funcReg, spreadArgReg))
	return offset + 4 // Opcode + Rx + FuncReg + SpreadArgReg
}

// spreadCallMethodInstruction handles OpSpreadCallMethod Rx, FuncReg, ThisReg, SpreadArgReg
func (c *Chunk) spreadCallMethodInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+4 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+3 < len(c.Code) {
			return offset + 4
		}
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}
	destReg := c.Code[offset+1]
	funcReg := c.Code[offset+2]
	thisReg := c.Code[offset+3]
	spreadArgReg := c.Code[offset+4]
	builder.WriteString(fmt.Sprintf("%-16s R%d, R%d, R%d, SpreadR%d\n", name, destReg, funcReg, thisReg, spreadArgReg))
	return offset + 5 // Opcode + Rx + FuncReg + ThisReg + SpreadArgReg
}

// registerGlobalInstruction handles OpGetGlobal Rx, GlobalIdx(16bit)
func (c *Chunk) registerGlobalInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+3 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}

	reg := c.Code[offset+1]
	globalIdx := uint16(c.Code[offset+2])<<8 | uint16(c.Code[offset+3])

	builder.WriteString(fmt.Sprintf("%-16s R%d, GlobalIdx %d\n", name, reg, globalIdx))
	return offset + 4 // Opcode + Rx + GlobalIdx(2 bytes)
}

// globalRegisterInstruction handles OpSetGlobal GlobalIdx(16bit), Ry
func (c *Chunk) globalRegisterInstruction(builder *strings.Builder, name string, offset int) int {
	if offset+3 >= len(c.Code) {
		builder.WriteString(fmt.Sprintf("%s (missing operands)\n", name))
		if offset+2 < len(c.Code) {
			return offset + 3
		}
		if offset+1 < len(c.Code) {
			return offset + 2
		}
		return offset + 1
	}

	globalIdx := uint16(c.Code[offset+1])<<8 | uint16(c.Code[offset+2])
	regY := c.Code[offset+3]

	builder.WriteString(fmt.Sprintf("%-16s GlobalIdx %d, R%d\n", name, globalIdx, regY))
	return offset + 4 // Opcode + GlobalIdx(2 bytes) + Ry
}
