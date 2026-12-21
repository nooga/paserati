package vm

import "testing"

// A global var's property can disappear from the global object while the heap
// slot still has a watch for it. When globalThis.x already existed as a
// configurable property, mirroring `var x` keeps its attributes, so x stays
// deletable; deleting it through a Proxy around globalThis removes the
// property without unmirroring. Reflecting the script's vars again must then
// define it as a script var, non-configurable and holding the slot's value,
// rather than trust the stale watch.
func TestReflectScriptVarsRecreatesPropertyBehindStaleWatch(t *testing.T) {
	vm := NewVM()
	idx := vm.heap.Size()
	vm.heap.UpdateNameToIndex(map[string]int{"x": idx})
	_ = vm.heap.Set(idx, NumberValue(1))
	chunk := &Chunk{VarGlobalIndices: []uint16{uint16(idx)}}
	g := vm.GlobalObject
	w, e, c := true, true, true
	g.DefineOwnProperty("x", NumberValue(0), &w, &e, &c)

	vm.reflectScriptVars(chunk)
	if v, ok := g.GetOwn("x"); !ok || !v.Is(NumberValue(1)) {
		t.Fatalf("first reflect: x = %v, %v", v, ok)
	}

	if !g.DeleteOwn("x") { // the property goes; the slot's watch stays
		t.Fatal("DeleteOwn did not remove x")
	}
	if _, ok := g.GetOwn("x"); ok {
		t.Fatal("x still present after DeleteOwn")
	}
	vm.reflectScriptVars(chunk)

	fi := g.shape.lookupStringField("x")
	if fi < 0 {
		t.Fatal("x not recreated on the global object")
	}
	f := g.shape.fields[fi]
	if f.configurable || !g.properties[f.offset].Is(NumberValue(1)) {
		t.Fatalf("recreated x: configurable=%v value=%v, want false and 1", f.configurable, g.properties[f.offset])
	}
}
