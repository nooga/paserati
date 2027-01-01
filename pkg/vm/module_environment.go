package vm

import (
	"fmt"
	"strings"
)

// Module environments (ECMA-262 16.2.1.7.3.1, InitializeEnvironment).
//
// A module's top-level bindings exist before any code of its graph runs:
// functions can be called, vars are undefined, and everything else is in its
// temporal dead zone. In a cycle of modules an importer sees them like that
// (#802), so they cannot be set up by the module's own code.

// ModuleEnvironment lists the top-level bindings of a module by heap slot.
type ModuleEnvironment struct {
	Uninitialized []uint16 // let, const, class and `export default <expression>`
	Constants     []uint16 // those of Uninitialized that are consts
	Vars          []uint16
	Functions     []ModuleFunctionBinding
	Namespaces    []ModuleNamespaceBinding // `export * as ns` and exported `import * as ns`

	// Shared is set when the slots go by the plain names, which the module
	// has in common with the realm's globals (an entry module, or a line of
	// a session). Its code sets its bindings up itself, once the modules it
	// requests have run: those must not find its `const process` in place of
	// the global one.
	Shared bool

	// Exports and ReExports are the module's export tables (see
	// ModuleRecord), set when the bindings are Shared: the loader's record of
	// such a module, if there is one, is of another compilation, with slots
	// of its own.
	Exports   map[string]uint16
	ReExports map[string]ModuleReExport
}

// exportTables returns the slots of the module's own exports and its
// re-exports.
func (vm *VM) exportTables(modulePath string, ctx *ModuleContext) (map[string]uint16, map[string]ModuleReExport) {
	if ctx.chunk != nil && ctx.record == nil {
		if env := ctx.chunk.ModuleEnv; env != nil && env.Shared {
			return env.Exports, env.ReExports
		}
	}
	if rec := vm.moduleRecordOf(modulePath, ctx); rec != nil {
		return rec.GetExportIndices(), rec.GetReExports()
	}
	return nil, nil
}

// ModuleFunctionBinding is a hoisted function: a constant of the chunk.
type ModuleFunctionBinding struct{ Slot, Constant uint16 }

// ModuleNamespaceBinding is an exported namespace object of another module.
type ModuleNamespaceBinding struct {
	Slot   uint16
	Module string // resolved path
}

// initialValue returns what the binding in slot starts out as.
func (e *ModuleEnvironment) initialValue(chunk *Chunk, slot int) (Value, bool) {
	for _, s := range e.Uninitialized {
		if int(s) == slot {
			return Uninitialized, true
		}
	}
	for _, f := range e.Functions {
		if int(f.Slot) == slot {
			return chunk.Constants[f.Constant], true
		}
	}
	for _, s := range e.Vars {
		if int(s) == slot {
			return Undefined, true
		}
	}
	return Undefined, false
}

// createModuleFunction makes the function object of f and puts it in the place
// of the constant, where the module's own code loads it from.
func (vm *VM) createModuleFunction(chunk *Chunk, f ModuleFunctionBinding) Value {
	var fn *FunctionObject
	switch v := chunk.Constants[f.Constant]; v.Type() {
	case TypeFunction:
		fn = v.AsFunction()
	case TypeClosure: // the chunk has run before
		fn = v.AsClosure().Fn
	default:
		return v
	}
	closure := NewClosure(fn.inRealm(vm.currentRealm), nil)
	vm.setIntrinsicFunctionProto(closure.AsClosure())
	chunk.Constants[f.Constant] = closure
	return closure
}

// setIntrinsicFunctionProto sets the [[Prototype]] a function of cl's kind
// gets when it is created.
func (vm *VM) setIntrinsicFunctionProto(cl *ClosureObject) {
	proto := Undefined
	switch fn := cl.Fn; {
	case fn.IsGenerator && fn.IsAsync:
		proto = vm.AsyncGeneratorFunctionPrototype
	case fn.IsGenerator:
		proto = vm.GeneratorFunctionPrototype
	case fn.IsAsync:
		proto = vm.AsyncFunctionPrototype
	}
	if proto.IsUndefined() {
		proto = vm.FunctionPrototype
	}
	cl.SetProto(proto)
}

// initializeModuleEnvironment sets up the bindings of the module chunk is
// compiled from, except those that go by plain names (see Shared). The slot of
// a default export never does.
func (vm *VM) initializeModuleEnvironment(chunk *Chunk) {
	env := chunk.ModuleEnv
	if env == nil {
		return
	}
	set := func(slot uint16, v Value) {
		if !env.Shared || strings.Contains(vm.heap.GetNameByIndex(int(slot)), "\x00") {
			_ = vm.heap.Set(int(slot), v) // the compiler allocated the slot
		}
	}
	for _, slot := range env.Vars {
		set(slot, Undefined)
	}
	for _, slot := range env.Uninitialized {
		set(slot, Uninitialized)
	}
	if !env.Shared {
		for _, slot := range env.Constants {
			vm.heap.setConstant(int(slot), true)
		}
	}
	for _, f := range env.Functions {
		set(f.Slot, vm.createModuleFunction(chunk, f))
	}
}

// ensureModuleEnvironment does that for code Interpret is about to run,
// unless it was done when the module's context was made.
func (vm *VM) ensureModuleEnvironment(chunk *Chunk) {
	if chunk.ModuleEnv == nil {
		return
	}
	if ctx := vm.moduleContexts[chunk.ModulePath]; ctx != nil && ctx.chunk == chunk {
		return
	}
	vm.initializeModuleEnvironment(chunk)
}

// exportedBinding is where an export's live binding is: a heap slot, and the
// module that declares it.
type exportedBinding struct {
	module *ModuleContext
	slot   int
}

// value returns the binding's value, or Uninitialized in its dead zone.
func (b exportedBinding) value(vm *VM) Value {
	var env *ModuleEnvironment
	if b.module.chunk != nil {
		env = b.module.chunk.ModuleEnv
	}
	if env != nil && env.Shared && b.module.evaluation.entry && !b.module.evaluation.requestsDone && len(b.module.chunk.ModuleRequests) > 0 {
		// The module's code has yet to set this up; what is in the slot now
		// is a global of that name.
		if v, ok := env.initialValue(b.module.chunk, b.slot); ok {
			return v
		}
		if v, ok := b.namespace(vm, env); ok {
			return v
		}
		return Undefined
	}
	v, ok := vm.heap.Get(b.slot)
	if ok {
		return v
	}
	if env != nil {
		if ns, ok := b.namespace(vm, env); ok {
			_ = vm.heap.Set(b.slot, ns)
			return ns
		}
	}
	return Undefined
}

func (b exportedBinding) namespace(vm *VM, env *ModuleEnvironment) (Value, bool) {
	for _, n := range env.Namespaces {
		if int(n.Slot) == b.slot {
			return vm.createModuleNamespace(n.Module), true
		}
	}
	return Undefined, false
}

// uninitializedBinding is the ReferenceError for using name too early. name
// may be a heap name, which for a module's binding includes the module.
func uninitializedBinding(name string) string {
	return fmt.Sprintf("Cannot access '%s' before initialization", bareGlobalName(name))
}

// checkNamespaceBinding throws if key names an export of the module namespace
// po that is still in its dead zone: [[GetOwnProperty]] of a namespace reads
// the binding (ECMA-262 10.4.6.5).
func (vm *VM) checkNamespaceBinding(po *PlainObject, key string) error {
	if !po.IsModuleNamespace() {
		return nil
	}
	if _, _, _, _, waiting := po.GetOwnAccessor(key); waiting { // see updateExport
		return vm.NewReferenceError(uninitializedBinding(key))
	}
	return nil
}

// CheckNamespaceBinding is checkNamespaceBinding for a value that may not be
// a module namespace.
func (vm *VM) CheckNamespaceBinding(obj Value, key string) error {
	if obj.Type() != TypeObject {
		return nil
	}
	return vm.checkNamespaceBinding(obj.AsPlainObject(), key)
}

// CheckNamespaceBindings is CheckNamespaceBinding for every export.
func (vm *VM) CheckNamespaceBindings(obj Value) error {
	if obj.Type() != TypeObject || !obj.AsPlainObject().IsModuleNamespace() {
		return nil
	}
	po := obj.AsPlainObject()
	for _, name := range po.OwnPropertyNames() {
		if err := vm.checkNamespaceBinding(po, name); err != nil {
			return err
		}
	}
	return nil
}
