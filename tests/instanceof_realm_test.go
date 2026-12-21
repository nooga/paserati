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
