package builtins

import (
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// formatExponent removes leading zeros from exponent part to match JS behavior
// e.g., "1e+02" -> "1e+2", "1.5e-09" -> "1.5e-9"
func formatExponent(s string) string {
	// Find 'e' or 'E'
	eIdx := strings.IndexByte(s, 'e')
	if eIdx < 0 {
		eIdx = strings.IndexByte(s, 'E')
	}
	if eIdx < 0 || eIdx >= len(s)-1 {
		return s
	}

	// Get mantissa and exponent parts
	mantissa := s[:eIdx+1] // includes 'e' or 'E'
	expPart := s[eIdx+1:]

	// Handle sign
	sign := ""
	if len(expPart) > 0 && (expPart[0] == '+' || expPart[0] == '-') {
		sign = string(expPart[0])
		expPart = expPart[1:]
	}

	// Skip leading zeros but keep at least one digit
	i := 0
	for i < len(expPart)-1 && expPart[i] == '0' {
		i++
	}
	expPart = expPart[i:]

	return mantissa + sign + expPart
}

// formatToExponential formats a number in exponential notation with JavaScript-style rounding.
// JavaScript uses "round half away from zero" while Go uses "round half to even" (banker's rounding).
// For high precision (>= 15 digits), we use Go's default formatting to preserve precision.
func formatToExponential(num float64, fractionDigits int) string {
	if num == 0 {
		if fractionDigits == 0 {
			return "0e+0"
		}
		return "0." + strings.Repeat("0", fractionDigits) + "e+0"
	}

	// For high precision, use Go's format to preserve IEEE 754 precision correctly
	if fractionDigits >= 15 {
		result := strconv.FormatFloat(num, 'e', fractionDigits, 64)
		return formatExponent(result)
	}

	// Handle negative numbers
	negative := num < 0
	num = math.Abs(num)

	// Calculate the exponent
	exp := int(math.Floor(math.Log10(num)))

	// Scale the number to have one digit before the decimal point
	mantissa := num / math.Pow(10, float64(exp))

	// Apply JavaScript-style rounding (round half away from zero)
	// Scale up to the desired precision, round, then scale back
	scale := math.Pow(10, float64(fractionDigits))
	mantissa = math.Floor(mantissa*scale+0.5) / scale

	// Check if rounding caused mantissa to overflow (e.g., 9.9999... -> 10.0)
	if mantissa >= 10 {
		mantissa /= 10
		exp++
	}

	// Format the result
	var result string
	if fractionDigits == 0 {
		result = strconv.FormatFloat(mantissa, 'f', 0, 64)
	} else {
		result = strconv.FormatFloat(mantissa, 'f', fractionDigits, 64)
	}

	// Build exponential string
	expSign := "+"
	if exp < 0 {
		expSign = "-"
		exp = -exp
	}

	if negative {
		return "-" + result + "e" + expSign + strconv.Itoa(exp)
	}
	return result + "e" + expSign + strconv.Itoa(exp)
}

// formatToPrecision formats a number with the given precision, matching JS behavior
func formatToPrecision(num float64, precision int) string {
	if num == 0 {
		// Special case for zero
		if precision == 1 {
			return "0"
		}
		return "0." + strings.Repeat("0", precision-1)
	}

	// Get the exponent
	absNum := math.Abs(num)
	var exp int
	if absNum != 0 {
		exp = int(math.Floor(math.Log10(absNum)))
	}

	// Decide between fixed and exponential notation
	// ECMAScript spec: use exponential if exp < -6 or exp >= precision
	if exp < -6 || exp >= precision {
		// Exponential notation
		result := strconv.FormatFloat(num, 'e', precision-1, 64)
		return formatExponent(result)
	}

	// Fixed notation
	// Number of decimal places needed
	decimalPlaces := precision - exp - 1
	if decimalPlaces < 0 {
		decimalPlaces = 0
	}

	result := strconv.FormatFloat(num, 'f', decimalPlaces, 64)

	// Ensure we have exactly 'precision' significant digits
	// Count current significant digits
	sigDigits := 0
	foundNonZero := false
	hasDecimal := strings.Contains(result, ".")

	for _, c := range result {
		if c == '-' || c == '.' {
			continue
		}
		if c != '0' {
			foundNonZero = true
		}
		if foundNonZero {
			sigDigits++
		}
	}

	// Add trailing zeros if needed
	if sigDigits < precision {
		needed := precision - sigDigits
		if !hasDecimal {
			result += "."
		}
		result += strings.Repeat("0", needed)
	}

	return result
}

type NumberInitializer struct{}

func (n *NumberInitializer) Name() string {
	return "Number"
}

func (n *NumberInitializer) Priority() int {
	return 350 // After String (300)
}

func (n *NumberInitializer) InitTypes(ctx *TypeContext) error {
	// Create Number constructor type first (needed for constructor property)
	numberCtorType := types.NewSimpleFunction([]types.Type{types.Any}, types.Number).
		WithProperty("MAX_VALUE", types.Number).
		WithProperty("MIN_VALUE", types.Number).
		WithProperty("NaN", types.Number).
		WithProperty("NEGATIVE_INFINITY", types.Number).
		WithProperty("POSITIVE_INFINITY", types.Number).
		WithProperty("MAX_SAFE_INTEGER", types.Number).
		WithProperty("MIN_SAFE_INTEGER", types.Number).
		WithProperty("EPSILON", types.Number).
		WithProperty("isNaN", types.NewSimpleFunction([]types.Type{types.Unknown}, types.Boolean)).
		WithProperty("isFinite", types.NewSimpleFunction([]types.Type{types.Unknown}, types.Boolean)).
		WithProperty("isInteger", types.NewSimpleFunction([]types.Type{types.Unknown}, types.Boolean)).
		WithProperty("isSafeInteger", types.NewSimpleFunction([]types.Type{types.Unknown}, types.Boolean)).
		WithProperty("parseFloat", types.NewSimpleFunction([]types.Type{types.String}, types.Number)).
		WithProperty("parseInt", types.NewOptionalFunction([]types.Type{types.String, types.Number}, types.Number, []bool{false, true}))

	// Create Number.prototype type with all methods
	// Note: 'this' is implicit and not included in type signatures
	numberProtoType := types.NewObjectType().
		WithProperty("toString", types.NewOptionalFunction([]types.Type{types.Number}, types.String, []bool{true})).
		WithProperty("toLocaleString", localeMethod(nil, numberFormatOptions(), types.String)).
		WithProperty("valueOf", types.NewSimpleFunction([]types.Type{}, types.Number)).
		WithProperty("toFixed", types.NewOptionalFunction([]types.Type{types.Number}, types.String, []bool{true})).
		WithProperty("toExponential", types.NewOptionalFunction([]types.Type{types.Number}, types.String, []bool{true})).
		WithProperty("toPrecision", types.NewOptionalFunction([]types.Type{types.Number}, types.String, []bool{true})).
		WithProperty("constructor", types.Any) // Avoid circular reference, use Any for constructor property

	// Register number primitive prototype
	ctx.SetPrimitivePrototype("number", numberProtoType)
	// The Number interface (the wrapper object type) is the prototype's
	// shape; `number` is assignable to it, but not the other way round.
	numberProtoType.DisplayName = "Number"
	if err := ctx.DefineTypeAlias("Number", numberProtoType); err != nil {
		return err
	}

	// Add prototype property to constructor
	numberCtorType = numberCtorType.WithProperty("prototype", numberProtoType).
		WithConstructSignature(wrapperSignature(numberProtoType))

	// Define Number constructor in global environment
	return ctx.DefineGlobal("Number", numberCtorType)
}

func (n *NumberInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	// Get Object.prototype for inheritance
	objectProto := vmInstance.ObjectPrototype

	// Create Number.prototype as a Number object with [[PrimitiveValue]] = 0
	// Per ECMAScript spec, Number.prototype is a Number object whose [[NumberData]] is +0
	numberProto := vm.NewObject(objectProto).AsPlainObject()
	numberProto.SetInternal("[[PrimitiveValue]]", vm.NumberValue(0))

	// Add Number prototype methods
	numberProto.SetOwnNonEnumerable("toString", vm.NewNativeFunction(1, false, "toString", func(args []vm.Value) (vm.Value, error) {
		thisNum := vmInstance.GetThis()

		// Extract primitive value from Number wrapper object
		if thisNum.Type() == vm.TypeObject {
			obj := thisNum.AsPlainObject()
			if primVal, found := obj.GetInternal("[[PrimitiveValue]]"); found && primVal != vm.Undefined {
				thisNum = primVal
			}
		}

		// Check if this is a number
		if thisNum.Type() != vm.TypeFloatNumber && thisNum.Type() != vm.TypeIntegerNumber {
			// Try to convert or throw error
			if thisNum.Type() == vm.TypeBigInt {
				return vm.NewString(thisNum.ToString()), nil
			}
			// For non-numbers, throw a TypeError
			return vm.Undefined, vmInstance.NewTypeError("Number.prototype.toString requires that 'this' be a Number")
		}

		var radix int = 10
		if len(args) > 0 && args[0].Type() != vm.TypeUndefined {
			// ECMAScript: ToInteger must be called first, which can throw
			// Symbol and BigInt to Number throw TypeError, valueOf() can throw
			arg := args[0]
			if arg.Type() == vm.TypeSymbol {
				return vm.Undefined, vmInstance.NewTypeError("Cannot convert a Symbol value to a number")
			}
			if arg.Type() == vm.TypeBigInt {
				return vm.Undefined, vmInstance.NewTypeError("Cannot convert a BigInt value to a number")
			}
			// For objects, call ToNumber which invokes valueOf/toString
			vmInstance.EnterHelperCall()
			r := vmInstance.ToNumber(arg)
			vmInstance.ExitHelperCall()
			if vmInstance.IsUnwinding() || vmInstance.IsHandlerFound() {
				return vm.Undefined, nil
			}
			// ToInteger per spec (truncate to integer)
			if math.IsNaN(r) {
				r = 0
			}
			radix = int(r)
			if radix < 2 || radix > 36 {
				return vm.Undefined, vmInstance.NewRangeError("toString() radix must be between 2 and 36")
			}
		}

		numVal := thisNum.ToFloat()

		// Handle special cases - NaN and Infinity always return their string form regardless of radix
		if math.IsNaN(numVal) {
			return vm.NewString("NaN"), nil
		}
		if math.IsInf(numVal, 1) {
			return vm.NewString("Infinity"), nil
		}
		if math.IsInf(numVal, -1) {
			return vm.NewString("-Infinity"), nil
		}

		if radix == 10 {
			return vm.NewString(thisNum.ToString()), nil
		}

		// Handle different radix - only for finite numbers
		if thisNum.Type() == vm.TypeIntegerNumber {
			return vm.NewString(strconv.FormatInt(int64(thisNum.AsInteger()), radix)), nil
		}
		return vm.NewString(floatToRadixString(numVal, radix)), nil
	}))

	numberProto.SetOwnNonEnumerable("toLocaleString", vm.NewNativeFunction(0, false, "toLocaleString", func(args []vm.Value) (vm.Value, error) {
		// thisNumberValue, then Intl.NumberFormat(locales, options).format.
		x := vmInstance.GetThis()
		if x.IsObject() {
			if prim, ok := x.AsPlainObject().GetInternal("[[PrimitiveValue]]"); ok && (prim.Type() == vm.TypeFloatNumber || prim.Type() == vm.TypeIntegerNumber) {
				x = prim
			}
		}
		if x.Type() != vm.TypeFloatNumber && x.Type() != vm.TypeIntegerNumber {
			return vm.Undefined, vmInstance.NewTypeError("Number.prototype.toLocaleString requires that 'this' be a Number")
		}
		return intlFormatNumberWith(vmInstance, x, intlArg(args, 0), intlArg(args, 1))
	}))

	numberProto.SetOwnNonEnumerable("valueOf", vm.NewNativeFunction(0, false, "valueOf", func(args []vm.Value) (vm.Value, error) {
		thisNum := vmInstance.GetThis()

		// If this is a primitive number, return it
		if thisNum.Type() == vm.TypeFloatNumber || thisNum.Type() == vm.TypeIntegerNumber {
			return thisNum, nil
		}

		// If this is a Number wrapper object, extract [[PrimitiveValue]]
		// IMPORTANT: Must verify the [[PrimitiveValue]] is actually a Number type
		// (String objects also have [[PrimitiveValue]] but with string type)
		if thisNum.Type() == vm.TypeObject {
			if primitiveVal, exists := thisNum.AsPlainObject().GetInternal("[[PrimitiveValue]]"); exists {
				// Verify it's a Number primitive
				if primitiveVal.Type() == vm.TypeFloatNumber || primitiveVal.Type() == vm.TypeIntegerNumber {
					return primitiveVal, nil
				}
			}
		}

		// TypeError: Number.prototype.valueOf requires that 'this' be a Number
		return vm.Undefined, vmInstance.NewTypeError("Number.prototype.valueOf requires that 'this' be a Number")
	}))

	numberProto.SetOwnNonEnumerable("toFixed", vm.NewNativeFunction(1, false, "toFixed", func(args []vm.Value) (vm.Value, error) {
		thisNum := vmInstance.GetThis()

		// Extract primitive value from wrapper if needed
		if thisNum.Type() == vm.TypeObject {
			if primitiveVal, exists := thisNum.AsPlainObject().GetInternal("[[PrimitiveValue]]"); exists {
				thisNum = primitiveVal
			}
		}

		if thisNum.Type() != vm.TypeFloatNumber && thisNum.Type() != vm.TypeIntegerNumber {
			return vm.Undefined, vmInstance.NewTypeError("Number.prototype.toFixed requires that 'this' be a Number")
		}

		// ToInteger the fractionDigits (default 0)
		digits := 0
		if len(args) > 0 && args[0].Type() != vm.TypeUndefined {
			// ECMAScript: ToInteger must be called first, which can throw
			// Symbol and BigInt to Number throw TypeError, valueOf() can throw
			arg := args[0]
			if arg.Type() == vm.TypeSymbol {
				return vm.Undefined, vmInstance.NewTypeError("Cannot convert a Symbol value to a number")
			}
			if arg.Type() == vm.TypeBigInt {
				return vm.Undefined, vmInstance.NewTypeError("Cannot convert a BigInt value to a number")
			}
			// For objects, call ToNumber which invokes valueOf/toString
			vmInstance.EnterHelperCall()
			fd := vmInstance.ToNumber(arg)
			vmInstance.ExitHelperCall()
			if vmInstance.IsUnwinding() || vmInstance.IsHandlerFound() {
				return vm.Undefined, nil
			}
			// ToInteger per spec (truncate to integer)
			if math.IsNaN(fd) {
				fd = 0
			}
			digits = int(fd)
		}

		// RangeError if fractionDigits is out of range
		if digits < 0 || digits > 100 {
			return vm.Undefined, vmInstance.NewRangeError("toFixed() digits argument must be between 0 and 100")
		}

		numVal := thisNum.ToFloat()

		// Handle special cases
		if math.IsNaN(numVal) {
			return vm.NewString("NaN"), nil
		}
		if math.IsInf(numVal, 1) {
			return vm.NewString("Infinity"), nil
		}
		if math.IsInf(numVal, -1) {
			return vm.NewString("-Infinity"), nil
		}

		// For very large numbers (>= 10^21), return exponential notation via ToString
		if math.Abs(numVal) >= 1e21 {
			return vm.NewString(strconv.FormatFloat(numVal, 'g', -1, 64)), nil
		}

		return vm.NewString(strconv.FormatFloat(numVal, 'f', digits, 64)), nil
	}))

	numberProto.SetOwnNonEnumerable("toExponential", vm.NewNativeFunction(1, false, "toExponential", func(args []vm.Value) (vm.Value, error) {
		thisNum := vmInstance.GetThis()

		// Extract primitive value from wrapper if needed
		if thisNum.Type() == vm.TypeObject {
			if primitiveVal, exists := thisNum.AsPlainObject().GetInternal("[[PrimitiveValue]]"); exists {
				thisNum = primitiveVal
			}
		}

		if thisNum.Type() != vm.TypeFloatNumber && thisNum.Type() != vm.TypeIntegerNumber {
			return vm.Undefined, vmInstance.NewTypeError("Number.prototype.toExponential requires that 'this' be a Number")
		}

		numVal := thisNum.ToFloat()

		// ECMAScript spec order:
		// 1. thisNumberValue(this) - done above
		// 2. ToInteger(fractionDigits) - must happen BEFORE NaN/Infinity check
		// 3. If x is not finite, return ! Number::toString(x)

		// ECMAScript spec order:
		// Step 2: Let f be ? ToInteger(fractionDigits) - can throw
		// Step 4: If x is not finite, return ! Number::toString(x)
		// Step 5: If f < 0 or f > 100, throw a RangeError exception

		// Step 2: Check fractionDigits argument FIRST
		digits := 0
		fractionDigitsSpecified := false
		if len(args) > 0 && args[0].Type() != vm.TypeUndefined {
			fractionDigitsSpecified = true
			// ECMAScript: ToInteger must be called first, which can throw
			// Symbol and BigInt to Number throw TypeError, valueOf() can throw
			arg := args[0]
			if arg.Type() == vm.TypeSymbol {
				return vm.Undefined, vmInstance.NewTypeError("Cannot convert a Symbol value to a number")
			}
			if arg.Type() == vm.TypeBigInt {
				return vm.Undefined, vmInstance.NewTypeError("Cannot convert a BigInt value to a number")
			}
			// For objects, call ToNumber which invokes valueOf/toString
			vmInstance.EnterHelperCall()
			fd := vmInstance.ToNumber(arg)
			vmInstance.ExitHelperCall()
			if vmInstance.IsUnwinding() || vmInstance.IsHandlerFound() {
				return vm.Undefined, nil
			}
			// ToInteger per spec (truncate to integer)
			if math.IsNaN(fd) {
				fd = 0
			}
			digits = int(fd)
		}

		// Step 4: Handle NaN/Infinity AFTER ToInteger but BEFORE range check
		if math.IsNaN(numVal) {
			return vm.NewString("NaN"), nil
		}
		if math.IsInf(numVal, 1) {
			return vm.NewString("Infinity"), nil
		}
		if math.IsInf(numVal, -1) {
			return vm.NewString("-Infinity"), nil
		}

		// Step 5: Range check AFTER NaN/Infinity check (only if fractionDigits was specified)
		if fractionDigitsSpecified && (digits < 0 || digits > 100) {
			return vm.Undefined, vmInstance.NewRangeError("toExponential() digits argument must be between 0 and 100")
		}

		// Normalize -0 to 0 (per ECMAScript spec, toExponential(-0) returns "0e+0")
		if numVal == 0 {
			numVal = math.Abs(numVal) // This converts -0 to +0
		}

		var result string
		if !fractionDigitsSpecified {
			// Use minimum digits needed (Go's default precision)
			result = strconv.FormatFloat(numVal, 'e', -1, 64)
			// Remove leading zeros from exponent (e.g., "1e+02" -> "1e+2")
			result = formatExponent(result)
		} else {
			// Use custom formatting with JavaScript-style rounding (round half away from zero)
			result = formatToExponential(numVal, digits)
		}

		return vm.NewString(result), nil
	}))

	numberProto.SetOwnNonEnumerable("toPrecision", vm.NewNativeFunction(1, false, "toPrecision", func(args []vm.Value) (vm.Value, error) {
		thisNum := vmInstance.GetThis()

		// Extract primitive value from wrapper if needed
		if thisNum.Type() == vm.TypeObject {
			if primitiveVal, exists := thisNum.AsPlainObject().GetInternal("[[PrimitiveValue]]"); exists {
				thisNum = primitiveVal
			}
		}

		if thisNum.Type() != vm.TypeFloatNumber && thisNum.Type() != vm.TypeIntegerNumber {
			return vm.Undefined, vmInstance.NewTypeError("Number.prototype.toPrecision requires that 'this' be a Number")
		}

		numVal := thisNum.ToFloat()

		// If precision is undefined, return ToString(this)
		if len(args) == 0 || args[0].Type() == vm.TypeUndefined {
			// Handle special cases
			if math.IsNaN(numVal) {
				return vm.NewString("NaN"), nil
			}
			if math.IsInf(numVal, 1) {
				return vm.NewString("Infinity"), nil
			}
			if math.IsInf(numVal, -1) {
				return vm.NewString("-Infinity"), nil
			}
			return vm.NewString(thisNum.ToString()), nil
		}

		// ECMAScript: ToInteger must be called FIRST, which can throw
		// Symbol and BigInt to Number throw TypeError, valueOf() can throw
		arg := args[0]
		if arg.Type() == vm.TypeSymbol {
			return vm.Undefined, vmInstance.NewTypeError("Cannot convert a Symbol value to a number")
		}
		if arg.Type() == vm.TypeBigInt {
			return vm.Undefined, vmInstance.NewTypeError("Cannot convert a BigInt value to a number")
		}
		// For objects, call ToNumber which invokes valueOf/toString
		vmInstance.EnterHelperCall()
		p := vmInstance.ToNumber(arg)
		vmInstance.ExitHelperCall()
		if vmInstance.IsUnwinding() || vmInstance.IsHandlerFound() {
			return vm.Undefined, nil
		}
		// ToInteger per spec (truncate to integer)
		if math.IsNaN(p) {
			p = 0
		}
		precision := int(p)

		// Per ECMAScript spec: Check NaN/Infinity AFTER ToInteger, but BEFORE range error
		// See https://tc39.es/ecma262/#sec-number.prototype.toprecision steps 4-7
		if math.IsNaN(numVal) {
			return vm.NewString("NaN"), nil
		}
		if math.IsInf(numVal, 1) {
			return vm.NewString("Infinity"), nil
		}
		if math.IsInf(numVal, -1) {
			return vm.NewString("-Infinity"), nil
		}

		// Now check range (after NaN/Infinity checks)
		if precision < 1 || precision > 100 {
			return vm.Undefined, vmInstance.NewRangeError("toPrecision() argument must be between 1 and 100")
		}

		// Handle -0 as 0 (per ECMAScript spec)
		if numVal == 0 {
			numVal = math.Abs(numVal) // Normalize -0 to +0
		}

		// Use custom precision formatting to match JS behavior
		result := formatToPrecision(numVal, precision)

		return vm.NewString(result), nil
	}))

	// Set Number.prototype
	vmInstance.NumberPrototype = vm.NewValueFromPlainObject(numberProto)

	// Create Number constructor function
	numberConstructor := vm.NewConstructorWithProps(1, false, "Number", func(args []vm.Value) (vm.Value, error) {
		// Determine the primitive number value
		var primitiveValue float64
		if len(args) == 0 {
			primitiveValue = 0
		} else {
			arg := args[0]

			// Convert an object argument the way the spec does: ToNumber(obj)
			// is ToNumber(ToPrimitive(obj, number)). This used to reach into
			// [[PrimitiveValue]] for a wrapper and fall through to NaN for
			// everything else, which meant Number(obj) never converted an
			// ordinary object at all - Number([5]), Number(new Date(0)) and
			// Number({valueOf: () => 7}) were all NaN - while unary + on the
			// same values was correct, because that path goes through the VM's
			// own ToPrimitive. Reading the slot directly also skipped the
			// prototype's valueOf/toString entirely, so an override of either
			// was ignored and the spec's "throw TypeError when neither is
			// callable" never fired (#115's second half).
			if arg.IsObject() || arg.IsCallable() {
				vmInstance.EnterHelperCall()
				arg = vmInstance.ToPrimitive(arg, "number")
				vmInstance.ExitHelperCall()
				if vmInstance.IsUnwinding() || vmInstance.IsHandlerFound() {
					return vm.Undefined, nil
				}
			}

			switch arg.Type() {
			case vm.TypeFloatNumber, vm.TypeIntegerNumber:
				primitiveValue = arg.ToFloat()
			case vm.TypeString:
				str := arg.ToString()
				// Trim whitespace (ECMAScript whitespace)
				str = strings.TrimSpace(str)
				str = strings.Trim(str, "\u00A0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200A\u2028\u2029\u202F\u205F\u3000\uFEFF")

				if str == "" {
					primitiveValue = 0
				} else if str == "Infinity" || str == "+Infinity" {
					// ECMAScript only accepts exact case "Infinity"
					primitiveValue = math.Inf(1)
				} else if str == "-Infinity" {
					primitiveValue = math.Inf(-1)
				} else if strings.EqualFold(str, "infinity") || strings.EqualFold(str, "+infinity") || strings.EqualFold(str, "-infinity") ||
					strings.EqualFold(str, "inf") || strings.EqualFold(str, "+inf") || strings.EqualFold(str, "-inf") {
					// Reject case-insensitive infinity variants that aren't exactly "Infinity"/"+Infinity"/"-Infinity"
					primitiveValue = math.NaN()
				} else if len(str) > 2 && (str[0:2] == "0x" || str[0:2] == "0X") {
					// Parse hex string (0x or 0X prefix)
					if val, err := strconv.ParseInt(str[2:], 16, 64); err == nil {
						primitiveValue = float64(val)
					} else {
						primitiveValue = math.NaN()
					}
				} else if len(str) > 2 && (str[0:2] == "0b" || str[0:2] == "0B") {
					// Parse binary string (0b or 0B prefix)
					if val, err := strconv.ParseInt(str[2:], 2, 64); err == nil {
						primitiveValue = float64(val)
					} else {
						primitiveValue = math.NaN()
					}
				} else if len(str) > 2 && (str[0:2] == "0o" || str[0:2] == "0O") {
					// Parse octal string (0o or 0O prefix)
					if val, err := strconv.ParseInt(str[2:], 8, 64); err == nil {
						primitiveValue = float64(val)
					} else {
						primitiveValue = math.NaN()
					}
				} else if strings.Contains(str, "_") {
					// Numeric separators are not allowed in string parsing (only in literal syntax)
					primitiveValue = math.NaN()
				} else if val, err := strconv.ParseFloat(str, 64); err == nil {
					primitiveValue = val
				} else if math.IsInf(val, 0) {
					// Overflow to infinity should be returned, not treated as error
					primitiveValue = val
				} else {
					primitiveValue = math.NaN()
				}
			case vm.TypeBoolean:
				if arg.AsBoolean() {
					primitiveValue = 1
				} else {
					primitiveValue = 0
				}
			case vm.TypeBigInt:
				// BigInt to Number conversion
				primitiveValue = arg.ToFloat()
			case vm.TypeSymbol:
				return vm.Undefined, vmInstance.NewTypeError("Cannot convert a Symbol value to a number")
			case vm.TypeNull:
				primitiveValue = 0
			case vm.TypeUndefined:
				primitiveValue = math.NaN()
			default:
				primitiveValue = math.NaN()
			}
		}

		// If called with 'new', return a Number wrapper object
		if vmInstance.IsConstructorCall() {
			return withNewTargetPrototype(vmInstance, vmInstance.NewNumberObject(primitiveValue), "%NumberPrototype%")
		}
		// Otherwise, return primitive number (type coercion)
		return vm.NumberValue(primitiveValue), nil
	})

	// Add Number static properties (non-writable, non-enumerable, non-configurable per ECMAScript spec)
	writable := false
	enumerable := false
	configurable := false
	numberConstructor.AsNativeFunctionWithProps().Properties.DefineOwnProperty("MAX_VALUE", vm.NumberValue(math.MaxFloat64), &writable, &enumerable, &configurable)
	numberConstructor.AsNativeFunctionWithProps().Properties.DefineOwnProperty("MIN_VALUE", vm.NumberValue(math.SmallestNonzeroFloat64), &writable, &enumerable, &configurable)
	numberConstructor.AsNativeFunctionWithProps().Properties.DefineOwnProperty("NaN", vm.NaN, &writable, &enumerable, &configurable)
	numberConstructor.AsNativeFunctionWithProps().Properties.DefineOwnProperty("NEGATIVE_INFINITY", vm.NumberValue(math.Inf(-1)), &writable, &enumerable, &configurable)
	numberConstructor.AsNativeFunctionWithProps().Properties.DefineOwnProperty("POSITIVE_INFINITY", vm.NumberValue(math.Inf(1)), &writable, &enumerable, &configurable)
	numberConstructor.AsNativeFunctionWithProps().Properties.DefineOwnProperty("MAX_SAFE_INTEGER", vm.NumberValue(9007199254740991), &writable, &enumerable, &configurable)  // 2^53 - 1
	numberConstructor.AsNativeFunctionWithProps().Properties.DefineOwnProperty("MIN_SAFE_INTEGER", vm.NumberValue(-9007199254740991), &writable, &enumerable, &configurable) // -(2^53 - 1)
	numberConstructor.AsNativeFunctionWithProps().Properties.DefineOwnProperty("EPSILON", vm.NumberValue(math.Nextafter(1.0, 2.0)-1.0), &writable, &enumerable, &configurable)

	// Add Number static methods
	numberConstructor.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("isNaN", vm.NewNativeFunction(1, false, "isNaN", func(args []vm.Value) (vm.Value, error) {
		if len(args) == 0 {
			return vm.BooleanValue(false), nil
		}
		val := args[0]
		if val.Type() != vm.TypeFloatNumber && val.Type() != vm.TypeIntegerNumber {
			return vm.BooleanValue(false), nil // Only numbers can be NaN
		}
		return vm.BooleanValue(math.IsNaN(val.ToFloat())), nil
	}))

	numberConstructor.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("isFinite", vm.NewNativeFunction(1, false, "isFinite", func(args []vm.Value) (vm.Value, error) {
		if len(args) == 0 {
			return vm.BooleanValue(false), nil
		}
		val := args[0]
		if val.Type() != vm.TypeFloatNumber && val.Type() != vm.TypeIntegerNumber {
			return vm.BooleanValue(false), nil // Only numbers can be finite
		}
		f := val.ToFloat()
		return vm.BooleanValue(!math.IsInf(f, 0) && !math.IsNaN(f)), nil
	}))

	numberConstructor.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("isInteger", vm.NewNativeFunction(1, false, "isInteger", func(args []vm.Value) (vm.Value, error) {
		if len(args) == 0 {
			return vm.BooleanValue(false), nil
		}
		val := args[0]
		if val.Type() != vm.TypeFloatNumber && val.Type() != vm.TypeIntegerNumber {
			return vm.BooleanValue(false), nil
		}
		f := val.ToFloat()
		return vm.BooleanValue(!math.IsInf(f, 0) && !math.IsNaN(f) && math.Floor(f) == f), nil
	}))

	numberConstructor.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("isSafeInteger", vm.NewNativeFunction(1, false, "isSafeInteger", func(args []vm.Value) (vm.Value, error) {
		if len(args) == 0 {
			return vm.BooleanValue(false), nil
		}
		val := args[0]
		if val.Type() != vm.TypeFloatNumber && val.Type() != vm.TypeIntegerNumber {
			return vm.BooleanValue(false), nil
		}
		f := val.ToFloat()
		maxSafe := 9007199254740991.0 // 2^53 - 1
		return vm.BooleanValue(!math.IsInf(f, 0) && !math.IsNaN(f) && math.Floor(f) == f && f >= -maxSafe && f <= maxSafe), nil
	}))

	// Number.parseFloat and Number.parseInt are the same function objects as
	// the global parseFloat and parseInt (ES 21.1.2.12-13). The fallbacks
	// below only run when the globals initializer did not (unit-test contexts).
	if fn, ok := ctx.Intrinsic("parseFloat"); ok {
		numberConstructor.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("parseFloat", fn)
	} else {
		numberConstructor.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("parseFloat", vm.NewNativeFunction(1, false, "parseFloat", func(args []vm.Value) (vm.Value, error) {
			if len(args) == 0 {
				return vm.NaN, nil
			}
			str := args[0].ToString()
			if val, err := strconv.ParseFloat(str, 64); err == nil {
				return vm.NumberValue(val), nil
			}
			return vm.NaN, nil
		}))
	}

	if fn, ok := ctx.Intrinsic("parseInt"); ok {
		numberConstructor.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("parseInt", fn)
	} else {
		numberConstructor.AsNativeFunctionWithProps().Properties.SetOwnNonEnumerable("parseInt", vm.NewNativeFunction(2, false, "parseInt", func(args []vm.Value) (vm.Value, error) {
			if len(args) == 0 {
				return vm.NaN, nil
			}

			str := args[0].ToString()
			radix := 10
			// Per spec (18.2.5 parseInt, which Number.parseInt is required to be
			// the same function object as), radix goes through ToInt32 - which
			// spec-mandates +0 for NaN and either Infinity (see toInt32/toUint32
			// in math_init.go: NaN/±Infinity/±0 all map to 0). A radix of 0 is
			// then treated as "unspecified" and defaults to 10 below. The
			// previous code did an unconditional `int(args[1].ToFloat())`, which
			// for a non-finite radix (an omitted argument padded to `undefined`
			// by the compiler before paserati#310, or a real `Infinity`/NaN the
			// caller wrote) relies on Go's implementation-defined float64->int
			// conversion of a non-finite value - happens to yield 0 on this
			// platform (coincidentally falling into the `radix == 0` default
			// below), but is not portable and doesn't cover every non-finite
			// input (Infinity, -Infinity, 1e20 all reproduced the same bug
			// empirically, not just NaN). Route through the real ToInt32
			// instead.
			if len(args) > 1 {
				radix = int(toInt32(args[1].ToFloat()))
			}

			if radix == 0 {
				radix = 10 // Default radix
			}
			if radix < 2 || radix > 36 {
				return vm.NaN, nil
			}

			if val, err := strconv.ParseInt(str, radix, 64); err == nil {
				return vm.NumberValue(float64(val)), nil
			}
			return vm.NaN, nil
		}))
	}

	// Set Number.prototype with proper property descriptor (writable:false, enumerable:false, configurable:false)
	protoWritable := false
	protoEnumerable := false
	protoConfigurable := false
	numberConstructor.AsNativeFunctionWithProps().Properties.DefineOwnProperty("prototype", vmInstance.NumberPrototype, &protoWritable, &protoEnumerable, &protoConfigurable)

	// Set constructor property on prototype
	numberProto.SetOwnNonEnumerable("constructor", numberConstructor)

	// Define Number constructor in global scope
	return ctx.DefineGlobal("Number", numberConstructor)
}

// floatToRadixString formats a finite float64 in the given radix (2..36),
// including the fractional part. It follows V8's DoubleToRadixCString: the
// fraction is expanded until the remaining value is below half the distance
// to the next double, so the digits are the shortest that round-trip.
func floatToRadixString(value float64, radix int) string {
	const chars = "0123456789abcdefghijklmnopqrstuvwxyz"
	if value == 0 {
		return "0"
	}
	neg := value < 0
	if neg {
		value = -value
	}
	integer := math.Floor(value)
	fraction := value - integer
	delta := 0.5 * (math.Nextafter(value, math.Inf(1)) - value)
	if d0 := math.Nextafter(0, 1); delta < d0 {
		delta = d0
	}
	var frac []byte
	if fraction >= delta {
		for {
			fraction *= float64(radix)
			delta *= float64(radix)
			digit := int(fraction)
			frac = append(frac, chars[digit])
			fraction -= float64(digit)
			if fraction > 0.5 || (fraction == 0.5 && digit&1 == 1) {
				if fraction+delta > 1 {
					// Round up, propagating carries into the integer part.
					for {
						if len(frac) == 0 {
							integer++
							break
						}
						last := frac[len(frac)-1]
						frac = frac[:len(frac)-1]
						d := strings.IndexByte(chars, last) + 1
						if d < radix {
							frac = append(frac, chars[d])
							break
						}
					}
					break
				}
			}
			if fraction < delta {
				break
			}
		}
	}
	var intStr string
	if integer < 1<<63 {
		intStr = strconv.FormatUint(uint64(integer), radix)
	} else {
		// float64 integers above 2^63 are exact, so use big arithmetic.
		bi, _ := new(big.Float).SetFloat64(integer).Int(nil)
		intStr = bi.Text(radix)
	}
	out := intStr
	if len(frac) > 0 {
		out += "." + string(frac)
	}
	if neg {
		out = "-" + out
	}
	return out
}
