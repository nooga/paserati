package builtins

import (
	"slices"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// Priority constant for FormData
const PriorityFormData = 191 // After Blob, before fetch

type FormDataInitializer struct{}

func (f *FormDataInitializer) Name() string {
	return "FormData"
}

func (f *FormDataInitializer) Priority() int {
	return PriorityFormData
}

func (f *FormDataInitializer) InitTypes(ctx *TypeContext) error {
	// FormData type
	formDataType := ctx.instance("FormData").
		WithProperty("append", types.NewOptionalFunction([]types.Type{types.String, types.Any, types.String}, types.Undefined, []bool{false, false, true})).
		WithProperty("delete", types.NewSimpleFunction([]types.Type{types.String}, types.Undefined)).
		WithProperty("get", types.NewSimpleFunction([]types.Type{types.String}, types.Any)).
		WithProperty("getAll", types.NewSimpleFunction([]types.Type{types.String}, types.Any)).
		WithProperty("has", types.NewSimpleFunction([]types.Type{types.String}, types.Boolean)).
		WithProperty("set", types.NewOptionalFunction([]types.Type{types.String, types.Any, types.String}, types.Undefined, []bool{false, false, true})).
		WithProperty("constructor", types.Any) // Avoid circular reference, use Any for constructor property

	withPairMembers(formDataType, types.Any, ctx.iterators().FormData)

	// new (form?: HTMLFormElement, submitter?: HTMLElement | null): FormData
	// FIXME: the DOM's elements are not declared, so they are any.
	formDataConstructorType := types.NewObjectType().
		WithConstructSignature(generic(types.SigOptional([]types.Type{types.Any, types.Any}, formDataType, []bool{true, true}), []string{"form", "submitter"})).
		WithProperty("prototype", formDataType)

	return ctx.DefineGlobal("FormData", formDataConstructorType)
}

func (f *FormDataInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmi := ctx.VM
	c := newWebClass(vmi, "FormData", 0, func([]vm.Value) (*FormData, error) { return &FormData{}, nil })
	vmi.CurrentRealm().FormDataPrototype = c.prototype()

	// named defines a method whose first argument is the name of an entry.
	named := func(method string, required int, fn func(fd *FormData, name string, args []vm.Value) (vm.Value, error)) {
		c.method(method, required, func(fd *FormData, args []vm.Value) (vm.Value, error) {
			name, err := toUSVString(vmi, args[0])
			if err != nil {
				return vm.Undefined, err
			}
			return fn(fd, name, args)
		})
	}
	named("append", 2, func(fd *FormData, name string, args []vm.Value) (vm.Value, error) {
		entry, err := newFormDataEntry(vmi, "append", name, args)
		if err == nil {
			fd.entries = append(fd.entries, entry)
		}
		return vm.Undefined, err
	})
	named("delete", 1, func(fd *FormData, name string, _ []vm.Value) (vm.Value, error) {
		fd.entries = slices.DeleteFunc(fd.entries, func(e FormDataEntry) bool { return e.name == name })
		return vm.Undefined, nil
	})
	named("get", 1, func(fd *FormData, name string, _ []vm.Value) (vm.Value, error) {
		for _, entry := range fd.entries {
			if entry.name == name {
				return entry.value, nil
			}
		}
		return vm.Null, nil
	})
	named("getAll", 1, func(fd *FormData, name string, _ []vm.Value) (vm.Value, error) {
		var values []vm.Value
		for _, entry := range fd.entries {
			if entry.name == name {
				values = append(values, entry.value)
			}
		}
		return vm.NewArrayWithArgs(values), nil
	})
	named("has", 1, func(fd *FormData, name string, _ []vm.Value) (vm.Value, error) {
		return vm.BooleanValue(slices.ContainsFunc(fd.entries, func(e FormDataEntry) bool { return e.name == name })), nil
	})
	// set replaces the first entry with the name and removes the others.
	named("set", 2, func(fd *FormData, name string, args []vm.Value) (vm.Value, error) {
		entry, err := newFormDataEntry(vmi, "set", name, args)
		if err != nil {
			return vm.Undefined, err
		}
		var entries []FormDataEntry
		placed := false
		for _, e := range fd.entries {
			if e.name != name {
				entries = append(entries, e)
			} else if !placed {
				entries = append(entries, entry)
				placed = true
			}
		}
		if !placed {
			entries = append(entries, entry)
		}
		fd.entries = entries
		return vm.Undefined, nil
	})
	c.iterable(func(fd *FormData) pairList { return fd })

	return ctx.DefineGlobal("FormData", c.ctor)
}

// FormDataEntry represents a single entry in FormData
type FormDataEntry struct {
	name     string
	value    vm.Value // a string or a Blob
	filename string   // of a Blob
}

// FormData represents form data that can be sent with fetch
type FormData struct {
	entries []FormDataEntry
}

func (fd *FormData) pairCount() int { return len(fd.entries) }

func (fd *FormData) pairAt(i int) (name, value vm.Value) {
	return vm.NewString(fd.entries[i].name), fd.entries[i].value
}

// newFormDataEntry creates an entry from the arguments of append or set.
func newFormDataEntry(vmi *vm.VM, method, name string, args []vm.Value) (FormDataEntry, error) {
	entry := FormDataEntry{name: name}
	value := args[1]
	if _, ok := webState[*Blob](value); ok {
		// There is no File class here, but a host may have made one, with a
		// name, on top of Blob.
		entry.value, entry.filename = value, "blob"
		filename := vm.Undefined
		if len(args) > 2 {
			filename = args[2]
		}
		if filename.IsUndefined() {
			var err error
			if filename, err = vmi.GetProperty(value, "name"); err != nil {
				return entry, err
			}
		}
		if filename.IsUndefined() {
			return entry, nil
		}
		s, err := toUSVString(vmi, filename)
		entry.filename = s
		return entry, err
	}
	if len(args) > 2 && !args[2].IsUndefined() {
		return entry, vmi.NewTypeError("FormData." + method + ": Expected value to be an instance of Blob.")
	}
	s, err := toUSVString(vmi, value)
	entry.value = vm.NewString(s)
	return entry, err
}

// NewFormDataValue creates the FormData object for fd in the current realm.
func NewFormDataValue(vmInstance *vm.VM, fd *FormData) vm.Value {
	return webObject(fd, vmInstance.CurrentRealm().FormDataPrototype)
}

// GetEntries returns the form data entries for serialization
func (fd *FormData) GetEntries() []FormDataEntry {
	return fd.entries
}
