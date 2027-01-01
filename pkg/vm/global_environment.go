package vm

import "strings"

// The two halves of the global environment (ECMA-262 9.1.1.4).
//
// Both keep their bindings in the heap's slots, one slot per name. A slot is
// lexical when its binding belongs to the declarative record: a top-level let,
// const or class of a script, or any top-level binding of a module whose names
// are plain (see ModuleEnvironment.Shared). Such a binding is not a property of
// the global object, and a property of the same name is a separate variable
// that identifiers do not see (#795). Every other named slot belongs to the
// object record: it caches the value of the global object's property.
//
// A realm made with Realm.FollowGlobalObject has no such cache. Its slots other
// than the lexical ones stay empty, so that identifiers are looked up on the
// global object each time, and whoever changes that object changes the realm's
// globals (#801).

// isLexical reports whether slot index holds a lexical binding.
func (h *Heap) isLexical(index int) bool {
	return index >= 0 && index < len(h.lexical) && h.lexical[index]
}

// IsLexical reports whether name is a top-level let, const or class of an
// earlier script (or a module's binding, in a session of modules).
func (h *Heap) IsLexical(name string) bool {
	idx, ok := h.nameToIndex[name]
	return ok && h.isLexical(idx)
}

// PropertySlot returns the slot that holds the value of the global object's
// property name, if there is one: not for a lexical binding, and never in a
// realm that follows its global object.
func (h *Heap) PropertySlot(name string) (int, bool) {
	if h.follows != nil {
		return 0, false
	}
	idx, ok := h.nameToIndex[name]
	return idx, ok && !h.isLexical(idx)
}

// isConstant reports whether slot index holds a const.
func (h *Heap) isConstant(index int) bool {
	return index >= 0 && index < len(h.constant) && h.constant[index]
}

// setConstant records whether slot index holds a const. OpSetGlobalInit, which
// initializes one, makes the slot read-only.
func (h *Heap) setConstant(index int, constant bool) {
	if index >= len(h.constant) {
		if !constant {
			return
		}
		grown := make([]bool, max(len(h.values), index+1))
		copy(grown, h.constant)
		h.constant = grown
	}
	h.constant[index] = constant
}

// declareLexical makes slot index a new lexical binding, undefined for now. A
// property of the global object that had its value there keeps it.
func (vm *VM) declareLexical(index int, constant bool) {
	h := vm.heap
	if index >= h.size {
		h.Resize(index + 1)
	}
	if !h.isLexical(index) {
		if g := vm.GlobalObject; g != nil && h.follows == nil && h.IsInitialized(index) {
			name := h.unwatchGlobal(index, g)
			if name == "" {
				name = h.GetNameByIndex(index)
			}
			// A builtin's property is not kept current when code assigns to
			// the builtin by name.
			if i := g.shape.lookupStringField(name); i >= 0 && !g.shape.fields[i].isAccessor {
				g.SetOwn(name, h.values[index])
			}
		}
		if index >= len(h.lexical) {
			grown := make([]bool, len(h.values))
			copy(grown, h.lexical)
			h.lexical = grown
		}
		h.lexical[index] = true
	}
	h.writable[index] = true
	h.setConstant(index, constant)
	_ = h.Set(index, Undefined)
}

// FollowGlobalObject makes g the realm's global object and the only place its
// global variables are kept: var and function declarations, implicit globals
// and host globals are properties of g, and any change to g, made by whatever
// code in whatever realm, is seen by the realm's code at once.
//
// The globals the realm has so far, the builtins above all, become globals
// that identifiers and globalThis.name find when g and its prototypes do not
// have the name, but that are not own properties of g. Those g already has as
// its own are dropped. Call it once, after the builtins are set up.
//
// An identifier that is not lexical takes a property lookup in such a realm.
// Others are not affected.
func (r *Realm) FollowGlobalObject(g *PlainObject) {
	h, old := r.Heap, r.GlobalObject
	h.follows = g
	h.fallback = make([]Value, len(h.values))
	fillEmpty(h.fallback)
	for name, idx := range h.nameToIndex {
		if idx >= len(h.values) || h.isLexical(idx) || strings.Contains(name, "\x00") {
			continue
		}
		v := h.values[idx]
		h.values[idx] = heapEmptySlot
		if old != nil {
			h.unwatchGlobal(idx, old)
		}
		if v.typ == TypeUninitialized || g.HasOwn(name) {
			h.configurable[idx], h.writable[idx] = true, true
			continue
		}
		if name == "globalThis" && v.typ == TypeObject && v.AsPlainObject() == old {
			v = NewValueFromPlainObject(g)
		}
		h.fallback[idx] = v
		if name == "NaN" || name == "Infinity" || name == "undefined" {
			h.configurable[idx], h.writable[idx] = false, false
		}
	}
	r.GlobalObject = g
	if r.vm.currentRealm == r {
		r.vm.GlobalObject = g
	}
}

// fallbackGlobal returns the global in slot index of a realm that follows its
// global object, for a name that object does not have.
func (h *Heap) fallbackGlobal(index int) (Value, bool) {
	if index < 0 || index >= len(h.fallback) {
		return Undefined, false
	}
	v := h.fallback[index]
	if v.typ == TypeUninitialized {
		return Undefined, false
	}
	return v, true
}

// fallbackNamed is fallbackGlobal by name.
func (h *Heap) fallbackNamed(name string) (Value, bool) {
	if h.follows == nil {
		return Undefined, false
	}
	idx, ok := h.nameToIndex[name]
	if !ok {
		return Undefined, false
	}
	return h.fallbackGlobal(idx)
}

// named returns the global called name for the host. It does not run getters.
func (h *Heap) named(name string) (Value, bool) {
	idx, ok := h.nameToIndex[name]
	if h.follows == nil || ok && h.isLexical(idx) {
		if !ok {
			return Undefined, false
		}
		return h.Get(idx)
	}
	if v, ok := h.follows.GetOwn(name); ok {
		if _, _, _, _, accessor := h.follows.GetOwnAccessor(name); !accessor {
			return v, true
		}
	}
	return h.fallbackNamed(name)
}

// scriptThis is the value of this at the top level of a script.
func (vm *VM) scriptThis() Value {
	if vm.heap.follows == nil {
		v, _ := vm.GetGlobal("globalThis")
		return v
	}
	if v, ok := vm.heap.fallbackNamed("globalThis"); ok {
		return v
	}
	return NewValueFromPlainObject(vm.GlobalObject)
}

// GlobalPropertyDeleted takes note that the property name was deleted from the
// global object.
func (vm *VM) GlobalPropertyDeleted(name string) {
	h := vm.heap
	if h.follows != nil {
		if idx, ok := h.nameToIndex[name]; ok && idx < len(h.fallback) {
			h.fallback[idx] = heapEmptySlot
		}
		return
	}
	if idx, ok := h.PropertySlot(name); ok && h.Delete(idx) {
		vm.unmirrorGlobalVar(idx)
	}
}

// deleteGlobal is `delete name` for the global in slot index.
func (vm *VM) deleteGlobal(index int) bool {
	h := vm.heap
	if h.isLexical(index) {
		return false
	}
	if h.follows == nil {
		deleted := h.Delete(index)
		if deleted {
			vm.unmirrorGlobalVar(index)
		}
		return deleted
	}
	name := h.GetNameByIndex(index)
	if _, ok := h.fallbackGlobal(index); ok && !h.configurable[index] && !h.follows.HasOwn(name) {
		return false // NaN, Infinity, undefined
	}
	if !h.follows.DeleteOwn(name) {
		return false
	}
	vm.GlobalPropertyDeleted(name)
	return true
}

// declareFollowed is declareGlobal for a realm that follows its global object.
func (vm *VM) declareFollowed(name string, flags byte, value Value) {
	g := vm.GlobalObject
	w, e, c := true, true, flags&DeclareGlobalDeletable != 0
	i := g.shape.lookupStringField(name)
	switch {
	case flags&DeclareGlobalFunction == 0:
		if i < 0 && g.IsExtensible() {
			g.DefineOwnProperty(name, Undefined, &w, &e, &c)
		}
	case i < 0 || g.shape.fields[i].configurable:
		if i >= 0 || g.IsExtensible() {
			g.DefineOwnProperty(name, value, &w, &e, &c)
		}
	default:
		g.SetOwn(name, value)
	}
}
