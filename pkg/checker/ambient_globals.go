package checker

import (
	"slices"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// tsc's default lib (lib.d.ts) declares the DOM globals and a number of
// ES library types that Paserati has no runtime for. Programs are type checked
// against that lib, so naming them is not an error; they are ambient and
// any-typed here (a use that reaches a missing runtime global fails when it
// runs, not when it is checked).

// hostGlobals are the names lib.dom declares as both a type and a value that
// server runtimes have as well, so ordinary programs use them.
var hostGlobals = []string{
	"EventTarget", "ErrorEvent", "WebAssembly",
	"BroadcastChannel", "MessageChannel", "MessagePort",
	"TransformStreamDefaultController", "WritableStreamDefaultController", "WritableStreamDefaultWriter",
	"ReadableStreamDefaultReader", "ReadableStreamBYOBReader", "ReadableStreamBYOBRequest",
	"ReadableByteStreamController", "ReadableStreamDefaultController",
	"ByteLengthQueuingStrategy", "CountQueuingStrategy",
	"TextEncoderStream", "TextDecoderStream", "CompressionStream", "DecompressionStream",
	"Performance", "PerformanceEntry", "PerformanceMark", "PerformanceMeasure", "PerformanceObserver",
	"PerformanceObserverEntryList", "PerformanceResourceTiming", "URLPattern",
	"Crypto", "CryptoKey", "SubtleCrypto", "Navigator", "Storage",
}

// ambientValueGlobals are `declare var`/`declare function` names from lib.dom.
var ambientValueGlobals = []string{
	"crypto",
	"window", "self", "document", "navigator", "location", "history", "screen",
	"localStorage", "sessionStorage", "performance", "frames", "parent", "top",
	"setTimeout", "clearTimeout", "setInterval", "clearInterval",
	"requestAnimationFrame", "cancelAnimationFrame", "requestIdleCallback",
	"alert", "confirm", "prompt", "fetch", "innerWidth", "innerHeight",
	"XMLHttpRequest", "WebSocket", "Worker", "Blob", "File", "FileReader", "FormData",
	"Headers", "Request", "Response", "URLSearchParams", "MutationObserver",
	"Event", "CustomEvent", "MouseEvent", "KeyboardEvent", "CloseEvent", "MessageEvent",
	"Node", "Element", "Document", "Window", "Text", "Image", "Audio",
	"HTMLElement", "HTMLCanvasElement", "HTMLDivElement", "HTMLSpanElement",
	"HTMLAnchorElement", "HTMLImageElement", "HTMLInputElement", "HTMLButtonElement",
	"HTMLFormElement", "HTMLTableElement", "HTMLSelectElement", "HTMLTextAreaElement",
	"SVGElement", "SVGSVGElement", "SVGPathElement",
	"CSSStyleDeclaration", "DOMTokenList", "NodeList", "HTMLCollection",
}

// ambientTypeGlobals are interface/alias names from lib.dom and lib.es5 that
// have no Paserati type; they resolve to any.
var ambientTypeGlobals = []string{
	"PropertyDescriptorMap",
	"ArrayBufferLike", "ArrayBufferView", "CallableFunction", "NewableFunction",
	"PromiseConstructorLike", "CloseEvent", "MessageEvent",
	"EventListener", "EventListenerObject", "EventListenerOrEventListenerObject",
	"EventListenerOptions", "AddEventListenerOptions", "EventInit", "CustomEventInit",
	"RequestInit", "ResponseInit", "RequestInfo", "HeadersInit", "BodyInit", "RequestMode", "RequestCredentials",
	"BlobPart", "BlobPropertyBag", "BufferSource", "UnderlyingSource", "StructuredSerializeOptions", "TimerHandler",
	"HTMLElement", "HTMLCanvasElement", "HTMLDivElement", "HTMLSpanElement",
	"HTMLAnchorElement", "HTMLImageElement", "HTMLInputElement", "HTMLButtonElement",
	"HTMLFormElement", "HTMLTableElement", "HTMLSelectElement", "HTMLTextAreaElement",
	"SVGElement", "SVGSVGElement", "SVGPathElement", "Event", "MouseEvent",
	"KeyboardEvent", "CustomEvent", "Node", "Element", "Document", "Window",
	"CSSStyleDeclaration", "DOMTokenList", "NodeList", "HTMLCollection",
	"XMLHttpRequest", "WebSocket", "Worker", "File", "Blob", "URL",
}

// declareAmbientLibGlobals binds the lib names above that the builtin
// initializers did not already provide.
func declareAmbientLibGlobals(env *Environment) {
	for _, name := range slices.Concat(ambientValueGlobals, hostGlobals) {
		if _, _, found := env.Resolve(name); !found {
			env.Define(name, types.Any, false)
		}
	}
	declareConstructorInterfaces(env)
	declareDOMException(env)
	for _, name := range slices.Concat(ambientTypeGlobals, hostGlobals) {
		if _, found := env.ResolveType(name); !found {
			env.DefineTypeAlias(name, types.Any)
		}
	}
	declareDecoratorContextTypes(env)
	declareLegacyDecoratorTypes(env)
	// lib.es5: type PropertyKey = string | number | symbol
	if _, found := env.ResolveType("PropertyKey"); !found {
		env.DefineTypeAlias("PropertyKey", types.NewUnionType(types.String, types.Number, types.Symbol))
	}
	// lib.es5: interface PropertyDescriptor
	if _, found := env.ResolveType("PropertyDescriptor"); !found {
		pd := types.NewObjectType()
		for _, name := range []string{"configurable", "enumerable", "writable"} {
			pd.SetProperty(name, types.Boolean)
			pd.OptionalProps()[name] = true
		}
		pd.SetProperty("value", types.Any)
		pd.OptionalProps()["value"] = true
		pd.SetProperty("get", types.Any)
		pd.OptionalProps()["get"] = true
		pd.SetProperty("set", types.Any)
		pd.OptionalProps()["set"] = true
		env.DefineTypeAlias("PropertyDescriptor", pd)
	}
}

// declareDOMException declares lib.dom's DOMException, what an aborted fetch
// rejects with: `e instanceof DOMException` narrows a caught error.
func declareDOMException(env *Environment) {
	if _, _, found := env.Resolve("DOMException"); found {
		return
	}
	exception := types.NewObjectType().
		WithProperty("name", types.String).
		WithProperty("message", types.String).
		WithProperty("code", types.Number).
		WithOptionalProperty("stack", types.String).
		WithOptionalProperty("cause", types.Unknown)
	constructor := types.NewObjectType().
		WithConstructSignature(&types.Signature{
			ParameterNames: []string{"message", "name"},
			ParameterTypes: []types.Type{types.String, types.String},
			OptionalParams: []bool{true, true},
			ReturnType:     exception,
		})
	for _, name := range []string{
		"INDEX_SIZE_ERR", "DOMSTRING_SIZE_ERR", "HIERARCHY_REQUEST_ERR", "WRONG_DOCUMENT_ERR", "INVALID_CHARACTER_ERR",
		"NO_DATA_ALLOWED_ERR", "NO_MODIFICATION_ALLOWED_ERR", "NOT_FOUND_ERR", "NOT_SUPPORTED_ERR", "INUSE_ATTRIBUTE_ERR",
		"INVALID_STATE_ERR", "SYNTAX_ERR", "INVALID_MODIFICATION_ERR", "NAMESPACE_ERR", "INVALID_ACCESS_ERR",
		"VALIDATION_ERR", "TYPE_MISMATCH_ERR", "SECURITY_ERR", "NETWORK_ERR", "ABORT_ERR", "URL_MISMATCH_ERR",
		"QUOTA_EXCEEDED_ERR", "TIMEOUT_ERR", "INVALID_NODE_TYPE_ERR", "DATA_CLONE_ERR",
	} {
		exception.SetProperty(name, types.Number)
		constructor.SetProperty(name, types.Number)
	}
	exception.DisplayName = "DOMException"
	constructor.SetProperty("prototype", exception)
	env.Define("DOMException", constructor, false)
	env.DefineTypeAlias("DOMException", exception)
}

// declareConstructorInterfaces declares the interfaces of the built-in
// constructors: StringConstructor is the type of String.
func declareConstructorInterfaces(env *Environment) {
	declare := func(iface, global string) {
		if _, found := env.ResolveType(iface); found || iface == global {
			return
		}
		if t, _, found := env.Resolve(global); found && t != nil {
			env.DefineTypeAlias(iface, t)
		}
	}
	for global, lib := range libGlobalInterfaces {
		declare(lib.iface, global)
	}
	for name := range typedArrayNames {
		declare(name+"Constructor", name)
	}
	declare("Float16ArrayConstructor", "Float16Array")
	declare("DataViewConstructor", "DataView")
	declare("AggregateErrorConstructor", "AggregateError")
	declare("SharedArrayBufferConstructor", "SharedArrayBuffer")
}

// isLibGlobalValue reports whether name is a value the builtin initializers
// declared in the root global scope (as opposed to one the program declares).
func (c *Checker) isLibGlobalValue(name string) bool {
	for e := c.env; e != nil; e = e.outer {
		if _, ok := e.symbols[name]; ok {
			// Script top-level declarations also live in the root scope, so
			// being there is not enough: it must predate this program.
			return e.outer == nil && c.preexistingGlobals[name]
		}
	}
	return false
}

// libGenericTypeNames are generic interfaces/aliases of tsc's default lib that
// Paserati may not model; naming one is never an unresolved name.
var libGenericTypeNames = map[string]bool{
	"Array": true, "ReadonlyArray": true, "Promise": true, "PromiseLike": true, "Map": true, "Set": true,
	"WeakMap": true, "WeakSet": true, "WeakRef": true, "ReadonlyMap": true, "ReadonlySet": true,
	"Iterable": true, "Iterator": true, "IterableIterator": true, "IteratorResult": true,
	"IteratorYieldResult": true, "IteratorReturnResult": true, "Generator": true,
	"AsyncGenerator": true, "AsyncIterable": true, "AsyncIterator": true, "AsyncIterableIterator": true,
	"IterableIteratorObject": true, "IteratorObject": true, "AsyncIteratorObject": true, "ArrayIterator": true,
	"MapIterator": true, "SetIterator": true, "StringIterator": true, "RegExpStringIterator": true,
	"ReadonlyArrayConstructor": true, "PromiseConstructorLike": true, "Disposable": true, "AsyncDisposable": true, "ArrayLike": true, "Record": true, "Partial": true, "Required": true,
	"Readonly": true, "Pick": true, "Omit": true, "Exclude": true, "Extract": true, "NonNullable": true,
	"Parameters": true, "ConstructorParameters": true, "ReturnType": true, "InstanceType": true,
	"ThisParameterType": true, "OmitThisParameter": true, "ThisType": true, "Awaited": true,
	"Uppercase": true, "Lowercase": true, "Capitalize": true, "Uncapitalize": true, "NoInfer": true,
	"PromiseSettledResult": true, "PromiseFulfilledResult": true, "PromiseRejectedResult": true,
	"ProxyHandler": true, "TypedPropertyDescriptor": true, "PropertyDescriptor": true,
	"NodeListOf": true, "HTMLCollectionOf": true, "FinalizationRegistry": true, "Atomics": true,
	"SharedArrayBuffer": true, "ArrayBufferConstructor": true, "DataView": true, "EventListenerOrEventListenerObject": true,
	"TemplateStringsArray": true, "RegExpMatchArray": true, "RegExpExecArray": true,
	"Int8Array": true, "Uint8Array": true, "Uint8ClampedArray": true, "Int16Array": true, "Uint16Array": true,
	"Int32Array": true, "Uint32Array": true, "Float32Array": true, "Float64Array": true,
	"BigInt64Array": true, "BigUint64Array": true,
}

// mayBeDeclaredGeneric reports whether an unresolved generic type name could
// still be defined: declared somewhere in the program, imported, an in-scope
// type parameter, or a known lib generic.
func (c *Checker) mayBeDeclaredGeneric(name string) bool {
	if c.declaredTypeNames[name] || libGenericTypeNames[name] {
		return true
	}
	if _, ok := c.env.ResolveTypeParameter(name); ok {
		return true
	}
	if c.IsModuleMode() && c.moduleEnv != nil {
		if t := c.moduleEnv.ResolveImportedType(name); t != nil {
			return true
		}
	}
	// Imports are bound lazily; any binding or alias of that name counts.
	if _, _, found := c.env.Resolve(name); found {
		return true
	}
	return false
}

// declareDecoratorContextTypes declares lib.decorators.d.ts's context types
// (#616): ClassDecoratorContext<Class> and Class{Method,Getter,Setter,
// Accessor,Field}DecoratorContext<This, Value>, generic with defaulted
// parameters so both bare and parameterized uses resolve, plus the
// DecoratorContext union and DecoratorMetadata. Members are typed by shape;
// This/Value-dependent ones are any.
func declareDecoratorContextTypes(env *Environment) {
	if _, found := env.ResolveType("ClassMethodDecoratorContext"); found {
		return
	}
	lit := func(s string) types.Type { return &types.LiteralType{Value: vm.String(s)} }
	metadata := types.NewObjectType()
	metadata.Materialize()
	metadata.IndexSignatures = []*types.IndexSignature{{KeyType: types.String, ValueType: types.Unknown}}
	initializer := types.NewSimpleFunction(nil, types.Void)
	initializer.CallSigs()[0].ThisType = types.Any // this: This
	addInit := types.NewSimpleFunction([]types.Type{initializer}, types.Void)
	param := func(name string) *types.TypeParameter {
		return &types.TypeParameter{Name: name, Default: types.Unknown}
	}
	var members []types.Type
	define := func(name string, body *types.ObjectType, params ...*types.TypeParameter) {
		for i, p := range params {
			p.Index = i
		}
		env.DefineTypeAlias(name, types.NewGenericType(name, params, body))
		members = append(members, body)
	}

	classCtx := types.NewObjectType().
		WithProperty("kind", lit("class")).
		WithProperty("name", types.NewUnionType(types.String, types.Undefined)).
		WithProperty("addInitializer", addInit).
		WithProperty("metadata", metadata)
	classParam := param("Class")
	classParam.Default = types.Any
	define("ClassDecoratorContext", classCtx, classParam)

	has := types.NewSimpleFunction([]types.Type{types.Any}, types.Boolean)
	get := types.NewSimpleFunction([]types.Type{types.Any}, types.Any)
	set := types.NewSimpleFunction([]types.Type{types.Any, types.Any}, types.Void)
	member := func(kind string, access *types.ObjectType) *types.ObjectType {
		return types.NewObjectType().
			WithProperty("kind", lit(kind)).
			WithProperty("name", types.NewUnionType(types.String, types.Symbol)).
			WithProperty("static", types.Boolean).
			WithProperty("private", types.Boolean).
			WithProperty("access", access).
			WithProperty("addInitializer", addInit).
			WithProperty("metadata", metadata)
	}
	for _, m := range []struct {
		name, kind string
		access     *types.ObjectType
	}{
		{"ClassMethodDecoratorContext", "method", types.NewObjectType().WithProperty("has", has).WithProperty("get", get)},
		{"ClassGetterDecoratorContext", "getter", types.NewObjectType().WithProperty("has", has).WithProperty("get", get)},
		{"ClassSetterDecoratorContext", "setter", types.NewObjectType().WithProperty("has", has).WithProperty("set", set)},
		{"ClassAccessorDecoratorContext", "accessor", types.NewObjectType().WithProperty("has", has).WithProperty("get", get).WithProperty("set", set)},
		{"ClassFieldDecoratorContext", "field", types.NewObjectType().WithProperty("has", has).WithProperty("get", get).WithProperty("set", set)},
	} {
		define(m.name, member(m.kind, m.access), param("This"), param("Value"))
	}
	env.DefineTypeAlias("DecoratorContext", types.NewUnionType(members...))
	env.DefineTypeAlias("DecoratorMetadata", metadata)
	env.DefineTypeAlias("DecoratorMetadataObject", metadata)
}

// declareLegacyDecoratorTypes declares lib.decorators.legacy.d.ts's aliases:
//
//	type ClassDecorator = <TFunction extends Function>(target: TFunction) => TFunction | void
//	type PropertyDecorator = (target: Object, propertyKey: string | symbol) => void
//	type MethodDecorator = <T>(target: Object, propertyKey: string | symbol,
//	    descriptor: TypedPropertyDescriptor<T>) => TypedPropertyDescriptor<T> | void
//	type ParameterDecorator = (target: Object, propertyKey: string | symbol | undefined,
//	    parameterIndex: number) => void
func declareLegacyDecoratorTypes(env *Environment) {
	lib := func(name string) types.Type {
		if t, found := env.ResolveType(name); found {
			return t
		}
		return types.Any
	}
	define := func(name string, sig *types.Signature) {
		sig.StrictVariance = true
		t := types.NewFunctionType(sig)
		t.DisplayName = name
		env.DefineTypeAlias(name, t)
	}
	object := lib("Object")
	key := types.NewUnionType(types.String, types.Symbol)
	fnParam := &types.TypeParameter{Name: "TFunction", Constraint: lib("Function")}
	fn := &types.TypeParameterType{Parameter: fnParam}
	define("ClassDecorator", &types.Signature{
		TypeParameters: []*types.TypeParameter{fnParam},
		ParameterNames: []string{"target"},
		ParameterTypes: []types.Type{fn},
		ReturnType:     types.NewUnionType(fn, types.Void),
	})
	define("PropertyDecorator", &types.Signature{
		ParameterNames: []string{"target", "propertyKey"},
		ParameterTypes: []types.Type{object, key},
		ReturnType:     types.Void,
	})
	var descriptor types.Type = types.Any
	param := &types.TypeParameter{Name: "T"}
	if g, ok := lib("TypedPropertyDescriptor").(*types.GenericType); ok {
		descriptor = &types.InstantiatedType{Generic: g, TypeArguments: []types.Type{&types.TypeParameterType{Parameter: param}}}
	}
	define("MethodDecorator", &types.Signature{
		TypeParameters: []*types.TypeParameter{param},
		ParameterNames: []string{"target", "propertyKey", "descriptor"},
		ParameterTypes: []types.Type{object, key, descriptor},
		ReturnType:     types.NewUnionType(descriptor, types.Void),
	})
	define("ParameterDecorator", &types.Signature{
		ParameterNames: []string{"target", "propertyKey", "parameterIndex"},
		ParameterTypes: []types.Type{object, types.NewUnionType(key, types.Undefined), types.Number},
		ReturnType:     types.Void,
	})
}

// ambientTypeStubs is the set of types declareAmbientLibGlobals may stub.
var ambientTypeStubs = func() map[string]bool {
	m := make(map[string]bool, len(ambientTypeGlobals)+len(hostGlobals))
	for _, name := range slices.Concat(ambientTypeGlobals, hostGlobals) {
		m[name] = true
	}
	return m
}()

// typedArrayNames are the typed arrays, generic over their buffer in tsc's
// lib but modelled without that parameter.
var typedArrayNames = map[string]bool{
	"Int8Array": true, "Uint8Array": true, "Uint8ClampedArray": true, "Int16Array": true, "Uint16Array": true,
	"Int32Array": true, "Uint32Array": true, "Float32Array": true, "Float64Array": true,
	"BigInt64Array": true, "BigUint64Array": true,
}

// typedArrayInstanceType is the instance type of the builtin typed array
// name, which `Uint8Array<ArrayBuffer>` stands for once its argument is
// dropped. FIXME: the buffer type parameter (Uint8Array<TArrayBuffer>) is not
// modelled, so `.buffer` is not narrowed by it.
func (c *Checker) typedArrayInstanceType(name string) types.Type {
	if !typedArrayNames[name] {
		return nil
	}
	if _, declared := c.env.ResolveType(name); declared {
		return nil
	}
	value, _, found := c.env.Resolve(name)
	if !found {
		return nil
	}
	ctor, ok := value.(*types.ObjectType)
	if !ok {
		return nil
	}
	for _, sigs := range [][]*types.Signature{ctor.GetConstructSignatures(), ctor.GetCallSignatures()} {
		if len(sigs) > 0 {
			if inst, ok := sigs[0].ReturnType.(*types.ObjectType); ok {
				return inst
			}
		}
	}
	return nil
}
