package errors

// --- TypeScript diagnostic codes ---
//
// Diagnostics that correspond to a TypeScript compiler error carry that
// compiler's code and its exact wording, so `paserati-testtsc -strict-errors`
// can verify we report the *same* diagnostic TypeScript would, not merely that
// we reported something. Diagnostics with no TypeScript equivalent — and those
// not yet mapped — keep their PS code and are reported as unmapped.
const (
	TS1003  = "TS1003"  // Identifier expected
	TS1005  = "TS1005"  // '<token>' expected
	TS1015  = "TS1015"  // Parameter cannot have question mark and initializer
	TS1016  = "TS1016"  // A required parameter cannot follow an optional parameter
	TS1100  = "TS1100"  // Invalid use of 'X' in strict mode
	TS1210  = "TS1210"  // Code contained in a class is evaluated in JavaScript's strict mode which does not allow this use of 'X'
	TS1109  = "TS1109"  // Expression expected
	TS1128  = "TS1128"  // Declaration or statement expected
	TS1155  = "TS1155"  // 'const' declarations must be initialized
	TS1196  = "TS1196"  // Catch clause variable type annotation must be 'any' or 'unknown' if specified
	TS1042  = "TS1042"  // 'X' modifier cannot be used here
	TS1051  = "TS1051"  // A 'set' accessor cannot have an optional parameter
	TS1052  = "TS1052"  // A 'set' accessor parameter cannot have an initializer
	TS1061  = "TS1061"  // Enum member must have initializer
	TS1092  = "TS1092"  // Type parameters cannot appear on a constructor declaration
	TS1093  = "TS1093"  // Type annotation cannot appear on a constructor declaration
	TS1102  = "TS1102"  // 'delete' cannot be called on an identifier in strict mode
	TS1104  = "TS1104"  // A 'continue' statement can only be used within an enclosing iteration statement
	TS1105  = "TS1105"  // A 'break' statement can only be used within an enclosing iteration or switch statement
	TS1107  = "TS1107"  // Jump target cannot cross function boundary
	TS1108  = "TS1108"  // A 'return' statement can only be used within a function body
	TS1114  = "TS1114"  // Duplicate label 'X'
	TS1115  = "TS1115"  // A 'continue' statement can only jump to a label of an enclosing iteration statement
	TS1116  = "TS1116"  // A 'break' statement can only jump to a label of an enclosing statement
	TS1118  = "TS1118"  // An object literal cannot have multiple get/set accessors with the same name
	TS1119  = "TS1119"  // An object literal cannot have property and accessor with the same name
	TS2466  = "TS2466"  // 'super' cannot be referenced in a computed property name
	TS1117  = "TS1117"  // An object literal cannot have multiple properties with the same name
	TS1127  = "TS1127"  // Invalid character
	TS1184  = "TS1184"  // Modifiers cannot appear here
	TS1206  = "TS1206"  // Decorators are not valid here
	TS1212  = "TS1212"  // Identifier expected. 'X' is a reserved word in strict mode
	TS1213  = "TS1213"  // ... Class definitions are automatically in strict mode
	TS1214  = "TS1214"  // ... Modules are automatically in strict mode
	TS1263  = "TS1263"  // Declarations with initializers cannot also have definite assignment assertions
	TS1340  = "TS1340"  // Module 'X' does not refer to a type, but is used as a type here
	TS1346  = "TS1346"  // This parameter is not allowed with 'use strict' directive
	TS1347  = "TS1347"  // 'use strict' directive cannot be used with non-simple parameter list
	TS1360  = "TS1360"  // Type 'X' does not satisfy the expected type 'Y'
	TS1361  = "TS1361"  // 'X' cannot be used as a value because it was imported using 'import type'
	TS1362  = "TS1362"  // 'X' cannot be used as a value because it was exported using 'export type'
	TS1545  = "TS1545"  // 'using' declarations are not allowed in ambient contexts
	TS1546  = "TS1546"  // 'await using' declarations are not allowed in ambient contexts
	TS1492  = "TS1492"  // 'using'/'await using' declarations may not have binding patterns
	TS2300  = "TS2300"  // Duplicate identifier 'X'
	TS2304  = "TS2304"  // Cannot find name 'X'
	TS2307  = "TS2307"  // Cannot find module 'X' or its corresponding type declarations
	TS2312  = "TS2312"  // An interface can only extend an object type or intersection of object types with statically known members
	TS2314  = "TS2314"  // Generic type 'X' requires N type argument(s)
	TS2315  = "TS2315"  // Type 'X' is not generic
	TS2355  = "TS2355"  // A function whose declared type is neither 'undefined', 'void', nor 'any' must return a value
	TS2366  = "TS2366"  // Function lacks ending return statement and return type does not include 'undefined'
	TS2420  = "TS2420"  // Class 'X' incorrectly implements interface 'Y'
	TS2720  = "TS2720"  // Class 'X' incorrectly implements class 'Y'
	TS2422  = "TS2422"  // A class can only implement an object type
	TS2463  = "TS2463"  // A binding pattern parameter cannot be optional in an implementation signature
	TS2872  = "TS2872"  // This kind of expression is always truthy
	TS2873  = "TS2873"  // This kind of expression is always falsy
	TS2725  = "TS2725"  // Class name cannot be 'Object' when targeting ES5 and above with module X
	TS2465  = "TS2465"  // 'this' cannot be referenced in a computed property name
	TS2331  = "TS2331"  // 'this' cannot be referenced in a module or namespace body
	TS2332  = "TS2332"  // 'this' cannot be referenced in current location
	TS2410  = "TS2410"  // The 'with' statement is not supported
	TS2407  = "TS2407"  // The right-hand side of a 'for...in' statement must be of type 'any', an object type or a type parameter
	TS2313  = "TS2313"  // Type parameter 'T' has a circular constraint
	TS2323  = "TS2323"  // Cannot redeclare exported variable 'x'
	TS2467  = "TS2467"  // A computed property name cannot reference a type parameter from its containing type
	TS2803  = "TS2803"  // Cannot assign to private method '#x'. Private methods are not writable.
	TS2806  = "TS2806"  // Private accessor was defined without a getter.
	TS2855  = "TS2855"  // Class field 'x' defined by the parent class is not accessible in the child class via super
	TS2495  = "TS2495"  // Type 'X' is not an array type or a string type
	TS2684  = "TS2684"  // The 'this' context of type 'X' is not assignable to method's 'this' of type 'Y'
	TS2802  = "TS2802"  // Type 'X' can only be iterated through when using the '--downlevelIteration' flag or with a '--target' of 'es2015' or higher
	TS2548  = "TS2548"  // Type 'X' is not an array type or does not have a '[Symbol.iterator]()' method that returns an iterator
	TS2549  = "TS2549"  // Type 'X' is not an array type or a string type or does not have a '[Symbol.iterator]()' method that returns an iterator
	TS2423  = "TS2423"  // Class 'X' defines instance member function 'Y', but extended class 'Z' defines it as instance member accessor
	TS2425  = "TS2425"  // Class 'X' defines instance member property 'Y', but extended class 'Z' defines it as instance member function
	TS2426  = "TS2426"  // Class 'X' defines instance member accessor 'Y', but extended class 'Z' defines it as instance member function
	TS2610  = "TS2610"  // 'X' is defined as an accessor in class 'Y', but is overridden here in 'Z' as an instance property
	TS2611  = "TS2611"  // 'X' is defined as a property in class 'Y', but is overridden here in 'Z' as an accessor
	TS2678  = "TS2678"  // Type 'X' is not comparable to type 'Y'
	TS2551  = "TS2551"  // Property 'X' does not exist on type 'Y'. Did you mean 'Z'?
	TS7006  = "TS7006"  // Parameter 'x' implicitly has an 'any' type
	TS7019  = "TS7019"  // Rest parameter 'x' implicitly has an 'any[]' type
	TS2322  = "TS2322"  // Type 'X' is not assignable to type 'Y'
	TS2335  = "TS2335"  // 'super' can only be referenced in a derived class
	TS2337  = "TS2337"  // Super calls are not permitted outside constructors or in nested functions inside constructors
	TS2339  = "TS2339"  // Property 'X' does not exist on type 'Y'
	TS2341  = "TS2341"  // Property 'X' is private and only accessible within class 'C'
	TS2344  = "TS2344"  // Type 'X' does not satisfy the constraint 'Y'
	TS2345  = "TS2345"  // Argument of type 'X' is not assignable to parameter of type 'Y'
	TS2347  = "TS2347"  // Untyped function calls may not accept type arguments
	TS2348  = "TS2348"  // Value of type 'X' is not callable. Did you mean to include 'new'?
	TS2349  = "TS2349"  // This expression is not callable
	TS6133  = "TS6133"  // 'X' is declared but its value is never read
	TS6138  = "TS6138"  // Property 'X' is declared but its value is never read
	TS6192  = "TS6192"  // All imports in import declaration are unused
	TS6196  = "TS6196"  // 'X' is declared but never used
	TS6198  = "TS6198"  // All destructured elements are unused
	TS6199  = "TS6199"  // All variables are unused
	TS6205  = "TS6205"  // All type parameters are unused
	TS6234  = "TS6234"  // This expression is not callable because it is a 'get' accessor
	TS2351  = "TS2351"  // This expression is not constructable
	TS2352  = "TS2352"  // Conversion of type 'X' to type 'Y' may be a mistake
	TS2358  = "TS2358"  // The left-hand side of an 'instanceof' expression must be of type 'any', an object type or a type parameter
	TS2359  = "TS2359"  // The right-hand side of an 'instanceof' expression must be either of type 'any', a class, function, or other type assignable to the 'Function' interface type, or an object type with a 'Symbol.hasInstance' method
	TS2362  = "TS2362"  // The left-hand side of an arithmetic operation must be of type 'any', 'number', 'bigint' or an enum type
	TS2363  = "TS2363"  // The right-hand side of an arithmetic operation must be of type 'any', 'number', 'bigint' or an enum type
	TS2365  = "TS2365"  // Operator 'X' cannot be applied to types 'A' and 'B'
	TS2367  = "TS2367"  // This comparison appears to be unintentional
	TS2369  = "TS2369"  // A parameter property is only allowed in a constructor implementation
	TS2370  = "TS2370"  // A rest parameter must be of an array type
	TS2371  = "TS2371"  // A parameter initializer is only allowed in a function or constructor implementation
	TS2372  = "TS2372"  // Parameter 'X' cannot reference itself
	TS2373  = "TS2373"  // Parameter 'X' cannot reference identifier 'Y' declared after it
	TS2374  = "TS2374"  // Duplicate index signature for type 'X'
	TS2378  = "TS2378"  // A 'get' accessor must return a value
	TS2390  = "TS2390"  // Constructor implementation is missing
	TS2391  = "TS2391"  // Function implementation is missing or not immediately following the declaration
	TS2393  = "TS2393"  // Duplicate function implementation
	TS2394  = "TS2394"  // This overload signature is not compatible with its implementation signature
	TS2411  = "TS2411"  // Property 'X' of type 'T' is not assignable to 'string' index type 'U'
	TS2427  = "TS2427"  // Interface name cannot be 'X'
	TS2428  = "TS2428"  // All declarations of 'X' must have identical type parameters
	TS2445  = "TS2445"  // Property 'X' is protected and only accessible within class 'C' and its subclasses
	TS2446  = "TS2446"  // Property 'X' is protected and only accessible through an instance of class 'C'
	TS2447  = "TS2447"  // The X operator is not allowed for boolean types
	TS2454  = "TS2454"  // Variable 'X' is used before being assigned
	TS2461  = "TS2461"  // Type 'X' is not an array type
	TS2464  = "TS2464"  // A computed property name must be of type 'string', 'number', 'symbol', or 'any'
	TS2469  = "TS2469"  // The 'X' operator cannot be applied to type 'symbol'
	TS2488  = "TS2488"  // Type 'X' must have a '[Symbol.iterator]()' method that returns an iterator
	TS2493  = "TS2493"  // Tuple type 'T' of length 'N' has no element at index 'M'
	TS2507  = "TS2507"  // Type 'X' is not a constructor function type
	TS2511  = "TS2511"  // Cannot create an instance of an abstract class
	TS2514  = "TS2514"  // A tuple type cannot be indexed with a negative value
	TS2515  = "TS2515"  // Non-abstract class 'C' does not implement inherited abstract member X from class 'B'
	TS2531  = "TS2531"  // Object is possibly 'null'
	TS2532  = "TS2532"  // Object is possibly 'undefined'
	TS2533  = "TS2533"  // Object is possibly 'null' or 'undefined'
	TS2538  = "TS2538"  // Type 'X' cannot be used as an index type
	TS2540  = "TS2540"  // Cannot assign to 'X' because it is a read-only property
	TS2542  = "TS2542"  // Index signature in type 'X' only permits reading
	TS2552  = "TS2552"  // Cannot find name 'X'. Did you mean 'Y'?
	TS2554  = "TS2554"  // Expected N arguments, but got M
	TS2794  = "TS2794"  // Expected N arguments, but got M. Did you forget to include 'void' in your type argument to 'Promise'?
	TS2555  = "TS2555"  // Expected at least N arguments, but got M
	TS2556  = "TS2556"  // A spread argument must either have a tuple type or be passed to a rest parameter
	TS2558  = "TS2558"  // Expected N type arguments, but got M
	TS2564  = "TS2564"  // Property 'X' has no initializer and is not definitely assigned in the constructor
	TS2571  = "TS2571"  // Object is of type 'unknown'
	TS2575  = "TS2575"  // No overload expects N arguments, but overloads do exist that expect either A or B arguments
	TS2588  = "TS2588"  // Cannot assign to 'X' because it is a constant
	TS2590  = "TS2590"  // Expression produces a union type that is too complex to represent.
	TS2356  = "TS2356"  // An arithmetic operand must be of type 'any', 'number', 'bigint' or an enum type
	TS2357  = "TS2357"  // The operand of an increment or decrement operator must be a variable or a property access
	TS2364  = "TS2364"  // The left-hand side of an assignment expression must be a variable or a property access
	TS2539  = "TS2539"  // Cannot assign to 'X' because it is not a variable
	TS2628  = "TS2628"  // Cannot assign to 'X' because it is an enum
	TS2629  = "TS2629"  // Cannot assign to 'X' because it is a class
	TS2631  = "TS2631"  // Cannot assign to 'X' because it is a namespace
	TS2729  = "TS2729"  // Property 'X' is used before its initialization
	TS4127  = "TS4127"  // This member cannot have an 'override' modifier because its name is dynamic.
	TS2389  = "TS2389"  // Function implementation name must be 'X'.
	TS2574  = "TS2574"  // A rest element type must be an array type.
	TS18016 = "TS18016" // Private identifiers are not allowed outside class bodies.
	TS1344  = "TS1344"  // 'A label is not allowed here.
	TS2496  = "TS2496"  // The 'arguments' object cannot be referenced in an arrow function in ES5
	TS2522  = "TS2522"  // The 'arguments' object cannot be referenced in an async function or method in ES5
	TS2777  = "TS2777"  // The operand of an increment or decrement operator may not be an optional property access
	TS2779  = "TS2779"  // The left-hand side of an assignment expression may not be an optional property access
	TS2630  = "TS2630"  // Cannot assign to 'X' because it is a function
	TS2654  = "TS2654"  // Non-abstract class 'C' is missing implementations for the following members of 'B': ...
	TS2655  = "TS2655"  // Non-abstract class 'C' is missing implementations ... and N more
	TS2689  = "TS2689"  // Cannot extend an interface 'X'. Did you mean 'implements'?
	TS2693  = "TS2693"  // 'X' only refers to a type, but is being used as a value here
	TS2694  = "TS2694"  // Namespace 'X' has no exported member 'Y'
	TS2695  = "TS2695"  // Left side of comma operator is unused and has no side effects
	TS2696  = "TS2696"  // The 'Object' type is assignable to very few other types
	TS2698  = "TS2698"  // Spread types may only be created from object types
	TS2703  = "TS2703"  // The operand of a 'delete' operator must be a property reference
	TS2790  = "TS2790"  // The operand of a 'delete' operator must be optional
	TS2707  = "TS2707"  // Generic type 'X' requires between N and M type arguments
	TS2721  = "TS2721"  // Cannot invoke an object which is possibly 'null'
	TS2722  = "TS2722"  // Cannot invoke an object which is possibly 'undefined'
	TS2723  = "TS2723"  // Cannot invoke an object which is possibly 'null' or 'undefined'
	TS2743  = "TS2743"  // No overload expects N type arguments, but overloads do exist that expect either A or B
	TS2769  = "TS2769"  // No overload matches this call
	TS2840  = "TS2840"  // An interface cannot extend a primitive type like 'X'. It can only extend other named object types.
	TS4104  = "TS4104"  // The type 'X' is 'readonly' and cannot be assigned to the mutable type 'Y'
	TS4112  = "TS4112"  // This member cannot have an 'override' modifier because its containing class 'X' does not extend another class
	TS4113  = "TS4113"  // This member cannot have an 'override' modifier because it is not declared in the base class 'X'
	TS4114  = "TS4114"  // This member must have an 'override' modifier because it overrides a member in the base class 'X'
	TS4117  = "TS4117"  // This member cannot have an 'override' modifier because it is not declared in the base class 'X'. Did you mean 'Y'?
	TS17005 = "TS17005" // A constructor cannot contain a 'super' call when its class extends 'null'
	TS2816  = "TS2816"  // Cannot use 'this' in a static property initializer of a decorated class
	TS18028 = "TS18028" // Private identifiers are only available when targeting ECMAScript 2015 and higher
	TS18045 = "TS18045" // Properties with the 'accessor' modifier are only available when targeting ECMAScript 2015 and higher
	TS17009 = "TS17009" // 'super' must be called before accessing 'this' in the constructor of a derived class
	TS17011 = "TS17011" // 'super' must be called before accessing a property of 'super' in the constructor of a derived class
	TS18013 = "TS18013" // Property 'X' is not accessible outside class 'Y'
	TS1345  = "TS1345"  // void cannot be tested for truthiness
	TS1166  = "TS1166"  // class property computed name must be a simple literal
	TS1169  = "TS1169"  // interface computed name must be a literal or unique symbol
	TS1170  = "TS1170"  // type literal computed name must be a literal or unique symbol
	TS2350  = "TS2350"  // only a void function can be called with new
	TS7009  = "TS7009"  // new on a target without construct signatures is implicitly any
	TS2302  = "TS2302"  // static members cannot reference class type parameters
	TS2783  = "TS2783"  // property specified more than once (spread overwrites)
	TS7008  = "TS7008"  // Member implicitly has an 'any' type
	TS7010  = "TS7010"  // implicitly any return type
	TS7022  = "TS7022"  // implicitly any: referenced in its own initializer
	TS7023  = "TS7023"  // implicitly any return type: referenced in a return expression
	TS7057  = "TS7057"  // yield implicitly results in any
	TS18014 = "TS18014" // private identifier shadowed by an inner class
	TS18046 = "TS18046" // 'X' is of type 'unknown'
	TS18047 = "TS18047" // 'X' is possibly 'null'
	TS18048 = "TS18048" // 'X' is possibly 'undefined'
	TS18049 = "TS18049" // 'X' is possibly 'null' or 'undefined'
	TS18050 = "TS18050" // The value 'null'/'undefined' cannot be used here
)

// IsTSCode reports whether an error code is a TypeScript diagnostic code rather
// than a Paserati-internal PS code.
func IsTSCode(code string) bool {
	return len(code) > 2 && code[0] == 'T' && code[1] == 'S'
}

// TSCode returns the TypeScript diagnostic code an error maps to, or "" when
// the diagnostic has no TypeScript equivalent or has not been mapped yet.
func TSCode(e PaseratiError) string {
	if e == nil {
		return ""
	}
	if code := e.Code(); IsTSCode(code) {
		return code
	}
	return ""
}
