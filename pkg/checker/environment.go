package checker

import (
	"fmt"
	"slices"

	"github.com/nooga/paserati/pkg/builtins"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// --- NEW: Symbol Information ---
type SymbolInfo struct {
	Type    types.Type
	IsConst bool
}

// WithObject represents an object in a with statement
type WithObject struct {
	ExprType   types.Type            // Type of the with expression
	Properties map[string]types.Type // Known properties and their types
}

// Environment manages type information within scopes.
type Environment struct {
	symbols     map[string]SymbolInfo // UPDATED: Stores SymbolInfo (type + const status)
	typeAliases map[string]types.Type // Stores resolved types for type aliases
	outer       *Environment          // Pointer to the enclosing environment

	// libGenerics are, in the global environment, the generics the built-ins
	// declare: complete from the start.
	libGenerics []*types.GenericType

	// --- Scope type tracking for var hoisting ---
	isFunctionScope bool // True if this is a function scope (for var hoisting)
	isClosure       bool // a function scope opened by a function expression or arrow

	// declares marks the scope of a block or loop head: its symbols are
	// declared there, not narrowings of outer ones.
	declares bool

	// Child namespaces pre-bound from earlier declarations of the enclosing
	// namespace (see checkNamespaceDeclaration).
	seededNamespaces map[string]bool

	// augmentsGlobal marks a `declare global { ... }` body, whose
	// declarations go into the global scope.
	augmentsGlobal bool

	// mergedNamespaces holds the namespaces merged with a class, function or
	// other declaration that has the name's type (`class Stream {}` with
	// `namespace Stream { class Readable ... }`).
	mergedNamespaces map[string]*types.NamespaceType

	// namespace, set on a namespace body's scope, is the namespace: what its
	// other bodies export is in scope too, after the body's own names.
	namespace *types.NamespaceType

	// pending and pendingClasses hold the declarations of this scope that are
	// not checked yet (see declareOnDemand).
	pending map[string][]func()
	// pendingChildren are the namespaces among them (see
	// declareNamespaceOnDemand).
	pendingChildren map[string][]func()
	pendingClasses  map[string]func()
	// laterValues names the functions and variables of a namespace body (see
	// declareLater).
	laterValues map[string]bool
	// laterExports are the names the export lists of a namespace body
	// (`export { a as b }`) give what it declares.
	laterExports map[string]bool
	// exportedNames are the types, classes and namespaces the namespace body
	// exports (see namespaceMember).
	exportedNames map[string]bool
	// laterInterfaces are the generic interfaces of a namespace body the
	// checker has not reached yet. A name of one is a reference to it, resolved
	// once it is declared, like that of a generic declared later at the top
	// level.
	laterInterfaces map[string]bool

	// laterTypes are the types a block declares, in scope for all of it.
	laterTypes map[string]bool
	// classPositions is where the namespace body declares its classes, but for
	// ambient ones, which may be used anywhere.
	classPositions map[string]int

	// inferPending, set on a module's top-level scope while the module is
	// paused for an import cycle (see Check's declaredHook), infers a
	// binding's pending initializer for a module that reads it meanwhile.
	inferPending func(name string)

	// requireAliases maps the names bound by `import x = require("m")` to m.
	requireAliases map[string]string

	// --- Generic type parameter support ---
	typeParameters map[string]*types.TypeParameter // Maps type parameter names to their definitions

	// --- Function overload support ---
	// Maps function names to their collected overload signatures (before implementation is found)
	pendingOverloads map[string][]*parser.FunctionSignature
	// Maps function names to their completed ObjectType with call signatures
	overloadedFunctions map[string]*types.ObjectType

	// --- Primitive prototype registry (only for global environment) ---
	primitivePrototypes map[string]*types.ObjectType // Stores prototype types for primitives

	// --- With statement support ---
	withObjects []WithObject // Stack of objects from enclosing with statements

	// --- Type narrowing support for member expressions ---
	// Maps member expression keys (e.g., "this.value", "obj.prop") to their narrowed types
	narrowings map[string]types.Type
	// discriminantAliases records what bindings were destructured from.
	discriminantAliases map[string]discriminantAlias
	// assignableTypes are what the parameters whose declared type holds more
	// than they start with (`p: T | undefined = d`) can be assigned.
	assignableTypes map[string]types.Type
	// constInitializers are the initializers of the unannotated consts.
	constInitializers map[string]parser.Expression

	// builtinNames lists names bound by the built-in initializers (global env only).
	builtinNames map[string]bool

	// kinds records, for names bound by a class, enum or namespace
	// declaration, which kind of declaration it was. tsc refuses to assign to
	// those (TS2628/TS2629/TS2631), unlike variables holding the same values.
	kinds map[string]BindingKind
}

// BindingKind classifies a value binding by the declaration that made it.
type BindingKind uint8

const (
	BindingVariable BindingKind = iota
	BindingEnum
	BindingClass
	BindingNamespace
	BindingFunction
	// BindingUniqueSymbol is a const initialized by Symbol() or Symbol.for():
	// its type is a unique symbol, a unit type equality narrows by.
	BindingUniqueSymbol
)

// MarkBindingKind records the declaration kind of a name bound in this scope.
// When a name merges several declarations (a class and a namespace), the kind
// tsc reports first wins: enum, then class, then namespace, then function.
func (e *Environment) MarkBindingKind(name string, kind BindingKind) {
	if e.kinds == nil {
		e.kinds = make(map[string]BindingKind)
	}
	if prev, ok := e.kinds[name]; ok && prev != BindingVariable && prev < kind {
		return
	}
	e.kinds[name] = kind
}

// ResolveBindingKind returns the declaration kind of the nearest binding of
// name, or BindingVariable if it is a plain variable or unknown.
func (e *Environment) ResolveBindingKind(name string) BindingKind {
	for cur := e; cur != nil; cur = cur.outer {
		if k, ok := cur.kinds[name]; ok {
			return k
		}
		if _, ok := cur.symbols[name]; ok {
			return BindingVariable
		}
	}
	return BindingVariable
}

// NewEnvironment creates a new top-level type environment.
func NewEnvironment() *Environment {
	return &Environment{
		symbols:             make(map[string]SymbolInfo), // Initialize with SymbolInfo
		typeAliases:         make(map[string]types.Type), // Initialize
		outer:               nil,
		typeParameters:      make(map[string]*types.TypeParameter), // Initialize type parameters
		pendingOverloads:    make(map[string][]*parser.FunctionSignature),
		overloadedFunctions: make(map[string]*types.ObjectType),
		primitivePrototypes: nil,                         // Only initialized for global environment
		withObjects:         []WithObject{},              // Initialize empty with objects stack
		narrowings:          make(map[string]types.Type), // Initialize narrowings map
	}
}

// NewEnclosedEnvironment creates a new environment nested within an outer one.
func NewEnclosedEnvironment(outer *Environment) *Environment {
	return &Environment{
		symbols:             make(map[string]SymbolInfo), // Initialize with SymbolInfo
		typeAliases:         make(map[string]types.Type), // Initialize
		outer:               outer,
		isFunctionScope:     false,                                 // Default to block scope
		typeParameters:      make(map[string]*types.TypeParameter), // Initialize type parameters
		pendingOverloads:    make(map[string][]*parser.FunctionSignature),
		overloadedFunctions: make(map[string]*types.ObjectType),
		primitivePrototypes: nil,                         // Nested environments don't need primitive prototypes
		withObjects:         []WithObject{},              // Initialize empty with objects stack
		narrowings:          make(map[string]types.Type), // Initialize narrowings map
	}
}

// NewFunctionEnvironment creates a new function-scoped environment
func NewFunctionEnvironment(outer *Environment) *Environment {
	env := NewEnclosedEnvironment(outer)
	env.isFunctionScope = true
	return env
}

// GetFunctionScope returns the nearest function scope (or global scope)
// Used for var hoisting - var declarations should be added to function scope, not block scope
func (e *Environment) GetFunctionScope() *Environment {
	current := e
	for current != nil {
		// Global scope (outer == nil) acts as function scope
		if current.outer == nil || current.isFunctionScope {
			return current
		}
		current = current.outer
	}
	return e // Fallback to current if no function scope found
}

// NewGlobalEnvironment creates a new top-level global environment.
// It populates the environment with built-in types using the new initializer system.
func NewGlobalEnvironment(initializers []builtins.BuiltinInitializer) *Environment {
	env := &Environment{
		symbols:             make(map[string]SymbolInfo), // Initialize with SymbolInfo
		typeAliases:         make(map[string]types.Type), // Initialize
		outer:               nil,
		typeParameters:      make(map[string]*types.TypeParameter), // Initialize type parameters
		pendingOverloads:    make(map[string][]*parser.FunctionSignature),
		overloadedFunctions: make(map[string]*types.ObjectType),
		primitivePrototypes: make(map[string]*types.ObjectType), // Initialize for global environment
		withObjects:         []WithObject{},                     // Initialize empty with objects stack
		narrowings:          make(map[string]types.Type),        // Initialize narrowings map
	}

	// Create type context for builtin initialization
	typeCtx := &builtins.TypeContext{
		DefineGlobal: func(name string, typ types.Type) error {
			if !env.Define(name, typ, true) {
				return fmt.Errorf("global %s already defined", name)
			}
			nameLibGlobal(name, typ)
			return nil
		},
		DefineTypeAlias: func(name string, typ types.Type) error {
			if obj, ok := typ.(*types.ObjectType); ok && libInterfaceNames[name] {
				nameLibType(obj, name)
			}
			if g, ok := typ.(*types.GenericType); ok {
				env.libGenerics = append(env.libGenerics, g)
			}
			if !env.DefineTypeAlias(name, typ) {
				return fmt.Errorf("type alias %s already defined", name)
			}
			return nil
		},
		GetType: func(name string) (types.Type, bool) {
			if info, found := env.symbols[name]; found {
				return info.Type, true
			}
			return nil, false
		},
		SetPrimitivePrototype: func(primitiveName string, prototypeType *types.ObjectType) {
			env.primitivePrototypes[primitiveName] = prototypeType
		},
	}

	// Initialize all builtins using the provided initializers
	for _, init := range initializers {
		if err := init.InitTypes(typeCtx); err != nil {
			fmt.Printf("Warning: failed to initialize %s types: %v\n", init.Name(), err)
		}
	}

	return env
}

// NewStandardGlobalEnvironment creates a new global environment with standard built-in types.
// This is a convenience function that uses the default set of initializers.
func NewStandardGlobalEnvironment() *Environment {
	return NewGlobalEnvironment(builtins.GetStandardInitializers())
}

// GetPrimitivePrototypeMethodType returns the type of a method on a primitive prototype
// This replaces the old builtins.GetPrototypeMethodType function
func (e *Environment) GetPrimitivePrototypeMethodType(primitiveName, methodName string) types.Type {
	// Walk up to find the global environment (which has primitivePrototypes)
	current := e
	for current != nil {
		if current.primitivePrototypes != nil {
			// Found global environment
			if prototypeType, exists := current.primitivePrototypes[primitiveName]; exists {
				if methodType, found := prototypeType.Props()[methodName]; found {
					return methodType
				}
				if primitiveName == "array" {
					if member := current.declaredArrayMember("Array", methodName); member != nil {
						return member
					}
				}
				// Every apparent type ends in Object.prototype
				// (`(1).hasOwnProperty("x")`), as tsc's lookup falls back
				// to the global Object type.
				if primitiveName != "object" {
					if objectProto := current.primitivePrototypes["object"]; objectProto != nil {
						if methodType, found := objectProto.Props()[methodName]; found {
							return methodType
						}
					}
				}
			}
			break
		}
		current = current.outer
	}
	return nil
}

// PrimitivePrototypeType returns the prototype object registered for a
// primitive name ("array", "string", ...), or nil.
func (e *Environment) PrimitivePrototypeType(primitiveName string) *types.ObjectType {
	for current := e; current != nil; current = current.outer {
		if current.primitivePrototypes != nil {
			return current.primitivePrototypes[primitiveName]
		}
	}
	return nil
}

// Define adds a new *variable* type binding and its const status to the current environment scope.
// Returns false if the name conflicts with an existing variable/const in this scope.
// Note: TypeScript-style declaration merging allows the same name to exist as both a value and a type.
// HasLocalSymbol returns true if name is defined in THIS scope (not parent scopes).
func (e *Environment) HasLocalSymbol(name string) bool {
	_, exists := e.symbols[name]
	return exists
}

func (e *Environment) Define(name string, typ types.Type, isConst bool) bool {
	// Check for conflict with existing variable/constant in this scope
	if _, exists := e.symbols[name]; exists {
		return false // Name already taken by a variable/const
	}
	// Allow coexistence with type aliases (types) - this enables declaration merging for classes
	e.symbols[name] = SymbolInfo{Type: typ, IsConst: isConst}
	return true
}

// --- NEW: Update method ---

// Update modifies the type of an *existing* variable symbol in the current environment scope.
// It does NOT change the IsConst status.
// Returns true if the symbol was found and updated, false otherwise.
func (e *Environment) Update(name string, typ types.Type) bool {
	debugPrintf("// [Env Update] Attempting to update '%s' in env %p with type %T\n", name, e, typ)
	info, exists := e.symbols[name]
	if !exists {
		debugPrintf("// [Env Update] Symbol '%s' not found in env %p\n", name, e)
		return false // Symbol not found in this scope
	}
	// Update the type, keep the original IsConst status
	debugPrintf("// [Env Update] Updating '%s' from %T to %T in env %p\n", name, info.Type, typ, e)
	e.symbols[name] = SymbolInfo{Type: typ, IsConst: info.IsConst}
	return true
}

// UpdateInChain modifies the type of an *existing* variable by walking up the scope chain
// to find the nearest scope where it's defined, but ONLY if the binding is a narrowing
// shadow (i.e., another definition exists further out). This prevents mutating the
// original declared type for normal assignments.
func (e *Environment) UpdateInChain(name string, typ types.Type) bool {
	current := e
	for current != nil {
		if info, exists := current.symbols[name]; exists {
			// Check if this is a shadow (another definition exists further out)
			if current.outer != nil && !current.isFunctionScope {
				if _, _, outerFound := current.outer.Resolve(name); outerFound {
					// This is a narrowing shadow — safe to update
					if checkerDebug {
						debugPrintf("// [Env UpdateInChain] Updating shadow '%s' from %s to %s in env %p\n",
							name, info.Type.String(), typ.String(), current)
					}
					current.symbols[name] = SymbolInfo{Type: typ, IsConst: info.IsConst}
					return true
				}
			}
			// This is the original declaration — don't mutate it
			debugPrintf("// [Env UpdateInChain] '%s' is at declaring scope, not updating\n", name)
			return false
		}
		current = current.outer
	}
	return false
}

// DefineTypeAlias adds a new *type alias* binding to the current environment scope.
// Returns false if the alias name conflicts with an existing type alias in this scope,
// unless the existing alias is a forward reference (which can be overwritten).
// Note: TypeScript-style declaration merging allows the same name to exist as both a value and a type.
func (e *Environment) DefineTypeAlias(name string, typ types.Type) bool {
	// Check for conflict with existing type alias in this scope
	if existingType, exists := e.typeAliases[name]; exists {
		// Allow overwriting forward references with the actual type
		// and the any-typed lib stubs (declareAmbientLibGlobals) with a real
		// declaration (@types/node's global `interface EventTarget`).
		if _, isForwardRef := existingType.(*types.TypeAliasForwardReference); !isForwardRef && !(existingType == types.Any && ambientTypeStubs[name]) {
			// Also allow overwriting empty object placeholders (used for interface forward refs)
			if objType, isObj := existingType.(*types.ObjectType); !isObj || len(objType.Props()) > 0 || len(objType.CallSigs()) > 0 {
				return false
			}
		}
	}
	// Allow coexistence with symbols (values) - this enables declaration merging for classes
	e.typeAliases[name] = typ
	return true
}

// defineDeclaredAlias is DefineTypeAlias for a type alias declaration. A
// namespace of the name, declared before it or checked for the alias's own
// sake (`type Id = Id.Raw | null; namespace Id { ... }`), merges with it.
func (e *Environment) defineDeclaredAlias(name string, typ types.Type) bool {
	if ns, ok := e.typeAliases[name].(*types.NamespaceType); ok {
		e.recordMergedNamespace(name, ns)
		e.typeAliases[name] = typ
		return true
	}
	return e.DefineTypeAlias(name, typ)
}

// ReplaceTypeAliasLocal rebinds a type name in this scope, for a generic
// interface declaration taking over a non-generic one of the same name.
func (e *Environment) ReplaceTypeAliasLocal(name string, typ types.Type) {
	e.typeAliases[name] = typ
}

// definingScope is the nearest scope from e out that declares the value name.
func (e *Environment) definingScope(name string) *Environment {
	for ; e != nil; e = e.outer {
		if _, ok := e.symbols[name]; ok {
			return e
		}
	}
	return nil
}

// Resolve looks up a *variable* name in the current environment and its outer scopes.
// Returns the type, whether it's constant, and true if found. Otherwise returns nil, false, false.
func (e *Environment) Resolve(name string) (typ types.Type, isConst bool, found bool) {
	// --- DEBUG ---
	if checkerDebug {
		debugPrintf("// [Env Resolve] env=%p, name='%s', outer=%p\n", e, name, e.outer) // Log entry
	}
	if e == nil {
		debugPrintf("// [Env Resolve] ERROR: Attempted to resolve '%s' on nil environment!\n", name)
		// Prevent panic, but this indicates a bug elsewhere.
		return nil, false, false
	}
	if e.symbols == nil {
		debugPrintf("// [Env Resolve] ERROR: env %p has nil symbols map!\n", e)
		// Prevent panic, indicate bug.
		return nil, false, false
	}
	// --- END DEBUG ---

	// Check current scope first
	info, ok := e.symbols[name]
	if ok {
		debugPrintf("// [Env Resolve] Found '%s' in env %p\n", name, e) // DEBUG

		// If this is a forward reference, continue looking in outer scopes for the real type
		if _, isForwardRef := info.Type.(*types.ForwardReferenceType); isForwardRef {
			if e.outer != nil {
				debugPrintf("// [Env Resolve] '%s' is a forward reference, checking outer scope for real type...\n", name)
				outerType, outerIsConst, outerFound := e.outer.Resolve(name)
				if outerFound {
					if checkerDebug {
						debugPrintf("// [Env Resolve] Outer type for '%s': %T = %s\n", name, outerType, outerType.String())
					}
					// Prefer the outer type if it's not also a forward reference
					if _, isOuterForwardRef := outerType.(*types.ForwardReferenceType); !isOuterForwardRef {
						debugPrintf("// [Env Resolve] Using real type from outer scope for '%s'\n", name)
						return outerType, outerIsConst, true
					} else {
						debugPrintf("// [Env Resolve] Outer type for '%s' is also a forward reference\n", name)
					}
				} else {
					debugPrintf("// [Env Resolve] No outer type found for '%s'\n", name)
				}
			}
		}

		return readAlias(info.Type), info.IsConst, true // Return type, const status, and found=true
	}

	if e.settlePending(name) {
		return e.Resolve(name)
	}
	if t, ok := e.exportedValue(name); ok {
		return t, false, true
	}

	// If not found and there's an outer scope, check there recursively
	if e.outer != nil {
		debugPrintf("// [Env Resolve] '%s' not in env %p, checking outer %p...\n", name, e, e.outer) // DEBUG
		return e.outer.Resolve(name)                                                                 // Propagate results from outer scope
	}

	// Not found in any scope
	debugPrintf("// [Env Resolve] '%s' not found in env %p (no outer)\n", name, e) // DEBUG
	return nil, false, false                                                       // Return nil type, isConst=false, found=false
}

// narrowedOutsideFunction reports whether name resolves to a narrowing
// shadow (a non-function scope binding with another binding further out)
// that lies outside the innermost enclosing function scope.
func (e *Environment) narrowedOutsideFunction(name string) bool {
	crossed := false
	for cur := e; cur != nil; cur = cur.outer {
		if _, ok := cur.symbols[name]; ok {
			if !crossed || cur.isFunctionScope || cur.outer == nil {
				return false
			}
			_, _, outer := cur.outer.Resolve(name)
			return outer
		}
		if cur.isFunctionScope {
			crossed = true
		}
	}
	return false
}

// ResolveDeclaredType walks the scope chain to find the outermost (declared) type for a variable,
// skipping narrowed redefinitions in enclosed scopes. This is used for assignment targets where
// TypeScript checks against the declared type, not the narrowed type.
func (e *Environment) ResolveDeclaredType(name string) types.Type {
	if e == nil {
		return nil
	}

	// Walk the chain collecting all definitions of this name
	var outermost types.Type
	current := e
	for current != nil {
		if current.symbols != nil {
			if info, ok := current.symbols[name]; ok {
				outermost = info.Type // Keep overwriting — the last (outermost) one wins
				if current.isFunctionScope {
					// A function scope owns its declarations: a same-named
					// binding further out is shadowed, not the declared type.
					break
				}
			}
		}
		current = current.outer
	}
	return outermost
}

// assignable records what the parameter name of this scope can be assigned.
func (e *Environment) assignable(name string, t types.Type) {
	if e.assignableTypes == nil {
		e.assignableTypes = map[string]types.Type{}
	}
	e.assignableTypes[name] = t
}

// ResolveAssignableType is what name can be assigned: its declared type.
func (e *Environment) ResolveAssignableType(name string) types.Type {
	for env := e; env != nil; env = env.outer {
		if t, ok := env.assignableTypes[name]; ok {
			return t
		}
		if _, ok := env.symbols[name]; ok && env.isFunctionScope {
			break
		}
	}
	return e.ResolveDeclaredType(name)
}

// ResolveType looks up a *type name* (could be alias or primitive) in the current environment and its outer scopes.
// Returns the resolved type and true if found, otherwise nil and false.
func (e *Environment) ResolveType(name string) (types.Type, bool) {
	// --- DEBUG ---
	debugPrintf("// [Env ResolveType] env=%p, name='%s', outer=%p\n", e, name, e.outer)
	if e == nil {
		return nil, false
	} // Safety
	if e.typeAliases == nil {
		debugPrintf("// [Env ResolveType] ERROR: env %p has nil typeAliases map!\n", e)
		return nil, false
	}
	// --- END DEBUG ---

	// 1. Check type aliases in current scope
	typ, ok := e.typeAliases[name]
	if ok {
		return typ, true
	}

	if e.laterInterfaces[name] {
		return e.referenceTo(name), true
	}
	if e.settlePending(name) {
		return e.ResolveType(name)
	}
	if t, ok := e.exportedType(name); ok {
		return t, true
	}
	if e.declaresLater(name) {
		// Hides an outer type or value of the name.
		return e.referenceTo(name), true
	}

	// 2. If not found in current aliases, check outer scopes recursively
	if e.outer != nil {
		debugPrintf("// [Env ResolveType] Alias '%s' not in env %p, checking outer %p...\n", name, e, e.outer)
		return e.outer.ResolveType(name)
	}

	// 3. If not found in any alias scope, check built-in primitives (only at global level?)
	//    (This check is actually done in the Checker's resolveTypeAnnotation after trying env.ResolveType)

	debugPrintf("// [Env ResolveType] Alias '%s' not found in env %p (no outer)\n", name, e)
	return nil, false
}

// ResolveTypeLocal looks up a type alias only in the current scope. Declaration
// merging uses this so a nested namespace/interface does not accidentally merge
// with an outer declaration of the same name.
func (e *Environment) ResolveTypeLocal(name string) (types.Type, bool) {
	if e == nil || e.typeAliases == nil {
		return nil, false
	}
	typ, ok := e.typeAliases[name]
	return typ, ok
}

// GetAllTypeAliases returns all type aliases in the current environment (not including outer scopes)
func (e *Environment) GetAllTypeAliases() map[string]types.Type {
	if e.typeAliases == nil {
		return make(map[string]types.Type)
	}

	// Create a copy to avoid external modifications
	result := make(map[string]types.Type)
	for name, typ := range e.typeAliases {
		result[name] = typ
	}
	return result
}

// GetAllVariables returns all variables in the current environment (not including outer scopes)
func (e *Environment) GetAllVariables() map[string]SymbolInfo {
	if e.symbols == nil {
		return make(map[string]SymbolInfo)
	}

	// Create a copy to avoid external modifications
	result := make(map[string]SymbolInfo)
	for name, symbolInfo := range e.symbols {
		result[name] = symbolInfo
	}
	return result
}

// --- NEW: Function Overload Support ---

// AddOverloadSignature adds a function signature to the pending overloads for the given function name.
func (e *Environment) AddOverloadSignature(name string, sig *parser.FunctionSignature) {
	if e.pendingOverloads == nil {
		e.pendingOverloads = make(map[string][]*parser.FunctionSignature)
	}
	e.pendingOverloads[name] = append(e.pendingOverloads[name], sig)
}

// GetPendingOverloads returns the pending overload signatures for the given function name.
func (e *Environment) GetPendingOverloads(name string) []*parser.FunctionSignature {
	if e.pendingOverloads == nil {
		return nil
	}
	return e.pendingOverloads[name]
}

// GetAllPendingOverloads returns all pending overload signatures in this environment.
func (e *Environment) GetAllPendingOverloads() map[string][]*parser.FunctionSignature {
	return e.pendingOverloads
}

// CompleteOverloadedFunction creates a unified ObjectType from pending signatures,
// then stores it and clears the pending overloads.
func (e *Environment) CompleteOverloadedFunction(name string, overloadSignatures []*types.Signature) bool {
	// Create the unified overloaded function type as ObjectType with multiple call signatures
	overloadedFunc := &types.ObjectType{
		Properties:     make(map[string]types.Type),
		CallSignatures: overloadSignatures,
	}

	// Store it
	if e.overloadedFunctions == nil {
		e.overloadedFunctions = make(map[string]*types.ObjectType)
	}
	e.overloadedFunctions[name] = overloadedFunc

	// Clear pending overloads for this function
	if e.pendingOverloads != nil {
		delete(e.pendingOverloads, name)
	}

	// Define the function in the environment with the unified overloaded type
	return e.Update(name, overloadedFunc)
}

// --- NEW: Unified Type System Helpers ---

// CompleteOverloadedFunctionUTS creates an ObjectType with multiple call signatures
// from pending signatures and implementation, then stores it and clears the pending overloads.
// This is the UTS replacement for CompleteOverloadedFunction.
func (e *Environment) CompleteOverloadedFunctionUTS(name string, overloadSignatures []*types.Signature, implementation *types.Signature) bool {
	// The implementation signature is not callable from outside: only the
	// declared overloads are visible to callers.
	obj := &types.ObjectType{
		Properties:     make(map[string]types.Type),
		CallSignatures: append([]*types.Signature(nil), overloadSignatures...),
	}

	// Clear pending overloads for this function
	if e.pendingOverloads != nil {
		delete(e.pendingOverloads, name)
	}

	// Define the function in the environment with the unified object type
	return e.Update(name, obj)
}

// ResolveOverloadedFunction looks up an overloaded function by name in this environment and outer scopes.
func (e *Environment) ResolveOverloadedFunction(name string) (*types.ObjectType, bool) {
	// Check current scope
	if e.overloadedFunctions != nil {
		if overloaded, exists := e.overloadedFunctions[name]; exists {
			return overloaded, true
		}
	}

	// Check outer scopes
	if e.outer != nil {
		return e.outer.ResolveOverloadedFunction(name)
	}

	return nil, false
}

// IsOverloadedFunction checks if a function name has overloads (either pending or completed).
func (e *Environment) IsOverloadedFunction(name string) bool {
	// Check completed overloads (legacy or unified)
	if e.overloadedFunctions != nil {
		if _, exists := e.overloadedFunctions[name]; exists {
			return true
		}
	}

	// Check if the function has multiple call signatures (indicating overloads)
	if e.overloadedFunctions != nil {
		if unified, exists := e.overloadedFunctions[name]; exists {
			// Verify it actually has multiple call signatures
			if len(unified.CallSigs()) > 1 {
				return true
			}
		}
	}

	// Check pending overloads
	if e.pendingOverloads != nil {
		if sigs := e.pendingOverloads[name]; len(sigs) > 0 {
			return true
		}
	}

	// Check outer scopes
	if e.outer != nil {
		return e.outer.IsOverloadedFunction(name)
	}

	return false
}

// --- Type Parameter Management ---

// DefineTypeParameter defines a type parameter in the current scope.
// Returns true if successful, false if the parameter name already exists.
func (e *Environment) DefineTypeParameter(name string, param *types.TypeParameter) bool {
	if e.typeParameters == nil {
		e.typeParameters = make(map[string]*types.TypeParameter)
	}

	// Check if type parameter already exists in current scope
	if _, exists := e.typeParameters[name]; exists {
		return false
	}

	e.typeParameters[name] = param
	return true
}

// ResolveTypeParameter looks up a type parameter by name.
// It searches the current scope and outer scopes.
// Returns the TypeParameter and true if found, nil and false otherwise.
func (e *Environment) ResolveTypeParameter(name string) (*types.TypeParameter, bool) {
	// Check current scope
	if e.typeParameters != nil {
		if param, exists := e.typeParameters[name]; exists {
			return param, true
		}
	}

	// Check outer scopes
	if e.outer != nil {
		return e.outer.ResolveTypeParameter(name)
	}

	return nil, false
}

// keepsTypeParameter reports whether widening leaves param as it is: it is
// declared around the code being checked, or stays open in the result of the
// call whose type arguments are being inferred.
func (c *Checker) keepsTypeParameter(param *types.TypeParameter) bool {
	if slices.Contains(c.carriedTypeParams, param) {
		return true
	}
	for e := c.env; e != nil; e = e.outer {
		if e.typeParameters[param.Name] == param {
			return true
		}
	}
	return false
}

// IsTypeParameterInScope checks if a type parameter name is currently in scope.
func (e *Environment) IsTypeParameterInScope(name string) bool {
	_, found := e.ResolveTypeParameter(name)
	return found
}

// InGenericScope reports whether any type parameter is in scope.
func (e *Environment) InGenericScope() bool {
	for ; e != nil; e = e.outer {
		if len(e.typeParameters) > 0 {
			return true
		}
	}
	return false
}

// GetCurrentScopeTypeParameters returns all type parameters defined in the current scope.
// This is useful for creating generic function types.
func (e *Environment) GetCurrentScopeTypeParameters() map[string]*types.TypeParameter {
	if e.typeParameters == nil {
		return make(map[string]*types.TypeParameter)
	}

	// Return a copy to prevent external modification
	result := make(map[string]*types.TypeParameter)
	for name, param := range e.typeParameters {
		result[name] = param
	}
	return result
}

// ClearTypeParameters removes all type parameters from the current scope.
// This is useful when exiting a generic function.
func (e *Environment) ClearTypeParameters() {
	if e.typeParameters != nil {
		e.typeParameters = make(map[string]*types.TypeParameter)
	}
}

// --- With statement support methods ---

// PushWithObject adds a new with object to the current environment's stack
func (e *Environment) PushWithObject(withObj WithObject) {
	e.withObjects = append(e.withObjects, withObj)
}

// PopWithObject removes the most recent with object from the stack
func (e *Environment) PopWithObject() {
	if len(e.withObjects) > 0 {
		e.withObjects = e.withObjects[:len(e.withObjects)-1]
	}
}

// ResolveWithFallback tries to resolve an identifier, checking with objects if not found as a variable
// Returns: (type, isFromWith, found)
func (e *Environment) ResolveWithFallback(name string) (types.Type, bool, bool) {
	if checkerDebug {
		debugPrintf("// [Env ResolveWithFallback] Looking for '%s', withObjects count: %d\n", name, len(e.withObjects))
	}

	// First try normal variable resolution
	if info, found := e.symbols[name]; found {
		debugPrintf("// [Env ResolveWithFallback] Found '%s' as regular variable\n", name)
		return info.Type, false, true
	}

	// If not found in current scope, check with objects
	for i := len(e.withObjects) - 1; i >= 0; i-- {
		withObj := e.withObjects[i]
		if checkerDebug {
			debugPrintf("// [Env ResolveWithFallback] Checking with object %d for '%s', properties: %d\n", i, name, len(withObj.Properties))
		}
		if propType, exists := withObj.Properties[name]; exists {
			if checkerDebug {
				debugPrintf("// [Env ResolveWithFallback] Found '%s' in with object as property type: %s\n", name, propType.String())
			}
			return propType, true, true
		}
	}

	// If not found in current scope's with objects, check outer scope
	if e.outer != nil {
		return e.outer.ResolveWithFallback(name)
	}

	debugPrintf("// [Env ResolveWithFallback] '%s' not found anywhere\n", name)
	return nil, false, false
}

// PrimitivePrototypeNames lists the members of a primitive's prototype
// ("string", "number", "array", ...), sorted.
func (e *Environment) PrimitivePrototypeNames(primitiveName string) []string {
	for current := e; current != nil; current = current.outer {
		if current.primitivePrototypes != nil {
			if members := current.prototypeMembers(primitiveName, nil); members != nil {
				return types.SortedPropertyNames(members)
			}
			return nil
		}
	}
	return nil
}

// newGlobalAugmentationEnvironment is the scope of a `declare global { ... }`
// body: what it declares goes into global (the maps are shared), while names
// not declared there resolve through lexical, the enclosing module scope.
func newGlobalAugmentationEnvironment(global, lexical *Environment) *Environment {
	env := NewFunctionEnvironment(lexical)
	env.symbols = global.symbols
	env.typeAliases = global.typeAliases
	env.pendingOverloads = global.pendingOverloads
	env.overloadedFunctions = global.overloadedFunctions
	env.augmentsGlobal = true
	return env
}

// recordMergedNamespace records ns as the namespace merged with the
// declaration that has name's type in this scope.
func (e *Environment) recordMergedNamespace(name string, ns *types.NamespaceType) {
	if e.mergedNamespaces == nil {
		e.mergedNamespaces = map[string]*types.NamespaceType{}
	}
	e.mergedNamespaces[name] = ns
}

// ResolveMergedNamespace finds the namespace merged with the declaration
// name resolves to, or nil: the nearest scope declaring name decides.
func (e *Environment) ResolveMergedNamespace(name string) *types.NamespaceType {
	for env := e; env != nil; env = env.outer {
		env.settlePendingChildren(name)
		if ns := env.mergedNamespaces[name]; ns != nil {
			return ns
		}
		if _, ok := env.typeAliases[name]; ok {
			return nil
		}
		if _, ok := env.symbols[name]; ok {
			return nil
		}
	}
	return nil
}

// ResolveQualifier finds the namespace name refers to at the start of a
// qualified type name, when the type of that name is something else, or nil.
// An interface or a class alone has no such meaning and does not hide a
// namespace further out: express-serve-static-core declares an `interface
// Express`, and its Request extends the global namespace's Express.Request.
func (e *Environment) ResolveQualifier(name string) *types.NamespaceType {
	for env := e; env != nil; env = env.outer {
		env.settlePendingChildren(name)
		if ns := env.mergedNamespaces[name]; ns != nil {
			return ns
		}
		t, hasType := env.typeAliases[name]
		if _, hasValue := env.symbols[name]; !hasType && !hasValue {
			continue
		}
		switch tt := types.GetEffectiveType(t).(type) {
		case *types.NamespaceType:
			return tt
		case *types.ObjectType, *types.GenericType:
		default:
			return nil // an import, an enum: it may have the meaning itself
		}
	}
	return nil
}

func (e *Environment) recordRequireAlias(name, spec string) {
	if e.requireAliases == nil {
		e.requireAliases = map[string]string{}
	}
	e.requireAliases[name] = spec
}

// ResolveRequireAlias is the module name is a `require` alias of, or "".
func (e *Environment) ResolveRequireAlias(name string) string {
	for env := e; env != nil; env = env.outer {
		if spec, ok := env.requireAliases[name]; ok {
			return spec
		}
		if _, ok := env.typeAliases[name]; ok {
			return ""
		}
		if _, ok := env.symbols[name]; ok {
			return ""
		}
	}
	return ""
}

// libGlobalInterfaces maps a lib global value to the interface lib.d.ts
// declares it with (`declare var Date: DateConstructor`), which its type
// prints as; the ones whose instances are a non-generic interface of the
// global's own name (`new Date()` is a `Date`) are marked true.
var libGlobalInterfaces = map[string]struct {
	iface    string
	instance bool
}{
	"Object": {"ObjectConstructor", false}, "Function": {"FunctionConstructor", false},
	"String": {"StringConstructor", true}, "Number": {"NumberConstructor", true},
	"Boolean": {"BooleanConstructor", true}, "Symbol": {"SymbolConstructor", false},
	"BigInt": {"BigIntConstructor", false}, "Date": {"DateConstructor", true},
	"RegExp": {"RegExpConstructor", true}, "Error": {"ErrorConstructor", true},
	"EvalError": {"EvalErrorConstructor", true}, "RangeError": {"RangeErrorConstructor", true},
	"ReferenceError": {"ReferenceErrorConstructor", true}, "SyntaxError": {"SyntaxErrorConstructor", true},
	"TypeError": {"TypeErrorConstructor", true}, "URIError": {"URIErrorConstructor", true},
	"Array": {"ArrayConstructor", false}, "Promise": {"PromiseConstructor", false},
	"Map": {"MapConstructor", false}, "Set": {"SetConstructor", false},
	"WeakMap": {"WeakMapConstructor", false}, "WeakSet": {"WeakSetConstructor", false},
	"Proxy": {"ProxyConstructor", false}, "ArrayBuffer": {"ArrayBufferConstructor", true},
	"Math": {"Math", false}, "JSON": {"JSON", false},
}

// libInterfaceNames are lib interfaces the builtins declare as type names
// whose types print by that name.
var libInterfaceNames = map[string]bool{
	"IArguments": true, "TemplateStringsArray": true, "PropertyDescriptor": true,
	"RegExpMatchArray": true, "RegExpExecArray": true,
}

// nameLibGlobal names the type of a lib global value (and, for a
// constructor of a named instance interface, its instances) as lib.d.ts does.
func nameLibGlobal(name string, typ types.Type) {
	if name == "IArguments" {
		if obj, ok := typ.(*types.ObjectType); ok {
			nameLibType(obj, name)
		}
		return
	}
	lib, ok := libGlobalInterfaces[name]
	if !ok {
		return
	}
	obj, ok := typ.(*types.ObjectType)
	if !ok {
		return
	}
	nameLibType(obj, lib.iface)
	if !lib.instance {
		return
	}
	for _, sigs := range [][]*types.Signature{obj.ConstructSigs(), obj.CallSigs()} {
		for _, sig := range sigs {
			if inst, ok := sig.ReturnType.(*types.ObjectType); ok && len(inst.Props()) > 0 {
				nameLibType(inst, name)
				return
			}
		}
	}
}

func nameLibType(obj *types.ObjectType, name string) {
	if obj.LibName == "" && obj.DisplayName == "" && obj.GenericName == "" {
		obj.LibName = name
	}
}
