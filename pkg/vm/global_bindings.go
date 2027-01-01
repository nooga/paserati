package vm

import (
	"fmt"
	"strings"
)

// Global var and function bindings live in heap slots, but ECMAScript also
// makes them own data properties of the global object (the global
// environment's object record). Each such slot is mirrored onto the global
// object as an ordinary data property kept current by the heap's slot watch
// (see module_namespace.go), so descriptors, key listing and
// hasOwnProperty see it like any other property.

// Flags of OpDeclareGlobal.
const (
	DeclareGlobalFunction  = 1 << 0 // CreateGlobalFunctionBinding (else CreateGlobalVarBinding)
	DeclareGlobalDeletable = 1 << 1 // eval code: the binding is configurable
	DeclareGlobalCheck     = 1 << 2 // only check CanDeclareGlobalFunction / CanDeclareGlobalVar
)

// mirrorGlobalVar makes heap slot idx (global var name) an own data property
// of the global object kept in sync with the slot. A property the global
// object already has keeps its attributes; otherwise one is defined as
// writable, enumerable, and configurable only if deletable.
func (vm *VM) mirrorGlobalVar(idx int, name string, deletable bool) {
	g := vm.GlobalObject
	if g == nil || name == "" || strings.Contains(name, "\x00") || vm.heap.follows != nil || vm.heap.isLexical(idx) {
		return
	}
	val, ok := vm.heap.Get(idx)
	bound := ok && val.typ != TypeUninitialized
	if !bound {
		val = Undefined
	}
	if i := g.shape.lookupStringField(name); i >= 0 {
		if g.shape.fields[i].isAccessor {
			return // identifier access runs the accessor (setUnboundGlobal)
		}
		if !bound {
			SyncGlobalProperty(g, name, true) // the property has the value
			return
		}
		g.SetOwn(name, val)
	} else {
		w, e, c := true, true, deletable
		g.DefineOwnProperty(name, val, &w, &e, &c)
	}
	vm.heap.watchGlobal(idx, g, name)
}

// globalBindingExists reports whether the global at slot idx exists, as a heap
// slot in use or as an own property of the global object.
func (vm *VM) globalBindingExists(idx int) bool {
	if vm.heap.IsInitialized(idx) {
		return true
	}
	name := vm.heap.GetNameByIndex(idx)
	return name != "" && vm.GlobalObject != nil && vm.GlobalObject.shape.lookupStringField(name) >= 0
}

// unmirrorGlobalVar drops the mirror of a deleted heap slot.
func (vm *VM) unmirrorGlobalVar(idx int) {
	if vm.GlobalObject == nil {
		return
	}
	if name := vm.heap.unwatchGlobal(idx, vm.GlobalObject); name != "" {
		vm.GlobalObject.DeleteOwn(name)
	}
}

// reflectScriptVars mirrors a script's var and function declarations
// (chunk.VarGlobalIndices, already marked non-configurable) onto the global
// object. Module top-level bindings are not global object properties.
func (vm *VM) reflectScriptVars(chunk *Chunk) {
	if chunk.IsModule || len(chunk.VarGlobalIndices) == 0 || vm.GlobalObject == nil || vm.heap.follows != nil {
		return
	}
	// Running the same script again (a REPL line, a benchmark loop, a host
	// re-evaluating a chunk) finds every var already mirrored: the watch keeps
	// the property current through Heap.Set, and the only ways a mirror goes
	// away (ClearUserGlobals, a delete that unmirrors) also drop its watch.
	// Without this check each run walks the whole name map, builtins included.
	if vm.allMirrored(chunk.VarGlobalIndices) {
		return
	}
	isVar := make(map[int]bool, len(chunk.VarGlobalIndices))
	for _, idx := range chunk.VarGlobalIndices {
		isVar[int(idx)] = true
	}
	for name, idx := range vm.heap.GetNameToIndex() {
		if isVar[idx] {
			vm.mirrorGlobalVar(idx, name, false)
		}
	}
}

// allMirrored reports whether every slot in idxs already mirrors onto the
// global object: the slot has a watch on it, and the property the watch writes
// is still there as a data property holding the slot's value. The second half
// matters because the property can go without the watch: deleting it through
// a Proxy around globalThis removes it from the global object directly. Any
// doubt returns false, and reflectScriptVars then takes the full path.
func (vm *VM) allMirrored(idxs []uint16) bool {
	g, h := vm.GlobalObject, vm.heap
	for _, i := range idxs {
		idx := int(i)
		if h.isLexical(idx) {
			continue
		}
		if idx >= len(h.watch) || idx >= len(h.values) {
			return false
		}
		name := ""
		for _, b := range h.watch[idx] {
			if b.ns == g {
				name = b.name
				break
			}
		}
		if name == "" {
			return false
		}
		fi := g.shape.lookupStringField(name)
		if fi < 0 {
			return false
		}
		f := g.shape.fields[fi]
		if f.isAccessor || f.offset >= len(g.properties) || !g.properties[f.offset].Is(h.values[idx]) {
			return false
		}
	}
	return true
}

// canDeclareGlobalFunction is CanDeclareGlobalFunction (ECMA-262
// 9.1.1.4.16): an existing non-configurable property must be a writable,
// enumerable data property.
func (vm *VM) canDeclareGlobalFunction(name string) bool {
	g := vm.GlobalObject
	if g == nil {
		return true
	}
	i := g.shape.lookupStringField(name)
	if i < 0 {
		return g.IsExtensible()
	}
	f := g.shape.fields[i]
	return f.configurable || (!f.isAccessor && f.writable && f.enumerable)
}

// canDeclareGlobalVar is CanDeclareGlobalVar (ECMA-262 9.1.1.4.15).
func (vm *VM) canDeclareGlobalVar(idx int, name string) bool {
	g := vm.GlobalObject
	if g == nil || vm.heap.IsInitialized(idx) {
		return true
	}
	if _, exists := g.GetOwn(name); exists {
		return true
	}
	return g.IsExtensible()
}

// declareGlobal implements CreateGlobalVarBinding and
// CreateGlobalFunctionBinding (ECMA-262 9.1.1.4.17-18) for eval code, where
// the binding may already exist - as an earlier declaration's heap slot or
// as a property of the global object.
func (vm *VM) declareGlobal(idx int, name string, flags byte, value Value) {
	h := vm.heap
	g := vm.GlobalObject
	deletable := flags&DeclareGlobalDeletable != 0
	if h.isLexical(idx) {
		return // a SyntaxError the host's checks did not raise
	}
	if h.follows != nil {
		vm.declareFollowed(name, flags, value)
		return
	}
	if flags&DeclareGlobalFunction == 0 {
		// An existing binding keeps its value and attributes.
		if h.IsInitialized(idx) {
			vm.mirrorGlobalVar(idx, name, deletable)
			return
		}
		if g != nil {
			if i := g.shape.lookupStringField(name); i >= 0 && g.shape.fields[i].isAccessor {
				return // the slot stays empty, see SyncGlobalProperty
			}
			if v, exists := g.GetOwn(name); exists {
				_ = h.Set(idx, v)
				vm.mirrorGlobalVar(idx, name, deletable)
				return
			}
		}
		_ = h.Set(idx, Undefined)
		_ = h.SetConfigurable(idx, deletable)
		_ = h.SetWritable(idx, true)
		vm.mirrorGlobalVar(idx, name, deletable)
		return
	}
	// A function replaces the binding's value; an existing non-configurable
	// property also keeps its attributes, anything else is redefined.
	redefine := true
	if g != nil {
		if i := g.shape.lookupStringField(name); i >= 0 && !g.shape.fields[i].configurable {
			redefine = false
		}
	}
	if redefine {
		_ = h.SetConfigurable(idx, deletable)
		_ = h.SetWritable(idx, true)
		if g != nil {
			w, e, c := true, true, deletable
			g.DefineOwnProperty(name, value, &w, &e, &c)
		}
	}
	_ = h.Set(idx, value)
	vm.mirrorGlobalVar(idx, name, deletable)
}

// watchGlobal registers the global object property name to mirror slot
// index, once.
func (h *Heap) watchGlobal(index int, g *PlainObject, name string) {
	if index >= 0 && index < len(h.watch) {
		for _, b := range h.watch[index] {
			if b.ns == g && b.name == name {
				return
			}
		}
	}
	h.watchSlot(index, namespaceBinding{ns: g, name: name})
}

// unwatchGlobal removes slot index's mirror on g, returning its name.
func (h *Heap) unwatchGlobal(index int, g *PlainObject) string {
	if index < 0 || index >= len(h.watch) {
		return ""
	}
	bs := h.watch[index]
	for i, b := range bs {
		if b.ns == g {
			h.watch[index] = append(bs[:i:i], bs[i+1:]...)
			return b.name
		}
	}
	return ""
}

// UnmirrorGlobalVar is unmirrorGlobalVar for builtins deleting a global
// object property backed by heap slot idx.
func (vm *VM) UnmirrorGlobalVar(idx int) { vm.unmirrorGlobalVar(idx) }

// SyncGlobalProperty brings the heap slot behind the own property name of a
// global object back in step after the property was written or redefined
// through the object (Object.defineProperty, Reflect.set, ...). It is a no-op
// for every other object. existed says whether the object already had the
// property: when it had not and the slot is in use, the slot is not that of a
// property, and is left alone.
//
// A data property is held by the slot as well, so identifier reads stay a slot
// read. An accessor empties its slot: identifier reads and writes then find no
// slot value and go through the property, running its getter or setter.
func SyncGlobalProperty(po *PlainObject, name string, existed bool) {
	if po.internalSlots == nil {
		return
	}
	r, ok := po.internalSlots.(*Realm)
	if !ok || r.GlobalObject != po {
		return
	}
	h := r.Heap
	idx, ok := h.PropertySlot(name)
	if !ok || (!existed && h.IsInitialized(idx)) {
		return
	}
	i := po.shape.lookupStringField(name)
	if i < 0 {
		return
	}
	f := po.shape.fields[i]
	if f.isAccessor {
		h.unwatchGlobal(idx, po)
		if h.IsInitialized(idx) {
			h.values[idx] = heapEmptySlot
		}
		return
	}
	_ = h.Set(idx, po.properties[f.offset])
	_ = h.SetConfigurable(idx, f.configurable)
	_ = h.SetWritable(idx, f.writable)
	h.watchGlobal(idx, po, name)
}

// globalReadsSlot reports whether globalThis.name is answered by heap slot
// idx, which holds a value. It is not when the slot belongs to a top-level
// let, const or class: those are not properties of the global object.
func (vm *VM) globalReadsSlot(idx int, name string) bool {
	h := vm.heap
	if idx < h.builtinCount || (idx < len(h.watch) && len(h.watch[idx]) > 0) {
		return true
	}
	return vm.GlobalObject.shape.lookupStringField(name) >= 0
}

// setUnboundGlobal performs PutValue for an identifier whose heap slot idx is
// empty, when the global object (or its prototype chain) has a property of
// that name that decides the outcome: an accessor, or a non-writable or
// already existing data property. handled is false when there is none, and the
// caller then creates the binding as usual.
func (vm *VM) setUnboundGlobal(idx int, value Value, strict bool) (handled bool, err error) {
	g := vm.GlobalObject
	name := vm.heap.GetNameByIndex(idx)
	if g == nil || name == "" || strings.Contains(name, "\x00") {
		return false, nil
	}
	for po := g; ; {
		if i := po.shape.lookupStringField(name); i >= 0 {
			f := po.shape.fields[i]
			if f.isAccessor {
				_, setter, _, _, _ := po.GetOwnAccessor(name)
				if setter.Type() == TypeUndefined {
					if strict {
						return true, vm.NewTypeError("Cannot set property " + name + " of #<Object> which has only a getter")
					}
					return true, nil
				}
				_, err := vm.Call(setter, NewValueFromPlainObject(g), []Value{value})
				return true, err
			}
			if !f.writable {
				if strict {
					return true, vm.NewTypeError("Cannot assign to read only property '" + name + "' of object '#<Object>'")
				}
				return true, nil
			}
			if po != g {
				return false, nil // shadowed by a new own property
			}
			g.SetOwn(name, value)
			SyncGlobalProperty(g, name, true)
			return true, nil
		}
		proto := po.prototype
		if proto.Type() != TypeObject {
			return false, nil
		}
		po = proto.AsPlainObject()
	}
}

// storeOutcome is what the run loop does after storeUnboundGlobal.
type storeOutcome uint8

const (
	storeContinue storeOutcome = iota // stored: go on with the next instruction
	storeReload                       // a handler caught an exception: reload the frame
	storeExit                         // the exception left this run loop
)

// storeUnboundGlobal assigns to the global at slot idx, which is empty, as an
// identifier assignment does, or as a declaration (declares) does. It is kept out of run() so its locals don't grow
// the dispatch loop's frame.
//
//go:noinline
func (vm *VM) storeUnboundGlobal(frame *CallFrame, ip, idx int, value Value, chunk *Chunk, declares bool) storeOutcome {
	frame.ip = ip
	g := vm.GlobalObject
	readFromObject := vm.globalsFromGlobalObject[uint16(idx)]
	// Strict code cannot make a global by assigning to it, nor assign to one
	// that is gone since it was read (ECMA-262 9.1.1.2.5 SetMutableBinding).
	// The slot says nothing: any mention of the name in an earlier script has
	// reserved it.
	if chunk.IsStrict && !declares {
		has, outcome := vm.hasGlobal(frame, ip, idx)
		if outcome == storeContinue && !has {
			vm.ThrowReferenceError(bareGlobalName(vm.heap.GetNameByIndex(idx)) + " is not defined")
			return vm.afterThrow()
		}
		if outcome != storeContinue {
			return outcome
		}
	}
	vm.helperCallDepth++
	handled, err := vm.setUnboundGlobal(idx, value, chunk.IsStrict)
	vm.helperCallDepth--
	if outcome := vm.settleHelper(err); outcome != storeContinue {
		return outcome
	}
	if handled {
		return storeContinue
	}
	if follows := vm.heap.follows != nil; g != nil && (follows || !chunk.IsModule) {
		name := vm.heap.GetNameByIndex(idx)
		if name != "" && !strings.Contains(name, "\x00") {
			if !g.IsExtensible() {
				if !chunk.IsStrict {
					return storeContinue
				}
				vm.ThrowTypeError("Cannot add property " + name + ", object is not extensible")
				return vm.afterThrow()
			}
			if follows {
				g.SetOwn(name, value)
				return storeContinue
			}
		}
	}
	_ = vm.heap.Set(idx, value)
	// A sloppy assignment to an unresolvable name creates a configurable
	// property of the global object; so does any assignment to an inherited
	// one. The top-level bindings of a module are not properties.
	if !chunk.IsModule || readFromObject {
		vm.mirrorGlobalVar(idx, vm.heap.GetNameByIndex(idx), true)
	}
	return storeContinue
}

// hasGlobal reports whether the global at slot idx exists: HasBinding of the
// global environment. HasBinding of the global object is [[HasProperty]], so an
// inherited property (bare hasOwnProperty, #246) counts. The slot of a module's
// own binding is that binding, whether or not it is in use yet.
//
//go:noinline
func (vm *VM) hasGlobal(frame *CallFrame, ip, idx int) (bool, storeOutcome) {
	if vm.heap.IsInitialized(idx) {
		return true, storeContinue
	}
	name := vm.heap.GetNameByIndex(idx)
	if name == "" || strings.Contains(name, "\x00") || vm.GlobalObject == nil {
		return true, storeContinue
	}
	if _, ok := vm.heap.fallbackGlobal(idx); ok {
		return true, storeContinue
	}
	frame.ip = ip
	vm.helperCallDepth++
	has, err := vm.hasPropertyNamed(NewValueFromPlainObject(vm.GlobalObject), name)
	vm.helperCallDepth--
	return has, vm.settleHelper(err)
}

// storeReadOnlyGlobal is an assignment to the global at slot idx, which is not
// writable: a const always refuses it, a property only in strict code.
//
//go:noinline
func (vm *VM) storeReadOnlyGlobal(frame *CallFrame, ip, idx int, strict bool) storeOutcome {
	frame.ip = ip
	switch {
	case vm.heap.isConstant(idx):
		vm.ThrowTypeError("Assignment to constant variable.")
	case strict:
		name := vm.heap.GetNameByIndex(idx)
		if name == "" {
			name = fmt.Sprintf("<index %d>", idx)
		}
		vm.ThrowTypeError(fmt.Sprintf("Cannot assign to read only property '%s'", name))
	default:
		return storeContinue
	}
	return vm.afterThrow()
}

// bareGlobalName is the name the program uses for the heap name of a global,
// which has the module's path in front for a module's own binding.
func bareGlobalName(name string) string {
	return name[strings.LastIndexByte(name, 0)+1:]
}

// globalNamed reads the global called name for code in a with block, whose
// objects do not have it, as OpGetGlobal reads one by its slot (#797). An
// unresolvable name is a ReferenceError unless undefinedIfMissing.
//
//go:noinline
func (vm *VM) globalNamed(frame *CallFrame, ip int, name string, undefinedIfMissing bool) (Value, storeOutcome) {
	frame.ip = ip
	if idx, ok := vm.heap.nameToIndex[name]; ok {
		if v, set := vm.heap.Get(idx); set {
			if v.typ != TypeUninitialized {
				return v, storeContinue
			}
			vm.ThrowReferenceError(uninitializedBinding(name))
			return Undefined, vm.afterThrow()
		}
	}
	if vm.GlobalObject != nil && vm.GlobalObject.Has(name) {
		vm.helperCallDepth++
		v, err := vm.GetProperty(NewValueFromPlainObject(vm.GlobalObject), name)
		vm.helperCallDepth--
		return v, vm.settleHelper(err)
	}
	if v, ok := vm.heap.fallbackNamed(name); ok || undefinedIfMissing {
		return v, storeContinue
	}
	vm.ThrowReferenceError(fmt.Sprintf("%s is not defined", name))
	return Undefined, vm.afterThrow()
}

// afterThrow is where a run loop goes on after throwing an exception.
func (vm *VM) afterThrow() storeOutcome {
	if vm.unwinding || vm.frameCount == 0 {
		return storeExit
	}
	vm.handlerFound = false
	return storeReload
}
