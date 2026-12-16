package builtins

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// ErrorInitializer implements the Error constructor and Error.prototype
type ErrorInitializer struct{}

func (e *ErrorInitializer) Name() string {
	return "Error"
}

func (e *ErrorInitializer) Priority() int {
	return 20 // After basic types but before utility objects
}

func (e *ErrorInitializer) InitTypes(ctx *TypeContext) error {
	// Create Error.prototype type
	errorProtoType := types.NewObjectType().
		WithProperty("name", types.String).
		WithProperty("message", types.String).
		WithProperty("stack", types.String).
		WithProperty("toString", types.NewSimpleFunction([]types.Type{}, types.String))

	// Allow arbitrary properties on Error instances (common JS pattern: err.code, etc.)
	errorProtoType.Materialize()
	errorProtoType.IndexSignatures = append(errorProtoType.IndexSigs(), &types.IndexSignature{
		KeyType:    types.String,
		ValueType:  types.Any,
		Permissive: true, // FIXME: tsc's lib Error has no index signature
	})

	// Create Error constructor type
	errorCtorType := types.NewObjectType().
		// Constructor is callable with optional message parameter
		WithSimpleCallSignature([]types.Type{}, errorProtoType).
		WithSimpleCallSignature([]types.Type{types.String}, errorProtoType).
		WithSimpleCallSignature([]types.Type{types.String, types.Any}, errorProtoType).      // Error(msg, options)
		WithSimpleConstructSignature([]types.Type{}, errorProtoType).                        // new Error()
		WithSimpleConstructSignature([]types.Type{types.String}, errorProtoType).            // new Error(msg)
		WithSimpleConstructSignature([]types.Type{types.String, types.Any}, errorProtoType). // new Error(msg, options)
		WithProperty("isError", types.NewSimpleFunction([]types.Type{types.Any}, types.Boolean)).
		WithProperty("captureStackTrace", types.NewObjectType().
			WithSimpleCallSignature([]types.Type{types.Any}, types.Void).
			WithSimpleCallSignature([]types.Type{types.Any, types.Any}, types.Void)).
		WithProperty("stackTraceLimit", types.Number).
		WithProperty("prepareStackTrace", types.Any).
		WithProperty("prototype", errorProtoType)

	// Define the constructor globally
	return ctx.DefineGlobal("Error", errorCtorType)
}

func (e *ErrorInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	// Create Error.prototype object
	errorPrototype := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()

	// Set Error.prototype.name = "Error"
	errorPrototype.SetOwnNonEnumerable("name", vm.NewString("Error"))

	// Set Error.prototype.message = ""
	errorPrototype.SetOwnNonEnumerable("message", vm.NewString(""))

	// Error.prototype.toString()
	// Per ECMAScript spec: https://tc39.es/ecma262/#sec-error.prototype.tostring
	errorPrototype.SetOwnNonEnumerable("toString", vm.NewNativeFunction(0, false, "toString", func(args []vm.Value) (vm.Value, error) {
		// Get 'this' context from VM
		thisValue := vmInstance.GetThis()

		// Step 2: If Type(O) is not Object, throw a TypeError exception
		if !thisValue.IsObject() {
			return vm.Undefined, vmInstance.NewTypeError("Error.prototype.toString requires that 'this' be an Object")
		}

		// Default values
		name := "Error"
		message := ""

		// Get name and message properties
		if thisValue.Type() == vm.TypeObject {
			plainObj := thisValue.AsPlainObject()
			// Step 3-4: Get name property, default to "Error"
			if nameValue, exists := plainObj.Get("name"); exists {
				if nameValue.Type() == vm.TypeUndefined {
					name = "Error"
				} else {
					name = nameValue.ToString()
				}
			}
			// Step 5-6: Get message property, default to ""
			if messageValue, exists := plainObj.Get("message"); exists {
				if messageValue.Type() == vm.TypeUndefined {
					message = ""
				} else {
					message = messageValue.ToString()
				}
			}
		} else if thisValue.Type() == vm.TypeDictObject {
			dictObj := thisValue.AsDictObject()
			if nameValue, exists := dictObj.Get("name"); exists {
				if nameValue.Type() == vm.TypeUndefined {
					name = "Error"
				} else {
					name = nameValue.ToString()
				}
			}
			if messageValue, exists := dictObj.Get("message"); exists {
				if messageValue.Type() == vm.TypeUndefined {
					message = ""
				} else {
					message = messageValue.ToString()
				}
			}
		}

		// Step 7-9: Return formatted string
		// If name is "", return msg
		// If msg is "", return name
		// Otherwise return name + ": " + msg
		if name == "" {
			return vm.NewString(message), nil
		}
		if message == "" {
			return vm.NewString(name), nil
		}
		return vm.NewString(name + ": " + message), nil
	}))

	// Error constructor function (length is 1 per ECMAScript 19.5.1.1)
	errorConstructor := vm.NewNativeFunction(1, true, "Error", func(args []vm.Value) (vm.Value, error) {
		// Get message argument
		var message string
		hasMessage := false
		if len(args) > 0 && args[0].Type() != vm.TypeUndefined {
			message = args[0].ToString()
			hasMessage = true
		}

		// Create new Error instance
		errorInstance := vm.NewObject(vm.NewValueFromPlainObject(errorPrototype))
		errorInstancePtr := errorInstance.AsPlainObject()

		// Set [[ErrorData]] internal slot (used by Error.isError to distinguish real errors)
		errorInstancePtr.SetInternal("[[ErrorData]]", vm.Undefined)

		// Per spec, "name" lives only on the prototype: an instance has no own
		// "name" until user code assigns one, and that assignment must create
		// an ordinary enumerable own property (so it survives JSON.stringify).
		// "message" is installed via CreateNonEnumerableDataPropertyOrThrow,
		// and only when a message argument was actually supplied.
		if hasMessage {
			errorInstancePtr.SetOwnNonEnumerable("message", vm.NewString(message))
		}

		// Handle options parameter (ES2022 InstallErrorCause): new Error(message, { cause })
		if len(args) > 1 && args[1].IsObject() {
			options := args[1]
			// Per spec: If HasProperty(options, "cause") is true, install it
			causeVal, err := vmInstance.GetProperty(options, "cause")
			if err != nil {
				return vm.Undefined, err
			}
			// Check if cause property actually exists on options
			hasCause := false
			if options.Type() == vm.TypeObject {
				hasCause = options.AsPlainObject().HasOwn("cause")
			} else if options.Type() == vm.TypeDictObject {
				hasCause = options.AsDictObject().HasOwn("cause")
			}
			if hasCause || causeVal.Type() != vm.TypeUndefined {
				// Per spec: CreateNonEnumerableDataPropertyOrThrow(O, "cause", value)
				wTrue, eFalse, cTrue := true, false, true
				errorInstancePtr.DefineOwnProperty("cause", causeVal, &wTrue, &eFalse, &cTrue)
			}
		}

		// Capture stack trace at the time of Error creation, honoring
		// Error.stackTraceLimit / Error.prepareStackTrace if set (#492).
		stackValue, stackErr := vmInstance.CaptureStackValue(errorInstance)
		if stackErr != nil {
			return vm.Undefined, stackErr
		}
		errorInstancePtr.SetOwnNonEnumerable("stack", stackValue)

		return errorInstance, nil
	})

	// Make it a proper constructor with prototype property
	if errorConstructor.Type() == vm.TypeNativeFunction {
		ctorObj := errorConstructor.AsNativeFunction()
		// Convert to object with properties
		ctorWithProps := vm.NewConstructorWithProps(ctorObj.Arity, ctorObj.Variadic, ctorObj.Name, ctorObj.Fn)
		ctorPropsObj := ctorWithProps.AsNativeFunctionWithProps()

		// Add prototype property
		ctorPropsObj.Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(errorPrototype))

		// Add Error.isError static method (ES2024)
		ctorPropsObj.Properties.SetOwnNonEnumerable("isError", vm.NewNativeFunction(1, false, "isError", func(args []vm.Value) (vm.Value, error) {
			if len(args) == 0 {
				return vm.BooleanValue(false), nil
			}
			arg := args[0]
			// Check if the value has Error.prototype in its prototype chain
			return vm.BooleanValue(isErrorValue(vmInstance, arg)), nil
		}))

		// Add Error.captureStackTrace (V8/Node non-standard extension, #263).
		// Real code widely calls this unconditionally in its own error-handling
		// paths; without it, that code crashes with "undefined is not a
		// function" and masks whatever error it was trying to report.
		ctorPropsObj.Properties.SetOwnNonEnumerable("captureStackTrace", vm.NewNativeFunction(2, false, "captureStackTrace", func(args []vm.Value) (vm.Value, error) {
			if len(args) == 0 || !args[0].IsObject() {
				return vm.Undefined, vmInstance.NewTypeError("Error.captureStackTrace target must be an object")
			}
			target := args[0]

			// Optional constructorOpt: frames at or above it (i.e. its own call
			// and everything it called) are omitted from the captured trace,
			// matching V8 semantics. Anything that isn't a callable is just
			// ignored - no filtering happens, same as if it were omitted.
			var excludeFn *vm.FunctionObject
			if len(args) > 1 {
				switch ctorOpt := args[1]; ctorOpt.Type() {
				case vm.TypeClosure:
					excludeFn = ctorOpt.AsClosure().Fn
				case vm.TypeFunction:
					excludeFn = ctorOpt.AsFunction()
				}
			}

			stackValue, err := vmInstance.CaptureStackValueExcluding(target, excludeFn)
			if err != nil {
				return vm.Undefined, err
			}

			// Per real V8, "stack" is non-enumerable - including when
			// captureStackTrace is the one creating it (e.g. on a plain object
			// target that had no prior "stack" property at all). Go through
			// SetOwnNonEnumerable for a PlainObject target so a fresh property
			// gets the right attributes; fall back to the generic SetProperty
			// (which preserves an existing property's own attributes, and is
			// the best DictObject can do since it has no non-enumerable concept
			// at all) for anything else.
			if target.Type() == vm.TypeObject {
				target.AsPlainObject().SetOwnNonEnumerable("stack", stackValue)
			} else if err := vmInstance.SetProperty(target, "stack", stackValue); err != nil {
				return vm.Undefined, err
			}
			return vm.Undefined, nil
		}))

		// Add Error.stackTraceLimit and Error.prepareStackTrace (V8 Stack
		// Trace API, #492): ordinary writable/configurable data properties
		// that CaptureStackValue(Excluding) reads back on every capture, so
		// assigning to them from user code takes effect immediately - no
		// special accessor machinery needed.
		ctorPropsObj.Properties.SetOwnNonEnumerable("stackTraceLimit", vm.NumberValue(10))
		ctorPropsObj.Properties.SetOwnNonEnumerable("prepareStackTrace", vm.Undefined)

		errorConstructor = ctorWithProps
	}

	// Set constructor property on prototype
	errorPrototype.SetOwnNonEnumerable("constructor", errorConstructor)

	// Store in VM
	vmInstance.ErrorPrototype = vm.NewValueFromPlainObject(errorPrototype)
	vmInstance.ErrorConstructor = errorConstructor // For NativeError constructors to inherit from

	// Define globally
	return ctx.DefineGlobal("Error", errorConstructor)
}

// InitError creates and returns an ErrorInitializer
func InitError() BuiltinInitializer {
	return &ErrorInitializer{}
}

// EvalError
type EvalErrorInitializer struct{}

func (e *EvalErrorInitializer) Name() string  { return "EvalError" }
func (e *EvalErrorInitializer) Priority() int { return 22 }
func (e *EvalErrorInitializer) InitTypes(ctx *TypeContext) error {
	t := types.NewObjectType().WithSimpleCallSignature([]types.Type{}, types.Any).WithSimpleCallSignature([]types.Type{types.String}, types.Any).
		WithSimpleConstructSignature([]types.Type{}, types.Any).
		WithSimpleConstructSignature([]types.Type{types.String}, types.Any).
		WithProperty("captureStackTrace", types.NewObjectType().
			WithSimpleCallSignature([]types.Type{types.Any}, types.Void).
			WithSimpleCallSignature([]types.Type{types.Any, types.Any}, types.Void))
	return ctx.DefineGlobal("EvalError", t)
}
func (e *EvalErrorInitializer) InitRuntime(ctx *RuntimeContext) error {
	return initErrorSubclass(ctx, "EvalError")
}

// RangeError
type RangeErrorInitializer struct{}

func (e *RangeErrorInitializer) Name() string  { return "RangeError" }
func (e *RangeErrorInitializer) Priority() int { return 22 }
func (e *RangeErrorInitializer) InitTypes(ctx *TypeContext) error {
	t := types.NewObjectType().WithSimpleCallSignature([]types.Type{}, types.Any).WithSimpleCallSignature([]types.Type{types.String}, types.Any).
		WithSimpleConstructSignature([]types.Type{}, types.Any).
		WithSimpleConstructSignature([]types.Type{types.String}, types.Any).
		WithProperty("captureStackTrace", types.NewObjectType().
			WithSimpleCallSignature([]types.Type{types.Any}, types.Void).
			WithSimpleCallSignature([]types.Type{types.Any, types.Any}, types.Void))
	return ctx.DefineGlobal("RangeError", t)
}
func (e *RangeErrorInitializer) InitRuntime(ctx *RuntimeContext) error {
	return initErrorSubclass(ctx, "RangeError")
}

// URIError
type URIErrorInitializer struct{}

func (e *URIErrorInitializer) Name() string  { return "URIError" }
func (e *URIErrorInitializer) Priority() int { return 22 }
func (e *URIErrorInitializer) InitTypes(ctx *TypeContext) error {
	t := types.NewObjectType().WithSimpleCallSignature([]types.Type{}, types.Any).WithSimpleCallSignature([]types.Type{types.String}, types.Any).
		WithSimpleConstructSignature([]types.Type{}, types.Any).
		WithSimpleConstructSignature([]types.Type{types.String}, types.Any).
		WithProperty("captureStackTrace", types.NewObjectType().
			WithSimpleCallSignature([]types.Type{types.Any}, types.Void).
			WithSimpleCallSignature([]types.Type{types.Any, types.Any}, types.Void))
	return ctx.DefineGlobal("URIError", t)
}
func (e *URIErrorInitializer) InitRuntime(ctx *RuntimeContext) error {
	return initErrorSubclass(ctx, "URIError")
}

// AggregateError - used by Promise.any when all promises reject
type AggregateErrorInitializer struct{}

func (e *AggregateErrorInitializer) Name() string  { return "AggregateError" }
func (e *AggregateErrorInitializer) Priority() int { return 22 }
func (e *AggregateErrorInitializer) InitTypes(ctx *TypeContext) error {
	// AggregateError(errors, message?, options?)
	t := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{types.Any}, types.Any).
		WithSimpleCallSignature([]types.Type{types.Any, types.String}, types.Any).
		WithSimpleCallSignature([]types.Type{types.Any, types.String, types.Any}, types.Any).
		WithSimpleConstructSignature([]types.Type{types.Any}, types.Any).
		WithSimpleConstructSignature([]types.Type{types.Any, types.String}, types.Any).
		WithSimpleConstructSignature([]types.Type{types.Any, types.String, types.Any}, types.Any)
	return ctx.DefineGlobal("AggregateError", t)
}
func (e *AggregateErrorInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	// Create AggregateError.prototype inheriting from Error.prototype
	proto := vm.NewObject(vmInstance.ErrorPrototype).AsPlainObject()
	proto.SetOwnNonEnumerable("name", vm.NewString("AggregateError"))
	proto.SetOwnNonEnumerable("message", vm.NewString(""))

	// AggregateError constructor: AggregateError(errors, message?, options?)
	ctor := vm.NewNativeFunction(1, true, "AggregateError", func(args []vm.Value) (vm.Value, error) {
		// ES 20.5.7.1.1 AggregateError(errors, message, options), in spec
		// order: message (ToString may throw), cause, then the errors list.
		inst := vm.NewObject(vm.NewValueFromPlainObject(proto)).AsPlainObject()
		inst.SetInternal("[[ErrorData]]", vm.Undefined)
		// "name" lives only on the prototype (see Error constructor).
		if len(args) > 1 && args[1].Type() != vm.TypeUndefined {
			msgStr, msgErr := getStringValueWithVM(vmInstance, args[1])
			if msgErr != nil {
				if msgErr == ErrVMUnwinding {
					return vm.Undefined, nil
				}
				return vm.Undefined, msgErr
			}
			inst.SetOwnNonEnumerable("message", vm.NewString(msgStr))
		}
		stackValue, stackErr := vmInstance.CaptureStackValue(vm.NewValueFromPlainObject(inst))
		if stackErr != nil {
			return vm.Undefined, stackErr
		}
		inst.SetOwnNonEnumerable("stack", stackValue)

		// InstallErrorCause: options.cause, only when present.
		if len(args) > 2 && args[2].IsObject() && args[2].Type() == vm.TypeObject {
			optObj := args[2].AsPlainObject()
			if cause, hasCause := optObj.Get("cause"); hasCause {
				inst.SetOwnNonEnumerable("cause", cause)
			}
		}

		// errorsList = IterableToList(errors); "errors" is a fresh array,
		// installed as a non-enumerable own data property.
		var errorsArg vm.Value = vm.Undefined
		if len(args) > 0 {
			errorsArg = args[0]
		}
		errorsArray, err := vmInstance.IterableToArray(errorsArg)
		if err != nil {
			return vm.Undefined, err
		}
		if errorsArg.Type() == vm.TypeArray {
			// IterableToArray hands an array back as is; errors must be a copy.
			src := errorsArg.AsArray()
			elems := make([]vm.Value, src.Length())
			for i := range elems {
				elems[i] = src.Get(i)
			}
			errorsArray = vmInstance.NewArrayFromSlice(elems)
		}
		inst.SetOwnNonEnumerable("errors", errorsArray)

		return vm.NewValueFromPlainObject(inst), nil
	})

	if ctor.Type() == vm.TypeNativeFunction {
		nf := ctor.AsNativeFunction()
		withProps := vm.NewConstructorWithProps(nf.Arity, nf.Variadic, nf.Name, nf.Fn)
		ctorProps := withProps.AsNativeFunctionWithProps()
		ctorProps.Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(proto))

		if !vmInstance.ErrorConstructor.IsUndefined() {
			ctorProps.Properties.SetPrototype(vmInstance.ErrorConstructor)
		}

		proto.SetOwnNonEnumerable("constructor", withProps)

		// Store in realm for cross-realm access
		vmInstance.CurrentRealm().AggregateErrorPrototype = vm.NewValueFromPlainObject(proto)

		return ctx.DefineGlobal("AggregateError", withProps)
	}

	proto.SetOwnNonEnumerable("constructor", ctor)
	return ctx.DefineGlobal("AggregateError", ctor)
}

// SuppressedError - thrown by DisposableStack/AsyncDisposableStack (and the
// `using` statement) when disposing one resource throws while an earlier
// disposal's error is still pending; chains the two via "error"/"suppressed".
type SuppressedErrorInitializer struct{}

func (e *SuppressedErrorInitializer) Name() string  { return "SuppressedError" }
func (e *SuppressedErrorInitializer) Priority() int { return 23 }
func (e *SuppressedErrorInitializer) InitTypes(ctx *TypeContext) error {
	// SuppressedError(error, suppressed, message?)
	t := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{types.Any, types.Any}, types.Any).
		WithSimpleCallSignature([]types.Type{types.Any, types.Any, types.String}, types.Any).
		WithSimpleConstructSignature([]types.Type{types.Any, types.Any}, types.Any).
		WithSimpleConstructSignature([]types.Type{types.Any, types.Any, types.String}, types.Any)
	return ctx.DefineGlobal("SuppressedError", t)
}
func (e *SuppressedErrorInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	proto := vm.NewObject(vmInstance.ErrorPrototype).AsPlainObject()
	proto.SetOwnNonEnumerable("name", vm.NewString("SuppressedError"))
	proto.SetOwnNonEnumerable("message", vm.NewString(""))

	// SuppressedError(error, suppressed, message?) - length 3
	ctor := vm.NewNativeFunction(3, true, "SuppressedError", func(args []vm.Value) (vm.Value, error) {
		var errorArg, suppressedArg vm.Value = vm.Undefined, vm.Undefined
		if len(args) > 0 {
			errorArg = args[0]
		}
		if len(args) > 1 {
			suppressedArg = args[1]
		}

		// Per spec: OrdinaryCreateFromConstructor(newTarget, "%SuppressedError.prototype%")
		instProto := vm.NewValueFromPlainObject(proto)
		if newTarget := vmInstance.GetNewTarget(); !newTarget.IsUndefined() {
			candidate, gpfcErr := vmInstance.GetPrototypeFromConstructor(newTarget, "%SuppressedErrorPrototype%")
			if gpfcErr != nil {
				return vm.Undefined, gpfcErr
			}
			if candidate.IsObject() {
				instProto = candidate
			}
		}
		inst := vm.NewObject(instProto).AsPlainObject()
		inst.SetInternal("[[ErrorData]]", vm.Undefined)
		stackValue, stackErr := vmInstance.CaptureStackValue(vm.NewValueFromPlainObject(inst))
		if stackErr != nil {
			return vm.Undefined, stackErr
		}
		inst.SetOwnNonEnumerable("stack", stackValue)

		// Per spec: message is installed before error/suppressed, and only
		// when not undefined. Uses ToPrimitive("string") (via ToString) so a
		// custom toString()/valueOf() runs and any exception it throws
		// propagates instead of being silently stringified.
		if len(args) > 2 && args[2].Type() != vm.TypeUndefined {
			msgStr, msgErr := getStringValueWithVM(vmInstance, args[2])
			if msgErr != nil {
				if msgErr == ErrVMUnwinding {
					// The VM already has a pending exception from the thrown
					// toString()/valueOf(); returning nil here (instead of
					// the sentinel) lets that propagate instead of being
					// wrapped as a new "VM unwinding" error.
					return vm.Undefined, nil
				}
				return vm.Undefined, msgErr
			}
			inst.SetOwnNonEnumerable("message", vm.NewString(msgStr))
		}
		inst.SetOwnNonEnumerable("error", errorArg)
		inst.SetOwnNonEnumerable("suppressed", suppressedArg)

		return vm.NewValueFromPlainObject(inst), nil
	})

	if ctor.Type() == vm.TypeNativeFunction {
		nf := ctor.AsNativeFunction()
		withProps := vm.NewConstructorWithProps(nf.Arity, nf.Variadic, nf.Name, nf.Fn)
		ctorProps := withProps.AsNativeFunctionWithProps()
		ctorProps.Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(proto))

		if !vmInstance.ErrorConstructor.IsUndefined() {
			ctorProps.Properties.SetPrototype(vmInstance.ErrorConstructor)
		}

		proto.SetOwnNonEnumerable("constructor", withProps)

		if realm := vmInstance.CurrentRealm(); realm != nil {
			realm.SuppressedErrorPrototype = vm.NewValueFromPlainObject(proto)
		}

		return ctx.DefineGlobal("SuppressedError", withProps)
	}

	proto.SetOwnNonEnumerable("constructor", ctor)
	return ctx.DefineGlobal("SuppressedError", ctor)
}

// helper to initialize simple Error subclasses inheriting Error.prototype
func initErrorSubclass(ctx *RuntimeContext, name string) error {
	vmInstance := ctx.VM
	proto := vm.NewObject(vmInstance.ErrorPrototype).AsPlainObject()
	proto.SetOwnNonEnumerable("name", vm.NewString(name))
	// Per ECMAScript 19.5.6.3.2, NativeError.prototype.message is the empty string
	proto.SetOwnNonEnumerable("message", vm.NewString(""))
	// Per ECMAScript 19.5.6.2, NativeError constructors have length 1
	ctor := vm.NewNativeFunction(1, true, name, func(args []vm.Value) (vm.Value, error) {
		var message string
		hasMessage := false
		if len(args) > 0 && args[0].Type() != vm.TypeUndefined {
			message = args[0].ToString()
			hasMessage = true
		}

		// Per spec: OrdinaryCreateFromConstructor(newTarget, "%NativeErrorPrototype%")
		instProto := vm.NewValueFromPlainObject(proto)
		if newTarget := vmInstance.GetNewTarget(); !newTarget.IsUndefined() {
			candidate, gpfcErr := vmInstance.GetPrototypeFromConstructor(newTarget, "%"+name+"Prototype%")
			if gpfcErr != nil {
				return vm.Undefined, gpfcErr
			}
			if candidate.IsObject() {
				instProto = candidate
			}
		}
		inst := vm.NewObject(instProto).AsPlainObject()
		// Set [[ErrorData]] internal slot (used by Error.isError to distinguish real errors)
		inst.SetInternal("[[ErrorData]]", vm.Undefined)
		// "name" lives only on the prototype (see Error constructor).
		if hasMessage {
			inst.SetOwnNonEnumerable("message", vm.NewString(message))
		}
		stackValue, stackErr := vmInstance.CaptureStackValue(vm.NewValueFromPlainObject(inst))
		if stackErr != nil {
			return vm.Undefined, stackErr
		}
		inst.SetOwnNonEnumerable("stack", stackValue)

		// Per ECMAScript 20.5.8.1 InstallErrorCause:
		// If options is an Object and HasProperty(options, "cause") is true,
		// install the cause property
		if len(args) > 1 && args[1].IsObject() {
			if args[1].Type() == vm.TypeObject {
				optObj := args[1].AsPlainObject()
				if cause, hasCause := optObj.Get("cause"); hasCause {
					inst.SetOwnNonEnumerable("cause", cause)
				}
			}
		}

		return vm.NewValueFromPlainObject(inst), nil
	})
	if ctor.Type() == vm.TypeNativeFunction {
		nf := ctor.AsNativeFunction()
		withProps := vm.NewConstructorWithProps(nf.Arity, nf.Variadic, nf.Name, nf.Fn)
		ctorProps := withProps.AsNativeFunctionWithProps()
		ctorProps.Properties.DefineFixedProperty("prototype", vm.NewValueFromPlainObject(proto))

		// Per ECMAScript 19.5.6.2, the [[Prototype]] of a NativeError constructor is Error
		if !vmInstance.ErrorConstructor.IsUndefined() {
			ctorProps.Properties.SetPrototype(vmInstance.ErrorConstructor)
		}

		proto.SetOwnNonEnumerable("constructor", withProps)

		// Sync prototype to realm so GetPrototypeFromConstructor can find it
		protoVal := vm.NewValueFromPlainObject(proto)
		if realm := vmInstance.CurrentRealm(); realm != nil {
			switch name {
			case "EvalError":
				realm.EvalErrorPrototype = protoVal
			case "RangeError":
				realm.RangeErrorPrototype = protoVal
			case "URIError":
				realm.URIErrorPrototype = protoVal
			case "SyntaxError":
				realm.SyntaxErrorPrototype = protoVal
			}
		}

		return ctx.DefineGlobal(name, withProps)
	}
	proto.SetOwnNonEnumerable("constructor", ctor)
	return ctx.DefineGlobal(name, ctor)
}

// isErrorValue checks if a value has the [[ErrorData]] internal slot
// Per ECMAScript spec, Error.isError checks for [[ErrorData]], not prototype chain
func isErrorValue(vmInstance *vm.VM, val vm.Value) bool {
	// Must be an object-like value
	if !val.IsObject() {
		return false
	}

	// Check for [[ErrorData]] internal slot on the object itself
	if val.Type() == vm.TypeObject {
		po := val.AsPlainObject()
		_, hasErrorData := po.GetInternal("[[ErrorData]]")
		return hasErrorData
	}
	// A DictObject (module namespace, enum) never has [[ErrorData]].
	return false
}
