package checker

import (
	"strings"
	"sync"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// GlobalDeclarations collects the global declarations of the files a
// program checks, shared by the per-module checkers: `declare global { ... }`
// blocks and the top-level declarations of script files (a declaration file
// such as vitest/globals, or a script without imports or exports). tsc sees
// every file's globals everywhere; here a file sees those of the files
// checked before it, so a host checks the global files first.
type GlobalDeclarations struct {
	mu     sync.Mutex
	values map[string]types.Type
	types  map[string]types.Type

	// SeveralFiles says that the program has more files than one to check.
	SeveralFiles bool

	lateBases []lateBase
	derived   map[*types.ObjectType][]*types.ObjectType
	// declarations are the declarations of each interface, by its type or a
	// generic one's body (see reopened.go).
	declarations map[*types.ObjectType][]*parser.InterfaceDeclaration

	instCache *instantiationCache

	// augmentations are the module augmentations waiting for their target
	// module's exports, by the target's resolved path (see augment.go).
	augmentations map[string][]moduleAugmentation

	// ambient are the modules ambient module declarations declare, by name
	// (see ambient_modules.go).
	ambient map[string]*ambientModule
	// lateAliases are exports that name an ambient module still to be
	// declared.
	lateAliases []lateAlias

	// umd are the UMD globals (`export as namespace Name`) by name, with
	// the value each stands for (see umd_globals.go).
	umd map[string]types.Type
}

// NewGlobalDeclarations returns an empty registry.
func NewGlobalDeclarations() *GlobalDeclarations {
	return &GlobalDeclarations{
		values:    map[string]types.Type{},
		types:     map[string]types.Type{},
		instCache: newInstantiationCache(),
	}
}

// SetSharedGlobals makes the checker see the registry's declarations as
// globals and publish its file's global declarations to it.
func (c *Checker) SetSharedGlobals(g *GlobalDeclarations) {
	c.sharedGlobals = g
	c.instCache = g.instCache
	c.instCache.addLib(c.builtinEnv.libGenerics)
}

// importSharedGlobals defines the registry's declarations in env (the global
// scope). They replace env's own: a registry entry is a global a file
// declared or merged into (`declare global { interface EventTarget {...} }`
// over the any-typed lib stub, or an augmented built-in interface), so it is
// the more complete declaration.
func (c *Checker) importSharedGlobals(env *Environment) {
	g := c.sharedGlobals
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for name, t := range g.types {
		env.typeAliases[name] = t
	}
	for name, t := range g.values {
		if sym, exists := env.symbols[name]; exists {
			sym.Type = t
			env.symbols[name] = sym
		} else {
			env.Define(name, t, false)
		}
	}
}

// globalsSnapshot records what env declares, so the declarations a file adds
// or replaces can be published after it is checked.
type globalsSnapshot struct {
	values map[string]types.Type
	types  map[string]types.Type
}

func snapshotGlobals(env *Environment) globalsSnapshot {
	s := globalsSnapshot{values: make(map[string]types.Type, len(env.symbols)), types: make(map[string]types.Type, len(env.typeAliases))}
	for name, sym := range env.symbols {
		s.values[name] = sym.Type
	}
	for name, t := range env.typeAliases {
		s.types[name] = t
	}
	return s
}

// publishGlobals adds the global declarations env gained or replaced since
// the snapshot to the registry. (Merging into an interface mutates it in
// place, so an augmented registry entry needs no republishing.)
func (c *Checker) publishGlobals(env *Environment, before globalsSnapshot) {
	g := c.sharedGlobals
	if g == nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	// A module's imports are bound in the environment it shares with the
	// globals (see ModuleEnvironment.DefineImport), but they are its own
	// names, not globals other files see.
	var imported map[string]*ImportBinding
	if c.moduleEnv != nil {
		imported = c.moduleEnv.ImportedNames
	}
	for name, sym := range env.symbols {
		if _, isImport := imported[name]; isImport {
			continue
		}
		prev, seen := before.values[name]
		if sym.Type == nil || seen && prev == sym.Type {
			continue
		}
		// A redeclaration that came out any (@types/node's `var
		// ReadableStream: typeof globalThis extends { onmessage: any;
		// ReadableStream: infer T } ? T : ...`, which tsc resolves to the
		// first declaration, the DOM's) does not replace a typed global.
		// FIXME: tsc keeps the first declaration's type for every `var`.
		if seen && prev != nil && prev != types.Any && sym.Type == types.Any {
			continue
		}
		g.values[name] = sym.Type
	}
	for name, t := range env.typeAliases {
		if _, isImport := imported[name]; isImport {
			continue
		}
		if prev, seen := before.types[name]; t != nil && (!seen || prev != t) {
			g.types[name] = t
		}
	}
	g.resolveLateBases()
}

// lateBase is an interface whose extends clause names a global that was still
// the any-typed lib stub when it was declared: @types/node's
// `interface AbortSignal extends EventTarget` in web-globals/abortcontroller.d.ts
// is checked before web-globals/events.d.ts declares EventTarget. tsc merges
// every file's globals before checking; here the base's members are copied
// in once a file publishes the declaration.
type lateBase struct {
	derived *types.ObjectType
	name    string
}

// recordLateBase notes that derived extends the global name, not declared yet.
func (c *Checker) recordLateBase(derived *types.ObjectType, name string) {
	g := c.sharedGlobals
	if g == nil || derived == nil {
		return
	}
	g.mu.Lock()
	g.lateBases = append(g.lateBases, lateBase{derived: derived, name: name})
	g.mu.Unlock()
}

// recordDerived notes that derived copied base's members, so members base
// gains late reach derived too.
func (c *Checker) recordDerived(base, derived *types.ObjectType) {
	g := c.sharedGlobals
	if g == nil || base == nil || derived == nil || base == derived {
		return
	}
	g.mu.Lock()
	if g.derived == nil {
		g.derived = map[*types.ObjectType][]*types.ObjectType{}
	}
	g.derived[base] = append(g.derived[base], derived)
	g.mu.Unlock()
}

// resolveLateBases copies the members of the globals pending interfaces name
// once they are declared. Called with g.mu held.
func (g *GlobalDeclarations) resolveLateBases() {
	if len(g.lateBases) == 0 {
		return
	}
	pending := g.lateBases[:0]
	for _, lb := range g.lateBases {
		base, ok := types.GetEffectiveType(g.types[lb.name]).(*types.ObjectType)
		if !ok {
			pending = append(pending, lb)
			continue
		}
		g.inheritLate(base, lb.derived, map[*types.ObjectType]bool{})
		g.derived[base] = append(g.derived[base], lb.derived)
	}
	g.lateBases = pending
}

// inheritLate gives derived (and what derives from it) the members of base it
// does not declare itself.
func (g *GlobalDeclarations) inheritLate(base, derived *types.ObjectType, seen map[*types.ObjectType]bool) {
	if seen[derived] || base == derived {
		return
	}
	seen[derived] = true
	if !inheritMissing(base, derived) {
		return
	}
	for _, next := range g.derived[derived] {
		g.inheritLate(derived, next, seen)
	}
}

// inheritMissing gives derived the members of base it lacks. It reports
// whether there were any.
func inheritMissing(base, derived *types.ObjectType) bool {
	added := false
	view := base.UnboundView()
	template := derived.HoldsThisUnbound() || len(derived.GenericArgs) > 0
	for _, name := range view.PropertyNames() {
		if _, exists := derived.Props()[name]; exists {
			continue
		}
		mentionsThis := inheritedMemberMentionsThis(view, name)
		derived.SetInterfaceProperty(name, view.Props()[name], mentionsThis, template)
		if mentionsThis && !template && !derived.IsClassInstance() {
			derived.Props()[name] = types.BindThis(view.Props()[name], derived)
		}
		if base.OptionalProps()[name] {
			derived.OptionalProps()[name] = true
		}
		setReadonlyProperty(derived, name, base.ReadOnlyProps()[name])
		if base.StringKeyNames()[name] {
			derived.NoteStringKey(name)
		}
		added = true
	}
	return added
}

// libInterfaceValue is the lib global whose type lib.d.ts declares as the
// interface iface (`declare var Symbol: SymbolConstructor`), or "".
func libInterfaceValue(iface string) string {
	if iface == "Math" || iface == "JSON" {
		return iface
	}
	value, ok := strings.CutSuffix(iface, "Constructor")
	if ok && libGlobalInterfaces[value].iface == iface {
		return value
	}
	return ""
}

// builtinInterface is the instance type of the built-in class name, which an
// interface of that name declared in the global scope (a script's top level
// or a `declare global` block) merges into, as it would with the lib's
// `interface Date`. Built-in types are made per checker, so merging into them
// changes no other program. nil when name is no built-in class there.
func (c *Checker) builtinInterface(name string) *types.ObjectType {
	g := c.globalScope
	if g == nil || (c.env != g && !c.env.augmentsGlobal) {
		return nil
	}
	if value := libInterfaceValue(name); value != "" && g.builtinNames[value] {
		// `interface SymbolConstructor` is the type of the value Symbol.
		obj, _ := g.symbols[value].Type.(*types.ObjectType)
		return obj
	}
	if !g.builtinNames[name] {
		return nil
	}
	sym, ok := g.symbols[name]
	if !ok {
		return nil
	}
	ctor, ok := sym.Type.(*types.ObjectType)
	if !ok {
		return nil
	}
	// The instance type a type annotation names (see resolveTypeAnnotation):
	// some built-ins are modelled as callables returning it.
	sigs := ctor.ConstructSigs()
	if len(sigs) == 0 {
		sigs = ctor.CallSigs()
	}
	if len(sigs) == 0 {
		return nil
	}
	inst, ok := sigs[0].ReturnType.(*types.ObjectType)
	if !ok || inst == ctor {
		return nil
	}
	return inst
}

// DeclareForward declares name as an any-typed global unless the registry
// already has it. A script's `var` is visible to the scripts checked before
// it, as tsc sees every file's globals everywhere; the file's own declaration
// replaces the placeholder when it is checked.
func (g *GlobalDeclarations) DeclareForward(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.values[name]; !ok {
		g.values[name] = types.Any
	}
}

// IsOwnScopeCommonJSModule reports whether a JavaScript program is a
// CommonJS module whose top-level declarations stay out of the global scope.
func IsOwnScopeCommonJSModule(program *parser.Program) bool { return cjsOwnScope(program) }
