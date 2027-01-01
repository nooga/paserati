package builtins

import (
	"sync"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// Global symbol registry for Symbol.for/Symbol.keyFor
var (
	globalSymbolRegistry = make(map[string]vm.Value)
	symbolRegistryMutex  sync.RWMutex
)

// Well-known symbols: the process-wide singletons (see vm.WellKnownSymbols).
var (
	SymbolIterator           = vm.WellKnownSymbols.Iterator
	SymbolToStringTag        = vm.WellKnownSymbols.ToStringTag
	SymbolHasInstance        = vm.WellKnownSymbols.HasInstance
	SymbolToPrimitive        = vm.WellKnownSymbols.ToPrimitive
	SymbolIsConcatSpreadable = vm.WellKnownSymbols.IsConcatSpreadable
	SymbolSpecies            = vm.WellKnownSymbols.Species
	SymbolMatch              = vm.WellKnownSymbols.Match
	SymbolMatchAll           = vm.WellKnownSymbols.MatchAll
	SymbolReplace            = vm.WellKnownSymbols.Replace
	SymbolSearch             = vm.WellKnownSymbols.Search
	SymbolSplit              = vm.WellKnownSymbols.Split
	SymbolUnscopables        = vm.WellKnownSymbols.Unscopables
	SymbolAsyncIterator      = vm.WellKnownSymbols.AsyncIterator
	SymbolDispose            = vm.WellKnownSymbols.Dispose
	SymbolAsyncDispose       = vm.WellKnownSymbols.AsyncDispose
)

type SymbolInitializer struct{}

func (s *SymbolInitializer) Name() string {
	return "Symbol"
}

func (s *SymbolInitializer) Priority() int {
	return 1 // After Object (0) but before Array (2) - symbols needed for iterator protocol
}

func (s *SymbolInitializer) InitTypes(ctx *TypeContext) error {
	// Create Symbol constructor type
	symbolCtorType := types.NewObjectType().
		WithProperty("for", types.NewSimpleFunction([]types.Type{types.String}, types.Symbol)).
		WithProperty("keyFor", types.NewSimpleFunction([]types.Type{types.Symbol}, types.NewUnionType(types.String, types.Undefined))).
		// Well-known symbols
		WithReadOnlyProperty("iterator", types.Symbol).
		WithReadOnlyProperty("toStringTag", types.Symbol).
		WithReadOnlyProperty("hasInstance", types.Symbol).
		WithReadOnlyProperty("toPrimitive", types.Symbol).
		WithReadOnlyProperty("isConcatSpreadable", types.Symbol).
		WithReadOnlyProperty("species", types.Symbol).
		WithReadOnlyProperty("match", types.Symbol).
		WithReadOnlyProperty("matchAll", types.Symbol).
		WithReadOnlyProperty("replace", types.Symbol).
		WithReadOnlyProperty("search", types.Symbol).
		WithReadOnlyProperty("split", types.Symbol).
		WithReadOnlyProperty("unscopables", types.Symbol).
		WithReadOnlyProperty("asyncIterator", types.Symbol).
		WithReadOnlyProperty("dispose", types.Symbol).
		WithReadOnlyProperty("asyncDispose", types.Symbol).
		// Symbol constructor signature - returns symbol
		WithSimpleCallSignature([]types.Type{}, types.Symbol). // Symbol()
		WithSimpleCallSignature(
			[]types.Type{types.NewUnionType(types.String, types.Number, types.Undefined)},
			types.Symbol,
		) // Symbol(description)

	// Register Symbol constructor
	_ = ctx.DefineGlobal("Symbol", symbolCtorType)

	// Register Symbol primitive type prototype
	symbolProtoType := types.NewObjectType().
		WithProperty("constructor", symbolCtorType).
		WithProperty("toString", types.NewSimpleFunction([]types.Type{}, types.String)).
		WithProperty("valueOf", types.NewSimpleFunction([]types.Type{}, types.Symbol)).
		WithProperty("description", types.NewUnionType(types.String, types.Undefined))

	ctx.SetPrimitivePrototype("symbol", symbolProtoType)
	// The Symbol interface (the wrapper object type) is the prototype's
	// shape; `symbol` is assignable to it, but not the other way round.
	symbolProtoType.DisplayName = "Symbol"
	if err := ctx.DefineTypeAlias("Symbol", symbolProtoType); err != nil {
		return err
	}

	return nil
}

func (s *SymbolInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	// Use the VM's Symbol.prototype
	symbolProto := vmInstance.SymbolPrototype.AsPlainObject()
	// The VM allocates %Symbol.prototype% before ObjectInitializer installs the
	// real %Object.prototype%, so re-parent it now; otherwise Symbol wrapper
	// objects never see Object.prototype (getters, hasOwnProperty, ...).
	symbolProto.SetPrototype(vmInstance.ObjectPrototype)

	// thisSymbolValue extracts the symbol from `this`:
	// - If `this` is a Symbol primitive, return it directly
	// - If `this` is a Symbol wrapper object (Object(sym)), return [[PrimitiveValue]]
	// - Otherwise return error
	thisSymbolValue := func() (vm.Value, error) {
		thisVal := vmInstance.GetThis()
		if thisVal.IsSymbol() {
			return thisVal, nil
		}
		// Check for Symbol wrapper object
		if thisVal.Type() == vm.TypeObject {
			po := thisVal.AsPlainObject()
			if pv, ok := po.GetInternal("[[PrimitiveValue]]"); ok && pv.IsSymbol() {
				return pv, nil
			}
		}
		return vm.Undefined, vmInstance.NewTypeError("Symbol.prototype.valueOf requires that 'this' be a Symbol")
	}

	// Symbol.prototype.toString - per 20.4.3.3
	symbolProto.SetOwnNonEnumerable("toString", vm.NewNativeFunction(0, false, "toString", func(args []vm.Value) (vm.Value, error) {
		sym, err := thisSymbolValue()
		if err != nil {
			return vm.Undefined, err
		}

		desc := sym.AsSymbol()
		if desc == "" {
			return vm.NewString("Symbol()"), nil
		}
		return vm.NewString("Symbol(" + desc + ")"), nil
	}))

	// Symbol.prototype.valueOf - per 20.4.3.4
	symbolProto.SetOwnNonEnumerable("valueOf", vm.NewNativeFunction(0, false, "valueOf", func(args []vm.Value) (vm.Value, error) {
		sym, err := thisSymbolValue()
		if err != nil {
			return vm.Undefined, err
		}
		return sym, nil
	}))

	// Symbol.prototype.description - accessor property per 20.4.3.2
	{
		eFalse, cTrue := false, true
		descriptionGetter := vm.NewNativeFunction(0, false, "get description", func(args []vm.Value) (vm.Value, error) {
			sym, err := thisSymbolValue()
			if err != nil {
				return vm.Undefined, err
			}
			desc := sym.AsSymbol()
			// Symbol() with no argument has description undefined
			// Symbol("") has description ""
			// We distinguish by checking the SymbolObject's HasDescription field
			symObj := sym.AsSymbolObject()
			if !symObj.HasDescription {
				return vm.Undefined, nil
			}
			return vm.NewString(desc), nil
		})
		symbolProto.DefineAccessorProperty("description", descriptionGetter, true, vm.Undefined, false, &eFalse, &cTrue)
	}

	// Symbol.prototype[Symbol.toPrimitive] - per 20.4.3.5
	// Defined after well-known symbols are initialized (see below)

	// Create Symbol constructor with properties (like Date does)
	ctorWithProps := vm.NewNativeFunctionWithProps(0, true, "Symbol", func(args []vm.Value) (vm.Value, error) {
		// Check if called with new - Symbol should throw when used as constructor
		// Per ECMAScript 19.4.1.1 step 1: "If NewTarget is not undefined, throw a TypeError"
		if vmInstance.IsConstructorCall() {
			return vm.Undefined, vmInstance.NewTypeError("Symbol is not a constructor")
		}

		// Get description argument
		if len(args) == 0 || args[0].Type() == vm.TypeUndefined {
			return vm.NewSymbolNoDescription(), nil
		}

		// Create new symbol with description: ToString(description)
		desc, err := getStringValueWithVM(vmInstance, args[0])
		if err != nil {
			if err == ErrVMUnwinding {
				return vm.Undefined, nil
			}
			return vm.Undefined, err
		}
		return vm.NewSymbol(desc), nil
	})

	// Mark Symbol as a constructor for class extends validation
	// Per ECMAScript, Symbol has [[Construct]] but throws when invoked
	ctorWithProps.AsNativeFunctionWithProps().IsConstructor = true

	// Add prototype property - use the VM's SymbolPrototype
	ctorWithProps.AsNativeFunctionWithProps().Properties.DefineFixedProperty("prototype", vmInstance.SymbolPrototype)

	// Symbol.prototype.constructor
	symbolProto.SetOwnNonEnumerable("constructor", ctorWithProps)

	// Add Symbol.prototype[@@toStringTag] = "Symbol" (writable: false, enumerable: false, configurable: true)
	// Per ECMAScript 20.4.3.6
	if vmInstance.SymbolToStringTag.Type() == vm.TypeSymbol {
		wFalse, eFalse, cTrue := false, false, true
		symbolProto.DefineOwnPropertyByKey(
			vm.NewSymbolKey(vmInstance.SymbolToStringTag),
			vm.NewString("Symbol"),
			&wFalse, &eFalse, &cTrue,
		)
	}

	// Add static methods
	ctorWithProps.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("for", vm.NewNativeFunction(1, false, "for", func(args []vm.Value) (vm.Value, error) {
		// Symbol.for(key): stringKey = ? ToString(key)
		key, err := getStringValueWithVM(vmInstance, argAt(args, 0))
		if err != nil {
			if err == ErrVMUnwinding {
				return vm.Undefined, nil
			}
			return vm.Undefined, err
		}

		symbolRegistryMutex.Lock()
		defer symbolRegistryMutex.Unlock()

		// Check if symbol already exists in registry
		if sym, exists := globalSymbolRegistry[key]; exists {
			return sym, nil
		}

		// Create new registered symbol (cannot be used as WeakMap/WeakSet key per spec)
		sym := vm.NewRegisteredSymbol(key)
		globalSymbolRegistry[key] = sym
		return sym, nil
	}))

	ctorWithProps.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("keyFor", vm.NewNativeFunction(1, false, "keyFor", func(args []vm.Value) (vm.Value, error) {
		if len(args) == 0 || !args[0].IsSymbol() {
			return vm.Undefined, vmInstance.NewTypeError("Symbol.keyFor: argument is not a symbol")
		}

		sym := args[0]

		symbolRegistryMutex.RLock()
		defer symbolRegistryMutex.RUnlock()

		// Search for the symbol in the registry
		for key, registeredSym := range globalSymbolRegistry {
			if sym.Is(registeredSym) {
				return vm.NewString(key), nil
			}
		}

		// Symbol not found in registry
		return vm.Undefined, nil
	}))

	// Add well-known symbols as static properties
	// Per ECMAScript 20.4.2.*, these have attributes { [[Writable]]: false, [[Enumerable]]: false, [[Configurable]]: false }
	{
		wFalse, eFalse, cFalse := false, false, false
		props := ctorWithProps.AsNativeFunctionWithProps().Properties
		props.DefineOwnProperty("iterator", SymbolIterator, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("toStringTag", SymbolToStringTag, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("hasInstance", SymbolHasInstance, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("toPrimitive", SymbolToPrimitive, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("isConcatSpreadable", SymbolIsConcatSpreadable, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("species", SymbolSpecies, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("match", SymbolMatch, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("matchAll", SymbolMatchAll, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("replace", SymbolReplace, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("search", SymbolSearch, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("split", SymbolSplit, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("unscopables", SymbolUnscopables, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("asyncIterator", SymbolAsyncIterator, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("dispose", SymbolDispose, &wFalse, &eFalse, &cFalse)
		props.DefineOwnProperty("asyncDispose", SymbolAsyncDispose, &wFalse, &eFalse, &cFalse)
	}

	symbolCtor := ctorWithProps

	// Store ALL well-known symbols on VM to ensure they are true singletons
	vmInstance.SymbolIterator = SymbolIterator
	vmInstance.SymbolToPrimitive = SymbolToPrimitive
	vmInstance.SymbolToStringTag = SymbolToStringTag
	vmInstance.SymbolHasInstance = SymbolHasInstance
	vmInstance.SymbolIsConcatSpreadable = SymbolIsConcatSpreadable
	vmInstance.SymbolSpecies = SymbolSpecies
	vmInstance.SymbolMatch = SymbolMatch
	vmInstance.SymbolMatchAll = SymbolMatchAll
	vmInstance.SymbolReplace = SymbolReplace
	vmInstance.SymbolSearch = SymbolSearch
	vmInstance.SymbolSplit = SymbolSplit
	vmInstance.SymbolUnscopables = SymbolUnscopables
	vmInstance.SymbolAsyncIterator = SymbolAsyncIterator
	vmInstance.SymbolDispose = SymbolDispose
	vmInstance.SymbolAsyncDispose = SymbolAsyncDispose

	// Symbol.prototype[Symbol.toPrimitive] - per 20.4.3.5
	// Must be defined after well-known symbols are initialized
	if vmInstance.SymbolToPrimitive.Type() == vm.TypeSymbol {
		toPrimitiveFn := vm.NewNativeFunction(1, false, "[Symbol.toPrimitive]", func(args []vm.Value) (vm.Value, error) {
			sym, err := thisSymbolValue()
			if err != nil {
				return vm.Undefined, err
			}
			return sym, nil
		})
		wFalse, eFalse, cTrue := false, false, true
		symbolProto.DefineOwnPropertyByKey(
			vm.NewSymbolKey(vmInstance.SymbolToPrimitive),
			toPrimitiveFn,
			&wFalse, &eFalse, &cTrue,
		)
	}

	// Register Symbol constructor as global
	return ctx.DefineGlobal("Symbol", symbolCtor)
}
