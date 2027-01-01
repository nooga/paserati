package checker

import (
	"fmt"
	"strings"

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// checkNamespaceDeclaration handles `namespace X { ... }`, `export namespace X { ... }`,
// and `declare namespace X { ... }` declarations.
//
// Semantics (matching tsc):
//   - The namespace name is bound BOTH in the VALUE env (to the runtime ObjectType
//     describing exported value bindings) AND in the TYPE env (to the
//     NamespaceType wrapper, which also carries TypeMembers).
//   - A second `namespace X` block in the same scope MERGES into the existing
//     NamespaceType.
//   - Inside the body, only `export ...` declarations contribute to the
//     namespace's exports; non-exported declarations are local to the body env.
//   - `declare namespace` is type-only (no runtime effect), but contributes the
//     same bindings.
type pendingNamespace struct {
	decl     *parser.NamespaceDeclaration
	exported bool
}

// checkPendingNamespace checks a top-level namespace declaration in Pass 1,
// unless a qualified type name met earlier already checked it on demand.
func (c *Checker) checkPendingNamespace(node *parser.NamespaceDeclaration, exported bool) {
	if c.earlyNamespaces[node] {
		return
	}
	c.earlyNamespaces[node] = true
	if node.Name != nil {
		if rest := c.pendingNamespaces[node.Name.Value]; len(rest) > 0 && rest[0].decl == node {
			c.pendingNamespaces[node.Name.Value] = rest[1:]
		}
	}
	c.checkNamespaceDeclaration(node)
	if exported {
		c.processExportDeclaration(node)
	}
}

// resolvePendingNamespace checks the top-level declarations of namespace name
// that Pass 1 has not reached yet, so a qualified type name in an earlier
// declaration (`interface S { p: S.P }` before `namespace S`) sees its members.
func (c *Checker) resolvePendingNamespace(name string) {
	// One declaration at a time: a name met while checking it may be in one
	// of the others.
	for len(c.pendingNamespaces[name]) > 0 {
		next := c.pendingNamespaces[name][0]
		c.pendingNamespaces[name] = c.pendingNamespaces[name][1:]
		c.inScope(c.pendingAliasEnv, func() { c.checkPendingNamespace(next.decl, next.exported) })
	}
}

func (c *Checker) checkNamespaceDeclaration(node *parser.NamespaceDeclaration) {
	if node == nil || node.Name == nil {
		return
	}
	name := node.Name.Value
	exportedDecl := c.nsDeclExported || node.IsExported
	c.nsDeclExported = false

	// 1. Get-or-create the NamespaceType in the current scope. We look in the
	//    type env: a NamespaceType always lives there.
	var nsType *types.NamespaceType
	var ambientMod *ambientModule
	augments := false
	if node.AmbientModule {
		// `declare module "m"` / `declare global`: check the body, bind no name.
		switch {
		case c.isModuleAugmentation(node):
			nsType = types.NewNamespaceType(name)
			nsType.Declare = true
			c.augmentations = append(c.augmentations, moduleAugmentation{specifier: name, ns: nsType})
			augments = true
		case name != "global" && c.sharedGlobals != nil && c.namespaceBodyDepth == 0:
			// An ambient module declaration in a script file declares the
			// module "m", merged with its other declarations.
			ambientMod = c.sharedGlobals.ambientModuleFor(name)
			nsType = ambientMod.ns
			c.sharedGlobals.mu.Lock()
			ambientMod.shorthand = node.Shorthand && (!ambientMod.declared || ambientMod.shorthand)
			ambientMod.declared = true
			if module := reexportedModule(node.Body); module != "" {
				ambientMod.reexports = module
			}
			c.sharedGlobals.mu.Unlock()
		default:
			nsType = types.NewNamespaceType(name)
			nsType.Declare = true
		}
	} else if existing, found := c.env.ResolveTypeLocal(name); found {
		if c.env.seededNamespaces[name] && !exportedDecl {
			// A non-exported namespace does not merge with the exported
			// namespace of the same name an earlier body of the parent
			// declared: it is a separate local declaration.
			delete(c.env.typeAliases, name)
			delete(c.env.symbols, name)
			delete(c.env.seededNamespaces, name)
		} else if ns, ok := existing.(*types.NamespaceType); ok {
			nsType = ns
		} else if ns := c.env.mergedNamespaces[name]; ns != nil {
			nsType = ns
		}
	}
	if nsType == nil && !node.AmbientModule {
		nsType = c.env.mergedNamespaces[name]
	}
	if nsType == nil && exportedDecl && c.env.namespace != nil {
		// Declared by another body of the parent since this one began.
		if ns, ok := c.env.namespace.TypeMembers[name].(*types.NamespaceType); ok {
			nsType = ns
			c.env.DefineTypeAlias(name, ns)
			c.env.Define(name, ns.ValueShape, false)
			c.env.MarkBindingKind(name, BindingNamespace)
		}
	}
	if nsType == nil {
		nsType = types.NewNamespaceType(name)
		nsType.Declare = node.Declare
		// Bind in type env (for namespace-qualified type names like N.X).
		if notReached(c.env.typeAliases[name]) || !c.env.DefineTypeAlias(name, nsType) {
			// A class (or other type) of the name has the type: the
			// namespace merged with it is found through mergedNamespaces.
			c.env.recordMergedNamespace(name, nsType)
		}
		// A function or class of the same name merges with the namespace
		// (`declare function e(): e.App; declare namespace e { ... }`, as
		// @types/express declares): the value is callable or constructible
		// and has the namespace's members, so the namespace's values are
		// that value's own members.
		if prev, ok := c.env.symbols[name]; ok && !node.AmbientModule {
			if fn, ok := prev.Type.(*types.ObjectType); ok && (len(fn.CallSigs()) > 0 || len(fn.ConstructSigs()) > 0) {
				nsType.ValueShape = fn
				nsType.Instantiated = true
			}
		}
		// The namespace object prints as `typeof N`, as tsc does.
		if !node.AmbientModule && nsType.ValueShape.DisplayName == "" && nsType.ValueShape.GenericName == "" {
			nsType.ValueShape.DisplayName = "typeof " + c.qualifiedDeclName(name)
		}
		// Bind ValueShape in value env so `N.x` member access resolves through
		// ordinary ObjectType property lookup.
		c.env.Define(name, nsType.ValueShape, false)
		c.env.MarkBindingKind(name, BindingNamespace)
	}

	// The parent has the namespace from here on, not once its body is
	// checked: the body, and the parent's other bodies, may name its members.
	if parent := c.env.namespace; parent != nil && exportedDecl && !node.AmbientModule {
		if _, taken := parent.TypeMembers[name]; !taken && c.env.typeAliases[name] == types.Type(nsType) {
			parent.TypeMembers[name] = nsType
		}
		parent.ValueShape.SetProperty(name, nsType.ValueShape)
	}

	if parser.IsInstantiatedNamespace(node.Body) {
		nsType.Instantiated = true
	}
	if meta := nsType.ValueShape.ClassMeta; meta != nil {
		// Merged with a class: its exported values are public static
		// members of the class.
		defer func() {
			for _, member := range nsType.ValueShape.PropertyNames() {
				if meta.MemberAccess[member] == nil {
					meta.AddMember(member, types.AccessPublic, true, false)
				}
			}
		}()
	}

	// 2. Create an enclosed environment for the body.
	outerEnv := c.env
	// A namespace body is a var scope of its own, like a function body.
	bodyEnv := NewFunctionEnvironment(outerEnv)
	if node.AmbientModule && name == "global" && c.globalScope != nil {
		// `declare global { ... }` declares in the global scope, but its
		// names resolve lexically: the module's own imports and aliases
		// (`type _Request = ...; declare global { interface Request extends
		// _Request {} }`, as @types/node writes) are visible in it.
		bodyEnv = newGlobalAugmentationEnvironment(c.globalScope, outerEnv)
	} else if !node.AmbientModule {
		bodyEnv.namespace = nsType
		if c.namespaceBodies == nil {
			c.namespaceBodies = map[*types.NamespaceType][]*Environment{}
		}
		c.namespaceBodies[nsType] = append(c.namespaceBodies[nsType], bodyEnv)
	}
	c.env = bodyEnv

	// Members of an ambient namespace are exported with or without the
	// `export` keyword.
	outerAmbient := c.inAmbientNamespace
	c.inAmbientNamespace = outerAmbient || node.Declare
	c.namespaceBodyDepth++
	outerNames := c.namespaceNames
	bodyNames := append(outerNames[:len(outerNames):len(outerNames)], name)
	if node.AmbientModule {
		bodyNames = outerNames
	}
	c.namespaceNames = bodyNames
	defer func() {
		c.inAmbientNamespace = outerAmbient
		c.namespaceBodyDepth--
		c.namespaceNames = outerNames
	}()

	// Seed bodyEnv with existing NAMESPACE children from nsType so that merge passes
	// find and reuse child namespaces. Only seed NamespaceType members — other types
	// (classes, interfaces, enums) should be free to re-declare in merge bodies.
	for childName, childT := range nsType.TypeMembers {
		if nsChild, ok := childT.(*types.NamespaceType); ok {
			bodyEnv.DefineTypeAlias(childName, nsChild)
			bodyEnv.Define(childName, nsChild.ValueShape, false)
			if bodyEnv.seededNamespaces == nil {
				bodyEnv.seededNamespaces = make(map[string]bool)
			}
			bodyEnv.seededNamespaces[childName] = true
		}
	}

	if augments {
		c.bindAugmentedModule(node, bodyEnv)
	}

	// 3. Walk each body statement and dispatch. We deliberately use a single-
	//    pass walk inside namespaces (good enough for our smoke tests; can be
	//    upgraded to multi-pass if needed later).
	if ambientMod != nil && node.Body != nil {
		// The module's other declarations' types are visible by bare name
		// (and an interface declared again merges with them), and the
		// body's imports are bound before its declarations resolve.
		for typeName, t := range nsType.TypeMembers {
			if _, isNs := t.(*types.NamespaceType); !isNs {
				bodyEnv.DefineTypeAlias(typeName, t)
			}
		}
		c.bindAmbientModuleImports(node.Body, bodyEnv)
	}
	if node.Body != nil {
		// Mirror the top-level checker passes:
		//   Pass A: interfaces, type aliases, classes, nested namespaces (types).
		//   Pass B: hoist function signatures (so interfaces are available for
		//           parameter type resolution).
		//   Pass C: visit remaining body statements.
		// While the top-level passes run, the body's value statements wait
		// until Pass 2.5: they may reference top-level functions, variables and
		// classes that are only declared by Pass 2. The queue slot is reserved
		// first so an enclosing namespace's body runs before its nested ones.
		slot := -1
		if c.deferMethodBodies && c.blockDepth == 0 && c.functionNestingDepth == 0 {
			slot = len(c.deferredMethodBodies)
			c.deferredMethodBodies = append(c.deferredMethodBodies, deferredMethodBodyCheck{})
		}
		bodyEnv.declareLater(node.Body.Statements)
		c.preprocessNamespaceTypes(node.Body, nsType)
		if slot >= 0 {
			slot = c.moveClassBodiesBeforeSlot(slot)
		}
		// Names the body's var statements declare must exist while the
		// function signatures are hoisted (`typeof a` in a parameter type).
		c.hoistAnnotatedNamespaceVars(node.Body, bodyEnv, nsType)
		c.hoistVarNames(bodyEnv, node.Body.Statements)
		c.hoistNamespaceFunctions(node.Body, bodyEnv, nsType)

		ambientBody := c.inAmbientNamespace
		runBody := func() {
			// The body may run after checkNamespaceDeclaration returned (it is
			// deferred to Pass 2.5), so its ambient/namespace context is
			// re-established here.
			prevEnv := c.env
			prevAmbient := c.inAmbientNamespace
			prevModule := c.currentAmbientModule
			c.env = bodyEnv
			c.inAmbientNamespace = ambientBody
			c.currentAmbientModule = ambientMod
			c.namespaceBodyDepth++
			prevNames := c.namespaceNames
			c.namespaceNames = bodyNames
			defer func() {
				c.inAmbientNamespace = prevAmbient
				c.currentAmbientModule = prevModule
				c.namespaceBodyDepth--
				c.namespaceNames = prevNames
			}()
			// Exported values of earlier declarations of this namespace are
			// visible by bare name in a merged body. (Done here, not before
			// the body is queued: earlier bodies publish their exports when
			// they run.)
			for valueName, valueType := range nsType.ValueShape.Props() {
				if _, isNs := nsType.TypeMembers[valueName].(*types.NamespaceType); isNs {
					continue
				}
				bodyEnv.Define(valueName, valueType, false)
			}
			c.hoistVarNames(bodyEnv, node.Body.Statements)
			c.preRegisterBlockScoped(node.Body.Statements)
			c.checkNamespaceStatements(node.Body.Statements, nsType)
			c.checkNamespaceOverloads(node, bodyEnv)
			c.env = prevEnv
		}
		if slot >= 0 {
			// The enclosing body runs it where it reaches the declaration:
			// what follows may use the variables it exports.
			waiting := true
			run := func() {
				if waiting {
					waiting = false
					runBody()
				}
			}
			if c.waitingNamespaceBodies == nil {
				c.waitingNamespaceBodies = map[*parser.NamespaceDeclaration]func(){}
			}
			c.waitingNamespaceBodies[node] = run
			c.deferredMethodBodies[slot] = deferredMethodBodyCheck{env: bodyEnv, run: run}
		} else {
			runBody()
		}
	}

	// 5. Restore env.
	c.env = outerEnv
}

// moveClassBodiesBeforeSlot reorders the deferred queue so the method bodies of
// the classes declared in a namespace body (queued while its types were
// preprocessed, after the body's reserved slot) run before the body's own
// statements. A statement such as `var c = new C(); c.get()` then sees the
// return types inferred for C's accessors and methods, as tsc's lazy inference
// gives it. It returns the slot's new index.
func (c *Checker) moveClassBodiesBeforeSlot(slot int) int {
	queue := c.deferredMethodBodies
	var classes, rest []deferredMethodBodyCheck
	for _, d := range queue[slot+1:] {
		if d.run == nil && d.body != nil {
			classes = append(classes, d)
		} else {
			rest = append(rest, d)
		}
	}
	if len(classes) == 0 {
		return slot
	}
	moved := append([]deferredMethodBodyCheck{}, queue[:slot]...)
	moved = append(moved, classes...)
	newSlot := len(moved)
	moved = append(moved, queue[slot])
	moved = append(moved, rest...)
	c.deferredMethodBodies = moved
	return newSlot
}

// preprocessNamespaceTypes does an early pass over the body that processes
// type-only members (interfaces, type aliases, classes, nested namespaces) so
// they become available before function signatures are hoisted. This mirrors
// how the top-level checker handles these in Pass 1 before Pass 2 hoisting.
func (c *Checker) preprocessNamespaceTypes(body *parser.BlockStatement, nsType *types.NamespaceType) {
	process := func(inner parser.Statement, exported bool) {
		switch n := inner.(type) {
		case *parser.ImportEqualsDeclaration:
			typeSide, valueSide := c.checkImportEqualsDeclaration(n)
			if n.IsExported && n.Name != nil {
				if typeSide != nil {
					nsType.TypeMembers[n.Name.Value] = typeSide
				}
				if valueSide != nil {
					nsType.ValueShape.SetProperty(n.Name.Value, valueSide)
				}
			}
		case *parser.InterfaceDeclaration:
			if exported && n.Name != nil {
				// An exported interface merges with the same-named exported
				// interface of an earlier body of this namespace.
				if _, local := c.env.typeAliases[n.Name.Value]; !local {
					switch prev := nsType.TypeMembers[n.Name.Value].(type) {
					case *types.GenericType:
						c.env.DefineTypeAlias(n.Name.Value, prev)
					case *types.ObjectType:
						if prev.IsInterface {
							c.env.DefineTypeAlias(n.Name.Value, prev)
						}
					}
				}
			}
			c.checkInterfaceDeclaration(n)
			if exported && n.Name != nil {
				if t, found := c.env.ResolveType(n.Name.Value); found {
					nsType.TypeMembers[n.Name.Value] = t
				}
			}
		case *parser.TypeAliasStatement:
			c.checkTypeAliasStatement(n)
			if exported && n.Name != nil {
				if t, found := c.env.ResolveType(n.Name.Value); found {
					nsType.TypeMembers[n.Name.Value] = t
				}
			}
		case *parser.ClassDeclaration:
			c.checkClassDeclaration(n)
			if exported && n.Name != nil {
				if t, _, found := c.env.Resolve(n.Name.Value); found {
					nsType.ValueShape.SetProperty(n.Name.Value, t)
				}
				if t, found := c.env.ResolveType(n.Name.Value); found {
					nsType.TypeMembers[n.Name.Value] = t
				}
			}
		case *parser.ExpressionStatement:
			// Enums are declarations too: they must be known before the
			// namespace's value statements (and outside type annotations like
			// `A.Color`) are checked.
			if enum, ok := n.Expression.(*parser.EnumDeclaration); ok && enum != nil && enum.Name != nil {
				if exported {
					// An exported enum merges with the same-named exported enum
					// of an earlier body of this namespace.
					if prev, ok := nsType.ValueShape.Props()[enum.Name.Value].(*types.EnumType); ok {
						if _, local := c.env.symbols[enum.Name.Value]; !local {
							c.env.Define(enum.Name.Value, prev, false)
						}
					}
				}
				c.checkEnumDeclaration(enum)
				if exported {
					if t, _, found := c.env.Resolve(enum.Name.Value); found {
						nsType.ValueShape.SetProperty(enum.Name.Value, t)
					}
					if t, found := c.env.ResolveType(enum.Name.Value); found {
						nsType.TypeMembers[enum.Name.Value] = t
					}
				}
			}
		case *parser.NamespaceDeclaration:
			c.nsDeclExported = exported
			c.checkNamespaceDeclaration(n)
			if (exported || n.IsExported) && n.Name != nil {
				if childType, found := c.env.ResolveTypeLocal(n.Name.Value); found {
					nsType.TypeMembers[n.Name.Value] = childType
					if childNs, ok := childType.(*types.NamespaceType); ok {
						nsType.ValueShape.SetProperty(n.Name.Value, childNs.ValueShape)
					}
				}
			}
		}
	}
	var steps []func()
	implicit := c.inAmbientNamespace && !hasExportClause(body)
	for _, stmt := range body.Statements {
		inner, exported := stmt, implicit
		if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok {
			inner, exported = exp.Declaration, true
		}
		run := func() { process(inner, exported) }
		class := c.defaultExportedClass(stmt)
		if class != nil {
			inner = class
		}
		if iface, ok := stmt.(*parser.ExportNamedDeclaration); class != nil || ok && iface.IsDefault {
			// A default export is not one under its own name.
			run = func() {
				process(inner, false)
				c.publishDefault(nsType, defaultExportedName(stmt))
			}
		}
		switch s := inner.(type) {
		case *parser.ExpressionStatement:
			enum := enumOf(s)
			if enum == nil {
				continue
			}
			run = c.declareOnDemand(enum.Name.Value, run)
		case *parser.ImportEqualsDeclaration:
			if s.Name != nil && s.Entity != nil {
				run = c.declareOnDemand(s.Name.Value, run)
			}
		case *parser.ClassDeclaration:
			if s.Name != nil {
				run = c.declareClassOnDemand(s.Name.Value, run)
				if s.Name.Token != nil && !c.inAmbientNamespace && !s.Declare {
					if c.env.classPositions == nil {
						c.env.classPositions = map[string]int{}
					}
					c.env.classPositions[s.Name.Value] = s.Name.Token.StartPos
				}
			}
		case *parser.InterfaceDeclaration:
			if s.Name != nil {
				run = c.declareInterfaceLater(s, exported, run)
			}
		case *parser.TypeAliasStatement:
			if s.Name != nil {
				run = c.declareOnDemand(s.Name.Value, run)
			}
		case *parser.NamespaceDeclaration:
			exported = exported || s.IsExported
			if s.Name != nil {
				run = c.declareNamespaceOnDemand(s.Name.Value, run)
			}
		default:
			continue
		}
		if name := declaredTypeName(inner); exported && name != "" {
			c.env.noteExport(name)
		}
		steps = append(steps, run)
	}
	for _, run := range steps {
		run()
	}
}

// hoistNamespaceFunctions hoists function declarations inside a namespace body
// into the body env, mirroring how checkBlockStatement hoists function
// declarations. Unlike block hoisting, we also pick up `export function f(){}`
// (which the parser wraps in ExportNamedDeclaration and therefore does not
// place into HoistedDeclarations).
func (c *Checker) hoistNamespaceFunctions(body *parser.BlockStatement, env *Environment, nsType *types.NamespaceType) {
	hoistFunc := func(funcLit *parser.FunctionLiteral, exported bool) {
		if funcLit == nil || funcLit.Name == nil {
			return
		}
		c.markVoidOnly(funcLit)
		fname := funcLit.Name.Value
		funcSig := c.resolveFunctionLiteralSignature(funcLit, env, true)
		if funcSig == nil {
			env.Define(fname, types.Any, false)
			return
		}
		funcObjectType := types.NewFunctionType(funcSig)
		env.Define(fname, funcObjectType, false)
		funcLit.SetComputedType(funcObjectType)
		c.inferLater(funcLit, funcObjectType, env)
		// Exported functions are visible through the namespace right away, even
		// while the body's value statements are still waiting to be checked.
		if exported && nsType != nil {
			nsType.ValueShape.SetProperty(fname, funcObjectType)
		}
	}

	if body.HoistedDeclarations != nil {
		for _, hoisted := range hoistedInSourceOrder(body.HoistedDeclarations) {
			hoistedNode := hoisted.node
			if funcLit, ok := hoistedNode.(*parser.FunctionLiteral); ok {
				hoistFunc(funcLit, false)
			}
		}
	}

	// Also hoist `export function f(){}` declarations.
	for _, stmt := range body.Statements {
		exp, ok := stmt.(*parser.ExportNamedDeclaration)
		if !ok || exp.Declaration == nil {
			continue
		}
		exprStmt, ok := exp.Declaration.(*parser.ExpressionStatement)
		if !ok {
			continue
		}
		if funcLit, ok := exprStmt.Expression.(*parser.FunctionLiteral); ok {
			hoistFunc(funcLit, true)
		}
	}
	if !c.inAmbientNamespace {
		c.hoistOverloads(body.Statements, env)
	}
}

// hasExportClause reports whether body has an export list, an `export *` or an
// export assignment. The declarations of an ambient body are exported without
// `export` only where it has none (tsc's setExportContextFlag).
func hasExportClause(body *parser.BlockStatement) bool {
	for _, stmt := range body.Statements {
		switch s := stmt.(type) {
		case *parser.ExportNamedDeclaration:
			if s.Declaration == nil {
				return true
			}
		case *parser.ExportAllDeclaration, *parser.ExportAssignment:
			return true
		}
	}
	return false
}

// checkNamespaceBodyStatement processes a single statement inside a namespace body.
// If the statement is exported (either via `export ...` wrapper, or because it is
// a nested namespace declaration with IsExported=true), its bindings are copied
// into nsType.
func (c *Checker) checkNamespaceBodyStatement(stmt parser.Statement, nsType *types.NamespaceType) {
	if m := c.currentAmbientModule; m != nil && m.ns == nsType && c.checkAmbientModuleStatement(stmt, m) {
		return
	}
	if exp, ok := stmt.(*parser.ExportDefaultDeclaration); ok && c.inAmbientNamespace {
		c.checkAmbientDefaultExport(exp, nsType)
		return
	}
	if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && c.inAmbientNamespace && exp.Declaration == nil && exp.Source == nil {
		c.exportFromAmbientNamespace(exp, nsType)
	}
	exported := c.inAmbientNamespace
	inner := stmt
	if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp.Declaration != nil {
		exported = true
		inner = exp.Declaration
	}

	switch n := inner.(type) {
	case *parser.NamespaceDeclaration:
		// Its types were processed in preprocessNamespaceTypes.
		if run := c.waitingNamespaceBodies[n]; run != nil {
			run()
		}
		return

	case *parser.InterfaceDeclaration, *parser.TypeAliasStatement, *parser.ClassDeclaration,
		*parser.ImportEqualsDeclaration:
		// Already processed in preprocessNamespaceTypes.
		_ = n
		return

	case *parser.LetStatement, *parser.ConstStatement, *parser.VarStatement,
		*parser.ObjectDestructuringDeclaration, *parser.ArrayDestructuringDeclaration:
		c.visit(inner)
		if exported {
			// Every declarator of the clause, and every name a destructuring
			// pattern binds - `export const {a} = obj` had no case here at all,
			// so a was missing from the namespace type (TS2339 on N.a) even
			// though it existed as a binding inside the body.
			c.copyBindingTypes(parser.DeclaredNames(inner), nsType)
		}

	case *parser.FunctionSignature:
		// `declare function f(...)` inside an ambient namespace.
		if c.inAmbientNamespace {
			n.Declare = true
		}
		c.visit(inner)
		if exported && n.Name != nil {
			if t, _, found := c.env.Resolve(n.Name.Value); found {
				nsType.ValueShape.SetProperty(n.Name.Value, t)
			}
		}

	case *parser.ExpressionStatement:
		if sig, ok := n.Expression.(*parser.FunctionSignature); ok && sig.Name != nil {
			if c.inAmbientNamespace {
				sig.Declare = true
			}
			c.visit(n)
			if exported {
				if t, _, found := c.env.Resolve(sig.Name.Value); found {
					nsType.ValueShape.SetProperty(sig.Name.Value, t)
				}
			}
			return
		}
		// Function declaration or enum declaration may show up here.
		if fn, ok := n.Expression.(*parser.FunctionLiteral); ok && fn.Name != nil {
			// Body checking — hoisting already defined the signature.
			c.visitHoisted(n)
			if exported {
				if t, _, found := c.env.Resolve(fn.Name.Value); found {
					nsType.ValueShape.SetProperty(fn.Name.Value, t)
				}
			}
			return
		}
		if enum, ok := n.Expression.(*parser.EnumDeclaration); ok && enum.Name != nil {
			return // already processed in preprocessNamespaceTypes
		}
		c.visit(n)

	default:
		c.visit(stmt)
	}

	if exported && stmt != inner {
		// nothing else to do; processing above already snapshotted exports.
		_ = fmt.Sprintf
	}
}

// checkNamespaceStatements checks the statements of a namespace body in
// order, and follows what its variables are assigned as in any other block.
func (c *Checker) checkNamespaceStatements(stmts []parser.Statement, nsType *types.NamespaceType) {
	flow := c.newFlowNarrowState()
	flow.block, flow.scope = stmts, c.env
	defer flow.invalidateAll()
	for i, stmt := range stmts {
		if stmt == nil {
			continue
		}
		flow.index = i
		inner := stmt
		if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp.Declaration != nil {
			inner = exp.Declaration
		}
		switch s := inner.(type) {
		case *parser.LetStatement:
			c.checkNamespaceBodyStatement(stmt, nsType)
			flow.trackVarDeclarationNarrowing(c, s.Declarations)
		case *parser.VarStatement:
			c.checkNamespaceBodyStatement(stmt, nsType)
			flow.trackVarDeclarationNarrowing(c, s.Declarations)
		case *parser.ConstStatement:
			c.checkNamespaceBodyStatement(stmt, nsType)
			flow.trackVarDeclarationNarrowing(c, s.Declarations)
		case *parser.ExpressionStatement:
			if _, isAssignment := s.Expression.(*parser.AssignmentExpression); isAssignment {
				flow.observeExpressionStatement(c, s)
				continue
			}
			flow.dropAssignedIn(stmt)
			c.checkNamespaceBodyStatement(stmt, nsType)
		default:
			c.noteLoopEntryTypes(stmt)
			flow.dropAssignedIn(stmt)
			c.checkNamespaceBodyStatement(stmt, nsType)
		}
	}
}

// copyBindingTypes copies the resolved types of the named bindings from the
// current body env into the namespace's ValueShape.
func (c *Checker) copyBindingTypes(names []string, nsType *types.NamespaceType) {
	for _, name := range names {
		if t, _, found := c.env.Resolve(name); found {
			nsType.ValueShape.SetProperty(name, t)
		}
	}
}

// checkNamespaceOverloads reports pending overload signatures with no
// implementation (TS2391), matching how checkBlockStatement validates block
// scopes. Skipped in `declare namespace` bodies, where bodiless function
// declarations are the norm in ambient contexts.
func (c *Checker) checkNamespaceOverloads(node *parser.NamespaceDeclaration, bodyEnv *Environment) {
	if node.Declare {
		return
	}
	var stmts []parser.Statement
	if node.Body != nil {
		stmts = node.Body.Statements
	}
	for _, sigs := range bodyEnv.GetAllPendingOverloads() {
		for _, sig := range sigs {
			c.reportMissingImplementation(stmts, sig)
		}
	}
}

// hoistAnnotatedNamespaceVars declares the annotated top-level `var`s of a
// namespace body with their declared types before function signatures are
// hoisted, so `typeof a` in a parameter type sees `a`'s annotation.
//
// The exported ones, let and const too, are published on the namespace: a
// function of an earlier body may name them.
func (c *Checker) hoistAnnotatedNamespaceVars(body *parser.BlockStatement, env *Environment, nsType *types.NamespaceType) {
	for _, stmt := range body.Statements {
		exported := c.inAmbientNamespace
		if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp.Declaration != nil {
			stmt = exp.Declaration
			exported = true
		}
		publish := func(d *parser.VarDeclarator) {
			if !exported || d == nil || d.Name == nil || d.TypeAnnotation == nil {
				return
			}
			if _, known := nsType.ValueShape.Props()[d.Name.Value]; known {
				return
			}
			if t := c.resolveTypeAnnotation(d.TypeAnnotation); t != nil {
				nsType.ValueShape.SetProperty(d.Name.Value, t)
			}
		}
		var decls []*parser.VarDeclarator
		switch vs := stmt.(type) {
		case *parser.VarStatement:
			decls = vs.Declarations
		case *parser.ConstStatement, *parser.LetStatement:
			// Not hoisted, but a namespace's value side gives way to them
			// as to a var (see below), so their declaration defines the
			// name.
			if cs, ok := vs.(*parser.ConstStatement); ok {
				decls = cs.Declarations
			} else {
				decls = vs.(*parser.LetStatement).Declarations
			}
			for _, d := range decls {
				publish(d)
				if d != nil && d.Name != nil && d.TypeAnnotation != nil && namespaceValueOnly(env, d.Name.Value) {
					delete(env.symbols, d.Name.Value)
				}
			}
			continue
		default:
			continue
		}
		for _, d := range decls {
			if d == nil || d.Name == nil || d.TypeAnnotation == nil {
				continue
			}
			publish(d)
			if _, found := env.symbols[d.Name.Value]; found {
				if !namespaceValueOnly(env, d.Name.Value) {
					continue
				}
				delete(env.symbols, d.Name.Value)
			}
			if t := c.resolveTypeAnnotation(d.TypeAnnotation); t != nil {
				env.Define(d.Name.Value, t, false)
			}
		}
	}
}

// namespaceValueOnly reports whether name's value binding in env is just the
// value side of a non-instantiated namespace of that name, which a variable
// of the same name replaces: `namespace path {...} const path:
// path.PlatformPath` (@types/node) is one entity whose value is the variable.
func namespaceValueOnly(env *Environment, name string) bool {
	sym, found := env.symbols[name]
	ns, isNs := env.typeAliases[name].(*types.NamespaceType)
	return found && isNs && !ns.Instantiated && sym.Type == ns.ValueShape
}

// qualifiedDeclName is how a name declared in the current scope prints in a
// type: qualified by the enclosing namespaces (`A.B.C`), as tsc prints a
// symbol with no enclosing declaration to be relative to.
func (c *Checker) qualifiedDeclName(name string) string {
	if c.namespaceBodyDepth == 0 || len(c.namespaceNames) == 0 {
		return name
	}
	return strings.Join(c.namespaceNames, ".") + "." + name
}
