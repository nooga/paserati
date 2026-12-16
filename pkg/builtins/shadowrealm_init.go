package builtins

import (
	"math"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// ShadowRealm (TC39 proposal, stage 2.7): https://tc39.es/proposal-shadowrealm/
//
// A ShadowRealm owns a fresh realm with its own intrinsics and global object.
// Only primitives and callables cross its boundary; a callable is wrapped in
// a Wrapped Function Exotic Object whose [[Call]] runs the target in the
// target's realm, wrapping arguments in and the result out again, and turns
// any abrupt completion into a TypeError of the caller's realm.

type ShadowRealmInitializer struct{}

func (s *ShadowRealmInitializer) Name() string { return "ShadowRealm" }

func (s *ShadowRealmInitializer) Priority() int { return 1000 }

func (s *ShadowRealmInitializer) InitTypes(ctx *TypeContext) error {
	instance := types.NewObjectType().
		WithProperty("evaluate", types.NewSimpleFunction([]types.Type{types.String}, types.Any)).
		WithProperty("importValue", types.NewSimpleFunction([]types.Type{types.String, types.String}, types.Any))
	ctor := types.NewObjectType().
		WithSimpleCallSignature([]types.Type{}, instance).
		WithSimpleConstructSignature([]types.Type{}, instance).
		WithProperty("prototype", instance)
	if err := ctx.DefineGlobal("ShadowRealm", ctor); err != nil {
		return err
	}
	return ctx.DefineTypeAlias("ShadowRealm", instance)
}

// shadowRealmSlots is the [[ShadowRealm]] internal slot of an instance.
type shadowRealmSlots struct {
	realm *vm.Realm
}

type shadowRealmDriver interface {
	InitializeRealmBuiltins(*vm.Realm, []BuiltinInitializer) error
	IndirectEvalCode(code string) (vm.Value, []error)
}

func (s *ShadowRealmInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM
	homeRealm := vmInstance.CurrentRealm()

	proto := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()

	thisRealm := func(method string) (*vm.Realm, error) {
		this := vmInstance.GetThis()
		if this.Type() == vm.TypeObject {
			if slots, ok := this.AsPlainObject().InternalSlots().(*shadowRealmSlots); ok {
				return slots.realm, nil
			}
		}
		return nil, vmInstance.NewTypeErrorInRealm(homeRealm, "ShadowRealm.prototype."+method+" called on incompatible receiver")
	}

	evaluate := vm.NewNativeFunction(1, false, "evaluate", func(args []vm.Value) (vm.Value, error) {
		evalRealm, err := thisRealm("evaluate")
		if err != nil {
			return vm.Undefined, err
		}
		source := vm.Undefined
		if len(args) > 0 {
			source = args[0]
		}
		if source.Type() != vm.TypeString {
			return vm.Undefined, vmInstance.NewTypeErrorInRealm(homeRealm, "ShadowRealm.prototype.evaluate: source text must be a string")
		}
		return performShadowRealmEval(ctx, source.ToString(), homeRealm, evalRealm)
	})
	defineMethod(proto, "evaluate", evaluate)

	importValue := vm.NewNativeFunction(2, false, "importValue", func(args []vm.Value) (vm.Value, error) {
		evalRealm, err := thisRealm("importValue")
		if err != nil {
			return vm.Undefined, err
		}
		specifier, exportName := vm.Undefined, vm.Undefined
		if len(args) > 0 {
			specifier = args[0]
		}
		if len(args) > 1 {
			exportName = args[1]
		}
		specifierString, err := shadowRealmToString(vmInstance, specifier)
		if err != nil {
			return vm.Undefined, err
		}
		if exportName.Type() != vm.TypeString {
			return vm.Undefined, vmInstance.NewTypeErrorInRealm(homeRealm, "ShadowRealm.prototype.importValue: export name must be a string")
		}
		return shadowRealmImportValue(vmInstance, specifierString, exportName.ToString(), homeRealm, evalRealm), nil
	})
	defineMethod(proto, "importValue", importValue)

	if vmInstance.SymbolToStringTag.Type() == vm.TypeSymbol {
		f, t := false, true
		proto.DefineOwnPropertyByKey(vm.NewSymbolKey(vmInstance.SymbolToStringTag), vm.NewString("ShadowRealm"), &f, &f, &t)
	}

	ctor := vm.NewConstructorWithProps(0, false, "ShadowRealm", func(args []vm.Value) (vm.Value, error) {
		newTarget := vmInstance.GetNewTarget()
		if newTarget.Type() == vm.TypeUndefined {
			return vm.Undefined, vmInstance.NewTypeErrorInRealm(homeRealm, "Constructor ShadowRealm requires 'new'")
		}
		instanceProto, err := vmInstance.GetPrototypeFromConstructor(newTarget, "%ShadowRealm.prototype%")
		if err != nil {
			return vm.Undefined, err
		}
		if !instanceProto.IsObject() {
			instanceProto = vm.NewValueFromPlainObject(proto)
		}
		driver, ok := ctx.Driver.(shadowRealmDriver)
		if !ok {
			return vm.Undefined, vmInstance.NewTypeErrorInRealm(homeRealm, "ShadowRealm is not supported by this host")
		}
		realm := vmInstance.CreateRealm()
		if err := driver.InitializeRealmBuiltins(realm, GetStandardInitializers()); err != nil {
			return vm.Undefined, err
		}
		obj := vm.NewObject(instanceProto).AsPlainObject()
		obj.SetInternalSlots(&shadowRealmSlots{realm: realm})
		return vm.NewValueFromPlainObject(obj), nil
	})
	ctorProps := ctor.AsNativeFunctionWithProps()
	ctorProps.HomeRealm = homeRealm
	{
		f := false
		ctorProps.Properties.DefineOwnProperty("prototype", vm.NewValueFromPlainObject(proto), &f, &f, &f)
	}
	defineMethod(proto, "constructor", ctor)

	return ctx.DefineGlobal("ShadowRealm", ctor)
}

// defineMethod installs a writable, configurable, non-enumerable property.
func defineMethod(obj *vm.PlainObject, name string, value vm.Value) {
	t, f := true, false
	obj.DefineOwnProperty(name, value, &t, &f, &t)
}

// shadowRealmToString is ToString for importValue's specifier: it may run
// user code and its abrupt completion propagates unchanged.
func shadowRealmToString(vmInstance *vm.VM, v vm.Value) (string, error) {
	if v.Type() == vm.TypeSymbol {
		return "", vmInstance.NewTypeError("Cannot convert a Symbol value to a string")
	}
	if v.IsObject() || v.IsCallable() {
		stringCtor, _ := vmInstance.GetGlobal("String")
		str, err := vmInstance.Call(stringCtor, vm.Undefined, []vm.Value{v})
		if err != nil {
			return "", err
		}
		return str.ToString(), nil
	}
	return v.ToString(), nil
}

// performShadowRealmEval is PerformShadowRealmEval: the source is parsed as a
// Script and evaluated in evalRealm like an indirect eval (var declarations
// land on that realm's global object, lexical ones stay local); a parse
// failure is a SyntaxError and any other abrupt completion a TypeError, both
// from the caller's realm. The completion value is wrapped for callerRealm.
func performShadowRealmEval(ctx *RuntimeContext, source string, callerRealm, evalRealm *vm.Realm) (vm.Value, error) {
	vmInstance := ctx.VM
	driver, ok := ctx.Driver.(shadowRealmDriver)
	if !ok {
		return vm.Undefined, vmInstance.NewTypeErrorInRealm(callerRealm, "ShadowRealm is not supported by this host")
	}
	var result vm.Value
	var errs []error
	var thrown vm.Value
	threw := false
	vmInstance.WithRealm(evalRealm, func() {
		_, thrown, threw = vmInstance.CallCatchingException(func() (vm.Value, error) {
			result, errs = driver.IndirectEvalCode(source)
			return vm.Undefined, nil
		})
	})
	if threw {
		return vm.Undefined, shadowRealmTypeError(vmInstance, callerRealm, "ShadowRealm.prototype.evaluate: evaluation threw", thrown)
	}
	if len(errs) > 0 {
		if unwrapper, ok := errs[0].(interface{ Unwrap() error }); ok {
			if cause := unwrapper.Unwrap(); cause != nil {
				if exc, ok := cause.(vm.ExceptionError); ok {
					return vm.Undefined, shadowRealmTypeError(vmInstance, callerRealm, "ShadowRealm.prototype.evaluate: evaluation threw", exc.GetExceptionValue())
				}
			}
		}
		if exc, ok := errs[0].(vm.ExceptionError); ok {
			return vm.Undefined, shadowRealmTypeError(vmInstance, callerRealm, "ShadowRealm.prototype.evaluate: evaluation threw", exc.GetExceptionValue())
		}
		return vm.Undefined, newErrorInRealm(vmInstance, callerRealm, "SyntaxError", errs[0].Error())
	}
	return getWrappedValue(vmInstance, callerRealm, result)
}

// shadowRealmTypeError builds the TypeError a boundary crossing throws for an
// abrupt completion on the other side. The original value never crosses; at
// most its message is copied, when that can be read without running code.
func shadowRealmTypeError(vmInstance *vm.VM, realm *vm.Realm, prefix string, thrown vm.Value) error {
	msg := prefix
	if thrown.Type() == vm.TypeObject {
		if m, ok := thrown.AsPlainObject().GetOwn("message"); ok && m.Type() == vm.TypeString {
			msg += ": " + m.ToString()
		}
	} else if thrown.Type() == vm.TypeString {
		msg += ": " + thrown.ToString()
	}
	return vmInstance.NewTypeErrorInRealm(realm, msg)
}

// newErrorInRealm constructs a native error of the named kind from realm.
func newErrorInRealm(vmInstance *vm.VM, realm *vm.Realm, kind, message string) error {
	var err error
	vmInstance.WithRealm(realm, func() {
		switch kind {
		case "SyntaxError":
			err = vmInstance.NewSyntaxError(message)
		default:
			err = vmInstance.NewTypeError(message)
		}
	})
	return err
}

// getWrappedValue is GetWrappedValue(callerRealm, value).
func getWrappedValue(vmInstance *vm.VM, callerRealm *vm.Realm, value vm.Value) (vm.Value, error) {
	return getWrappedValueErrIn(vmInstance, callerRealm, callerRealm, value)
}

// getWrappedValueErrIn is GetWrappedValue(callerRealm, value) run by a
// function of errRealm, whose TypeError a non-callable object raises (a
// wrapped function wraps its arguments into the target's realm, but the
// running execution context is still the wrapped function's own).
func getWrappedValueErrIn(vmInstance *vm.VM, callerRealm, errRealm *vm.Realm, value vm.Value) (vm.Value, error) {
	if value.IsCallable() {
		return wrappedFunctionCreate(vmInstance, callerRealm, value)
	}
	if value.IsObject() {
		return vm.Undefined, vmInstance.NewTypeErrorInRealm(errRealm, "ShadowRealm: only primitives and callables can cross the realm boundary")
	}
	return value, nil
}

// wrappedFunctionCreate is WrappedFunctionCreate(callerRealm, target).
func wrappedFunctionCreate(vmInstance *vm.VM, callerRealm *vm.Realm, target vm.Value) (vm.Value, error) {
	wrapped := vm.NewNativeFunctionWithProps(0, false, "", func(args []vm.Value) (vm.Value, error) {
		thisArgument := vmInstance.GetThis()
		return wrappedFunctionCall(vmInstance, callerRealm, target, thisArgument, args)
	})
	nfp := wrapped.AsNativeFunctionWithProps()
	nfp.HomeRealm = callerRealm
	nfp.Properties.SetPrototype(callerRealm.FunctionPrototype)

	// CopyNameAndLength(wrapped, target); any abrupt completion becomes a
	// TypeError of the caller's realm.
	_, thrown, threw := vmInstance.CallCatchingException(func() (vm.Value, error) {
		return vm.Undefined, copyNameAndLength(vmInstance, nfp, target)
	})
	if threw {
		return vm.Undefined, shadowRealmTypeError(vmInstance, callerRealm, "ShadowRealm: cannot wrap function", thrown)
	}
	return wrapped, nil
}

// copyNameAndLength is CopyNameAndLength(F, Target, prefix=undefined, argCount=0).
func copyNameAndLength(vmInstance *vm.VM, f *vm.NativeFunctionObjectWithProps, target vm.Value) error {
	L := 0.0
	hasLength, err := shadowRealmHasOwn(vmInstance, target, "length")
	if err != nil {
		return err
	}
	if hasLength {
		targetLen, err := vmInstance.GetProperty(target, "length")
		if err != nil {
			return err
		}
		if targetLen.IsNumber() {
			n := targetLen.ToFloat()
			switch {
			case math.IsInf(n, 1):
				L = math.Inf(1)
			case math.IsInf(n, -1):
				L = 0
			case math.IsNaN(n):
				L = 0
			default:
				L = math.Max(math.Trunc(n), 0)
			}
		}
	}
	f.Arity = 0
	fls, tru := false, true
	f.Properties.DefineOwnProperty("length", vm.NumberValue(L), &fls, &fls, &tru)

	targetName, err := vmInstance.GetProperty(target, "name")
	if err != nil {
		return err
	}
	name := ""
	if targetName.Type() == vm.TypeString {
		name = targetName.ToString()
	}
	f.Name = name
	f.Properties.DefineOwnProperty("name", vm.NewString(name), &fls, &fls, &tru)
	return nil
}

// wrappedFunctionCall is the [[Call]] of a Wrapped Function Exotic Object.
func wrappedFunctionCall(vmInstance *vm.VM, callerRealm *vm.Realm, target, thisArgument vm.Value, args []vm.Value) (vm.Value, error) {
	targetRealm, err := vmInstance.GetFunctionRealm(target)
	if err != nil {
		return vm.Undefined, shadowRealmTypeError(vmInstance, callerRealm, "ShadowRealm: wrapped function target is not callable", vm.Undefined)
	}
	if targetRealm == nil {
		targetRealm = vmInstance.CurrentRealm()
	}
	wrappedArgs := make([]vm.Value, len(args))
	for i, a := range args {
		w, err := getWrappedValueErrIn(vmInstance, targetRealm, callerRealm, a)
		if err != nil {
			return vm.Undefined, err
		}
		wrappedArgs[i] = w
	}
	wrappedThis, err := getWrappedValueErrIn(vmInstance, targetRealm, callerRealm, thisArgument)
	if err != nil {
		return vm.Undefined, err
	}
	var result vm.Value
	var thrown vm.Value
	threw := false
	vmInstance.WithRealm(targetRealm, func() {
		result, thrown, threw = vmInstance.CallCatchingException(func() (vm.Value, error) {
			return vmInstance.Call(target, wrappedThis, wrappedArgs)
		})
	})
	if threw {
		return vm.Undefined, shadowRealmTypeError(vmInstance, callerRealm, "ShadowRealm: wrapped function threw", thrown)
	}
	return getWrappedValue(vmInstance, callerRealm, result)
}

// shadowRealmImportValue is ShadowRealmImportValue: the module is imported in
// evalRealm and the named export, wrapped, settles a promise of callerRealm.
func shadowRealmImportValue(vmInstance *vm.VM, specifier, exportName string, callerRealm, evalRealm *vm.Realm) vm.Value {
	var promiseVal vm.Value
	var promise *vm.PromiseObject
	vmInstance.WithRealm(callerRealm, func() {
		promiseVal, promise = vmInstance.NewPromiseInCurrentRealm()
	})
	rejectTypeError := func(msg string, thrown vm.Value) {
		err := shadowRealmTypeError(vmInstance, callerRealm, msg, thrown)
		if ee, ok := err.(vm.ExceptionError); ok {
			vmInstance.RejectPromise(promise, ee.GetExceptionValue())
			return
		}
		vmInstance.RejectPromise(promise, vm.NewString(err.Error()))
	}
	modulePath := vmInstance.CallerModulePath()
	var innerPromise vm.Value
	vmInstance.WithRealm(evalRealm, func() {
		innerPromise = vmInstance.ImportModule(specifier, modulePath)
	})
	onFulfilled := func(namespace vm.Value) {
		var exported vm.Value
		found := false
		vmInstance.WithRealm(evalRealm, func() {
			_, _, _ = vmInstance.CallCatchingException(func() (vm.Value, error) {
				has, err := shadowRealmHasOwn(vmInstance, namespace, exportName)
				if err != nil || !has {
					return vm.Undefined, err
				}
				v, err := vmInstance.GetProperty(namespace, exportName)
				if err != nil {
					return vm.Undefined, err
				}
				exported, found = v, true
				return vm.Undefined, nil
			})
		})
		if !found {
			rejectTypeError("ShadowRealm.prototype.importValue: module has no export named '"+exportName+"'", vm.Undefined)
			return
		}
		wrapped, err := getWrappedValue(vmInstance, callerRealm, exported)
		if err != nil {
			if ee, ok := err.(vm.ExceptionError); ok {
				vmInstance.RejectPromise(promise, ee.GetExceptionValue())
			} else {
				vmInstance.RejectPromise(promise, vm.NewString(err.Error()))
			}
			return
		}
		vmInstance.ResolvePromise(promise, wrapped)
	}
	onRejected := func(reason vm.Value) {
		rejectTypeError("ShadowRealm.prototype.importValue: import failed", reason)
	}
	if p := innerPromise.AsPromise(); p != nil {
		switch p.State {
		case vm.PromiseFulfilled:
			onFulfilled(p.Result)
			return promiseVal
		case vm.PromiseRejected:
			onRejected(p.Result)
			return promiseVal
		}
	}
	vmInstance.AddPromiseReaction(innerPromise, true, onFulfilled)
	vmInstance.AddPromiseReaction(innerPromise, false, onRejected)
	return promiseVal
}

// shadowRealmHasOwn is HasOwnProperty(o, key), observable through a Proxy's
// getOwnPropertyDescriptor trap.
func shadowRealmHasOwn(vmInstance *vm.VM, o vm.Value, key string) (bool, error) {
	desc, err := objectGetOwnPropertyDescriptorWithVM(vmInstance, []vm.Value{o, vm.NewString(key)})
	if err != nil {
		return false, err
	}
	return desc.Type() != vm.TypeUndefined, nil
}
