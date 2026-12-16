package builtins

import (
	"encoding/binary"
	"math"
	"sync"
	"time"
	"unsafe"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

type AtomicsInitializer struct{}

func (a *AtomicsInitializer) Name() string {
	return "Atomics"
}

func (a *AtomicsInitializer) Priority() int {
	return PriorityMath + 5 // After Math, after SharedArrayBuffer/TypedArrays
}

func (a *AtomicsInitializer) InitTypes(ctx *TypeContext) error {
	// Create Atomics namespace type with all methods
	atomicsType := types.NewObjectType().
		WithProperty("add", types.NewSimpleFunction([]types.Type{types.Any, types.Number, types.Number}, types.Number)).
		WithProperty("and", types.NewSimpleFunction([]types.Type{types.Any, types.Number, types.Number}, types.Number)).
		WithProperty("compareExchange", types.NewSimpleFunction([]types.Type{types.Any, types.Number, types.Number, types.Number}, types.Number)).
		WithProperty("exchange", types.NewSimpleFunction([]types.Type{types.Any, types.Number, types.Number}, types.Number)).
		WithProperty("isLockFree", types.NewSimpleFunction([]types.Type{types.Number}, types.Boolean)).
		WithProperty("load", types.NewSimpleFunction([]types.Type{types.Any, types.Number}, types.Number)).
		WithProperty("notify", types.NewOptionalFunction([]types.Type{types.Any, types.Number, types.Number}, types.Number, []bool{false, false, true})).
		WithProperty("or", types.NewSimpleFunction([]types.Type{types.Any, types.Number, types.Number}, types.Number)).
		WithProperty("pause", types.NewOptionalFunction([]types.Type{types.Number}, types.Undefined, []bool{true})).
		WithProperty("store", types.NewSimpleFunction([]types.Type{types.Any, types.Number, types.Number}, types.Number)).
		WithProperty("sub", types.NewSimpleFunction([]types.Type{types.Any, types.Number, types.Number}, types.Number)).
		// The value is a number or a bigint, matching the array; the timeout
		// is optional.
		WithProperty("wait", types.NewOptionalFunction([]types.Type{types.Any, types.Number, types.Any, types.Number}, types.String, []bool{false, false, false, true})).
		WithProperty("waitAsync", types.NewOptionalFunction([]types.Type{types.Any, types.Number, types.Any, types.Number}, types.Any, []bool{false, false, false, true})).
		WithProperty("xor", types.NewSimpleFunction([]types.Type{types.Any, types.Number, types.Number}, types.Number))

	return ctx.DefineGlobal("Atomics", atomicsType)
}

func (a *AtomicsInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmi := ctx.VM
	atomicsObj := vm.NewObject(vmi.ObjectPrototype).AsPlainObject()

	if vmi.SymbolToStringTag.Type() == vm.TypeSymbol {
		f, t := false, true
		atomicsObj.DefineOwnPropertyByKey(vm.NewSymbolKey(vmi.SymbolToStringTag), vm.NewString("Atomics"), &f, &f, &t)
	}

	def := func(name string, arity int, fn func(args []vm.Value) (vm.Value, error)) {
		atomicsObj.SetOwnNonEnumerable(name, vm.NewNativeFunction(arity, false, name, func(args []vm.Value) (vm.Value, error) {
			return finishNative(fn(args))
		}))
	}

	rmw := func(name string, op func(old, v uint64) uint64) {
		def(name, 3, func(args []vm.Value) (vm.Value, error) {
			return atomicReadModifyWrite(vmi, args, op)
		})
	}
	rmw("add", func(old, v uint64) uint64 { return old + v })
	rmw("and", func(old, v uint64) uint64 { return old & v })
	rmw("exchange", func(old, v uint64) uint64 { return v })
	rmw("or", func(old, v uint64) uint64 { return old | v })
	rmw("sub", func(old, v uint64) uint64 { return old - v })
	rmw("xor", func(old, v uint64) uint64 { return old ^ v })

	def("compareExchange", 4, func(args []vm.Value) (vm.Value, error) {
		ta, byteIndex, err := validateAtomicAccessOnIntegerTA(vmi, argOrUndefined(args, 0), argOrUndefined(args, 1), false)
		if err != nil {
			return vm.Undefined, err
		}
		kind := ta.GetElementType()
		expected, err := vmi.TypedArrayToNumeric(kind, argOrUndefined(args, 2))
		if err != nil {
			return vm.Undefined, err
		}
		replacement, err := vmi.TypedArrayToNumeric(kind, argOrUndefined(args, 3))
		if err != nil {
			return vm.Undefined, err
		}
		if err := revalidateAtomicAccess(vmi, ta, byteIndex); err != nil {
			return vm.Undefined, err
		}
		size := ta.GetBytesPerElement()
		expBits := encodeBits(kind, size, expected)
		repBits := encodeBits(kind, size, replacement)
		atomicsMu.Lock()
		data := ta.GetBufferData().GetData()[byteIndex : byteIndex+size]
		old := vm.DecodeElement(kind, data)
		if readBits(data, size) == expBits {
			writeBits(data, size, repBits)
		}
		atomicsMu.Unlock()
		return old, nil
	})

	def("isLockFree", 1, func(args []vm.Value) (vm.Value, error) {
		n, err := toIntegerOrInfinityFloat(vmi, argOrUndefined(args, 0))
		if err != nil {
			return vm.Undefined, err
		}
		switch n {
		case 1, 2, 4, 8:
			return vm.BooleanValue(true), nil
		}
		return vm.BooleanValue(false), nil
	})

	def("load", 2, func(args []vm.Value) (vm.Value, error) {
		ta, byteIndex, err := validateAtomicAccessOnIntegerTA(vmi, argOrUndefined(args, 0), argOrUndefined(args, 1), false)
		if err != nil {
			return vm.Undefined, err
		}
		if err := revalidateAtomicAccess(vmi, ta, byteIndex); err != nil {
			return vm.Undefined, err
		}
		atomicsMu.Lock()
		v := vm.DecodeElement(ta.GetElementType(), ta.GetBufferData().GetData()[byteIndex:])
		atomicsMu.Unlock()
		return v, nil
	})

	def("store", 3, func(args []vm.Value) (vm.Value, error) {
		ta, byteIndex, err := validateAtomicAccessOnIntegerTA(vmi, argOrUndefined(args, 0), argOrUndefined(args, 1), false)
		if err != nil {
			return vm.Undefined, err
		}
		kind := ta.GetElementType()
		v, err := vmi.TypedArrayToNumeric(kind, argOrUndefined(args, 2))
		if err != nil {
			return vm.Undefined, err
		}
		if !kind.IsBigInt() {
			f := v.ToFloat()
			if math.IsNaN(f) {
				f = 0
			}
			v = vm.Number(math.Trunc(f) + 0)
		}
		if err := revalidateAtomicAccess(vmi, ta, byteIndex); err != nil {
			return vm.Undefined, err
		}
		atomicsMu.Lock()
		vm.EncodeElement(kind, ta.GetBufferData().GetData()[byteIndex:], v)
		atomicsMu.Unlock()
		return v, nil
	})

	def("pause", 0, func(args []vm.Value) (vm.Value, error) {
		if len(args) > 0 && !args[0].IsUndefined() {
			arg := args[0]
			if !arg.IsNumber() {
				return vm.Undefined, vmi.NewTypeError("Atomics.pause iterationNumber must be an integral Number")
			}
			num := arg.ToFloat()
			if math.IsNaN(num) || math.IsInf(num, 0) || num != math.Trunc(num) {
				return vm.Undefined, vmi.NewTypeError("Atomics.pause iterationNumber must be an integral Number")
			}
		}
		return vm.Undefined, nil
	})

	def("notify", 3, func(args []vm.Value) (vm.Value, error) {
		ta, byteIndex, err := validateAtomicAccessOnIntegerTA(vmi, argOrUndefined(args, 0), argOrUndefined(args, 1), true)
		if err != nil {
			return vm.Undefined, err
		}
		count := math.Inf(1)
		if c := argOrUndefined(args, 2); !c.IsUndefined() {
			n, err := toIntegerOrInfinityFloat(vmi, c)
			if err != nil {
				return vm.Undefined, err
			}
			count = math.Max(n, 0)
		}
		sab := ta.GetSharedBuffer()
		if sab == nil {
			return vm.Number(0), nil
		}
		return vm.Number(float64(atomicsNotify(waiterKeyFor(sab, byteIndex), count))), nil
	})

	def("wait", 4, func(args []vm.Value) (vm.Value, error) {
		return atomicsDoWait(vmi, false, args)
	})
	def("waitAsync", 4, func(args []vm.Value) (vm.Value, error) {
		return atomicsDoWait(vmi, true, args)
	})

	return ctx.DefineGlobal("Atomics", vm.NewValueFromPlainObject(atomicsObj))
}

// atomicsMu serializes every Atomics operation and guards the waiter lists.
// Agents run on their own goroutines (and VMs) but share SharedArrayBuffer
// memory, so a single process-wide lock makes the operations sequentially
// consistent with respect to each other.
var atomicsMu sync.Mutex

// waiterKey identifies a WaiterList: the shared data block and a byte index.
// Agents wrap the same Go slice in their own SharedArrayBuffer objects, so
// the base address of the data identifies the block across agents.
type waiterKey struct {
	block unsafe.Pointer
	index int
}

func waiterKeyFor(sab *vm.SharedArrayBufferObject, byteIndex int) waiterKey {
	return waiterKey{block: unsafe.Pointer(unsafe.SliceData(sab.GetData())), index: byteIndex}
}

// atomicsWaiter is a WaiterRecord. settled is set, under atomicsMu, by
// whichever of notify, the timeout or cancellation gets to it first.
type atomicsWaiter struct {
	settled bool
	ch      chan struct{} // closed when the waiter is settled
	timer   *time.Timer   // async waiters with a finite timeout
	resolve func(value string)
}

// settleLocked marks w settled with value; atomicsMu must be held and w
// must already be off its list.
func (w *atomicsWaiter) settleLocked(value string) {
	w.settled = true
	close(w.ch)
	if w.timer != nil {
		w.timer.Stop()
	}
	if w.resolve != nil {
		w.resolve(value)
	}
}

var waiterLists = map[waiterKey][]*atomicsWaiter{}

// removeWaiterLocked drops w from its list; atomicsMu must be held.
func removeWaiterLocked(key waiterKey, w *atomicsWaiter) {
	list := waiterLists[key]
	for i, x := range list {
		if x == w {
			list = append(list[:i:i], list[i+1:]...)
			break
		}
	}
	if len(list) == 0 {
		delete(waiterLists, key)
	} else {
		waiterLists[key] = list
	}
}

// atomicsNotify wakes up to count waiters on key in FIFO order and returns
// how many it woke.
func atomicsNotify(key waiterKey, count float64) int {
	atomicsMu.Lock()
	defer atomicsMu.Unlock()
	list := waiterLists[key]
	n := 0
	for n < len(list) && float64(n) < count {
		list[n].settleLocked("ok")
		n++
	}
	if n == len(list) {
		delete(waiterLists, key)
	} else if n > 0 {
		waiterLists[key] = append([]*atomicsWaiter(nil), list[n:]...)
	}
	return n
}

// agentCannotBlock records the agents (VMs) for which AgentCanSuspend() is
// false. Agents can block by default; a host marks its main thread with
// SetAgentCanBlock(vm, false) when it must not (test262's CanBlockIsFalse).
var agentCannotBlock sync.Map

// SetAgentCanBlock sets whether Atomics.wait may suspend the agent running
// on v. Hosts must call SetAgentCanBlock(v, true) when discarding a VM they
// marked as non-blocking, so the record is dropped.
func SetAgentCanBlock(v *vm.VM, canBlock bool) {
	if canBlock {
		agentCannotBlock.Delete(v)
	} else {
		agentCannotBlock.Store(v, true)
	}
}

func agentCanSuspend(v *vm.VM) bool {
	_, no := agentCannotBlock.Load(v)
	return !no
}

// atomicsDoWait is DoWait (25.4.3.14) for Atomics.wait (sync) and
// Atomics.waitAsync (async).
func atomicsDoWait(vmi *vm.VM, async bool, args []vm.Value) (vm.Value, error) {
	ta, err := validateIntegerTypedArray(vmi, argOrUndefined(args, 0), true)
	if err != nil {
		return vm.Undefined, err
	}
	sab := ta.GetSharedBuffer()
	if sab == nil {
		return vm.Undefined, vmi.NewTypeError("Atomics wait requires a shared typed array")
	}
	byteIndex, err := validateAtomicAccess(vmi, ta, argOrUndefined(args, 1))
	if err != nil {
		return vm.Undefined, err
	}
	kind := ta.GetElementType()
	v, err := vmi.TypedArrayToNumeric(kind, argOrUndefined(args, 2))
	if err != nil {
		return vm.Undefined, err
	}
	size := ta.GetBytesPerElement()
	expected := encodeBits(kind, size, v)
	q := math.NaN()
	if t := argOrUndefined(args, 3); !t.IsUndefined() {
		qv, err := vmi.TypedArrayToNumeric(vm.TypedArrayFloat64, t)
		if err != nil {
			return vm.Undefined, err
		}
		q = qv.ToFloat()
	}
	infinite := math.IsNaN(q) || math.IsInf(q, 1)
	var timeout time.Duration
	if !infinite {
		ms := math.Max(q, 0)
		if ms > float64(math.MaxInt64/int64(time.Millisecond)) {
			infinite = true
		} else {
			timeout = time.Duration(ms * float64(time.Millisecond))
		}
	}
	if !async && !agentCanSuspend(vmi) {
		return vm.Undefined, vmi.NewTypeError("Atomics.wait cannot be called in this context")
	}
	key := waiterKeyFor(sab, byteIndex)

	makeResult := func(isAsync bool, value vm.Value) vm.Value {
		obj := vm.NewObject(vmi.ObjectPrototype).AsPlainObject()
		obj.SetOwn("async", vm.BooleanValue(isAsync))
		obj.SetOwn("value", value)
		return vm.NewValueFromPlainObject(obj)
	}

	atomicsMu.Lock()
	data := sab.GetData()
	if byteIndex+size > len(data) || readBits(data[byteIndex:], size) != expected {
		atomicsMu.Unlock()
		if async {
			return makeResult(false, vm.NewString("not-equal")), nil
		}
		return vm.NewString("not-equal"), nil
	}
	if async && !infinite && timeout == 0 {
		atomicsMu.Unlock()
		return makeResult(false, vm.NewString("timed-out")), nil
	}

	if async {
		promiseVal := vmi.NewPendingPromise()
		promise := promiseVal.AsPromise()
		rt := vmi.GetAsyncRuntime()
		rt.BeginExternalOp()
		w := &atomicsWaiter{ch: make(chan struct{})}
		// resolve runs under atomicsMu on whichever goroutine settles the
		// waiter; the promise itself is settled on the owning VM's
		// goroutine.
		w.resolve = func(value string) {
			// A microtask, not a macrotask: a page polling with
			// setTimeout(f, 0) keeps timers due and would starve the
			// macrotask queue.
			rt.ScheduleMicrotask(func() {
				vmi.ResolvePromise(promise, vm.NewString(value))
			})
			rt.EndExternalOp()
		}
		giveUp := func() {
			atomicsMu.Lock()
			defer atomicsMu.Unlock()
			if !w.settled {
				removeWaiterLocked(key, w)
				w.settleLocked("timed-out")
			}
		}
		if !infinite {
			w.timer = time.AfterFunc(timeout, giveUp)
		}
		// The pending waiter keeps the event loop waiting; a host
		// cancellation (a test timeout) must still let it finish.
		go func() {
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-w.ch:
					return
				case <-ticker.C:
					if vmi.CheckCancelled() != nil {
						giveUp()
						return
					}
				}
			}
		}()
		waiterLists[key] = append(waiterLists[key], w)
		atomicsMu.Unlock()
		return makeResult(true, promiseVal), nil
	}

	w := &atomicsWaiter{ch: make(chan struct{})}
	waiterLists[key] = append(waiterLists[key], w)
	atomicsMu.Unlock()

	var timerC <-chan time.Time
	if !infinite {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		timerC = timer.C
	}
	// The ticker lets a host cancellation (a test timeout) end the wait.
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	giveUp := func() vm.Value {
		atomicsMu.Lock()
		defer atomicsMu.Unlock()
		if w.settled {
			return vm.NewString("ok")
		}
		removeWaiterLocked(key, w)
		w.settleLocked("timed-out")
		return vm.NewString("timed-out")
	}
	for {
		select {
		case <-w.ch:
			return vm.NewString("ok"), nil
		case <-timerC:
			return giveUp(), nil
		case <-ticker.C:
			if vmi.CheckCancelled() != nil {
				return giveUp(), nil
			}
		}
	}
}

// validateIntegerTypedArray is ValidateIntegerTypedArray (25.4.3.1).
func validateIntegerTypedArray(vmi *vm.VM, v vm.Value, waitable bool) (*vm.TypedArrayObject, error) {
	ta := v.AsTypedArray()
	if ta == nil {
		return nil, vmi.NewTypeError("Atomics operation requires an integer TypedArray")
	}
	if ta.IsOutOfBounds() {
		return nil, vmi.NewTypeError("Atomics operation on an out-of-bounds TypedArray")
	}
	kind := ta.GetElementType()
	if waitable {
		if kind != vm.TypedArrayInt32 && kind != vm.TypedArrayBigInt64 {
			return nil, vmi.NewTypeError("Atomics operation requires an Int32Array or BigInt64Array")
		}
		return ta, nil
	}
	switch kind {
	case vm.TypedArrayFloat16, vm.TypedArrayFloat32, vm.TypedArrayFloat64, vm.TypedArrayUint8Clamped:
		return nil, vmi.NewTypeError("Atomics operation requires an integer TypedArray")
	}
	return ta, nil
}

// validateAtomicAccess is ValidateAtomicAccess (25.4.3.2): the length is
// taken before the index is coerced, and the result is the byte index in
// the buffer.
func validateAtomicAccess(vmi *vm.VM, ta *vm.TypedArrayObject, index vm.Value) (int, error) {
	length := ta.GetLength()
	i, err := toIndexValue(vmi, index, "atomic access index")
	if err != nil {
		return 0, err
	}
	if i >= length {
		return 0, vmi.NewRangeError("Invalid atomic access index")
	}
	return i*ta.GetBytesPerElement() + ta.GetByteOffset(), nil
}

func validateAtomicAccessOnIntegerTA(vmi *vm.VM, taVal, index vm.Value, waitable bool) (*vm.TypedArrayObject, int, error) {
	ta, err := validateIntegerTypedArray(vmi, taVal, waitable)
	if err != nil {
		return nil, 0, err
	}
	byteIndex, err := validateAtomicAccess(vmi, ta, index)
	if err != nil {
		return nil, 0, err
	}
	return ta, byteIndex, nil
}

// revalidateAtomicAccess is RevalidateAtomicAccess (25.4.3.5): coercing the
// operands may have detached or shrunk the buffer.
func revalidateAtomicAccess(vmi *vm.VM, ta *vm.TypedArrayObject, byteIndex int) error {
	if ta.IsOutOfBounds() {
		return vmi.NewTypeError("Atomics operation on an out-of-bounds TypedArray")
	}
	if byteIndex+ta.GetBytesPerElement() > len(ta.GetBufferData().GetData()) {
		return vmi.NewRangeError("Invalid atomic access index")
	}
	return nil
}

// atomicReadModifyWrite is AtomicReadModifyWrite (25.4.3.17). Every op the
// spec uses here (add, sub, and, or, xor, exchange) is the same on the raw
// two's-complement bits whatever the element's signedness.
func atomicReadModifyWrite(vmi *vm.VM, args []vm.Value, op func(old, v uint64) uint64) (vm.Value, error) {
	ta, byteIndex, err := validateAtomicAccessOnIntegerTA(vmi, argOrUndefined(args, 0), argOrUndefined(args, 1), false)
	if err != nil {
		return vm.Undefined, err
	}
	kind := ta.GetElementType()
	v, err := vmi.TypedArrayToNumeric(kind, argOrUndefined(args, 2))
	if err != nil {
		return vm.Undefined, err
	}
	if err := revalidateAtomicAccess(vmi, ta, byteIndex); err != nil {
		return vm.Undefined, err
	}
	size := ta.GetBytesPerElement()
	bits := encodeBits(kind, size, v)
	atomicsMu.Lock()
	data := ta.GetBufferData().GetData()[byteIndex : byteIndex+size]
	old := vm.DecodeElement(kind, data)
	writeBits(data, size, op(readBits(data, size), bits))
	atomicsMu.Unlock()
	return old, nil
}

// encodeBits converts an already-coerced numeric value to the element's raw
// little-endian bits.
func encodeBits(kind vm.TypedArrayKind, size int, v vm.Value) uint64 {
	var buf [8]byte
	vm.EncodeElement(kind, buf[:size], v)
	return readBits(buf[:size], size)
}

func readBits(data []byte, size int) uint64 {
	switch size {
	case 1:
		return uint64(data[0])
	case 2:
		return uint64(binary.LittleEndian.Uint16(data))
	case 4:
		return uint64(binary.LittleEndian.Uint32(data))
	default:
		return binary.LittleEndian.Uint64(data)
	}
}

func writeBits(data []byte, size int, bits uint64) {
	switch size {
	case 1:
		data[0] = byte(bits)
	case 2:
		binary.LittleEndian.PutUint16(data, uint16(bits))
	case 4:
		binary.LittleEndian.PutUint32(data, uint32(bits))
	default:
		binary.LittleEndian.PutUint64(data, bits)
	}
}
