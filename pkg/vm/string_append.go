package vm

import (
	"strings"
	"unsafe"
	"weak"

	"github.com/nooga/paserati/pkg/wtf8"
)

// Building a string with `s += x` would copy all of s every time, which makes
// the loop quadratic. A string that grew once is likely to grow again, so the
// result of a long concatenation gets room to spare, and the next one writes
// behind it. Strings stay immutable: a string is a pointer and a length, the
// ones that were there before do not reach the new bytes, and each byte of a
// buffer is written once, because only the string that ends where the written
// part ends can be appended to in place.

const (
	// Copying less than this is cheaper than looking for a buffer.
	minAppendBytes = 256
	// How many strings can grow in turns.
	appendBuffers = 4
)

// appendBuffer is the allocation that a concatenation's result is at the start
// of. The pointer is weak, so that a buffer lives only as long as its strings.
type appendBuffer struct {
	addr      uintptr // the address of its first byte, to compare quickly
	data      weak.Pointer[byte]
	used, cap int
}

// ConcatStrings returns a+b.
func (vm *VM) ConcatStrings(a, b string) Value {
	switch {
	case len(a) < minAppendBytes || len(b) == 0:
		return NewString(wtf8.Concat(a, b))
	case wtf8.JoinsAtSeam(a, b):
		return NewString(wtf8.Concat(a, b))
	}

	n := len(a) + len(b)
	start := unsafe.StringData(a)
	slot := -1
	for i := range vm.appendBuffers {
		buf := &vm.appendBuffers[i]
		if buf.addr != uintptr(unsafe.Pointer(start)) || buf.used != len(a) || buf.data.Value() != start {
			continue
		}
		if n <= buf.cap {
			copy(unsafe.Slice(start, buf.cap)[len(a):], b)
			buf.used = n
			return NewString(unsafe.String(start, n))
		}
		slot = i
		break
	}

	// Only a string that has grown before gets room to grow.
	size := n
	if slot >= 0 {
		size += n / 2
	} else {
		slot = vm.nextAppendBuffer
		vm.nextAppendBuffer = (slot + 1) % appendBuffers
	}
	var data strings.Builder // unlike make, it does not clear the memory first
	data.Grow(size)
	data.WriteString(a)
	data.WriteString(b)
	first := unsafe.StringData(data.String())
	vm.appendBuffers[slot] = appendBuffer{
		addr: uintptr(unsafe.Pointer(first)),
		data: weak.Make(first),
		used: n,
		cap:  data.Cap(),
	}
	return NewString(unsafe.String(first, n))
}
