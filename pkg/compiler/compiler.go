package compiler

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"sort"
	"strings"

	"github.com/nooga/paserati/pkg/checker"
	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/modules"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/source"
	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

// Define a placeholder register value for 'undefined' case
// Also used temporarily for recursive function definition
const nilRegister Register = 255 // Or another value guaranteed not to be used

// UpvalueCaptureType indicates where to capture a variable from when creating a closure.
type UpvalueCaptureType byte

const (
	// CaptureFromUpvalue captures from the enclosing closure's upvalues array.
	// The index is the upvalue index in the parent closure (8-bit, 0-255).
	CaptureFromUpvalue UpvalueCaptureType = 0

	// CaptureFromRegister captures from a register in the current call frame.
	// The index is the register number.
	CaptureFromRegister UpvalueCaptureType = 1

	// CaptureFromSpill captures from a spill slot in the current call frame.
	// The index is the spill slot index (8-bit, 0-255). The VM creates a closed upvalue directly.
	CaptureFromSpill UpvalueCaptureType = 2

	// CaptureFromSpill16 captures from a spill slot with a 16-bit index (256-65535).
	// Used when spill slot index exceeds 255. Requires 2 bytes for the index.
	CaptureFromSpill16 UpvalueCaptureType = 3

	// CaptureFromUpvalue16 captures from the enclosing closure's upvalues array with a 16-bit index (256-65535).
	// Used when upvalue index exceeds 255. Requires 2 bytes for the index.
	CaptureFromUpvalue16 UpvalueCaptureType = 4
)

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

// The pattern-name enumeration below lives in pkg/parser
// (parser.CollectPatternNames and friends) - it is a pure AST query, and the
// checker needs the same answer for module export registration. These are thin
// aliases kept so the existing call sites read unchanged.

// collectDestructuringNames extracts variable names from object destructuring properties
func collectDestructuringNames(props []*parser.DestructuringProperty, rest *parser.DestructuringElement, seen map[string]bool, names *[]string) {
	parser.CollectObjectPatternNames(props, rest, seen, names)
}

// collectArrayDestructuringNames extracts variable names from array destructuring elements
func collectArrayDestructuringNames(elements []*parser.DestructuringElement, seen map[string]bool, names *[]string) {
	parser.CollectArrayPatternNames(elements, seen, names)
}

// extractDestructuringVarNames extracts all variable names from an ObjectDestructuringDeclaration
func extractDestructuringVarNames(decl *parser.ObjectDestructuringDeclaration) []string {
	return parser.DeclaredNames(decl)
}

// extractArrayDestructuringVarNames extracts all variable names from an ArrayDestructuringDeclaration
func extractArrayDestructuringVarNames(decl *parser.ArrayDestructuringDeclaration) []string {
	return parser.DeclaredNames(decl)
}

// collectVarDeclarations recursively collects all var declaration names from statements.
// This is used for var hoisting - var declarations are hoisted to the top of their
// function/script scope and initialized to undefined.
func collectVarDeclarations(stmts []parser.Statement) []string {
	var names []string
	seen := make(map[string]bool)

	var collect func(stmt parser.Statement)
	collect = func(stmt parser.Statement) {
		if stmt == nil {
			return
		}
		switch s := stmt.(type) {
		case *parser.VarStatement:
			if s.Declare {
				break
			}
			for _, decl := range s.Declarations {
				if decl.Name != nil && !seen[decl.Name.Value] {
					names = append(names, decl.Name.Value)
					seen[decl.Name.Value] = true
				}
			}
		case *parser.ObjectDestructuringDeclaration:
			// Only hoist if it's a 'var' declaration (Token.Literal == "var")
			if s.Token.Literal == "var" {
				collectDestructuringNames(s.Properties, s.RestProperty, seen, &names)
			}
		case *parser.ArrayDestructuringDeclaration:
			// Only hoist if it's a 'var' declaration (Token.Literal == "var")
			if s.Token.Literal == "var" {
				collectArrayDestructuringNames(s.Elements, seen, &names)
			}
		case *parser.DeclarationGroup:
			for _, inner := range s.Declarations {
				collect(inner)
			}
		case *parser.BlockStatement:
			if s != nil && s.Statements != nil {
				for _, inner := range s.Statements {
					collect(inner)
				}
			}
		case *parser.IfStatement:
			if s.Consequence != nil {
				collect(s.Consequence)
			}
			if s.Alternative != nil {
				collect(s.Alternative)
			}
		case *parser.WhileStatement:
			if s.Body != nil {
				collect(s.Body)
			}
		case *parser.DoWhileStatement:
			if s.Body != nil {
				collect(s.Body)
			}
		case *parser.ForStatement:
			if s.Initializer != nil {
				collect(s.Initializer)
			}
			if s.Body != nil {
				collect(s.Body)
			}
		case *parser.ForInStatement:
			// For-in head can be a var declaration - including a destructuring
			// pattern (`for (var {w} in o)`), which the VarStatement-only check
			// this replaces missed entirely, leaving w unhoisted and its later
			// read a ReferenceError. collect ignores head shapes that declare
			// nothing (an assignment to an existing binding).
			if s.Variable != nil {
				collect(s.Variable)
			}
			if s.Body != nil {
				collect(s.Body)
			}
		case *parser.ForOfStatement:
			// For-of head can be a var declaration, pattern included - see the
			// ForInStatement case above.
			if s.Variable != nil {
				collect(s.Variable)
			}
			if s.Body != nil {
				collect(s.Body)
			}
		case *parser.SwitchStatement:
			if s.Cases != nil {
				for _, caseClause := range s.Cases {
					if caseClause != nil && caseClause.Body != nil && caseClause.Body.Statements != nil {
						for _, inner := range caseClause.Body.Statements {
							collect(inner)
						}
					}
				}
			}
		case *parser.TryStatement:
			if s.Body != nil {
				collect(s.Body)
			}
			if s.CatchClause != nil && s.CatchClause.Body != nil {
				collect(s.CatchClause.Body)
			}
			if s.FinallyBlock != nil {
				collect(s.FinallyBlock)
			}
		case *parser.WithStatement:
			if s.Body != nil {
				collect(s.Body)
			}
		case *parser.LabeledStatement:
			if s.Statement != nil {
				collect(s.Statement)
			}
		case *parser.ExportNamedDeclaration:
			// `export var X` wraps the actual declaration in Declaration; unwrap
			// it so exported vars get the same hoisting as unexported ones - see
			// collectLetConstDeclarations's identical case and paserati#117/#451.
			// Without this, a top-level function forward-referencing an
			// `export var` declared later in the same file throws "X is not
			// defined" when the file is loaded as an imported module (module
			// top-level statements compile in source order, so the var's
			// DefineGlobal hasn't run yet; hoisting it here, alongside the
			// function's own hoisting, fixes that).
			collect(s.Declaration)
		}
	}

	for _, stmt := range stmts {
		collect(stmt)
	}
	return names
}

// collectLetConstDeclarations collects top-level let and const declaration names from statements.
// Unlike var, let/const are block-scoped, so we only collect from the immediate statement list.
// This is used for TDZ (Temporal Dead Zone) - let/const must be initialized with the
// Uninitialized marker at script start, and only get their actual value when the declaration
// line is executed. Accessing them before declaration triggers a ReferenceError.
func collectLetConstDeclarations(stmts []parser.Statement) (names []string, consts map[string]bool) {
	consts = make(map[string]bool)
	seen := make(map[string]bool)

	markConsts := func(from int) {
		for _, name := range names[from:] {
			consts[name] = true
		}
	}
	var visit func(stmt parser.Statement)
	visit = func(stmt parser.Statement) {
		if stmt == nil {
			return
		}
		n := len(names)
		switch s := stmt.(type) {
		case *parser.LetStatement:
			// EVERY declarator, not just the first. s.Name is the legacy
			// first-declaration alias, so `let a = 1, b = 2` used to pre-register
			// only a - leaving b with no TDZ marker, which made a
			// before-declaration read of b report "b is not defined" instead of
			// "Cannot access 'b' before initialization".
			if !s.Declare {
				parser.CollectDeclaredNames(s, seen, &names)
			}
		case *parser.ConstStatement:
			if !s.Declare {
				parser.CollectDeclaredNames(s, seen, &names)
				markConsts(n)
			}
		case *parser.ObjectDestructuringDeclaration:
			// let/const destructuring
			if s.Token.Literal == "let" || s.Token.Literal == "const" {
				collectDestructuringNames(s.Properties, s.RestProperty, seen, &names)
				if s.Token.Literal == "const" {
					markConsts(n)
				}
			}
		case *parser.ArrayDestructuringDeclaration:
			// let/const destructuring
			if s.Token.Literal == "let" || s.Token.Literal == "const" {
				collectArrayDestructuringNames(s.Elements, seen, &names)
				if s.Token.Literal == "const" {
					markConsts(n)
				}
			}
		case *parser.DeclarationGroup:
			for _, inner := range s.Declarations {
				visit(inner)
			}
		case *parser.ExportNamedDeclaration:
			// `export const X = ...` / `export let X = ...` wrap the actual
			// declaration in Declaration; unwrap it so exported let/const get
			// the same pre-registration (and, at the call site above, the
			// same symbol-table DefineGlobal) as unexported ones. Without
			// this, a hoisted function's body compiled before this export
			// statement is reached can't forward-reference it at all -- see
			// paserati#117.
			visit(s.Declaration)
		}
	}
	for _, stmt := range stmts {
		visit(stmt)
	}
	return names, consts
}

// collectClassDeclarations collects the names of this module's own top-level
// class declarations (including `export class X {}`), the same way
// collectLetConstDeclarations does for let/const - see its comment and
// paserati#117. (`export default class X {}` is a separate AST shape not
// handled here.) A class declaration only registers its own
// name in the symbol table when compileClassDeclaration itself runs, at the
// class statement's sequential position; a hoisted function compiled ahead
// of that position that references the class by name needs to know it
// belongs to this module (for the namespaced moduleGlobalKey fallback in
// compileIdentifier) rather than being a genuinely external/undeclared
// global.
func collectClassDeclarations(stmts []parser.Statement) []string {
	var names []string
	seen := make(map[string]bool)

	var visit func(stmt parser.Statement)
	visit = func(stmt parser.Statement) {
		if stmt == nil {
			return
		}
		switch s := stmt.(type) {
		case *parser.ClassDeclaration:
			if !s.Declare && s.Name != nil && s.Name.Value != "" && !seen[s.Name.Value] {
				names = append(names, s.Name.Value)
				seen[s.Name.Value] = true
			}
		case *parser.ExportNamedDeclaration:
			visit(s.Declaration)
		}
	}
	for _, stmt := range stmts {
		visit(stmt)
	}
	return names
}

// collectEnumAndNamespaceDeclarations collects the names of the top-level enums
// and namespaces that stmts create at run time.
func collectEnumAndNamespaceDeclarations(stmts []parser.Statement) []string {
	var names []string
	for _, stmt := range stmts {
		if exp, ok := stmt.(*parser.ExportNamedDeclaration); ok && exp != nil {
			stmt = exp.Declaration
		}
		switch d := stmt.(type) {
		case *parser.NamespaceDeclaration:
			if createsNamespaceObject(d) {
				names = append(names, d.Name.Value)
			}
		case *parser.ExpressionStatement:
			if enum, ok := d.Expression.(*parser.EnumDeclaration); ok && enum.Name != nil && !isAmbientEnum(enum) {
				names = append(names, enum.Name.Value)
			}
		}
	}
	return names
}

// createsNamespaceObject reports whether a namespace exists at run time: one
// with only types in it does not.
func createsNamespaceObject(d *parser.NamespaceDeclaration) bool {
	return d != nil && d.Name != nil && d.Body != nil && !d.Declare && !d.AmbientModule && parser.IsInstantiatedNamespace(d.Body)
}

// --- New: Loop Context for Break/Continue ---
type LoopContext struct {
	// IsLabeledBlock marks the context of a labeled statement that is not a
	// loop: only a break that names the label leaves it.
	IsLabeledBlock bool
	// Optional label for this loop/statement
	Label string
	// Start of the loop condition check (target for continue in while)
	LoopStartPos int
	// Start of the update expression (target for continue in for)
	// Set to LoopStartPos for while loops
	ContinueTargetPos int
	// List of bytecode positions where OpJump placeholders for break statements start.
	// These need to be patched later to the loop's end address.
	BreakPlaceholderPosList []int
	// List of bytecode positions where OpJump placeholders for continue statements start.
	ContinuePlaceholderPosList []int
	// Iterator cleanup information for for...of loops using iterator protocol
	IteratorCleanup *IteratorCleanupInfo
	// Completion value register for this loop (for break/continue to set to undefined per UpdateEmpty)
	CompletionReg Register
	// #132: registers/spill slots backing a let/const/class declared directly
	// in this loop's body (at any nesting depth, but not crossing into a
	// nested function or a nested loop's own body - those register/track
	// against their own, innermost LoopContext instead). ECMAScript's
	// CreatePerIterationEnvironment gives each iteration of the body a fresh
	// copy of these bindings; closing any open upvalue pointing at them right
	// before the next iteration starts achieves the same effect: a closure
	// created in one iteration keeps that iteration's value instead of
	// sharing the register/slot's final value with every other iteration's
	// closures. Populated while the body compiles (see declareLoopBodyLocal*
	// helpers) and closed alongside the loop header's own per-iteration
	// registers.
	BodyPerIterationRegs   []Register
	BodyPerIterationSpills []uint16
	// WithDepth and WithCount snapshot currentFuncWithDepth/currentFuncWithCount
	// when the context is pushed, so break/continue leaving `with` bodies can
	// drop their with objects (see emitWithTruncate).
	WithDepth int
	WithCount int
}

// IteratorCleanupInfo tracks iterator objects that need cleanup on early exit
type IteratorCleanupInfo struct {
	// Register containing the iterator object (has .return() method)
	IteratorReg Register
	// IsAsync marks a for-await loop, whose close (AsyncIteratorClose)
	// awaits the result of return()
	IsAsync bool
	// Left is the code inside the loop that runs after leaving it
	// (see leaveStatements)
	Left []codeRange
}

const debugCompiler = false // Set to true to trace compiler output
const debugCompilerStats = false
const debugCompiledCode = false // Enable disassembly output
const debugPrint = false        // Enable debug output

// Feature flag: Enable Tail Call Optimization
const enableTCO = true // Set to false to disable TCO for baseline testing

func debugPrintf(format string, args ...interface{}) {
	if debugCompiler {
		fmt.Printf(format, args...)
	}
}

type CompilerStats struct {
	BytesGenerated int
}

// Compiler transforms an AST into bytecode.
type Compiler struct {
	// Enum objects under construction, for merged declarations (compile_enum.go).
	enumRegistry map[enumRegistryKey]*compiledEnum
	nestedEnums  map[enumRegistryKey]uint16 // global slots of enums below the top level

	chunk              *vm.Chunk
	regAlloc           *RegisterAllocator
	currentSymbolTable *SymbolTable
	enclosing          *Compiler
	freeSymbols        []*Symbol
	errors             []errors.PaseratiError
	loopContextStack   []*LoopContext
	compilingFuncName  string
	typeChecker        *checker.Checker // Holds the checker instance
	stats              *CompilerStats

	// --- NEW: Global Variable Indexing for Performance ---
	// Maps global variable names to their assigned indices (only for top-level compiler)
	globalIndices map[string]int
	// Count of global variables assigned so far (only for top-level compiler)
	globalCount int
	// Unified heap allocator for coordinating global indices across modules
	heapAlloc *HeapAlloc
	// loadedViaModuleLoader is true when this compiler instance was created by
	// the module loader's compiler factory to compile a specific file resolved
	// by import (or the entry file under RunFile/RunModule). It is false for
	// the persistent session compiler used by RunString/REPL/eval, where a
	// synthetic module name is reused across separate Compile() calls and
	// top-level bindings must stay plain-name-keyed for that sharing to work.
	// See #103: only compilers with this flag set namespace a top-level
	// module-scope class's heap slot by module path, so same-named classes in
	// unrelated modules don't alias the same global.
	loadedViaModuleLoader bool
	// line tracking
	line int
	// Anonymous class counter for generating unique names
	anonymousClassCounter int

	// --- NEW: Constant Register Cache for Performance ---
	// Maps constant index to register that currently holds it
	constantCache map[uint16]Register

	// currentNamespaceAccess is non-nil while compiling inside a TypeScript
	// namespace body. It is the AST expression that evaluates to the
	// namespace's runtime object (e.g. Identifier("N") or
	// MemberExpression(Identifier("Outer"), "Inner")). Used by nested
	// namespace declarations to chain off the parent.
	currentNamespaceAccess parser.Expression

	// mergedNamespaces maps a namespace body to the namespace's other bodies.
	mergedNamespaces map[*parser.BlockStatement][]*parser.BlockStatement

	// --- Block Scope Tracking ---
	isCompilingFunctionBody bool          // Track if we're compiling the function body BlockStatement itself
	tryDepth                int           // Number of enclosing try blocks (any kind: try-catch, try-finally, try-catch-finally)
	tryContextStack         []*TryContext // The try statements around the current code
	withBlockDepth          int           // Total with blocks (inherited, for unresolved var lookup)
	currentFuncWithDepth    int           // With blocks in current function only (NOT inherited, for local var lookup)
	currentFuncWithCount    int           // With statements compiled so far in current function (NOT inherited)

	// --- Strict Mode Inheritance ---
	inheritedStrictMode bool // Inherited strict mode from eval context

	// --- Upvalue Optimization ---
	hasLocalCaptures bool // True if any nested closure captures locals from this function

	// --- Phase 5: Module Bindings ---
	moduleBindings *ModuleBindings      // Module-aware binding resolver
	moduleLoader   modules.ModuleLoader // Reference to module loader

	// --- Module Import Deduplication ---
	processedModules map[string]bool // Track modules already processed to avoid duplicate OpEvalModule
	// moduleRequestPos is where in the source each of chunk.ModuleRequests is
	// first requested, which is what orders them (see requestModule).
	moduleRequestPos []int

	// --- Type Error Handling ---
	ignoreTypeErrors bool // When true, compilation continues despite type errors
	// notAlwaysStrict turns off TypeScript mode's implicit strictness
	// (--alwaysStrict false): a script is then strict only by directive.
	notAlwaysStrict bool
	skipTypeCheck   bool // When true, type checker is not run at all (for pure JS mode)

	// --- NEW: Class Context for super() support ---
	compilingSuperClassName string // Name of parent class when compiling derived class constructor

	// pendingFieldInitStatements holds a derived class's `this.field = ...`
	// initializer statements (plus private-method/accessor setup) while
	// compiling its constructor. Rather than trying to splice these into the
	// constructor's AST next to wherever super() textually appears - which
	// only works when super() is its own top-level statement or comma chain
	// (see #180) and silently misses it inside e.g. an `if` condition's
	// comma expression (#504, a real shape produced by minifiers folding
	// `super(); this.x = t;` into one `if (super(), this.x = t, cond)`) -
	// compileSuperConstructorCall/compileSpreadSuperCall compile these
	// statements inline immediately after binding `this`, at every syntactic
	// super() call site, matching how the spec actually ties instance field
	// initialization to evaluating the SuperCall itself rather than to its
	// enclosing statement.
	pendingFieldInitStatements []parser.Statement

	// --- Tail Call Optimization ---
	inTailPosition bool // True when compiling tail-positioned expression

	// --- Function Context Tracking ---
	isAsync                 bool // True when compiling async function
	isGenerator             bool // True when compiling generator function
	isArrowFunction         bool // True when compiling arrow function (no own arguments binding)
	isFunctionBody          bool // True when compiling a function body (has implicit 'arguments' binding, not module-level)
	isMethodCompilation     bool // True when compiling a method that will have [[HomeObject]] (class/object method)
	isClassFieldInitializer bool // True when compiling a class field initializer (eval shouldn't access 'arguments')

	// --- Direct Eval Tracking ---
	hasDirectEval             bool                // True when function contains direct eval call (needs scope descriptor)
	inDefaultParamScope       bool                // True when compiling a default parameter expression
	hasEvalInDefaultParam     bool                // True when direct eval was found in a default parameter expression
	hasLexicalArguments       bool                // True when this function declares a let/const named 'arguments'
	hasEvalInFieldInitializer bool                // True when direct eval was found in a class field initializer
	allLocalNames             map[Register]string // Tracks all local variable allocations for ScopeDescriptor
	lexicalScopes             [][]string          // let/const/class names of the enclosing scopes in this function, outermost first
	evalEnvSyms               []string            // eval env bindings this level contributes, innermost first (compile_eval_env.go)
	evalEnvBypass             parser.Node         // node compileViaEvalEnv is compiling statically (skip its env check)

	// --- Parameter TDZ Tracking ---
	currentDefaultParamIndex int      // Index of parameter whose default we're compiling (-1 if not in default scope)
	parameterList            []string // Ordered list of parameter names for TDZ checking

	// --- Caller Scope for Direct Eval Compilation ---
	callerScopeDesc *vm.ScopeDescriptor // Scope descriptor from caller (for direct eval compilation)

	// --- Indirect Eval Mode ---
	isIndirectEval     bool // True when compiling indirect eval code (let/const should be local, not global)
	newTargetAvailable bool // True if new.target is available in current context (false for indirect eval at global scope)

	// --- Script Mode for Function Constructor ---
	forceScriptMode bool // True when compiling code from Function() constructor (import.meta not allowed)

	// --- Parameter Names Tracking ---
	parameterNames map[string]bool // Set of parameter names for current function (for var hoisting)

	// --- Register Spilling Support ---
	nextSpillSlot uint16 // Next available spill slot index (0-65534)

	// --- Reach of other code into this function's variables (compile_compound.go) ---
	seenArguments         bool             // this function or an arrow in it has used its arguments object
	seenDirectEval        bool             // a direct eval in or inside this function has been compiled
	outermostLoop         parser.Node      // outermost loop being compiled, nil outside of loops
	outermostLoopCaptures *loopCaptureInfo // what functions in it can reach, once asked for

	// --- Scope Boundary Tracking ---
	// scopeBoundary marks the first symbol table that belongs to an enclosing compiler.
	// When walking the Outer chain, we stop at this table to avoid crossing compiler boundaries.
	// For top-level compilers, this is nil.
	scopeBoundary *SymbolTable

	// --- Private Field Brand Tracking ---
	// Each class gets a unique brand ID to distinguish private fields with the same name
	// across different classes (e.g., Parent.#field vs Child.#field)
	privateBrandCounter     int                // Global counter for brand IDs (at top-level compiler)
	currentPrivateBrand     int                // Current class brand ID (0 if not in a class)
	currentPrivateBrandInfo PrivateBrandInfo   // Current class brand info including declared fields
	privateBrandStack       []PrivateBrandInfo // Stack for nested classes (with declared field tracking)

	// --- Computed Field Key Pre-evaluation ---
	// Maps property index to synthetic variable name for pre-computed field keys
	// Per ECMAScript, computed property keys must be evaluated at class definition time, not instantiation
	computedFieldKeyVars map[int]string

	// --- Decorator Support ---
	// Pre-evaluated decorators for the current class being compiled
	currentClassDecorators []*decoratorInfo
	// lastCallEnd is the offset just past the most recently emitted call
	// instruction, for naming call sites (see recordCallSiteName).
	lastCallEnd int
	// currentInstanceInitializers names the hidden binding holding the
	// initializers non-static method decorators add (see
	// RunInitializersStatement); empty when the class being compiled has none.
	currentInstanceInitializers string
	// currentStaticInitializerThis holds the class constructor while its
	// static members are set up (inStaticMemberSetup), the receiver of static
	// method decorators' initializers.
	currentStaticInitializerThis Register
	inStaticMemberSetup          bool
}

// NewCompiler creates a new *top-level* Compiler.
func NewCompiler() *Compiler {
	return &Compiler{
		chunk:              vm.NewChunk(),
		regAlloc:           NewRegisterAllocator(),
		currentSymbolTable: NewSymbolTable(),
		enclosing:          nil,
		freeSymbols:        []*Symbol{},
		errors:             []errors.PaseratiError{},
		loopContextStack:   make([]*LoopContext, 0),
		compilingFuncName:  "<script>",
		typeChecker:        nil, // Initialized to nil, can be set externally
		stats:              &CompilerStats{},
		globalIndices:      make(map[string]int),
		globalCount:        0,
		line:               -1,
		constantCache:      make(map[uint16]Register),
		processedModules:   make(map[string]bool),
		allLocalNames:      make(map[Register]string),
	}
}

// SetChecker allows injecting an external checker instance.
// This is used by the driver for REPL sessions.
func (c *Compiler) SetChecker(checker *checker.Checker) {
	c.typeChecker = checker
}

// SetIgnoreTypeErrors sets whether to continue compilation despite type errors
// SetAlwaysStrict mirrors --alwaysStrict for type-checked code (default on).
func (c *Compiler) SetAlwaysStrict(strict bool) {
	c.notAlwaysStrict = !strict
}

func (c *Compiler) SetIgnoreTypeErrors(ignore bool) {
	c.ignoreTypeErrors = ignore
}

// SetSkipTypeCheck sets whether to completely skip type checking
// When true, the type checker is not run at all (for pure JS mode with no type annotations)
func (c *Compiler) SetSkipTypeCheck(skip bool) {
	c.skipTypeCheck = skip
}

// SetHeapAlloc sets the heap allocator for coordinating global indices
func (c *Compiler) SetHeapAlloc(heapAlloc *HeapAlloc) {
	c.heapAlloc = heapAlloc
}

// SetLoadedViaModuleLoader marks this compiler as compiling a specific file
// resolved by the module loader (an import target, or the entry file under
// RunFile/RunModule), as opposed to the persistent session compiler reused
// across separate RunString/REPL/eval calls under a synthetic module name.
// See the loadedViaModuleLoader field comment and #103.
func (c *Compiler) SetLoadedViaModuleLoader(v bool) {
	c.loadedViaModuleLoader = v
}

// IsLoadedViaModuleLoader reports whether this compiler was created by the
// module loader's compiler factory (see SetLoadedViaModuleLoader).
func (c *Compiler) IsLoadedViaModuleLoader() bool {
	return c.loadedViaModuleLoader
}

// AllocSpillSlot allocates a new spill slot for storing a variable when registers are exhausted.
// Returns the spill slot index (0-65534). Panics if spill slots are exhausted.
func (c *Compiler) AllocSpillSlot() uint16 {
	if c.nextSpillSlot == 65535 {
		panic("Compiler Error: Ran out of spill slots!")
	}
	slot := c.nextSpillSlot
	c.nextSpillSlot++
	return slot
}

// GetHeapAlloc returns the compiler's heap allocator
func (c *Compiler) GetHeapAlloc() *HeapAlloc {
	return c.heapAlloc
}

// moduleGlobalKey returns the heap-allocator key to use for a top-level
// module-scope declaration named name - a class, function, var, let, const,
// enum, or namespace declared directly at a module's top level. When this
// compiler is compiling a file resolved by the module loader (see
// SetLoadedViaModuleLoader), the key is namespaced by the module's resolved
// path so that same-named declarations in unrelated modules don't alias the
// same global heap slot merely because an importer references the bare,
// un-imported name (#103, generalized beyond classes in #106). The symbol
// table still binds the plain name for intra-module resolution; only the
// underlying heap slot's key is namespaced.
//
// The persistent session compiler (RunString/REPL/eval, reused under a
// synthetic module name across separate Compile() calls) keeps the plain
// name so top-level bindings stay visible to later lines the way script-mode
// globals always have - it never has loadedViaModuleLoader set (see that
// field's own comment), which also means eval reusing that same compiler
// (SetIndirectEval) can never reach the namespaced branch here either.
func (c *Compiler) moduleGlobalKey(name string) string {
	// loadedViaModuleLoader is set on the top-level compiler only (by the
	// module loader, right after construction) and is NOT among the fields
	// newFunctionCompiler copies to nested function compilers - unlike
	// heapAlloc, which every global-index lookup already resolves via the
	// same walk-up-to-root (see GetOrAssignGlobalIndex). Without walking up
	// here too, a nested function compiler's own zero-valued
	// loadedViaModuleLoader silently falls through to the "not module mode"
	// branch below, so an identifier reference *inside* a function body
	// computes a different (bare) key than the identical call from the
	// module's own top-level code, which correctly sees the flag - two
	// different heap slots for what should be one binding. See #117.
	topCompiler := c
	for topCompiler.enclosing != nil {
		topCompiler = topCompiler.enclosing
	}
	if c.IsModuleMode() && topCompiler.loadedViaModuleLoader && c.moduleBindings != nil && c.moduleBindings.ModulePath != "" {
		return c.moduleBindings.ModulePath + "\x00" + name
	}
	return name
}

// unresolvedGlobalKey is the heap key for a name the symbol table could not
// resolve at this point in compilation. Usually that is a genuinely external
// global and the bare name is right. The exception is one of this module's own
// top-level var/let/const/class declarations that simply hasn't compiled yet
// (a hoisted function body compiles before the module's sequential statements
// are reached): its declaration will write to a moduleGlobalKey-namespaced
// slot, so the reference must use that same key or it lands on a different,
// never-written slot ("X is not defined", or a silently stale value - #117,
// #192). Every not-found fallback that allocates a global index for a user
// identifier must go through here so all of them agree.
func (c *Compiler) unresolvedGlobalKey(name string) string {
	if c.moduleBindings != nil && c.moduleBindings.TopLevelDeclNames[name] {
		return c.moduleGlobalKey(name)
	}
	return name
}

// GetAllGlobalNames returns a snapshot of every name registered in this
// compiler's heap allocator, mapped to its heap index - not just this
// compiler's own exports (see GetExportGlobalIndices for that).
//
// Every module compiler shares one process-wide *HeapAlloc instance (see
// driver.go's compiler-factory setup), so this snapshot reflects every
// top-level name any module has registered so far, regardless of which
// compiler instance GetAllGlobalNames is called on. The module loader calls
// this after each module it compiles and re-syncs it into the VM's heap
// (VM.SyncGlobalNames), so lookups keyed on the VM's own copy - e.g.
// OpTypeofIdentifier's "does this bare name exist at all" check - see a name
// a lazily-compiled dependency module just registered, rather than only
// whatever existed at the moment the entry module finished compiling (#107).
func (c *Compiler) GetAllGlobalNames() map[string]int {
	if c.heapAlloc == nil {
		return nil
	}
	return c.heapAlloc.GetNameToIndexMap()
}

// isDefinedInEnclosingCompiler checks if a symbol table belongs to ANY enclosing compiler's scope chain.
// This helps distinguish between:
// - Variables from outer block scopes in the SAME function (return false) -> use direct register
// - Variables from outer FUNCTION scopes (return true) -> use OpLoadFree (upvalue)
// Note: This recursively checks ALL enclosing compilers, not just the immediate parent.
// This is important for deeply nested closures (e.g., IIFE -> function -> arrow).
func (c *Compiler) isDefinedInEnclosingCompiler(definingTable *SymbolTable) bool {
	if c.enclosing == nil {
		debugPrintf("// [isDefinedInEnclosingCompiler] c.enclosing is nil, returning false\n")
		return false
	}

	debugPrintf("// [isDefinedInEnclosingCompiler] Checking definingTable=%p against c.enclosing.currentSymbolTable=%p (compilingFuncName=%s)\n",
		definingTable, c.enclosing.currentSymbolTable, c.enclosing.compilingFuncName)

	// Walk the immediate enclosing compiler's symbol table chain
	for table := c.enclosing.currentSymbolTable; table != nil; table = table.Outer {
		debugPrintf("// [isDefinedInEnclosingCompiler]   Walking table=%p\n", table)
		if table == definingTable {
			debugPrintf("// [isDefinedInEnclosingCompiler]   MATCH FOUND! Returning true\n")
			return true
		}
	}

	debugPrintf("// [isDefinedInEnclosingCompiler]   No match in immediate enclosing, recursing...\n")
	// Recursively check grandparent and beyond
	return c.enclosing.isDefinedInEnclosingCompiler(definingTable)
}

// isInCurrentScopeChain checks if a symbol table is part of this compiler's scope chain.
// This walks the Outer chain from currentSymbolTable but STOPS at scopeBoundary
// (which marks where the parent compiler's scope begins).
// Used for closure emission to correctly identify variables that are local to the current function
// vs variables from outer functions that need upvalue capture.
func (c *Compiler) isInCurrentScopeChain(table *SymbolTable) bool {
	for t := c.currentSymbolTable; t != nil && t != c.scopeBoundary; t = t.Outer {
		if t == table {
			return true
		}
	}
	return false
}

// EnableModuleMode enables module-aware compilation with binding resolution
// Parallels the checker's EnableModuleMode method
func (c *Compiler) EnableModuleMode(modulePath string, loader modules.ModuleLoader) {
	c.moduleBindings = NewModuleBindings(modulePath, loader)
	c.moduleLoader = loader

	// If we have a type checker, synchronize import information from it
	if c.typeChecker != nil && c.typeChecker.IsModuleMode() {
		c.syncImportsFromTypeChecker()
	}
}

// IsModuleMode returns true if the compiler is in module mode
func (c *Compiler) IsModuleMode() bool {
	return c.moduleBindings != nil
}

// DisableModuleMode compiles subsequent programs as scripts (no ESM import/export bindings).
func (c *Compiler) DisableModuleMode() {
	c.moduleBindings = nil
}

// SetStrictMode sets the initial strict mode for the compiler
// This is used by eval() to compile code in strict mode when called from strict context
func (c *Compiler) SetStrictMode(strict bool) {
	c.inheritedStrictMode = strict
}

// SetForceScriptMode forces script mode for compilation
// When true, import.meta is not allowed even if the parent is in module mode
// This is used by Function() constructor to compile code as Script (not Module)
func (c *Compiler) SetForceScriptMode(force bool) {
	c.forceScriptMode = force
}

// syncImportsFromTypeChecker synchronizes import information from the type checker
// This ensures that imports processed during type checking are available during compilation
func (c *Compiler) syncImportsFromTypeChecker() {
	debugPrintf("// [Compiler] syncImportsFromTypeChecker called. typeChecker=%v, isModuleMode=%v, moduleBindings=%v\n",
		c.typeChecker != nil,
		c.typeChecker != nil && c.typeChecker.IsModuleMode(),
		c.moduleBindings != nil)

	if c.typeChecker == nil || !c.typeChecker.IsModuleMode() || c.moduleBindings == nil {
		debugPrintf("// [Compiler] syncImportsFromTypeChecker early return\n")
		return
	}

	// Get import bindings from the type checker
	importBindings := c.typeChecker.GetImportBindings()
	if importBindings == nil {
		return
	}

	debugPrintf("// [Compiler] Syncing %d import bindings from type checker\n", len(importBindings))

	// Convert type checker's ImportBinding to compiler's ImportReference
	for localName, binding := range importBindings {
		// Convert ImportBindingType to ImportReferenceType
		var importType ImportReferenceType
		switch binding.ImportType {
		case 0: // ImportDefault from checker
			importType = ImportDefaultRef
		case 1: // ImportNamed from checker
			importType = ImportNamedRef
		case 2: // ImportNamespace from checker
			importType = ImportNamespaceRef
		default:
			importType = ImportNamedRef // Default fallback
		}

		// Imported names must not share unified-heap slots by export name
		// (every module's `parse` / `default` / `SettingsManager` would collide).
		c.moduleBindings.DefineImport(localName, binding.SourceModule, binding.SourceName, importType, -1)

		debugPrintf("// [Compiler] Synced import: %s from %s via OpGetModuleExport\n",
			localName, binding.SourceModule)
	}
}

// GetModuleExports returns all exported values from the current module
func (c *Compiler) GetModuleExports() map[string]vm.Value {
	if c.moduleBindings == nil {
		return make(map[string]vm.Value)
	}
	return c.moduleBindings.GetAllExports()
}

// newFunctionCompiler creates a compiler instance specifically for a function body.
func newFunctionCompiler(enclosingCompiler *Compiler) *Compiler {
	// Pass the checker and module bindings down to nested compilers
	chunk := vm.NewChunk()
	// Inherit strict mode and the source file from enclosing compiler
	chunk.IsStrict = enclosingCompiler.chunk.IsStrict
	chunk.Source = enclosingCompiler.chunk.Source
	chunk.ModulePath = enclosingCompiler.chunk.ModulePath
	return &Compiler{
		chunk:                      chunk,
		regAlloc:                   NewRegisterAllocator(),
		currentSymbolTable:         NewEnclosedSymbolTable(enclosingCompiler.currentSymbolTable),
		enclosing:                  enclosingCompiler,
		freeSymbols:                []*Symbol{},
		errors:                     []errors.PaseratiError{},
		loopContextStack:           make([]*LoopContext, 0),
		compilingFuncName:          "",
		typeChecker:                enclosingCompiler.typeChecker, // Inherit checker from enclosing
		stats:                      enclosingCompiler.stats,
		constantCache:              make(map[uint16]Register),                    // Each function has its own constant cache
		moduleBindings:             enclosingCompiler.moduleBindings,             // Inherit module bindings
		moduleLoader:               enclosingCompiler.moduleLoader,               // Inherit module loader
		compilingSuperClassName:    enclosingCompiler.compilingSuperClassName,    // Inherit super class context
		pendingFieldInitStatements: enclosingCompiler.pendingFieldInitStatements, // Inherit pending field inits (e.g. for super() inside a nested arrow function)
		withBlockDepth:             enclosingCompiler.withBlockDepth,             // Inherit for unresolved var lookups in closure's scope chain
		currentFuncWithDepth:       0,                                            // NOT inherited - function's own locals shadow with-object
		parameterNames:             make(map[string]bool),                        // Track parameter names for var hoisting
		currentDefaultParamIndex:   -1,                                           // Not in default param scope initially
		parameterList:              nil,                                          // Will be set when compiling function parameters
		scopeBoundary:              enclosingCompiler.currentSymbolTable,         // Mark where parent's scope starts
		allLocalNames:              make(map[Register]string),                    // Track all local names for ScopeDescriptor
		isClassFieldInitializer:    enclosingCompiler.isClassFieldInitializer,    // Inherit field initializer context for nested functions
		newTargetAvailable:         true,                                         // Function code; arrow compilers override with the enclosing value
		// Inherit private field brand context - methods need to use the class's brand ID
		// and also need the brand stack to look up fields from enclosing classes
		currentPrivateBrand:     enclosingCompiler.currentPrivateBrand,
		currentPrivateBrandInfo: enclosingCompiler.currentPrivateBrandInfo,
		privateBrandStack:       enclosingCompiler.privateBrandStack, // Inherited so nested can access outer class fields
		// Inherit script mode from Function() constructor - import.meta not allowed in nested functions
		forceScriptMode: enclosingCompiler.forceScriptMode,
	}
}

// Compile traverses the AST, performs type checking using its assigned checker,
// and generates bytecode.
// Returns the generated chunk and any errors encountered (including type errors).
func (c *Compiler) Compile(node parser.Node) (resultChunk *vm.Chunk, resultErrs []errors.PaseratiError) {
	// Which modules this chunk has already emitted OpEvalModule for is a
	// property of the chunk, not of the compiler: a session compiles many
	// entry programs on one compiler, and each must evaluate its own imports
	// (the VM makes OpEvalModule idempotent per realm). Remembering them across
	// compiles left a later program, run in a realm that had not loaded the
	// module yet, without the instruction that does it.
	if c.enclosing == nil && c.processedModules != nil {
		c.processedModules = make(map[string]bool)
	}
	c.moduleRequestPos = nil
	// Register exhaustion (RegisterAllocator.Alloc/AllocContiguous panicking
	// once a function's 255-register budget is used up) and constant-pool
	// exhaustion (Chunk.AddConstant panicking once a chunk's 65,536-entry
	// pool is full, A5) are both raised from hundreds of unchecked call sites
	// throughout the compiler, so it isn't practical to thread a normal error
	// return through all of them. Instead each condition panics with its own
	// typed value, and this top-level recover is the single place that turns
	// either into an ordinary, catchable compile error instead of letting it
	// unwind as a raw Go panic and take the whole process down (issue #239) -
	// nested function literals are compiled synchronously within this same
	// call (see newFunctionCompiler), so this one recover catches either at
	// any nesting depth. Anything else re-panics unchanged: a real compiler
	// bug (nil deref, index out of range, ...) should still fail loudly
	// rather than be laundered into a generic "compile error".
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		var msg string
		switch p := r.(type) {
		case registerExhaustionPanic:
			if p.contiguousCount > 0 {
				// A contiguous-block request (a function's parameter list, or a
				// call/new expression's argument list) exhausted the register
				// file - this is a flat count of parameters/arguments, not
				// nesting depth, so say so directly (paserati#455: the old,
				// unconditional "expression too deeply nested" wording sent
				// that investigation looking for deep nesting/recursion for a
				// while before the real trigger - a plain 239-parameter
				// function - was found).
				msg = fmt.Sprintf("register exhaustion: too many parameters or arguments for one call frame (needs %d contiguous registers, only %d available)",
					p.contiguousCount, registerLimit)
			} else {
				msg = "register exhaustion: expression too deeply nested"
			}
			if p.functionName != "" {
				msg = fmt.Sprintf("%s (in function %q)", msg, p.functionName)
			}
		case vm.ConstantPoolExhaustionPanic:
			msg = fmt.Sprintf("compile error: %s", p.Error())
		default:
			panic(r)
		}
		var src *source.SourceFile
		if c.chunk != nil {
			src = c.chunk.Source
		}
		resultErrs = []errors.PaseratiError{&errors.CompileError{
			Position: errors.Position{Line: c.line, Source: src},
			Msg:      msg,
		}}
	}()

	// --- Type Checking Step ---
	program, ok := node.(*parser.Program)
	if !ok {
		// Compiler currently expects the root node to be a Program.
		// If not, it cannot type check. Return an immediate internal compiler error.
		// We create a placeholder token for the position.
		// TODO: Find a better way to get position info if input isn't a Program.
		placeholderToken := lexer.Token{Line: 1, Column: 1, StartPos: 0, EndPos: 0}
		compileErr := &errors.CompileError{
			Position: errors.Position{
				Line:     placeholderToken.Line,
				Column:   placeholderToken.Column,
				StartPos: placeholderToken.StartPos,
				EndPos:   placeholderToken.EndPos,
			},
			Msg: "compiler error: Compile input must be *parser.Program for type checking",
		}
		// Append to errors list as well
		c.errors = append(c.errors, compileErr)
		return nil, c.errors
	}

	// Script code (a Script, eval code, Function() bodies) cannot contain
	// import or export declarations; reject them before anything tries to
	// bind their names (#620).
	if c.enclosing == nil && (c.forceScriptMode || c.isIndirectEval || c.callerScopeDesc != nil) {
		if errs := c.checkScriptGoalEarlyErrors(program); len(errs) > 0 {
			return nil, errs
		}
	}

	// Use the assigned checker. If none was assigned (e.g., non-REPL), create one.
	if c.typeChecker == nil {
		c.typeChecker = checker.NewChecker()
	}

	// Skip type checking entirely if skipTypeCheck is set (pure JS mode)
	if !c.skipTypeCheck {
		// For direct eval compilation with super binding, tell the checker that super is allowed
		if c.callerScopeDesc != nil && c.callerScopeDesc.HasSuperBinding {
			c.typeChecker.SetAllowSuperInEval(true)
			defer c.typeChecker.SetAllowSuperInEval(false) // Reset after type checking
		}

		// Check if this program has already been type-checked by comparing the AST
		// In module loading flow, the checker is already used to check the program
		if c.typeChecker.GetProgram() != program {
			// Program hasn't been checked yet, perform type checking
			// The checker modifies its own environment state.
			typeErrors := c.typeChecker.Check(program)
			if len(typeErrors) > 0 && !c.ignoreTypeErrors {
				// Found type errors and not ignoring them. Return them immediately.
				// Type errors are already []errors.PaseratiError from the checker.
				return nil, typeErrors
			}
		} else {
			// Program was already type-checked by this checker, skip redundant check
			debugPrintf("// [Compiler] Skipping type check - program already checked by this checker\n")
		}
	} else {
		debugPrintf("// [Compiler] Skipping type check entirely (skipTypeCheck=true)\n")
	}
	// No need to re-assign c.typeChecker here, it was already set or created.
	// --- End Type Checking Step ---

	// A program with syntax errors may be an error-recovered partial tree: it
	// can be type-checked (as above, like tsc) but never compiled.
	if program.HasParseErrors {
		return nil, []errors.PaseratiError{&errors.CompileError{
			Position: errors.Position{Line: 1, Column: 1},
			Msg:      "compiler error: program has syntax errors",
		}}
	}

	// Module code has early errors of its own, which must be reported before
	// any import is loaded (a parse-phase SyntaxError, not a link failure).
	moduleGoal := c.isModuleGoal()
	if moduleGoal {
		c.errors = nil
		c.checkModuleEarlyErrors(program)
		if len(c.errors) == 0 {
			c.checkModuleLinking(program)
		}
		if len(c.errors) > 0 {
			return nil, c.errors
		}
	}

	// Rewrite `using` declarations into try/finally dispose blocks. Runs after
	// type checking so the checker sees the original declarations.
	lowerUsingDeclarations(program)

	// --- Bytecode Compilation Step ---
	c.chunk = vm.NewChunk()
	// Remember which file this bytecode came from, so a runtime error raised
	// while executing it can quote that file rather than the entry script
	// (#148). Nested function compilers inherit it in newFunctionCompiler.
	c.chunk.Source = program.Source
	// And which module, so code in this chunk that runs later (a function
	// called from another module) still resolves import() and import.meta
	// against its own module. Nested function compilers inherit it too.
	if c.moduleBindings != nil {
		c.chunk.ModulePath = c.moduleBindings.ModulePath
	}
	c.regAlloc = NewRegisterAllocator()
	c.currentSymbolTable = NewSymbolTable()
	c.allLocalNames = make(map[Register]string) // Reset local name tracking
	c.evalEnvSyms = nil
	if c.callerScopeDesc != nil {
		c.evalEnvSyms = c.callerScopeDesc.EvalEnvNames
	}

	// Re-populate symbol table with caller locals for direct eval
	// This must be done after resetting the symbol table but before compilation
	// We also need to track which registers need to be populated from caller scope
	var callerLocalRegs []struct {
		reg       Register
		callerIdx int
		isUpvalue bool
	}
	if c.callerScopeDesc != nil {
		for i, name := range c.callerScopeDesc.LocalNames {
			if name != "" {
				reg := c.regAlloc.Alloc()
				c.currentSymbolTable.DefineCallerLocal(name, i)
				// Update the symbol to have a register as well (for upvalue capture)
				if sym, found := c.currentSymbolTable.store[name]; found {
					sym.Register = reg
					if strictImmutable, ok := c.callerScopeDesc.ImmutableNames[name]; ok {
						sym.IsImmutable, sym.IsStrictImmutable = true, strictImmutable
					}
					c.currentSymbolTable.store[name] = sym
					c.allLocalNames[reg] = name
					debugPrintf("// [Compile] Re-populated caller local '%s' at index %d with register R%d\n", name, i, reg)
					callerLocalRegs = append(callerLocalRegs, struct {
						reg       Register
						callerIdx int
						isUpvalue bool
					}{reg, i, false})
				}
			}
		}
		// The caller's upvalues (outer-function bindings, see
		// compile_eval_scope.go) the same way, unless a caller local of the
		// same name shadows them. Past a register budget they are left to
		// the unresolved-name path, which reaches them only from the eval's
		// top level, not from closures it creates.
		for i, name := range c.callerScopeDesc.UpvalueNames {
			if name == "" || c.regAlloc.nextReg > 200 {
				continue
			}
			if _, exists := c.currentSymbolTable.store[name]; exists {
				continue
			}
			reg := c.regAlloc.Alloc()
			upSym := Symbol{Name: name, IsCallerLocal: true, IsCallerUpvalue: true, CallerLocalIndex: i, Register: reg}
			if strictImmutable, ok := c.callerScopeDesc.ImmutableNames[name]; ok {
				upSym.IsImmutable, upSym.IsStrictImmutable = true, strictImmutable
			}
			c.currentSymbolTable.store[name] = upSym
			c.allLocalNames[reg] = name
			callerLocalRegs = append(callerLocalRegs, struct {
				reg       Register
				callerIdx int
				isUpvalue bool
			}{reg, i, true})
		}
	}

	// If the caller is inside a class field initializer, propagate that context
	// This is needed for the "Additional Early Error Rules for Eval Inside Initializer"
	// which forbid 'arguments' in eval code and any nested functions within it
	if c.callerScopeDesc != nil && c.callerScopeDesc.InClassFieldInitializer {
		c.isClassFieldInitializer = true
	}

	// Restore private brand context from caller scope for direct eval
	// This allows eval code to access private fields from enclosing classes
	if c.callerScopeDesc != nil {
		c.restoreBrandContextFromVM(c.callerScopeDesc)
	}

	// Reset per-compilation state to avoid leaking state between eval calls
	c.loopContextStack = nil
	c.tryContextStack = nil
	c.errors = nil
	c.tryDepth = 0
	c.constantCache = nil

	// --- Determine strict mode ---
	// TypeScript mode (type checking enabled): default to strict mode
	// JavaScript mode (type checking disabled or skipped): respect "use strict" directive or inherited strict mode
	c.chunk.IsModule = moduleGoal
	if moduleGoal && c.enclosing == nil {
		c.chunk.ModuleEnv = &vm.ModuleEnvironment{Shared: c.moduleGlobalKey("") == ""}
	}
	if !c.ignoreTypeErrors && !c.skipTypeCheck && !c.notAlwaysStrict {
		// TypeScript mode - always strict
		c.chunk.IsStrict = true
		debugPrintf("[Compile] TypeScript mode - enabling strict mode by default\n")
	} else {
		// JavaScript mode - check for inherited strict mode (from eval context) first
		if c.inheritedStrictMode || moduleGoal {
			// Module code is always strict code.
			c.chunk.IsStrict = true
		} else {
			// Check for "use strict" directive in the directive prologue
			// Per ECMAScript spec, iterate through consecutive string literal ExpressionStatements
			for _, stmt := range program.Statements {
				exprStmt, ok := stmt.(*parser.ExpressionStatement)
				if !ok {
					// Not an ExpressionStatement - directive prologue ends
					break
				}
				strLit, ok := exprStmt.Expression.(*parser.StringLiteral)
				if !ok {
					// ExpressionStatement but not a string literal - directive prologue ends
					break
				}
				// This is a directive - check if it's "use strict". Directive
				// Prologue matching is on raw source text, so a literal with an
				// escape sequence or line continuation must not count.
				if strLit.Value == "use strict" && !strLit.HasEscape {
					c.chunk.IsStrict = true
					debugPrintf("[Compile] Detected 'use strict' directive - enabling strict mode\n")
					break
				}
				// Otherwise it's another directive, continue checking
			}
		}
	}

	// --- Global Symbol Table Initialization (if needed) ---
	// c.defineBuiltinGlobals() // TODO: Define built-ins if any

	// --- Emit OpGetCallerLocal for direct eval caller locals ---
	// This must happen at the start of eval code execution so nested functions
	// can capture the values as upvalues correctly
	for _, callerLocal := range callerLocalRegs {
		c.emitGetCallerBinding(callerLocal.reg, callerLocal.callerIdx, callerLocal.isUpvalue, 0)
		debugPrintf("// [Compile] Emitted OpGetCallerLocal R%d from caller index %d\n", callerLocal.reg, callerLocal.callerIdx)
	}

	// --- Process Runtime Import Declarations FIRST (before hoisted functions) ---
	// This ensures that runtime imported names are available when compiling hoisted function bodies
	// Type-only imports are handled by the type checker and synced via syncImportsFromTypeChecker
	if c.IsModuleMode() {
		debugPrintf("[Compile] Processing runtime import declarations before hoisted functions...\n")
		for _, stmt := range program.Statements {
			if importDecl, ok := stmt.(*parser.ImportDeclaration); ok {
				debugPrintf("[Compile] Pre-processing import from: %s (IsTypeOnly: %v)\n", importDecl.Source.Value, importDecl.IsTypeOnly)

				// Only process runtime imports here, skip type-only imports
				// Type-only imports are already processed by the type checker
				if !importDecl.IsTypeOnly {
					_, err := c.compileNode(importDecl, c.regAlloc.Alloc())
					if err != nil {
						debugPrintf("[Compile] ERROR processing runtime import: %v\n", err)
						// Continue with other imports even if one fails
					}
				} else {
					debugPrintf("[Compile] Skipping type-only import from: %s\n", importDecl.Source.Value)
				}
			}
		}
		debugPrintf("[Compile] Finished pre-processing runtime imports\n")
	}

	// Lexical names a direct eval in this code must not redeclare with var:
	// the code's own top-level let/const/class and, for sloppy direct eval
	// code, the ones its caller had between the call and its var environment.
	// (Module code is strict, so its evals' vars never leave the eval.)
	c.lexicalScopes = nil
	if c.callerScopeDesc != nil && !c.chunk.IsStrict {
		c.pushLexicalScope(c.callerScopeDesc.LexicalBindings)
	}
	if !moduleGoal {
		c.pushLexicalScope(lexicalDeclNames(program.Statements))
	}
	c.checkEvalVarLexicalConflicts(program)

	// --- Pre-register global declaration names BEFORE compiling hoisted functions ---
	// This ensures that when hoisted functions try to assign to global vars,
	// c.GlobalExists() returns true and strict mode doesn't throw ReferenceError.
	// The actual initialization (setting to undefined) happens later.
	// We need to pre-register var, let, and const declarations because they're all
	// globals at module/script scope.
	if c.enclosing == nil {
		if c.moduleBindings != nil {
			lm := newLinkModule("", "", program)
			c.moduleBindings.ExplicitExports = make(map[string]bool, len(lm.local)+len(lm.indirect))
			for name := range lm.local {
				c.moduleBindings.ExplicitExports[name] = true
			}
			for name := range lm.indirect {
				c.moduleBindings.ExplicitExports[name] = true
			}
		}
		// Pre-register var declarations
		varNames := collectVarDeclarations(program.Statements)
		for _, name := range varNames {
			c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
		}
		// Record this module's own top-level var names the same way the
		// let/const branch below records its own (see the comment there) -
		// var's namespaced heap key was just computed above, but nothing
		// told compileIdentifier's fallback to use it, so a hoisted
		// function referencing its own module's top-level var before the
		// var statement itself had compiled got a ReferenceError instead of
		// resolving to the not-yet-initialized (undefined) binding.
		if c.moduleBindings != nil && len(varNames) > 0 {
			if c.moduleBindings.TopLevelDeclNames == nil {
				c.moduleBindings.TopLevelDeclNames = make(map[string]bool, len(varNames))
			}
			for _, name := range varNames {
				c.moduleBindings.TopLevelDeclNames[name] = true
			}
		}
		// Pre-register let/const declarations (except for eval which has different scoping)
		if !c.isIndirectEval && c.callerScopeDesc == nil {
			letConstNames, _ := collectLetConstDeclarations(program.Statements)
			for _, name := range letConstNames {
				c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
			}
			// Record this module's own top-level let/const names (module mode
			// only - moduleGlobalKey is a no-op outside it, so there's nothing
			// to disambiguate) so compileIdentifier's "not found anywhere,
			// treat as an external global" fallback can tell "this module's own
			// not-yet-compiled top-level binding" apart from "a genuinely
			// external/undeclared global" and use the matching namespaced key
			// for the former. Deliberately NOT DefineGlobal on the symbol
			// table here (that broadens "gen" to resolve as global even
			// inside a hoisted function that declares its own local "gen",
			// breaking local-shadows-global - see paserati#117's regression
			// note on generator_nested.ts). This only widens one narrow,
			// already-existing fallback path, not general name resolution.
			if c.moduleBindings != nil {
				if c.moduleBindings.TopLevelDeclNames == nil {
					c.moduleBindings.TopLevelDeclNames = make(map[string]bool, len(letConstNames))
				}
				for _, name := range letConstNames {
					c.moduleBindings.TopLevelDeclNames[name] = true
				}
			}
			debugPrintf("[Compile] Pre-registered %d var and %d let/const names for strict mode checks\n", len(varNames), len(letConstNames))
		} else {
			debugPrintf("[Compile] Pre-registered %d var names for strict mode checks\n", len(varNames))
		}

		// Record this module's own top-level class names into the same
		// fallback set, for the same reason as let/const above. Unlike
		// let/const/var, a class's own global index is reserved lazily by
		// compileClassDeclaration itself (via the same moduleGlobalKey), not
		// pre-assigned here - classes have no runtime value to default-
		// initialize ahead of their declaration, so there is nothing to
		// GetOrAssignGlobalIndex for in advance. Only the *name* needs to be
		// known ahead of time, so an earlier-compiled hoisted function that
		// references this module's own not-yet-declared class (see
		// paserati#119, #117's class-specific counterpart) computes the same
		// namespaced key compileClassDeclaration will later use, instead of
		// a bare key that falls through to a bogus "ReferenceError:
		// AgentSessionRuntime is not defined" (nothing ever writes the bare
		// key). Deliberately NOT DefineGlobal here either, for the same
		// local-shadows-global reason as let/const.
		if !c.isIndirectEval && c.callerScopeDesc == nil && c.moduleBindings != nil {
			classNames := collectClassDeclarations(program.Statements)
			if len(classNames) > 0 {
				if c.moduleBindings.TopLevelDeclNames == nil {
					c.moduleBindings.TopLevelDeclNames = make(map[string]bool, len(classNames))
				}
				for _, name := range classNames {
					c.moduleBindings.TopLevelDeclNames[name] = true
					// Reserve the index too, so a strict-mode assignment to
					// the class binding from a hoisted function compiled
					// ahead of the class (module code is strict) finds it.
					c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
				}
			}
		}

		// And its enum and namespace names, for the same reason: both write a
		// namespaced slot when their declaration runs, and a hoisted function
		// that mentions one is compiled before that.
		if !c.isIndirectEval && c.callerScopeDesc == nil && c.moduleBindings != nil {
			for _, name := range collectEnumAndNamespaceDeclarations(program.Statements) {
				if c.moduleBindings.TopLevelDeclNames == nil {
					c.moduleBindings.TopLevelDeclNames = make(map[string]bool)
				}
				c.moduleBindings.TopLevelDeclNames[name] = true
			}
		}

		// Pre-register hoisted function names as full global symbol-table
		// bindings (not just heap indices, unlike var/let/const above) so a
		// hoisted function's body can forward-reference a sibling hoisted
		// function compiled later in the (alphabetically) sorted order below.
		//
		// Before #106 namespaced these, this "just worked" by accident: an
		// unresolved reference from an earlier-processed function fell
		// through to the general "maybe it's a global" fallback (see the
		// Identifier compile case), which allocated the SAME bare heap key
		// the sibling's own later hoisting step would also use. Once the
		// sibling's own key is namespaced (moduleGlobalKey) but that fallback
		// intentionally stays bare - it also serves genuinely external/
		// undeclared references, which must NOT be namespaced - the two
		// diverge into two different heap slots. Pre-registering the real,
		// namespaced index here (before any hoisted function body compiles)
		// means the forward reference finds it via the symbol table's own
		// IsGlobal/GlobalIndex instead of ever reaching that fallback.
		if program.HoistedDeclarations != nil {
			hoistedNames := make([]string, 0, len(program.HoistedDeclarations))
			for name := range program.HoistedDeclarations {
				hoistedNames = append(hoistedNames, name)
			}
			sort.Strings(hoistedNames)
			for _, name := range hoistedNames {
				if c.evalHoistsToEnv() {
					c.dropCallerUpvalueSymbol(name)
					continue
				}
				if c.isStrictEvalCode() {
					// Strict eval code has its own variable environment
					// (ECMA-262 19.2.1.1 PerformEval step 17): its function
					// declarations bind eval-local registers, never freed.
					reg := c.regAlloc.Alloc()
					c.emitLoadUndefined(reg, 0)
					c.currentSymbolTable.Define(name, reg)
					continue
				}
				globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
				c.currentSymbolTable.DefineGlobal(name, globalIdx)
			}
		}
	}

	// --- Compile Hoisted Global Functions AFTER imports are processed ---
	if program.HoistedDeclarations != nil {
		debugPrintf("[Compile] Processing %d hoisted global declarations...\n", len(program.HoistedDeclarations))
		// Sort hoisted function names for deterministic compilation order
		// Go maps have non-deterministic iteration order, which can cause
		// different register/spill slot assignments between runs
		hoistedGlobalNames := make([]string, 0, len(program.HoistedDeclarations))
		for name := range program.HoistedDeclarations {
			hoistedGlobalNames = append(hoistedGlobalNames, name)
		}
		sort.Strings(hoistedGlobalNames)
		// Eval code declares nothing unless every global function and var
		// is definable (EvalDeclarationInstantiation steps 8 and 10, before
		// any binding is created).
		if (c.isIndirectEval || c.callerScopeDesc != nil) && !c.isStrictEvalCode() && c.enclosing == nil && !c.evalHoistsToEnv() {
			for _, name := range hoistedGlobalNames {
				if _, ok := program.HoistedDeclarations[name].(*parser.FunctionLiteral); ok {
					globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
					c.emitDeclareGlobal(globalIdx, name, vm.DeclareGlobalFunction|vm.DeclareGlobalCheck, 0, 0)
				}
			}
			for _, name := range collectVarDeclarations(program.Statements) {
				if _, isFunc := program.HoistedDeclarations[name]; isFunc {
					continue
				}
				if _, _, found := c.currentSymbolTable.Resolve(name); found {
					continue
				}
				globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
				c.emitDeclareGlobal(globalIdx, name, vm.DeclareGlobalCheck, 0, 0)
			}
		}
		for _, name := range hoistedGlobalNames {
			hoistedNode := program.HoistedDeclarations[name]
			funcLit, ok := hoistedNode.(*parser.FunctionLiteral)
			if !ok {
				// Should not happen if checker/parser worked correctly
				debugPrintf("[Compile Hoisting] ERROR: Hoisted node for '%s' is not FunctionLiteral (%T)\n", name, hoistedNode)
				continue
			}
			if c.evalHoistsToEnv() {
				c.hoistEvalFunctionToEnv(name, funcLit)
				continue
			}

			// 1. Define the function name temporarily to allow self-recursion
			// (strict eval code already bound it to its eval-local register)
			// The body's references to its own name resolve to the global
			// binding (not a captured copy of the closure register), so an
			// assignment like `function f() { f = 2 }` updates the binding
			// every other reader - including a module's export - sees.
			if !c.isStrictEvalCode() {
				c.currentSymbolTable.DefineGlobal(name, c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name)))
			}

			// 2. Compile the function literal (creates chunk & function object)
			// This will now properly detect self-recursion and include it in freeSymbols
			funcConstIndex, freeSymbols, err := c.compileFunctionLiteral(funcLit, name)
			if err != nil {
				// Error during function compilation, already added to c.errors by sub-compiler
				debugPrintf("[Compile Hoisting] ERROR compiling hoisted func '%s': %v\n", name, err)
				continue // Skip defining this function
			}

			// 3. Create the Closure with the actual freeSymbols (not nil).
			// A module's functions are created before its code runs.
			var closureReg Register
			if moduleGoal && len(freeSymbols) == 0 {
				globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
				if c.declareModuleFunction(globalIdx, funcConstIndex) {
					c.currentSymbolTable.DefineGlobal(name, globalIdx)
					c.MarkVarGlobal(globalIdx)
					continue
				}
				closureReg = c.regAlloc.Alloc()
				c.emitLoadConstant(closureReg, funcConstIndex, funcLit.Token.Line)
			} else {
				closureReg = c.emitClosure(c.regAlloc.Alloc(), funcConstIndex, funcLit, freeSymbols)
			}

			if c.isStrictEvalCode() {
				if sym, _, found := c.currentSymbolTable.Resolve(name); found && sym.Register != nilRegister {
					c.emitMove(sym.Register, closureReg, funcLit.Token.Line)
				}
				c.regAlloc.Free(closureReg)
				continue
			}

			// 4. Get global index and define as global symbol
			globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))

			// Update the symbol table entry to mark it as global
			c.currentSymbolTable.DefineGlobal(name, globalIdx)

			// 5. Store the function in the VM's globals array. Scripts and
			// eval code create the binding with CreateGlobalFunctionBinding,
			// which also redefines an existing configurable global property.
			if c.isIndirectEval || c.callerScopeDesc != nil {
				c.emitDeclareGlobal(globalIdx, name, vm.DeclareGlobalFunction|vm.DeclareGlobalDeletable, closureReg, funcLit.Token.Line)
			} else if !moduleGoal {
				c.emitDeclareGlobal(globalIdx, name, vm.DeclareGlobalFunction, closureReg, funcLit.Token.Line)
			} else {
				c.emitSetGlobalInit(globalIdx, closureReg, funcLit.Token.Line)
			}

			// 6. Mark as non-configurable (DontDelete) only for true top-level function declarations,
			// not for eval-created bindings which should be configurable
			if !c.isIndirectEval && c.callerScopeDesc == nil {
				c.MarkVarGlobal(globalIdx)
			}

			// 7. Free the temporary register now that the closure is stored in globals
			c.regAlloc.Free(closureReg)

			debugPrintf("[Compile Hoisting] Defined global func '%s' with %d upvalues in R%d, stored at global index %d\n", name, len(freeSymbols), closureReg, globalIdx)

		}
	}
	// --- END Hoisted Global Function Processing ---

	// --- Hoist var declarations at top-level (script scope) ---
	// Var declarations are hoisted to the top of their function/script scope
	// and initialized to undefined. This must happen before any statements execute.
	if c.enclosing == nil {
		varNames := collectVarDeclarations(program.Statements)
		debugPrintf("[Compile] Hoisting %d top-level var declarations\n", len(varNames))
		for _, name := range varNames {
			if c.evalHoistsToEnv() {
				c.hoistEvalVarToEnv(name)
				continue
			}
			// Skip if already defined (e.g., by a hoisted function with the same name)
			if _, _, found := c.currentSymbolTable.Resolve(name); found {
				debugPrintf("[Compile VarHoist] Skipping '%s' - already defined\n", name)
				continue
			}
			// Strict eval code has its own variable environment (ECMA-262
			// 19.2.1.1 PerformEval step 17): its vars stay eval-local.
			if c.isStrictEvalCode() {
				reg := c.regAlloc.Alloc()
				c.emitLoadUndefined(reg, 0)
				c.currentSymbolTable.Define(name, reg)
				continue
			}
			// Define as global with undefined value
			globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
			c.currentSymbolTable.DefineGlobal(name, globalIdx)
			// In a Script or eval code this is CreateGlobalVarBinding, which
			// leaves an existing binding of the name alone: `var x;` must not
			// reset a global x to undefined (#794). A module's var is always
			// a new binding; it uses the *Init opcode because, like
			// `let`/`const`, it must not be blocked by a non-writable global
			// of the same name (e.g. `var undefined = 42`, see #440
			// follow-up; OpSetGlobalInit resets writability for exactly this
			// reason).
			if moduleGoal && c.declareModuleVar(globalIdx) {
				c.MarkVarGlobal(globalIdx)
				continue
			}
			tempReg := c.regAlloc.Alloc()
			switch {
			case c.isIndirectEval || c.callerScopeDesc != nil:
				c.emitDeclareGlobal(globalIdx, name, vm.DeclareGlobalDeletable, tempReg, 0)
			case !moduleGoal:
				c.emitDeclareGlobal(globalIdx, name, 0, tempReg, 0)
			default:
				c.emitLoadUndefined(tempReg, 0)
				c.emitSetGlobalInit(globalIdx, tempReg, 0)
			}
			c.regAlloc.Free(tempReg)
			// Mark as non-configurable (DontDelete) only for true top-level var declarations,
			// not for eval-created bindings which should be configurable
			if !c.isIndirectEval && c.callerScopeDesc == nil {
				c.MarkVarGlobal(globalIdx)
			}
			debugPrintf("[Compile VarHoist] Hoisted var '%s' at global index %d\n", name, globalIdx)
		}
	}
	// --- END var hoisting ---

	// --- Hoist let/const declarations with TDZ (Temporal Dead Zone) marker ---
	// Let/const declarations are initialized with the Uninitialized marker at script start.
	// This ensures that accessing them before their declaration line throws a ReferenceError.
	if c.enclosing == nil {
		isEvalTopLevel := c.isIndirectEval || c.callerScopeDesc != nil
		if !isEvalTopLevel {
			letConstNames, consts := collectLetConstDeclarations(program.Statements)
			debugPrintf("[Compile] TDZ hoisting %d top-level let/const declarations\n", len(letConstNames))
			for _, name := range letConstNames {
				// Skip if already defined (e.g., by a hoisted function with the same name - error in strict mode but allowed in sloppy)
				if _, _, found := c.currentSymbolTable.Resolve(name); found {
					debugPrintf("[Compile TDZHoist] Skipping '%s' - already defined\n", name)
					continue
				}
				// Define as global with Uninitialized value (TDZ)
				globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
				c.currentSymbolTable.DefineGlobal(name, globalIdx)
				// Emit code to initialize to Uninitialized (TDZ marker). Use
				// the *Init opcode: this establishes a brand new let/const
				// binding (in TDZ state), so - same reasoning as the var
				// hoisting above - it must not be silently dropped by a
				// pre-existing non-writable global of the same name (e.g.
				// `let undefined = 42`, #440 follow-up). The TDZ guard itself
				// keys off the Uninitialized sentinel value, not the
				// writable flag, so resetting writability here is harmless.
				c.declareUninitializedGlobal(globalIdx, consts[name])
				debugPrintf("[Compile TDZHoist] TDZ hoisted let/const '%s' at global index %d\n", name, globalIdx)
			}
			// Classes too. Their names stay out of the symbol table until the
			// declaration is compiled (see the pre-registration above).
			for _, name := range collectClassDeclarations(program.Statements) {
				c.declareUninitializedGlobal(c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name)), false)
			}
		} else {
			// Eval code creates its own fresh lexical Environment Record for let/const
			// (ECMAScript EvalDeclarationInstantiation) - distinct from, and discarded
			// after, the calling context's environment. It must never leak into the
			// caller's or global scope, but still needs local TDZ: referencing one of
			// these names before its declaration line - even from within the eval
			// string itself - must throw a ReferenceError rather than silently falling
			// through to an outer/global binding of the same name.
			for _, stmt := range program.Statements {
				switch s := stmt.(type) {
				case *parser.LetStatement:
					// A caller-local of the same name must be *shadowed*, not
					// deferred to: the eval's own let/const always introduces a
					// fresh binding in its own lexical environment. Only skip
					// when this scope already has a real (non-caller-local)
					// definition for the name (e.g. already hoisted above).
					//
					// Every declarator, not just s.Name (the legacy
					// first-declaration alias): `eval("let a = 1, b = 2")` gave
					// b no TDZ marker.
					for _, name := range parser.DeclaredNames(s) {
						c.predefineEvalLexicalName(name, false, s.Token.Line)
					}
				case *parser.ConstStatement:
					// See the LetStatement case above.
					for _, name := range parser.DeclaredNames(s) {
						c.predefineEvalLexicalName(name, true, s.Token.Line)
					}
				}
			}
		}
	}
	// --- END let/const TDZ hoisting ---

	resultReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(resultReg)
	// Use the already type-checked program node.
	resultReg, err := c.compileNode(program, resultReg)
	if err != nil {
		// Treat any non-nil error from code generation as a hard compile failure.
		// Ensure it is included in the errors list, then abort without emitting epilogue.
		if len(c.errors) == 0 {
			c.errors = append(c.errors, err)
		}
		return nil, c.errors
	}

	// Emit final return instruction if no *compilation* errors occurred
	// (Type errors were caught earlier and returned).
	if len(c.errors) == 0 {
		if c.enclosing == nil { // Top-level script
			// If resultReg is BadRegister, no statement produced a value, so return undefined
			if resultReg == BadRegister {
				c.emitOpCode(vm.OpReturnUndefined, 0)
			} else {
				c.emitReturn(resultReg, 0)
			}
		} else {
			// Inside a function, OpReturn or OpReturnUndefined should have been emitted.
			// Add one just in case of missing return paths (though type checker might catch this).
			c.emitOpCode(vm.OpReturnUndefined, 0)
		}
	}

	c.stats.BytesGenerated += len(c.chunk.Code)
	if debugCompilerStats && c.enclosing == nil {
		fmt.Printf("// Compiler bytes generated: %d\n", c.stats.BytesGenerated)
	}

	// <<< ADDED: Log final register allocator state for debugging register leaks >>>
	if debugCompiler && c.enclosing == nil {
		fmt.Printf("// [FINAL REGALLOC STATE] NextReg: R%d, MaxReg: R%d, FreeRegs: %v, Pinned: %d\n",
			c.regAlloc.nextReg, c.regAlloc.maxReg+1, c.regAlloc.freeRegs, len(c.regAlloc.pinnedRegs))
		if c.regAlloc.nextReg > 20 { // Only warn if we have a lot of registers allocated
			fmt.Printf("// [REGALLOC WARNING] High register usage detected - potential leakage!\n")
		}
	}
	// <<< END ADDED >>>

	// <<< ADDED: Debug dump bytecode for functions >>>
	if debugCompiler && c.compilingFuncName != "<script>" && c.compilingFuncName != "" {
		// This is a function, dump its bytecode
		fmt.Printf("\n=== Function Bytecode: %s ===\n", c.compilingFuncName)
		fmt.Print(c.chunk.DisassembleChunk(c.compilingFuncName))
		fmt.Printf("=== END %s ===\n\n", c.compilingFuncName)
	}
	// <<< END ADDED >>>

	// Store the maximum registers needed for this chunk
	c.chunk.MaxRegs = int(c.regAlloc.MaxRegs())
	// Store spill slots needed for the main script/module chunk
	c.chunk.NumSpillSlots = int(c.nextSpillSlot)

	// Generate scope descriptor for module/script-level code if it contains direct eval
	// This is needed so that eval code can access local variables in the caller's scope
	if c.hasDirectEval && c.enclosing == nil {
		c.chunk.ScopeDesc = c.generateScopeDescriptor()
		debugPrintf("// [Compiler] Module/script has direct eval, generated scope descriptor with %d locals\n",
			len(c.chunk.ScopeDesc.LocalNames))
	}

	if env := c.chunk.ModuleEnv; env != nil && env.Shared && c.moduleBindings != nil {
		env.Exports = make(map[string]uint16)
		for name, idx := range c.GetExportGlobalIndices() {
			env.Exports[name] = uint16(idx)
		}
		env.ReExports = c.GetReExports()
	}

	// Return the chunk (even if errors occurred, it might be partially useful for debugging?)
	// and the collected errors.
	return c.chunk, c.errors
}

// freeScopeRegisters reclaims the registers held by locals defined directly in
// the given (about-to-be-discarded) scope, so that sibling and subsequent blocks
// can reuse them instead of growing the function's register frame monotonically.
//
// Only symbols backed by a real register are freed: globals, spilled vars,
// caller-locals, namespace properties and unbacked entries (nilRegister) have no
// register to return. RegisterAllocator.Free already skips pinned registers, so
// variables captured by closures (pinned at capture time) remain reserved for the
// lifetime of the enclosing function and are not disturbed here.
func (c *Compiler) freeScopeRegisters(st *SymbolTable) {
	if st == nil {
		return
	}
	// Iterate in a fixed order. st.store is a map, so ranging it directly frees
	// registers in Go's randomized map order; Free pushes onto a LIFO free list,
	// so the next allocation pops whichever register happened to land last. That
	// made one binary compile one input two different ways (nooga#50).
	freeable := make([]Register, 0, len(st.store))
	for _, sym := range st.store {
		if sym.IsGlobal || sym.IsSpilled || sym.IsCallerLocal || sym.IsNamespaceProperty {
			continue
		}
		if sym.Register == nilRegister {
			continue
		}
		freeable = append(freeable, sym.Register)
	}
	sort.Slice(freeable, func(i, j int) bool { return freeable[i] < freeable[j] })
	for _, reg := range freeable {
		// Captured-by-reference registers must outlive the scope: an upvalue
		// references the slot for the rest of the enclosing function.
		if c.regAlloc.IsCaptured(reg) {
			continue
		}
		// Drop the blanket pin applied at declaration, then reclaim the register.
		c.regAlloc.Unpin(reg)
		c.regAlloc.Free(reg)
	}
}

// compileNode dispatches compilation to the appropriate method based on node type.
func (c *Compiler) compileNode(node parser.Node, hint Register) (Register, errors.PaseratiError) {
	// Safety check for nil checker, although it should be set by Compile()
	if c.typeChecker == nil && c.enclosing == nil { // Only panic if top-level compiler has no checker
		panic("Compiler internal error: typeChecker is nil during compileNode")
	}

	if tok := parser.GetTokenFromNode(node); c.line != tok.Line {
		c.line = tok.Line
		c.markPosition(tok.Column)
		debugPrintf("// DEBUG compiling line %d (%s)\n", c.line, c.compilingFuncName)
	}

	// References an eval-created binding may shadow (compile_eval_env.go).
	if c.evalEnvBypass != nil || c.hasEvalEnvInScope() {
		if res, handled, err := c.compileViaEvalEnv(node, hint); handled {
			return res, err
		}
	}

	// <<< ADDED: Enhanced node compilation logging >>>
	if debugCompiler {
		nodeType := fmt.Sprintf("%T", node)
		debugPrintf("// [NODE] Compiling %s at line %d, hint=R%d, nextReg=R%d\n",
			nodeType, c.line, hint, c.regAlloc.nextReg)
	}
	// <<< END ADDED >>>

	// Tail position only survives through nodes whose value IS the value of
	// the returned expression. Any other expression (binary operator, template
	// literal, array literal, ...) evaluates its operands as ordinary
	// subexpressions: a tail call there would replace the frame and lose the
	// pending computation (e.g. `c ? f(x) : "/" + g(x)` dropped the "/").
	if c.inTailPosition && !nodePropagatesTailPosition(node) {
		c.inTailPosition = false
		defer func() { c.inTailPosition = true }()
	}

	switch node := node.(type) {
	case *parser.Program:
		debugPrintf("// DEBUG Program: Starting statement loop.\n") // <<< ADDED
		c.mergedNamespaces = mergedNamespaceBodies(node.Statements)
		hasResult := false // Track whether any statement produced a value
		for i, stmt := range node.Statements {
			debugPrintf("// DEBUG Program: Before compiling statement %d (%T).\n", i, stmt) // <<< ADDED
			tlReg, err := c.compileNode(stmt, hint)
			if err != nil {
				debugPrintf("// DEBUG Program: Error compiling statement %d: %v\n", i, err) // <<< ADDED
				return BadRegister, err                                                     // Propagate errors up
			}

			// <<< ADDED vvv
			if c.enclosing == nil {
				debugPrintf("// DEBUG Program: After compiling statement %d (%T). Result: R%d\n", i, stmt, tlReg)
				// For top level, be conservative - don't free registers between statements
				// The VM will handle cleanup when the program ends
				// Track the most recent statement result to be the script's final result
				if tlReg != BadRegister {
					hint = tlReg
					hasResult = true
				}
			} else {
				// Inside function body - be more aggressive about freeing registers
				// But only free if we have more than a reasonable number allocated
				// DISABLED: Focus on expression-level freeing instead
				debugPrintf("// DEBUG Program: Inside function, but inter-statement freeing disabled\n")
			}
			// <<< ADDED ^^^
		}
		debugPrintf("// DEBUG Program: Finished statement loop. Final result: R%d, hasResult: %v\n", hint, hasResult) // <<< ADDED
		// If no statement produced a value, the hint register may contain stale data
		// (e.g., from hoisted functions). Return BadRegister to indicate undefined result.
		if !hasResult {
			return BadRegister, nil
		}
		return hint, nil // Return the last meaningful result

	// --- NEW: Handle Function Literal as an EXPRESSION first ---
	// This handles anonymous/named functions used in assignments, arguments, etc.
	// NOTE: Function declarations (standalone named functions) are handled by the ExpressionStatement
	// case below, not this case. This case handles function expressions in assignments, arguments, etc.
	case *parser.FunctionLiteral:
		debugPrintf("// DEBUG Node-FunctionLiteral: Compiling function literal used as expression '%s'.\n", node.Name) // <<< DEBUG

		// For function expressions, the nameHint should always be empty.
		// The function's internal name (for recursive calls from within) is handled by the
		// NFE (Named Function Expression) binding mechanism in compileFunctionLiteralWithOptions.
		// nameHint is only used for function declarations where the name is bound in outer scope.
		nameHint := ""
		// <<< MODIFY Call Site >>>
		funcConstIndex, freeSymbols, err := c.compileFunctionLiteral(node, nameHint)
		if err != nil {
			// Error already added to c.errors by compileFunctionLiteral
			return BadRegister, nil // Return nil error here, main error is tracked
		}

		// Ensure we have a valid destination register for the closure
		if hint == NoHint || hint == BadRegister {
			hint = c.regAlloc.Alloc()
		}
		// Emit OpClosure into the destination register
		c.emitClosure(hint, funcConstIndex, node, freeSymbols)

		// emitClosure now handles setting lastExprReg/Valid correctly.
		return hint, nil // <<< Return nil error

	// --- NEW: Handle Shorthand Method as an EXPRESSION ---
	// This handles shorthand methods in object literals like { method() { ... } }
	case *parser.ShorthandMethod:
		debugPrintf("// DEBUG Node-ShorthandMethod: Compiling shorthand method '%s'.\n", node.Name.Value)
		// Shorthand methods are essentially function expressions with a known name
		nameHint := ""
		if node.Name != nil {
			nameHint = node.Name.Value
		}

		funcConstIndex, freeSymbols, err := c.compileShorthandMethod(node, nameHint)
		if err != nil {
			return BadRegister, err
		}

		// Ensure destination register is valid
		if hint == NoHint || hint == BadRegister {
			hint = c.regAlloc.Alloc()
		}
		// Emit OpClosure using the generic emitter (shorthand methods are not arrow functions)
		c.emitClosureGeneric(hint, funcConstIndex, node.Token.Line, node.Name, freeSymbols, false)

		return hint, nil

	// --- Block Statement (needed for function bodies) ---
	case *parser.BlockStatement:
		// Determine if this BlockStatement needs its own enclosed scope
		// - Function bodies: already have their own scope from newFunctionCompiler (isCompilingFunctionBody=true)
		// - All other blocks (top-level and inner): YES enclosed scope for proper let/const shadowing
		//
		// Rule: Create enclosed scope for all BlockStatements EXCEPT function body itself
		needsEnclosedScope := !c.isCompilingFunctionBody

		debugPrintf("// [BlockStatement] needsEnclosedScope=%v, enclosing=%v, isCompilingFunctionBody=%v\n",
			needsEnclosedScope, c.enclosing != nil, c.isCompilingFunctionBody)

		// Reset isCompilingFunctionBody after checking it, so inner BlockStatements are treated as regular blocks
		if c.isCompilingFunctionBody {
			c.isCompilingFunctionBody = false
		}
		// A function body's let/const sit between its direct evals and its
		// variable environment too, so push for every block.
		defer c.pushLexicalScope(lexicalDeclNames(node.Statements))()

		// Create enclosed scope for inner blocks
		var prevSymbolTable *SymbolTable
		if needsEnclosedScope {
			prevSymbolTable = c.currentSymbolTable
			c.currentSymbolTable = NewEnclosedSymbolTable(c.currentSymbolTable)
			debugPrintf("// [BlockStatement] Created enclosed scope\n")
		}

		// 0) Predefine block-scoped let/const and function-scoped var so inner closures can capture stable locations
		// Reserve a single scratch register (spillTempReg) used by the predefine
		// loop below to stage a spilled variable's initial value before storing
		// it to its spill slot (see emitLoadUndefined/emitLoadUninitialized +
		// emitStoreSpill call sites in this loop).
		//
		// This used to eagerly reserve a 16-register "pool" here (tempPoolSize),
		// on the theory that the hoisting phase might need several temporaries
		// at once - but only index 0 was ever read anywhere in this function;
		// the other 15 were allocated, held untouched for the whole predefine
		// loop, then freed without ever being used. Held-but-idle registers
		// still count against a function's 255-register budget for as long as
		// they're held, so this alone made every function with >238 parameters
		// (or a comparably register-hungry body) fail to compile at all, with
		// a misleading "expression too deeply nested" error - see paserati#455.
		var tempPool []Register
		var spillTempReg Register
		spillTempUsed := false

		if len(node.Statements) > 0 || len(node.HoistedDeclarations) > 0 {
			tempPool = []Register{c.regAlloc.Alloc()}
			spillTempReg = tempPool[0] // Use first (only) temp for spill operations
		}

		if len(node.Statements) > 0 {
			for _, stmt := range node.Statements {
				switch s := stmt.(type) {
				case *parser.LetStatement:
					// Every declarator, not just s.Name (the legacy
					// first-declaration alias) - see predefineLexicalName.
					for _, name := range parser.DeclaredNames(s) {
						c.predefineLexicalName(name, false, s.Token.Line)
					}
				case *parser.ConstStatement:
					for _, name := range parser.DeclaredNames(s) {
						c.predefineLexicalName(name, true, s.Token.Line)
					}
				case *parser.ObjectDestructuringDeclaration:
					// Pre-define all variables from the pattern so closures can
					// capture them before the destructuring executes.
					//
					// A `var` pattern is function-scoped and its names were already
					// hoisted into the function (or module) scope by
					// collectVarDeclarations. Pre-defining them again HERE, in the
					// block's own table, created a second binding at a fresh
					// register that shadowed the hoisted one - so the destructuring
					// wrote to the shadow and a read after the block saw the
					// still-undefined hoisted register. Route var to the function
					// table, exactly as the VarStatement case below does.
					useTDZ := s.Token.Type == lexer.LET || s.Token.Type == lexer.CONST
					isConst := s.Token.Type == lexer.CONST
					isVar := s.Token.Type == lexer.VAR
					varNames := extractDestructuringVarNames(s)
					for _, name := range varNames {
						if isVar {
							funcTable := c.varHoistTable()
							if sym, _, found := funcTable.Resolve(name); found && (sym.Register != nilRegister || sym.IsSpilled || sym.IsGlobal) {
								debugPrintf("// [BlockPredefine] var destructured '%s' already hoisted in function scope, skipping\n", name)
								continue
							}
							reg, ok := c.regAlloc.TryAllocForVariable()
							if ok {
								funcTable.Define(name, reg)
								c.emitLoadUndefined(reg, s.Token.Line)
								debugPrintf("// [BlockPredefine] Pre-defined var destructured '%s' in register R%d in function scope\n", name, reg)
							} else {
								spillIdx := c.AllocSpillSlot()
								funcTable.DefineSpilled(name, spillIdx)
								spillTempUsed = true
								c.emitLoadUndefined(spillTempReg, s.Token.Line)
								c.emitStoreSpill(spillIdx, spillTempReg, s.Token.Line)
								debugPrintf("// [BlockPredefine] Pre-defined var destructured '%s' in SPILL SLOT %d in function scope\n", name, spillIdx)
							}
							continue
						}
						if _, alreadyInCurrentScope := c.currentSymbolTable.store[name]; !alreadyInCurrentScope {
							reg, ok := c.regAlloc.TryAllocForVariable()
							if ok {
								if useTDZ {
									if isConst {
										c.currentSymbolTable.DefineConstTDZ(name, reg)
									} else {
										c.currentSymbolTable.DefineTDZ(name, reg)
									}
									// Emit TDZ marker (Uninitialized value) into the register
									c.emitLoadUninitialized(reg, s.Token.Line)
								} else {
									c.currentSymbolTable.Define(name, reg)
								}
								c.regAlloc.Pin(reg)
								debugPrintf("// [BlockPredefine] Pre-defined destructured '%s' in register R%d (TDZ=%v) (symbolTable=%p)\n", name, reg, useTDZ, c.currentSymbolTable)
							} else {
								// Variable register threshold reached, use spilling
								spillIdx := c.AllocSpillSlot()
								if useTDZ {
									if isConst {
										c.currentSymbolTable.DefineConstTDZSpilled(name, spillIdx)
									} else {
										c.currentSymbolTable.DefineTDZSpilled(name, spillIdx)
									}
									// Emit TDZ marker to temp register, then store to spill slot
									tempReg := c.regAlloc.Alloc()
									c.emitLoadUninitialized(tempReg, s.Token.Line)
									c.emitStoreSpill(spillIdx, tempReg, s.Token.Line)
									c.regAlloc.Free(tempReg)
								} else {
									c.currentSymbolTable.DefineSpilled(name, spillIdx)
								}
								debugPrintf("// [BlockPredefine] Pre-defined destructured '%s' in SPILL SLOT %d (TDZ=%v) (symbolTable=%p)\n", name, spillIdx, useTDZ, c.currentSymbolTable)
							}
						}
					}
				case *parser.ArrayDestructuringDeclaration:
					// Pre-define all variables from the pattern so closures can
					// capture them before the destructuring executes.
					//
					// A `var` pattern is function-scoped and its names were already
					// hoisted into the function (or module) scope by
					// collectVarDeclarations. Pre-defining them again HERE, in the
					// block's own table, created a second binding at a fresh
					// register that shadowed the hoisted one - so the destructuring
					// wrote to the shadow and a read after the block saw the
					// still-undefined hoisted register. Route var to the function
					// table, exactly as the VarStatement case below does.
					useTDZ := s.Token.Type == lexer.LET || s.Token.Type == lexer.CONST
					isConst := s.Token.Type == lexer.CONST
					isVar := s.Token.Type == lexer.VAR
					varNames := extractArrayDestructuringVarNames(s)
					for _, name := range varNames {
						if isVar {
							funcTable := c.varHoistTable()
							if sym, _, found := funcTable.Resolve(name); found && (sym.Register != nilRegister || sym.IsSpilled || sym.IsGlobal) {
								debugPrintf("// [BlockPredefine] var array destructured '%s' already hoisted in function scope, skipping\n", name)
								continue
							}
							reg, ok := c.regAlloc.TryAllocForVariable()
							if ok {
								funcTable.Define(name, reg)
								c.emitLoadUndefined(reg, s.Token.Line)
								debugPrintf("// [BlockPredefine] Pre-defined var array destructured '%s' in register R%d in function scope\n", name, reg)
							} else {
								spillIdx := c.AllocSpillSlot()
								funcTable.DefineSpilled(name, spillIdx)
								spillTempUsed = true
								c.emitLoadUndefined(spillTempReg, s.Token.Line)
								c.emitStoreSpill(spillIdx, spillTempReg, s.Token.Line)
								debugPrintf("// [BlockPredefine] Pre-defined var array destructured '%s' in SPILL SLOT %d in function scope\n", name, spillIdx)
							}
							continue
						}
						if _, alreadyInCurrentScope := c.currentSymbolTable.store[name]; !alreadyInCurrentScope {
							reg, ok := c.regAlloc.TryAllocForVariable()
							if ok {
								if useTDZ {
									if isConst {
										c.currentSymbolTable.DefineConstTDZ(name, reg)
									} else {
										c.currentSymbolTable.DefineTDZ(name, reg)
									}
									// Emit TDZ marker (Uninitialized value) into the register
									c.emitLoadUninitialized(reg, s.Token.Line)
								} else {
									c.currentSymbolTable.Define(name, reg)
								}
								c.regAlloc.Pin(reg)
								debugPrintf("// [BlockPredefine] Pre-defined array destructured '%s' in register R%d (TDZ=%v) (symbolTable=%p)\n", name, reg, useTDZ, c.currentSymbolTable)
							} else {
								// Variable register threshold reached, use spilling
								spillIdx := c.AllocSpillSlot()
								if useTDZ {
									if isConst {
										c.currentSymbolTable.DefineConstTDZSpilled(name, spillIdx)
									} else {
										c.currentSymbolTable.DefineTDZSpilled(name, spillIdx)
									}
									// Emit TDZ marker to temp register, then store to spill slot
									tempReg := c.regAlloc.Alloc()
									c.emitLoadUninitialized(tempReg, s.Token.Line)
									c.emitStoreSpill(spillIdx, tempReg, s.Token.Line)
									c.regAlloc.Free(tempReg)
								} else {
									c.currentSymbolTable.DefineSpilled(name, spillIdx)
								}
								debugPrintf("// [BlockPredefine] Pre-defined array destructured '%s' in SPILL SLOT %d (TDZ=%v) (symbolTable=%p)\n", name, spillIdx, useTDZ, c.currentSymbolTable)
							}
						}
					}
				case *parser.VarStatement:
					// Pre-define var declarations in the function scope (not enclosed block scope)
					// var is function-scoped, so if we're in an enclosed block scope, we need to
					// walk up to find the function-level symbol table
					for _, declarator := range s.Declarations {
						if declarator.Name != nil {
							funcTable := c.varHoistTable()

							// Check if var already defined in function scope
							if sym, _, found := funcTable.Resolve(declarator.Name.Value); !found || sym.Register == nilRegister {
								reg, ok := c.regAlloc.TryAllocForVariable()
								if ok {
									funcTable.Define(declarator.Name.Value, reg)
									// Smart pinning: Don't pin here - register will be pinned when/if captured by inner closure
									// Special case: in non-strict mode, `var arguments` is initialized to the Arguments object
									if declarator.Name.Value == "arguments" && c.isFunctionBody && !c.isArrowFunction && !c.chunk.IsStrict {
										c.emitGetArguments(reg, s.Token.Line)
									} else {
										// Initialize to undefined (var hoisting semantics: declaration is hoisted, not initialization)
										c.emitLoadUndefined(reg, s.Token.Line)
									}
									debugPrintf("// [BlockPredefine] Pre-defined var '%s' in register R%d in function scope (funcTable=%p, currentTable=%p)\n", declarator.Name.Value, reg, funcTable, c.currentSymbolTable)
								} else {
									// Variable register threshold reached, use spilling
									spillIdx := c.AllocSpillSlot()
									funcTable.DefineSpilled(declarator.Name.Value, spillIdx)
									// Initialize spill slot
									spillTempUsed = true
									// Special case: in non-strict mode, `var arguments` is initialized to the Arguments object
									if declarator.Name.Value == "arguments" && c.isFunctionBody && !c.isArrowFunction && !c.chunk.IsStrict {
										c.emitGetArguments(spillTempReg, s.Token.Line)
									} else {
										// Initialize to undefined using the pre-reserved spillTempReg
										c.emitLoadUndefined(spillTempReg, s.Token.Line)
									}
									c.emitStoreSpill(spillIdx, spillTempReg, s.Token.Line)
									debugPrintf("// [BlockPredefine] Pre-defined var '%s' in SPILL SLOT %d in function scope (funcTable=%p, currentTable=%p)\n", declarator.Name.Value, spillIdx, funcTable, c.currentSymbolTable)
								}
							}
						}
					}
				}
			}
		}

		// Free temp pool (except spillTempReg) BEFORE processing hoisted functions
		// This makes registers available for capturing spilled variables in closures
		// We keep spillTempReg for emitting spilled hoisted functions
		for i := 1; i < len(tempPool); i++ {
			c.regAlloc.Free(tempPool[i])
		}

		// 0.5) Hoist var declarations within this function body FIRST
		// var declarations are hoisted to the top of the function scope and initialized to undefined
		// This must happen BEFORE function hoisting so that functions can capture hoisted vars
		//
		// IMPORTANT: Only do this for function bodies (!needsEnclosedScope), not nested blocks.
		// For nested blocks at module level, vars are already hoisted by module-level hoisting.
		// For nested blocks in functions, vars are already hoisted by the function body.
		varNames := collectVarDeclarations(node.Statements)
		if !needsEnclosedScope && c.isFunctionBody && !c.isArrowFunction && !c.chunk.IsStrict && parser.AssignsArguments(node) {
			// Sloppy `arguments = v` rebinds the function's arguments binding:
			// give it a variable (initialized to the arguments object below,
			// like `var arguments`) so later reads see the new value.
			hasArgumentsVar := false
			for _, name := range varNames {
				if name == "arguments" {
					hasArgumentsVar = true
					break
				}
			}
			if !hasArgumentsVar {
				varNames = append(varNames, "arguments")
			}
		}
		if !needsEnclosedScope {
			// This is a function body - hoist vars here
			for _, name := range varNames {
				// Skip if already defined in CURRENT scope (e.g., by a parameter)
				// Don't use Resolve() here - it traverses parent scopes and would skip
				// local vars that shadow globals. We only want to skip actual duplicates
				// in the current function scope (like a parameter with the same name).
				if _, alreadyInCurrentScope := c.currentSymbolTable.store[name]; alreadyInCurrentScope {
					continue
				}
				// Allocate register and define the variable, initialize to undefined
				reg, ok := c.regAlloc.TryAllocForVariable()
				if ok {
					c.currentSymbolTable.Define(name, reg)
					// Special case: in non-strict mode, `var arguments` is initialized to the Arguments object
					// Per ECMAScript spec, the arguments binding is initialized to the arguments object
					if name == "arguments" && c.isFunctionBody && !c.isArrowFunction && !c.chunk.IsStrict {
						c.emitGetArguments(reg, node.Token.Line)
						debugPrintf("// [VarHoist] Hoisted var 'arguments' in R%d (initialized to Arguments object)\n", reg)
					} else {
						// Initialize the register to undefined (hoisted vars start as undefined)
						c.emitLoadUndefined(reg, node.Token.Line)
						debugPrintf("// [VarHoist] Hoisted var '%s' in R%d (initialized to undefined)\n", name, reg)
					}
					// Don't pin - let smart pinning handle it when/if captured
				} else {
					// Variable threshold reached, use spilling
					spillIdx := c.AllocSpillSlot()
					c.currentSymbolTable.DefineSpilled(name, spillIdx)
					// Special case: in non-strict mode, `var arguments` is initialized to the Arguments object
					tempReg := c.regAlloc.Alloc()
					if name == "arguments" && c.isFunctionBody && !c.isArrowFunction && !c.chunk.IsStrict {
						c.emitGetArguments(tempReg, node.Token.Line)
						debugPrintf("// [VarHoist] Hoisted var 'arguments' in SPILL SLOT %d (initialized to Arguments object)\n", spillIdx)
					} else {
						// Initialize spill slot to undefined
						c.emitLoadUndefined(tempReg, node.Token.Line)
						debugPrintf("// [VarHoist] Hoisted var '%s' in SPILL SLOT %d (initialized to undefined)\n", name, spillIdx)
					}
					c.emitStoreSpill(spillIdx, tempReg, node.Token.Line)
					c.regAlloc.Free(tempReg)
				}
			}
		} // end if !needsEnclosedScope (function body var hoisting)

		// 0.6) Pre-register this block's own local class declarations BEFORE
		// compiling ANY statement in this block below - not just its hoisted
		// functions. A closure compiled at its own sequential position in
		// this block's statement loop (an ordinary `const f = () => ...`, a
		// plain function expression assigned to a binding - anything that
		// isn't itself hoisted) can still be positioned earlier in source
		// order than a class it references, as long as it's only actually
		// *called* later, after the class has been declared - completely
		// ordinary, common JS with no real TDZ violation. Originally this
		// only ran when the block had hoisted functions, covering a hoisted
		// function's own forward reference to a later sibling class (#141);
		// generalizing the same pre-registration to every block (not just
		// ones with hoisted declarations) additionally covers a non-hoisted
		// closure doing the same thing (#144) - real JS scoping means a
		// block-scoped class binding conceptually exists (in TDZ) for the
		// entire block from the start, not just from its own declaration
		// point onward, so any closure compiled anywhere in the block should
		// be able to capture its final storage location. Without this, such
		// a closure would resolve the class name before
		// compileClassDeclaration has allocated its spill slot, baking in a
		// dangling capture that can never be fixed up - same root-cause
		// shape as #128 (a hoisted binding compiled before its own value
		// exists), just for an ordinary sequential-position closure instead
		// of a hoisted function or a closure nested directly inside the
		// class body itself.
		//
		// Only for classes that will actually take compileClassDeclaration's
		// local/spilled path (mirrors its own isGlobalClassScope check) - a
		// class that will end up global-scoped there must NOT get a spill
		// slot here, or an earlier-compiled closure would capture the wrong
		// storage location once the class's own declaration switches to the
		// global binding.
		//
		// Known remaining gap, NOT fixed here: this only covers a closure
		// and the class it references being direct siblings in the *same*
		// block (collectClassDeclarations looks at node.Statements, this
		// block's own statement list only). A closure inside a *nested*
		// block that references a class declared in an *enclosing* block
		// still throws ReferenceError, because that nested block's own
		// pre-registration pass never sees the outer block's statements.
		// Same shape as #128's own documented loop-body limitation - a
		// separate, deeper cross-scope-forward-reference problem than the
		// same-scope one this targets.
		if c.enclosing != nil || c.isIndirectEval {
			classNames := collectClassDeclarations(node.Statements)
			for _, name := range classNames {
				if _, alreadyInCurrentScope := c.currentSymbolTable.store[name]; !alreadyInCurrentScope {
					spillIdx := c.AllocSpillSlot()
					// TDZ-marked, and the slot is seeded with the TDZ sentinel
					// at runtime. Reserving the slot without either of those
					// silently DELETED TDZ for class bindings: a spill slot
					// reads as Undefined when unwritten, and neither the
					// spilled-identifier nor the upvalue load path checked for
					// the sentinel, so `try { C } catch {}` before `class C {}`
					// stopped throwing ReferenceError and just yielded
					// undefined. Caught in review by @mparrett on #143.
					c.currentSymbolTable.DefineTDZSpilled(name, spillIdx)
					// Seed the sentinel BEFORE any statement in this block
					// runs, and on every entry to the block (this whole step
					// re-executes per block entry, so a class in a loop body
					// gets a fresh dead slot each iteration rather than
					// inheriting the previous iteration's constructor).
					sentinelReg := c.regAlloc.Alloc()
					c.emitLoadUninitialized(sentinelReg, node.Token.Line)
					c.emitStoreSpill(spillIdx, sentinelReg, node.Token.Line)
					c.regAlloc.Free(sentinelReg)
					debugPrintf("// [ClassHoist] Pre-defined local class '%s' in SPILL SLOT %d (TDZ-seeded) for early-closure forward reference\n", name, spillIdx)
				}
			}
		}

		if c.enclosing != nil || c.currentSymbolTable.Outer != nil {
			c.predeclareEnums(node.Statements)
		}

		// 1) Hoist function declarations within this block (function-scoped hoisting)
		if len(node.HoistedDeclarations) > 0 {
			usedSpill, err := c.emitHoistedFunctionDeclarations(node.HoistedDeclarations, spillTempReg)
			if err != nil {
				return BadRegister, err
			}
			spillTempUsed = spillTempUsed || usedSpill
		}

		// Free spillTempReg (the remaining temp pool register)
		_ = spillTempUsed // Suppress unused warning
		_ = spillTempReg  // Suppress unused warning (it's tempPool[0])
		if len(tempPool) > 0 {
			c.regAlloc.Free(tempPool[0])
		}

		// 2) Compile statements in order, tracking completion value
		// Per ECMAScript, block completion value is the value of the last statement that produces a value
		// Compile directly with hint so nested try-finally with break/continue can correctly
		// propagate completion values
		hasCompletionValue := false
		for stmtIdx, stmt := range node.Statements {
			_ = stmtIdx // Suppress unused warning
			debugPrintf("// [BlockStatement] Compiling statement %d/%d: %T\n", stmtIdx, len(node.Statements), stmt)
			resultReg, err := c.compileNode(stmt, hint)
			if err != nil {
				debugPrintf("// [BlockStatement] ERROR at statement %d: %v\n", stmtIdx, err)
				return BadRegister, err
			}
			// If the statement produced a value, it's already in hint
			if resultReg != BadRegister {
				hasCompletionValue = true
			}
		}

		// Restore previous scope if we created an enclosed one
		if needsEnclosedScope {
			// Reclaim registers held by this block's locals so sibling/subsequent
			// blocks can reuse them. Free() skips pinned registers, so variables
			// captured by closures (which are pinned at capture time) stay reserved.
			c.freeScopeRegisters(c.currentSymbolTable)
			c.currentSymbolTable = prevSymbolTable
			debugPrintf("// [BlockStatement] Restored previous scope\n")
		}

		// Return hint if we got a completion value, otherwise BadRegister
		if hasCompletionValue {
			return hint, nil
		}
		return BadRegister, nil

	// --- Statements ---
	case *parser.TypeAliasStatement: // Added
		// Type aliases only exist for type checking, ignore in compiler.
		return BadRegister, nil

	case *parser.InterfaceDeclaration: // Added
		// Interface declarations only exist for type checking, ignore in compiler.
		return BadRegister, nil

	case *parser.FunctionSignature: // Added

		return BadRegister, nil

	case *parser.ExpressionStatement:
		debugPrintf("// DEBUG ExprStmt: Compiling expression %T.\n", node.Expression)

		// Check specifically for NAMED function literals used as standalone statements.
		// Anonymous ones are handled by the case *parser.FunctionLiteral above now.
		if funcLit, ok := node.Expression.(*parser.FunctionLiteral); ok && funcLit.Name != nil && !funcLit.Parenthesized {
			debugPrintf("// DEBUG ExprStmt: Handling NAMED function declaration '%s' as statement.\n", funcLit.Name.Value)

			// Eval code hoisted its top-level declarations into the caller's
			// eval env (compile_eval_env.go), leaving no symbol behind.
			if c.evalHoistsToEnv() && c.currentSymbolTable.Outer == nil {
				return BadRegister, nil
			}

			// Check if this function was already processed during hoisting
			// For global hoisted functions, IsGlobal is true (but Register may be nilRegister since it was freed)
			// For local hoisted functions, Register != nilRegister
			if symbolRef, _, found := c.currentSymbolTable.Resolve(funcLit.Name.Value); found && (symbolRef.Register != nilRegister || symbolRef.IsGlobal) {
				debugPrintf("// DEBUG ExprStmt: Function '%s' already hoisted, skipping duplicate processing.\n", funcLit.Name.Value)
				// Function was already hoisted and processed, skip it
				return BadRegister, nil
			}

			// --- Handle named function recursion ---
			// 1. Define the function name temporarily.
			c.currentSymbolTable.Define(funcLit.Name.Value, nilRegister)

			// 2. Compile the function literal body. Pass name as hint.
			// <<< MODIFY Call Site >>>
			funcConstIndex, freeSymbols, err := c.compileFunctionLiteral(funcLit, funcLit.Name.Value) // Use its own name as hint
			if err != nil {
				// Error already added to c.errors by compileFunctionLiteral
				return BadRegister, nil // Return nil error here, main error is tracked
			}

			// 3. Create the closure object in a dedicated persistent register and pin it
			bindingReg := c.regAlloc.Alloc()
			c.emitClosure(bindingReg, funcConstIndex, funcLit, freeSymbols)
			c.regAlloc.Pin(bindingReg)

			// 4. Update the symbol table entry with the register holding the closure.
			c.currentSymbolTable.UpdateRegister(funcLit.Name.Value, bindingReg)

			// 5. If at top level, also set as global variable. Inside a block
			// (a switch's case block) only a plain sloppy function gets the
			// Annex B var binding; generators and async functions stay
			// block-scoped.
			if c.enclosing == nil && (c.currentSymbolTable.Outer == nil ||
				(!funcLit.IsGenerator && !funcLit.IsAsync && !c.chunk.IsStrict)) {
				globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(funcLit.Name.Value))
				c.emitSetGlobal(globalIdx, bindingReg, funcLit.Token.Line)
				c.currentSymbolTable.DefineGlobal(funcLit.Name.Value, globalIdx)
				// Mark as non-configurable (DontDelete) only for true top-level function declarations,
				// not for eval-created bindings which should be configurable
				if !c.isIndirectEval && c.callerScopeDesc == nil {
					c.MarkVarGlobal(globalIdx)
				}
			}

			// Function declarations don't produce a value for the script result
			return BadRegister, nil // Handled
		}

		// Original ExpressionStatement logic for other expressions
		debugPrintf("// DEBUG ExprStmt: Compiling non-func-decl expression %T.\n", node.Expression)
		hint, err := c.compileNode(node.Expression, hint)
		if err != nil {
			return BadRegister, err
		}
		debugPrintf("// DEBUG ExprStmt: Top Level. CurrentReg: R%d.\n", hint) // <<< ADDED
		// Result register is left allocated, potentially unused otherwise.
		// TODO: Consider freeing registers?
		return hint, nil // ADDED: Explicit return

	case *parser.ClassDeclaration:
		return c.compileClassDeclaration(node, hint)

	case *parser.EnumDeclaration:
		if isAmbientEnum(node) {
			return BadRegister, nil
		}
		return c.compileEnumDeclaration(node, hint)

	case *parser.NamespaceDeclaration:
		return c.compileNamespaceDeclaration(node, hint)

	case *parser.ClassExpression:
		// Convert ClassExpression to ClassDeclaration for compilation
		// The compiler treats them the same way
		var className *parser.Identifier
		if node.Name == nil {
			// Generate a unique name for anonymous classes
			// This follows the pattern used for anonymous functions
			anonymousName := fmt.Sprintf("__AnonymousClass_%d", c.getNextAnonymousId())
			className = &parser.Identifier{
				Token: node.Token,
				Value: anonymousName,
			}
		} else {
			className = node.Name
		}

		classDecl := &parser.ClassDeclaration{
			Token:          node.Token,
			SourceStart:    node.SourceStart,
			SourceEnd:      node.SourceEnd,
			Name:           className,
			TypeParameters: node.TypeParameters,
			SuperClass:     node.SuperClass,
			Implements:     node.Implements,
			Body:           node.Body,
			IsAbstract:     node.IsAbstract,
			Decorators:     node.Decorators,
		}
		// For class expressions, we need to return the constructor function
		// instead of just defining it in the environment like class declarations
		return c.compileClassExpression(classDecl, hint)

	case *parser.LetStatement:
		return c.compileLetStatement(node, hint) // TODO: Fix this

	case *parser.VarStatement:
		return c.compileVarStatement(node, hint)

	case *parser.ConstStatement:
		return c.compileConstStatement(node, hint) // TODO: Fix this

	case *parser.ArrayDestructuringDeclaration:
		reg, err := c.compileArrayDestructuringDeclaration(node, hint)
		c.trackDestructuredLoopBodyLocals(node, node.Token)
		return reg, err

	case *parser.ObjectDestructuringDeclaration:
		reg, err := c.compileObjectDestructuringDeclaration(node, hint)
		c.trackDestructuredLoopBodyLocals(node, node.Token)
		return reg, err

	case *parser.DeclarationGroup:
		// A single let/const/var clause mixing plain bindings with destructuring
		// patterns. The group adds no scope of its own - compile its members in
		// source order, exactly as if they were siblings.
		var lastReg Register = BadRegister
		for _, decl := range node.Declarations {
			reg, err := c.compileNode(decl, hint)
			if err != nil {
				return BadRegister, err
			}
			lastReg = reg
		}
		return lastReg, nil

	case *parser.ReturnStatement: // Although less relevant for top-level script return
		return c.compileReturnStatement(node, hint) // TODO: Fix this

	case *parser.WhileStatement:
		defer c.enterLoop(node)()
		return c.compileWhileStatement(node, hint) // TODO: Fix this

	case *parser.ForStatement:
		defer c.enterLoop(node)()
		return c.compileForStatement(node, hint) // TODO: Fix this

	case *parser.ForOfStatement:
		defer c.enterLoop(node)()
		return c.compileForOfStatement(node, hint) // TODO: Fix this

	case *parser.ForInStatement:
		defer c.enterLoop(node)()
		return c.compileForInStatement(node, hint)

	case *parser.BreakStatement:
		return c.compileBreakStatement(node, hint) // TODO: Fix this

	case *parser.EmptyStatement:
		return c.compileEmptyStatement(node, hint)
	case *parser.ContinueStatement:
		return c.compileContinueStatement(node, hint) // TODO: Fix this

	case *parser.LabeledStatement:
		return c.compileLabeledStatement(node, hint)

	case *parser.DoWhileStatement:
		defer c.enterLoop(node)()
		return c.compileDoWhileStatement(node, hint) // TODO: Fix this

	case *parser.SwitchStatement: // Added
		return c.compileSwitchStatement(node, hint) // TODO: Fix this

	// --- Exception Handling Statements ---
	case *parser.TryStatement:
		return c.compileTryStatement(node, hint)

	case *parser.ThrowStatement:
		return c.compileThrowStatement(node, hint)

	case *parser.DebuggerStatement:
		// debugger statement is a no-op at runtime
		return c.compileDebuggerStatement(hint)

	case *parser.WithStatement:
		return c.compileWithStatement(node, hint)

	// --- Module Statements ---
	case *parser.RunInitializersStatement:
		arrReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(arrReg)
		if _, err := c.compileNode(node.Initializers, arrReg); err != nil {
			return BadRegister, err
		}
		thisReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(thisReg)
		if _, err := c.compileNode(&parser.ThisExpression{Token: node.Token}, thisReg); err != nil {
			return BadRegister, err
		}
		c.emitRunInitializers(arrReg, thisReg, node.Token.Line)
		return BadRegister, nil

	case *parser.ImportDeclaration:
		return c.compileImportDeclaration(node, hint)

	case *parser.ExportNamedDeclaration:
		return c.compileExportNamedDeclaration(node, hint)

	case *parser.ExportDefaultDeclaration:
		return c.compileExportDefaultDeclaration(node, hint)

	case *parser.ExportAllDeclaration:
		return c.compileExportAllDeclaration(node, hint)

	case *parser.ExportAssignment:
		// FIXME: `export =` does not set the module's export at runtime; the
		// expression is evaluated for its effects, as before. Its types are
		// exported by the checker.
		return c.compileNode(&parser.ExpressionStatement{Token: node.Token, Expression: node.Expression}, hint)

	case *parser.ImportEqualsDeclaration:
		if node.Require != nil {
			// FIXME: CommonJS require at runtime.
			return BadRegister, NewCompileError(node, "import = require() is not supported at runtime")
		}
		if node.IsTypeOnly {
			return BadRegister, nil
		}
		// import x = N.M: a constant bound to the entity's value.
		decl := &parser.ConstStatement{Token: node.Token, Name: node.Name, Value: node.Entity,
			Declarations: []*parser.VarDeclarator{{Name: node.Name, Value: node.Entity}}}
		return c.compileNode(decl, hint)

	// --- Expressions (excluding FunctionLiteral which is handled above) ---
	case *parser.NumberLiteral:
		//fmt.Printf("[NUMBER LITERAL DEBUG] Compiling NumberLiteral value=%f with hint=R%d\n", node.Value, hint)
		c.emitLoadNewConstant(hint, vm.Number(node.Value), node.Token.Line)
		return hint, nil // ADDED: Explicit return

	case *parser.BigIntLiteral:
		// Parse the numeric part and create a big.Int
		bigIntValue := new(big.Int)
		if _, ok := bigIntValue.SetString(node.Value, 0); !ok {
			return BadRegister, NewCompileError(node, fmt.Sprintf("invalid BigInt literal: %s", node.Value))
		}
		c.emitLoadNewConstant(hint, vm.NewBigInt(bigIntValue), node.Token.Line)
		return hint, nil

	case *parser.StringLiteral:
		// Handle string literals by adding them to constants
		c.emitLoadNewConstant(hint, vm.String(node.Value), node.Token.Line)
		return hint, nil

	case *parser.TemplateLiteral:
		return c.compileTemplateLiteral(node, hint) // TODO: Fix this

	case *parser.TaggedTemplateExpression:
		return c.compileTaggedTemplate(node, hint)

	case *parser.BooleanLiteral:
		// Handle boolean literals by using appropriate opcode
		if node.Value {
			c.emitLoadTrue(hint, node.Token.Line)
		} else {
			c.emitLoadFalse(hint, node.Token.Line)
		}
		return hint, nil

	case *parser.NullLiteral:
		c.emitLoadNull(hint, node.Token.Line)
		return hint, nil // ADDED: Explicit return

	case *parser.UndefinedLiteral: // Added
		// 'undefined' is not a reserved word - a local binding named
		// 'undefined' shadows the global value (#440). This includes plain
		// declarations (tracked in the symbol table) and import bindings
		// (tracked separately in moduleBindings, e.g. `import { x as undefined }`).
		// Delegate to normal identifier lookup when such a shadow exists.
		_, _, foundLocal := c.currentSymbolTable.Resolve("undefined")
		foundImport := c.moduleBindings != nil && c.moduleBindings.IsImported("undefined")
		if foundLocal || foundImport {
			shadowIdent := &parser.Identifier{Token: node.Token, Value: "undefined"}
			return c.compileNode(shadowIdent, hint)
		}
		c.emitLoadUndefined(hint, node.Token.Line)
		return hint, nil // ADDED: Explicit return

	case *parser.RegexLiteral: // Added for regex literals
		// Per ECMAScript spec, each evaluation of a RegExp literal creates a NEW object
		// We emit OpMakeRegExp which creates a new RegExp at runtime from pattern and flags
		patternIdx := c.chunk.AddConstant(vm.String(node.Pattern))
		flagsIdx := c.chunk.AddConstant(vm.String(node.Flags))
		c.emitMakeRegExp(hint, patternIdx, flagsIdx, node.Token.Line)
		return hint, nil

	case *parser.ThisExpression: // Added for this keyword
		// Load 'this' value from current call context
		c.emitLoadThis(hint, node.Token.Line)
		return hint, nil

	case *parser.SuperExpression:
		// Super should only appear in member expressions or call expressions
		// For now, keep the OpLoadSuper emission for edge cases
		// TODO: Investigate if this code path is ever actually reached
		c.chunk.WriteOpCode(vm.OpLoadSuper, node.Token.Line)
		c.chunk.EmitByte(byte(hint))
		return hint, nil

	case *parser.NewTargetExpression:
		// Per ECMAScript, new.target is only valid inside functions.
		// In indirect eval (evaluated in global scope without a caller), it's a SyntaxError.
		// Check: isIndirectEval + no callerScopeDesc (no function context to inherit from) + no newTargetAvailable
		// For direct eval, callerScopeDesc provides the enclosing function context.
		// For arrow functions in indirect eval, they inherit newTargetAvailable from enclosing scope.
		// Only function code (including eval code called from it) may use
		// new.target; arrows inherit availability from their enclosing code.
		if !c.newTargetAvailable {
			err := NewCompileError(node, "SyntaxError: new.target expression is not allowed here")
			c.errors = append(c.errors, err)
			return BadRegister, err
		}
		// Field initializers are inlined into the constructor, but their
		// new.target is undefined.
		if c.inFieldInitializerFunctionScope() {
			c.emitLoadUndefined(hint, node.Token.Line)
			return hint, nil
		}
		// Load new.target value from constructor context
		c.emitLoadNewTarget(hint, node.Token.Line)
		return hint, nil

	case *parser.ImportMetaExpression:
		// import.meta is only valid in module code (ECMAScript spec)
		// Also check forceScriptMode which is set by Function() constructor
		if !c.IsModuleMode() || c.forceScriptMode {
			err := NewCompileError(node, "'import.meta' is only valid in module code")
			c.errors = append(c.errors, err) // Also add to errors list for proper propagation
			return BadRegister, err
		}
		// Load import.meta value from module context
		c.emitLoadImportMeta(hint, node.Token.Line)
		return hint, nil

	case *parser.DynamicImportExpression:
		// The specifier, then the options, are evaluated before import()
		// does anything else (an abrupt completion there throws).
		specifierReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(specifierReg)
		specifierReg, err := c.compileNode(node.Source, specifierReg)
		if err != nil {
			return nilRegister, err
		}
		optionsReg := specifierReg
		flags := vm.ImportPhaseEvaluation
		if node.Options != nil {
			optionsReg = c.regAlloc.Alloc()
			defer c.regAlloc.Free(optionsReg)
			optionsReg, err = c.compileNode(node.Options, optionsReg)
			if err != nil {
				return nilRegister, err
			}
			flags |= vm.DynamicImportHasOptions
		}
		c.emitDynamicImport(hint, specifierReg, optionsReg, flags, node.Token.Line)
		return hint, nil

	case *parser.DeferredImportExpression:
		specifierReg := c.regAlloc.Alloc()
		defer c.regAlloc.Free(specifierReg)
		specifierReg, err := c.compileNode(node.Source, specifierReg)
		if err != nil {
			return nilRegister, err
		}
		phase := vm.ImportPhaseDefer
		if node.Phase == "source" {
			phase = vm.ImportPhaseSource
		}
		// FIXME: import.defer() evaluates the module eagerly; deferred
		// evaluation (on first namespace access) is not implemented.
		c.emitDynamicImport(hint, specifierReg, specifierReg, phase, node.Token.Line)
		return hint, nil

	case *parser.PrivateIdentifier:
		// PrivateIdentifier is only valid as the left operand of 'in' expressions (#field in obj)
		// If we get here, it's being used in an invalid context
		return BadRegister, NewCompileError(node,
			fmt.Sprintf("Private identifier '%s' can only be used on the left side of 'in' expressions", node.Value))

	case *namespaceObject:
		c.emitGetGlobal(hint, node.global, node.Token.Line)
		return hint, nil

	case *parser.Identifier:
		// Special handling for 'arguments' identifier - only available in non-arrow functions
		// BUT only if there's no user-defined variable named 'arguments' that shadows it
		if node.Value == "arguments" {
			// Per ECMAScript "Additional Early Error Rules for Eval Inside Initializer":
			// Accessing 'arguments' in eval inside class field initializer is a SyntaxError
			// This applies regardless of whether a user-defined 'arguments' variable exists
			// Check both direct callerScopeDesc and inherited isClassFieldInitializer flag
			if c.isClassFieldInitializer || (c.callerScopeDesc != nil && c.callerScopeDesc.InClassFieldInitializer) {
				return BadRegister, NewCompileError(node,
					"'arguments' is not allowed in class field initializer")
			}
			if c.isFunctionBody && !c.isArrowFunction {
				// We're in a regular function - check for shadowing WITHIN this function's scope only
				// (outer function's `var arguments` does NOT shadow this function's implicit binding)
				_, _, foundUserVar := c.currentSymbolTable.ResolveUpTo("arguments", c.scopeBoundary)
				if !foundUserVar {
					// No shadowing within this function - use its implicit arguments binding
					c.emitGetArguments(hint, node.Token.Line)
					return hint, nil
				}
				// User has defined 'arguments' in this function - fall through to normal variable lookup
			} else if c.isArrowFunction {
				// Arrow functions don't have own arguments, but capture from enclosing non-arrow function
				// First check if there's a user-defined 'arguments' variable anywhere
				_, _, foundUserVar := c.currentSymbolTable.Resolve("arguments")
				if !foundUserVar {
					// No user variable - walk up enclosing compilers to find a regular function
					for enc := c.enclosing; enc != nil; enc = enc.enclosing {
						if enc.isFunctionBody && !enc.isArrowFunction {
							// Found an enclosing regular function - use OpGetArguments
							// (this works because arguments is lazily created and shared)
							c.emitGetArguments(hint, node.Token.Line)
							return hint, nil
						}
					}
				}
				// User defined 'arguments' or no enclosing regular function - fall through to normal lookup
			}
			// Direct eval code outside any function of its own has its caller's.
			if c.usesCallerArguments() {
				c.emitGetArguments(hint, node.Token.Line)
				return hint, nil
			}
			// If at module scope, treat as regular identifier
		}

		// Check for TDZ violation in default parameter expressions
		// When compiling a default value for parameter at index N, parameters at index >= N
		// are in the Temporal Dead Zone and must throw ReferenceError if accessed
		if c.inDefaultParamScope && c.currentDefaultParamIndex >= 0 && c.parameterList != nil {
			for i := c.currentDefaultParamIndex; i < len(c.parameterList); i++ {
				if c.parameterList[i] == node.Value {
					// Forward reference to uninitialized parameter - emit ReferenceError
					c.emitTDZError(hint, node.Value, node.Token.Line)
					return hint, nil
				}
			}
		}

		// All identifiers (including builtins) now use standard variable lookup
		// Builtins are registered as global variables via the new initializer system
		scopeName := "Function"
		if c.currentSymbolTable.Outer == nil {
			scopeName = "Global"
		}
		debugPrintf("// DEBUG Identifier '%s': Looking up in %s scope\n", node.Value, scopeName) // <<< ADDED
		symbolRef, definingTable, found := c.currentSymbolTable.Resolve(node.Value)

		// Namespace property: emit OpGetProp on the namespace object.
		if found && symbolRef.IsNamespaceProperty {
			nsReg := c.regAlloc.Alloc()
			defer c.regAlloc.Free(nsReg)
			if _, err := c.compileNode(symbolRef.NamespaceAccess, nsReg); err != nil {
				return BadRegister, err
			}
			nameIdx := c.chunk.AddConstant(vm.String(node.Value))
			c.emitGetProp(hint, nsReg, uint16(nameIdx), node.Token.Line)
			return hint, nil
		}

		// Note: TDZ (Temporal Dead Zone) checking is a runtime property that requires tracking
		// variable initialization state at runtime. Compile-time TDZ checking doesn't work correctly
		// because at compile time we don't know the order of code execution.
		// Proper TDZ implementation would require:
		// 1. A runtime "uninitialized" marker value for let/const variables
		// 2. Runtime checks before variable access
		// 3. Marking variables as initialized when their declaration is executed
		// For now, TDZ checking is disabled to avoid false positives with upvalues.

		if !found {
			debugPrintf("// DEBUG Identifier '%s': NOT FOUND in symbol table, checking with objects\n", node.Value) // <<< ADDED

			// Check caller scope first (for direct eval with scope access)
			if c.callerScopeDesc != nil {
				if callerRegIdx := c.resolveCallerLocal(node.Value); callerRegIdx >= 0 {
					debugPrintf("// DEBUG Identifier '%s': Found in caller scope at CallerR%d\n", node.Value, callerRegIdx)
					c.emitGetCallerBinding(hint, callerRegIdx, false, node.Token.Line)
					return hint, nil
				}
				if upIdx := c.resolveCallerUpvalue(node.Value); upIdx >= 0 {
					c.emitGetCallerBinding(hint, upIdx, true, node.Token.Line)
					return hint, nil
				}
			}

			// Check if it's from a with object (flagged by type checker)
			if _, isWithProperty := c.shouldUseWithProperty(node); isWithProperty {
				debugPrintf("// DEBUG Identifier '%s': Found in with object, emitting OpGetWithProperty\n", node.Value)
				// Emit OpGetWithProperty to check with-object stack at runtime
				propNameIdx := c.chunk.AddConstant(vm.String(node.Value))
				c.emitGetWithProperty(hint, int(propNameIdx), node.Token.Line)
				return hint, nil
			}

			debugPrintf("// DEBUG Identifier '%s': NOT FOUND in symbol table or with objects, treating as GLOBAL\n", node.Value) // <<< ADDED

			// Check if this is an imported identifier that needs module evaluation first
			isModuleMode := c.IsModuleMode()
			isImported := c.moduleBindings != nil && c.moduleBindings.IsImported(node.Value)
			debugPrintf("// DEBUG Identifier '%s': IsModuleMode=%v, IsImported=%v (global path)\n", node.Value, isModuleMode, isImported)

			if isModuleMode && isImported {
				debugPrintf("// DEBUG Identifier '%s': This is an imported name, generating runtime import resolution (global path)\n", node.Value)
				// Generate code to resolve the import at runtime
				c.emitImportResolve(hint, node.Value, node.Token.Line)
				return hint, nil
			}

			// Variable not found in any scope, treat as a global variable access.
			// This will return undefined at runtime if the global doesn't exist -
			// UNLESS this name is one of this module's own top-level var/let/const
			// declarations, not yet compiled (a hoisted function's body compiles
			// before the module's sequential statements are reached). In that
			// case the real declaration will (under module mode) write to a
			// moduleGlobalKey-namespaced heap slot, so this reference must use
			// the same namespaced key rather than a bare one, or it resolves to
			// a different, never-written slot ("X is not defined" - #117, and
			// its var-specific counterpart).
			globalIdx := c.GetOrAssignGlobalIndex(c.unresolvedGlobalKey(node.Value))
			c.emitGetGlobal(hint, globalIdx, node.Token.Line)
			return hint, nil // Handle as global access
		}
		isLocal := definingTable == c.currentSymbolTable
		debugPrintf("// DEBUG Identifier '%s': Found in symbol table, isLocal=%v, definingTable==%p, currentTable==%p\n", node.Value, isLocal, definingTable, c.currentSymbolTable) // <<< ADDED

		// Handle caller local symbols (for direct eval with nested functions)
		// These symbols represent variables from the caller's scope that need to be accessed via OpGetCallerLocal
		if symbolRef.IsCallerLocal {
			debugPrintf("// DEBUG Identifier '%s': Found CALLER LOCAL at index %d, register R%d\n", node.Value, symbolRef.CallerLocalIndex, symbolRef.Register)
			// If we're in the eval compiler (have callerScopeDesc), emit OpGetCallerLocal
			// Load into the symbol's register so upvalue capture works correctly
			if c.callerScopeDesc != nil {
				// Load the caller's current value into the symbol's register
				c.emitGetCallerBinding(symbolRef.Register, symbolRef.CallerLocalIndex, symbolRef.IsCallerUpvalue, node.Token.Line)
				// Move to hint if different
				if symbolRef.Register != hint {
					c.emitMove(hint, symbolRef.Register, node.Token.Line)
				}
				return hint, nil
			}
			// If we're in a nested function within eval, we need to capture this as a free variable
			// The upvalue mechanism will resolve it through the closure chain
			if c.enclosing != nil {
				debugPrintf("// DEBUG Identifier '%s': Caller local in nested function, treating as free variable\n", node.Value)
				freeVarIndex := c.addFreeSymbol(node, &symbolRef)
				c.emitLoadFree(hint, freeVarIndex, node.Token.Line)
				return hint, nil
			}
		}

		// NOTE: In ECMAScript, with-object properties SHADOW local variables, not vice versa.
		// The with statement creates an object environment record that is checked FIRST.
		// When c.withBlockDepth > 0, we use OpGetWithOrLocal to check the with-object at
		// runtime before falling back to the local variable. This is handled in the
		// local variable handling sections below.

		// --- NEW RECURSION CHECK --- // Revised Check
		// Check if this is a recursive call identifier referencing the temp definition.
		isRecursiveSelfCall := isLocal &&
			symbolRef.Register == nilRegister && // Is it our temporary definition?
			scopeName == "Function" // Are we compiling inside a function? // Removed check against c.compilingFuncName

		if isRecursiveSelfCall {
			debugPrintf("// DEBUG Identifier '%s': Identified as RECURSIVE SELF CALL\n", node.Value) // <<< ADDED
			// Check if the recursive call is actually to a global variable
			// (happens in module mode where top-level let/const become globals)
			// Find the root compiler (module level)
			rootCompiler := c
			for rootCompiler.enclosing != nil {
				rootCompiler = rootCompiler.enclosing
			}
			// Check if symbol is being defined at module level (root has no enclosing)
			isModuleLevelDef := (rootCompiler == c.enclosing) && symbolRef.Register == nilRegister

			if symbolRef.IsGlobal || isModuleLevelDef {
				// This is a global recursive call - module mode top-level function
				// The variable will be stored as a global, so use OpGetGlobal
				debugPrintf("// DEBUG Identifier '%s': Recursive call to GLOBAL (IsGlobal=%v, isModuleLevelDef=%v), using OpGetGlobal\n", node.Value, symbolRef.IsGlobal, isModuleLevelDef)
				// Get or assign the global index. This name isn't marked
				// IsGlobal yet (we're compiling its own initializer/body,
				// before the real DefineGlobal call runs), but it WILL become
				// one at this same module-level key - moduleGlobalKey must
				// match here so this pre-derivation lands on the identical
				// heap slot the real declaration later installs (#106).
				globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(node.Value))
				c.emitGetGlobal(hint, globalIdx, node.Token.Line)
			} else {
				// True local recursive call - needs upvalue capture
				debugPrintf("// DEBUG Identifier '%s': Recursive call to LOCAL, using upvalue\n", node.Value)
				freeVarIndex := c.addFreeSymbol(node, &symbolRef)
				c.emitLoadFree(hint, freeVarIndex, node.Token.Line)
			}
		} else if symbolRef.IsGlobal {
			// This is a global variable
			// Use withBlockDepth (not currentFuncWithDepth) so closures inside with blocks
			// also check captured with-objects for globals
			if c.withBlockDepth > 0 {
				// Inside a with block (or closure defined in one), use OpGetWithProperty
				// which checks with-object stack first, then falls back to global
				debugPrintf("// DEBUG Identifier '%s': GLOBAL variable inside with block, using OpGetWithProperty\n", node.Value)
				propNameIdx := c.chunk.AddConstant(vm.String(node.Value))
				c.emitGetWithProperty(hint, int(propNameIdx), node.Token.Line)
			} else {
				debugPrintf("// DEBUG Identifier '%s': GLOBAL variable, using OpGetGlobal\n", node.Value)
				c.emitGetGlobal(hint, symbolRef.GlobalIndex, node.Token.Line)
			}
		} else if !isLocal {
			// Check if this is an imported identifier before treating as free variable.
			// Imports are never registered in the symbol table under module mode (see
			// processImportBinding), so a `found` symbolRef sharing a name with a
			// module-level import is only ever a real, nearer binding (e.g. a
			// parameter of an enclosing function shadowing the import) that Resolve
			// correctly walked up to - never the import itself. Gating on
			// symbolRef.Register == nilRegister (mirroring the isLocal path below)
			// makes sure that real, closer binding is used instead of the
			// name-only-matched import, fixing a nested function incorrectly seeing
			// a module-level import through an enclosing function's same-named
			// parameter (#501).
			isModuleMode := c.IsModuleMode()
			isImported := c.moduleBindings != nil && c.moduleBindings.IsImported(node.Value)
			debugPrintf("// DEBUG Identifier '%s': NOT LOCAL, IsModuleMode=%v, IsImported=%v\n", node.Value, isModuleMode, isImported)

			if isModuleMode && isImported && symbolRef.Register == nilRegister {
				debugPrintf("// DEBUG Identifier '%s': This is an imported name, generating runtime import resolution (non-local path)\n", node.Value)
				// Generate code to resolve the import at runtime
				c.emitImportResolve(hint, node.Value, node.Token.Line)
			} else if symbolRef.IsGlobal {
				// This is a global variable (already has a global index), use OpGetGlobal
				debugPrintf("// DEBUG Identifier '%s': NOT LOCAL but is GLOBAL, using OpGetGlobal\n", node.Value)
				c.emitGetGlobal(hint, symbolRef.GlobalIndex, node.Token.Line)
			} else if symbolRef.Register == nilRegister {
				// This is a module-level variable that's being defined (let/const in module scope)
				// It will become a global, so use OpGetGlobal
				debugPrintf("// DEBUG Identifier '%s': NOT LOCAL, Register==nilRegister, treating as module-level global\n", node.Value)
				// Same pre-derivation reasoning as the recursive-self-call case
				// above: this name will become global at its module-scoped key
				// once its own DefineGlobal call runs (#106).
				globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(node.Value))
				c.emitGetGlobal(hint, globalIdx, node.Token.Line)
			} else if c.enclosing != nil && c.isDefinedInEnclosingCompiler(definingTable) {
				debugPrintf("// DEBUG Identifier '%s': NOT LOCAL, defined in OUTER FUNCTION, treating as FREE VARIABLE\n", node.Value)
				// Variable is defined in an outer function's scope (true closure/upvalue case)
				// Use OpLoadFree to access it via closure mechanism
				freeVarIndex := c.addFreeSymbol(node, &symbolRef)
				c.emitLoadFree(hint, freeVarIndex, node.Token.Line)
				// No TDZ check emitted here on purpose: OpLoadFree already
				// performs an unconditional runtime TDZ check in the VM
				// (see the `val.typ == TypeUninitialized` guard in vm.go's
				// OpLoadFree case). That is strictly better than emitting
				// OpCheckUninitialized here would be, because it is not
				// subject to that opcode's self-rewrite-to-OpNop, so it keeps
				// firing for every call rather than only the first. This is
				// what makes an early call of a closure that captured a
				// class's TDZ-seeded spill slot throw ReferenceError. Verified
				// by removing an equivalent emitted check here and confirming
				// the behavior is unchanged. OpLoadSpill has no such guard,
				// which is why the two spilled paths below do need one.
			} else if symbolRef.IsSpilled {
				// Variable is spilled (stored in spill slot, not a register)
				debugPrintf("// DEBUG Identifier '%s': NOT LOCAL, SPILLED variable in outer block scope, spillIdx=%d\n", node.Value, symbolRef.SpillIndex)
				c.emitLoadSpill(hint, symbolRef.SpillIndex, node.Token.Line)
				// Same missing TDZ check as the other spilled load path below.
				// This is the branch a direct `C` reference in the class's own
				// block takes (the block's table is an outer block scope of the
				// same function), so leaving it out here made `try { C } catch`
				// before `class C {}` yield the raw sentinel instead of
				// throwing.
				if symbolRef.IsTDZ {
					c.emitCheckUninitialized(hint, node.Token.Line)
				}
			} else if c.currentFuncWithDepth > 0 {
				// Inside a with block in the CURRENT function, with-object properties shadow outer block variables.
				// NOTE: We use currentFuncWithDepth (not withBlockDepth) because this is still within
				// the same function - outer block vars can be shadowed by the current function's with-object.
				debugPrintf("// DEBUG Identifier '%s': In with block (outer block scope), using OpGetWithOrLocal\n", node.Value)
				srcReg := symbolRef.Register
				nameIdx := c.chunk.AddConstant(vm.NewString(node.Value))
				c.emitGetWithOrLocal(hint, int(nameIdx), srcReg, node.Token.Line)
				if symbolRef.IsTDZ {
					c.emitCheckUninitialized(hint, node.Token.Line)
				}
			} else {
				debugPrintf("// DEBUG Identifier '%s': NOT LOCAL, but in outer block scope of SAME function, using direct register access R%d\n", node.Value, symbolRef.Register)
				// Variable is defined in an outer block scope of the same function (or at top level)
				// Access it directly via its register, no closure needed
				srcReg := symbolRef.Register
				// TDZ check for let/const variables in outer block scope
				if symbolRef.IsTDZ {
					c.emitCheckUninitialized(srcReg, node.Token.Line)
				}
				if srcReg != hint {
					debugPrintf("// DEBUG Identifier '%s': About to emit Move R%d (dest), R%d (src)\n", node.Value, hint, srcReg)
					c.emitMove(hint, srcReg, node.Token.Line)
				}
				// If srcReg == hint, no move needed
			}
		} else if symbolRef.IsSpilled {
			// LOCAL spilled variable - load from spill slot
			debugPrintf("// DEBUG Identifier '%s': LOCAL SPILLED variable, spillIdx=%d\n", node.Value, symbolRef.SpillIndex)
			c.emitLoadSpill(hint, symbolRef.SpillIndex, node.Token.Line)
			// Spilled loads had no TDZ check at all, unlike the two
			// register-based paths below, so a spilled let/const/class read
			// before its declaration produced undefined instead of throwing.
			if symbolRef.IsTDZ {
				c.emitCheckUninitialized(hint, node.Token.Line)
			}
		} else {
			debugPrintf("// DEBUG Identifier '%s': LOCAL variable, register=R%d\n", node.Value, symbolRef.Register) // <<< ADDED
			// This is a standard local variable (handled by current stack frame)
			srcReg := symbolRef.Register
			debugPrintf("// DEBUG Identifier '%s': Resolved to isLocal=%v, srcReg=R%d\n", node.Value, isLocal, srcReg)
			if srcReg == nilRegister {
				// Check if this is an imported identifier
				isModuleMode := c.IsModuleMode()
				isImported := c.moduleBindings != nil && c.moduleBindings.IsImported(node.Value)
				debugPrintf("// DEBUG Identifier '%s': IsModuleMode=%v, IsImported=%v\n", node.Value, isModuleMode, isImported)
				if isModuleMode && isImported {
					debugPrintf("// DEBUG Identifier '%s': This is an imported name, generating runtime import resolution\n", node.Value)
					// Generate code to resolve the import at runtime
					c.emitImportResolve(hint, node.Value, node.Token.Line)
				} else {
					// This panic indicates an internal logic error, like trying to use a variable
					// during its temporary definition phase inappropriately.
					panic(fmt.Sprintf("compiler internal error: resolved local variable '%s' to nilRegister R%d unexpectedly at line %d", node.Value, srcReg, node.Token.Line))
				}
			} else if c.currentFuncWithDepth > 0 {
				// Inside a with block in the CURRENT function, with-object properties shadow local variables.
				// NOTE: We use currentFuncWithDepth (not withBlockDepth) because nested functions
				// have their own scope - their locals should NOT be shadowed by an enclosing with-object.
				// Use OpGetWithOrLocal to check with-object at runtime, falling back to local.
				debugPrintf("// DEBUG Identifier '%s': In with block (current func), using OpGetWithOrLocal\n", node.Value)
				nameIdx := c.chunk.AddConstant(vm.NewString(node.Value))
				c.emitGetWithOrLocal(hint, int(nameIdx), srcReg, node.Token.Line)
				if symbolRef.IsTDZ {
					c.emitCheckUninitialized(hint, node.Token.Line)
				}
			} else {
				// TDZ check for let/const local variables
				if symbolRef.IsTDZ {
					c.emitCheckUninitialized(srcReg, node.Token.Line)
				}
				debugPrintf("// DEBUG Identifier '%s': About to emit Move R%d (dest), R%d (src)\n", node.Value, hint, srcReg)
				c.emitMove(hint, srcReg, node.Token.Line)
			}
		}
		return hint, nil // ADDED: Explicit return

	case *parser.PrefixExpression:
		return c.compilePrefixExpression(node, hint) // TODO: Fix this

	case *parser.TypeofExpression:
		return c.compileTypeofExpression(node, hint) // TODO: Fix this

	case *parser.TypeAssertionExpression:
		return c.compileTypeAssertionExpression(node, hint)

	case *parser.SatisfiesExpression:
		return c.compileSatisfiesExpression(node, hint)

	case *parser.NonNullExpression:
		return c.compileNonNullExpression(node, hint)

	case *parser.InfixExpression:
		return c.compileInfixExpression(node, hint) // TODO: Fix this

	case *parser.ArrowFunctionLiteral: // Keep this separate
		return c.compileArrowFunctionLiteral(node, hint) // TODO: Fix this

	case *parser.CallExpression:
		return c.compileCallExpression(node, hint) // TODO: Fix this

	case *parser.IfExpression:
		return c.compileIfExpression(node, hint) // TODO: Fix this

	case *parser.IfStatement:
		// Handle if statements - reuse IfExpression compilation
		// Per ECMAScript, if statements DO produce completion values for eval()
		// Convert IfStatement to IfExpression for compilation
		ifExpr := &parser.IfExpression{
			Token:       node.Token,
			Condition:   node.Condition,
			Consequence: node.Consequence,
			Alternative: node.Alternative,
		}
		return c.compileIfExpression(ifExpr, hint)

	case *parser.TernaryExpression:
		return c.compileTernaryExpression(node, hint) // TODO: Fix this

	case *parser.AssignmentExpression:
		return c.compileAssignmentExpression(node, hint) // TODO: Fix this

	case *parser.ArrayDestructuringAssignment:
		return c.compileArrayDestructuringAssignment(node, hint)

	case *parser.ObjectDestructuringAssignment:
		return c.compileObjectDestructuringAssignment(node, hint)

	case *parser.UpdateExpression:
		return c.compileUpdateExpression(node, hint) // TODO: Fix this

	// --- NEW: Array/Index ---
	case *parser.ArrayLiteral:
		return c.compileArrayLiteral(node, hint) // TODO: Fix this
	case *parser.ObjectLiteral: // <<< NEW
		return c.compileObjectLiteral(node, hint) // TODO: Fix this
	case *parser.IndexExpression:
		return c.compileIndexExpression(node, hint) // TODO: Fix this
		// --- End Array/Index ---

		// --- Member Expression ---
	case *parser.MemberExpression:
		return c.compileMemberExpression(node, hint) // TODO: Fix this
		// --- END Member Expression ---

		// --- Optional Chaining Expression ---
	case *parser.OptionalChainingExpression:
		return c.compileOptionalChainingExpression(node, hint) // TODO: Fix this

	case *parser.OptionalIndexExpression:
		return c.compileOptionalIndexExpression(node, hint)

	case *parser.OptionalCallExpression:
		return c.compileOptionalCallExpression(node, hint)
		// --- END Optional Chaining Expression ---

	case *parser.NewExpression:
		return c.compileNewExpression(node, hint) // TODO: Fix this

	// --- NEW: Rest Parameters and Spread Syntax ---
	case *parser.SpreadElement:
		// SpreadElement can appear in function calls - this should be handled there
		// If we reach here, it's likely used in an invalid context
		return BadRegister, NewCompileError(node, "spread syntax not supported in this context")

	case *parser.RestParameter:
		// RestParameter should only appear in function parameter lists
		// If we reach here, it's likely used in an invalid context
		return BadRegister, NewCompileError(node, "rest parameter syntax not supported in this context")
	// --- END NEW ---

	// --- Generator Support ---
	case *parser.YieldExpression:
		return c.compileYieldExpression(node, hint)
	// --- END Generator Support ---

	// --- Async/Await Support ---
	case *parser.AwaitExpression:
		return c.compileAwaitExpression(node, hint)
	// --- END Async/Await Support ---

	default:
		// Add check here? If type is FunctionLiteral and wasn't caught above, it's an error.
		if _, ok := node.(*parser.FunctionLiteral); ok {
			return BadRegister, NewCompileError(node, "compiler internal error: FunctionLiteral fell through switch")
		}
		return BadRegister, NewCompileError(node, fmt.Sprintf("compilation not implemented for %T", node))
	}
	// REMOVED: unreachable return nil // Return nil on success if no specific error occurred in this frame
}

// compileShorthandMethod compiles a shorthand method like methodName() { ... }
// Similar to compileFunctionLiteral but for shorthand method syntax
func (c *Compiler) compileShorthandMethod(node *parser.ShorthandMethod, nameHint string) (uint16, []*Symbol, errors.PaseratiError) {
	// 1. Create a new Compiler instance for the method body
	functionCompiler := newFunctionCompiler(c)

	// 1.1 Mark this as a function body (has implicit 'arguments' binding)
	functionCompiler.isFunctionBody = true

	// 2. Determine and set the function name being compiled
	var determinedFuncName string
	if nameHint != "" {
		determinedFuncName = nameHint
	} else if node.Name != nil {
		determinedFuncName = node.Name.Value
	} else {
		determinedFuncName = "<shorthand-method>"
	}
	functionCompiler.compilingFuncName = determinedFuncName

	// 3. Define inner name in inner scope for recursion
	var funcNameForLookup string
	if node.Name != nil {
		funcNameForLookup = node.Name.Value
		functionCompiler.currentSymbolTable.Define(funcNameForLookup, nilRegister)
	} else if nameHint != "" {
		funcNameForLookup = nameHint
		functionCompiler.currentSymbolTable.Define(funcNameForLookup, nilRegister)
	}

	// 4. Define parameters in the function compiler's enclosed scope:
	// register-bound, or (paserati#467) spill-slot-bound once the register
	// budget reserved for parameters is exhausted.
	registerParamCount := 0
	for _, param := range node.Parameters {
		if _, usedRegister := functionCompiler.defineParamOrSpill(param.Name.Value); usedRegister {
			registerParamCount++
		}
	}

	// 4.5. Reserve the rest parameter's slot (if present) right here,
	// before default-parameter compilation below gets a chance to allocate
	// and free its own temporary registers - see
	// compileFunctionLiteralWithOptions's step 2.4 for the full explanation
	// of why this ordering matters (#443 investigation): when register-bound,
	// the VM hard-codes the rest array's destination as register index
	// `calleeFunc.Arity`, which is only correct if this is the very next
	// register handed out after the named parameters above.
	var restParamReg Register
	var restParamSpillIdx uint16
	var restParamIsSpilled bool
	haveRestParam := node.RestParameter != nil
	if haveRestParam {
		restParamReg, restParamSpillIdx, restParamIsSpilled = functionCompiler.reserveRestParamSlot()
		if !restParamIsSpilled {
			registerParamCount++
		}
	}

	// 5. Handle default parameters
	for _, param := range node.Parameters {
		if param.DefaultValue != nil {
			// Get the parameter's symbol (register- or, paserati#467,
			// spill-slot-bound)
			symbol, _, exists := functionCompiler.currentSymbolTable.Resolve(param.Name.Value)
			if !exists {
				// This should not happen if parameter definition worked correctly
				functionCompiler.addError(param.Name, fmt.Sprintf("parameter %s not found in symbol table", param.Name.Value))
				continue
			}
			// No TDZ tracking here (matches this loop's pre-existing behavior).
			functionCompiler.emitParamDefault(symbol, param.DefaultValue, -1, param.Token.Line, param.DefaultValue, param.Name.Value)
		}
	}

	// 6. Handle rest parameter (if present)
	// The register itself was already reserved at step 4.5, before default-
	// value temp registers could get in its way.
	if haveRestParam {
		restParamName := "__rest__"
		if node.RestParameter.Name != nil {
			restParamName = node.RestParameter.Name.Value
		}
		// Handle both simple rest parameters (...args) and destructured (...[x, y])
		if node.RestParameter.Name != nil || node.RestParameter.Pattern != nil {
			if restParamIsSpilled {
				functionCompiler.currentSymbolTable.DefineSpilled(restParamName, restParamSpillIdx)
				debugPrintf("// [Compiler] Rest parameter '%s' defined in spill slot %d\n", restParamName, restParamSpillIdx)
			} else {
				functionCompiler.currentSymbolTable.Define(restParamName, restParamReg)
				debugPrintf("// [Compiler] Rest parameter '%s' defined in R%d\n", restParamName, restParamReg)
			}
		}
	}

	// 7. Compile the body using the function compiler
	bodyReg := functionCompiler.regAlloc.Alloc()
	_, err := functionCompiler.compileNode(node.Body, bodyReg)
	functionCompiler.regAlloc.Free(bodyReg) // Free since function body doesn't return a value
	if err != nil {
		// Propagate errors (already appended to c.errors by sub-compiler)
	}

	// 8. Finalize function chunk (add implicit return to the function's chunk)
	functionCompiler.emitFinalReturn(node.Body.Token.Line)
	functionChunk := functionCompiler.chunk
	freeSymbols := functionCompiler.freeSymbols
	// Collect any additional errors from the sub-compilation
	if len(functionCompiler.errors) > 0 {
		c.errors = append(c.errors, functionCompiler.errors...)
	}
	regSize := functionCompiler.regAlloc.MaxRegs()
	functionChunk.NumSpillSlots = int(functionCompiler.nextSpillSlot) // Set spill slots needed

	// 9. Create the bytecode.Function object
	var funcName string
	if nameHint != "" {
		funcName = nameHint
	} else if node.Name != nil {
		funcName = node.Name.Value
	} else {
		funcName = "<shorthand-method>"
	}

	// 10. Add the function object to the outer compiler's constant pool
	// Arity: total parameters excluding 'this' (for VM register allocation)
	// Length: params before first default (for ECMAScript function.length property)
	arity := 0
	length := 0
	seenDefault := false
	hasSimpleParams := node.RestParameter == nil
	for _, param := range node.Parameters {
		if param.IsThis {
			continue
		}
		arity++
		if param.IsDestructuring || param.DefaultValue != nil ||
			(param.Name != nil && strings.HasPrefix(param.Name.Value, "__destructured_param_")) {
			hasSimpleParams = false
		}
		if !seenDefault && param.DefaultValue == nil {
			length++
		} else {
			seenDefault = true
		}
	}
	functionChunk.HasSimpleParameterList = hasSimpleParams
	funcValue := vm.NewFunction(arity, length, len(freeSymbols), int(regSize), node.RestParameter != nil, funcName, functionChunk, false, false, false, functionCompiler.hasLocalCaptures) // isGenerator=false, isAsync=false, isArrowFunction=false
	funcValue.AsFunction().SourceText = c.sourceTextOf(node)
	funcValue.AsFunction().NumRegisterParams = registerParamCount // paserati#467
	constIdx := c.chunk.AddConstant(funcValue)

	return constIdx, freeSymbols, nil
}

// compileArgumentsWithOptionalHandling compiles the provided call arguments
// using contiguous allocation to place them in their final positions.
//
// It used to also pad the argument count up to the callee's declared
// parameter count when the checker resolved a static function type with
// trailing optional parameters the call omitted, emitting an explicit
// OpLoadUndefined into each padded slot - see determineTotalArgCount
// (compile_expression.go) for the full explanation of why that padding
// was removed: the VM's own call setup (prepareCall, OpNew, and
// OpTailCall/OpTailCallMethod's frame-reuse path) already independently
// fills every declared parameter register up to Arity with Undefined
// regardless of how many arguments the call site actually passed, so the
// padding was redundant for default-parameter application and only
// corrupted `arguments.length`/the arguments object's contents with a
// phantom argument. finalArgCount is now simply the number of arguments
// the caller actually wrote (spread elements expanded where their length
// is known - see calculateEffectiveArgCount).
func (c *Compiler) compileArgumentsWithOptionalHandling(node *parser.CallExpression, firstTargetReg Register) ([]Register, int, errors.PaseratiError) {
	providedArgCount := len(node.Arguments)
	finalArgCount := providedArgCount

	// 2. Ensure argument registers exist and build register list
	// CRITICAL: Arguments must be at funcReg+1, funcReg+2, ... (VM calling convention)
	// But these registers may not be allocated yet! We must ensure they're within the function's register space.
	var argRegs []Register
	if finalArgCount > 0 {
		beforeMaxReg := c.regAlloc.maxReg
		// Ensure all argument registers are allocated by calling AllocContiguous
		// This extends maxReg to cover all arguments
		if firstTargetReg == c.regAlloc.nextReg {
			// Perfect case: arguments start right at the allocation frontier
			if debugRegAlloc {
				fmt.Printf("[ARG_ALLOC] Perfect case: firstTarget=R%d == nextReg, allocating %d args\n", firstTargetReg, finalArgCount)
			}
			c.regAlloc.AllocContiguous(finalArgCount)
		} else {
			// Arguments start beyond current allocation - need to ensure they're allocated
			// Calculate how many we need to allocate to reach firstTargetReg + finalArgCount
			// Use int arithmetic to avoid uint8 overflow issues
			lastArgRegInt := int(firstTargetReg) + finalArgCount - 1
			if lastArgRegInt >= int(c.regAlloc.nextReg) {
				// Need to extend allocation to cover these registers
				needed := lastArgRegInt - int(c.regAlloc.nextReg) + 1
				if debugRegAlloc {
					fmt.Printf("[ARG_ALLOC] Gap case: firstTarget=R%d, nextReg=R%d, lastArg=%d, allocating %d more\n",
						firstTargetReg, c.regAlloc.nextReg, lastArgRegInt, needed)
				}
				if needed > 0 {
					c.regAlloc.AllocContiguous(needed)
				}
			} else {
				if debugRegAlloc {
					fmt.Printf("[ARG_ALLOC] Already allocated: firstTarget=R%d, lastArg=%d, nextReg=R%d\n",
						firstTargetReg, lastArgRegInt, c.regAlloc.nextReg)
				}
			}
		}
		afterMaxReg := c.regAlloc.maxReg
		if debugRegAlloc {
			fmt.Printf("[ARG_ALLOC] maxReg: before=%d, after=%d (delta=%d)\n", beforeMaxReg, afterMaxReg, int(afterMaxReg)-int(beforeMaxReg))
		}

		// Now build the argRegs list
		for i := 0; i < finalArgCount; i++ {
			argRegs = append(argRegs, firstTargetReg+Register(i))
		}
	}

	// 3. Compile provided arguments, handling spread syntax
	effectiveArgIndex := 0
	for _, arg := range node.Arguments {
		if spreadElement, isSpread := arg.(*parser.SpreadElement); isSpread {
			// For now, spread syntax should be handled by the new spread call instructions
			// This path should not be reached with proper compiler flow
			return nil, 0, NewCompileError(spreadElement, "spread syntax should be handled by spread call instructions")
		} else {
			// Regular argument - compile directly into its target register
			if effectiveArgIndex >= len(argRegs) {
				return nil, 0, NewCompileError(arg, "too many arguments provided")
			}
			targetReg := argRegs[effectiveArgIndex]
			_, err := c.compileNode(arg, targetReg)
			if err != nil {
				return nil, 0, err
			}
			effectiveArgIndex++
		}
	}

	return argRegs, finalArgCount, nil
}

// addFreeSymbol adds a symbol identified as a free variable to the compiler's list.
// It ensures the symbol is added only once and returns its index in the freeSymbols slice.
// Returns a uint16 to support up to 65535 free variables (for large codebases like TSC).
func (c *Compiler) addFreeSymbol(node parser.Node, symbol *Symbol) uint16 {
	debugPrintf("// DEBUG addFreeSymbol: Adding '%s' as free variable (Register: R%d)\n", symbol.Name, symbol.Register)
	for i, free := range c.freeSymbols {
		// Compare by name and register instead of pointer comparison
		// This prevents duplicate upvalues for the same variable
		if free.Name == symbol.Name && free.Register == symbol.Register {
			debugPrintf("// DEBUG addFreeSymbol: Symbol '%s' already exists at index %d (REUSING)\n", symbol.Name, i)
			return uint16(i)
		}
	}
	// Check if we exceed limit (16-bit max for upvalue count in OpClosure16)
	if len(c.freeSymbols) >= 65535 {
		// Handle error: too many free variables
		c.errors = append(c.errors, NewCompileError(node, "compiler: too many free variables in function (max 65535)"))
		return 65535 // Indicate error state
	}
	c.freeSymbols = append(c.freeSymbols, symbol)
	debugPrintf("// DEBUG addFreeSymbol: Added '%s' at index %d (total free symbols: %d)\n", symbol.Name, len(c.freeSymbols)-1, len(c.freeSymbols))
	return uint16(len(c.freeSymbols) - 1)
}

// SetCallerScopeDesc sets the caller's scope descriptor for direct eval compilation.
// This allows eval code to resolve variable names to caller's registers.
// Note: The actual symbol table population happens in Compile() after the symbol table is reset.
// Also sets newTargetAvailable - if scopeDesc is provided, new.target is available from caller.
func (c *Compiler) SetCallerScopeDesc(scopeDesc *vm.ScopeDescriptor) {
	c.callerScopeDesc = scopeDesc
	// Direct eval code may use new.target only when its caller could
	// (ECMA-262 19.2.1.1 PerformEval step 7: inFunction).
	c.newTargetAvailable = scopeDesc != nil && scopeDesc.NewTargetAvailable
}

// inFieldInitializerFunctionScope reports whether the nearest non-arrow
// function scope here is a class field initializer (inlined into the
// constructor) rather than an ordinary function nested inside one, which
// inherits isClassFieldInitializer from its enclosing compiler.
func (c *Compiler) inFieldInitializerFunctionScope() bool {
	cc := c
	for cc.isArrowFunction && cc.enclosing != nil {
		cc = cc.enclosing
	}
	return cc.isClassFieldInitializer && (cc.enclosing == nil || !cc.enclosing.isClassFieldInitializer)
}

// isStrictEvalCode reports whether this is the top-level compiler of strict
// eval code, whose var and function declarations live in a fresh variable
// environment instead of the caller's.
func (c *Compiler) isStrictEvalCode() bool {
	return c.enclosing == nil && c.chunk.IsStrict && (c.isIndirectEval || c.callerScopeDesc != nil)
}

// superPropertyAvailable reports whether code compiled here may use
// super.x / super[x]: inside a method or class field initializer (which have
// a [[HomeObject]]), inside an arrow nested in one, or in direct eval code
// whose caller could (PerformEval step 7: inMethod).
func (c *Compiler) superPropertyAvailable() bool {
	for cc := c; cc != nil; cc = cc.enclosing {
		if cc.isMethodCompilation || cc.isClassFieldInitializer {
			return true
		}
		if cc.enclosing == nil {
			return cc.callerScopeDesc != nil && cc.callerScopeDesc.HasSuperBinding
		}
		if !cc.isArrowFunction {
			return false
		}
	}
	return false
}

// checkSuperPropertyAllowed reports a SyntaxError for super property access
// in top-level script code, or eval code not called from a function, where no
// [[HomeObject]] can exist. For direct eval inside a function the home object
// is only known at run time; OpGetSuper and friends throw the SyntaxError.
func (c *Compiler) checkSuperPropertyAllowed(node parser.Node) errors.PaseratiError {
	if c.enclosing != nil || c.callerScopeDesc != nil {
		return nil
	}
	err := NewCompileError(node, "SyntaxError: 'super' keyword unexpected here")
	c.errors = append(c.errors, err)
	return err
}

// GetCallerScopeDesc returns the caller's scope descriptor (if any).
func (c *Compiler) GetCallerScopeDesc() *vm.ScopeDescriptor {
	return c.callerScopeDesc
}

// SetIndirectEval sets the indirect eval mode.
// When true, let/const/class declarations are kept local instead of becoming globals.
// Note: newTargetAvailable is determined by callerScopeDesc - if present (direct eval),
// new.target is available; if absent (indirect eval), new.target is not available.
func (c *Compiler) SetIndirectEval(indirect bool) {
	c.isIndirectEval = indirect
	// newTargetAvailable is determined by SetCallerScopeDesc - don't set it here
}

// IsEvalCreatedBinding checks if a variable name would be a NEW binding created by eval.
// Returns true if we're in direct eval mode AND the name is not from the caller's scope.
// Eval-created bindings should use heap storage to support deletion per ECMAScript spec.
func (c *Compiler) IsEvalCreatedBinding(name string) bool {
	if c.callerScopeDesc == nil {
		// Not in eval mode
		return false
	}
	// Check if the name is in the caller's scope (not deletable)
	for _, localName := range c.callerScopeDesc.LocalNames {
		if localName == name {
			return false // From caller scope, not eval-created
		}
	}
	// New binding created by eval - should be deletable
	return true
}

// ShouldUseHeapForEvalBinding checks if an eval-created binding should use heap storage.
// This enables deletion of eval-created var/function bindings per ECMAScript spec.
// NOTE: This function is only called from let/const declaration paths. Per ECMAScript,
// let/const/class declarations in eval should always be local to the eval's lexical
// environment, never promoted to the outer scope. When isIndirectEval is true (set for
// all eval modes), we return false to keep let/const as local registers.
func (c *Compiler) ShouldUseHeapForEvalBinding(name string) bool {
	// In eval mode, let/const should always be local (not heap)
	if c.isIndirectEval {
		return false
	}
	// Only applies to non-strict direct eval
	if c.callerScopeDesc == nil || c.chunk.IsStrict {
		return false
	}
	return c.IsEvalCreatedBinding(name)
}

// findVarInFunctionScope looks for a var in the current function's scope chain.
// Unlike Resolve(), this stops at function boundaries (doesn't cross into enclosing compilers).
// This is used to check if a var was pre-defined during block hoisting in the SAME function.
// Returns the symbol and the function-level table if found, otherwise returns zero Symbol and nil.
// storeToHoistedVar emits the store for a `var` binding whose name was already
// hoisted into this function's scope (or, at top level, to a global) by
// collectVarDeclarations, and reports whether such a binding was found.
//
// `var` is function-scoped, so a declaration or loop head nested inside a block
// must write *through* to the hoisted binding rather than define a new one -
// defining one in the current scope shadows the hoisted register, so the value
// lands in the shadow and a read after the block sees the still-undefined
// hoisted binding. findVarInFunctionScope walks out of enclosing blocks but
// stops at the enclosing compiler, so a var can never write into an outer
// function's binding.
func (c *Compiler) storeToHoistedVar(name string, valueReg Register, line int) bool {
	sym, funcTable := c.findVarInFunctionScope(name)
	if funcTable == nil {
		return false
	}
	switch {
	case sym.IsGlobal:
		// Top-level var inside a block: the hoisted binding is a global.
		c.emitSetGlobal(sym.GlobalIndex, valueReg, line)
	case sym.IsSpilled:
		c.emitStoreSpill(sym.SpillIndex, valueReg, line)
	case sym.Register != nilRegister:
		if valueReg != sym.Register {
			c.emitMove(sym.Register, valueReg, line)
		}
	default:
		// Symbol exists but has no storage yet - claim this register for it.
		funcTable.Define(name, valueReg)
		c.regAlloc.Pin(valueReg)
	}
	return true
}

// predefineLexicalName gives one let/const binding its TDZ marker in the current
// block scope, so a read before the declaration line throws
// "Cannot access '<name>' before initialization" rather than falling through to
// an outer binding or reporting the name as undefined.
//
// A no-op when the name is already defined in the CURRENT scope only (not outer
// scopes), which is what lets an inner block shadow an outer binding.
//
// Callers must invoke this once per declarator. The three sites that used to
// inline this body all read the statement's legacy first-declaration alias
// (s.Name), so `let a = 1, b = 2` marked only a.
func (c *Compiler) predefineLexicalName(name string, isConst bool, line int) {
	if _, alreadyInCurrentScope := c.currentSymbolTable.store[name]; alreadyInCurrentScope {
		return
	}
	if reg, ok := c.regAlloc.TryAllocForVariable(); ok {
		if isConst {
			c.currentSymbolTable.DefineConstTDZ(name, reg)
		} else {
			c.currentSymbolTable.DefineTDZ(name, reg)
		}
		c.regAlloc.Pin(reg)
		c.emitLoadUninitialized(reg, line)
		debugPrintf("// [BlockPredefine] Pre-defined lexical '%s' in register R%d (symbolTable=%p)\n", name, reg, c.currentSymbolTable)
		return
	}
	// Variable register threshold reached, use spilling.
	spillIdx := c.AllocSpillSlot()
	if isConst {
		c.currentSymbolTable.DefineConstTDZSpilled(name, spillIdx)
	} else {
		c.currentSymbolTable.DefineTDZSpilled(name, spillIdx)
	}
	tempReg := c.regAlloc.Alloc()
	c.emitLoadUninitialized(tempReg, line)
	c.emitStoreSpill(spillIdx, tempReg, line)
	c.regAlloc.Free(tempReg)
	debugPrintf("// [BlockPredefine] Pre-defined lexical '%s' in SPILL SLOT %d (symbolTable=%p)\n", name, spillIdx, c.currentSymbolTable)
}

// predefineEvalLexicalName is predefineLexicalName for direct-eval code, where a
// caller-local of the same name must be *shadowed* rather than deferred to: the
// eval's own let/const always introduces a fresh binding in its own lexical
// environment, so only a real (non-caller-local) definition already in this
// scope suppresses the marker.
func (c *Compiler) predefineEvalLexicalName(name string, isConst bool, line int) {
	if existing, ok := c.currentSymbolTable.store[name]; ok && !existing.IsCallerLocal {
		return
	}
	if reg, ok := c.regAlloc.TryAllocForVariable(); ok {
		if isConst {
			c.currentSymbolTable.DefineConstTDZ(name, reg)
		} else {
			c.currentSymbolTable.DefineTDZ(name, reg)
		}
		c.regAlloc.Pin(reg)
		c.emitLoadUninitialized(reg, line)
		return
	}
	spillIdx := c.AllocSpillSlot()
	if isConst {
		c.currentSymbolTable.DefineConstTDZSpilled(name, spillIdx)
	} else {
		c.currentSymbolTable.DefineTDZSpilled(name, spillIdx)
	}
	tempReg := c.regAlloc.Alloc()
	c.emitLoadUninitialized(tempReg, line)
	c.emitStoreSpill(spillIdx, tempReg, line)
	c.regAlloc.Free(tempReg)
}

// varHoistTable returns the symbol table a `var` binding belongs in: this
// compiler's function-level table, found by walking out of any enclosing block
// scopes but stopping at the enclosing compiler (a var never lands in an outer
// function's scope).
func (c *Compiler) varHoistTable() *SymbolTable {
	funcTable := c.currentSymbolTable
	for funcTable.Outer != nil {
		if c.enclosing != nil && c.isDefinedInEnclosingCompiler(funcTable.Outer) {
			break
		}
		funcTable = funcTable.Outer
	}
	return funcTable
}

func (c *Compiler) findVarInFunctionScope(name string) (Symbol, *SymbolTable) {
	// Walk up the scope chain within this compiler's function
	funcTable := c.currentSymbolTable
	for funcTable != nil {
		// Check if the name is defined in this scope
		if sym, found := funcTable.store[name]; found {
			return sym, funcTable
		}
		// Stop if we've reached the function-level table (outer is from enclosing compiler or nil)
		if funcTable.Outer == nil {
			break
		}
		if c.enclosing != nil && c.isDefinedInEnclosingCompiler(funcTable.Outer) {
			break
		}
		funcTable = funcTable.Outer
	}
	return Symbol{}, nil
}

// resolveCallerLocal looks up a variable name in the caller's scope descriptor.
// Returns the register index if found, or -1 if not found.
func (c *Compiler) resolveCallerLocal(name string) int {
	if c.callerScopeDesc == nil {
		return -1
	}
	for i, localName := range c.callerScopeDesc.LocalNames {
		if localName == name {
			return i
		}
	}
	return -1
}

// paramScopeHasArguments reports whether this function's parameter scope
// binds 'arguments': the implicit arguments object of a non-arrow function,
// or a parameter of that name.
func (c *Compiler) paramScopeHasArguments() bool {
	if !c.isArrowFunction {
		return true
	}
	for _, name := range c.parameterList {
		if name == "arguments" {
			return true
		}
	}
	return false
}

// evalImmutableNames is ScopeDescriptor.ImmutableNames: the immutable local
// bindings in scope (innermost binding of each name wins).
func (c *Compiler) evalImmutableNames() map[string]bool {
	var out map[string]bool
	seen := map[string]bool{}
	for t := c.currentSymbolTable; t != nil; t = t.Outer {
		for name, sym := range t.store {
			if seen[name] {
				continue
			}
			seen[name] = true
			if sym.IsImmutable && !sym.IsGlobal {
				if out == nil {
					out = map[string]bool{}
				}
				out[name] = sym.IsStrictImmutable
			}
		}
	}
	return out
}

// evalParameterNames is ScopeDescriptor.ParameterNames: the parameter names
// when a direct eval sits in a parameter initializer, else nil.
func (c *Compiler) evalParameterNames() []string {
	if !c.hasEvalInDefaultParam {
		return nil
	}
	return append([]string(nil), c.parameterList...)
}

// generateScopeDescriptor creates a ScopeDescriptor from the current symbol table.
// This is called when a function contains direct eval, to allow eval code to access local variables.
func (c *Compiler) generateScopeDescriptor() *vm.ScopeDescriptor {
	// Get the maximum register used to size the array
	maxReg := int(c.regAlloc.MaxRegs())
	if maxReg == 0 {
		return &vm.ScopeDescriptor{
			LocalNames:              []string{},
			UpvalueNames:            c.upvalueNames(),
			EvalEnvNames:            c.evalEnvNamesInScope(),
			HasArgumentsBinding:     c.mayHaveArguments(),
			InDefaultParameterScope: c.hasEvalInDefaultParam,
			ParamScopeHasArguments:  c.paramScopeHasArguments(),
			HasLexicalArguments:     c.hasLexicalArguments,
			ParameterNames:          c.evalParameterNames(),
			ImmutableNames:          c.evalImmutableNames(),
			HasSuperBinding:         c.superPropertyAvailable(),
			NewTargetAvailable:      c.newTargetAvailable,
			InClassFieldInitializer: c.hasEvalInFieldInitializer, // Class field initializers forbid 'arguments' in eval
			PrivateBrandStack:       c.convertBrandStackToVM(),   // Private field brand context
			CurrentPrivateBrand:     c.currentPrivateBrand,       // Current brand ID
			CurrentPrivateBrandInfo: c.convertBrandInfoToVM(&c.currentPrivateBrandInfo),
		}
	}

	// Create array mapping register index to variable name
	localNames := make([]string, maxReg)

	// Use allLocalNames if available (tracks all variables including those from popped scopes)
	// Otherwise fall back to walking the current symbol table
	// allLocalNames also covers block scopes that have closed; the
	// function's own scope then wins for the registers it holds (pinned for
	// the whole call). Either alone can miss names: a function may track
	// only its eval env (compile_eval_env.go) in allLocalNames.
	for reg, name := range c.allLocalNames {
		if int(reg) < len(localNames) {
			localNames[reg] = name
		}
	}
	c.collectLocalNames(c.currentSymbolTable, localNames)

	return &vm.ScopeDescriptor{
		LocalNames:              localNames,
		UpvalueNames:            c.upvalueNames(),
		EvalEnvNames:            c.evalEnvNamesInScope(),
		HasArgumentsBinding:     c.mayHaveArguments(),
		InDefaultParameterScope: c.hasEvalInDefaultParam,
		ParamScopeHasArguments:  c.paramScopeHasArguments(),
		HasLexicalArguments:     c.hasLexicalArguments,
		ParameterNames:          c.evalParameterNames(),
		ImmutableNames:          c.evalImmutableNames(),
		HasSuperBinding:         c.superPropertyAvailable(),
		NewTargetAvailable:      c.newTargetAvailable,
		InClassFieldInitializer: c.hasEvalInFieldInitializer, // Class field initializers forbid 'arguments' in eval
		PrivateBrandStack:       c.convertBrandStackToVM(),   // Private field brand context
		CurrentPrivateBrand:     c.currentPrivateBrand,       // Current brand ID
		CurrentPrivateBrandInfo: c.convertBrandInfoToVM(&c.currentPrivateBrandInfo),
	}
}

// convertBrandStackToVM converts the compiler's brand stack to VM format for eval.
func (c *Compiler) convertBrandStackToVM() []vm.PrivateBrandInfoVM {
	if len(c.privateBrandStack) == 0 {
		return nil
	}
	result := make([]vm.PrivateBrandInfoVM, len(c.privateBrandStack))
	for i, brandInfo := range c.privateBrandStack {
		converted := c.convertBrandInfoToVM(&brandInfo)
		if converted != nil {
			result[i] = *converted
		} else {
			// Empty brand info - just preserve the brand ID
			result[i] = vm.PrivateBrandInfoVM{BrandID: brandInfo.BrandID}
		}
	}
	return result
}

// convertBrandInfoToVM converts a single PrivateBrandInfo to VM format.
func (c *Compiler) convertBrandInfoToVM(info *PrivateBrandInfo) *vm.PrivateBrandInfoVM {
	if info == nil {
		return nil
	}
	// Handle case where maps might be nil
	var declaredFields map[string]bool
	if info.DeclaredFields != nil {
		declaredFields = make(map[string]bool, len(info.DeclaredFields))
		for k, v := range info.DeclaredFields {
			declaredFields[k] = v
		}
	}
	var memberKinds map[string]vm.PrivateMemberKindVM
	if info.MemberKinds != nil {
		memberKinds = make(map[string]vm.PrivateMemberKindVM, len(info.MemberKinds))
		for k, v := range info.MemberKinds {
			memberKinds[k] = vm.PrivateMemberKindVM(v)
		}
	}
	return &vm.PrivateBrandInfoVM{
		BrandID:        info.BrandID,
		DeclaredFields: declaredFields,
		MemberKinds:    memberKinds,
	}
}

// restoreBrandContextFromVM restores the private brand context from a VM scope descriptor.
// This is used when compiling direct eval code to give it access to enclosing class private fields.
func (c *Compiler) restoreBrandContextFromVM(scopeDesc *vm.ScopeDescriptor) {
	if scopeDesc == nil {
		return
	}

	// Restore brand stack
	if len(scopeDesc.PrivateBrandStack) > 0 {
		c.privateBrandStack = make([]PrivateBrandInfo, len(scopeDesc.PrivateBrandStack))
		for i, vmInfo := range scopeDesc.PrivateBrandStack {
			c.privateBrandStack[i] = c.convertVMBrandInfoToCompiler(&vmInfo)
		}
	}

	// Restore current brand
	c.currentPrivateBrand = scopeDesc.CurrentPrivateBrand
	if scopeDesc.CurrentPrivateBrandInfo != nil {
		c.currentPrivateBrandInfo = c.convertVMBrandInfoToCompiler(scopeDesc.CurrentPrivateBrandInfo)
	}
}

// convertVMBrandInfoToCompiler converts a VM PrivateBrandInfoVM to compiler PrivateBrandInfo.
func (c *Compiler) convertVMBrandInfoToCompiler(vmInfo *vm.PrivateBrandInfoVM) PrivateBrandInfo {
	if vmInfo == nil {
		return PrivateBrandInfo{}
	}
	// Copy declared fields
	declaredFields := make(map[string]bool, len(vmInfo.DeclaredFields))
	for k, v := range vmInfo.DeclaredFields {
		declaredFields[k] = v
	}
	// Convert member kinds
	memberKinds := make(map[string]PrivateMemberKind, len(vmInfo.MemberKinds))
	for k, v := range vmInfo.MemberKinds {
		memberKinds[k] = PrivateMemberKind(v)
	}
	return PrivateBrandInfo{
		BrandID:        vmInfo.BrandID,
		DeclaredFields: declaredFields,
		MemberKinds:    memberKinds,
	}
}

// collectLocalNames recursively collects local variable names from the symbol table chain
func (c *Compiler) collectLocalNames(st *SymbolTable, localNames []string) {
	if st == nil {
		return
	}

	// Collect from current scope
	for name, symbol := range st.store {
		if !symbol.IsGlobal && int(symbol.Register) < len(localNames) {
			localNames[symbol.Register] = name
		}
	}

	// Note: We don't recurse into outer scopes here because:
	// 1. For function compilers, currentSymbolTable is the function's own scope
	// 2. Outer scopes belong to enclosing functions (handled by upvalues, not direct access)
}

// trackLocalName records a local variable allocation in allLocalNames for ScopeDescriptor generation.
// This must be called whenever a local (non-global) variable is defined with a register.
func (c *Compiler) trackLocalName(name string, reg Register) {
	if c.allLocalNames != nil && reg != nilRegister {
		c.allLocalNames[reg] = name
	}
}

// emitPlaceholderJump emits a jump instruction with a placeholder offset (0xFFFFFFFF).
// Returns the position of the start of the jump instruction in the bytecode.
// For OpJumpIfFalse, srcReg is the condition register.
// For OpJump, srcReg is ignored (pass 0 or any value).
//
// The offset operand is 32-bit (see #482): a function whose compiled bytecode
// is large enough to need a jump distance beyond a 16-bit signed range (real
// generated code, such as ajv's compiled JSON-Schema validators, gets there)
// used to be uncompilable. 32 bits away from ever mattering for a single
// function's bytecode size is a good trade against the extra 2 bytes/jump.
func (c *Compiler) emitPlaceholderJump(op vm.OpCode, srcReg Register, line int) int {
	pos := len(c.chunk.Code)
	if debugCompiler {
		fmt.Printf("[EMIT PLACEHOLDER] pos=%d op=%v reg=%d line=%d func=%s\n",
			pos, op, srcReg, line, c.compilingFuncName)
	}
	c.emitOpCode(op, line)
	if op == vm.OpJumpIfFalse || op == vm.OpJumpIfUndefined || op == vm.OpJumpIfNull || op == vm.OpJumpIfNullish {
		c.emitByte(byte(srcReg)) // Register operand
		c.emitUint32(0xFFFFFFFF) // Placeholder offset
	} else { // OpJump
		c.emitUint32(0xFFFFFFFF) // Placeholder offset
	}
	return pos
}

// patchJump calculates the distance from a placeholder jump instruction
// to the current end of the bytecode and writes the offset back.
func (c *Compiler) patchJump(placeholderPos int) {
	op := vm.OpCode(c.chunk.Code[placeholderPos])
	operandStartPos := placeholderPos + 1
	if op == vm.OpJumpIfFalse || op == vm.OpJumpIfUndefined || op == vm.OpJumpIfNull || op == vm.OpJumpIfNullish {
		operandStartPos = placeholderPos + 2 // Skip register byte
	}

	// Calculate offset from the position *after* the jump instruction
	jumpInstructionEndPos := operandStartPos + 4
	offset := len(c.chunk.Code) - jumpInstructionEndPos

	if debugCompiler {
		fmt.Printf("[PATCH JUMP] pos=%d op=%v offset=%d (from %d to %d)\n",
			placeholderPos, op, offset, jumpInstructionEndPos, len(c.chunk.Code))
	}

	if offset > math.MaxInt32 || offset < math.MinInt32 { // Use math constants
		c.recordJumpOverflow(placeholderPos, offset)
		return
	}

	// Write the 32-bit offset back into the placeholder bytes (Big Endian)
	writeInt32BE(c.chunk.Code[operandStartPos:operandStartPos+4], int32(offset))
}

// emitBackwardJump emits an unconditional OpJump whose target (an already-known
// earlier position, such as a loop's start) is encoded directly rather than via
// a placeholder+patch, since the offset is known immediately. Used by loop
// constructs to jump back to their condition/start.
func (c *Compiler) emitBackwardJump(targetPC int, line int) {
	c.emitJumpToKnownTarget(vm.OpJump, 0, targetPC, line)
}

// emitJumpToKnownTarget emits a jump instruction (conditional if srcReg's op
// needs a register operand, e.g. OpJumpIfFalse; unconditional OpJump
// otherwise) whose target position is already known, encoding the offset
// directly rather than via a placeholder+patch.
func (c *Compiler) emitJumpToKnownTarget(op vm.OpCode, srcReg Register, targetPC int, line int) {
	c.emitOpCode(op, line)
	hasRegOperand := op == vm.OpJumpIfFalse || op == vm.OpJumpIfUndefined || op == vm.OpJumpIfNull || op == vm.OpJumpIfNullish
	if hasRegOperand {
		c.emitByte(byte(srcReg))
	}
	jumpInstructionEndPos := len(c.chunk.Code) + 4
	offset := targetPC - jumpInstructionEndPos
	if offset > math.MaxInt32 || offset < math.MinInt32 {
		c.recordJumpOverflow(len(c.chunk.Code)-1, offset)
		c.emitUint32(0) // keep bytecode well-formed even though compile will fail
		return
	}
	c.emitUint32(uint32(int32(offset)))
}

// recordJumpOverflow reports a jump whose distance exceeds the 32-bit branch
// offset — i.e. a function too large for the bytecode format — as a graceful
// compile error instead of panicking. The unpatched placeholder is harmless: a
// non-empty error list aborts the compile before the chunk can run.
func (c *Compiler) recordJumpOverflow(placeholderPos, offset int) {
	c.errors = append(c.errors, &errors.CompileError{
		Position: errors.Position{Line: c.chunk.GetLine(placeholderPos)},
		Msg: fmt.Sprintf("function too large: a jump offset of %d bytes exceeds the 32-bit "+
			"branch limit (±2147483647); split this function into smaller ones", offset),
	})
}

// patchJumpToTarget patches a jump to a specific target PC
func (c *Compiler) patchJumpToTarget(placeholderPos int, targetPC int) {
	op := vm.OpCode(c.chunk.Code[placeholderPos])
	operandStartPos := placeholderPos + 1
	if op == vm.OpJumpIfFalse || op == vm.OpJumpIfUndefined || op == vm.OpJumpIfNull || op == vm.OpJumpIfNullish {
		operandStartPos = placeholderPos + 2 // Skip register byte
	}
	if op == vm.OpEnterFinally {
		operandStartPos = placeholderPos + 3
	}

	// Calculate offset from the position *after* the jump instruction to the target
	jumpInstructionEndPos := operandStartPos + 4
	offset := targetPC - jumpInstructionEndPos

	if debugCompiler {
		fmt.Printf("[PATCH JUMP TO TARGET] pos=%d op=%v offset=%d (from %d to %d)\n",
			placeholderPos, op, offset, jumpInstructionEndPos, targetPC)
	}

	if offset > math.MaxInt32 || offset < math.MinInt32 {
		c.recordJumpOverflow(placeholderPos, offset)
		return
	}

	// Write the 32-bit offset back into the placeholder bytes (Big Endian)
	writeInt32BE(c.chunk.Code[operandStartPos:operandStartPos+4], int32(offset))
}

// writeInt32BE writes a signed 32-bit value into 4 bytes, Big Endian.
func writeInt32BE(dst []byte, v int32) {
	dst[0] = byte(v >> 24)
	dst[1] = byte(v >> 16)
	dst[2] = byte(v >> 8)
	dst[3] = byte(v)
}

// storeToLvalue is a helper function to store a value back to different types of lvalues
func (c *Compiler) storeToLvalue(lvalueKind int, identInfo, memberInfo, indexInfo interface{}, valueReg Register, line int) {
	const (
		lvalueIdentifier = iota
		lvalueMemberExpr
		lvalueIndexExpr
	)

	switch lvalueKind {
	case lvalueIdentifier:
		info := identInfo.(updateIdentInfo)
		if info.isCaller {
			if info.targetReg != nilRegister && valueReg != info.targetReg {
				c.emitMove(info.targetReg, valueReg, line)
			}
			c.emitSetCallerBinding(info.callerIndex, info.callerIsUpvalue, valueReg, line)
		} else if info.isGlobal {
			c.emitSetGlobal(info.globalIndex, valueReg, line)
		} else if info.isUpvalue {
			c.emitSetUpvalue(info.upvalueIndex, valueReg, line)
		} else if info.isSpilled {
			// Same defect as the fused path had: a spilled local's Register is
			// zero, so moving into it writes R0 and drops the assignment.
			c.emitStoreSpill(info.spillIndex, valueReg, line)
		} else {
			if valueReg != info.targetReg {
				c.emitMove(info.targetReg, valueReg, line)
			}
		}

	case lvalueMemberExpr:
		info := memberInfo.(struct {
			objectReg      Register
			nameConstIdx   uint16
			isPrivateField bool
		})
		if info.isPrivateField {
			c.emitSetPrivateField(info.objectReg, valueReg, info.nameConstIdx, line)
		} else {
			c.emitSetProp(info.objectReg, valueReg, info.nameConstIdx, line)
		}

	case lvalueIndexExpr:
		info := indexInfo.(struct {
			arrayReg Register
			indexReg Register
		})
		c.emitOpCode(vm.OpSetIndex, line)
		c.emitByte(byte(info.arrayReg))
		c.emitByte(byte(info.indexReg))
		c.emitByte(byte(valueReg))
	}
}

// addError creates a CompileError and appends it to the compiler's error list.
// addErrorWithCode reports a compile error tagged with the TypeScript error
// code it corresponds to. Messages on coded diagnostics must match
// TypeScript's wording exactly — see checker.addErrorWithCode.
func (c *Compiler) addErrorWithCode(node parser.Node, code string, msg string) {
	before := len(c.errors)
	c.addError(node, msg)
	if len(c.errors) > before {
		if compileErr, ok := c.errors[len(c.errors)-1].(*errors.CompileError); ok {
			compileErr.ErrorCode = code
		}
	}
}

func (c *Compiler) addError(node parser.Node, msg string) {
	token := parser.GetTokenFromNode(node)
	compileErr := &errors.CompileError{
		Position: errors.Position{
			Line:     token.Line,
			Column:   token.Column,
			StartPos: token.StartPos,
			EndPos:   token.EndPos,
		},
		Msg: msg,
	}
	c.errors = append(c.errors, compileErr)
}

// resolutionError marks err as a module loading/linking failure.
func resolutionError(err *errors.CompileError) *errors.CompileError {
	err.Resolution = true
	return err
}

func NewCompileError(node parser.Node, msg string) *errors.CompileError {
	token := parser.GetTokenFromNode(node)
	return &errors.CompileError{
		Position: errors.Position{
			Line:     token.Line,
			Column:   token.Column,
			StartPos: token.StartPos,
			EndPos:   token.EndPos,
		},
		Msg: msg,
	}
}

// pushLoopContext adds a new loop context to the stack.
func (c *Compiler) pushLoopContext(loopStartPos, continueTargetPos int) {
	context := &LoopContext{
		LoopStartPos:               loopStartPos,
		ContinueTargetPos:          continueTargetPos,
		BreakPlaceholderPosList:    make([]int, 0),
		ContinuePlaceholderPosList: make([]int, 0),
	}
	c.loopContextStack = append(c.loopContextStack, context)
	context.WithDepth, context.WithCount = c.currentFuncWithDepth, c.currentFuncWithCount
}

// popLoopContext removes the current loop context from the stack.
func (c *Compiler) popLoopContext() {
	if len(c.loopContextStack) > 0 {
		c.loopContextStack = c.loopContextStack[:len(c.loopContextStack)-1]
	}
	// Consider adding error handling if pop is called on an empty stack
}

// currentLoopContext returns the loop context currently at the top of the stack, or nil if empty.
func (c *Compiler) currentLoopContext() *LoopContext {
	if len(c.loopContextStack) == 0 {
		return nil
	}
	return c.loopContextStack[len(c.loopContextStack)-1]
}

// declareLoopBodyLocalRegister records that reg backs a let/const/class binding
// declared directly in the innermost currently-compiling loop's body (#132),
// so the loop can close any open upvalue pointing at it once each iteration
// finishes - giving that iteration's closures their own captured value instead
// of all iterations sharing whatever the register holds when the loop ends.
// A no-op outside of a loop body. The register is pinned like a loop header's
// per-iteration registers, for the same reason: it must not be handed to a
// different declaration later in the same loop body, or closing it at the
// iteration boundary could close the wrong variable's upvalue.
//
// The binding is recorded with EVERY enclosing loop context, not just the
// innermost: a switch or a labeled statement pushes its own pseudo context
// (for break) that never closes anything, so a binding in a switch case (or
// in a block under a label) inside a loop was never closed. Its
// register kept an open upvalue across iterations, and code earlier in the
// loop body that had used the same register as a temporary (the switch's
// case comparison, say) overwrote the captured value on the next iteration
// (paserati#531). Closing at an outer loop's iteration boundary is always
// safe: whatever binding occupies a loop-body register there is itself
// per-iteration.
func (c *Compiler) declareLoopBodyLocalRegister(reg Register) {
	if len(c.loopContextStack) == 0 {
		return
	}
	c.regAlloc.Pin(reg)
	for _, lc := range c.loopContextStack {
		lc.BodyPerIterationRegs = append(lc.BodyPerIterationRegs, reg)
	}
}

// declareLoopBodyLocalSpill is declareLoopBodyLocalRegister's spill-slot
// counterpart, for a class declared directly in a loop body - local class
// name bindings always live in a spill slot (#128), never a register. Spill
// slots are never reused (AllocSpillSlot is a monotonic counter), so unlike
// the register case there's no need to pin anything against reuse.
func (c *Compiler) declareLoopBodyLocalSpill(spillIdx uint16) {
	// Every enclosing loop context, for the same reason as
	// declareLoopBodyLocalRegister.
	for _, lc := range c.loopContextStack {
		lc.BodyPerIterationSpills = append(lc.BodyPerIterationSpills, spillIdx)
	}
}

// trackIfLoopBodyLocal looks up name in the current symbol table and, if it
// resolved to a local (non-global) register- or spill-backed binding, records
// it against the innermost currently-compiling loop's body for per-iteration
// closing (#132). Call this once a let/const/class declaration's binding has
// reached its final form in the symbol table. A no-op if name didn't resolve
// to a local binding, or outside of a loop body.
func (c *Compiler) trackIfLoopBodyLocal(name string) {
	sym, _, found := c.currentSymbolTable.Resolve(name)
	if !found || sym.IsGlobal {
		return
	}
	if sym.IsSpilled {
		c.declareLoopBodyLocalSpill(sym.SpillIndex)
	} else if sym.Register != nilRegister {
		c.declareLoopBodyLocalRegister(sym.Register)
	}
}

// trackDestructuredLoopBodyLocals is trackIfLoopBodyLocal for the names a
// let or const pattern declares.
func (c *Compiler) trackDestructuredLoopBodyLocals(decl parser.Statement, keyword *lexer.Token) {
	if len(c.loopContextStack) == 0 || isVarDeclToken(keyword) {
		return
	}
	for _, name := range parser.DeclaredNames(decl) {
		c.trackIfLoopBodyLocal(name)
	}
}

// headPerIterationBindings returns the storage of the bindings a let/const loop
// *head* pattern introduced, so the loop can give each iteration a fresh one.
// It is the header counterpart of trackIfLoopBodyLocal (#132), and exists
// because a pattern head's bindings are created deep inside the destructuring
// helpers - nested targets, defaults and rest elements all land in the symbol
// table through different paths - so collecting registers at each binding site
// would mean threading a sink through all of them. Looking the names up once
// the pattern is bound gets every shape.
//
// Only the CURRENT scope is consulted, deliberately: unlike a body declaration,
// whose binding is certainly in the current table by the time it is tracked, a
// head pattern name may coincide with an outer binding. Resolving outward and
// closing that register would clobber an enclosing scope's variable.
func (c *Compiler) headPerIterationBindings(decl parser.Statement) (regs []Register, spills []uint16) {
	for _, name := range parser.DeclaredNames(decl) {
		sym, ok := c.currentSymbolTable.store[name]
		if !ok || sym.IsGlobal {
			continue
		}
		if sym.IsSpilled {
			spills = append(spills, sym.SpillIndex)
		} else if sym.Register != nilRegister {
			regs = append(regs, sym.Register)
		}
	}
	return regs, spills
}

// closeLoopBodyPerIterationBindings emits OpCloseUpvalue(Spill) for every
// body-declared per-iteration binding tracked on lc (#132). Called at the
// same point in each loop's compile where its own header per-iteration
// registers are closed - once continues have been patched to land there, and
// before the update/next-iteration step runs.
func (c *Compiler) closeLoopBodyPerIterationBindings(lc *LoopContext, line int) {
	if lc == nil {
		return
	}
	for _, reg := range lc.BodyPerIterationRegs {
		c.emitCloseUpvalue(reg, line)
	}
	for _, spillIdx := range lc.BodyPerIterationSpills {
		c.emitCloseUpvalueSpill(spillIdx, line)
	}
}

// --- Private Field Brand Tracking ---
// Each class gets a unique brand ID to distinguish private fields with the same name
// across different classes (Parent.#field vs Child.#field should be different)
// Additionally, we track which private field names each class declares, so nested classes
// can access outer class private fields using the outer class's brand.

// PrivateMemberKind indicates what kind of private member is declared
type PrivateMemberKind int

const (
	PrivateMemberField    PrivateMemberKind = iota // Regular data field
	PrivateMemberMethod                            // Private method
	PrivateMemberGetter                            // Private getter
	PrivateMemberSetter                            // Private setter
	PrivateMemberAccessor                          // Private getter+setter
)

// PrivateBrandInfo tracks a class's brand ID and the private field names it declares
type PrivateBrandInfo struct {
	BrandID        int
	DeclaredFields map[string]bool              // Set of private field names (without #) this class declares
	MemberKinds    map[string]PrivateMemberKind // Kind of each private member
}

// enterClassBrand assigns a new unique brand ID and pushes it onto the stack.
// Call this when entering a class body compilation.
func (c *Compiler) enterClassBrand() int {
	// Get brand counter from top-level compiler
	topLevel := c.getTopLevelCompiler()
	topLevel.privateBrandCounter++
	brandID := topLevel.privateBrandCounter

	// Push current brand info onto stack before changing
	c.privateBrandStack = append(c.privateBrandStack, c.currentPrivateBrandInfo)
	c.currentPrivateBrandInfo = PrivateBrandInfo{
		BrandID:        brandID,
		DeclaredFields: make(map[string]bool),
		MemberKinds:    make(map[string]PrivateMemberKind),
	}
	c.currentPrivateBrand = brandID

	debugPrintf("// DEBUG enterClassBrand: Assigned brand ID %d\n", brandID)
	return brandID
}

// exitClassBrand pops the current brand and restores the previous one.
// Call this when exiting a class body compilation.
func (c *Compiler) exitClassBrand() {
	if len(c.privateBrandStack) > 0 {
		c.currentPrivateBrandInfo = c.privateBrandStack[len(c.privateBrandStack)-1]
		c.privateBrandStack = c.privateBrandStack[:len(c.privateBrandStack)-1]
		c.currentPrivateBrand = c.currentPrivateBrandInfo.BrandID
	} else {
		c.currentPrivateBrandInfo = PrivateBrandInfo{}
		c.currentPrivateBrand = 0
	}
	debugPrintf("// DEBUG exitClassBrand: Restored brand ID %d\n", c.currentPrivateBrand)
}

// declarePrivateField registers a private field name as declared by the current class.
// Call this when compiling private field/method/accessor declarations.
func (c *Compiler) declarePrivateField(fieldName string) {
	c.declarePrivateMember(fieldName, PrivateMemberField)
}

// declarePrivateMember registers a private member with its kind.
func (c *Compiler) declarePrivateMember(fieldName string, kind PrivateMemberKind) {
	if c.currentPrivateBrandInfo.DeclaredFields != nil {
		c.currentPrivateBrandInfo.DeclaredFields[fieldName] = true
		// For accessors, merge getter+setter into accessor kind
		if existingKind, exists := c.currentPrivateBrandInfo.MemberKinds[fieldName]; exists {
			if (existingKind == PrivateMemberGetter && kind == PrivateMemberSetter) ||
				(existingKind == PrivateMemberSetter && kind == PrivateMemberGetter) {
				c.currentPrivateBrandInfo.MemberKinds[fieldName] = PrivateMemberAccessor
			}
		} else {
			c.currentPrivateBrandInfo.MemberKinds[fieldName] = kind
		}
		debugPrintf("// DEBUG declarePrivateMember: Declared '%s' (kind=%d) for brand %d\n", fieldName, kind, c.currentPrivateBrand)
	}
}

// getPrivateMemberKind returns the kind of a private member declared in the current scope chain.
// Returns (kind, brandID, found). If found is false, the member wasn't declared.
func (c *Compiler) getPrivateMemberKind(fieldName string) (PrivateMemberKind, int, bool) {
	// First check current class
	if c.currentPrivateBrandInfo.MemberKinds != nil {
		if kind, exists := c.currentPrivateBrandInfo.MemberKinds[fieldName]; exists {
			return kind, c.currentPrivateBrand, true
		}
	}

	// Walk the stack from most recent to oldest
	for i := len(c.privateBrandStack) - 1; i >= 0; i-- {
		brandInfo := c.privateBrandStack[i]
		if brandInfo.MemberKinds != nil {
			if kind, exists := brandInfo.MemberKinds[fieldName]; exists {
				return kind, brandInfo.BrandID, true
			}
		}
	}

	return PrivateMemberField, 0, false
}

// getPrivateFieldKey returns the branded key for a private field.
// It looks up which class in the current scope chain declares this field.
// Format: "brandID:fieldName" (e.g., "1:field" for brand 1 and field "field")
func (c *Compiler) getPrivateFieldKey(fieldName string) string {
	// First check if current class declares this field
	if c.currentPrivateBrandInfo.DeclaredFields != nil && c.currentPrivateBrandInfo.DeclaredFields[fieldName] {
		return fmt.Sprintf("%d:%s", c.currentPrivateBrand, fieldName)
	}

	// Walk the stack from most recent to oldest to find the declaring class
	for i := len(c.privateBrandStack) - 1; i >= 0; i-- {
		brandInfo := c.privateBrandStack[i]
		if brandInfo.DeclaredFields != nil && brandInfo.DeclaredFields[fieldName] {
			return fmt.Sprintf("%d:%s", brandInfo.BrandID, fieldName)
		}
	}

	// Not found in any class - use current brand (fallback)
	if c.currentPrivateBrand == 0 {
		return fieldName
	}
	return fmt.Sprintf("%d:%s", c.currentPrivateBrand, fieldName)
}

// getTopLevelCompiler returns the outermost compiler (for accessing global counters)
func (c *Compiler) getTopLevelCompiler() *Compiler {
	top := c
	for top.enclosing != nil {
		top = top.enclosing
	}
	return top
}

// --- NEW: Bytecode Position Helper ---

// currentPosition returns the index of the next byte to be written to the chunk.
func (c *Compiler) currentPosition() int {
	return len(c.chunk.Code)
}

// emitClosure emits the OpClosure instruction and its operands.
// It handles resolving free variables from the *enclosing* scope (c)
// based on the freeSymbols list collected during the function body's compilation.
// NOTE: We always emit OpClosure even with 0 upvalues to ensure each call creates
// a fresh closure with its own Properties (for .prototype etc). Using OpLoadConstant
// would share the FunctionObject, causing .prototype to be shared across calls.
func (c *Compiler) emitClosure(destReg Register, funcConstIndex uint16, node *parser.FunctionLiteral, freeSymbols []*Symbol) Register {
	line := node.Token.Line // Use function literal token line

	// Determine the name used for potential self-recursion lookup within the function body.
	var funcNameForLookup string
	if node.Name != nil {
		funcNameForLookup = node.Name.Value
	}

	// PHASE 1: Collect upvalue descriptors for all free symbols.
	type upvalueInfo struct {
		captureType UpvalueCaptureType
		index       uint16 // Can be register (0-255), upvalue index (0-255), or spill index (0-65535)
	}
	upvalueDescriptors := make([]upvalueInfo, len(freeSymbols))

	for i, freeSym := range freeSymbols {
		debugPrintf("// [emitClosure %s] Processing upvalue %d: %s (Original Reg: R%d)\n", funcNameForLookup, i, freeSym.Name, freeSym.Register)

		// Check for self-capture
		if freeSym.Register == nilRegister && funcNameForLookup != "" && freeSym.Name == funcNameForLookup {
			debugPrintf("// [emitClosure SelfCapture] Symbol '%s' is self-reference, will capture from destReg=R%d\n", freeSym.Name, destReg)
			upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromRegister, index: uint16(destReg)}
			continue
		}

		// Resolve the symbol in the enclosing compiler's context
		enclosingSymbol, enclosingTable, found := c.currentSymbolTable.Resolve(freeSym.Name)
		if !found {
			panic(fmt.Sprintf("compiler internal error: free variable '%s' not found in enclosing scope during closure emission", freeSym.Name))
		}

		// Check if the variable is in the current compiler's scope chain (local capture)
		// vs in an enclosing compiler's scope chain (upvalue capture)
		isInCurrentScope := c.isInCurrentScopeChain(enclosingTable)
		debugPrintf("// [emitClosure] Checking '%s': enclosingTable=%p, currentTable=%p, c.compilingFuncName=%s, c.enclosing=%v, isInCurrentScope=%v, IsSpilled=%v\n",
			freeSym.Name, enclosingTable, c.currentSymbolTable, c.compilingFuncName, c.enclosing != nil, isInCurrentScope, enclosingSymbol.IsSpilled)

		if isInCurrentScope {
			// Variable is local in the current function - mark that our locals are captured
			c.hasLocalCaptures = true
			if enclosingSymbol.IsSpilled {
				// Spilled variable: capture directly from spill slot
				// The VM will create a closed upvalue with the spilled value
				debugPrintf("// [emitClosure] Free '%s' is SPILLED (slot %d), will capture from spill slot\n", freeSym.Name, enclosingSymbol.SpillIndex)
				if enclosingSymbol.SpillIndex <= 255 {
					upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromSpill, index: enclosingSymbol.SpillIndex}
				} else {
					upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromSpill16, index: enclosingSymbol.SpillIndex}
				}
			} else {
				debugPrintf("// [emitClosure] Free '%s' is Local in same function, will capture from R%d\n", freeSym.Name, enclosingSymbol.Register)
				c.regAlloc.PinCapture(enclosingSymbol.Register)
				upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromRegister, index: uint16(enclosingSymbol.Register)}
			}
		} else {
			// Variable is from an outer function's scope
			enclosingFreeIndex := c.addFreeSymbol(node, &enclosingSymbol)
			debugPrintf("// [emitClosure] Free '%s' is from Outer function, upvalue index=%d\n", freeSym.Name, enclosingFreeIndex)
			if enclosingFreeIndex > 255 {
				upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromUpvalue16, index: enclosingFreeIndex}
			} else {
				upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromUpvalue, index: enclosingFreeIndex}
			}
		}
	}

	// PHASE 2: Now emit OpClosure (or OpClosure16 for >255 upvalues) with all upvalue descriptors
	upvalueCount := len(freeSymbols)
	if upvalueCount > 255 {
		// Use OpClosure16 for large closures (16-bit upvalue count)
		c.emitOpCode(vm.OpClosure16, line)
		c.emitByte(byte(destReg))
		c.emitUint16(funcConstIndex)
		c.emitByte(byte(upvalueCount >> 8))   // High byte of upvalue count
		c.emitByte(byte(upvalueCount & 0xFF)) // Low byte of upvalue count
	} else {
		// Use standard OpClosure (8-bit upvalue count)
		c.emitOpCode(vm.OpClosure, line)
		c.emitByte(byte(destReg))
		c.emitUint16(funcConstIndex)
		c.emitByte(byte(upvalueCount))
	}

	// Emit all upvalue descriptors
	for i, desc := range upvalueDescriptors {
		debugPrintf("// [emitClosure] Emitting upvalue %d: captureType=%d, index=%d\n", i, desc.captureType, desc.index)
		c.emitByte(byte(desc.captureType))
		if desc.captureType == CaptureFromSpill16 || desc.captureType == CaptureFromUpvalue16 {
			// 16-bit index: emit high byte then low byte
			c.emitByte(byte(desc.index >> 8))
			c.emitByte(byte(desc.index & 0xFF))
		} else {
			// 8-bit index for registers, upvalues, and small spill indices
			c.emitByte(byte(desc.index))
		}
	}

	debugPrintf("// [emitClosure %s] Closure emitted to R%d. Set lastExprReg/Valid.\n", funcNameForLookup, destReg)
	return destReg
}

// emitClosureGeneric is a generic version of emitClosure that works with any node type
// that has Token.Line and Name fields (like ShorthandMethod)
// OPTIMIZATION: If there are no upvalues, just load the function constant directly.
// This optimization is unsafe for arrow functions: they always need their own
// Closure wrapper so CapturedThis (and new.target/arguments inheritance) is
// populated, even when they capture zero named free variables (e.g. an arrow
// whose only free reference is `this`). Callers must pass isArrowFunction=true
// for arrow functions so this path always goes through OpClosure instead.
func (c *Compiler) emitClosureGeneric(destReg Register, funcConstIndex uint16, line int, nameNode *parser.Identifier, freeSymbols []*Symbol, isArrowFunction bool) Register {
	// OPTIMIZATION: If no upvalues, just load the function constant
	if len(freeSymbols) == 0 && !isArrowFunction {
		debugPrintf("// [emitClosureGeneric OPTIMIZED] No upvalues, using OpLoadConstant instead of OpClosure\n")
		c.emitLoadConstant(destReg, funcConstIndex, line)
		return destReg
	}

	// Determine the name used for potential self-recursion lookup
	var funcNameForLookup string
	if nameNode != nil {
		funcNameForLookup = nameNode.Value
	}

	// PHASE 1: Collect upvalue descriptors for all free symbols.
	type upvalueInfo struct {
		captureType UpvalueCaptureType
		index       uint16 // Can be register (0-255), upvalue index (0-255), or spill index (0-65535)
	}
	upvalueDescriptors := make([]upvalueInfo, len(freeSymbols))

	for i, freeSym := range freeSymbols {
		debugPrintf("// [emitClosureGeneric %s] Processing upvalue %d: %s (Original Reg: R%d)\n", funcNameForLookup, i, freeSym.Name, freeSym.Register)

		// Check for self-capture
		if freeSym.Register == nilRegister && funcNameForLookup != "" && freeSym.Name == funcNameForLookup {
			debugPrintf("// [emitClosureGeneric SelfCapture] Symbol '%s' is self-reference, will capture from destReg=R%d\n", freeSym.Name, destReg)
			upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromRegister, index: uint16(destReg)}
			continue
		}

		// Resolve the symbol in the enclosing compiler's context
		enclosingSymbol, enclosingTable, found := c.currentSymbolTable.Resolve(freeSym.Name)
		if !found {
			panic(fmt.Sprintf("compiler internal error: free variable '%s' not found in enclosing scope during closure emission", freeSym.Name))
		}

		// Check if the variable is in the current compiler's scope chain (local capture)
		// vs in an enclosing compiler's scope chain (upvalue capture)
		isInCurrentScope := c.isInCurrentScopeChain(enclosingTable)

		if isInCurrentScope {
			// Variable is local in the current function - mark that our locals are captured
			c.hasLocalCaptures = true
			if enclosingSymbol.IsSpilled {
				// Spilled variable: capture directly from spill slot
				debugPrintf("// [emitClosureGeneric] Free '%s' is SPILLED (slot %d), will capture from spill slot\n", freeSym.Name, enclosingSymbol.SpillIndex)
				if enclosingSymbol.SpillIndex <= 255 {
					upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromSpill, index: enclosingSymbol.SpillIndex}
				} else {
					upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromSpill16, index: enclosingSymbol.SpillIndex}
				}
			} else {
				debugPrintf("// [emitClosureGeneric] Free '%s' is Local in same function, will capture from R%d\n", freeSym.Name, enclosingSymbol.Register)
				// PinCapture, not Pin: block-exit reclamation (freeScopeRegisters)
				// drops plain pins and frees the register, so the next statement
				// reused a captured block binding's slot and the closure read
				// whatever landed there (paserati#531). emitClosure above already
				// did this; arrows and methods come through here.
				c.regAlloc.PinCapture(enclosingSymbol.Register)
				upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromRegister, index: uint16(enclosingSymbol.Register)}
			}
		} else {
			// Variable is from an outer function's scope
			dummyNode := &parser.Identifier{Token: &lexer.Token{}, Value: freeSym.Name}
			enclosingFreeIndex := c.addFreeSymbol(dummyNode, &enclosingSymbol)
			debugPrintf("// [emitClosureGeneric] Free '%s' is from Outer function, upvalue index=%d\n", freeSym.Name, enclosingFreeIndex)
			if enclosingFreeIndex > 255 {
				upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromUpvalue16, index: enclosingFreeIndex}
			} else {
				upvalueDescriptors[i] = upvalueInfo{captureType: CaptureFromUpvalue, index: enclosingFreeIndex}
			}
		}
	}

	// PHASE 2: Now emit OpClosure (or OpClosure16 for >255 upvalues) with all upvalue descriptors
	upvalueCount := len(freeSymbols)
	if upvalueCount > 255 {
		// Use OpClosure16 for large closures (16-bit upvalue count)
		c.emitOpCode(vm.OpClosure16, line)
		c.emitByte(byte(destReg))
		c.emitUint16(funcConstIndex)
		c.emitByte(byte(upvalueCount >> 8))   // High byte of upvalue count
		c.emitByte(byte(upvalueCount & 0xFF)) // Low byte of upvalue count
	} else {
		// Use standard OpClosure (8-bit upvalue count)
		c.emitOpCode(vm.OpClosure, line)
		c.emitByte(byte(destReg))
		c.emitUint16(funcConstIndex)
		c.emitByte(byte(upvalueCount))
	}

	// Emit all upvalue descriptors
	for i, desc := range upvalueDescriptors {
		debugPrintf("// [emitClosureGeneric] Emitting upvalue %d: captureType=%d, index=%d\n", i, desc.captureType, desc.index)
		c.emitByte(byte(desc.captureType))
		if desc.captureType == CaptureFromSpill16 || desc.captureType == CaptureFromUpvalue16 {
			// 16-bit index: emit high byte then low byte
			c.emitByte(byte(desc.index >> 8))
			c.emitByte(byte(desc.index & 0xFF))
		} else {
			// 8-bit index for registers, upvalues, and small spill indices
			c.emitByte(byte(desc.index))
		}
	}

	debugPrintf("// [emitClosureGeneric %s] Closure emitted to R%d. Set lastExprReg/Valid.\n", funcNameForLookup, destReg)
	return destReg
}

// --- NEW: Global Variable Index Management ---

// GetOrAssignGlobalIndex returns the index for a global variable name.
// If the variable doesn't have an index yet, assigns a new one.
// Uses the unified heap allocator if available, otherwise falls back to legacy system.
func (c *Compiler) GetOrAssignGlobalIndex(name string) uint16 {
	// Only top-level compiler should manage global indices
	topCompiler := c
	for topCompiler.enclosing != nil {
		topCompiler = topCompiler.enclosing
	}

	// Use heap allocator if available (new unified system)
	if topCompiler.heapAlloc != nil {
		idx := topCompiler.heapAlloc.GetOrAssignIndex(name)
		if idx > 65535 {
			panic(fmt.Sprintf("Too many global variables (max 65536): %s", name))
		}
		return uint16(idx)
	}

	// Fall back to legacy system
	if idx, exists := topCompiler.globalIndices[name]; exists {
		// debugPrintf("// [Compiler] GetOrAssignGlobalIndex: '%s' already has index %d\n", name, idx)
		return uint16(idx)
	}

	// Assign new index
	idx := topCompiler.globalCount
	topCompiler.globalIndices[name] = idx
	topCompiler.globalCount++
	// debugPrintf("// [Compiler] GetOrAssignGlobalIndex: Assigned new index %d to '%s' (total globals: %d)\n", idx, name, topCompiler.globalCount)

	if idx > 65535 {
		panic(fmt.Sprintf("Too many global variables (max 65536): %s", name))
	}

	return uint16(idx)
}

// GlobalExists checks if a global variable with the given name has already been registered.
// This is used to distinguish between existing globals and truly undeclared variables.
func (c *Compiler) GlobalExists(name string) bool {
	// Only top-level compiler manages global indices
	topCompiler := c
	for topCompiler.enclosing != nil {
		topCompiler = topCompiler.enclosing
	}

	// Use heap allocator if available (new unified system)
	if topCompiler.heapAlloc != nil {
		_, exists := topCompiler.heapAlloc.GetIndex(name)
		return exists
	}

	// Fall back to legacy system
	_, exists := topCompiler.globalIndices[name]
	return exists
}

// MarkVarGlobal registers a global index as a var declaration (non-configurable per ECMAScript)
// This should be called for top-level var declarations, not for let/const or eval-created bindings.
func (c *Compiler) MarkVarGlobal(idx uint16) {
	// Only top-level compiler should manage the chunk's var global list
	topCompiler := c
	for topCompiler.enclosing != nil {
		topCompiler = topCompiler.enclosing
	}
	topCompiler.chunk.AddVarGlobalIndex(idx)
}

// GetGlobalNames returns a slice of all global variable names that have been assigned indices
func (c *Compiler) GetGlobalNames() []string {
	// Only top-level compiler should manage global indices
	topCompiler := c
	for topCompiler.enclosing != nil {
		topCompiler = topCompiler.enclosing
	}

	names := make([]string, 0, len(topCompiler.globalIndices))
	for name := range topCompiler.globalIndices {
		names = append(names, name)
	}
	return names
}

// GetGlobalIndex returns the index for a global variable name, or -1 if not found
func (c *Compiler) GetGlobalIndex(name string) int {
	// Only top-level compiler should manage global indices
	topCompiler := c
	for topCompiler.enclosing != nil {
		topCompiler = topCompiler.enclosing
	}

	// Use heap allocator if available (new unified system)
	if topCompiler.heapAlloc != nil {
		if idx, exists := topCompiler.heapAlloc.GetIndex(name); exists {
			return idx
		}
		return -1
	}

	// Fall back to legacy system
	if idx, exists := topCompiler.globalIndices[name]; exists {
		return idx
	}
	return -1
}

// resolveExportGlobalIndex returns the heap index that a plain top-level name
// currently resolves to for export purposes, preferring the symbol table's
// own record over a fresh heap-allocator lookup by that same plain name.
//
// This matters because a module-scope class's heap slot may be keyed by
// something other than its plain name (see moduleGlobalKey, #103/#106):
// GetGlobalIndex(plainName) would then miss it and silently allocate an
// unrelated, never-written slot. The symbol table always binds the plain
// name to the real index regardless of how the underlying heap key was
// derived, so consulting it first is correct for every top-level binding
// kind, not just classes, and changes nothing for the plain-keyed ones.
func (c *Compiler) resolveExportGlobalIndex(name string) int {
	if globalIdx := c.lookupExportGlobalIndex(name); globalIdx >= 0 {
		return globalIdx
	}
	return int(c.GetOrAssignGlobalIndex(name))
}

// lookupExportGlobalIndex is the non-allocating counterpart to
// resolveExportGlobalIndex: it returns -1 (never allocates a fresh index) when
// name isn't already bound anywhere. GetExportGlobalIndices relies on that -1
// to skip names it can't resolve, falling back to findExportValueInHeap's
// by-value heap scan; resolveExportGlobalIndex's "assign one if missing"
// behavior would silently paper over that miss with an unrelated, never
// -written slot instead of letting the fallback run.
func (c *Compiler) lookupExportGlobalIndex(name string) int {
	if sym, _, found := c.currentSymbolTable.Resolve(name); found && sym.IsGlobal {
		return int(sym.GlobalIndex)
	}
	return c.GetGlobalIndex(name)
}

// SetGlobalIndex forces a global variable name to use a specific index
// This is used to coordinate global indices between different compiler instances
func (c *Compiler) SetGlobalIndex(name string, index int) {
	// Only top-level compiler should manage global indices
	topCompiler := c
	for topCompiler.enclosing != nil {
		topCompiler = topCompiler.enclosing
	}

	topCompiler.globalIndices[name] = index
	// Update global count if this index is beyond current count
	if index >= topCompiler.globalCount {
		topCompiler.globalCount = index + 1
	}
	// debugPrintf("// [Compiler] SetGlobalIndex: Forced '%s' to index %d\n", name, index)
}

// GetExportGlobalIndices returns a mapping from export names to their global indices
// This allows the VM to efficiently collect export values from the global table
func (c *Compiler) GetExportGlobalIndices() map[string]int {
	if !c.IsModuleMode() {
		return make(map[string]int)
	}

	exportIndices := make(map[string]int)

	// Get all exported names from module bindings
	for exportName, exportRef := range c.moduleBindings.ExportedNames {
		if exportRef.IsReExport {
			// For re-exports, we need to look up the import that corresponds to this re-export
			// Re-exports are handled by import declarations, so find the corresponding import
			if importRef, exists := c.moduleBindings.ImportedNames[exportRef.LocalName]; exists {
				if globalIdx := importRef.GlobalIndex; globalIdx >= 0 {
					exportIndices[exportName] = globalIdx
					// fmt.Printf("// [Compiler] GetExportGlobalIndices: Re-export '%s' maps to imported global[%d]\n", exportName, globalIdx)
				}
			} else {
				// Re-export might be an unnamed re-export (export * from), try to find by local name
				if globalIdx := c.GetGlobalIndex(exportRef.LocalName); globalIdx >= 0 {
					exportIndices[exportName] = globalIdx
					// fmt.Printf("// [Compiler] GetExportGlobalIndices: Re-export '%s' maps to local global[%d]\n", exportName, globalIdx)
				}
			}
		} else if exportRef.GlobalIndex >= 0 {
			// Local export: prefer the index recorded on the ExportReference
			// itself (set at DefineExport time, when the caller had the exact
			// index in hand - e.g. a namespaced module-scope key, see
			// moduleGlobalKey #103/#106, or "export * from" re-exporting
			// another module's value under this module's own global). A
			// fresh lookupExportGlobalIndex(exportRef.LocalName) re-derivation
			// would miss both of those: neither is bound in the symbol table
			// under its plain local name, and the heap slot itself may not be
			// plain-keyed either.
			exportIndices[exportName] = exportRef.GlobalIndex
		} else {
			// No index recorded on the reference (declaration compiled before
			// this export was processed, or a legacy caller) - fall back to
			// re-deriving it, preferring the symbol table's own record over a
			// fresh by-name heap lookup for the same reason as above.
			if globalIdx := c.lookupExportGlobalIndex(exportRef.LocalName); globalIdx >= 0 {
				exportIndices[exportName] = globalIdx
				// fmt.Printf("// [Compiler] GetExportGlobalIndices: Local export '%s' maps to global[%d]\n", exportName, globalIdx)
			}
		}
	}

	// Handle default export if it exists
	if c.moduleBindings.DefaultExport != nil {
		if globalIdx := c.moduleBindings.DefaultExport.GlobalIndex; globalIdx >= 0 {
			exportIndices["default"] = globalIdx
		} else {
			defaultLocalName := c.moduleBindings.DefaultExport.LocalName
			if globalIdx := c.GetGlobalIndex(defaultLocalName); globalIdx >= 0 {
				exportIndices["default"] = globalIdx
			}
		}
	}

	return exportIndices
}

// GetReExports returns re-exports: named (`export { x } from "./mod"`) and
// the names a bare `export * from` flattened in.
func (c *Compiler) GetReExports() map[string]vm.ModuleReExport {
	out := make(map[string]vm.ModuleReExport)
	if !c.IsModuleMode() || c.moduleBindings == nil {
		return out
	}
	for exportName, exportRef := range c.moduleBindings.ExportedNames {
		if exportRef != nil && exportRef.IsReExport {
			out[exportName] = vm.ModuleReExport{
				SourceModule: exportRef.SourceModule,
				SourceName:   exportRef.LocalName,
			}
		}
	}
	// Names a bare `export * from` flattened in (see StarReExports).
	for exportName, sourceModule := range c.moduleBindings.StarReExports {
		if _, named := out[exportName]; !named {
			out[exportName] = vm.ModuleReExport{SourceModule: sourceModule, SourceName: exportName}
		}
	}
	return out
}

// hasMethodInType checks if an object type has a method with the given name
// This includes checking the object's own properties and any prototype chain
func (c *Compiler) hasMethodInType(objType *types.ObjectType, methodName string) bool {
	// Check own properties
	if _, exists := objType.Props()[methodName]; exists {
		return true
	}

	// Check in base types (prototypes)
	for _, baseType := range objType.Bases() {
		if baseObjType, ok := baseType.(*types.ObjectType); ok {
			if c.hasMethodInType(baseObjType, methodName) {
				return true
			}
		}
	}

	return false
}

// --- Module Compilation Methods ---

// compileImportDeclaration handles compilation of import statements
// Following the same pattern as type checker's checkImportDeclaration
func (c *Compiler) compileImportDeclaration(node *parser.ImportDeclaration, hint Register) (Register, errors.PaseratiError) {
	// Import declarations are only valid at module top-level
	// If processedModules is nil, we're in a nested function scope
	if c.processedModules == nil {
		return BadRegister, NewCompileError(node, "import declarations can only appear at the top level of a module")
	}

	// Type-only imports are handled during type checking only - no runtime code needed
	if node.IsTypeOnly {
		debugPrintf("// [Compiler] Skipping type-only import from: %s\n", node.Source.Value)
		return BadRegister, nil
	}

	if node.Source == nil {
		return BadRegister, NewCompileError(node, "import statement missing source module")
	}

	sourceModulePath := c.requestedModulePath(node.Source, node.Attributes)
	debugPrintf("// [Compiler] Processing import from: %s\n", sourceModulePath)

	// Check if this is a JSON module import
	isJSONModule := node.Attributes != nil && node.Attributes["type"] == "json"
	if isJSONModule {
		debugPrintf("// [Compiler] Detected JSON module import: %s\n", sourceModulePath)
		return c.compileJSONImport(node, sourceModulePath)
	}

	// Generate OpEvalModule to ensure the module is loaded and executed
	// Only emit if this module hasn't been processed yet. A deferred import
	// (import defer * as ns) leaves evaluation to the first use of ns.
	if node.IsDeferred {
		// The asynchronous parts of the deferred module's graph (modules
		// with top-level await) are still evaluated now, since evaluating
		// them later could not be synchronous.
		for _, spec := range c.asyncModulesOfDeferredImport(moduleRef{node.Source.Value, node.Attributes}) {
			c.emitEvalModule(spec, node.Token)
		}
		for _, spec := range node.Specifiers {
			if ns, ok := spec.(*parser.ImportNamespaceSpecifier); ok && ns.Local != nil {
				c.processImportBinding(ns.Local.Value, sourceModulePath, deferredNamespaceImport, ImportNamespaceRef)
			}
		}
		return BadRegister, nil
	}
	if !c.processedModules[sourceModulePath] {
		debugPrintf("// [Compiler] Generating OpEvalModule for import from: %s\n", sourceModulePath)
		c.emitEvalModule(sourceModulePath, node.Token)
		c.processedModules[sourceModulePath] = true
	} else {
		debugPrintf("// [Compiler] Module %s already processed, skipping OpEvalModule\n", sourceModulePath)
	}

	// Handle bare imports (side-effect only)
	if len(node.Specifiers) == 0 {
		debugPrintf("// [Compiler] Bare import (side effects only): %s\n", sourceModulePath)
		// For bare imports, we just need to ensure the module was loaded
		// No bindings are created in the local environment
		return BadRegister, nil
	}

	// Process import specifiers and create bindings
	for _, spec := range node.Specifiers {
		switch importSpec := spec.(type) {
		case *parser.ImportDefaultSpecifier:
			// Default import: import defaultName from "module"
			if importSpec.Local == nil {
				return BadRegister, NewCompileError(node, "import default specifier missing local name")
			}

			localName := importSpec.Local.Value
			c.processImportBinding(localName, sourceModulePath, "default", ImportDefaultRef)

		case *parser.ImportNamedSpecifier:
			// Named import: import { name } or import { name as alias }
			if importSpec.Local == nil || importSpec.Imported == nil {
				return BadRegister, NewCompileError(node, "import named specifier missing names")
			}

			localName := importSpec.Local.Value
			importedName := importSpec.Imported.Value
			c.processImportBinding(localName, sourceModulePath, importedName, ImportNamedRef)

		case *parser.ImportNamespaceSpecifier:
			// Namespace import: import * as name from "module"
			if importSpec.Local == nil {
				return BadRegister, NewCompileError(node, "import namespace specifier missing local name")
			}

			localName := importSpec.Local.Value
			c.processImportBinding(localName, sourceModulePath, "*", ImportNamespaceRef)

		default:
			return BadRegister, NewCompileError(node, fmt.Sprintf("unknown import specifier type: %T", spec))
		}
	}

	return BadRegister, nil
}

// compileJSONImport handles compilation of JSON module imports
// JSON modules have a synthetic default export containing the parsed JSON data
func (c *Compiler) compileJSONImport(node *parser.ImportDeclaration, sourceModulePath string) (Register, errors.PaseratiError) {
	// JSON modules can only have default imports
	// Emit OpLoadJSONModule to load and parse the JSON file
	c.emitLoadJSONModule(sourceModulePath, node.Token)

	// Mark as processed so we don't try to eval it as a regular module
	c.processedModules[sourceModulePath] = true

	// Check if we're in module mode
	if !c.IsModuleMode() || c.moduleBindings == nil {
		return BadRegister, NewCompileError(node, "JSON module imports require module mode")
	}

	// Process import specifiers - JSON modules only support default import
	for _, spec := range node.Specifiers {
		switch importSpec := spec.(type) {
		case *parser.ImportDefaultSpecifier:
			// Default import: import data from "./file.json" with { type: "json" }
			if importSpec.Local == nil {
				return BadRegister, NewCompileError(node, "import default specifier missing local name")
			}

			localName := importSpec.Local.Value
			// For JSON modules, use module exports (OpGetModuleExport) not globals
			// We manually define the import binding with GlobalIndex = -1
			c.moduleBindings.DefineImport(localName, sourceModulePath, "default", ImportDefaultRef, -1)

		case *parser.ImportNamedSpecifier:
			// Named import: import { default as data } from "./file.json" with { type: "json" }
			// JSON modules only have a "default" export, so only allow named import of "default"
			if importSpec.Imported == nil {
				return BadRegister, NewCompileError(node, "import named specifier missing imported name")
			}
			if importSpec.Local == nil {
				return BadRegister, NewCompileError(node, "import named specifier missing local name")
			}

			// Only allow importing "default"
			if importSpec.Imported.Value != "default" {
				return BadRegister, resolutionError(NewCompileError(node, fmt.Sprintf("JSON modules only have a 'default' export, cannot import '%s'", importSpec.Imported.Value)))
			}

			localName := importSpec.Local.Value
			// Import the default export with the specified local name
			c.moduleBindings.DefineImport(localName, sourceModulePath, "default", ImportDefaultRef, -1)

		case *parser.ImportNamespaceSpecifier:
			// Namespace import: import * as ns from "./file.json" with { type: "json" }
			if importSpec.Local == nil {
				return BadRegister, NewCompileError(node, "import namespace specifier missing local name")
			}

			localName := importSpec.Local.Value
			// For JSON modules with namespace import, use module exports
			c.moduleBindings.DefineImport(localName, sourceModulePath, "*", ImportNamespaceRef, -1)

		default:
			return BadRegister, NewCompileError(node, fmt.Sprintf("unknown import specifier type: %T", spec))
		}
	}

	return BadRegister, nil
}

// processImportBinding handles the binding of an imported name
// Parallels type checker's processImportBinding
func (c *Compiler) processImportBinding(localName, sourceModule, sourceName string, importType ImportReferenceType) {
	// If we're in module mode, use the module bindings for proper tracking
	if c.IsModuleMode() {
		// Imported names must not share unified-heap slots by export name
		// (every module's `parse` / `default` would collide). Read the
		// per-module snapshot via OpGetModuleExport instead.
		c.moduleBindings.DefineImport(localName, sourceModule, sourceName, importType, -1)

		// Try to resolve the actual value from the source module
		resolvedValue := c.moduleBindings.ResolveImportedValue(localName)
		if resolvedValue != vm.Undefined {
			debugPrintf("// [Compiler] Imported %s: %s = %d (resolved)\n", localName, sourceName, int(resolvedValue.Type()))
		} else {
			debugPrintf("// [Compiler] Imported %s: %s = undefined (unresolved)\n", localName, sourceName)
		}

		// Don't define imported names in the symbol table
		// They will be resolved via emitImportResolve when referenced
		// This ensures OpGetModuleExport is used instead of OpGetGlobal
	} else {
		// Fallback: just define the name in the symbol table
		c.currentSymbolTable.Define(localName, nilRegister)
		debugPrintf("// [Compiler] Imported %s: %s = undefined (no module mode)\n", localName, sourceName)
	}
}

// compileExportNamedDeclaration handles compilation of named export statements
// Parallels type checker's checkExportNamedDeclaration
func (c *Compiler) compileExportNamedDeclaration(node *parser.ExportNamedDeclaration, hint Register) (Register, errors.PaseratiError) {
	// Type-only exports are handled during type checking only - no runtime code needed
	if node.IsTypeOnly || (node.Declaration != nil && isAmbientDeclaration(node.Declaration)) {
		// `export type`, and `export declare ...`, which exports a type and no value.
		debugPrintf("// [Compiler] Skipping type-only export\n")
		return BadRegister, nil
	}

	if node.Declaration != nil {
		// Direct export: export const x = 1; export function foo() {}
		debugPrintf("// [Compiler] Processing direct export declaration\n")

		// Compile the declaration first
		_, err := c.compileNode(node.Declaration, hint)
		if err != nil {
			return BadRegister, err
		}

		// Extract and register exported names
		c.processExportDeclaration(node.Declaration)

	} else if len(node.Specifiers) > 0 {
		// Named exports: export { x, y } or export { x } from "module"
		debugPrintf("// [Compiler] Processing named export specifiers\n")

		if node.Source != nil {
			// Re-export: export { x } from "module"
			sourceModule := c.requestedModulePath(node.Source, node.Attributes)
			debugPrintf("// [Compiler] Re-export from: %s\n", sourceModule)
			c.emitEvalModule(sourceModule, node.Token)

			for _, spec := range node.Specifiers {
				if exportSpec, ok := spec.(*parser.ExportNamedSpecifier); ok {
					if exportSpec.IsTypeOnly {
						continue // `export { type T }` has no runtime binding
					}
					localName := getExportSpecName(exportSpec.Local)
					exportName := getExportSpecName(exportSpec.Exported)

					if c.IsModuleMode() {
						c.moduleBindings.DefineReExport(exportName, sourceModule, localName)
						debugPrintf("// [Compiler] Re-exported: %s as %s from %s\n", localName, exportName, sourceModule)
					}
				}
			}
		} else {
			// Local export: export { x, y }
			// Validate that the exported names exist and register them
			for _, spec := range node.Specifiers {
				if exportSpec, ok := spec.(*parser.ExportNamedSpecifier); ok {
					if exportSpec.IsTypeOnly {
						continue // `export { type T }` has no runtime binding
					}
					if exportSpec.Local == nil {
						return BadRegister, NewCompileError(node, "export specifier missing local name")
					}

					localName := getExportSpecName(exportSpec.Local)
					exportName := getExportSpecName(exportSpec.Exported)

					// Check if the local name exists in current symbol table
					if _, _, exists := c.currentSymbolTable.Resolve(localName); exists {
						// Register the export in module bindings
						if c.IsModuleMode() {
							// For now, we can't get the runtime value until execution
							// So we register it with undefined and resolve later
							// Get the global index for this export
							globalIdx := c.resolveExportGlobalIndex(localName)
							c.moduleBindings.DefineExport(localName, exportName, vm.Undefined, nil, globalIdx)
						}
						debugPrintf("// [Compiler] Exported: %s as %s\n", localName, exportName)
					} else if c.IsModuleMode() && c.moduleBindings.IsImported(localName) &&
						c.moduleBindings.ImportedNames[localName].ImportType != ImportNamespaceRef {
						// The local name isn't a local declaration - it's an
						// imported named/default binding (import { X } from
						// "./mod"; export { X };, or the default-import
						// equivalent). Imported names are deliberately never
						// defined in the symbol table (see processImportBinding
						// above), so treat this the same as a direct re-export
						// clause: resolve it through the import's own source
						// module/name rather than this module's own scope.
						// See paserati#163.
						//
						// A namespace import (import * as NS) falls through to
						// the "not found" error below instead: its "source
						// name" is the sentinel "*", which nothing downstream
						// (GetReExports/VM.GetModuleExport) can resolve as a
						// real export name, so accepting it here would silently
						// compile to an undefined re-export rather than erroring.
						importRef := c.moduleBindings.ImportedNames[localName]
						c.moduleBindings.DefineReExport(exportName, importRef.SourceModule, importRef.SourceName)
						debugPrintf("// [Compiler] Re-exported (via import): %s as %s from %s\n", importRef.SourceName, exportName, importRef.SourceModule)
					} else if c.IsModuleMode() && c.moduleBindings.IsImported(localName) &&
						c.moduleBindings.ImportedNames[localName].ImportType == ImportNamespaceRef {
						// export { ns } where ns is a namespace import (import * as
						// ns from "module"). Unlike named/default imports, "*" isn't
						// a real export name in the source module to re-export by
						// reference, but the namespace object itself is a genuine
						// runtime value - materialize it into a global slot exactly
						// like "export * as ns from 'module'" already does
						// (compileExportAllDeclaration), and register that slot as
						// a real (non-re-export) export. See paserati#424.
						importRef := c.moduleBindings.ImportedNames[localName]
						globalIdx := int(c.GetOrAssignGlobalIndex(c.moduleGlobalKey(exportName)))
						c.moduleBindings.DefineExport(localName, exportName, vm.Undefined, nil, globalIdx)

						c.declareModuleNamespace(globalIdx, importRef.SourceModule)
						nsReg := c.regAlloc.Alloc()
						c.emitEvalModule(importRef.SourceModule, node.Token)
						c.emitCreateNamespace(nsReg, importRef.SourceModule, node.Token.Line)
						c.emitSetGlobalInit(uint16(globalIdx), nsReg, node.Token.Line)
						c.regAlloc.Free(nsReg)

						debugPrintf("// [Compiler] Exported namespace import: %s as %s from %s\n", localName, exportName, importRef.SourceModule)
					} else {
						return BadRegister, NewCompileError(node, fmt.Sprintf("exported name '%s' not found in current scope", localName))
					}
				}
			}
		}
	}

	return BadRegister, nil
}

// compileExportDefaultDeclaration handles compilation of default export statements
// Parallels type checker's checkExportDefaultDeclaration
func (c *Compiler) compileExportDefaultDeclaration(node *parser.ExportDefaultDeclaration, hint Register) (Register, errors.PaseratiError) {
	if node.Declaration == nil {
		return BadRegister, NewCompileError(node, "export default statement missing declaration")
	}

	debugPrintf("// [Compiler] Processing default export\n")

	// Compile the default export expression. A named function declaration
	// was hoisted as a module binding, so the export takes that binding's
	// value; an anonymous function or class is named "default".
	var resultReg Register
	var err errors.PaseratiError
	hoistedDefault := -1 // constant of an anonymous function declaration
	switch d := node.Declaration.(type) {
	case *parser.FunctionLiteral:
		if d.Name != nil && node.IsDeclaration {
			resultReg, err = c.compileNode(d.Name, hint)
		} else if d.Name == nil {
			funcConstIndex, freeSymbols, compileErr := c.compileFunctionLiteral(d, "default")
			if compileErr != nil {
				return BadRegister, compileErr
			}
			resultReg = c.regAlloc.Alloc()
			if node.IsDeclaration && len(freeSymbols) == 0 && c.chunk.ModuleEnv != nil {
				hoistedDefault = int(funcConstIndex)
				c.emitLoadConstant(resultReg, funcConstIndex, node.Token.Line)
			} else {
				c.emitClosure(resultReg, funcConstIndex, d, freeSymbols)
			}
		} else {
			resultReg, err = c.compileNode(d, hint)
		}
	case *parser.ArrowFunctionLiteral:
		funcConstIndex, freeSymbols, compileErr := c.compileArrowFunctionWithName(d, "default")
		if compileErr != nil {
			return BadRegister, compileErr
		}
		resultReg = c.regAlloc.Alloc()
		c.emitClosureGeneric(resultReg, funcConstIndex, d.Token.Line, &parser.Identifier{Token: d.Token, Value: "default"}, freeSymbols, true)
	case *parser.ClassExpression:
		if d.Name == nil {
			// Same inferred-name convention as object literal properties: the
			// prefix names the class without creating an inner binding.
			d.Name = &parser.Identifier{Token: d.Token, Value: "__Inferred__default"}
		}
		resultReg, err = c.compileNode(d, hint)
	default:
		resultReg, err = c.compileNode(node.Declaration, hint)
	}
	if err != nil {
		return BadRegister, err
	}

	// Register the default export
	if c.IsModuleMode() {
		key := "default"
		if c.moduleBindings != nil && c.moduleBindings.ModulePath != "" {
			key = c.moduleBindings.ModulePath + "\x00default"
		}
		// A named function declaration's default export is that function's
		// own binding (ExportEntry local name = fn), so a later `fn = x`
		// inside the module is visible through the default export. Alias the
		// binding's slot instead of snapshotting its value into a new one.
		if fl, ok := node.Declaration.(*parser.FunctionLiteral); ok && fl.Name != nil && node.IsDeclaration {
			if idx := c.lookupExportGlobalIndex(fl.Name.Value); idx >= 0 {
				c.moduleBindings.DefineExport(fl.Name.Value, "default", vm.Undefined, nil, idx)
				return resultReg, nil
			}
		}
		globalIdx := c.GetOrAssignGlobalIndex(key)
		c.moduleBindings.DefineExport("default", "default", vm.Undefined, nil, int(globalIdx))
		if env := c.chunk.ModuleEnv; env != nil {
			if hoistedDefault >= 0 {
				env.Functions = append(env.Functions, vm.ModuleFunctionBinding{Slot: globalIdx, Constant: uint16(hoistedDefault)})
			} else {
				env.Uninitialized = append(env.Uninitialized, globalIdx)
			}
		}

		// IMPORTANT: Store the compiled value to the global slot
		// This ensures the default export value is accessible via the module namespace
		c.emitSetGlobalInit(globalIdx, resultReg, node.Token.Line)

		debugPrintf("// [Compiler] Default export registered at global[%d]\n", globalIdx)
	} else {
		debugPrintf("// [Compiler] Default export processed (no module mode)\n")
	}

	return resultReg, nil
}

// compileExportAllDeclaration handles compilation of export all statements
// Transforms "export * from './module'" into equivalent individual exports
func (c *Compiler) compileExportAllDeclaration(node *parser.ExportAllDeclaration, hint Register) (Register, errors.PaseratiError) {
	if node.Source == nil {
		return BadRegister, NewCompileError(node, "export * statement missing source module")
	}

	sourceModule := node.Source.Value
	debugPrintf("// [Compiler] Processing export * from: %s\n", sourceModule)

	if !c.IsModuleMode() {
		debugPrintf("// [Compiler] Not in module mode, skipping re-export\n")
		return BadRegister, nil
	}

	// Get the source module to find its exports
	if c.moduleLoader == nil {
		debugPrintf("// [Compiler] No module loader available for re-export\n")
		return BadRegister, nil
	}

	sourceModuleRecord, err := c.moduleLoader.LoadImport(moduleRef{sourceModule, node.Attributes}.from(c.importReferrer()))
	if err != nil {
		failure := NewCompileError(node, fmt.Sprintf("Failed to load source module '%s' for re-export: %v", sourceModule, err))
		failure.Cause = err
		return BadRegister, resolutionError(failure)
	}
	specifier := sourceModule
	sourceModule = resolvedModulePath(specifier, sourceModuleRecord, nil)

	// "export * as ns from 'module'" binds a single namespace export; unlike bare
	// "export *" it does NOT flatten the source module's names into this one.
	if node.Exported != nil {
		nsName := getExportSpecName(node.Exported)
		if nsName == "" {
			return BadRegister, NewCompileError(node, "invalid export name in 'export * as' declaration")
		}

		// Namespace the heap key the same way any other top-level module
		// binding is (see moduleGlobalKey, #103/#106): "ns" is a real new
		// binding this module installs, exactly like a class or function
		// declaration, and must not alias an unrelated module's same-named
		// bare global.
		globalIdx := int(c.GetOrAssignGlobalIndex(c.moduleGlobalKey(nsName)))
		c.moduleBindings.DefineExport(nsName, nsName, vm.Undefined, nil, globalIdx)

		c.declareModuleNamespace(globalIdx, sourceModule)
		nsReg := c.regAlloc.Alloc()
		c.emitEvalModule(sourceModule, node.Token)
		c.emitCreateNamespace(nsReg, sourceModule, node.Token.Line)
		c.emitSetGlobalInit(uint16(globalIdx), nsReg, node.Token.Line)
		c.regAlloc.Free(nsReg)

		debugPrintf("// [Compiler] Bound namespace export '%s' from '%s'\n", nsName, sourceModule)
		return BadRegister, nil
	}

	// Get export names from the source module. Try runtime/checker-populated data
	// first (checkExportAllDeclaration normally fills this in), then fall back to
	// harvesting names from the source module's AST -- needed under skip-typecheck,
	// where the checker never ran and never populated either map (see #99).
	//
	// visited starts empty (NOT pre-seeded with this module's own path): a mutual
	// cycle like d.ts "export * from e.ts" / e.ts "export * from d.ts" must still
	// discover d.ts's own local names when the traversal loops back through e.ts.
	// collectExportAllNames marks each module visited as it is entered, which is
	// enough on its own to stop a module (including this one) from being expanded
	// more than once.
	exportNames, collectErr := c.collectExportAllNames(sourceModuleRecord, specifier, make(map[string]bool), node)
	if collectErr != nil {
		// #433: real ESM link-time semantics fail the *whole* importing module
		// synchronously when a re-exported ("export * from") module (direct or
		// transitively, through a re-exported barrel) fails to load/parse -- it
		// is not enough to just omit that module's names from the merged
		// namespace, which is what silently happened before this check existed
		// (LoadModule itself returns a nil `error` with the failure recorded
		// only on the record, see moduleLoader.loadModuleSequential; a bare
		// "export *" never called emitEvalModule/emitGetModuleExport per name,
		// unlike a named import or "export * as ns from", so nothing ever
		// tripped the runtime load-error check in vm.go either -- the failure
		// had no code path left to surface through at all).
		return BadRegister, collectErr
	}

	debugPrintf("// [Compiler] Will re-export %d names from '%s'\n", len(exportNames), sourceModule)

	// For each export in the source module, create an equivalent re-export
	// This transforms "export * from './math'" into:
	// 1. Generate import resolution for each export
	// 2. Store each imported value as a global (like normal exports do)
	seen := make(map[string]bool, len(exportNames))
	for _, exportName := range exportNames {
		// Skip default exports for "export *" (TypeScript behavior)
		if exportName == "default" {
			debugPrintf("// [Compiler] Skipping default export '%s' in re-export all\n", exportName)
			continue
		}
		if seen[exportName] {
			// Diamond re-export (e.g. a barrel that export*s two modules which both
			// transitively export*  the same shared module) - only emit it once.
			continue
		}
		seen[exportName] = true

		if c.moduleBindings.IsExported(exportName) || c.moduleBindings.ExplicitExports[exportName] {
			// This module already exports this name itself (an own declaration
			// exported earlier in source order, or - notably - a mutual re-export
			// cycle where the "source" module's own name harvest looped back and
			// picked up this module's name). Per spec, a module's own binding
			// always wins over a star re-export of the same name; re-exporting it
			// here would overwrite the correct value with a stale/self-referential
			// one (see the "own local export vs. cyclic export *" case).
			debugPrintf("// [Compiler] Skipping '%s' in re-export all: already exported locally\n", exportName)
			continue
		}

		debugPrintf("// [Compiler] Re-exporting '%s' from '%s'\n", exportName, sourceModule)

		// Namespace the heap key the same way "export * as ns" does above:
		// this module's own re-exported binding for exportName is a real new
		// global this module installs (see moduleGlobalKey, #103/#106).
		key := c.moduleGlobalKey(exportName)
		globalIdx := int(c.GetOrAssignGlobalIndex(key))
		c.moduleBindings.DefineImport(exportName, sourceModule, exportName, ImportNamedRef, -1)
		c.moduleBindings.DefineExport(exportName, exportName, vm.Undefined, nil, globalIdx)
		if c.moduleBindings.StarReExports == nil {
			c.moduleBindings.StarReExports = make(map[string]string)
		}
		c.moduleBindings.StarReExports[exportName] = sourceModule

		c.emitEvalModule(sourceModule, node.Token)
	}

	debugPrintf("// [Compiler] Completed re-export transformation for %d exports\n", len(seen))
	return BadRegister, nil
}

// collectExportAllNames resolves the flattened set of names that "export * from
// specifier" should re-export. It prefers already-populated data (runtime export
// values, or export names the type checker's checkExportAllDeclaration recorded)
// and falls back to harvesting names from the module's AST when neither is
// available -- the case under skip-typecheck, where the checker never runs.
//
// It recurses into nested bare "export *" re-exports (a barrel re-exporting
// another barrel is the common npm shape) and treats a nested "export * as ns"
// as contributing exactly one name, "ns", per spec. visited guards against
// re-export cycles by resolved module path.
func (c *Compiler) collectExportAllNames(rec vm.ModuleRecord, specifier string, visited map[string]bool, node parser.Node) ([]string, errors.PaseratiError) {
	resolvedPath := rec.GetResolvedPath()
	if resolvedPath == "" {
		resolvedPath = specifier
	}
	if visited[resolvedPath] {
		return nil, nil
	}
	visited[resolvedPath] = true

	// #433: a module that failed to load/parse must fail the *importing*
	// module's compile, not just silently contribute zero names. LoadModule
	// reports this only on the record (its own `error` return stays nil, see
	// moduleLoader.loadModuleSequential) precisely so a failed dependency
	// doesn't abort the whole program by itself -- a module is allowed to
	// `import()` a broken one dynamically and handle the rejection. But a
	// static "export * from" is unconditional and synchronous, like a static
	// `import`/`export * as ns from`, and must propagate here exactly as
	// those do.
	if loadErr := rec.GetError(); loadErr != nil {
		failure := NewCompileError(node, fmt.Sprintf("Failed to load module '%s' for re-export: %v", specifier, loadErr))
		failure.Cause = loadErr
		return nil, resolutionError(failure)
	}

	if exportValues := rec.GetExportValues(); len(exportValues) > 0 {
		names := make([]string, 0, len(exportValues))
		for name := range exportValues {
			names = append(names, name)
		}
		return names, nil
	}
	if exportNames := rec.GetExportNames(); len(exportNames) > 0 {
		return exportNames, nil
	}

	// Nothing populated yet - harvest from the source module's AST.
	if c.moduleLoader == nil {
		return nil, nil
	}
	// rec is this very module's record; only the concrete type exposes the AST.
	concreteRec, _ := rec.(*modules.ModuleRecord)
	if concreteRec != nil && concreteRec.AST == nil {
		// The module's syntax was released after it compiled; its link
		// summary has what the harvest below would find.
		kept, ok := concreteRec.LinkSummary.(*linkModule)
		if !ok {
			return nil, nil
		}
		names := append([]string(nil), kept.exportNames...)
		for _, star := range kept.stars {
			nestedRec, err := c.moduleLoader.LoadImport(star.from(resolvedPath))
			if err != nil {
				continue
			}
			nestedNames, nestedErr := c.collectExportAllNames(nestedRec, star.spec, visited, node)
			if nestedErr != nil {
				return nil, nestedErr
			}
			names = append(names, nestedNames...)
		}
		return names, nil
	}
	if concreteRec == nil || concreteRec.AST == nil {
		return nil, nil
	}

	names := c.extractExportNamesFromAST(concreteRec.AST)
	for _, stmt := range concreteRec.AST.Statements {
		all, ok := stmt.(*parser.ExportAllDeclaration)
		if !ok || all.Source == nil {
			continue
		}
		if all.Exported != nil {
			// "export * as ns from '...'" contributes exactly one name: ns.
			if nsName := getExportSpecName(all.Exported); nsName != "" {
				names = append(names, nsName)
			}
			continue
		}
		// Nested bare "export * from '...'" - recurse into the nested source.
		nestedRec, err := c.moduleLoader.LoadImport(moduleRef{all.Source.Value, all.Attributes}.from(resolvedPath))
		if err != nil {
			continue
		}
		nestedNames, nestedErr := c.collectExportAllNames(nestedRec, all.Source.Value, visited, node)
		if nestedErr != nil {
			return nil, nestedErr
		}
		names = append(names, nestedNames...)
	}
	return names, nil
}

// extractExportNamesFromAST extracts export names from a module's AST
// This is used when runtime export values are not yet available
func (c *Compiler) extractExportNamesFromAST(program *parser.Program) []string {
	var exportNames []string

	if program == nil || program.Statements == nil {
		return exportNames
	}

	for _, stmt := range program.Statements {
		switch node := stmt.(type) {
		case *parser.ExportNamedDeclaration:
			if node.Declaration != nil && isAmbientDeclaration(node.Declaration) {
				continue // export declare ...: no runtime binding
			}
			if node.Declaration != nil {
				// Direct export: export const x = 1; export function foo() {}
				switch decl := node.Declaration.(type) {
				case *parser.LetStatement:
					if decl.Name != nil {
						exportNames = append(exportNames, decl.Name.Value)
					}
				case *parser.VarStatement:
					if decl.Name != nil {
						exportNames = append(exportNames, decl.Name.Value)
					}
				case *parser.ConstStatement:
					if decl.Name != nil {
						exportNames = append(exportNames, decl.Name.Value)
					}
				case *parser.ExpressionStatement:
					if expr, ok := decl.Expression.(*parser.FunctionLiteral); ok && expr.Name != nil {
						exportNames = append(exportNames, expr.Name.Value)
					}
				case *parser.ClassDeclaration:
					if decl.Name != nil {
						exportNames = append(exportNames, decl.Name.Value)
					}
				}
			} else if len(node.Specifiers) > 0 {
				// Named exports: export { x, y }
				for _, spec := range node.Specifiers {
					if exportSpec, ok := spec.(*parser.ExportNamedSpecifier); ok {
						if exportSpec.IsTypeOnly {
							continue // `export { type T }` has no runtime binding
						}
						if exportSpec.Local != nil {
							// Use the export name (or local name if no alias)
							exportName := getExportSpecName(exportSpec.Local)
							if exportSpec.Exported != nil {
								exportName = getExportSpecName(exportSpec.Exported)
							}
							exportNames = append(exportNames, exportName)
						}
					}
				}
			}
		case *parser.ExportDefaultDeclaration:
			exportNames = append(exportNames, "default")
		case *parser.ExportAllDeclaration:
			// Note: export * from "module" doesn't add any names directly
			// The names come from the source module
		}
	}

	return exportNames
}

// processExportDeclaration processes a declaration that's being exported directly
// Parallels type checker's processExportDeclaration
func (c *Compiler) processExportDeclaration(decl parser.Statement) {
	switch d := decl.(type) {
	case *parser.LetStatement, *parser.ConstStatement, *parser.VarStatement,
		*parser.ObjectDestructuringDeclaration, *parser.ArrayDestructuringDeclaration,
		*parser.DeclarationGroup:
		// Every name the declaration binds is exported, not just the first
		// declarator - and a destructuring pattern binds several. Reading the
		// statement's legacy first-declarator Name field exported exactly one
		// name (and, for a multi-declarator clause, the *last* one, because
		// compileLetStatement aliases node.Name to each declarator as it goes
		// and the declaration is compiled before we get here); a destructuring
		// declaration had no case at all, so `export const {a} = obj` exported
		// nothing.
		if !c.IsModuleMode() {
			return
		}
		for _, name := range parser.DeclaredNames(decl) {
			// Top-level let/const/var and pattern bindings are all stored as
			// globals. Prefer the symbol table's own record over a fresh by-name
			// heap lookup: a top-level binding's heap slot may be keyed by
			// something other than its plain name (see moduleGlobalKey,
			// #103/#106), which GetGlobalIndex(plainName) would miss entirely.
			globalIdx := c.resolveExportGlobalIndex(name)
			c.moduleBindings.DefineExport(name, name, vm.Undefined, decl, globalIdx)
			debugPrintf("// [Compiler] Exported declaration binding: %s at global[%d]\n", name, globalIdx)
		}

	case *parser.ExpressionStatement:
		// Handle function declarations in expression statements
		if expr, ok := d.Expression.(*parser.FunctionLiteral); ok && expr.Name != nil {
			if c.IsModuleMode() {
				// Function declarations are automatically stored as globals at
				// top-level. Get the global index that was already assigned
				// during function compilation - via resolveExportGlobalIndex,
				// not a fresh plain-name lookup, since a top-level function's
				// heap slot may be namespaced (see moduleGlobalKey, #103/#106).
				globalIdx := c.resolveExportGlobalIndex(expr.Name.Value)
				c.moduleBindings.DefineExport(expr.Name.Value, expr.Name.Value, vm.Undefined, d, globalIdx)
				debugPrintf("// [Compiler] Exported function: %s at global[%d]\n", expr.Name.Value, globalIdx)
			}
		} else if expr, ok := d.Expression.(*parser.ClassExpression); ok && expr.Name != nil {
			if c.IsModuleMode() {
				globalIdx := c.resolveExportGlobalIndex(expr.Name.Value)
				c.moduleBindings.DefineExport(expr.Name.Value, expr.Name.Value, vm.Undefined, d, globalIdx)
				debugPrintf("// [Compiler] Exported class expression: %s at global[%d]\n", expr.Name.Value, globalIdx)
			}
		} else if expr, ok := d.Expression.(*parser.EnumDeclaration); ok && expr.Name != nil && !isAmbientEnum(expr) {
			if c.IsModuleMode() {
				c.moduleBindings.DefineExport(expr.Name.Value, expr.Name.Value, vm.Undefined, d, c.resolveExportGlobalIndex(expr.Name.Value))
			}
		}

	case *parser.NamespaceDeclaration:
		if c.IsModuleMode() && createsNamespaceObject(d) {
			c.moduleBindings.DefineExport(d.Name.Value, d.Name.Value, vm.Undefined, d, c.resolveExportGlobalIndex(d.Name.Value))
		}

	case *parser.ClassDeclaration:
		if c.IsModuleMode() && d.Name != nil {
			globalIdx := c.resolveExportGlobalIndex(d.Name.Value)
			c.moduleBindings.DefineExport(d.Name.Value, d.Name.Value, vm.Undefined, d, globalIdx)
			debugPrintf("// [Compiler] Exported class: %s at global[%d]\n", d.Name.Value, globalIdx)
		}

	default:
		debugPrintf("// [Compiler] Unhandled export declaration type: %T\n", decl)
	}
}

// emitImportResolve generates code to resolve an imported name at runtime
// This generates OpEvalModule to execute the source module and make imports available
func (c *Compiler) emitImportResolve(destReg Register, importName string, line int) {
	if !c.IsModuleMode() {
		debugPrintf("// [Compiler] emitImportResolve: Not in module mode, loading undefined for '%s'\n", importName)
		c.emitLoadUndefined(destReg, line)
		return
	}

	// Get the import reference for this name
	if importRef, exists := c.moduleBindings.ImportedNames[importName]; exists {
		// Handle namespace imports specially
		if importRef.ImportType == ImportNamespaceRef && importRef.SourceName == deferredNamespaceImport {
			c.emitCreateDeferredNamespace(destReg, importRef.SourceModule, line)
		} else if importRef.ImportType == ImportNamespaceRef && importRef.SourceName == "*" {
			debugPrintf("// [Compiler] emitImportResolve: Handling namespace import for '%s'\n", importName)
			// For namespace imports, we need to create the namespace object from module exports
			// TODO: This might need special handling for namespace creation
			c.emitCreateNamespace(destReg, importRef.SourceModule, line)
			// Also store it in the global for future access
			if importRef.GlobalIndex != -1 {
				c.emitSetGlobalInit(uint16(importRef.GlobalIndex), destReg, line)
			}
		} else {
			// Named and default imports always read the per-module export
			// snapshot. A unified-heap index here would collide across modules
			// (SettingsManager, valid, parse, default, …).
			debugPrintf("// [Compiler] emitImportResolve: Module export lookup for '%s'\n", importName)
			if importName != importRef.SourceName {
				if c.chunk.ImportNames == nil {
					c.chunk.ImportNames = make(map[int]string)
				}
				c.chunk.ImportNames[len(c.chunk.Code)] = importName
			}
			c.emitGetModuleExport(destReg, importRef.SourceModule, importRef.SourceName, line)
		}
	} else {
		debugPrintf("// [Compiler] emitImportResolve: No import binding found for '%s', loading undefined\n", importName)
		c.emitLoadUndefined(destReg, line)
	}
}

// canonicalModulePath maps an import specifier, as written in the module being
// compiled, to the loader's resolved path for it. The bytecode names the file
// rather than the specifier text because the same relative spelling
// ("./_helper.mjs") means different files from different directories, and an
// import binding read inside a function body executes long after the importing
// module finished running, when the VM's notion of "current module" is the
// caller's (#183). Resolving here mirrors ESM link-time resolution. Falls back
// to the specifier when it cannot be resolved; the VM then reports the load
// failure at run time exactly as before.
func (c *Compiler) canonicalModulePath(specifier string) string {
	if c.moduleLoader == nil {
		return specifier
	}
	rec, err := c.moduleLoader.LoadModule(specifier, c.importReferrer())
	return resolvedModulePath(specifier, rec, err)
}

// requestedModulePath is canonicalModulePath for the module an import or
// export declaration names. The result stands for that module from then on:
// the same specifier with other attributes can be another module.
func (c *Compiler) requestedModulePath(source *parser.StringLiteral, attributes map[string]string) string {
	if c.moduleLoader == nil {
		return source.Value
	}
	rec, err := c.moduleLoader.LoadImport(moduleRef{source.Value, attributes}.from(c.importReferrer()))
	return resolvedModulePath(source.Value, rec, err)
}

// importReferrer is the path the specifiers in this module resolve against.
func (c *Compiler) importReferrer() string {
	if c.moduleBindings == nil {
		return "."
	}
	return c.linkFromPath()
}

// resolvedModulePath is the resolved path of the module loaded for specifier,
// or the specifier if there is none.
func resolvedModulePath(specifier string, rec vm.ModuleRecord, err error) string {
	if err != nil || rec == nil || rec.GetResolvedPath() == "" {
		return specifier
	}
	return rec.GetResolvedPath()
}

// requestModule records that the module being compiled requests path in the
// statement at source offset pos. Statements are not compiled in source order
// (imports come first), but modules are evaluated in it.
func (c *Compiler) requestModule(path string, pos int) {
	for i, known := range c.chunk.ModuleRequests {
		if known != path {
			continue
		}
		if c.moduleRequestPos[i] <= pos {
			return
		}
		c.chunk.ModuleRequests = slices.Delete(c.chunk.ModuleRequests, i, i+1)
		c.moduleRequestPos = slices.Delete(c.moduleRequestPos, i, i+1)
		break
	}
	at := len(c.moduleRequestPos)
	for at > 0 && c.moduleRequestPos[at-1] > pos {
		at--
	}
	c.chunk.ModuleRequests = slices.Insert(c.chunk.ModuleRequests, at, path)
	c.moduleRequestPos = slices.Insert(c.moduleRequestPos, at, pos)
}

// emitEvalModule generates OpEvalModule bytecode to execute a module, which
// the statement starting at the given token requests.
func (c *Compiler) emitEvalModule(modulePath string, at *lexer.Token) {
	line := at.Line
	// Add module path as a string constant
	modulePath = c.canonicalModulePath(modulePath)
	c.requestModule(modulePath, at.StartPos)
	modulePathValue := vm.String(modulePath)
	constantIdx := c.chunk.AddConstant(modulePathValue)

	debugPrintf("// [Compiler] emitEvalModule: Emitting OpEvalModule for '%s' (constantIdx: %d)\n", modulePath, constantIdx)

	// Emit OpEvalModule with the constant index
	c.emitOpCode(vm.OpEvalModule, line)
	c.emitByte(byte(constantIdx >> 8))   // High byte
	c.emitByte(byte(constantIdx & 0xFF)) // Low byte
}

// emitLoadJSONModule emits bytecode to load a JSON module
// JSON modules use the same OpEvalModule but are handled specially in the VM
func (c *Compiler) emitLoadJSONModule(modulePath string, at *lexer.Token) {
	// JSON modules use the same loading mechanism as regular modules
	// The VM will detect that it's a JSON module and handle it appropriately
	c.emitEvalModule(modulePath, at)
}

// deferredNamespaceImport is the import name recorded for an
// `import defer * as ns` binding.
const deferredNamespaceImport = "*defer*"

// emitCreateDeferredNamespace loads a module's deferred namespace.
func (c *Compiler) emitCreateDeferredNamespace(destReg Register, modulePath string, line int) {
	modulePathIdx := c.chunk.AddConstant(vm.String(c.canonicalModulePath(modulePath)))
	c.emitOpCode(vm.OpCreateDeferredNamespace, line)
	c.emitByte(byte(destReg))
	c.emitByte(byte(modulePathIdx >> 8))
	c.emitByte(byte(modulePathIdx & 0xFF))
}

// emitCreateNamespace generates bytecode to create a namespace object from module exports
func (c *Compiler) emitCreateNamespace(destReg Register, modulePath string, line int) {
	// Add module path as a string constant
	modulePath = c.canonicalModulePath(modulePath)
	modulePathValue := vm.String(modulePath)
	modulePathIdx := c.chunk.AddConstant(modulePathValue)

	debugPrintf("// [Compiler] emitCreateNamespace: R%d = createNamespace('%s')\n", destReg, modulePath)

	// Emit OpCreateNamespace with the destination register and module path constant
	c.emitOpCode(vm.OpCreateNamespace, line)
	c.emitByte(byte(destReg))
	c.emitByte(byte(modulePathIdx >> 8))   // High byte
	c.emitByte(byte(modulePathIdx & 0xFF)) // Low byte
}

// emitGetModuleExport generates OpGetModuleExport bytecode to get an exported value
func (c *Compiler) emitGetModuleExport(destReg Register, modulePath string, exportName string, line int) {
	// Add module path as a string constant
	modulePath = c.canonicalModulePath(modulePath)
	modulePathValue := vm.String(modulePath)
	modulePathIdx := c.chunk.AddConstant(modulePathValue)

	// Add export name as a string constant
	exportNameValue := vm.String(exportName)
	exportNameIdx := c.chunk.AddConstant(exportNameValue)

	debugPrintf("// [Compiler] emitGetModuleExport: R%d = module['%s']['%s']\n", destReg, modulePath, exportName)

	// Emit OpGetModuleExport with register and two constant indices
	c.emitOpCode(vm.OpGetModuleExport, line)
	c.emitByte(byte(destReg))
	c.emitByte(byte(modulePathIdx >> 8))   // Module path high byte
	c.emitByte(byte(modulePathIdx & 0xFF)) // Module path low byte
	c.emitByte(byte(exportNameIdx >> 8))   // Export name high byte
	c.emitByte(byte(exportNameIdx & 0xFF)) // Export name low byte
}

// emitIteratorCleanup emits bytecode to call iterator.return() if it exists
// This is used for proper cleanup when for...of loops exit early (break, return, throw)
func (c *Compiler) emitIteratorCleanup(iteratorReg Register, isAsync bool, line int) {
	// We need to check if iterator.return exists and call it if present
	// This is done defensively - we don't want cleanup to throw errors

	// Get iterator.return method (may be undefined)
	returnMethodReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(returnMethodReg)

	returnConstIdx := c.chunk.AddConstant(vm.String("return"))
	c.emitGetProp(returnMethodReg, iteratorReg, returnConstIdx, line)

	// Check if return method exists (not undefined/null)
	// We'll use OpIsNullish to check if it's null or undefined
	isNullishReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(isNullishReg)
	c.emitOpCode(vm.OpIsNullish, line)
	c.emitByte(byte(isNullishReg))
	c.emitByte(byte(returnMethodReg))

	// Negate the nullish result so we can use JumpIfFalse to skip when nullish
	notNullishReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(notNullishReg)
	c.emitOpCode(vm.OpNot, line)
	c.emitByte(byte(notNullishReg))
	c.emitByte(byte(isNullishReg))

	// Skip calling return if it's nullish (jump if NOT not-nullish = jump if nullish)
	skipCallJump := c.emitPlaceholderJump(vm.OpJumpIfFalse, notNullishReg, line)

	// Call iterator.return()
	resultReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(resultReg)

	c.emitCallMethod(resultReg, returnMethodReg, iteratorReg, 0, line)

	// AsyncIteratorClose awaits return()'s result before checking it
	if isAsync {
		c.emitOpCode(vm.OpAwait, line)
		c.emitByte(byte(resultReg))
		c.emitByte(byte(resultReg))
	}

	// Per ECMAScript spec 7.4.6 IteratorClose step 9:
	// If Type(innerResult.[[value]]) is not Object, throw a TypeError
	c.emitTypeGuardIteratorReturn(resultReg, line)

	// Patch the skip jump
	c.patchJump(skipCallJump)
}

// emitIteratorCleanupWithDone emits bytecode to call iterator.return() if it exists AND iterator is not done
// Per ECMAScript spec, IteratorClose should only be called if iteratorRecord.[[done]] is false
func (c *Compiler) emitIteratorCleanupWithDone(iteratorReg Register, doneReg Register, line int) {
	// First check if iterator is done - if done is true, skip cleanup entirely
	// We need to negate done so we can use JumpIfFalse (jump if NOT done)
	notDoneReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(notDoneReg)
	c.emitOpCode(vm.OpNot, line)
	c.emitByte(byte(notDoneReg))
	c.emitByte(byte(doneReg))

	// Skip all cleanup if done is true (i.e., if NOT-done is false)
	skipAllJump := c.emitPlaceholderJump(vm.OpJumpIfFalse, notDoneReg, line)

	// Iterator is NOT done, proceed with normal cleanup
	// Get iterator.return method (may be undefined)
	returnMethodReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(returnMethodReg)

	returnConstIdx := c.chunk.AddConstant(vm.String("return"))
	c.emitGetProp(returnMethodReg, iteratorReg, returnConstIdx, line)

	// Check if return method exists (not undefined/null)
	isNullishReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(isNullishReg)
	c.emitOpCode(vm.OpIsNullish, line)
	c.emitByte(byte(isNullishReg))
	c.emitByte(byte(returnMethodReg))

	// Negate the nullish result so we can use JumpIfFalse to skip when nullish
	notNullishReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(notNullishReg)
	c.emitOpCode(vm.OpNot, line)
	c.emitByte(byte(notNullishReg))
	c.emitByte(byte(isNullishReg))

	// Skip calling return if it's nullish
	skipCallJump := c.emitPlaceholderJump(vm.OpJumpIfFalse, notNullishReg, line)

	// Mark the iterator as done *before* calling return(), not after: this
	// whole normal-path close sits inside the surrounding destructuring
	// pattern's own abrupt-completion try region (see compileArrayPattern's
	// iteratorCleanupTryStart/TryEnd - it has to, so that a yield mid-pattern
	// still resumes correctly). If this return() call itself throws, that
	// throw is still "inside" the try region, and the pattern's own
	// IsIteratorCleanup handler (emitIteratorCleanupAbruptIfNotDone) would
	// otherwise see doneReg still false and call return() on the same
	// iterator a second time - which is exactly what already happened here:
	// return() shouldn't be re-entered once we've committed to closing.
	c.emitLoadTrue(doneReg, line)

	// Call iterator.return()
	resultReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(resultReg)
	c.emitCallMethod(resultReg, returnMethodReg, iteratorReg, 0, line)

	// Per ECMAScript spec 7.4.6 IteratorClose step 9:
	// If Type(innerResult.[[value]]) is not Object, throw a TypeError
	c.emitTypeGuardIteratorReturn(resultReg, line)

	// Patch the skip call jump
	c.patchJump(skipCallJump)

	// Patch the skip all jump (when done is true)
	c.patchJump(skipAllJump)
}

// emitTypeGuardIterable emits bytecode to check if a value is iterable
// Throws TypeError at runtime if not iterable
func (c *Compiler) emitTypeGuardIterable(valueReg Register, line int) {
	c.emitOpCode(vm.OpTypeGuardIterable, line)
	c.emitByte(byte(valueReg))
}

// emitTypeGuardIteratorReturn emits bytecode to check if iterator.return() result is an object
// Per ECMAScript spec 7.4.6 IteratorClose step 9
func (c *Compiler) emitTypeGuardIteratorReturn(resultReg Register, line int) {
	c.emitOpCode(vm.OpTypeGuardIteratorReturn, line)
	c.emitByte(byte(resultReg))
}

// getNextAnonymousId generates a unique ID for anonymous classes
func (c *Compiler) getNextAnonymousId() int {
	c.anonymousClassCounter++
	return c.anonymousClassCounter
}

// compileClassExpression compiles a class expression and returns the constructor function
// For named classes, it also stores them in the environment like class declarations
func (c *Compiler) compileClassExpression(node *parser.ClassDeclaration, hint Register) (Register, errors.PaseratiError) {
	debugPrintf("// DEBUG compileClassExpression: Starting compilation for class '%s'\n", node.Name.Value)

	// Per ECMAScript spec (sec-runtime-semantics-classdefinitionevaluation):
	// Named class expressions have an immutable binding of the class name
	// visible inside the class body (constructor and methods) but NOT outside.
	// The TDZ case (class x extends x {}) is handled explicitly below.
	// NOTE: At global level, use global variables. Inside functions, use spill slots
	// to avoid register exhaustion when many class expressions exist.
	// IMPORTANT: If the class name was inferred from an assignment target (e.g., let C = class {}),
	// we should NOT create an inner binding - only explicitly named classes get inner bindings.
	var prevSymbolTable *SymbolTable
	var classNameSpillSlot uint16
	var useSpillSlot bool
	// Check if this is a named class expression that needs an inner binding
	// Skip anonymous classes and classes with inferred names (from assignment targets like "let C = class {}")
	isNamedClassExpr := node.Name.Value != "" &&
		!strings.HasPrefix(node.Name.Value, "__AnonymousClass_") &&
		!strings.HasPrefix(node.Name.Value, "__Inferred__")
	if isNamedClassExpr {
		prevSymbolTable = c.currentSymbolTable
		c.currentSymbolTable = NewEnclosedSymbolTable(c.currentSymbolTable)
		// Use spill slot to avoid register exhaustion (works at both global and function level)
		classNameSpillSlot = c.AllocSpillSlot()
		useSpillSlot = true
		c.currentSymbolTable.DefineSpilledStrictImmutable(node.Name.Value, classNameSpillSlot)
		debugPrintf("// DEBUG compileClassExpression: Created inner binding for class '%s' in spill slot %d\n", node.Name.Value, classNameSpillSlot)
	}

	// Resolve super class INSIDE the inner scope so closures in heritage clause
	// capture the inner class name binding (per spec step 6a)
	var superConstructorReg Register = BadRegister
	var needToFreeSuperReg bool
	var cachedProtoReg Register = BadRegister
	var needToFreeCachedProtoReg bool
	if node.SuperClass != nil {
		if _, isNull := node.SuperClass.(*parser.NullLiteral); !isNull {
			// Check if it's an Identifier or GenericTypeRef - we can resolve by name
			var superClassName string
			var isNamedRef bool
			if ident, ok := node.SuperClass.(*parser.Identifier); ok {
				superClassName = ident.Value
				isNamedRef = true
			} else if genericTypeRef, ok := node.SuperClass.(*parser.GenericTypeRef); ok {
				superClassName = genericTypeRef.Name.Value
				isNamedRef = true
			}

			if isNamedRef {
				// Check for TDZ self-reference: class x extends x {}
				// This must throw ReferenceError per ECMAScript spec
				if superClassName == node.Name.Value {
					// Emit code to throw ReferenceError at runtime
					c.emitTDZError(BadRegister, superClassName, node.Token.Line)
					// We still need a register for the code flow, but it will never be used
					superConstructorReg = c.regAlloc.Alloc()
					needToFreeSuperReg = true
				} else {
					// Look up the parent class constructor using symbol table
					symbol, defTable, exists := c.currentSymbolTable.Resolve(superClassName)
					if exists {
						if symbol.IsGlobal {
							superConstructorReg = c.regAlloc.Alloc()
							needToFreeSuperReg = true
							c.emitGetGlobal(superConstructorReg, symbol.GlobalIndex, node.Token.Line)
						} else if symbol.IsNamespaceProperty {
							// A class the enclosing namespace exports lives on the
							// namespace object.
							superConstructorReg = c.regAlloc.Alloc()
							needToFreeSuperReg = true
							base := &parser.Identifier{Token: node.Token, Value: superClassName}
							if _, err := c.compileNode(base, superConstructorReg); err != nil {
								if prevSymbolTable != nil {
									c.currentSymbolTable = prevSymbolTable
								}
								c.regAlloc.Free(superConstructorReg)
								return BadRegister, err
							}
						} else if !c.isInCurrentScopeChain(defTable) && c.enclosing != nil {
							// Symbol from enclosing function's scope - compile as expression
							// for proper upvalue access through the closure mechanism.
							// This must be checked BEFORE the IsSpilled branch below: a
							// spilled symbol can belong to an ENCLOSING function's own
							// spill-slot array, not this function's. Spill slots are
							// per-chunk (see AllocSpillSlot/NumSpillSlots), so emitting a
							// direct OpLoadSpill here - as the old code did whenever
							// symbol.IsSpilled was true, regardless of which function
							// defined it - reads slot N out of *this* function's own
							// (possibly smaller, or zero) spill array instead of capturing
							// it as an upvalue through the closure mechanism the normal
							// identifier-reference path already uses (see the analogous
							// ordering in compileNode's Identifier case). That produced a
							// VM panic ("OpLoadSpill: invalid spill slot index") for a
							// `class extends Base {}` returned from a nested function whose
							// `Base` superclass was a spilled binding one function further
							// out (#416).
							superConstructorReg = c.regAlloc.Alloc()
							needToFreeSuperReg = true
							_, err := c.compileNode(node.SuperClass, superConstructorReg)
							if err != nil {
								if prevSymbolTable != nil {
									c.currentSymbolTable = prevSymbolTable
								}
								c.regAlloc.Free(superConstructorReg)
								return BadRegister, err
							}
						} else if symbol.IsSpilled {
							superConstructorReg = c.regAlloc.Alloc()
							needToFreeSuperReg = true
							c.emitLoadSpill(superConstructorReg, symbol.SpillIndex, node.Token.Line)
						} else {
							superConstructorReg = symbol.Register
							needToFreeSuperReg = false
						}
					} else if c.IsModuleMode() && c.moduleBindings != nil && c.moduleBindings.IsImported(superClassName) {
						// Imported names live in moduleBindings, never in the symbol
						// table, so an import always reaches this branch. Resolve it
						// as an import rather than guessing it's a global/builtin: a
						// module-scope class's global slot may not even be
						// plain-keyed (see moduleGlobalKey, #103/#106).
						superConstructorReg = c.regAlloc.Alloc()
						needToFreeSuperReg = true
						c.emitImportResolve(superConstructorReg, superClassName, node.Token.Line)
					} else {
						// Not in symbol table and not an import - might be a built-in class
						// - or one of this module's own classes declared further down.
						globalIdx := c.GetOrAssignGlobalIndex(c.unresolvedGlobalKey(superClassName))
						superConstructorReg = c.regAlloc.Alloc()
						needToFreeSuperReg = true
						c.emitGetGlobal(superConstructorReg, globalIdx, node.Token.Line)
					}
				}
			} else {
				// For arbitrary expressions, compile the expression to get the value at runtime
				superConstructorReg = c.regAlloc.Alloc()
				needToFreeSuperReg = true
				_, err := c.compileNode(node.SuperClass, superConstructorReg)
				if err != nil {
					if prevSymbolTable != nil {
						c.currentSymbolTable = prevSymbolTable
					}
					c.regAlloc.Free(superConstructorReg)
					return BadRegister, err
				}
			}
		}
	}

	// Emit runtime validation that the superclass is a valid constructor
	// Per ECMAScript: must be callable with [[Construct]], or null
	// The VM will throw TypeError if invalid (e.g., arrow functions)
	// OpValidateSuperclass also caches the prototype value to avoid duplicate access
	if superConstructorReg != BadRegister {
		cachedProtoReg = c.regAlloc.Alloc()
		needToFreeCachedProtoReg = true
		c.emitOpCode(vm.OpValidateSuperclass, node.Token.Line)
		c.emitByte(byte(superConstructorReg))
		c.emitByte(byte(cachedProtoReg))
	}

	// Enter class brand context for private field tracking
	// Each class gets a unique brand ID to distinguish its private fields from other classes
	brandID := c.enterClassBrand()
	defer c.exitClassBrand()
	// This evaluation of the class declares its own private names.
	c.emitPushPrivateEnv(brandID, node.Token.Line)
	defer c.emitOpCode(vm.OpPopPrivateEnv, node.Token.Line)

	// Declare all private fields this class has
	c.declareClassPrivateNames(node)

	// Pre-evaluate computed field keys at class definition time
	// Per ECMAScript, computed property keys ([expr]) must be evaluated when the class
	// is defined, not when instances are created
	if err := c.preEvaluateComputedFieldKeys(node); err != nil {
		if prevSymbolTable != nil {
			c.currentSymbolTable = prevSymbolTable
		}
		if needToFreeSuperReg {
			c.regAlloc.Free(superConstructorReg)
		}
		return BadRegister, err
	}

	// 1. Create constructor function
	constructorReg, err := c.compileConstructor(node, BadRegister)
	if err != nil {
		if prevSymbolTable != nil {
			c.currentSymbolTable = prevSymbolTable
		}
		return BadRegister, err
	}

	// Store the constructor value into the class name binding (spill slot)
	if useSpillSlot {
		c.emitStoreSpill(classNameSpillSlot, constructorReg, node.Token.Line)
	}

	// 1b. Set up [[Prototype]] chain for derived class expressions
	if superConstructorReg != BadRegister {
		c.emitOpCode(vm.OpSetClosureProto, node.Token.Line)
		c.emitByte(byte(constructorReg))
		c.emitByte(byte(superConstructorReg))
		debugPrintf("// DEBUG compileClassExpression: Set constructor's [[Prototype]] to parent class\n")
	}

	// 2. Set up prototype object with methods
	err = c.setupClassPrototype(node, constructorReg, superConstructorReg, cachedProtoReg)
	if err != nil {
		return BadRegister, err
	}

	if needToFreeSuperReg {
		c.regAlloc.Free(superConstructorReg)
	}
	if needToFreeCachedProtoReg {
		c.regAlloc.Free(cachedProtoReg)
	}

	// 3. Set up static members on the constructor
	err = c.setupStaticMembers(node, constructorReg)
	if err != nil {
		return BadRegister, err
	}

	// 4. Restore outer scope (inner class name scope is no longer needed)
	// This must happen before defining outer bindings (step 4b)
	if prevSymbolTable != nil {
		c.currentSymbolTable = prevSymbolTable
	}

	// NOTE: Using spill slots for class name bindings avoids register exhaustion.
	// Spill slots are captured correctly by closures via CaptureFromSpill.

	// 4b. For named classes used as standalone expressions (hint == BadRegister),
	// define them in the outer environment like class declarations.
	// IMPORTANT: If a hint register is provided, the class is being used as an expression value
	// (e.g., default parameter value), so don't define it in the symbol table - the variable
	// is already defined and we're just assigning the class value to it.
	// Also skip if the name was inferred from assignment target (isNamedClassExpr is false).
	if hint == BadRegister && isNamedClassExpr {
		if c.enclosing == nil {
			// Top-level class - define as global. Namespace the heap key the
			// same way compileClassDeclaration does (see moduleGlobalKey,
			// #103/#106): this is the same "top-level module declaration"
			// shape, just reached via `export default class Named {}` (or any
			// other standalone named class expression at module top level)
			// instead of a plain `class Named {}` declaration.
			globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(node.Name.Value))
			c.currentSymbolTable.DefineGlobal(node.Name.Value, globalIdx)
			c.emitDeclareAndSetGlobal(globalIdx, node.Name.Value, constructorReg, node.Token.Line)
			debugPrintf("// DEBUG compileClassExpression: Defined global class '%s' at index %d\n", node.Name.Value, globalIdx)
		} else {
			// Local class - define in local scope
			c.currentSymbolTable.Define(node.Name.Value, constructorReg)
			debugPrintf("// DEBUG compileClassExpression: Defined local class '%s' in R%d\n", node.Name.Value, constructorReg)
		}
	}

	// 5. Always return the constructor register for expressions
	// If a hint register was provided and it's different from constructorReg, move the value
	if hint != BadRegister && hint != constructorReg {
		c.emitMove(hint, constructorReg, node.Token.Line)
		c.regAlloc.Free(constructorReg)
		debugPrintf("// DEBUG compileClassExpression: Moved constructor from R%d to hint R%d\n", constructorReg, hint)
		return hint, nil
	}

	debugPrintf("// DEBUG compileClassExpression: Returning constructor in R%d\n", constructorReg)
	return constructorReg, nil
}

// sourceTextOf returns a function-like node's source text for
// Function.prototype.toString (paserati#524): the slice of the source being
// compiled that FunctionSourceSpan delimits, or "" when unknown. The slice
// shares the source string's memory rather than copying it.
func (c *Compiler) sourceTextOf(node parser.Node) string {
	start, end, ok := parser.FunctionSourceSpan(node)
	if !ok {
		return ""
	}
	for cc := c; cc != nil; cc = cc.enclosing {
		if cc.chunk != nil && cc.chunk.Source != nil {
			content := cc.chunk.Source.Content
			if end <= len(content) {
				return content[start:end]
			}
			return ""
		}
	}
	return ""
}

// widenedType widens t under the type checker's options; without a checker,
// under strictNullChecks.
func (c *Compiler) widenedType(t types.Type) types.Type {
	if c.typeChecker != nil {
		return c.typeChecker.Relation().GetWidenedType(t)
	}
	return (&types.Relation{StrictNullChecks: true}).GetWidenedType(t)
}

// emitHoistedFunctionDeclarations binds every function declaration hoisted to
// the current scope before any of them is compiled, so each body can refer to
// any sibling (mutual recursion, forward references), then emits the closures.
// spillTempReg is a scratch register for a binding that had to be spilled.
func (c *Compiler) emitHoistedFunctionDeclarations(hoisted map[string]parser.Expression, spillTempReg Register) (bool, errors.PaseratiError) {
	spillTempUsed := false
	if len(hoisted) > 0 {
		debugPrintf("// [BlockStatement] Processing %d hoisted declarations\n", len(hoisted))
		// Sort hoisted function names for deterministic compilation order
		// Go maps have non-deterministic iteration order, which can cause
		// different register/spill slot assignments between runs
		hoistedNames := make([]string, 0, len(hoisted))
		for name := range hoisted {
			hoistedNames = append(hoistedNames, name)
		}
		sort.Strings(hoistedNames)
		// Pre-allocate registers (or spill slots) for all hoisted function names to enable mutual recursion with stable locations
		//
		// Must check only THIS scope chain (stopping at c.scopeBoundary), not the
		// full Resolve() walk: Resolve() crosses straight into the enclosing
		// compiler's symbol table (a function scope's Outer chain links directly to
		// its enclosing compiler's currentSymbolTable - see newFunctionCompiler), so
		// it can find a same-named binding from an OUTER function (e.g. an outer
		// `var Foo`) and conclude this hoisted `function Foo` is "already defined"
		// purely because of that unrelated outer binding, skipping the local
		// register allocation below entirely. Per ECMAScript, a function
		// declaration must always get its own binding in its own scope, shadowing
		// any outer variable of the same name for every reference within that
		// scope - it must never be conflated with, or skip allocation because of,
		// an outer scope's same-named symbol. When that happened, the later emit
		// loop's `c.currentSymbolTable.Resolve(name)` would also cross into the
		// outer scope and reuse the OUTER function's register number as if it were
		// local, emitting an OpClosure into a register index that could be beyond
		// this (inner) function's own RegisterSize, causing a VM index-out-of-range
		// panic - while every *reference* to the name elsewhere in this same scope
		// (correctly, via isDefinedInEnclosingCompiler) resolved to an upvalue
		// capture of the outer binding, so the two disagreed on which binding
		// "Foo" was (#406).
		for _, name := range hoistedNames {
			if sym, _, found := c.currentSymbolTable.ResolveUpTo(name, c.scopeBoundary); !found || sym.Register == nilRegister {
				reg, ok := c.regAlloc.TryAllocForVariable()
				if ok {
					c.currentSymbolTable.Define(name, reg)
					c.regAlloc.Pin(reg)
					debugPrintf("// [HoistedFunc] Pre-defined function '%s' in register R%d\n", name, reg)
				} else {
					// Variable register threshold reached, use spilling for hoisted function
					spillIdx := c.AllocSpillSlot()
					c.currentSymbolTable.DefineSpilled(name, spillIdx)
					debugPrintf("// [HoistedFunc] Pre-defined function '%s' in SPILL SLOT %d\n", name, spillIdx)
				}
			}
		}
		// Compile each hoisted function and emit its closure into the preallocated register or spill slot
		for _, name := range hoistedNames {
			decl := hoisted[name]
			if funcLit, ok := decl.(*parser.FunctionLiteral); ok {
				funcConstIndex, freeSymbols, err := c.compileFunctionLiteral(funcLit, name)
				if err != nil {
					return spillTempUsed, err
				}
				// Get the preallocated location for this name
				sym, _, _ := c.currentSymbolTable.Resolve(name)
				if sym.IsSpilled {
					// Emit closure into temp register, then store to spill slot
					spillTempUsed = true
					c.emitClosure(spillTempReg, funcConstIndex, funcLit, freeSymbols)
					c.emitStoreSpill(sym.SpillIndex, spillTempReg, funcLit.Token.Line)
					debugPrintf("// [HoistedFunc] Emitted closure for '%s' to spill slot %d via temp R%d\n", name, sym.SpillIndex, spillTempReg)
				} else {
					bindingReg := sym.Register
					c.emitClosure(bindingReg, funcConstIndex, funcLit, freeSymbols)
					debugPrintf("// [HoistedFunc] Emitted closure for '%s' to register R%d\n", name, bindingReg)
				}
			}
		}
	}

	return spillTempUsed, nil
}
