package builtins

import (
	"math"
	"time"

	"github.com/nooga/paserati/pkg/vm"
)

// The time-value arithmetic of ECMA-262 21.4.1: MakeTime, MakeDay,
// MakeDate, MakeFullYear and the local-time conversions, over float64 time
// values exactly as the spec writes them. Go's time.Date cannot stand in for
// these: it takes ints (so fractional or huge arguments go wrong) and its
// years are bounded differently from the spec's ±100,000,000 days.

const msPerDay = 86400000.0

func isFiniteF(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// toIntegerF is ToIntegerOrInfinity over an already-numeric value.
func toIntegerF(f float64) float64 {
	if math.IsNaN(f) {
		return 0
	}
	return math.Trunc(f)
}

// dateMakeTime is MakeTime (21.4.1.27).
func dateMakeTime(hour, min, sec, ms float64) float64 {
	if !isFiniteF(hour) || !isFiniteF(min) || !isFiniteF(sec) || !isFiniteF(ms) {
		return math.NaN()
	}
	// float64() conversions keep Go from fusing a multiply-add: the spec
	// fixes IEEE 754 rounding after every * and +.
	return float64(float64(float64(toIntegerF(hour)*3600000)+float64(toIntegerF(min)*60000))+float64(toIntegerF(sec)*1000)) + toIntegerF(ms)
}

// daysFromCivil returns the number of days from 1970-01-01 to y-m-d in the
// proleptic Gregorian calendar (m is 1-12).
func daysFromCivil(y, m, d int64) int64 {
	if m <= 2 {
		y--
	}
	era := y / 400
	if y < 0 && y%400 != 0 {
		era = (y - 399) / 400
	}
	yoe := y - era*400
	mp := (m + 9) % 12
	doy := (153*mp+2)/5 + d - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return era*146097 + doe - 719468
}

// dateMakeDay is MakeDay (21.4.1.28).
func dateMakeDay(year, month, date float64) float64 {
	if !isFiniteF(year) || !isFiniteF(month) || !isFiniteF(date) {
		return math.NaN()
	}
	y, m, dt := toIntegerF(year), toIntegerF(month), toIntegerF(date)
	ym := y + math.Floor(m/12)
	if math.Abs(ym) > 400000 { // far outside the representable range
		return math.NaN()
	}
	mn := math.Mod(m, 12)
	if mn < 0 {
		mn += 12
	}
	days := daysFromCivil(int64(ym), int64(mn)+1, 1)
	return float64(days) + dt - 1
}

// dateMakeDate is MakeDate (21.4.1.29).
func dateMakeDate(day, t float64) float64 {
	if !isFiniteF(day) || !isFiniteF(t) {
		return math.NaN()
	}
	tv := float64(day*msPerDay) + t
	if !isFiniteF(tv) {
		return math.NaN()
	}
	return tv
}

// dateMakeFullYear is MakeFullYear (21.4.1.30).
func dateMakeFullYear(year float64) float64 {
	if math.IsNaN(year) {
		return math.NaN()
	}
	t := toIntegerF(year)
	if t >= 0 && t <= 99 {
		return 1900 + t
	}
	return t
}

// localOffsetMs is the local time zone offset, in ms, in effect at the UTC
// time value t.
func localOffsetMs(t float64) float64 {
	if !isFiniteF(t) {
		return 0
	}
	sec := math.Floor(t / 1000)
	_, off := time.Unix(int64(sec), 0).In(time.Local).Zone()
	return float64(off) * 1000
}

// dateUTC is UTC(t) (21.4.1.26): local time value to UTC.
func dateUTC(t float64) float64 {
	if !isFiniteF(t) {
		return math.NaN()
	}
	return t - localOffsetMs(t-localOffsetMs(t))
}

// dateArgsToTimeValue coerces the (year, month[, date[, hours[, minutes[,
// seconds[, ms]]]]]) arguments of the Date constructor and Date.UTC in
// order, each with ToNumber, and returns MakeDate(MakeDay, MakeTime) of
// them - a local time value for the constructor, a UTC one for Date.UTC.
func dateArgsToTimeValue(vmi *vm.VM, args []vm.Value) (float64, error) {
	nums := [7]float64{math.NaN(), 0, 1, 0, 0, 0, 0}
	for i := 0; i < len(args) && i < 7; i++ {
		f, err := toNumberWithVM(vmi, args[i])
		if err != nil {
			return 0, err
		}
		nums[i] = f
	}
	yr := dateMakeFullYear(nums[0])
	return dateMakeDate(dateMakeDay(yr, nums[1], nums[2]), dateMakeTime(nums[3], nums[4], nums[5], nums[6])), nil
}

// ordinaryToPrimitive is OrdinaryToPrimitive (7.1.1.1): try toString then
// valueOf for hint "string", the reverse for "number"; the first callable
// one returning a primitive wins, an exception from either propagates.
func ordinaryToPrimitive(vmi *vm.VM, o vm.Value, hint string) (vm.Value, error) {
	names := [2]string{"valueOf", "toString"}
	if hint == "string" {
		names = [2]string{"toString", "valueOf"}
	}
	for _, name := range names {
		method, err := vmi.GetProperty(o, name)
		if err != nil {
			return vm.Undefined, err
		}
		if method.IsCallable() {
			result, err := vmi.Call(method, o, nil)
			if err != nil {
				return vm.Undefined, err
			}
			if !isObjectValue(result) {
				return result, nil
			}
		}
	}
	return vm.Undefined, vmi.NewTypeError("Cannot convert object to primitive value")
}
