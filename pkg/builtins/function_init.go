package builtins

import (
	"fmt"
	"math"
	"strings"
	"unicode"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// FunctionInitializer implements the Function builtin
type FunctionInitializer struct{}

func (f *FunctionInitializer) Name() string {
	return "Function"
}

func (f *FunctionInitializer) Priority() int {
	return PriorityFunction // Must be after Object but before others
}

func (f *FunctionInitializer) InitTypes(ctx *TypeContext) error {
	// Create Function.prototype type using fluent API
	functionProtoType := types.NewObjectType().
		WithProperty("length", types.Number). // Number of parameters (excluding rest and defaults after first optional)
		WithProperty("call", types.NewVariadicFunction([]types.Type{}, types.Any, &types.ArrayType{ElementType: types.Any})).
		WithProperty("apply", types.NewSimpleFunction([]types.Type{types.Any, types.Any}, types.Any)).
		WithProperty("bind", types.NewVariadicFunction([]types.Type{types.Any}, types.Any, &types.ArrayType{ElementType: types.Any})).
		WithProperty("toString", types.NewSimpleFunction([]types.Type{}, types.String)).
		WithProperty("arguments", types.Any).
		WithProperty("prototype", types.Any).
		WithReadOnlyProperty("name", types.String) // lib.es2015.core
	ctx.functionInterface = functionProtoType
	// caller: Function
	functionProtoType.WithProperty("caller", functionProtoType)
	if ctx.objectPrototype != nil {
		ctx.objectPrototype.WithProperty("constructor", functionProtoType)
	}
	if ctx.objectConstructor != nil {
		ctx.objectConstructor.WithProperty("freeze", freezeType(functionProtoType))
	}

	// Create Function constructor type using fluent API
	functionCtorType := types.NewObjectType().
		// Constructor is callable (Function constructor creates functions from strings)
		WithSimpleCallSignature([]types.Type{}, types.Any).                 // Function() -> function
		WithVariadicCallSignature([]types.Type{}, types.Any, types.String). // Function(...args, body) -> function
		// Static properties
		WithProperty("prototype", functionProtoType)

	// Define the constructor globally
	if err := ctx.DefineGlobal("Function", functionCtorType); err != nil {
		return err
	}

	// Store the prototype type for primitive "function"
	ctx.SetPrimitivePrototype("function", functionProtoType)

	// The Function interface: the members every function has.
	functionProtoType.DisplayName = "Function"
	functionProtoType.IsFunctionInterface = true
	if ctx.DefineTypeAlias != nil {
		if err := ctx.DefineTypeAlias("Function", functionProtoType); err != nil {
			return err
		}
	}

	return nil
}

func (f *FunctionInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	// Create Function.prototype as a callable function (per ECMAScript spec)
	// Function.prototype is a function that accepts any arguments and returns undefined
	functionProtoFn := vm.NewNativeFunctionWithProps(0, true, "", func(args []vm.Value) (vm.Value, error) {
		// Per spec: Function.prototype() returns undefined
		return vm.Undefined, nil
	})
	functionProtoObj := functionProtoFn.AsNativeFunctionWithProps()

	// Set prototype chain: Function.prototype.[[Prototype]] = Object.prototype
	functionProtoObj.Properties.SetPrototype(ctx.ObjectPrototype)

	// Capture home realm for cross-realm error throwing (ECMAScript §10.3.1 step 5-6)
	homeRealm := vmInstance.CurrentRealm()

	// Add prototype methods
	// Function.prototype.call
	callImpl := func(args []vm.Value) (vm.Value, error) {
		return functionPrototypeCallImpl(vmInstance, homeRealm, args)
	}
	functionProtoObj.Properties.SetOwnNonEnumerable("call", vm.NewNativeFunction(1, true, "call", callImpl))

	// Function.prototype.apply
	applyImpl := func(args []vm.Value) (vm.Value, error) {
		return functionPrototypeApplyImpl(vmInstance, homeRealm, args)
	}
	functionProtoObj.Properties.SetOwnNonEnumerable("apply", vm.NewNativeFunction(2, false, "apply", applyImpl))

	// Function.prototype.bind
	bindImpl := func(args []vm.Value) (vm.Value, error) {
		return functionPrototypeBindImpl(vmInstance, args)
	}
	functionProtoObj.Properties.SetOwnNonEnumerable("bind", vm.NewNativeFunction(1, true, "bind", bindImpl))

	// Function.prototype.toString
	toStringImpl := func(args []vm.Value) (vm.Value, error) {
		return functionPrototypeToStringImpl(vmInstance, args)
	}
	functionProtoObj.Properties.SetOwnNonEnumerable("toString", vm.NewNativeFunction(0, false, "toString", toStringImpl))

	// Function.prototype[Symbol.hasInstance] — ES2015 §19.2.3.6
	// Implements OrdinaryHasInstance (ES 7.3.21)
	hasInstanceImpl := func(args []vm.Value) (vm.Value, error) {
		thisFunc := vmInstance.GetThis()
		if len(args) == 0 {
			return vm.False, nil
		}
		return functionHasInstanceImpl(vmInstance, thisFunc, args[0])
	}
	hasInstanceFn := vm.NewNativeFunction(1, false, "[Symbol.hasInstance]", hasInstanceImpl)
	vmInstance.FunctionProtoHasInstance = hasInstanceFn
	w, eHI, cHI := false, false, false
	functionProtoObj.Properties.DefineOwnPropertyByKey(
		vm.NewSymbolKey(vmInstance.SymbolHasInstance), hasInstanceFn, &w, &eHI, &cHI,
	)

	// Per ECMAScript spec, Function.prototype has "caller" and "arguments" as
	// throwing accessor properties (non-enumerable, configurable).
	// Accessing these on strict mode functions throws TypeError.
	// Use a SINGLE %ThrowTypeError% function for all 4 accessor slots (spec identity requirement).
	throwTypeErrorFn := func(args []vm.Value) (vm.Value, error) {
		typeErrorCtor, exists := vmInstance.GetGlobal("TypeError")
		if exists && typeErrorCtor != vm.Undefined {
			errInstance, err := vmInstance.Call(typeErrorCtor, vm.Undefined, []vm.Value{vm.NewString("'caller', 'callee', and 'arguments' properties may not be accessed on strict mode functions or the arguments objects for calls to them")})
			if err == nil {
				return vm.Undefined, vmInstance.NewExceptionError(errInstance)
			}
		}
		return vm.Undefined, vmInstance.NewTypeError("'caller', 'callee', and 'arguments' properties may not be accessed on strict mode functions or the arguments objects for calls to them")
	}
	thrower := vm.NewNativeFunction(0, false, "ThrowTypeError", throwTypeErrorFn)
	e, c := false, true
	functionProtoObj.Properties.DefineAccessorProperty("caller", thrower, true, thrower, true, &e, &c)
	functionProtoObj.Properties.DefineAccessorProperty("arguments", thrower, true, thrower, true, &e, &c)

	// Create Function constructor (length=1 per spec)
	// Capture the realm at initialization time so functions created by this constructor
	// will have their HomeRealm set to the realm where the constructor was defined
	functionCtorRealm := vmInstance.CurrentRealm()
	functionCtor := vm.NewNativeFunction(1, true, "Function", func(args []vm.Value) (vm.Value, error) {
		return functionConstructorImpl(vmInstance, ctx.Driver, args, functionCtorRealm)
	})

	// Make it a proper constructor with static methods
	if functionCtor.Type() == vm.TypeNativeFunction {
		ctorObj := functionCtor.AsNativeFunction()
		// Convert to object with properties
		ctorWithProps := vm.NewConstructorWithProps(ctorObj.Arity, ctorObj.Variadic, ctorObj.Name, ctorObj.Fn)
		ctorPropsObj := ctorWithProps.AsNativeFunctionWithProps()

		// Add prototype property
		ctorPropsObj.Properties.DefineFixedProperty("prototype", functionProtoFn)

		functionCtor = ctorWithProps
	}

	// Set constructor property on prototype
	functionProtoObj.Properties.SetOwnNonEnumerable("constructor", functionCtor)

	// Store in VM - Function.prototype is now a callable
	vmInstance.FunctionPrototype = functionProtoFn

	// Create AsyncFunction constructor (not a global, but accessible via async function's constructor)
	// Capture the realm at initialization time for cross-realm support
	asyncFunctionCtorRealm := vmInstance.CurrentRealm()
	asyncFunctionCtor := vm.NewNativeFunction(1, true, "AsyncFunction", func(args []vm.Value) (vm.Value, error) {
		return asyncFunctionConstructorImpl(vmInstance, ctx.Driver, args, asyncFunctionCtorRealm)
	})

	// Make it a proper constructor with prototype
	// AsyncFunction.prototype is a plain object whose [[Prototype]] is Function.prototype
	asyncFunctionProto := vm.NewObject(functionProtoFn)
	asyncFunctionProtoObj := asyncFunctionProto.AsPlainObject()

	if asyncFunctionCtor.Type() == vm.TypeNativeFunction {
		ctorObj := asyncFunctionCtor.AsNativeFunction()
		ctorWithProps := vm.NewConstructorWithProps(ctorObj.Arity, ctorObj.Variadic, ctorObj.Name, ctorObj.Fn)
		ctorPropsObj := ctorWithProps.AsNativeFunctionWithProps()
		ctorPropsObj.Properties.DefineFixedProperty("prototype", asyncFunctionProto)
		// %AsyncFunction%'s [[Prototype]] is %Function%.
		ctorPropsObj.Properties.SetPrototype(functionCtor)
		asyncFunctionCtor = ctorWithProps

		// Set constructor property on AsyncFunction.prototype
		asyncFunctionProtoObj.SetOwnNonEnumerable("constructor", asyncFunctionCtor)
	}

	// Add AsyncFunction.prototype[@@toStringTag] = "AsyncFunction"
	// Per ECMAScript 25.7.3.4: writable: false, enumerable: false, configurable: true
	if vmInstance.SymbolToStringTag.Type() == vm.TypeSymbol {
		wFalse, eFalse, cTrue := false, false, true
		asyncFunctionProtoObj.DefineOwnPropertyByKey(
			vm.NewSymbolKey(vmInstance.SymbolToStringTag),
			vm.NewString("AsyncFunction"),
			&wFalse, &eFalse, &cTrue,
		)
	}

	// Store AsyncFunction constructor and prototype in VM
	vmInstance.AsyncFunctionConstructor = asyncFunctionCtor
	vmInstance.AsyncFunctionPrototype = asyncFunctionProto

	// Create %ThrowTypeError% intrinsic - singleton function that throws TypeError
	// Per ECMAScript spec, this is NOT extensible (unlike normal functions)
	// Used for strict mode arguments.callee and arguments.caller accessors
	throwTypeErrorRealm := vmInstance.CurrentRealm()
	throwTypeErrorFunc := vm.NewNativeFunction(0, false, "ThrowTypeError", func(args []vm.Value) (vm.Value, error) {
		// Returned, not thrown in-band: an in-band throw followed by a nil
		// error was lost by vm.Call (a getter invocation) and by a plain
		// call inside try, so strict arguments.callee read as undefined.
		return vm.Undefined, vmInstance.NewTypeErrorInRealm(throwTypeErrorRealm, "'caller', 'callee', and 'arguments' properties may not be accessed on strict mode functions or the arguments objects for calls to them")
	})
	// %ThrowTypeError% is anonymous ("name" is ""), and it is frozen: its
	// "length" and "name" are non-configurable and it is not extensible.
	throwTypeErrorFunc.AsNativeFunction().Name = ""
	if props := vm.EnsureOwnPropertiesTable(throwTypeErrorFunc); props != nil {
		f := false
		props.DefineOwnProperty("length", vm.IntegerValue(0), &f, &f, &f)
		props.DefineOwnProperty("name", vm.NewString(""), &f, &f, &f)
	}
	if _, err := objectFreezeWithVM(vmInstance, []vm.Value{throwTypeErrorFunc}); err != nil {
		return err
	}
	vmInstance.ThrowTypeErrorFunc = throwTypeErrorFunc
	// Function.prototype.caller/arguments use this same %ThrowTypeError%
	// (10.2.4 AddRestrictedFunctionProperties): one intrinsic, one identity.
	functionProtoObj.Properties.DefineAccessorProperty("caller", throwTypeErrorFunc, true, throwTypeErrorFunc, true, &e, &c)
	functionProtoObj.Properties.DefineAccessorProperty("arguments", throwTypeErrorFunc, true, throwTypeErrorFunc, true, &e, &c)

	// Define globally
	return ctx.DefineGlobal("Function", functionCtor)
}

// Implementation methods

func functionPrototypeCallImpl(vmInstance *vm.VM, homeRealm *vm.Realm, args []vm.Value) (vm.Value, error) {
	// Get 'this' function from VM context
	thisFunction := vmInstance.GetThis()

	if !thisFunction.IsCallable() {
		return vm.Undefined, vmInstance.NewTypeErrorInRealm(homeRealm, thisFunction.TypeName()+" is not a function")
	}

	// Extract thisArg and function arguments
	var thisArg vm.Value = vm.Undefined
	var functionArgs []vm.Value

	if len(args) > 0 {
		thisArg = args[0]
		functionArgs = args[1:]
	}

	// Use the unified Call method to handle all function types properly
	return vmInstance.Call(thisFunction, thisArg, functionArgs)
}

func functionPrototypeApplyImpl(vmInstance *vm.VM, homeRealm *vm.Realm, args []vm.Value) (vm.Value, error) {
	// Get 'this' function from VM context
	thisFunction := vmInstance.GetThis()

	if !thisFunction.IsCallable() {
		return vm.Undefined, vmInstance.NewTypeErrorInRealm(homeRealm, thisFunction.TypeName()+" is not a function")
	}

	// Extract thisArg and arguments array
	var thisArg vm.Value = vm.Undefined
	var functionArgs []vm.Value

	if len(args) > 0 {
		thisArg = args[0]
	}

	if len(args) > 1 {
		argsArray := args[1]
		// Per spec: if argArray is undefined or null, no args are passed
		if argsArray.IsUndefined() || argsArray.Type() == vm.TypeNull {
			// No arguments
		} else if argsArray.IsArray() {
			// Handle array
			arrayObj := argsArray.AsArray()
			functionArgs = make([]vm.Value, arrayObj.Length())
			for i := 0; i < arrayObj.Length(); i++ {
				functionArgs[i] = arrayObj.Get(i)
			}
		} else if argsArray.Type() == vm.TypeArguments {
			// Handle arguments object
			argsObj := argsArray.AsArguments()
			length := argsObj.Length()
			functionArgs = make([]vm.Value, length)
			for i := 0; i < length; i++ {
				functionArgs[i] = argsObj.Get(i)
			}
		} else if argsArray.IsObject() || argsArray.IsFunction() {
			// Handle any ECMAScript Object (plain objects, functions, maps, etc.)
			// Per spec: CreateListFromArrayLike works on any Object type
			// Use VM property access which handles all types generically
			// CreateListFromArrayLike: LengthOfArrayLike, then [[Get]] of
			// each index - accessors run and abrupt completions propagate.
			length, err := arrayLikeLength(vmInstance, argsArray)
			if err != nil {
				if err == ErrVMUnwinding {
					return vm.Undefined, nil
				}
				return vm.Undefined, err
			}
			if err := checkArrayCreateLength(vmInstance, length); err != nil {
				return vm.Undefined, err
			}
			functionArgs = make([]vm.Value, length)
			for i := 0; i < length; i++ {
				v, _, err := arrayLikeGet(vmInstance, argsArray, i)
				if err != nil {
					return vm.Undefined, err
				}
				functionArgs[i] = v
			}
		} else {
			// Per spec: CreateListFromArrayLike throws TypeError if arg is not an object
			return vm.Undefined, vmInstance.NewTypeErrorInRealm(homeRealm, "CreateListFromArrayLike called on non-object")
		}
	}

	// Use the unified Call method to handle all function types properly
	return vmInstance.Call(thisFunction, thisArg, functionArgs)
}

func functionPrototypeBindImpl(vmInstance *vm.VM, args []vm.Value) (vm.Value, error) {
	// Get 'this' from VM instead of first argument
	originalFunc := vmInstance.GetThis()

	if !originalFunc.IsCallable() {
		return vm.Undefined, vmInstance.NewTypeError(originalFunc.TypeName() + " is not a function")
	}

	var boundThis vm.Value = vm.Undefined
	var partialArgs []vm.Value

	if len(args) > 0 {
		boundThis = args[0]    // First argument is the 'this' value to bind to
		partialArgs = args[1:] // Remaining arguments are partial arguments
	}

	// BoundFunctionCreate, then steps 4-8 of Function.prototype.bind
	// (20.2.3.2): length from the target's own "length" when it is a Number,
	// name from its "name" when it is a String - both read with [[Get]], so
	// accessors and Proxy traps run and may throw.
	boundLength := 0.0
	lenDesc, err := objectGetOwnPropertyDescriptorWithVM(vmInstance, []vm.Value{originalFunc, vm.NewString("length")})
	if err != nil {
		return vm.Undefined, err
	}
	if lenDesc.Type() != vm.TypeUndefined {
		targetLen, err := vmInstance.GetProperty(originalFunc, "length")
		if err != nil {
			return vm.Undefined, err
		}
		if targetLen.IsNumber() {
			f := targetLen.ToFloat()
			switch {
			case math.IsInf(f, 1):
				boundLength = math.Inf(1)
			case math.IsInf(f, -1) || math.IsNaN(f):
				boundLength = 0
			default:
				boundLength = math.Max(math.Trunc(f)-float64(len(partialArgs)), 0)
			}
		}
	}
	targetName, err := vmInstance.GetProperty(originalFunc, "name")
	if err != nil {
		return vm.Undefined, err
	}
	functionName := "bound "
	if targetName.Type() == vm.TypeString {
		functionName += targetName.ToString()
	}

	// Create a bound function using the new BoundFunction type
	result := vm.NewBoundFunction(originalFunc, boundThis, partialArgs, functionName)

	// Per ECMAScript spec: set "length" and "name" as real own properties
	// with {writable: false, enumerable: false, configurable: true}
	bf := result.AsBoundFunction()
	w, e, c := false, false, true
	bf.Properties.DefineOwnProperty("length", vm.NumberValue(boundLength+0), &w, &e, &c)
	bf.Properties.DefineOwnProperty("name", vm.NewString(functionName), &w, &e, &c)

	return result, nil
}

func functionPrototypeToStringImpl(vmInstance *vm.VM, args []vm.Value) (vm.Value, error) {
	// Get 'this' function from VM context
	thisFunction := vmInstance.GetThis()

	// Per spec: throw TypeError if this is not callable.
	// Callable proxies are handled in the switch below.
	if !thisFunction.IsCallable() {
		return vm.Undefined, vmInstance.NewTypeError(thisFunction.TypeName() + " is not a function")
	}

	// Return a string representation of the function
	// Per NativeFunction syntax: "function" <space> [name] "(" ")" <space> "{" <space> "[native code]" <space> "}"
	switch thisFunction.Type() {
	case vm.TypeNativeFunction:
		name := thisFunction.AsNativeFunction().Name
		return vm.NewString(formatNativeFunctionString(name)), nil
	case vm.TypeNativeFunctionWithProps:
		name := thisFunction.AsNativeFunctionWithProps().Name
		return vm.NewString(formatNativeFunctionString(name)), nil
	case vm.TypeFunction:
		fn := thisFunction.AsFunction()
		// An ECMAScript function returns its source text (20.2.3.5 step 2,
		// paserati#524); NativeFunction syntax is for built-ins only.
		if fn.SourceText != "" {
			return vm.NewString(fn.SourceText), nil
		}
		return vm.NewString(formatNativeFunctionString(fn.Name)), nil
	case vm.TypeClosure:
		cl := thisFunction.AsClosure()
		name := ""
		if cl.Fn != nil {
			if cl.Fn.SourceText != "" {
				return vm.NewString(cl.Fn.SourceText), nil
			}
			name = cl.Fn.Name
		}
		return vm.NewString(formatNativeFunctionString(name)), nil
	case vm.TypeBoundFunction:
		// Per spec: bound functions use NativeFunction syntax with "function () { [native code] }"
		return vm.NewString("function () { [native code] }"), nil
	case vm.TypeProxy:
		// Per spec: callable proxies use NativeFunction syntax
		return vm.NewString("function () { [native code] }"), nil
	default:
		return vm.NewString("function () { [native code] }"), nil
	}
}

// isValidFunctionToStringName checks if a name is valid for Function.prototype.toString output.
// Private names (starting with #) and names containing special characters are not valid.
func isValidFunctionToStringName(name string) bool {
	if name == "" {
		return false
	}
	// Private names start with #
	if strings.HasPrefix(name, "#") {
		return false
	}
	// Check for characters that are not valid in identifiers
	for i, r := range name {
		if i == 0 {
			// First character must be letter, underscore, or dollar
			if !unicode.IsLetter(r) && r != '_' && r != '$' {
				return false
			}
		} else {
			// Subsequent characters: letter, digit, underscore, dollar, or space (for "get x"/"set x")
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '$' && r != ' ' {
				return false
			}
		}
	}
	return true
}

// formatNativeFunctionString formats a function name for toString output.
// Per spec: "function <name>() { [native code] }" or "function () { [native code] }" if name is invalid.
func formatNativeFunctionString(name string) string {
	if isValidFunctionToStringName(name) {
		return fmt.Sprintf("function %s() { [native code] }", name)
	}
	return "function () { [native code] }"
}

// compileDynamicFunctionSource parses and compiles the synthesized source for
// a Function()/AsyncFunction() constructor call. It contains any panic from
// the parser or compiler - e.g. an internal limit like register exhaustion
// hit by a large generated body (paserati#426 Symptom 2, seen compiling
// ajv's bundled meta-schema validator via `new Function(...)`) - as a
// catchable SyntaxError instead of letting it escape as a raw Go panic and
// crash the whole process. An internal engine limit should always surface as
// a normal error, never an uncaught panic.
func compileDynamicFunctionSource(vmInstance *vm.VM, driver interface{}, source string, constructorName string) (chunk *vm.Chunk, err error) {
	defer func() {
		if r := recover(); r != nil {
			chunk = nil
			err = vmInstance.NewSyntaxError(fmt.Sprintf("%s constructor: internal compiler error: %v", constructorName, r))
		}
	}()

	// Define interface for accessing compiler without state modification
	// Use CompileProgramAsScript which forces script mode (disallows import.meta)
	type driverInterface interface {
		CompileProgramAsScript(*parser.Program) (*vm.Chunk, []errors.PaseratiError)
	}

	d, ok := driver.(driverInterface)
	if !ok {
		return nil, vmInstance.NewSyntaxError(constructorName + " constructor - driver doesn't implement CompileProgramAsScript")
	}

	// Parse the source code
	lx := lexer.NewLexer(source)
	p := parser.NewParser(lx)
	// Per ECMA-262 20.2.1.1.1 CreateDynamicFunction, the body parses with the
	// FunctionBody goal - reject import/export declarations and import.meta.
	p.SetDisallowModuleSyntax(true)
	// The body is wrapped as `return (function ...)`, a top-level return.
	p.SetAllowTopLevelReturn(true)
	prog, parseErrs := p.ParseProgram()
	if len(parseErrs) > 0 {
		return nil, vmInstance.NewSyntaxError(parseErrs[0].Error())
	}

	// Compile the program as Script code (not Module) - import.meta not allowed
	c, compileErrs := d.CompileProgramAsScript(prog)
	if len(compileErrs) > 0 {
		return nil, vmInstance.NewSyntaxError(compileErrs[0].Error())
	}
	return c, nil
}

func functionConstructorImpl(vmInstance *vm.VM, driver interface{}, args []vm.Value, homeRealm *vm.Realm) (vm.Value, error) {
	newTarget := vmInstance.GetNewTarget() // before any call below can change it
	// The Function constructor has signature:
	// Function(param1, param2, ..., paramN, body)
	// Where all arguments are strings

	var params []string
	var body string

	// CreateDynamicFunction: ToString each parameter, then the body, in
	// order; the first exception propagates.
	for i, arg := range args {
		str, err := getStringValueWithVM(vmInstance, arg)
		if err != nil {
			if err == ErrVMUnwinding {
				return vm.Undefined, nil
			}
			return vm.Undefined, err
		}
		if i == len(args)-1 {
			body = str
		} else {
			params = append(params, str)
		}
	}

	// Construct the function source code as an IIFE that returns the function
	// This ensures it's evaluated as an expression
	// ECMAScript spec requires newlines between parameter strings and around body
	// to handle single-line comments (//) correctly
	var source string
	if len(params) == 0 {
		source = fmt.Sprintf("return (function() {\n%s\n});", body)
	} else {
		// Join parameters with commas
		// Per ECMAScript spec section 20.2.1.1: each parameter string is separated
		// by ',' but we need newlines to handle // comments within parameter strings
		paramStr := ""
		for i, param := range params {
			if i > 0 {
				paramStr += ","
			}
			paramStr += param
		}
		source = fmt.Sprintf("return (function(%s\n) {\n%s\n});", paramStr, body)
	}

	// We need access to the driver to compile this source code
	// IMPORTANT: We use CompileProgram instead of RunString to avoid corrupting
	// the parent compilation's state (EnableModuleMode, etc.)
	if driver == nil {
		return vm.Undefined, vmInstance.NewSyntaxError("Function constructor - driver is nil")
	}

	chunk, err := compileDynamicFunctionSource(vmInstance, driver, source, "Function")
	if err != nil {
		return vm.Undefined, err
	}

	if chunk == nil {
		return vm.Undefined, vmInstance.NewSyntaxError("compilation returned nil chunk")
	}

	// IMPORTANT: Don't execute the chunk! The compiled code is:
	//   return (function(...) { body });
	// This generates bytecode:
	//   OpLoadConst R1, Constant[0]  // Constant[0] is the function object
	//   OpReturn R1
	// We can skip execution and just return constants[0] directly.

	if len(chunk.Constants) == 0 {
		return vm.Undefined, vmInstance.NewTypeError("compiled Function() code has no constants")
	}

	// The first constant is the function object we created
	functionValue := chunk.Constants[0]

	// Verify it's actually a function
	if !functionValue.IsCallable() {
		return vm.Undefined, vmInstance.NewTypeError("Function() constant is not callable (got " + functionValue.TypeName() + ")")
	}

	// CreateDynamicFunction's source text (20.2.1.1.1 steps 17-19): the
	// function is compiled unnamed, but toString shows it as "anonymous"
	// with the parameter and body strings on their own lines (paserati#524).
	functionValue, err = finishDynamicFunction(vmInstance, functionValue, "function", "function anonymous("+strings.Join(params, ",")+"\n) {\n"+body+"\n}", homeRealm, newTarget)
	if err != nil {
		return vm.Undefined, err
	}
	return functionValue, nil
}

func asyncFunctionConstructorImpl(vmInstance *vm.VM, driver interface{}, args []vm.Value, homeRealm *vm.Realm) (vm.Value, error) {
	return createDynamicFunction(vmInstance, driver, args, homeRealm, "async function", "AsyncFunction")
}

// createDynamicFunction implements CreateDynamicFunction (20.2.1.1.1) for the
// AsyncFunction, GeneratorFunction and AsyncGeneratorFunction constructors:
// kind is the source prefix ("async function", "function*",
// "async function*") and ctorName the constructor's name for errors. The
// parameter and body strings are compiled as an unnamed function
// expression, and the result's source text is the spec's
// "<kind> anonymous(<params>\n) {\n<body>\n}" (paserati#524).
func createDynamicFunction(vmInstance *vm.VM, driver interface{}, args []vm.Value, homeRealm *vm.Realm, kind, ctorName string) (vm.Value, error) {
	newTarget := vmInstance.GetNewTarget() // before any call below can change it
	var params []string
	var body string
	if len(args) == 1 {
		body = vmInstance.ToPrimitive(args[0], "string").ToString()
	} else if len(args) > 1 {
		for i := 0; i < len(args)-1; i++ {
			params = append(params, vmInstance.ToPrimitive(args[i], "string").ToString())
		}
		body = vmInstance.ToPrimitive(args[len(args)-1], "string").ToString()
	}
	paramStr := strings.Join(params, ",")

	var source string
	if len(params) == 0 {
		source = fmt.Sprintf("return (%s() {\n%s\n});", kind, body)
	} else {
		source = fmt.Sprintf("return (%s(%s\n) {\n%s\n});", kind, paramStr, body)
	}

	if driver == nil {
		return vm.Undefined, vmInstance.NewSyntaxError(ctorName + " constructor - driver is nil")
	}
	chunk, err := compileDynamicFunctionSource(vmInstance, driver, source, ctorName)
	if err != nil {
		return vm.Undefined, err
	}
	if chunk == nil {
		return vm.Undefined, vmInstance.NewSyntaxError("compilation returned nil chunk")
	}
	if len(chunk.Constants) == 0 {
		return vm.Undefined, vmInstance.NewTypeError("compiled " + ctorName + "() code has no constants")
	}
	functionValue := chunk.Constants[0]
	if !functionValue.IsCallable() {
		return vm.Undefined, vmInstance.NewTypeError(ctorName + "() constant is not callable (got " + functionValue.TypeName() + ")")
	}
	functionValue, err = finishDynamicFunction(vmInstance, functionValue, kind, kind+" anonymous("+paramStr+"\n) {\n"+body+"\n}", homeRealm, newTarget)
	if err != nil {
		return vm.Undefined, err
	}
	return functionValue, nil
}

// finishDynamicFunction turns the function template the dynamic-function
// source compiled to into the function CreateDynamicFunction returns. The
// template is the unexecuted constant of `return (function ...)`, not a
// function value: it has no closure, [[Prototype]] or own properties, so it
// is wrapped in a closure here, the way OpClosure would (#114). kind is the
// source prefix ("function", "function*", "async function", ...).
func finishDynamicFunction(vmInstance *vm.VM, template vm.Value, kind, sourceText string, homeRealm *vm.Realm, newTarget vm.Value) (vm.Value, error) {
	if template.Type() != vm.TypeFunction {
		return template, nil
	}
	fnObj := template.AsFunction()
	fnObj.SourceText = sourceText
	fnObj.Name = "anonymous"
	if homeRealm == nil {
		homeRealm = vmInstance.CurrentRealm()
	}
	fnObj.HomeRealm = homeRealm

	closure := vm.NewClosure(fnObj, make([]*vm.Upvalue, fnObj.UpvalueCount))
	// The [[Prototype]] is the home realm's, by kind.
	var proto vm.Value
	switch kind {
	case "function*":
		proto = homeRealm.GeneratorFunctionPrototype
	case "async function*":
		proto = homeRealm.AsyncGeneratorFunctionPrototype
	case "async function":
		proto = homeRealm.AsyncFunctionPrototype
	default:
		proto = homeRealm.FunctionPrototype
	}
	if proto.IsUndefined() {
		proto = homeRealm.FunctionPrototype
	}
	// GetPrototypeFromConstructor(newTarget, ...): `class X extends Function`
	// and Reflect.construct pick the prototype from newTarget.
	if !newTarget.IsUndefined() {
		intrinsic := map[string]string{
			"function*":       "%GeneratorFunction.prototype%",
			"async function*": "%AsyncGeneratorFunction.prototype%",
			"async function":  "%AsyncFunction.prototype%",
		}[kind]
		if intrinsic == "" {
			intrinsic = "%FunctionPrototype%"
		}
		p, err := vmInstance.GetPrototypeFromConstructor(newTarget, intrinsic)
		if err != nil {
			return vm.Undefined, err
		}
		if p.IsObject() || p.IsCallable() {
			proto = p
		}
	}
	closure.AsClosure().SetProto(proto)
	return closure, nil
}

// installDynamicFunctionConstructor creates a constructor like %GeneratorFunction%
// whose .prototype is proto, and sets proto.constructor to it ({writable:
// false, enumerable: false, configurable: true}). These constructors aren't
// globals, only reachable as e.g. Object.getPrototypeOf(function*(){}).constructor;
// without them that lookup fell through to plain Function (paserati#524).
func installDynamicFunctionConstructor(ctx *RuntimeContext, proto *vm.PlainObject, kind, name string) {
	vmInstance := ctx.VM
	realm := vmInstance.CurrentRealm()
	ctor := vm.NewConstructorWithProps(1, true, name, func(args []vm.Value) (vm.Value, error) {
		return createDynamicFunction(vmInstance, ctx.Driver, args, realm, kind, name)
	})
	ctor.AsNativeFunctionWithProps().Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(proto))
	// Its [[Prototype]] is %Function%.
	if fp := vmInstance.FunctionPrototype; fp.Type() == vm.TypeNativeFunctionWithProps {
		if functionCtor, ok := fp.AsNativeFunctionWithProps().Properties.GetOwn("constructor"); ok && functionCtor.IsCallable() {
			ctor.AsNativeFunctionWithProps().Properties.SetPrototype(functionCtor)
		}
	}
	f, t := false, true
	proto.DefineOwnProperty("constructor", ctor, &f, &f, &t)
}

// functionHasInstanceImpl implements OrdinaryHasInstance (ES 7.3.21)
// Used by Function.prototype[Symbol.hasInstance]
func functionHasInstanceImpl(vmInstance *vm.VM, thisFunc vm.Value, arg vm.Value) (vm.Value, error) {
	// Step 1: If this is not callable, return false
	if !thisFunc.IsCallable() {
		return vm.False, nil
	}

	// Step 2: If this is a BoundFunction, recurse with target
	if thisFunc.Type() == vm.TypeBoundFunction {
		bf := thisFunc.AsBoundFunction()
		return functionHasInstanceImpl(vmInstance, bf.OriginalFunction, arg)
	}

	// Step 3: If arg is not an object, return false
	if !arg.IsObject() && !arg.IsCallable() && arg.Type() != vm.TypeArray {
		return vm.False, nil
	}

	// Step 4: Let P be ? Get(F, "prototype").
	// For TypeFunction/TypeClosure, use GetOrCreatePrototypeWithVM to ensure lazy creation
	var proto vm.Value
	switch thisFunc.Type() {
	case vm.TypeFunction:
		proto = thisFunc.AsFunction().GetOrCreatePrototypeWithVM(vmInstance)
	case vm.TypeClosure:
		proto = thisFunc.AsClosure().GetPrototypeWithVM(vmInstance)
	default:
		var err error
		proto, err = vmInstance.GetProperty(thisFunc, "prototype")
		if err != nil {
			return vm.Undefined, err
		}
	}

	// Step 5: If Type(P) is not Object, throw a TypeError exception.
	if !proto.IsObject() && !proto.IsCallable() && proto.Type() != vm.TypeArray {
		return vm.Undefined, vmInstance.NewTypeError("Function has non-object prototype '" + proto.TypeName() + "' in instanceof check")
	}

	// Step 6: Walk arg's prototype chain, matching the pattern used by OpInstanceof
	current, err := getPrototypeOfValue(vmInstance, arg)
	if err != nil {
		return vm.Undefined, err
	}
	for i := 0; i < 1000; i++ { // safety limit
		if current.Type() == vm.TypeNull || current.IsUndefined() {
			return vm.False, nil
		}
		if current.Equals(proto) {
			return vm.True, nil
		}
		// Walk up prototype chain
		current, err = getPrototypeOfValue(vmInstance, current)
		if err != nil {
			return vm.Undefined, err
		}
	}
	return vm.False, nil
}

// getPrototypeOfValue returns the [[Prototype]] of a value, similar to OpInstanceof's logic.
// For Proxy objects, it calls the getPrototypeOf trap which may throw.
func getPrototypeOfValue(vmInstance *vm.VM, val vm.Value) (vm.Value, error) {
	// Subclass-of-native instances carry a per-instance [[Prototype]] override
	// (e.g. `class S extends Int8Array {}`); honor it before the intrinsic.
	if override, ok := vmInstance.InstancePrototypeOverride(val); ok {
		return override, nil
	}
	switch val.Type() {
	case vm.TypeObject:
		return val.AsPlainObject().GetPrototype(), nil
	case vm.TypeDictObject:
		return val.AsDictObject().GetPrototype(), nil
	case vm.TypeArray:
		return vmInstance.ArrayPrototype, nil
	case vm.TypeRegExp:
		return vmInstance.RegExpPrototype, nil
	case vm.TypeMap:
		return vmInstance.MapPrototype, nil
	case vm.TypeSet:
		return vmInstance.SetPrototype, nil
	case vm.TypeArguments:
		return vmInstance.ObjectPrototype, nil
	case vm.TypePromise:
		return vmInstance.PromisePrototype, nil
	case vm.TypeFunction:
		fn := val.AsFunction()
		// An explicit [[Prototype]] (class heritage, Object.setPrototypeOf)
		// wins over the intrinsic default, as in Object.getPrototypeOf (#565).
		if p := fn.Prototype; p.Type() != vm.TypeNull && p.Type() != vm.TypeUndefined {
			return p, nil
		}
		if fn.IsAsync && fn.IsGenerator {
			return vmInstance.AsyncGeneratorFunctionPrototype, nil
		} else if fn.IsGenerator {
			return vmInstance.GeneratorFunctionPrototype, nil
		} else if fn.IsAsync {
			return vmInstance.AsyncFunctionPrototype, nil
		}
		return vmInstance.FunctionPrototype, nil
	case vm.TypeClosure:
		cl := val.AsClosure()
		if p := cl.GetProto(); p.Type() != vm.TypeNull && p.Type() != vm.TypeUndefined {
			return p, nil
		}
		if cl.Fn.IsAsync && cl.Fn.IsGenerator {
			return vmInstance.AsyncGeneratorFunctionPrototype, nil
		} else if cl.Fn.IsGenerator {
			return vmInstance.GeneratorFunctionPrototype, nil
		} else if cl.Fn.IsAsync {
			return vmInstance.AsyncFunctionPrototype, nil
		}
		return vmInstance.FunctionPrototype, nil
	case vm.TypeNativeFunctionWithProps:
		// Function.prototype itself has Object.prototype
		if val.Is(vmInstance.FunctionPrototype) {
			return vmInstance.ObjectPrototype, nil
		}
		// Built-ins default to Function.prototype unless one was set
		// explicitly (e.g. RangeError's is Error, TypedArray ctors' is %TypedArray%).
		if nfp := val.AsNativeFunctionWithProps(); nfp.Properties != nil {
			if p := nfp.Properties.GetPrototype(); p.Type() != vm.TypeUndefined && p.Type() != vm.TypeNull && p != vm.DefaultObjectPrototype {
				return p, nil
			}
		}
		return vmInstance.FunctionPrototype, nil
	case vm.TypeNativeFunction, vm.TypeBoundFunction:
		return vmInstance.FunctionPrototype, nil
	case vm.TypeGenerator:
		return vmInstance.GeneratorPrototype, nil
	case vm.TypeAsyncGenerator:
		return vmInstance.AsyncGeneratorPrototype, nil
	case vm.TypeArrayBuffer:
		return vmInstance.ArrayBufferPrototype, nil
	case vm.TypeSharedArrayBuffer:
		return vmInstance.SharedArrayBufferPrototype, nil
	case vm.TypeDataView:
		return vmInstance.DataViewPrototype, nil
	case vm.TypeTypedArray:
		return vmInstance.TypedArrayPrototypeForKind(val.AsTypedArray().GetElementType()), nil
	case vm.TypeWeakMap:
		return vmInstance.WeakMapPrototype, nil
	case vm.TypeWeakSet:
		return vmInstance.WeakSetPrototype, nil
	case vm.TypeWeakRef:
		return vmInstance.WeakRefPrototype, nil
	case vm.TypeFinalizationRegistry:
		return vmInstance.FinalizationRegistryPrototype, nil
	case vm.TypeProxy:
		proxy := val.AsProxy()
		if proxy.Revoked {
			return vm.Undefined, vmInstance.NewTypeError("Cannot perform 'getPrototypeOf' on a proxy that has been revoked")
		}
		handler := proxy.Handler()
		// GetMethod(handler, "getPrototypeOf") per spec: an inherited trap
		// counts, not just an own one - vmInstance.ProxyGetTrap (not a bare
		// handler.AsPlainObject().GetOwn("getPrototypeOf")) for the same
		// reason documented on its pkg/vm definition.
		trap, hasTrap := vmInstance.ProxyGetTrap(handler, "getPrototypeOf")
		if hasTrap && trap.IsCallable() {
			result, err := vmInstance.Call(trap, handler, []vm.Value{proxy.Target()})
			if err != nil {
				return vm.Undefined, err
			}
			if result.Type() != vm.TypeNull && !result.IsObject() {
				return vm.Undefined, vmInstance.NewTypeError("'getPrototypeOf' on proxy: trap returned neither object nor null")
			}
			return result, nil
		}
		// No trap — fall through to target's prototype
		return getPrototypeOfValue(vmInstance, proxy.Target())
	// Primitives
	case vm.TypeString:
		return vmInstance.StringPrototype, nil
	case vm.TypeFloatNumber, vm.TypeIntegerNumber:
		return vmInstance.NumberPrototype, nil
	case vm.TypeBoolean:
		return vmInstance.BooleanPrototype, nil
	case vm.TypeSymbol:
		return vmInstance.SymbolPrototype, nil
	default:
		return vm.Null, nil
	}
}
