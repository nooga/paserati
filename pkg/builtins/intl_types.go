package builtins

import (
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// The options and results of Intl, shared with the toLocaleString family.
// Each call returns new types: a checker may complete the ones it is given.

func oneOf(values ...any) types.Type {
	members := make([]types.Type, len(values))
	for i, v := range values {
		switch v := v.(type) {
		case string:
			members[i] = &types.LiteralType{Value: vm.String(v)}
		case int:
			members[i] = &types.LiteralType{Value: vm.Number(float64(v))}
		case types.Type:
			members[i] = v
		}
	}
	return types.NewUnionType(members...)
}

type optionalProp struct {
	name string
	typ  types.Type
}

func optionsType(props ...optionalProp) *types.ObjectType {
	t := types.NewObjectType()
	for _, p := range props {
		t.WithOptionalProperty(p.name, p.typ)
	}
	return t
}

// localesType is Intl.LocalesArgument without Locale, which we do not have.
func localesType() types.Type {
	return types.NewUnionType(types.String, types.NewReadonlyType(&types.ArrayType{ElementType: types.String}))
}

// localeOverloads are the two signatures TypeScript's lib gives what takes
// locales and options after params: one for a string or an array, one for
// any LocalesArgument.
func localeOverloads(params []types.Type, options, result types.Type) []*types.Signature {
	optional := append(make([]bool, len(params)), true, true)
	var sigs []*types.Signature
	for _, locales := range []types.Type{
		types.NewUnionType(types.String, &types.ArrayType{ElementType: types.String}),
		localesType(),
	} {
		sigs = append(sigs, &types.Signature{
			ParameterTypes: append(append([]types.Type{}, params...), locales, options),
			ReturnType:     result,
			OptionalParams: optional,
		})
	}
	return sigs
}

// localeMethod is a method with localeOverloads.
func localeMethod(params []types.Type, options, result types.Type) *types.ObjectType {
	t := types.NewObjectType()
	for _, sig := range localeOverloads(params, options, result) {
		t.WithCallSignature(sig)
	}
	return t
}

func localeMatcher() optionalProp {
	return optionalProp{"localeMatcher", oneOf("lookup", "best fit")}
}

func digitOptions() []optionalProp {
	return []optionalProp{
		{"minimumIntegerDigits", types.Number},
		{"minimumFractionDigits", types.Number},
		{"maximumFractionDigits", types.Number},
		{"minimumSignificantDigits", types.Number},
		{"maximumSignificantDigits", types.Number},
	}
}

func roundingMode() types.Type {
	return oneOf("ceil", "floor", "expand", "trunc", "halfCeil", "halfFloor", "halfExpand", "halfTrunc", "halfEven")
}

func roundingIncrement() types.Type {
	return oneOf(1, 2, 5, 10, 20, 25, 50, 100, 200, 250, 500, 1000, 2000, 2500, 5000)
}

// numberFormatOptions is Intl.NumberFormatOptions.
func numberFormatOptions() *types.ObjectType {
	return optionsType(append([]optionalProp{
		localeMatcher(),
		{"numberingSystem", types.String},
		{"style", oneOf("decimal", "percent", "currency", "unit")},
		{"currency", types.String},
		{"currencyDisplay", oneOf("code", "symbol", "name", "narrowSymbol")},
		{"currencySign", oneOf("standard", "accounting")},
		{"unit", types.String},
		{"unitDisplay", oneOf("short", "long", "narrow")},
		{"notation", oneOf("standard", "scientific", "engineering", "compact")},
		{"compactDisplay", oneOf("short", "long")},
		{"signDisplay", oneOf("auto", "never", "always", "exceptZero", "negative")},
		{"useGrouping", oneOf(types.Boolean, "min2", "auto", "always", "true", "false")},
		{"roundingPriority", oneOf("auto", "morePrecision", "lessPrecision")},
		{"roundingIncrement", roundingIncrement()},
		{"roundingMode", roundingMode()},
		{"trailingZeroDisplay", oneOf("auto", "stripIfInteger")},
	}, digitOptions()...)...)
}

func resolvedNumberFormatOptions() *types.ObjectType {
	return types.NewObjectType().
		WithProperty("locale", types.String).
		WithProperty("numberingSystem", types.String).
		WithProperty("style", oneOf("decimal", "percent", "currency", "unit")).
		WithOptionalProperty("currency", types.String).
		WithOptionalProperty("currencyDisplay", oneOf("code", "symbol", "name", "narrowSymbol")).
		WithOptionalProperty("currencySign", oneOf("standard", "accounting")).
		WithOptionalProperty("unit", types.String).
		WithOptionalProperty("unitDisplay", oneOf("short", "long", "narrow")).
		WithProperty("notation", oneOf("standard", "scientific", "engineering", "compact")).
		WithOptionalProperty("compactDisplay", oneOf("short", "long")).
		WithProperty("signDisplay", oneOf("auto", "never", "always", "exceptZero", "negative")).
		WithProperty("useGrouping", oneOf("min2", "auto", "always", &types.LiteralType{Value: vm.False})).
		WithProperty("minimumIntegerDigits", types.Number).
		WithOptionalProperty("minimumFractionDigits", types.Number).
		WithOptionalProperty("maximumFractionDigits", types.Number).
		WithOptionalProperty("minimumSignificantDigits", types.Number).
		WithOptionalProperty("maximumSignificantDigits", types.Number).
		WithProperty("roundingPriority", oneOf("auto", "morePrecision", "lessPrecision")).
		WithProperty("roundingIncrement", roundingIncrement()).
		WithProperty("roundingMode", roundingMode()).
		WithProperty("trailingZeroDisplay", oneOf("auto", "stripIfInteger"))
}

func dateNameStyle() types.Type { return oneOf("long", "short", "narrow") }
func dateDigits() types.Type    { return oneOf("numeric", "2-digit") }
func dateStyle() types.Type     { return oneOf("full", "long", "medium", "short") }
func hourCycle() types.Type     { return oneOf("h11", "h12", "h23", "h24") }

// dateTimeFormatOptions is Intl.DateTimeFormatOptions.
func dateTimeFormatOptions() *types.ObjectType {
	return optionsType(
		localeMatcher(),
		optionalProp{"calendar", types.String},
		optionalProp{"numberingSystem", types.String},
		optionalProp{"timeZone", types.String},
		optionalProp{"hour12", types.Boolean},
		optionalProp{"hourCycle", hourCycle()},
		optionalProp{"formatMatcher", oneOf("basic", "best fit")},
		optionalProp{"weekday", dateNameStyle()},
		optionalProp{"era", dateNameStyle()},
		optionalProp{"year", dateDigits()},
		optionalProp{"month", oneOf("numeric", "2-digit", "long", "short", "narrow")},
		optionalProp{"day", dateDigits()},
		optionalProp{"dayPeriod", dateNameStyle()},
		optionalProp{"hour", dateDigits()},
		optionalProp{"minute", dateDigits()},
		optionalProp{"second", dateDigits()},
		optionalProp{"fractionalSecondDigits", oneOf(1, 2, 3)},
		optionalProp{"timeZoneName", oneOf("short", "long", "shortOffset", "longOffset", "shortGeneric", "longGeneric")},
		optionalProp{"dateStyle", dateStyle()},
		optionalProp{"timeStyle", dateStyle()},
	)
}

func resolvedDateTimeFormatOptions() *types.ObjectType {
	t := types.NewObjectType().
		WithProperty("locale", types.String).
		WithProperty("calendar", types.String).
		WithProperty("numberingSystem", types.String).
		WithProperty("timeZone", types.String).
		WithOptionalProperty("hour12", types.Boolean).
		WithOptionalProperty("hourCycle", hourCycle()).
		WithOptionalProperty("formatMatcher", oneOf("basic", "best fit")).
		WithOptionalProperty("dayPeriod", dateNameStyle()).
		WithOptionalProperty("fractionalSecondDigits", oneOf(1, 2, 3)).
		WithOptionalProperty("dateStyle", dateStyle()).
		WithOptionalProperty("timeStyle", dateStyle())
	for _, name := range []string{"weekday", "era", "year", "month", "day", "hour", "minute", "second", "timeZoneName"} {
		t.WithOptionalProperty(name, types.String)
	}
	return t
}

// collatorOptions is Intl.CollatorOptions.
func collatorOptions() *types.ObjectType {
	return optionsType(
		localeMatcher(),
		optionalProp{"usage", oneOf("sort", "search")},
		optionalProp{"numeric", types.Boolean},
		optionalProp{"caseFirst", oneOf("upper", "lower", "false")},
		optionalProp{"sensitivity", oneOf("base", "accent", "case", "variant")},
		optionalProp{"collation", types.String},
		optionalProp{"ignorePunctuation", types.Boolean},
	)
}

func resolvedCollatorOptions() *types.ObjectType {
	return types.NewObjectType().
		WithProperty("locale", types.String).
		WithProperty("usage", types.String).
		WithProperty("sensitivity", types.String).
		WithProperty("ignorePunctuation", types.Boolean).
		WithProperty("collation", types.String).
		WithProperty("caseFirst", types.String).
		WithProperty("numeric", types.Boolean)
}

func pluralRulesOptions() *types.ObjectType {
	return optionsType(append([]optionalProp{localeMatcher(), {"type", oneOf("cardinal", "ordinal")}}, digitOptions()...)...)
}

// pluralRule is Intl.LDMLPluralRule.
func pluralRule() types.Type { return oneOf("zero", "one", "two", "few", "many", "other") }

func resolvedPluralRulesOptions() *types.ObjectType {
	return types.NewObjectType().
		WithProperty("locale", types.String).
		WithProperty("pluralCategories", &types.ArrayType{ElementType: pluralRule()}).
		WithProperty("type", oneOf("cardinal", "ordinal")).
		WithProperty("minimumIntegerDigits", types.Number).
		WithProperty("minimumFractionDigits", types.Number).
		WithProperty("maximumFractionDigits", types.Number).
		WithOptionalProperty("minimumSignificantDigits", types.Number).
		WithOptionalProperty("maximumSignificantDigits", types.Number)
}

func listFormatOptions() *types.ObjectType {
	return optionsType(
		localeMatcher(),
		optionalProp{"type", oneOf("conjunction", "disjunction", "unit")},
		optionalProp{"style", dateNameStyle()},
	)
}

func resolvedListFormatOptions() *types.ObjectType {
	return types.NewObjectType().
		WithProperty("locale", types.String).
		WithProperty("style", dateNameStyle()).
		WithProperty("type", oneOf("conjunction", "disjunction", "unit"))
}
