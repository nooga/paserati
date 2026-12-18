package vm

import (
	"fmt"
	"unsafe"
)

type FunctionObject struct {
	// SourceText is the function's source slice for Function.prototype.toString
	// (paserati#524); empty for functions without ECMAScript source.
	SourceText string
	Object
	Arity                int // Number of declared parameters (used for VM register allocation)
	Length               int // ECMAScript length property (params before first default, per spec)
	Variadic             bool
	Chunk                *Chunk
	Name                 string
	UpvalueCount         int
	RegisterSize         int
	IsGenerator          bool         // True for generator functions (function*)
	IsAsync              bool         // True for async functions
	IsArrowFunction      bool         // True for arrow functions (cannot be used as constructors)
	IsDerivedConstructor bool         // True for derived class constructors (must call super())
	IsClassConstructor   bool         // True for class constructors (calling without 'new' throws TypeError)
	IsMethod             bool         // True for functions defined with method syntax (object/class methods, accessors); they have no own "prototype" unless they are generators
	Properties           *PlainObject // For properties like .prototype (created lazily)
	Prototype            Value        // [[Prototype]] - the function's prototype (usually Function.prototype)
	subclassPrototype    Value        // Per-instance [[Prototype]] override when this function is a `new Sub()` instance of a Function subclass; Undefined = use the flag-based intrinsic
	HomeObject           Value        // [[HomeObject]] - object where method is defined (for super property access)
	HomeRealm            *Realm       // [[Realm]] - the realm where this function was created
	NameBindingRegister  int          // For named function expressions: register to initialize with closure (-1 if not used)

	// NumRegisterParams is how many of this function's parameters - named
	// parameters, then the rest parameter if present, in that order - are
	// bound to registers rather than spill slots (paserati#467). It counts
	// the register-bound *prefix* of that sequence: parameter i (0-indexed
	// over Arity named parameters, with the rest parameter counted as index
	// Arity when Variadic) lives in register i if i < NumRegisterParams,
	// otherwise in spillSlots[i-NumRegisterParams]. For every function whose
	// parameters fit in registers - the overwhelming majority - this equals
	// Arity (+1 if Variadic), so the "beyond NumRegisterParams" branch in
	// bindPositionalParams (call.go) is unreachable and this field is purely
	// bookkeeping. Set by NewFunction to that fully-register-bound default;
	// only the compiler's parameter-binding code (which alone can decide a
	// given parameter spilled) ever overrides it afterward.
	NumRegisterParams int

	// Deleted intrinsic property tracking - these are configurable:true so can be deleted
	DeletedName   bool // True if the 'name' property has been deleted
	DeletedLength bool // True if the 'length' property has been deleted

	// HasLocalCaptures indicates if any nested closure captures locals from this function.
	// When false, upvalue closing can be skipped entirely on return (major performance win).
	// Set at compile time when emitting OpClosure with CaptureFromRegister or CaptureFromSpill.
	// The runtime-tighter gate is CallFrame.openUpvalues != nil.
	HasLocalCaptures bool

	// cachedClosure is used to avoid per-call allocations when invoking TypeFunction values.
	// Most runtime calls should operate on TypeClosure, but some compilation paths may leave
	// no-capture functions as TypeFunction. In that case we can reuse this closure wrapper.
	cachedClosure *ClosureObject
}

type Upvalue struct {
	Location *Value
	Closed   Value
	// next links this upvalue into the owning CallFrame's open-upvalue list while
	// it is still open. Cleared when the upvalue is closed or unlinked.
	next *Upvalue
}

func (uv *Upvalue) Close() {
	if uv.Location != nil {
		uv.Closed = *uv.Location
		uv.Location = nil
	}
}

func (uv *Upvalue) Resolve() *Value {
	if uv.Location == nil {
		return &uv.Closed
	}
	return uv.Location
}

type ClosureObject struct {
	Object
	Fn                       *FunctionObject
	Upvalues                 []*Upvalue
	WithObjects              []Value      // Captured with-object stack from enclosing with statements
	PrivateEnv               *PrivateEnv  // Private environment of the class evaluations enclosing its creation
	CapturedThis             Value        // Captured 'this' for arrow functions (lexical this binding)
	CapturedThisCell         *thisCell    // Shared 'this' binding for an arrow created before super() - see this_cell.go
	CapturedSuperConstructor Value        // Captured super constructor for arrow functions with super() calls
	CapturedArguments        Value        // Captured 'arguments' for arrow functions (lexical arguments binding)
	CapturedNewTarget        Value        // Captured 'new.target' for arrow functions (lexical new.target binding)
	CapturedHomeObject       Value        // Captured [[HomeObject]] for arrow functions (for super property access)
	HomeObject               Value        // This method's [[HomeObject]]; Undefined falls back to Fn.HomeObject (#570)
	proto                    Value        // This closure's [[Prototype]]; see GetProto (#570)
	Properties               *PlainObject // Per-closure properties like .prototype (created lazily, shadows Fn.Properties)
	constructorFixed         bool         // True after we've fixed the constructor property to point to this closure
}

// NativeFunctionObject represents a native Go function callable from Paserati.
type NativeFunctionObject struct {
	Object
	Arity         int
	Variadic      bool
	Name          string
	Fn            func(args []Value) (Value, error)
	IsConstructor bool         // If true, can be used with 'new'; false by default for most native functions
	Properties    *PlainObject // Lazily created when user code sets properties on this function
	HomeRealm     *Realm       // [[Realm]] - the realm where this function was created
	DeletedName   bool         // True if the 'name' property has been deleted
	DeletedLength bool         // True if the 'length' property has been deleted

	// IterState is non-nil only on the built-in closure-based iterators'
	// `next` methods (array values/keys/entries, array-likes, arguments,
	// string). It lets the for-of fast path (OpIterFastCheck/OpFastIterNext)
	// recognize the intrinsic iterator and step it without a call or result
	// object, while sharing the same index state with manual next() calls.
	IterState *BuiltinIterState
}

// BoundNativeFunctionObject represents a native function bound to a 'this' value
type BoundNativeFunctionObject struct {
	Object
	ThisValue  Value
	NativeFunc *NativeFunctionObject
	Name       string
}

// BoundFunctionObject represents any function bound to a 'this' value and optional partial arguments
type BoundFunctionObject struct {
	Object
	OriginalFunction Value        // The function being bound (can be any callable type)
	BoundThis        Value        // The 'this' value to use when calling
	PartialArgs      []Value      // Arguments to prepend to call arguments
	Name             string       // For debugging/inspection
	Properties       *PlainObject // Per ECMAScript, bound functions can have properties
}

// NativeFunctionObjectWithProps represents a native function that can also have properties
// This is useful for constructors that need static methods (like String.fromCharCode)
type NativeFunctionObjectWithProps struct {
	Object
	Arity         int
	Variadic      bool
	Name          string
	Fn            func(args []Value) (Value, error)
	Properties    *PlainObject // Can have properties like static methods
	IsConstructor bool         // If true, can be used with 'new'; most built-in constructors set this to true
	HomeRealm     *Realm       // [[Realm]] - the realm where this function was created
	DeletedName   bool         // True if the 'name' property has been deleted
	DeletedLength bool         // True if the 'length' property has been deleted
}

// AsyncNativeFunctionObject represents a native function that can call bytecode functions
// This uses Go channels for async communication with the VM
type AsyncNativeFunctionObject struct {
	Object
	Arity    int
	Variadic bool
	Name     string
	// AsyncFn receives a VMCaller interface that can call bytecode functions
	AsyncFn func(caller VMCaller, args []Value) Value
}

// VMCaller provides an interface for native functions to call bytecode functions
type VMCaller interface {
	CallBytecode(fn Value, thisValue Value, args []Value) Value
}

func NewFunction(arity, length, upvalueCount, registerSize int, variadic bool, name string, chunk *Chunk, isGenerator bool, isAsync bool, isArrowFunction bool, hasLocalCaptures bool) Value {
	// Default to "every parameter (and the rest parameter, if any) is
	// register-bound" - true unless the compiler's own parameter-binding
	// code (the only place that can know a parameter spilled) overrides
	// NumRegisterParams afterward. See paserati#467.
	numRegisterParams := arity
	if variadic {
		numRegisterParams++
	}
	fnObj := &FunctionObject{
		Arity:               arity,
		Length:              length,
		Variadic:            variadic,
		Chunk:               chunk,
		Name:                name,
		UpvalueCount:        upvalueCount,
		RegisterSize:        registerSize,
		IsGenerator:         isGenerator,
		IsAsync:             isAsync,
		IsArrowFunction:     isArrowFunction,
		HasLocalCaptures:    hasLocalCaptures,
		NameBindingRegister: -1,  // Default: no name binding
		Properties:          nil, // Start with nil - create lazily
		NumRegisterParams:   numRegisterParams,
	}
	return Value{typ: TypeFunction, obj: unsafe.Pointer(fnObj)}
}

// NeedsParamSpillSlots reports whether calling fn requires the
// paserati#467 spill-slot path - i.e. whether any of its named parameters,
// or its rest parameter, live outside the register file. False (the fast,
// common case) for every function whose parameters fit in registers.
func (fn *FunctionObject) NeedsParamSpillSlots() bool {
	total := fn.Arity
	if fn.Variadic {
		total++
	}
	return fn.NumRegisterParams < total
}

// GetOrCreatePrototype lazily creates and returns the function's prototype property
func (fn *FunctionObject) GetOrCreatePrototype() Value {
	return fn.GetOrCreatePrototypeWithVM(nil)
}

// GetOrCreatePrototypeWithVM lazily creates and returns the function's prototype property,
// using the VM's prototypes for proper inheritance chain setup.
func (fn *FunctionObject) GetOrCreatePrototypeWithVM(vm *VM) Value {
	// Ensure Properties object exists
	if fn.Properties == nil {
		fn.Properties = newPropertiesTable()
	}

	// Check if prototype already exists
	if proto, exists := fn.Properties.GetOwn("prototype"); exists {
		return proto
	}

	// Determine the correct prototype parent based on function type
	var prototypeParent Value = DefaultObjectPrototype

	// When we have a VM, use the proper prototypes
	if vm != nil {
		if fn.IsAsync && fn.IsGenerator {
			// Async generator function's .prototype should inherit from AsyncGeneratorPrototype
			prototypeParent = vm.AsyncGeneratorPrototype
		} else if fn.IsGenerator {
			// Generator function's .prototype should inherit from GeneratorPrototype
			prototypeParent = vm.GeneratorPrototype
		} else {
			// Regular function's .prototype should inherit from Object.prototype
			// This ensures user-defined constructor prototypes have toString(), valueOf(), etc.
			prototypeParent = vm.ObjectPrototype
		}
	}

	// Create prototype lazily with the appropriate parent
	prototypeObj := NewObject(prototypeParent)
	// Per ECMAScript spec, function.prototype is: writable=true, enumerable=false, configurable=false
	// (This applies to both regular functions and generator functions)
	w, e, c := true, false, false
	fn.Properties.DefineOwnProperty("prototype", prototypeObj, &w, &e, &c)

	// Set constructor property on prototype (circular reference)
	// IMPORTANT: Generator and async generator function prototypes should NOT have a constructor property
	// per ECMAScript spec (they should be plain empty objects)
	// Per ECMAScript, constructor should be: writable=true, enumerable=false, configurable=true
	if prototypeObj.IsObject() && !fn.IsGenerator {
		protoPlain := prototypeObj.AsPlainObject()
		constructorVal := Value{typ: TypeFunction, obj: unsafe.Pointer(fn)}
		w, e, c := true, false, true // writable=true, enumerable=false, configurable=true
		protoPlain.DefineOwnProperty("constructor", constructorVal, &w, &e, &c)
	}

	return prototypeObj
}

func NewClosure(fn *FunctionObject, upvalues []*Upvalue) Value {
	if fn == nil {
		panic("Cannot create Closure with a nil FunctionObject")
	}
	if len(upvalues) != fn.UpvalueCount {
		panic(fmt.Sprintf("Incorrect number of upvalues provided for closure: expected %d, got %d", fn.UpvalueCount, len(upvalues)))
	}
	closureObj := &ClosureObject{
		Fn:       fn,
		Upvalues: upvalues,
	}
	return Value{typ: TypeClosure, obj: unsafe.Pointer(closureObj)}
}

// GetPrototypeWithVM returns the prototype to use for instances created with this closure.
// It first checks the closure's own Properties for a "prototype" property (set via assignment),
// then falls back to the underlying FunctionObject's prototype.
// IMPORTANT: When using the function's prototype, we update the constructor property to point
// to this closure, ensuring `new MyFunc().constructor === MyFunc` works correctly.
func (c *ClosureObject) GetPrototypeWithVM(vm *VM) Value {
	// First check closure's own properties (set via `Inner.prototype = proto`)
	if c.Properties != nil {
		if proto, exists := c.Properties.GetOwn("prototype"); exists {
			return proto
		}
	}
	// Each evaluation of a function declaration/expression creates a fresh
	// function object with its own .prototype (OrdinaryFunctionCreate +
	// MakeConstructor), so materialize it on the closure rather than on the
	// FunctionObject template every closure of this code shares (#767).
	// Class constructors build theirs at class-definition time on Fn.
	if c.Fn.hasIntrinsicPrototype() && !c.Fn.IsClassConstructor {
		if c.Properties == nil {
			c.Properties = newPropertiesTable()
		}
		var parent Value = DefaultObjectPrototype
		if vm != nil {
			switch {
			case c.Fn.IsAsync && c.Fn.IsGenerator:
				parent = vm.AsyncGeneratorPrototype
			case c.Fn.IsGenerator:
				parent = vm.GeneratorPrototype
			default:
				parent = vm.ObjectPrototype
			}
		}
		protoObj := NewObject(parent)
		w, e, cfg := true, false, false
		c.Properties.DefineOwnProperty("prototype", protoObj, &w, &e, &cfg)
		if !c.Fn.IsGenerator {
			cw, ce, cc := true, false, true
			protoObj.AsPlainObject().DefineOwnProperty("constructor", Value{typ: TypeClosure, obj: unsafe.Pointer(c)}, &cw, &ce, &cc)
		}
		c.constructorFixed = true
		return protoObj
	}
	// Fall back to the underlying function's prototype
	proto := c.Fn.GetOrCreatePrototypeWithVM(vm)

	// Fix the constructor property ONCE to point to this closure instead of the underlying function
	// This ensures `new MyFunc().constructor === MyFunc` works correctly
	if !c.constructorFixed && proto.IsObject() && !c.Fn.IsGenerator {
		protoObj := proto.AsPlainObject()
		// Create a closure value for this closure object
		closureVal := Value{typ: TypeClosure, obj: unsafe.Pointer(c)}
		w, e, cfg := true, false, true
		protoObj.DefineOwnProperty("constructor", closureVal, &w, &e, &cfg)
		c.constructorFixed = true
	}

	return proto
}

func NewNativeFunction(arity int, variadic bool, name string, fn func(args []Value) (Value, error)) Value {
	return Value{typ: TypeNativeFunction, obj: unsafe.Pointer(&NativeFunctionObject{
		Arity:    arity,
		Variadic: variadic,
		Name:     name,
		Fn:       fn,
	})}
}

// NewNativeConstructor creates a native function that can be used as a constructor.
// This is the same as NewNativeFunction but with IsConstructor set to true.
func NewNativeConstructor(arity int, variadic bool, name string, fn func(args []Value) (Value, error)) Value {
	return Value{typ: TypeNativeFunction, obj: unsafe.Pointer(&NativeFunctionObject{
		Arity:         arity,
		Variadic:      variadic,
		Name:          name,
		Fn:            fn,
		IsConstructor: true,
	})}
}

func NewNativeFunctionWithProps(arity int, variadic bool, name string, fn func(args []Value) (Value, error)) Value {
	props := NewObject(Undefined).AsPlainObject()
	return Value{typ: TypeNativeFunctionWithProps, obj: unsafe.Pointer(&NativeFunctionObjectWithProps{
		Arity:      arity,
		Variadic:   variadic,
		Name:       name,
		Fn:         fn,
		Properties: props,
	})}
}

// NewConstructorWithProps creates a native function with properties that can be used as a constructor.
// This is the same as NewNativeFunctionWithProps but with IsConstructor set to true.
func NewConstructorWithProps(arity int, variadic bool, name string, fn func(args []Value) (Value, error)) Value {
	props := NewObject(Undefined).AsPlainObject()
	return Value{typ: TypeNativeFunctionWithProps, obj: unsafe.Pointer(&NativeFunctionObjectWithProps{
		Arity:         arity,
		Variadic:      variadic,
		Name:          name,
		Fn:            fn,
		Properties:    props,
		IsConstructor: true,
	})}
}

func NewAsyncNativeFunction(arity int, variadic bool, name string, asyncFn func(caller VMCaller, args []Value) Value) Value {
	return Value{typ: TypeAsyncNativeFunction, obj: unsafe.Pointer(&AsyncNativeFunctionObject{
		Arity:    arity,
		Variadic: variadic,
		Name:     name,
		AsyncFn:  asyncFn,
	})}
}

func NewBoundFunction(originalFunction Value, boundThis Value, partialArgs []Value, name string) Value {
	// Copy partial args to avoid aliasing issues
	argsCopy := make([]Value, len(partialArgs))
	copy(argsCopy, partialArgs)

	return Value{typ: TypeBoundFunction, obj: unsafe.Pointer(&BoundFunctionObject{
		OriginalFunction: originalFunction,
		BoundThis:        boundThis,
		PartialArgs:      argsCopy,
		Name:             name,
		Properties:       NewObject(Undefined).AsPlainObject(),
	})}
}

// homeObject is the closure's [[HomeObject]]. MakeMethod sets it per closure:
// every evaluation of a method literal makes a new closure with its own home
// object, so the value on the shared FunctionObject template is only a
// fallback for closures that never went through a method definition (#570).
func (c *ClosureObject) homeObject() Value {
	if c.HomeObject.typ != TypeUndefined {
		return c.HomeObject
	}
	return c.Fn.HomeObject
}

// GetProto is the closure's [[Prototype]]. It is per closure: two classes
// made from the same class literal (e.g. by a factory) extend different
// bases, and Object.setPrototypeOf on one function must not move its
// siblings (#570). Internal wrapper closures that never had one set fall
// back to the shared FunctionObject's value.
func (c *ClosureObject) GetProto() Value {
	if c.proto.typ != TypeUndefined {
		return c.proto
	}
	return c.Fn.Prototype
}

// SetProto sets the closure's [[Prototype]]. The FunctionObject template is
// updated too, as the fallback for closures without their own.
func (c *ClosureObject) SetProto(v Value) {
	c.proto = v
	c.Fn.Prototype = v
}

// hasConstruct reports whether the function has a [[Construct]] internal
// method: class constructors and plain functions do; arrow functions,
// methods and accessors, generators and async functions do not.
func (f *FunctionObject) hasConstruct() bool {
	if f.IsClassConstructor {
		return true
	}
	return !f.IsArrowFunction && !f.IsMethod && !f.IsGenerator && !f.IsAsync
}

// notConstructorMessage is the TypeError text for `new f()` when f has no
// [[Construct]].
func (f *FunctionObject) notConstructorMessage(typeName string) string {
	if f.IsGenerator && !f.IsAsync {
		return "Generator functions cannot be used as constructors"
	}
	return typeName + " is not a constructor"
}

// hasIntrinsicPrototype reports whether the function owns a "prototype"
// property: constructors and generators do; arrow functions, plain async
// functions and methods do not.
func (f *FunctionObject) hasIntrinsicPrototype() bool {
	switch {
	case f.IsArrowFunction:
		return false
	case f.IsClassConstructor:
		return true
	case f.IsMethod && !f.IsGenerator:
		return false
	}
	return !f.IsAsync || f.IsGenerator
}
