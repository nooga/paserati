package vm

import (
	"errors"
	"math"
	"math/big"
	"strconv"
)

// ErrPendingException is returned by VM helpers callable from both native
// builtins and the interpreter loop when a user-visible exception has already
// been thrown (by a valueOf/toString/@@toPrimitive call they made) and is
// now propagating. Callers must not wrap or rethrow it.
var ErrPendingException = errors.New("exception pending")

// IsBigInt reports whether elements of this kind are BigInts
// (BigInt64Array / BigUint64Array), i.e. its [[ContentType]] is bigint.
func (kind TypedArrayKind) IsBigInt() bool {
	return kind == TypedArrayBigInt64 || kind == TypedArrayBigUint64
}

// TypedArrayToNumeric converts v the way TypedArraySetElement (10.4.5.16)
// step 1-2 does before any write: ToBigInt for a bigint content type,
// ToNumber otherwise. Both run ToPrimitive(v, number) first, so a user
// valueOf/toString/@@toPrimitive is observable and may throw; that case
// returns ErrPendingException. Other failures (Symbol, BigInt<->Number mix,
// unparsable string for BigInt) are returned as fresh TypeError/SyntaxError
// exception errors that have not been thrown yet.
func (vm *VM) TypedArrayToNumeric(kind TypedArrayKind, v Value) (Value, error) {
	if v.IsObject() || v.IsCallable() {
		vm.helperCallDepth++
		v = vm.toPrimitive(v, "number")
		vm.helperCallDepth--
		if vm.unwinding || vm.handlerFound {
			return Undefined, ErrPendingException
		}
	}
	if kind.IsBigInt() {
		switch v.Type() {
		case TypeBigInt:
			return v, nil
		case TypeBoolean:
			if v.AsBoolean() {
				return NewBigInt(big.NewInt(1)), nil
			}
			return NewBigInt(big.NewInt(0)), nil
		case TypeString:
			n, ok := StringToBigInt(v.ToString())
			if !ok {
				return Undefined, vm.NewSyntaxError("Cannot convert " + v.ToString() + " to a BigInt")
			}
			return NewBigInt(n), nil
		case TypeUndefined:
			return Undefined, vm.NewTypeError("Cannot convert undefined to a BigInt")
		case TypeNull:
			return Undefined, vm.NewTypeError("Cannot convert null to a BigInt")
		case TypeSymbol:
			return Undefined, vm.NewTypeError("Cannot convert a Symbol value to a BigInt")
		default:
			return Undefined, vm.NewTypeError("Cannot convert " + v.ToString() + " to a BigInt")
		}
	}
	switch v.Type() {
	case TypeSymbol:
		return Undefined, vm.NewTypeError("Cannot convert a Symbol value to a number")
	case TypeBigInt:
		return Undefined, vm.NewTypeError("Cannot convert a BigInt value to a number")
	}
	return Number(v.ToFloat()), nil
}

// IsValidIntegerIndex is the spec's IsValidIntegerIndex (10.4.5.14): false
// for a detached/out-of-bounds view, a non-integral index, -0, or an index
// outside [0, length).
func (ta *TypedArrayObject) IsValidIntegerIndex(index float64) bool {
	if ta.buffer.IsDetached() {
		return false
	}
	if index != math.Trunc(index) || math.IsInf(index, 0) {
		return false
	}
	if index == 0 && math.Signbit(index) {
		return false
	}
	return index >= 0 && index < float64(ta.GetLength())
}

// TypedArraySetElement is the spec's TypedArraySetElement (10.4.5.16):
// convert value first (observable, may throw), then write it only if index
// is still a valid integer index - the conversion may have detached or
// shrunk the buffer, in which case the write is silently dropped.
func (vm *VM) TypedArraySetElement(ta *TypedArrayObject, index float64, value Value) error {
	num, err := vm.TypedArrayToNumeric(ta.elementType, value)
	if err != nil {
		return err
	}
	if ta.IsValidIntegerIndex(index) {
		ta.SetElement(int(index), num)
	}
	return nil
}

// CanonicalNumericIndexString is the spec's CanonicalNumericIndexString
// (7.1.21): "-0" maps to -0, any string s with ToString(ToNumber(s)) === s
// maps to that number, and every other string is not a numeric index
// (ok=false).
func CanonicalNumericIndexString(s string) (float64, bool) {
	if s == "-0" {
		return math.Copysign(0, -1), true
	}
	if s == "" {
		return 0, false
	}
	switch s {
	case "Infinity":
		return math.Inf(1), true
	case "-Infinity":
		return math.Inf(-1), true
	case "NaN":
		return math.NaN(), true
	}
	// Fast path: plain decimal integers.
	if n, err := strconv.Atoi(s); err == nil {
		if strconv.Itoa(n) == s {
			return float64(n), true
		}
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	if NumberValue(f).ToString() != s {
		return 0, false
	}
	return f, true
}

// typedArraySetForInterpreter runs TypedArraySetElement on behalf of an
// interpreter opcode. It returns true on normal completion. On an abrupt
// completion the exception has been thrown (or was already propagating) and
// any handlerFound flag cleared, so the caller should return
// InterpretRuntimeError if vm.unwinding is set and otherwise reload its frame.
func (vm *VM) typedArraySetForInterpreter(ta *TypedArrayObject, index float64, value Value) bool {
	err := vm.TypedArraySetElement(ta, index, value)
	return vm.finishInterpreterHelperError(err)
}

// finishInterpreterHelperError converts an error from a VM helper that may
// run user code into interpreter exception state; see
// typedArraySetForInterpreter for the contract.
func (vm *VM) finishInterpreterHelperError(err error) bool {
	if err == nil {
		return true
	}
	if err == ErrPendingException {
		if vm.handlerFound {
			vm.handlerFound = false
		}
		return false
	}
	if exc, ok := err.(ExceptionError); ok {
		vm.throwException(exc.GetExceptionValue())
		return false
	}
	vm.ThrowTypeError(err.Error())
	return false
}

// IsPristineArrayIteration reports whether iterating v with the default
// iterator is observably the same as reading its elements 0..length-1
// directly (a plain array whose Symbol.iterator is still the canonical
// Array.prototype.values, with no accessors or holes that would read
// through to the prototype chain).
func (vm *VM) IsPristineArrayIteration(v Value) bool {
	return vm.isFastDestructureArray(v)
}
