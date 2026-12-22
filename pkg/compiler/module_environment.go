package compiler

import "github.com/nooga/paserati/pkg/vm"

// The module's top-level bindings are recorded in the chunk's ModuleEnv, which
// the VM sets up before any code of the module graph runs. A module whose
// bindings go by plain names (ModuleEnvironment.Shared) also sets them up in
// its own code, like a script.

// declareModuleVar records a var. It reports whether that is all there is to
// do.
func (c *Compiler) declareModuleVar(slot uint16) bool {
	env := c.chunk.ModuleEnv
	if env == nil {
		return false
	}
	env.Vars = append(env.Vars, slot)
	return !env.Shared
}

// declareModuleFunction is declareModuleVar for a hoisted function.
func (c *Compiler) declareModuleFunction(slot, constant uint16) bool {
	env := c.chunk.ModuleEnv
	if env == nil {
		return false
	}
	env.Functions = append(env.Functions, vm.ModuleFunctionBinding{Slot: slot, Constant: constant})
	return !env.Shared
}

func (c *Compiler) declareModuleNamespace(slot int, module string) {
	if env := c.chunk.ModuleEnv; env != nil {
		env.Namespaces = append(env.Namespaces, vm.ModuleNamespaceBinding{Slot: uint16(slot), Module: module})
	}
}

// declareUninitializedGlobal puts a top-level let, const or class in its
// temporal dead zone.
func (c *Compiler) declareUninitializedGlobal(slot uint16) {
	if env := c.chunk.ModuleEnv; env != nil {
		env.Uninitialized = append(env.Uninitialized, slot)
		if !env.Shared {
			return
		}
	}
	reg := c.regAlloc.Alloc()
	c.emitLoadUninitialized(reg, 0)
	c.emitSetGlobalInit(slot, reg, 0)
	c.regAlloc.Free(reg)
}
