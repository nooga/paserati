package builtins

import "github.com/nooga/paserati/pkg/vm"

// EnumerableOwnKeys is Object.keys(v) for host code: v's own enumerable
// string keys, read through [[OwnPropertyKeys]] and [[GetOwnProperty]], so a
// Proxy's traps run. It is the intrinsic, unaffected by a script replacing
// Object.keys.
func EnumerableOwnKeys(vmInstance *vm.VM, v vm.Value) ([]string, error) {
	arr, err := objectKeysWithVM(vmInstance, []vm.Value{v})
	if err != nil {
		return nil, err
	}
	if arr.Type() != vm.TypeArray {
		return nil, nil
	}
	a := arr.AsArray()
	keys := make([]string, a.Length())
	for i := range keys {
		keys[i] = a.Get(i).ToString()
	}
	return keys, nil
}
