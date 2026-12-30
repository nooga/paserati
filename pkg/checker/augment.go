package checker

import (
	"slices"
	"sort"

	"github.com/nooga/paserati/pkg/modules"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
)

// A module augmentation, `declare module "m" { ... }` in a module, adds its
// declarations to the module "m" resolves to: an interface merges into the
// interface "m" exports (vitest adds its snapshot matchers to Assertion this
// way), and a new declaration becomes an export of "m".
//
// The augmentation's body is checked in its own file, as an ambient
// namespace, before that file's other declarations: its interfaces reopen the
// target's in place (bindAugmentedModule), so the file sees what it adds. What
// could not be added in place is copied into the target's exports, once the
// file is checked. The target is often still being checked then (vitest's
// index imports the chunk that augments "vitest"), so the augmentation waits
// in the program's registry until the target's exports exist.

// isModuleAugmentation reports whether node, an ambient module declaration at
// the top level of the file being checked, augments another module.
func (c *Checker) isModuleAugmentation(node *parser.NamespaceDeclaration) bool {
	return node.AmbientModule && node.Name != nil && node.Name.Value != "global" &&
		c.namespaceBodyDepth == 0 && c.moduleLoader != nil && c.program != nil &&
		programHasModuleSyntax(c.program)
}

type moduleAugmentation struct {
	specifier string
	ns        *types.NamespaceType
	// merged names the types of the namespace that the target has already.
	merged map[string]bool
}

// checkAugmentationsFirst checks the program's module augmentations, and the
// imports they may name, ahead of its other statements: tsc merges every
// augmentation before it checks anything. done marks a statement checked.
func (c *Checker) checkAugmentationsFirst(program *parser.Program, done func(parser.Statement)) {
	var augmentations []*parser.NamespaceDeclaration
	for _, stmt := range program.Statements {
		if ns, ok := stmt.(*parser.NamespaceDeclaration); ok && c.isModuleAugmentation(ns) {
			augmentations = append(augmentations, ns)
		}
	}
	if len(augmentations) == 0 {
		return
	}
	for _, stmt := range program.Statements {
		if imp, ok := stmt.(*parser.ImportDeclaration); ok && imp.Source != nil {
			c.checkImportDeclaration(imp)
			done(imp)
		}
	}
	for _, ns := range augmentations {
		c.checkPendingNamespace(ns, false)
		done(ns)
	}
	for i := range c.augmentations {
		aug := &c.augmentations[i]
		if c.sharedGlobals != nil && c.sharedGlobals.onlyPatternDeclares(aug.specifier) {
			continue
		}
		if exports := c.moduleExports(aug.specifier); exports != nil {
			c.mergeAugmentedTypes(exports, aug)
		}
	}
}

// MergeEarlyAugmentations merges the module's augmentations of modules of its
// import cycle, once all of those have their declarations in place, into the
// types they declare. A type they lack is added when their exports are known.
func (c *Checker) MergeEarlyAugmentations() {
	for i := range c.augmentations {
		aug := &c.augmentations[i]
		if c.sharedGlobals != nil && c.sharedGlobals.onlyPatternDeclares(aug.specifier) {
			continue
		}
		for _, name := range sortedKeys(aug.ns.TypeMembers) {
			if target, ok := c.earlyExportFrom(aug.specifier, name); ok && target != nil {
				c.mergeAugmentedType(target, aug, name)
			}
		}
	}
}

// bindAugmentedModule makes the exported types of the module that node
// augments visible in the augmentation's body, env, where an interface
// declared again merges with the module's. An interface of a class's name, or
// of one still being declared, is left for mergeAugmentation, and so is one of
// a pattern module (`*.svg`), which the augmentation of one name must not
// change for the others.
func (c *Checker) bindAugmentedModule(node *parser.NamespaceDeclaration, env *Environment) {
	specifier := node.Name.Value
	var exports map[string]types.Type
	if c.moduleEnv != nil {
		exports = map[string]types.Type{}
		for _, name := range c.earlyExportNamesFrom(specifier) {
			if t, ok := c.earlyExportFrom(specifier, name); ok && t != nil {
				exports[name] = t
			}
		}
	} else {
		exports = c.moduleExports(specifier)
	}
	reopen := c.sharedGlobals == nil || !c.sharedGlobals.onlyPatternDeclares(specifier)
	exportedHere := map[string]bool{}
	if node.Body != nil {
		implicit := !hasExportClause(node.Body)
		for _, stmt := range node.Body.Statements {
			exported := implicit
			if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp.Declaration != nil {
				stmt, exported = exp.Declaration, true
			}
			if decl, ok := stmt.(*parser.InterfaceDeclaration); ok && decl.Name != nil {
				exportedHere[decl.Name.Value] = exported
			}
		}
	}
	for name, t := range exports {
		exported, redeclared := exportedHere[name]
		if name == "default" || redeclared && (!reopen || !exported || !canReopen(t)) {
			continue
		}
		bindImported(env, name, t)
	}
}

// canReopen reports whether t is an interface declared in full, which another
// declaration of it can add to in place.
func canReopen(t types.Type) bool {
	if pair, ok := t.(*types.ExportPair); ok {
		t = pair.Type
	}
	if g, ok := t.(*types.GenericType); ok {
		if g.AwaitsBases() || g.InstanceType != nil {
			return false
		}
		t = g.Body
	}
	obj, ok := t.(*types.ObjectType)
	return ok && obj.IsInterface && !obj.Pending && obj.ClassMeta == nil
}

// applyModuleAugmentations merges the file's augmentations into their target
// modules, or leaves them in the registry for targets still being checked.
func (c *Checker) applyModuleAugmentations() {
	augs := c.augmentations
	c.augmentations = nil
	if len(augs) == 0 {
		return
	}
	from := ""
	if c.moduleEnv != nil {
		from = c.moduleEnv.ModulePath
	} else if c.source != nil {
		from = c.source.Path
	}
	for _, aug := range augs {
		loaded, err := c.moduleLoader.LoadModule(aug.specifier, from)
		if err != nil {
			continue
		}
		rec, ok := loaded.(*modules.ModuleRecord)
		if !ok || rec == nil {
			continue
		}
		if rec.Exports != nil {
			c.mergeAugmentation(rec.Exports, &aug)
			continue
		}
		if g := c.sharedGlobals; g != nil && rec.ResolvedPath != "" {
			g.mu.Lock()
			if g.augmentations == nil {
				g.augmentations = map[string][]moduleAugmentation{}
			}
			g.augmentations[rec.ResolvedPath] = append(g.augmentations[rec.ResolvedPath], aug)
			g.mu.Unlock()
		}
	}
}

// takeAugmentations removes and returns the augmentations waiting for the
// module at path.
func (c *Checker) takeAugmentations(path string) []moduleAugmentation {
	g := c.sharedGlobals
	if g == nil || path == "" {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	augs := g.augmentations[path]
	delete(g.augmentations, path)
	return augs
}

// mergeAugmentation adds an augmentation's declarations to a module's
// exports: interfaces merge into the exported interfaces of the same name in
// place, so every module holding them sees the new members; other names are
// added as exports when the module has none of that name.
func (c *Checker) mergeAugmentation(exports map[string]types.Type, aug *moduleAugmentation) {
	c.mergeAugmentedTypes(exports, aug)
	mergeAugmentedValues(exports, aug.ns)
}

func (c *Checker) mergeAugmentedTypes(exports map[string]types.Type, aug *moduleAugmentation) {
	for _, name := range sortedKeys(aug.ns.TypeMembers) {
		if target, exists := exports[name]; exists {
			c.mergeAugmentedType(target, aug, name)
		} else {
			exports[name] = aug.ns.TypeMembers[name]
		}
	}
}

// mergeAugmentedType merges the interface name of aug into target, the type
// that the augmented module exports under that name.
func (c *Checker) mergeAugmentedType(target types.Type, aug *moduleAugmentation, name string) {
	if aug.merged[name] {
		return
	}
	if aug.merged == nil {
		aug.merged = map[string]bool{}
	}
	aug.merged[name] = true
	if pair, ok := target.(*types.ExportPair); ok {
		target = pair.Type
	}
	if inst := exportedClassInstance(target); inst != nil {
		target = inst
	}
	c.mergeInterfaceInto(target, aug.ns.TypeMembers[name])
	c.passOnMembers(target, map[types.Type]bool{})
}

func mergeAugmentedValues(exports map[string]types.Type, ns *types.NamespaceType) {
	for _, name := range ns.ValueShape.PropertyNames() {
		if _, exists := exports[name]; !exists {
			exports[name] = ns.ValueShape.Props()[name]
		}
	}
}

// passOnMembers gives what inherits from the interface or class instance t,
// and the instances of a generic one, the members an augmentation added to it.
func (c *Checker) passOnMembers(t types.Type, seen map[types.Type]bool) {
	if seen[t] {
		return
	}
	seen[t] = true
	switch tt := t.(type) {
	case *types.GenericType:
		c.refillInstances(tt)
		for _, inst := range c.instCache.instancesOf(tt) {
			c.passOnMembers(inst, seen)
		}
	case *types.ObjectType:
		if c.sharedGlobals != nil {
			for _, derived := range slices.Clone(c.sharedGlobals.derived[tt]) {
				if derived != tt && inheritMissing(tt, derived) {
					c.passOnMembers(derived, seen)
				}
			}
		}
		if g := c.instCache.genericOf(tt); g != nil {
			c.passOnMembers(g, seen)
		}
	}
}

// instancesOf lists the instances of g made so far.
func (ic *instantiationCache) instancesOf(g *types.GenericType) []*types.ObjectType {
	list := slices.Clone(ic.refilled[g])
	for key, inst := range ic.inst {
		if obj, ok := inst.(*types.ObjectType); ok && key.generic == g {
			list = append(list, obj)
		}
	}
	return list
}

// genericOf is the generic interface whose body is body, or nil.
func (ic *instantiationCache) genericOf(body *types.ObjectType) *types.GenericType {
	for g := range ic.complete {
		if g.Body == types.Type(body) {
			return g
		}
	}
	return nil
}

// exportedClassInstance is the instance type of an exported class, whose
// export entry holds its constructor type; an interface of the class's name
// merges into the instances. nil when t is no class constructor.
func exportedClassInstance(t types.Type) types.Type {
	switch ctor := t.(type) {
	case *types.GenericType:
		if ctor.InstanceType != nil {
			return ctor.InstanceType
		}
	case *types.ObjectType:
		if sigs := ctor.ConstructSigs(); ctor.ClassMeta != nil && len(sigs) > 0 {
			if inst, ok := sigs[0].ReturnType.(*types.ObjectType); ok && inst.IsClassInstance() {
				return inst
			}
		}
	}
	return nil
}

// mergeInterfaceInto copies the members of the interface src into the
// interface target (both generic with the same parameters, or both not).
// Members refer to type parameters by name, which merged declarations share.
func (c *Checker) mergeInterfaceInto(target, src types.Type) {
	if target == src {
		return // reopened in place
	}
	switch tg := target.(type) {
	case *types.GenericType:
		sg, ok := src.(*types.GenericType)
		if !ok || len(sg.TypeParameters) != len(tg.TypeParameters) {
			return
		}
		for i, p := range tg.TypeParameters {
			if sg.TypeParameters[i].Name != p.Name {
				return
			}
		}
		dst, ok1 := tg.Body.(*types.ObjectType)
		from, ok2 := sg.Body.(*types.ObjectType)
		if !ok1 || !ok2 {
			return
		}
		copyInterfaceMembers(dst, from, true)
		clear(c.thisViews)
	case *types.ObjectType:
		if from, ok := src.(*types.ObjectType); ok {
			copyInterfaceMembers(tg, from, false)
			c.bindInterfaceThis(tg)
		}
	}
}

// copyInterfaceMembers merges the declaration src into dst: new properties
// are added, a method declared in both gains src's overloads, and src's call,
// construct and index signatures are appended. template tells that dst is a
// generic interface's body; otherwise the caller binds its `this` afterwards.
func copyInterfaceMembers(dst, src *types.ObjectType, template bool) {
	if dst == src {
		return
	}
	src = src.UnboundView()
	dst.UnbindSignatures()
	for _, name := range src.PropertyNames() {
		prop, mentionsThis := src.Props()[name], inheritedMemberMentionsThis(src, name)
		if _, exists := dst.Props()[name]; exists {
			if merged, ok := mergeInterfaceFunctionMemberTypes(dst.UnboundProperty(name), prop); ok {
				dst.SetInterfaceProperty(name, merged, mentionsThis || dst.PropertyMentionsThis(name), template)
			}
			continue
		}
		dst.SetInterfaceProperty(name, prop, mentionsThis, template)
		if src.OptionalProps()[name] {
			dst.OptionalProps()[name] = true
		}
		setReadonlyProperty(dst, name, src.ReadOnlyProps()[name])
		if src.StringKeyNames()[name] {
			dst.NoteStringKey(name)
		}
		if dst.ClassMeta != nil {
			dst.ClassMeta.AddMember(name, types.AccessPublic, false, src.ReadOnlyProps()[name])
		}
	}
	if sigs := src.CallSigs(); len(sigs) > 0 {
		dst.Materialize()
		dst.CallSignatures = append(dst.CallSigs(), sigs...)
	}
	if sigs := src.ConstructSigs(); len(sigs) > 0 {
		dst.Materialize()
		dst.ConstructSignatures = append(dst.ConstructSigs(), sigs...)
	}
	if sigs := src.IndexSigs(); len(sigs) > 0 {
		dst.Materialize()
		dst.IndexSignatures = append(dst.IndexSigs(), sigs...)
	}
	noteThisSignatures(dst, template)
}

func sortedKeys(m map[string]types.Type) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
