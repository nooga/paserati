package tests

import (
	"testing"

	"github.com/nooga/paserati/pkg/driver"
	"github.com/nooga/paserati/pkg/vm"
)

// A realm built without the standard initializers has a Function.prototype
// that lacks the intrinsic @@hasInstance, so a host may install its own
// handler there. instanceof must call it: the plain-function shortcut applies
// only when the active realm's Function.prototype owns the locked intrinsic.
func TestInstanceofHonorsHandlerOnBareRealmFunctionPrototype(t *testing.T) {
	p := newSkipCheck()
	ctx, err := p.NewContextWithInitializers(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx.DefineNativeGlobal("yes", 1, func([]vm.Value) (vm.Value, error) { return vm.BooleanValue(true), nil })
	yes, _ := ctx.GetGlobal("yes")
	fp := ctx.Realm().FunctionPrototype.AsPlainObject()
	w, e, c := true, false, true
	fp.DefineOwnPropertyByKey(vm.NewSymbolKey(vm.WellKnownSymbols.HasInstance), yes, &w, &e, &c)

	v, errs := ctx.RunCode(`function F() {} ({}) instanceof F`, driver.RunOptions{Script: true})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if v.ToString() != "true" {
		t.Fatalf("({}) instanceof F = %s, want true from the realm's handler", v.ToString())
	}
}

// The shortcut caches "this Function.prototype owns the locked intrinsic". That
// answer holds only for the intrinsic it was checked against: NewContext re-runs
// the standard initializers and replaces the VM-wide FunctionProtoHasInstance,
// after which the old realm's handler must be called like any custom one. Here
// a bare realm's locked handler stands in for the old realm's intrinsic, so the
// two paths give different answers: the handler says false, the inline
// OrdinaryHasInstance says true.
func TestInstanceofShortcutCacheTracksIntrinsicIdentity(t *testing.T) {
	p := newSkipCheck()
	ctx, err := p.NewContextWithInitializers(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx.DefineNativeGlobal("no", 1, func([]vm.Value) (vm.Value, error) { return vm.BooleanValue(false), nil })
	handler, _ := ctx.GetGlobal("no")
	fp := ctx.Realm().FunctionPrototype.AsPlainObject()
	w, e, c := false, false, false
	fp.DefineOwnPropertyByKey(vm.NewSymbolKey(vm.WellKnownSymbols.HasInstance), handler, &w, &e, &c)

	machine := p.GetVM()
	saved := machine.FunctionProtoHasInstance
	t.Cleanup(func() { machine.FunctionProtoHasInstance = saved })
	const src = `function F() {} new F() instanceof F`

	// While the handler is the intrinsic, the shortcut applies (and caches).
	machine.FunctionProtoHasInstance = handler
	if v, errs := ctx.RunCode(src, driver.RunOptions{Script: true}); len(errs) > 0 || v.ToString() != "true" {
		t.Fatalf("handler as intrinsic: got %v %v, want true", v, errs)
	}
	// After the swap the handler is just a handler and must be called.
	ctx.DefineNativeGlobal("other", 1, func([]vm.Value) (vm.Value, error) { return vm.BooleanValue(true), nil })
	machine.FunctionProtoHasInstance, _ = ctx.GetGlobal("other")
	v, errs := ctx.RunCode(src, driver.RunOptions{Script: true})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if v.ToString() != "false" {
		t.Fatalf("after the intrinsic changed: got %s, want false from the realm's handler", v.ToString())
	}
}
