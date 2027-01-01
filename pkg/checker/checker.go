package checker

import (
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/nooga/paserati/pkg/builtins"
	"github.com/nooga/paserati/pkg/errors"  // Added import
	"github.com/nooga/paserati/pkg/modules" // Added for real ModuleLoader integration
	"github.com/nooga/paserati/pkg/nodemodules"
	"github.com/nooga/paserati/pkg/source" // Added import for source context

	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

const checkerDebug = false

func debugPrintf(format string, args ...interface{}) {
	if checkerDebug {
		fmt.Fprintf(os.Stderr, "[DEBUG] "+format, args...)
	}
}

// getExportSpecName extracts the name string from an export specifier's Local or Exported field
// which can be either an Identifier or StringLiteral (ES2022 string export names)
func getExportSpecName(expr parser.Expression) string {
	if expr == nil {
		return ""
	}
	if ident, ok := expr.(*parser.Identifier); ok {
		return ident.Value
	}
	if strLit, ok := expr.(*parser.StringLiteral); ok {
		return strLit.Value
	}
	return ""
}

// isStringConcatenatable checks if a type can be coerced to string in concatenation
// TypeScript allows concatenation with string for most types
func (c *Checker) isStringConcatenatable(t types.Type) bool {
	if t == nil {
		return false
	}

	switch t {
	case types.String, types.Number, types.Boolean, types.BigInt:
		return true
	case types.Null, types.Undefined, types.Void:
		return true // These convert to strings in JS
	case types.Any:
		return true
	}

	// Handle union types - all members must be string-concatenatable
	if unionType, ok := t.(*types.UnionType); ok {
		for _, member := range unionType.Types {
			if !c.isStringConcatenatable(member) {
				return false
			}
		}
		return true
	}

	// Handle literal types
	if _, ok := t.(*types.LiteralType); ok {
		// Number and string literals are always concatenatable
		return true
	}

	// Handle enum member types
	if types.IsEnumMemberType(t) {
		return true // Enum members can be coerced to strings
	}

	// Be conservative for other types
	return false
}

// extractTypeParametersFromSignature extracts type parameter instances from a function signature
// This helps maintain consistency between hoisting and body checking phases
func (c *Checker) extractTypeParametersFromSignature(sig *types.Signature) []*types.TypeParameter {
	if len(sig.TypeParameters) > 0 {
		return sig.TypeParameters
	}

	var typeParams []*types.TypeParameter
	seen := make(map[*types.TypeParameter]bool)
	visited := make(map[types.Type]bool)

	// Helper function to extract type parameters from a type
	var extractFromType func(t types.Type)
	extractFromType = func(t types.Type) {
		if t == nil {
			return
		}
		if visited[t] {
			return
		}
		visited[t] = true

		switch typ := t.(type) {
		case *types.TypeParameterType:
			if !seen[typ.Parameter] {
				typeParams = append(typeParams, typ.Parameter)
				seen[typ.Parameter] = true
			}
		case *types.ArrayType:
			extractFromType(typ.ElementType)
		case *types.UnionType:
			for _, memberType := range typ.Types {
				extractFromType(memberType)
			}
		case *types.ObjectType:
			for _, __name := range types.SortedPropertyNames(typ.Props()) {
				propType := typ.Props()[__name]
				extractFromType(propType)
			}
			// Also search CallSignatures (function types are ObjectTypes with call signatures)
			for _, callSig := range typ.CallSigs() {
				for _, paramType := range callSig.ParameterTypes {
					extractFromType(paramType)
				}
				if callSig.ReturnType != nil {
					extractFromType(callSig.ReturnType)
				}
				if callSig.RestParameterType != nil {
					extractFromType(callSig.RestParameterType)
				}
			}
			// Also search ConstructSignatures
			for _, consSig := range typ.ConstructSigs() {
				for _, paramType := range consSig.ParameterTypes {
					extractFromType(paramType)
				}
				if consSig.ReturnType != nil {
					extractFromType(consSig.ReturnType)
				}
			}
		case *types.MappedType:
			// Extract from constraint type (e.g., K in { [P in K]: V })
			if typ.ConstraintType != nil {
				extractFromType(typ.ConstraintType)
			}
			if typ.NameType != nil {
				extractFromType(typ.NameType)
			}

			// Extract from value type (e.g., V in { [P in K]: V })
			if typ.ValueType != nil {
				extractFromType(typ.ValueType)
			}
		case *types.TupleType:
			for _, elemType := range typ.ElementTypes {
				extractFromType(elemType)
			}
			if typ.RestElementType != nil {
				extractFromType(typ.RestElementType)
			}
		}
	}

	// Extract from parameter types
	for _, paramType := range sig.ParameterTypes {
		extractFromType(paramType)
	}

	// Extract from return type
	if sig.ReturnType != nil {
		extractFromType(sig.ReturnType)
	}

	// Extract from rest parameter type
	if sig.RestParameterType != nil {
		extractFromType(sig.RestParameterType)
	}

	return typeParams
}

// resolveParameterizedForwardReference attempts to resolve a ParameterizedForwardReferenceType
// to its actual instantiated generic type
func (c *Checker) resolveParameterizedForwardReference(paramRef *types.ParameterizedForwardReferenceType) types.Type {
	if checkerDebug {
		debugPrintf("// [Checker ResolveParamRef] Attempting to resolve %s\n", paramRef.String())
	}

	// For generic classes, during method body checking, we can access the current forward reference
	// to get the instance type directly without going through the constructor
	if c.currentForwardRef != nil && c.currentForwardRef.ClassName == paramRef.ClassName {
		debugPrintf("// [Checker ResolveParamRef] Using current forward reference for %s\n", paramRef.ClassName)

		// If we're inside the same generic class, we need to create an instantiated version
		// of the current class's instance type with the type arguments from the paramRef
		if c.currentClassInstanceType != nil {
			if checkerDebug {
				debugPrintf("// [Checker ResolveParamRef] Found current class instance type: %s\n", c.currentClassInstanceType.String())
			}

			// Create a substitution map from type parameters to the provided type arguments
			if len(paramRef.TypeArguments) == len(c.currentForwardRef.TypeParameters) {
				substitution := make(map[string]types.Type)
				for i, typeParam := range c.currentForwardRef.TypeParameters {
					substitution[typeParam.Name] = paramRef.TypeArguments[i]
					if checkerDebug {
						debugPrintf("// [Checker ResolveParamRef] Mapping %s -> %s\n", typeParam.Name, paramRef.TypeArguments[i].String())
					}
				}

				// Substitute the type parameters in the instance type
				resolvedType := c.substituteTypes(c.currentClassInstanceType, substitution)
				if checkerDebug {
					debugPrintf("// [Checker ResolveParamRef] Substituted instance type: %s\n", resolvedType.String())
				}
				return resolvedType
			}
		}
	}

	// Look up the generic type by class name, where the reference is used
	// or else where it was written (#704: a method of an imported class).
	typ, _, found := c.env.Resolve(paramRef.ClassName)
	if !found && paramRef.Scope != nil {
		if t, ok := paramRef.Scope(paramRef.ClassName); ok {
			typ, found = t, true
		}
	}
	if found {
		debugPrintf("// [Checker ResolveParamRef] Found type for %s: %T\n", paramRef.ClassName, typ)

		// Check if it's a generic type
		if genericType, ok := typ.(*types.GenericType); ok {
			if checkerDebug {
				debugPrintf("// [Checker ResolveParamRef] It's a generic type, instantiating with %d type args\n", len(paramRef.TypeArguments))
			}

			// Instantiate the generic type with the provided type arguments
			instantiated := c.instantiateGenericType(genericType, paramRef.TypeArguments, nil)

			// If the instantiation resulted in an ObjectType with the instance type, extract it
			if objType, ok := instantiated.(*types.ObjectType); ok && len(objType.ConstructSigs()) > 0 {
				// Return the instance type (return type of the constructor)
				return objType.ConstructSigs()[0].ReturnType
			}

			return instantiated
		}
	}

	debugPrintf("// [Checker ResolveParamRef] Could not resolve %s\n", paramRef.ClassName)
	return nil // Could not resolve
}

// ContextualType represents type information that flows from context to sub-expressions
type ContextualType struct {
	ExpectedType types.Type // The type expected in this context
	IsContextual bool       // Whether this is a contextual hint vs. required type

	// Asserted marks the operand of a type assertion: the type gives it
	// context, but only the assertion as a whole is checked against it.
	Asserted bool

	// OneOf marks a member picked from a union with other members that a
	// literal could be of (`{} | string[]`): it gives context, but only the
	// whole literal is checked, against the union.
	OneOf bool

	// OfParameter marks the constraint of a type parameter the expression is
	// inferred for: it gives context, but the expression keeps its own type.
	OfParameter bool

	// Joined marks a signature joined from those of a union's members: a
	// function keeps the return type it has, which one member may take.
	Joined bool

	// Optional marks the type of an optional parameter or property: what is
	// expected is its union with undefined.
	Optional bool
}

// retyped is the context with another expected type.
func (ctx *ContextualType) retyped(t types.Type) *ContextualType {
	cp := *ctx
	cp.ExpectedType, cp.OneOf = t, false
	return &cp
}

// Checker performs static type checking on the AST.
type Checker struct {
	// rel relates types under this checker's options and built-ins.
	rel *types.Relation

	// inDestructuringAssignment is set while checking the targets of a
	// destructuring assignment, whose identifiers are existing variables.
	inDestructuringAssignment bool

	// expandoNames maps the names of function declarations and of consts
	// initialized by a function, whose types property assignments may
	// extend, to the property names assigned through them.
	expandoNames map[string]map[string]bool

	// jsCtors and jsFuncThis model JavaScript constructor functions (see
	// js_constructors.go); only set for JavaScript sources.
	jsSource   bool
	jsCtors    map[string]*jsCtor
	jsFuncThis map[*parser.FunctionLiteral]types.Type
	// jsLiteralThis is the instance type `this` has in the methods of a
	// `F.prototype = { ... }` object literal.
	jsLiteralThis map[*parser.ObjectLiteral]types.Type
	// literalCtx is the context of the object literal about to be checked.
	literalCtx literalContext
	// defaultClasses are the declarations of default-exported classes.
	defaultClasses map[*parser.ExportDefaultDeclaration]*parser.ClassDeclaration
	// thisReaders caches readsOwnThis.
	thisReaders map[parser.Expression]bool
	// jsCtorBodies maps a JS constructor function's body to it; jsCtorActive
	// is the constructor whose body is being checked.
	jsCtorBodies map[*parser.BlockStatement]*jsCtor
	jsCtorActive *jsCtor
	// cjsExports are the CommonJS export assignments of the JavaScript file
	// being checked; cjsRequireBound is set when its `require` is the
	// synthetic CommonJS binding (see defineCommonJSBindings).
	cjsExports      []cjsExport
	cjsRequireBound bool
	// cjsExportsObj is the type of the file's own `exports` when it is
	// modelled (see cjsTypedExports).
	cjsExportsObj *types.ObjectType
	expandoProps  map[expandoKey]bool

	// inferTopParam and inferSig describe the parameter and the
	// signature an inference is collecting candidates for: a literal argument
	// inferred for a parameter that is the type parameter itself keeps its
	// literal type only when the type parameter is a top-level return type.
	inferTopParam types.Type
	inferSig      *types.Signature
	// inferMentions caches, per signature being inferred, whether a
	// parameter-side type can mention its type parameters (tsc's
	// couldContainTypeVariables): inference skips one that cannot.
	inferMentions map[*types.Signature]map[types.Type]bool
	// builtinEnv is the global environment the checker started from.
	builtinEnv *Environment

	// In-progress (source, target) pairs and depth of tryInferTypes; see
	// inferFromConditional.
	inferVisiting map[inferPair]bool
	inferDepth    int
	// Nesting per generic and depth of collectConstraintsFromTypeSeen.
	inferNesting   map[*types.GenericType]int
	inferWalkDepth int
	// mixinBases maps a class instance type to the type parameter its
	// base constructor expression has (`class extends superClass`, superClass: T).
	mixinBases map[*types.ObjectType]types.Type

	program *parser.Program    // Root AST node
	source  *source.SourceFile // Source context for error reporting (cached from program)
	// TODO: Add Type Registry if needed
	env    *Environment           // Current type environment
	errors []errors.PaseratiError // Changed from []TypeError

	// --- Module System Integration ---
	moduleEnv    *ModuleEnvironment   // Module-aware environment (nil for non-module files)
	moduleLoader modules.ModuleLoader // Real ModuleLoader for dependency resolution
	// importTypeCache holds the namespaces `import("x")` types name, by specifier.
	importTypeCache map[string]*types.NamespaceType
	// sharedGlobals is the program's registry of global declarations (see
	// GlobalDeclarations); globalScope is the global env of the file being
	// checked, where `declare global` declares.
	sharedGlobals *GlobalDeclarations
	globalScope   *Environment
	// trueBranchConstraints holds, per type parameter, the extends types of
	// the conditional true branches being resolved whose check type it is
	// (see withTrueBranchConstraint).
	trueBranchConstraints map[*types.TypeParameter][]types.Type
	// conditionalTrueConstraints memoizes the true branch of a conditional
	// type with its infer placeholders inferred from the check type's
	// constraint (see baseConstraint).
	conditionalTrueConstraints map[*types.ConditionalType]types.Type
	callOuterSubstitution      map[*types.TypeParameter]map[string]types.Type // the call being inferred: its type parameters' outer substitution
	outerConstraints           map[outerConstraintKey]types.Type              // constraintOf's substituted constraints
	apparentDepth              int                                            // > 0 while apparentContextualType takes base constraints
	// augmentations are the file's module augmentations, merged into their
	// targets once the file is checked (see augment.go).
	augmentations []moduleAugmentation
	// jsx is the JSX namespace's declarations, looked up on the first JSX
	// element (see jsx.go).
	jsx *jsxNamespace
	// jsxOptions are the JSX compiler options; jsxState the file's JSX
	// pragmas (see jsx_options.go).
	jsxOptions JSXOptions
	jsxState   *jsxFileState
	// reportedImplicitAnyVars are the ambient declarators TS7005 was
	// reported for (Pass 2 and the visitor both see top-level ones).
	reportedImplicitAnyVars map[*parser.VarDeclarator]bool
	// jsxAttributes maps the attributes object of each JSX element checked to
	// the element's tag name, where a mismatch is reported.
	jsxAttributes map[parser.Expression]parser.Node
	// skipLibCheck mirrors tsc's skipLibCheck: declarations in library files
	// (declaration files and modules under node_modules) are not validated.
	skipLibCheck bool
	// reportedOptionalPatterns holds the parameters TS2463 was reported for.
	reportedOptionalPatterns map[*parser.Parameter]bool

	// --- NEW: Context for checking function bodies ---
	// Expected return type of the function currently being checked (set by explicit annotation).
	currentExpectedReturnType types.Type
	// currentGeneratorAnnotation is the declared return type of the
	// generator function whose body is being checked (Generator<Y, R, N>),
	// nil outside one or without an annotation.
	currentGeneratorAnnotation types.Type

	// currentGeneratorContext is the contextual return type of the enclosing
	// generator when it has no annotation.
	currentGeneratorContext types.Type

	// immediateReturnContext is the contextual return type of an arrow
	// function called where it is written.
	immediateReturnContext map[*parser.ArrowFunctionLiteral]types.Type
	// functionLiteralContext holds the contextual parameter types a function
	// expression is checked with (see visitWithContext).
	functionLiteralContext map[*parser.FunctionLiteral][]types.Type
	// List of types found in return statements within the current function (used for inference).
	currentInferredReturnTypes []types.Type
	// List of types found in yield expressions within the current generator function (used for inference).
	currentInferredYieldTypes []types.Type
	// bodyYieldTypes are the yield types the last function body checked
	// collected (checkFunctionBody restores the enclosing function's).
	bodyYieldTypes []types.Type

	// --- NEW: Context for 'this' type checking ---
	// Type of 'this' in the current context (set when checking methods)
	currentThisType types.Type
	// thisTypeUses counts the `this` types resolved, for telling whether an
	// interface member's annotation has one.
	thisTypeUses int
	// thisViews holds the interfaces seen with another receiver's `this`
	// (withThisArgument).
	thisViews map[thisViewKey]types.Type

	// --- NEW: Context for access control checking ---
	// Current class context for access modifier validation
	currentClassContext *types.AccessContext

	// privateWriteTargets caches privateWrites for privateWriteProgram.
	privateWriteTargets map[*parser.MemberExpression]bool
	privateWriteProgram *parser.Program

	// classExtents holds each file's class bodies; see noteClassExtent.
	classExtents map[string][]classExtent

	// --- NEW: Current class instance type being built ---
	// Used to set proper 'this' context in class methods
	currentClassInstanceType *types.ObjectType

	// --- NEW: Abstract classes tracking ---
	// Track abstract class names to prevent instantiation
	abstractClasses map[string]bool
	// classMemberKinds records how each class declares its instance
	// members; see recordClassMemberKinds.
	classMemberKinds map[classKey]map[string]classMemberKind

	// --- NEW: Current generic class tracking ---
	// Track the current generic class being processed to allow forward references
	currentGenericClass *types.GenericType
	currentForwardRef   *types.ForwardReferenceType

	// --- NEW: Lenient mode for forward references ---
	// When true, undefined variables are treated as 'any' instead of errors
	// This allows checking method bodies that reference variables declared later
	allowForwardReferences bool

	// Number of unresolved-name diagnostics reported so far. tsc stops offering
	// spelling suggestions (TS2552) once this reaches 10.
	nameNotFoundCount int

	// shorthandRefs holds the value identifiers of shorthand object literal
	// properties (`{ x }`): an unresolved one is TS18004, not TS2304.
	shorthandRefs map[*parser.Identifier]bool

	// memberFrames holds the class member bodies being checked, innermost
	// last, for tsc's "Did you mean the static/instance member" hints.
	memberFrames []classMemberFrame

	// typeRefSelfName is the generic class whose type parameter constraints
	// checkTypeRefDefined is checking: its own name is in scope there.
	typeRefSelfName string

	// Set by the namespace pre-pass: the nested namespace declaration about to
	// be checked is exported.
	nsDeclExported bool
	// A `typeof` of something not declared yet was deferred.
	deferredQueries bool
	// Interface members typed `typeof f` before Pass 2 hoisted f.
	deferredTypeofMembers []deferredTypeofMember
	// Top-level namespace declarations Pass 1 has not reached yet, by name,
	// and those an earlier qualified type name already checked on demand.
	pendingNamespaces map[string][]pendingNamespace
	earlyNamespaces   map[*parser.NamespaceDeclaration]bool
	namespaceBodies   map[*types.NamespaceType][]*Environment // the scopes of each namespace's bodies checked here
	speculating       int                                     // how many speculate calls are running
	settledErrors     []errors.PaseratiError                  // errors of declarations checked on demand inside them

	reportedErrors map[string]bool // dedupe of identical coded diagnostics
	reports        int             // diagnostics raised so far, repeated ones included

	// Type-level declaration names of the program being checked (any scope).
	declaredTypeNames map[string]bool
	// laterGenerics are the generic interfaces, classes and aliases this
	// program declares at its top level: before its declaration is reached,
	// such a name shadows a non-generic global of the same name.
	laterGenerics map[string]bool

	// Declaration names of each generic interface (TS2428).
	genericInterfaceDecls map[*types.GenericType][]*parser.Identifier

	// Names of the program's top-level var and function declarations.
	programHoistedNames map[string]bool

	// usedLaterValue is set when a name declaredLater was used; the types of
	// the class fields initialized with one (lateInitializers) are inferred
	// again once it is defined.
	usedLaterValue   bool
	lateInitializers map[*parser.PropertyDefinition]bool
	// unassignedReads holds the reads definite assignment may report as
	// used before being assigned (collectUnassignedReads).
	unassignedReads map[*parser.Identifier]*parser.VarDeclarator
	daCollectOnly   bool
	// tdzReads are the uses of a let or const reported as TS2448, and the
	// scope of each; one in the declaration's own flow is TS2454 as well.
	tdzReads map[*parser.Identifier]*Environment
	// inferNames are the names the conditional types being resolved infer.
	inferNames []string
	// openClasses are the classes whose members are being given their types,
	// by what their names stand for meanwhile.
	openClasses map[types.Type]*openClass
	// loopEntryTypes holds the straight-line narrowings a loop about to be
	// checked is entered with (its writes drop them from the overlay).
	loopEntryTypes map[string]types.Type
	// annotatedPattern is set while the binding pattern of a declaration with
	// a type annotation is checked: its defaults must fit the annotation.
	annotatedPattern bool
	// blockEndEnvs holds, for the if arms being joined, the scope each
	// block ended in (with its early-exit narrowings).
	blockEndEnvs map[*parser.BlockStatement]*Environment
	// jumpTargets are the statements around the one being checked that a
	// break or continue may leave, innermost last (see loop_flow.go), and
	// loopLabels the labels of loops.
	jumpTargets []*jumpTarget
	loopLabels  map[parser.Node]string
	// indexSigNodes maps a declared index signature to its declaration, for
	// reporting the first of a duplicate pair.
	indexSigNodes map[*types.IndexSignature]parser.Node
	// ternaryContexts carries a conditional expression's contextual type
	// to its arms.
	ternaryContexts map[*parser.TernaryExpression]*ContextualType
	// uncheckedArrows are arrows whose body is contextually typed by their
	// contextual return type but not checked against it: the arms of a
	// conditional expression and the operand of a type assertion.
	uncheckedArrows map[*parser.ArrowFunctionLiteral]bool
	// returnContextArrows are arrow arguments whose contextual return type
	// is guessed from the type the call's result is to have.
	// openRef is the reference being narrowed through its constraint
	// openRefBase (narrowOpenRef).
	openRef             string
	openRefBase         types.Type
	returnContextArrows map[*parser.ArrowFunctionLiteral]bool
	// inferenceArrows are arrow arguments of a generic call visited before
	// any of its type parameters is inferred: a contextual return type that
	// names them types the body but is not checked against it.
	inferenceArrows map[*parser.ArrowFunctionLiteral]bool
	// inferringParams are the type parameters of the calls whose arguments are
	// being checked to infer them.
	inferringParams []*types.TypeParameter
	// uncheckedReturns: the current function's returns are contextually
	// typed but not checked (FunctionCheckContext.InferUnderContext).
	uncheckedReturns bool
	// returnsOfParameter: that contextual type is the constraint of a type
	// parameter (FunctionCheckContext.KeepBodyType).
	returnsOfParameter bool

	// currentBody is the block whose statements are being checked, or the body
	// of the function whose rest parameter is.
	currentBody parser.Node

	// blockEnums has the check of each enum of the blocks being checked.
	blockEnums map[*parser.EnumDeclaration]func()

	// functionName is the name of the innermost function that is not an arrow
	// whose body is being checked.
	functionName string
	// selfCalls are the returns of the innermost function that call it.
	selfCalls             selfCalls
	constFunctions        map[parser.Node]string
	constFunctionsProgram *parser.Program
	// newTargets are the types of new.target in constructors.
	newTargets map[*parser.NewTargetExpression]types.Type
	// callMemo is what checking the calls inside the outermost one gave.
	callMemo *callMemo
	// contextRetries is how many calls fitsInContext is checking an
	// argument of.
	contextRetries int
	// typedCallbacks are the types of the callbacks of the overloaded call
	// being resolved whose parameters an overload has given types: the ones
	// after it do not give them others.
	typedCallbacks map[parser.Expression]types.Type
	// aliasDepth is how many consts aliasedConditionEnv is looking through.
	aliasDepth int
	// patternCount numbers the patterns whose bindings narrow each other (see
	// recordPattern).
	patternCount int
	// restArity is the number of arguments given for the rest parameters whose
	// types are being inferred (`...a: T`).
	restArity map[*types.TypeParameter]int
	// mappedOver is the unresolved alias a mapped type is being made over.
	mappedOver *types.TypeAliasForwardReference
	// cutLiterals are the types of object literal arguments without their
	// context-sensitive members, while inferring from those members that are
	// left (tsc's NonInferrableType).
	cutLiterals []types.Type
	// inferContra: inference is in a parameter of a function type.
	inferContra bool
	// funcLitVariables maps a top-level function expression initializer to
	// the variable it initializes.
	funcLitVariables map[*parser.FunctionLiteral]string
	// functionLiteralReturnContext is a function expression's contextual
	// return type.
	functionLiteralReturnContext map[*parser.FunctionLiteral]returnContext
	// presetCallee is a `new` expression's constructor, checked as the
	// callee of a call whose type is presetCalleeType.
	presetCallee     parser.Expression
	presetCalleeType types.Type
	// inferSpreadArgs marks the spread arguments of the call being inferred.
	inferSpreadArgs map[int]bool
	// everWritten holds every name the program writes anywhere.
	everWritten map[string]bool
	// fixInScopeTypeParams makes isGenericSignature treat type parameters
	// in scope as fixed (a call's callee signature).
	fixInScopeTypeParams bool
	// strictBindCallApply: see SetStrictBindCallApply.
	strictBindCallApply bool
	// experimentalDecorators: see SetExperimentalDecorators.
	experimentalDecorators bool
	// importHelpers and esModuleInteropOff: see SetImportHelpers; helperState
	// is the check of the current file's helpers (emit_helpers.go).
	importHelpers, esModuleInteropOff bool
	helperState                       *emitHelperState
	// varOnlyDecls maps names declared by a single `var` and nothing else
	// to that declarator.
	varOnlyDecls map[string]*parser.VarDeclarator
	// hoistedSignatures holds the exported ambient function signatures
	// Pass 2 already defined.
	hoistedSignatures map[*parser.FunctionSignature]bool
	// chainLinkReceivers holds the receiver type of the first link of each
	// optional chain continuation, whose receiver slot is nil in the tree.
	chainLinkReceivers map[parser.Expression]types.Type

	// Constant values of enum members, per enum (see enum.go).
	enumConsts map[*types.EnumType]enumMemberConsts

	// Declaration positions of let/const/class names, for TS2448/TS2449.
	blockScoped map[*Environment]map[string]*blockScopedInfo
	// >0 while checking code that runs later than its enclosing statement
	// (instance property initializers).
	deferredContextDepth int

	// Type of the first declaration of each function-scoped var, for TS2403.
	varFirstDecl map[varDeclKey]varDeclRecord
	// Top-level var names whose first user declaration Pass 2 already hoisted.
	pass2VarSeen map[string]bool

	// Track TypeofTypeExpression nodes with unresolved identifiers for deferred TS2304 reporting
	unresolvedTypeofNodes []*parser.TypeofTypeExpression
	// typeQueryThis is the `this` synthesized for the `typeof this...`
	// query being checked (resolveTypeofThisPath).
	typeQueryThis *parser.ThisExpression
	// Parallel to unresolvedTypeofNodes: the name is a type in the scope of the query (TS2693).
	unresolvedTypeofTypeOnly []bool
	// Parallel to unresolvedTypeofNodes: the scope the query was written in.
	unresolvedTypeofEnvs []*Environment

	// --- NEW: Generator function tracking ---
	// Track generator function names for yield* validation
	generatorFunctions map[string]bool

	// --- NEW: Current function context ---
	// Track if we're currently inside an async or generator function
	inAsyncFunction      bool
	inGeneratorFunction  bool
	functionNestingDepth int // 0 = top level, >0 = inside function(s)
	// staticBlockDepth is functionNestingDepth inside the static block being
	// checked.
	staticBlockDepth int
	// immediateFunctions counts the enclosing functions called on the spot;
	// immediateBodies has the bodies of such functions.
	immediateFunctions    int
	immediateBodies       map[parser.Node]bool
	nonArrowFunctionDepth int // >0 = inside a non-arrow function, where `arguments` exists
	// innermostFunctionIsArrow is set while the nearest enclosing function is
	// an arrow function.
	innermostFunctionIsArrow bool
	crossFunctionTargets     bool // a loop, switch or label encloses the current function, so jumps there cross a function boundary
	allowTopLevelReturn      bool
	skipStrictPropertyInit   bool // When true, TS2564 is not emitted (strict-init opt-out)
	skipDefiniteAssignment   bool // When true, TS2454 is not emitted (definite-assignment opt-out)
	allowUnreachableCode     bool // Mirrors --allowUnreachableCode; when true, TS2695 is not emitted
	tscCompat                bool // Suppress diagnostics beyond what tsc reports; see SetTscCompatibleDiagnostics
	alwaysStrict             bool // Mirrors --alwaysStrict; when true, TS1212 and its variants are emitted
	// noDefineForClassFields mirrors --useDefineForClassFields false (the
	// default for targets before ES2022); TS2729 depends on it.
	noDefineForClassFields bool
	// noStandardClassFields is set when class fields are not emitted as ES2022
	// fields (useDefineForClassFields off, or a target before ES2022): a
	// parameter property then exists before field initializers run.
	noStandardClassFields bool
	// targetYear mirrors --target as a year (5 for ES5); 0 means the default,
	// ES2025.
	targetYear int
	// downlevelIteration mirrors --downlevelIteration: below ES2015, for-of
	// and destructuring then use the iteration protocol too.
	downlevelIteration bool
	// legacyModuleFormat names --module when it is a pre-ES2015 format
	// (CommonJS, AMD, UMD or System); "" otherwise.
	legacyModuleFormat string
	// sourceFileName is the checked file's base name, for self-imports;
	// moduleKind is --module, lower case ("" when unset).
	sourceFileName, moduleKind string
	// nodeModuleResolution applies node16/nodenext import rules.
	nodeModuleResolution, nodeRequireESMError bool
	pendingSelfImports                        []*parser.ImportDeclaration
	// classicModuleResolution: --moduleResolution classic (TS2792).
	classicModuleResolution bool
	// allowArbitraryExtensions: --allowArbitraryExtensions (TS6263).
	allowArbitraryExtensions bool
	// allowUMDGlobalAccess: --allowUmdGlobalAccess (no TS2686).
	allowUMDGlobalAccess bool
	// currentClassAmbient: the class being checked is ambient (declare).
	currentClassAmbient bool
	// parameterProperties marks the properties synthesized from constructor
	// parameter properties; overrideParamProperty is set while one is
	// validated for its override modifier.
	parameterProperties   map[*parser.PropertyDefinition]*parser.Parameter
	overrideParamProperty bool
	selfImportValues      map[string]string  // local import name -> the file's own binding it reads
	classNameNode         *parser.Identifier // class being declared, for diagnostics reported on its name
	strictNullChecks      bool               // Mirrors --strictNullChecks; when false, TS18050 is not emitted
	// reportedRelationDiagnostics dedupes relation diagnostics reported at the
	// same position more than once (see addErrorAtStart).
	reportedRelationDiagnostics map[string]bool
	indexConstraintsReported    map[string]bool // TS2411 already reported per (type, property, index key)
	// interfaceMerges: the bases and members of every declaration of an
	// interface checked so far, keyed by its merged type (TS2320).
	interfaceMerges          map[*types.ObjectType]*interfaceMerge
	deferredRelationChecks   []deferredRelationCheck
	overloadStrictAny        bool                                  // first overload pass: an `any` argument only fits any/unknown parameters
	inAmbientNamespace       bool                                  // checking the body of a `declare namespace`: members are implicitly exported
	typeOnlyUseAllowed       bool                                  // a type-only import may be named here (export default X)
	defaultExportName        string                                // X of `export default X`
	ambientClassBody         *parser.ClassBody                     // body of the `declare class` being checked: its method signatures are its members
	aliasInstantiationDepth  int                                   // nesting of instantiateAliasReference, capped for recursive aliases
	aliasInstCache           map[aliasInstKey]types.Type           // instantiateAliasReference results
	instCache                *instantiationCache                   // instantiateGenericType results; shared by a program's checkers
	pendingAliases           map[string]*parser.TypeAliasStatement // top-level aliases Pass 1 has not resolved yet
	pendingAliasEnv          *Environment                          // the environment they resolve in
	classPlaceholders        map[*types.ObjectType]bool            // Pass 0 class types not filled in yet
	checkedParameterDefaults map[*parser.Parameter]bool
	// namespaceNames: namespaces whose body is being checked, outermost first (qualifies printed names).
	namespaceNames     []string
	namespaceBodyDepth int          // > 0 while checking a namespace body
	fileScope          *Environment // the program's top-level scope (module scope in a module)
	declaredHook       func()       // called once declarations are in place (see SetDeclaredHook)
	earlyExports       map[string]earlyExport
	earlyLookups       map[string]bool // early export lookups in progress (re-export cycles)
	isModule           bool            // Source is a module, so strict mode comes from the module (TS1214)
	// topLevelAwaitDisallowed: see SetTopLevelAwaitDisallowed.
	topLevelAwaitDisallowed bool
	// computedNameDepth is one more than the functionNestingDepth of the
	// computed member name being checked, zero outside one.
	computedNameDepth int
	// ctorFunctionDepth is functionNestingDepth inside the body of the
	// constructor being checked (0 outside one): a super call deeper than
	// that is in a nested function (TS2337).
	ctorFunctionDepth int
	// Identifiers already reported as strict-mode reserved words, so narrowing
	// re-visits do not report them twice.
	reportedStrictReserved map[*parser.Identifier]bool
	// awaitingThenables holds the thenables whose awaited type is being worked
	// out (tsc's awaitedTypeStack), so one that fulfils with itself ends.
	awaitingThenables []types.Type
	// Global names that existed before this program was checked — builtins and,
	// in the REPL, bindings from earlier evaluations. A `var` redeclaring one of
	// these merges with it, so definite assignment analysis leaves them alone.
	preexistingGlobals map[string]bool
	// flattenedSpreads holds object literal types that spread a union of
	// object types into one object, where tsc distributes the spread into a
	// union of objects.
	flattenedSpreads map[parser.Node]bool
	// classBodiesInInstanceInit holds class expressions written inside an
	// instance property initializer, whose base may be the class still being
	// assembled.
	classBodiesInInstanceInit map[*parser.ClassBody]bool
	// spreadFlattened is set by mergeSpread when it flattens such a union.
	spreadFlattened   bool
	contextualParams  map[parser.Node]bool             // parameters of function arguments that a callee types
	implicitAnyParams map[parser.Node]implicitAnyParam // noImplicitAny candidates, reported when checking ends
	noImplicitAny     bool                             // Mirrors --noImplicitAny; when true, TS7006/TS7019 are emitted
	// noImplicitThis mirrors --noImplicitThis; implicitAnyThis is set inside
	// a function whose this is any only for want of any context (TS2683).
	noImplicitThis  bool
	implicitAnyThis bool
	// computedKeyOwnTypeParams are the type parameters of the class whose
	// body is being checked; forbiddenTypeParams those of the class whose
	// member key is being checked (TS2467).
	computedKeyOwnTypeParams []*types.TypeParameter
	forbiddenTypeParams      []*types.TypeParameter
	// inEnumInitializer: an enum member initializer is being checked, whose
	// `this` (outside any nested function) is TS2332.
	inEnumInitializer bool
	// useUnknownInCatchVariables mirrors --useUnknownInCatchVariables: an
	// unannotated catch variable is unknown instead of any.
	useUnknownInCatchVariables bool
	// noPropertyAccessFromIndexSignature: see
	// SetNoPropertyAccessFromIndexSignature.
	noPropertyAccessFromIndexSignature bool
	// noImplicitReturns / noFallthroughCasesInSwitch: see
	// SetNoImplicitReturns and SetNoFallthroughCasesInSwitch.
	noImplicitReturns          bool
	noFallthroughCasesInSwitch bool

	// voidPromiseBody says that the function being checked is async and its
	// context one that returns a promise of void, see voidPromiseContext.
	voidPromiseBody bool
	// promiseExecutorParams: see enterPromiseExecutor.
	promiseExecutorParams []string
	// noUnusedLocals / noUnusedParameters: see unused_names.go.
	noUnusedLocals     bool
	noUnusedParameters bool
	// privateAccesses are the private members the file names, by where.
	privateAccesses map[int]privateMember
	// contextualThisBodies: see hasContextualThis.
	contextualThisBodies  map[parser.Node]bool
	contextualThisProgram *parser.Program
	noImplicitOverride    bool // When true, overriding class members require explicit override
	// Comma expressions sitting in callee position, recorded so the TS2695
	// check can spare the `(0, eval)(...)` indirect-call idiom.
	indirectCallCallees map[*parser.InfixExpression]bool

	// Flow-sensitive narrowing of a variable's own last-assigned type,
	// consulted by identifier reads on top of the declared type in c.env.
	// See flow_narrowing.go.
	flowNarrowOverlay map[string]types.Type
	// flowNarrowOverlayEnv is the scope each overlay entry was recorded in.
	flowNarrowOverlayEnv map[string]*Environment
	// flowNarrowOverlayOwner is the statement list each entry belongs to.
	flowNarrowOverlayOwner map[string]*flowNarrowState

	// constAliases are the initializers of unannotated consts (aliased
	// conditions); stableParams the parameters of the function being checked
	// that its body never assigns.
	constAliases *aliasScope
	stableParams map[string]bool
	// stableLocals are the other variables in scope nothing assigns (see
	// withStableLocals).
	stableLocals *stableScope
	// predicateSite is where the function being checked may infer a type
	// predicate (see enterPredicateSite).
	predicateSite *predicateSite

	// returnContexts holds the contextual type a generic call's result is
	// expected to have, for inferring type parameters that no argument
	// determines (`const xs: string[] = from()`).
	returnContexts map[*parser.CallExpression]types.Type
	// inferringReturn: type arguments are being inferred from the type a call's
	// result is to have (inferFromReturnType).
	inferringReturn bool
	// carriedTypeParams are the type parameters of generic function arguments
	// that the call being inferred leaves open (see carryTypeParameters).
	carriedTypeParams []*types.TypeParameter
	// inIndexedConstraint guards indexedAccessConstraint against itself.
	inIndexedConstraint bool
	// inferSensitive reports whether an argument of the call being inferred
	// waits for what the others infer.
	inferSensitive bool

	// newContexts is returnContexts for `new C()` expressions.
	newContexts map[*parser.NewExpression]types.Type

	// optionalCallContexts is returnContexts for `f?.()` calls.
	optionalCallContexts map[*parser.OptionalCallExpression]types.Type

	// currentAmbientModule is the module whose ambient declaration body is
	// being checked (see ambient_modules.go).
	currentAmbientModule *ambientModule

	// lastArgContexts is the contextual type each argument of the generic
	// call just inferred was last visited with (nil: none);
	// checkFixedArgumentsWithSpread takes it from skipArgContexts and skips
	// re-visiting an argument whose parameter type is unchanged. Re-visiting
	// every argument doubled the work per level of nested generic calls.
	lastArgContexts map[parser.Expression]types.Type
	skipArgContexts map[parser.Expression]types.Type

	// pendingInits are unannotated top-level declarators Pass 5 hasn't
	// reached, inferred on demand when a function body reads them
	// (hoisted_inits.go).
	pendingInits map[string]*pendingInit

	// See late_getters.go: the variables being initialized, innermost last,
	// the getters waiting for them, and those whose bodies are being checked.
	openInits      []*openInit
	lateGetters    []*lateGetter
	runningGetters []*lateGetter
	unsettled      unsettledWork
	memberFills    memberFills

	// --- Loop/switch/label context (reset when entering a new function scope) ---
	loopDepth    int             // depth of enclosing iteration statements in current function
	switchDepth  int             // depth of enclosing switch statements in current function
	activeLabels map[string]bool // labels active in the current function scope

	// --- Block context ---
	blockDepth int // depth of non-function BlockStatements (bare blocks, if/for bodies)

	// --- NEW: Object method context ---
	// Track if we're currently inside an object method (for super support)
	inObjectMethod bool
	// objectLiteralFunction is the function expression an object literal is
	// visiting as a member value; its `this` is the object literal.
	objectLiteralFunction parser.Node

	// --- NEW: Eval super context ---
	// Track if super is allowed in the current eval context (eval called from method)
	allowSuperInEval bool

	// --- NEW: Recursive type alias tracking ---
	// Track type aliases being resolved to prevent infinite recursion
	resolvingTypeAliases map[string]bool

	// constraintsToCome has the type parameters of the alias being declared
	// whose constraints are not resolved yet.
	constraintsToCome map[*types.TypeParameter]bool

	// --- NEW: Anonymous class tracking ---
	// Counter for generating unique anonymous class names
	anonymousClassCounter int

	// --- Deferred class method body checking ---
	// When true, class method body checking is deferred until after function hoisting (Pass 2)
	// This ensures type predicate functions and other hoisted functions are available
	deferMethodBodies    bool
	deferredMethodBodies []deferredMethodBodyCheck
	// waitingNamespaceBodies run the bodies of the namespaces among them.
	waitingNamespaceBodies map[*parser.NamespaceDeclaration]func()
	// lateAliases binds the import aliases (`import x = N.y`) of variables
	// whose types the bodies checked in Pass 2.5 give.
	lateAliases []func()
	// basesInProgress are the classes to give their base once Pass 1 is done
	// (wireBasesInProgress).
	basesInProgress    []deferredHeritageCheck
	cycleClassBases    []*cycleClassBase // see deferCycleClassBase
	settlingClassBases bool              // see settleCycleClassBases
	// basesWithoutArguments are the generic bases written without type
	// arguments, by the instance type of the class (checkBaseTypeArguments).
	basesWithoutArguments map[*types.ObjectType]parser.Expression
	// awaitingBase marks classes whose base names a let/const that only a
	// later pass gives a type; postponedMethodBodies holds their bodies.
	awaitingBase map[*types.ObjectType]bool
	// lateClasses has the classes whose base waits for a variable that Pass 2
	// declares, and those that extend them.
	lateClasses           map[*types.ObjectType]bool
	postponedMethodBodies []deferredMethodBodyCheck
	eagerPendingInits     bool
	untypedInits          map[*pendingInit]bool // see inferPending
	// Receiver type of the method call being checked (for `this` parameters).
	callReceiver types.Type
	// Generic methods whose first check only produced a signature.
	speculatedGenericMethods map[*parser.FunctionLiteral]bool
	// lateReturns are functions whose return type is not inferred yet, and
	// runningReturns those whose is being inferred (see late_returns.go).
	lateReturns    map[*types.Signature]*lateReturn
	runningReturns []*lateReturn
	// lateDefaults are the parameter lists with types still to be taken from
	// defaults (see param_defaults.go), by their first type; lateDefaultOrder
	// has those of the declarations being collected, and memberDefaults those
	// of class members. memberSignature tells that the next function checked
	// is a class member of which only the signature is wanted.
	lateDefaults     map[*types.Type]*lateDefaults
	lateDefaultOrder []*lateDefaults
	memberDefaults   map[*parser.FunctionLiteral]*memberParameters
	memberSignature  bool
	// inferredEarly are the signatures whose return type was, and lateCallee
	// the callee of the call being checked.
	inferredEarly map[*types.Signature]bool
	lateCallee    parser.Expression
	// voidOnlyFunctions are the function declarations and class methods:
	// unlike function expressions, a body of theirs that cannot complete
	// still returns void (tsc's mayReturnNever).
	voidOnlyFunctions map[*parser.FunctionLiteral]bool
	// True while Pass 2.5 checks the bodies of top-level classes: all top-level
	// bindings are hoisted by then, so unresolved names are real errors.
	strictDeferredMethodBodies bool

	// --- Deferred computed key expression checking ---
	// Computed key expressions in class/interface bodies are checked after Pass 3
	// so that const/let declarations earlier in the file are already in scope.
	deferredComputedKeyChecks []deferredComputedKeyCheck
	// computedKeysChecked is set once Pass 3.5 has run: a type literal's
	// computed key resolved before then (a top-level alias in Pass 1) is
	// checked with the deferred keys, after the value declarations are in
	// scope.
	computedKeysChecked bool
	// deferredHeritages are interface bases in namespaces not declared yet
	// (see deferred_heritage.go); resolvingDeferredHeritage is set while
	// they are resolved.
	deferredHeritages         []deferredHeritage
	resolvingDeferredHeritage bool
	deferredHeritageChecks    []deferredHeritageCheck
	typeRefNode               parser.Node                                // type reference being instantiated, for arity diagnostics
	rootMentions              map[*types.ConditionalType]map[string]bool // the names distribute found a root mentions
	mentionScratch            map[types.Type]bool                        // objectMayMention's visited set
	mentionShadowed           map[string]map[types.Type]bool             // ... per set of names under a shadowing declaration
	settlingObjects           map[*types.ObjectType]bool                 // objects settleType is settling the members of
	unusedYields              map[*parser.YieldExpression]bool
	contextualYields          map[*parser.YieldExpression]bool
	generatorNextTyped        bool                 // the current generator's next type is known
	argumentGenerators        map[parser.Node]bool // bodies of generator functions passed as arguments
	implicitAnyMembers        map[parser.Node]bool // member names reported TS7008
	checkedTypeLiterals       map[*parser.ObjectTypeExpression]bool
	checkedSpreadOverrides    map[*parser.ObjectLiteral]bool
}

type deferredComputedKeyCheck struct {
	// ownTypeParams are the type parameters of the class whose member key
	// this is, which the key may not reference (TS2467).
	ownTypeParams []*types.TypeParameter
	expr          parser.Expression
	env           *Environment
	// classCtx sees the private names of the class whose member key this
	// is, and of the classes around it.
	classCtx *types.AccessContext
	// propertyKey is set for a class property's key, which TS1166 limits.
	propertyKey *parser.ComputedPropertyName
	// typeLiteral marks a type literal member's key, which is only resolved
	// (its TS1170 is reported where the literal is checked).
	typeLiteral bool
	// typeContext marks a key in an interface or type literal: a use there
	// is never in a block-scoped name's dead zone (tsc's
	// isInAmbientOrTypeNode).
	typeContext bool
	// A class member key's `this` (an error, TS2465) is typed as the
	// member's own class: the constructor for a static member, else the
	// instance type.
	className    string
	instanceThis types.Type
	static       bool
	// typeOnlyOK: the key of an abstract or ambient member may name a
	// type-only import (tsc's isValidTypeOnlyAliasUseSite).
	typeOnlyOK bool
}

// thisType is the type tsc gives `this` in the key.
func (k deferredComputedKeyCheck) thisType() types.Type {
	if k.className == "" {
		return nil
	}
	if !k.static {
		return k.instanceThis
	}
	if ctor, _, ok := k.env.Resolve(k.className); ok {
		return ctor
	}
	return nil
}

// computedKeyClassContext is the access context of a computed member key of
// class className: inside the class for private names.
func (c *Checker) computedKeyClassContext(className string) *types.AccessContext {
	saved := c.currentClassContext
	c.setClassContext(className, types.AccessContextExternal)
	ctx := c.currentClassContext
	c.currentClassContext = saved
	return ctx
}

// NewChecker creates a new type checker with standard built-in types.
func NewChecker() *Checker {
	return NewCheckerWithInitializers(builtins.GetStandardInitializers())
}

// NewCheckerWithInitializers creates a new type checker with custom built-in initializers.
func NewCheckerWithInitializers(initializers []builtins.BuiltinInitializer) *Checker {
	return newCheckerInEnv(NewBuiltinEnvironment(initializers))
}

// NewBuiltinEnvironment builds the global environment of built-ins once, for
// NewCheckerWithBuiltins to start many checkers from.
func NewBuiltinEnvironment(initializers []builtins.BuiltinInitializer) *Environment {
	globalEnv := NewGlobalEnvironment(initializers)
	declareAmbientLibGlobals(globalEnv)
	globalEnv.snapshotBuiltins()
	return globalEnv
}

// NewCheckerWithBuiltins creates a checker whose global scope starts as a
// copy of builtins. The checkers of one program share the built-in types
// (globals are program-wide anyway) instead of each building its own.
func NewCheckerWithBuiltins(builtins *Environment) *Checker {
	return newCheckerInEnv(builtins.cloneGlobal())
}

func newCheckerInEnv(globalEnv *Environment) *Checker {
	c := &Checker{
		env:        globalEnv, // Create persistent global environment with custom initializers
		builtinEnv: globalEnv,
		rel:        newRelation(globalEnv),
		errors:     []errors.PaseratiError{}, // Initialize with correct type
		instCache:  newInstantiationCache(),
		// Initialize function context fields to nil/empty
		currentExpectedReturnType:  nil,
		currentInferredReturnTypes: nil,
		currentThisType:            nil, // Initialize this type context
		currentClassContext:        nil, // No class context initially
		allowTopLevelReturn:        true,
		strictNullChecks:           true,
		abstractClasses:            make(map[string]bool),
		generatorFunctions:         make(map[string]bool),
		resolvingTypeAliases:       make(map[string]bool),
		constraintsToCome:          make(map[*types.TypeParameter]bool),
	}
	c.instCache.addLib(globalEnv.libGenerics)
	c.rel.ExpandMapped = c.expandIfMappedType
	c.rel.ConditionalConstraint = func(ct *types.ConditionalType) types.Type { return c.baseConstraint(ct, 0) }
	c.rel.ApparentMapped = c.apparentMappedType
	c.rel.MappedTemplate = c.mappedTemplate
	c.rel.KnownMembers = c.knownMembers
	c.rel.Settle = c.settleType
	c.rel.IndexedConstraint = c.indexedAccessConstraint
	c.rel.OpenElement = c.openElement
	c.rel.IndexedWriteConstraint = c.indexedWriteConstraint
	c.rel.ConstraintsDeferred = func() bool { return c.inIndexedConstraint }
	c.rel.GenericComplete = func(g *types.GenericType) bool { return c.instCache.complete[g] }
	c.rel.ResolveClassRef = c.resolveParameterizedForwardReference
	c.rel.ResolveAliasRef = c.instantiateAliasReference
	c.rel.WithThis = c.withThisFor
	c.rel.SubstituteNames = c.substituteTypes
	c.rel.KeepWidening = c.keepsTypeParameter
	c.rel.ResolveTypeof = func(q *types.TypeofType) types.Type { return c.resolveTypeofTypeIfNeeded(q) }
	return c
}

// GetEnvironment returns the current type environment
func (c *Checker) GetEnvironment() *Environment {
	return c.env
}

// SetAllowSuperInEval sets whether super expressions are allowed in eval contexts
// This is used when compiling direct eval code that was called from a method context
func (c *Checker) SetAllowSuperInEval(allow bool) {
	c.allowSuperInEval = allow
}

// SetAllowTopLevelReturn controls whether script/eval style top-level returns
// are accepted by the checker.
func (c *Checker) SetAllowTopLevelReturn(allow bool) {
	c.allowTopLevelReturn = allow
}

// SetSkipStrictPropertyInit controls whether TS2564 (strict property
// initialization) is emitted. Default false (emit). Set true to opt out,
// e.g. when a conformance test sets `// @strict: false` without enabling
// `--strictPropertyInitialization` explicitly.
func (c *Checker) SetSkipStrictPropertyInit(skip bool) {
	c.skipStrictPropertyInit = skip
}

// SetSkipDefiniteAssignment controls whether TS2454 (variable used before
// being assigned) is emitted. Default false (emit). Set true to opt out, e.g.
// when a conformance test disables `--strictNullChecks`.
func (c *Checker) SetSkipDefiniteAssignment(skip bool) {
	c.skipDefiniteAssignment = skip
}

// SetAllowUnreachableCode mirrors the `--allowUnreachableCode` compiler option.
// It suppresses TS2695: code that deliberately keeps unreachable or inert
// expressions around has opted out of being told that they do nothing.
func (c *Checker) SetAllowUnreachableCode(allow bool) {
	c.allowUnreachableCode = allow
}

// SetTscCompatibleDiagnostics switches off the diagnostics Paserati reports
// where tsc deliberately stays silent (for example names inside an operand tsc
// skips after a grammar error). They are on by default because they point at
// real problems; the TypeScript conformance harness turns them off to compare
// against tsc. Guard each such place with c.beyondTsc() so they stay findable.
func (c *Checker) SetTscCompatibleDiagnostics(on bool) {
	c.tscCompat = on
}

// beyondTsc reports whether diagnostics tsc would not give are enabled.
func (c *Checker) beyondTsc() bool { return !c.tscCompat }

// SetStrictNullChecks mirrors the `--strictNullChecks` compiler option, which
// gates TS18050. Without it `null` and `undefined` are assignable everywhere,
// so a nullish operand is not singled out — TypeScript falls through to
// TS2365 about the operand pair instead. On by default, as in TypeScript 6.0.
func (c *Checker) SetStrictNullChecks(strict bool) {
	c.strictNullChecks = strict
	c.rel.StrictNullChecks = strict
	types.SetPrintOptionalUndefined(strict)
}

// SetStrictFunctionTypes mirrors the `--strictFunctionTypes` compiler option:
// parameters of non-method function types are compared contravariantly.
func (c *Checker) SetStrictFunctionTypes(strict bool) {
	c.rel.StrictFunctionTypes = strict
}

// Relation returns the checker's type relations, configured with its options
// and built-ins.
func (c *Checker) Relation() *types.Relation {
	return c.rel
}

// newRelation returns the type relations for a checker whose built-ins are
// declared in globalEnv, under the checker's default options.
func newRelation(globalEnv *Environment) *types.Relation {
	return &types.Relation{
		StrictNullChecks:          true, // matches the checker's strictNullChecks default
		PrimitivePrototypeMembers: globalEnv.prototypeMembers,
		PrototypeMethods:          globalEnv.GetPrimitivePrototypeMethodType,
	}
}

// SetAlwaysStrict mirrors the `--alwaysStrict` compiler option, which gates
// TS1212 and its class and module variants.
//
// It defaults to off, unlike the rest of the strict family, because Paserati
// executes sloppy-mode JavaScript faithfully: `var yield = 1` and friends run
// with the semantics the spec gives them outside strict mode, so rejecting
// them at check time would refuse code we then happily run. paserati-testtsc
// turns it on, since TypeScript 6.0 has the whole strict family on by default
// and every conformance baseline is generated that way.
func (c *Checker) SetAlwaysStrict(strict bool) {
	c.alwaysStrict = strict
}

// SetUseDefineForClassFields mirrors --useDefineForClassFields (on by default,
// as for TypeScript's default target).
func (c *Checker) SetUseDefineForClassFields(on bool) {
	c.noDefineForClassFields = !on
}

// SetSourceFileName names the checked file (its base name).
func (c *Checker) SetSourceFileName(name string) { c.sourceFileName = name }

// SetModuleKind records --module, lower case.
func (c *Checker) SetModuleKind(kind string) { c.moduleKind = kind }

// SetLegacyModuleFormat records --module when the file is emitted in a
// format older than ES2015 modules, as tsc spells it ("CommonJS", "AMD",
// "UMD", "System").
func (c *Checker) SetLegacyModuleFormat(name string) {
	c.legacyModuleFormat = name
}

// SetTarget mirrors --target, given as a year (3 and 5 for ES3 and ES5,
// 2015 for ES6, 9999 for ESNext).
func (c *Checker) SetTarget(year int) {
	c.targetYear = year
}

// SetDownlevelIteration mirrors the --downlevelIteration compiler option.
func (c *Checker) SetDownlevelIteration(on bool) {
	c.downlevelIteration = on
}

// target returns the --target year.
func (c *Checker) target() int {
	if c.targetYear == 0 {
		return 2025
	}
	return c.targetYear
}

// reportMissingImplementation reports an overload signature left without an
// implementation: TS2389 when a function implementation with another name
// immediately follows it (tsc's checkFunctionOrConstructorSymbol), else
// TS2391.
func (c *Checker) reportMissingImplementation(stmts []parser.Statement, sig *parser.FunctionSignature) {
	if sig == nil || sig.Name == nil {
		return
	}
	for i, st := range stmts {
		es, ok := st.(*parser.ExpressionStatement)
		if !ok || es.Expression != sig || i+1 >= len(stmts) {
			continue
		}
		if next, ok := stmts[i+1].(*parser.ExpressionStatement); ok {
			if fl, ok := next.Expression.(*parser.FunctionLiteral); ok && fl.Name != nil && fl.Body != nil && fl.Name.Value != sig.Name.Value {
				c.addErrorWithCode(fl.Name, errors.TS2389, fmt.Sprintf("Function implementation name must be '%s'.", sig.Name.Value))
				return
			}
		}
		break
	}
	c.addErrorWithCode(sig.Name, errors.TS2391, "Function implementation is missing or not immediately following the declaration.")
}

// declaredInInnermostFunction reports whether name is declared in the scopes
// of the nearest enclosing function, up to and including its parameters.
func (c *Checker) declaredInInnermostFunction(name string) bool {
	for e := c.env; e != nil; e = e.outer {
		if e.HasLocalSymbol(name) {
			return true
		}
		if e.isFunctionScope || e.outer == nil {
			return false
		}
	}
	return false
}

// inStrictMode reports whether code at the current position is strict: a
// module, a class body, or any code under --alwaysStrict.
func (c *Checker) inStrictMode() bool {
	return c.alwaysStrict || c.isModule || c.getCurrentClassName() != ""
}

// SetEmitStandardClassFields mirrors tsc's emitStandardClassFields
// (useDefineForClassFields with a target of ES2022 or later).
func (c *Checker) SetEmitStandardClassFields(on bool) {
	c.noStandardClassFields = !on
}

// SetIsModule tells the checker the source is a module. Modules are strict
// regardless of `--alwaysStrict`, and TypeScript says so in the diagnostic, so
// this selects TS1214 over TS1212.
func (c *Checker) SetIsModule(isModule bool) {
	c.isModule = isModule
}

// SetNoImplicitAny mirrors the `--noImplicitAny` compiler option, which gates
// TS7006 and TS7019. Default false: Paserati also runs untyped JavaScript.
func (c *Checker) SetNoImplicitAny(enabled bool) {
	c.noImplicitAny = enabled
}

// SetTopLevelAwaitDisallowed records that the module and target options do
// not permit top-level await (tsc's TS1378/TS2854).
func (c *Checker) SetTopLevelAwaitDisallowed(disallowed bool) {
	c.topLevelAwaitDisallowed = disallowed
}

// checkTopLevelAwaitUsing reports a top-level `await using` in a file that
// is not a module (TS2853), or whose module and target options do not allow
// top-level await (TS2854).
func (c *Checker) checkTopLevelAwaitUsing(program *parser.Program) {
	forEachNodeInScope(program, func(n parser.Node) {
		ls, ok := n.(*parser.LetStatement)
		// An empty list is TS1123 first, and tsc's checkGrammarVariableDeclarationList
		// stops there.
		if !ok || !ls.IsAwaitUsing || len(ls.Declarations) == 0 {
			return
		}
		switch {
		case !c.isModule:
			c.addErrorWithCode(ls, "TS2853", "'await using' statements are only allowed at the top level of a file when that file is a module, but this file has no imports or exports. Consider adding an empty 'export {}' to make this file a module.")
		case c.topLevelAwaitDisallowed:
			c.addErrorWithCode(ls, "TS2854", "Top-level 'await using' statements are only allowed when the 'module' option is set to 'es2022', 'esnext', 'system', 'node16', 'node18', 'node20', 'nodenext', or 'preserve', and the 'target' option is set to 'es2017' or higher.")
		}
	})
}

// SetNoImplicitThis mirrors --noImplicitThis.
func (c *Checker) SetNoImplicitThis(enabled bool) {
	c.noImplicitThis = enabled
}

// SetUseUnknownInCatchVariables mirrors --useUnknownInCatchVariables (part of
// the strict family). Default false: Paserati also runs untyped JavaScript.
func (c *Checker) SetUseUnknownInCatchVariables(enabled bool) {
	c.useUnknownInCatchVariables = enabled
}

// SetSkipLibCheck mirrors tsc's skipLibCheck: library files' own
// declarations are not validated (their types are still built and used).
func (c *Checker) SetSkipLibCheck(skip bool) {
	c.skipLibCheck = skip
}

// inJavaScriptFile reports whether the file being checked is JavaScript.
func (c *Checker) inJavaScriptFile() bool {
	if c.source == nil {
		return false
	}
	for _, ext := range []string{".js", ".jsx", ".mjs", ".cjs"} {
		if strings.HasSuffix(c.source.Path, ext) {
			return true
		}
	}
	return false
}

// defineCommonJSBindings gives a JavaScript file CommonJS's require, and
// module and exports when the file is a CommonJS module (tsc's binder sets
// commonJsModuleIndicator on an assignment to module.exports or exports.x,
// or a require call). They are defined before the file's globals are
// snapshotted, so other files do not see them.
// FIXME: they are any; tsc types module.exports from the file's
// assignments to it and makes the file a CommonJS module.
func (c *Checker) defineCommonJSBindings(env *Environment) {
	if !c.inJavaScriptFile() || c.program == nil {
		return
	}
	names := []string{"require"}
	if hasCommonJSIndicator(c.source) {
		names = append(names, "module", "exports")
	}
	for _, name := range names {
		if _, _, found := env.Resolve(name); !found {
			if name == "exports" && c.cjsExportsObj != nil {
				env.Define(name, c.cjsExportsObj, false)
				continue
			}
			env.Define(name, types.Any, false)
			if name == "require" {
				c.cjsRequireBound = true
			}
		}
	}
}

// commonJSIndicator matches what makes tsc's binder see a JavaScript file as
// a CommonJS module: an assignment to module.exports or exports.name (or
// exports["name"]), or a require("...") call.
var commonJSIndicator = regexp.MustCompile(`\bmodule\s*\.\s*exports\b|(^|[^.\w$])exports\s*(\.\s*[A-Za-z_$]|\[)|(^|[^.\w$])require\s*\(\s*['"` + "`" + `]`)

// hasCommonJSIndicator reports whether a JavaScript file is a CommonJS
// module. FIXME: tsc's binder looks at the syntax tree; this scans the text,
// so a comment or string can count.
func hasCommonJSIndicator(src *source.SourceFile) bool {
	return src != nil && commonJSIndicator.MatchString(src.Content)
}

// inDeclarationFile reports whether the file being checked is a declaration
// file, where every declaration is ambient.
func (c *Checker) inDeclarationFile() bool {
	return c.source != nil && parser.IsDeclarationFile(c.source.Path)
}

// skipValidation reports whether the file being checked is a library file
// under skipLibCheck: validation-only checks (heritage compatibility, type
// argument constraints, member rules) are skipped there.
func (c *Checker) skipValidation() bool {
	if !c.skipLibCheck || c.source == nil {
		return false
	}
	return c.inDeclarationFile() || strings.Contains(filepath.ToSlash(c.source.Path), "/node_modules/")
}

// SetNoImplicitOverride controls whether overriding class members require an
// explicit `override` modifier. Default false.
func (c *Checker) SetNoImplicitOverride(enabled bool) {
	c.noImplicitOverride = enabled
}

// SetStrictBindCallApply types a function's call and apply by its signature
// (tsc's strictBindCallApply) instead of Function's any-typed methods.
func (c *Checker) SetStrictBindCallApply(enabled bool) {
	c.strictBindCallApply = enabled
}

// SetExperimentalDecorators selects tsc's legacy decorators
// (--experimentalDecorators), which are resolved against the arguments the
// legacy runtime passes.
func (c *Checker) SetExperimentalDecorators(enabled bool) {
	c.experimentalDecorators = enabled
}

// --- Access Control Helper Methods ---

// setClassContext sets the current class context for access control checking
func (c *Checker) setClassContext(className string, contextType types.AccessContextType) {
	var outer []string
	if prev := c.currentClassContext; prev != nil {
		outer = prev.OuterClassNames
		if prev.CurrentClassName != className && prev.CurrentClassName != "" {
			outer = append(append([]string(nil), outer...), prev.CurrentClassName)
		}
	}
	c.currentClassContext = types.NewAccessContext(className, contextType)
	c.currentClassContext.OuterClassNames = outer
	// Set inheritance checking function
	c.currentClassContext.IsSubclassOfFunc = c.isSubclassOf
}

// clearClassContext clears the current class context
func (c *Checker) clearClassContext() {
	c.currentClassContext = nil
}

// isSubclassOf checks if currentClass is a subclass of targetClass
func (c *Checker) isSubclassOf(currentClass, targetClass string) bool {
	if currentClass == targetClass {
		return false // Same class is not a subclass of itself
	}

	// Look up the current class type - try type alias first
	currentType, exists := c.env.ResolveType(currentClass)
	if !exists {
		// Fall back to variable lookup
		currentType, _, exists = c.env.Resolve(currentClass)
		if !exists {
			return false
		}
	}

	// Get the class metadata
	var currentClassType *types.ObjectType

	// Handle both direct class types and constructor types
	if forwardRef, ok := currentType.(*types.ForwardReferenceType); ok {
		// For forward references, use the current class instance type context
		if c.currentClassInstanceType != nil && c.currentClassInstanceType.GetClassName() == forwardRef.ClassName {
			currentClassType = c.currentClassInstanceType
		}
	} else if objectType, ok := currentType.(*types.ObjectType); ok {
		// If it's a constructor (has construct signatures), get the instance type
		if len(objectType.ConstructSigs()) > 0 && objectType.ConstructSigs()[0].ReturnType != nil {
			if instanceType, ok := objectType.ConstructSigs()[0].ReturnType.(*types.ObjectType); ok {
				currentClassType = instanceType
			}
		} else if objectType.IsClassInstance() {
			// If it's already an instance type
			currentClassType = objectType
		}
	} else if genericType, ok := currentType.(*types.GenericType); ok {
		if constructorType, ok := genericType.Body.(*types.ObjectType); ok {
			if len(constructorType.ConstructSigs()) > 0 && constructorType.ConstructSigs()[0].ReturnType != nil {
				if instanceType, ok := constructorType.ConstructSigs()[0].ReturnType.(*types.ObjectType); ok {
					currentClassType = instanceType
				}
			}
		}
		if currentClassType == nil {
			// A generic class (`class B<D> extends A<D>`, #703).
			if g := genericType.InstanceType; g != nil {
				if instanceType, ok := g.Body.(*types.ObjectType); ok {
					currentClassType = instanceType
				}
			}
		}
	}
	if currentClassType == nil && c.currentClassInstanceType != nil && c.currentClassInstanceType.GetClassName() == currentClass {
		currentClassType = c.currentClassInstanceType
	}

	if currentClassType == nil || !currentClassType.IsClassInstance() {
		return false
	}

	// Check inheritance chain
	return c.checkInheritanceChain(currentClassType, targetClass)
}

// checkInheritanceChain recursively checks if a class inherits from targetClass
func (c *Checker) checkInheritanceChain(classType *types.ObjectType, targetClass string) bool {
	// Check direct parent
	if classType.Bases() != nil {
		for _, baseType := range classType.Bases() {
			if baseObj, ok := baseType.(*types.ObjectType); ok {
				baseClassName := baseObj.GetClassName()
				// Check if this base class matches target
				if baseClassName == targetClass {
					return true
				}
				// Recursively check base class inheritance
				if c.checkInheritanceChain(baseObj, targetClass) {
					return true
				}
			}
		}
	}
	return false
}

// declaringClassName is the class in objType's hierarchy that declares
// memberName.
func declaringClassName(objType *types.ObjectType, memberName string) string {
	if objType.ClassMeta == nil {
		return ""
	}
	if objType.ClassMeta.HasMember(memberName) {
		return objType.ClassMeta.SourceClassName
	}
	for _, base := range objType.Bases() {
		if b, ok := base.(*types.ObjectType); ok {
			if name := declaringClassName(b, memberName); name != "" {
				return name
			}
		}
	}
	return ""
}

// getCurrentClassName returns the current class name being checked, or empty string
func (c *Checker) getCurrentClassName() string {
	if c.currentClassContext != nil {
		return c.currentClassContext.CurrentClassName
	}
	return ""
}

// varLikeDeclarationParts extracts the declarator list, a human-readable
// statement-type label ("Let"/"Const"/"Var"), and const-ness from a
// Let/Const/Var statement. Returns a zero value (nil, "", false) for any
// other statement type, so callers can use the empty stmtType as a
// "not var-like" signal.
func varLikeDeclarationParts(stmt parser.Statement) ([]*parser.VarDeclarator, string, bool) {
	switch specificNode := stmt.(type) {
	case *parser.LetStatement:
		return specificNode.Declarations, "Let", false
	case *parser.ConstStatement:
		return specificNode.Declarations, "Const", true
	case *parser.VarStatement:
		return specificNode.Declarations, "Var", false
	default:
		return nil, "", false
	}
}

// hoistVarLikeDeclarationsPass2 pre-registers each declarator's name in
// globalEnv with a preliminary type - the Pass 2 treatment ordinary
// top-level Let/Const/Var statements get - and returns any FunctionLiteral
// initializers found so Pass 3 can check their bodies. Shared by bare
// top-level declarations and the analogous ExportNamedDeclaration-wrapped
// case, so a top-level function can forward-reference an exported
// var/let/const the same way it already can a non-exported one.
func (c *Checker) hoistVarLikeDeclarationsPass2(declarations []*parser.VarDeclarator, stmtType string, isConst bool, ambient bool, globalEnv *Environment, nodesProcessedPass2 map[parser.Node]bool) []*parser.FunctionLiteral {
	var functionsToVisitBody []*parser.FunctionLiteral
	c.reportImplicitAnyAmbientVars(ambient, declarations)

	for _, declarator := range declarations {
		varName := declarator.Name
		typeAnnotation := declarator.TypeAnnotation
		initializer := declarator.Value

		debugPrintf("// [Checker Pass 2] Processing %s: %s\n", stmtType, varName.Value)
		c.checkDefiniteAssignmentAssertionInitializer(declarator)

		var declaredType types.Type
		if typeAnnotation != nil {
			declaredType = c.resolveTypeAnnotation(typeAnnotation) // Use globalEnv implicitly
		}

		var preliminaryType types.Type = declaredType // Start with annotation type

		// Check initializer specifically for FunctionLiteral
		// An annotated declaration's function is checked with its statement,
		// contextually typed by the annotation.
		if funcLitInitializer, ok := initializer.(*parser.FunctionLiteral); ok && declaredType == nil {
			debugPrintf("// [Checker Pass 2] Variable '%s' initialized with FunctionLiteral\n", varName.Value)
			initialFuncSignature := c.resolveFunctionLiteralSignature(funcLitInitializer, globalEnv, true)
			if initialFuncSignature == nil { // Handle resolution error
				initialFuncSignature = &types.Signature{ // Default to Any signature on error
					ParameterTypes: make([]types.Type, len(funcLitInitializer.Parameters)),
					ReturnType:     types.Any,
				}
				for i := range initialFuncSignature.ParameterTypes {
					initialFuncSignature.ParameterTypes[i] = types.Any
				}
			}
			// Convert signature to ObjectType and use function signature type if no annotation, or check compatibility if annotation exists
			initialFuncObjectType := types.NewFunctionType(initialFuncSignature)
			if preliminaryType == nil {
				preliminaryType = initialFuncObjectType
			} else {
				// TODO: Check if initialFuncObjectType is assignable to declaredType?
				// For now, declaredType takes precedence if both exist.
			}
			funcLitInitializer.SetComputedType(initialFuncObjectType) // Set initial type on the initializer node
			functionsToVisitBody = append(functionsToVisitBody, funcLitInitializer)
			if c.funcLitVariables == nil {
				c.funcLitVariables = map[*parser.FunctionLiteral]string{}
			}
			c.funcLitVariables[funcLitInitializer] = varName.Value
			nodesProcessedPass2[funcLitInitializer] = true // Mark initializer node if it's a func lit
			debugPrintf("// [Checker Pass 2] Added initializer func for '%s' to visit list\n", varName.Value)
		}

		// Fallback type if still nil
		if preliminaryType == nil {
			preliminaryType = types.Any // Or Undefined if no initializer? Let's use Any for now.
		}

		if stmtType != "Var" && !ambient {
			c.declareBlockScoped(globalEnv, varName.Value, varName.Token, bsVariable)
		}

		// Define variable in the environment.
		// `var` allows re-declarations (JavaScript semantics); only `let`/`const` are errors.
		if !globalEnv.Define(varName.Value, preliminaryType, isConst) {
			if stmtType != "Var" {
				c.redeclarationReportedByBinder()
			} else {
				// var re-declaration: the variable keeps the first declaration's
				// type; a differing later type is TS2403 (reported in Pass 5).
				// The first user declaration of a builtin global (lib.d.ts's own
				// `declare var Symbol`) takes over its type; so does the
				// speculative hoisted placeholder.
				if c.preexistingGlobals[varName.Value] && !c.pass2VarSeen[varName.Value] {
					if builtinType, _, ok := globalEnv.Resolve(varName.Value); ok {
						c.reportBuiltinRedeclaration(varName, typeAnnotation, builtinType, preliminaryType)
					}
					globalEnv.Update(varName.Value, preliminaryType)
				}
			}
			if c.pass2VarSeen == nil {
				c.pass2VarSeen = make(map[string]bool)
			}
			c.pass2VarSeen[varName.Value] = true
		} else {
			if checkerDebug {
				debugPrintf("// [Checker Pass 2] Defined var '%s' with initial type: %s\n", varName.Value, preliminaryType.String())
			}
		}
		// Set type on the Name node itself
		varName.SetComputedType(preliminaryType)
		if !ambient {
			c.registerPendingInit(declarator, globalEnv)
		}
	}

	return functionsToVisitBody
}

// varLikeDeclaratorParts extracts the legacy single-declarator fields
// (Name/TypeAnnotation/Value) from a Let/Const/Var statement, along with its
// statement-type label. These legacy fields only reflect the *first*
// declarator (see VarStatement.Name/.Value etc.), matching the pre-existing
// limitation of the Pass 5 initializer re-check this feeds.
func varLikeDeclaratorParts(stmt parser.Statement) (*parser.Identifier, parser.Expression, parser.Expression, string) {
	switch specificNode := stmt.(type) {
	case *parser.LetStatement:
		return specificNode.Name, specificNode.TypeAnnotation, specificNode.Value, "Let"
	case *parser.ConstStatement:
		return specificNode.Name, specificNode.TypeAnnotation, specificNode.Value, "Const"
	case *parser.VarStatement:
		return specificNode.Name, specificNode.TypeAnnotation, specificNode.Value, "Var"
	default:
		return nil, nil, nil, ""
	}
}

// exportedVarLikeDeclarationParts is varLikeDeclaratorParts for an
// ExportNamedDeclaration wrapping a Let/Const/Var statement. isVarLike is
// false when the export wraps something else (a function, class, etc.),
// telling the caller to fall back to the normal export-visiting path.
func exportedVarLikeDeclarationParts(exportStmt *parser.ExportNamedDeclaration) (varName *parser.Identifier, typeAnnotation parser.Expression, initializer parser.Expression, isVarLike bool) {
	if exportStmt.Declaration == nil {
		return nil, nil, nil, false
	}
	var stmtType string
	varName, typeAnnotation, initializer, stmtType = varLikeDeclaratorParts(exportStmt.Declaration)
	return varName, typeAnnotation, initializer, stmtType != ""
}

// checkVarLikeInitializerAndRefine re-checks a top-level Let/Const/Var
// declarator's initializer against the type registered for it in Pass 2 (an
// annotation, or Any if none), then - when there was no annotation - refines
// its environment type to the initializer's (widened) type. Used in Pass 5
// for both bare top-level declarations and the ExportNamedDeclaration-
// wrapped case.
func (c *Checker) checkVarLikeInitializerAndRefine(varName *parser.Identifier, typeAnnotation parser.Expression, initializer parser.Expression, globalEnv *Environment, flow *flowNarrowState) {
	if initializer == nil {
		// No initializer (or it was a FunctionLiteral, already fully handled
		// in Pass 2/3) - nothing left to check.
		return
	}
	debugPrintf("// [Checker Pass 5] Checking initializer for variable '%s'\n", varName.Value)

	// Get the variable's type defined in Pass 2 to check if we have a type annotation
	variableType, _, found := globalEnv.Resolve(varName.Value)
	if !found { // Should not happen
		debugPrintf("// [Checker Pass 5] ERROR: Variable '%s' not found in env during final check?\n", varName.Value)
		return
	}

	if bs := c.blockScoped[globalEnv][varName.Value]; bs != nil && bs.kind == bsVariable {
		bs.initializing = true
		defer func() { bs.initializing = false }()
	}

	// An annotation resolved in Pass 2 may hold a `(typeof X)[K]` that X now
	// has the type for.
	if typeAnnotation != nil {
		if resolved := c.resolveDeferredTypeofIndex(variableType, false); resolved != variableType {
			variableType = resolved
			globalEnv.Update(varName.Value, resolved)
			varName.SetComputedType(resolved)
		}
	}

	var open *openInit
	if typeAnnotation == nil {
		open = c.openInitializer(varName, initializer, globalEnv)
	}

	// Use contextual typing if we have a type annotation (not Any)
	if typeAnnotation != nil && variableType != types.Any {
		if checkerDebug {
			debugPrintf("// [Checker Pass 5] Using contextual typing for '%s' with expected type: %s\n", varName.Value, variableType.String())
		}
		c.visitWithContext(initializer, &ContextualType{
			ExpectedType: variableType,
			IsContextual: true,
		})
	} else {
		c.visit(initializer) // Regular visit if no type annotation
	}

	computedInitializerType := initializer.GetComputedType()
	if computedInitializerType == nil {
		computedInitializerType = types.Any
	}

	// Perform assignability check using the type from env (e.g., Any or annotation)
	// Use expansion to handle mapped types
	assignable := c.assignableToFresh(initializer, computedInitializerType, variableType)

	// Handle special case for assigning [] (unknown[]) to T[]
	isEmptyArrayAssignment := false
	if _, isTargetArray := variableType.(*types.ArrayType); isTargetArray {
		if sourceArray, isSourceArray := computedInitializerType.(*types.ArrayType); isSourceArray {
			if sourceArray.ElementType == types.Unknown {
				isEmptyArrayAssignment = true
			}
		}
	}
	// Allow assigning empty array even if assignable check fails due to unknown element type
	if isEmptyArrayAssignment {
		assignable = true
	}

	// Additional validation: Check index signature constraints
	if assignable { // Only check index signatures if basic assignability passes
		indexSigErrors := c.validateIndexSignatures(computedInitializerType, variableType)
		for _, sigError := range indexSigErrors {
			c.addError(initializer, fmt.Sprintf("Type '%s' is not assignable to type '%s' as required by index signature [%s: %s]",
				sigError.PropertyType.String(), sigError.ExpectedType.String(),
				sigError.KeyType.String(), sigError.ExpectedType.String()))
		}
		// If there are index signature errors, treat assignment as invalid
		if len(indexSigErrors) > 0 {
			assignable = false
		}
	}

	if !assignable {
		// Check if this is an enum assignment to use appropriate error format
		if c.isEnumType(variableType) {
			// For enum assignments, use widened source type and no variable name
			sourceTypeStr, targetTypeStr := c.getEnumAssignmentErrorTypes(computedInitializerType, variableType)
			c.addErrorWithCode(initializer, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.", sourceTypeStr, targetTypeStr))
		} else {
			// For regular variable assignments, use literal types and include variable name
			c.reportNotAssignable(varName, initializer, computedInitializerType, variableType, headAssign)
		}
	}

	if typeAnnotation != nil && assignable {
		flow.trackAnnotatedInit(c, varName.Value, computedInitializerType)
	}

	// --- FIX: Refine variable type in environment if no annotation ---
	if typeAnnotation == nil && found { // Check if ANNOTATION was nil
		// Widen literal types before updating environment, unless it's empty array
		var finalInferredType types.Type
		if isEmptyArrayAssignment {
			finalInferredType = computedInitializerType // Keep unknown[] type
		} else if isConstAssertion(initializer) {
			// `as const` opts out of widening (#638).
			finalInferredType = computedInitializerType
		} else if isLiteralOrMember(computedInitializerType) && isConstVarLikeName(varName, globalEnv) {
			finalInferredType = c.constLiteralType(initializer, computedInitializerType)
		} else if lit, isBareLiteral := computedInitializerType.(*types.LiteralType); isBareLiteral && !c.literalWidens(initializer, lit) {
			// A bare literal type computed from something other than literal
			// syntax (e.g. `a || "foo"` collapsing via subtype reduction) isn't
			// fresh, so it doesn't widen — see isFreshLiteralExpression.
			finalInferredType = computedInitializerType
		} else {
			finalInferredType = c.rel.DeeplyWidenType(computedInitializerType) // Use the deep widen helper
			finalInferredType = evolvingArrayType(initializer, finalInferredType)
			if !isConstVarLikeName(varName, globalEnv) {
				finalInferredType = c.widenCallLiterals(initializer, c.widenConditionalLiterals(initializer, finalInferredType))
			}
			if !isConstVarLikeName(varName, globalEnv) {
				finalInferredType = types.WidenEnumMember(finalInferredType)
			}
		}

		finalInferredType = open.typed(finalInferredType)

		// Update the environment only if the refined type is different from the current one
		if variableType != finalInferredType {
			if checkerDebug {
				debugPrintf("// [Checker Pass 5] Refining type for '%s' (no annotation). Old: %s, New: %s\n", varName.Value, variableType.String(), finalInferredType.String())
			}
			if !globalEnv.Update(varName.Value, finalInferredType) {
				debugPrintf("// [Checker Pass 5] WARNING: Failed env update refinement for '%s'\n", varName.Value)
			}
			// Also update the type on the name node itself for consistency
			varName.SetComputedType(finalInferredType)
		} else {
			if checkerDebug {
				debugPrintf("// [Checker Pass 5] Type for '%s' already refined to %s. No update needed.\n", varName.Value, variableType.String())
			}
		}

		c.closeInitializer(open, finalInferredType)

		// See flow_narrowing.go: a widened literal keeps its
		// exact narrow type for straight-line reads that follow.
		flow.observeLetOrVar(varName.Value, finalInferredType, computedInitializerType, finalInferredType != computedInitializerType)
	}
	// --- END FIX ---
}

// Check analyzes the given program AST for type errors.
func (c *Checker) Check(program *parser.Program) []errors.PaseratiError {
	c.program = program
	aliases, _ := collectConstAliases(program)
	c.constAliases = &aliasScope{found: aliases}
	c.stableLocals = c.withStableLocals(nil, nil, program)
	if !programHasModuleSyntax(program) {
		for _, statement := range program.Statements {
			if let, ok := statement.(*parser.LetStatement); ok {
				for _, name := range parser.DeclaredNames(let) {
					c.stableLocals.stable[name] = false // other scripts may assign to it
				}
			}
		}
	}
	c.expandoNames = collectExpandoNames(program)
	c.jsCtors, c.jsFuncThis, c.jsLiteralThis = nil, nil, nil
	c.jsSource = program.Source != nil && parser.IsJavaScriptName(program.Source.Name)
	c.cjsRequireBound = false
	if c.jsSource {
		c.collectJSConstructors(program)
	}
	c.source = program.Source // Cache source for error reporting
	c.collectCommonJSExports(program)
	c.errors = []errors.PaseratiError{} // Reset errors
	c.reportedErrors = nil
	// Source positions and first-declaration records are per program: a REPL
	// session checks many programs against one persistent global scope.
	c.blockScoped = nil
	c.pendingInits = nil
	c.varFirstDecl = nil
	c.pass2VarSeen = nil
	// Duplicate-declaration diagnostics come from the parser's declaration binder.
	c.errors = append(c.errors, program.BindErrors...)
	if c.jsSource {
		c.reportJSDocDiagnostics(program)
	}
	// DON'T reset the environment - keep it persistent for REPL sessions
	// c.env = NewGlobalEnvironment()      // Start with a fresh global environment for this check
	globalEnv := c.env
	c.importSharedGlobals(globalEnv)
	c.globalScope = globalEnv
	c.defineCommonJSBindings(globalEnv)
	globalsBefore := snapshotGlobals(globalEnv)
	defer func(env *Environment) { c.publishGlobals(env, globalsBefore) }(globalEnv)
	esModule := programHasModuleSyntax(program)
	// A CommonJS JavaScript file is a module too: its declarations are its own.
	if esModule || (c.jsSource && cjsOwnScope(program)) {
		if esModule {
			// A module is strict whatever --alwaysStrict says (TS1214).
			c.isModule = true
		}
		// A module's top-level declarations are module-scoped: they shadow
		// builtin globals (`export class Object {}`) instead of colliding.
		realGlobal := globalEnv
		globalEnv = NewFunctionEnvironment(realGlobal)
		c.env = globalEnv
		defer func() { c.env = realGlobal }()
	}
	c.fileScope = globalEnv
	if c.moduleEnv != nil {
		c.moduleEnv.fileScope = globalEnv
	}
	c.declareImplicitJSNamespaces(program, globalEnv)
	c.computedKeysChecked = false

	// Snapshot the globals that exist before any of this program's declarations
	// are processed, for definite assignment analysis (see Pass 6).
	c.preexistingGlobals = make(map[string]bool, len(globalEnv.GetAllVariables()))
	for name := range globalEnv.GetAllVariables() {
		c.preexistingGlobals[name] = true
	}

	// --- Data Structures for Passes ---
	nodesProcessedPass1 := make(map[parser.Node]bool)   // Nodes handled in Pass 1 (Type Aliases)
	nodesProcessedPass2 := make(map[parser.Node]bool)   // Nodes handled in Pass 2 (Signatures/Vars)
	functionsToVisitBody := []*parser.FunctionLiteral{} // Function literals needing body check in Pass 3

	c.declaredTypeNames = program.DeclaredTypeNames
	c.preRegisterTopLevelBlockScoped(program.Statements)
	c.programHoistedNames = make(map[string]bool)
	for _, name := range parser.VarDeclaredNames(program.Statements) {
		c.programHoistedNames[name] = true
	}
	for name := range program.HoistedDeclarations {
		c.programHoistedNames[name] = true
	}
	for _, stmt := range program.Statements {
		if name := functionSignatureName(stmt); name != "" {
			c.programHoistedNames[name] = true
		}
		if e, ok := stmt.(*parser.ExportNamedDeclaration); ok && e != nil && e.Declaration != nil {
			stmt = e.Declaration
		}
		// `declare var/let/const x: T` is ambient, so it exists from the
		// start too.
		var decls []*parser.VarDeclarator
		switch v := stmt.(type) {
		case *parser.VarStatement:
			if v.Declare {
				decls = v.Declarations
			}
		case *parser.LetStatement:
			if v.Declare {
				decls = v.Declarations
			}
		case *parser.ConstStatement:
			if v.Declare {
				decls = v.Declarations
			}
		}
		for _, d := range decls {
			if d != nil && d.Name != nil {
				c.programHoistedNames[d.Name.Value] = true
			}
		}
	}

	c.collectUnassignedReads(program)
	if program != nil && !c.inDeclarationFile() {
		markStableKeys(program)
	}
	c.varOnlyDecls = collectVarOnlyDecls(program)

	// --- Pass 0: Pre-register all interface names as forward references ---
	// This allows mutually recursive interfaces like:
	//   interface A { b: B; }
	//   interface B { a: A; }
	// NOTE: Only pre-register NON-GENERIC interfaces and type aliases. Generic types
	// are handled differently because they need proper type parameter processing.
	debugPrintf("\n// --- Checker - Pass 0: Pre-registering Interface and Type Alias Names ---\n")
	// Only this scope counts: a module's own declarations shadow globals of
	// the same name (@types/node's module-local `interface EventTarget`).
	c.laterGenerics = map[string]bool{}
	for _, stmt := range program.Statements {
		decl := parser.Node(stmt)
		if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp.Declaration != nil {
			decl = exp.Declaration
		} else if class := c.defaultExportedClass(stmt); class != nil {
			decl = class
		}
		switch d := decl.(type) {
		case *parser.InterfaceDeclaration:
			if len(d.TypeParameters) > 0 {
				c.laterGenerics[d.Name.Value] = true
			}
		case *parser.ClassDeclaration:
			if d.Name != nil && len(d.TypeParameters) > 0 {
				c.laterGenerics[d.Name.Value] = true
			}
		case *parser.TypeAliasStatement:
			if len(d.TypeParameters) > 0 {
				c.laterGenerics[d.Name.Value] = true
			}
		}
	}
	for _, stmt := range program.Statements {
		if interfaceStmt, ok := stmt.(*parser.InterfaceDeclaration); ok {
			// Only pre-register non-generic interfaces
			if len(interfaceStmt.TypeParameters) == 0 {
				if _, exists := c.env.ResolveTypeLocal(interfaceStmt.Name.Value); !exists {
					if builtin := c.builtinInterface(interfaceStmt.Name.Value); builtin != nil {
						// Merges into the built-in's instance type.
						c.env.DefineTypeAlias(interfaceStmt.Name.Value, builtin)
						continue
					}
					placeholderType := &types.ObjectType{
						Properties:         make(map[string]types.Type),
						OptionalProperties: make(map[string]bool),
					}
					c.env.DefineTypeAlias(interfaceStmt.Name.Value, placeholderType)
					debugPrintf("// [Checker Pass 0] Pre-registered interface '%s'\n", interfaceStmt.Name.Value)
					c.markClassPlaceholder(placeholderType)
				}
			}
		} else if aliasStmt, ok := stmt.(*parser.TypeAliasStatement); ok {
			// Only pre-register non-generic type aliases
			if len(aliasStmt.TypeParameters) == 0 {
				if _, exists := c.env.ResolveTypeLocal(aliasStmt.Name.Value); !exists {
					// Use a forward reference placeholder that will be resolved in Pass 1
					placeholderType := aliasPlaceholder(c.env, aliasStmt.Name.Value)
					c.env.DefineTypeAlias(aliasStmt.Name.Value, placeholderType)
					debugPrintf("// [Checker Pass 0] Pre-registered type alias '%s'\n", aliasStmt.Name.Value)
				}
			}
		} else if classDecl := c.defaultExportedClass(stmt); classDecl != nil {
			if _, exists := c.env.ResolveTypeLocal(classDecl.Name.Value); !exists && len(classDecl.TypeParameters) == 0 {
				placeholderType := types.NewObjectType()
				c.env.DefineTypeAlias(classDecl.Name.Value, placeholderType)
				c.markClassPlaceholder(placeholderType)
			}
		} else if classStmt, ok := stmt.(*parser.ClassDeclaration); ok {
			if info := c.declareBlockScoped(c.env, classStmt.Name.Value, classStmt.Name.Token, bsClass); info != nil && classStmt.Declare {
				info.ambient = true
			}
			// Pre-register class names so they can be used as types before
			// declaration. A generic class is left unregistered, like a generic
			// interface: B<T> before `class B<T>` is then a forward reference
			// instantiated once B is declared, not "B is not generic".
			if _, exists := c.env.ResolveTypeLocal(classStmt.Name.Value); !exists && len(classStmt.TypeParameters) == 0 {
				placeholderType := &types.ObjectType{
					Properties:         make(map[string]types.Type),
					OptionalProperties: make(map[string]bool),
				}
				c.env.DefineTypeAlias(classStmt.Name.Value, placeholderType)
				debugPrintf("// [Checker Pass 0] Pre-registered class '%s'\n", classStmt.Name.Value)
				c.markClassPlaceholder(placeholderType)
			}
		} else if exportStmt, ok := stmt.(*parser.ExportNamedDeclaration); ok {
			if exportStmt.Declaration != nil {
				if interfaceStmt, ok := exportStmt.Declaration.(*parser.InterfaceDeclaration); ok {
					// Only pre-register non-generic interfaces
					if len(interfaceStmt.TypeParameters) == 0 {
						if _, exists := c.env.ResolveTypeLocal(interfaceStmt.Name.Value); !exists {
							placeholderType := &types.ObjectType{
								Properties:         make(map[string]types.Type),
								OptionalProperties: make(map[string]bool),
							}
							c.env.DefineTypeAlias(interfaceStmt.Name.Value, placeholderType)
							debugPrintf("// [Checker Pass 0] Pre-registered exported interface '%s'\n", interfaceStmt.Name.Value)
							c.markClassPlaceholder(placeholderType)
						}
					}
				} else if aliasStmt, ok := exportStmt.Declaration.(*parser.TypeAliasStatement); ok {
					// Only pre-register non-generic type aliases
					if len(aliasStmt.TypeParameters) == 0 {
						if _, exists := c.env.ResolveTypeLocal(aliasStmt.Name.Value); !exists {
							placeholderType := aliasPlaceholder(c.env, aliasStmt.Name.Value)
							c.env.DefineTypeAlias(aliasStmt.Name.Value, placeholderType)
							debugPrintf("// [Checker Pass 0] Pre-registered exported type alias '%s'\n", aliasStmt.Name.Value)
						}
					}
				} else if classDecl, ok := exportStmt.Declaration.(*parser.ClassDeclaration); ok {
					// Pre-register exported class names (non-generic, as above)
					if _, exists := c.env.ResolveTypeLocal(classDecl.Name.Value); !exists && len(classDecl.TypeParameters) == 0 {
						placeholderType := &types.ObjectType{
							Properties:         make(map[string]types.Type),
							OptionalProperties: make(map[string]bool),
						}
						c.env.DefineTypeAlias(classDecl.Name.Value, placeholderType)
						debugPrintf("// [Checker Pass 0] Pre-registered exported class '%s'\n", classDecl.Name.Value)
						c.markClassPlaceholder(placeholderType)
					}
				}
			}
		}
	}

	// --- Pass 1: Define ALL Type Aliases ---
	// Aliases are resolved in source order, but one may mention an alias
	// declared after it (zod's objectOutputType names baseObjectOutputType,
	// declared on the next line); such a reference resolves the later alias
	// on demand (resolvePendingAlias), so the order does not matter.
	c.pendingAliases = map[string]*parser.TypeAliasStatement{}
	c.pendingAliasEnv = c.env
	for _, stmt := range program.Statements {
		alias, ok := stmt.(*parser.TypeAliasStatement)
		if exp, isExp := stmt.(*parser.ExportNamedDeclaration); isExp && exp.Declaration != nil {
			alias, ok = exp.Declaration.(*parser.TypeAliasStatement)
		}
		if ok && alias.Name != nil {
			if _, dup := c.pendingAliases[alias.Name.Value]; !dup {
				c.pendingAliases[alias.Name.Value] = alias
			}
		}
	}
	c.pendingNamespaces = map[string][]pendingNamespace{}
	c.earlyNamespaces = map[*parser.NamespaceDeclaration]bool{}
	for _, stmt := range program.Statements {
		ns, ok := stmt.(*parser.NamespaceDeclaration)
		exported := false
		if exp, isExp := stmt.(*parser.ExportNamedDeclaration); isExp && exp.Declaration != nil {
			ns, ok = exp.Declaration.(*parser.NamespaceDeclaration)
			exported = true
		}
		if ok && ns.Name != nil && !ns.AmbientModule {
			c.pendingNamespaces[ns.Name.Value] = append(c.pendingNamespaces[ns.Name.Value], pendingNamespace{decl: ns, exported: exported})
		}
		if ok && ns.AmbientModule && ns.Name != nil && ns.Name.Value == "global" && ns.Body != nil {
			// `awslambda.HttpResponseStream` in a type before this module's
			// `declare global { namespace awslambda {...} }`: the global
			// block is checked on demand.
			for _, inner := range ns.Body.Statements {
				if in, isNs := inner.(*parser.NamespaceDeclaration); isNs && in.Name != nil && !in.AmbientModule {
					c.pendingNamespaces[in.Name.Value] = append(c.pendingNamespaces[in.Name.Value], pendingNamespace{decl: ns})
				}
			}
		}
	}
	defer func() { c.pendingAliases, c.pendingAliasEnv, c.pendingNamespaces = nil, nil, nil }()
	// Defer class method body checking until after Pass 2 (function hoisting)
	// so that hoisted functions (including type predicate functions) are available
	c.deferMethodBodies = true
	c.deferredMethodBodies = nil
	enums := c.deferTopLevelEnums(program.Statements)
	debugPrintf("\n// --- Checker - Pass 1: Defining Type Aliases, Interfaces, Classes, and Processing Imports ---\n")
	c.checkAugmentationsFirst(program, func(stmt parser.Statement) {
		nodesProcessedPass1[stmt] = true
		nodesProcessedPass2[stmt] = true
	})
	for _, stmt := range program.Statements {
		if nodesProcessedPass1[stmt] {
			continue // an import or augmentation checked first
		}
		debugPrintf("// [Checker Pass 1] Examining statement type: %T\n", stmt)
		if aliasStmt, ok := stmt.(*parser.TypeAliasStatement); ok {
			debugPrintf("// [Checker Pass 1] Processing Type Alias: %s\n", aliasStmt.Name.Value)
			c.checkTypeAliasStatement(aliasStmt) // Uses c.env (globalEnv)
			nodesProcessedPass1[aliasStmt] = true
			nodesProcessedPass2[aliasStmt] = true // Also mark for Pass 2 skip
		} else if interfaceStmt, ok := stmt.(*parser.InterfaceDeclaration); ok {
			debugPrintf("// [Checker Pass 1] Processing Interface: %s\n", interfaceStmt.Name.Value)
			c.checkInterfaceDeclaration(interfaceStmt)
			nodesProcessedPass1[interfaceStmt] = true
			nodesProcessedPass2[interfaceStmt] = true // Also mark for Pass 2 skip
		} else if classStmt, ok := stmt.(*parser.ClassDeclaration); ok {
			debugPrintf("// [Checker Pass 1] Processing Class: %s\n", classStmt.Name.Value)
			c.checkClassDeclaration(classStmt)
			nodesProcessedPass1[classStmt] = true
			nodesProcessedPass2[classStmt] = true // Also mark for Pass 2 skip
		} else if nsStmt, ok := stmt.(*parser.NamespaceDeclaration); ok {
			debugPrintf("// [Checker Pass 1] Processing Namespace: %s\n", nsStmt.Name.Value)
			c.checkPendingNamespace(nsStmt, false)
			nodesProcessedPass1[nsStmt] = true
			nodesProcessedPass2[nsStmt] = true
		} else if ieStmt, ok := stmt.(*parser.ImportEqualsDeclaration); ok {
			c.checkImportEqualsDeclaration(ieStmt)
			nodesProcessedPass1[ieStmt] = true
			nodesProcessedPass2[ieStmt] = true
		} else if importStmt, ok := stmt.(*parser.ImportDeclaration); ok {
			// Add defensive check for nil Source
			if importStmt.Source != nil {
				debugPrintf("// [Checker Pass 1] Processing Import: %s\n", importStmt.Source.Value)
				c.checkImportDeclaration(importStmt)
			} else {
				debugPrintf("// [Checker Pass 1] Skipping Import with nil Source\n")
			}
			nodesProcessedPass1[importStmt] = true
			nodesProcessedPass2[importStmt] = true // Also mark for Pass 2 skip
		} else if exportStmt, ok := stmt.(*parser.ExportNamedDeclaration); ok {
			// Handle exported type declarations (interfaces, type aliases, classes)
			if exportStmt.Declaration != nil {
				if interfaceStmt, ok := exportStmt.Declaration.(*parser.InterfaceDeclaration); ok {
					debugPrintf("// [Checker Pass 1] Processing Exported Interface: %s\n", interfaceStmt.Name.Value)
					c.checkInterfaceDeclaration(interfaceStmt)
					c.processExportDeclaration(interfaceStmt)
					nodesProcessedPass1[interfaceStmt] = true
					nodesProcessedPass2[interfaceStmt] = true
					nodesProcessedPass1[exportStmt] = true
					nodesProcessedPass2[exportStmt] = true
				} else if aliasStmt, ok := exportStmt.Declaration.(*parser.TypeAliasStatement); ok {
					debugPrintf("// [Checker Pass 1] Processing Exported Type Alias: %s\n", aliasStmt.Name.Value)
					c.checkTypeAliasStatement(aliasStmt)
					c.processExportDeclaration(aliasStmt)
					nodesProcessedPass1[aliasStmt] = true
					nodesProcessedPass2[aliasStmt] = true
					nodesProcessedPass1[exportStmt] = true
					nodesProcessedPass2[exportStmt] = true
				} else if classStmt, ok := exportStmt.Declaration.(*parser.ClassDeclaration); ok {
					debugPrintf("// [Checker Pass 1] Processing Exported Class: %s\n", classStmt.Name.Value)
					c.checkClassDeclaration(classStmt)
					c.processExportDeclaration(classStmt)
					nodesProcessedPass1[classStmt] = true
					nodesProcessedPass2[classStmt] = true
					// Mark the export statement itself as processed to prevent double-visiting in Pass 5
					nodesProcessedPass1[exportStmt] = true
					nodesProcessedPass2[exportStmt] = true
				} else if nsStmt, ok := exportStmt.Declaration.(*parser.NamespaceDeclaration); ok {
					debugPrintf("// [Checker Pass 1] Processing Exported Namespace: %s\n", nsStmt.Name.Value)
					c.checkPendingNamespace(nsStmt, true)
					nodesProcessedPass1[nsStmt] = true
					nodesProcessedPass2[nsStmt] = true
					nodesProcessedPass1[exportStmt] = true
					nodesProcessedPass2[exportStmt] = true
				} else if enumDecl := enumOf(exportStmt); enumDecl != nil {
					enums[enumDecl]()
					c.processExportDeclaration(exportStmt.Declaration)
					nodesProcessedPass1[exportStmt.Declaration] = true
					nodesProcessedPass2[exportStmt.Declaration] = true
					nodesProcessedPass1[exportStmt] = true
					nodesProcessedPass2[exportStmt] = true
				}
			}
		} else if classDecl := c.defaultExportedClass(stmt); classDecl != nil {
			// Pass 5 registers the export.
			c.checkDefaultExportedClass(stmt, classDecl)
		} else if exprStmt, ok := stmt.(*parser.ExpressionStatement); ok {
			// Check if this is a class or enum expression wrapped in an expression statement
			if enumDecl, isEnumDecl := exprStmt.Expression.(*parser.EnumDeclaration); isEnumDecl && enumDecl.Name != nil {
				debugPrintf("// [Checker Pass 1] Processing Enum Declaration: %s\n", enumDecl.Name.Value)
				enums[enumDecl]()
				nodesProcessedPass1[exprStmt] = true
				nodesProcessedPass2[exprStmt] = true // Also mark for Pass 2 skip
			} else if classExpr, isClassExpr := exprStmt.Expression.(*parser.ClassExpression); isClassExpr && classExpr.Name != nil && !c.env.HasLocalSymbol(classExpr.Name.Value) {
				debugPrintf("// [Checker Pass 1] Processing Class Expression: %s\n", classExpr.Name.Value)
				// Convert to ClassDeclaration for checking
				classDecl := &parser.ClassDeclaration{
					Token:          classExpr.Token,
					Name:           classExpr.Name,
					TypeParameters: classExpr.TypeParameters,
					SuperClass:     classExpr.SuperClass,
					Body:           classExpr.Body,
					IsAbstract:     classExpr.IsAbstract,
				}
				c.checkClassDeclaration(classDecl)
				nodesProcessedPass1[exprStmt] = true
				nodesProcessedPass2[exprStmt] = true // Also mark for Pass 2 skip
			}
		}
	}
	// Imports of this file itself bind once its own types are declared.
	for _, imp := range c.pendingSelfImports {
		c.bindSelfImport(imp)
	}
	c.pendingSelfImports = nil
	c.wireBasesInProgress()
	c.settleOwnHeritages()
	if c.declaredHook == nil {
		c.settleImportCycle()
	}
	debugPrintf("// --- Checker - Pass 1: Complete ---\n")

	// --- Pass 2: Initial Declarations (Variables & Function Signatures) ---
	debugPrintf("\n// --- Checker - Pass 2: Initial Declarations (Shallow) ---\n")
	c.env = globalEnv // Ensure we are in the global scope

	// First, handle hoisted functions explicitly
	if program.HoistedDeclarations != nil {
		for _, hoisted := range hoistedInSourceOrder(program.HoistedDeclarations) {
			name, hoistedNode := hoisted.name, hoisted.node
			funcLit, _ := hoistedNode.(*parser.FunctionLiteral) // Parser guarantees type
			c.markVoidOnly(funcLit)

			debugPrintf("// [Checker Pass 2] Processing Hoisted Function Signature: %s\n", name)

			// Use the new unified approach for generic function support
			ctx := &FunctionCheckContext{
				FunctionName:            name,
				TypeParameters:          funcLit.TypeParameters, // Support for generic functions
				Parameters:              funcLit.Parameters,
				RestParameter:           funcLit.RestParameter,
				ReturnTypeAnnotation:    funcLit.ReturnTypeAnnotation,
				Body:                    nil, // Don't process body during hoisting
				IsArrow:                 false,
				IsGenerator:             funcLit.IsGenerator, // Detect generator functions during hoisting
				IsAsync:                 funcLit.IsAsync,     // Detect async functions during hoisting
				AllowSelfReference:      false,               // Don't allow self-reference during hoisting
				AllowOverloadCompletion: false,               // Don't check overloads during hoisting
			}

			// Resolve parameters and signature with type parameter support
			initialSignature, _, _, _, _, _ := c.resolveFunctionParameters(ctx)
			if initialSignature == nil { // Handle resolution error
				initialSignature = &types.Signature{ // Default to Any signature on error
					ParameterTypes: make([]types.Type, len(funcLit.Parameters)),
					ReturnType:     types.Any,
				}
				for i := range initialSignature.ParameterTypes {
					initialSignature.ParameterTypes[i] = types.Any
				}
			}

			// For generator functions, defer the Generator wrapping to detailed checking (Pass 3)
			// to ensure proper return type validation within the function body
			if funcLit.IsGenerator {
				debugPrintf("// [Checker Pass 2] Generator function %s - deferring Generator wrapping to Pass 3\n", name)
				// Track this as a generator function for yield* validation
				c.generatorFunctions[name] = true
				// Keep the inner return type for hoisting, Generator wrapping happens in Pass 3
			}

			// Convert signature to ObjectType for storage
			initialObjectType := types.NewFunctionType(initialSignature)
			globalEnv.MarkBindingKind(name, BindingFunction)
			if !globalEnv.Define(name, initialObjectType, false) { // Define with initial (maybe incomplete) signature
				if existingType, found := globalEnv.ResolveType(name); found {
					if ns, isNamespace := existingType.(*types.NamespaceType); isNamespace {
						// The namespace merges with the function (Pass 1
						// declared it first, whatever the source order): its
						// object, which `typeof` may already have captured,
						// becomes callable with the function's signature.
						ns.ValueShape.Materialize()
						ns.ValueShape.CallSignatures = []*types.Signature{initialSignature}
						ns.Instantiated = true
						globalEnv.Update(name, ns.ValueShape)
					} else {
						c.redeclarationReportedByBinder()
					}
				} else {
					c.redeclarationReportedByBinder()
				}
			}
			funcLit.SetComputedType(initialObjectType) // Set initial type on node
			c.inferLater(funcLit, initialObjectType, globalEnv)
			functionsToVisitBody = append(functionsToVisitBody, funcLit)
			nodesProcessedPass2[funcLit] = true // Mark the FuncLit node itself

			// Also mark the wrapping ExpressionStatement (if any)
			for _, stmt := range program.Statements {
				if es, ok := stmt.(*parser.ExpressionStatement); ok && es.Expression == funcLit {
					nodesProcessedPass2[es] = true
					break
				}
			}
			if checkerDebug {
				debugPrintf("// [Checker Pass 2] Defined hoisted func '%s' with initial type: %s\n", name, initialSignature.String())
			}
		}
	}

	// Now, iterate through remaining statements for variables and non-hoisted functions
	for _, stmt := range program.Statements {
		if nodesProcessedPass1[stmt] || nodesProcessedPass2[stmt] { // Skip if already handled
			continue
		}

		switch node := stmt.(type) {
		case *parser.FunctionSignature:
			debugPrintf("// [Checker Pass 2] Processing Function Signature: %s\n", node.Name)
			c.processFunctionSignature(node)
			nodesProcessedPass2[stmt] = true
			continue

		case *parser.ExpressionStatement:
			// --- NEW: Handle FunctionSignature expressions during Pass 2 ---
			if sigExpr, ok := node.Expression.(*parser.FunctionSignature); ok {
				debugPrintf("// [Checker Pass 2] Processing Function Signature: %s\n", sigExpr.Name)
				c.processFunctionSignature(sigExpr)
				nodesProcessedPass2[stmt] = true // Mark as processed
				continue
			}
			// Skip other expression statements for now
			debugPrintf("// [Checker Pass 2] Skipping ExpressionStatement (not function signature)\n")

		case *parser.LetStatement, *parser.ConstStatement, *parser.VarStatement:
			// Process all declarations in the statement
			declarations, stmtType, isConst := varLikeDeclarationParts(node)
			functionsToVisitBody = append(functionsToVisitBody,
				c.hoistVarLikeDeclarationsPass2(declarations, stmtType, isConst, isAmbientVarLike(node), globalEnv, nodesProcessedPass2)...)
			nodesProcessedPass2[stmt] = true // Mark the Let/Const/Var statement itself

		case *parser.ExportDefaultDeclaration:
			c.hoistOverloads([]parser.Statement{node}, globalEnv)

		case *parser.ExportNamedDeclaration:
			// Exported var/let/const declarations need the same forward-reference
			// hoisting as bare ones (case above): a top-level function that
			// forward-references `export var/let/const X` declared later in the
			// file must see X's name here, in Pass 2, before Pass 3 checks
			// function bodies - otherwise it's a spurious "Cannot find name" even
			// though the identical, non-exported declaration works fine. Pass 5
			// finishes the job (see the ExportNamedDeclaration handling there):
			// it checks the initializer and registers the export.
			// `export declare function f(...)` is ambient and exists from the
			// start, like the unexported form handled above.
			if sig := exportedAmbientSignature(node, c.inDeclarationFile()); sig != nil {
				c.processFunctionSignature(sig)
				if c.hoistedSignatures == nil {
					c.hoistedSignatures = map[*parser.FunctionSignature]bool{}
				}
				c.hoistedSignatures[sig] = true
			}
			c.hoistOverloads([]parser.Statement{node}, globalEnv)
			if node.Declaration != nil {
				declarations, stmtType, isConst := varLikeDeclarationParts(node.Declaration)
				if stmtType != "" {
					functionsToVisitBody = append(functionsToVisitBody,
						c.hoistVarLikeDeclarationsPass2(declarations, stmtType, isConst, isAmbientVarLike(node.Declaration), globalEnv, nodesProcessedPass2)...)
					nodesProcessedPass2[stmt] = true
				}
			}

		default:
			// Skip other statement types (e.g., ExpressionStatement) in this pass
			debugPrintf("// [Checker Pass 2] Skipping statement type %T\n", node)
		}
	}
	debugPrintf("// --- Checker - Pass 2: Complete ---\n")
	c.resolveDeferredTypeofMembers(false)
	c.settleHoistedQueries(globalEnv, program.Statements)

	// Var bindings nested in top-level blocks/loops/try are script-scoped too.
	c.hoistVarNames(globalEnv, program.Statements)

	// A module checked ahead of its turn, for a module it imports that
	// imports it back, stops here with its declarations in place until the
	// loader reaches it (see modules.DeclareModule).
	if hook := c.declaredHook; hook != nil {
		c.declaredHook = nil
		globalEnv.inferPending = c.inferPendingFromPeer
		hook()
		globalEnv.inferPending = nil
		c.RefreshEarlyImports()
		c.SettleHeritages(modules.ForceAll)
	}

	c.wireDeferredClassBases()

	// --- Pass 2.5: Process deferred class method bodies ---
	// Now that function signatures are hoisted (Pass 2), check class method bodies
	// that were deferred during Pass 1. This ensures type predicate functions and
	// other hoisted functions are available for narrowing in class methods.
	c.deferMethodBodies = false
	c.settleAllDefaults()
	if len(c.lateReturns) > 0 {
		// Queries of functions whose return types are inferred.
		c.resolveDeferredTypeofMembers(false)
		c.settleHoistedQueries(globalEnv, program.Statements)
	}
	if len(c.deferredMethodBodies) > 0 {
		debugPrintf("\n// --- Checker - Pass 2.5: Deferred Class Method Body Checking ---\n")
		for _, deferred := range c.deferredMethodBodies {
			debugPrintf("// [Checker Pass 2.5] Checking method bodies for class '%s'\n", deferred.className)
			if deferred.run == nil && c.awaitingBase[deferred.instanceType] {
				// Its base is wired after Pass 3 (wireDeferredClassBases).
				c.postponedMethodBodies = append(c.postponedMethodBodies, deferred)
				continue
			}
			c.runDeferredMethodBody(deferred)
		}
		c.env = globalEnv
		c.deferredMethodBodies = nil
		debugPrintf("// --- Checker - Pass 2.5: Complete ---\n")
	}
	for _, bind := range c.lateAliases {
		bind()
	}
	c.lateAliases = nil

	// --- Pass 3: Function Body Analysis & Type Refinement ---
	debugPrintf("\n// --- Checker - Pass 3: Function Body Analysis ---\n")
	c.env = globalEnv // Ensure we start in the global scope for lookups inside functions
	for _, funcLit := range functionsToVisitBody {
		funcNameForLog := "<anonymous_or_assigned>"
		if funcLit.Name != nil {
			funcNameForLog = funcLit.Name.Value
		}
		debugPrintf("// [Checker Pass 3] Visiting body of func: %s (%p)\n", funcNameForLog, funcLit)

		// Get the initial ObjectType determined in Pass 2
		initialType := funcLit.GetComputedType()
		funcObjectType, ok := initialType.(*types.ObjectType)
		if !ok || funcObjectType == nil || !funcObjectType.IsCallable() {
			debugPrintf("// [Checker Pass 3] ERROR: Could not get initial ObjectType for %s\n", funcNameForLog)
			// Maybe try resolving again? Or skip? Let's skip for now.
			c.addError(funcLit, fmt.Sprintf("internal checker error: failed to retrieve initial signature for %s", funcNameForLog))
			continue
		}

		// Get the first call signature
		if len(funcObjectType.CallSigs()) == 0 {
			debugPrintf("// [Checker Pass 3] ERROR: ObjectType has no call signatures for %s\n", funcNameForLog)
			c.addError(funcLit, fmt.Sprintf("internal checker error: function has no call signatures for %s", funcNameForLog))
			continue
		}

		funcSignature := funcObjectType.CallSigs()[0]
		if funcLit.ReturnTypeAnnotation == nil && c.inferredEarly[funcSignature] {
			own := *funcSignature
			own.ReturnType = nil
			funcSignature = &own
		}

		// Save outer context & Set context for body check
		outerExpectedReturnType := c.currentExpectedReturnType
		outerInferredReturnTypes := c.currentInferredReturnTypes
		outerInferredYieldTypes := c.currentInferredYieldTypes
		outerThisType := c.currentThisType
		outerInAsyncFunction := c.inAsyncFunction
		outerInGeneratorFunction := c.inGeneratorFunction
		outerLoopDepth := c.loopDepth
		outerSwitchDepth := c.switchDepth
		outerActiveLabels := c.activeLabels

		c.currentExpectedReturnType = funcSignature.ReturnType // Use return type from initial signature
		outerGeneratorAnnotation := c.currentGeneratorAnnotation
		c.currentGeneratorAnnotation = nil
		if funcLit.IsGenerator {
			// A generator's body returns TReturn of its annotation.
			c.checkGeneratorAnnotation(funcLit.ReturnTypeAnnotation, funcSignature.ReturnType, funcLit.IsAsync)
			c.currentGeneratorAnnotation = funcSignature.ReturnType
			c.currentExpectedReturnType = generatorBodyReturnType(funcSignature.ReturnType)
		}
		defer c.enterConditionScope(funcLit.Parameters, funcLit.Body)()
		defer c.enterPredicateSite(funcLit.Parameters, funcLit.Body, funcLit.ReturnTypeAnnotation == nil && !funcLit.IsAsync && !funcLit.IsGenerator)()
		c.currentInferredReturnTypes = nil
		c.currentInferredYieldTypes = []types.Type{} // Always collect yield types for generators
		c.inAsyncFunction = funcLit.IsAsync
		c.inGeneratorFunction = funcLit.IsGenerator
		outerNextTyped := c.generatorNextTyped
		c.generatorNextTyped = funcLit.ReturnTypeAnnotation != nil
		defer func() { c.generatorNextTyped = outerNextTyped }()
		outerCrossTargets := c.crossFunctionTargets
		c.crossFunctionTargets = outerCrossTargets || outerLoopDepth > 0 || c.switchDepth > 0 || len(c.activeLabels) > 0
		c.loopDepth = 0
		c.switchDepth = 0
		c.activeLabels = make(map[string]bool)
		c.functionNestingDepth++
		c.nonArrowFunctionDepth++
		outerInArrow := c.innermostFunctionIsArrow
		c.innermostFunctionIsArrow = false
		outerFunctionName := c.functionName
		c.functionName = ""
		if funcLit.Name != nil {
			c.functionName = funcLit.Name.Value
		}

		if c.currentExpectedReturnType == nil {
			c.currentInferredReturnTypes = []types.Type{} // Allocate only if inference needed
		}

		// Handle explicit 'this' parameter
		if len(funcLit.Parameters) > 0 && funcLit.Parameters[0].IsThis {
			// Set the 'this' context from the first parameter's type
			if thisType := funcLit.Parameters[0].ComputedType; thisType != nil {
				c.currentThisType = thisType
				if checkerDebug {
					debugPrintf("// [Checker Pass 3] Setting this type from explicit parameter: %s\n", c.currentThisType.String())
				}
			} else {
				// Should not happen if resolution worked correctly
				c.currentThisType = types.Any
			}
		} else {
			// No explicit 'this' parameter - set to 'any' for top-level functions
			c.currentThisType = types.Any
			c.implicitAnyThis = true
			if t := c.jsFuncThis[funcLit]; t != nil {
				c.currentThisType = t
				c.implicitAnyThis = false
			}
			debugPrintf("// [Checker Pass 3] No explicit this parameter, setting this to any for potential constructor function\n")
		}

		// Create function's inner scope & define parameters
		originalEnv := c.env

		// Create type parameter environment first if this is a generic function
		var typeParamEnv *Environment = originalEnv
		if len(funcLit.TypeParameters) > 0 {
			// Create a new environment that includes type parameters
			typeParamEnv = NewEnclosedEnvironment(originalEnv)

			// Extract existing type parameters from the hoisted signature
			typeParamsFromSignature := c.extractTypeParametersFromSignature(funcSignature)

			// Define each type parameter in the environment using the original instances
			for i, typeParamNode := range funcLit.TypeParameters {
				var typeParam *types.TypeParameter

				// Find the matching type parameter from the signature
				if i < len(typeParamsFromSignature) {
					typeParam = typeParamsFromSignature[i]
				} else {
					// Fallback: create new one (shouldn't happen if hoisting worked correctly)
					typeParam = &types.TypeParameter{
						Name:       typeParamNode.Name.Value,
						Const:      typeParamNode.IsConst,
						In:         typeParamNode.IsIn,
						Out:        typeParamNode.IsOut,
						Constraint: types.Any,
						Default:    nil, // Fallback case - no default
						Index:      i,
					}
					debugPrintf("// [Checker Pass 3] WARNING: Had to create new type parameter '%s'\n", typeParam.Name)
				}

				// Define it in the environment
				// Check if it already exists to avoid false duplicates during multiple processing
				if existing, exists := typeParamEnv.ResolveTypeParameter(typeParam.Name); exists {
					// Already defined, reuse the existing one
					typeParamNode.SetComputedType(&types.TypeParameterType{Parameter: existing})
				} else if !typeParamEnv.DefineTypeParameter(typeParam.Name, typeParam) {
					c.redeclarationReportedByBinder()
				} else {
					// Successfully defined, set computed type on the AST node
					typeParamNode.SetComputedType(&types.TypeParameterType{Parameter: typeParam})
				}

				debugPrintf("// [Checker Pass 3] Defined type parameter '%s' for body checking (reused from hoisting)\n", typeParam.Name)
			}
		}

		funcEnv := NewFunctionEnvironment(typeParamEnv)
		c.env = funcEnv
		// Define parameters using the initial signature
		sigIdx := 0
		for _, paramNode := range funcLit.Parameters {
			if paramNode.IsThis {
				continue // not in the signature, and not a binding
			}
			if sigIdx < len(funcSignature.ParameterTypes) {
				paramType := funcSignature.ParameterTypes[sigIdx]
				sigIdx++
				if !funcEnv.Define(paramNode.Name.Value, c.parameterBindingType(paramNode, paramType), false) {
					c.redeclarationReportedByBinder()
				}
				paramNode.ComputedType = paramType // Set type on parameter node
			} else {
				debugPrintf("// [Checker Pass 3] ERROR: Param count mismatch for func '%s'\n", funcNameForLog)
			}
		}

		// --- NEW: Define rest parameter if present ---
		if funcLit.RestParameter != nil && funcSignature.RestParameterType != nil {
			// Check if it's a simple identifier or destructuring pattern
			if funcLit.RestParameter.Name != nil {
				// Simple rest parameter like ...args
				if !funcEnv.Define(funcLit.RestParameter.Name.Value, funcSignature.RestParameterType, false) {
					c.redeclarationReportedByBinder()
				}
				if checkerDebug {
					debugPrintf("// [Checker Pass 3] Defined rest parameter '%s' with type: %s\n", funcLit.RestParameter.Name.Value, funcSignature.RestParameterType.String())
				}
			} else if funcLit.RestParameter.Pattern != nil {
				// Destructuring rest parameter like ...[x, y] or ...{a, b}
				c.bindRestPattern(funcLit.RestParameter, funcSignature.RestParameterType, funcLit.Body)
			}
			// Set computed type on the RestParameter node itself
			funcLit.RestParameter.ComputedType = funcSignature.RestParameterType
		}
		// --- END NEW ---

		// Check parameter default values against the declared types.
		c.checkParameterDefaults(&FunctionCheckContext{Parameters: funcLit.Parameters, Body: funcLit.Body}, funcSignature.ParameterTypes)

		// Define function itself within its scope for recursion (using initial signature)
		if funcLit.Name != nil {
			self := types.Type(funcObjectType)
			if len(globalEnv.GetPendingOverloads(funcLit.Name.Value)) > 0 {
				self, _, _ = globalEnv.Resolve(funcLit.Name.Value) // its overloads
			}
			funcEnv.Define(funcLit.Name.Value, self, false) // Ignore error if already defined (e.g. hoisted)
		}

		// Visit Body
		c.validateParamListBasic(funcLit.Parameters)
		c.noteImplicitAnyParameters(&FunctionCheckContext{Parameters: funcLit.Parameters, RestParameter: funcLit.RestParameter})
		c.hoistFunctionBodyVars(funcLit.Body)
		leaveSelfCalls := c.enterSelfCalls(c.functionName, funcLit.Parameters, funcLit.Body, funcLit.IsAsync)
		c.visitFunctionBody(funcLit.Body) // Use funcEnv implicitly
		returnsItself := c.selfCalls.returned
		leaveSelfCalls()
		c.checkMissingReturn(funcLit.ReturnTypeAnnotation, funcSignature.ReturnType, funcLit.Body, funcLit.IsAsync, funcLit.IsGenerator)

		// Determine Final ACTUAL Return Type
		var actualReturnType types.Type
		if funcSignature.ReturnType != nil { // Annotation existed
			actualReturnType = funcSignature.ReturnType
		} else { // No annotation, infer
			if len(c.currentInferredReturnTypes) == 0 {
				actualReturnType = types.Void // Functions with no return statements have void return type
				// A function expression whose body cannot complete returns
				// never; a declaration still returns void (see inferBodyReturnType).
				if (returnsItself || !c.voidOnlyFunctions[funcLit]) && !funcLit.IsGenerator && !c.endReachable(funcLit.Body) {
					actualReturnType = types.Never
				}
			} else {
				c.readJoined(c.currentInferredReturnTypes...)
				actualReturnType = c.returnTypeOfReturns(c.currentInferredReturnTypes, funcLit.Body)
			}
			if checkerDebug {
				debugPrintf("// [Checker Pass 3] Inferred return type for '%s': %s\n", funcNameForLog, actualReturnType.String())
			}
		}
		c.checkImplicitReturns(functionErrorNode(funcLit), funcLit.ReturnTypeAnnotation, funcSignature.ReturnType, actualReturnType, funcLit.Body, funcLit.IsAsync, funcLit.IsGenerator)

		// Handle async generator functions (both flags) first
		if funcLit.IsGenerator && funcSignature.ReturnType != nil {
			// The annotation is the generator's type already.
		} else if funcLit.IsAsync && funcLit.IsGenerator {
			debugPrintf("// [Checker Pass 3] Async generator function detected, wrapping return type in AsyncGenerator\n")
			asyncGeneratorType := c.createAsyncGeneratorType(actualReturnType, c.currentInferredYieldTypes)
			actualReturnType = asyncGeneratorType
			if checkerDebug {
				debugPrintf("// [Checker Pass 3] Wrapped return type: %s\n", actualReturnType.String())
			}
		} else if funcLit.IsGenerator {
			// For generator functions, wrap the return type in Generator<T, TReturn, TNext>
			debugPrintf("// [Checker Pass 3] Generator function detected, wrapping return type in Generator\n")
			generatorType := c.createGeneratorType(actualReturnType, c.currentInferredYieldTypes)
			actualReturnType = generatorType
			if checkerDebug {
				debugPrintf("// [Checker Pass 3] Wrapped return type: %s\n", actualReturnType.String())
			}
		} else if funcLit.IsAsync {
			// For async functions, wrap the return type in Promise<T>
			// But skip wrapping if the annotated type is already Promise<T>
			alreadyPromise := false
			if instType, ok := actualReturnType.(*types.InstantiatedType); ok {
				if instType.Generic != nil && instType.Generic.Name == "Promise" {
					alreadyPromise = true
				}
			}
			if !alreadyPromise {
				debugPrintf("// [Checker Pass 3] Async function detected, wrapping return type in Promise\n")
				innerType := actualReturnType
				if innerType == nil {
					innerType = types.Void
				}
				promiseType := c.createPromiseType(c.getAwaitedType(innerType))
				actualReturnType = promiseType
				if checkerDebug {
					debugPrintf("// [Checker Pass 3] Wrapped return type: %s\n", actualReturnType.String())
				}
			}
		}

		// Create the FINAL ObjectType with updated signature
		finalSignature := &types.Signature{
			TypeParameters:    funcSignature.TypeParameters,
			ThisType:          funcSignature.ThisType,
			ParameterNames:    funcSignature.ParameterNames,
			ParameterTypes:    funcSignature.ParameterTypes,
			ReturnType:        c.withPredicate(actualReturnType),
			OptionalParams:    funcSignature.OptionalParams,
			IsVariadic:        funcSignature.IsVariadic,        // Add variadic info
			RestParameterType: funcSignature.RestParameterType, // Add rest parameter type
		}
		finalFuncType := types.NewFunctionType(finalSignature)

		// *** Update Environment & Node ***
		// Update the function's type in the *outer* (global) environment
		// A function expression initializing a variable updates the
		// variable; a hoisted declaration updates its own name.
		targetName := ""
		if varName, isInit := c.funcLitVariables[funcLit]; isInit {
			targetName = varName
		} else if funcLit.Name != nil {
			targetName = funcLit.Name.Value
		}

		if targetName != "" {
			if ns, isNS := globalEnv.typeAliases[targetName].(*types.NamespaceType); isNS && funcLit.Name != nil {
				// A function merged with a namespace is the namespace's
				// object with the function's final signature.
				if prev, _, ok := globalEnv.Resolve(targetName); ok && prev == types.Type(ns.ValueShape) {
					ns.ValueShape.CallSignatures = finalFuncType.CallSigs()
					finalFuncType = ns.ValueShape
				}
			}
			if !globalEnv.Update(targetName, finalFuncType) {
				debugPrintf("// [Checker Pass 3] WARNING: Failed global env update for '%s'\n", targetName)
			} else {
				if checkerDebug {
					debugPrintf("// [Checker Pass 3] Updated global env for '%s' to final type: %s\n", targetName, finalFuncType.String())
				}
			}

			// --- NEW: Check for overload completion ---
			if len(globalEnv.GetPendingOverloads(targetName)) > 0 {
				debugPrintf("// [Checker Pass 3] Found pending overloads for '%s', completing overloaded function\n", targetName)
				// Use unified ObjectType directly
				c.completeOverloadedFunction(targetName, finalFuncType)
			}
			// --- END NEW ---
		} else {
			debugPrintf("// [Checker Pass 3] Skipping global env update for anonymous/assigned func %p\n", funcLit)
		}

		// ALWAYS set the final computed type on the FunctionLiteral node itself
		if checkerDebug {
			debugPrintf("// [Checker Pass 3] SETTING final computed type on node %p for '%s': %s\n", funcLit, funcNameForLog, finalFuncType.String())
		}
		funcLit.SetComputedType(finalFuncType)

		// Restore outer environment and context
		c.env = originalEnv
		c.currentGeneratorAnnotation = outerGeneratorAnnotation
		c.currentExpectedReturnType = outerExpectedReturnType
		c.currentInferredReturnTypes = outerInferredReturnTypes
		c.currentInferredYieldTypes = outerInferredYieldTypes
		c.currentThisType = outerThisType
		c.implicitAnyThis = false
		c.inAsyncFunction = outerInAsyncFunction
		c.inGeneratorFunction = outerInGeneratorFunction
		c.loopDepth = outerLoopDepth
		c.crossFunctionTargets = outerCrossTargets
		c.switchDepth = outerSwitchDepth
		c.activeLabels = outerActiveLabels
		c.functionNestingDepth--
		c.nonArrowFunctionDepth--
		c.functionName = outerFunctionName
		c.innermostFunctionIsArrow = outerInArrow
	}
	debugPrintf("// --- Checker - Pass 3: Complete ---\n")
	c.resolveDeferredTypeofMembers(true)
	c.runPostponedMethodBodies(globalEnv, false)

	// --- Pass 3.5: Check deferred computed key expressions ---
	// These are computed property keys from class/interface bodies that were deferred
	// so that const/let declarations earlier in the file are already in scope.
	if len(c.deferredComputedKeyChecks) > 0 {
		savedEnv := c.env
		savedCtx := c.currentClassContext
		for _, check := range c.deferredComputedKeyChecks {
			c.env = check.env
			c.currentClassContext = check.classCtx
			c.markContextualYield(check.expr)
			savedThis := c.currentThisType
			if t := check.thisType(); t != nil {
				c.currentThisType = t
			}
			savedTypeOnly := c.typeOnlyUseAllowed
			c.typeOnlyUseAllowed = check.typeOnlyOK
			if check.typeContext {
				c.deferredContextDepth++
			}
			c.forbiddenTypeParams = check.ownTypeParams
			c.visitComputedName(check.expr)
			c.forbiddenTypeParams = nil
			if check.typeContext {
				c.deferredContextDepth--
			}
			c.typeOnlyUseAllowed = savedTypeOnly
			c.reportClassUseInOwnComputedName(check.expr, check.className)
			c.currentThisType = savedThis
			if check.typeLiteral {
				continue
			}
			c.validateComputedPropertyNameType(check.expr, check.expr)
			if check.propertyKey != nil {
				c.checkClassPropertyComputedName(check.propertyKey)
			}
			c.reportThisInComputedName(check.expr)
		}
		c.currentClassContext = savedCtx
		c.env = savedEnv
		c.deferredComputedKeyChecks = nil
	}
	c.computedKeysChecked = true

	// --- Pass 4: Resolve forward references ---
	debugPrintf("\n// --- Checker - Pass 4: Resolve Forward References ---\n")
	c.resolveForwardReferences()

	// --- Pass 4.5: Check decorator types (after all declarations are in scope) ---
	c.checkAllDecorators(program)
	c.checkExternalEmitHelpers(program)
	c.checkTopLevelAwaitUsing(program)

	// --- Pass 5: Final Check of Remaining Statements & Initializers ---
	debugPrintf("\n// --- Checker - Pass 5: Final Checks & Remaining Statements ---\n")
	c.env = globalEnv // Ensure global scope
	flow := c.newFlowNarrowState()
	for _, stmt := range program.Statements {
		// An ExportNamedDeclaration wrapping a Let/Const/Var whose name was
		// hoisted in Pass 2 (see the ExportNamedDeclaration case there) still
		// needs its initializer checked and its export registered - but it
		// must NOT be visited generically like other exports (the default
		// case below, via checkExportNamedDeclaration): that re-runs
		// Environment.Define for a name already defined in Pass 2, which
		// fails and reports a bogus "already declared" error for let/const.
		if exportStmt, ok := stmt.(*parser.ExportNamedDeclaration); ok && nodesProcessedPass2[stmt] {
			varName, _, _, isVarLike := exportedVarLikeDeclarationParts(exportStmt)
			if isVarLike {
				if varName != nil {
					declarations, stmtType, _ := varLikeDeclarationParts(exportStmt.Declaration)
					c.checkTopLevelVarLikeDeclarators(declarations, stmtType == "Var", globalEnv, flow)
				} else {
					flow.invalidateAll()
				}
				c.processExportDeclaration(exportStmt.Declaration)
				continue
			}
		}

		// Skip nodes processed in initial passes OR function literals visited in Pass 3
		if nodesProcessedPass1[stmt] || nodesProcessedPass2[stmt] {
			// Special check: If it's a Let/Const whose VALUE was a FunctionLiteral,
			// we marked the STATEMENT in Pass 2, but we still need to check its initializer assignability here.
			needsInitializerCheck := false
			if declarations, stmtType, _ := varLikeDeclarationParts(stmt); declarations != nil {
				for _, d := range declarations {
					if _, isFn := d.Value.(*parser.FunctionLiteral); (!isFn || d.TypeAnnotation != nil) && d.Value != nil {
						needsInitializerCheck = true
					}
				}
				// Every `var` declarator takes part in the redeclaration check
				// (TS2403), initializer or not.
				if stmtType == "Var" {
					needsInitializerCheck = true
				}
			}

			if !needsInitializerCheck {
				debugPrintf("// [Checker Pass 5] Skipping already processed/visited node: %T\n", stmt)
				flow.dropAssignedIn(stmt)
				continue
			} else {
				debugPrintf("// [Checker Pass 5] Re-visiting Let/Const/Var for initializer check: %T\n", stmt)
			}
		}

		debugPrintf("// [Checker Pass 5] Visiting node: %T\n", stmt)

		// Re-visit Let/Const/Var to check initializers OR visit other statements like ExpressionStatement
		switch node := stmt.(type) {
		case *parser.LetStatement, *parser.ConstStatement, *parser.VarStatement:
			// This block now ONLY handles checking non-function initializers
			declarations, stmtType, _ := varLikeDeclarationParts(node)
			c.checkTopLevelVarLikeDeclarators(declarations, stmtType == "Var", globalEnv, flow)

		case *parser.ExpressionStatement:
			flow.observeExpressionStatement(c, node)

			// Special handling for FunctionSignature expressions
			if sigExpr, ok := node.Expression.(*parser.FunctionSignature); ok {
				c.processFunctionSignature(sigExpr)
			}

		// TODO: Handle other top-level statement types if necessary
		default:
			flow.dropAssignedIn(node)
			debugPrintf("// [Checker Pass 5] Visiting unhandled statement type %T\n", node)
			c.visit(node) // Fallback visit? Might be unnecessary
		}
	}
	debugPrintf("// --- Checker - Pass 5: Complete ---\n")
	c.runPostponedMethodBodies(globalEnv, true)

	for _, decl := range c.implicitExports() {
		c.processExportDeclaration(decl)
	}

	c.runDeferredHeritageChecks()
	c.checkUsingInitializers(program)

	// Emit TS2304/TS2552 for typeof expressions with identifiers that were never resolved
	for i, node := range c.unresolvedTypeofNodes {
		// A block-scoped name declared later in its scope is in scope for the
		// type query, so resolve where the query was written.
		scope := globalEnv
		if i < len(c.unresolvedTypeofEnvs) && c.unresolvedTypeofEnvs[i] != nil {
			scope = c.unresolvedTypeofEnvs[i]
		}
		if _, _, found := scope.Resolve(node.Identifier); !found {
			if i < len(c.unresolvedTypeofTypeOnly) && c.unresolvedTypeofTypeOnly[i] {
				c.addErrorWithCode(node, "TS2693", fmt.Sprintf("'%s' only refers to a type, but is being used as a value here.", node.Identifier))
				continue
			}
			c.addCannotFindNameError(node, scope, node.Identifier)
		}
	}
	c.unresolvedTypeofNodes = nil
	c.unresolvedTypeofTypeOnly = nil
	c.unresolvedTypeofEnvs = nil

	// Relation checks that need every declaration resolved (class members vs
	// their base class, whose `typeof` annotations are only resolved in Pass 5).
	c.runDeferredRelationChecks()

	// Emit TS2391 for any function overload signatures that never got an implementation
	for _, sigs := range globalEnv.GetAllPendingOverloads() {
		for _, sig := range sigs {
			c.reportMissingImplementation(program.Statements, sig)
		}
	}

	// TS2454: definite assignment analysis. Runs last so every declarator's
	// ComputedType has been resolved by the passes above.
	c.checkDefiniteAssignment(program)
	c.checkParameterReferences(program)
	c.checkSyntacticTruthiness(program)

	c.checkCircularTypeParameterConstraints(program)
	c.checkExternalModuleExports(program)
	c.reportImplicitAnyParameters()
	c.checkUnusedNames(program)

	c.applyModuleAugmentations()
	c.publishUMDGlobals(program)
	c.publishCommonJSExports()
	c.applyCommentDirectives()
	return c.errors
}

// resolveForwardReferences resolves typeof forward references after variables have been defined
func (c *Checker) resolveForwardReferences() {
	debugPrintf("// [Checker resolveForwardReferences] Starting forward reference resolution\n")

	// Walk through all type aliases and resolve any TypeofType forward references
	// We need to iterate through the environment to find type aliases
	c.resolveTypeofForwardReferences(c.env)

	// After resolving type aliases, we need to update any variable types that reference resolved aliases
	c.updateVariableTypesAfterAliasResolution(c.env)
}

// resolveTypeofForwardReferences recursively resolves typeof forward references in the environment
func (c *Checker) resolveTypeofForwardReferences(env *Environment) {
	// We need to resolve TypeofType instances in type aliases
	// This requires walking through the environment's type aliases and replacing TypeofType with actual types

	// Since we can't easily iterate through environment internals,
	// let's use a visitor pattern to find and resolve TypeofType instances
	c.resolveTypeofInEnvironment(env)
}

// resolveTypeofInEnvironment resolves typeof types in the given environment
func (c *Checker) resolveTypeofInEnvironment(env *Environment) {
	debugPrintf("// [Checker resolveTypeofInEnvironment] Starting typeof resolution\n")

	// Get all type aliases from the environment
	aliases := env.GetAllTypeAliases()
	if checkerDebug {
		debugPrintf("// [Checker resolveTypeofInEnvironment] Found %d type aliases to check\n", len(aliases))
	}

	// For each type alias, check if it contains TypeofType and resolve it
	for name, aliasType := range aliases {
		debugPrintf("// [Checker resolveTypeofInEnvironment] Checking alias '%s': %T\n", name, aliasType)

		// Recursively resolve any TypeofType instances in the alias
		resolvedType := c.resolveTypeofInType(aliasType)
		if resolvedType != aliasType {
			if checkerDebug {
				debugPrintf("// [Checker resolveTypeofInEnvironment] Updated alias '%s' from %s to %s\n",
					name, aliasType.String(), resolvedType.String())
			}
			env.DefineTypeAlias(name, resolvedType)
		}
	}
}

// resolveTypeofInType recursively resolves TypeofType instances in a type
func (c *Checker) resolveTypeofInType(t types.Type) types.Type {
	if t == nil {
		return nil
	}

	switch typ := t.(type) {
	case *types.TypeofType:
		// Try to resolve the typeof type
		return c.resolveTypeofTypeIfNeeded(typ)

	case *types.ConditionalType:
		if resumed, ok := c.resumeDistribution(typ, c.resolveTypeofInType); ok {
			return resumed
		}
		// Recursively resolve in conditional type components
		resolvedCheckType := c.resolveTypeofInType(typ.CheckType)
		resolvedExtendsType := c.resolveTypeofInType(typ.ExtendsType)
		resolvedTrueType := c.resolveTypeofInType(typ.TrueType)
		resolvedFalseType := c.resolveTypeofInType(typ.FalseType)

		// If any component changed, re-evaluate the conditional type
		if resolvedCheckType != typ.CheckType || resolvedExtendsType != typ.ExtendsType ||
			resolvedTrueType != typ.TrueType || resolvedFalseType != typ.FalseType {
			debugPrintf("// [resolveTypeofInType] Re-evaluating conditional type after typeof resolution\n")
			// Re-evaluate the conditional type with resolved typeof types;
			// it stays a conditional while it cannot be decided yet.
			if resolved := c.computeInstantiated(typ, resolvedCheckType, resolvedExtendsType, resolvedTrueType, resolvedFalseType); resolved != nil {
				return resolved
			}
			return &types.ConditionalType{CheckType: resolvedCheckType, ExtendsType: resolvedExtendsType, TrueType: resolvedTrueType, FalseType: resolvedFalseType}
		}

	case *types.KeyofType:
		if _, deferred := typ.OperandType.(*types.TypeofType); deferred {
			if resolved := c.resolveTypeofInType(typ.OperandType); resolved != typ.OperandType {
				if _, still := resolved.(*types.TypeofType); !still && resolved != types.Any {
					// In place too: signatures resolved before C was
					// declared hold this KeyofType. (any is C read before
					// its initializer was checked: not final yet.)
					typ.OperandType = resolved
					return c.computeKeyofType(resolved)
				}
			}
		}

	case *types.IndexedAccessType:
		// `ReturnType<(typeof actions)[keyof typeof actions]>`
		return c.resolveDeferredTypeofIndex(typ, false)

	case *types.ArrayType:
		resolvedElementType := c.resolveTypeofInType(typ.ElementType)
		if resolvedElementType != typ.ElementType {
			return &types.ArrayType{ElementType: resolvedElementType}
		}

	case *types.UnionType:
		changed := false
		resolvedTypes := make([]types.Type, len(typ.Types))
		for i, memberType := range typ.Types {
			resolved := c.resolveTypeofInType(memberType)
			resolvedTypes[i] = resolved
			if resolved != memberType {
				changed = true
			}
		}
		if changed {
			return types.NewUnionType(resolvedTypes...)
		}

	case *types.InstantiatedType:
		args := make([]types.Type, len(typ.TypeArguments))
		for i, arg := range typ.TypeArguments {
			args[i] = c.resolveTypeofInType(arg)
		}
		if !slices.Equal(args, typ.TypeArguments) {
			return types.NewInstantiatedType(typ.Generic, args)
		}

		// Add more cases as needed for other composite types
	}

	// Return the original type if no TypeofType was found
	return t
}

// containsUnresolvedTypeofType checks if a type contains unresolved TypeofType instances
func (c *Checker) containsUnresolvedTypeofType(t types.Type) bool {
	if t == nil {
		return false
	}

	switch typ := t.(type) {
	case *types.TypeofType:
		// Check if this typeof can be resolved right now
		resolvedType := c.resolveTypeofTypeIfNeeded(typ)
		// If it's still a TypeofType, it's unresolved
		_, stillUnresolved := resolvedType.(*types.TypeofType)
		return stillUnresolved

	case *types.ConditionalType:
		// Check recursively in conditional type components
		return c.containsUnresolvedTypeofType(typ.CheckType) ||
			c.containsUnresolvedTypeofType(typ.ExtendsType) ||
			c.containsUnresolvedTypeofType(typ.TrueType) ||
			c.containsUnresolvedTypeofType(typ.FalseType)

	case *types.IndexedAccessType:
		return c.containsUnresolvedTypeofType(typ.ObjectType)

	case *types.ArrayType:
		return c.containsUnresolvedTypeofType(typ.ElementType)

	case *types.UnionType:
		for _, memberType := range typ.Types {
			if c.containsUnresolvedTypeofType(memberType) {
				return true
			}
		}

	case *types.InstantiatedType:
		return slices.ContainsFunc(typ.TypeArguments, c.containsUnresolvedTypeofType)

		// Add more cases as needed for other composite types
	}

	return false
}

// updateVariableTypesAfterAliasResolution updates variable types that reference resolved type aliases
func (c *Checker) updateVariableTypesAfterAliasResolution(env *Environment) {
	debugPrintf("// [Checker updateVariableTypesAfterAliasResolution] Starting variable type updates\n")

	// Get all variables from the environment
	variables := env.GetAllVariables()
	if checkerDebug {
		debugPrintf("// [Checker updateVariableTypesAfterAliasResolution] Found %d variables to check\n", len(variables))
	}

	// For each variable, check if its type needs to be updated
	for name, symbolInfo := range variables {
		debugPrintf("// [Checker updateVariableTypesAfterAliasResolution] Checking variable '%s': %T\n", name, symbolInfo.Type)

		// Check if the variable's type contains unresolved conditional types or type aliases
		updatedType := c.resolveTypeofInType(symbolInfo.Type)
		if updatedType != symbolInfo.Type {
			if checkerDebug {
				debugPrintf("// [Checker updateVariableTypesAfterAliasResolution] Updated variable '%s' from %s to %s\n",
					name, symbolInfo.Type.String(), updatedType.String())
			}
			// Update the variable's type in the environment
			env.Update(name, updatedType)
		}
	}
}

// visit is the main dispatch method for AST traversal (Visitor pattern lite).
func (c *Checker) visit(node parser.Node) {
	if node == nil {
		return
	}
	debugPrintf("// [DEBUG TEST] This is a debug test message\n")
	debugPrintf("// [Checker Visit Enter] Node: %T, Env: %p\n", node, c.env)
	//fmt.Printf("DEBUG: Visiting node type: %T\n", node)

	switch node := node.(type) {
	case *parser.Program:
		for _, stmt := range node.Statements {
			c.visit(stmt)
		}

	case *parser.TypeAliasStatement:
		c.checkTypeAliasStatement(node)

	case *parser.InterfaceDeclaration:
		c.checkInterfaceDeclaration(node)

	case *parser.FunctionSignature:
		// Process function overload signatures
		if !c.hoistedSignatures[node] {
			c.processFunctionSignature(node)
		}

	case *parser.ExpressionStatement:
		c.markUnusedResult(node.Expression)
		c.visit(node.Expression)

		// Special handling for FunctionSignature expressions
		if sigExpr, ok := node.Expression.(*parser.FunctionSignature); ok && !c.hoistedSignatures[sigExpr] {
			c.processFunctionSignature(sigExpr)
		}

	case *parser.LetStatement:
		c.reportImplicitAnyAmbientVars(node.Declare, node.Declarations)
		// Process all variable declarations in the statement
		if len(node.Declarations) == 0 {
			// Fallback to legacy fields if Declarations is not set
			if node.Name != nil {
				panic(fmt.Sprintf("PANIC: LetStatement has Name but no Declarations: %s", node.Name.Value))
			}
			return
		}
		for i, declarator := range node.Declarations {
			// Set current declarator in legacy fields for backward compatibility
			node.Name = declarator.Name
			node.TypeAnnotation = declarator.TypeAnnotation
			node.Value = declarator.Value
			node.ComputedType = declarator.ComputedType

			var nameValueStr string
			if declarator.Name != nil {
				nameValueStr = declarator.Name.Value
			} else {
				nameValueStr = "<nil_name>"
			}
			debugPrintf("// [Checker LetStmt Entry %d] Name: %s\n", i, nameValueStr)

			// 1. Handle Type Annotation (if present)
			var declaredType types.Type
			if declarator.TypeAnnotation != nil {
				declaredType = c.resolveTypeAnnotation(declarator.TypeAnnotation)
			} else {
				declaredType = nil // Indicates type inference is needed
			}
			c.checkDefiniteAssignmentAssertionInitializer(declarator)

			// --- FIX V2 for recursive functions assigned to variables ---
			// Determine a preliminary type for the initializer if it's a function literal.
			var preliminaryInitializerType types.Type = nil
			if funcLit, ok := declarator.Value.(*parser.FunctionLiteral); ok {
				prelimSig := c.resolveFunctionLiteralSignature(funcLit, c.env, false)
				if prelimSig == nil {
					prelimSig = &types.Signature{
						ParameterTypes: make([]types.Type, len(funcLit.Parameters)),
						ReturnType:     types.Any,
					}
					for i := range prelimSig.ParameterTypes {
						prelimSig.ParameterTypes[i] = types.Any
					}
				}
				preliminaryInitializerType = types.NewFunctionType(prelimSig)
			}

			// Temporarily define the variable name in the current scope before visiting the value.
			tempType := preliminaryInitializerType
			if tempType == nil {
				tempType = declaredType // Use annotation if no prelim func type
			}
			if tempType == nil {
				tempType = types.Any // Fallback to Any
			}
			if !c.env.Define(declarator.Name.Value, tempType, false) {
				// If Define fails here, it's a true redeclaration error.
				c.redeclarationReportedByBinder()
			}
			if checkerDebug {
				debugPrintf("// [Checker LetStmt] Temp Define '%s' as: %s\n", declarator.Name.Value, tempType.String())
			}
			var bsInfo *blockScopedInfo
			if !node.Declare {
				bsInfo = c.declareBlockScoped(c.env, declarator.Name.Value, declarator.Name.Token, bsVariable)
				if bsInfo != nil {
					bsInfo.initializing = declarator.Value != nil
				}
			}

			// 2. Handle Initializer (if present)
			var computedInitializerType types.Type
			var open *openInit
			if declarator.Value != nil {
				// Use contextual typing if we have a declared type
				if declaredType != nil {
					c.visitWithContext(declarator.Value, &ContextualType{
						ExpectedType: declaredType,
						IsContextual: true,
					})
				} else {
					open = c.openInitializer(declarator.Name, declarator.Value, c.env)
					c.visit(declarator.Value) // Regular visit if no type annotation
				}

				computedInitializerType = declarator.Value.GetComputedType()
				debugPrintf("// [Checker LetStmt] '%s': computedInitializerType from declarator.Value (%T): %T (%v)\n", nameValueStr, declarator.Value, computedInitializerType, computedInitializerType)
			} else {
				computedInitializerType = nil // No initializer
			}
			if bsInfo != nil {
				bsInfo.initializing = false
			}

			// 3. Determine the final type and check assignment errors
			var finalVariableType types.Type

			if declaredType != nil {
				// --- If annotation exists, variable type IS the annotation ---
				finalVariableType = declaredType

				if computedInitializerType != nil {
					// Check if initializer is assignable to the declared type for error reporting
					assignable := c.assignableToFresh(declarator.Value, computedInitializerType, declaredType)

					// --- SPECIAL CASE: Allow assignment of [] (unknown[]) to T[] ---
					isEmptyArrayAssignment := false
					if _, isTargetArray := declaredType.(*types.ArrayType); isTargetArray {
						if sourceArrayType, isSourceArray := computedInitializerType.(*types.ArrayType); isSourceArray {
							if sourceArrayType.ElementType == types.Unknown {
								isEmptyArrayAssignment = true
							}
						}
					}

					if !assignable && !isEmptyArrayAssignment {
						// Check if this is an enum assignment to use appropriate error format
						if c.isEnumType(finalVariableType) {
							// For enum assignments, use widened source type and no variable name
							sourceTypeStr, targetTypeStr := c.getEnumAssignmentErrorTypes(computedInitializerType, finalVariableType)
							c.addErrorWithCode(declarator.Value, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.", sourceTypeStr, targetTypeStr))
						} else {
							// For regular variable assignments, use literal types
							c.reportNotAssignable(declarator.Name, declarator.Value, computedInitializerType, finalVariableType, headAssign)
						}
					}
				}
			} else {
				// --- No annotation: Infer type ---
				if computedInitializerType != nil {
					if lit, isLiteral := computedInitializerType.(*types.LiteralType); isLiteral && c.literalWidens(declarator.Value, lit) {
						finalVariableType = c.rel.GetWidenedType(computedInitializerType)
						if checkerDebug {
							debugPrintf("// [Checker LetStmt] '%s': Inferred final type (widened literal): %s (Go Type: %T)\n", nameValueStr, finalVariableType.String(), finalVariableType)
						}
					} else {
						finalVariableType = computedInitializerType
						if isWideningInitializer(declarator.Value) {
							finalVariableType = c.widenConditionalLiterals(declarator.Value, c.rel.DeeplyWidenType(computedInitializerType))
						}
						finalVariableType = c.widenCallLiterals(declarator.Value, evolvingArrayType(declarator.Value, finalVariableType))
						finalVariableType = types.WidenEnumMember(finalVariableType)
						if checkerDebug {
							debugPrintf("// [Checker LetStmt] '%s': Assigned finalVariableType (direct non-literal): %s (Go Type: %T)\n", nameValueStr, finalVariableType.String(), finalVariableType)
						}
					}
				} else {
					// No type annotation and no initializer: let x; → implicitly 'any' (like TypeScript)
					finalVariableType = types.Any
					if checkerDebug {
						debugPrintf("// [Checker LetStmt] '%s': Inferred final type (no initializer, implicit any): %s (Go Type: %T)\n", nameValueStr, finalVariableType.String(), finalVariableType)
					}
				}
			}

			finalVariableType = open.typed(finalVariableType)
			// 4. UPDATE variable type in the current environment with the final type
			currentType, _, _ := c.env.Resolve(declarator.Name.Value)
			if checkerDebug {
				debugPrintf("// [Checker LetStmt] Updating '%s'. Current type: %s, Final type: %s\n", declarator.Name.Value, currentType.String(), finalVariableType.String())
			}
			if !c.env.Update(declarator.Name.Value, finalVariableType) {
				debugPrintf("// [Checker LetStmt] WARNING: Update failed unexpectedly for '%s'\n", declarator.Name.Value)
			}
			updatedType, _, _ := c.env.Resolve(declarator.Name.Value)
			if checkerDebug {
				debugPrintf("// [Checker LetStmt] Updated '%s'. Type after update: %s\n", declarator.Name.Value, updatedType.String())
			}

			// Set computed type on the Name Identifier node itself and the declarator
			declarator.Name.SetComputedType(finalVariableType)
			declarator.ComputedType = finalVariableType
			c.closeInitializer(open, finalVariableType)
		}

	case *parser.ConstStatement:
		c.reportImplicitAnyAmbientVars(node.Declare, node.Declarations)
		c.noteConstInitializers(node)
		// Process all constant declarations in the statement
		for i, declarator := range node.Declarations {
			// Set current declarator in legacy fields for backward compatibility
			node.Name = declarator.Name
			node.TypeAnnotation = declarator.TypeAnnotation
			node.Value = declarator.Value
			node.ComputedType = declarator.ComputedType

			var nameValueStr string
			if declarator.Name != nil {
				nameValueStr = declarator.Name.Value
			} else {
				nameValueStr = "<nil_name>"
			}
			debugPrintf("// [Checker ConstStmt Entry %d] Name: %s\n", i, nameValueStr)

			// 1. Handle Type Annotation (if present)
			var declaredType types.Type
			if declarator.TypeAnnotation != nil {
				declaredType = c.resolveTypeAnnotation(declarator.TypeAnnotation)
			} else {
				declaredType = nil // Indicates type inference is needed
			}
			c.checkDefiniteAssignmentAssertionInitializer(declarator)

			// --- FIX for self-referencing const arrow/function expressions nested in a
			// function body: temporarily define the name (mirroring what LetStatement
			// and VarStatement already do) BEFORE visiting the initializer, so a
			// self-reference inside the initializer's own body (e.g. a memoized/lazy
			// builder pattern: `const builder = () => { return builder.level; }`)
			// resolves instead of reporting "Cannot find name". At module/program
			// scope this is already handled by Pass 2 hoisting; nested const
			// declarations have no such pre-pass, so it must happen here too. ---
			var preliminaryInitializerType types.Type = nil
			if funcLit, ok := declarator.Value.(*parser.FunctionLiteral); ok {
				prelimSig := c.resolveFunctionLiteralSignature(funcLit, c.env, false)
				if prelimSig == nil {
					prelimSig = &types.Signature{
						ParameterTypes: make([]types.Type, len(funcLit.Parameters)),
						ReturnType:     types.Any,
					}
					for i := range prelimSig.ParameterTypes {
						prelimSig.ParameterTypes[i] = types.Any
					}
				}
				preliminaryInitializerType = types.NewFunctionType(prelimSig)
			}
			tempType := preliminaryInitializerType
			if tempType == nil {
				tempType = declaredType // Use annotation if no prelim func type
			}
			if tempType == nil {
				tempType = types.Any // Fallback to Any (covers arrow functions, etc.)
			}
			preDefined := declarator.Value != nil && c.env.Define(declarator.Name.Value, tempType, true)
			var bsInfo *blockScopedInfo
			if !node.Declare {
				bsInfo = c.declareBlockScoped(c.env, declarator.Name.Value, declarator.Name.Token, bsVariable)
				if bsInfo != nil {
					bsInfo.initializing = declarator.Value != nil
				}
			}
			if checkerDebug {
				debugPrintf("// [Checker ConstStmt] Temp Define '%s' as: %s (ok=%v)\n", declarator.Name.Value, tempType.String(), preDefined)
			}

			// 2. Handle Initializer (Must be present for const)
			var computedInitializerType types.Type
			var open *openInit
			if declarator.Value != nil {
				// Use contextual typing if we have a declared type
				if declaredType != nil {
					c.visitWithContext(declarator.Value, &ContextualType{
						ExpectedType: declaredType,
						IsContextual: true,
					})
				} else {
					open = c.openInitializer(declarator.Name, declarator.Value, c.env)
					c.visit(declarator.Value) // Regular visit if no type annotation
				}
				computedInitializerType = declarator.Value.GetComputedType()
				if bsInfo != nil {
					bsInfo.initializing = false
				}
			} else if node.Declare || c.inAmbientNamespace {
				// Ambient declaration (`declare const`, or any const in a
				// `declare namespace` body, #616) — no initializer needed, use declared type or any
				if declaredType != nil {
					computedInitializerType = declaredType
				} else {
					computedInitializerType = types.Any
				}
			} else {
				// Constants MUST be initialized
				c.addErrorWithCode(declarator.Name, errors.TS1155, "'const' declarations must be initialized.")
				computedInitializerType = types.Any // Assign Any to prevent further cascading errors downstream
			}

			// 3. Determine the final type and check assignment errors
			var finalType types.Type

			if declaredType != nil {
				// --- If annotation exists, constant type IS the annotation ---
				finalType = declaredType

				// Check if initializer is assignable to the declared type for error reporting
				assignable := c.assignableToFresh(declarator.Value, computedInitializerType, declaredType)

				// --- SPECIAL CASE: Allow assignment of [] (unknown[]) to T[] ---
				isEmptyArrayAssignment := false
				if _, isTargetArray := declaredType.(*types.ArrayType); isTargetArray {
					if sourceArrayType, isSourceArray := computedInitializerType.(*types.ArrayType); isSourceArray {
						if sourceArrayType.ElementType == types.Unknown {
							isEmptyArrayAssignment = true
						}
					}
				}

				if !assignable && !isEmptyArrayAssignment {
					c.reportNotAssignable(declarator.Name, declarator.Value, computedInitializerType, finalType, headAssign)
				}
			} else {
				// --- No annotation: Infer type ---
				// computedInitializerType should not be nil here due to const requirement check above

				// Only widen literal types
				if _, isLiteral := computedInitializerType.(*types.LiteralType); isLiteral {
					finalType = c.constLiteralType(declarator.Value, computedInitializerType)
				} else {
					// Use the computed type directly for non-literals (functions, arrays, etc.)
					finalType = computedInitializerType
					if isWideningInitializer(declarator.Value) {
						finalType = c.rel.DeeplyWidenType(computedInitializerType)
					}
					finalType = evolvingArrayType(declarator.Value, finalType)
				}
			}

			finalType = open.typed(finalType)
			// 4. Define (or, if pre-defined above for self-reference support, update)
			// the variable's final type in the current environment.
			if preDefined {
				if !c.env.Update(declarator.Name.Value, finalType) {
					debugPrintf("// [Checker ConstStmt] WARNING: Update failed unexpectedly for '%s'\n", declarator.Name.Value)
				}
			} else if !c.env.Define(declarator.Name.Value, finalType, true) {
				c.redeclarationReportedByBinder()
			}
			// Set computed type on the Name Identifier node itself and the declarator
			declarator.Name.SetComputedType(finalType)
			declarator.ComputedType = finalType
			c.closeInitializer(open, finalType)
		}

	case *parser.VarStatement:
		c.reportImplicitAnyAmbientVars(node.Declare, node.Declarations)
		// Process all variable declarations in the statement
		for i, declarator := range node.Declarations {
			// Set current declarator in legacy fields for backward compatibility
			node.Name = declarator.Name
			node.TypeAnnotation = declarator.TypeAnnotation
			node.Value = declarator.Value
			node.ComputedType = declarator.ComputedType

			var nameValueStr string
			if declarator.Name != nil {
				nameValueStr = declarator.Name.Value
			} else {
				nameValueStr = "<nil_name>"
			}
			debugPrintf("// [Checker VarStmt Entry %d] Name: %s\n", i, nameValueStr)

			// 1. Handle Type Annotation (if present)
			var declaredType types.Type
			if declarator.TypeAnnotation != nil {
				declaredType = c.resolveTypeAnnotation(declarator.TypeAnnotation)
			} else {
				declaredType = nil // Indicates type inference is needed
			}
			c.checkDefiniteAssignmentAssertionInitializer(declarator)

			// --- FIX V2 for recursive functions assigned to variables ---
			// Determine a preliminary type for the initializer if it's a function literal.
			var preliminaryInitializerType types.Type = nil
			if funcLit, ok := declarator.Value.(*parser.FunctionLiteral); ok {
				prelimSig := c.resolveFunctionLiteralSignature(funcLit, c.env, false)
				if prelimSig == nil {
					prelimSig = &types.Signature{
						ParameterTypes: make([]types.Type, len(funcLit.Parameters)),
						ReturnType:     types.Any,
					}
					for i := range prelimSig.ParameterTypes {
						prelimSig.ParameterTypes[i] = types.Any
					}
				}
				preliminaryInitializerType = types.NewFunctionType(prelimSig)
			}

			// Temporarily define the variable name in the current scope before visiting the value.
			tempType := preliminaryInitializerType
			if tempType == nil {
				tempType = declaredType // Use annotation if no prelim func type
			}
			if tempType == nil {
				tempType = types.Any // Fallback to Any
			}
			// var declarations should be defined in function scope, not block scope (var hoisting)
			funcScope := c.env.GetFunctionScope()
			if !funcScope.Define(declarator.Name.Value, tempType, false) {
				// For var, redeclaration in the same scope is allowed (it just reassigns)
				// So if Define fails, check if it already exists - if so, that's OK for var
				_, _, exists := funcScope.Resolve(declarator.Name.Value)
				if !exists {
					// Variable doesn't exist but Define failed - this shouldn't happen
					c.redeclarationReportedByBinder()
				}
				// If exists, silently allow redeclaration (JavaScript var semantics)
			} else {
				if checkerDebug {
					debugPrintf("// [Checker VarStmt] Temp Define '%s' as: %s in function scope\n", declarator.Name.Value, tempType.String())
				}
			}

			// 2. Handle Initializer (if present)
			var computedInitializerType types.Type
			var open *openInit
			if declarator.Value != nil {
				// Use contextual typing if we have a declared type
				if declaredType != nil {
					c.visitWithContext(declarator.Value, &ContextualType{
						ExpectedType: declaredType,
						IsContextual: true,
					})
				} else {
					open = c.openInitializer(declarator.Name, declarator.Value, funcScope)
					c.visit(declarator.Value) // Regular visit if no type annotation
				}

				computedInitializerType = declarator.Value.GetComputedType()
				debugPrintf("// [Checker VarStmt] '%s': computedInitializerType from declarator.Value (%T): %T (%v)\n", nameValueStr, declarator.Value, computedInitializerType, computedInitializerType)
			} else {
				computedInitializerType = nil // No initializer
			}

			// 3. Determine the final type and check assignment errors
			var finalVariableType types.Type

			if declaredType != nil {
				// --- If annotation exists, variable type IS the annotation ---
				finalVariableType = declaredType

				if computedInitializerType != nil {
					// Check if initializer is assignable to the declared type for error reporting
					assignable := c.assignableToFresh(declarator.Value, computedInitializerType, declaredType)

					// --- SPECIAL CASE: Allow assignment of [] (unknown[]) to T[] ---
					isEmptyArrayAssignment := false
					if _, isTargetArray := declaredType.(*types.ArrayType); isTargetArray {
						if sourceArrayType, isSourceArray := computedInitializerType.(*types.ArrayType); isSourceArray {
							if sourceArrayType.ElementType == types.Unknown {
								isEmptyArrayAssignment = true
							}
						}
					}

					if !assignable && !isEmptyArrayAssignment {
						// Check if this is an enum assignment to use appropriate error format
						if c.isEnumType(finalVariableType) {
							// For enum assignments, use widened source type and no variable name
							sourceTypeStr, targetTypeStr := c.getEnumAssignmentErrorTypes(computedInitializerType, finalVariableType)
							c.addErrorWithCode(declarator.Value, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.", sourceTypeStr, targetTypeStr))
						} else {
							// For regular variable assignments, use literal types
							c.reportNotAssignable(declarator.Name, declarator.Value, computedInitializerType, finalVariableType, headAssign)
						}
					}
				}
			} else {
				// --- No annotation: Infer type ---
				if computedInitializerType != nil {
					if lit, isLiteral := computedInitializerType.(*types.LiteralType); isLiteral && c.literalWidens(declarator.Value, lit) {
						finalVariableType = c.rel.GetWidenedType(computedInitializerType)
						if checkerDebug {
							debugPrintf("// [Checker VarStmt] '%s': Inferred final type (widened literal): %s (Go Type: %T)\n", nameValueStr, finalVariableType.String(), finalVariableType)
						}
					} else {
						finalVariableType = computedInitializerType
						if isWideningInitializer(declarator.Value) {
							finalVariableType = c.widenConditionalLiterals(declarator.Value, c.rel.DeeplyWidenType(computedInitializerType))
						}
						finalVariableType = c.widenCallLiterals(declarator.Value, evolvingArrayType(declarator.Value, finalVariableType))
						finalVariableType = types.WidenEnumMember(finalVariableType)
						if checkerDebug {
							debugPrintf("// [Checker VarStmt] '%s': Assigned finalVariableType (direct non-literal): %s (Go Type: %T)\n", nameValueStr, finalVariableType.String(), finalVariableType)
						}
					}
				} else {
					// No type annotation and no initializer: var x; → implicitly 'any' (like TypeScript)
					finalVariableType = types.Any
					if checkerDebug {
						debugPrintf("// [Checker VarStmt] '%s': Inferred final type (no initializer, implicit any): %s (Go Type: %T)\n", nameValueStr, finalVariableType.String(), finalVariableType)
					}
				}
			}

			// A later `var` declaration of the same name must have the same
			// type as the first one (TS2403) and the variable keeps that type.
			reliableDecl := c.varDeclTypeIsReliable(declarator.TypeAnnotation, declarator.Value)
			if first, seen := c.firstVarDecl(funcScope, declarator.Name.Value); seen {
				c.reportSubsequentVarDeclaration(declarator.Name, first, finalVariableType, reliableDecl, declarator.TypeAnnotation, declarator.Value)
				finalVariableType = first.typ
			} else {
				c.recordFirstVarDecl(funcScope, declarator.Name.Value, finalVariableType, reliableDecl, declarator.TypeAnnotation, declarator.Value)
			}

			finalVariableType = open.typed(finalVariableType)
			// 4. UPDATE variable type in function scope with the final type
			currentType, _, _ := funcScope.Resolve(declarator.Name.Value)
			if checkerDebug {
				debugPrintf("// [Checker VarStmt] Updating '%s'. Current type: %s, Final type: %s\n", declarator.Name.Value, currentType.String(), finalVariableType.String())
			}
			if !funcScope.Update(declarator.Name.Value, finalVariableType) {
				debugPrintf("// [Checker VarStmt] WARNING: Update failed unexpectedly for '%s'\n", declarator.Name.Value)
			}
			updatedType, _, _ := funcScope.Resolve(declarator.Name.Value)
			if checkerDebug {
				debugPrintf("// [Checker VarStmt] Updated '%s'. Type after update: %s\n", declarator.Name.Value, updatedType.String())
			}

			// Set computed type on the Name Identifier node itself and the declarator
			declarator.Name.SetComputedType(finalVariableType)
			declarator.ComputedType = finalVariableType
			c.closeInitializer(open, finalVariableType)
		}

	case *parser.ArrayDestructuringDeclaration:
		end := c.beginPatternTDZ(node)
		c.checkArrayDestructuringDeclaration(node)
		end()

	case *parser.ObjectDestructuringDeclaration:
		end := c.beginPatternTDZ(node)
		c.checkObjectDestructuringDeclaration(node)
		end()

	case *parser.DeclarationGroup:
		// A single let/const/var clause mixing plain bindings with destructuring
		// patterns. The group adds no scope of its own - visit its members in
		// source order, exactly as if they were siblings.
		for _, decl := range node.Declarations {
			c.visit(decl)
		}

	case *parser.ReturnStatement:
		// A return outside a function body is reported by the parser (TS1108 /
		// TS18041), like tsc's grammar check, so it is not repeated here. tsc
		// does not check the returned expression of such a statement either.
		if c.functionNestingDepth == 0 && !c.allowTopLevelReturn {
			break
		}
		var actualReturnType types.Type = types.Undefined // Default if no return value
		if node.ReturnValue != nil {
			endReturn := c.beginReturn()
			// Use contextual typing if we have an expected return type
			// This allows array literals to be typed as tuples when expected
			if c.currentExpectedReturnType != nil {
				contextType := c.currentExpectedReturnType
				// For async functions, unwrap Promise<T> so contextual typing uses T
				if c.inAsyncFunction {
					contextType = c.asyncReturnContext(node.ReturnValue, contextType)
				}
				c.visitWithContext(node.ReturnValue, &ContextualType{
					ExpectedType: contextType,
					OfParameter:  c.returnsOfParameter,
				})
			} else if c.returnsVoidPromise(node.ReturnValue) {
				c.visitWithContext(node.ReturnValue, &ContextualType{ExpectedType: voidOrPromise()})
			} else {
				c.visit(node.ReturnValue)
			}
			actualReturnType = node.ReturnValue.GetComputedType() // <<< USE NODE METHOD
			if actualReturnType == nil {
				actualReturnType = types.Any
			} // Handle nil from potential error
			endReturn()
			c.notePredicate(node.ReturnValue)
		}

		// Check against expected type if available
		if c.currentExpectedReturnType != nil && !c.uncheckedReturns {
			if checkerDebug {
				debugPrintf("// [Checker Return] Checking return type: actual=%T(%s) vs expected=%T(%s)\n",
					actualReturnType, actualReturnType.String(), c.currentExpectedReturnType, c.currentExpectedReturnType.String())
			}

			// Debug type parameter instances
			if actualTPT, ok := actualReturnType.(*types.TypeParameterType); ok {
				if expectedTPT, ok := c.currentExpectedReturnType.(*types.TypeParameterType); ok {
					debugPrintf("// [Checker Return] Type parameter comparison: actual.Parameter=%p vs expected.Parameter=%p\n",
						actualTPT.Parameter, expectedTPT.Parameter)
					debugPrintf("// [Checker Return] Type parameter names: actual=%s vs expected=%s\n",
						actualTPT.Parameter.Name, expectedTPT.Parameter.Name)
				}
			}

			// Special handling for type predicate return types
			if _, ok := c.currentExpectedReturnType.(*types.TypePredicateType); ok {
				// Type predicate functions should accept boolean returns
				if !c.rel.IsAssignable(actualReturnType, types.Boolean) {
					msg := fmt.Sprintf("Type '%s' is not assignable to type 'boolean'.", actualReturnType)
					c.addErrorWithCode(node.ReturnValue, errors.TS2322, msg)
				}
			} else {
				expectedType := c.currentExpectedReturnType
				actualType := actualReturnType
				// Async returns are checked against the awaited annotation type.
				if c.inAsyncFunction {
					expectedType = c.getAwaitedType(expectedType)
					actualType = c.getAwaitedType(actualType)
				}
				if !c.assignableToFresh(node.ReturnValue, actualType, expectedType) {
					c.reportNotAssignable(node, node.ReturnValue, actualType, expectedType, headAssign)
				}
			}
		}

		// Add to inferred types - widen literal types for better inference
		// This is especially important for generators where the return type becomes TReturn parameter
		widenedReturnType := c.rel.GetWidenedType(actualReturnType)
		if c.rel.KeepsTypeParameter(actualReturnType) {
			widenedReturnType = actualReturnType
		}
		if node.ReturnValue != nil && isLiteralOrMember(actualReturnType) {
			// Widened with the other returns (returnTypeOfReturns).
			actualReturnType = c.memberLiteral(node.ReturnValue, actualReturnType)
			widenedReturnType = c.wideningLiteral(actualReturnType)
		}
		if c.inAsyncFunction && c.uncheckedReturns {
			actualReturnType = c.getAwaitedType(actualReturnType)
		}
		if c.uncheckedReturns && c.rel.IsAssignable(actualReturnType, c.currentExpectedReturnType) {
			// A literal the contextual return type admits is not widened.
			widenedReturnType = admittedLiteral(actualReturnType)
		} else if _, isLiteral := node.ReturnValue.(*parser.ObjectLiteral); isLiteral {
			// A returned object literal's members widen too, so the
			// inferred return type is `{ a: number }`, not `{ a: 1 }`.
			widenedReturnType = c.rel.DeeplyWidenType(widenedReturnType)
		}
		if node.ReturnValue == nil {
			// A bare `return;` is void unless another return has a value
			// (inferFinalReturnType).
			widenedReturnType = types.Void
		}
		// A returned `[]` is never[] (tsc's implicit never under strict),
		// which another returned array absorbs (returnTypeOfReturns).
		if lit, ok := node.ReturnValue.(*parser.ArrayLiteral); ok && len(lit.Elements) == 0 {
			if arr, ok := widenedReturnType.(*types.ArrayType); ok && arr.ElementType == types.Unknown {
				widenedReturnType = &types.ArrayType{ElementType: types.Never}
			}
		}
		if node.ReturnValue != nil && c.isSelfCall(node.ReturnValue) {
			c.selfCalls.returned = true
			break
		}
		c.currentInferredReturnTypes = append(c.currentInferredReturnTypes, widenedReturnType)

	case *parser.BlockStatement:
		if node == nil {
			// A body the parser could not produce (it reported why).
			return
		}
		defer func(outer parser.Node) { c.currentBody = outer }(c.currentBody)
		c.currentBody = node
		// --- UPDATED: Handle Block Scope & Hoisting ---
		debugPrintf("// [Checker Visit Block] Entering Block. Current Env: %p\n", c.env)
		if c.env == nil {
			panic("Checker env is nil before creating block scope!")
		}
		// 1. Create a new enclosed environment
		originalEnv := c.env // Store the current environment
		c.env = NewEnclosedEnvironment(originalEnv)
		c.env.declares = true
		debugPrintf("// [Checker Visit Block] Created Block Env: %p (outer: %p)\n", c.env, originalEnv) // DEBUG

		c.preRegisterBlockScoped(node.Statements)
		c.noteLaterTypes(node.Statements)

		// --- NEW: Process Hoisted Declarations for this block FIRST ---
		if len(node.HoistedDeclarations) > 0 {
			// Hoisted function signatures may name the block's local type
			// aliases, which are in scope for the whole block.
			for _, stmt := range node.Statements {
				if alias, ok := stmt.(*parser.TypeAliasStatement); ok {
					c.checkTypeAliasStatement(alias)
				}
			}
		}
		if node.HoistedDeclarations != nil {
			for _, hoisted := range hoistedInSourceOrder(node.HoistedDeclarations) {
				name, hoistedNode := hoisted.name, hoisted.node
				funcLit, ok := hoistedNode.(*parser.FunctionLiteral)
				if !ok {
					debugPrintf("// [Checker Block Hoisting] ERROR: Hoisted node for '%s' is not a FunctionLiteral (%T)\n", name, hoistedNode)
					continue
				}
				c.markVoidOnly(funcLit)

				// Resolve the function type signature using the *current* (block) environment
				funcSig := c.resolveFunctionLiteralSignature(funcLit, c.env, true)
				if funcSig == nil {
					debugPrintf("// [Checker Block Hoisting] WARNING: Failed to resolve signature for hoisted func '%s'. Defining as Any.\n", name)
					if !c.env.Define(name, types.Any, false) {
						c.redeclarationReportedByBinder()
					}
					continue
				}

				// Convert signature to ObjectType and define the function in the block environment
				funcObjectType := types.NewFunctionType(funcSig)
				c.env.MarkBindingKind(name, BindingFunction)
				if !c.env.Define(name, funcObjectType, false) {
					// Duplicate definition error
					c.redeclarationReportedByBinder()
				}

				// Set the computed type on the FunctionLiteral node itself NOW.
				funcLit.SetComputedType(funcObjectType)
				c.inferLater(funcLit, funcObjectType, c.env)
				if checkerDebug {
					debugPrintf("// [Checker Block Hoisting] Hoisted and defined func '%s' with type: %s\n", name, funcObjectType.String())
				}
			}
		}
		if len(node.HoistedDeclarations) > 0 {
			c.hoistOverloads(node.Statements, c.env)
		}
		// --- END Block Hoisted Declarations Processing ---

		// 2. Visit statements within the new scope
		if node.Statements == nil {
			debugPrintf("// [Checker Visit Block] WARNING: node.Statements is nil for Block %p\n", node)
		} else {
			if checkerDebug {
				debugPrintf("// [Checker Visit Block] node.Statements length: %d\n", len(node.Statements))
			}
		}
		// --- END DEBUG ---

		// 3. Visit statements within the new scope
		c.blockDepth++
		flow := c.newFlowNarrowState()
		flow.block, flow.scope = node.Statements, c.env
		for i, stmt := range node.Statements {
			flow.index = i
			// --- DEBUG ---
			debugPrintf("// [Checker Visit Block Loop] Index: %d, Stmt Type: %T, Stmt Ptr: %p\n", i, stmt, stmt)
			if stmt == nil {
				debugPrintf("// [Checker Visit Block Loop] ERROR: Stmt at index %d is nil! Skipping.\n", i)
				continue // Skip visiting nil statement
			}
			// --- END DEBUG ---
			// See flow_narrowing.go for why declarations/plain reassignment
			// are special-cased and everything else invalidates tracking.
			switch s := stmt.(type) {
			case *parser.LetStatement:
				c.visit(stmt)
				flow.trackVarDeclarationNarrowing(c, s.Declarations)
			case *parser.VarStatement:
				c.visit(stmt)
				flow.trackVarDeclarationNarrowing(c, s.Declarations)
			case *parser.ConstStatement:
				c.visit(stmt)
				flow.trackVarDeclarationNarrowing(c, s.Declarations)
			case *parser.ExpressionStatement:
				flow.observeExpressionStatement(c, s)
			default:
				c.noteLoopEntryTypes(stmt)
				flow.dropAssignedIn(stmt)
				c.visit(stmt)
			}
		}
		c.noteBodyEnd(node)
		flow.invalidateAll()

		// --- DEBUG ---
		debugPrintf("// [Checker Visit Block] Exiting Block. Restoring Env: %p (from current %p)\n", originalEnv, c.env)
		if originalEnv == nil {
			panic("Checker originalEnv is nil before restoring block scope!")
		}
		// --- END DEBUG ---
		// 4. Restore the outer environment
		// Check for block-scoped function overload signatures without implementations (TS2391)
		for _, sigs := range c.env.GetAllPendingOverloads() {
			for _, sig := range sigs {
				c.reportMissingImplementation(node.Statements, sig)
			}
		}
		c.blockDepth--
		if _, wanted := c.blockEndEnvs[node]; wanted {
			c.blockEndEnvs[node] = c.env
		}
		c.env = originalEnv

	// --- Literal Expressions ---
	case *parser.NumberLiteral:
		literalType := &types.LiteralType{Value: vm.Number(node.Value), Fresh: true}
		node.SetComputedType(literalType) // <<< USE NODE METHOD

	case *parser.BigIntLiteral:
		// Parse the numeric part and create a big.Int
		bigIntValue := new(big.Int)
		if _, ok := bigIntValue.SetString(node.Value, 0); !ok {
			c.addError(node, fmt.Sprintf("Invalid BigInt literal: %s", node.Value))
			node.SetComputedType(types.Never)
		} else {
			literalType := &types.LiteralType{Value: vm.NewBigInt(bigIntValue), Fresh: true}
			node.SetComputedType(literalType)
		}

	case *parser.StringLiteral:
		literalType := &types.LiteralType{Value: vm.String(node.Value), Fresh: true}
		node.SetComputedType(literalType) // <<< USE NODE METHOD

	case *parser.RegexLiteral:
		// For now, treat regex literals as the general RegExp type
		// Later we can add more specific typing based on patterns/flags
		node.SetComputedType(types.RegExp)

	case *parser.BooleanLiteral:
		literalType := &types.LiteralType{Value: vm.BooleanValue(node.Value), Fresh: true}
		// Treat boolean literals as literal types during checking
		node.SetComputedType(literalType) // <<< USE NODE METHOD

	case *parser.NullLiteral:
		node.SetComputedType(types.Null)

	case *parser.UndefinedLiteral:
		// 'undefined' is an ordinary identifier, not a reserved word, so it
		// can legally be shadowed by a local binding (e.g. `let undefined = 42`,
		// or `import { x as undefined }`). Consult the symbol table before
		// falling back to the real undefined value (#440).
		if typ, _, found := c.env.Resolve("undefined"); found {
			if narrowType, ok := c.flowNarrowOverlay["undefined"]; ok {
				typ = narrowType
			}
			node.SetComputedType(typ)
		} else {
			node.SetComputedType(types.Undefined)
		}

	// --- NEW: Handle TemplateLiteral ---
	case *parser.TemplateLiteral:
		c.checkTemplateLiteral(node)
	case *parser.JSXElement:
		c.checkJSXElement(node)
	case *parser.JSXTagType:
		// A JSX element's callee: its type is set when it is made.
	case *parser.TaggedTemplateExpression:
		if c.noImplicitAny && node.Template != nil {
			for _, part := range node.Template.Parts {
				c.markFunctionsUnder(part, 0) // callbacks in `${}` are typed by the tag
			}
		}
		c.checkTaggedTemplateExpression(node)

	// --- NEW: Handle ThisExpression ---
	case *parser.ThisExpression:
		// In global context or regular function context, 'this' is undefined
		// In method context, 'this' refers to the object the method is called on
		if c.currentThisType != nil {
			if c.noImplicitThis && c.implicitAnyThis && c.currentThisType == types.Any {
				c.addErrorWithCode(node, "TS2683", "'this' implicitly has type 'any' because it does not have a type annotation.")
			}
			node.SetComputedType(c.narrowedThisType())
			if checkerDebug {
				debugPrintf("// [Checker ThisExpr] Using context this type: %s\n", c.currentThisType.String())
			}
		} else {
			// tsc's checkThisExpression: no function or class owns this
			// `this`, so a namespace body or an enum initializer does.
			switch {
			case c.inEnumInitializer:
				c.addErrorWithCode(node, errors.TS2332, "'this' cannot be referenced in current location.")
			case c.namespaceBodyDepth > 0:
				c.addErrorWithCode(node, errors.TS2331, "'this' cannot be referenced in a module or namespace body.")
			}
			if (c.inEnumInitializer || c.namespaceBodyDepth > 0) && c.noImplicitThis {
				c.addErrorWithCode(node, "TS2683", "'this' implicitly has type 'any' because it does not have a type annotation.")
			}
			// Top level: 'this' is typeof globalThis (script) or undefined
			// (module); we cannot tell them apart reliably, so stay permissive.
			node.SetComputedType(types.Any)
			debugPrintf("// [Checker ThisExpr] No this context, using undefined\n")
		}

	case *parser.SuperExpression:
		// Super expression handling - must be in a class context with inheritance
		c.checkSuperExpression(node)

	case *parser.NewTargetExpression:
		node.SetComputedType(c.newTargetType(node))

	case *parser.ImportMetaExpression:
		c.checkImportMetaFormat(node)
		// import.meta is an object containing module metadata
		// For now, we'll type it as any
		// TODO: Create proper ImportMeta type with url property etc.
		node.SetComputedType(types.Any)
		debugPrintf("// [Checker ImportMetaExpr] Typed as any (TODO: implement proper ImportMeta type)\n")

	case *parser.DynamicImportExpression:
		// Dynamic import returns Promise<Module>
		// Check that the source expression is a string (or can be coerced to string)
		c.checkImportCallGrammar(node)
		if node.Source != nil {
			c.visit(node.Source)
		}
		if node.Options != nil {
			c.visit(node.Options)
		}
		for _, extra := range node.ExtraArgs {
			c.visit(extra)
		}
		if lit, ok := node.Source.(*parser.StringLiteral); ok && c.nodeModuleResolution {
			c.checkDynamicImportSpecifier(lit)
		}

		// Return type is Promise<any> for now
		// TODO: Create proper Promise<Module> type with module namespace exports
		node.SetComputedType(types.Any) // Should be Promise<ModuleNamespace>
		debugPrintf("// [Checker DynamicImportExpr] Typed as Promise<any> (TODO: implement proper Promise<Module> type)\n")

	case *parser.DeferredImportExpression:
		if node.Phase == "defer" {
			c.checkDeferredModuleKind(node)
		}
		// Deferred import (import.defer) returns Promise<DeferredModule>
		// Check that the source expression is a string (or can be coerced to string)
		c.visit(node.Source)
		sourceType := node.Source.GetComputedType()

		// The specifier should be a string or any type that can be converted to string
		// For simplicity, accept any type (JavaScript allows this)
		_ = sourceType

		// Return type is Promise<any> for now (same as dynamic import)
		// TODO: Create proper Promise<DeferredModule> type
		node.SetComputedType(types.Any) // Should be Promise<DeferredModuleNamespace>
		debugPrintf("// [Checker DeferredImportExpr] Typed as Promise<any> (TODO: implement proper Promise<DeferredModule> type)\n")

	// --- Other Expressions ---
	case *parser.Identifier:
		// --- Check concrete pointer AFTER type switch ---
		if node == nil {
			debugPrintf("// [Checker Debug] visit(Identifier): node is nil!\n") // DEBUG
			return
		}
		// A zero-width identifier is the parser's stand-in for an expression that
		// was missing (a syntax error was already reported); like tsc, give it
		// an error type and say nothing more.
		if node.Value == "" {
			node.SetComputedType(types.Any)
			return
		}
		// --- Log state BEFORE potentially problematic operations ---
		debugPrintf("// [Checker Debug] visit(Identifier): node=%p, Value='%s', Token={%s %q %d}\n", node, node.Value, node.Token.Type, node.Token.Literal, node.Token.Line) // DEBUG
		debugPrintf("// [Checker Debug] visit(Identifier): c.env=%p\n", c.env)                                                                                               // DEBUG

		// --- UPDATED: Handle Identifier (Value Context Only) ---
		// Assume this is visited in a value context.
		// Type context identifiers are handled by resolveTypeAnnotation.

		// Value context is exactly where a strict-mode reserved word is
		// illegal; as a property name it would be fine, and those do not
		// reach here.
		c.checkStrictModeIdentifier(node)

		// Safety check for incomplete nodes from parser errors - *REMOVED* (covered by check above)
		// if node == nil {
		// 	return
		// }

		// First try regular resolution, then check with objects
		c.inferPendingInit(node.Value)
		typ, isConst, found := c.env.Resolve(node.Value) // Use node.Value directly; UPDATED TO 3 VARS
		if target, aliased := c.selfImportValues[node.Value]; aliased && found && c.definingEnv(node.Value) == c.fileScope {
			// An import of this file's own export reads the local binding.
			if t, _, ok := c.env.Resolve(target); ok && t != nil {
				typ = t
			}
		}
		if found && node.Value == "arguments" && c.target() < 2015 && c.innermostFunctionIsArrow && !c.declaredInInnermostFunction(node.Value) {
			// Below ES2015 the arrow's own `arguments` is found before any
			// outer declaration of that name.
			c.addErrorWithCode(node, errors.TS2496, "The 'arguments' object cannot be referenced in an arrow function in ES5. Consider using a standard function expression.")
		}
		isFromWith := false
		if found {
			circular := c.noteCircularInitializer(node.Value)
			c.checkBlockScopedUse(node)
			if circular {
				delete(c.tdzReads, node) // an any variable is not checked for assignment (TS2454)
			}
			typ = c.checkNamespaceUsedAsValue(node, typ)
			c.checkTypeOnlyImportUse(node)
			c.checkUMDGlobalUse(node, typ)
		}

		// If not found as a regular variable, try with object resolution
		if !found {
			typ, isFromWith, found = c.env.ResolveWithFallback(node.Value)
			isConst = false // Properties from with objects are never const
		}

		if !found {
			// Special handling for 'arguments' identifier - only available in function scope
			if node.Value == "arguments" {
				// Below ES2015 an arrow function has `arguments` of its own
				// (as emitted), which tsc refuses (TS2496); likewise in an
				// async function (TS2522).
				if c.target() < 2015 && c.functionNestingDepth > 0 {
					if c.innermostFunctionIsArrow {
						c.addErrorWithCode(node, errors.TS2496, "The 'arguments' object cannot be referenced in an arrow function in ES5. Consider using a standard function expression.")
					} else if c.inAsyncFunction {
						c.addErrorWithCode(node, errors.TS2522, "The 'arguments' object cannot be referenced in an async function or method in ES5. Consider using a standard function or method.")
					}
				}
				// Check if we're inside a function (not global scope)
				if c.nonArrowFunctionDepth > 0 || (c.target() < 2015 && c.functionNestingDepth > 0) {
					// Get IArguments type that was defined by the builtin initializer
					// Walk up to the global environment to find IArguments
					globalEnv := c.env
					for globalEnv.outer != nil {
						globalEnv = globalEnv.outer
					}
					iArgumentsType, _, hasIArguments := globalEnv.Resolve("IArguments")
					if hasIArguments {
						debugPrintf("// [Checker Debug] visit(Identifier): 'arguments' resolved as IArguments type in function scope\n")
						node.SetComputedType(iArgumentsType)
						node.IsConstant = false // arguments is not a constant
						return                  // Successfully handled 'arguments' identifier
					}
				}
				// If in global scope or IArguments type not found, fall through to error
			}

			// Check for built-in function before reporting error
			builtinType := c.getBuiltinType(node.Value)
			if builtinType != nil {
				if checkerDebug {
					debugPrintf("// [Checker Debug] visit(Identifier): '%s' resolved as built-in type: %s\n", node.Value, builtinType.String())
				}
				node.SetComputedType(builtinType)
				node.IsConstant = true // Built-ins are effectively constants
			} else if c.allowForwardReferences {
				// In lenient mode, treat undefined variables as 'any' instead of errors
				// This allows checking method bodies that reference variables declared later
				debugPrintf("// [Checker Debug] visit(Identifier): '%s' not found (forward reference allowed)\n", node.Value)
				node.SetComputedType(types.Any)
			} else {
				debugPrintf("// [Checker Debug] visit(Identifier): '%s' not found in env %p\n", node.Value, c.env) // DEBUG
				c.reportUnresolvedOrTDZ(node)
				// Set computed type if node itself is not nil (already checked)
				node.SetComputedType(types.Any) // Set to Any on error?
			}
		} else {
			// --- DEBUG: Log raw type value immediately after resolve ---
			// debugPrintf("// [Checker Debug] Identifier: Resolved type for '%s': Ptr=%p, Value=%#v\n", node.Value, typ, typ) // Re-commented
			// --- END DEBUG ---

			if typ != nil {
				if checkerDebug {
					debugPrintf("// [Checker Debug] visit(Identifier): '%s' found in env %p, type: %s\n", node.Value, c.env, typ.String())
				} // DEBUG - Uncommented
			} else {
				debugPrintf("// [Checker Debug] visit(Identifier): '%s' found in env %p, type: <nil>\n", node.Value, c.env) // DEBUG - Nil type
			}

			// A live flow-narrowed type (see flow_narrowing.go) takes
			// priority over the declared type from a straight-line read.
			if narrowType, ok := c.overlayFor(node.Value); ok {
				typ = narrowType
			}
			// A `var`'s narrowing does not reach into a function created
			// inside the narrowed region (tsc's isParameterOrMutableLocalVariable).
			if d := c.varOnlyDecls[node.Value]; d != nil && c.functionNestingDepth > 0 && d.TypeAnnotation != nil {
				if t := declaredVarType(d); t != nil && c.env.narrowedOutsideFunction(node.Value) {
					typ = t
				}
			}
			// A read that may see the variable unassigned has its declared
			// type, not a narrowed one.
			if declared, ok := c.readDeclaredTypeIfUnassigned(node); ok {
				typ = declared
			}
			typ = c.dependentType(node.Value, typ)
			typ = c.resolveDeferredTypeofIndex(typ, true)

			c.settleDefaults(typ)
			typ = c.settleReturn(typ, c.lateCallee == parser.Expression(node))

			// node is guaranteed non-nil here
			node.SetComputedType(typ)
			// --- DEBUG: Explicit panic before return ---
			// panic(fmt.Sprintf("Intentional panic after setting type for Identifier '%s'", node.Value))
			// --- END DEBUG ---

			// <<< ADD CONST CHECK FOR IDENTIFIER NODE >>>
			// Store the const status on the identifier node itself for later use in assignment checks.
			node.IsConstant = isConst // Re-enabled
			// Store whether this identifier came from a with object (for compiler)
			node.IsFromWith = isFromWith
		}

	case *parser.PrefixExpression:
		if node.Right == nil {
			// The operand is missing (a reported syntax error); the operator
			// still decides the type.
			switch node.Operator {
			case "!", "delete":
				node.SetComputedType(types.Boolean)
			case "void":
				node.SetComputedType(types.Undefined)
			default:
				node.SetComputedType(types.Any)
			}
			return
		}
		if node.Operator == "void" {
			c.markUnusedResult(node.Right)
		}
		// --- UPDATED: Handle PrefixExpression ---
		if node.Operator == "++" || node.Operator == "--" {
			if ident, ok := node.Right.(*parser.Identifier); ok {
				if ident.Value == "eval" || ident.Value == "arguments" {
					c.addErrorWithCode(ident, errors.TS2630, fmt.Sprintf("Cannot assign to '%s' because it is a function.", ident.Value))
				}
			}
		}
		// TS2703: delete on non-property-reference expressions. TypeScript checks
		// the operand first, then rejects anything that is not a property access.
		if node.Operator == "delete" {
			switch node.Right.(type) {
			case *parser.MemberExpression, *parser.IndexExpression,
				*parser.OptionalChainingExpression, *parser.OptionalIndexExpression:
				// property references are fine
			default:
				c.visit(node.Right)
				if ident, isIdent := node.Right.(*parser.Identifier); isIdent && (c.isModule || c.alwaysStrict || c.getCurrentClassName() != "") {
					c.addErrorWithCode(ident, errors.TS1102, "'delete' cannot be called on an identifier in strict mode.")
				}
				c.addErrorWithCode(node.Right, errors.TS2703, "The operand of a 'delete' operator must be a property reference.")
				node.SetComputedType(types.Boolean)
				return
			}
		}
		c.visit(node.Right) // Visit the operand first
		rightType := node.Right.GetComputedType()
		var resultType types.Type = types.Any // Default to Any on error

		if rightType != nil { // Proceed only if operand type is known
			widenedRightType := c.rel.GetWidenedType(rightType)
			if node.Operator == "-" || node.Operator == "+" || node.Operator == "~" {
				c.reportNullishObject(node.Right, rightType) // checkNonNullType
			}
			switch node.Operator {
			case "-":
				if widenedRightType == types.Any {
					resultType = types.Any
				} else if widenedRightType == types.Number {
					// Preserve literal type for negation of a literal: -42 has type -42
					if numLit, ok := node.Right.(*parser.NumberLiteral); ok {
						resultType = &types.LiteralType{Value: vm.Number(-numLit.Value), Fresh: true}
					} else {
						resultType = types.Number
					}
				} else if widenedRightType == types.BigInt {
					// -1n has the literal type -1n, as -1 has -1.
					lit, isLitType := rightType.(*types.LiteralType)
					if _, isLit := node.Right.(*parser.BigIntLiteral); isLit && isLitType && lit.Value.Type() == vm.TypeBigInt {
						resultType = &types.LiteralType{Value: vm.NewBigInt(new(big.Int).Neg(lit.Value.AsBigInt())), Fresh: true}
					} else {
						resultType = types.BigInt
					}
				} else {
					// TypeScript only rejects symbol operands here; every other
					// type is coerced to a number.
					c.reportSymbolUnaryOperand(node, widenedRightType)
					resultType = types.Number
				}
			case "!":
				resultType = types.Boolean
			// --- NEW: Handle Unary Plus (+) ---
			case "+":
				// Unary plus coerces operand to number
				if widenedRightType == types.Any {
					resultType = types.Any
				} else {
					c.reportSymbolUnaryOperand(node, widenedRightType)
					// In TypeScript/JavaScript, unary plus always attempts to convert to number
					// For type checking purposes, the result is always number (even if it could be NaN at runtime)
					resultType = types.Number
				}
			// --- NEW: Handle Void ---
			case "void":
				// void operator always returns undefined, regardless of operand type
				// The operand is still evaluated (for side effects), but the result is always undefined
				resultType = types.Undefined
			// --- NEW: Handle Bitwise NOT (~) ---
			case "~":
				if widenedRightType == types.Any {
					// Bitwise NOT on 'any' results in number (like other bitwise ops)
					resultType = types.Number
				} else if widenedRightType == types.Number {
					resultType = types.Number // Result of ~number is number
				} else if widenedRightType == types.BigInt {
					resultType = types.BigInt
				} else {
					c.reportSymbolUnaryOperand(node, widenedRightType)
					resultType = types.Number
				}
			// --- NEW: Handle delete operator ---
			case "delete":
				// delete operator returns boolean indicating success
				resultType = types.Boolean
				// Per ECMAScript spec:
				// - delete <property-access> returns true/false based on deletion success
				// - delete <identifier> returns true (strict mode would throw, but we allow it)
				// - delete <non-reference> (literal, expression) returns true
				// Only check for readonly properties on member expressions
				switch rightNode := node.Right.(type) {
				case *parser.MemberExpression:
					// Check if the property is readonly
					if objType := rightNode.Object.GetComputedType(); objType != nil {
						if objTypeResolved, ok := objType.(*types.ObjectType); ok {
							propName := ""
							if ident, ok := rightNode.Property.(*parser.Identifier); ok {
								propName = ident.Value
							}
							if propName != "" {
								if _, exists := objTypeResolved.Props()[propName]; exists {
									// Check if property is readonly (for built-in types like Math)
									if objTypeResolved.IsReadOnly(propName) {
										c.addError(node, "The operand of a 'delete' operator cannot be a read-only property.")
									}
								}
							}
						}
					}
				case *parser.IndexExpression:
					// Valid delete target (bracket notation)
				default:
					// Other expressions (literals, typeof, arithmetic) — valid delete targets
				}
				c.checkDeleteOperandOptional(node.Right)
			// --- END NEW ---
			default:
				c.addError(node, fmt.Sprintf("unsupported prefix operator: %s", node.Operator))
			}
		} // else: Error might have occurred visiting operand, or type is nil.
		node.SetComputedType(resultType)

	case *parser.TypeofExpression:
		// --- UPDATED: Handle TypeofExpression ---
		c.checkTypeofExpression(node)

	case *parser.TypeAssertionExpression:
		// --- NEW: Handle TypeAssertionExpression ---
		c.checkTypeAssertionExpression(node)

	case *parser.SatisfiesExpression:
		// --- NEW: Handle SatisfiesExpression ---
		c.checkSatisfiesExpression(node)

	case *parser.NonNullExpression:
		// Handle non-null assertion expression (x!)
		c.checkNonNullExpression(node)

	case *parser.InfixExpression:
		if node.Operator == "," {
			c.markUnusedResult(node.Left)
		}
		c.checkInfixExpression(node, nil)

	case *parser.IfExpression:
		// --- UPDATED: Handle IfExpression with Type Narrowing ---
		// 1. Check Condition
		c.visit(node.Condition)

		// 2. Check Consequence block with type narrowing (supports compound conditions)
		originalEnv := c.env
		narrowedEnv := c.applyTypeNarrowingWithFallback(node.Condition)

		if narrowedEnv != nil {
			debugPrintf("// [Checker IfExpr] Applying type narrowing in consequence block\n")
			c.env = narrowedEnv // Use narrowed environment for consequence
		}

		c.visit(node.Consequence)

		// Restore original environment before checking alternative
		c.env = originalEnv

		// 4. Check Alternative block (if it exists)
		if node.Alternative != nil {
			// For compound conditions, inverted narrowing is complex, so skip for now
			// TODO: Implement inverted narrowing for compound conditions

			c.visit(node.Alternative)

			// Restore original environment after alternative
			c.env = originalEnv
		}

		// 5. Determine overall type (tricky! depends on return/break/continue)
		// For now, if expressions don't have a value themselves (unless ternary)
		// They control flow. Let's assign Void for now, representing no value produced by the if itself.
		// A more advanced checker might determine if both branches *must* return/throw,
		// or compute a union type of the last expressions if they are treated as values.
		node.SetComputedType(types.Void) // Use checker's method

	case *parser.IfStatement:
		// --- Handle IfStatement with Type Narrowing and Post-If Merging ---
		// 1. Check Condition
		c.visit(node.Condition)

		// 2. Check Consequence block with type narrowing (supports compound conditions)
		originalEnv := c.env
		condition := node.Condition
		narrowedEnv := c.applyTypeNarrowingWithFallback(condition)
		typeGuard := c.detectTypeGuard(condition)

		if narrowedEnv != nil {
			debugPrintf("// [Checker IfStmt] Applying type narrowing in consequence block\n")
			c.env = narrowedEnv // Use narrowed environment for consequence
		}

		// Each arm is checked in a scope seeded with the references it writes,
		// so its assignments neither leak out of it nor get lost at the join.
		refKeys := writtenRefs(node.Consequence, node.Alternative)
		// A reference an arm narrows by leaving early (`if (!x) return;`)
		// joins like a written one, from where each arm ends.
		exitKeys := earlyExitRefKeys(c, node.Consequence, node.Alternative)
		for _, key := range exitKeys {
			refKeys = appendUnique(refKeys, key)
		}
		if len(refKeys) > 0 {
			for _, key := range conditionRefKeys(condition, typeGuard) {
				refKeys = appendUnique(refKeys, key)
			}
		}
		armEnd := func(arm parser.Statement) func(*Environment) *Environment {
			block, ok := arm.(*parser.BlockStatement)
			if !ok || block == nil || len(exitKeys) == 0 {
				return func(env *Environment) *Environment { return env }
			}
			if c.blockEndEnvs == nil {
				c.blockEndEnvs = map[*parser.BlockStatement]*Environment{}
			}
			c.blockEndEnvs[block] = nil
			return func(env *Environment) *Environment {
				end := c.blockEndEnvs[block]
				delete(c.blockEndEnvs, block)
				if end == nil {
					return env
				}
				return end
			}
		}
		thenEnd := armEnd(node.Consequence)
		alternativeTerminates := node.Alternative != nil && blockAlwaysTerminates(node.Alternative)
		thenEnv := narrowedEnv
		if len(refKeys) > 0 {
			thenEnv = c.seedBranchEnv(narrowedEnv, refKeys)
		}
		if thenEnv != nil {
			c.env = thenEnv
		}

		c.visit(node.Consequence)
		thenEnv = thenEnd(thenEnv)
		// Again, now that calls in the branch have types: one of a function
		// returning never ends it too.
		consequenceTerminates := blockAlwaysTerminates(node.Consequence)
		joinPossible := !(consequenceTerminates && node.Alternative == nil)

		// Restore original environment before checking alternative
		c.env = originalEnv

		// 3. Check Alternative block (if it exists) with inverted narrowing
		var elseEnv *Environment
		if typeGuard != nil {
			elseEnv = c.applyInvertedTypeNarrowing(typeGuard)
		} else if lg, ok := condition.(*parser.InfixExpression); ok && (lg.Operator == "||" || lg.Operator == "&&") && node.Alternative != nil {
			elseEnv = c.invertedConditionEnv(condition)
			c.env = originalEnv
		}
		if elseEnv == nil && node.Alternative == nil && joinPossible {
			elseEnv = c.applyInvertedTruthinessNarrowing(condition)
		}
		if elseEnv == nil && node.Alternative != nil {
			elseEnv = c.memberDiscriminantElse(condition)
		}
		elseEnv = c.completeMemberGuardElse(elseEnv, typeGuard)
		if node.Alternative != nil {
			if len(refKeys) > 0 {
				elseEnv = c.seedBranchEnv(elseEnv, refKeys)
			}
			if elseEnv != nil {
				debugPrintf("// [Checker IfStmt] Applying inverted type narrowing in alternative block\n")
				c.env = elseEnv // Use inverted narrowed environment for alternative
			}

			elseEnd := armEnd(node.Alternative)
			c.visit(node.Alternative)
			alternativeTerminates = blockAlwaysTerminates(node.Alternative)
			if end := elseEnd(nil); end != nil {
				c.env = end
			}

			// The alternative may itself have joined into a deeper scope.
			if c.env != nil && (elseEnv == nil || c.env != elseEnv) && elseEnv != nil {
				elseEnv = c.env
			}

			// Restore original environment
			c.env = originalEnv
		}

		// 4. Control flow narrowing after the if statement
		if consequenceTerminates && node.Alternative == nil {
			// The if block terminates, so code after only runs when condition was false
			narrowingApplied := false
			if typeGuard != nil {
				invertedEnv := c.applyInvertedTypeNarrowing(typeGuard)
				if invertedEnv != nil {
					debugPrintf("// [Checker IfStmt] Consequence terminates, applying inverted narrowing after if\n")
					c.env = invertedEnv
					narrowingApplied = true
				}
			}
			if !narrowingApplied {
				// Try truthiness narrowing: if (!x) { return } => x is truthy after
				if invertedEnv := c.applyInvertedTruthinessNarrowing(condition); invertedEnv != nil {
					c.env = invertedEnv
					narrowingApplied = true
				}
			}
			if !narrowingApplied {
				// Handle compound || conditions: if (A || B) { throw }
				// After throw, both !A and !B hold, so apply inverted narrowing for each
				c.applyInvertedOrNarrowing(condition)
			}
		} else if len(refKeys) > 0 {
			// 5. Post-if join: the arms that fall through decide the type of
			// every reference an arm wrote (and of the one the condition tests).
			thenResult := thenEnv
			if thenResult == nil {
				thenResult = originalEnv
			}
			elseResult := elseEnv
			if elseResult == nil {
				elseResult = originalEnv
			}
			c.joinBranches(originalEnv, refKeys, []branchEnd{
				{env: thenResult, terminates: consequenceTerminates},
				{env: elseResult, terminates: alternativeTerminates},
			})
		}

		// 6. IfStatement doesn't have a value/type (it's a statement, not expression)

	case *parser.TernaryExpression:
		// --- UPDATED: Handle TernaryExpression with Type Narrowing ---
		// 1. Check Condition
		c.visit(node.Condition)

		// 2. Detect type guards in the condition
		typeGuard := c.detectTypeGuard(node.Condition)

		// 3. Check Consequence expression (potentially with narrowed environment),
		// narrowed the way an if statement's consequence is: that also covers
		// truthiness (`rate ? rate * 2 : 0`) and compound conditions (#635).
		originalEnv := c.env
		narrowedEnv := c.applyTypeNarrowingWithFallback(node.Condition)

		if narrowedEnv != nil {
			debugPrintf("// [Checker TernaryExpr] Applying type narrowing in consequence expression\n")
			c.env = narrowedEnv // Use narrowed environment for consequence
		}

		// Both arms take the conditional expression's contextual type.
		armContext := c.ternaryContexts[node]
		if armContext != nil {
			for _, arm := range []parser.Expression{node.Consequence, node.Alternative} {
				if af, ok := arm.(*parser.ArrowFunctionLiteral); ok {
					c.markUncheckedArrow(af)
				}
			}
		}
		c.visitWithContext(node.Consequence, armContext)
		consType := node.Consequence.GetComputedType()

		// Restore original environment before checking alternative
		c.env = originalEnv

		// 4. Check Alternative expression - potentially with inverted type narrowing
		invertedEnv := c.applyInvertedTypeNarrowing(typeGuard)
		if lg, ok := node.Condition.(*parser.InfixExpression); ok && typeGuard == nil && (lg.Operator == "||" || lg.Operator == "&&") {
			invertedEnv = c.invertedConditionEnv(node.Condition)
			c.env = originalEnv
		}
		if invertedEnv == nil {
			invertedEnv = c.memberDiscriminantElse(node.Condition)
		}

		if invertedEnv != nil {
			debugPrintf("// [Checker TernaryExpr] Applying inverted type narrowing in alternative expression\n")
			c.env = invertedEnv // Use inverted narrowed environment for alternative
		}

		c.visitWithContext(node.Alternative, armContext)
		altType := node.Alternative.GetComputedType()

		// Restore original environment after alternative
		c.env = originalEnv

		// 5. Handle nil types from potential errors during visit
		if consType == nil {
			consType = types.Any
		}
		if altType == nil {
			altType = types.Any
		}

		// The type of a conditional expression is the union of its branches.
		// A bare `[]` branch is `never[]`, which subtype reduction drops
		// against the other branch's array type (`c ? xs : []` is `T[]`).
		if isEmptyArrayLiteral(node.Consequence) {
			consType = &types.ArrayType{ElementType: types.Never}
		}
		if isEmptyArrayLiteral(node.Alternative) {
			altType = &types.ArrayType{ElementType: types.Never}
		}
		var resultType types.Type
		if consType == altType {
			resultType = consType
		} else {
			c.readJoined(consType, altType)
			resultType = c.rel.UnionWithSubtypeReduction(consType, altType)
		}

		node.SetComputedType(resultType)

	case *parser.TypedPlaceholder:
		// Its type is set by whoever made it.

	case *parser.FunctionLiteral:
		// A `function` has its own `this`: the enclosing one reaches it only
		// as an object literal member (or by a contextual this, which the
		// body check finds).
		if node.Token != nil && node.Token.Literal == "function" && c.objectLiteralFunction != node && c.currentThisType != nil {
			savedThis := c.currentThisType
			c.currentThisType = nil
			c.checkFunctionLiteral(node)
			c.currentThisType = savedThis
			break
		}
		c.checkFunctionLiteral(node)

	case *parser.ArrowFunctionLiteral:
		c.checkArrowFunctionLiteral(node)

	case *parser.MethodDefinition:
		c.checkMethodDefinition(node)

	case *parser.CallExpression:
		c.memoizeCall(node, c.returnContexts[node], func() { c.checkCallExpression(node) })
		readAliases(node)
		// A type guard's call is a boolean; the condition it stands in reads
		// the predicate from the callee.
		if pred, ok := node.GetComputedType().(*types.TypePredicateType); ok && !pred.Asserts {
			node.SetComputedType(types.Boolean)
		}
		// A declared return type may name a generic declared later in its
		// file (`optional(): ZodOptional<this>` in ZodType): with the call's
		// arguments substituted it can be evaluated now.
		if t := node.GetComputedType(); t != nil && isDeferredType(t) {
			node.SetComputedType(c.settleType(t))
		}

	case *parser.YieldExpression:
		c.checkYieldExpression(node)

	case *parser.AwaitExpression:
		c.checkAwaitExpression(node)
		readAliases(node)

	case *parser.AssignmentExpression:
		c.checkAssignmentExpression(node)

	case *parser.ArrayDestructuringAssignment:
		c.checkArrayDestructuringAssignment(node)

	case *parser.ObjectDestructuringAssignment:
		c.checkObjectDestructuringAssignment(node)

	case *parser.UpdateExpression:
		if ident, ok := node.Argument.(*parser.Identifier); ok {
			if ident.Value == "eval" || ident.Value == "arguments" {
				c.addErrorWithCode(ident, errors.TS2630, fmt.Sprintf("Cannot assign to '%s' because it is a function.", ident.Value))
			}
		}
		c.visit(node.Argument)
		c.checkReadonlyAssignmentTarget(node.Argument)
		operandType := node.Argument.GetComputedType()
		if index, ok := node.Argument.(*parser.IndexExpression); ok {
			if write := c.elementWriteType(index); write != nil {
				operandType = write
			}
		}
		node.SetComputedType(c.checkUpdateOperand(node.Argument, operandType))

	// --- NEW: Array/Index Type Checking ---
	case *parser.ArrayLiteral:
		c.checkArrayLiteral(node)

	case *parser.ObjectLiteral: // <<< ADD THIS CASE
		c.checkObjectLiteral(node)

	case *parser.IndexExpression:
		c.checkIndexExpression(node)
		readAliases(node)

	// --- NEW: Member Expression Type Checking ---
	case *parser.MemberExpression:
		c.checkMemberExpression(node)
		readAliases(node)
		c.settleDefaults(node.GetComputedType())
		if t := node.GetComputedType(); len(c.lateReturns) > 0 {
			if settled := c.settleReturn(t, c.lateCallee == parser.Expression(node)); settled != t {
				node.SetComputedType(settled)
			}
		}
		c.checkPropertyAccessFromIndexSignature(node.Object, node.Property)
		// `this` in the member's declared type is the receiver's type.
		if t := node.GetComputedType(); t != nil && node.Object != nil {
			switch recv := node.Object.GetComputedType().(type) {
			case *types.ObjectType:
				if _, isSuper := node.Object.(*parser.SuperExpression); isSuper && c.currentClassInstanceType != nil {
					// A base member called through super gets this instance.
					node.SetComputedType(c.bindReceiver(t, c.currentClassInstanceType))
				} else if recv.IsClassInstance() {
					node.SetComputedType(c.bindReceiver(t, recv))
				}
			case *types.TypeParameterType:
				node.SetComputedType(c.bindReceiver(t, recv))
			}
		}
		// A member read from a type computed before its classes existed may
		// hold a deferred part (ZodOptional<ZodNumber>["_output"]).
		if t := node.GetComputedType(); isDeferredType(t) {
			node.SetComputedType(c.settleType(t))
		}

	// --- NEW: Optional Chaining Expression Type Checking ---
	case *parser.ChainBase:
		// Type preset by checkOptionalContinuation.

	case *parser.OptionalChainingExpression:
		c.checkOptionalChainingExpression(node)
		c.checkPropertyAccessFromIndexSignature(node.Object, node.Property)

	case *parser.OptionalIndexExpression:
		c.checkOptionalIndexExpression(node)

	case *parser.OptionalCallExpression:
		c.memoizeCall(node, c.optionalCallContexts[node], func() { c.checkOptionalCallExpression(node) })

	// --- Loop Statements (Control flow, check condition/body) ---
	case *parser.WhileStatement:
		c.checkLoop(node, node.Condition, func() {
			target, headEnv := c.loopTarget(), c.env
			c.visit(node.Condition)
			if env := c.whereFalse(node.Condition); env != nil {
				tested := c.env
				c.env = env
				target.exit = c.flowPointIn(target, true)
				c.env = tested
			} else {
				target.exit = c.flowPointIn(target, true)
			}
			c.loopDepth++
			c.visitNarrowedBy(node.Condition, node.Body)
			c.loopDepth--
			c.env = c.afterBody(target, headEnv)
			target.back = c.flowPointIn(target, false)
			c.env = headEnv
		})

	case *parser.DoWhileStatement:
		c.checkLoop(node, node.Condition, func() {
			c.loopDepth++
			c.visit(node.Body)
			c.loopDepth--
			target, headEnv := c.loopTarget(), c.env
			c.env = c.afterBody(target, headEnv)
			c.visit(node.Condition)
			after := c.env
			if env := c.applyTypeNarrowingWithFallback(node.Condition); env != nil {
				c.env = env
			}
			target.back = c.flowPointIn(target, false)
			c.env = after
			if env := c.whereFalse(node.Condition); env != nil {
				c.env = env
			}
			target.exit = c.flowPointIn(target, true)
			c.env = headEnv
		})

	case *parser.ForStatement:
		c.checkLoop(node, node.Condition, func() { c.checkForStatement(node) })

	case *parser.ForOfStatement:
		c.checkLoop(node, nil, func() { c.checkForOfStatement(node) })

	case *parser.ForInStatement:
		c.checkLoop(node, nil, func() { c.checkForInStatement(node) })

	// --- With Statement ---
	case *parser.WithStatement:
		c.checkWithStatement(node)

	// --- Loop Control ---
	case *parser.BreakStatement:
		// break/continue targets are validated by the parser (TS1104-TS1107, TS1115,
		// TS1116), like tsc's grammar check.
		c.noteJump(node.Label, false)
	case *parser.EmptyStatement:
		break // Nothing to check type-wise for empty statements
	case *parser.ContinueStatement:
		c.noteJump(node.Label, true)

	case *parser.SwitchStatement: // Added
		c.checkSwitchStatement(node)
		c.checkSwitchFallthrough(node)

	// --- Parameter (visited within function context) ---
	case *parser.Parameter:
		c.visit(node.Name)
		c.visit(node.TypeAnnotation)
		// TODO: Resolve TypeAnnotation and store in node.ComputedType
		// TODO: Define param name in function scope environment

	// --- NEW: Handle RestParameter ---
	case *parser.RestParameter:
		c.visit(node.Name)
		if node.TypeAnnotation != nil {
			c.visit(node.TypeAnnotation)
			// Rest parameter type should already be resolved and set during function checking
			// This case handles visits to isolated RestParameter nodes if they occur
		}
		// Type should already be set during function literal processing

	case *parser.NewExpression:
		c.memoizeCall(node, c.newContexts[node], func() { c.checkNewExpression(node) })

	case *parser.ShorthandMethod:
		// Handle shorthand methods like methodName() { ... }
		// Similar to FunctionLiteral but specifically for method context

		// 1. Resolve explicit annotations and handle default values FIRST (similar to resolveFunctionLiteralType)
		paramTypes := make([]types.Type, len(node.Parameters))
		optionalParams := make([]bool, len(node.Parameters))

		scope := c.functionSignatureScope(c.env, node.Parameters, node.RestParameter, node.ReturnTypeAnnotation)
		defaults := c.newDefaultScope(c.env, node.Parameters, false)
		for i, param := range node.Parameters {
			if param.TypeAnnotation != nil {
				paramTypes[i] = scope.resolve(param.TypeAnnotation)
			} else if defaultedParameter(param) {
				paramTypes[i] = defaults.typeOf(param)
			}
			if paramTypes[i] == nil {
				paramTypes[i] = types.Any // Default to Any if no annotation or resolution failed
			}
			scope.defineParam(param, paramTypes[i])
			defaults.define(param, paramTypes[i])
			optionalParams[i] = param.Optional || param.DefaultValue != nil
		}

		// Resolve return type annotation if present
		var resolvedReturnType types.Type
		if node.ReturnTypeAnnotation != nil {
			resolvedReturnType = scope.resolve(node.ReturnTypeAnnotation)
		}

		// 2. Save outer return context and loop/label context
		outerExpectedReturnType := c.currentExpectedReturnType
		outerInferredReturnTypes := c.currentInferredReturnTypes
		outerLoopDepthSM := c.loopDepth
		outerSwitchDepthSM := c.switchDepth
		outerActiveLabelsSM := c.activeLabels

		// 3. Set context for body check
		defer c.enterConditionScope(node.Parameters, node.Body)()
		defer c.enterPredicateSite(node.Parameters, node.Body, node.ReturnTypeAnnotation == nil)()
		defer c.enterSelfCalls("", nil, nil, false)()
		c.currentExpectedReturnType = resolvedReturnType
		c.currentInferredReturnTypes = nil
		outerCrossTargetsSM := c.crossFunctionTargets
		c.crossFunctionTargets = outerCrossTargetsSM || outerLoopDepthSM > 0 || c.switchDepth > 0 || len(c.activeLabels) > 0
		c.loopDepth = 0
		c.switchDepth = 0
		c.activeLabels = make(map[string]bool)
		c.functionNestingDepth++
		c.nonArrowFunctionDepth++
		outerInArrow := c.innermostFunctionIsArrow
		c.innermostFunctionIsArrow = false
		outerFunctionName := c.functionName
		c.functionName = ""
		if resolvedReturnType == nil {
			c.currentInferredReturnTypes = []types.Type{}
		}

		// 4. Create function's inner scope & define parameters
		methodNameForLog := "<anonymous-method>"
		if node.Name != nil {
			methodNameForLog = node.Name.Value
		}
		debugPrintf("// [Checker Visit ShorthandMethod] Creating scope for method '%s'. Current Env: %p\n", methodNameForLog, c.env)
		originalEnv := c.env
		funcEnv := NewFunctionEnvironment(originalEnv)
		funcEnv.isClosure = true
		c.env = funcEnv

		// Define parameters in the method scope using resolved types
		for i, paramNode := range node.Parameters {
			if !funcEnv.Define(paramNode.Name.Value, c.parameterBindingType(paramNode, paramTypes[i]), false) {
				c.redeclarationReportedByBinder()
			}
			paramNode.ComputedType = paramTypes[i]
		}

		// --- NEW: Handle rest parameter if present ---
		var restParameterType types.Type
		if node.RestParameter != nil {
			var resolvedRestType types.Type
			if node.RestParameter.TypeAnnotation != nil {
				resolvedRestType = scope.resolve(node.RestParameter.TypeAnnotation)
				// Rest parameter type should be an array or tuple type
				if resolvedRestType != nil {
					if !isValidRestParameterType(resolvedRestType) {
						c.addErrorWithCode(node.RestParameter.TypeAnnotation, errors.TS2370, "A rest parameter must be of an array type.")
						resolvedRestType = &types.ArrayType{ElementType: types.Any}
					}
				}
			}

			if resolvedRestType == nil {
				// Default to any[] if no annotation
				resolvedRestType = &types.ArrayType{ElementType: types.Any}
			}

			restParameterType = resolvedRestType

			// Define rest parameter in method scope
			if !funcEnv.Define(node.RestParameter.Name.Value, restParameterType, false) {
				c.redeclarationReportedByBinder()
			}
			node.RestParameter.ComputedType = restParameterType
			if checkerDebug {
				debugPrintf("// [Checker ShorthandMethod] Defined rest parameter '%s' with type: %s\n", node.RestParameter.Name.Value, restParameterType.String())
			}
		}
		// --- END NEW ---
		c.checkParameterDefaults(&FunctionCheckContext{Parameters: node.Parameters, Body: node.Body}, paramTypes)

		// 5. Visit method body
		outerImplicitThis := c.implicitAnyThis
		c.implicitAnyThis = false // a method's this is its object literal
		c.visit(node.Body)
		c.implicitAnyThis = outerImplicitThis
		c.checkMissingReturn(node.ReturnTypeAnnotation, resolvedReturnType, node.Body, false, false)

		// 6. Determine final return type
		var actualReturnType types.Type
		if resolvedReturnType != nil {
			actualReturnType = resolvedReturnType
		} else {
			if len(c.currentInferredReturnTypes) == 0 {
				actualReturnType = types.Void // Functions with no return statements have void return type
			} else {
				c.readJoined(c.currentInferredReturnTypes...)
				actualReturnType = c.returnTypeOfReturns(c.currentInferredReturnTypes, node.Body)
			}
			if checkerDebug {
				debugPrintf("// [Checker ShorthandMethod] Inferred return type for '%s': %s\n", methodNameForLog, actualReturnType.String())
			}
		}
		c.checkImplicitReturns(node.Name, node.ReturnTypeAnnotation, resolvedReturnType, actualReturnType, node.Body, false, false)

		// 7. Create the final function type with optional parameters using unified ObjectType
		methodSignature := &types.Signature{
			ParameterNames:    parameterNameStrings(node.Parameters, node.RestParameter),
			ParameterTypes:    paramTypes,
			ReturnType:        c.withPredicate(actualReturnType),
			OptionalParams:    optionalParams,
			IsVariadic:        node.RestParameter != nil, // Add variadic info
			RestParameterType: restParameterType,         // Add rest parameter type
			IsMethodDecl:      true,
		}
		finalMethodType := types.NewFunctionType(methodSignature)

		// 8. Set the computed type on the ShorthandMethod node
		if checkerDebug {
			debugPrintf("// [Checker ShorthandMethod] Setting computed type for '%s': %s\n", methodNameForLog, finalMethodType.String())
		}
		node.SetComputedType(finalMethodType)

		// 9. Restore outer environment and context
		debugPrintf("// [Checker ShorthandMethod] Exiting '%s'. Restoring Env: %p\n", methodNameForLog, originalEnv)
		c.env = originalEnv
		c.currentExpectedReturnType = outerExpectedReturnType
		c.currentInferredReturnTypes = outerInferredReturnTypes
		c.loopDepth = outerLoopDepthSM
		c.crossFunctionTargets = outerCrossTargetsSM
		c.switchDepth = outerSwitchDepthSM
		c.activeLabels = outerActiveLabelsSM
		c.functionNestingDepth--
		c.nonArrowFunctionDepth--
		c.functionName = outerFunctionName
		c.innermostFunctionIsArrow = outerInArrow

	// --- NEW: Handle SpreadElement ---
	case *parser.SpreadElement:
		// Visit the argument of the spread element
		c.visit(node.Argument)
		argType := node.Argument.GetComputedType()

		if argType == nil {
			argType = types.Any
		}

		// Allow spread elements to be type checked by their containing context
		// (e.g., ObjectLiteral, ArrayLiteral, CallExpression will do their own validation)
		// Only do basic type checking here
		node.SetComputedType(argType)

	// --- Class Declarations ---
	case *parser.ClassDeclaration:
		c.checkClassDeclaration(node)

	case *parser.ClassExpression:
		// Convert ClassExpression to ClassDeclaration for checking
		// The type checker treats them the same way
		var className *parser.Identifier
		if node.Name == nil {
			// Generate a unique name for anonymous classes
			// This follows the same pattern as the compiler
			anonymousName := fmt.Sprintf("__AnonymousClass_%d", c.getNextAnonymousId())
			className = &parser.Identifier{
				Token: node.Token,
				Value: anonymousName,
			}
		} else {
			className = node.Name
		}

		if c.deferredContextDepth > 0 && node.Body != nil {
			if c.classBodiesInInstanceInit == nil {
				c.classBodiesInInstanceInit = map[*parser.ClassBody]bool{}
			}
			c.classBodiesInInstanceInit[node.Body] = true
		}
		classDecl := &parser.ClassDeclaration{
			Token:          node.Token,
			Name:           className,
			TypeParameters: node.TypeParameters,
			SuperClass:     node.SuperClass,
			Body:           node.Body,
			IsAbstract:     node.IsAbstract,
			SuperTypeArgs:  node.SuperTypeArgs,
			Implements:     node.Implements,
			Expression:     node,
		}
		// A class expression's name is in scope only inside it.
		outerEnv := c.env
		if node.Name != nil {
			if _, _, shadows := outerEnv.Resolve(node.Name.Value); shadows {
				c.env = NewEnclosedEnvironment(outerEnv)
			}
		}
		c.checkClassDeclaration(classDecl)
		// Set the computed type on the expression node as well
		// Class expressions evaluate to their constructor function
		if ctorType, _, exists := c.env.Resolve(className.Value); exists {
			node.SetComputedType(ctorType)
		} else {
			node.SetComputedType(types.Any)
		}
		c.env = outerEnv

	// --- Enum Declarations ---
	case *parser.EnumDeclaration:
		if check, ok := c.blockEnums[node]; ok {
			// A block's enum may have been asked for before this.
			delete(c.blockEnums, node)
			check()
		} else {
			c.checkEnumDeclaration(node)
		}

	// --- Labeled Statements ---
	case *parser.LabeledStatement:
		labelName := node.Label.Value
		if c.activeLabels == nil {
			c.activeLabels = make(map[string]bool)
		}
		if c.activeLabels[labelName] {
			// duplicate labels are reported by the parser (TS1114)
		}
		c.activeLabels[labelName] = true
		c.checkStrictModeLabeledStatement(node)
		if c.loopLabels == nil {
			c.loopLabels = map[parser.Node]string{}
		}
		c.loopLabels[node.Statement] = labelName
		c.visit(node.Statement)
		delete(c.activeLabels, labelName)
		delete(c.loopLabels, node.Statement)

	// --- Exception Handling Statements ---
	case *parser.TryStatement:
		c.checkTryStatement(node)

	case *parser.ThrowStatement:
		c.checkThrowStatement(node)

	case *parser.DebuggerStatement:
		// No-op for type checking

	// --- Module System: Import/Export Statements ---
	case *parser.ImportDeclaration:
		c.checkImportDeclaration(node)

	case *parser.ImportEqualsDeclaration:
		c.checkImportEqualsDeclaration(node)

	case *parser.ExportAssignment:
		c.checkExportAssignment(node)

	case *parser.ExportNamedDeclaration:
		c.checkExportNamedDeclaration(node)

	case *parser.ExportDefaultDeclaration:
		c.checkExportDefaultDeclaration(node)

	case *parser.ExportAllDeclaration:
		c.checkExportAllDeclaration(node)

	// --- Type Expressions (normally handled via resolveTypeAnnotation, but may be visited directly) ---
	case *parser.ArrayTypeExpression:
		// Type expressions are normally resolved via resolveTypeAnnotation
		// If visited directly, we can set their computed type
		elemType := c.resolveTypeAnnotation(node.ElementType)
		if elemType == nil {
			elemType = types.Any
		}
		arrayType := &types.ArrayType{ElementType: elemType}
		node.SetComputedType(arrayType)

	case *parser.ComputedPropertyName:
		// Check the computed expression and set its type
		c.visit(node.Expr)
		// The type of a ComputedPropertyName is the type of its expression
		// This will be used as a key, so it should be string-like
		node.SetComputedType(node.Expr.GetComputedType())

	case *parser.NamespaceDeclaration:
		c.checkNamespaceDeclaration(node)

	case *parser.ArrayParameterPattern:
		// Array destructuring pattern in catch clause or function parameters
		// Define all bindings with type 'any' (catch parameters are implicitly any)
		c.checkArrayParameterPattern(node)

	case *parser.ObjectParameterPattern:
		// Object destructuring pattern in catch clause or function parameters
		// Define all bindings with type 'any' (catch parameters are implicitly any)
		c.checkObjectParameterPattern(node)

	case *parser.GenericTypeRef:
		// GenericTypeRef appearing as a value expression (e.g., in unusual call shapes
		// the parser left flattening to). Resolve as the underlying identifier and let
		// downstream call/instantiation logic handle the type arguments separately.
		if node.Name != nil {
			c.visit(node.Name)
			node.SetComputedType(node.Name.GetComputedType())
		} else {
			node.SetComputedType(types.Any)
		}

	default:
		// FIXME: a node kind the checker does not visit as an expression (a
		// type node reached through invalid syntax, a stray private name)
		// is typed any; tsc reports these, if at all, from the parser or
		// grammar checks.
		if expr, ok := node.(parser.Expression); ok {
			expr.SetComputedType(types.Any)
		}
	}
}

// checkArrayDestructuringDeclaration handles type checking for array destructuring declarations
// patternTupleOfLiteral is the type an array literal initializer has for an
// array binding pattern: tsc types it by the pattern, as a tuple of its
// widened element types (`let [a, [b, c]] = [1, [2, 3]]` binds three
// numbers), following nested array patterns. nil when the literal spreads.
func (c *Checker) patternTupleOfLiteral(lit *parser.ArrayLiteral, targets []parser.Expression) types.Type {
	elems := make([]types.Type, len(lit.Elements))
	for i, el := range lit.Elements {
		if _, spread := el.(*parser.SpreadElement); spread || el == nil {
			return nil
		}
		if i < len(targets) {
			nestedLit, litOK := el.(*parser.ArrayLiteral)
			nestedPattern, patOK := targets[i].(*parser.ArrayLiteral)
			if litOK && patOK && !arrayPatternHasRest(nestedPattern) {
				if nested := c.patternTupleOfLiteral(nestedLit, nestedPattern.Elements); nested != nil {
					elems[i] = nested
					continue
				}
			}
		}
		t := el.GetComputedType()
		if t == nil {
			t = types.Any
		}
		elems[i] = c.rel.GetWidenedType(t)
	}
	return &types.TupleType{ElementTypes: elems}
}

// arrayPatternHasRest reports whether a nested array pattern ends in a rest
// element.
func arrayPatternHasRest(pattern *parser.ArrayLiteral) bool {
	for _, el := range pattern.Elements {
		if _, ok := el.(*parser.SpreadElement); ok {
			return true
		}
	}
	return false
}

func (c *Checker) checkArrayDestructuringDeclaration(node *parser.ArrayDestructuringDeclaration) {
	// Check if we have an initializer (required for const, optional for let/var)
	if node.Value == nil {
		if node.IsConst {
			c.addErrorWithCode(node, errors.TS1155, "'const' declarations must be initialized.")
		}
		// For let/var without initializer, all variables get undefined type
		env := c.declarationEnv(node.Token != nil && node.Token.Literal == "var")
		for _, element := range node.Elements {
			if element != nil && element.Target != nil {
				if ident, ok := element.Target.(*parser.Identifier); ok {
					if !env.Define(ident.Value, types.Undefined, node.IsConst) {
						c.redeclarationReportedByBinder()
					}
					ident.SetComputedType(types.Undefined)
				}
			}
		}
		return
	}

	// Check if we have a type annotation
	var expectedType types.Type
	if node.TypeAnnotation != nil {
		expectedType = c.resolveTypeAnnotation(node.TypeAnnotation)
	}

	// Check the RHS value. Annotated array binding declarations contextually type
	// array literals the same way ordinary variable declarations do.
	if _, ok := node.Value.(*parser.ArrayLiteral); ok && expectedType != nil {
		c.visitWithContext(node.Value, &ContextualType{
			ExpectedType: expectedType,
			IsContextual: true,
		})
	} else {
		c.visit(node.Value)
	}
	valueType := node.Value.GetComputedType()
	if valueType == nil {
		valueType = types.Any
	}

	if expectedType != nil {
		// Verify that the value is assignable to the expected type
		if !c.rel.IsAssignable(valueType, expectedType) {
			c.addErrorWithCode(node.Value, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.", valueType.String(), expectedType.String()))
		}
	}

	// An explicit annotation governs the binding types, matching the object
	// destructuring case, regardless of whether the initializer is a literal.
	destructureType := valueType
	if expectedType != nil && !isParameterPattern(node.Value) {
		destructureType = expectedType
	} else if lit, ok := node.Value.(*parser.ArrayLiteral); ok {
		targets := make([]parser.Expression, len(node.Elements))
		hasRest := false
		for i, el := range node.Elements {
			if el != nil {
				targets[i] = el.Target
				hasRest = hasRest || el.IsRest
			}
		}
		if !hasRest {
			if tuple := c.patternTupleOfLiteral(lit, targets); tuple != nil {
				destructureType = tuple
			}
		}
	}

	// Extract element types based on the destructure type
	var elementTypes []types.Type
	if arrayType, ok := destructureType.(*types.ArrayType); ok {
		// For arrays, all elements have the same type
		for range node.Elements {
			elementTypes = append(elementTypes, arrayType.ElementType)
		}
	} else if tupleType, ok := destructureType.(*types.TupleType); ok {
		// For tuples, use specific element types
		elementTypes = tupleType.ElementTypes
	} else if destructureType == types.Any {
		// For any type, all elements are any
		for range node.Elements {
			elementTypes = append(elementTypes, types.Any)
		}
	} else if elemType := unionOfArraysElement(destructureType); elemType != nil {
		for range node.Elements {
			elementTypes = append(elementTypes, elemType)
		}
	} else if perPosition := c.unionOfTuplesElements(destructureType, node.Elements); perPosition != nil {
		elementTypes = perPosition
	} else if c.isSpreadableIterableType(destructureType) {
		// Iterable protocol values (objects with Symbol.iterator, strings, etc.)
		// destructure element-wise using the iterator's declared value type.
		elemType := c.rel.DeeplyWidenType(c.getSpreadElementType(destructureType))
		for range node.Elements {
			elementTypes = append(elementTypes, elemType)
		}
	} else {
		// Not an array-like or iterable type
		c.reportNotIterable(node.Value, destructureType)
		// Continue with Any types to avoid cascading errors
		for range node.Elements {
			elementTypes = append(elementTypes, types.Any)
		}
	}

	defer func() { c.recordPattern(arrayPatternBindings(node), node.IsConst, node.Value, destructureType) }()

	// Process each destructuring element
	for i, element := range node.Elements {
		if element == nil || element.Target == nil {
			continue
		}

		// Get the element type (undefined if beyond array bounds)
		var elemType types.Type
		if element.IsRest {
			// Rest element gets an array of remaining elements
			if arrayType, ok := destructureType.(*types.ArrayType); ok {
				// For arrays, rest gets the same element type
				elemType = &types.ArrayType{ElementType: arrayType.ElementType}
			} else if tupleType, ok := destructureType.(*types.TupleType); ok {
				// For tuples, rest gets array of remaining element types
				if i < len(tupleType.ElementTypes) {
					remainingTypes := tupleType.ElementTypes[i:]
					if len(remainingTypes) == 0 {
						elemType = &types.ArrayType{ElementType: types.Never}
					} else if len(remainingTypes) == 1 {
						elemType = &types.ArrayType{ElementType: remainingTypes[0]}
					} else {
						unionType := &types.UnionType{Types: remainingTypes}
						elemType = &types.ArrayType{ElementType: unionType}
					}
				} else {
					elemType = &types.ArrayType{ElementType: types.Never}
				}
			} else {
				// For other types (like Any), rest gets any[]
				elemType = &types.ArrayType{ElementType: types.Any}
			}
		} else if i < len(elementTypes) {
			elemType = elementTypes[i]
		} else {
			elemType = types.Undefined
		}

		// Handle default value if present
		if element.Default != nil {
			c.visitPatternDefault(element.Default, elemType)
			defaultType := element.Default.GetComputedType()
			if defaultType == nil {
				defaultType = types.Any
			}

			elemType = c.typeWithPatternDefault(elemType, defaultType)
		}

		// Define the variable(s) with inferred type - support both identifiers and nested patterns
		c.checkDestructuringTargetForDeclaration(element.Target, elemType, node.IsConst, node.Token != nil && node.Token.Literal == "var")
	}
}

// unionOfTuplesElements are the types of the elements of a pattern that
// destructures t, a union of tuples and arrays. nil when t is something else,
// a tuple is too short for the pattern, or it has a rest element.
func (c *Checker) unionOfTuplesElements(t types.Type, pattern []*parser.DestructuringElement) []types.Type {
	union, ok := t.(*types.UnionType)
	if !ok {
		return nil
	}
	elements := make([]types.Type, len(pattern))
	for i, element := range pattern {
		if element == nil {
			elements[i] = types.Undefined
			continue
		}
		if element.IsRest {
			return nil // FIXME: typed by the iterable path
		}
		parts := make([]types.Type, len(union.Types))
		for j, member := range union.Types {
			switch m := stripReadonlyArrays(member).(type) {
			case *types.ArrayType:
				parts[j] = m.ElementType
			case *types.TupleType:
				if i >= len(m.ElementTypes) {
					return nil
				}
				parts[j] = m.ElementTypes[i]
				if i < len(m.OptionalElements) && m.OptionalElements[i] {
					parts[j] = types.NewUnionType(parts[j], types.Undefined)
				}
			}
			if parts[j] == nil {
				return nil
			}
		}
		elements[i] = types.NewUnionType(parts...)
	}
	return elements
}

// unionOfArraysElement is the type of an element of t, a union of arrays
// (`match ?? []`), or nil when t is something else or has a tuple in it.
func unionOfArraysElement(t types.Type) types.Type {
	union, ok := t.(*types.UnionType)
	if !ok {
		return nil
	}
	elements := make([]types.Type, len(union.Types))
	for i, member := range union.Types {
		array := stripReadonlyArrays(member)
		if heritage := types.ArrayHeritage(member); heritage != nil {
			array = stripReadonlyArrays(heritage)
		}
		arr, ok := array.(*types.ArrayType)
		if !ok || arr.ElementType == nil {
			return nil
		}
		elements[i] = arr.ElementType
	}
	return types.NewUnionType(elements...)
}

// checkObjectDestructuringDeclaration handles type checking for object destructuring declarations
func (c *Checker) checkObjectDestructuringDeclaration(node *parser.ObjectDestructuringDeclaration) {
	// Add nil check for the node itself
	if node == nil {
		return
	}
	savedAnnotated := c.annotatedPattern
	c.annotatedPattern = node.TypeAnnotation != nil
	defer func() { c.annotatedPattern = savedAnnotated }()

	// Check if we have an initializer (required for const, optional for let/var)
	if node.Value == nil {
		if node.IsConst {
			c.addErrorWithCode(node, errors.TS1155, "'const' declarations must be initialized.")
		}
		// For let/var without initializer, all variables get undefined type
		env := c.declarationEnv(node.Token != nil && node.Token.Literal == "var")
		for _, prop := range node.Properties {
			if prop != nil && prop.Target != nil {
				if ident, ok := prop.Target.(*parser.Identifier); ok {
					if !env.Define(ident.Value, types.Undefined, node.IsConst) {
						c.redeclarationReportedByBinder()
					}
					ident.SetComputedType(types.Undefined)
				}
			}
		}

		// Handle rest property without initializer
		if node.RestProperty != nil {
			if ident, ok := node.RestProperty.Target.(*parser.Identifier); ok {
				if !env.Define(ident.Value, types.Undefined, node.IsConst) {
					c.redeclarationReportedByBinder()
				}
				ident.SetComputedType(types.Undefined)
			}
		}

		return
	}

	// Check the RHS value, contextually typed by the annotation.
	var annotated types.Type
	if node.TypeAnnotation != nil {
		annotated = c.resolveTypeAnnotation(node.TypeAnnotation)
	}
	var valueType types.Type = types.Any
	if node.Value != nil {
		if annotated != nil {
			c.visitWithContext(node.Value, &ContextualType{ExpectedType: annotated, IsContextual: true})
		} else {
			c.visit(node.Value)
		}
		valueType = node.Value.GetComputedType()
		if valueType == nil {
			valueType = types.Any
		}
	}

	if node.TypeAnnotation == nil {
		c.checkDestructuringExcess(node.Properties, node.RestProperty != nil, node.Value)
		// Literal properties of an object literal widen in the bindings.
		if _, isLit := node.Value.(*parser.ObjectLiteral); isLit {
			valueType = c.rel.DeeplyWidenType(valueType)
		}
	}

	// Check if we have a type annotation
	var expectedType types.Type
	if node.TypeAnnotation != nil {
		expectedType = annotated
		// Verify that the value is assignable to the expected type
		if node.Value != nil && expectedType != nil && valueType != nil && !c.rel.IsAssignable(valueType, expectedType) {
			c.addErrorWithCode(node.Value, errors.TS2322, fmt.Sprintf("Type '%s' is not assignable to type '%s'.", valueType.String(), expectedType.String()))
		}
	}

	destructureType := valueType
	if expectedType != nil && !isParameterPattern(node.Value) {
		destructureType = expectedType
	}
	patternSource := destructureType
	destructureType = c.destructurableObject(destructureType)

	// A source that may be null or undefined (strictNullChecks) has none of
	// the pattern's properties: each is TS2339 on the whole type, and an
	// empty pattern is "possibly null" (tsc's checkDestructuringAssignment
	// through getTypeOfDestructuredProperty).
	if hasNull, hasUndefined, _ := nullishFacts(destructureType); c.strictNullChecks && (hasNull || hasUndefined) && node.Value != nil {
		if len(node.Properties) == 0 && node.RestProperty == nil {
			c.reportBadObjectDestructure(node, destructureType)
		} else {
			for _, prop := range node.Properties {
				if prop == nil || prop.Key == nil {
					continue
				}
				if name, ok := literalPatternKey(prop.Key); ok {
					c.addErrorWithCode(prop.Key, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", name, destructureType.String()))
				}
			}
		}
		if stripped := types.RemoveNullUndefined(destructureType); stripped != types.Never {
			destructureType = c.destructurableObject(stripped)
		} else {
			destructureType = types.Any
		}
	}

	// Check if the value is an object-like type (arrays are also objects in JavaScript)
	var objType *types.ObjectType
	var isArray bool
	var unionObjMembers []*types.ObjectType
	if ot, ok := destructureType.(*types.ObjectType); ok {
		objType = ot
	} else if _, ok := destructureType.(*types.ArrayType); ok {
		// Arrays can be destructured as objects (e.g., {0: x, 1: y} from [10, 20])
		isArray = true
	} else if unionType, ok := destructureType.(*types.UnionType); ok {
		if members, allObjects := objectLikeUnionMembers(unionType); allObjects {
			unionObjMembers = members
		} else {
			c.reportBadObjectDestructure(node.Value, destructureType)
		}
	} else if destructureType != types.Any {
		// Not an object-like type
		c.reportBadObjectDestructure(node.Value, destructureType)
	}

	defer func() { c.recordPattern(objectPatternBindings(node), node.IsConst, node.Value, destructureType) }()

	// Process each destructuring property
	for _, prop := range node.Properties {
		if prop == nil || prop.Key == nil || prop.Target == nil {
			continue
		}

		// Get the property type from the object
		var propType types.Type = types.Undefined
		var propName string
		if keyName, ok := literalPatternKey(prop.Key); ok {
			propName = keyName
			if objType != nil {
				if pt, exists := c.resolveObjectMemberForDestructuring(objType, propName); exists {
					c.checkMemberAccessible(objType, propName, prop.Key, node.Value, false)
					propType = c.withOptionalUndefined(objType, propName, pt)
					if narrowed := c.narrowedPatternMember(node.Value, prop.Key); narrowed != nil {
						propType = narrowed
					}
				} else if prop.Default == nil {
					c.addErrorWithCode(prop.Key, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", propName, objType.String()))
				}
			} else if unionObjMembers != nil {
				if pt, exists := c.resolveObjectMemberForDestructuringUnion(unionObjMembers, propName); exists {
					propType = pt
					if narrowed := c.narrowedPatternMember(node.Value, prop.Key); narrowed != nil {
						propType = narrowed
					}
				} else if prop.Default == nil {
					c.addErrorWithCode(prop.Key, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", propName, valueType.String()))
				}
			} else if isArray {
				// A named key reads an array member (length, a method).
				arrType := destructureType.(*types.ArrayType)
				if propName == "length" {
					propType = types.Number
				} else if methodType := c.env.GetPrimitivePrototypeMethodType("array", propName); methodType != nil {
					propType = c.instantiateGenericMethod(methodType, arrType.ElementType)
				} else if prop.Default == nil {
					c.addErrorWithCode(prop.Key, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", propName, arrType.String()))
					propType = types.Any
				}
			} else if isPrimitiveDestructuringSource(destructureType) {
				// A primitive is destructured through its apparent type.
				if pt := c.getPropertyTypeFromType(destructureType, propName, false); pt != nil && pt != types.Never {
					propType = pt
				} else {
					c.addErrorWithCode(prop.Key, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '%s'.", propName, primitiveApparentName(destructureType)))
				}
			} else if destructureType == types.NonPrimitive {
				// `object` is destructured through its apparent type, {}.
				if methodType := c.env.GetPrimitivePrototypeMethodType("object", propName); methodType != nil {
					propType = methodType
				} else if prop.Default == nil {
					c.addErrorWithCode(prop.Key, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type '{}'.", propName))
					propType = types.Any
				}
			} else if destructureType == types.Any {
				propType = types.Any
			}
		} else {
			// Computed property - can't check statically
			propType = types.Any
		}

		// Handle default value if present
		if prop.Default != nil {
			c.visitPatternDefault(prop.Default, propType)
			defaultType := prop.Default.GetComputedType()
			if defaultType == nil {
				defaultType = types.Any
			}

			propType = c.typeWithPatternDefault(propType, defaultType)
		}

		// Define the variable(s) with inferred type - support both identifiers and nested patterns
		c.checkDestructuringTargetForDeclaration(prop.Target, propType, node.IsConst, node.Token != nil && node.Token.Literal == "var")
	}

	// Handle rest property if present
	if node.RestProperty != nil {
		var restType types.Type = types.Any
		if destructureType != types.Any {
			restType = c.objectRestType(patternSource, declaredPatternKeys(node.Properties))
		}

		// Define the rest variable. Like every other binding of the pattern, a
		// `var` rest belongs in the function scope, not the current block - see
		// declarationEnv.
		if ident, ok := node.RestProperty.Target.(*parser.Identifier); ok {
			restEnv := c.declarationEnv(node.Token != nil && node.Token.Literal == "var")
			if !restEnv.Define(ident.Value, restType, node.IsConst) {
				if node.Token != nil && node.Token.Literal == "var" {
					restEnv.Update(ident.Value, restType)
				} else {
					c.redeclarationReportedByBinder()
				}
			}
			ident.SetComputedType(restType)
		}
	}
}

// visitWithContext is the context-aware dispatch method for AST traversal.
// It passes expected type information to expressions that can benefit from contextual typing.
func (c *Checker) visitWithContext(node parser.Node, context *ContextualType) {
	if node == nil {
		return
	}

	if context != nil {
		c.noteContextualYield(node, context.ExpectedType)
	}
	// If no context provided, fall back to regular visit
	if context == nil || context.ExpectedType == nil {
		c.visit(node)
		return
	}

	if known := readAlias(context.ExpectedType); known != context.ExpectedType {
		context = context.retyped(known)
	}
	if ia, ok := context.ExpectedType.(*types.IndexedAccessType); ok {
		// A literal or function is typed by what every T[K] is.
		switch node.(type) {
		case *parser.ArrayLiteral, *parser.ObjectLiteral, *parser.ArrowFunctionLiteral, *parser.FunctionLiteral:
			if known := c.elementConstraint(ia); known != types.Any && known != types.Type(ia) {
				context = context.retyped(known)
			}
		}
	}

	// An array literal is contextually typed by a readonly array or tuple
	// type's element structure: `const t: readonly [number, string] = [1, "a"]`.
	if ro, ok := context.ExpectedType.(*types.ReadonlyType); ok {
		if _, isArrayLit := node.(*parser.ArrayLiteral); isArrayLit {
			switch ro.InnerType.(type) {
			case *types.ArrayType, *types.TupleType:
				context = context.retyped(ro.InnerType)
			}
		}
	}

	if union, ok := context.ExpectedType.(*types.UnionType); ok {
		switch node.(type) {
		case *parser.ArrowFunctionLiteral, *parser.FunctionLiteral, *parser.MethodDefinition:
			if joined := joinedSignature(union); joined != nil {
				context = context.retyped(joined)
				context.Joined = true
			}
		}
	}

	// A built-in generic interface (`UnderlyingDefaultSource<number>`) types
	// a literal through its instantiated body.
	if inst, ok := context.ExpectedType.(*types.InstantiatedType); ok {
		switch node.(type) {
		case *parser.ObjectLiteral, *parser.ArrayLiteral, *parser.ArrowFunctionLiteral, *parser.FunctionLiteral:
			if body := inst.Substitute(); body != nil {
				context = context.retyped(body)
			}
		}
	}

	if checkerDebug {
		debugPrintf("// [Checker VisitContext] Node: %T, Expected: %s\n", node, context.ExpectedType.String())
	}

	switch node.(type) {
	case *parser.ArrowFunctionLiteral, *parser.FunctionLiteral:
		if one := c.intersectedFunctionContext(context.ExpectedType); one != context.ExpectedType {
			context = context.retyped(one)
		}
	}

	// A union expected type (`number[] | null`, `Options | undefined`,
	// `(() => void) | null`) contextually types a literal through the one
	// constituent the literal could be, so `[]` against `number[] | null` is
	// `number[]` rather than the context-free `unknown[]`, which the union
	// would then reject.
	if union, ok := context.ExpectedType.(*types.UnionType); ok {
		if narrowed := c.contextualTypeFromUnion(node, union); narrowed != nil {
			if checkerDebug {
				debugPrintf("// [Checker VisitContext] Narrowed union context to constituent: %s\n", narrowed.String())
			}
			_, isArray := node.(*parser.ArrayLiteral)
			context = context.retyped(narrowed)
			context.OneOf = isArray && arrayFitsAnotherMember(union, narrowed)
			context.Optional = true
		}
	}

	if arrow, ok := node.(*parser.ArrowFunctionLiteral); ok && context.Optional && c.strictNullChecks && !c.uncheckedArrows[arrow] {
		// Only a context that is one function has the body's value checked by
		// itself (elaborateArrowFunction).
		c.markUncheckedArrow(arrow)
		defer delete(c.uncheckedArrows, arrow)
	}

	if lit, ok := node.(*parser.ObjectLiteral); ok {
		c.noteLiteralContext(lit, context.ExpectedType)
	}

	// A generic expected type gives a literal or function its context
	// through its base constraint, as tsc's getApparentTypeOfContextualType
	// does: trpc's create(opts?: ValidateShape<TOptions, RuntimeConfigOptions>)
	// types `errorFormatter: (fmt) => ...` by RuntimeConfigOptions.
	switch node.(type) {
	case *parser.ObjectLiteral, *parser.ArrowFunctionLiteral, *parser.FunctionLiteral:
		if apparent := c.apparentContextualType(context.ExpectedType); apparent != context.ExpectedType {
			context = context.retyped(apparent)
		}
	case *parser.ArrayLiteral:
		// A tuple constraint makes the literal a tuple (zod's
		// tuple<T extends readonly [SomeType, ...SomeType[]]>(items: T)
		// infers [ZodString, ZodNumber]); an array one leaves it an array.
		if param, isParam := context.ExpectedType.(*types.TypeParameterType); isParam {
			apparent := c.apparentContextualType(context.ExpectedType)
			if ro, ok := apparent.(*types.ReadonlyType); ok {
				apparent = ro.InnerType
			}
			if _, isTuple := apparent.(*types.TupleType); isTuple {
				context = context.retyped(apparent)
			} else if param.Spread || hintsTuple(apparent) {
				c.markContextuallyTypedFunction(node, context.ExpectedType)
				c.checkTupleHintedLiteral(node.(*parser.ArrayLiteral))
				return
			}
		}
	}

	c.markContextuallyTypedFunction(node, context.ExpectedType)

	// Handle specific node types that benefit from contextual typing
	switch node := node.(type) {
	case *parser.ArrayLiteral:
		c.checkArrayLiteralWithContext(node, context)
	case *parser.ObjectLiteral:
		c.checkObjectLiteralWithContext(node, context)
	case *parser.ArrowFunctionLiteral:
		c.checkArrowFunctionLiteralWithContext(node, context)
	case *parser.MethodDefinition:
		// An object literal method (`m(x) {}`): its unannotated parameters
		// take the contextual signature's parameter types.
		if fn := node.Value; node.Kind == "method" && fn != nil && len(fn.TypeParameters) == 0 {
			if ctxTypes := c.contextualParameterTypes(context.ExpectedType, fn.Parameters, fn.RestParameter); len(ctxTypes) > 0 {
				if c.functionLiteralContext == nil {
					c.functionLiteralContext = make(map[*parser.FunctionLiteral][]types.Type)
				}
				c.functionLiteralContext[fn] = ctxTypes
			}
			c.noteFunctionReturnContext(fn, contextualReturnTypeOf(context.ExpectedType), context.Joined)
		}
		c.visit(node)
	case *parser.FunctionLiteral:
		// A function expression's unannotated parameters take the contextual
		// signature's parameter types.
		if ctxTypes := c.contextualParameterTypes(context.ExpectedType, node.Parameters, node.RestParameter); len(ctxTypes) > 0 && len(node.TypeParameters) == 0 {
			if c.functionLiteralContext == nil {
				c.functionLiteralContext = make(map[*parser.FunctionLiteral][]types.Type)
			}
			c.functionLiteralContext[node] = ctxTypes
		}
		c.noteFunctionReturnContext(node, contextualReturnTypeOf(context.ExpectedType), context.Joined)
		// A contextual signature with a `this` parameter types the
		// function's `this`.
		if thisType := contextualThisType(context.ExpectedType); thisType != nil && node.Token != nil && node.Token.Literal == "function" {
			savedThis, savedFn := c.currentThisType, c.objectLiteralFunction
			c.currentThisType, c.objectLiteralFunction = thisType, node
			c.visit(node)
			c.currentThisType, c.objectLiteralFunction = savedThis, savedFn
			break
		}
		c.visit(node)
	case *parser.TypeAssertionExpression:
		c.visit(node)
		// An `as const` array literal contextually typed by a mutable array
		// type stays mutable: `[1, 2] as const satisfies number[]` is [1, 2].
		if isConstAssertion(node) {
			node.SetComputedType(c.constAssertionType(node.Expression, context.ExpectedType))
		}
	case *parser.AwaitExpression:
		c.checkAwaitExpressionIn(node, context.ExpectedType)
	case *parser.CallExpression:
		if c.returnContexts == nil {
			c.returnContexts = map[*parser.CallExpression]types.Type{}
		}
		c.returnContexts[node] = context.ExpectedType
		c.visit(node)
		delete(c.returnContexts, node)
	case *parser.NewExpression:
		if c.newContexts == nil {
			c.newContexts = map[*parser.NewExpression]types.Type{}
		}
		c.newContexts[node] = context.ExpectedType
		c.visit(node)
		delete(c.newContexts, node)
	case *parser.OptionalCallExpression:
		if c.optionalCallContexts == nil {
			c.optionalCallContexts = map[*parser.OptionalCallExpression]types.Type{}
		}
		if node.Continuation != nil {
			c.visitChainWithContext(node, context.ExpectedType)
			break
		}
		c.optionalCallContexts[node] = context.ExpectedType
		c.visit(node)
		delete(c.optionalCallContexts, node)
	case *parser.OptionalChainingExpression, *parser.OptionalIndexExpression:
		c.visitChainWithContext(node.(parser.Expression), context.ExpectedType)
	case *parser.TemplateLiteral:
		c.visit(node)
		if node.GetComputedType() == types.String && wantsTemplateLiteralType(context.ExpectedType) {
			node.SetComputedType(c.templateExpressionType(node))
		}
	case *parser.InfixExpression:
		// The expected type only reaches the operands the expression's value
		// may be: both of `||` and `??`, and the right one of `&&`.
		switch node.Operator {
		case "&&", "||", "??":
			c.checkInfixExpression(node, context)
		case ",":
			c.markUnusedResult(node.Left)
			c.checkInfixExpression(node, context)
		default:
			c.visit(node)
		}
	case *parser.TernaryExpression:
		if c.ternaryContexts == nil {
			c.ternaryContexts = map[*parser.TernaryExpression]*ContextualType{}
		}
		c.ternaryContexts[node] = context
		c.visit(node)
		delete(c.ternaryContexts, node)
	default:
		// For other node types, use regular visit for now
		c.visit(node)
	}
}

// contextualReturnTypeOf is the return type of a contextual function type
// with a single call signature, or nil. A generic signature's is in terms of
// its own type parameters, which the function's parameters take on too.
func contextualReturnTypeOf(expected types.Type) types.Type {
	ot, ok := expected.(*types.ObjectType)
	if !ok || len(ot.CallSigs()) != 1 {
		return nil
	}
	sig := ot.CallSigs()[0]
	if sig.ReturnType == nil || sig.ReturnType == types.Any {
		return nil
	}
	switch rt := sig.ReturnType.(type) {
	case *types.TypePredicateType:
		return nil
	case *types.TypeParameterType:
		if !slices.Contains(sig.TypeParameters, rt.Parameter) {
			return nil
		}
	}
	return sig.ReturnType
}

// contextualThisType is the `this` parameter type of a contextual function
// type's signature, if it declares one.
func contextualThisType(expected types.Type) types.Type {
	if ot, ok := expected.(*types.ObjectType); ok && len(ot.CallSigs()) > 0 {
		return ot.CallSigs()[0].ThisType
	}
	return nil
}

// contextualTypeFromUnion picks, out of a union expected type, the constituent
// that should contextually type the literal `node`: array/tuple members for an
// array literal, non-callable object members for an object literal, callable
// members for an arrow function. It returns nil when no single constituent
// applies; the caller then keeps the union, and the literal is checked without
// context as before.
func (c *Checker) contextualTypeFromUnion(node parser.Node, union *types.UnionType) types.Type {
	var candidates []types.Type
	switch n := node.(type) {
	case *parser.ArrayLiteral:
		tuples, lists := 0, false
		for _, t := range union.Types {
			inner := t
			if ro, ok := t.(*types.ReadonlyType); ok {
				inner = ro.InnerType
			}
			switch inner.(type) {
			case *types.ArrayType:
				candidates = append(candidates, t)
			case *types.TupleType:
				candidates = append(candidates, t)
				tuples++
			default:
				lists = lists || iterableElementContext(t) != nil
			}
		}
		if lists && tuples > 0 && len(n.Elements) > 0 && !hasTopLevelSpread(n) {
			return nil // as for arrays
		}
		if len(n.Elements) > 0 && tuples > 0 && tuples < len(candidates) && !hasTopLevelSpread(n) {
			return nil // all of them type its elements, see unionTupleMembers
		}
		// An empty literal says nothing about its elements: tsc types it
		// `never[]`, which fits any array constituent.
		if len(n.Elements) == 0 && len(candidates) > tuples && c.strictNullChecks {
			return &types.ArrayType{ElementType: types.Never}
		}
		if len(n.Elements) == 0 && len(candidates) > 1 {
			for _, t := range candidates {
				if _, isArray := t.(*types.ArrayType); isArray {
					return t
				}
			}
		}
		// Tuples of other lengths do not fit: `[v]` against
		// `[unknown] | []` is the first (trpc's jsonl EncodedValue).
		if len(candidates) > 1 {
			candidates = tupleCandidatesByArity(n, candidates)
		}
		// Tuples of one length (`[undefined, T] | [Error, undefined]`)
		// type the literal position by position, through the union of
		// their elements there, as tsc's union contextual type does.
		if merged := mergedTupleContext(candidates); merged != nil {
			return merged
		}
	case *parser.ObjectLiteral:
		for _, t := range union.Types {
			switch ot := t.(type) {
			case *types.ObjectType:
				if !ot.IsCallable() {
					candidates = append(candidates, t)
				}
			case *types.MappedType:
				candidates = append(candidates, t)
			}
		}
		if len(candidates) > 1 {
			candidates = c.discriminateObjectCandidates(n, candidates)
		}
	case *parser.ArrowFunctionLiteral, *parser.FunctionLiteral, *parser.MethodDefinition:
		for _, t := range union.Types {
			if ot, isObj := t.(*types.ObjectType); isObj && ot.IsCallable() {
				candidates = append(candidates, t)
			}
		}
	}
	if len(candidates) == 1 {
		return candidates[0]
	}
	return nil
}

// discriminateObjectCandidates narrows the object constituents of a union by
// the literal-valued properties of an object literal, the way tsc picks the
// member of a discriminated union: `{ k: "b", v: [] }` against
// `{ k: "a"; v: number[] } | { k: "b"; v: string[] }` keeps only the second,
// because `"b"` is not assignable to the first's `k`. A candidate is dropped
// only when it declares the property and the literal does not fit it; other
// properties (missing, non-literal values) leave the candidate list alone.
func (c *Checker) discriminateObjectCandidates(lit *parser.ObjectLiteral, candidates []types.Type) []types.Type {
	for _, prop := range lit.Properties {
		var keyName string
		switch key := prop.Key.(type) {
		case *parser.Identifier:
			keyName = key.Value
		case *parser.StringLiteral:
			keyName = key.Value
		default:
			continue
		}
		var litType types.Type
		switch v := prop.Value.(type) {
		case *parser.StringLiteral:
			litType = &types.LiteralType{Value: vm.String(v.Value)}
		case *parser.NumberLiteral:
			litType = &types.LiteralType{Value: vm.Number(v.Value)}
		case *parser.BooleanLiteral:
			litType = &types.LiteralType{Value: vm.BooleanValue(v.Value)}
		default:
			continue
		}
		var kept []types.Type
		for _, cand := range candidates {
			objType, isObj := cand.(*types.ObjectType)
			if !isObj {
				kept = append(kept, cand)
				continue
			}
			propType, declared := objType.Props()[keyName]
			if !declared || c.rel.IsAssignable(litType, propType) {
				kept = append(kept, cand)
			}
		}
		if len(kept) == 0 {
			// Nothing matches this property; keep the full list so the
			// caller falls back to context-free checking and reports the
			// mismatch against the whole union.
			return candidates
		}
		candidates = kept
		if len(candidates) == 1 {
			break
		}
	}
	return candidates
}

// checkArrowFunctionLiteralWithContext handles contextual typing for arrow functions
func (c *Checker) checkArrowFunctionLiteralWithContext(node *parser.ArrowFunctionLiteral, context *ContextualType) {
	// Check if the expected type is a function type
	if objType, ok := context.ExpectedType.(*types.ObjectType); ok && objType.IsCallable() && len(objType.CallSigs()) > 0 {
		expectedSig := objType.CallSigs()[0] // Use the first signature for contextual typing

		// The parameters take the contextual signature's types (fewer
		// parameters than it has are fine, as in tsc).
		ctxParamTypes := c.contextualParameterTypes(objType, node.Parameters, node.RestParameter)
		// A parameterless arrow still takes the contextual return type:
		// `const f: () => [number, string] = () => [1, "x"]`.
		canApplyContextualTyping := ctxParamTypes != nil || len(node.Parameters) == 0 && node.RestParameter == nil

		if canApplyContextualTyping {
			if checkerDebug {
				debugPrintf("// [Checker ArrowFuncContext] Applying contextual typing from signature: %s\n", expectedSig.String())
			}

			// Check if the return type is generic - if so, try to use its constraint for contextual typing
			var contextualReturnType types.Type = nil
			if expectedSig.ReturnType != nil {
				// If it's a type parameter, try to use its constraint for contextual typing
				if typeParam, isTypeParam := expectedSig.ReturnType.(*types.TypeParameterType); isTypeParam {
					// An unconstrained parameter being inferred gives no context:
					// the body's type is what it is inferred from.
					if typeParam.Parameter != nil && typeParam.Parameter.Constraint != nil &&
						typeParam.Parameter.Constraint != types.Any && typeParam.Parameter.Constraint != types.Unknown {
						contextualReturnType = typeParam.Parameter.Constraint
						if checkerDebug {
							debugPrintf("// [Checker ArrowFuncContext] Using type parameter constraint as contextual return type: %s -> %s\n",
								expectedSig.ReturnType.String(), contextualReturnType.String())
						}
					} else {
						if checkerDebug {
							debugPrintf("// [Checker ArrowFuncContext] Skipping type parameter without constraint for inference: %s\n", expectedSig.ReturnType.String())
						}
					}
				} else {
					// Use concrete return type directly
					contextualReturnType = expectedSig.ReturnType
					if checkerDebug {
						debugPrintf("// [Checker ArrowFuncContext] Using concrete contextual return type: %s\n", contextualReturnType.String())
					}
				}
			}

			// Create a modified arrow function context with inferred parameter types
			ctx := &FunctionCheckContext{
				FunctionName:             "<arrow>",
				ErrorNode:                node,
				TypeParameters:           node.TypeParameters,
				Parameters:               node.Parameters,
				RestParameter:            node.RestParameter,
				ReturnTypeAnnotation:     node.ReturnTypeAnnotation,
				Body:                     node.Body,
				IsArrow:                  true,
				IsGenerator:              false, // Arrow functions cannot be generators
				IsAsync:                  node.IsAsync,
				MayReturnNever:           true,
				AllowSelfReference:       false,
				AllowOverloadCompletion:  false,
				ContextualParameterTypes: ctxParamTypes,        // Pass contextual parameter types
				ContextualReturnType:     contextualReturnType, // Only pass non-generic return types
				VoidPromiseContext:       node.ReturnTypeAnnotation == nil && node.IsAsync && c.voidPromiseContext(contextualReturnType),
			}

			// 1. Resolve parameters with contextual types
			preliminarySignature, paramTypes, paramNames, restParameterType, restParameterName, typeParamEnv := c.resolveFunctionParametersWithContext(ctx)

			// 2. Setup function environment
			originalEnv := c.setupFunctionEnvironment(ctx, paramTypes, paramNames, restParameterType, restParameterName, preliminarySignature, typeParamEnv)

			// 3. Check function body and determine return type
			// If we want return type inference (contextualReturnType is nil), pass nil to checkFunctionBody
			var expectedReturnTypeForBodyCheck types.Type
			if (ctx.ContextualReturnType == types.Void || ctx.ContextualReturnType == types.Any) && node.ReturnTypeAnnotation == nil {
				// A callback contextually typed to return void may return
				// anything: its body is not checked against void. Nor is it
				// against any, and its return type is inferred from the
				// body, as tsc does (trpc's errorFormatter: (opts) => shape
				// against ErrorFormatter<ctx, any>).
				expectedReturnTypeForBodyCheck = nil
			} else if ctx.ContextualReturnType != nil || node.ReturnTypeAnnotation != nil {
				// (A written one counts whatever the context is still to
				// infer: `xs.map((x): Item => ({ ... }))` is an Item[].)
				expectedReturnTypeForBodyCheck = preliminarySignature.ReturnType
				if expectedReturnTypeForBodyCheck != nil {
					if checkerDebug {
						debugPrintf("// [Checker ArrowFuncContext] Using contextual return type for body check: %s\n", expectedReturnTypeForBodyCheck.String())
					}
				} else {
					debugPrintf("// [Checker ArrowFuncContext] Using contextual return type for body check: <nil>\n")
				}
			} else {
				expectedReturnTypeForBodyCheck = nil // Signal that we want inference
				debugPrintf("// [Checker ArrowFuncContext] Using return type inference (nil expected return type)\n")
			}
			// An arrow that is an arm of a conditional expression is not
			// elaborated against the contextual return type (tsc reports the
			// conditional's union instead): its return type is inferred, and
			// taken as the contextual one when it fits.
			// A block body is not elaborated either: its returns are not
			// checked against the contextual return type.
			_, blockBody := node.Body.(*parser.BlockStatement)
			inferring := c.inferenceArrows[node] && expectedReturnTypeForBodyCheck != nil &&
				(c.typeContainsTypeParameter(expectedReturnTypeForBodyCheck) || waitsForTypeParameter(expectedReturnTypeForBodyCheck, 0))
			// Nor is one with an annotated parameter (elaborateArrowFunction).
			annotated := slices.ContainsFunc(node.Parameters, func(p *parser.Parameter) bool { return p != nil && p.TypeAnnotation != nil })
			// A JSDoc @type on a JavaScript function is its annotation.
			// FIXME: so are those of arrows with a block body that are not async.
			async := node.IsAsync && !c.inJavaScriptFile()
			if (c.uncheckedArrows[node] || c.contextRetries > 0 || blockBody && !node.IsAsync || async || inferring || annotated) && node.ReturnTypeAnnotation == nil {
				if _, predicate := expectedReturnTypeForBodyCheck.(*types.TypePredicateType); !predicate {
					ctx.InferUnderContext = true
				}
			}
			if _, ofParameter := expectedSig.ReturnType.(*types.TypeParameterType); ofParameter && contextualReturnType != nil && node.ReturnTypeAnnotation == nil {
				// The constraint only types the body, whose own type is
				// what the parameter is inferred from, or related to.
				ctx.InferUnderContext, ctx.KeepBodyType = true, true
			}
			if context.Joined && node.ReturnTypeAnnotation == nil && expectedReturnTypeForBodyCheck != nil {
				ctx.InferUnderContext, ctx.KeepBodyType = true, true
			}
			if node.IsAsync && ctx.InferUnderContext {
				var ofParameter bool
				context := expectedReturnTypeForBodyCheck
				expectedReturnTypeForBodyCheck, ofParameter = c.contextualBodyReturn(context, true, false)
				if expectedReturnTypeForBodyCheck == nil && context != nil && c.returnContextArrows[node] && context != types.Any && context != types.Unknown && context != types.Void {
					// The U of map<U> guessed from the type the call is to
					// have: the arrow's result is awaited all the same.
					expectedReturnTypeForBodyCheck = c.getAwaitedType(context)
				}
				ctx.KeepBodyType = ctx.KeepBodyType || ofParameter
			}
			finalReturnType := c.checkFunctionBody(ctx, expectedReturnTypeForBodyCheck)
			// A return type inferred from an async body is the awaited value:
			// wrap it, as checkArrowFunctionLiteral does. The contextual
			// return type itself is already the whole return type.
			if node.IsAsync && (finalReturnType == nil || ctx.InferUnderContext || finalReturnType != expectedReturnTypeForBodyCheck) {
				inner := finalReturnType
				if inner == nil {
					inner = types.Void
				}
				finalReturnType = c.createPromiseType(c.getAwaitedType(inner))
			}
			if checkerDebug {
				debugPrintf("// [Checker ArrowFuncContext] Inferred final return type: %s\n", finalReturnType.String())
			}

			// 4. Create final function type
			finalFuncType := c.createFinalFunctionType(ctx, paramTypes, finalReturnType, restParameterType)

			// 5. Set computed type on the ArrowFunctionLiteral node
			if checkerDebug {
				debugPrintf("// [Checker ArrowFuncContext] Setting contextual computed type: %s\n", finalFuncType.String())
			}
			node.SetComputedType(finalFuncType)

			// 6. Restore environment
			c.env = originalEnv
			return
		}
	}

	// Fallback to regular arrow function checking if contextual typing can't be applied
	debugPrintf("// [Checker ArrowFuncContext] Cannot apply contextual typing, falling back to regular check\n")
	c.checkArrowFunctionLiteral(node)
}

// --- Exception Handling Type Checking ---

// checkTryStatement performs type checking for try/catch statements
func (c *Checker) checkTryStatement(node *parser.TryStatement) {
	originalEnv := c.env
	var catchBody parser.Node
	if node.CatchClause != nil && node.CatchClause.Body != nil {
		catchBody = node.CatchClause.Body
	}
	var finallyBody parser.Node
	if node.FinallyBlock != nil {
		finallyBody = node.FinallyBlock
	}
	keys := writtenRefs(node.Body, catchBody, finallyBody)

	// The try block runs in a scope seeded with the references the statement
	// writes; the catch and finally blocks can start after any assignment in
	// the try block, so they start from the declared types.
	if len(keys) > 0 {
		if env := c.seedBranchEnv(nil, keys); env != nil {
			c.env = env
		}
	}
	tryEnv := c.env
	// A break or continue runs the finally block before it leaves.
	leave := &jumpTarget{isTry: true, finalizer: writtenRefs(finallyBody)}
	c.withJumpTarget(leave, func() { c.visit(node.Body) })
	c.env = originalEnv
	arms := []branchEnd{{env: tryEnv, terminates: blockAlwaysTerminates(node.Body)}}

	if node.CatchClause != nil {
		if len(keys) > 0 {
			if env := c.seedBranchEnvWith(nil, keys, true); env != nil {
				c.env = env
			}
		}
		catchEnv := c.env
		c.withJumpTarget(leave, func() { c.checkCatchClause(node.CatchClause) })
		c.env = originalEnv
		arms = append(arms, branchEnd{env: catchEnv, terminates: catchBody != nil && blockAlwaysTerminates(catchBody)})
	}
	if len(keys) > 0 {
		c.joinBranches(originalEnv, keys, arms)
	}

	if node.FinallyBlock != nil {
		joined := c.env
		c.env = originalEnv
		finallyEnv := originalEnv
		if len(keys) > 0 {
			if env := c.seedBranchEnvWith(nil, keys, true); env != nil {
				finallyEnv = env
				c.env = env
			}
		}
		c.visit(node.FinallyBlock)
		c.env = joined
		// What the finally block assigned is what follows it.
		if written := writtenRefs(finallyBody); len(written) > 0 && finallyEnv != originalEnv {
			after := NewEnclosedEnvironment(joined)
			for _, key := range written {
				t := typeOfRefIn(finallyEnv, key)
				if t == nil {
					continue
				}
				if strings.Contains(key, ".") {
					after.narrowings[key] = t
				} else if _, isConst, found := originalEnv.Resolve(key); found {
					after.Define(key, t, isConst)
				}
			}
			c.env = after
		}
	}
}

// checkCatchClause performs type checking for catch clauses
func (c *Checker) checkCatchClause(clause *parser.CatchClause) {
	// Create a new environment for the catch block
	originalEnv := c.env
	c.env = NewEnclosedEnvironment(c.env)
	c.env.declares = true

	// Define the catch parameter if present
	if clause.Parameter != nil {
		// The catch binding is implicitly 'any', or 'unknown' under
		// --useUnknownInCatchVariables. TypeScript allows an explicit
		// annotation, but only 'any' or 'unknown' (TS1196).
		bindingType := types.Type(types.Any)
		if c.useUnknownInCatchVariables {
			bindingType = types.Unknown
		}
		if clause.TypeAnnotation != nil {
			annotated := c.resolveTypeAnnotation(clause.TypeAnnotation)
			if annotated == types.Any || annotated == types.Unknown {
				bindingType = annotated
			} else if annotated != nil {
				c.addErrorWithCode(clause.TypeAnnotation, errors.TS1196, "Catch clause variable type annotation must be 'any' or 'unknown' if specified.")
			}
		}
		switch param := clause.Parameter.(type) {
		case *parser.Identifier:
			// Simple identifier: catch (e)
			if !c.env.Define(param.Value, bindingType, false) {
				c.redeclarationReportedByBinder()
			}
			param.SetComputedType(bindingType)
		case *parser.ArrayParameterPattern, *parser.ObjectParameterPattern:
			// Destructuring pattern: catch ([x, y]) or catch ({message})
			// Destructuring an 'unknown' binding is an error, exactly as it would be
			// for `const { x } = e` with e: unknown. The bindings themselves still get
			// defined (as any) so the body checks without cascading errors.
			if bindingType == types.Unknown {
				switch pattern := param.(type) {
				case *parser.ObjectParameterPattern:
					for _, prop := range pattern.Properties {
						if prop == nil || prop.Key == nil {
							continue
						}
						c.addErrorWithCode(prop.Key, errors.TS2339, fmt.Sprintf("Property '%s' does not exist on type 'unknown'.", c.extractPropertyName(prop.Key)))
					}
				case *parser.ArrayParameterPattern:
					c.addErrorWithCode(pattern, errors.TS2461, "Type 'unknown' is not an array type.")
				}
			}
			// Type check the pattern and define all bindings
			c.visit(clause.Parameter)
			// The visit will define all bindings from the pattern
		default:
			c.addError(clause.Parameter, fmt.Sprintf("unexpected catch parameter type: %T", param))
		}
	}

	// Check the catch body
	c.visit(clause.Body)

	// Restore the original environment
	c.env = originalEnv
}

// checkArrayParameterPattern handles type checking for array destructuring patterns in catch clauses
func (c *Checker) checkArrayParameterPattern(node *parser.ArrayParameterPattern) {
	// In catch clauses, all bindings are type 'any'
	for _, element := range node.Elements {
		if element == nil || element.Target == nil {
			continue
		}
		c.definePatternBinding(element.Target, types.Any)
	}
	node.SetComputedType(types.Any)
}

// checkObjectParameterPattern handles type checking for object destructuring patterns in catch clauses
func (c *Checker) checkObjectParameterPattern(node *parser.ObjectParameterPattern) {
	// In catch clauses, all bindings are type 'any'
	for _, prop := range node.Properties {
		if prop == nil || prop.Target == nil {
			continue
		}
		c.definePatternBinding(prop.Target, types.Any)
	}
	// Handle rest property if present
	if node.RestProperty != nil && node.RestProperty.Target != nil {
		c.definePatternBinding(node.RestProperty.Target, types.Any)
	}
	node.SetComputedType(types.Any)
}

// definePatternBinding defines a binding from a destructuring pattern (helper for catch clauses)
func (c *Checker) definePatternBinding(target parser.Expression, bindingType types.Type) {
	switch t := target.(type) {
	case *parser.Identifier:
		if !c.env.Define(t.Value, bindingType, false) {
			c.redeclarationReportedByBinder()
		}
		t.SetComputedType(bindingType)
	case *parser.ArrayParameterPattern:
		// Nested array parameter pattern
		for _, element := range t.Elements {
			if element != nil && element.Target != nil {
				c.definePatternBinding(element.Target, bindingType)
			}
		}
		t.SetComputedType(bindingType)
	case *parser.ArrayLiteral:
		// Nested array literal pattern (e.g., catch ([[x, y], z]))
		for _, element := range t.Elements {
			if element != nil {
				c.definePatternBinding(element, bindingType)
			}
		}
		t.SetComputedType(bindingType)
	case *parser.ObjectParameterPattern:
		// Nested object parameter pattern
		for _, prop := range t.Properties {
			if prop != nil && prop.Target != nil {
				c.definePatternBinding(prop.Target, bindingType)
			}
		}
		if t.RestProperty != nil && t.RestProperty.Target != nil {
			c.definePatternBinding(t.RestProperty.Target, bindingType)
		}
		t.SetComputedType(bindingType)
	case *parser.ObjectLiteral:
		// Nested object literal pattern (e.g., catch ({a: {b, c}}))
		for _, prop := range t.Properties {
			if prop != nil && prop.Value != nil {
				c.definePatternBinding(prop.Value, bindingType)
			}
		}
		t.SetComputedType(bindingType)
	default:
		c.addError(target, fmt.Sprintf("unexpected pattern binding target: %T", t))
	}
}

// checkThrowStatement performs type checking for throw statements
func (c *Checker) checkThrowStatement(node *parser.ThrowStatement) {
	// Check that throw has an expression
	if node.Value == nil {
		c.addError(node, "throw statement requires an expression")
		return
	}

	// Visit the expression being thrown
	c.visit(node.Value)

	// In TypeScript, throw expressions have type 'never'
	// but for simplicity in Phase 1, we don't need to enforce much
	// The expression can be of any type (JavaScript allows throwing anything)
}

// blockContainsThrow checks if a block statement contains a throw statement
func (c *Checker) blockContainsThrow(block *parser.BlockStatement) bool {
	if block == nil {
		return false
	}

	for _, stmt := range block.Statements {
		if c.statementContainsThrow(stmt) {
			return true
		}
	}
	return false
}

// statementContainsThrow checks if a statement contains a throw (including nested)
func (c *Checker) statementContainsThrow(stmt parser.Statement) bool {
	switch node := stmt.(type) {
	case *parser.ThrowStatement:
		return true
	case *parser.BlockStatement:
		return c.blockContainsThrow(node)
	case *parser.IfStatement:
		// Check both branches
		if c.statementContainsThrow(node.Consequence) {
			return true
		}
		if node.Alternative != nil && c.statementContainsThrow(node.Alternative) {
			return true
		}
		return false
	case *parser.ExpressionStatement:
		// Could contain throw in nested expressions, but for now we'll keep it simple
		return false
	default:
		// For other statement types, assume no throw for simplicity
		return false
	}
}

// GetProgram returns the program AST being checked
func (c *Checker) GetProgram() *parser.Program {
	return c.program
}

// extractInferredTypeArguments extracts the inferred type arguments from a solved type inference
// It returns an ordered list of types that matches the order of type parameters in the generic type
// fillTypeArguments gives the type parameters solution leaves out what tsc
// gives a class's type parameters `new` leaves uninferred: the default, else
// the constraint, with the arguments before it substituted in, else unknown.
func (c *Checker) fillTypeArguments(params []*types.TypeParameter, solution map[*types.TypeParameter]types.Type) []types.Type {
	args := make([]types.Type, len(params))
	byName := make(map[string]types.Type, len(params))
	for i, tp := range params {
		t, ok := solution[tp]
		switch {
		case ok:
		case tp.Default != nil:
			t = c.substituteTypes(tp.Default, byName)
		case tp.Constraint != nil:
			t = c.substituteTypes(tp.Constraint, byName)
		default:
			t = types.Unknown
		}
		args[i] = t
		byName[tp.Name] = t
	}
	return args
}

func (c *Checker) extractInferredTypeArguments(genericType *types.GenericType, originalSig, inferredSig *types.Signature) []types.Type {
	// Create a map from type parameter to inferred type by comparing original and inferred signatures
	solution := make(map[*types.TypeParameter]types.Type)

	// Helper to extract type parameter mappings by comparing types
	var extractMappings func(original, inferred types.Type)
	extractMappings = func(original, inferred types.Type) {
		switch origType := original.(type) {
		case *types.TypeParameterType:
			// Found a type parameter - map it to the inferred type
			solution[origType.Parameter] = inferred
		case *types.ArrayType:
			if infArray, ok := inferred.(*types.ArrayType); ok {
				extractMappings(origType.ElementType, infArray.ElementType)
			}
		case *types.UnionType:
			if infUnion, ok := inferred.(*types.UnionType); ok && len(origType.Types) == len(infUnion.Types) {
				for i := range origType.Types {
					extractMappings(origType.Types[i], infUnion.Types[i])
				}
			}
			// Add more cases as needed
		}
	}

	// Compare parameter types
	for i := range originalSig.ParameterTypes {
		if i < len(inferredSig.ParameterTypes) {
			extractMappings(originalSig.ParameterTypes[i], inferredSig.ParameterTypes[i])
		}
	}

	// What only the expected type says (`const o: O<number> = new O()`), or
	// a parameter type not taken apart above, shows in the instance type.
	if orig, ok := originalSig.ReturnType.(*types.ObjectType); ok {
		if inst, ok := inferredSig.ReturnType.(*types.ObjectType); ok && len(orig.GenericArgs) == len(inst.GenericArgs) {
			for i, arg := range orig.GenericArgs {
				if tp, ok := arg.(*types.TypeParameterType); ok && !inst.GenericArgs[i].Equals(arg) {
					solution[tp.Parameter] = inst.GenericArgs[i]
				}
			}
		}
	}

	typeArgs := c.fillTypeArguments(genericType.TypeParameters, solution)

	return typeArgs
}

// ----------------------------------------------------------------------------
// Module System: Environment Setup and Integration
// ----------------------------------------------------------------------------

// EnableModuleMode sets up the checker for module-aware type checking
func (c *Checker) EnableModuleMode(modulePath string, moduleLoader modules.ModuleLoader) {
	if c.env == nil {
		// Create a base environment
		c.env = NewEnvironment()
	}

	c.moduleEnv = NewModuleEnvironment(c.env, modulePath, moduleLoader)
	c.moduleLoader = moduleLoader
}

// IsModuleMode returns true if the checker is in module-aware mode
func (c *Checker) IsModuleMode() bool {
	return c.moduleEnv != nil
}

// DisableModuleMode type-checks subsequent programs as scripts (no ESM module environment).
func (c *Checker) DisableModuleMode() {
	c.moduleEnv = nil
}

// GetImportBindings returns all import bindings from the module environment
// This is used by the compiler to synchronize import information
func (c *Checker) GetImportBindings() map[string]*ImportBinding {
	if !c.IsModuleMode() {
		return nil
	}
	return c.moduleEnv.ImportedNames
}

// GetModuleExports returns the exports from the current module (if in module mode)
func (c *Checker) GetModuleExports() map[string]types.Type {
	debugPrintf("// [Checker GetModuleExports] Called. moduleEnv=%v\n", c.moduleEnv != nil)
	if c.moduleEnv != nil {
		exports := c.moduleEnv.GetAllExports()
		augmentations := c.takeAugmentations(c.moduleEnv.ModulePath)
		for i := range augmentations {
			c.mergeAugmentation(exports, &augmentations[i])
		}
		if checkerDebug {
			debugPrintf("// [Checker GetModuleExports] Returning %d exports\n", len(exports))
		}
		return exports
	}
	debugPrintf("// [Checker GetModuleExports] No moduleEnv, returning empty map\n")
	return make(map[string]types.Type)
}

// ----------------------------------------------------------------------------
// Module System: Import/Export Type Checking
// ----------------------------------------------------------------------------

// checkImportDeclaration handles type checking for import statements
func (c *Checker) checkImportDeclaration(node *parser.ImportDeclaration) {
	if node.Source == nil {
		c.addError(node, "import statement missing source module")
		return
	}

	c.checkDeferredImportClause(node)
	c.checkImportAttributesModule(node.AttributesToken, node.IsTypeOnly, node.Attributes)

	sourceModulePath := node.Source.Value
	debugPrintf("// [Checker] Processing import from: %s (IsTypeOnly: %v)\n", sourceModulePath, node.IsTypeOnly)

	// Handle bare imports (side-effect only)
	if len(node.Specifiers) == 0 {
		if node.ClauseToken != nil && node.Source.Token != nil && node.ClauseToken.StartPos != node.Source.Token.StartPos && !c.isSelfModule(sourceModulePath) {
			// `import {} from "m"` has an (empty) import clause: unlike a
			// side-effect import, its module must resolve.
			c.reportUnresolvedModule(node.Source)
		}
		debugPrintf("// [Checker] Bare import (side effects only): %s\n", sourceModulePath)
		// For bare imports, we just need to ensure the module can be resolved
		// No bindings are created in the local environment
		return
	}

	for _, spec := range node.Specifiers {
		if named, ok := spec.(*parser.ImportNamedSpecifier); ok && named.Imported != nil {
			c.reportStringModuleName(named.Imported.Token, named.Imported)
		}
	}
	if c.isSelfModule(sourceModulePath) {
		c.pendingSelfImports = append(c.pendingSelfImports, node)
		return
	}
	c.reportUnresolvedModule(node.Source)
	c.checkJSONImport(node, sourceModulePath)
	if c.moduleEnv != nil {
		c.moduleEnv.ESMFormat = c.nodeModuleResolution && nodemodules.IsESMFile(c.currentFilePath())
	}
	// A type-only import may pick its resolution mode (`import type { T }
	// from "pkg" with { "resolution-mode": "require" }`).
	sourceModulePath = withResolutionMode(sourceModulePath, node.IsTypeOnly, node.Attributes)

	// Validate and process import specifiers
	for _, spec := range node.Specifiers {
		switch importSpec := spec.(type) {
		case *parser.ImportDefaultSpecifier:
			// Default import: import defaultName from "module"
			if importSpec.Local == nil {
				c.addError(node, "import default specifier missing local name")
				continue
			}

			localName := importSpec.Local.Value
			c.processImportBinding(localName, sourceModulePath, "default", ImportDefault, node.IsTypeOnly)

		case *parser.ImportNamedSpecifier:
			// Named import: import { name } or import { name as alias }
			if importSpec.Local == nil || importSpec.Imported == nil {
				c.addError(node, "import named specifier missing names")
				continue
			}

			localName := importSpec.Local.Value
			importedName := importSpec.Imported.Value
			// Use per-specifier type-only flag if available, otherwise fall back to declaration-level flag
			isTypeOnly := importSpec.IsTypeOnly || node.IsTypeOnly
			c.processImportBinding(localName, sourceModulePath, importedName, ImportNamed, isTypeOnly)
			c.reportMissingNamedImport(node, importSpec, sourceModulePath)

		case *parser.ImportNamespaceSpecifier:
			// Namespace import: import * as name from "module"
			if importSpec.Local == nil {
				c.addError(node, "import namespace specifier missing local name")
				continue
			}

			localName := importSpec.Local.Value
			c.processImportBinding(localName, sourceModulePath, "*", ImportNamespace, node.IsTypeOnly)

		default:
			c.addError(node, fmt.Sprintf("unknown import specifier type: %T", spec))
		}
	}
}

// processImportBinding handles the binding of an imported name
// importedTypeAlias is what an imported name means in a type position: a
// class (a constructor type) stands for its instance type.
func importedTypeAlias(t types.Type) types.Type {
	if pair, ok := t.(*types.ExportPair); ok {
		return pair.Type
	}
	if g, ok := t.(*types.GenericType); ok && g.InstanceType != nil {
		return g.InstanceType // a generic class: ZodType<Output, Def, Input>
	}
	if objType, ok := t.(*types.ObjectType); ok && len(objType.ConstructSigs()) > 0 {
		if ret := objType.ConstructSigs()[0].ReturnType; ret != nil {
			return ret
		}
	}
	return t
}

// importedValue is what an imported name means in a value position: an
// exported namespace (export { z } of an import * as z, or of a namespace
// declaration) is its value shape.
func importedValue(t types.Type) types.Type {
	if pair, ok := t.(*types.ExportPair); ok {
		return pair.Value
	}
	if ns, ok := t.(*types.NamespaceType); ok {
		return ns.ValueShape
	}
	return t
}

func (c *Checker) processImportBinding(localName, sourceModule, sourceName string, importType ImportBindingType, isTypeOnly bool) {
	// If we're in module mode, use the module environment for proper tracking
	if c.IsModuleMode() {
		c.moduleEnv.DefineImport(localName, sourceModule, sourceName, importType)
		c.moduleEnv.ImportedNames[localName].IsTypeOnly = isTypeOnly
		if !isTypeOnly {
			c.moduleEnv.ImportedNames[localName].TypeOnlyVia = c.sourceExportTypeOnly(sourceModule, sourceName)
		}
		c.bindImport(localName, importType, isTypeOnly)
	} else {
		// Fallback: bind to 'any' type in regular environment
		// For type-only imports, don't create runtime bindings
		if !isTypeOnly {
			c.env.Define(localName, types.Any, false)
			debugPrintf("// [Checker] Imported %s: %s = any (no module mode)\n", localName, sourceName)
		} else {
			debugPrintf("// [Checker] Skipped import binding for type-only import %s (no module mode)\n", localName)
		}
	}
}

// bindImport binds the import localName to the type its source module
// exports, on the type side and (unless type-only) the value side.
func (c *Checker) bindImport(localName string, importType ImportBindingType, isTypeOnly bool) {
	sourceName := c.moduleEnv.ImportedNames[localName].SourceName
	if c.importsShorthandAmbient(c.moduleEnv.ImportedNames[localName].SourceModule) {
		// Everything a shorthand ambient module (`declare module "m";`)
		// exports is any, its namespace included.
		c.env.DefineTypeAlias(localName, types.Any)
		if !isTypeOnly && !c.env.Update(localName, types.Any) {
			c.env.Define(localName, types.Any, false)
		}
		return
	}
	{
		// Try to resolve the actual type from the source module
		resolvedType := c.moduleEnv.ResolveImportedType(localName)
		if resolvedType != nil && resolvedType != types.Any {
			if checkerDebug {
				debugPrintf("// [Checker] Imported %s: %s = %s (resolved, type-only: %v)\n", localName, sourceName, resolvedType.String(), isTypeOnly)
			}

			// Register the imported type in the local type environment for type annotation resolution
			// For classes (constructor types), register the instance type (not the constructor)
			typeAliasValue := importedTypeAlias(resolvedType)
			valueType := importedValue(resolvedType)
			if objType, ok := resolvedType.(*types.ObjectType); ok && importType == ImportNamespace {
				// import * as z: in a type position z.T names the module's
				// exported type T (z.infer<typeof S>), so the type side is a
				// namespace. The value side is the plain object.
				ns := moduleNamespace(localName, objType.Props())
				// A type-only export is no member of the namespace object.
				for name := range c.sourceTypeOnlyExports(c.moduleEnv.ImportedNames[localName].SourceModule) {
					delete(ns.ValueShape.Properties, name)
				}
				typeAliasValue, valueType = ns, ns.ValueShape
			}
			c.env.DefineTypeAlias(localName, typeAliasValue)
			if pair, ok := resolvedType.(*types.ExportPair); ok && pair.Namespace != nil {
				c.env.recordMergedNamespace(localName, pair.Namespace)
			}
			debugPrintf("// [Checker] Registered imported type %s in local type environment\n", localName)

			// For type-only imports, don't register in the value environment
			if !isTypeOnly {
				// Update the value environment with the resolved type
				// This covers classes (ConstructSignatures), functions (CallSignatures), and other exports
				if !c.env.Update(localName, valueType) {
					// Fallback: define instead of update (in case DefineImport didn't pre-define)
					c.env.Define(localName, valueType, false)
				}
				debugPrintf("// [Checker] Registered imported value %s in value environment: %T\n", localName, resolvedType)
			} else {
				debugPrintf("// [Checker] Skipped value environment registration for type-only import %s\n", localName)
			}
		} else {
			debugPrintf("// [Checker] Imported %s: %s = any (unresolved, type-only: %v)\n", localName, sourceName, isTypeOnly)
			// Even if unresolved, we should still register the name as a type alias if it's type-only
			// This allows type annotations to work even when the actual type can't be resolved at compile time
			// A plain import names a type too, as any when its module cannot
			// say what it is: an import cycle resolves through the module's
			// declarations (cycle_exports.go), but a value declared later
			// than a cycle needs it is still unresolved here, and a type
			// parameter defaulting to it would lose its default (a false
			// TS2707 on every bare FastifyReply).
			c.env.DefineTypeAlias(localName, types.Any)
			if isTypeOnly {
				debugPrintf("// [Checker] Registered unresolved type-only import %s as type alias\n", localName)
			} else {
				// The value binding is still real and usable at runtime (e.g. a namespace
				// import whose type can't be statically resolved) - register it as `any`
				// so later references (including `export { name }`) can resolve it,
				// mirroring the no-module-mode fallback path below (paserati#424).
				c.env.Define(localName, types.Any, false)
				debugPrintf("// [Checker] Registered unresolved import %s as any\n", localName)
			}
		}
	}
}

// moduleNamespace is a module's namespace: its exported types on the type
// side and the module namespace object (its exported values) on the value side.
func moduleNamespace(name string, exports map[string]types.Type) *types.NamespaceType {
	ns := types.NewNamespaceType(name)
	// The module namespace object exists at runtime, so the namespace in a
	// value position is that object, never TS2708.
	ns.Instantiated = true
	ns.ValueShape = types.NewObjectType()
	for exportName, t := range exports {
		ns.TypeMembers[exportName] = importedTypeAlias(t)
		ns.ValueShape.SetProperty(exportName, importedValue(t))
		if pair, ok := t.(*types.ExportPair); ok && pair.Namespace != nil {
			if ns.Merged == nil {
				ns.Merged = map[string]*types.NamespaceType{}
			}
			ns.Merged[exportName] = pair.Namespace
		}
	}
	return ns
}

// importTypeNamespace is the namespace of the module `import("x")` names in a
// type, loading the module on first use. It is nil (after TS2307) when the
// module cannot be loaded.
func (c *Checker) importTypeNamespace(node *parser.ImportTypeExpression) *types.NamespaceType {
	spec := withResolutionMode(node.Specifier, true, map[string]string{"resolution-mode": node.ResolutionMode})
	if ns, ok := c.importTypeCache[spec]; ok {
		return ns
	}
	var ns *types.NamespaceType
	if c.moduleLoader != nil {
		from := ""
		if c.moduleEnv != nil {
			from = c.moduleEnv.ModulePath
		} else if c.source != nil {
			from = c.source.Path
		}
		if loaded, err := c.moduleLoader.LoadModule(spec, from); err == nil {
			if rec, ok := loaded.(*modules.ModuleRecord); ok {
				ns = moduleNamespace(fmt.Sprintf("import(%q)", node.Specifier), rec.Exports)
			}
		}
	}
	if ns == nil {
		c.reportModuleNotFound(node.Source, node.Specifier)
	}
	if c.importTypeCache == nil {
		c.importTypeCache = map[string]*types.NamespaceType{}
	}
	c.importTypeCache[spec] = ns
	return ns
}

// checkExportNamedDeclaration handles type checking for named export statements
func (c *Checker) checkExportNamedDeclaration(node *parser.ExportNamedDeclaration) {
	c.checkImportAttributesModule(node.AttributesToken, node.IsTypeOnly, node.Attributes)
	for _, spec := range node.Specifiers {
		if es, ok := spec.(*parser.ExportNamedSpecifier); ok {
			c.reportStringModuleNameExpr(es.Local)
			if es.Exported != es.Local {
				c.reportStringModuleNameExpr(es.Exported)
			}
		}
	}
	if c.functionNestingDepth > 0 || c.blockDepth > 0 {
		c.addErrorWithCode(node, errors.TS1184, "Modifiers cannot appear here.")
		// The declaration is still checked and, outside functions, binds
		// its names in the module scope as tsc's export symbols do.
		if node.Declaration != nil {
			c.visit(node.Declaration)
			if c.functionNestingDepth == 0 {
				c.hoistNestedExportBindings(node.Declaration)
			}
		}
		return
	}
	if node.Declaration != nil {
		// Direct export: export const x = 1; export function foo() {}
		debugPrintf("// [Checker] Processing direct export declaration\n")
		c.visit(node.Declaration)

		if iface, ok := node.Declaration.(*parser.InterfaceDeclaration); ok && node.IsDefault && iface.Name != nil {
			// export default interface I {}: only the default export.
			if t, found := c.env.ResolveType(iface.Name.Value); found && c.IsModuleMode() {
				c.moduleEnv.DefineExport(iface.Name.Value, "default", t, node.Declaration)
			}
			return
		}
		// Extract and register exported names
		c.processExportDeclaration(node.Declaration)
		c.hoistNestedExportBindings(node.Declaration)

	} else if len(node.Specifiers) > 0 {
		// Named exports: export { x, y } or export { x } from "module"
		debugPrintf("// [Checker] Processing named export specifiers\n")

		if node.Source != nil {
			// Re-export: export { x } from "module"
			sourceModule := node.Source.Value
			c.reportUnresolvedModule(node.Source)
			debugPrintf("// [Checker] Re-export from: %s\n", sourceModule)

			for _, spec := range node.Specifiers {
				if exportSpec, ok := spec.(*parser.ExportNamedSpecifier); ok {
					localName := getExportSpecName(exportSpec.Local)
					exportName := getExportSpecName(exportSpec.Exported)

					if c.IsModuleMode() {
						c.moduleEnv.DefineReExport(exportName, sourceModule, localName, node.IsTypeOnly || exportSpec.IsTypeOnly)
						debugPrintf("// [Checker] Re-exported: %s as %s from %s\n", localName, exportName, sourceModule)
					}
				}
			}
		} else {
			// Local export: export { x, y }
			// Validate that the exported names exist in current scope and register them
			for _, spec := range node.Specifiers {
				if exportSpec, ok := spec.(*parser.ExportNamedSpecifier); ok {
					if exportSpec.Local == nil {
						c.addError(node, "export specifier missing local name")
						continue
					}

					localName := getExportSpecName(exportSpec.Local)
					exportName := getExportSpecName(exportSpec.Exported)

					// Check if the local name exists in current scope. A type
					// alias or interface has no value binding, so `export type
					// { T as U }` and `export { T }` find it on the type side.
					localType, _, exists := c.env.Resolve(localName)
					if t, found := c.env.ResolveType(localName); found {
						// A namespace is exported whole, so importers get
						// both its value shape and its types.
						if _, isNs := t.(*types.NamespaceType); isNs || !exists || node.IsTypeOnly || exportSpec.IsTypeOnly {
							localType, exists = t, true
						}
					}
					if exists {
						// Register the export in module environment
						if c.IsModuleMode() {
							c.moduleEnv.DefineExport(localName, exportName, localType, nil)
							if b := c.moduleEnv.ExportedNames[exportName]; b != nil && (node.IsTypeOnly || exportSpec.IsTypeOnly) {
								b.IsTypeOnly = true
							}
						}
						if checkerDebug {
							debugPrintf("// [Checker] Exported: %s as %s (type: %s)\n", localName, exportName, localType.String())
						}
					} else {
						c.addError(node, fmt.Sprintf("exported name '%s' not found in current scope", localName))
					}
				}
			}
		}
	}
}

// checkExportDefaultDeclaration handles type checking for default export statements
func (c *Checker) checkExportDefaultDeclaration(node *parser.ExportDefaultDeclaration) {
	if node.Declaration == nil {
		c.addError(node, "export default statement missing declaration")
		return
	}

	debugPrintf("// [Checker] Processing default export\n")

	// Type check the default export expression. `export default X`
	// re-exports X, which may be a type-only import.
	if ident, isIdent := node.Declaration.(*parser.Identifier); isIdent {
		c.defaultExportName = ident.Value
		saved := c.typeOnlyUseAllowed
		c.typeOnlyUseAllowed = true
		c.visit(node.Declaration)
		c.typeOnlyUseAllowed = saved
	} else if c.defaultClasses[node] == nil || node.Declaration.GetComputedType() == nil {
		c.visit(node.Declaration)
	}

	// Register the default export
	if c.IsModuleMode() {
		exportType := node.Declaration.GetComputedType()
		if fn, ok := node.Declaration.(*parser.FunctionLiteral); ok && node.IsDeclaration && fn.Name != nil {
			exportType = c.exportedFunctionType(fn)
		}
		if exportType == nil {
			exportType = types.Any
		}

		c.moduleEnv.DefineExport("default", "default", exportType, nil)
		if checkerDebug {
			debugPrintf("// [Checker] Default export registered (type: %s)\n", exportType.String())
		}
	} else {
		debugPrintf("// [Checker] Default export processed (no module mode)\n")
	}
}

// checkExportAllDeclaration handles type checking for export all statements
func (c *Checker) checkExportAllDeclaration(node *parser.ExportAllDeclaration) {
	c.checkImportAttributesModule(node.AttributesToken, node.IsTypeOnly, node.Attributes)
	c.reportStringModuleNameExpr(node.Exported)
	if node.Source == nil {
		c.addError(node, "export * statement missing source module")
		return
	}

	sourceModule := node.Source.Value
	if checkerDebug {
		debugPrintf("// [Checker] Processing export%s * from: %s\n",
			func() string {
				if node.IsTypeOnly {
					return " type"
				} else {
					return ""
				}
			}(), sourceModule)
	}

	if node.Exported != nil {
		// export * as name from "module" or export * as "string" from "module"
		c.reportUnresolvedModule(node.Source)
		var exportName string
		switch exp := node.Exported.(type) {
		case *parser.Identifier:
			exportName = exp.Value
		case *parser.StringLiteral:
			exportName = exp.Value
		}
		debugPrintf("// [Checker] Export all as namespace: %s\n", exportName)

		if c.IsModuleMode() {
			// This creates a namespace export that contains all exports from the source module
			c.moduleEnv.DefineReExport(exportName, sourceModule, "*", node.IsTypeOnly)
		}
	} else {
		// export * from "module" - re-exports all named exports (but not default)
		debugPrintf("// [Checker] Export all (anonymous) from: %s\n", sourceModule)

		if c.IsModuleMode() {
			// Mark dependency first
			c.moduleEnv.Dependencies[sourceModule] = true

			// Resolve and expand exports from the source module
			if c.moduleLoader != nil {
				moduleRecord, err := c.moduleLoader.LoadModule(sourceModule, c.source.Path)
				if err != nil {
					c.reportModuleNotFound(node, sourceModule)
					return
				}

				// Get all export names from the source module (excluding default export)
				exportNames := moduleRecord.GetExportNames()
				if checkerDebug {
					debugPrintf("// [Checker] Source module '%s' has %d exports: %v\n", sourceModule, len(exportNames), exportNames)
				}

				// Create individual re-export bindings for each named export
				for _, exportName := range exportNames {
					if prev := c.moduleEnv.ExportedNames[exportName]; prev != nil && !prev.IsReExport {
						continue // a local export shadows the star export
					}
					if exportName != "default" { // Skip default export in export *
						debugPrintf("// [Checker] Re-exporting '%s' from '%s'\n", exportName, sourceModule)
						c.moduleEnv.DefineReExport(exportName, sourceModule, exportName, node.IsTypeOnly)
					}
				}

				if checkerDebug {
					debugPrintf("// [Checker] Completed export * expansion for %d exports from '%s'\n", len(exportNames), sourceModule)
				}
			} else {
				c.addError(node, "module loader not available for resolving exports")
			}
		}
	}
}

// processExportDeclaration processes a declaration that's being exported directly
// hoistNestedExportBindings binds the names of an exported variable
// declaration left inside a statement (`if (c) export const x: T;`, a
// recovered parse) in the module scope too: tsc declares export symbols in
// the module's exports wherever they appear.
func (c *Checker) hoistNestedExportBindings(decl parser.Statement) {
	if c.fileScope == nil || c.env == c.fileScope {
		return
	}
	switch decl.(type) {
	case *parser.LetStatement, *parser.ConstStatement, *parser.VarStatement:
	default:
		return
	}
	for _, name := range parser.DeclaredNames(decl) {
		if t, isConst, ok := c.env.Resolve(name); ok {
			if _, own := c.fileScope.symbols[name]; !own {
				c.fileScope.Define(name, t, isConst)
			}
		}
	}
}

func (c *Checker) processExportDeclaration(decl parser.Statement) {
	switch node := decl.(type) {
	case *parser.LetStatement, *parser.ConstStatement, *parser.VarStatement,
		*parser.ObjectDestructuringDeclaration, *parser.ArrayDestructuringDeclaration,
		*parser.DeclarationGroup:
		// Every name the declaration binds is exported, not just the first
		// declarator - and a destructuring pattern binds several. This used to
		// read the statement's legacy first-declarator Name field, which
		// exported one name from a multi-declarator clause and nothing at all
		// from a destructuring declaration (`export const {a} = obj`).
		if !c.IsModuleMode() {
			return
		}
		for _, localName := range parser.DeclaredNames(decl) {
			// The declaration has already been checked, so its bindings are in
			// the environment with their inferred or annotated types.
			exportType, _, exists := c.env.Resolve(localName)
			if !exists {
				exportType = types.Any
			}
			c.moduleEnv.DefineExport(localName, localName, exportType, decl)
			if checkerDebug {
				debugPrintf("// [Checker] Exported declaration binding: %s (type: %s)\n", localName, exportType.String())
			}
		}

	case *parser.ExpressionStatement:
		// Functions and classes are expressions wrapped in ExpressionStatement
		switch expr := node.Expression.(type) {
		case *parser.FunctionLiteral:
			if expr.Name != nil {
				localName := expr.Name.Value
				exportType := c.exportedFunctionType(expr)
				if exportType == nil {
					exportType = types.Any
				}

				if c.IsModuleMode() {
					c.moduleEnv.DefineExport(localName, localName, exportType, decl)
				}
				if checkerDebug {
					debugPrintf("// [Checker] Exported function: %s (type: %s)\n", localName, exportType.String())
				}
			}

		case *parser.ClassExpression:
			if expr.Name != nil {
				localName := expr.Name.Value
				exportType := expr.GetComputedType()
				if exportType == nil {
					exportType = types.Any
				}

				if c.IsModuleMode() {
					c.moduleEnv.DefineExport(localName, localName, exportType, decl)
				}
				if checkerDebug {
					debugPrintf("// [Checker] Exported class: %s (type: %s)\n", localName, exportType.String())
				}
			}

		case *parser.EnumDeclaration:
			if expr.Name != nil {
				localName := expr.Name.Value
				exportType := expr.GetComputedType()
				if exportType == nil {
					exportType = types.Any
				}

				if c.IsModuleMode() {
					c.moduleEnv.DefineExport(localName, localName, exportType, decl)
				}
				if checkerDebug {
					debugPrintf("// [Checker] Exported enum: %s (type: %s)\n", localName, exportType.String())
				}
			}

		case *parser.FunctionSignature:
			// `export function f(): T;` in a declaration file is ambient.
			if expr.Declare || c.inDeclarationFile() {
				c.processExportDeclaration(expr)
			}

		default:
			debugPrintf("// [Checker] Exported expression: %T\n", expr)
		}

	case *parser.ClassDeclaration:
		if node.Name != nil {
			localName := node.Name.Value
			// Look up the constructor type from the environment (already processed in Pass 1)
			exportType, _, exists := c.env.Resolve(localName)
			if !exists {
				exportType = types.Any
			}
			if c.IsModuleMode() {
				c.moduleEnv.DefineExport(localName, localName, exportType, decl)
			}
			if checkerDebug {
				debugPrintf("// [Checker] Exported class declaration: %s (type: %s)\n", localName, exportType.String())
			}
		}

	case *parser.InterfaceDeclaration:
		if node.Name != nil {
			localName := node.Name.Value
			// For interfaces, look up in the type environment
			exportType, exists := c.env.ResolveType(localName)
			if !exists {
				exportType = types.Any
			}

			if c.IsModuleMode() {
				c.moduleEnv.DefineExport(localName, localName, exportType, decl)
			}
			if checkerDebug {
				debugPrintf("// [Checker] Exported interface: %s (type: %s)\n", localName, exportType.String())
			}
		}

	case *parser.TypeAliasStatement:
		if node.Name != nil {
			localName := node.Name.Value
			// For type aliases, look up in the type environment
			exportType, exists := c.env.ResolveType(localName)
			if !exists {
				exportType = types.Any
			}

			if c.IsModuleMode() {
				c.moduleEnv.DefineExport(localName, localName, exportType, decl)
			}
			if checkerDebug {
				debugPrintf("// [Checker] Exported type: %s (type: %s)\n", localName, exportType.String())
			}
		}

	case *parser.FunctionSignature:
		// `export declare function f(): T;` (each overload signature names the
		// same binding, so exporting it again is harmless).
		if node.Name != nil && c.IsModuleMode() {
			if fnType, _, exists := c.env.Resolve(node.Name.Value); exists {
				c.moduleEnv.DefineExport(node.Name.Value, node.Name.Value, fnType, decl)
			}
		}

	case *parser.NamespaceDeclaration:
		// `export namespace N` / `export declare namespace util`: exported
		// whole, so importers get both its value shape and its types
		// (util.OmitKeys<T, K>).
		if node.Name != nil && !node.AmbientModule && c.IsModuleMode() {
			if nsType, exists := c.env.ResolveType(node.Name.Value); exists {
				c.moduleEnv.DefineExport(node.Name.Value, node.Name.Value, nsType, decl)
			}
		}

	default:
		debugPrintf("// [Checker] Exported unknown declaration type: %T\n", decl)
	}
}

// getAssignmentErrorTypes returns appropriate type strings for assignment error messages
func (c *Checker) getAssignmentErrorTypes(sourceType, targetType types.Type) (string, string) {
	var sourceTypeStr, targetTypeStr string

	// For most cases, use literal types for source to match TypeScript behavior
	sourceTypeStr = sourceType.String()

	targetTypeStr = targetType.String()

	return sourceTypeStr, targetTypeStr
}

// getEnumAssignmentErrorTypes returns appropriate type strings for enum assignment error messages
func (c *Checker) getEnumAssignmentErrorTypes(sourceType, targetType types.Type) (string, string) {
	var sourceTypeStr, targetTypeStr string

	// An enum target can hold literal members, so the source literal is kept
	// (TypeScript reports `Type '7' is not assignable to type 'Color'`).
	sourceTypeStr = sourceType.String()

	// For enum target types, use the enum name or full string representation
	if enumType, ok := targetType.(*types.UnionType); ok {
		// Check if this is an enum union type
		if len(enumType.Types) > 0 {
			if types.IsEnumMemberType(enumType.Types[0]) {
				if memberType, ok := enumType.Types[0].(*types.EnumMemberType); ok {
					targetTypeStr = memberType.EnumName
				} else {
					targetTypeStr = targetType.String()
				}
			} else {
				targetTypeStr = targetType.String()
			}
		} else {
			targetTypeStr = targetType.String()
		}
	} else {
		targetTypeStr = targetType.String()
	}

	return sourceTypeStr, targetTypeStr
}

// isEnumType checks if a type is an enum type
func (c *Checker) isEnumType(t types.Type) bool {
	if enumType, ok := t.(*types.UnionType); ok {
		if len(enumType.Types) > 0 {
			return types.IsEnumMemberType(enumType.Types[0])
		}
	}
	// Also check for specific enum member literal types
	return types.IsEnumMemberType(t)
}

// isGeneratorType checks if a type is a Generator type
func (c *Checker) isGeneratorType(t types.Type) bool {
	if instantiatedType, ok := t.(*types.InstantiatedType); ok {
		if instantiatedType.Generic != nil {
			return instantiatedType.Generic.Name == "Generator"
		}
	}
	return false
}

func (c *Checker) isAsyncGeneratorType(t types.Type) bool {
	if instantiatedType, ok := t.(*types.InstantiatedType); ok {
		if instantiatedType.Generic != nil {
			return instantiatedType.Generic.Name == "AsyncGenerator"
		}
	}
	return false
}

// isInAsyncContext checks if we're currently inside an async function or async generator
func (c *Checker) isInAsyncContext() bool {
	// Top level is async (TLA support) or we're inside an async function
	return c.functionNestingDepth == 0 || c.inAsyncFunction
}

// getNextAnonymousId generates a unique ID for anonymous classes
func (c *Checker) getNextAnonymousId() int {
	c.anonymousClassCounter++
	return c.anonymousClassCounter
}

// programHasModuleSyntax reports whether the program has top-level import or
// export syntax, which makes it a module (its declarations are module-scoped).
// IsModuleProgram reports whether a parsed file is a module (has an import or
// export), not a script whose top-level declarations are global.
func IsModuleProgram(program *parser.Program) bool { return programHasModuleSyntax(program) }

func programHasModuleSyntax(program *parser.Program) bool {
	for _, stmt := range program.Statements {
		switch stmt.(type) {
		case *parser.ImportDeclaration, *parser.ExportNamedDeclaration,
			*parser.ExportDefaultDeclaration, *parser.ExportAllDeclaration, *parser.ExportAssignment:
			return true
		case *parser.ImportEqualsDeclaration:
			// `import x = require("m")` makes a module; `import x = N.M` does
			// only when exported.
			if ie := stmt.(*parser.ImportEqualsDeclaration); ie.Require != nil || ie.IsExported {
				return true
			}
		}
	}
	return false
}

// sameParameterTypes reports whether two signatures take identical parameter
// types (used to decide whether overloads yield one contextual signature).
func sameParameterTypes(a, b *types.Signature) bool {
	if len(a.ParameterTypes) != len(b.ParameterTypes) {
		return false
	}
	for i := range a.ParameterTypes {
		if a.ParameterTypes[i] == nil || b.ParameterTypes[i] == nil || !a.ParameterTypes[i].Equals(b.ParameterTypes[i]) {
			return false
		}
	}
	return true
}

// markClassPlaceholder records a Pass 0 class or interface type that its
// declaration has not filled in yet: types computed against it before then (in hoisted
// aliases) are deferred rather than judged against an empty object.
func (c *Checker) markClassPlaceholder(t *types.ObjectType) {
	t.Pending = true
}

// valueScope is a lookup of value names in the current scope, kept with a
// type that may be resolved in another module.
func (c *Checker) valueScope() func(name string) (types.Type, bool) {
	env := c.env
	return func(name string) (types.Type, bool) {
		t, _, found := env.Resolve(name)
		return t, found
	}
}

// exportedAmbientSignature returns the signature of `export declare function`.
func exportedAmbientSignature(node *parser.ExportNamedDeclaration, inDeclarationFile bool) *parser.FunctionSignature {
	var decl parser.Node = node.Declaration
	if es, ok := decl.(*parser.ExpressionStatement); ok {
		decl = es.Expression
	}
	if sig, ok := decl.(*parser.FunctionSignature); ok && (sig.Declare || inDeclarationFile) && sig.Name != nil {
		return sig
	}
	return nil
}

// reportUnresolvedModule reports TS2307 when the module a declaration names
// cannot be loaded (ambient module declarations included, which the loader
// resolves). Without a module loader nothing is checked.
func (c *Checker) reportUnresolvedModule(source *parser.StringLiteral) {
	if source == nil || c.moduleLoader == nil || c.isSelfModule(source.Value) {
		return
	}
	loaded, err := c.moduleLoader.LoadModule(source.Value, c.currentFilePath())
	if c.checkNodeImportExtension(source, false) {
		return
	}
	if err != nil {
		if c.reportUntypedModule(source) {
			return
		}
		c.reportModuleNotFound(source, source.Value)
		return
	}
	if rec, ok := loaded.(*modules.ModuleRecord); ok {
		c.checkArbitraryExtension(source, rec.ResolvedPath)
	}
	c.checkNodeImportFormat(source, loaded)
}

// mergedTupleContext is the tuple whose element at each position is the
// union of candidates' there, when candidates are two or more tuples of one
// length without optional or rest elements; nil otherwise.
func mergedTupleContext(candidates []types.Type) *types.TupleType {
	if len(candidates) < 2 {
		return nil
	}
	var tuples []*types.TupleType
	for _, t := range candidates {
		tuple, ok := t.(*types.TupleType)
		if !ok || tuple.RestElementType != nil || slices.Contains(tuple.OptionalElements, true) {
			return nil
		}
		if len(tuples) > 0 && len(tuple.ElementTypes) != len(tuples[0].ElementTypes) {
			return nil
		}
		tuples = append(tuples, tuple)
	}
	elems := make([]types.Type, len(tuples[0].ElementTypes))
	for i := range elems {
		members := make([]types.Type, len(tuples))
		for j, tuple := range tuples {
			members[j] = tuple.ElementTypes[i]
		}
		elems[i] = types.NewUnionType(members...)
	}
	return &types.TupleType{ElementTypes: elems}
}

// tupleCandidatesByArity drops the tuple candidates an array literal without
// spreads has too few or too many elements for.
func tupleCandidatesByArity(lit *parser.ArrayLiteral, candidates []types.Type) []types.Type {
	for _, e := range lit.Elements {
		if _, isSpread := e.(*parser.SpreadElement); isSpread {
			return candidates
		}
	}
	n := len(lit.Elements)
	var kept []types.Type
	for _, t := range candidates {
		if tuple, ok := t.(*types.TupleType); ok {
			required := 0
			for i := range tuple.ElementTypes {
				if i >= len(tuple.OptionalElements) || !tuple.OptionalElements[i] {
					required = i + 1
				}
			}
			if n < required || tuple.RestElementType == nil && n > len(tuple.ElementTypes) {
				continue
			}
		}
		kept = append(kept, t)
	}
	if len(kept) == 0 {
		return candidates
	}
	return kept
}

// reportImplicitAnyAmbientVars reports TS7005 for an ambient variable without
// a type annotation (`declare var x;`), which tsc types as an implicit any.
func (c *Checker) reportImplicitAnyAmbientVars(declare bool, decls []*parser.VarDeclarator) {
	if !c.noImplicitAny || !(declare || c.inAmbientNamespace || c.inDeclarationFile()) {
		return
	}
	// `declare` in a block or function body is misplaced (TS1184), and a
	// file with parse errors may have lost the declarator's type or
	// initializer.
	if c.blockDepth > 0 || c.functionNestingDepth > 0 || c.grammarErrorsSuppressed() {
		return
	}
	for _, d := range decls {
		if d.Name == nil || d.TypeAnnotation != nil || d.Value != nil || d.DefiniteAssignment || c.reportedImplicitAnyVars[d] {
			continue
		}
		if c.reportedImplicitAnyVars == nil {
			c.reportedImplicitAnyVars = map[*parser.VarDeclarator]bool{}
		}
		c.reportedImplicitAnyVars[d] = true
		c.addErrorWithCode(d.Name, "TS7005", fmt.Sprintf("Variable '%s' implicitly has an 'any' type.", d.Name.Value))
	}
}

// literalPatternKey is the property name a destructuring key names
// statically: an identifier, a string literal, or a computed string
// literal (`{ ["show"]: s }`).
func literalPatternKey(key parser.Expression) (string, bool) {
	switch k := key.(type) {
	case *parser.Identifier:
		return k.Value, true
	case *parser.StringLiteral:
		return k.Value, true
	case *parser.ComputedPropertyName:
		if lit, ok := k.Expr.(*parser.StringLiteral); ok {
			return lit.Value, true
		}
	}
	return "", false
}
