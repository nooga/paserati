package errors

// TypeScript diagnostic codes reported by the assignability / type relation
// checks (kept apart from tscodes.go so relation work does not collide with
// other diagnostic additions).
const (
	TS2353 = "TS2353" // Object literal may only specify known properties, and 'X' does not exist in type 'Y'
	TS2561 = "TS2561" // Object literal may only specify known properties, but 'X' does not exist in type 'Y'. Did you mean to write 'Z'?
	TS2403 = "TS2403" // Subsequent variable declarations must have the same type
	TS2415 = "TS2415" // Class 'X' incorrectly extends base class 'Y'
	TS2417 = "TS2417" // static side incorrectly extends base static side
	TS2416 = "TS2416" // Property 'X' in type 'A' is not assignable to the same property in base type 'B'
	TS2430 = "TS2430" // Interface 'X' incorrectly extends interface 'Y'
	TS2320 = "TS2320" // Interface 'X' cannot simultaneously extend types 'A' and 'B'
	TS2559 = "TS2559" // Type 'X' has no properties in common with type 'Y'
	TS2560 = "TS2560" // Value of type 'X' has no properties in common with type 'Y'. Did you mean to call it?
	TS2739 = "TS2739" // Type 'X' is missing the following properties from type 'Y': a, b
	TS2740 = "TS2740" // Type 'X' is missing the following properties from type 'Y': a, b, c, d, and N more
	TS2741 = "TS2741" // Property 'X' is missing in type 'A' but required in type 'B'
)
