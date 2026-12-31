package parser

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/jsregex"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/source"
)

// --- Debug Flag ---
const debugParser = false

// isIdentifierNameToken reports whether tok can serve as an IdentifierName
// (per ECMAScript grammar, IdentifierName = IDENT or any reserved word - e.g.
// 'class', 'default', 'if'). Used for contexts that accept IdentifierName
// rather than plain BindingIdentifier, such as ModuleExportName positions
// ('export * as class from ...') and property/member names after '.'.
// A keyword token's Type always equals lexer.LookupIdent(tok.Literal), since
// that's how the lexer assigns it in the first place - reusing that lookup
// here avoids hand-maintaining a duplicate keyword list.
func (p *Parser) isIdentifierNameToken(tok *lexer.Token) bool {
	if tok.Type == lexer.IDENT {
		return true
	}
	return lexer.LookupIdent(tok.Literal) == tok.Type
}

func debugPrint(format string, args ...interface{}) {
	if debugParser {
		fmt.Printf("[Parser Debug] "+format+"\n", args...)
	}
}

// --- End Debug Flag ---

// typeArgsOf are the type arguments written after an expression.
type typeArgsOf struct {
	of   Expression
	args []Expression
}

// Parser takes a lexer and builds an AST.
type Parser struct {
	// funcTypeOptional is the optional-parameter flags of the most recent
	// parseFunctionTypeParameterList call.
	funcTypeOptional []bool
	// funcTypeThis is the explicit `this` type of the same parameter list.
	funcTypeThis Expression
	// funcTypeNames is the parameter names of the same parameter list.
	funcTypeNames []string

	l      *lexer.Lexer
	source *source.SourceFile // cached from lexer
	errors []errors.PaseratiError

	// tscDiagnostics parses the way tsc does for a caller that only
	// type-checks: invalid assignment and ++/-- targets are left to the
	// checker (TS2364/TS2357), and malformed for-of/for-in heads are
	// recovered with tsc's grammar errors.
	tscDiagnostics bool

	// jsFile marks a JavaScript source, where JSDoc tags type declarations;
	// jsdocSub marks the throwaway parser of a JSDoc tag type.
	jsFile, jsdocSub bool
	// pendingTypeTags are the functions whose `@type {Alias}` tag waits for
	// the file's typedefs (see applyPendingTypeTags).
	pendingTypeTags []pendingTypeTag
	// jsdocDiags collects the JSDoc tag errors of a JS file (see
	// Program.JSDocDiagnostics); jsdocDiagAt dedupes them by position.
	jsdocDiags []JSDocDiagnostic
	// jsdocTypedefNames are the names (and offsets) of the file's typedefs.
	jsdocTypedefNames []jsdocNamePos
	jsdocDiagAt       map[int]bool
	// jsdocTemplates caches the names declared by the file's @template tags.
	jsdocTemplates map[string]bool
	jsdocDeclared  map[string]bool
	// classTplLocals are the @template names of the enclosing JS class.
	classTplLocals map[string]bool
	// unresolvedPrivateNames are the private-name references no enclosing
	// class declares (tscDiagnostics mode), mapped to whether they sit in
	// a class body; see Program.UnresolvedPrivateNames.
	unresolvedPrivateNames map[*lexer.Token]bool
	// privateNameDecls: see Program.PrivateNameDecls.
	privateNameDecls map[*lexer.Token]*ClassBody
	// target is tsc's --target as a year (5 for ES5); 0 means current. Only
	// consulted in tscDiagnostics mode.
	target int
	// experimentalDecorators is tsc's --experimentalDecorators.
	experimentalDecorators bool
	// usesImportMeta: see Program.UsesImportMeta.
	usesImportMeta bool

	// JS redeclaration early errors, re-labelled by finishBinding.
	redeclarationErrors []*errors.SyntaxError
	// varShadowErrors are the redeclaration errors raised for a var against a
	// lexical name (see varShadowError), with the name.
	varShadowErrors map[*errors.SyntaxError]string
	// classBodyName names the class whose body is about to be parsed, for
	// diagnostics that quote it.
	classBodyName string
	// abstractClassPending is set just before parsing a class that is
	// declared abstract; classBodyAbstract says whether the body being
	// parsed belongs to one.
	abstractClassPending, classBodyAbstract bool

	curToken  *lexer.Token
	peekToken *lexer.Token

	// Pool for stable *lexer.Token storage. AST nodes reference tokens
	// by pointer to avoid embedding the ~80-byte Token struct in every node.
	tokenPool *TokenPool

	// Pratt parser for VALUE expressions
	prefixParseFns map[lexer.TokenType]prefixParseFn
	infixParseFns  map[lexer.TokenType]infixParseFn

	// --- NEW: Pratt parser for TYPE expressions ---
	typePrefixParseFns map[lexer.TokenType]prefixParseFn // Handles starts of types (e.g., number, string, ident, (), [])
	typeInfixParseFns  map[lexer.TokenType]infixParseFn  // Handles type operators (e.g., |, &)

	// Context tracking
	inGenerator        int // Counter for nested generator contexts (0 = not in generator)
	inAsyncFunction    int // Counter for nested async function contexts (0 = not in async function)
	inNonAsyncFunction int // Counter for nested non-async function contexts (for await-as-identifier)
	inAmbientContext   int // Counter for nested ambient contexts (declare namespace / declare module bodies)
	// ambientFile marks a declaration file (.d.ts, .d.mts, .d.cts): every
	// top-level declaration is ambient, with or without `declare`.
	ambientFile bool
	// jsx marks a .tsx or .jsx file, where '<' in an expression starts JSX.
	// prePeek is the lexer state before peekToken was scanned, which is just
	// after prePeekCur (see parse_jsx.go).
	jsx        bool
	prePeek    lexer.LexerState
	prePeekCur *lexer.Token

	// speculating > 0 while a parse attempt is running whose failure the caller
	// detects (and undoes) by return value; error recovery must stay off there,
	// since "recovering" would turn the failure into a bogus success.
	speculating int
	// notParenthesizedArrow holds the start offsets of '(' tokens an arrow
	// function was tried at and ruled out (tsc's set of that name). Without it
	// every '(' nested in a tried parameter list is parsed twice at each level,
	// which is exponential in the nesting depth.
	notParenthesizedArrow map[int]bool
	// stepBackPos/stepBackCount bound repeated missing-expression step-backs at
	// one token so a caller that retries cannot loop forever.
	stepBackPos   int
	stepBackCount int
	// uncheckedSpans are [start, end) source offsets of code tsc's checker
	// never visits (a `with` body), where its grammar checks do not run.
	uncheckedSpans [][2]int

	// Jump-statement context for the current function: how many iteration
	// statements / switches enclose the statement being parsed, and how many
	// function-like bodies (including class static blocks) enclose it.
	iterDepth, switchDepth, inFunctionLike int

	// blockKinds is the stack of statement-list blocks being parsed (true = a
	// namespace/module body); nextBlockIsModule marks the next one as such. tsc's
	// grammar check for stray modifiers on a statement depends on the parent.
	blockKinds        []bool
	nextBlockIsModule bool

	// inHeritage > 0 while parsing a class `extends` clause, where a '{' (or
	// `implements`) after `a.b<T>` closes the type arguments.
	inHeritage int
	// heritageTypeArgs are the type arguments of the instantiation expression
	// last parsed in an `extends` clause.
	heritageTypeArgs []Expression
	// tagTypeArgs are the type arguments last parsed before a template.
	tagTypeArgs typeArgsOf

	// inStaticBlock is true directly inside a class static block (not within a
	// nested function), where `return` has its own diagnostic.
	inStaticBlock bool

	// disallowCondType is true while parsing the extends clause of a conditional
	// type, outside any nested bracketed type (mirrors tsc's
	// DisallowConditionalTypes context): it makes `infer U extends C` always take
	// the constraint instead of leaving `extends` to an enclosing conditional.
	disallowCondType bool

	// Eval context flags
	disallowSuper bool // When true, super expressions throw SyntaxError (for indirect eval)

	// disallowModuleSyntax is set when parsing with the Script or FunctionBody
	// grammar goal (eval, new Function/AsyncFunction) rather than the Module
	// goal. Per ECMA-262 19.2.1.1 (PerformEval) and 20.2.1.1.1
	// (CreateDynamicFunction), such code must raise an early SyntaxError for
	// import/export declarations and import.meta, which are Module-only
	// productions.
	disallowModuleSyntax bool

	// Strict mode tracking
	strictMode bool // True when parsing strict mode code
	// classBodyDepth counts enclosing class bodies; all class code is strict.
	classBodyDepth int
	// abortToClassMember is set (tsc mode) when a statement list inside a
	// class body met a class member modifier that cannot start a statement:
	// like tsc's abortParsingListOrMoveToNextToken, every enclosing block
	// ends there and the class body takes the token as its next member.
	abortToClassMember bool
	// usingModifierError is set while parsing a using declaration whose
	// export/declare modifier was already reported.
	usingModifierError bool

	// Function-context tracking for early errors. labels holds the labels
	// enclosing the current statement within the current function body;
	// functionDepth counts enclosing function bodies (return is legal when
	// > 0); newTargetDepth counts enclosing non-arrow function bodies and
	// class bodies (new.target is legal when > 0).
	labels         []labelEntry
	functionDepth  int
	newTargetDepth int
	// tscNewTargetBad is tsc's checkNewTargetMetaProperty: whether the
	// nearest `this` container (arrows are transparent) is not a function
	// declaration/expression or constructor. tscCtorBody marks the next
	// bodyMethod as a constructor body.
	tscNewTargetBad bool
	tscCtorBody     bool
	// propertyModifierError: the class property being parsed already has a
	// modifier/decorator grammar error, so its property grammar is not checked.
	propertyModifierError bool
	// subStatementModifierError: the single-statement body just parsed had
	// a modifier error, which stops tsc's grammar checks of that statement.
	subStatementModifierError bool
	// ambientClass counts enclosing `declare class` bodies.
	ambientClass int
	// arrowEnd is EndPos+1 of the last token of the most recently parsed
	// arrow function (tsc mode stops binary operators after an arrow).
	arrowEnd int
	// noArrowReturnType is tsc's !allowReturnTypeInArrowFunction: in the
	// true branch of a conditional, `(x): T => body` is an arrow only when
	// another ':' follows it (else the ':' belongs to the conditional).
	noArrowReturnType bool
	// parsingFunctionDeclaration tells parseFunctionLiteral that it parses a
	// declaration (whose missing body is "'{' or ';' expected").
	parsingFunctionDeclaration bool
	// tscForIn hands parseRegularForOrForIn the for-in that
	// parseRegularForStatement found instead of a for.
	tscForIn *ForInStatement
	// noIn is tsc's disallowIn context: `in` is not a binary operator in a
	// for-statement declaration initializer (tsc mode only).
	noIn bool
	// superPropertyDepth > 0 where `super.x` / `super[x]` is legal: method
	// bodies and class bodies, and arrows within them.
	superPropertyDepth  int
	allowTopLevelReturn bool
	// inSubStatement is set by parseSubStatement for the one parseStatement
	// call that parses a single-statement body (if/loop/with/label).
	inSubStatement bool

	// Private names: one scope per class body being parsed, plus the names
	// visible to a direct eval from its calling context. See
	// class_early_errors.go.
	privateScopes     []*privateNameScope
	outerPrivateNames map[string]bool

	// prevToken is the token consumed before curToken, for ASI decisions that
	// need the line of the last token of a construct.
	prevToken *lexer.Token

	// Arena allocator for AST nodes - reduces GC pressure
	arena *ASTArena
}

// Parsing functions types for Pratt parser
type (
	prefixParseFn func() Expression
	infixParseFn  func(Expression) Expression // Arg is the left side expression
)

// Precedence levels for VALUE operators
const (
	_ int = iota
	LOWEST
	COMMA         // , (very low precedence, but higher than LOWEST)
	ARG_SEPARATOR // Virtual precedence level for argument list parsing (between COMMA and ASSIGNMENT)
	ASSIGNMENT    // =, +=, -=, *=, /=, %=, **=, &=, |=, ^=, <<=, >>=, >>>=, &&=, ||=, ??=
	TERNARY       // ?:
	COALESCE      // ??
	LOGICAL_OR    // ||
	LOGICAL_AND   // &&
	BITWISE_OR    // |  (Lower than XOR)
	BITWISE_XOR   // ^  (Lower than AND)
	BITWISE_AND   // &  (Lower than Equality)
	EQUALS        // ==, !=, ===, !==
	LESSGREATER   // >, <, >=, <=
	SHIFT         // <<, >>, >>> (Lower than Add/Sub)
	SUM           // + or -
	PRODUCT       // * or / or %
	POWER         // ** (Right-associative handled in parseInfix)
	PREFIX        // -X or !X or ++X or --X or ~X
	POSTFIX       // X++ or X--
	ASSERTION     // value as Type
	CALL          // myFunction(X)
	INDEX         // array[index]
	MEMBER        // object.property
)

// --- NEW: Type Precedence ---
const (
	_ int = iota
	TYPE_LOWEST
	TYPE_CONDITIONAL  // extends ? : (Very low precedence - should be parsed last)
	TYPE_PREDICATE    // is (Lower precedence - should be parsed last)
	TYPE_UNION        // |
	TYPE_INTERSECTION // &  (Higher precedence than union)
	TYPE_ARRAY        // [] (Higher precedence than intersection)
	TYPE_MEMBER       // . (Highest precedence - member access)
)

// Precedences map for VALUE operator tokens
var precedences = map[lexer.TokenType]int{
	// Comma operator (Lowest precedence)
	lexer.COMMA: COMMA,
	// Assignment (Lowest operational precedence)
	lexer.ASSIGN:                      ASSIGNMENT,
	lexer.PLUS_ASSIGN:                 ASSIGNMENT,
	lexer.MINUS_ASSIGN:                ASSIGNMENT,
	lexer.ASTERISK_ASSIGN:             ASSIGNMENT,
	lexer.SLASH_ASSIGN:                ASSIGNMENT,
	lexer.REMAINDER_ASSIGN:            ASSIGNMENT,
	lexer.EXPONENT_ASSIGN:             ASSIGNMENT,
	lexer.BITWISE_AND_ASSIGN:          ASSIGNMENT, // New
	lexer.BITWISE_OR_ASSIGN:           ASSIGNMENT, // New
	lexer.BITWISE_XOR_ASSIGN:          ASSIGNMENT, // New
	lexer.LEFT_SHIFT_ASSIGN:           ASSIGNMENT, // New
	lexer.RIGHT_SHIFT_ASSIGN:          ASSIGNMENT, // New
	lexer.UNSIGNED_RIGHT_SHIFT_ASSIGN: ASSIGNMENT, // New
	lexer.LOGICAL_AND_ASSIGN:          ASSIGNMENT, // New
	lexer.LOGICAL_OR_ASSIGN:           ASSIGNMENT, // New
	lexer.COALESCE_ASSIGN:             ASSIGNMENT, // New

	// Ternary, Logical, Coalescing
	lexer.QUESTION:    TERNARY,
	lexer.COALESCE:    COALESCE,
	lexer.LOGICAL_OR:  LOGICAL_OR,
	lexer.LOGICAL_AND: LOGICAL_AND,

	// Bitwise (Order: | < ^ < &)
	lexer.PIPE:        BITWISE_OR,  // Treat type union | at same level as bitwise | for now
	lexer.BITWISE_XOR: BITWISE_XOR, // New
	lexer.BITWISE_AND: BITWISE_AND, // New

	// Equality
	lexer.EQ:            EQUALS,
	lexer.NOT_EQ:        EQUALS,
	lexer.STRICT_EQ:     EQUALS,
	lexer.STRICT_NOT_EQ: EQUALS,

	// Comparison
	lexer.LT:         LESSGREATER,
	lexer.GT:         LESSGREATER,
	lexer.LE:         LESSGREATER,
	lexer.GE:         LESSGREATER,
	lexer.IN:         LESSGREATER,
	lexer.INSTANCEOF: LESSGREATER,

	// Shift
	lexer.LEFT_SHIFT:           SHIFT, // New
	lexer.RIGHT_SHIFT:          SHIFT, // New
	lexer.UNSIGNED_RIGHT_SHIFT: SHIFT, // New

	// Arithmetic
	lexer.PLUS:      SUM,
	lexer.MINUS:     SUM,
	lexer.SLASH:     PRODUCT,
	lexer.ASTERISK:  PRODUCT,
	lexer.REMAINDER: PRODUCT, // Existing
	lexer.EXPONENT:  POWER,   // Existing (Right-associative handled in infix parsing)

	// Prefix operators - need to be in precedence table to prevent incorrect parsing
	lexer.TYPEOF: PREFIX, // typeof operator (unary)
	lexer.VOID:   PREFIX, // void operator (unary)

	// Prefix/Postfix (Handled by registration, not just precedence map)
	// lexer.BANG does not need precedence here (uses PREFIX in parsePrefix)
	// lexer.BITWISE_NOT does not need precedence here (uses PREFIX in parsePrefix)
	// lexer.INC prefix/postfix handled by registration
	// lexer.DEC prefix/postfix handled by registration

	// Type Assertion
	lexer.AS:        LESSGREATER, // binds as `<` does: `-x as T` is `(-x) as T`
	lexer.SATISFIES: LESSGREATER,

	// Call, Index, Member Access
	lexer.LPAREN:            CALL,
	lexer.LBRACKET:          INDEX,
	lexer.DOT:               MEMBER,
	lexer.TEMPLATE_START:    CALL,   // Tagged template: tag`...`
	lexer.OPTIONAL_CHAINING: MEMBER, // Same precedence as regular member access

	// Postfix operators need precedence for the parseExpression loop termination condition
	lexer.INC:  POSTFIX,
	lexer.DEC:  POSTFIX,
	lexer.BANG: POSTFIX, // Non-null assertion: x!
}

// --- NEW: Precedences map for TYPE operator tokens ---
var typePrecedences = map[lexer.TokenType]int{
	lexer.EXTENDS:     TYPE_CONDITIONAL,
	lexer.IS:          TYPE_PREDICATE,
	lexer.PIPE:        TYPE_UNION,
	lexer.BITWISE_AND: TYPE_INTERSECTION,
	lexer.LBRACKET:    TYPE_ARRAY,
	lexer.DOT:         TYPE_MEMBER,
}

// NewParser creates a new Parser.
func NewParser(l *lexer.Lexer) *Parser {
	src := l.GetSource()
	p := &Parser{
		l:               l,
		source:          src, // Cache source from lexer
		errors:          []errors.PaseratiError{},
		tscNewTargetBad: true,                 // the source file is not a new.target container
		arena:           newASTArenaSized(0),  // Initialize arena for AST node allocation (grows on demand)
		tokenPool:       newTokenPoolSized(0), // Initialize pool for *lexer.Token storage (grows by doubling)
	}
	if src != nil {
		name := src.Path
		if name == "" {
			name = src.Name
		}
		p.ambientFile = IsDeclarationFile(name)
		p.jsx = isJSXFile(name)
		p.jsFile = isJSFileName(name)
	}

	// Initialize Pratt parser maps for VALUE expressions
	p.prefixParseFns = make(map[lexer.TokenType]prefixParseFn)
	p.infixParseFns = make(map[lexer.TokenType]infixParseFn)

	// --- NEW: Initialize Pratt parser maps for TYPE expressions ---
	p.typePrefixParseFns = make(map[lexer.TokenType]prefixParseFn)
	p.typeInfixParseFns = make(map[lexer.TokenType]infixParseFn)

	// --- Register VALUE Prefix Functions ---
	p.registerPrefix(lexer.IDENT, p.parseIdentifier)
	p.registerPrefix(lexer.NUMBER, p.parseNumberLiteral)
	p.registerPrefix(lexer.BIGINT, p.parseBigIntLiteral)
	p.registerPrefix(lexer.STRING, p.parseStringLiteral)
	p.registerPrefix(lexer.REGEX_LITERAL, p.parseRegexLiteral) // NEW: Regex literals
	p.registerPrefix(lexer.TEMPLATE_START, p.parseUntaggedTemplateLiteral)
	p.registerPrefix(lexer.TRUE, p.parseBooleanLiteral)
	p.registerPrefix(lexer.FALSE, p.parseBooleanLiteral)
	p.registerPrefix(lexer.NULL, p.parseNullLiteral)
	p.registerPrefix(lexer.UNDEFINED, p.parseUndefinedLiteral)  // Keep for value context
	p.registerPrefix(lexer.THIS, p.parseThisExpression)         // Added for this keyword
	p.registerPrefix(lexer.NEW, p.parseNewExpression)           // Added for new keyword
	p.registerPrefix(lexer.IMPORT, p.parseImportMetaExpression) // Added for import.meta
	p.registerPrefix(lexer.GET, p.parseIdentifier)              // GET can be used as identifier in object literals
	p.registerPrefix(lexer.SET, p.parseIdentifier)              // SET can be used as identifier in object literals
	p.registerPrefix(lexer.THROW, p.parseIdentifier)            // THROW can be used as identifier in object literals
	p.registerPrefix(lexer.RETURN, p.parseIdentifier)           // RETURN can be used as identifier in object literals
	p.registerPrefix(lexer.LET, p.parseIdentifier)              // LET can be used as identifier in non-strict mode
	// FutureReservedWords - can be used as identifiers in non-strict mode
	p.registerPrefix(lexer.STATIC, p.parseIdentifier)
	p.registerPrefix(lexer.IMPLEMENTS, p.parseIdentifier)
	p.registerPrefix(lexer.INTERFACE, p.parseIdentifier)
	p.registerPrefix(lexer.PRIVATE, p.parseIdentifier)
	p.registerPrefix(lexer.PROTECTED, p.parseIdentifier)
	p.registerPrefix(lexer.PUBLIC, p.parseIdentifier)
	p.registerPrefix(lexer.OF, p.parseIdentifier)        // OF is a contextual keyword, can be used as identifier
	p.registerPrefix(lexer.FROM, p.parseIdentifier)      // FROM is a contextual keyword (import/export), can be used as identifier
	p.registerPrefix(lexer.TYPE, p.parseIdentifier)      // TYPE is a contextual keyword (TypeScript), can be used as identifier in JS
	p.registerPrefix(lexer.READONLY, p.parseIdentifier)  // READONLY is a contextual keyword, can be used as identifier
	p.registerPrefix(lexer.OVERRIDE, p.parseIdentifier)  // OVERRIDE is a contextual keyword, can be used as identifier
	p.registerPrefix(lexer.ABSTRACT, p.parseIdentifier)  // ABSTRACT is a contextual keyword, can be used as identifier
	p.registerPrefix(lexer.IS, p.parseIdentifier)        // IS is a contextual keyword (type predicates), can be used as identifier in JS
	p.registerPrefix(lexer.SATISFIES, p.parseIdentifier) // SATISFIES is a TS operator, but also a valid binding name (e.g. semver)
	p.registerPrefix(lexer.AS, p.parseIdentifier)        // AS is a TS operator (type assertions), but also a valid binding name
	p.registerPrefix(lexer.KEYOF, p.parseIdentifier)     // KEYOF is a TS type operator, but also a valid binding name in JS
	p.registerPrefix(lexer.INFER, p.parseIdentifier)     // INFER is a TS type operator, but also a valid binding name in JS
	p.registerPrefix(lexer.FUNCTION, func() Expression { return p.parseFunctionLiteral(false) })
	p.registerPrefix(lexer.ASYNC, p.parseAsyncExpression) // Added for async functions and async arrows
	p.registerPrefix(lexer.CLASS, p.parseClassExpression)
	p.registerPrefix(lexer.AT, p.parseDecoratedClassExpression)
	p.registerPrefix(lexer.BANG, p.parsePrefixExpression)
	p.registerPrefix(lexer.MINUS, p.parsePrefixExpression)
	p.registerPrefix(lexer.PLUS, p.parsePrefixExpression) // Added for unary plus
	p.registerPrefix(lexer.BITWISE_NOT, p.parsePrefixExpression)
	p.registerPrefix(lexer.TYPEOF, p.parseTypeofExpression) // Added for typeof operator
	p.registerPrefix(lexer.VOID, p.parseVoidExpression)     // Added for void operator
	p.registerPrefix(lexer.DELETE, p.parsePrefixExpression) // Added for delete operator
	p.registerPrefix(lexer.YIELD, p.parseYieldExpression)   // Added for yield expressions
	p.registerPrefix(lexer.AWAIT, p.parseAwaitExpression)   // Added for await expressions
	p.registerPrefix(lexer.INC, p.parsePrefixUpdateExpression)
	p.registerPrefix(lexer.DEC, p.parsePrefixUpdateExpression)
	p.registerPrefix(lexer.LPAREN, p.parseGroupedExpression)
	p.registerPrefix(lexer.LT, p.parseGenericArrowFunction) // Generic arrow functions: <T>(x: T) => x
	p.registerPrefix(lexer.IF, p.parseIfExpression)
	p.registerPrefix(lexer.LBRACKET, p.parseArrayLiteral)      // Value context: Array literal
	p.registerPrefix(lexer.LBRACE, p.parseObjectLiteral)       // <<< NEW: Register Object Literal Parsing
	p.registerPrefix(lexer.SPREAD, p.parseSpreadElement)       // NEW: Spread syntax in calls
	p.registerPrefix(lexer.SUPER, p.parseSuperExpression)      // NEW: Super expressions
	p.registerPrefix(lexer.PRIVATE_IDENT, p.parsePrivateIdent) // Private field presence check: #field in obj

	// --- Register VALUE Infix Functions ---
	// Arithmetic & Comparison/Logical
	p.registerInfix(lexer.PLUS, p.parseInfixExpression)
	p.registerInfix(lexer.MINUS, p.parseInfixExpression)
	p.registerInfix(lexer.SLASH, p.parseInfixExpression)
	p.registerInfix(lexer.ASTERISK, p.parseInfixExpression)
	p.registerInfix(lexer.REMAINDER, p.parseInfixExpression)
	p.registerInfix(lexer.EXPONENT, p.parseInfixExpression)
	p.registerInfix(lexer.EQ, p.parseInfixExpression)
	p.registerInfix(lexer.NOT_EQ, p.parseInfixExpression)
	p.registerInfix(lexer.STRICT_EQ, p.parseInfixExpression)
	p.registerInfix(lexer.STRICT_NOT_EQ, p.parseInfixExpression)
	p.registerInfix(lexer.LT, p.parseGenericCallOrComparison)
	p.registerInfix(lexer.GT, p.parseInfixExpression)
	p.registerInfix(lexer.LE, p.parseInfixExpression)
	p.registerInfix(lexer.GE, p.parseInfixExpression)
	p.registerInfix(lexer.IN, p.parseInfixExpression)
	p.registerInfix(lexer.INSTANCEOF, p.parseInfixExpression)
	p.registerInfix(lexer.LOGICAL_AND, p.parseInfixExpression)
	p.registerInfix(lexer.LOGICAL_OR, p.parseInfixExpression)
	p.registerInfix(lexer.COALESCE, p.parseInfixExpression)
	// Bitwise and Shift
	p.registerInfix(lexer.BITWISE_AND, p.parseInfixExpression)
	p.registerInfix(lexer.PIPE, p.parseInfixExpression) // VALUE context: Treat '|' as BITWISE_OR
	p.registerInfix(lexer.BITWISE_XOR, p.parseInfixExpression)
	p.registerInfix(lexer.LEFT_SHIFT, p.parseInfixExpression)
	p.registerInfix(lexer.RIGHT_SHIFT, p.parseInfixExpression)
	p.registerInfix(lexer.UNSIGNED_RIGHT_SHIFT, p.parseInfixExpression)
	// Type Assertion
	p.registerInfix(lexer.AS, p.parseTypeAssertionExpression)
	p.registerInfix(lexer.SATISFIES, p.parseSatisfiesExpression)

	// Call, Index, Member, Ternary
	p.registerInfix(lexer.LPAREN, p.parseCallExpression)    // Value context: function call
	p.registerInfix(lexer.LBRACKET, p.parseIndexExpression) // Value context: array/member index
	p.registerInfix(lexer.DOT, p.parseMemberExpression)
	p.registerInfix(lexer.TEMPLATE_START, p.parseTaggedTemplateInfix) // tag`...`
	p.registerInfix(lexer.OPTIONAL_CHAINING, p.parseOptionalChainingExpression)
	p.registerInfix(lexer.QUESTION, p.parseTernaryExpression)
	// Assignment Operators
	p.registerInfix(lexer.ASSIGN, p.parseAssignmentExpression)
	p.registerInfix(lexer.PLUS_ASSIGN, p.parseAssignmentExpression)
	p.registerInfix(lexer.MINUS_ASSIGN, p.parseAssignmentExpression)
	p.registerInfix(lexer.ASTERISK_ASSIGN, p.parseAssignmentExpression)
	p.registerInfix(lexer.SLASH_ASSIGN, p.parseAssignmentExpression)
	p.registerInfix(lexer.REMAINDER_ASSIGN, p.parseAssignmentExpression)
	p.registerInfix(lexer.EXPONENT_ASSIGN, p.parseAssignmentExpression)
	p.registerInfix(lexer.BITWISE_AND_ASSIGN, p.parseAssignmentExpression)          // &= (New)
	p.registerInfix(lexer.BITWISE_OR_ASSIGN, p.parseAssignmentExpression)           // |= (New)
	p.registerInfix(lexer.BITWISE_XOR_ASSIGN, p.parseAssignmentExpression)          // ^= (New)
	p.registerInfix(lexer.LEFT_SHIFT_ASSIGN, p.parseAssignmentExpression)           // <<= (New)
	p.registerInfix(lexer.RIGHT_SHIFT_ASSIGN, p.parseAssignmentExpression)          // >>= (New)
	p.registerInfix(lexer.UNSIGNED_RIGHT_SHIFT_ASSIGN, p.parseAssignmentExpression) // >>>= (New)
	p.registerInfix(lexer.LOGICAL_AND_ASSIGN, p.parseAssignmentExpression)          // &&= (New)
	p.registerInfix(lexer.LOGICAL_OR_ASSIGN, p.parseAssignmentExpression)           // ||= (New)
	p.registerInfix(lexer.COALESCE_ASSIGN, p.parseAssignmentExpression)             // ??= (New)

	// Postfix Update Operators
	p.registerInfix(lexer.INC, p.parsePostfixUpdateExpression)
	p.registerInfix(lexer.DEC, p.parsePostfixUpdateExpression)
	// Non-null assertion operator (x!)
	p.registerInfix(lexer.BANG, p.parseNonNullExpression)
	// Comma operator
	p.registerInfix(lexer.COMMA, p.parseCommaExpression)

	// --- Register TYPE Prefix Functions ---
	// --- MODIFIED: Use parseTypeIdentifier for simple type names ---
	p.registerTypePrefix(lexer.IDENT, p.parseTypeIdentifier)               // Basic types like 'number', 'string', custom types
	p.registerTypePrefix(lexer.NULL, p.parseNullLiteral)                   // 'null' type
	p.registerTypePrefix(lexer.UNDEFINED, p.parseUndefinedLiteral)         // 'undefined' type
	p.registerTypePrefix(lexer.THIS, p.parseThisExpression)                // polymorphic 'this' type
	p.registerTypePrefix(lexer.VOID, p.parseVoidTypeLiteral)               // 'void' type
	p.registerTypePrefix(lexer.KEYOF, p.parseKeyofTypeExpression)          // 'keyof' type operator
	p.registerTypePrefix(lexer.TYPEOF, p.parseTypeofTypeExpression)        // 'typeof' type operator
	p.registerTypePrefix(lexer.IMPORT, p.parseImportTypeExpression)        // import("x").T
	p.registerTypePrefix(lexer.INFER, p.parseInferTypeExpression)          // 'infer' type operator
	p.registerTypePrefix(lexer.TEMPLATE_START, p.parseTemplateLiteralType) // Template literal types
	// NEW: Constructor types that start with 'new'
	p.registerTypePrefix(lexer.NEW, p.parseConstructorTypeExpression) // Constructor types like 'new () => T'
	p.registerTypePrefix(lexer.READONLY, func() Expression {          // 'readonly T[]' (readonly array type)
		tok := p.curToken
		p.nextToken() // consume 'readonly', parse the inner type
		// A type operator binds tighter than & and |: `readonly T[] | U`
		// is (readonly T[]) | U.
		inner := p.parseTypeExpressionRecursive(TYPE_INTERSECTION)
		if inner == nil {
			return nil
		}
		return &ReadonlyTypeExpression{Token: tok, Type: inner}
	})
	p.registerTypePrefix(lexer.ABSTRACT, func() Expression { // 'abstract new (...) => T'
		p.nextToken() // consume 'abstract', next should be 'new'
		if !p.curTokenIs(lexer.NEW) {
			p.addError(p.curToken, fmt.Sprintf("expected 'new' after 'abstract' in type, got %s", p.curToken.Type))
			return nil
		}
		ct := p.parseConstructorTypeExpression()
		if c, ok := ct.(*ConstructorTypeExpression); ok && c != nil {
			c.IsAbstract = true
		}
		return ct
	})
	// Literal types in TYPE context too
	p.registerTypePrefix(lexer.STRING, p.parseStringLiteral)
	p.registerTypePrefix(lexer.NUMBER, p.parseNumberLiteral)
	p.registerTypePrefix(lexer.BIGINT, p.parseBigIntLiteral)
	p.registerTypePrefix(lexer.TRUE, p.parseBooleanLiteral)
	p.registerTypePrefix(lexer.FALSE, p.parseBooleanLiteral)
	p.registerTypePrefix(lexer.MINUS, p.parseNegativeLiteralType) // Negative literal types like -1
	// Function types that start with '('
	p.registerTypePrefix(lexer.LPAREN, p.parseFunctionTypeExpression) // Starts with '(', e.g., '() => number'
	// Generic function types that start with '<'
	p.registerTypePrefix(lexer.LT, p.parseGenericFunctionTypeExpression) // Starts with '<', e.g., '<T>(x: T) => T'
	// Object type literals that start with '{'
	p.registerTypePrefix(lexer.LBRACE, p.parseObjectTypeExpression) // NEW: Object type literals like { name: string; age: number }
	// --- NEW: Tuple type literals that start with '[' ---
	p.registerTypePrefix(lexer.LBRACKET, p.parseTupleTypeExpression) // NEW: Tuple type literals like [string, number, boolean?]
	// --- NEW: Leading pipe union types that start with '|' ---
	p.registerTypePrefix(lexer.PIPE, p.parseLeadingPipeUnionType) // NEW: Leading pipe union types like | A | B
	p.registerTypePrefix(lexer.BITWISE_AND, func() Expression {   // Leading ampersand: & A & B
		p.nextToken()
		return p.parseTypeExpression()
	})
	// Contextual keywords that name types or namespaces: `type.JSON` (a
	// namespace named type), `from<T>`, `async.X`.
	for _, kw := range []lexer.TokenType{lexer.TYPE, lexer.ASYNC, lexer.FROM, lexer.OF, lexer.GET, lexer.SET, lexer.STATIC, lexer.AS, lexer.OVERRIDE, lexer.SATISFIES, lexer.IS} {
		p.registerTypePrefix(kw, p.parseKeywordTypeIdentifier)
	}

	// --- Register TYPE Infix Functions ---
	p.registerTypeInfix(lexer.PIPE, p.parseUnionTypeExpression)               // TYPE context: '|' is union
	p.registerTypeInfix(lexer.BITWISE_AND, p.parseIntersectionTypeExpression) // TYPE context: '&' is intersection
	p.registerTypeInfix(lexer.LBRACKET, p.parseArrayTypeExpression)           // TYPE context: 'T[]'
	p.registerTypeInfix(lexer.IS, p.parseTypePredicateExpression)             // TYPE context: 'x is Type' for type predicates
	p.registerTypeInfix(lexer.EXTENDS, p.parseConditionalTypeExpression)      // TYPE context: 'T extends U ? X : Y'
	p.registerTypeInfix(lexer.DOT, p.parseEnumMemberTypeExpression)           // TYPE context: 'EnumName.MemberName'

	// Read two tokens, so curToken and peekToken are both set
	p.nextToken()
	p.nextToken()

	return p
}

// Errors returns the list of parsing errors.
func (p *Parser) Errors() []errors.PaseratiError {
	return p.errors
}

// SetDisallowSuper sets whether super expressions should be disallowed.
// When true, parsing super will emit a SyntaxError (used for indirect eval).
// SetTscDiagnostics makes the parser report and recover from errors the way
// tsc does (see Parser.tscDiagnostics). Only for callers that type-check and do
// not run the program: some early SyntaxErrors are left to the checker.
func (p *Parser) SetTscDiagnostics(on bool) {
	p.tscDiagnostics = on
}

// SetTarget sets tsc's --target as a year (5 for ES5, 2015 for ES6), for
// target-dependent diagnostics in tscDiagnostics mode.
func (p *Parser) SetTarget(year int) {
	p.target = year
}

// SetExperimentalDecorators sets tsc's --experimentalDecorators, for the
// placement rules of decorators in tscDiagnostics mode.
func (p *Parser) SetExperimentalDecorators(on bool) {
	p.experimentalDecorators = on
}

func (p *Parser) SetDisallowSuper(disallow bool) {
	p.disallowSuper = disallow
}

// SetDisallowModuleSyntax switches this parse to the Script/FunctionBody
// grammar goal: import/export declarations and import.meta become early
// SyntaxErrors, matching PerformEval (ECMA-262 19.2.1.1) and
// CreateDynamicFunction (20.2.1.1.1). Call this immediately after
// constructing the parser, before any tokens are consumed - it also bumps
// the "inside a non-async function" context so an unparenthesized top-level
// 'await' in this parse is treated as a plain identifier reference rather
// than an AwaitExpression, exactly as it already is inside an ordinary
// (non-async) function body: neither eval nor a Function()/AsyncFunction()
// body's outermost statement list is Module top-level, so top-level await
// never applies there.
func (p *Parser) SetDisallowModuleSyntax(disallow bool) {
	p.disallowModuleSyntax = disallow
	if disallow {
		p.inNonAsyncFunction++
	}
}

// SetAllowTopLevelReturn permits `return` outside any function. The
// Function constructors use it: they compile their body as the top level of a
// program that returns the function.
func (p *Parser) SetAllowTopLevelReturn(allow bool) {
	p.allowTopLevelReturn = allow
}

// SetAllowNewTarget permits new.target at the top level. Direct eval inside a
// function uses it: the eval code sees the function's new.target.
func (p *Parser) SetAllowNewTarget(allow bool) {
	if allow {
		p.newTargetDepth++
	}
}

// SetAllowSuperProperty permits super property access at the top level.
// Direct eval inside a function uses it: when that function is a method, the
// eval code may reference its home object.
func (p *Parser) SetAllowSuperProperty(allow bool) {
	if allow {
		p.superPropertyDepth++
	}
}

// SetStrictMode sets whether the parser should operate in strict mode.
// This is used for eval() to inherit strict mode from the calling context.
func (p *Parser) SetStrictMode(strict bool) {
	p.strictMode = strict
	p.checkLegacyOctal(p.curToken)
}

// checkLegacyOctal reports a legacy octal / non-octal-decimal numeric literal
// or string escape sequence met in strict mode code (ECMA-262 12.9.3.1,
// 12.9.4.1). It runs as each token becomes current, since such tokens can
// appear anywhere a literal can (including property names).
func (p *Parser) checkLegacyOctal(tok *lexer.Token) {
	if tok == nil || !tok.LegacyOctal {
		return
	}
	if p.tscDiagnostics && tok.Type == lexer.NUMBER {
		p.reportLegacyNumericLiteral(tok)
		return
	}
	if !p.strictMode {
		return
	}
	if tok.Type == lexer.NUMBER {
		p.addError(tok, "Octal literals are not allowed in strict mode.")
	} else {
		p.addError(tok, "Octal escape sequences are not allowed in strict mode.")
	}
}

// tokenAfter returns a position token for the first non-whitespace character
// after tok (where tsc's scanner would start the next token), skipping
// comments only when they are on the same line.
func (p *Parser) tokenAfter(tok *lexer.Token) *lexer.Token {
	src := p.l.Input()
	line, col, pos := tok.Line, tok.Column+(tok.EndPos-tok.StartPos), tok.EndPos
	for pos < len(src) {
		switch src[pos] {
		case ' ', '\t', '\r':
			col++
		case '\n':
			line, col = line+1, 1
		default:
			return &lexer.Token{Line: line, Column: col, StartPos: pos, EndPos: pos}
		}
		pos++
	}
	return &lexer.Token{Line: line, Column: col, StartPos: pos, EndPos: pos}
}

// reportLegacyNumericLiteral reports a legacy octal (TS1121) or a decimal with
// a leading zero (TS1489) the way tsc's scanner does: in any mode, with the
// octal suggestion covering a preceding minus sign.
func (p *Parser) reportLegacyNumericLiteral(tok *lexer.Token) {
	digits := tok.Literal
	if strings.ContainsAny(digits, "89.eE") {
		p.addErrorWithCode(tok, "TS1489", "Decimals with leading zeros are not allowed.")
		return
	}
	v, err := strconv.ParseUint(digits, 8, 64)
	if err != nil {
		return
	}
	at, literal := tok, "0o"+strconv.FormatUint(v, 8)
	if p.prevToken != nil && p.prevToken.Type == lexer.MINUS {
		at, literal = p.prevToken, "-"+literal
	}
	p.addErrorWithCode(at, "TS1121", "Octal literals are not allowed. Use the syntax '"+literal+"'.")
}

// dropSuppressedGrammarErrors implements tsc's rule that checker grammar errors
// are not reported for a file that already has parse diagnostics.
func (p *Parser) dropSuppressedGrammarErrors() []errors.PaseratiError {
	if len(p.uncheckedSpans) > 0 {
		kept := p.errors[:0:0]
		for _, e := range p.errors {
			if se, ok := e.(*errors.SyntaxError); ok && se.Grammar && p.inUncheckedSpan(se.Position.StartPos) {
				continue
			}
			kept = append(kept, e)
		}
		p.errors = kept
	}
	hasParse := false
	for _, e := range p.errors {
		if se, ok := e.(*errors.SyntaxError); !ok || (!se.Grammar && !se.Semantic) {
			hasParse = true
			break
		}
	}
	if !hasParse {
		return p.errors
	}
	kept := p.errors[:0:0]
	for _, e := range p.errors {
		if se, ok := e.(*errors.SyntaxError); ok && se.Grammar {
			continue
		}
		kept = append(kept, e)
	}
	p.errors = kept
	return kept
}

func (p *Parser) inUncheckedSpan(pos int) bool {
	for _, s := range p.uncheckedSpans {
		if pos >= s[0] && pos < s[1] {
			return true
		}
	}
	return false
}

// speculatively runs f with error recovery disabled (see Parser.speculating).
func (p *Parser) speculatively(f func()) {
	p.speculating++
	defer func() { p.speculating-- }()
	f()
}

// reportTokenDiags reports scanner diagnostics carried by a token (bad
// escapes, unterminated literals, ...), like tsc's scanner error callback.
func (p *Parser) reportTokenDiags(diags []lexer.TokenDiag) {
	for _, d := range diags {
		p.addErrorWithCode(&lexer.Token{Line: d.Line, Column: d.Column, StartPos: d.StartPos, EndPos: d.StartPos}, d.Code, d.Msg)
	}
}

// nextToken advances the current and peek tokens.
func (p *Parser) nextToken() {
	p.prevToken = p.curToken
	p.curToken = p.peekToken
	p.checkLegacyOctal(p.curToken)
	if p.curToken != nil && len(p.curToken.Diags) > 0 {
		p.reportTokenDiags(p.curToken.Diags)
	}
	if p.jsx {
		p.prePeek = p.l.SaveState()
		p.prePeekCur = p.curToken
	}
	p.peekToken = p.tokenPool.Take(p.l.NextToken())
	if debugParser && p.curToken != nil {
		debugPrint("nextToken(): cur='%s' (%s), peek='%s' (%s)", p.curToken.Literal, p.curToken.Type, p.peekToken.Literal, p.peekToken.Type)
	}
}

// skipObjectMemberMarker drops a `?` or `!` after an object literal member
// name: tsc parses them on any member and its checker's
// checkGrammarObjectLiteralExpression reports them (grammar errors).
func (p *Parser) skipObjectMemberMarker() {
	if !p.tscDiagnostics || !p.canRecover() || p.jsx || (!p.peekTokenIs(lexer.QUESTION) && !p.peekTokenIs(lexer.BANG)) {
		return
	}
	switch p.lookAhead(1).Type {
	case lexer.COLON, lexer.COMMA, lexer.RBRACE, lexer.LPAREN, lexer.LT, lexer.ASSIGN:
	default:
		return
	}
	marker := p.peekToken
	p.peekToken = p.tokenPool.Take(p.l.NextToken())
	if marker.Type == lexer.QUESTION {
		p.addGrammarErrorWithCode(marker, "TS1162", "An object member cannot be declared optional.")
	} else {
		p.addGrammarErrorWithCode(marker, "TS1255", "A definite assignment assertion '!' is not permitted in this context.")
	}
}

// skipEqualsAfterBlock is the end of tsc's parseBlock: an `=` right after a
// block (`{ a } = b`, a destructuring assignment that needed parentheses) is
// reported (TS2809) and skipped. cur is the block's '}'.
func (p *Parser) skipEqualsAfterBlock() {
	if !p.tscDiagnostics || !p.canRecover() || !p.curTokenIs(lexer.RBRACE) || !p.peekTokenIs(lexer.ASSIGN) {
		return
	}
	p.addErrorWithCode(p.peekToken, "TS2809", "Declaration or statement expected. This '=' follows a block of statements, so if you intended to write a destructuring assignment, you might need to wrap the whole assignment in parentheses.")
	p.nextToken()
}

// rescanPeekAsRegex rescans the peek token as a regex literal if it's a SLASH.
// This is called after parsing statement-ending braces where the next / should be regex.
func (p *Parser) rescanPeekAsRegex() {
	if p.peekToken.Type != lexer.SLASH {
		return // Not a slash, nothing to rescan
	}
	// Save lexer state, reposition to peek token's start, and rescan with regex context
	state := p.l.SaveState()
	p.l.SetPosition(p.peekToken.StartPos)
	p.l.SetRegexContext()
	p.peekToken = p.tokenPool.Take(p.l.NextToken())
	// If rescan failed (still SLASH), restore original state
	if p.peekToken.Type == lexer.SLASH {
		p.l.RestoreState(state)
		p.peekToken = p.tokenPool.Take(p.l.NextToken())
	}
}

// expectPeekGT is like expectPeek(GT) but handles >>, >>>, >>=, and >= in generic contexts
// If peek is >> or >>>, it splits the token and consumes one >
func (p *Parser) expectPeekGT() bool {
	if p.peekToken.Type == lexer.GT {
		p.nextToken()
		return true
	} else if p.peekToken.Type == lexer.RIGHT_SHIFT {
		// Split >> into > and > using lexer's split method
		splitToken := p.l.SplitRightShiftToken(*p.peekToken)
		// Update peek to be the first > and advance
		p.peekToken = p.tokenPool.Take(splitToken)
		p.nextToken() // This will make current = first >, peek = second >
		return true
	} else if p.peekToken.Type == lexer.UNSIGNED_RIGHT_SHIFT {
		// Split >>> into > and >> using lexer's split method
		splitToken := p.l.SplitUnsignedRightShiftToken(*p.peekToken)
		// Update peek to be the first > and advance
		p.peekToken = p.tokenPool.Take(splitToken)
		p.nextToken() // This will make current = first >, peek = >>
		return true
	} else if p.peekToken.Type == lexer.RIGHT_SHIFT_ASSIGN {
		// Split >>= into > and >= using lexer's split method
		// This handles cases like: Array<Array<T>> = []
		splitToken := p.l.SplitRightShiftAssignToken(*p.peekToken)
		// Update peek to be the first > and advance
		p.peekToken = p.tokenPool.Take(splitToken)
		p.nextToken() // This will make current = first >, peek = >=
		return true
	} else if p.peekToken.Type == lexer.GE {
		// Split >= into > and = using lexer's split method
		// This handles deeply nested generics like: Array<Array<Array<T>>> = []
		splitToken := p.l.SplitGreaterEqualToken(*p.peekToken)
		// Update peek to be the first > and advance
		p.peekToken = p.tokenPool.Take(splitToken)
		p.nextToken() // This will make current = first >, peek = =
		return true
	}

	p.peekError(lexer.GT)
	return false
}

// ParseProgram parses the entire input and returns the root Program node and any errors.
func (p *Parser) ParseProgram() (*Program, []errors.PaseratiError) {
	program := &Program{}
	program.Statements = []Statement{}
	program.HoistedDeclarations = make(map[string]Expression) // Initialize map with Expression
	program.Source = p.source                                 // Set source context for error reporting
	initialStrict := p.strictMode

	// Track if we're still in the directive prologue (for "use strict" detection)
	inDirectivePrologue := true
	// An earlier directive with a legacy octal escape becomes an error once a
	// later "use strict" directive makes the whole prologue strict.
	var octalDirective *lexer.Token

	for p.curToken.Type != lexer.EOF {
		if p.curTokenIs(lexer.RBRACE) {
			// Extra '}' at top level (TS1128: Declaration or statement expected.)
			p.addError(p.curToken, "Declaration or statement expected.")
			p.nextToken()
			continue
		}
		stmt := p.parseStatement()
		if stmt != nil {
			program.Statements = appendFlatteningGroups(program.Statements, stmt)

			// --- Directive Prologue Check for "use strict" ---
			if inDirectivePrologue {
				if exprStmt, isExprStmt := stmt.(*ExpressionStatement); isExprStmt && exprStmt != nil {
					if strLit, isStrLit := exprStmt.Expression.(*StringLiteral); isStrLit && strLit != nil {
						// Directive Prologue matching is on the raw source text, not the
						// cooked value - a literal with an escape sequence or line
						// continuation (e.g. 'use str\ict' or 'use strict') must NOT
						// be recognized as the "use strict" directive.
						if strLit.Value == "use strict" && !strLit.HasEscape {
							if octalDirective != nil && !p.strictMode {
								p.addError(octalDirective, "Octal escape sequences are not allowed in strict mode.")
							}
							p.strictMode = true
						} else if strLit.Token.LegacyOctal && octalDirective == nil {
							octalDirective = strLit.Token
						}
						// Continue in directive prologue - more directives may follow
					} else {
						// Non-string-literal expression ends directive prologue
						inDirectivePrologue = false
					}
				} else {
					// Non-expression statement ends directive prologue
					inDirectivePrologue = false
				}
			}
			// --- End Directive Prologue Check ---

			// --- Hoisting Check ---
			// Check if the statement IS an ExpressionStatement containing a FunctionLiteral
			if exprStmt, isExprStmt := stmt.(*ExpressionStatement); isExprStmt && exprStmt != nil {
				if exprStmt.Expression != nil {
					if funcLit, isFuncLit := exprStmt.Expression.(*FunctionLiteral); isFuncLit && funcLit.Name != nil && !funcLit.Parenthesized {
						// In JavaScript, duplicate function declarations are allowed
						// The last declaration wins due to hoisting
						program.HoistedDeclarations[funcLit.Name.Value] = funcLit // Store Expression
					}
				}
			}

			// Also check for exported functions
			if exportDecl, isExport := stmt.(*ExportNamedDeclaration); isExport && exportDecl != nil && exportDecl.Declaration != nil {
				// Check if the exported declaration is a function
				if exprStmt, isExprStmt := exportDecl.Declaration.(*ExpressionStatement); isExprStmt && exprStmt != nil {
					if exprStmt.Expression != nil {
						if funcLit, isFuncLit := exprStmt.Expression.(*FunctionLiteral); isFuncLit && funcLit.Name != nil && !funcLit.Parenthesized {
							// In JavaScript, duplicate function declarations are allowed
							// The last declaration wins due to hoisting
							program.HoistedDeclarations[funcLit.Name.Value] = funcLit // Store Expression
						}
					}
				}
			}
			// `export default function F() {}` declares F like any other
			// function declaration.
			if exportDefault, ok := stmt.(*ExportDefaultDeclaration); ok && exportDefault != nil && exportDefault.IsDeclaration {
				if funcLit, isFuncLit := exportDefault.Declaration.(*FunctionLiteral); isFuncLit && funcLit.Name != nil {
					program.HoistedDeclarations[funcLit.Name.Value] = funcLit
				}
			}
			// --- End Hoisting Check ---
		}
		if p.curToken.Type != lexer.EOF {
			p.nextToken()
		} else {
			break
		}
	}

	p.checkScriptScope(program.Statements)
	// Identifier/strict-mode early errors need the whole tree (strictness and
	// function kinds are only known once bodies are parsed); skip them when
	// parsing already failed, since the tree may be partial.
	if !p.hasSyntaxErrors() {
		p.checkEarlyErrors(program, initialStrict)
	}
	p.safeFinishBinding(program)
	if p.jsFile && !p.jsdocSub {
		if p.tscDiagnostics {
			p.reportJSOnlySyntax(program)
			p.checkJSDocFunctionTypes()
		}
		p.prependJSDocDeclarations(program)
	}
	program.UnresolvedPrivateNames = p.unresolvedPrivateNames
	program.PrivateNameDecls = p.privateNameDecls
	program.JSDocDiagnostics = p.jsdocDiags
	program.UsesImportMeta = p.usesImportMeta

	errs := p.dropSuppressedGrammarErrors()
	program.HasParseErrors = len(errs) > 0
	for _, e := range errs {
		if se, ok := e.(*errors.SyntaxError); !ok || !se.Grammar && !se.Semantic {
			program.HasParseDiagnostics = true
			break
		}
	}
	return program, errs
}

// --- Statement Parsing ---

func (p *Parser) parseStatement() Statement {
	start := p.curToken.StartPos
	stmt := p.parseStatementNoDoc()
	// A statement parser that gave up returns a nil *XStatement, which as a
	// Statement interface is not == nil; callers append it to statement lists
	// and the checker then trips over it. Make the failure an untyped nil.
	if isTypedNilNode(stmt) {
		return nil
	}
	if stmt != nil {
		if doc := p.l.DocBefore(start); doc != "" {
			attachDeclarationDoc(stmt, doc)
			if p.jsFile {
				if ds, de, ok := p.l.DocRangeBefore(start); ok {
					p.applyJSDocToStatement(stmt, [2]int{ds, de})
				}
			}
		}
	}
	return stmt
}

// isTypedNilNode reports whether n is a non-nil interface holding a nil pointer.
func isTypedNilNode(n Node) bool {
	if n == nil {
		return false
	}
	v := reflect.ValueOf(n)
	return v.Kind() == reflect.Ptr && v.IsNil()
}

// attachDeclarationDoc stores a JSDoc comment on the declaration a statement
// introduces, looking through `export`, `export default` and function
// declaration wrappers.
func attachDeclarationDoc(stmt Statement, doc string) {
	switch n := stmt.(type) {
	case *ExportNamedDeclaration:
		if n != nil && n.Declaration != nil {
			attachDeclarationDoc(n.Declaration, doc)
		}
	case *ExportDefaultDeclaration:
		if n != nil {
			attachExpressionDoc(n.Declaration, doc)
		}
	case *ExpressionStatement:
		if n != nil {
			attachExpressionDoc(n.Expression, doc)
		}
	case *InterfaceDeclaration:
		if n != nil {
			n.Doc = doc
		}
	case *ClassDeclaration:
		if n != nil {
			n.Doc = doc
		}
	case *TypeAliasStatement:
		if n != nil {
			n.Doc = doc
		}
	}
}

func attachExpressionDoc(e Expression, doc string) {
	switch n := e.(type) {
	case *FunctionLiteral:
		if n != nil {
			n.Doc = doc
		}
	case *EnumDeclaration:
		if n != nil {
			n.Doc = doc
		}
	}
}

func (p *Parser) parseStatementNoDoc() Statement {
	debugPrint("parseStatement: cur='%s' (%s), peek='%s' (%s)", p.curToken.Literal, p.curToken.Type, p.peekToken.Literal, p.peekToken.Type)
	inSubStatement := p.inSubStatement
	p.inSubStatement = false
	if p.tscDiagnostics && p.canRecover() && p.curTokenIs(lexer.IDENT) && p.curToken.Literal == "accessor" && p.peekToken.Line == p.curToken.Line {
		if stmt, ok := p.tscStatementModifier(); ok {
			return stmt
		}
	}
	switch p.curToken.Type {
	case lexer.LET:
		// Check if this is actually a let declaration or just 'let' as an identifier.
		// In a statement list, `let` followed by [, {, or an identifier starts a
		// LexicalDeclaration even across a line break - the declaration parses
		// without ASI, so ASI never applies (`let \n x = 1` declares x).
		// Where only a Statement is allowed (an if/loop body), a line break
		// makes `let` an identifier expression statement ended by ASI; on the
		// same line it is still parsed as a declaration, so that
		// parseSubStatement can reject it.
		hasNewlineBefore := p.peekToken.Line > p.curToken.Line
		startsBinding := p.peekTokenIs(lexer.LBRACKET) || p.peekTokenIs(lexer.LBRACE) || p.peekTokenIs(lexer.IDENT)
		// An ExpressionStatement may never start with `let [`, so that is a
		// declaration even across a line break (and rejected in a sub-statement).
		if p.peekTokenIs(lexer.LBRACKET) || !hasNewlineBefore && (startsBinding || p.isKeywordThatCanBeIdentifier(p.peekToken.Type)) {
			return p.parseLetStatement()
		}
		if hasNewlineBefore && !inSubStatement && (startsBinding || p.peekTokenIs(lexer.LET) ||
			p.peekTokenIs(lexer.YIELD) || p.peekTokenIs(lexer.AWAIT) || isContextualKeywordType(p.peekToken.Type)) {
			return p.parseLetStatement()
		}
		// Treat 'let' as an identifier in an expression statement
		return p.parseExpressionStatement()
	case lexer.CONST:
		return p.parseConstStatement()
	case lexer.VAR: // Added case
		return p.parseVarStatement()
	case lexer.RETURN:
		return p.parseReturnStatement()
	case lexer.IF:
		stmt := p.parseIfStatement()
		// After if/else ending with }, next / should be regex
		p.rescanPeekAsRegex()
		return stmt
	case lexer.WHILE:
		p.iterDepth++
		stmt := p.parseWhileStatement()
		p.iterDepth--
		// After while body ending with }, next / should be regex
		p.rescanPeekAsRegex()
		return stmt
	case lexer.DO:
		p.iterDepth++
		doStmt := p.parseDoWhileStatement()
		p.iterDepth--
		return doStmt
	case lexer.FOR:
		p.iterDepth++
		stmt := p.parseForStatement()
		p.iterDepth--
		p.checkForScope(stmt)
		// After for body ending with }, next / should be regex
		p.rescanPeekAsRegex()
		return stmt
	case lexer.WITH:
		stmt := p.parseWithStatement()
		// After with body ending with }, next / should be regex
		p.rescanPeekAsRegex()
		return stmt
	case lexer.BREAK:
		return p.parseBreakStatement()
	case lexer.SEMICOLON:
		return p.parseEmptyStatement()
	case lexer.CONTINUE:
		return p.parseContinueStatement()
	case lexer.PUBLIC, lexer.PRIVATE, lexer.PROTECTED, lexer.STATIC, lexer.READONLY:
		if p.tscDiagnostics && p.canRecover() {
			if stmt, ok := p.tscStatementModifier(); ok {
				return stmt
			}
		}
		if p.curTokenIs(lexer.STATIC) || p.curTokenIs(lexer.READONLY) {
			return p.parseExpressionStatement()
		}
		// `public class A {}`: an accessibility modifier on a statement. tsc parses
		// the declaration and its checker reports the modifier (TS1044 in a module
		// body or at the top level, TS1184 in a block).
		if p.canRecover() && p.peekToken.Line == p.curToken.Line && p.startsDeclaration(p.peekToken) {
			modTok := p.curToken
			if n := len(p.blockKinds); n == 0 || p.blockKinds[n-1] {
				p.addGrammarErrorWithCode(modTok, "TS1044", "'"+modTok.Literal+"' modifier cannot appear on a module or namespace element.")
			} else {
				p.addGrammarErrorWithCode(modTok, "TS1184", "Modifiers cannot appear here.")
			}
			p.nextToken()
			return p.parseStatement()
		}
		return p.parseExpressionStatement()
	case lexer.TYPE:
		// In TypeScript, 'type' is only a keyword when starting a type alias declaration.
		// A type alias is: type Name = ... (where Name is an identifier or contextual keyword)
		// In all other cases, 'type' is just an identifier used in an expression.
		if p.peekIsIdentifierLike() {
			return p.parseTypeAliasStatement()
		}
		return p.parseExpressionStatement()
	case lexer.INTERFACE:
		// tsc: `interface` starts a declaration only when an identifier
		// follows on the same line; otherwise it is an identifier (ASI).
		if p.peekToken.Line != p.curToken.Line {
			return p.parseExpressionStatement()
		}
		stmt := p.parseInterfaceDeclaration()
		// After interface ending with }, next / should be regex
		p.rescanPeekAsRegex()
		return stmt
	case lexer.SWITCH:
		p.switchDepth++
		stmt := p.parseSwitchStatement()
		p.switchDepth--
		p.checkSwitchScope(stmt)
		// After switch ending with }, next / should be regex
		p.rescanPeekAsRegex()
		return stmt
	case lexer.FUNCTION:
		stmt := p.parseFunctionDeclarationStatement()
		// After function declaration ending with }, next / should be regex
		p.rescanPeekAsRegex()
		p.skipEqualsAfterBlock()
		return stmt
	case lexer.ASYNC:
		// Check if this is 'async function' (declaration) or async arrow expression
		// Per ECMAScript spec: async [no LineTerminator here] function
		// If there's a newline between async and function, 'async' is an identifier reference
		if p.peekTokenIs(lexer.FUNCTION) && p.peekToken.Line == p.curToken.Line {
			stmt := p.parseAsyncFunctionDeclarationStatement()
			// After async function declaration ending with }, next / should be regex
			p.rescanPeekAsRegex()
			return stmt
		}
		// `async class C {}`, `async enum E {}`, ...: a misplaced modifier. tsc parses
		// the declaration and its checker reports TS1042 at the modifier.
		if p.canRecover() && p.peekToken.Line == p.curToken.Line {
			switch {
			case p.peekTokenIs(lexer.CLASS), p.peekTokenIs(lexer.ENUM), p.peekTokenIs(lexer.INTERFACE),
				p.peekTokenIs(lexer.IDENT) && (p.peekToken.Literal == "namespace" || p.peekToken.Literal == "module"):
				p.addErrorWithCode(p.curToken, errors.TS1042, "'async' modifier cannot be used here.")
				p.nextToken()
				return p.parseStatement()
			}
		}
		// Otherwise, treat as expression (async arrow function or 'async' as identifier)
		return p.parseExpressionStatement()
	case lexer.AT:
		// Decorators: @expr class C {} or @expr export class C {} or @expr abstract class C {}
		stmt := p.parseDecoratedStatement()
		p.rescanPeekAsRegex()
		return stmt
	case lexer.CLASS:
		stmt := p.parseClassDeclarationStatement()
		// After class declaration ending with }, next / should be regex
		p.rescanPeekAsRegex()
		return stmt
	case lexer.ENUM:
		stmt := p.parseEnumDeclarationStatement()
		// After enum ending with }, next / should be regex
		p.rescanPeekAsRegex()
		return stmt
	case lexer.ABSTRACT:
		stmt := p.parseAbstractClassDeclarationStatement()
		// After abstract class declaration ending with }, next / should be regex
		p.rescanPeekAsRegex()
		return stmt
	case lexer.DEFAULT:
		// tsc takes `default` before a declaration for the modifier of a
		// missing `export`, then parses the declaration.
		if p.tscDiagnostics && p.canRecover() && p.peekToken.Line == p.curToken.Line {
			switch p.peekToken.Type {
			case lexer.CLASS, lexer.ABSTRACT, lexer.FUNCTION, lexer.INTERFACE, lexer.ASYNC:
				p.addErrorWithCode(p.curToken, errors.TS1005, "'export' expected.")
				p.nextToken()
				return p.parseStatement()
			}
		}
		if cannotStartStatement(p.curToken.Type) {
			p.reportStatementStart()
			return nil
		}
		return p.parseExpressionStatement()
	case lexer.CATCH, lexer.FINALLY:
		if !p.canRecover() || !p.stepBackForMissing() {
			p.reportStatementStart()
			return nil
		}
		// tsc parses a try statement whose 'try' and block are missing.
		p.addErrorWithCode(p.peekToken, errors.TS1005, "'try' expected.")
		stmt := &TryStatement{Token: p.peekToken, Body: &BlockStatement{Token: p.peekToken, HoistedDeclarations: map[string]Expression{}}}
		if !p.parseTryClauses(stmt) {
			return nil
		}
		p.rescanPeekAsRegex()
		return stmt
	case lexer.TRY:
		stmt := p.parseTryStatement()
		// After try/catch/finally ending with }, next / should be regex
		p.rescanPeekAsRegex()
		return stmt
	case lexer.THROW:
		return p.parseThrowStatement()
	case lexer.DEBUGGER:
		return p.parseDebuggerStatement()
	case lexer.IMPORT:
		// Check if this is import.meta, import(), or import declaration
		if p.peekTokenIs(lexer.DOT) {
			// This is import.meta/import.defer/import.source - parse as an
			// expression statement; parseImportMetaExpression rejects it
			// itself when disallowModuleSyntax is set.
			return p.parseExpressionStatement()
		}
		if p.peekTokenIs(lexer.LPAREN) {
			// This is import(), parse as expression statement (dynamic
			// import) - a Script-goal production, always allowed.
			return p.parseExpressionStatement()
		}
		if p.disallowModuleSyntax {
			p.addError(p.curToken, "SyntaxError: 'import' declarations are only valid in module code")
		}
		if p.isImportEquals() {
			if decl := p.parseImportEqualsDeclaration(false); decl != nil {
				return decl
			}
			return nil
		}
		// A nil *ImportDeclaration must not escape as a non-nil Statement.
		if decl := p.parseImportDeclaration(); decl != nil {
			return decl
		}
		return nil
	case lexer.EXPORT:
		if p.disallowModuleSyntax {
			p.addError(p.curToken, "SyntaxError: 'export' declarations are only valid in module code")
		}
		// tsc parses `export <declaration>` anywhere; off the top level and
		// out of a module body its checker reports the modifier (TS1184).
		if p.tscDiagnostics && p.canRecover() && (inSubStatement || (len(p.blockKinds) > 0 && !p.blockKinds[len(p.blockKinds)-1])) &&
			p.peekToken.Line == p.curToken.Line && p.startsDeclaration(p.peekToken) {
			exportTok := p.curToken
			p.addGrammarErrorWithCode(exportTok, "TS1184", "Modifiers cannot appear here.")
			p.nextToken()
			p.subStatementModifierError = inSubStatement
			// Still an export to the checker, which binds it in the file scope.
			if decl := p.parseStatement(); decl != nil && !reflect.ValueOf(decl).IsNil() {
				return &ExportNamedDeclaration{Token: exportTok, Declaration: decl}
			}
			return nil
		}
		return p.parseExportDeclaration()
	case lexer.LBRACE:
		// Check if this is a block statement or destructuring assignment
		// Look ahead to see if this might be destructuring
		if p.isDestructuringAssignment() {
			return p.parseExpressionStatement()
		}
		stmt := p.parseBlockStatement()
		// After block statement ending with }, next / should be regex
		p.rescanPeekAsRegex()
		p.skipEqualsAfterBlock()
		return stmt
	case lexer.RBRACE:
		// End of current block scope; let the caller handle it
		return nil
	case lexer.IDENT:
		// Handle TypeScript 'declare' keyword for ambient declarations
		// declare const/let/var/function/class/interface/type/enum — no code emitted
		// tsc's isDeclaration: a modifier keyword followed by a line break
		// is an identifier expression (ASI), not the start of a declaration.
		if p.curToken.Literal == "declare" && p.peekToken.Line == p.curToken.Line {
			if p.tscDiagnostics && p.canRecover() && p.peekToken.Line == p.curToken.Line &&
				(p.peekToken.Literal == "using" || p.peekTokenIs(lexer.AWAIT)) && p.tscIsDeclaration() {
				mod := p.curToken
				p.nextToken()
				return p.parseModifiedUsing(mod)
			}
			switch p.peekToken.Type {
			case lexer.CONST, lexer.LET, lexer.VAR, lexer.FUNCTION, lexer.CLASS, lexer.INTERFACE, lexer.TYPE, lexer.ENUM, lexer.ASYNC, lexer.ABSTRACT:
				return p.parseDeclareStatement()
			case lexer.IDENT:
				// declare namespace X { ... } — parse as a real namespace declaration with Declare=true.
				if p.peekToken.Literal == "namespace" {
					p.nextToken() // move to 'namespace'
					return p.parseNamespaceDeclaration(true)
				}
				// declare module "m" { ... } / declare global { ... }
				// Always parsed: a body of only functions and constants
				// declares them (@types/node's `declare module "net" {
				// function connect(): Socket; }`).
				if next := p.lookAhead(1); (p.peekToken.Literal == "module" && next.Type == lexer.STRING) ||
					(p.peekToken.Literal == "global" && next.Type == lexer.LBRACE) {
					p.nextToken() // move to 'module' / 'global'
					return p.parseAmbientModuleDeclaration()
				}
				// declare module/global with empty body — skip silently.
				// Only skip empty bodies to avoid suppressing TS1038 errors inside non-empty bodies.
				if (p.peekToken.Literal == "module" || p.peekToken.Literal == "global") &&
					p.isEmptyDeclareNamespace() {
					return p.parseDeclareStatement()
				}
			}
		}
		// `global { ... }` inside `declare module "m" { ... }`: augments the
		// global scope.
		if p.curToken.Literal == "global" && p.peekTokenIs(lexer.LBRACE) && p.inAmbientContext > 0 {
			if ns := p.parseAmbientModule(true); ns != nil {
				return ns
			}
			return nil
		}
		// `namespace X { ... }` — TypeScript namespace declaration (contextual keyword).
		if p.curToken.Literal == "namespace" && p.peekToken.Line == p.curToken.Line &&
			(p.peekTokenIs(lexer.IDENT) || p.isKeywordThatCanBeIdentifier(p.peekToken.Type)) {
			return p.parseNamespaceDeclaration(false)
		}
		// `using x = expr` — explicit resource management (contextual keyword).
		if p.tscDiagnostics && p.curToken.Literal == "using" && p.tscIsDeclaration() {
			return p.parseUsingStatement(p.curToken, false)
		}
		if p.startsUsingDeclaration() {
			return p.parseUsingStatement(p.curToken, false)
		}
		// Check if this is a labeled statement (identifier followed by colon)
		if p.peekTokenIs(lexer.COLON) {
			return p.parseLabeledStatement()
		}
		return p.parseExpressionStatement()
	case lexer.YIELD:
		// In non-strict mode and outside generators, yield can be used as a label
		if p.peekTokenIs(lexer.COLON) && p.inGenerator == 0 {
			return p.parseLabeledStatement()
		}
		return p.parseExpressionStatement()
	case lexer.AWAIT:
		// In non-strict mode and outside async functions, await can be used as a label
		if p.peekTokenIs(lexer.COLON) && p.inAsyncFunction == 0 {
			return p.parseLabeledStatement()
		}
		// `await using x = expr` — async explicit resource management.
		if p.tscDiagnostics && p.peekTokenIs(lexer.IDENT) && p.peekToken.Literal == "using" {
			// tsc's isAwaitUsingDeclaration; otherwise an await expression.
			if p.tscIsDeclaration() {
				awaitToken := p.curToken
				p.nextToken() // Move to 'using'
				return p.parseUsingStatement(awaitToken, true)
			}
			return p.parseExpressionStatement()
		}
		if p.peekTokenIs(lexer.IDENT) && p.peekToken.Literal == "using" && p.peekToken.Line == p.curToken.Line {
			awaitToken := p.curToken
			p.nextToken() // Move to 'using'
			if p.startsUsingDeclaration() {
				return p.parseUsingStatement(awaitToken, true)
			}
			// Not a declaration after all (e.g. `await using` as an expression);
			// fall through with 'using' as the current token.
			return p.parseExpressionStatement()
		}
		return p.parseExpressionStatement()
	case lexer.ILLEGAL:
		// Report an ILLEGAL token (unless the scanner already did)
		if len(p.curToken.Diags) == 0 {
			p.reportIllegalToken(p.curToken)
		}
		// Statements end on their last token; the enclosing loop advances.
		return nil
	default:
		if cannotStartStatement(p.curToken.Type) {
			p.reportStatementStart()
			return nil
		}
		return p.parseExpressionStatement()
	}
}

// isDestructuringAssignment checks if the current { starts a destructuring assignment.
// Per ECMAScript, at the statement level, { always starts a block statement.
// Destructuring assignments at statement level MUST be parenthesized: ({ a } = x);
// So at statement level, we should NEVER treat a bare { as destructuring.
// This function is called from parseStatement, so we should return false.
func (p *Parser) isDestructuringAssignment() bool {
	// At statement level, { always starts a block statement per ECMAScript grammar.
	// Destructuring assignments like { a } = x require parentheses at statement level.
	// The parenthesized form ({ a } = x) is handled as an expression statement.
	return false
}

// --- Function Declaration Statement Parsing ---
func (p *Parser) parseFunctionDeclarationStatement() *ExpressionStatement {
	// tsc: a statement-level `function` is a declaration and needs a name.
	if p.tscDiagnostics && !p.peekTokenIs(lexer.ASTERISK) && !isIdentifierOrKeywordToken(p.peekToken) {
		p.addErrorWithCode(p.peekToken, errors.TS1003, "Identifier expected.")
	}
	// Parse the function as an expression (FunctionLiteral)
	p.parsingFunctionDeclaration = true
	funcExpr := p.parseFunctionLiteral(false)
	if funcExpr == nil {
		// If function parsing failed, return an empty expression statement
		// to avoid nil statement that would cause panic in hoisting logic
		return &ExpressionStatement{
			Token:      p.curToken,
			Expression: nil,
		}
	}

	// Wrap it in an ExpressionStatement
	stmt := &ExpressionStatement{
		Token:      p.curToken,
		Expression: funcExpr,
	}

	// Optional semicolon
	if p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken()
	}

	return stmt
}

// --- Async Function Declaration Statement Parsing ---
func (p *Parser) parseAsyncFunctionDeclarationStatement() *ExpressionStatement {
	// We're at the 'async' token, peek should be 'function'
	asyncStart := p.curToken.StartPos // an async function's source text starts at 'async'
	if !p.expectPeek(lexer.FUNCTION) {
		return &ExpressionStatement{
			Token:      p.curToken,
			Expression: nil,
		}
	}

	// Parse the function as an expression (FunctionLiteral with IsAsync=true)
	p.parsingFunctionDeclaration = true
	funcExpr := p.parseFunctionLiteral(true)
	if fl, ok := funcExpr.(*FunctionLiteral); ok {
		fl.SourceStart = asyncStart + 1
	}
	if funcExpr == nil {
		return &ExpressionStatement{
			Token:      p.curToken,
			Expression: nil,
		}
	}

	// Wrap it in an ExpressionStatement
	stmt := &ExpressionStatement{
		Token:      p.curToken,
		Expression: funcExpr,
	}

	// Optional semicolon
	if p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken()
	}

	return stmt
}

// --- Class Declaration Statement Parsing ---
func (p *Parser) parseClassDeclarationStatement() Statement {
	// Parse the class as a proper declaration statement
	stmt := p.parseClassDeclaration()
	if cd, ok := stmt.(*ClassDeclaration); ok && cd != nil && cd.Body != nil && p.inAmbientContext == 0 {
		p.checkAccessorsHaveBodies(cd.Body)
	}
	return stmt
}

// checkAccessorsHaveBodies reports, like tsc's checkGrammarAccessor, an accessor
// without a body in a class that is neither ambient nor abstract.
func (p *Parser) checkAccessorsHaveBodies(body *ClassBody) {
	for _, sig := range body.MethodSigs {
		if (sig.Kind == "getter" || sig.Kind == "setter") && !sig.IsAbstract {
			p.addGrammarErrorWithCode(sig.Token, errors.TS1005, "'{' expected.")
		}
	}
}

func (p *Parser) parseAbstractClassDeclarationStatement() Statement {
	// We're at the 'abstract' token, peek should be 'class'
	if p.tscDiagnostics && p.canRecover() && p.peekToken.Line == p.curToken.Line {
		// tsc takes `abstract` as a modifier of any declaration; its checker
		// rejects it on anything but a class.
		switch {
		case p.peekTokenIs(lexer.INTERFACE), p.peekTokenIs(lexer.ENUM), p.peekTokenIs(lexer.FUNCTION),
			p.peekTokenIs(lexer.VAR), p.peekTokenIs(lexer.LET), p.peekTokenIs(lexer.CONST),
			p.peekTokenIs(lexer.TYPE),
			p.peekTokenIs(lexer.IDENT) && (p.peekToken.Literal == "namespace" || p.peekToken.Literal == "module"):
			p.addGrammarErrorWithCode(p.curToken, "TS1242", "'abstract' modifier can only appear on a class, method, or property declaration.")
			p.nextToken()
			return p.parseStatement()
		}
	}
	if !p.expectPeek(lexer.CLASS) {
		return &ExpressionStatement{
			Token:      p.curToken,
			Expression: nil,
		}
	}

	// Parse the class as a declaration (ClassDeclaration)
	p.abstractClassPending = true
	classDeclStmt := p.parseClassDeclaration()
	if classDeclStmt == nil {
		return &ExpressionStatement{
			Token:      p.curToken,
			Expression: nil,
		}
	}

	// Mark the class as abstract
	if classDecl, ok := classDeclStmt.(*ClassDeclaration); ok {
		classDecl.IsAbstract = true
	}

	// Optional semicolon
	if p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken()
	}

	return classDeclStmt
}

// parseDeclareStatement handles TypeScript 'declare' ambient declarations.
// These are type-only declarations that produce no runtime code.
// For const/let/var, we parse the declaration properly so the type checker
// can register the declared types. For other forms, we skip tokens.
func (p *Parser) parseDeclareStatement() Statement {
	declareToken := p.curToken
	// TS1038: a 'declare' modifier cannot be used in an already ambient context.
	if p.inAmbientContext > 0 {
		p.addError(declareToken, "A 'declare' modifier cannot be used in an already ambient context.")
	}
	// Skip 'declare' keyword
	p.nextToken()

	// For interface and type, parse normally (they already produce no code)
	switch p.curToken.Type {
	case lexer.INTERFACE, lexer.TYPE:
		return p.parseStatement()
	case lexer.CONST:
		if p.peekTokenIs(lexer.ENUM) {
			return declareEnum(p.parseConstStatement())
		}
		return p.parseDeclareVarStatement()
	case lexer.ENUM:
		return declareEnum(p.parseEnumDeclarationStatement())
	case lexer.LET:
		return p.parseDeclareVarStatement()
	case lexer.VAR:
		return p.parseDeclareVarStatement()
	case lexer.ASYNC:
		if !p.peekTokenIs(lexer.FUNCTION) {
			break
		}
		if p.tscDiagnostics {
			p.addGrammarErrorWithCode(p.curToken, "TS1040", "'async' modifier cannot be used in an ambient context.")
		}
		p.nextToken()
		fallthrough
	case lexer.FUNCTION:
		sig := p.parseFunctionSignatureAllowOmittedReturn()
		if sig == nil {
			return nil
		}
		if p.peekTokenIs(lexer.LBRACE) && !p.curTokenIs(lexer.SEMICOLON) {
			p.addError(p.peekToken, "An implementation cannot be declared in ambient contexts.")
			return sig
		}
		sig.Declare = true
		return sig
	case lexer.CLASS:
		return p.parseDeclareClassStatement()
	case lexer.ABSTRACT:
		if p.peekTokenIs(lexer.CLASS) {
			return p.finishDeclareClass(p.parseAbstractClassDeclarationStatement())
		}
	case lexer.IDENT:
		// `export declare namespace util { ... }` (a bare `declare namespace`
		// is handled before this is reached).
		if p.curToken.Literal == "namespace" &&
			(p.peekTokenIs(lexer.IDENT) || p.isKeywordThatCanBeIdentifier(p.peekToken.Type)) {
			if ns := p.parseNamespaceDeclaration(true); ns != nil {
				return ns
			}
			return nil
		}
	}

	// For all other forms (async, namespace),
	// skip tokens with balanced bracket tracking until we find a terminating semicolon
	// at depth 0, or reach a point where ASI should apply.
	return p.skipDeclareBody()
}

// IsDeclarationFile reports whether path names a TypeScript declaration file.
func IsDeclarationFile(path string) bool {
	if strings.HasSuffix(path, ".d.ts") || strings.HasSuffix(path, ".d.mts") || strings.HasSuffix(path, ".d.cts") {
		return true
	}
	return ArbitraryDeclarationExtension(path) != ""
}

// ArbitraryDeclarationExtension is ".html" for a declaration file of a
// file with an arbitrary extension ("component.d.html.ts"), or "".
func ArbitraryDeclarationExtension(path string) string {
	base, ok := strings.CutSuffix(path, ".ts")
	if !ok {
		return ""
	}
	i := strings.LastIndex(base, ".d.")
	if i < 0 {
		return ""
	}
	ext := base[i+2:]
	if len(ext) < 2 || strings.ContainsAny(ext[1:], "./\\") {
		return ""
	}
	return ext
}

// parseAmbientInitializer parses the initializer an ambient constant may
// have (`declare const VERSION = "1.0";`, as .d.ts files declare literal
// constants). It is not evaluated; a literal initializer without an
// annotation gives the constant its literal type.
func (p *Parser) parseAmbientInitializer(d *VarDeclarator) {
	if !p.peekTokenIs(lexer.ASSIGN) {
		return
	}
	p.nextToken() // '='
	p.nextToken() // initializer
	init := p.parseExpression(ASSIGNMENT)
	if d.TypeAnnotation != nil || init == nil {
		return
	}
	switch v := init.(type) {
	case *StringLiteral, *NumberLiteral, *BigIntLiteral, *BooleanLiteral:
		d.TypeAnnotation = init
	case *PrefixExpression:
		if _, ok := v.Right.(*NumberLiteral); ok && v.Operator == "-" {
			d.TypeAnnotation = &PrefixExpression{Token: v.Token, Operator: "-", Right: v.Right}
		}
	case *TemplateLiteral:
		if len(v.Parts) <= 1 {
			d.TypeAnnotation = &Identifier{Token: v.Token, Value: "string"}
		}
	}
}

// parseDeclareVarStatement parses `declare const/let/var name: Type;`
// It creates a proper AST node with Declare=true so the checker registers
// the type but the compiler skips code generation.
func (p *Parser) parseDeclareVarStatement() Statement {
	varToken := p.curToken // const, let, or var token
	varType := varToken.Type

	p.nextToken() // Move past const/let/var to the identifier

	// A binding pattern (`declare var [a, b];`) declares names tsc ignores in
	// ambient code; skip the pattern.
	if p.curTokenIs(lexer.LBRACKET) || p.curTokenIs(lexer.LBRACE) {
		p.skipBalancedPattern()
		if p.peekTokenIs(lexer.COLON) {
			p.nextToken()
			p.nextToken()
			p.parseTypeExpression()
		}
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken()
		}
		return nil
	}

	// Parse declarator: name: Type
	declarator := &VarDeclarator{}
	if !p.curTokenIsIdentLike() && !p.isKeywordThatCanBeIdentifier(p.curToken.Type) {
		p.addError(p.curToken, fmt.Sprintf("expected identifier after 'declare %s', got %s", varToken.Literal, p.curToken.Type))
		return nil
	}
	declarator.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}

	// Type annotation (expected for declare, but not strictly required)
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		p.nextToken() // Move to type expression start
		declarator.TypeAnnotation = p.parseTypeExpression()
	}
	p.parseAmbientInitializer(declarator)

	declarations := []*VarDeclarator{declarator}

	// Parse additional declarations separated by commas
	for p.peekTokenIs(lexer.COMMA) {
		p.nextToken() // Consume ','
		p.nextToken() // Move to identifier

		d := &VarDeclarator{}
		if !p.curTokenIsIdentLike() {
			break
		}
		d.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		if p.peekTokenIs(lexer.COLON) {
			p.nextToken()
			p.nextToken()
			d.TypeAnnotation = p.parseTypeExpression()
		}
		p.parseAmbientInitializer(d)
		declarations = append(declarations, d)
	}

	// Optional semicolon
	if p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken()
	}

	// Create the appropriate statement type with Declare=true
	switch varType {
	case lexer.CONST:
		stmt := &ConstStatement{Token: varToken, Declarations: declarations, Declare: true}
		if len(declarations) > 0 {
			stmt.Name = declarations[0].Name
			stmt.TypeAnnotation = declarations[0].TypeAnnotation
		}
		return stmt
	case lexer.LET:
		stmt := &LetStatement{Token: varToken, Declarations: declarations, Declare: true}
		if len(declarations) > 0 {
			stmt.Name = declarations[0].Name
			stmt.TypeAnnotation = declarations[0].TypeAnnotation
		}
		return stmt
	case lexer.VAR:
		stmt := &VarStatement{Token: varToken, Declarations: declarations, Declare: true}
		if len(declarations) > 0 {
			stmt.Name = declarations[0].Name
			stmt.TypeAnnotation = declarations[0].TypeAnnotation
		}
		return stmt
	}
	return nil
}

// isEmptyDeclareNamespace checks via lookahead whether we're at a 'declare namespace/module X {}'
// with an empty body. Called when curToken='declare', peek='namespace'/'module'/'global'.
// e.g. declare module "Foo" {}, declare namespace M {} — returns true.
// e.g. declare namespace M { function foo(); } — returns false.
func (p *Parser) isEmptyDeclareNamespace() bool {
	// pos=0 is peek = "namespace"/"module"/"global"
	// pos=1 is the name (IDENT or STRING)
	name := p.lookAhead(1)
	if name.Type != lexer.IDENT && name.Type != lexer.STRING && !p.isKeywordThatCanBeIdentifier(name.Type) {
		return false
	}
	// Handle dotted names: skip additional IDENT . IDENT segments
	pos := 2
	for {
		next := p.lookAhead(pos)
		if next.Type == lexer.DOT {
			pos++
			component := p.lookAhead(pos)
			if component.Type != lexer.IDENT && !p.isKeywordThatCanBeIdentifier(component.Type) {
				return false
			}
			pos++
			continue
		}
		break
	}
	// pos now points to what should be '{'
	openBrace := p.lookAhead(pos)
	if openBrace.Type != lexer.LBRACE {
		return false
	}
	// Scan the body with brace depth tracking.
	// Skip if empty OR if body contains only ambient function/type declarations.
	// Don't skip if body has: declare (TS1038), export (TS2304), interface (TS1036), class —
	// those tests need errors preserved via random-error LOOSE MODE.
	depth := 1
	empty := false
	p.scanAhead(pos+1, func(tok lexer.Token) bool {
		switch tok.Type {
		case lexer.EOF:
			return false
		case lexer.LBRACE:
			depth++
		case lexer.RBRACE:
			depth--
			if depth == 0 {
				empty = true
				return false
			}
		default:
			if depth == 1 {
				if tok.Type == lexer.EXPORT || tok.Type == lexer.CLASS || tok.Type == lexer.INTERFACE {
					return false
				}
				if tok.Type == lexer.IDENT && tok.Literal == "declare" {
					return false
				}
			}
		}
		return true
	})
	return empty
}

// isEmptyNamespaceDeclaration checks via lookahead whether the current 'namespace' token
// is followed by a dotted name and then a body that contains ONLY other namespace declarations
// (including nested declare namespace / namespace blocks).
// e.g. namespace number {}, namespace a.b.c {} — true (empty body)
// e.g. namespace M { declare namespace M1 { namespace M2 {} } } — true (only namespace decls)
// e.g. namespace Formatting { var x; } — false (has non-namespace content)
// Called when curToken is 'namespace' and peek is IDENT-like.
func (p *Parser) isEmptyNamespaceDeclaration() bool {
	// Look ahead: skip dotted name tokens (IDENT, DOT) then find '{'
	pos := 0 // pos=0 is peekToken (the first IDENT of the name)
	for {
		tok := p.lookAhead(pos)
		if tok.Type == lexer.EOF {
			return false
		}
		if tok.Type == lexer.IDENT || p.isKeywordThatCanBeIdentifier(tok.Type) {
			pos++
			next := p.lookAhead(pos)
			if next.Type == lexer.DOT {
				pos++
				continue
			}
			if next.Type == lexer.LBRACE {
				// '{' is at lookAhead(pos); body content starts at lookAhead(pos+1)
				break
			}
			return false
		}
		return false
	}
	// Scan body with two constraints:
	// 1. At depth 1 (direct contents): only IDENT and DOT — namespace declarations only.
	//    Non-IDENT (VAR, FUNCTION, SEMICOLON, etc.) means real executable content → skip false.
	// 2. At depth ≥ 2: if we find 'declare' IDENT, it signals a nested ambient context that
	//    TypeScript will flag TS1038 (declare inside ambient). Those tests need their errors.
	depth := 1
	empty := false
	p.scanAhead(pos+1, func(tok lexer.Token) bool {
		switch tok.Type {
		case lexer.EOF:
			return false
		case lexer.LBRACE:
			depth++
		case lexer.RBRACE:
			depth--
			if depth == 0 {
				empty = true
				return false
			}
		default:
			if depth == 1 && tok.Type != lexer.IDENT && tok.Type != lexer.DOT {
				return false // real code at depth 1
			}
			if depth >= 2 && tok.Type == lexer.IDENT && tok.Literal == "declare" {
				return false // nested declare (TS1038 territory) — preserve random errors
			}
		}
		return true
	})
	return empty
}

// skipDeclareBody skips the body of a declare statement using balanced bracket tracking.
func (p *Parser) skipDeclareBody() Statement {
	braceDepth := 0
	bracketDepth := 0
	parenDepth := 0

	for !p.curTokenIs(lexer.EOF) {
		switch p.curToken.Type {
		case lexer.LBRACE:
			braceDepth++
		case lexer.RBRACE:
			braceDepth--
			if braceDepth < 0 {
				return nil
			}
			if braceDepth == 0 && bracketDepth == 0 && parenDepth == 0 {
				if p.peekTokenIs(lexer.SEMICOLON) {
					p.nextToken()
				}
				return nil
			}
		case lexer.LBRACKET:
			bracketDepth++
		case lexer.RBRACKET:
			bracketDepth--
		case lexer.LPAREN:
			parenDepth++
		case lexer.RPAREN:
			parenDepth--
		case lexer.SEMICOLON:
			if braceDepth == 0 && bracketDepth == 0 && parenDepth == 0 {
				return nil
			}
		}
		p.nextToken()
	}
	return nil
}

// --- NEW: Type Alias Statement Parsing ---
func (p *Parser) parseTypeAliasStatement() *TypeAliasStatement {
	stmt := &TypeAliasStatement{Token: p.curToken} // 'type' token

	// The name may be a contextual keyword: `type override<T> = ...`.
	p.nextToken()
	if !p.curTokenIsIdentLike() || p.curTokenIs(lexer.UNDEFINED) || p.curTokenIs(lexer.NULL) {
		p.addError(p.curToken, "Identifier expected.")
		return nil
	}

	stmt.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}

	// Check for type parameters (same pattern as functions)
	stmt.TypeParameters = p.tryParseTypeParameters()

	if !p.expectPeek(lexer.ASSIGN) {
		if !p.tscDiagnostics || !p.canRecover() {
			return nil // Expected '=' after identifier
		}
		// tsc's parseExpected: the alias keeps its name (it still declares
		// it, e.g. for duplicate checks) and the type is parsed from here
		// (a missing one is "Type expected." at the same spot, deduplicated).
	}

	p.nextToken() // Consume '=', move to the start of the type expression

	stmt.Type = p.parseTypeExpression()
	if stmt.Type == nil {
		return nil // Error parsing the type expression
	}

	// Optional semicolon
	if p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken()
	}

	return stmt
}

// --- NEW: Type Expression Parsing ---

// parseTypeExpression parses a type annotation, potentially including union types.
func (p *Parser) parseTypeExpression() Expression {
	// Any fresh type (tuple element, type argument, parenthesized type, ...)
	// leaves the DisallowConditionalTypes context of an enclosing extends clause.
	saved := p.disallowCondType
	p.disallowCondType = false
	defer func() { p.disallowCondType = saved }()
	// Start parsing with the lowest type precedence
	return p.parseTypeExpressionRecursive(TYPE_LOWEST)
}

// contextualTypeNameKeywords are keywords tsc's scanner treats as
// identifiers, so they can name a type.
var contextualTypeNameKeywords = map[lexer.TokenType]bool{
	lexer.AWAIT: true, lexer.YIELD: true, lexer.ASYNC: true, lexer.GET: true, lexer.SET: true,
	lexer.OF: true, lexer.FROM: true, lexer.AS: true, lexer.SATISFIES: true, lexer.IS: true,
	lexer.TYPE: true, lexer.ABSTRACT: true, lexer.OVERRIDE: true, lexer.STATIC: true,
	lexer.LET: true, lexer.INTERFACE: true, lexer.IMPLEMENTS: true,
}

// parseTypeExpressionRecursive handles precedence for type operators.
// Uses typePrefixParseFns and typeInfixParseFns.
func (p *Parser) parseTypeExpressionRecursive(precedence int) Expression {
	debugPrint("parseTypeExpressionRecursive(prec=%d): START, cur='%s'", precedence, p.curToken.Literal)

	// --- MODIFIED: Use typePrefixParseFns ---
	prefix := p.typePrefixParseFns[p.curToken.Type]
	if prefix == nil && p.tscDiagnostics && (contextualTypeNameKeywords[p.curToken.Type] || lexerKeywordTypes[p.curToken.Type]) {
		// A contextual keyword names a type like any identifier (tsc then
		// fails to resolve it, e.g. `var v: await`).
		tok := *p.curToken
		tok.Type = lexer.IDENT
		p.curToken = &tok
		prefix = p.parseTypeIdentifier
	}
	if prefix == nil && p.canRecover() && p.curToken.Type != lexer.ILLEGAL {
		// tsc parses a type reference whose name is missing: "Type expected."
		// at the token (at the end of the previous one for end of input), which
		// is left for the enclosing construct.
		at := p.curToken
		if at.Type == lexer.EOF && p.prevToken != nil {
			at = &lexer.Token{Line: p.prevToken.Line, Column: p.prevToken.Column, StartPos: p.prevToken.EndPos, EndPos: p.prevToken.EndPos}
		}
		p.addErrorWithCode(at, "TS1110", "Type expected.")
		if p.stepBackForMissing() {
			return p.missingExpression()
		}
		return nil
	}
	if prefix == nil {
		// Error: No function found to start parsing this token as a type
		msg := fmt.Sprintf("unexpected token %s (%q) at start of type annotation",
			p.curToken.Type, p.curToken.Literal)
		p.addError(p.curToken, msg)
		debugPrint("parseTypeExpressionRecursive: ERROR - %s", msg)
		return nil
	}
	leftExp := prefix()

	if leftExp == nil {
		debugPrint("parseTypeExpressionRecursive: type prefix parse returned nil for token %s", p.curToken.Literal)
		return nil // Prefix parsing failed
	}

	if debugParser {
		debugPrint("parseTypeExpressionRecursive: Parsed prefix type %T ('%s')", leftExp, leftExp.String())
	}

	// --- MODIFIED: Loop using peekTypePrecedence and typeInfixParseFns ---
	for precedence < p.peekTypePrecedence() {
		peekType := p.peekToken.Type
		if peekType == lexer.LBRACKET && p.peekToken.Line != p.curToken.Line {
			return leftExp
		}
		if peekType == lexer.IS && p.peekToken.Line != p.curToken.Line {
			// `x\n is T`: a type predicate needs `is` on the same line; otherwise the
			// `is` starts the next member/statement.
			return leftExp
		}
		if peekType == lexer.DOT && p.tscDiagnostics {
			// A qualified name only extends a type name; after `this`, a
			// literal or anything else the `.` is left for the caller.
			switch leftExp.(type) {
			case *Identifier, *MemberExpression, *ImportTypeExpression:
			default:
				return leftExp
			}
		}
		infix := p.typeInfixParseFns[peekType] // Look in the TYPE infix map
		if infix == nil {
			// No infix type operator found or lower precedence for the peek token
			debugPrint("parseTypeExpressionRecursive: No TYPE infix for peek='%s', returning leftExp=%T", p.peekToken.Literal, leftExp)
			return leftExp
		}

		if debugParser {
			debugPrint("parseTypeExpressionRecursive: Found TYPE infix for peek='%s' (%s), type precedence=%d", p.peekToken.Literal, peekType, p.peekTypePrecedence())
		}
		p.nextToken() // Consume the type operator token (e.g., '|' or '[')
		debugPrint("parseTypeExpressionRecursive: After infix nextToken(), cur='%s' (%s)", p.curToken.Literal, p.curToken.Type)

		leftExp = infix(leftExp) // Call the specific type infix function (e.g., parseUnionTypeExpression)

		if leftExp == nil {
			debugPrint("parseTypeExpressionRecursive: TYPE infix function returned nil")
			return nil // Infix parsing failed
		}
		debugPrint("parseTypeExpressionRecursive: After TYPE infix call, leftExp=%T, cur='%s', peek='%s'", leftExp, p.curToken.Literal, p.peekToken.Literal)
	}

	debugPrint("parseTypeExpressionRecursive(prec=%d): loop end, returning leftExp=%T", precedence, leftExp)
	return leftExp
}

// --- NEW: Helper for parsing function types like () => T or (A, B) => T ---
// Also handles parenthesized types like (T) or ((T) => U)[] where the parens group a type.
func (p *Parser) parseFunctionTypeExpression() Expression {
	startToken := p.curToken // '(' token

	// Try to parse as function type parameter list
	sig, sigOK := p.parseTypeSignatureParams()
	if !sigOK {
		// Error already added by helper
		return nil
	}
	params, restParam := sig.params, sig.rest

	// Check if this is a function type (followed by '=>') or a parenthesized
	// type. `(() => T)` holds no parameter, so an '=>' after it belongs to
	// what the type annotates: `(): (() => T) => body`.
	parenthesized := len(params) == 1 && restParam == nil && sig.this == nil && sig.bareName == nil &&
		sig.paramNames[0] == "" && !sig.optional[0]
	if p.peekTokenIs(lexer.ARROW) && !parenthesized {
		// This is a function type: (params) => returnType
		funcType := &FunctionTypeExpression{Token: startToken}
		funcType.Parameters = params
		funcType.RestParameter = restParam
		funcType.OptionalParams = sig.optional
		funcType.ThisType = sig.this
		funcType.ParameterNames = sig.paramNames

		p.nextToken() // Consume '=>'
		p.nextToken() // Move to the return type
		funcType.ReturnType = p.parseTypeExpression()
		if funcType.ReturnType == nil {
			return nil // Error parsing return type
		}

		return funcType
	}

	// Not followed by '=>', so this is a parenthesized type: (T)
	if sig.bareName != nil {
		return sig.bareName
	}
	// The "params" should contain exactly one type expression
	if len(params) != 1 || restParam != nil {
		// Invalid: parenthesized type must contain exactly one type
		p.addError(startToken, "parenthesized type must contain exactly one type, or use '=>' for function type")
		return nil
	}

	// Return the inner type - the caller (parseTypeExpressionRecursive) will handle
	// any suffix like [] for array types
	return params[0]
}

var errParamListReported = fmt.Errorf("parameter list error already reported")

// parseFunctionTypeParameterList parses the `( ... )` of a function or
// constructor type. See parseTypeSignatureParams.
func (p *Parser) parseFunctionTypeParameterList() ([]Expression, Expression, error) {
	res, ok := p.parseTypeSignatureParams()
	p.funcTypeOptional = res.optional
	p.funcTypeThis = res.this
	p.funcTypeNames = res.paramNames
	if !ok {
		return nil, nil, errParamListReported
	}
	return res.params, res.rest, nil
}

// parseRestParameterType parses a rest parameter type like ...args: string[]
// In function type expressions, the parameter name is optional and can be ignored
func (p *Parser) parseRestParameterType() Expression {
	if !p.curTokenIs(lexer.SPREAD) {
		p.addError(p.curToken, "expected '...' for rest parameter")
		return nil
	}

	// Move past the '...' token
	p.nextToken()

	// Check if there's a parameter name (optional in type expressions)
	if (p.curTokenIs(lexer.LBRACKET) || p.curTokenIs(lexer.LBRACE)) && p.scanBindingPatternThenColon() {
		// Binding pattern naming the rest parameter: ...[value]: T
		p.skipBalancedPattern()
		p.nextToken()
	} else if p.isTypeParamNameToken(p.curToken) && p.peekTokenIs(lexer.COLON) {
		// Skip the parameter name - we don't need it in type expressions
		p.nextToken()
	}

	// Check for type annotation
	if p.curTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		// Parse the type (should be an array type)
		restType := p.parseTypeExpression()
		if restType == nil {
			p.addError(p.curToken, "expected type annotation after ':' in rest parameter type")
			return nil
		}
		return restType
	} else {
		// No type annotation - default to any[]
		// Return an ArrayTypeExpression with 'any' as element type
		anyType := &Identifier{
			Token: &lexer.Token{Type: lexer.IDENT, Literal: "any"},
			Value: "any",
		}
		return &ArrayTypeExpression{
			Token:       p.curToken,
			ElementType: anyType,
		}
	}
}

// --- NEW: Helper for infix union type parsing ---
// This function should also correctly use parseTypeExpressionRecursive internally.
func (p *Parser) parseUnionTypeExpression(left Expression) Expression {
	// ... existing implementation looks okay ...
	unionExp := &UnionTypeExpression{
		Token: p.curToken, // The '|' token
		Left:  left,
	}
	// Use the precedence of the UNION operator itself for the recursive call
	precedence := TYPE_UNION
	p.nextToken()                                               // Consume the token starting the right-hand side type
	unionExp.Right = p.parseTypeExpressionRecursive(precedence) // Recursive call uses type precedence
	if unionExp.Right == nil {
		return nil // Error parsing right side
	}
	return unionExp
}

// --- NEW: Helper for infix intersection type parsing ---
// This function handles intersection types like A & B
func (p *Parser) parseIntersectionTypeExpression(left Expression) Expression {
	intersectionExp := &IntersectionTypeExpression{
		Token: p.curToken, // The '&' token
		Left:  left,
	}
	// Use the precedence of the INTERSECTION operator itself for the recursive call
	precedence := TYPE_INTERSECTION
	p.nextToken()                                                      // Consume the token starting the right-hand side type
	intersectionExp.Right = p.parseTypeExpressionRecursive(precedence) // Recursive call uses type precedence
	if intersectionExp.Right == nil {
		return nil // Error parsing right side
	}
	return intersectionExp
}

// --- NEW: Helper for conditional type parsing ---
// This function handles conditional types like T extends U ? X : Y
func (p *Parser) parseConditionalTypeExpression(left Expression) Expression {
	conditionalExp := &ConditionalTypeExpression{
		ExtendsToken: p.curToken, // The 'extends' token
		CheckType:    left,       // The left side is the type being checked
	}

	// Parse the type after 'extends'
	precedence := TYPE_CONDITIONAL
	p.nextToken() // Consume the token starting the extends type
	savedDisallow := p.disallowCondType
	p.disallowCondType = true
	conditionalExp.ExtendsType = p.parseTypeExpressionRecursive(precedence)
	p.disallowCondType = savedDisallow
	if conditionalExp.ExtendsType == nil {
		return nil // Error parsing extends type
	}

	// Expect '?' token
	if !p.expectPeek(lexer.QUESTION) {
		return nil
	}
	conditionalExp.QuestionToken = p.curToken

	// Parse the true type
	p.nextToken() // Consume the token starting the true type
	conditionalExp.TrueType = p.parseTypeExpression()
	if conditionalExp.TrueType == nil {
		return nil // Error parsing true type
	}

	// Expect ':' token
	if !p.expectPeek(lexer.COLON) {
		return nil
	}
	conditionalExp.ColonToken = p.curToken

	// Parse the false type
	p.nextToken() // Consume the token starting the false type
	conditionalExp.FalseType = p.parseTypeExpression()
	if conditionalExp.FalseType == nil {
		return nil // Error parsing false type
	}

	return conditionalExp
}

// --- NEW: Precedence helper for type operators ---
func (p *Parser) peekTypePrecedence() int {
	// Look in the type precedences map
	if prec, ok := typePrecedences[p.peekToken.Type]; ok {
		return prec
	}
	return TYPE_LOWEST
}

// --- NEW: Helper for infix array type parsing T[] ---
// This function does not need recursion.
func (p *Parser) parseArrayTypeExpression(elementType Expression) Expression {
	// This function handles both T[] (array types) and T[K] (indexed access types)
	lbracketToken := p.curToken // Save the '[' token

	// Check if this is an empty array type T[] or indexed access T[K]
	if p.peekTokenIs(lexer.RBRACKET) {
		// This is an array type T[]
		arrayTypeExp := &ArrayTypeExpression{
			Token:       lbracketToken,
			ElementType: elementType,
		}
		p.nextToken() // Consume ']'
		return arrayTypeExp
	} else {
		// This is an indexed access type T[K]
		indexedAccessExp := &IndexedAccessTypeExpression{
			Token:      lbracketToken,
			ObjectType: elementType,
		}

		// Parse the index type between brackets
		p.nextToken() // Move past '['
		indexedAccessExp.IndexType = p.parseTypeExpression()
		if indexedAccessExp.IndexType == nil {
			return nil // Error parsing index type
		}

		// Expect closing bracket
		if !p.expectPeek(lexer.RBRACKET) {
			return nil // Expected ']' after index type
		}

		return indexedAccessExp
	}
}

// --- NEW: Helper for parsing tuple types [T, U, V] ---
func (p *Parser) parseTupleTypeExpression() Expression {
	tupleTypeExp := &TupleTypeExpression{
		Token:         p.curToken, // The '[' token
		ElementTypes:  []Expression{},
		OptionalFlags: []bool{},
		RestElement:   nil,
	}

	debugPrint("parseTupleTypeExpression: Starting, cur='%s'", p.curToken.Literal)

	// Check if this is an empty tuple []
	if p.peekTokenIs(lexer.RBRACKET) {
		p.nextToken() // Move to ']'
		debugPrint("parseTupleTypeExpression: Empty tuple")
		return tupleTypeExp
	}
	if p.peekTokenIs(lexer.EOF) && p.canRecover() {
		// End of input terminates the element list (tsc's isListTerminator).
		p.expectPeekRecover(lexer.RBRACKET)
		return tupleTypeExp
	}

	// Parse element list - advance to the first element
	p.nextToken() // Move past '['

	variadic := false
	for !p.curTokenIs(lexer.RBRACKET) {
		debugPrint("parseTupleTypeExpression: Parsing element, cur='%s'", p.curToken.Literal)

		// Check for rest element syntax (...T[])
		if p.curTokenIs(lexer.SPREAD) {
			// Parse rest element: '...T[]'
			tupleTypeExp.RestToken = p.curToken
			p.nextToken() // Move past '...' to the type
			if p.isTupleElementLabelStart() && p.peekTokenIs(lexer.COLON) {
				p.nextToken() // Move to ':'
				p.nextToken() // Move to the rest element type
			}

			restType := p.parseTypeExpression()
			if restType == nil {
				p.addError(p.curToken, "expected type after '...' in tuple rest element")
				return nil
			}
			if variadic {
				tupleTypeExp.Trailing = append(tupleTypeExp.Trailing, restType)
				tupleTypeExp.Unmodelled = true
			} else {
				tupleTypeExp.RestElement = restType
			}
			tupleTypeExp.Elements = append(tupleTypeExp.Elements, TupleElementNode{Type: restType, Spread: true})
			if debugParser {
				debugPrint("parseTupleTypeExpression: Parsed rest element: %s", restType.String())
			}

			// After a rest element: ']' (trailing rest) or ',' and more elements
			// (a variadic tuple such as [...A, ...B] or [...T, number]).
			if p.peekTokenIs(lexer.COMMA) {
				p.nextToken() // Consume ','
				if !p.peekTokenIs(lexer.RBRACKET) {
					// As the pattern of a conditional type these are Trailing;
					// elsewhere the checker reads Elements.
					variadic = true
					p.nextToken() // Move to the next element
					continue
				}
				p.nextToken() // Move to ']'
			} else if !p.peekTokenIs(lexer.RBRACKET) {
				p.addErrorWithCode(p.peekToken, errors.TS1005, "',' expected.")
				return nil
			} else {
				p.nextToken() // Move to ']'
			}
			break
		}

		// Parse regular element type. Named tuple elements are type metadata only
		// for our checker, so discard the label and keep the element type.
		labelIsOptional := false
		if p.isTupleElementLabelStart() {
			if p.peekTokenIs(lexer.COLON) {
				p.nextToken() // Move to ':'
				p.nextToken() // Move to the element type
			} else if p.peekTokenIs(lexer.QUESTION) && p.peekTokenIs2(lexer.COLON) {
				labelIsOptional = true
				p.nextToken() // Move to '?'
				p.nextToken() // Move to ':'
				p.nextToken() // Move to the element type
			}
		}

		elemType := p.parseTypeExpression()
		if elemType == nil {
			return nil
		}

		// Check for optional marker '?'
		isOptional := labelIsOptional
		if p.peekTokenIs(lexer.QUESTION) {
			isOptional = true
			p.nextToken() // Consume '?'
		}
		if variadic {
			tupleTypeExp.Trailing = append(tupleTypeExp.Trailing, elemType)
			tupleTypeExp.Unmodelled = tupleTypeExp.Unmodelled || isOptional
		} else {
			tupleTypeExp.ElementTypes = append(tupleTypeExp.ElementTypes, elemType)
			tupleTypeExp.OptionalFlags = append(tupleTypeExp.OptionalFlags, isOptional)
		}
		tupleTypeExp.Elements = append(tupleTypeExp.Elements, TupleElementNode{Type: elemType, Optional: isOptional})

		if debugParser {
			debugPrint("parseTupleTypeExpression: Parsed element %d: %s (optional: %v)",
				len(tupleTypeExp.ElementTypes)-1, elemType.String(), isOptional)
		}

		// Check for comma or closing bracket
		if p.peekTokenIs(lexer.COMMA) {
			p.nextToken() // Consume ','
			p.nextToken() // Move to next element
		} else if p.peekTokenIs(lexer.RBRACKET) {
			p.nextToken() // Move to ']'
			break
		} else {
			p.addError(p.peekToken, "expected ',' or ']' in tuple type")
			return nil
		}
	}

	// We should now be at ']'
	if !p.curTokenIs(lexer.RBRACKET) {
		p.addError(p.curToken, "expected ']' to close tuple type")
		return nil
	}

	if debugParser {
		debugPrint("parseTupleTypeExpression: Completed, elements: %d, rest: %v",
			len(tupleTypeExp.ElementTypes), tupleTypeExp.RestElement != nil)
	}

	return tupleTypeExp
}

func (p *Parser) isTupleElementLabelStart() bool {
	switch p.curToken.Type {
	case lexer.IDENT, lexer.SET, lexer.GET, lexer.FROM, lexer.OF, lexer.AS,
		lexer.ASYNC, lexer.STATIC, lexer.TYPE, lexer.READONLY,
		lexer.OVERRIDE, lexer.ABSTRACT:
		return true
	}
	return false
}

func (p *Parser) parseLetStatement() Statement {
	letToken := p.curToken // Save the 'let' token

	p.nextToken() // Move to what comes after 'let'
	p.privateBindingName()

	// Any declarator position may hold an identifier or a binding pattern, so
	// the whole clause is parsed by one shared declarator-list parser - see
	// parseVariableDeclarationList (paserati#159, #160).
	switch {
	case p.curTokenIs(lexer.LBRACKET), p.curTokenIs(lexer.LBRACE), p.curTokenIsIdentLike():
		stmt := p.parseVariableDeclarationList(letToken, varDeclLet)
		p.checkLexicalDeclarationNames(stmt)
		p.checkDeclarationEnd(stmt)
		return stmt
	default:
		return p.badDeclarationListStart(letToken, "let")
	}
}

// privateBindingName is tsc's parseIdentifierOrPattern for a private name
// in a variable declaration: TS18029, then it is parsed as the binding name.
func (p *Parser) privateBindingName() {
	if !p.tscDiagnostics || !p.canRecover() || !p.curTokenIs(lexer.PRIVATE_IDENT) {
		return
	}
	p.addErrorWithCode(p.curToken, "TS18029", "Private identifiers are not allowed in variable declarations.")
	tok := *p.curToken
	tok.Type = lexer.IDENT
	p.curToken = &tok
}

func (p *Parser) parseConstStatement() Statement {
	constToken := p.curToken // Save the 'const' token

	p.nextToken() // Move to what comes after 'const'
	p.privateBindingName()

	switch {
	case p.curTokenIs(lexer.ENUM):
		// Const enum: const enum Name { ... }
		return p.parseConstEnumDeclarationStatement(constToken)
	case p.curTokenIs(lexer.LBRACKET), p.curTokenIs(lexer.LBRACE), p.curTokenIsIdentLike():
		stmt := p.parseVariableDeclarationList(constToken, varDeclConst)
		p.checkLexicalDeclarationNames(stmt)
		p.checkDeclarationEnd(stmt)
		return stmt
	default:
		return p.badDeclarationListStart(constToken, "const")
	}
}

func (p *Parser) parseVarStatement() Statement {
	varToken := p.curToken // Save the 'var' token

	p.nextToken() // Move to what comes after 'var'
	p.privateBindingName()

	switch {
	case p.curTokenIs(lexer.LBRACKET), p.curTokenIs(lexer.LBRACE), p.curTokenIsIdentLike():
		stmt := p.parseVariableDeclarationList(varToken, varDeclVar)
		p.checkDeclarationEnd(stmt)
		return stmt
	default:
		return p.badDeclarationListStart(varToken, "var")
	}
}

func (p *Parser) parseReturnStatement() *ReturnStatement {
	stmt := p.arena.NewReturnStatement()
	stmt.Token = p.curToken
	returnLine := p.curToken.Line
	if p.functionDepth == 0 && !p.allowTopLevelReturn {
		if p.inStaticBlock {
			p.addErrorWithCode(p.curToken, "TS18041", "A 'return' statement cannot be used inside a class static block.")
		} else {
			p.addErrorWithCode(p.curToken, "TS1108", "A 'return' statement can only be used within a function body.")
		}
	}

	// Check for ASI cases BEFORE consuming 'return':
	// - If peek is on a different line, ASI applies
	// - If peek is RBRACE or EOF, this is 'return}' or 'return<EOF>'
	// In these cases, we leave curToken at 'return' so the caller's nextToken()
	// will correctly position us at the terminator.
	if p.peekToken.Line != returnLine {
		// Line terminator after 'return' - ASI inserts semicolon
		stmt.ReturnValue = nil
		return stmt
	}

	if p.peekTokenIs(lexer.RBRACE) || p.peekTokenIs(lexer.EOF) {
		// Handle 'return}' or 'return<EOF>' - no expression
		stmt.ReturnValue = nil
		return stmt
	}

	p.nextToken() // Consume 'return', move to expression or semicolon

	if p.curTokenIs(lexer.SEMICOLON) {
		// Handle 'return;' explicitly by setting nil
		stmt.ReturnValue = nil
		// curToken is ';', caller's nextToken will advance past it
	} else {
		// Parse the expression
		stmt.ReturnValue = p.parseExpression(LOWEST)
		if stmt.ReturnValue != nil {
			p.consumeStatementEnd()
		}
	}

	return stmt
}

func (p *Parser) parseIfStatement() *IfStatement {
	stmt := p.arena.NewIfStatement()
	stmt.Token = p.curToken // 'if' token

	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	p.nextToken() // Consume '(', move to condition
	// LOWEST, not COMMA: an if condition sits inside its own parentheses, which
	// is exactly the context where a raw comma operator is unambiguous and
	// legal - `if (a, b)`. COMMA means "stop before consuming a comma", which is
	// right for a genuinely comma-delimited context (declarator initializers,
	// parameter defaults) and wrong here: parseExpression stopped after `a`,
	// leaving the `,` for expectPeek(RPAREN) to reject with "')' expected"
	// (#157). while/do-while/switch all already parse their parenthesized
	// condition at LOWEST; if was the sole outlier.
	stmt.Condition = p.parseExpression(LOWEST)
	if stmt.Condition == nil {
		return nil
	}

	if !p.expectPeek(lexer.RPAREN) {
		if p.canRecover() {
			// tsc keeps the statement (its condition still gets checked)
			// with a missing consequence; keep it with an empty one.
			stmt.Consequence = p.emptyRecoveryBlock()
			return stmt
		}
		return nil
	}
	// An un-braced consequence starting with `/` is a regex literal, not
	// division - RPAREN isn't in canBeRegexStart's set (correctly, since most
	// of the time it closes a value-producing expression), so the peek ahead
	// of it needs the same rescan every other statement-boundary token gets
	// (#235).
	p.rescanPeekAsRegex()

	if p.peekTokenIs(lexer.RBRACE) && p.canRecover() {
		// `if (c) }`: tsc parses a missing expression statement there
		// (TS1109 at the `}`) and leaves the `}` to close the enclosing block.
		p.addErrorWithCode(p.peekToken, "TS1109", "Expression expected.")
		stmt.Consequence = p.emptyRecoveryBlock()
		return stmt
	}

	// --- MODIFIED: Handle both block statements and single statements ---
	if p.peekTokenIs(lexer.LBRACE) {
		// Block statement case: if (condition) { ... }
		if !p.expectPeek(lexer.LBRACE) {
			return nil
		}
		stmt.Consequence = p.parseBlockStatement()
	} else {
		// Single statement case: if (condition) statement
		p.nextToken() // Move to the start of the statement
		consequenceStmt := p.parseSubStatement(subStatementIf)
		if consequenceStmt == nil {
			return nil
		}
		// Wrap the single statement in a BlockStatement
		stmt.Consequence = &BlockStatement{
			Token:               p.curToken,
			Statements:          []Statement{consequenceStmt},
			HoistedDeclarations: make(map[string]Expression),
		}
	}
	// --- END MODIFICATION ---

	if stmt.Consequence == nil {
		return nil
	}

	// Check for 'else' clause
	if p.peekTokenIs(lexer.ELSE) {
		p.nextToken() // Consume 'else'

		if p.peekTokenIs(lexer.IF) {
			// Handle 'else if' by recursively parsing another if statement
			p.nextToken() // Move to 'if'
			elseIfStmt := p.parseIfStatement()
			if elseIfStmt == nil {
				return nil
			}
			// Wrap the else-if in a block statement for consistency
			stmt.Alternative = &BlockStatement{
				Token:               elseIfStmt.Token,
				Statements:          []Statement{elseIfStmt},
				HoistedDeclarations: make(map[string]Expression),
			}
		} else if p.peekTokenIs(lexer.LBRACE) {
			// Standard 'else' block
			p.nextToken() // Move to '{'
			stmt.Alternative = p.parseBlockStatement()
			if stmt.Alternative == nil {
				return nil
			}
		} else {
			// --- NEW: Single statement case: else statement ---
			p.nextToken() // Move to the start of the else statement
			elseStmt := p.parseSubStatement(subStatementIf)
			if elseStmt == nil {
				return nil
			}
			// Wrap the single statement in a BlockStatement
			stmt.Alternative = &BlockStatement{
				Token:               p.curToken,
				Statements:          []Statement{elseStmt},
				HoistedDeclarations: make(map[string]Expression),
			}
			// --- END NEW ---
		}
	}

	return stmt
}

// emptyRecoveryBlock stands in for a statement body the parser could not
// parse (it has reported why), so the enclosing statement survives into the
// tree for the checker.
func (p *Parser) emptyRecoveryBlock() *BlockStatement {
	return &BlockStatement{Token: p.curToken, HoistedDeclarations: make(map[string]Expression)}
}

func (p *Parser) parseExpressionStatement() *ExpressionStatement {
	stmt := &ExpressionStatement{Token: p.curToken}

	stmt.Expression = p.parseExpression(LOWEST)

	if stmt.Expression != nil && !isDeclarationLikeExpression(stmt.Expression) {
		p.consumeStatementEnd()
	} else if p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken()
	}

	return stmt
}

// consumeStatementEnd consumes the optional ';' that ends a statement whose
// last token is curToken. Automatic semicolon insertion (ECMA-262 12.10.1)
// only applies before '}', at the end of input, or when a line terminator
// precedes the next token, so `a b` or `{ 1 2 }` on one line is an error.
func (p *Parser) consumeStatementEnd() {
	if p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken()
		return
	}
	if p.peekTokenIs(lexer.RBRACE) || p.peekTokenIs(lexer.EOF) || p.peekToken.Line != p.curToken.Line || p.curTokenIs(lexer.SEMICOLON) {
		return
	}
	p.addErrorWithCode(p.peekToken, errors.TS1005, "';' expected.")
}

// isDeclarationLikeExpression reports whether an expression statement is
// really a declaration (function declarations are parsed as expression
// statements for hoisting), which needs no terminating semicolon.
func isDeclarationLikeExpression(expr Expression) bool {
	switch e := expr.(type) {
	case *FunctionLiteral:
		return e.Name != nil && !e.Parenthesized
	}
	return false
}

// unterminatedRegex is tsc's reScanSlashToken for a `/` in expression
// position that starts no complete regular expression: the literal runs to
// the first unbalanced `)`, `]` or `}` (or the end of the line), minus
// trailing whitespace and semicolons, and is reported as unterminated.
func (p *Parser) unterminatedRegex() Expression {
	if !p.tscDiagnostics || !p.canRecover() || p.source == nil || p.jsx ||
		(!p.curTokenIs(lexer.SLASH) && !p.curTokenIs(lexer.SLASH_ASSIGN)) || p.peekToken.Line != p.curToken.Line {
		return nil
	}
	src := p.source.Content
	start := p.curToken.StartPos
	if start < 0 || start >= len(src) || src[start] != '/' {
		return nil
	}
	end := start + 1
	inEscape, inClass := false, false
	for end < len(src) && src[end] != '\n' && src[end] != '\r' {
		ch := src[end]
		switch {
		case inEscape:
			inEscape = false
		case ch == '\\':
			inEscape = true
		case ch == '[':
			inClass = true
		case ch == ']' && inClass:
			inClass = false
		case ch == '/' && !inClass:
			return nil // terminated: not this case
		}
		end++
	}
	pos := start + 1
	classDepth, groupDepth := 0, 0
	inEscape, inQuantifier := false, false
scan:
	for pos < end {
		ch := src[pos]
		switch {
		case inEscape:
			inEscape = false
		case ch == '\\':
			inEscape = true
		case ch == '[':
			classDepth++
		case ch == ']' && classDepth > 0:
			classDepth--
		case classDepth > 0:
		case ch == '{':
			inQuantifier = true
		case ch == '}' && inQuantifier:
			inQuantifier = false
		case inQuantifier:
		case ch == '(':
			groupDepth++
		case ch == ')' && groupDepth > 0:
			groupDepth--
		case ch == ')' || ch == ']' || ch == '}':
			break scan
		}
		pos++
	}
	for pos-1 > start && (src[pos-1] == ' ' || src[pos-1] == '\t' || src[pos-1] == ';') {
		pos--
	}
	tok := p.curToken
	p.addErrorWithCode(tok, "TS1161", "Unterminated regular expression literal.")
	p.l.SetPosition(pos)
	p.peekToken = p.tokenPool.Take(p.l.NextToken())
	return &RegexLiteral{Token: tok, Pattern: src[start+1 : pos]}
}

// --- Expression Parsing (Pratt Parser) ---

func (p *Parser) parseExpression(precedence int) Expression {
	debugPrint("parseExpression(prec=%d): cur='%s' (%s)", precedence, p.curToken.Literal, p.curToken.Type)
	prefix := p.prefixParseFns[p.curToken.Type]
	if p.tscDiagnostics && statementOnlyKeyword(p.curToken.Type) {
		prefix = nil
	}
	if prefix == nil {
		if re := p.unterminatedRegex(); re != nil {
			return p.parseInfixContinuation(re, precedence)
		}
		p.noPrefixParseFnError(p.curToken.Type)
		// Like tsc: report, treat the operand as missing and keep parsing at the
		// offending token.
		if p.canRecover() && p.stepBackForMissing() {
			return p.parseInfixContinuation(p.missingExpression(), precedence)
		}
		return nil
	}
	yieldTok := p.curToken
	leftExp := prefix()
	// --- NIL CHECK AFTER PREFIX ---
	if leftExp == nil {
		debugPrint("parseExpression(prec=%d): prefix function for '%s' returned nil", precedence, p.curToken.Literal)
		return nil // Prefix parsing failed, propagate nil
	}
	if yieldTok.Type == lexer.YIELD {
		if _, ok := leftExp.(*YieldExpression); ok {
			// YieldExpression is an AssignmentExpression: it cannot be the
			// operand of a tighter operator (`void yield`, `a + yield b`), nor
			// the left operand of one (`yield\n* 1` is `(yield) * 1`).
			next := p.peekPrecedence()
			newlineUpdate := (p.peekTokenIs(lexer.INC) || p.peekTokenIs(lexer.DEC)) && p.peekToken.Line > p.curToken.Line
			if precedence > ASSIGNMENT || (next > COMMA && next > precedence && !newlineUpdate && !p.peekTokenIs(lexer.SEMICOLON)) {
				p.addError(yieldTok, "Yield expression not allowed in this context")
			}
		}
	}
	debugPrint("parseExpression(prec=%d): after prefix, leftExp=%T, cur='%s', peek='%s'", precedence, leftExp, p.curToken.Literal, p.peekToken.Literal)

	// An ArrowFunction is an AssignmentExpression, so like yield it cannot be
	// the operand of a tighter operator (`await async () => 0`, `!x => 0`).
	// LESSGREATER is also how a for-head is parsed, where an arrow is fine.
	if precedence > ASSIGNMENT && precedence != LESSGREATER && !p.tscDiagnostics {
		if arrow, ok := leftExp.(*ArrowFunctionLiteral); ok && !arrow.Parenthesized {
			p.addError(yieldTok, "Malformed arrow function parameter list")
		}
	}

	return p.parseInfixContinuation(leftExp, precedence)
}

// parseInfixContinuation runs the Pratt infix-climb loop over an already-parsed
// left operand: it keeps consuming infix operators whose precedence is above
// `precedence` and returns the combined expression. parseExpression is
// prefix-parse + this loop; callers that had to stop an expression early (the
// for-head, which parses at LESSGREATER so a following `in`/`of` is not eaten
// as an operator) use it to resume once the stop is no longer needed.
func (p *Parser) parseInfixContinuation(leftExp Expression, precedence int) Expression {
loop:
	for !p.peekTokenIs(lexer.SEMICOLON) && !p.curTokenIs(lexer.SEMICOLON) && precedence < p.peekPrecedence() {
		// ASI restricted production: [no LineTerminator here] before postfix ++/--
		// Per ECMAScript §12.9.3, if there is a LineTerminator between the left-hand
		// side expression and a ++ or -- token, the ++ or -- is NOT postfix.
		// A semicolon is automatically inserted before it.
		if (p.peekToken.Type == lexer.INC || p.peekToken.Type == lexer.DEC) && p.peekToken.Line > p.curToken.Line {
			break
		}
		// tsc applies at most one postfix ++/-- (parsePostfixExpressionOrHigher):
		// in `a++ ++` the second one starts the next statement.
		// Nor is a postfix expression the object of a member access or call:
		// in `a--.x` the `.` starts the next statement.
		if p.tscDiagnostics {
			switch p.peekToken.Type {
			case lexer.INC, lexer.DEC, lexer.DOT, lexer.LBRACKET, lexer.LPAREN, lexer.OPTIONAL_CHAINING:
				if u, ok := leftExp.(*UpdateExpression); ok && !u.Prefix {
					break loop
				}
			}
		}
		// tsc returns an arrow function as a whole AssignmentExpression: in
		// `() => {} || a` the `||` starts the next statement; only a comma
		// can continue the expression, also around an assignment whose
		// right side it ends. (A parenthesized arrow ends at its ')' and is
		// an ordinary operand.)
		if p.tscDiagnostics && p.arrowEnd == p.curToken.EndPos+1 && !p.peekTokenIs(lexer.COMMA) {
			break
		}
		// tsc assigns only to a LeftHandSideExpression: after `a + b` or
		// `await x` an `=` ends the expression (';' expected there).
		if p.tscDiagnostics && assignmentTokens[p.peekToken.Type] && !tscIsLeftHandSide(leftExp) {
			break
		}
		// TypeScript's non-null assertion `x!` likewise needs no line break
		// before the `!`; otherwise the `!` starts the next statement.
		if p.peekToken.Type == lexer.BANG && p.peekToken.Line > p.curToken.Line {
			break
		}
		// `as` / `satisfies` are operators only on the same line as their
		// operand: after a line break they begin a new statement (ASI).
		if (p.peekToken.Type == lexer.AS || p.peekToken.Type == lexer.SATISFIES) && p.peekToken.Line > p.curToken.Line {
			break
		}

		// An (unparenthesized) ArrowFunction is not a MemberExpression or
		// LeftHandSideExpression, so `.`, `?.`, `[`, `(`, and tagged templates
		// cannot continue it directly - real engines reject `(x) => {}[0]`
		// even with no line terminator in between (paserati#292, found via a
		// computed class field whose arrow-function initializer, with no
		// trailing semicolon, was followed by another computed member:
		// `[k1] = (x) => {}\n[k2]() {}` - without this check the Pratt climb
		// happily kept consuming `[k2]` and `()` as if they were postfix
		// operators on the arrow function, swallowing the next class member).
		// `((x) => {})[0]` is fine - parseGroupedExpression marks that case
		// Parenthesized.
		if arrow, ok := leftExp.(*ArrowFunctionLiteral); ok && !arrow.Parenthesized {
			switch p.peekToken.Type {
			case lexer.DOT, lexer.OPTIONAL_CHAINING, lexer.LBRACKET, lexer.LPAREN, lexer.TEMPLATE_START:
				return leftExp
			}
		}

		infix := p.infixParseFns[p.peekToken.Type]
		if infix == nil {
			debugPrint("parseExpression(prec=%d): no infix for peek='%s', returning leftExp=%T", precedence, leftExp, p.peekToken.Literal, leftExp)
			return leftExp
		}

		if debugParser {
			debugPrint("parseExpression(prec=%d): found infix for peek='%s' (%s), precedence=%d", precedence, p.peekToken.Literal, p.peekToken.Type, p.peekPrecedence())
		}
		p.nextToken()
		debugPrint("parseExpression(prec=%d): after infix nextToken(), cur='%s' (%s)", precedence, p.curToken.Literal, p.curToken.Type)

		leftExp = infix(leftExp)
		// --- NIL CHECK AFTER INFIX ---
		if leftExp == nil {
			// This shouldn't happen if infix functions correctly handle their errors,
			// but check defensively.
			debugPrint("parseExpression(prec=%d): infix function returned nil", precedence)
			return nil
		}
		debugPrint("parseExpression(prec=%d): after infix call, leftExp=%T, cur='%s', peek='%s'", precedence, leftExp, p.curToken.Literal, p.peekToken.Literal)
	}

	debugPrint("parseExpression(prec=%d): loop end, returning leftExp=%T", precedence, leftExp)
	return leftExp
}

// -- Prefix Parse Functions --

func (p *Parser) parseIdentifier() Expression {
	ident := p.arena.NewIdentifier()
	ident.Token = p.curToken
	ident.Value = p.curToken.Literal
	debugPrint("parseIdentifier (VALUE context): cur='%s', peek='%s' (%s)", p.curToken.Literal, p.peekToken.Literal, p.peekToken.Type)

	// Check ONLY for shorthand arrow function `ident => body` in VALUE context
	if p.peekTokenIs(lexer.ARROW) {
		debugPrint("parseIdentifier (VALUE context): Found '=>' after identifier '%s'", ident.Value)
		p.nextToken() // Consume the identifier token (which is curToken)
		debugPrint("parseIdentifier (VALUE context): Consumed IDENT, cur is now '%s' (%s)", p.curToken.Literal, p.curToken.Type)
		param := &Parameter{
			Token:          ident.Token,
			Name:           ident,
			TypeAnnotation: nil, // No type annotation in this shorthand syntax
		}
		// parseArrowFunctionBodyAndFinish expects curToken to be '=>'
		return p.parseArrowFunctionBodyAndFinish(ident.Token, nil, []*Parameter{param}, nil, nil, false)
	}

	debugPrint("parseIdentifier (VALUE context): Just identifier '%s', returning.", ident.Value)
	return ident
}
func (p *Parser) parseNumberLiteral() Expression {
	lit := p.arena.NewNumberLiteral()
	lit.Token = p.curToken

	rawLiteral := p.curToken.Literal
	base := 10
	prefixLen := 0

	isFloat := false

	// Determine base and prefix length
	if strings.HasPrefix(rawLiteral, "0x") || strings.HasPrefix(rawLiteral, "0X") {
		base = 16
		prefixLen = 2
	} else if strings.HasPrefix(rawLiteral, "0b") || strings.HasPrefix(rawLiteral, "0B") {
		base = 2
		prefixLen = 2
	} else if strings.HasPrefix(rawLiteral, "0o") || strings.HasPrefix(rawLiteral, "0O") {
		base = 8
		prefixLen = 2
	} else if len(rawLiteral) > 1 && rawLiteral[0] == '0' && rawLiteral[1] >= '0' && rawLiteral[1] <= '7' {
		// Handle legacy octal (e.g., 0777 = 511 in octal)
		// If the number contains 8 or 9, it's decimal (e.g., 079 = 79)
		isLegacyOctal := true
		for i := 1; i < len(rawLiteral); i++ {
			if rawLiteral[i] == '8' || rawLiteral[i] == '9' {
				isLegacyOctal = false
				break
			}
			// Skip underscores
			if rawLiteral[i] == '_' {
				continue
			}
			// Non-octal digit stops the check
			if rawLiteral[i] < '0' || rawLiteral[i] > '7' {
				break
			}
		}
		if isLegacyOctal {
			// Strict mode rejection happens in checkLegacyOctal.
			base = 8
			prefixLen = 0 // No prefix to strip - the 0 is part of the number but strconv handles it
		}
	}

	// Clean the literal: remove prefix and separators
	numberPart := rawLiteral[prefixLen:]
	cleanedLiteral := strings.ReplaceAll(numberPart, "_", "")

	// Check if it looks like a float (contains ., e, or E) - only relevant for base 10
	if base == 10 && (strings.Contains(cleanedLiteral, ".") || strings.ContainsAny(cleanedLiteral, "eE")) {
		isFloat = true
	}

	// Attempt to parse
	if isFloat {
		value, err := strconv.ParseFloat(cleanedLiteral, 64)
		if err != nil {
			// Check if it's an overflow - Go returns +Inf/-Inf with a range error
			// JavaScript represents overflows as Infinity, so this is valid
			if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
				// Accept the Inf value - this is valid JavaScript behavior
				lit.Value = value
			} else {
				// This suggests the lexer allowed an invalid float format (e.g., "1.2.3", "1e-e")
				msg := fmt.Sprintf("could not parse %q as float64: %v", rawLiteral, err)
				p.addError(p.curToken, msg)
				return nil
			}
		} else {
			lit.Value = value
		}
	} else {
		// Parse as integer first
		value, err := strconv.ParseInt(cleanedLiteral, base, 64)
		if err != nil {
			// Check if it's an overflow - for very large integers, fall back to float64 parsing
			// JavaScript numbers are IEEE 754 doubles, so this is the correct behavior
			if numErr, ok := err.(*strconv.NumError); ok && numErr.Err == strconv.ErrRange {
				var floatVal float64
				var floatErr error
				if base == 10 {
					floatVal, floatErr = strconv.ParseFloat(cleanedLiteral, 64)
				} else if n, ok := new(big.Int).SetString(cleanedLiteral, base); ok {
					// 0b/0o/0x: the exact integer, rounded to the nearest
					// double (Infinity past the range). ParseFloat would read
					// binary and octal digits as decimal.
					floatVal, _ = new(big.Float).SetInt(n).Float64()
				} else {
					floatErr = fmt.Errorf("invalid base-%d digits", base)
				}
				if floatErr != nil {
					msg := fmt.Sprintf("could not parse %q as number: %v", rawLiteral, floatErr)
					p.addError(p.curToken, msg)
					return nil
				}
				lit.Value = floatVal
			} else {
				// This suggests the lexer allowed invalid digits for the base or invalid format
				msg := fmt.Sprintf("could not parse %q as int (base %d): %v", rawLiteral, base, err)
				p.addError(p.curToken, msg)
				return nil
			}
		} else {
			// Store as float64 in the AST for simplicity/consistency
			lit.Value = float64(value)
		}
	}

	return lit
}

func (p *Parser) parseBigIntLiteral() Expression {
	lit := &BigIntLiteral{Token: p.curToken}

	rawLiteral := p.curToken.Literal

	// Remove the 'n' suffix to get the numeric part
	if !strings.HasSuffix(rawLiteral, "n") {
		msg := fmt.Sprintf("BigInt literal %q must end with 'n'", rawLiteral)
		p.addError(p.curToken, msg)
		return nil
	}

	// Extract numeric part (without 'n')
	numericPart := rawLiteral[:len(rawLiteral)-1]

	// Remove separators and validate format
	cleanedLiteral := strings.ReplaceAll(numericPart, "_", "")

	// BigInt can't be float, so we don't allow dots or scientific notation
	// We need to be careful not to reject valid hexadecimal digits like 'e' and 'f'
	if strings.Contains(cleanedLiteral, ".") {
		msg := fmt.Sprintf("BigInt literal %q cannot contain decimal point", rawLiteral)
		p.addError(p.curToken, msg)
		return nil
	}
	// Check for scientific notation patterns (e.g., "1e10", "1e+5", "1e-3")
	// But allow single 'e' or 'E' that might be part of hexadecimal digits
	if strings.Contains(cleanedLiteral, "e+") || strings.Contains(cleanedLiteral, "e-") ||
		strings.Contains(cleanedLiteral, "E+") || strings.Contains(cleanedLiteral, "E-") {
		msg := fmt.Sprintf("BigInt literal %q cannot contain scientific notation", rawLiteral)
		p.addError(p.curToken, msg)
		return nil
	}

	// Store the cleaned numeric part
	lit.Value = cleanedLiteral

	return lit
}

// parseNegativeLiteralType parses negative numeric literal types like -1 or -2.5 in type position.
func (p *Parser) parseNegativeLiteralType() Expression {
	minusToken := p.curToken
	p.nextToken()
	if p.curToken.Type == lexer.BIGINT {
		// `-1n`: a negative bigint literal type.
		if big, ok := p.parseBigIntLiteral().(*BigIntLiteral); ok && big != nil {
			return &PrefixExpression{Token: minusToken, Operator: "-", Right: big}
		}
		return nil
	}
	if p.curToken.Type != lexer.NUMBER {
		p.addError(p.curToken, fmt.Sprintf("expected number after '-' in type, got %s", p.curToken.Type))
		return nil
	}
	inner := p.parseNumberLiteral()
	if inner == nil {
		return nil
	}
	numLit, ok := inner.(*NumberLiteral)
	if !ok {
		return nil
	}
	// Return a PrefixExpression representing the negation so the checker/resolver
	// sees it as a negative literal type (PrefixExpr with operator "-").
	return &PrefixExpression{
		Token:    minusToken,
		Operator: "-",
		Right:    numLit,
	}
}

func (p *Parser) parseStringLiteral() Expression {
	lit := p.arena.NewStringLiteral()
	lit.Token = p.curToken
	lit.Value = p.curToken.Literal
	lit.HasEscape = p.curToken.HasEscape
	return lit
}

// parseUntaggedTemplateLiteral parses a template literal in expression
// position. Only tagged templates may contain NotEscapeSequences (their
// cooked value is undefined); anywhere else they are early SyntaxErrors.
func (p *Parser) parseUntaggedTemplateLiteral() Expression {
	startTok := p.curToken
	expr := p.parseTemplateLiteral()
	if tl, ok := expr.(*TemplateLiteral); ok {
		for _, part := range tl.Parts {
			if sp, ok := part.(*TemplateStringPart); ok && sp.CookedIsUndefined {
				if len(tl.EscapeDiags) > 0 {
					p.reportTokenDiags(tl.EscapeDiags)
				} else {
					p.addError(startTok, "Invalid escape sequence in template literal.")
				}
				return expr
			}
		}
	}
	return expr
}

// parseTemplateLiteral parses template literals with interpolations
// Expects current token to be TEMPLATE_START (`), processes tokens in sequence,
// ends with TEMPLATE_END (`). Always maintains string/expression alternation.
func (p *Parser) parseTemplateLiteral() Expression {
	debugPrint("parseTemplateLiteral: START - cur='%s' (%s), peek='%s' (%s)", p.curToken.Literal, p.curToken.Type, p.peekToken.Literal, p.peekToken.Type)
	lit := &TemplateLiteral{Token: p.curToken} // TEMPLATE_START token
	lit.Parts = []Node{}

	// Consume the opening backtick
	p.nextToken()
	debugPrint("parseTemplateLiteral: after consuming TEMPLATE_START - cur='%s' (%s), peek='%s' (%s)", p.curToken.Literal, p.curToken.Type, p.peekToken.Literal, p.peekToken.Type)

	// Always start with a string part (can be empty)
	expectingString := true

	for !p.curTokenIs(lexer.TEMPLATE_END) && !p.curTokenIs(lexer.EOF) {
		if p.curTokenIs(lexer.TEMPLATE_STRING) {
			if !expectingString {
				p.addError(p.curToken, "unexpected string in template literal")
				return nil
			}
			// String part of the template (include both cooked and raw values)
			stringPart := &TemplateStringPart{
				Value:             p.curToken.Literal,
				Raw:               p.curToken.RawLiteral,
				CookedIsUndefined: p.curToken.CookedIsUndefined,
			}
			lit.Parts = append(lit.Parts, stringPart)
			lit.EscapeDiags = append(lit.EscapeDiags, p.curToken.TemplateDiags...)
			expectingString = false
			p.nextToken()
		} else if p.curTokenIs(lexer.TEMPLATE_INTERPOLATION) {
			// If we were expecting a string but got interpolation, add empty string
			if expectingString {
				emptyString := &TemplateStringPart{Value: "", Raw: "", CookedIsUndefined: false}
				lit.Parts = append(lit.Parts, emptyString)
			}

			p.nextToken() // Move past ${

			// Parse the expression inside the interpolation
			expr := p.parseExpression(LOWEST)
			if expr == nil {
				p.addError(p.curToken, "failed to parse expression in template interpolation")
				return nil
			}
			lit.Parts = append(lit.Parts, expr)

			// Expect closing brace }
			if !p.expectPeek(lexer.RBRACE) {
				if p.tscDiagnostics && p.canRecover() {
					// tsc's parseTemplateSpan: the missing '}' is reported
					// and the template ends here with what was parsed.
					return lit
				}
				p.addError(p.curToken, "expected '}' to close template interpolation")
				return nil
			}
			p.nextToken()          // Move past }
			expectingString = true // After expression, we expect a string
		} else if p.curTokenIs(lexer.ILLEGAL) && len(p.curToken.Diags) > 0 {
			// Unterminated template: the scanner already reported it (TS1160).
			// Like tsc, treat the template as ending here.
			if expectingString {
				lit.Parts = append(lit.Parts, &TemplateStringPart{Value: "", Raw: "", CookedIsUndefined: false})
			}
			return lit
		} else {
			// Unexpected token
			p.addError(p.curToken, fmt.Sprintf("unexpected token in template literal: %s", p.curToken.Type))
			return nil
		}
	}

	if !p.curTokenIs(lexer.TEMPLATE_END) {
		p.addError(p.curToken, "unterminated template literal, expected closing backtick")
		return nil
	}

	// If we were expecting a string at the end, add empty string
	if expectingString {
		emptyString := &TemplateStringPart{Value: "", Raw: "", CookedIsUndefined: false}
		lit.Parts = append(lit.Parts, emptyString)
	}

	// Don't consume the closing backtick here - let the caller handle it
	return lit
}

func (p *Parser) parseBooleanLiteral() Expression {
	lit := p.arena.NewBooleanLiteral()
	lit.Token = p.curToken
	lit.Value = p.curTokenIs(lexer.TRUE)
	return lit
}

func (p *Parser) parseNullLiteral() Expression {
	return &NullLiteral{Token: p.curToken}
}

func (p *Parser) parseUndefinedLiteral() Expression {
	return &UndefinedLiteral{Token: p.curToken}
}

func (p *Parser) parseRegexLiteral() Expression {
	// Parse pattern and flags from the token literal /pattern/flags
	literal := p.curToken.Literal

	// Extract pattern and flags from the literal
	// The literal format is "/pattern/flags"
	if len(literal) < 2 || literal[0] != '/' {
		p.addError(p.curToken, fmt.Sprintf("Invalid regex literal format: %s", literal))
		return nil
	}

	// Find the closing slash
	lastSlash := -1
	for i := len(literal) - 1; i >= 1; i-- {
		if literal[i] == '/' {
			lastSlash = i
			break
		}
	}

	if lastSlash == -1 || lastSlash == 1 {
		p.addError(p.curToken, fmt.Sprintf("Invalid regex literal format: %s", literal))
		return nil
	}

	pattern := literal[1:lastSlash] // Extract pattern between slashes
	flags := literal[lastSlash+1:]  // Extract flags after last slash

	// The pattern and flags are early errors: an invalid literal is a
	// SyntaxError when the script is parsed, not when it is evaluated.
	if p.tscDiagnostics && p.target != 0 {
		p.checkRegexFlagTargets(literal, lastSlash)
	}
	if p.tscDiagnostics {
		// tsc's scanner reports only the specific diagnostics below; it has
		// no equivalent of the engine's pattern validation.
		p.checkRegexScannerDiags(literal, lastSlash, flags)
	} else if err := jsregex.Validate(pattern, flags); err != nil {
		p.addError(p.curToken, "SyntaxError: "+err.Error())
		return nil
	}

	return &RegexLiteral{
		Token:   p.curToken,
		Pattern: pattern,
		Flags:   flags,
	}
}

// regexFlagTargets is the first --target (as a year) supporting each flag,
// with tsc's name for it.
var regexFlagTargets = map[rune]struct {
	year int
	name string
}{
	'd': {2022, "es2022"},
	's': {2018, "es2018"},
	'u': {2015, "es6"},
	'v': {2024, "es2024"},
	'y': {2015, "es6"},
}

// checkRegexFlagTargets reports TS1501 for each flag of a regex literal that
// the --target does not support, at the flag.
func (p *Parser) checkRegexFlagTargets(literal string, lastSlash int) {
	tok := p.curToken
	col := tok.Column + len(utf16.Encode([]rune(literal[:lastSlash+1])))
	for i, ch := range literal[lastSlash+1:] {
		ft, ok := regexFlagTargets[ch]
		if ok && p.target < ft.year {
			at := &lexer.Token{Line: tok.Line, Column: col + i, StartPos: tok.StartPos + lastSlash + 1 + i, EndPos: tok.StartPos + lastSlash + 2 + i}
			p.addErrorWithCode(at, "TS1501", "This regular expression flag is only available when targeting '"+ft.name+"' or later.")
		}
	}
}

func (p *Parser) parseThisExpression() Expression {
	return &ThisExpression{Token: p.curToken}
}

func (p *Parser) parseSuperExpression() Expression {
	if p.disallowSuper {
		p.addError(p.curToken, "SyntaxError: 'super' keyword unexpected here")
		return nil
	}
	if p.superPropertyDepth == 0 && (p.peekTokenIs(lexer.DOT) || p.peekTokenIs(lexer.LBRACKET)) {
		if p.tscDiagnostics {
			// tsc's checkSuperExpression: no class or object-literal member
			// encloses this super property access.
			p.addSemanticErrorWithCode(p.curToken, "TS2660", "'super' can only be referenced in members of derived classes or object literal expressions.")
		} else {
			p.addError(p.curToken, "SyntaxError: 'super' keyword unexpected here")
		}
	}
	return &SuperExpression{Token: p.curToken}
}

func (p *Parser) parseNewExpression() Expression {
	newToken := p.curToken // Save the 'new' token

	// Check if this is new.target
	if p.peekTokenIs(lexer.DOT) {
		p.nextToken() // Move to '.'
		if p.peekTokenIs(lexer.IDENT) && p.peekToken.Literal == "target" {
			p.nextToken() // Move to 'target'
			// Neither `new` nor `target` may be spelled with escapes: a
			// token whose source span is longer than its text had some.
			if newToken.EndPos-newToken.StartPos != len("new") || p.curToken.EndPos-p.curToken.StartPos != len("target") {
				p.addError(newToken, "SyntaxError: Keyword must not contain escaped characters")
			}
			if p.tscDiagnostics {
				if p.tscNewTargetBad {
					p.addSemanticErrorWithCode(newToken, "TS17013", "Meta-property 'new.target' is only allowed in the body of a function declaration, function expression, or constructor.")
				}
			} else if p.newTargetDepth == 0 {
				p.addError(newToken, "SyntaxError: new.target expression is not allowed here")
			}
			return &NewTargetExpression{Token: newToken}
		} else {
			// Error: new. followed by something other than 'target'
			p.addError(p.peekToken, "expected 'target' after 'new.'")
			return nil
		}
	}

	// Regular new expression
	ne := &NewExpression{Token: newToken}
	if p.tscDiagnostics && p.peekTokenIs(lexer.LT) {
		// tsc's parseMemberExpressionOrHigher has no type assertion: the
		// callee is missing, and `<T>Foo()` parses on as it would anyway.
		p.addErrorWithCode(p.peekToken, errors.TS1109, "Expression expected.")
	}

	// Move to the next token (constructor identifier/expression)
	p.nextToken()
	startsWithImport := p.curTokenIs(lexer.IMPORT)

	// Parse the constructor expression (identifier, member expression, etc.)
	ne.Constructor = p.parseExpression(CALL)

	// An ImportCall is not a MemberExpression, so `new import(...)` (and
	// `new import.defer(...)`/`new import.source(...)`) is a SyntaxError;
	// `new import.meta` and `new (import(...))` are fine.
	if startsWithImport && isImportCall(leftmostOperand(ne.Constructor)) {
		p.addError(newToken, "SyntaxError: import() cannot be used with 'new'")
	}

	// Check for tagged template: new tag`template` -> new (tag`template`)
	// Tagged templates should be part of the constructor, not the arguments
	for p.peekTokenIs(lexer.TEMPLATE_START) || (ne.Constructor != nil && isTaggedTemplate(ne.Constructor) && (p.peekTokenIs(lexer.DOT) || p.peekTokenIs(lexer.LBRACKET))) {
		if !p.peekTokenIs(lexer.TEMPLATE_START) {
			// Member accesses after the template still belong to the callee:
			// new tag`x`.member() is new (tag`x`.member)().
			infix := p.infixParseFns[p.peekToken.Type]
			p.nextToken()
			ne.Constructor = infix(ne.Constructor)
			if ne.Constructor == nil {
				return nil
			}
			continue
		}
		p.nextToken() // Move to template start (curToken is now TEMPLATE_START)
		template := p.parseTemplateLiteral()
		if template == nil {
			return nil
		}
		ne.Constructor = &TaggedTemplateExpression{
			Token:    p.curToken,
			Tag:      ne.Constructor,
			Template: template.(*TemplateLiteral),
		}
		// After parseTemplateLiteral, curToken is TEMPLATE_END
		// Don't advance - the checks below use peekToken
	}

	// Try to parse type arguments (e.g., new Container<string>)
	ne.TypeArguments = p.tryParseTypeArguments()

	// Check if there are arguments (parentheses)
	if p.peekTokenIs(lexer.LPAREN) {
		p.nextToken() // Move to '('
		ne.Arguments = p.parseExpressionList(lexer.RPAREN)
	} else {
		// No arguments provided (e.g., "new Date")
		ne.Arguments = []Expression{}
	}

	return ne
}

// isTaggedTemplate reports whether a new expression's callee so far ends in
// a tagged template, possibly followed by member accesses.
func isTaggedTemplate(e Expression) bool {
	for {
		switch x := e.(type) {
		case *TaggedTemplateExpression:
			return true
		case *MemberExpression:
			e = x.Object
		case *IndexExpression:
			e = x.Left
		default:
			return false
		}
	}
}

func (p *Parser) parseImportMetaExpression() Expression {
	importToken := p.curToken // Save the 'import' token

	// Check if this is import.meta or import.defer(...)
	if p.peekTokenIs(lexer.DOT) {
		p.nextToken() // Move to '.'
		if p.peekTokenIs(lexer.IDENT) && p.peekToken.Literal == "meta" {
			p.nextToken() // Move to 'meta'
			if p.curToken.HasEscape {
				p.addError(p.curToken, "Keyword must not contain escaped characters")
			}
			if p.disallowModuleSyntax {
				p.addError(importToken, "SyntaxError: 'import.meta' is only valid in module code")
			}
			p.usesImportMeta = true
			return &ImportMetaExpression{Token: importToken}
		} else if p.peekTokenIs(lexer.IDENT) && (p.peekToken.Literal == "defer" || p.peekToken.Literal == "source") {
			importPhase := p.peekToken.Literal
			p.nextToken() // Move to 'defer' or 'source'
			// import.defer(...) / import.source(...) are ImportCalls, valid
			// in Script and eval code like import(...).

			// Expect LPAREN after defer/source
			if !p.expectPeek(lexer.LPAREN) {
				p.addError(p.curToken, "expected '(' after 'import."+importPhase+"'")
				return nil
			}

			// Parse the argument list (should be exactly one expression)
			args := p.parseExpressionList(lexer.RPAREN)

			// import.defer() and import.source() require exactly one argument
			if len(args) == 0 {
				p.addError(importToken, "import."+importPhase+"() requires a module specifier argument")
				return nil
			}
			if len(args) > 1 {
				p.addError(importToken, "import."+importPhase+"() expects exactly one argument")
				return nil
			}
			if _, isSpread := args[0].(*SpreadElement); isSpread {
				p.addError(importToken, "SyntaxError: spread is not allowed in import."+importPhase+"()")
				return nil
			}

			// Both defer and source use the same AST node for now (deferred import)
			// They have similar semantics - loading modules in a deferred manner
			return &DeferredImportExpression{
				Token:  importToken,
				Source: args[0],
				Phase:  importPhase,
			}
		} else {
			// tsc parses `import.<name>` for any identifier name and the checker
			// reports TS17012 on the name.
			if p.isIdentifierNameToken(p.peekToken) {
				p.nextToken()
				p.addSemanticErrorWithCode(p.curToken, "TS17012", "'"+p.curToken.Literal+"' is not a valid meta-property for keyword 'import'. Did you mean 'meta'?")
				return &ImportMetaExpression{Token: importToken}
			}
			p.addErrorWithCode(p.peekToken, errors.TS1003, "Identifier expected.")
			return nil
		}
	}

	// Check if this is dynamic import: import(specifier) or import(specifier, options)
	if p.peekTokenIs(lexer.LPAREN) {
		p.nextToken() // Now curToken is LPAREN

		// Parse according to spec grammar:
		// import ( AssignmentExpression ,opt )
		// import ( AssignmentExpression , AssignmentExpression ,opt )

		// tsc parses the call's arguments like any other call and leaves the
		// count, spread and attribute errors to the checker.
		if p.tscDiagnostics {
			return p.parseImportCallLoose(importToken)
		}

		// Check if we have an empty argument list: import()
		if p.peekTokenIs(lexer.RPAREN) {
			p.nextToken() // consume )
			p.addError(importToken, "import() requires a module specifier argument")
			return nil
		}

		// Parse first argument (specifier) as AssignmentExpression
		// Use ARG_SEPARATOR precedence to allow assignment but stop at commas
		p.nextToken() // advance to first argument
		if p.curTokenIs(lexer.SPREAD) {
			p.addError(p.curToken, "SyntaxError: spread is not allowed in import()")
		}
		specifier := p.parseExpression(ARG_SEPARATOR)
		if specifier == nil {
			p.addError(p.curToken, "import() requires a module specifier argument")
			return nil
		}

		var options Expression

		// Check for optional comma and second argument
		if p.peekTokenIs(lexer.COMMA) {
			p.nextToken() // consume comma

			// Check if there's a second argument (not just trailing comma)
			if !p.peekTokenIs(lexer.RPAREN) {
				p.nextToken()
				if p.curTokenIs(lexer.SPREAD) {
					p.addError(p.curToken, "SyntaxError: spread is not allowed in import()")
				}
				options = p.parseExpression(ARG_SEPARATOR)
				if options == nil {
					p.addError(p.curToken, "invalid import options expression")
					return nil
				}

				// Allow optional trailing comma after second argument
				if p.peekTokenIs(lexer.COMMA) {
					p.nextToken()
				}
			}
		}

		if !p.expectPeek(lexer.RPAREN) {
			return nil
		}

		return &DynamicImportExpression{
			Token:   importToken,
			Source:  specifier,
			Options: options,
		}
	}

	// If not import.meta, import.defer(), or import(), this is an error
	p.addError(p.curToken, "unexpected 'import' in expression context (expected import.meta, import.defer(), or import())")
	return nil
}

func (p *Parser) parseFunctionLiteral(isAsync bool) Expression {
	// A plain function's parameters, like its body, cannot use super
	// properties, whatever encloses it.
	savedSuperProp := p.superPropertyDepth
	p.superPropertyDepth = 0
	defer func() { p.superPropertyDepth = savedSuperProp }()
	lit := &FunctionLiteral{Token: p.curToken}
	lit.IsAsync = isAsync // Set BEFORE parsing body so context tracking works
	isDeclaration := p.parsingFunctionDeclaration
	p.parsingFunctionDeclaration = false

	// Check for generator syntax (function*)
	var asteriskTok *lexer.Token
	if p.peekTokenIs(lexer.ASTERISK) {
		p.nextToken() // Consume the '*'
		lit.IsGenerator = true
		asteriskTok = p.curToken
	}

	// Optional Function Name (can be IDENT or contextual keywords like yield, get, type, etc.)
	if p.peekTokenIs(lexer.IDENT) || p.peekTokenIs(lexer.YIELD) ||
		p.peekTokenIs(lexer.GET) || p.peekTokenIs(lexer.SET) ||
		p.peekTokenIs(lexer.THROW) || p.peekTokenIs(lexer.RETURN) ||
		p.peekTokenIs(lexer.LET) || p.peekTokenIs(lexer.AWAIT) ||
		p.peekTokenIs(lexer.TYPE) || p.peekTokenIs(lexer.FROM) ||
		p.peekTokenIs(lexer.OF) || p.peekTokenIs(lexer.AS) ||
		p.peekTokenIs(lexer.ASYNC) || p.peekTokenIs(lexer.STATIC) ||
		p.peekTokenIs(lexer.WITH) || p.peekTokenIs(lexer.SATISFIES) ||
		p.peekTokenIs(lexer.IS) || p.peekTokenIs(lexer.INFER) ||
		p.peekTokenIs(lexer.READONLY) || p.peekTokenIs(lexer.OVERRIDE) ||
		p.peekTokenIs(lexer.ABSTRACT) || p.peekTokenIs(lexer.KEYOF) {
		p.nextToken() // Consume name identifier/keyword
		// Create identifier from token (works for both IDENT and keywords)
		lit.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	}

	// Try to parse type parameters: function name<T, U>() or function<T, U>()
	lit.TypeParameters = p.tryParseTypeParameters()

	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Save and manage generator context BEFORE parsing parameters
	// Non-generator functions reset the context (even if nested in generators)
	// Generator functions increment the context
	// This is needed because yield/await can appear as identifiers in parameters of non-generator/non-async functions
	savedGeneratorContext := p.inGenerator
	if lit.IsGenerator {
		p.inGenerator++
		if debugParser {
			fmt.Printf("[PARSER] Entering generator context for parameters, inGenerator=%d\n", p.inGenerator)
		}
	} else {
		// Non-generator function resets generator context (per ECMAScript spec)
		p.inGenerator = 0
		if debugParser && savedGeneratorContext > 0 {
			fmt.Printf("[PARSER] Resetting generator context for non-generator function parameters (was %d)\n", savedGeneratorContext)
		}
	}

	// --- MODIFIED: Use parseFunctionParameters ---
	lit.Parameters, lit.RestParameter, _ = p.parseFunctionParameters(false) // No parameter properties in function literals
	if lit.Parameters == nil && lit.RestParameter == nil {
		p.inGenerator = savedGeneratorContext // Restore on error
		return nil
	} // Propagate error

	// Optional Return Type Annotation
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		p.nextToken() // Consume the token starting the type expression
		// --- MODIFIED: Use parseTypeExpression ---
		lit.ReturnTypeAnnotation = p.parseTypeExpression()
		if lit.ReturnTypeAnnotation == nil {
			p.inGenerator = savedGeneratorContext // Restore on error
			return nil
		} // Propagate parsing error
	} else {
		lit.ReturnTypeAnnotation = nil // No annotation provided
	}

	// Check if this is a function signature (ends with semicolon, or by ASI
	// at a line break, `}` or the end) or implementation (has body)
	if p.peekTokenIs(lexer.SEMICOLON) || (!p.peekTokenIs(lexer.LBRACE) &&
		(p.peekToken.Line > p.curToken.Line || p.peekTokenIs(lexer.RBRACE) || p.peekTokenIs(lexer.EOF))) {
		// This is a function signature, not an implementation - return FunctionSignature instead
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Consume semicolon
		}

		if asteriskTok != nil && p.tscDiagnostics {
			// checkGrammarForGenerator
			if p.inAmbientContext > 0 || p.ambientFile {
				p.addGrammarErrorWithCode(asteriskTok, "TS1221", "Generators are not allowed in an ambient context.")
			} else {
				p.addGrammarErrorWithCode(asteriskTok, "TS1222", "An overload signature cannot be declared as a generator.")
			}
		}
		if p.tscDiagnostics && p.canRecover() {
			// checkParameter: an initializer needs a body.
			for _, param := range lit.Parameters {
				if param != nil && param.DefaultValue != nil {
					p.addSemanticErrorWithCode(param.Token, "TS2371", "A parameter initializer is only allowed in a function or constructor implementation.")
				}
			}
		}
		sig := &FunctionSignature{
			Token:                lit.Token,
			Name:                 lit.Name,
			TypeParameters:       lit.TypeParameters,
			Parameters:           lit.Parameters,
			RestParameter:        lit.RestParameter,
			ReturnTypeAnnotation: lit.ReturnTypeAnnotation,
		}
		p.inGenerator = savedGeneratorContext // Restore for signature
		return sig
	}

	if isDeclaration && p.tscDiagnostics && !p.peekTokenIs(lexer.LBRACE) {
		// parseFunctionBlockOrSemicolon(…, Diagnostics._0_or_1_expected)
		p.addErrorWithCode(p.peekToken, "TS1144", "'{' or ';' expected.")
	}
	if !p.expectPeek(lexer.LBRACE) {
		p.inGenerator = savedGeneratorContext // Restore on error
		return nil
	}

	// Generator context is already set above, just continue with body parsing

	// Save and manage async function context when parsing body
	// Async functions increment the context (nested async functions are allowed)
	// Non-async functions track separately so await can be used as identifier
	savedAsyncContext := p.inAsyncFunction
	savedNonAsyncContext := p.inNonAsyncFunction
	if lit.IsAsync {
		p.inAsyncFunction++
		if debugParser {
			fmt.Printf("[PARSER] Entering async function context, inAsyncFunction=%d\n", p.inAsyncFunction)
		}
	} else {
		// Non-async function: track depth so await can be treated as identifier
		p.inNonAsyncFunction++
		if debugParser {
			fmt.Printf("[PARSER] Entering non-async function context, inNonAsyncFunction=%d\n", p.inNonAsyncFunction)
		}
	}

	// Save strict mode state before parsing body
	savedStrictMode := p.strictMode

	lit.Body = p.parseFunctionBody(lit.Parameters, lit.RestParameter, bodyFunction) // Includes directive prologue handling

	// Restore strict mode after parsing function body
	p.strictMode = savedStrictMode

	// Restore the saved generator context
	p.inGenerator = savedGeneratorContext
	if debugParser {
		fmt.Printf("[PARSER] Restored generator context to %d\n", p.inGenerator)
	}

	// Restore the saved async function context
	p.inAsyncFunction = savedAsyncContext
	p.inNonAsyncFunction = savedNonAsyncContext
	if debugParser {
		fmt.Printf("[PARSER] Restored async function context to %d\n", p.inAsyncFunction)
	}

	// Transform function if it has destructuring parameters
	lit = p.transformFunctionWithDestructuring(lit)

	return lit
}

// --- NEW: Parse function signature (overload declaration without body) ---
func (p *Parser) parseFunctionSignature() *FunctionSignature {
	return p.parseFunctionSignatureInternal(false)
}

func (p *Parser) parseFunctionSignatureAllowOmittedReturn() *FunctionSignature {
	return p.parseFunctionSignatureInternal(true)
}

func (p *Parser) parseFunctionSignatureInternal(allowOmittedReturn bool) *FunctionSignature {
	sig := &FunctionSignature{Token: p.curToken} // 'function' token

	// Function name is required for overloads (an identifier, or a contextual
	// keyword such as `as`/`type`/`of` used as one)
	var nameIdent *Identifier
	if p.peekIsIdentifierLike() || p.peekTokenIs(lexer.UNDEFINED) || p.peekTokenIs(lexer.YIELD) || p.peekTokenIs(lexer.AWAIT) || p.peekTokenIs(lexer.LET) {
		p.nextToken()
		nameIdent = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	} else {
		p.peekError(lexer.IDENT)
		return nil
	}
	sig.Name = nameIdent

	sig.TypeParameters = p.tryParseTypeParameters()

	if !p.expectPeek(lexer.LPAREN) {
		msg := fmt.Sprintf("expected '(' after function name, got %s", p.peekToken.Type)
		p.addError(p.peekToken, msg)
		return nil
	}

	// Parse parameters
	sig.Parameters, sig.RestParameter, _ = p.parseFunctionParameters(false) // No parameter properties in function type signatures
	if sig.Parameters == nil && sig.RestParameter == nil {
		return nil
	}

	// Return type annotation is required for overload signatures
	if !p.peekTokenIs(lexer.COLON) {
		if !allowOmittedReturn {
			msg := "function overload signatures must have return type annotations"
			p.addError(p.curToken, msg)
			return nil
		}

		// Ambient declarations may omit return annotations. The checker treats
		// nil return annotations on declare signatures as any.
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken()
		}
		sig.HasBody = p.peekTokenIs(lexer.LBRACE)
		return sig
	}

	p.nextToken() // Consume ':'
	p.nextToken() // Consume the token starting the type expression
	sig.ReturnTypeAnnotation = p.parseTypeExpression()
	if sig.ReturnTypeAnnotation == nil {
		return nil
	}

	// Expect semicolon to end the signature
	if p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken() // Consume semicolon
	}

	return sig
}

// --- MODIFIED: parseFunctionParameters to handle Parameter struct & types ---
// Returns ([]*Parameter, *RestParameter)
//
// cur is the opening '(' on entry and the closing ')' on exit. Like tsc, the list
// is parsed permissively: parameter modifiers, a `this` parameter anywhere and a
// rest parameter that is not last are accepted here, and reported as the
// checker/grammar diagnostics tsc gives for them.
func (p *Parser) parseFunctionParameters(allowParameterProperties bool) ([]*Parameter, *RestParameter, error) {
	if p.jsFile && !p.jsdocSub {
		params, rest, err := p.parseFunctionParametersNoDoc(allowParameterProperties)
		p.applyJSDocToParams(params, rest)
		return params, rest, err
	}
	return p.parseFunctionParametersNoDoc(allowParameterProperties)
}

func (p *Parser) parseFunctionParametersNoDoc(allowParameterProperties bool) ([]*Parameter, *RestParameter, error) {
	if p.canRecover() {
		return p.parseParameterListRecover(allowParameterProperties)
	}
	parameters := []*Parameter{}
	var restParam *RestParameter

	// Check for empty parameter list: function() { ... }
	if p.peekTokenIs(lexer.RPAREN) {
		p.nextToken() // Consume ')'
		return parameters, nil, nil
	}

	for first := true; ; first = false {
		p.nextToken() // Consume '(' or ',' to get to the next parameter

		// Parameter decorators: @dec x (tsc parses them anywhere and its checker
		// decides where they are valid).
		var paramDecorators []*Decorator
		if p.curTokenIs(lexer.AT) {
			paramDecorators = p.parseDecoratorList()
		}

		// Rest parameter
		if p.curTokenIs(lexer.SPREAD) {
			rest := p.parseRestParameter()
			if rest == nil {
				return nil, nil, fmt.Errorf("failed to parse rest parameter")
			}
			restParam = rest
			if p.peekTokenIs(lexer.COMMA) && p.canRecover() {
				// A rest parameter must be last (checker grammar error TS1014); keep
				// parsing the parameters after it.
				p.addGrammarErrorWithCode(rest.Token, "TS1014", "A rest parameter must be last in a parameter list.")
				p.nextToken() // ','
				if p.peekTokenIs(lexer.RPAREN) {
					p.nextToken()
					return parameters, restParam, nil
				}
				goto nextParam
			}
			if !p.expectPeek(lexer.RPAREN) {
				return nil, nil, fmt.Errorf("expected closing parenthesis after rest parameter")
			}
			return parameters, restParam, nil
		}

		{
			param, err := p.parseOneParameter(allowParameterProperties, first, paramDecorators)
			if err != nil {
				return nil, nil, err
			}
			parameters = append(parameters, param)
		}

		if !p.peekTokenIs(lexer.COMMA) {
			break
		}
		p.nextToken() // Consume ','
		// Trailing comma (comma followed by closing paren)
		if p.peekTokenIs(lexer.RPAREN) {
			p.nextToken() // Consume ')'
			return parameters, restParam, nil
		}
		continue

	nextParam:
		// after a non-final rest parameter: the next parameter starts after the ','
		{
			p.nextToken()
			var decs []*Decorator
			if p.curTokenIs(lexer.AT) {
				decs = p.parseDecoratorList()
			}
			if p.curTokenIs(lexer.SPREAD) {
				rest := p.parseRestParameter()
				if rest == nil {
					return nil, nil, fmt.Errorf("failed to parse rest parameter")
				}
				restParam = rest
			} else {
				param, err := p.parseOneParameter(allowParameterProperties, false, decs)
				if err != nil {
					return nil, nil, err
				}
				parameters = append(parameters, param)
			}
			if p.peekTokenIs(lexer.COMMA) {
				p.nextToken()
				if p.peekTokenIs(lexer.RPAREN) {
					p.nextToken()
					return parameters, restParam, nil
				}
				goto nextParam
			}
			break
		}
	}

	if !p.expectPeek(lexer.RPAREN) {
		return nil, nil, fmt.Errorf("expected closing parenthesis after parameters")
	}

	return parameters, restParam, nil
}

// parseOneParameter parses a single non-rest parameter starting at curToken:
// optional parameter-property modifiers, a name / `this` / binding pattern, `?`,
// a type annotation and a default value.
func (p *Parser) parseOneParameter(allowParameterProperties bool, first bool, decorators []*Decorator) (*Parameter, error) {
	param := &Parameter{Token: p.curToken, Decorators: decorators}

	// Parameter property modifiers (public/private/protected/readonly/override).
	// They are only meaningful in a constructor; elsewhere tsc's checker reports
	// TS2369, which we raise as a semantic diagnostic.
	var modTok *lexer.Token
	sawOverride := false
	for p.curTokenIs(lexer.PUBLIC) || p.curTokenIs(lexer.PRIVATE) || p.curTokenIs(lexer.PROTECTED) || p.curTokenIs(lexer.READONLY) || p.curTokenIs(lexer.OVERRIDE) {
		// A modifier keyword that is itself the parameter name (`(public)`, `(readonly: T)`)
		if p.peekTokenIs(lexer.COMMA) || p.peekTokenIs(lexer.RPAREN) || p.peekTokenIs(lexer.COLON) || p.peekTokenIs(lexer.QUESTION) || p.peekTokenIs(lexer.ASSIGN) {
			break
		}
		// tsc's nextTokenIsOnSameLineAndCanFollowModifier: otherwise the
		// keyword is the parameter's name.
		if p.canRecover() && (p.peekToken.Line > p.curToken.Line || !(p.peekTokenIs(lexer.LBRACKET) || p.peekTokenIs(lexer.LBRACE) ||
			p.peekTokenIs(lexer.ASTERISK) || p.peekTokenIs(lexer.SPREAD) || isLiteralPropertyNameToken(p.peekToken))) {
			break
		}
		if modTok == nil {
			modTok = p.curToken
		}
		switch p.curToken.Type {
		case lexer.PUBLIC, lexer.PRIVATE, lexer.PROTECTED:
			// checkGrammarModifiers: accessibility comes first.
			if p.tscDiagnostics {
				if sawOverride {
					p.addGrammarErrorWithCode(p.curToken, "TS1029", fmt.Sprintf("'%s' modifier must precede 'override' modifier.", p.curToken.Literal))
				} else if param.IsReadonly {
					p.addGrammarErrorWithCode(p.curToken, "TS1029", fmt.Sprintf("'%s' modifier must precede 'readonly' modifier.", p.curToken.Literal))
				}
			}
			switch p.curToken.Type {
			case lexer.PUBLIC:
				param.IsPublic = true
			case lexer.PRIVATE:
				param.IsPrivate = true
			default:
				param.IsProtected = true
			}
		case lexer.READONLY:
			if p.tscDiagnostics && param.IsReadonly {
				p.addGrammarErrorWithCode(p.curToken, "TS1030", "'readonly' modifier already seen.")
			}
			param.IsReadonly = true
		case lexer.OVERRIDE:
			if p.tscDiagnostics && param.IsReadonly {
				p.addGrammarErrorWithCode(p.curToken, "TS1029", "'override' modifier must precede 'readonly' modifier.")
			}
			sawOverride = true
			param.IsOverride = true
		}
		p.nextToken() // Consume the modifier and move to the next token
	}
	if modTok != nil {
		param.Token = p.curToken // the parameter name
		if !allowParameterProperties && p.canRecover() {
			p.addSemanticErrorWithCode(modTok, "TS2369", "A parameter property is only allowed in a constructor implementation.")
		}
	}

	// Allow YIELD as parameter name in non-generator functions (non-strict mode)
	isYieldParam := p.curTokenIs(lexer.YIELD) && p.inGenerator == 0
	// Allow AWAIT as parameter name in non-async functions
	isAwaitParam := p.curTokenIs(lexer.AWAIT) && p.inAsyncFunction == 0
	// Allow contextual keywords as parameter names (type, set, get, from, of, as, async, static, readonly, etc.)
	isContextualKeyword := p.isContextualKeywordAsIdent() || p.canRecover() && p.curTokenIsIdentLike()
	missingName := false
	if !p.curTokenIs(lexer.IDENT) && !p.curTokenIs(lexer.THIS) && !p.curTokenIs(lexer.LBRACKET) && !p.curTokenIs(lexer.LBRACE) && !isYieldParam && !isAwaitParam && !isContextualKeyword && p.canRecover() {
		// tsc's parseIdentifierOrPattern: a missing name, the token is left.
		if !p.reportMissingBindingIdentifier() {
			return nil, fmt.Errorf("missing parameter name")
		}
		missingName = true
	} else if !p.curTokenIs(lexer.IDENT) && !p.curTokenIs(lexer.THIS) && !p.curTokenIs(lexer.LBRACKET) && !p.curTokenIs(lexer.LBRACE) && !isYieldParam && !isAwaitParam && !isContextualKeyword {
		msg := fmt.Sprintf("expected identifier, 'this', or destructuring pattern for parameter, got %s", p.curToken.Type)
		p.addError(p.curToken, msg)
		debugPrint("parseParameterList: Error - %s", msg)
		return nil, fmt.Errorf("%s", msg)
	}

	switch {
	case missingName:
		param.Name = p.missingExpression()
	case p.curTokenIs(lexer.THIS):
		// Explicit 'this' parameter. tsc accepts it anywhere syntactically (its
		// checker requires it to come first: TS2680).
		param.IsThis = true
		param.Name = nil // 'this' parameters don't have a name field
		if p.tscDiagnostics && (len(decorators) > 0 || param.Token != p.curToken) {
			// checkGrammarModifiers
			firstTok := param.Token
			if len(decorators) > 0 && decorators[0] != nil {
				firstTok = decorators[0].Token
			}
			p.addGrammarErrorWithCode(firstTok, "TS1433", "Neither decorators nor modifiers may be applied to 'this' parameters.")
		}
		if !first && p.canRecover() {
			p.addSemanticErrorWithCode(p.curToken, "TS2680", "A 'this' parameter must be the first parameter.")
		}
		// 'this' parameters are never optional
		if p.peekTokenIs(lexer.QUESTION) {
			p.addError(p.peekToken, "'this' parameter cannot be optional")
			return nil, fmt.Errorf("'this' parameter cannot be optional")
		}
	case p.curTokenIs(lexer.LBRACKET):
		param.IsDestructuring = true
		pattern := p.parseArrayParameterPattern()
		if pattern == nil {
			return nil, fmt.Errorf("failed to parse array parameter pattern")
		}
		param.Pattern = pattern
	case p.curTokenIs(lexer.LBRACE):
		param.IsDestructuring = true
		pattern := p.parseObjectParameterPattern()
		if pattern == nil {
			return nil, fmt.Errorf("failed to parse object parameter pattern")
		}
		param.Pattern = pattern
	default:
		param.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	}
	if modTok != nil && param.IsDestructuring {
		p.addGrammarErrorWithCode(modTok, "TS1187", "A parameter property may not be declared using a binding pattern.")
	}

	// Check for optional parameter (?)
	if p.peekTokenIs(lexer.QUESTION) && !param.IsThis {
		// An optional binding pattern (`({ a }?: T)`) is valid in a
		// signature; the checker reports TS2463 in an implementation.
		p.nextToken() // Consume '?'
		param.Optional = true
	}

	// Check for Type Annotation
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		p.nextToken() // Consume token starting the type expression
		param.TypeAnnotation = p.parseTypeExpression()
		if param.TypeAnnotation == nil {
			return nil, fmt.Errorf("failed to parse type annotation for parameter")
		}
	}

	// Check for Default Value
	if p.peekTokenIs(lexer.ASSIGN) {
		if param.IsThis {
			p.addError(p.peekToken, "'this' parameter cannot have a default value")
			return nil, fmt.Errorf("'this' parameter cannot have a default value")
		}
		// Destructuring parameters may have top-level defaults: function f({x} = {}) {}
		p.nextToken() // Consume '='
		p.nextToken() // Move to expression
		param.DefaultValue = p.parseExpression(COMMA)
		if param.DefaultValue == nil {
			if !param.IsDestructuring {
				p.addError(p.curToken, "expected expression after '=' in parameter default value")
			}
			return nil, fmt.Errorf("expected expression after '=' in parameter default value")
		}
	}

	return param, nil
}

// parseRestParameter parses a rest parameter (...args or ...args: type)
func (p *Parser) parseRestParameter() *RestParameter {
	restParam := &RestParameter{Token: p.curToken} // The '...' token

	// Expect identifier or destructuring pattern after '...'
	if !p.peekTokenIs(lexer.IDENT) && !p.peekTokenIs(lexer.LBRACKET) && !p.peekTokenIs(lexer.LBRACE) {
		p.addError(p.peekToken, "expected identifier or destructuring pattern after '...' in rest parameter")
		return nil
	}

	p.nextToken() // Move to the identifier or pattern

	// Check if it's a destructuring pattern
	if p.curTokenIs(lexer.LBRACKET) {
		// Array destructuring: ...[x, y]
		// Checked before it is stored: a nil *ArrayParameterPattern in the
		// interface field would not compare equal to nil.
		pattern := p.parseArrayParameterPattern()
		if pattern == nil {
			return nil
		}
		restParam.Pattern = pattern
	} else if p.curTokenIs(lexer.LBRACE) {
		// Object destructuring: ...{x, y}
		pattern := p.parseObjectParameterPattern()
		if pattern == nil {
			return nil
		}
		restParam.Pattern = pattern
	} else {
		// Regular identifier
		restParam.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	}

	// Check for type annotation
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		p.nextToken() // Move to type expression
		restParam.TypeAnnotation = p.parseTypeExpression()
		if restParam.TypeAnnotation == nil {
			return nil
		}
	}

	return restParam
}

// --- NEW: Parameter Pattern Parsing Functions ---

// parseArrayParameterPattern parses array destructuring in function parameters
// Examples: [a, b], [a = 1, b], [first, ...rest]
func (p *Parser) parseArrayParameterPattern() *ArrayParameterPattern {
	pattern := &ArrayParameterPattern{
		Token:    p.curToken,                // The '[' token
		Elements: []*DestructuringElement{}, // Initialize to empty slice to prevent nil pointer
	}

	// Parse elements using existing destructuring logic but adapted for parameters
	elements := []*DestructuringElement{}

	// Handle empty array pattern: []
	if p.peekTokenIs(lexer.RBRACKET) {
		p.nextToken() // Consume ']'
		pattern.Elements = elements
		return pattern
	}

	// Parse elements, handling elisions
	for {
		p.nextToken() // Move to next position

		// Check for end of array
		if p.curTokenIs(lexer.RBRACKET) {
			break
		}

		// Check for elision (comma with no element before it)
		if p.curTokenIs(lexer.COMMA) {
			// Elision: [, x] or [x, , y]
			elements = append(elements, &DestructuringElement{Target: nil})
			// Check if this is the end: [,] or [x,]
			if p.peekTokenIs(lexer.RBRACKET) {
				p.nextToken() // Consume ]
				break
			}
			// More elements follow, continue to parse them
			continue
		}

		// Parse actual element
		element := p.parseParameterDestructuringElement()
		if element == nil {
			p.addError(p.curToken, "failed to parse array parameter element")
			return nil
		}
		elements = append(elements, element)

		// If this is a rest element, it must be the last one
		if element.IsRest {
			if !p.expectPeek(lexer.RBRACKET) {
				p.addError(p.peekToken, "rest element must be last element in array parameter")
				return nil
			}
			break
		}

		// Check for more elements
		if !p.peekTokenIs(lexer.COMMA) {
			// No more elements, expect ]
			if !p.expectPeek(lexer.RBRACKET) {
				p.addError(p.peekToken, "expected ']' after array parameter elements")
				return nil
			}
			break
		}
		// Consume comma and continue
		p.nextToken()
	}

	pattern.Elements = elements
	return pattern
}

// Examples: {x, y}, {x = 1, y}, {x: localX, ...rest}
func (p *Parser) parseObjectParameterPattern() *ObjectParameterPattern {
	pattern := &ObjectParameterPattern{Token: p.curToken} // The '{' token

	properties := []*DestructuringProperty{}
	var restProperty *DestructuringElement

	// Handle empty object pattern: {}
	if p.peekTokenIs(lexer.RBRACE) {
		p.nextToken() // Consume '}'
		pattern.Properties = properties
		return pattern
	}

	p.nextToken() // Move to first property

	// Parse first property/rest
	var restTok *lexer.Token
	if p.curTokenIs(lexer.SPREAD) {
		// Rest property
		restTok = p.curToken
		restProperty = p.parseParameterDestructuringElement()
		if restProperty == nil {
			return nil
		}
		if !restProperty.IsRest {
			p.addError(p.curToken, "expected rest element after '...'")
			return nil
		}
	} else {
		// Regular property
		prop := p.parseParameterDestructuringProperty()
		if prop == nil {
			return nil
		}
		properties = append(properties, prop)
	}

	// Parse subsequent properties
	for p.peekTokenIs(lexer.COMMA) && (restProperty == nil || p.canRecover()) {
		if restProperty != nil {
			// tsc parses on past a rest element that is not last; its
			// checker reports it.
			p.addSemanticErrorWithCode(restTok, "TS2462", "A rest element must be last in a destructuring pattern.")
		}
		p.nextToken() // Consume ','

		// Check for trailing comma
		if p.peekTokenIs(lexer.RBRACE) {
			break
		}

		p.nextToken() // Move to next property

		if p.curTokenIs(lexer.SPREAD) {
			// Rest property (must be last)
			spreadTok := p.curToken
			elem := p.parseParameterDestructuringElement()
			if elem == nil {
				return nil
			}
			if !elem.IsRest {
				p.addError(p.curToken, "expected rest element after '...'")
				return nil
			}
			if restProperty == nil {
				restProperty, restTok = elem, spreadTok
			}
			if !p.canRecover() {
				break // Rest must be last
			}
		} else {
			// Regular property
			prop := p.parseParameterDestructuringProperty()
			if prop == nil {
				return nil
			}
			properties = append(properties, prop)
		}
	}

	if !p.expectPeek(lexer.RBRACE) {
		p.addError(p.peekToken, "expected '}' after object parameter properties")
		return nil
	}

	pattern.Properties = properties
	pattern.RestProperty = restProperty
	return pattern
}

// parseParameterDestructuringElement parses a destructuring element in parameter context
// Handles: identifier, ...rest, identifier = default
func (p *Parser) parseParameterDestructuringElement() *DestructuringElement {
	element := &DestructuringElement{}

	// Check for rest element
	if p.curTokenIs(lexer.SPREAD) {
		element.IsRest = true
		// Rest element can have: ...identifier, ...[array], or ...{object}
		if !p.peekTokenIs(lexer.IDENT) && !p.peekTokenIs(lexer.LBRACKET) && !p.peekTokenIs(lexer.LBRACE) {
			p.addError(p.peekToken, "expected identifier or pattern after '...' in parameter rest element")
			return nil
		}
		p.nextToken() // Move to the target
	}

	// Parse target (support nested patterns in parameter context)
	if p.curTokenIs(lexer.IDENT) || p.isKeywordThatCanBeIdentifier(p.curToken.Type) {
		// Includes contextual keywords like FROM, OF, TYPE, etc.
		element.Target = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	} else if p.curTokenIs(lexer.LBRACKET) {
		// Nested array destructuring: function f([a, [b, c]]) or function f([...[x, y]])
		// IMPORTANT: Must use parseArrayParameterPattern, not parseArrayLiteral
		// because nested patterns can have defaults: [[x] = [99]]
		pattern := p.parseArrayParameterPattern()
		if pattern == nil {
			return nil
		}
		element.Target = pattern
	} else if p.curTokenIs(lexer.LBRACE) {
		// Nested object destructuring: function f({user: {name, age}}) or function f([...{a, b}])
		// IMPORTANT: Must use parseObjectParameterPattern, not parseObjectLiteral
		// because nested patterns can have defaults: [{x} = {}]
		pattern := p.parseObjectParameterPattern()
		if pattern == nil {
			return nil
		}
		element.Target = pattern
	} else {
		p.addError(p.curToken, "parameter destructuring target must be an identifier or nested pattern")
		return nil
	}

	// Check for default value (not allowed for rest elements)
	if !element.IsRest && p.peekTokenIs(lexer.ASSIGN) {
		p.nextToken() // Consume '='
		p.nextToken() // Move to default expression
		// Parse with COMMA precedence to exclude comma operator from default expressions
		element.Default = p.parseExpression(COMMA)
		if element.Default == nil {
			p.addError(p.curToken, "expected expression after '=' in parameter default")
			return nil
		}
	}

	return element
}

// parseParameterDestructuringProperty parses a property in object parameter destructuring
// Handles: key, key: target, key = default, key: target = default, [computed]: target
func (p *Parser) parseParameterDestructuringProperty() *DestructuringProperty {
	prop := &DestructuringProperty{}

	// Parse key (identifier or computed property)
	if p.curTokenIs(lexer.LBRACKET) {
		// Computed property: [expression]: target
		p.nextToken() // Move past '['
		// Parse the computed expression
		computedExpr := p.parseExpression(LOWEST)
		if computedExpr == nil {
			p.addError(p.curToken, "expected expression in computed property key")
			return nil
		}
		if !p.expectPeek(lexer.RBRACKET) {
			p.addError(p.peekToken, "expected ']' after computed property key")
			return nil
		}
		// Wrap in ComputedPropertyName
		prop.Key = &ComputedPropertyName{
			Expr: computedExpr,
		}
		// Computed properties must have explicit target
		if !p.expectPeek(lexer.COLON) {
			p.addError(p.peekToken, "computed property in destructuring must have explicit target")
			return nil
		}
		p.nextToken() // Move to target
		// Parse target
		if p.curTokenIs(lexer.IDENT) {
			prop.Target = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		} else if p.curTokenIs(lexer.LBRACKET) {
			prop.Target = p.parseArrayLiteral()
			if prop.Target == nil {
				return nil
			}
		} else if p.curTokenIs(lexer.LBRACE) {
			prop.Target = p.parseObjectLiteral()
			if prop.Target == nil {
				return nil
			}
		} else {
			p.addError(p.curToken, "computed property target must be an identifier or nested pattern")
			return nil
		}
	} else if p.curTokenIs(lexer.IDENT) || p.isKeywordThatCanBeIdentifier(p.curToken.Type) {
		// Regular identifier key (includes contextual keywords like FROM, OF, TYPE, etc.)
		prop.Key = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	} else if p.curTokenIs(lexer.NUMBER) {
		// Numeric property key (e.g., {0: v, 1: w})
		// Convert to NumberLiteral for the key
		numVal := 0.0
		_, _ = fmt.Sscanf(p.curToken.Literal, "%f", &numVal)
		prop.Key = &NumberLiteral{Token: p.curToken, Value: numVal}
	} else if p.curTokenIs(lexer.STRING) {
		// String-literal key ({"a": x}); it must be renamed with a ':' target
		prop.Key = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
	} else {
		p.addError(p.curToken, "object parameter property key must be an identifier, number, or computed property")
		return nil
	}

	// For regular identifiers and numbers, check for explicit target (key: target)
	// Note: Computed properties already set their target in the block above
	_, isIdent := prop.Key.(*Identifier)
	_, isNumber := prop.Key.(*NumberLiteral)
	_, isString := prop.Key.(*StringLiteral)
	if (isIdent || isNumber || isString) && p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		p.nextToken() // Move to target

		// Parse target (support nested patterns)
		if p.curTokenIs(lexer.IDENT) {
			prop.Target = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		} else if p.curTokenIs(lexer.LBRACKET) {
			// Nested array destructuring: {prop: [a, b]}
			prop.Target = p.parseArrayLiteral()
			if prop.Target == nil {
				return nil
			}
		} else if p.curTokenIs(lexer.LBRACE) {
			// Nested object destructuring: {prop: {x, y}}
			prop.Target = p.parseObjectLiteral()
			if prop.Target == nil {
				return nil
			}
		} else {
			p.addError(p.curToken, "object parameter property target must be an identifier or nested pattern")
			return nil
		}
	} else if prop.Target == nil {
		// Shorthand: use key as target (only for identifiers/numbers without explicit target)
		// Skip if target was already set (e.g., by computed property handling above)
		prop.Target = prop.Key
	}

	// Check for default value
	if p.peekTokenIs(lexer.ASSIGN) {
		p.nextToken() // Consume '='
		p.nextToken() // Move to default expression
		// Parse with COMMA precedence to exclude comma operator from default expressions
		prop.Default = p.parseExpression(COMMA)
		if prop.Default == nil {
			p.addError(p.curToken, "expected expression after '=' in parameter default")
			return nil
		}
	}

	return prop
}

// --- END NEW: Parameter Pattern Parsing Functions ---

// --- NEW: Parameter Transformation Functions ---

// transformFunctionWithDestructuring transforms a function with destructuring parameters
// into a function with regular parameters and destructuring assignments in the body
func (p *Parser) transformFunctionWithDestructuring(fn *FunctionLiteral) *FunctionLiteral {
	if fn == nil || fn.Body == nil {
		return fn
	}

	// Check if any parameters use destructuring
	hasDestructuring := false
	for _, param := range fn.Parameters {
		if param.IsDestructuring {
			hasDestructuring = true
			break
		}
	}

	if !hasDestructuring {
		return fn // No transformation needed
	}

	// Create new parameters and body statements
	newParams := []*Parameter{}
	newStatements := []Statement{}
	paramIndex := 0

	for _, param := range fn.Parameters {
		if param.IsDestructuring {
			// Create a new regular parameter for this destructuring parameter
			newParamName := fmt.Sprintf("__destructured_param_%d", paramIndex)
			newParam := &Parameter{
				Token:           param.Token,
				Name:            &Identifier{Token: param.Token, Value: newParamName},
				TypeAnnotation:  param.TypeAnnotation,
				ComputedType:    param.ComputedType,
				Optional:        false,              // Destructuring params can't be optional
				OptionalPattern: param.Optional,     // ...in an implementation (TS2463)
				DefaultValue:    param.DefaultValue, // Preserve default value for destructuring parameters
				IsThis:          false,
				IsDestructuring: false,
				SourcePattern:   param.Pattern,
			}
			newParams = append(newParams, newParam)

			// Create destructuring declaration statement
			if arrayPattern, ok := param.Pattern.(*ArrayParameterPattern); ok {
				// Convert array parameter pattern to array destructuring declaration
				declaration := &ArrayDestructuringDeclaration{
					Token:          arrayPattern.Token,
					IsConst:        false, // Use let for function parameters
					Elements:       arrayPattern.Elements,
					TypeAnnotation: param.TypeAnnotation,
					Value: &Identifier{
						Token: &lexer.Token{
							Type:     lexer.IDENT,
							Literal:  newParamName,
							Line:     param.Token.Line,
							Column:   param.Token.Column,
							StartPos: param.Token.StartPos,
						},
						Value: newParamName,
					},
				}
				newStatements = append(newStatements, declaration)
			} else if objectPattern, ok := param.Pattern.(*ObjectParameterPattern); ok {
				// Convert object parameter pattern to object destructuring declaration
				declaration := &ObjectDestructuringDeclaration{
					Token:          objectPattern.Token,
					IsConst:        false, // Use let for function parameters
					Properties:     objectPattern.Properties,
					RestProperty:   objectPattern.RestProperty,
					TypeAnnotation: param.TypeAnnotation,
					Value: &Identifier{
						Token: &lexer.Token{
							Type:     lexer.IDENT,
							Literal:  newParamName,
							Line:     param.Token.Line,
							Column:   param.Token.Column,
							StartPos: param.Token.StartPos,
						},
						Value: newParamName,
					},
				}
				newStatements = append(newStatements, declaration)
			}
			paramIndex++
		} else {
			// Regular parameter - keep as is
			newParams = append(newParams, param)
		}
	}

	// Combine new destructuring statements with original body
	newStatements = append(newStatements, fn.Body.Statements...)

	// Create new function with transformed parameters and body
	lowered := *fn
	newFn := &lowered
	newFn.Parameters = newParams
	newFn.Body = &BlockStatement{
		Token:               fn.Body.Token,
		Statements:          newStatements,
		HoistedDeclarations: fn.Body.HoistedDeclarations,
	}
	// Keep the original's source span: the rebuilt body has no EndPos.
	if st, en, ok := FunctionSourceSpan(fn); ok {
		newFn.SourceStart, newFn.SourceEnd = st+1, en+1
	}
	newFn.LoweredParams = fn.Parameters
	newFn.LoweredStmts = paramIndex

	return newFn
}

// transformArrowFunctionWithDestructuring transforms an arrow function with destructuring parameters
func (p *Parser) transformArrowFunctionWithDestructuring(fn *ArrowFunctionLiteral) *ArrowFunctionLiteral {
	if fn == nil {
		return fn
	}

	// Check if any parameters use destructuring
	hasDestructuring := false
	for _, param := range fn.Parameters {
		if param.IsDestructuring {
			hasDestructuring = true
			break
		}
	}

	if !hasDestructuring {
		return fn // No transformation needed
	}

	// Create new parameters and body statements
	newParams := []*Parameter{}
	newStatements := []Statement{}
	paramIndex := 0

	for _, param := range fn.Parameters {
		if param.IsDestructuring {
			// Create a new regular parameter for this destructuring parameter
			newParamName := fmt.Sprintf("__destructured_param_%d", paramIndex)
			newParam := &Parameter{
				Token:           param.Token,
				Name:            &Identifier{Token: param.Token, Value: newParamName},
				TypeAnnotation:  param.TypeAnnotation,
				ComputedType:    param.ComputedType,
				Optional:        false,
				OptionalPattern: param.Optional,
				DefaultValue:    param.DefaultValue, // Preserve default value for destructuring parameters
				IsThis:          false,
				IsDestructuring: false,
				SourcePattern:   param.Pattern,
			}
			newParams = append(newParams, newParam)

			// Create destructuring declaration statement
			// Use the pattern's token (LBRACKET/LBRACE) instead of a synthetic LET token
			// This prevents TDZ from being applied to these parameter bindings
			if arrayPattern, ok := param.Pattern.(*ArrayParameterPattern); ok && arrayPattern != nil {
				declaration := &ArrayDestructuringDeclaration{
					Token:          arrayPattern.Token,
					IsConst:        false, // Use let for function parameters
					Elements:       arrayPattern.Elements,
					TypeAnnotation: param.TypeAnnotation,
					Value: &Identifier{
						Token: &lexer.Token{
							Type:     lexer.IDENT,
							Literal:  newParamName,
							Line:     param.Token.Line,
							Column:   param.Token.Column,
							StartPos: param.Token.StartPos,
						},
						Value: newParamName,
					},
				}
				newStatements = append(newStatements, declaration)
			} else if objectPattern, ok := param.Pattern.(*ObjectParameterPattern); ok && objectPattern != nil {
				declaration := &ObjectDestructuringDeclaration{
					Token:          objectPattern.Token,
					IsConst:        false, // Use let for function parameters
					Properties:     objectPattern.Properties,
					RestProperty:   objectPattern.RestProperty,
					TypeAnnotation: param.TypeAnnotation,
					Value: &Identifier{
						Token: &lexer.Token{
							Type:     lexer.IDENT,
							Literal:  newParamName,
							Line:     param.Token.Line,
							Column:   param.Token.Column,
							StartPos: param.Token.StartPos,
						},
						Value: newParamName,
					},
				}
				newStatements = append(newStatements, declaration)
			}
			paramIndex++
		} else {
			// Regular parameter - keep as is
			newParams = append(newParams, param)
		}
	}

	// Handle arrow function body transformation
	var newBody Node
	if blockStmt, ok := fn.Body.(*BlockStatement); ok {
		// Block statement body - combine new destructuring statements with original body
		newStatements = append(newStatements, blockStmt.Statements...)
		newBody = &BlockStatement{
			Token:               blockStmt.Token,
			Statements:          newStatements,
			HoistedDeclarations: blockStmt.HoistedDeclarations,
		}
	} else {
		// Expression body - convert to block statement with destructuring assignments + return
		if len(newStatements) > 0 {
			retVal, _ := fn.Body.(Expression)
			returnStmt := &ReturnStatement{
				Token:       fn.Token, // Use arrow function token
				ReturnValue: retVal,
			}
			newStatements = append(newStatements, returnStmt)
			newBody = &BlockStatement{
				Token:      fn.Token,
				Statements: newStatements,
			}
		} else {
			// No destructuring, keep expression body
			newBody = fn.Body
		}
	}

	// Create new arrow function with transformed parameters and body
	lowered := *fn
	newFn := &lowered
	newFn.Parameters = newParams
	newFn.Body = newBody
	// Keep the original's source span: the rebuilt body has no EndPos.
	if st, en, ok := FunctionSourceSpan(fn); ok {
		newFn.SourceStart, newFn.SourceEnd = st+1, en+1
	}
	newFn.LoweredParams = fn.Parameters
	newFn.LoweredStmts = paramIndex

	return newFn
}

// transformShorthandMethodWithDestructuring transforms a shorthand method with destructuring parameters
func (p *Parser) transformShorthandMethodWithDestructuring(method *ShorthandMethod) *ShorthandMethod {
	if method == nil || method.Body == nil {
		return method
	}

	// Check if any parameters use destructuring
	hasDestructuring := false
	for _, param := range method.Parameters {
		if param.IsDestructuring {
			hasDestructuring = true
			break
		}
	}

	if !hasDestructuring {
		return method // No transformation needed
	}

	// Create new parameters and body statements
	newParams := []*Parameter{}
	newStatements := []Statement{}
	paramIndex := 0

	for _, param := range method.Parameters {
		if param.IsDestructuring {
			// Create a new regular parameter for this destructuring parameter
			newParamName := fmt.Sprintf("__destructured_param_%d", paramIndex)
			newParam := &Parameter{
				Token:           param.Token,
				Name:            &Identifier{Token: param.Token, Value: newParamName},
				TypeAnnotation:  param.TypeAnnotation,
				ComputedType:    param.ComputedType,
				Optional:        false,
				OptionalPattern: param.Optional,
				DefaultValue:    param.DefaultValue, // Preserve default value for destructuring parameters
				IsThis:          false,
				IsDestructuring: false,
				SourcePattern:   param.Pattern,
			}
			newParams = append(newParams, newParam)

			// Create destructuring declaration statement
			// Use the pattern's token (LBRACKET/LBRACE) instead of a synthetic LET token
			// This prevents TDZ from being applied to these parameter bindings
			if arrayPattern, ok := param.Pattern.(*ArrayParameterPattern); ok && arrayPattern != nil {
				declaration := &ArrayDestructuringDeclaration{
					Token:          arrayPattern.Token,
					IsConst:        false, // Use let for function parameters
					Elements:       arrayPattern.Elements,
					TypeAnnotation: param.TypeAnnotation,
					Value: &Identifier{
						Token: &lexer.Token{
							Type:     lexer.IDENT,
							Literal:  newParamName,
							Line:     param.Token.Line,
							Column:   param.Token.Column,
							StartPos: param.Token.StartPos,
						},
						Value: newParamName,
					},
				}
				newStatements = append(newStatements, declaration)
			} else if objectPattern, ok := param.Pattern.(*ObjectParameterPattern); ok && objectPattern != nil {
				declaration := &ObjectDestructuringDeclaration{
					Token:          objectPattern.Token,
					IsConst:        false, // Use let for function parameters
					Properties:     objectPattern.Properties,
					RestProperty:   objectPattern.RestProperty,
					TypeAnnotation: param.TypeAnnotation,
					Value: &Identifier{
						Token: &lexer.Token{
							Type:     lexer.IDENT,
							Literal:  newParamName,
							Line:     param.Token.Line,
							Column:   param.Token.Column,
							StartPos: param.Token.StartPos,
						},
						Value: newParamName,
					},
				}
				newStatements = append(newStatements, declaration)
			}
			paramIndex++
		} else {
			// Regular parameter - keep as is
			newParams = append(newParams, param)
		}
	}

	// Combine new destructuring statements with original body
	newStatements = append(newStatements, method.Body.Statements...)

	// Create new method with transformed parameters and body
	lowered := *method
	newMethod := &lowered
	newMethod.Parameters = newParams
	newMethod.Body = &BlockStatement{
		Token:               method.Body.Token,
		Statements:          newStatements,
		HoistedDeclarations: method.Body.HoistedDeclarations,
	}
	// Keep the original's source span: the rebuilt body has no EndPos.
	if st, en, ok := FunctionSourceSpan(method); ok {
		newMethod.SourceStart, newMethod.SourceEnd = st+1, en+1
	}

	return newMethod
}

// --- END NEW: Parameter Transformation Functions ---

func (p *Parser) parseSpreadElement() Expression {
	spreadElement := &SpreadElement{Token: p.curToken} // The '...' token

	// Parse the expression after '...'
	p.nextToken() // Move to the expression
	// Per ECMAScript spec: SpreadElement evaluates AssignmentExpression
	// Use ARG_SEPARATOR precedence to allow assignment but stop at commas
	// This allows: [...x = [1, 2]] and test(...x = [1, 2])
	spreadElement.Argument = p.parseExpression(ARG_SEPARATOR)
	if spreadElement.Argument == nil {
		p.addError(p.curToken, "expected expression after '...' in spread syntax")
		return nil
	}

	return spreadElement
}

func (p *Parser) parseBlockStatement() *BlockStatement {
	block := p.parseStatementListBlock()
	if block != nil {
		p.checkBlockScope(block.Statements)
	}
	return block
}

// parseStatementListBlock parses `{ StatementList }` without applying any
// scope early errors; callers pick the Block or FunctionBody rules.
func (p *Parser) parseStatementListBlock() *BlockStatement {
	block := p.arena.NewBlockStatement()
	block.Token = p.curToken // The '{' token
	block.Statements = []Statement{}
	block.HoistedDeclarations = make(map[string]Expression) // Initialize map with Expression

	p.nextToken() // Consume '{'

	p.blockKinds = append(p.blockKinds, p.nextBlockIsModule)
	p.nextBlockIsModule = false
	defer func() { p.blockKinds = p.blockKinds[:len(p.blockKinds)-1] }()

	for !p.curTokenIs(lexer.RBRACE) && !p.curTokenIs(lexer.EOF) {
		stmt := p.parseStatement()
		if p.abortToClassMember {
			p.addErrorWithCode(p.peekToken, errors.TS1005, "'}' expected.")
			return block
		}
		if stmt != nil {
			block.Statements = appendFlatteningGroups(block.Statements, stmt)

			// --- Hoisting Check ---
			// Record function declarations; duplicates are checked with the
			// rest of the scope's declarations (checkBlockScope). The last
			// declaration wins, as it does when Annex B permits repeats.
			if exprStmt, isExprStmt := stmt.(*ExpressionStatement); isExprStmt && exprStmt.Expression != nil {
				if funcLit, isFuncLit := exprStmt.Expression.(*FunctionLiteral); isFuncLit && funcLit.Name != nil && !funcLit.Parenthesized {
					block.HoistedDeclarations[funcLit.Name.Value] = funcLit
				}
			}
			// --- End Hoisting Check ---
		}
		p.nextToken()
	}

	if !p.curTokenIs(lexer.RBRACE) {
		// If we exited the loop because of EOF, RBRACE is missing
		p.peekError(lexer.RBRACE) // Report missing RBRACE error
		if p.tscDiagnostics && p.canRecover() {
			// tsc's parseExpected: the block ends at the end of the file
			// with what it holds, which still gets checked.
			block.EndPos = p.curToken.EndPos
			return block
		}
		return nil
	}

	// Current token is RBRACE, don't consume it here, let the caller (e.g. parseFunctionLiteral) handle it or the main loop advance.

	// --- DEBUG: Log block state before returning ---
	statementsPtr := &block.Statements // Get pointer to the slice header itself
	if debugParser {
		debugPrint("// [Parser Debug] Returning Block: Ptr=%p, Statements Slice Header Ptr=%p", block, statementsPtr)
		if block.Statements == nil {
			fmt.Printf(", Statements=nil\n")
		} else {
			fmt.Printf(", Statements.Len=%d\n", len(block.Statements))
		}
	}
	// --- END DEBUG ---

	block.EndPos = p.curToken.EndPos // curToken is the closing '}'
	return block
}

// functionBodyKind says what kind of function a body belongs to.
type functionBodyKind int

const (
	bodyFunction    functionBodyKind = iota // function declaration/expression
	bodyArrow                               // arrow function
	bodyMethod                              // object/class method, accessor, constructor
	bodyStaticBlock                         // class static initialization block
)

// parseFunctionBody parses a function body `{ ... }` (curToken '{') in a
// fresh function context - labels do not reach into it and `return` is legal
// (except in a static block) - and then applies the FunctionBody declaration
// early errors. new.target and super properties are legal in the body, except
// that an arrow inherits both from its surroundings and a plain function
// never allows super properties. Strict mode set by the body's directive
// prologue ends with the body.
func (p *Parser) parseFunctionBody(params []*Parameter, rest *RestParameter, kind functionBodyKind) *BlockStatement {
	defer p.withIn()()
	if !p.curTokenIs(lexer.LBRACE) && p.canRecover() {
		// expectPeekBraceRecover found no '{': the body is missing (tsc's
		// parseBlock with a missing list); nothing is consumed.
		p.tscCtorBody = false
		return &BlockStatement{Token: p.peekToken, Statements: []Statement{}, HoistedDeclarations: map[string]Expression{}}
	}
	savedStrict := p.strictMode
	savedLabels := p.labels
	savedFunctionDepth := p.functionDepth
	savedNewTarget := p.newTargetDepth
	savedTscNewTarget := p.tscNewTargetBad
	switch kind {
	case bodyFunction:
		p.tscNewTargetBad = false
	case bodyMethod:
		p.tscNewTargetBad = !p.tscCtorBody
	case bodyStaticBlock:
		p.tscNewTargetBad = true
	}
	p.tscCtorBody = false
	savedSuperProp := p.superPropertyDepth
	savedInStaticBlock := p.inStaticBlock
	p.inStaticBlock = kind == bodyStaticBlock
	savedIter, savedSwitch := p.iterDepth, p.switchDepth
	p.iterDepth, p.switchDepth = 0, 0
	p.inFunctionLike++
	p.labels = nil
	switch kind {
	case bodyFunction:
		p.functionDepth++
		p.newTargetDepth++
		p.superPropertyDepth = 0
	case bodyArrow:
		p.functionDepth++
	case bodyMethod:
		p.functionDepth++
		p.newTargetDepth++
		p.superPropertyDepth++
	case bodyStaticBlock:
		p.functionDepth = 0
		p.newTargetDepth++
		p.superPropertyDepth++
	}
	body := p.parseFunctionBodyWithDirectives()
	if body != nil {
		p.checkFunctionScope(params, rest, body)
	}
	p.superPropertyDepth = savedSuperProp
	p.newTargetDepth = savedNewTarget
	p.tscNewTargetBad = savedTscNewTarget
	p.functionDepth = savedFunctionDepth
	p.inStaticBlock = savedInStaticBlock
	p.iterDepth, p.switchDepth = savedIter, savedSwitch
	p.inFunctionLike--
	p.labels = savedLabels
	p.strictMode = savedStrict
	return body
}

// parseMethodParameters parses an object-literal method's parameter list,
// where (as in its body) super properties are legal.
func (p *Parser) parseMethodParameters() ([]*Parameter, *RestParameter, error) {
	if !p.curTokenIs(lexer.LPAREN) {
		// expectPeekParenRecover found no '(': the list is missing.
		return []*Parameter{}, nil, nil
	}
	p.superPropertyDepth++
	defer func() { p.superPropertyDepth-- }()
	return p.parseFunctionParameters(false)
}

// parseFunctionBodyWithDirectives parses a function body block statement with
// directive prologue handling. This detects 'use strict' at the start of the
// function body and sets strict mode accordingly.
func (p *Parser) parseFunctionBodyWithDirectives() *BlockStatement {
	block := p.arena.NewBlockStatement()
	block.Token = p.curToken // The '{' token
	block.Statements = []Statement{}
	block.HoistedDeclarations = make(map[string]Expression)

	p.nextToken() // Consume '{'

	p.blockKinds = append(p.blockKinds, false)
	defer func() { p.blockKinds = p.blockKinds[:len(p.blockKinds)-1] }()

	// Track directive prologue - only string literals at the start count
	inDirectivePrologue := true
	// An earlier directive with a legacy octal escape becomes an error once a
	// later "use strict" directive makes the whole prologue strict.
	var octalDirective *lexer.Token

	for !p.curTokenIs(lexer.RBRACE) && !p.curTokenIs(lexer.EOF) {
		stmt := p.parseStatement()
		if p.abortToClassMember {
			p.addErrorWithCode(p.peekToken, errors.TS1005, "'}' expected.")
			block.EndPos = p.curToken.EndPos
			return block
		}
		if stmt != nil {
			block.Statements = appendFlatteningGroups(block.Statements, stmt)

			// Check for directive prologue ("use strict")
			if inDirectivePrologue {
				if exprStmt, ok := stmt.(*ExpressionStatement); ok {
					if strLit, ok := exprStmt.Expression.(*StringLiteral); ok {
						// See the matching comment in parseProgram: Directive Prologue
						// matching is on raw source text, so an escaped/line-continued
						// literal must not be recognized as "use strict".
						if strLit.Value == "use strict" && !strLit.HasEscape {
							if octalDirective != nil && !p.strictMode {
								p.addError(octalDirective, "Octal escape sequences are not allowed in strict mode.")
							}
							p.strictMode = true
						} else if strLit.Token.LegacyOctal && octalDirective == nil {
							octalDirective = strLit.Token
						}
						// Continue checking - multiple directives are allowed
					} else {
						inDirectivePrologue = false
					}
				} else {
					inDirectivePrologue = false
				}
			}

			// --- Hoisting Check ---
			// Duplicate function declarations are legal in a function body
			// (they are var-scoped); the last one wins.
			if exprStmt, isExprStmt := stmt.(*ExpressionStatement); isExprStmt && exprStmt.Expression != nil {
				if funcLit, isFuncLit := exprStmt.Expression.(*FunctionLiteral); isFuncLit && funcLit.Name != nil && !funcLit.Parenthesized {
					block.HoistedDeclarations[funcLit.Name.Value] = funcLit
				}
			}
		}
		p.nextToken()
	}

	if !p.curTokenIs(lexer.RBRACE) {
		p.peekError(lexer.RBRACE)
		if p.tscDiagnostics && p.canRecover() {
			// As in parseStatementListBlock: the body ends at EOF.
			block.EndPos = p.curToken.EndPos
			return block
		}
		return nil
	}

	block.EndPos = p.curToken.EndPos // curToken is the closing '}'
	return block
}

// --- Helper Methods ---

func (p *Parser) registerPrefix(tokenType lexer.TokenType, fn prefixParseFn) {
	p.prefixParseFns[tokenType] = fn
}

func (p *Parser) registerInfix(tokenType lexer.TokenType, fn infixParseFn) {
	p.infixParseFns[tokenType] = fn
}

// --- NEW: Helper methods for TYPE parsing functions ---
func (p *Parser) registerTypePrefix(tokenType lexer.TokenType, fn prefixParseFn) {
	p.typePrefixParseFns[tokenType] = fn
}

func (p *Parser) registerTypeInfix(tokenType lexer.TokenType, fn infixParseFn) {
	p.typeInfixParseFns[tokenType] = fn
}

func (p *Parser) curTokenIs(t lexer.TokenType) bool {
	return p.curToken.Type == t
}

// isContextualKeywordAsIdent checks if the current token is a contextual keyword
// that can be used as an identifier (e.g., set, get, from, of, as, async, static, type)
func (p *Parser) isContextualKeywordAsIdent() bool {
	return isContextualKeywordType(p.curToken.Type)
}

// isContextualKeywordType reports whether t is a contextual keyword: reserved
// in some grammar positions but a plain identifier everywhere else, including
// as an import/export binding name.
func isContextualKeywordType(t lexer.TokenType) bool {
	switch t {
	case lexer.SET, lexer.GET, lexer.FROM, lexer.OF, lexer.AS,
		lexer.ASYNC, lexer.STATIC, lexer.TYPE, lexer.READONLY,
		lexer.OVERRIDE, lexer.ABSTRACT, lexer.UNDEFINED, lexer.IS,
		lexer.SATISFIES, lexer.KEYOF, lexer.INFER:
		return true
	}
	return false
}

func (p *Parser) peekTokenIs(t lexer.TokenType) bool {
	return p.peekToken.Type == t
}

// peekIsIdentifierLike checks if the peek token is an identifier or contextual keyword
// that could be used as a name (variable, type, function, etc.)
func (p *Parser) peekIsIdentifierLike() bool {
	switch p.peekToken.Type {
	case lexer.IDENT, lexer.SET, lexer.GET, lexer.FROM, lexer.OF, lexer.AS,
		lexer.ASYNC, lexer.STATIC, lexer.TYPE, lexer.READONLY,
		lexer.OVERRIDE, lexer.ABSTRACT, lexer.IS, lexer.SATISFIES, lexer.KEYOF, lexer.INFER:
		return true
	}
	return false
}

// parseDeclaratorAnnotation parses a declarator's optional definite-assignment
// assertion (`let x!: T`) followed by its optional `: T` type annotation.
// Current token is the declarator name on entry.
//
// The `!` only counts as an assertion when a type annotation follows it;
// otherwise it is left for the expression parser so ASI can treat it as the
// start of the next statement (`let x` newline `!foo()`).
// Returns false if a type annotation was present but failed to parse.
func (p *Parser) parseDeclaratorAnnotation(d *VarDeclarator) bool {
	if p.peekTokenIs(lexer.BANG) && p.peekTokenIs2(lexer.COLON) {
		d.DefiniteAssignment = true
		p.nextToken() // Consume '!'
	}
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		p.nextToken() // Consume token starting the type expression
		d.TypeAnnotation = p.parseTypeExpression()
		if d.TypeAnnotation == nil {
			return false
		}
	}
	return true
}

// tscCertainArrowStart is the part of tsc's isParenthesizedArrowFunctionExpression
// that is certain from the tokens after '(' (the current token): `(...`,
// `(a:`, `(a?:`/`(a?,`/`(a?=`/`(a?)` and `(public a`.
func (p *Parser) tscCertainArrowStart() bool {
	if p.peekTokenIs(lexer.SPREAD) {
		return true
	}
	second := p.lookAhead(1)
	if isTscModifier(p.peekToken) && p.peekToken.Type != lexer.ASYNC && p.peekToken.Type != lexer.CONST && p.peekToken.Type != lexer.IN &&
		p.peekToken.Type != lexer.DEFAULT && p.peekToken.Type != lexer.EXPORT && isIdentifierOrKeywordToken(&second) {
		return true
	}
	if p.peekToken.Type != lexer.IDENT && p.peekToken.Type != lexer.THIS {
		return false
	}
	switch second.Type {
	case lexer.COLON:
		return true
	case lexer.QUESTION:
		third := p.lookAhead(2)
		switch third.Type {
		case lexer.COLON, lexer.COMMA, lexer.ASSIGN, lexer.RPAREN:
			return true
		}
	}
	return false
}

// peekTokenIs2 checks if the token after peekToken matches the given type
// This requires looking ahead 2 tokens from current position
func (p *Parser) peekTokenIs2(t lexer.TokenType) bool {
	// Use lookAhead to properly look at token after peekToken without corrupting lexer state
	// pos=1 returns the token after peekToken
	token := p.lookAhead(1)
	return token.Type == t
}

// lookAhead returns the token at position 'pos' ahead of peekToken
// pos=0 returns peekToken, pos=1 returns the token after peekToken, etc.
// Uses lexer state save/restore to avoid corrupting parser state
// scanAhead calls fn with the tokens from lookAhead(from) on, in one pass
// over the lexer (lookAhead(i) in a loop re-lexes from the start each time),
// until fn returns false or EOF has been passed. from must be at least 1.
func (p *Parser) scanAhead(from int, fn func(tok lexer.Token) bool) {
	savedState := p.l.SaveState()
	savedCur := p.curToken
	savedPeek := p.peekToken
	defer func() {
		p.l.RestoreState(savedState)
		p.curToken = savedCur
		p.peekToken = savedPeek
	}()
	for i := 1; ; i++ {
		tok := p.l.NextToken()
		if i < from {
			continue
		}
		if !fn(tok) || tok.Type == lexer.EOF {
			return
		}
	}
}

func (p *Parser) lookAhead(pos int) lexer.Token {
	if pos == 0 {
		return *p.peekToken
	}

	// Save complete lexer state
	savedState := p.l.SaveState()
	savedCur := p.curToken
	savedPeek := p.peekToken

	// Advance pos times to get to the desired position
	// The lexer is positioned to return the token after peekToken,
	// so pos=1 needs 1 call, pos=2 needs 2 calls, etc.
	var token lexer.Token
	for i := 0; i < pos; i++ {
		token = p.l.NextToken()
	}

	// Restore complete lexer state
	p.l.RestoreState(savedState)
	p.curToken = savedCur
	p.peekToken = savedPeek

	return token
}

// expectPeek checks the type of the next token and advances if it matches.
// If it doesn't match, it adds an error.
func (p *Parser) expectPeek(t lexer.TokenType) bool {
	if p.peekTokenIs(t) {
		p.nextToken()
		return true
	} else {
		p.peekError(t)
		return false
	}
}

// isKeywordThatCanBeIdentifier checks if a token type is a keyword that can be used as an identifier
func (p *Parser) isKeywordThatCanBeIdentifier(tokenType lexer.TokenType) bool {
	// In JavaScript/TypeScript, all keywords can be used as property names in object literals
	// This matches the list in parsePropertyName()
	switch tokenType {
	case lexer.DELETE, lexer.GET, lexer.SET, lexer.IF, lexer.ELSE, lexer.FOR, lexer.WHILE, lexer.FUNCTION,
		lexer.RETURN, lexer.THROW, lexer.LET, lexer.CONST, lexer.TRUE, lexer.FALSE, lexer.NULL,
		lexer.UNDEFINED, lexer.THIS, lexer.NEW, lexer.TYPEOF, lexer.VOID, lexer.AS, lexer.SATISFIES,
		lexer.IN, lexer.INSTANCEOF, lexer.DO, lexer.ENUM, lexer.FROM, lexer.CATCH, lexer.FINALLY,
		lexer.TRY, lexer.SWITCH, lexer.CASE, lexer.DEFAULT, lexer.BREAK, lexer.CONTINUE, lexer.CLASS,
		lexer.STATIC, lexer.READONLY, lexer.PUBLIC, lexer.PRIVATE, lexer.PROTECTED, lexer.ABSTRACT,
		lexer.OVERRIDE, lexer.IMPORT, lexer.EXPORT, lexer.YIELD, lexer.AWAIT, lexer.VAR, lexer.TYPE, lexer.KEYOF,
		lexer.INFER, lexer.IS, lexer.OF, lexer.INTERFACE, lexer.EXTENDS, lexer.IMPLEMENTS, lexer.SUPER, lexer.WITH,
		lexer.ASYNC, lexer.DEBUGGER: // all keywords can be used as property names
		return true
	default:
		return false
	}
}

// canStartExpression checks if a token can be the start of an expression
// This is used to determine if 'await' should be parsed as an AwaitExpression or as an Identifier
func (p *Parser) canStartExpression(t *lexer.Token) bool {
	switch t.Type {
	case lexer.IDENT, lexer.NUMBER, lexer.BIGINT, lexer.STRING, lexer.REGEX_LITERAL,
		lexer.TEMPLATE_START, lexer.TRUE, lexer.FALSE, lexer.NULL, lexer.UNDEFINED,
		lexer.THIS, lexer.NEW, lexer.IMPORT, lexer.FUNCTION, lexer.ASYNC, lexer.CLASS,
		lexer.BANG, lexer.MINUS, lexer.PLUS, lexer.BITWISE_NOT, lexer.TYPEOF, lexer.VOID,
		lexer.DELETE, lexer.YIELD, lexer.AWAIT, lexer.INC, lexer.DEC,
		lexer.LPAREN, lexer.LT, lexer.IF, lexer.LBRACKET, lexer.LBRACE, lexer.SPREAD,
		lexer.SUPER, lexer.GET, lexer.SET, lexer.LET, lexer.THROW, lexer.RETURN:
		return true
	default:
		// Contextual keywords (type, as, of, abstract, ...) are identifier references.
		return isContextualKeywordType(t.Type)
	}
}

// curTokenIsIdentLike returns true if the current token is IDENT or a contextual keyword usable as an identifier.
func (p *Parser) curTokenIsIdentLike() bool {
	switch p.curToken.Type {
	case lexer.IDENT, lexer.YIELD, lexer.GET, lexer.SET, lexer.THROW, lexer.RETURN, lexer.LET, lexer.AWAIT,
		lexer.STATIC, lexer.IMPLEMENTS, lexer.INTERFACE, lexer.PRIVATE, lexer.PROTECTED, lexer.PUBLIC, lexer.OF, lexer.FROM,
		lexer.TYPE, lexer.AS, lexer.ASYNC, lexer.UNDEFINED, lexer.NULL, lexer.READONLY, lexer.OVERRIDE, lexer.ABSTRACT, lexer.IS,
		lexer.SATISFIES:
		return true
	}
	return false
}

// expectPeekIdentifierOrKeyword accepts IDENT or a contextual keyword usable as
// an identifier (the same set curTokenIsIdentLike recognizes for binding
// position - not isKeywordThatCanBeIdentifier's broader property-name set,
// which includes reserved words like `true`/`this`/`super` that are never
// valid binding names). Returns true if peek qualifies and advances.
func (p *Parser) expectPeekIdentifierOrKeyword() bool {
	switch p.peekToken.Type {
	case lexer.IDENT, lexer.YIELD, lexer.GET, lexer.SET, lexer.THROW, lexer.RETURN, lexer.LET, lexer.AWAIT,
		lexer.STATIC, lexer.IMPLEMENTS, lexer.INTERFACE, lexer.PRIVATE, lexer.PROTECTED, lexer.PUBLIC, lexer.OF, lexer.FROM,
		lexer.TYPE, lexer.AS, lexer.ASYNC, lexer.UNDEFINED, lexer.READONLY, lexer.OVERRIDE, lexer.ABSTRACT, lexer.IS,
		lexer.SATISFIES:
		p.nextToken()
		return true
	default:
		msg := fmt.Sprintf("expected identifier or destructuring pattern after '%s', got %s", p.curToken.Literal, p.peekToken.Type)
		p.addError(p.peekToken, msg)
		return false
	}
}

// --- Error Handling ---

func (p *Parser) peekError(t lexer.TokenType) {
	// Fast path: skip formatting if we've hit the error limit
	if len(p.errors) >= 1000 {
		return
	}
	// Punctuation token types are their own source text, which is what TS1005
	// names; a missing identifier is TS1003 instead.
	if t == lexer.IDENT {
		p.addErrorWithCode(p.peekToken, errors.TS1003, "Identifier expected.")
		return
	}
	p.addErrorWithCode(p.peekToken, errors.TS1005, fmt.Sprintf("'%s' expected.", t))
}

func (p *Parser) noPrefixParseFnError(t lexer.TokenType) {
	// Fast path: skip formatting if we've hit the error limit
	if len(p.errors) >= 1000 {
		return
	}
	if t == lexer.ILLEGAL {
		if len(p.curToken.Diags) == 0 {
			p.reportIllegalToken(p.curToken)
		}
		return
	}
	p.addErrorWithCode(p.curToken, errors.TS1109, "Expression expected.")
}

// reportIllegalToken reports the scanner diagnostic for an ILLEGAL token. In
// tsc mode an unterminated block comment is "'*/' expected." at its end.
func (p *Parser) reportIllegalToken(tok *lexer.Token) {
	if p.tscDiagnostics && tok.Literal == "Unterminated multiline comment" && p.source != nil && tok.EndPos <= len(p.source.Content) {
		text := p.source.Content[tok.StartPos:tok.EndPos]
		line, col := tok.Line, tok.Column
		if i := strings.LastIndexByte(text, '\n'); i >= 0 {
			line += strings.Count(text, "\n")
			col = len(utf16.Encode([]rune(text[i+1:]))) + 1
		} else {
			col += len(utf16.Encode([]rune(text)))
		}
		at := &lexer.Token{Type: lexer.EOF, Line: line, Column: col, StartPos: tok.EndPos, EndPos: tok.EndPos}
		p.addErrorWithCode(at, "TS1010", "'*/' expected.")
		return
	}
	p.addErrorWithCode(tok, errors.TS1127, illegalTokenMessage(tok))
}

// illegalTokenMessage describes an ILLEGAL token. For malformed literals the
// lexer puts a description in Literal; a lone bad character has itself there.
func illegalTokenMessage(tok *lexer.Token) string {
	if len(tok.Literal) > 1 && strings.Contains(tok.Literal, " ") {
		return tok.Literal + "."
	}
	return "Invalid character."
}

// --- Precedence Helper ---
func (p *Parser) peekPrecedence() int {
	if p.noIn && p.peekToken.Type == lexer.IN {
		return LOWEST
	}
	// `f<T>(x)` binds like a call, also as an operand: `1 + f<number>(2)`
	// (tsc's parseCallExpressionRest), not `(1 + f) < ...`.
	if p.peekToken.Type == lexer.LT && p.typeArgumentsCallFollows() {
		return CALL
	}
	if p.peekIsTypeArgumentShift() && p.typeArgumentsCallFollows() {
		p.splitPeekLess()
		return CALL
	}
	if p, ok := precedences[p.peekToken.Type]; ok {
		return p
	}
	return LOWEST
}

// withIn parses with tsc's disallowIn context cleared: nested brackets,
// parentheses and bodies may use `in` again inside a for-statement head.
func (p *Parser) withIn() func() {
	saved := p.noIn
	p.noIn = false
	return func() { p.noIn = saved }
}

// typeArgumentsCallFollows reports whether the '<' after the current token
// opens type arguments followed by a call's '(' or a tagged template.
func (p *Parser) typeArgumentsCallFollows() bool {
	// The callee ends in a name (a contextual keyword too: `box.get<T>()`),
	// a call or an element access.
	switch p.curToken.Type {
	case lexer.RPAREN, lexer.RBRACKET:
	default:
		if !isIdentifierLike(p.curToken.Literal) {
			return false
		}
	}
	savedCur, savedPeek := p.curToken, p.peekToken
	savedErrorCount := len(p.errors)
	lexerState := p.l.SaveState()
	p.splitPeekLess()
	p.nextToken() // '<'
	var typeArgs []Expression
	var err error
	p.speculatively(func() { typeArgs, err = p.parseTypeArguments() })
	follows := err == nil && len(typeArgs) > 0 && (p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.TEMPLATE_START))
	p.l.RestoreState(lexerState)
	p.curToken, p.peekToken = savedCur, savedPeek
	if len(p.errors) > savedErrorCount {
		p.errors = p.errors[:savedErrorCount]
	}
	return follows
}

func (p *Parser) curPrecedence() int {
	if p, ok := precedences[p.curToken.Type]; ok {
		return p
	}
	return LOWEST
}

// isCompoundAssignmentToken reports whether t is one of the compound
// assignment operators (+=, -=, *=, /=, %=, **=, &=, |=, ^=, <<=, >>=, >>>=,
// &&=, ||=, ??=) - i.e. an assignment-precedence token other than bare '='.
func (p *Parser) isCompoundAssignmentToken(t lexer.TokenType) bool {
	switch t {
	case lexer.PLUS_ASSIGN, lexer.MINUS_ASSIGN, lexer.ASTERISK_ASSIGN, lexer.SLASH_ASSIGN,
		lexer.REMAINDER_ASSIGN, lexer.EXPONENT_ASSIGN,
		lexer.BITWISE_AND_ASSIGN, lexer.BITWISE_OR_ASSIGN, lexer.BITWISE_XOR_ASSIGN,
		lexer.LEFT_SHIFT_ASSIGN, lexer.RIGHT_SHIFT_ASSIGN, lexer.UNSIGNED_RIGHT_SHIFT_ASSIGN,
		lexer.LOGICAL_AND_ASSIGN, lexer.LOGICAL_OR_ASSIGN, lexer.COALESCE_ASSIGN:
		return true
	default:
		return false
	}
}

// -- Prefix Parse Functions --

// parsePrefixExpression handles expressions like !expr or -expr
func (p *Parser) parsePrefixExpression() Expression {
	expression := p.arena.NewPrefixExpression()
	expression.Token = p.curToken
	expression.Operator = p.curToken.Literal

	p.nextToken() // Consume the operator

	expression.Right = p.parseExpression(PREFIX) // Parse the right-hand side with PREFIX precedence

	// ECMA-262 13.5.1.1: delete of a private reference is an early error.
	if expression.Operator == "delete" && isPrivateReference(expression.Right) {
		p.addSemanticErrorWithCode(expression.Token, "TS18011", "The operand of a 'delete' operator cannot be a private identifier.")
	}

	return expression
}

// parseTypeofExpression parses a typeof expression.
func (p *Parser) parseTypeofExpression() Expression {
	expression := &TypeofExpression{
		Token: p.curToken, // The 'typeof' token
	}

	p.nextToken() // Move past 'typeof'

	// Parse the operand with PREFIX precedence
	expression.Operand = p.parseExpression(PREFIX)
	if expression.Operand == nil {
		p.addError(p.curToken, "expected expression after 'typeof'")
		return nil
	}

	// `typeof f<T>`: an instantiation expression operand (type arguments are erased).
	if p.peekTokenIs(lexer.LT) {
		switch expression.Operand.(type) {
		case *Identifier, *MemberExpression:
			savedCur, savedPeek, savedErrs := p.curToken, p.peekToken, len(p.errors)
			state := p.l.SaveState()
			var targs []Expression
			p.speculatively(func() { targs = p.tryParseTypeArguments() })
			if len(targs) == 0 || !p.canFollowTypeArgumentsInExpression() {
				p.l.RestoreState(state)
				p.curToken, p.peekToken = savedCur, savedPeek
				if len(p.errors) > savedErrs {
					p.errors = p.errors[:savedErrs]
				}
			}
		}
	}

	return expression
}

// parseYieldExpression handles yield expressions in generator functions or yield as identifier
func (p *Parser) parseYieldExpression() Expression {
	yieldToken := p.curToken

	// If we're inside a generator, always treat as yield expression
	if p.inGenerator > 0 {
		if debugParser {
			fmt.Printf("[PARSER] Parsing yield expression (inGenerator=%d)\n", p.inGenerator)
		}

		expression := &YieldExpression{
			Token: yieldToken, // The 'yield' token
		}

		// Check if next token is yield* delegation.
		// Per ECMAScript grammar: yield [no LineTerminator here] * AssignmentExpression
		// The "no LineTerminator" restriction is between 'yield' and '*', NOT between
		// '*' and the delegated expression - that expression is mandatory and may
		// legally start on the following line (see issue #464).
		if p.peekTokenIs(lexer.ASTERISK) && p.peekToken.Line == yieldToken.Line {
			p.nextToken() // Move to '*'
			expression.Delegate = true
		}

		if expression.Delegate {
			// yield* always requires a delegated AssignmentExpression, regardless of
			// whether it appears on the same line as the '*' or the next one.
			p.nextToken()
			expression.Value = p.parseExpression(ASSIGNMENT)
		} else {
			// yield can have an optional value.
			// Per ECMAScript: yield [no LineTerminator here] AssignmentExpression
			// If there's a newline after yield, ASI inserts a semicolon (yield has no value)
			yieldLine := yieldToken.Line

			// Check if there's an expression following yield
			// Don't try to parse if:
			// 1. There's a newline after yield (ASI applies)
			// 2. Next token is closing punctuation, comma, or statement terminator
			if p.peekToken.Line == yieldLine &&
				!p.peekTokenIs(lexer.SEMICOLON) && !p.peekTokenIs(lexer.RBRACE) &&
				!p.peekTokenIs(lexer.RBRACKET) && !p.peekTokenIs(lexer.RPAREN) &&
				!p.peekTokenIs(lexer.COMMA) && !p.peekTokenIs(lexer.EOF) &&
				!p.peekTokenIs(lexer.COLON) { // for switch cases and object properties
				// Advance to the value expression
				p.nextToken()
				// Parse the value to yield with ASSIGNMENT precedence (stops at commas)
				// This prevents yield from consuming comma operators in contexts like object literals
				expression.Value = p.parseExpression(ASSIGNMENT)
				if expression.Value == nil {
					// If parsing failed, treat as yield with no value
					expression.Value = nil
				}
			}
		}

		return expression
	}

	// Not in generator context - use heuristic to determine if yield is identifier or error
	// Heuristic: if followed by punctuation/operators that suggest end of statement or usage as value,
	// treat as identifier. Otherwise, it's likely an error (yield expression outside generator).

	// Special case: yield => expr is a shorthand arrow function with yield as parameter
	if p.peekTokenIs(lexer.ARROW) {
		p.nextToken() // Consume 'yield' (now at '=>')
		ident := &Identifier{Token: yieldToken, Value: yieldToken.Literal}
		param := &Parameter{
			Token:          yieldToken,
			Name:           ident,
			TypeAnnotation: nil,
		}
		return p.parseArrowFunctionBodyAndFinish(yieldToken, nil, []*Parameter{param}, nil, nil, false)
	}

	// Common identifier contexts: yield), yield,, yield;, yield}, yield], yield.prop, yield + x, yield()
	if p.peekTokenIs(lexer.RPAREN) || p.peekTokenIs(lexer.COMMA) ||
		p.peekTokenIs(lexer.SEMICOLON) || p.peekTokenIs(lexer.RBRACE) ||
		p.peekTokenIs(lexer.RBRACKET) || p.peekTokenIs(lexer.EOF) ||
		p.peekTokenIs(lexer.COLON) || // for object properties
		p.peekTokenIs(lexer.DOT) || // for member access
		p.peekTokenIs(lexer.LBRACKET) || // for computed member access yield[x]
		p.peekTokenIs(lexer.LPAREN) || // for function calls yield()
		p.peekTokenIs(lexer.ASSIGN) || // for assignments
		p.peekTokenIs(lexer.PLUS) || p.peekTokenIs(lexer.MINUS) ||
		p.peekTokenIs(lexer.ASTERISK) || p.peekTokenIs(lexer.SLASH) ||
		p.peekTokenIs(lexer.GT) || p.peekTokenIs(lexer.LT) ||
		p.peekTokenIs(lexer.EQ) || p.peekTokenIs(lexer.NOT_EQ) {
		// Treat as identifier in non-generator context
		return &Identifier{Token: yieldToken, Value: yieldToken.Literal}
	}

	// Otherwise, parse as yield expression (will be caught as error by type checker)
	expression := &YieldExpression{
		Token: yieldToken,
	}

	if p.peekTokenIs(lexer.ASTERISK) {
		p.nextToken() // Move to '*'
		expression.Delegate = true
	}

	if !p.peekTokenIs(lexer.SEMICOLON) && !p.peekTokenIs(lexer.RBRACE) &&
		!p.peekTokenIs(lexer.RBRACKET) && !p.peekTokenIs(lexer.RPAREN) &&
		!p.peekTokenIs(lexer.COMMA) && !p.peekTokenIs(lexer.EOF) &&
		!p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Advance to value expression
		expression.Value = p.parseExpression(LOWEST)
	}

	return expression
}

// parseAsyncExpression handles async function expressions and async arrow functions
// async function() { ... }
// async () => { ... }
// async x => x
// Also handles 'async' as a regular identifier when not followed by function syntax
func (p *Parser) parseAsyncExpression() Expression {
	asyncToken := p.curToken // Save the 'async' token

	// `async => body`: an arrow function whose parameter is named async
	if p.peekTokenIs(lexer.ARROW) {
		ident := &Identifier{Token: asyncToken, Value: "async"}
		p.nextToken() // Move to '=>'
		param := &Parameter{Token: asyncToken, Name: ident}
		return p.parseArrowFunctionBodyAndFinish(asyncToken, nil, []*Parameter{param}, nil, nil, false)
	}

	// `async <T>(x: T) => body`: try the generic async arrow before treating
	// `async <` as a comparison.
	if p.peekTokenIs(lexer.LT) && p.peekToken.Line == asyncToken.Line {
		savedState := p.l.SaveState()
		savedCur, savedPeek, savedErrs := p.curToken, p.peekToken, len(p.errors)
		p.nextToken() // '<'
		if arrow, failed := p.tryParseGenericArrow(true, asyncToken); arrow != nil || !failed {
			return arrow
		}
		p.l.RestoreState(savedState)
		p.curToken, p.peekToken = savedCur, savedPeek
		if len(p.errors) > savedErrs {
			p.errors = p.errors[:savedErrs]
		}
	}

	// Before consuming 'async', check if it's being used as a regular identifier
	// (e.g., in ternary: async ? x : y, or in array: [a, async, b])
	if p.peekTokenIs(lexer.QUESTION) || p.peekTokenIs(lexer.COMMA) ||
		p.peekTokenIs(lexer.RBRACKET) || p.peekTokenIs(lexer.RPAREN) ||
		p.peekTokenIs(lexer.RBRACE) || p.peekTokenIs(lexer.SEMICOLON) ||
		p.peekTokenIs(lexer.COLON) || p.peekTokenIs(lexer.DOT) ||
		p.peekTokenIs(lexer.PLUS) || p.peekTokenIs(lexer.MINUS) ||
		p.peekTokenIs(lexer.ASTERISK) || p.peekTokenIs(lexer.SLASH) ||
		p.peekTokenIs(lexer.EQ) || p.peekTokenIs(lexer.NOT_EQ) ||
		p.peekTokenIs(lexer.LT) || p.peekTokenIs(lexer.GT) ||
		p.peekTokenIs(lexer.LE) || p.peekTokenIs(lexer.GE) ||
		p.peekTokenIs(lexer.LOGICAL_AND) || p.peekTokenIs(lexer.LOGICAL_OR) ||
		p.peekTokenIs(lexer.COALESCE) || p.peekTokenIs(lexer.ASSIGN) ||
		p.peekTokenIs(lexer.AS) || p.peekTokenIs(lexer.INSTANCEOF) ||
		p.peekTokenIs(lexer.IN) {
		// 'async' is being used as a regular identifier
		return &Identifier{Token: asyncToken, Value: "async"}
	}

	// ECMAScript spec: async [no LineTerminator here] function/ArrowParameters
	// If there's a newline between async and the next token that could start
	// async function syntax, treat 'async' as a standalone identifier
	hasNewlineAfterAsync := p.peekToken.Line > asyncToken.Line
	if hasNewlineAfterAsync {
		// 'async' followed by newline is just an identifier reference
		return &Identifier{Token: asyncToken, Value: "async"}
	}

	// Remember the position at 'async' so that `async(...)` which turns out
	// not to be an arrow head can be re-read as a call to a function named
	// async.
	asyncState := p.l.SaveState()
	asyncCur, asyncPeek := p.curToken, p.peekToken

	p.nextToken() // Move past 'async'

	// async <T>(x: T) => body
	if p.curTokenIs(lexer.LT) {
		if arrow, failed := p.tryParseGenericArrow(true, asyncToken); arrow != nil || !failed {
			return arrow
		}
	}

	// Check if this is an async function expression
	if p.curTokenIs(lexer.FUNCTION) {
		fnExpr := p.parseFunctionLiteral(true)
		if fl, ok := fnExpr.(*FunctionLiteral); ok {
			fl.SourceStart = asyncToken.StartPos + 1 // source text starts at 'async'
		}
		return fnExpr
	}

	// Check if this is an async arrow function with single parameter: async x => x
	// The parameter can be an identifier or a contextual keyword used as identifier (e.g., 'of')
	if (p.curTokenIs(lexer.IDENT) || p.isKeywordThatCanBeIdentifier(p.curToken.Type) || p.curTokenIs(lexer.OF)) && p.peekTokenIs(lexer.ARROW) {
		ident := &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		p.nextToken() // Move to '=>'
		param := &Parameter{
			Token:          ident.Token,
			Name:           ident,
			TypeAnnotation: nil,
		}
		return p.parseArrowFunctionBodyAndFinish(asyncToken, nil, []*Parameter{param}, nil, nil, true)
	}

	// Check if this is an async arrow function with parenthesized parameters: async () => ...
	if p.curTokenIs(lexer.LPAREN) {
		startErrors := len(p.errors)

		// parseParameterList expects curToken to be LPAREN
		var params []*Parameter
		var restParam *RestParameter
		p.speculatively(func() { params, restParam, _ = p.parseParameterList() })

		if params != nil && p.curTokenIs(lexer.RPAREN) && p.peekTokenIs(lexer.ARROW) {
			p.nextToken() // Consume ')', cur is now '=>'
			p.errors = p.errors[:startErrors]
			return p.parseArrowFunctionBodyAndFinish(asyncToken, nil, params, restParam, nil, true)
		} else if params != nil && p.curTokenIs(lexer.RPAREN) && p.peekTokenIs(lexer.COLON) {
			// async (params): ReturnType => body
			p.nextToken() // Consume ')', cur is now ':'
			p.nextToken() // Consume ':', cur is start of type
			p.errors = p.errors[:startErrors]
			returnTypeAnnotation := p.parseTypeExpression()
			if !p.expectPeek(lexer.ARROW) {
				return nil
			}
			return p.parseArrowFunctionBodyAndFinish(asyncToken, nil, params, restParam, returnTypeAnnotation, true)
		}
		// Not an arrow head: `async(...)` is a call to a function named
		// async. Back up to 'async' and let the infix loop parse the call.
		p.l.RestoreState(asyncState)
		p.curToken, p.peekToken = asyncCur, asyncPeek
		p.errors = p.errors[:startErrors]
		return &Identifier{Token: asyncToken, Value: "async"}
	}

	// If we get here, it's an invalid async expression. When `async` precedes a
	// declaration that has no asynchronous form — a class, enum, interface or
	// module — TypeScript reads it as a misplaced modifier rather than a broken
	// expression, and says so at the `async` itself.
	if p.startsDeclarationWithNoAsyncForm() {
		p.addErrorWithCode(asyncToken, errors.TS1042, "'async' modifier cannot be used here.")
	} else {
		p.addError(asyncToken, fmt.Sprintf("unexpected token after 'async': %s", p.curToken.Type))
	}
	return &Identifier{Token: asyncToken, Value: "async"}
}

// startsDeclarationWithNoAsyncForm reports whether the current token begins a
// declaration that can never be asynchronous. `async` in front of one of these
// is a misplaced modifier (TS1042) rather than a malformed expression.
// `namespace` and `module` are contextual keywords, so they arrive as
// identifiers.
func (p *Parser) startsDeclarationWithNoAsyncForm() bool {
	switch p.curToken.Type {
	case lexer.CLASS, lexer.ENUM, lexer.INTERFACE:
		return true
	case lexer.IDENT:
		return p.curToken.Literal == "namespace" || p.curToken.Literal == "module"
	}
	return false
}

// awaitOperandFollowsOnSameLine is tsc's test for `await` outside an async
// context being an await expression: an identifier, keyword value or literal
// follows on the same line (`await foo`, `await 1`), as opposed to an operator
// or a call (`await(x)`, `await + 1`).
func (p *Parser) awaitOperandFollowsOnSameLine() bool {
	if p.peekToken.Line != p.curToken.Line {
		return false
	}
	switch p.peekToken.Type {
	case lexer.IDENT, lexer.NUMBER, lexer.STRING, lexer.NEW, lexer.THIS, lexer.TRUE, lexer.FALSE, lexer.NULL:
		return true
	}
	return false
}

// parseAwaitExpression handles await expressions
// await <expression>
// Note: We parse await expressions when await is followed by a valid expression start.
// If await is not followed by a valid expression (e.g., `;`, `,`, `)`), we treat it as an identifier.
// This allows `await` to be used as a variable/parameter name in non-async contexts.
func (p *Parser) parseAwaitExpression() Expression {
	awaitToken := p.curToken

	// In non-async function contexts (when not nested inside an async function),
	// 'await' is a valid identifier, not a keyword.
	// This allows `function await() {}` and `await(null)` as a function call.
	// But at top level or inside async functions, 'await' is the await expression keyword.
	if p.inNonAsyncFunction > 0 && p.inAsyncFunction == 0 {
		if !p.awaitOperandFollowsOnSameLine() {
			return &Identifier{
				Token: awaitToken,
				Value: awaitToken.Literal, // "await"
			}
		}
		// `await x` outside an async function: tsc reads it as an await
		// expression and reports where it is not allowed.
		p.addSemanticErrorWithCode(awaitToken, "TS1308",
			"'await' expressions are only allowed within async functions and at the top levels of modules.")
	}

	// Special case: await => expr is a shorthand arrow function with await as parameter
	// This is valid in script mode (non-module, non-async)
	if p.peekTokenIs(lexer.ARROW) {
		p.nextToken() // Consume 'await' (now at '=>')
		ident := &Identifier{Token: awaitToken, Value: awaitToken.Literal}
		param := &Parameter{
			Token:          awaitToken,
			Name:           ident,
			TypeAnnotation: nil,
		}
		return p.parseArrowFunctionBodyAndFinish(awaitToken, nil, []*Parameter{param}, nil, nil, false)
	}

	// Check if the next token can start an expression
	// If not, treat 'await' as an identifier instead of an expression keyword
	if !p.canStartExpression(p.peekToken) {
		// 'await' used as identifier in a context where no expression follows
		return &Identifier{
			Token: awaitToken,
			Value: awaitToken.Literal, // "await"
		}
	}

	expression := &AwaitExpression{
		Token: p.curToken, // The 'await' token
	}

	p.nextToken() // Move past 'await'

	// Parse the expression to await with prefix precedence
	// (higher than assignment but lower than most operators)
	expression.Argument = p.parseExpression(PREFIX)
	if expression.Argument == nil {
		p.addError(p.curToken, "expected expression after 'await'")
		return nil
	}

	return expression
}

// parseTypeAssertionExpression handles type assertion expressions like (value as Type)
func (p *Parser) parseTypeAssertionExpression(left Expression) Expression {
	expression := &TypeAssertionExpression{
		Token:      p.curToken, // The 'as' token
		Expression: left,       // The expression being asserted
	}

	p.nextToken() // Move past 'as'

	// Special case: `as const` (const assertion) — treat as `as any` for now
	// since we don't have a separate ConstType; the expression still compiles.
	if p.curTokenIs(lexer.CONST) {
		expression.TargetType = &Identifier{Token: p.curToken, Value: "const"}
		return expression
	}

	// Parse the target type expression
	expression.TargetType = p.parseTypeExpression()
	if expression.TargetType == nil {
		p.addError(p.curToken, "expected type after 'as'")
		return nil
	}

	return expression
}

func (p *Parser) parseSatisfiesExpression(left Expression) Expression {
	expression := &SatisfiesExpression{
		Token:      p.curToken, // The 'satisfies' token
		Expression: left,       // The expression being validated
	}

	p.nextToken() // Move past 'satisfies'

	// Parse the target type expression
	expression.TargetType = p.parseTypeExpression()
	if expression.TargetType == nil {
		p.addError(p.curToken, "expected type after 'satisfies'")
		return nil
	}

	return expression
}

// parseGroupedExpression handles expressions like (expr) OR arrow functions like () => expr or (a, b) => expr
func (p *Parser) parseGroupedExpression() Expression {
	if !p.jsFile || p.jsdocSub {
		return p.parseGroupedExpressionCore()
	}
	start := p.curToken.StartPos
	expr := p.parseGroupedExpressionCore()
	if expr == nil {
		return expr
	}
	return p.applyJSDocCast(start, expr)
}

func (p *Parser) parseGroupedExpressionCore() Expression {
	defer p.withIn()()
	noArrowReturnType := p.noArrowReturnType
	p.noArrowReturnType = false
	defer func() { p.noArrowReturnType = noArrowReturnType }()
	// Save complete lexer state for proper backtracking
	startState := p.l.SaveState()
	startCur := p.curToken
	startPeek := p.peekToken
	startErrors := len(p.errors)
	debugPrint("parseGroupedExpression: Starting at pos %d, cur='%s', peek='%s'", startState.Position, startCur.Literal, startPeek.Literal)

	// --- Attempt to parse as Arrow Function Parameters ---
	if p.curTokenIs(lexer.LPAREN) && !p.notParenthesizedArrow[startCur.StartPos] {
		debugPrint("parseGroupedExpression: Attempting arrow param parse...")
		var params []*Parameter
		var restParam *RestParameter
		tscArrow := p.tscDiagnostics && p.canRecover() && p.tscCertainArrowStart()
		p.speculatively(func() { params, restParam, _ = p.parseParameterList() }) // Consumes up to and including ')'
		if tscArrow && (params == nil || !p.curTokenIs(lexer.RPAREN) || (!p.peekTokenIs(lexer.ARROW) && !p.peekTokenIs(lexer.COLON) && !p.peekTokenIs(lexer.LBRACE))) {
			// tsc's isParenthesizedArrowFunctionExpression is certain here
			// (`(a:`, `(...`): parse an arrow function with recovery.
			p.l.RestoreState(startState)
			p.curToken = startCur
			p.peekToken = startPeek
			p.errors = p.errors[:startErrors]
			params, restParam, _ = p.parseParameterListRecover(false)
			if !p.curTokenIs(lexer.RPAREN) {
				p.expectPeekRecover(lexer.RPAREN)
			}
			var ret Expression
			if p.peekTokenIs(lexer.COLON) {
				p.nextToken()
				p.nextToken()
				ret = p.parseTypeExpression()
			}
			p.expectPeekRecover(lexer.ARROW)
			p.noArrowReturnType = noArrowReturnType
			return p.parseArrowFunctionBodyAndFinish(startCur, nil, params, restParam, ret, false)
		}

		// tsc's isParenthesizedArrowFunctionExpression is certain for `()`
		// followed by '{' or ':', and for a parameter list using parameter-only
		// syntax; it then parses an arrow function whose '=>' may be missing.
		definite := params != nil && p.curTokenIs(lexer.RPAREN) && p.canRecover() && arrowParamsAreDefinite(params, restParam)
		if definite && p.peekTokenIs(lexer.LBRACE) && len(params) == 0 && restParam == nil {
			p.errors = p.errors[:startErrors]
			p.expectPeekRecover(lexer.ARROW)
			p.noArrowReturnType = noArrowReturnType
			return p.parseArrowFunctionBodyAndFinish(startCur, nil, params, restParam, nil, false)
		}

		// Case 1: Arrow function with params, NO return type annotation: (a, b) => body
		if params != nil && p.curTokenIs(lexer.RPAREN) && p.peekTokenIs(lexer.ARROW) {
			debugPrint("parseGroupedExpression: Successfully parsed arrow params: %v, found '=>' next.", params)
			p.nextToken() // Consume ')', Now curToken is '=>'
			debugPrint("parseGroupedExpression: Consumed ')', cur is now '=>'")
			p.errors = p.errors[:startErrors] // Clear errors from backtrack attempt
			p.noArrowReturnType = noArrowReturnType
			return p.parseArrowFunctionBodyAndFinish(startCur, nil, params, restParam, nil, false) // No return type annotation

			// Case 2: Arrow function with params AND return type annotation: (a: T, b: U): R => body
			// We need to save state here too, because ): might NOT be a return type annotation
			// (e.g., in nested ternary: a ? b : (obj) : c - the ): c is ternary alternate, not arrow)
		} else if params != nil && p.curTokenIs(lexer.RPAREN) && p.peekTokenIs(lexer.COLON) {
			debugPrint("parseGroupedExpression: Successfully parsed arrow params: %v, found ':' next - could be return type annotation.", params)

			p.nextToken() // Consume ')' so curToken is ':'
			p.nextToken() // Consume ':', cur is start of type (e.g., 'number')
			debugPrint("parseGroupedExpression: Consumed ':', cur='%s' (%s)", p.curToken.Literal, p.curToken.Type)

			var returnTypeAnnotation Expression
			p.speculatively(func() { returnTypeAnnotation = p.parseTypeExpression() }) // Consumes type, cur is last token of type (e.g., 'number')

			// Check if the token *after* the type annotation is '=>'
			if returnTypeAnnotation != nil && p.peekTokenIs(lexer.ARROW) {
				// AFTER parseTypeExpression, curToken is the *last* token of the type annotation.
				debugPrint("parseGroupedExpression: Parsed return type annotation %T. cur='%s', peek='%s'", returnTypeAnnotation, p.curToken.Literal, p.peekToken.Literal)
				p.errors = p.errors[:startErrors] // Clear errors from backtrack attempt

				// Consume the last token of the type expression (which is curToken).
				// This makes '=>' the new curToken.
				p.nextToken()
				debugPrint("parseGroupedExpression: Consumed type expr end, cur is now '=>'")

				// Pass the correctly parsed returnTypeAnnotation.
				// parseArrowFunctionBodyAndFinish expects curToken to be '=>'.
				if !noArrowReturnType {
					return p.parseArrowFunctionBodyAndFinish(startCur, nil, params, restParam, returnTypeAnnotation, false)
				}
				p.noArrowReturnType = true
				arrow := p.parseArrowFunctionBodyAndFinish(startCur, nil, params, restParam, returnTypeAnnotation, false)
				p.noArrowReturnType = false
				if p.peekTokenIs(lexer.COLON) {
					return arrow
				}
				returnTypeAnnotation = nil
			}

			if definite && returnTypeAnnotation != nil && !noArrowReturnType {
				p.errors = p.errors[:startErrors]
				p.expectPeekRecover(lexer.ARROW)
				return p.parseArrowFunctionBodyAndFinish(startCur, nil, params, restParam, returnTypeAnnotation, false)
			}

			// NOT an arrow function! The ): was part of something else (e.g., ternary alternate)
			// Backtrack all the way to the start to parse as grouped expression
			debugPrint("parseGroupedExpression: No '=>' after potential type annotation, backtracking to parse as grouped expr")
			p.l.RestoreState(startState)
			p.curToken = startCur
			p.peekToken = startPeek
			p.errors = p.errors[:startErrors]
			// Fall through to parse as regular grouped expression

		} else {
			// Not an arrow function (or parseParameterList failed), backtrack.
			debugPrint("parseGroupedExpression: Failed arrow param parse (params=%v, cur='%s', peek='%s') or no '=>' or ':', backtracking...", params, p.curToken.Literal, p.peekToken.Type)
			if p.notParenthesizedArrow == nil {
				p.notParenthesizedArrow = make(map[int]bool)
			}
			p.notParenthesizedArrow[startCur.StartPos] = true
			// --- PRECISE BACKTRACK WITH STATE RESTORATION ---
			p.l.RestoreState(startState) // Restore complete lexer state (including template literal state)
			p.curToken = startCur        // Restore original curToken
			p.peekToken = startPeek      // Restore original peekToken
			p.errors = p.errors[:startErrors]
			debugPrint("parseGroupedExpression: Precise Backtrack complete. cur='%s', peek='%s'", p.curToken.Literal, p.peekToken.Literal)
			// Fall through to parse as regular grouped expression
		}
	} else {
		debugPrint("parseGroupedExpression: Not starting with '(', cannot be parenthesized arrow params.")
		// Fall through to parse as regular grouped expression
	}

	// TypeScript angle-bracket assertion inside parentheses: (<T>expr)
	if p.curTokenIs(lexer.LPAREN) && p.peekTokenIs(lexer.LT) {
		assertState := p.l.SaveState()
		assertCur := p.curToken
		assertPeek := p.peekToken
		assertErrors := len(p.errors)

		p.speculating++
		p.nextToken() // Move to '<'
		p.nextToken() // Move to the asserted type
		var targetType Expression
		if p.curTokenIs(lexer.CONST) && p.peekTokenIs(lexer.GT) {
			targetType = &Identifier{Token: p.curToken, Value: "const"}
		} else {
			targetType = p.parseTypeExpression()
		}
		if targetType != nil && p.peekTokenIs(lexer.GT) {
			p.nextToken() // Consume '>'
			p.nextToken() // Move to asserted expression
			assertedExpr := p.parseExpression(LOWEST)
			if assertedExpr != nil && p.expectPeek(lexer.RPAREN) {
				p.speculating--
				return &TypeAssertionExpression{
					Token:      &lexer.Token{Type: lexer.AS, Literal: "as", Line: assertCur.Line, Column: assertCur.Column},
					Expression: assertedExpr,
					TargetType: targetType,
				}
			}
		}

		p.speculating--
		p.l.RestoreState(assertState)
		p.curToken = assertCur
		p.peekToken = assertPeek
		p.errors = p.errors[:assertErrors]
	}

	// --- If not arrow function, parse as regular Grouped Expression ---
	debugPrint("parseGroupedExpression: Parsing as regular grouped expression.")
	if !p.curTokenIs(lexer.LPAREN) { // Check curToken IS LPAREN after potential backtrack
		p.noPrefixParseFnError(p.curToken.Type)
		return nil
	}
	openParen := p.curToken
	p.nextToken() // Consume '('
	debugPrint("parseGroupedExpression: Consumed '(', cur='%s'", p.curToken.Literal)
	exp := p.parseExpression(LOWEST)
	if exp == nil {
		return nil // Propagate error from inner expression
	}
	if p.tscDiagnostics && !p.peekTokenIs(lexer.RPAREN) {
		// tsc's parseExpected: report the ')' and keep the expression.
		if !p.expectPeekRecover(lexer.RPAREN) {
			return nil
		}
	} else if !p.expectPeek(lexer.RPAREN) {
		return nil // Missing closing parenthesis
	}
	if pe, ok := exp.(interface{ setParenStart(*lexer.Token) }); ok {
		pe.setParenStart(openParen)
	}
	debugPrint("parseGroupedExpression: Finished grouped expr %T", exp)
	// Mark prefix expressions as parenthesized so we can distinguish
	// (-x) ** y (valid) from -x ** y (syntax error per ES2016)
	if prefix, ok := exp.(*PrefixExpression); ok {
		prefix.Parenthesized = true
	}
	// Mark arrow functions as parenthesized so parseInfixContinuation can tell
	// `((x) => {})[0]` (valid) apart from a bare `(x) => {}` immediately
	// followed by `[`/`.`/`(` etc., which real engines reject because
	// ArrowFunction is not a LeftHandSideExpression - see paserati#292.
	if arrow, ok := exp.(*ArrowFunctionLiteral); ok {
		arrow.Parenthesized = true
	}
	// A parenthesized named function is an expression, not a declaration.
	if fn, ok := exp.(*FunctionLiteral); ok {
		fn.Parenthesized = true
	}
	switch e := exp.(type) {
	case *ArrayLiteral:
		e.Parenthesized = true
	case *ObjectLiteral:
		e.Parenthesized = true
	case *InfixExpression:
		e.Parenthesized = true
	case *OptionalChainingExpression:
		e.Parenthesized = true
	case *OptionalIndexExpression:
		e.Parenthesized = true
	case *OptionalCallExpression:
		e.Parenthesized = true
	case *TypeofExpression:
		e.Parenthesized = true
	}
	return exp
}

// isOptionalChain reports whether expr is an (unparenthesized) OptionalChain,
// i.e. has a ?. somewhere along its member/call spine.
func isOptionalChain(expr Expression) bool {
	for {
		switch e := expr.(type) {
		case *OptionalChainingExpression:
			return !e.Parenthesized
		case *OptionalIndexExpression:
			return !e.Parenthesized
		case *OptionalCallExpression:
			return !e.Parenthesized
		case *MemberExpression:
			expr = e.Object
		case *IndexExpression:
			expr = e.Left
		case *CallExpression:
			expr = e.Function
		default:
			return false
		}
	}
}

// parseIfExpression parses an if expression: if (condition) { consequence } else { alternative }
func (p *Parser) parseIfExpression() Expression {
	debugPrint("parseIfExpression starting...")
	expr := &IfExpression{Token: p.curToken} // 'if' token

	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	p.nextToken() // Consume '('
	debugPrint("parseIfExpression parsing condition...")
	expr.Condition = p.parseExpression(LOWEST)
	if expr.Condition == nil {
		return nil // <<< NIL CHECK
	}
	if debugParser {
		debugPrint("parseIfExpression parsed condition: %s", expr.Condition.String())
	}

	if !p.expectPeek(lexer.RPAREN) {
		return nil
	}

	// --- MODIFIED: Handle both block statements and single statements ---
	if p.peekTokenIs(lexer.LBRACE) {
		// Block statement case: if (condition) { ... }
		if !p.expectPeek(lexer.LBRACE) {
			return nil
		}
		debugPrint("parseIfExpression parsing consequence block...")
		expr.Consequence = p.parseBlockStatement()
	} else {
		// Single statement case: if (condition) statement
		p.nextToken() // Move to the start of the statement
		debugPrint("parseIfExpression parsing single consequence statement...")
		stmt := p.parseStatement()
		if stmt == nil {
			return nil
		}
		// Wrap the single statement in a BlockStatement
		expr.Consequence = &BlockStatement{
			Token:               p.curToken, // Use current token for the wrapper
			Statements:          []Statement{stmt},
			HoistedDeclarations: make(map[string]Expression),
		}
	}
	// --- END MODIFICATION ---

	if expr.Consequence == nil {
		return nil // <<< NIL CHECK
	}
	debugPrint("parseIfExpression parsed consequence.")

	// Check for optional 'else' block
	if p.peekTokenIs(lexer.ELSE) {
		p.nextToken() // Consume 'else'
		debugPrint("parseIfExpression found 'else'...")

		// Allow 'else if' by parsing another IfExpression directly
		if p.peekTokenIs(lexer.IF) {
			debugPrint("parseIfExpression found 'else if'...")
			p.nextToken() // Consume 'if' for the 'else if' case

			// The alternative for an 'else if' is the nested IfExpression itself.
			// However, the AST expects a BlockStatement. We wrap the IfExpression
			// in a dummy BlockStatement.
			elseIfExpr := p.parseIfExpression() // Recursively parse the 'else if'
			if elseIfExpr == nil {
				return nil // Propagate error
			}
			// Wrap the nested IfExpression in a BlockStatement for the Alternative field
			// We use the 'else' token for the block, as it's the start of the alternative branch
			elseBlock := &BlockStatement{Token: expr.Token} // Use the 'else' token?
			elseBlock.Statements = []Statement{&ExpressionStatement{Expression: elseIfExpr}}
			elseBlock.HoistedDeclarations = make(map[string]Expression)
			expr.Alternative = elseBlock
			debugPrint("parseIfExpression parsed 'else if' branch.")

		} else if p.peekTokenIs(lexer.LBRACE) {
			// Block statement case: else { ... }
			if !p.expectPeek(lexer.LBRACE) {
				return nil
			}
			debugPrint("parseIfExpression parsing standard 'else' block...")
			// Call parseBlockStatement first before assigning
			alternativeBlock := p.parseBlockStatement()

			// --- DEBUG: Log state of block BEFORE assignment ---
			debugPrint("// [Parser IfExpr] Assigning Alternative: BlockPtr=%p", alternativeBlock)
			if alternativeBlock != nil {
				statementsPtr := &alternativeBlock.Statements // Get pointer to the slice header
				debugPrint(", StmtSliceHeaderPtr=%p", statementsPtr)
				if alternativeBlock.Statements == nil {
					debugPrint(", Statements=nil\n")
				} else {
					if debugParser {
						debugPrint(", Statements.Len=%d\n", len(alternativeBlock.Statements))
					}
				}
			} else {
				debugPrint(", Block=nil\n")
			}
			// --- END DEBUG ---

			expr.Alternative = alternativeBlock // Assign the parsed block

			if expr.Alternative == nil {
				return nil // <<< NIL CHECK
			}
			debugPrint("parseIfExpression parsed standard 'else' block.")
		} else {
			// --- NEW: Single statement case: else statement ---
			p.nextToken() // Move to the start of the else statement
			debugPrint("parseIfExpression parsing single 'else' statement...")
			stmt := p.parseStatement()
			if stmt == nil {
				return nil
			}
			// Wrap the single statement in a BlockStatement
			expr.Alternative = &BlockStatement{
				Token:               p.curToken, // Use current token for the wrapper
				Statements:          []Statement{stmt},
				HoistedDeclarations: make(map[string]Expression),
			}
			debugPrint("parseIfExpression parsed single 'else' statement.")
			// --- END NEW ---
		}
	} else {
		debugPrint("parseIfExpression found no 'else' branch.")
	}

	if debugParser {
		debugPrint("parseIfExpression finished, returning: %s", expr.String())
	}
	return expr
}

// -- Infix Parse Functions --

// parseInfixExpression handles expressions like left op right
// isCoalesceMix reports whether operand, an unparenthesized logical
// expression, cannot be combined with op: ?? with || / &&, or vice versa.
func isCoalesceMix(op string, operand Expression) bool {
	inner, ok := operand.(*InfixExpression)
	if !ok || inner.Parenthesized {
		return false
	}
	switch op {
	case "??":
		return inner.Operator == "||" || inner.Operator == "&&"
	case "||", "&&":
		return inner.Operator == "??"
	}
	return false
}

func (p *Parser) parseInfixExpression(left Expression) Expression {
	if debugParser {
		debugPrint("parseInfixExpression: Starting. left=%T('%s'), cur='%s' (%s)", left, left.String(), p.curToken.Literal, p.curToken.Type)
	}
	expression := p.arena.NewInfixExpression()
	expression.Token = p.curToken // The operator token
	expression.Operator = p.curToken.Literal
	expression.Left = left

	// ES2016: Unary operators on the left of ** are a syntax error (ambiguous without parens)
	// e.g., -x ** y is an error, must write (-x) ** y or -(x ** y)
	if expression.Token.Type == lexer.EXPONENT {
		if prefix, ok := left.(*PrefixExpression); ok && !prefix.Parenthesized {
			op := prefix.Operator
			if op == "-" || op == "+" || op == "~" || op == "!" ||
				op == "typeof" || op == "void" || op == "delete" {
				// tsc reports at the start of the unary expression.
				p.addErrorWithCode(prefix.Token, "TS17006", fmt.Sprintf("An unary expression with the '%s' operator is not allowed in the left-hand side of an exponentiation expression. Consider enclosing the expression in parentheses.", op))
			}
		} else if te, ok := left.(*TypeofExpression); ok && !te.Parenthesized {
			p.addErrorWithCode(te.Token, "TS17006", "An unary expression with the 'typeof' operator is not allowed in the left-hand side of an exponentiation expression. Consider enclosing the expression in parentheses.")
		}
	}

	// --- Associativity Fix ---
	precedence := p.curPrecedence()
	if expression.Token.Type == lexer.EXPONENT { // Check the actual operator token type
		precedence-- // For right-associative **, parse right-hand side with lower precedence
		debugPrint("parseInfixExpression: Right-associative '%s', parsing right with precedence %d", expression.Operator, precedence)
	} else {
		debugPrint("parseInfixExpression: Left-associative '%s', parsing right with precedence %d", expression.Operator, precedence)
	}
	p.nextToken()                                    // Consume the operator
	expression.Right = p.parseExpression(precedence) // Parse the right operand with potentially adjusted precedence

	if expression.Right == nil {
		debugPrint("parseInfixExpression: Right expression was nil, returning nil.")
		return nil // Error occurred parsing right side
	}
	// ?? cannot be mixed with || or && without parentheses (ECMA-262 13.13:
	// CoalesceExpressionHead only admits a BitwiseORExpression).
	if isCoalesceMix(expression.Operator, expression.Left) || isCoalesceMix(expression.Operator, expression.Right) {
		if p.tscDiagnostics {
			// checkNullishCoalesceOperands: the operators in source order.
			first, second := expression.Operator, expression.Operator
			if isCoalesceMix(expression.Operator, expression.Left) {
				first = expression.Left.(*InfixExpression).Operator
			} else {
				second = expression.Right.(*InfixExpression).Operator
			}
			p.addGrammarErrorWithCode(expression.Token, "TS5076", fmt.Sprintf("'%s' and '%s' operations cannot be mixed without parentheses.", first, second))
		} else {
			p.addError(expression.Token, "'??' cannot be mixed with '||' or '&&' without parentheses.")
		}
	}
	if debugParser {
		debugPrint("parseInfixExpression: Finished. Right=%T('%s')", expression.Right, expression.Right.String())
	}
	return expression
}

// parseCommaExpression handles comma operator expressions like (a, b, c)
func (p *Parser) parseCommaExpression(left Expression) Expression {
	if debugParser {
		debugPrint("parseCommaExpression: Starting. left=%T('%s'), cur='%s' (%s)", left, left.String(), p.curToken.Literal, p.curToken.Type)
	}

	expression := &InfixExpression{
		Token:    p.curToken, // The comma token
		Operator: p.curToken.Literal,
		Left:     left,
	}

	precedence := p.curPrecedence()
	p.nextToken() // Consume the comma
	expression.Right = p.parseExpression(precedence)

	if expression.Right == nil {
		debugPrint("parseCommaExpression: Right expression was nil, returning nil.")
		return nil
	}

	if debugParser {
		debugPrint("parseCommaExpression: Finished. Right=%T('%s')", expression.Right, expression.Right.String())
	}
	return expression
}

// parseCallExpression handles function calls like func(arg1, arg2)
// NOTE: Type arguments are handled earlier in the parsing flow
func (p *Parser) parseCallExpression(function Expression) Expression {
	exp := p.arena.NewCallExpression()
	exp.Token = p.curToken
	exp.Function = function
	exp.Arguments = p.parseExpressionList(lexer.RPAREN)

	// Detect direct eval calls: callee must be a plain Identifier with name "eval"
	// Indirect eval patterns like (0,eval)(...), eval?.(...), or obj.eval(...) won't match
	if ident, ok := function.(*Identifier); ok && ident.Value == "eval" {
		exp.IsDirectEval = true
	}

	return exp
}

// parseTaggedTemplateInfix handles the infix case where peek is TEMPLATE_START after a tag expression
func (p *Parser) parseTaggedTemplateInfix(left Expression) Expression {
	// Current token is TEMPLATE_START (parser advanced before calling infix)
	if !p.curTokenIs(lexer.TEMPLATE_START) {
		return left
	}
	// An OptionalChain cannot be the tag of a tagged template (ECMA-262
	// 13.3.1.1), with or without a line break before the template.
	if isOptionalChain(left) {
		p.addError(p.curToken, "Tagged template cannot be used in optional chain.")
	}
	typeArgs := p.tagTypeArgs
	p.tagTypeArgs = typeArgsOf{}
	// Parse template literal starting at current TEMPLATE_START
	tmpl := p.parseTemplateLiteral()
	if tmpl == nil {
		return nil
	}
	if tl, ok := tmpl.(*TemplateLiteral); ok {
		tagged := &TaggedTemplateExpression{Token: p.curToken, Tag: left, Template: tl}
		if typeArgs.of == left {
			tagged.TypeArguments = typeArgs.args
		}
		return tagged
	}
	return nil
}

// parseExpressionList parses a comma-separated list of expressions until a specific end token.
func (p *Parser) parseExpressionList(end lexer.TokenType) []Expression {
	defer p.withIn()()
	if p.canRecover() {
		return p.parseArgumentsRecover(end)
	}
	list := []Expression{}

	// Check for empty list: call() or []
	if p.peekTokenIs(end) {
		p.nextToken() // Consume the end token (e.g., ')' or ']')
		return list
	}

	p.nextToken() // Consume '(' or '[' to get to the first expression
	// Parse with ARG_SEPARATOR precedence - this allows assignment expressions
	// but stops at comma operators (which have lower precedence)
	expr := p.parseExpression(ARG_SEPARATOR)
	if expr == nil {
		return nil // Propagate error from parsing the first element
	}
	list = append(list, expr)

	for p.peekTokenIs(lexer.COMMA) {
		p.nextToken() // Consume ','

		// --- Allow trailing comma ---
		if p.peekTokenIs(end) {
			p.nextToken() // Consume the end token
			return list
		}
		// --- End Trailing Comma Handling ---

		p.nextToken() // Consume the token starting the next expression
		// Parse with ARG_SEPARATOR precedence - this allows assignment expressions
		// but stops at comma operators (which have lower precedence)
		expr = p.parseExpression(ARG_SEPARATOR)
		if expr == nil {
			return nil // Propagate error from parsing subsequent element
		}
		list = append(list, expr)
	}

	if !p.expectPeek(end) {
		return nil // Expected the end token (e.g., ')' or ']')
	}

	return list
}

// parseArrowFunctionBodyAndFinish completes parsing an arrow function.
// It assumes the parameters have been parsed and the current token is '=>'.
// The isAsync parameter indicates whether this is an async arrow function.
// start is the arrow's first token (its parameter list, or `async`).
func (p *Parser) parseArrowFunctionBodyAndFinish(start *lexer.Token, typeParams []*TypeParameter, params []*Parameter, restParam *RestParameter, returnTypeAnnotation Expression, isAsync bool) Expression {
	debugPrint("parseArrowFunctionBodyAndFinish: Starting, curToken='%s' (%s), params=%v, restParam=%v, isAsync=%v", p.curToken.Literal, p.curToken.Type, params, restParam, isAsync)
	if restParam != nil && restParam.NotLast {
		p.addGrammarErrorWithCode(restParam.Token, "TS1014", "A rest parameter must be last in a parameter list.")
	}
	// ArrowFunction: ArrowParameters [no LineTerminator here] =>
	if p.prevToken != nil && p.curTokenIs(lexer.ARROW) && p.curToken.Line > p.prevToken.Line {
		p.addError(p.curToken, "Line terminator not permitted before arrow")
	}
	arrowFunc := &ArrowFunctionLiteral{
		Token:                p.curToken, // The '=>' token
		Start:                start,
		IsAsync:              isAsync,
		TypeParameters:       typeParams, // Use the passed-in type parameters
		Parameters:           params,     // Use the passed-in parameters
		RestParameter:        restParam,  // Use the passed-in rest parameter
		ReturnTypeAnnotation: returnTypeAnnotation,
	}

	// Track async/non-async function context for proper 'await' parsing
	savedAsyncContext := p.inAsyncFunction
	savedNonAsyncContext := p.inNonAsyncFunction
	if isAsync {
		p.inAsyncFunction++
	} else {
		p.inNonAsyncFunction++
	}

	p.nextToken() // Consume '=>' ONLY
	debugPrint("parseArrowFunctionBodyAndFinish: Consumed '=>', cur='%s' (%s), peek='%s' (%s)", p.curToken.Literal, p.curToken.Type, p.peekToken.Literal, p.peekToken.Type)

	if p.curTokenIs(lexer.LBRACE) {
		debugPrint("parseArrowFunctionBodyAndFinish: Parsing BlockStatement body...")
		arrowFunc.Body = p.parseFunctionBody(params, restParam, bodyArrow) // leaves cur at '}'
	} else {
		debugPrint("parseArrowFunctionBodyAndFinish: Parsing Expression body...")
		// No nextToken here - curToken is already the start of the expression
		arrowFunc.Body = p.parseExpression(COMMA)
	}

	// Restore context
	p.inAsyncFunction = savedAsyncContext
	p.inNonAsyncFunction = savedNonAsyncContext

	debugPrint("parseArrowFunctionBodyAndFinish: Finished parsing body=%T, returning ArrowFunc", arrowFunc.Body)

	// Transform arrow function if it has destructuring parameters
	arrowFunc = p.transformArrowFunctionWithDestructuring(arrowFunc)

	// curToken is the body's last token ('}' or the expression's end).
	arrowFunc.SourceStart, arrowFunc.SourceEnd = start.StartPos+1, p.curToken.EndPos+1
	p.arrowEnd = p.curToken.EndPos + 1
	if _, isBlock := arrowFunc.Body.(*BlockStatement); isBlock {
		p.skipEqualsAfterBlock()
	}
	return arrowFunc
}

// parseParameterList parses a list of identifiers enclosed in parentheses.
// Expects the current token to be '('. Consumes tokens up to and including the closing ')'.
// Returns the list of parameters and optional rest parameter, or nil if parsing fails.
func (p *Parser) parseParameterList() ([]*Parameter, *RestParameter, error) {
	params := []*Parameter{}
	var restParam *RestParameter

	if !p.curTokenIs(lexer.LPAREN) { // Check current token IS LPAREN
		// This case should ideally not be hit if called correctly from parseGroupedExpression
		return nil, nil, fmt.Errorf("expected '(")
	}
	debugPrint("parseParameterList: Starting, cur='%s', peek='%s'", p.curToken.Literal, p.peekToken.Literal)
	if p.tscDiagnostics {
		return p.parseArrowParameterListTsc()
	}

	// Handle empty list: () => ...
	if p.peekTokenIs(lexer.RPAREN) {
		p.nextToken() // Consume ')'
		debugPrint("parseParameterList: Found empty list '()'")
		return params, nil, nil // Return empty slice
	}

	// Parse the first parameter
	p.nextToken() // Move past '(' to the first parameter identifier or spread

	// Check if first parameter is a rest parameter
	if p.curTokenIs(lexer.SPREAD) {
		debugPrint("parseParameterList: Found rest parameter at start")
		restParam = p.parseRestParameter()
		if restParam == nil {
			return nil, nil, fmt.Errorf("failed to parse rest parameter")
		}
		// Rest parameter must be last, so expect closing parenthesis
		if !p.expectPeek(lexer.RPAREN) {
			return nil, nil, fmt.Errorf("expected closing parenthesis after rest parameter")
		}
		debugPrint("parseParameterList: Consumed ')', finished with rest parameter.")
		return params, restParam, nil
	}

	// Parse regular parameter (identifier or destructuring pattern)
	// Allow YIELD as parameter name in non-generator functions (non-strict mode)
	isYieldParam := p.curTokenIs(lexer.YIELD) && p.inGenerator == 0
	// Allow AWAIT as parameter name in non-async functions
	isAwaitParam := p.curTokenIs(lexer.AWAIT) && p.inAsyncFunction == 0
	// Allow contextual keywords as parameter names (type, async, etc.)
	isContextualKeyword := p.isContextualKeywordAsIdent()
	if !p.curTokenIs(lexer.IDENT) && !p.curTokenIs(lexer.LBRACKET) && !p.curTokenIs(lexer.LBRACE) && !isYieldParam && !isAwaitParam && !isContextualKeyword {
		msg := fmt.Sprintf("expected identifier or destructuring pattern as parameter, got %s", p.curToken.Type)
		p.addError(p.curToken, msg)
		debugPrint("parseParameterList: Error - %s", msg)
		return nil, nil, fmt.Errorf("%s", msg)
	}
	param := &Parameter{Token: p.curToken}

	if p.curTokenIs(lexer.LBRACKET) {
		// Array destructuring parameter
		param.IsDestructuring = true
		// Use temp var to check nil BEFORE assigning to interface (Go interface nil gotcha)
		pattern := p.parseArrayParameterPattern()
		if pattern == nil {
			return nil, nil, fmt.Errorf("failed to parse array parameter pattern")
		}
		param.Pattern = pattern
	} else if p.curTokenIs(lexer.LBRACE) {
		// Object destructuring parameter
		param.IsDestructuring = true
		// Use temp var to check nil BEFORE assigning to interface (Go interface nil gotcha)
		pattern := p.parseObjectParameterPattern()
		if pattern == nil {
			return nil, nil, fmt.Errorf("failed to parse object parameter pattern")
		}
		param.Pattern = pattern
	} else {
		// Regular identifier parameter
		param.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	}

	// Check for optional parameter (?)
	if p.peekTokenIs(lexer.QUESTION) {
		// Optional binding patterns: see parseParameter.
		p.nextToken() // Consume '?'
		param.Optional = true
	}

	// Check for Type Annotation
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		p.nextToken() // Consume token starting the type expression
		param.TypeAnnotation = p.parseTypeExpression()
		if param.TypeAnnotation == nil {
			return nil, nil, fmt.Errorf("failed to parse type annotation for parameter")
		} // Propagate error
	} else {
		param.TypeAnnotation = nil
	}

	// Check for Default Value
	if p.peekTokenIs(lexer.ASSIGN) {
		if param.IsDestructuring {
			// Allow destructuring parameters to have top-level default values
			// This is valid JavaScript/TypeScript syntax: function f({x} = {}) {}
			p.nextToken() // Consume '='
			p.nextToken() // Move to expression
			param.DefaultValue = p.parseExpression(COMMA)
			if param.DefaultValue == nil {
				return nil, nil, fmt.Errorf("expected expression after '=' in parameter default value")
			}
		} else {
			p.nextToken() // Consume '='
			p.nextToken() // Move to expression
			param.DefaultValue = p.parseExpression(COMMA)
			if param.DefaultValue == nil {
				p.addError(p.curToken, "expected expression after '=' in parameter default value")
				return nil, nil, fmt.Errorf("expected expression after '=' in parameter default value")
			}
		}
	}

	params = append(params, param)
	if param.IsDestructuring {
		debugPrint("parseParameterList: Parsed destructuring param (type: %v)", param.TypeAnnotation)
	} else {
		debugPrint("parseParameterList: Parsed param '%s' (type: %v)", param.Name.Value, param.TypeAnnotation)
	}

	// Parse subsequent parameters (comma-separated)
	for p.peekTokenIs(lexer.COMMA) {
		p.nextToken() // Consume ','

		// Check for trailing comma (comma followed by closing paren)
		if p.peekTokenIs(lexer.RPAREN) {
			debugPrint("parseParameterList: Found trailing comma, consuming closing paren")
			p.nextToken() // Consume ')'
			return params, restParam, nil
		}

		p.nextToken() // Consume identifier, destructuring pattern, or spread

		// Check if this is a rest parameter
		if p.curTokenIs(lexer.SPREAD) {
			debugPrint("parseParameterList: Found rest parameter after comma")
			restParam = p.parseRestParameter()
			if restParam == nil {
				return nil, nil, fmt.Errorf("failed to parse rest parameter")
			}
			// Rest parameter must be last, so expect closing parenthesis
			if !p.expectPeek(lexer.RPAREN) {
				return nil, nil, fmt.Errorf("expected closing parenthesis after rest parameter")
			}
			debugPrint("parseParameterList: Consumed ')', finished with rest parameter.")
			return params, restParam, nil
		}

		// Check for destructuring patterns
		param := &Parameter{Token: p.curToken}
		if p.curTokenIs(lexer.LBRACKET) {
			// Array destructuring parameter: [a, b]
			debugPrint("parseParameterList: Found array destructuring parameter after comma")
			// Use temp var to check nil BEFORE assigning to interface (Go interface nil gotcha)
			pattern := p.parseArrayParameterPattern()
			if pattern == nil {
				return nil, nil, fmt.Errorf("failed to parse array destructuring parameter after comma")
			}
			param.Pattern = pattern
			param.IsDestructuring = true
		} else if p.curTokenIs(lexer.LBRACE) {
			// Object destructuring parameter: {a, b}
			debugPrint("parseParameterList: Found object destructuring parameter after comma")
			// Use temp var to check nil BEFORE assigning to interface (Go interface nil gotcha)
			pattern := p.parseObjectParameterPattern()
			if pattern == nil {
				return nil, nil, fmt.Errorf("failed to parse object destructuring parameter after comma")
			}
			param.Pattern = pattern
			param.IsDestructuring = true
		} else if p.curTokenIs(lexer.IDENT) || p.isContextualKeywordAsIdent() {
			// Regular parameter (identifier or contextual keyword used as identifier)
			param.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		} else {
			msg := fmt.Sprintf("expected identifier or destructuring pattern for parameter after comma, got %s", p.curToken.Type)
			p.addError(p.curToken, msg)
			debugPrint("parseParameterList: Error - %s", msg)
			return nil, nil, fmt.Errorf("%s", msg)
		}

		// Check for optional parameter (?)
		if p.peekTokenIs(lexer.QUESTION) {
			// Optional binding patterns: see parseParameter.
			p.nextToken() // Consume '?'
			param.Optional = true
		}

		// Check for Type Annotation
		if p.peekTokenIs(lexer.COLON) {
			p.nextToken() // Consume ':'
			p.nextToken() // Consume token starting the type expression
			param.TypeAnnotation = p.parseTypeExpression()
			if param.TypeAnnotation == nil {
				return nil, nil, fmt.Errorf("failed to parse type annotation for parameter")
			} // Propagate error
		} else {
			param.TypeAnnotation = nil
		}

		// Check for Default Value
		if p.peekTokenIs(lexer.ASSIGN) {
			if param.IsDestructuring {
				// Allow destructuring parameters to have top-level default values
				// This is valid JavaScript/TypeScript syntax: function f({x} = {}) {}
				p.nextToken() // Consume '='
				p.nextToken() // Move to expression
				param.DefaultValue = p.parseExpression(COMMA)
				if param.DefaultValue == nil {
					return nil, nil, fmt.Errorf("expected expression after '=' in parameter default value")
				}
			} else {
				p.nextToken() // Consume '='
				p.nextToken() // Move to expression
				param.DefaultValue = p.parseExpression(COMMA)
				if param.DefaultValue == nil {
					p.addError(p.curToken, "expected expression after '=' in parameter default value")
					return nil, nil, fmt.Errorf("expected expression after '=' in parameter default value")
				}
			}
		}

		params = append(params, param)
		if param.IsDestructuring {
			patternStr := "<nil>"
			if param.Pattern != nil {
				patternStr = param.Pattern.String()
			}
			debugPrint("parseParameterList: Parsed destructuring param (pattern: %s) (type: %v)", patternStr, param.TypeAnnotation)
		} else {
			debugPrint("parseParameterList: Parsed param '%s' (type: %v)", param.Name.Value, param.TypeAnnotation)
		}
	}

	// Expect closing parenthesis
	if !p.expectPeek(lexer.RPAREN) {
		debugPrint("parseParameterList: Expected ')' after parameters, got peek '%s'", p.peekToken.Type)
		return nil, nil, fmt.Errorf("expected closing parenthesis after parameters")
	}
	debugPrint("parseParameterList: Consumed ')', finished successfully.")

	return params, restParam, nil
}

// parseTernaryExpression parses condition ? consequence : alternative
func (p *Parser) parseTernaryExpression(condition Expression) Expression {
	if debugParser {
		debugPrint("parseTernaryExpression starting with condition: %s", condition.String())
	}
	expr := p.arena.NewTernaryExpression()
	expr.Token = p.curToken // The '?' token
	expr.Condition = condition

	p.nextToken() // Consume '?'

	// Parse the consequence expression
	debugPrint("parseTernaryExpression parsing consequence...")
	consState, consCur, consPeek, consPrev, consErrors := p.l.SaveState(), p.curToken, p.peekToken, p.prevToken, len(p.errors)
	expr.Consequence = p.parseExpression(LOWEST) // Ternary has lowest precedence for right-hand side parts
	if p.tscDiagnostics && !p.peekTokenIs(lexer.COLON) {
		// The branch may have swallowed the conditional's ':' as an arrow
		// function's return type; parse it again as tsc does, with arrows
		// in it taking a return type only when a ':' still follows.
		p.l.RestoreState(consState)
		p.curToken, p.peekToken, p.prevToken = consCur, consPeek, consPrev
		p.errors = p.errors[:consErrors]
		saved := p.noArrowReturnType
		p.noArrowReturnType = true
		expr.Consequence = p.parseExpression(LOWEST)
		p.noArrowReturnType = saved
	}
	if expr.Consequence == nil {
		return nil
	} // <<< NIL CHECK
	if debugParser {
		debugPrint("parseTernaryExpression parsed consequence: %s", expr.Consequence.String())
	}

	if !p.expectPeek(lexer.COLON) {
		debugPrint("parseTernaryExpression failed: expected COLON")
		return nil // Error already added by expectPeek
	}

	p.nextToken() // Consume ':'

	// Parse the alternative expression
	// Use COMMA precedence: stops at comma but allows assignments and nested ternaries
	// COMMA < ASSIGNMENT < TERNARY, so comma stops parsing but assignments continue
	debugPrint("parseTernaryExpression parsing alternative...")
	expr.Alternative = p.parseExpression(COMMA) // Stop at comma, allow assignments
	if expr.Alternative == nil {
		return nil
	} // <<< NIL CHECK
	if debugParser {
		debugPrint("parseTernaryExpression parsed alternative: %s", expr.Alternative.String())
	}

	if debugParser {
		debugPrint("parseTernaryExpression finished, returning: %s", expr.String())
	}
	return expr
}

// parseAssignmentExpression handles variable assignment (e.g., x = value)
func (p *Parser) parseAssignmentExpression(left Expression) Expression {
	debugPrint("parseAssignmentExpression starting at line %d:%d with left: %T", p.curToken.Line, p.curToken.Column, left)
	if left == nil {
		debugPrint("parseAssignmentExpression ERROR: left expression is nil!")
		return nil
	}
	if debugParser {
		debugPrint("parseAssignmentExpression left.String(): %s", left.String())
	}

	// A parenthesized literal is not an AssignmentPattern: ({}) = 1 and
	// ([a]) = 1 are early SyntaxErrors.
	// tsc parses it as a plain assignment and its checker reports the target
	// (TS2364).
	parenthesizedLiteral := false
	if arr, ok := left.(*ArrayLiteral); ok && arr.Parenthesized {
		if !p.tscDiagnostics {
			p.addError(p.curToken, "Invalid left-hand side in assignment.")
			return nil
		}
		parenthesizedLiteral = true
	}
	if obj, ok := left.(*ObjectLiteral); ok && obj.Parenthesized {
		if !p.tscDiagnostics {
			p.addError(p.curToken, "Invalid left-hand side in assignment.")
			return nil
		}
		parenthesizedLiteral = true
	}

	// Check for array destructuring assignment: [a, b, c] = expr
	if arrayLit, ok := left.(*ArrayLiteral); ok && p.curToken.Type == lexer.ASSIGN && !parenthesizedLiteral {
		debugPrint("parseAssignmentExpression detected array destructuring pattern")
		return p.parseArrayDestructuringAssignment(arrayLit)
	}

	// Check for object destructuring assignment: {a, b, c} = expr
	if objectLit, ok := left.(*ObjectLiteral); ok && p.curToken.Type == lexer.ASSIGN && !parenthesizedLiteral {
		debugPrint("parseAssignmentExpression detected object destructuring pattern")
		return p.parseObjectDestructuringAssignment(objectLit)
	}

	// Regular assignment expression
	expr := p.arena.NewAssignmentExpression()
	expr.Token = p.curToken            // The assignment token (=, +=, etc.)
	expr.Operator = p.curToken.Literal // Store the operator string
	expr.Left = left

	// Check if the left side is assignable using the shared utility function
	if _, isSuper := left.(*SuperExpression); isSuper {
		p.addErrorWithCode(expr.Token, "TS1034", "'super' must be followed by an argument list or member access.")
		return nil
	}
	if !p.isValidLValue(left) && (!p.tscDiagnostics || !isSyntacticLHSExpression(left)) {
		msg := fmt.Sprintf("invalid left-hand side in assignment: %s", left.String())
		p.addError(expr.Token, msg)
		return nil
	}

	// For right-associativity of assignment, parse RHS with ARG_SEPARATOR precedence
	// This allows: a = b = c to parse as a = (b = c) but stops at comma operators
	// ARG_SEPARATOR is between COMMA and ASSIGNMENT, so it excludes comma expressions
	precedence := ARG_SEPARATOR
	p.nextToken() // Consume assignment operator

	debugPrint("parseAssignmentExpression parsing right side...")
	expr.Value = p.parseExpression(precedence)
	if expr.Value == nil {
		debugPrint("parseAssignmentExpression ERROR: right side expression is nil!")
		return nil
	}
	if debugParser {
		debugPrint("parseAssignmentExpression finished right side: %s (%T)", expr.Value.String(), expr.Value)
	}

	return expr
}

// parseArrayDestructuringAssignment handles array destructuring like [a, b, c] = expr
func (p *Parser) parseArrayDestructuringAssignment(arrayLit *ArrayLiteral) Expression {
	destructure := &ArrayDestructuringAssignment{
		Token: arrayLit.Token, // The '[' token from the array literal
	}

	// Convert array elements to destructuring elements
	for i, element := range arrayLit.Elements {
		var target Expression
		var defaultValue Expression
		var isRest bool

		// Check if this element is a rest element (...rest)
		if spreadExpr, ok := element.(*SpreadElement); ok {
			// This is a rest element: [...rest]
			target = spreadExpr.Argument
			if assign, isAssign := target.(*AssignmentExpression); isAssign && p.tscDiagnostics && p.canRecover() {
				// checkGrammarBindingElement: reported, then ignored.
				p.addGrammarErrorWithCode(assign.Token, "TS1186", "A rest element cannot have an initializer.")
				target = assign.Left
			}
			defaultValue = nil
			isRest = true
		} else if assignExpr, ok := element.(*AssignmentExpression); ok && assignExpr.Operator == "=" {
			// This is a default value: [a = 5]
			target = assignExpr.Left
			defaultValue = assignExpr.Value
			isRest = false
		} else {
			// This is a simple element: [a]
			target = element
			defaultValue = nil
			isRest = false
		}

		destElement := &DestructuringElement{
			Target:  target,
			Default: defaultValue,
			IsRest:  isRest,
		}

		// Validate that the target is a valid destructuring target
		if !p.isValidDestructuringTarget(target) {
			msg := fmt.Sprintf("invalid destructuring target: %s (expected identifier, array pattern, or object pattern)", target.String())
			p.addError(arrayLit.Token, msg)
			return nil
		}

		// Validate rest element placement
		if isRest {
			// Rest element must be the last element
			if i != len(arrayLit.Elements)-1 {
				p.addError(arrayLit.Token, "rest element must be last element in destructuring pattern")
				return nil
			}
		}

		destructure.Elements = append(destructure.Elements, destElement)
	}
	if arrayLit.CommaAfterSpread {
		p.addError(arrayLit.Token, "rest element must be last element in destructuring pattern")
		return nil
	}

	// Consume the '=' token (already checked in caller)
	p.nextToken()

	// Parse the right-hand side expression at ARG_SEPARATOR precedence, not
	// LOWEST (paserati#283): matching the plain-assignment path just above
	// in parseAssignmentExpression, this must stop before a trailing comma
	// operator - `[a, b] = c, d` is `([a, b] = c), d` (an assignment whose
	// RHS is `c`, followed by `d`), not `[a, b] = (c, d)` (destructuring the
	// *comma expression's* result). LOWEST let it swallow the comma and
	// everything after it into the RHS, most visibly wrong when the
	// destructuring assignment is itself the alternate of a ternary inside
	// a comma expression (`cond ? x = y : [a, b] = c, d` miscompiled to
	// destructure `(c, d)` instead of stopping the RHS at `c`).
	destructure.Value = p.parseExpression(ARG_SEPARATOR)
	if destructure.Value == nil {
		p.addError(p.curToken, "expected expression after '=' in array destructuring assignment")
		return nil
	}

	return destructure
}

// parseObjectDestructuringAssignment handles object destructuring like {a, b, c} = expr
func (p *Parser) parseObjectDestructuringAssignment(objectLit *ObjectLiteral) Expression {
	destructure := &ObjectDestructuringAssignment{
		Token: objectLit.Token, // The '{' token from the object literal
	}

	// Convert object properties to destructuring properties
	for i, pair := range objectLit.Properties {
		// Check if this is a spread element (rest property)
		if spreadElement, ok := pair.Key.(*SpreadElement); ok {
			// This is a rest property: ...rest
			if destructure.RestProperty != nil {
				if p.canRecover() {
					continue // the first one was reported as not last
				}
				p.addError(objectLit.Token, "multiple rest elements in object destructuring pattern")
				return nil
			}

			// Rest property must be the last property
			if i != len(objectLit.Properties)-1 {
				if !p.canRecover() {
					p.addError(objectLit.Token, "rest element must be last element in object destructuring pattern")
					return nil
				}
				// tsc's checker reports it and checks the rest of the pattern.
				p.addSemanticErrorWithCode(spreadElement.Token, "TS2462", "A rest element must be last in a destructuring pattern.")
			}

			// Validate that the spread argument is an identifier or member expression
			// ECMAScript allows rest targets to be any simple assignment target
			switch target := spreadElement.Argument.(type) {
			case *Identifier:
				destructure.RestProperty = &DestructuringElement{
					Target:  target,
					Default: nil,
					IsRest:  true,
				}
			case *MemberExpression:
				destructure.RestProperty = &DestructuringElement{
					Target:  target,
					Default: nil,
					IsRest:  true,
				}
			case *IndexExpression:
				destructure.RestProperty = &DestructuringElement{
					Target:  target,
					Default: nil,
					IsRest:  true,
				}
			default:
				if !p.canRecover() {
					p.addError(objectLit.Token, "rest element target must be an identifier or member expression")
					return nil
				}
				p.addSemanticErrorWithCode(spreadElement.Token, "TS2701", "The target of an object rest assignment must be a variable or a property access.")
				destructure.RestProperty = &DestructuringElement{Target: target, IsRest: true}
			}
			continue
		}

		// For regular properties, we support simple property destructuring
		// {name, age} = obj (shorthand) or {name: localName} = obj (explicit target)
		// Also support computed keys: {[key]: value} = obj

		var key Expression
		var keyIdent *Identifier
		var target Expression
		var defaultValue Expression

		// Check if the key is an identifier, string/number literal, or computed property name
		if ident, ok := pair.Key.(*Identifier); ok {
			key = ident
			keyIdent = ident
		} else if computedKey, ok := pair.Key.(*ComputedPropertyName); ok {
			key = computedKey
			// Computed keys cannot use shorthand syntax
			keyIdent = nil
		} else if strKey, ok := pair.Key.(*StringLiteral); ok {
			// String literal key like {"foo": x} - convert to identifier for property access
			key = &Identifier{Value: strKey.Value, Token: strKey.Token}
			keyIdent = nil // Cannot use shorthand syntax
		} else if numKey, ok := pair.Key.(*NumberLiteral); ok {
			// Numeric key like {0: x} - convert to identifier for property access
			key = &Identifier{Value: numKey.Token.Literal, Token: numKey.Token}
			keyIdent = nil // Cannot use shorthand syntax
		} else {
			msg := fmt.Sprintf("invalid destructuring property key: %s (expected identifier, string, number, or computed property)", pair.Key.String())
			p.addError(objectLit.Token, msg)
			return nil
		}

		// Check for different patterns:
		// 1. {name} - shorthand without default (only for identifiers)
		// 2. {name = defaultVal} - shorthand with default (only for identifiers)
		// 3. {name: localVar} or {[key]: localVar} - explicit target without default
		// 4. {name: localVar = defaultVal} or {[key]: localVar = defaultVal} - explicit target with default

		if keyIdent != nil {
			// Only identifiers can use shorthand syntax
			if valueIdent, ok := pair.Value.(*Identifier); ok && valueIdent.Value == keyIdent.Value {
				// Pattern 1: Shorthand without default {name}
				target = keyIdent
				defaultValue = nil
			} else if assignExpr, ok := pair.Value.(*AssignmentExpression); ok && assignExpr.Operator == "=" {
				// Check if this is shorthand with default or explicit with default
				if leftIdent, ok := assignExpr.Left.(*Identifier); ok && leftIdent.Value == keyIdent.Value {
					// Pattern 2: Shorthand with default {name = defaultVal}
					target = keyIdent
					defaultValue = assignExpr.Value
				} else {
					// Pattern 4: Explicit target with default {name: localVar = defaultVal}
					target = assignExpr.Left
					defaultValue = assignExpr.Value
				}
			} else {
				// Pattern 3: Explicit target without default {name: localVar}
				target = pair.Value
				defaultValue = nil
			}
		} else {
			// Computed keys must use explicit target syntax
			if assignExpr, ok := pair.Value.(*AssignmentExpression); ok && assignExpr.Operator == "=" {
				// Pattern 4: Computed with default {[key]: localVar = defaultVal}
				target = assignExpr.Left
				defaultValue = assignExpr.Value
			} else {
				// Pattern 3: Computed without default {[key]: localVar}
				target = pair.Value
				defaultValue = nil
			}
		}

		// A nested pattern with a default (`{x: {a} = d}`) was already
		// converted while its value was parsed.
		if lit, def, ok := destructuringPatternLiteral(target); ok && defaultValue == nil {
			target, defaultValue = lit, def
		}

		// Validate that the target is a valid destructuring target
		if !p.isValidDestructuringTarget(target) {
			msg := fmt.Sprintf("invalid destructuring target: %s (expected identifier, array pattern, or object pattern)", target.String())
			p.addError(objectLit.Token, msg)
			return nil
		}

		destProperty := &DestructuringProperty{
			Key:     key,
			Target:  target,
			Default: defaultValue,
		}

		destructure.Properties = append(destructure.Properties, destProperty)
	}

	// Consume the '=' token (already checked in caller)
	p.nextToken()

	// Parse the right-hand side expression at ARG_SEPARATOR precedence, not
	// LOWEST (paserati#283) - see the identical comment in
	// parseArrayDestructuringAssignment.
	destructure.Value = p.parseExpression(ARG_SEPARATOR)
	if destructure.Value == nil {
		p.addError(p.curToken, "expected expression after '=' in object destructuring assignment")
		return nil
	}

	return destructure
}

// parseArrayDestructuringDeclaration handles let/const/var [a, b] = expr
func (p *Parser) parseArrayDestructuringDeclaration(declToken *lexer.Token, isConst bool, requireInitializer bool) *ArrayDestructuringDeclaration {
	patternTok := p.curToken
	decl := &ArrayDestructuringDeclaration{
		Token:   declToken,
		IsConst: isConst,
	}

	// Current token is '[', parse the pattern using similar logic to parseExpressionList
	elements := []Expression{}

	// Check for empty pattern: let [] = ...
	if p.peekTokenIs(lexer.RBRACKET) {
		p.nextToken() // Consume ']'
	} else {
		// Parse elements in a loop, handling elisions
		for {
			p.nextToken() // Move to next position

			// Check for end of array
			if p.curTokenIs(lexer.RBRACKET) {
				break
			}

			// Check for elision (comma without expression before it)
			var element Expression
			if p.curTokenIs(lexer.COMMA) {
				// Elision: [, a] or [a, , b]
				element = nil
				elements = append(elements, element)
				// Don't consume comma - let the loop iteration handle it
			} else {
				// Parse actual element - use ASSIGNMENT precedence to exclude assignment expressions
				// This prevents type checking of `b = 10` as an assignment to undeclared `b`
				element = p.parseExpression(ASSIGNMENT)

				// Check for default value syntax: identifier = defaultExpr
				if p.peekTokenIs(lexer.ASSIGN) {
					p.nextToken() // Consume '='
					p.nextToken() // Move to default value expression
					// Use COMMA precedence to allow assignment expressions in defaults
					// e.g., [x, _ = probeDecl = function() {...}]
					defaultExpr := p.parseExpression(COMMA)
					if defaultExpr == nil {
						return nil
					}
					// Create an AssignmentExpression to represent the default value
					// This won't trigger type checking because we're building it manually
					element = &AssignmentExpression{
						Token:    p.curToken,
						Operator: "=",
						Left:     element,
						Value:    defaultExpr,
					}
				}

				elements = append(elements, element)

				// After parsing element, check what's next
				if p.peekTokenIs(lexer.RBRACKET) {
					p.nextToken() // Consume ']'
					break
				} else if p.peekTokenIs(lexer.COMMA) {
					p.nextToken() // Consume ','
					// Check for trailing comma
					if p.peekTokenIs(lexer.RBRACKET) {
						p.nextToken() // Consume ']'
						break
					}
					// Continue to next element
				} else {
					// Error: expected comma or bracket
					p.addError(p.peekToken, fmt.Sprintf("expected ',' or ']' in array pattern, got %s", p.peekToken.Type))
					return nil
				}
			}
		}
	}

	// Convert elements to DestructuringElements (similar to assignment parsing)
	for i, element := range elements {
		var target Expression
		var defaultValue Expression
		var isRest bool

		// Handle elision (holes in array pattern)
		if element == nil {
			// Elision: [, a] - skip this position
			target = nil
			defaultValue = nil
			isRest = false
		} else if spreadExpr, ok := element.(*SpreadElement); ok {
			// This is a rest element: [...rest]
			target = spreadExpr.Argument

			// Validate that rest element doesn't have a default value
			// Invalid: [...x = []]
			if assign, isAssign := target.(*AssignmentExpression); isAssign {
				if !p.tscDiagnostics || !p.canRecover() {
					p.addError(p.curToken, "rest element cannot have a default value")
					return nil
				}
				// checkGrammarBindingElement: reported, then ignored.
				p.addGrammarErrorWithCode(assign.Token, "TS1186", "A rest element cannot have an initializer.")
				target = assign.Left
			}

			defaultValue = nil
			isRest = true
		} else if assignExpr, ok := element.(*AssignmentExpression); ok && assignExpr.Operator == "=" {
			target = assignExpr.Left
			defaultValue = assignExpr.Value
			isRest = false
		} else if lit, def, ok := destructuringPatternLiteral(element); ok {
			// Nested pattern with default: [[a, b] = [1, 2]], [{a, b} = {a: 1, b: 2}]
			target = lit
			defaultValue = def
			isRest = false
		} else {
			target = element
			defaultValue = nil
			isRest = false
		}

		destElement := &DestructuringElement{
			Target:  target,
			Default: defaultValue,
			IsRest:  isRest,
		}

		// Validate that the target is a valid destructuring target (nil is allowed for elision)
		if target != nil && !p.isValidDestructuringTarget(target) {
			p.addError(p.curToken, fmt.Sprintf("invalid destructuring target: %s (expected identifier, array pattern, or object pattern)", target.String()))
			return nil
		}

		// Validate rest element placement
		if isRest {
			// Rest element must be the last element
			if i != len(elements)-1 {
				p.addError(p.curToken, "rest element must be last element in destructuring pattern")
				return nil
			}
		}

		decl.Elements = append(decl.Elements, destElement)
	}

	// Optional type annotation: let [a, b]: [number, string] = ...
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		p.nextToken() // Move to type expression
		decl.TypeAnnotation = p.parseTypeExpression()
		if decl.TypeAnnotation == nil {
			return nil
		}
	}

	// Require initializer only when explicitly requested (not for for-of/for-in loops)
	if requireInitializer {
		if !p.peekTokenIs(lexer.ASSIGN) && p.canRecover() {
			// tsc parses `var [a, b];` and its checker reports TS1182 at the pattern
			// (not in ambient code).
			if p.inAmbientContext == 0 {
				p.addErrorWithCode(patternTok, "TS1182", "A destructuring declaration must have an initializer.")
			}
			decl.Value = p.missingExpression()
			return decl
		}
		if !p.expectPeek(lexer.ASSIGN) {
			p.addError(p.peekToken, "destructuring declaration must have an initializer")
			return nil
		}

		p.nextToken() // Move to RHS expression
		// COMMA precedence: an Initializer is an AssignmentExpression, so it must
		// stop at the comma separating declarators. At LOWEST,
		// `let {a} = obj, b = 2` parsed as one destructuring declaration whose
		// source was the comma expression `(obj, b = 2)` - i.e. `b`'s own value -
		// which is what made #160 silently destructure the wrong thing.
		decl.Value = p.parseExpression(COMMA)
		if decl.Value == nil {
			return nil
		}
		// The statement terminator belongs to whoever owns the declarator list
		// (parseVariableDeclarationList); consuming it here would eat the ';'
		// before that loop could see the clause had ended.
	}

	return decl
}

// parseObjectDestructuringPattern parses an object destructuring pattern like {a, b = 2, ...rest}
// Returns the properties and optional rest property
func (p *Parser) parseObjectDestructuringPattern() ([]*DestructuringProperty, *DestructuringElement) {
	if !p.curTokenIs(lexer.LBRACE) {
		p.addError(p.curToken, "expected '{' for object destructuring pattern")
		return nil, nil
	}

	var properties []*DestructuringProperty
	var restProperty *DestructuringElement

	// Handle empty pattern {}
	if p.peekTokenIs(lexer.RBRACE) {
		p.nextToken() // Consume '}'
		// Return empty slice (not nil) to distinguish from error case
		return []*DestructuringProperty{}, nil
	}

	for !p.peekTokenIs(lexer.RBRACE) && !p.peekTokenIs(lexer.EOF) {
		p.nextToken() // Move to property name or spread

		// Check for spread syntax ...rest
		if p.curTokenIs(lexer.SPREAD) {
			p.nextToken() // Consume '...' to get to identifier

			if !p.curTokenIs(lexer.IDENT) {
				p.addError(p.curToken, "expected identifier after '...' in object destructuring")
				return nil, nil
			}

			elem := &DestructuringElement{
				Target: &Identifier{Token: p.curToken, Value: p.curToken.Literal},
				IsRest: true,
			}
			if restProperty == nil {
				restProperty = elem
			}

			// Rest property must be last
			if !p.peekTokenIs(lexer.RBRACE) {
				if p.canRecover() && p.peekTokenIs(lexer.COMMA) {
					// tsc parses on; its checker reports the rest element.
					p.addSemanticErrorWithCode(p.prevToken, "TS2462", "A rest element must be last in a destructuring pattern.")
					p.nextToken()
					continue
				}
				p.addError(p.curToken, "rest element must be last element in object destructuring pattern")
				return nil, nil
			}

			break
		}

		// Parse property name (identifier, string, number, or computed [expr])
		var propertyKey Expression

		if p.curTokenIs(lexer.LBRACKET) {
			// Computed property name: [expr]
			p.nextToken() // Move past '['
			propertyKey = p.parseExpression(LOWEST)
			if propertyKey == nil {
				return nil, nil
			}
			if !p.expectPeek(lexer.RBRACKET) {
				return nil, nil
			}
			// Wrap in ComputedPropertyName
			propertyKey = &ComputedPropertyName{
				Expr: propertyKey,
			}
		} else if p.curTokenIs(lexer.IDENT) || p.curTokenIs(lexer.STRING) || p.curTokenIs(lexer.NUMBER) || p.curTokenIs(lexer.BIGINT) ||
			// Allow all keywords as property names (JavaScript allows reserved words as property names)
			p.curTokenIs(lexer.BREAK) || p.curTokenIs(lexer.CASE) || p.curTokenIs(lexer.CATCH) ||
			p.curTokenIs(lexer.CLASS) || p.curTokenIs(lexer.CONST) || p.curTokenIs(lexer.CONTINUE) ||
			p.curTokenIs(lexer.DEFAULT) || p.curTokenIs(lexer.DO) || p.curTokenIs(lexer.ELSE) ||
			p.curTokenIs(lexer.EXTENDS) || p.curTokenIs(lexer.FINALLY) || p.curTokenIs(lexer.FOR) ||
			p.curTokenIs(lexer.FUNCTION) || p.curTokenIs(lexer.IF) || p.curTokenIs(lexer.NEW) ||
			p.curTokenIs(lexer.RETURN) || p.curTokenIs(lexer.SWITCH) || p.curTokenIs(lexer.THIS) ||
			p.curTokenIs(lexer.THROW) || p.curTokenIs(lexer.TRY) || p.curTokenIs(lexer.TYPEOF) ||
			p.curTokenIs(lexer.VAR) || p.curTokenIs(lexer.VOID) || p.curTokenIs(lexer.WHILE) ||
			p.curTokenIs(lexer.WITH) || p.curTokenIs(lexer.YIELD) || p.curTokenIs(lexer.GET) ||
			p.curTokenIs(lexer.SET) || p.curTokenIs(lexer.LET) || p.curTokenIs(lexer.AWAIT) ||
			p.curTokenIs(lexer.DELETE) || p.curTokenIs(lexer.IN) || p.curTokenIs(lexer.OF) ||
			p.curTokenIs(lexer.INSTANCEOF) || p.curTokenIs(lexer.STATIC) || p.curTokenIs(lexer.IMPORT) ||
			p.curTokenIs(lexer.EXPORT) || p.curTokenIs(lexer.ASYNC) || p.curTokenIs(lexer.FROM) ||
			p.curTokenIs(lexer.AS) || p.curTokenIs(lexer.NULL) || p.curTokenIs(lexer.TRUE) ||
			p.curTokenIs(lexer.FALSE) || p.curTokenIs(lexer.UNDEFINED) || p.curTokenIs(lexer.TYPE) ||
			p.curTokenIs(lexer.INTERFACE) || p.curTokenIs(lexer.ENUM) || p.curTokenIs(lexer.READONLY) ||
			p.curTokenIs(lexer.ABSTRACT) || p.curTokenIs(lexer.OVERRIDE) || p.curTokenIs(lexer.SUPER) {
			// Regular property name (identifier, keyword, string, number, or bigint)
			if p.curTokenIs(lexer.NUMBER) {
				propertyKey = p.parseNumberLiteral()
			} else if p.curTokenIs(lexer.BIGINT) {
				propertyKey = p.parseBigIntLiteral()
			} else {
				propertyKey = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
				debugPrint("// [PARSER DEBUG] Parsed property key: token=%s, literal=%s\n", p.curToken.Type, p.curToken.Literal)
			}
		} else {
			p.addError(p.curToken, fmt.Sprintf("expected property name, got %s", p.curToken.Type))
			return nil, nil
		}

		property := &DestructuringProperty{
			Key: propertyKey,
		}

		// Check if this is a computed property - computed properties require explicit target
		_, isComputed := propertyKey.(*ComputedPropertyName)

		// Check what follows the property name
		if p.peekTokenIs(lexer.COLON) {
			// Explicit target: { prop: target } or { prop: target = default }
			p.nextToken() // Consume ':'
			p.nextToken() // Move to target

			if p.curTokenIs(lexer.IDENT) {
				property.Target = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
			} else if p.canRecover() && !p.curTokenIs(lexer.LBRACKET) && !p.curTokenIs(lexer.LBRACE) && !p.curTokenIsIdentLike() {
				// tsc's parseBindingIdentifier: a missing name; the token is
				// left for the element list.
				if !p.reportMissingBindingIdentifier() {
					return nil, nil
				}
				property.Target = p.missingExpression()
			} else if p.curTokenIs(lexer.LBRACKET) {
				// Nested array destructuring: {prop: [a, b]}
				property.Target = p.parseArrayLiteral()
				if property.Target == nil {
					return nil, nil
				}
			} else if p.curTokenIs(lexer.LBRACE) {
				// Nested object destructuring: {prop: {a, b}}
				property.Target = p.parseObjectLiteral()
				if property.Target == nil {
					return nil, nil
				}
			} else {
				p.addError(p.curToken, fmt.Sprintf("expected identifier, array pattern, or object pattern after ':' in destructuring pattern, got %s", p.curToken.Type))
				return nil, nil
			}

			// Check for default value
			if p.peekTokenIs(lexer.ASSIGN) {
				p.nextToken() // Consume '='
				p.nextToken() // Move to default expression
				property.Default = p.parseExpression(COMMA)
				if property.Default == nil {
					return nil, nil
				}
			}
		} else if isComputed {
			// Computed properties MUST have an explicit target with ':'
			p.addError(p.peekToken, "computed property names in destructuring require an explicit target (e.g., {[expr]: target})")
			return nil, nil
		} else if ident, ok := propertyKey.(*Identifier); ok && p.canRecover() && ident.Token.Type != lexer.IDENT && tscReservedWords[ident.Value] {
			// tsc: a reserved word is no binding name, so the property needs
			// ':' and a target, which are missing.
			p.addErrorWithCode(p.peekToken, errors.TS1005, "':' expected.")
			property.Target = p.missingExpression()
			if p.peekTokenIs(lexer.ASSIGN) {
				p.nextToken() // Consume '='
				p.nextToken() // Move to default expression
				property.Default = p.parseExpression(COMMA)
				if property.Default == nil {
					return nil, nil
				}
			}
		} else if p.peekTokenIs(lexer.ASSIGN) {
			// Shorthand with default: { prop = default }
			// Only valid for identifier keys
			if ident, ok := propertyKey.(*Identifier); ok {
				property.Target = &Identifier{Token: ident.Token, Value: ident.Value}
				p.nextToken() // Consume '='
				p.nextToken() // Move to default expression
				property.Default = p.parseExpression(COMMA)
				if property.Default == nil {
					return nil, nil
				}
			} else {
				p.addError(p.curToken, "shorthand syntax only works with identifier keys")
				return nil, nil
			}
		} else {
			// Shorthand without default: { prop }
			// Only valid for identifier keys
			if ident, ok := propertyKey.(*Identifier); ok {
				property.Target = &Identifier{Token: ident.Token, Value: ident.Value}
			} else {
				p.addError(p.curToken, "shorthand syntax only works with identifier keys")
				return nil, nil
			}
		}

		properties = append(properties, property)

		// Check for comma or closing brace
		if p.peekTokenIs(lexer.COMMA) {
			p.nextToken() // Consume comma
		} else if !p.peekTokenIs(lexer.RBRACE) {
			if p.canRecover() && (p.isKeywordThatCanBeIdentifier(p.peekToken.Type) || p.peekTokenIs(lexer.IDENT) || p.peekTokenIs(lexer.STRING) || p.peekTokenIs(lexer.NUMBER) || p.peekTokenIs(lexer.LBRACKET) || p.peekTokenIs(lexer.SPREAD)) {
				// tsc's parseDelimitedList: the comma is missing but the next
				// element starts here.
				p.addErrorWithCode(p.peekToken, errors.TS1005, "',' expected.")
				continue
			}
			p.addError(p.peekToken, fmt.Sprintf("expected ',' or '}' after property in destructuring pattern, got %s", p.peekToken.Type))
			return nil, nil
		}
	}

	if !p.expectPeek(lexer.RBRACE) {
		return nil, nil
	}

	return properties, restProperty
}

// parseObjectDestructuringDeclaration handles let/const/var {a, b} = expr
func (p *Parser) parseObjectDestructuringDeclaration(declToken *lexer.Token, isConst bool, requireInitializer bool) *ObjectDestructuringDeclaration {
	patternTok := p.curToken
	decl := &ObjectDestructuringDeclaration{
		Token:   declToken,
		IsConst: isConst,
	}

	// Current token is '{', parse the destructuring pattern
	properties, restProp := p.parseObjectDestructuringPattern()
	if properties == nil && restProp == nil {
		return nil // Error already reported
	}

	decl.Properties = properties
	decl.RestProperty = restProp

	// Optional type annotation: let {a, b}: {a: number, b: string} = ...
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		p.nextToken() // Move to type expression
		decl.TypeAnnotation = p.parseTypeExpression()
		if decl.TypeAnnotation == nil {
			return nil
		}
	}

	// Require initializer only when explicitly requested (not for for-of/for-in loops)
	if requireInitializer {
		if !p.peekTokenIs(lexer.ASSIGN) && p.canRecover() {
			// tsc parses `var [a, b];` and its checker reports TS1182 at the pattern
			// (not in ambient code).
			if p.inAmbientContext == 0 {
				p.addErrorWithCode(patternTok, "TS1182", "A destructuring declaration must have an initializer.")
			}
			decl.Value = p.missingExpression()
			return decl
		}
		if !p.expectPeek(lexer.ASSIGN) {
			p.addError(p.peekToken, "destructuring declaration must have an initializer")
			return nil
		}

		p.nextToken() // Move to RHS expression
		// COMMA precedence: an Initializer is an AssignmentExpression, so it must
		// stop at the comma separating declarators. At LOWEST,
		// `let {a} = obj, b = 2` parsed as one destructuring declaration whose
		// source was the comma expression `(obj, b = 2)` - i.e. `b`'s own value -
		// which is what made #160 silently destructure the wrong thing.
		decl.Value = p.parseExpression(COMMA)
		if decl.Value == nil {
			return nil
		}
		// The statement terminator belongs to whoever owns the declarator list
		// (parseVariableDeclarationList); consuming it here would eat the ';'
		// before that loop could see the clause had ended.
	}

	return decl
}

// --- New: While Statement Parsing ---

func (p *Parser) parseWhileStatement() *WhileStatement {
	// Parses 'while' '(' <condition> ')' <block_statement>
	stmt := &WhileStatement{Token: p.curToken} // Current token is 'while'

	if !p.expectPeek(lexer.LPAREN) {
		return nil // Expected '(' after 'while'
	}

	p.nextToken() // Consume '('
	stmt.Condition = p.parseExpression(LOWEST)

	if !p.expectPeek(lexer.RPAREN) {
		return nil // Expected ')' after condition
	}
	// See parseIfStatement's identical rescan for why (#235).
	p.rescanPeekAsRegex()

	// --- MODIFIED: Handle both block statements and single statements ---
	if p.peekTokenIs(lexer.LBRACE) {
		// Block statement case: while (condition) { ... }
		if !p.expectPeek(lexer.LBRACE) {
			return nil
		}
		stmt.Body = p.parseBlockStatement()
	} else {
		// Single statement case: while (condition) statement
		p.nextToken() // Move to the start of the statement
		bodyStmt := p.parseSubStatement(subStatementOther)
		if bodyStmt == nil {
			return nil
		}
		// Wrap the single statement in a BlockStatement
		stmt.Body = &BlockStatement{
			Token:               p.curToken,
			Statements:          []Statement{bodyStmt},
			HoistedDeclarations: make(map[string]Expression),
		}
	}
	// --- END MODIFICATION ---

	return stmt
}

// --- With Statement Parsing ---

func (p *Parser) parseWithStatement() *WithStatement {
	// Parses 'with' '(' <expression> ')' <statement>
	// Per ECMAScript spec, 'with' is not allowed in strict mode
	if p.strictMode {
		if !p.tscDiagnostics {
			p.addError(p.curToken, "Strict mode code may not include a with statement")
			return nil
		}
		// tsc's binder reports this and the statement is still checked.
		p.addSemanticErrorWithCode(p.curToken, "TS1101", "'with' statements are not allowed in strict mode.")
	}

	stmt := &WithStatement{Token: p.curToken} // Current token is 'with'

	if !p.expectPeek(lexer.LPAREN) {
		return nil // Expected '(' after 'with'
	}

	p.nextToken() // Consume '('
	stmt.Expression = p.parseExpression(LOWEST)

	if !p.expectPeek(lexer.RPAREN) {
		return nil // Expected ')' after expression
	}
	// See parseIfStatement's identical rescan for why (#235).
	p.rescanPeekAsRegex()

	bodyStart := p.peekToken.StartPos
	// Handle both block statements and single statements
	if p.peekTokenIs(lexer.LBRACE) {
		// Block statement case: with (expression) { ... }
		if !p.expectPeek(lexer.LBRACE) {
			return nil
		}
		stmt.Body = p.parseBlockStatement()
	} else {
		// Single statement case: with (expression) statement
		p.nextToken() // Move to the start of the statement
		stmt.Body = p.parseSubStatement(subStatementOther)
		if stmt.Body == nil {
			return nil
		}
	}
	if p.tscDiagnostics {
		p.uncheckedSpans = append(p.uncheckedSpans, [2]int{bodyStart, p.curToken.EndPos})
	}

	return stmt
}

// --- New: For Statement Parsing ---

func (p *Parser) parseForStatement() Statement {
	// Parse the opening structure first
	forToken := p.curToken

	// Check for 'for await (' syntax (for-await-of loop)
	isAsync := false
	if p.peekTokenIs(lexer.AWAIT) {
		isAsync = true
		p.nextToken() // Consume 'await' token
		if p.tscDiagnostics && p.inStaticBlock {
			// checkGrammarForInOrForOfStatement
			p.addGrammarErrorWithCode(p.curToken, "TS18038", "'for await' loops cannot be used inside a class static block.")
		}
	}

	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Check what comes after the opening paren (and optional 'await') to decide which parser to use
	// We need to peek ahead before advancing

	// Handle empty initializer case: for(; ...)
	if p.peekTokenIs(lexer.SEMICOLON) {
		if isAsync {
			p.addError(p.curToken, "for-await can only be used with for-of loops, not regular for loops")
			return nil
		}
		return p.parseRegularForOrForIn(forToken)
	}

	// For declaration keywords or identifiers, we need to check if it's for-of/for-in
	// Peek ahead to see the first token after '(' (and optional 'await')
	//
	// IMPORTANT: Per ECMAScript spec, 'let' is only treated as a declaration keyword
	// if followed by '[' (destructuring) or an identifier. Otherwise, 'let' can be
	// an identifier in non-strict mode. The spec says: lookahead ∉ { let [ }
	// So "for (let; ...)" should treat 'let' as an identifier expression.
	if p.peekTokenIs(lexer.LET) {
		// Use lookAhead to see what follows 'let' (token at position 1 = after peekToken)
		nextAfterLet := p.lookAhead(1).Type
		if nextAfterLet == lexer.LBRACKET || nextAfterLet == lexer.LBRACE ||
			nextAfterLet == lexer.IDENT || p.isKeywordThatCanBeIdentifier(nextAfterLet) {
			// This is a let declaration: let [x], let {x}, let x
			p.nextToken() // Advance to 'let'
			return p.parseForStatementOrForOf(forToken, isAsync)
		}
		// Otherwise, 'let' is an identifier - fall through to regular expression handling
	}
	if p.peekTokenIs(lexer.CONST) || p.peekTokenIs(lexer.VAR) {
		// Advance to the keyword
		p.nextToken()
		return p.parseForStatementOrForOf(forToken, isAsync)
	}
	// `for (using d of xs)` / `for (using d = e;;)`, and the `await using`
	// forms. `using` is contextual, so require an actual binding name after it:
	// `for (using of xs)` is a for-of over a variable named `using`, and
	// `for (await foo; ...)` is an await expression, not a declaration.
	if p.startsUsingDeclarationAt(0) {
		p.nextToken() // Advance to 'using'
		return p.parseForStatementOrForOf(forToken, isAsync)
	}
	if p.peekTokenIs(lexer.AWAIT) && (p.startsUsingDeclarationAt(1) || p.tscAwaitUsingOfAt(0)) {
		p.nextToken() // Advance to 'await'
		return p.parseForStatementOrForOf(forToken, isAsync)
	}

	// For destructuring patterns or parenthesized expressions, check if followed by OF/IN
	if p.peekTokenIs(lexer.LBRACKET) || p.peekTokenIs(lexer.LBRACE) || p.peekTokenIs(lexer.LPAREN) {
		// Advance to the pattern or paren
		p.nextToken() // Now at [, {, or (
		// Destructuring patterns and parenthesized expressions in for loops could be for-of/for-in
		// Parse as expression to handle cases like: for ([x] of items) or for ((x) in obj)
		return p.parseForStatementOrForOf(forToken, isAsync)
	}

	// For 'this' expressions, check if followed by DOT for member access: for (this.x of items)
	if p.peekTokenIs(lexer.THIS) {
		p.nextToken() // Now at 'this'
		if p.peekTokenIs(lexer.DOT) || p.peekTokenIs(lexer.LBRACKET) {
			// This is this.x or this[x] - could be for-of/for-in assignment
			return p.parseForStatementOrForOf(forToken, isAsync)
		}
		// 'this' alone cannot be assignment target, so parse as regular for
		if isAsync {
			p.addError(p.curToken, "for-await can only be used with for-of loops, not regular for loops")
			return nil
		}
		return p.parseRegularForOrForIn(forToken)
	}

	// For identifiers (including contextual keywords like 'let', 'async' used as identifiers),
	// check if it's followed by OF/IN or could be a member expression
	if p.peekTokenIs(lexer.IDENT) || p.peekTokenIs(lexer.LET) || p.peekTokenIs(lexer.ASYNC) ||
		p.isKeywordThatCanBeIdentifier(p.peekToken.Type) {
		// Save position, advance to check what follows
		p.nextToken() // Now at IDENT or contextual keyword

		// Check for member expression patterns: obj.x, obj[x], this.x
		// BUT NOT for 'await [' which is an await expression, not member access
		if (p.peekTokenIs(lexer.DOT) || p.peekTokenIs(lexer.LBRACKET)) && !p.curTokenIs(lexer.AWAIT) {
			// This is a member expression - could be for-of/for-in assignment
			return p.parseForStatementOrForOf(forToken, isAsync)
		}
		// A call in the head (`for (foo().x of y)`): tsc parses any LeftHandSideExpression
		// there, so decide by what follows the whole expression.
		if (p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.OPTIONAL_CHAINING)) && !p.curTokenIs(lexer.AWAIT) && !p.curTokenIs(lexer.ASYNC) && p.forHeadIsInOf() {
			return p.parseForStatementOrForOf(forToken, isAsync)
		}

		// Check for for-of/for-in, but NOT if this is 'async of =>' (arrow function)
		// 'async of =>' means: async arrow function with parameter 'of'
		if p.peekTokenIs(lexer.OF) {
			// Look ahead: if 'of' is followed by '=>', this is an arrow function, not for-of
			if p.peekTokenIs2(lexer.ARROW) {
				// This is 'async of =>' - parse as regular for loop with arrow function initializer
				if isAsync {
					p.addError(p.curToken, "for-await can only be used with for-of loops, not regular for loops")
					return nil
				}
				return p.parseRegularForOrForIn(forToken)
			}
			return p.parseForStatementOrForOf(forToken, isAsync)
		}

		if p.peekTokenIs(lexer.IN) {
			return p.parseForStatementOrForOf(forToken, isAsync)
		}
		// Not for-of/for-in, go back and parse as regular for
		// But we can't go back! So we need to stay at IDENT and let parseRegularForStatement handle it
		// Actually, parseRegularForStatement will skip LPAREN check since we're at IDENT
		// So it will parse the ident as an expression
		if isAsync {
			p.addError(p.curToken, "for-await can only be used with for-of loops, not regular for loops")
			return nil
		}
		return p.parseRegularForOrForIn(forToken)
	}

	// Any other token means it's a regular for loop with expression initializer
	// Don't advance - let parseRegularForStatement handle the LPAREN
	if isAsync {
		p.addError(p.curToken, "for-await can only be used with for-of loops, not regular for loops")
		return nil
	}
	return p.parseRegularForOrForIn(forToken)
}

// --- New: Break/Continue Statement Parsing ---

func (p *Parser) parseBreakStatement() *BreakStatement {
	stmt := &BreakStatement{Token: p.curToken} // Current token is 'break'
	breakLine := p.curToken.Line

	// Check for optional label - must be on the same line (restricted production)
	if p.peekTokenIs(lexer.IDENT) && p.peekToken.Line == breakLine {
		p.nextToken()
		stmt.Label = &Identifier{
			Token: p.curToken,
			Value: p.curToken.Literal,
		}
	}
	p.checkJump(stmt.Token, stmt.Label, false)

	p.consumeStatementEnd()

	return stmt
}

func (p *Parser) parseEmptyStatement() *EmptyStatement {
	stmt := &EmptyStatement{Token: p.curToken} // Current token is ';'
	// TS1036: statements are not allowed in ambient contexts. A stray empty
	// statement inside `declare namespace X { ... }` triggers this in tsc.
	if p.inAmbientContext > 0 {
		p.addGrammarErrorWithCode(p.curToken, "TS1036", "Statements are not allowed in ambient contexts.")
	}
	// Empty statement is just a semicolon, no additional parsing needed
	return stmt
}

func (p *Parser) parseContinueStatement() *ContinueStatement {
	stmt := &ContinueStatement{Token: p.curToken} // Current token is 'continue'
	continueLine := p.curToken.Line

	// Check for optional label - must be on the same line (restricted production)
	if p.peekTokenIs(lexer.IDENT) && p.peekToken.Line == continueLine {
		p.nextToken()
		stmt.Label = &Identifier{
			Token: p.curToken,
			Value: p.curToken.Literal,
		}
	}
	p.checkJump(stmt.Token, stmt.Label, true)

	p.consumeStatementEnd()

	return stmt
}

// --- New: Labeled Statement Parsing ---

func (p *Parser) parseLabeledStatement() *LabeledStatement {
	stmt := &LabeledStatement{Token: p.curToken}

	// Create the label identifier
	stmt.Label = &Identifier{
		Token: p.curToken,
		Value: p.curToken.Literal,
	}

	// Expect and consume the colon
	if !p.expectPeek(lexer.COLON) {
		return nil
	}

	// Parse the labeled statement
	p.nextToken()
	p.pushLabel(stmt.Token, stmt.Label.Value)
	stmt.Statement = p.parseSubStatement(subStatementLabel)
	p.labels = p.labels[:len(p.labels)-1]

	return stmt
}

// --- New: Do-While Statement Parsing ---

func (p *Parser) parseDoWhileStatement() *DoWhileStatement {
	stmt := &DoWhileStatement{Token: p.curToken}

	// --- MODIFIED: Handle both block statements and single statements ---
	if p.peekTokenIs(lexer.LBRACE) {
		// Block statement case: do { ... } while (condition)
		if !p.expectPeek(lexer.LBRACE) {
			return nil
		}
		stmt.Body = p.parseBlockStatement()
	} else {
		// Single statement case: do statement while (condition)
		p.nextToken() // Move to the start of the statement
		bodyStmt := p.parseSubStatement(subStatementOther)
		if bodyStmt == nil {
			return nil
		}
		// Wrap the single statement in a BlockStatement
		stmt.Body = &BlockStatement{
			Token:               p.curToken,
			Statements:          []Statement{bodyStmt},
			HoistedDeclarations: make(map[string]Expression),
		}
	}
	// --- END MODIFICATION ---

	// Expect 'while' after the block
	if !p.expectPeek(lexer.WHILE) {
		return nil
	}

	// Expect '(' after 'while'
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	p.nextToken() // Consume '(', move to expression
	stmt.Condition = p.parseExpression(LOWEST)

	// Expect ')' after expression
	if !p.expectPeek(lexer.RPAREN) {
		return nil
	}

	// Optional semicolon
	if p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken()
	}

	return stmt
}

// --- New: Update Expression Parsing ---
// isValidLValue checks if an expression can be used as an lvalue (left-hand side of assignment or update operations)
func (p *Parser) isValidLValue(expr Expression) bool {
	switch expr.(type) {
	case *Identifier:
		return true
	case *IndexExpression:
		return true
	case *MemberExpression:
		return true
	case *UndefinedLiteral:
		// 'undefined' is not a reserved word in ECMAScript - just an ordinary
		// (if usually non-writable) identifier - so `undefined = x` is
		// syntactically a plain identifier assignment, same as `NaN = x` or
		// `Infinity = x` (#440 follow-up). Whether the store actually takes
		// effect (a shadowing local binding) or is a no-op/TypeError (the
		// real read-only global) is resolved later, not here.
		return true
	case *TypeAssertionExpression, *SatisfiesExpression, *NonNullExpression:
		// TS-only wrappers are transparent to assignment: `(n as any) = 2`,
		// `x! += 1` assign to what they wrap (#616).
		return p.isValidLValue(UnwrapTypeAssertions(expr))
	default:
		return false
	}
}

// isSyntacticLHSExpression reports whether expr has the shape of a
// LeftHandSideExpression. tsc only parses `x = y` when x does; for anything
// else (`1 >> = 2`, `a + b = c`) the `=` is a syntax error, not an assignment
// with an invalid target.
func isSyntacticLHSExpression(expr Expression) bool {
	switch expr.(type) {
	case *InfixExpression, *PrefixExpression, *UpdateExpression, *TernaryExpression,
		*AssignmentExpression, *ArrowFunctionLiteral, *YieldExpression, *AwaitExpression,
		*TypeofExpression:
		return false
	}
	return expr != nil
}

// UnwrapTypeAssertions strips the TypeScript-only `as`, `satisfies` and `!`
// wrappers around an expression, which have no runtime effect.
func UnwrapTypeAssertions(expr Expression) Expression {
	for {
		switch e := expr.(type) {
		case *TypeAssertionExpression:
			expr = e.Expression
		case *SatisfiesExpression:
			expr = e.Expression
		case *NonNullExpression:
			expr = e.Expression
		default:
			return expr
		}
	}
}

// peekStartsUnaryOnly reports whether the peek token can only start a unary
// expression, never a left-hand-side expression.
func (p *Parser) peekStartsUnaryOnly() bool {
	switch p.peekToken.Type {
	case lexer.INC, lexer.DEC, lexer.PLUS, lexer.MINUS, lexer.BANG, lexer.BITWISE_NOT, lexer.TYPEOF, lexer.VOID, lexer.DELETE:
		return true
	case lexer.AWAIT:
		return p.inAsyncFunction > 0 && p.inNonAsyncFunction == 0
	}
	return false
}

func (p *Parser) parsePrefixUpdateExpression() Expression {
	expr := &UpdateExpression{
		Token:    p.curToken, // ++ or --
		Operator: p.curToken.Literal,
		Prefix:   true,
	}
	if p.tscDiagnostics && p.canRecover() && p.peekStartsUnaryOnly() {
		// The operand is parsed as a left-hand-side expression, which a
		// unary operator (or `await` in an async body) cannot start.
		p.addErrorWithCode(p.peekToken, "TS1109", "Expression expected.")
		expr.Argument = p.missingExpression()
		return expr
	}
	p.nextToken() // Consume ++ or --
	// The operand is a LeftHandSideExpression: it does not take a postfix
	// ++/-- of its own, so `++a++` is a syntax error, as in tsc.
	expr.Argument = p.parseExpression(POSTFIX)

	// Check if argument is assignable (Identifier, IndexExpression, or MemberExpression)
	if expr.Argument == nil {
		return nil
	}
	if !p.isValidLValue(expr.Argument) && !p.tscDiagnostics {
		msg := fmt.Sprintf("invalid argument for prefix %s: expected identifier, member expression, or index expression, got %T",
			expr.Operator, expr.Argument)
		p.addError(expr.Token, msg)
		return nil
	}

	return expr
}

func (p *Parser) parsePostfixUpdateExpression(left Expression) Expression {
	expr := &UpdateExpression{
		Token:    p.curToken, // ++ or --
		Operator: p.curToken.Literal,
		Argument: left, // Argument is the expression on the left
		Prefix:   false,
	}

	// Check if argument is assignable (Identifier, IndexExpression, or MemberExpression)
	if !p.isValidLValue(expr.Argument) && !p.tscDiagnostics {
		msg := fmt.Sprintf("invalid argument for postfix %s: expected identifier, member expression, or index expression, got %T",
			expr.Operator, expr.Argument)
		p.addError(expr.Token, msg)
		return nil
	}

	// No need to consume token, parseExpression loop does that.
	return expr
}

// parseNonNullExpression parses the non-null assertion operator (x!)
// This is a TypeScript-only operator that asserts a value is not null/undefined
func (p *Parser) parseNonNullExpression(left Expression) Expression {
	expr := &NonNullExpression{
		Token:      p.curToken, // !
		Expression: left,
	}
	// No need to consume token, parseExpression loop does that.
	return expr
}

// --- NEW: Array Literal Parsing ---
func (p *Parser) parseArrayLiteral() Expression {
	defer p.withIn()()
	array := p.arena.NewArrayLiteral()
	array.Token = p.curToken // '['
	debugPrint("parseArrayLiteral: start '['")
	// Special-case sparse array literal of the form [,,] or with leading/trailing commas.
	// parseExpressionList expects an element expression before commas; for sparse arrays,
	// treat missing elements as undefined placeholders.
	elements := []Expression{}
	var elisions []bool // lazily backfilled to stay parallel to elements - see below
	sawElision := false
	// Advance to first token after '['
	p.nextToken()
	for !p.curTokenIs(lexer.RBRACKET) && !p.curTokenIs(lexer.EOF) {
		if p.curTokenIs(lexer.COMMA) {
			// Elision: push an explicit undefined literal node, and record
			// this position as a genuine hole (as opposed to a literal
			// `undefined`) for compileArrayLiteral - see ArrayLiteral.Elisions.
			if !sawElision {
				// First hole seen: backfill `false` for every element parsed
				// so far so elisions stays index-aligned with elements.
				elisions = make([]bool, len(elements))
				sawElision = true
			}
			elements = append(elements, &UndefinedLiteral{Token: p.curToken})
			elisions = append(elisions, true)
			// Consume comma and continue; multiple commas generate multiple holes
			p.nextToken()
			continue
		}
		// Parse element at ASSIGNMENT precedence to exclude assignment expressions
		// This prevents: [x = 10, y = 20] from parsing comma as operator in assignment RHS
		// We manually handle `=` for default values (cover grammar)
		elem := p.parseExpression(ASSIGNMENT)
		if elem == nil {
			return nil
		}

		// Check for default value syntax in array patterns: identifier = defaultExpr
		// This is for cover grammar: [x = 10] can be both array literal and destructuring pattern
		if p.peekTokenIs(lexer.ASSIGN) {
			p.nextToken() // Consume '='
			p.nextToken() // Move to default value expression
			// Parse default expression at ARG_SEPARATOR precedence to allow assignment expressions
			// (e.g., [a = b = c] should parse b = c as the default value for a)
			defaultExpr := p.parseExpression(ARG_SEPARATOR)
			if defaultExpr == nil {
				return nil
			}
			// Create AssignmentExpression to represent the default
			elem = &AssignmentExpression{
				Token:    p.curToken,
				Operator: "=",
				Left:     elem,
				Value:    defaultExpr,
			}
		} else if p.isCompoundAssignmentToken(p.peekToken.Type) {
			// Compound assignment operators (+=, -=, ||=, etc.) have no
			// destructuring-default meaning the way bare '=' does above -
			// `[x += 1] = arr` isn't valid destructuring syntax either, so
			// there's no cover-grammar ambiguity to protect against here.
			// Parse a real assignment expression directly (paserati#454).
			p.nextToken() // move onto the compound-assignment operator
			elem = p.parseAssignmentExpression(elem)
			if elem == nil {
				return nil
			}
		}

		elements = append(elements, elem)
		if sawElision {
			// Keep elisions parallel to elements once any hole has been seen.
			elisions = append(elisions, false)
		}
		if debugParser {
			debugPrint("parseArrayLiteral: appended element=%T ('%s')", elem, elem.String())
		}
		// Optional comma between elements
		if p.peekTokenIs(lexer.COMMA) {
			if _, isSpread := elem.(*SpreadElement); isSpread {
				array.CommaAfterSpread = true
			}
			p.nextToken() // move to comma
			p.nextToken() // move past comma
			debugPrint("parseArrayLiteral: consumed ',', cur='%s'", p.curToken.Literal)
			continue
		}
		// Otherwise, expect ']' next
		if !p.peekTokenIs(lexer.RBRACKET) {
			if !p.canRecover() {
				p.addError(p.curToken, "expected ',' or ']' in array literal")
				return nil
			}
			switch p.recoverMissingComma(lexer.RBRACKET) {
			case listContinue:
				p.nextToken()
				continue
			case listAbort:
				array.Elements = elements
				array.Elisions = elisions
				return array
			}
		}
		p.nextToken() // move to ']'
	}
	if debugParser {
		debugPrint("parseArrayLiteral: end ']' elements=%d", len(elements))
	}
	if !p.curTokenIs(lexer.RBRACKET) {
		p.peekError(lexer.RBRACKET)
		if !p.canRecover() {
			return nil
		}
	}
	array.Elements = elements
	array.Elisions = elisions
	return array
}

// --- NEW: Index Expression Parsing ---
func (p *Parser) parseIndexExpression(left Expression) Expression {
	exp := &IndexExpression{
		Token: p.curToken, // '['
		Left:  left,
	}

	if p.peekTokenIs(lexer.RBRACKET) && p.canRecover() {
		// tsc: a missing argument, reported at the ']'.
		p.addErrorWithCode(p.peekToken, "TS1011", "An element access expression should take an argument.")
		exp.Index = p.missingExpression()
		p.nextToken()
		return exp
	}
	p.nextToken() // Consume '[', move to the start of the index expression
	exp.Index = p.parseExpression(LOWEST)
	if exp.Index == nil {
		return nil // Error parsing index expression
	}

	if !p.expectPeek(lexer.RBRACKET) {
		return nil // Expected ']'
	}

	return exp
}

// --- NEW: parseMemberExpression function ---
func (p *Parser) parseMemberExpression(left Expression) Expression {
	// Current token should be DOT
	exp := p.arena.NewMemberExpression()
	exp.Token = p.curToken // The '.' token
	exp.Object = left

	// Set precedence for parsing the property identifier
	// Member access has higher precedence than most operators

	// Move to the next token (which should be the property name)
	p.nextToken()

	// Parse property name (allowing keywords as property names)
	propIdent := p.parsePropertyName()
	if propIdent == nil && p.canRecover() {
		// tsc's parseRightSideOfDot: a missing name, reported at the token,
		// which is left for whatever follows.
		p.addErrorWithCode(p.curToken, errors.TS1003, "Identifier expected.")
		if p.stepBackForMissing() {
			exp.Property = p.missingExpression()
			return exp
		}
		return nil
	}
	if propIdent == nil {
		// If the token after '.' is not a valid property name, it's a syntax error.
		msg := fmt.Sprintf("expected identifier after '.', got %s", p.curToken.Type)
		p.addError(p.curToken, msg)
		return nil
	}

	exp.Property = propIdent
	if propIdent.Token.Type == lexer.PRIVATE_IDENT {
		if _, isSuper := left.(*SuperExpression); isSuper {
			p.addError(propIdent.Token, "Unexpected private field")
		}
		p.notePrivateReference(propIdent.Token)
	}

	// We don't call parseExpression here because the right side MUST be an identifier.
	// The precedence check in the main parseExpression loop handles chaining, e.g., a.b.c
	return exp
}

// addError creates a SyntaxError and appends it to the parser's error list.
// Limits the number of errors to prevent memory exhaustion from infinite parsing loops.
// addErrorWithCode reports a syntax error tagged with the TypeScript error
// code it corresponds to. Messages on coded diagnostics must match
// TypeScript's wording exactly — see checker.addErrorWithCode.
func (p *Parser) addErrorWithCode(tok *lexer.Token, code string, msg string) {
	// tsc's scanner reports a bad token as it scans it, before the parser
	// can complain about what it expected there.
	if p.tscDiagnostics && tok != nil && tok.Type == lexer.ILLEGAL && len(tok.Diags) == 0 && code != errors.TS1127 && !grammarCodes[code] {
		p.reportIllegalToken(tok)
		return
	}
	before := len(p.errors)
	p.addError(tok, msg)
	if len(p.errors) > before {
		if syntaxErr, ok := p.errors[len(p.errors)-1].(*errors.SyntaxError); ok {
			syntaxErr.ErrorCode = code
			syntaxErr.Grammar = grammarCodes[code]
		}
	}
}

func (p *Parser) addError(tok *lexer.Token, msg string) {
	// Prevent memory exhaustion from infinite error generation
	const maxErrors = 1000
	if len(p.errors) >= maxErrors {
		if len(p.errors) == maxErrors {
			// Add one final error indicating we hit the limit
			syntaxErr := &errors.SyntaxError{
				Position: errors.Position{
					Line:     tok.Line,
					Column:   tok.Column,
					StartPos: tok.StartPos,
					EndPos:   tok.EndPos,
					Source:   p.source,
				},
				Msg: fmt.Sprintf("too many parse errors (limit: %d), stopping parser", maxErrors),
			}
			p.errors = append(p.errors, syntaxErr)
		}
		return // Stop adding more errors
	}

	// Like tsc's parseErrorAtPosition, never report a second syntax error at the
	// same position: the first one is the root cause, later ones are fallout.
	code, msg := tsCodeForMessage(msg)
	if n := len(p.errors); n > 0 && !grammarCodes[code] {
		if last, ok := p.errors[n-1].(*errors.SyntaxError); ok && !last.Grammar && last.Position.StartPos == tok.StartPos && last.Position.Line == tok.Line {
			return
		}
	}
	syntaxErr := &errors.SyntaxError{
		Position: errors.Position{
			Line:     tok.Line,
			Column:   tok.Column,
			StartPos: tok.StartPos,
			EndPos:   tok.EndPos,
			Source:   p.source, // Use parser's cached source context
		},
		Msg:       msg,
		ErrorCode: code,
		Grammar:   grammarCodes[code],
	}
	p.errors = append(p.errors, syntaxErr)
}

// --- NEW: Switch Statement Parsing ---

// parseSwitchStatement parses a switch statement:
// switch ( <expression> ) { <caseClauses> }
func (p *Parser) parseSwitchStatement() *SwitchStatement {
	stmt := &SwitchStatement{Token: p.curToken} // 'switch' token
	stmt.Cases = []*SwitchCase{}

	if !p.expectPeek(lexer.LPAREN) {
		return nil // Expected '(' after 'switch'
	}

	p.nextToken() // Consume '('
	stmt.Expression = p.parseExpression(LOWEST)
	if stmt.Expression == nil {
		return nil // Error parsing switch expression
	}

	if !p.expectPeek(lexer.RPAREN) {
		return nil // Expected ')' after switch expression
	}

	if !p.expectPeek(lexer.LBRACE) {
		return nil // Expected '{' to start switch body
	}

	p.nextToken() // Consume '{'

	// Parse case/default clauses
	for !p.curTokenIs(lexer.RBRACE) && !p.curTokenIs(lexer.EOF) {
		if p.curTokenIs(lexer.CASE) || p.curTokenIs(lexer.DEFAULT) {
			caseClause := p.parseSwitchCase()
			if caseClause != nil {
				stmt.Cases = append(stmt.Cases, caseClause)
			} else {
				// Error parsing case, try to recover by advancing until next potential case/default/end
				p.nextToken() // Consume the token that caused the error in parseSwitchCase
				for !p.curTokenIs(lexer.CASE) && !p.curTokenIs(lexer.DEFAULT) && !p.curTokenIs(lexer.RBRACE) && !p.curTokenIs(lexer.EOF) {
					p.nextToken()
				}
				continue // Continue parsing the next case/default if found
			}
			// parseSwitchCase leaves the current token at the start of the *next* case/default or RBRACE
		} else if p.tscDiagnostics && p.canRecover() {
			// tsc's parseList(SwitchClauses): report the token, then end the
			// case block at one an enclosing list can use (the missing '}'
			// lands on the same token), or skip it.
			p.addErrorWithCode(p.curToken, "TS1130", "'case' or 'default' expected.")
			if listAbortsAt(p.curToken) {
				p.stepBackForMissing()
				return stmt
			}
			p.nextToken()
		} else {
			msg := fmt.Sprintf("expected 'case' or 'default' inside switch block, got %s instead", p.curToken.Type)
			p.addError(p.curToken, msg)
			// Recovery: Advance until we potentially find the next clause or the end brace
			for !p.curTokenIs(lexer.CASE) && !p.curTokenIs(lexer.DEFAULT) && !p.curTokenIs(lexer.RBRACE) && !p.curTokenIs(lexer.EOF) {
				p.nextToken()
			}
		}
		// Do not call nextToken() here, parseSwitchCase or the error recovery loop should leave curToken ready for the next iteration check
	}

	if !p.curTokenIs(lexer.RBRACE) {
		p.peekError(lexer.RBRACE) // Expected '}'
		return nil
	}

	// Don't consume '}' here, let the main ParseProgram loop advance

	return stmt
}

// parseSwitchCase parses a single 'case' or 'default' clause within a switch statement.
func (p *Parser) parseSwitchCase() *SwitchCase {
	caseClause := &SwitchCase{Token: p.curToken} // 'case' or 'default' token

	if p.curTokenIs(lexer.CASE) {
		p.nextToken() // Consume 'case'
		caseClause.Condition = p.parseExpression(LOWEST)
		if caseClause.Condition == nil {
			return nil // Error parsing case condition
		}
		// After parseExpression, curToken is the last token of the expression.
		// We expect the *next* token (peek) to be ':'.
		if !p.peekTokenIs(lexer.COLON) { // Check if peek is colon
			p.peekError(lexer.COLON)
			return nil // Expected ':' after case expression
		}
		// Colon is present in peek. Advance twice: once past expr end, once past colon.
		p.nextToken() // Consume end-of-expression token
		p.nextToken() // Consume ':'
	} else { // Must be DEFAULT
		p.nextToken() // Consume 'default'
		// Now curToken *should* be the ':'.
		if !p.curTokenIs(lexer.COLON) { // Check the CURRENT token
			p.peekError(lexer.COLON) // Report error based on expectation
			return nil               // Expected ':' immediately after 'default'
		}
		// curToken is ':', condition is nil implicitly.
		p.nextToken() // Consume ':' once
	}

	// Now curToken is the first token of the statement list after the colon.

	// Parse the statements belonging to this case
	caseClause.Body = &BlockStatement{Token: caseClause.Token}
	caseClause.Body.Statements = []Statement{}
	caseClause.Body.HoistedDeclarations = make(map[string]Expression) // Initialize for function hoisting

	// Loop until the next case, default, or the end of the switch block
	// Similar loop logic as parseBlockStatement
	for !p.curTokenIs(lexer.CASE) && !p.curTokenIs(lexer.DEFAULT) && !p.curTokenIs(lexer.RBRACE) && !p.curTokenIs(lexer.EOF) {
		stmt := p.parseStatement() // parseStatement consumes tokens including optional semicolon
		if stmt != nil {
			if ls, ok := stmt.(*LetStatement); ok && (ls.IsUsing || ls.IsAwaitUsing) {
				// A case clause's StatementList may not directly contain a
				// using declaration: it has no scope boundary of its own.
				switch {
				case p.tscDiagnostics && ls.IsAwaitUsing:
					p.addErrorWithCode(ls.Token, "TS1548", "'await using' declarations are not allowed in 'case' or 'default' clauses unless contained within a block.")
				case p.tscDiagnostics:
					p.addErrorWithCode(ls.Token, "TS1547", "'using' declarations are not allowed in 'case' or 'default' clauses unless contained within a block.")
				default:
					p.addError(ls.Token, "'using' declarations are not allowed directly in a case or default clause")
				}
			}
			caseClause.Body.Statements = appendFlatteningGroups(caseClause.Body.Statements, stmt)

			// --- Hoisting Check (same as parseBlockStatement) ---
			// Check if the statement IS an ExpressionStatement containing a FunctionLiteral
			if exprStmt, isExprStmt := stmt.(*ExpressionStatement); isExprStmt && exprStmt.Expression != nil {
				if funcLit, isFuncLit := exprStmt.Expression.(*FunctionLiteral); isFuncLit && funcLit.Name != nil && !funcLit.Parenthesized {
					if _, exists := caseClause.Body.HoistedDeclarations[funcLit.Name.Value]; exists {
						// Function with this name already hoisted in this block
						p.addError(funcLit.Name.Token, fmt.Sprintf("duplicate hoisted function declaration in switch case: %s", funcLit.Name.Value))
					} else {
						caseClause.Body.HoistedDeclarations[funcLit.Name.Value] = funcLit
					}
				}
			}
			// --- End Hoisting Check ---
		} else {
			// If parseStatement returns nil due to an error, break the inner loop
			// to avoid infinite loops and let the outer switch parser handle recovery.
			// An error message should have already been added by parseStatement or its children.
			break
		}

		// Advance AFTER parsing the statement, similar to parseBlockStatement
		// IMPORTANT: Call nextToken BEFORE checking for termination, because after parsing
		// a statement with a block body (like if/while/for), curToken will be '}' from that
		// inner block, not from the switch. We need to advance past it first.
		p.nextToken()
	}

	// The token that terminated the loop (CASE, DEFAULT, RBRACE, or EOF) is the current token.
	// We leave it for the outer loop (parseSwitchStatement) to handle.
	return caseClause
}

// typeKeywords are the types TypeScript spells with a keyword, of those lexed
// as identifiers.
var typeKeywords = map[string]bool{
	"any": true, "bigint": true, "boolean": true, "never": true, "number": true,
	"object": true, "string": true, "symbol": true, "unknown": true,
}

// --- NEW: parseTypeIdentifier used for simple type names ---
// This function ONLY parses an identifier and returns it. It does not check for '=>'.
func (p *Parser) parseTypeIdentifier() Expression {
	debugPrint("parseTypeIdentifier: cur='%s'", p.curToken.Literal)
	if !p.curTokenIs(lexer.IDENT) {
		// Should not happen if registered correctly
		msg := fmt.Sprintf("internal error: parseTypeIdentifier called on non-IDENT token %s", p.curToken.Type)
		p.addError(p.curToken, msg)
		return nil
	}

	// Assertion signature: `asserts x is T` or `asserts x`. The checker models it
	// as a type predicate (a bare `asserts x` asserts truthiness: `unknown`).
	if p.curToken.Literal == "asserts" && p.peekToken.Line == p.curToken.Line &&
		(p.peekTokenIs(lexer.IDENT) || p.peekTokenIs(lexer.THIS)) {
		assertsTok := p.curToken
		p.nextToken() // the asserted parameter (or `this`)
		param := &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		pred := &TypePredicateExpression{Token: assertsTok, Parameter: param, Asserts: true}
		if p.peekTokenIs(lexer.IS) && p.peekToken.Line == p.curToken.Line {
			p.nextToken() // 'is'
			p.nextToken() // first token of the type
			pred.Type = p.parseTypeExpression()
			if pred.Type == nil {
				return nil
			}
		} else {
			pred.Type = &Identifier{Token: p.curToken, Value: "unknown"}
		}
		return pred
	}

	// `unique symbol`: a type operator in tsc. Uniqueness is not modelled; it is
	// approximated by plain `symbol`.
	if p.curToken.Literal == "unique" && p.peekTokenIs(lexer.IDENT) && p.peekToken.Literal == "symbol" && p.peekToken.Line == p.curToken.Line {
		p.nextToken()
	}

	// Save the identifier
	ident := &Identifier{Token: p.curToken, Value: p.curToken.Literal}

	// A keyword takes no type arguments: `x as number < 2` compares.
	if typeKeywords[ident.Value] && !p.peekTokenIs(lexer.DOT) {
		return ident
	}

	// Check if this could be a generic type reference.
	// Per TypeScript ASI: '<' must be on the same line as the identifier.
	// 'B\n<T>' is two separate items; 'B<T>' is a generic type.
	p.splitPeekLess()
	if p.peekTokenIs(lexer.LT) && p.peekToken.Line == p.curToken.Line {
		return p.tryParseGenericTypeRef(ident)
	}

	return ident
}

// parseKeywordTypeIdentifier parses a contextual keyword used as a type
// name in a type, as parseTypeIdentifier does an identifier.
func (p *Parser) parseKeywordTypeIdentifier() Expression {
	ident := &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	p.splitPeekLess()
	if p.peekTokenIs(lexer.LT) && p.peekToken.Line == p.curToken.Line {
		return p.tryParseGenericTypeRef(ident)
	}
	return ident
}

// tryParseGenericTypeRef attempts to parse Array<T> syntax
// If it fails, it returns the original identifier
func (p *Parser) tryParseGenericTypeRef(name *Identifier) Expression {
	// For now, we'll use a simpler approach without full backtracking
	// This is safe because we're only in type context

	// Consume the '<'
	p.nextToken()
	if !p.curTokenIs(lexer.LT) {
		// This shouldn't happen since we checked peek
		return name
	}

	// Try to parse type arguments
	var typeArgs []Expression

	// Parse first type argument
	p.nextToken()
	if p.curTokenIs(lexer.GT) {
		// Empty type arguments not allowed
		p.addError(p.curToken, "Expected type argument after '<'")
		return name
	}

	firstArg := p.parseTypeExpression()
	if firstArg == nil {
		// Error already added by parseTypeExpression
		return name
	}
	typeArgs = append(typeArgs, firstArg)

	// Parse remaining type arguments
	for p.peekTokenIs(lexer.COMMA) {
		p.nextToken() // consume comma
		p.nextToken() // move to next type

		arg := p.parseTypeExpression()
		if arg == nil {
			// Error already added by parseTypeExpression
			return name
		}
		typeArgs = append(typeArgs, arg)
	}

	// Expect closing '>' - handle >> and >>> splitting
	if !p.expectPeekGT() {
		return name
	}

	// Success! Create generic type ref
	return &GenericTypeRef{
		BaseExpression: BaseExpression{},
		Token:          name.Token, // Use the identifier token
		Name:           name,
		TypeArguments:  typeArgs,
	}
}
func (p *Parser) parseObjectLiteral() Expression {
	defer p.withIn()()
	objLit := p.arena.NewObjectLiteral()
	objLit.Token = p.curToken // The '{' token
	objLit.Properties = []*ObjectProperty{}
	// In a JS file a member's JSDoc types the function it holds; flushed
	// once the member is parsed (the loop body has many exits).
	docMember, docCount := -1, 0
	flushDoc := func() {
		if docMember >= 0 && len(objLit.Properties) > docCount {
			p.applyJSDocToObjectMember(docMember, objLit.Properties[docCount])
		}
		docMember = -1
	}
	defer flushDoc()
	for !p.peekTokenIs(lexer.RBRACE) && !p.peekTokenIs(lexer.EOF) {
		flushDoc()
		if p.jsFile {
			docMember, docCount = p.peekToken.StartPos, len(objLit.Properties)
		}
		if p.tscDiagnostics && p.canRecover() && !startsObjectLiteralMember(p.peekToken) {
			// abortParsingListOrMoveToNextToken: TS1136, then the list ends
			// at a token an enclosing construct can use, else it is skipped.
			p.addErrorWithCode(p.peekToken, "TS1136", "Property assignment expected.")
			if listAbortsAt(p.peekToken) {
				break
			}
			p.nextToken()
			continue
		}
		p.nextToken() // Consume '{' or ',' to get to the key
		if p.tscDiagnostics {
			p.skipObjectLiteralModifiers()
		}
		if p.tscDiagnostics && p.curTokenIs(lexer.PRIVATE_IDENT) {
			// checkGrammarObjectLiteralExpression
			p.addGrammarErrorWithCode(p.curToken, "TS18016", "Private identifiers are not allowed outside class bodies.")
		}

		// --- NEW: Check for spread syntax (...expression) ---
		if p.curTokenIs(lexer.SPREAD) {
			// Parse spread element: ...expression
			spreadToken := p.curToken
			debugPrint("Object spread: starting at token %s, peek is %s", p.curToken.Type, p.peekToken.Type)
			p.nextToken() // Consume '...' to get to the expression
			debugPrint("Object spread: after consuming '...', cur=%s(%s), peek=%s(%s)",
				p.curToken.Type, p.curToken.Literal, p.peekToken.Type, p.peekToken.Literal)

			// Parse the expression being spread
			// Use ASSIGNMENT precedence to stop before commas (don't consume comma operator)
			spreadExpr := p.parseExpression(ASSIGNMENT)
			debugPrint("Object spread: after parseExpression(COMMA), cur=%s(%s), peek=%s(%s)",
				p.curToken.Type, p.curToken.Literal, p.peekToken.Type, p.peekToken.Literal)
			if spreadExpr == nil {
				p.addError(p.curToken, "expected expression after '...' in object literal")
				return nil
			}

			// Create a SpreadElement
			spreadElement := &SpreadElement{
				Token:    spreadToken,
				Argument: spreadExpr,
			}

			// Add as a special property where Key is SpreadElement and Value is nil
			objLit.Properties = append(objLit.Properties, &ObjectProperty{
				Key:   spreadElement,
				Value: nil, // No separate value for spread elements
			})

			// Check for comma or closing brace
			debugPrint("Object spread: checking next token - peek=%s(%s)", p.peekToken.Type, p.peekToken.Literal)
			if p.peekTokenIs(lexer.COMMA) {
				debugPrint("Object spread: found comma, consuming it")
				p.nextToken() // Consume comma
				continue
			} else if p.peekTokenIs(lexer.RBRACE) {
				debugPrint("Object spread: found rbrace, breaking")
				break // End of object
			} else {
				debugPrint("Object spread: ERROR - expected comma or rbrace but got %s(%s)", p.peekToken.Type, p.peekToken.Literal)
				p.addError(p.curToken, "expected ',' or '}' after spread element")
				return nil
			}
		}

		// --- NEW: Check for getters and setters (including computed ones) ---
		if p.curTokenIs(lexer.GET) && p.isGetterMethod() {
			// Parse getter inline: get propertyName() { ... } or get [computed]() { ... }
			getToken := p.curToken // 'get' token
			p.nextToken()          // Move to property name

			var key Expression
			if p.curTokenIs(lexer.LBRACKET) {
				// Computed getter: get [expr]() { ... }
				p.nextToken() // Consume '['
				keyExpr := p.parseExpression(COMMA)
				if keyExpr == nil {
					return nil
				}
				if !p.expectPeek(lexer.RBRACKET) {
					return nil
				}
				key = &ComputedPropertyName{Expr: keyExpr}
			} else if p.curTokenIs(lexer.STRING) {
				key = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
			} else if p.curTokenIs(lexer.NUMBER) {
				key = p.parseNumberLiteral()
			} else if p.curTokenIs(lexer.BIGINT) {
				key = p.parseBigIntLiteral()
			} else {
				// Try to parse as property name (handles IDENT and all
				// keywords). Check the concrete *Identifier for nil BEFORE
				// assigning into the Expression interface variable `key` -
				// parsePropertyName's declared return type is *Identifier,
				// not Expression, so assigning a nil *Identifier directly
				// into `key` produces a non-nil Expression interface
				// wrapping a nil pointer (Go's classic typed-nil-in-
				// interface trap - see paserati#426, which hit the
				// identical pattern in parseEnumDeclarationStatement). The
				// `key == nil` check below would then never be true.
				ident := p.parsePropertyName()
				if ident != nil && p.tscDiagnostics && p.curTokenIs(lexer.PRIVATE_IDENT) {
					p.addGrammarErrorWithCode(p.curToken, "TS18016", "Private identifiers are not allowed outside class bodies.")
					if p.target != 0 && p.target < 2015 {
						// checkGrammarAccessor
						p.addGrammarErrorWithCode(p.curToken, "TS18028", "Private identifiers are only available when targeting ECMAScript 2015 and higher.")
					}
				}
				if ident == nil {
					p.addError(p.curToken, "expected identifier, string literal, number, computed property, or keyword after 'get'")
					return nil
				}
				key = ident
			}

			// Expect '(' for getter function
			if !p.expectPeekParenRecover() {
				return nil
			}

			// Parse getter function (should have no parameters)
			funcLit := &FunctionLiteral{Token: getToken}
			funcLit.Parameters, funcLit.RestParameter, _ = p.parseMethodParameters()
			if funcLit.Parameters == nil && funcLit.RestParameter == nil {
				return nil
			}

			// Validate that getters have no parameters (tsc's checker reports TS1054;
			// a `this` parameter does not count)
			if nonThisParamCount(funcLit.Parameters) > 0 || funcLit.RestParameter != nil {
				if !p.canRecover() {
					p.addError(p.curToken, "getters cannot have parameters")
					return nil
				}
				p.addErrorWithCode(getToken, "TS1054", "A 'get' accessor cannot have parameters.")
			}

			// Optional return type annotation
			if p.peekTokenIs(lexer.COLON) {
				p.nextToken()
				p.nextToken()
				funcLit.ReturnTypeAnnotation = p.parseTypeExpression()
				if funcLit.ReturnTypeAnnotation == nil {
					return nil
				}
			}

			// Expect '{' for body
			if !p.expectPeekBraceRecover() {
				return nil
			}

			// Parse function body
			funcLit.Body = p.parseFunctionBody(funcLit.Parameters, funcLit.RestParameter, bodyMethod)
			if funcLit.Body == nil {
				return nil
			}

			// Transform function if it has destructuring parameters
			funcLit = p.transformFunctionWithDestructuring(funcLit)

			// Create MethodDefinition for getter
			getter := &MethodDefinition{
				Token:       getToken,
				Key:         key,
				Value:       funcLit,
				Kind:        "getter",
				IsStatic:    false,
				IsPublic:    false,
				IsPrivate:   false,
				IsProtected: false,
				IsOverride:  false,
			}

			// Add getter as ObjectProperty with MethodDefinition as value
			objLit.Properties = append(objLit.Properties, &ObjectProperty{
				Key:   key,
				Value: getter,
			})

		} else if p.curTokenIs(lexer.SET) && p.isSetterMethod() {
			// Parse setter inline: set propertyName(param) { ... } or set [computed](param) { ... }
			setToken := p.curToken // 'set' token
			p.nextToken()          // Move to property name

			var key Expression
			if p.curTokenIs(lexer.LBRACKET) {
				// Computed setter: set [expr](param) { ... }
				p.nextToken() // Consume '['
				keyExpr := p.parseExpression(COMMA)
				if keyExpr == nil {
					return nil
				}
				if !p.expectPeek(lexer.RBRACKET) {
					return nil
				}
				key = &ComputedPropertyName{Expr: keyExpr}
			} else if p.curTokenIs(lexer.STRING) {
				key = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
			} else if p.curTokenIs(lexer.NUMBER) {
				key = p.parseNumberLiteral()
			} else if p.curTokenIs(lexer.BIGINT) {
				key = p.parseBigIntLiteral()
			} else {
				// Try to parse as property name (handles IDENT and all
				// keywords). See the identical comment in the getter branch
				// above for why this must check the concrete *Identifier
				// before assigning into the Expression interface variable.
				ident := p.parsePropertyName()
				if ident != nil && p.tscDiagnostics && p.curTokenIs(lexer.PRIVATE_IDENT) {
					p.addGrammarErrorWithCode(p.curToken, "TS18016", "Private identifiers are not allowed outside class bodies.")
					if p.target != 0 && p.target < 2015 {
						// checkGrammarAccessor
						p.addGrammarErrorWithCode(p.curToken, "TS18028", "Private identifiers are only available when targeting ECMAScript 2015 and higher.")
					}
				}
				if ident == nil {
					p.addError(p.curToken, "expected identifier, string literal, number, computed property, or keyword after 'set'")
					return nil
				}
				key = ident
			}

			// Expect '(' for setter function
			if !p.expectPeekParenRecover() {
				return nil
			}

			// Parse setter function (should have exactly one parameter)
			funcLit := &FunctionLiteral{Token: setToken}
			funcLit.Parameters, funcLit.RestParameter, _ = p.parseMethodParameters()
			if funcLit.Parameters == nil && funcLit.RestParameter == nil {
				return nil
			}

			// Validate that setters have exactly one parameter (tsc's checker
			// reports TS1049; a `this` parameter does not count)
			if nonThisParamCount(funcLit.Parameters) != 1 || funcLit.RestParameter != nil {
				if !p.canRecover() {
					p.addError(p.curToken, "setters must have exactly one parameter")
					return nil
				}
				p.addErrorWithCode(setToken, "TS1049", "A 'set' accessor must have exactly one parameter.")
			}

			// Optional return type annotation
			if p.peekTokenIs(lexer.COLON) {
				p.nextToken()
				p.nextToken()
				funcLit.ReturnTypeAnnotation = p.parseTypeExpression()
				if funcLit.ReturnTypeAnnotation == nil {
					return nil
				}
			}

			// Expect '{' for body
			if !p.expectPeekBraceRecover() {
				return nil
			}

			// Parse function body
			funcLit.Body = p.parseFunctionBody(funcLit.Parameters, funcLit.RestParameter, bodyMethod)
			if funcLit.Body == nil {
				return nil
			}

			// Transform function if it has destructuring parameters
			funcLit = p.transformFunctionWithDestructuring(funcLit)

			// Create MethodDefinition for setter
			setter := &MethodDefinition{
				Token:       setToken,
				Key:         key,
				Value:       funcLit,
				Kind:        "setter",
				IsStatic:    false,
				IsPublic:    false,
				IsPrivate:   false,
				IsProtected: false,
				IsOverride:  false,
			}

			// Add setter as ObjectProperty with MethodDefinition as value
			objLit.Properties = append(objLit.Properties, &ObjectProperty{
				Key:   key,
				Value: setter,
			})

		} else if p.curTokenIs(lexer.LBRACKET) {
			// Computed property: [expression]: value
			lbracketStart := p.curToken.StartPos // a computed method's source text starts at '['
			p.nextToken()                        // Consume '['
			key := p.parseExpression(COMMA)
			if key == nil {
				return nil // Error parsing expression inside []
			}
			if !p.expectPeek(lexer.RBRACKET) {
				return nil // Missing closing ']'
			}

			// Wrap in ComputedPropertyName node
			computedKey := &ComputedPropertyName{
				Expr: key,
			}

			// Check if this is a computed method: [expr]() { ... }
			if p.peekTokenIs(lexer.LPAREN) {
				// Parse as computed method - create a function literal
				funcLit := &FunctionLiteral{
					Token:       p.curToken, // Current token (should be after ']')
					SourceStart: lbracketStart + 1,
				}

				// Expect '(' for parameters
				if !p.expectPeekParenRecover() {
					return nil
				}

				// Parse parameters (in the generator's [Yield] context)
				if funcLit.IsGenerator {
					p.inGenerator++
				}
				funcLit.Parameters, funcLit.RestParameter, _ = p.parseMethodParameters()
				if funcLit.IsGenerator {
					p.inGenerator--
				}
				if funcLit.Parameters == nil && funcLit.RestParameter == nil {
					return nil // Error parsing parameters
				}

				// Check for optional return type annotation
				if p.peekTokenIs(lexer.COLON) {
					p.nextToken() // Consume ')'
					p.nextToken() // Consume ':'
					funcLit.ReturnTypeAnnotation = p.parseTypeExpression()
					if funcLit.ReturnTypeAnnotation == nil {
						return nil // Error parsing return type
					}
				}

				// Expect '{' for body
				if !p.expectPeekBraceRecover() {
					return nil
				}

				// Parse function body
				funcLit.Body = p.parseFunctionBody(funcLit.Parameters, funcLit.RestParameter, bodyMethod)
				if funcLit.Body == nil {
					return nil
				}

				// Transform function if it has destructuring parameters
				funcLit = p.transformFunctionWithDestructuring(funcLit)

				// Add the computed method
				objLit.Properties = append(objLit.Properties, &ObjectProperty{
					Key:   computedKey,
					Value: funcLit,
				})
			} else {
				// Regular computed property: [expr]: value
				// Expect colon
				if p.tscDiagnostics && !p.peekTokenIs(lexer.COLON) {
					if !p.expectPeekRecover(lexer.COLON) {
						return nil
					}
				} else if !p.expectPeek(lexer.COLON) {
					return nil
				}

				// Parse the value
				p.nextToken()
				value := p.parseExpression(COMMA)
				if value == nil {
					return nil
				}

				// Add the computed property
				objLit.Properties = append(objLit.Properties, &ObjectProperty{
					Key:   computedKey,
					Value: value,
				})
			}
		} else {
			// --- NEW: Check for async methods/generators (async foo() or async *foo()) ---
			// But first check if 'async' is just a property name (async: value, { async },
			// { async, other }, or a plain shorthand method literally named 'async' -
			// { async(...) {} } - #229). Per the grammar, AsyncMethod requires a
			// PropertyName between 'async' and '(', so 'async' immediately followed by
			// '(' can't be the async-modifier form at all.
			if p.curTokenIs(lexer.ASYNC) && !p.peekTokenIs(lexer.COLON) && !p.peekTokenIs(lexer.COMMA) && !p.peekTokenIs(lexer.RBRACE) && !p.peekTokenIs(lexer.LPAREN) {
				asyncToken := p.curToken
				p.nextToken() // Consume 'async' to see what's next
				// AsyncMethod: async [no LineTerminator here] ClassElementName
				if p.curToken.Line > asyncToken.Line {
					p.addError(p.curToken, "Line terminator not permitted after 'async' in a method definition")
				}

				// Check if this is an async generator (async *foo())
				isAsyncGenerator := p.curTokenIs(lexer.ASTERISK)
				if isAsyncGenerator {
					p.nextToken() // Consume '*' to get to the name
				}

				var key Expression
				var funcLit *FunctionLiteral

				// Handle different name types. A method's PropertyName is an
				// IdentifierName, which includes every reserved word (#203) -
				// not just the handful this branch used to hand-maintain.
				if p.isIdentifierNameToken(p.curToken) {
					key = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
					funcLit = &FunctionLiteral{
						Token:       asyncToken,
						IsAsync:     true,
						IsGenerator: isAsyncGenerator,
					}
				} else if p.curTokenIs(lexer.STRING) {
					key = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
					funcLit = &FunctionLiteral{
						Token:       asyncToken,
						IsAsync:     true,
						IsGenerator: isAsyncGenerator,
					}
				} else if p.curTokenIs(lexer.LBRACKET) {
					// async [Symbol.asyncIterator]() { ... }
					p.nextToken() // Consume '['
					keyExpr := p.parseExpression(COMMA)
					if keyExpr == nil {
						return nil
					}
					if !p.expectPeek(lexer.RBRACKET) {
						return nil
					}
					key = &ComputedPropertyName{Expr: keyExpr}
					funcLit = &FunctionLiteral{
						Token:       asyncToken,
						IsAsync:     true,
						IsGenerator: isAsyncGenerator,
					}
				} else {
					p.addError(p.curToken, "expected identifier, string literal, or computed property name after 'async' in async method")
					return nil
				}

				// Expect '(' for parameters
				if !p.expectPeekParenRecover() {
					return nil
				}

				// Parse parameters (in the generator's [Yield] context)
				if funcLit.IsGenerator {
					p.inGenerator++
				}
				funcLit.Parameters, funcLit.RestParameter, _ = p.parseMethodParameters()
				if funcLit.IsGenerator {
					p.inGenerator--
				}
				if funcLit.Parameters == nil && funcLit.RestParameter == nil {
					return nil
				}

				// Check for optional return type annotation
				if p.peekTokenIs(lexer.COLON) {
					p.nextToken() // Consume ')'
					p.nextToken() // Consume ':'
					funcLit.ReturnTypeAnnotation = p.parseTypeExpression()
					if funcLit.ReturnTypeAnnotation == nil {
						return nil
					}
				}

				// Expect '{' for method body
				if !p.expectPeekBraceRecover() {
					return nil
				}

				// Save and manage generator context for async generators
				savedGeneratorContext := p.inGenerator
				if funcLit.IsGenerator {
					p.inGenerator++
					if debugParser {
						fmt.Printf("[PARSER] Entering generator context (async generator method), inGenerator=%d\n", p.inGenerator)
					}
				}

				// Save and manage async function context when parsing body, same as
				// parseFunctionLiteral and parseArrowFunctionBodyAndFinish (#129):
				// without this, 'await' inside this method's body is resolved against
				// whatever async/non-async depth the *enclosing* function left behind,
				// so an async shorthand method nested inside a non-async function
				// mis-parses its own 'await' as a plain identifier instead of an
				// await-expression.
				savedAsyncContext := p.inAsyncFunction
				p.inAsyncFunction++

				// Parse method body
				funcLit.Body = p.parseFunctionBody(funcLit.Parameters, funcLit.RestParameter, bodyMethod)

				// Restore async function context. Do this before checking the parsed
				// body for nil so a malformed body doesn't leak the incremented depth
				// into whatever the parser recovers into next.
				p.inAsyncFunction = savedAsyncContext

				// Restore generator context (same ordering, same reason).
				if funcLit.IsGenerator {
					p.inGenerator = savedGeneratorContext
					if debugParser {
						fmt.Printf("[PARSER] Restored generator context to %d (async generator method)\n", p.inGenerator)
					}
				}

				if funcLit.Body == nil {
					return nil
				}

				// Transform function if it has destructuring parameters
				funcLit = p.transformFunctionWithDestructuring(funcLit)

				// Create MethodDefinition for async method
				// This ensures [[HomeObject]] is set for super property access
				asyncMethod := &MethodDefinition{
					Token:       asyncToken,
					Key:         key,
					Value:       funcLit,
					Kind:        "method",
					IsStatic:    false,
					IsPublic:    false,
					IsPrivate:   false,
					IsProtected: false,
					IsOverride:  false,
				}

				// Add the async method
				objLit.Properties = append(objLit.Properties, &ObjectProperty{
					Key:   key,
					Value: asyncMethod,
				})
			} else if p.curTokenIs(lexer.ASTERISK) {
				// --- NEW: Check for generator methods (*foo() or *"foo"() or *[expr]()) ---
				// This is a generator method
				asteriskToken := p.curToken
				p.nextToken() // Consume '*' to get to the name

				var key Expression
				var funcLit *FunctionLiteral

				// Handle different name types for generator methods. A method's
				// PropertyName is an IdentifierName, which includes every
				// reserved word (#203) - not just the handful this branch used
				// to hand-maintain.
				if p.isIdentifierNameToken(p.curToken) {
					// *foo() or *class() or other IdentifierName
					key = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
					funcLit = &FunctionLiteral{
						Token:       asteriskToken,
						IsGenerator: true,
					}
				} else if p.curTokenIs(lexer.STRING) {
					// *"foo"() { ... }
					key = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
					funcLit = &FunctionLiteral{
						Token:       asteriskToken,
						IsGenerator: true,
					}
				} else if p.curTokenIs(lexer.LBRACKET) {
					// *[Symbol.iterator]() { ... }
					p.nextToken() // Consume '['
					keyExpr := p.parseExpression(COMMA)
					if keyExpr == nil {
						return nil // Error parsing expression inside []
					}
					if !p.expectPeek(lexer.RBRACKET) {
						return nil // Missing closing ']'
					}

					// Wrap in ComputedPropertyName node
					key = &ComputedPropertyName{
						Expr: keyExpr,
					}
					funcLit = &FunctionLiteral{
						Token:       asteriskToken,
						IsGenerator: true,
					}
				} else if p.canRecover() {
					// tsc's parsePropertyName: a missing identifier name.
					p.addErrorWithCode(p.curToken, errors.TS1003, "Identifier expected.")
					if !p.stepBackForMissing() {
						return nil
					}
					key = p.missingExpression()
					funcLit = &FunctionLiteral{
						Token:       asteriskToken,
						IsGenerator: true,
					}
				} else {
					p.addError(p.curToken, "expected identifier, string literal, or computed property name after '*' in generator method")
					return nil
				}

				// Expect '(' for parameters
				if !p.expectPeekParenRecover() {
					return nil
				}

				// Parse parameters (in the generator's [Yield] context)
				if funcLit.IsGenerator {
					p.inGenerator++
				}
				funcLit.Parameters, funcLit.RestParameter, _ = p.parseMethodParameters()
				if funcLit.IsGenerator {
					p.inGenerator--
				}
				if funcLit.Parameters == nil && funcLit.RestParameter == nil {
					return nil // Error parsing parameters
				}

				// Check for optional return type annotation
				if p.peekTokenIs(lexer.COLON) {
					p.nextToken() // Consume ')'
					p.nextToken() // Consume ':'
					funcLit.ReturnTypeAnnotation = p.parseTypeExpression()
					if funcLit.ReturnTypeAnnotation == nil {
						return nil // Error parsing return type
					}
				}

				// Expect '{' for method body
				if !p.expectPeekBraceRecover() {
					return nil
				}

				// Save and manage generator context (same as parseFunctionLiteral)
				savedGeneratorContext := p.inGenerator
				if funcLit.IsGenerator {
					p.inGenerator++
					if debugParser {
						fmt.Printf("[PARSER] Entering generator context (object method), inGenerator=%d\n", p.inGenerator)
					}
				} else {
					// Non-generator method resets generator context
					p.inGenerator = 0
					if debugParser && savedGeneratorContext > 0 {
						fmt.Printf("[PARSER] Resetting generator context for non-generator method (was %d)\n", savedGeneratorContext)
					}
				}

				// Parse method body
				funcLit.Body = p.parseFunctionBody(funcLit.Parameters, funcLit.RestParameter, bodyMethod)
				if funcLit.Body == nil {
					return nil // Error parsing method body
				}

				// Restore the saved generator context
				p.inGenerator = savedGeneratorContext
				if debugParser {
					fmt.Printf("[PARSER] Restored generator context to %d (object method)\n", p.inGenerator)
				}

				// Transform function if it has destructuring parameters
				funcLit = p.transformFunctionWithDestructuring(funcLit)

				// Create MethodDefinition for generator method
				// This ensures [[HomeObject]] is set for super property access
				generatorMethod := &MethodDefinition{
					Token:       asteriskToken,
					Key:         key,
					Value:       funcLit,
					Kind:        "method", // Generator methods have kind "method", not "generator"
					IsStatic:    false,
					IsPublic:    false,
					IsPrivate:   false,
					IsProtected: false,
					IsOverride:  false,
				}

				// Add the generator method
				objLit.Properties = append(objLit.Properties, &ObjectProperty{
					Key:   key,
					Value: generatorMethod,
				})
			} else if p.curTokenIs(lexer.STRING) && p.peekTokenIs(lexer.LPAREN) {
				// This is a string literal shorthand method like "methodName"() { ... }
				stringKey := &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}

				// Create a function literal for the method implementation
				funcLit := &FunctionLiteral{
					Token: p.curToken, // The string literal token
				}

				// Expect '(' for parameters
				if !p.expectPeekParenRecover() {
					return nil
				}

				// Parse parameters (in the generator's [Yield] context)
				if funcLit.IsGenerator {
					p.inGenerator++
				}
				funcLit.Parameters, funcLit.RestParameter, _ = p.parseMethodParameters()
				if funcLit.IsGenerator {
					p.inGenerator--
				}
				if funcLit.Parameters == nil && funcLit.RestParameter == nil {
					return nil // Error parsing parameters
				}

				// Check for optional return type annotation
				if p.peekTokenIs(lexer.COLON) {
					p.nextToken() // Consume ')'
					p.nextToken() // Consume ':'
					funcLit.ReturnTypeAnnotation = p.parseTypeExpression()
					if funcLit.ReturnTypeAnnotation == nil {
						return nil // Error parsing return type
					}
				}

				// Expect '{' for method body
				if !p.expectPeekBraceRecover() {
					return nil
				}

				// Parse method body
				funcLit.Body = p.parseFunctionBody(funcLit.Parameters, funcLit.RestParameter, bodyMethod)
				if funcLit.Body == nil {
					return nil // Error parsing method body
				}

				// Transform function if it has destructuring parameters
				funcLit = p.transformFunctionWithDestructuring(funcLit)

				// Create an ObjectProperty with the string literal as key and the function literal as value
				objLit.Properties = append(objLit.Properties, &ObjectProperty{Key: stringKey, Value: funcLit})
			} else if p.curTokenIs(lexer.NUMBER) && (p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT)) {
				// This is a number literal shorthand method like 1() { ... } or 1<T>() { ... }
				numberKey := p.parseNumberLiteral()

				// Create a function literal for the method implementation
				funcLit := &FunctionLiteral{
					Token: p.curToken, // The number literal token
				}

				// Parse optional type parameters <T, U, ...>
				if p.peekTokenIs(lexer.LT) {
					funcLit.TypeParameters = p.tryParseTypeParameters()
				}

				// Expect '(' for parameters
				if !p.expectPeekParenRecover() {
					return nil
				}

				// Parse parameters (in the generator's [Yield] context)
				if funcLit.IsGenerator {
					p.inGenerator++
				}
				funcLit.Parameters, funcLit.RestParameter, _ = p.parseMethodParameters()
				if funcLit.IsGenerator {
					p.inGenerator--
				}
				if funcLit.Parameters == nil && funcLit.RestParameter == nil {
					return nil // Error parsing parameters
				}

				// Check for optional return type annotation
				if p.peekTokenIs(lexer.COLON) {
					p.nextToken() // Consume ')'
					p.nextToken() // Consume ':'
					funcLit.ReturnTypeAnnotation = p.parseTypeExpression()
					if funcLit.ReturnTypeAnnotation == nil {
						return nil // Error parsing return type
					}
				}

				// Expect '{' for method body
				if !p.expectPeekBraceRecover() {
					return nil
				}

				// Parse method body
				funcLit.Body = p.parseFunctionBody(funcLit.Parameters, funcLit.RestParameter, bodyMethod)
				if funcLit.Body == nil {
					return nil // Error parsing method body
				}

				// Transform function if it has destructuring parameters
				funcLit = p.transformFunctionWithDestructuring(funcLit)

				// Create an ObjectProperty with the number literal as key and the function literal as value
				objLit.Properties = append(objLit.Properties, &ObjectProperty{Key: numberKey, Value: funcLit})
			} else if p.curTokenIs(lexer.BIGINT) && p.peekTokenIs(lexer.LPAREN) {
				// This is a bigint literal shorthand method like 1n() { ... }
				bigintKey := p.parseBigIntLiteral()

				// Create a function literal for the method implementation
				funcLit := &FunctionLiteral{
					Token: p.curToken, // The bigint literal token
				}

				// Expect '(' for parameters
				if !p.expectPeekParenRecover() {
					return nil
				}

				// Parse parameters (in the generator's [Yield] context)
				if funcLit.IsGenerator {
					p.inGenerator++
				}
				funcLit.Parameters, funcLit.RestParameter, _ = p.parseMethodParameters()
				if funcLit.IsGenerator {
					p.inGenerator--
				}
				if funcLit.Parameters == nil && funcLit.RestParameter == nil {
					return nil // Error parsing parameters
				}

				// Check for optional return type annotation
				if p.peekTokenIs(lexer.COLON) {
					p.nextToken() // Consume ')'
					p.nextToken() // Consume ':'
					funcLit.ReturnTypeAnnotation = p.parseTypeExpression()
					if funcLit.ReturnTypeAnnotation == nil {
						return nil // Error parsing return type
					}
				}

				// Expect '{' for method body
				if !p.expectPeekBraceRecover() {
					return nil
				}

				// Parse method body
				funcLit.Body = p.parseFunctionBody(funcLit.Parameters, funcLit.RestParameter, bodyMethod)
				if funcLit.Body == nil {
					return nil // Error parsing method body
				}

				// Transform function if it has destructuring parameters
				funcLit = p.transformFunctionWithDestructuring(funcLit)

				// Create an ObjectProperty with the bigint literal as key and the function literal as value
				objLit.Properties = append(objLit.Properties, &ObjectProperty{Key: bigintKey, Value: funcLit})
			} else {
				// --- NEW: Check for shorthand method syntax (identifier/keyword followed by '(' or '<') ---
				propName := p.parsePropertyName()
				if propName != nil {
					p.skipObjectMemberMarker()
				}
				if propName != nil && (p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT)) {
					// This is a shorthand method like methodName() { ... } or methodName<T>() { ... }
					methodDef := p.parseShorthandMethod()
					if methodDef == nil {
						return nil // Error parsing shorthand method
					}

					// Create an ObjectProperty with the method name as key and the MethodDefinition as value
					objLit.Properties = append(objLit.Properties, &ObjectProperty{Key: methodDef.Key, Value: methodDef})
				} else if propName != nil && (p.peekTokenIs(lexer.COMMA) || p.peekTokenIs(lexer.RBRACE) || p.peekTokenIs(lexer.ASSIGN)) &&
					// tsc: only an identifier can be a shorthand; `{ class }`
					// is a property missing its ':'.
					!(p.tscDiagnostics && p.canRecover() && p.curToken.Type != lexer.IDENT && tscReservedWords[p.curToken.Literal]) {
					// --- NEW: Check for shorthand property syntax ---
					// This handles:
					// 1. { name, age } - shorthand without default
					// 2. { name = 5, age = 10 } - shorthand with default (for destructuring)
					identName := p.curToken.Literal
					key := propName

					var value Expression
					if p.peekTokenIs(lexer.ASSIGN) {
						// Shorthand with default: { x = 5 }
						// Create an assignment expression: x = 5
						// This will be interpreted as default value in destructuring context
						identToken := p.curToken // Save the identifier token before advancing
						p.nextToken()            // Consume '='
						assignToken := p.curToken
						p.nextToken() // Move to default value expression

						defaultValue := p.parseExpression(COMMA)
						if defaultValue == nil {
							return nil
						}

						// Create assignment expression for destructuring: x = defaultValue
						value = &AssignmentExpression{
							Token:    assignToken,
							Operator: "=",
							Left:     &Identifier{Token: identToken, Value: identName},
							Value:    defaultValue,
						}
					} else {
						// Shorthand without default: { x }
						value = &Identifier{Token: p.curToken, Value: identName}
					}

					// Append the property
					objLit.Properties = append(objLit.Properties, &ObjectProperty{Key: key, Value: value})
				} else {
					// Regular property parsing
					var key Expression
					// --- MODIFIED: Handle Keys (Identifier/Keywords, String, NUMBER) ---
					if propName != nil {
						key = propName
					} else if p.curTokenIs(lexer.STRING) {
						key = p.parseStringLiteral()
					} else if p.curTokenIs(lexer.NUMBER) {
						key = p.parseNumberLiteral()
					} else if p.curTokenIs(lexer.BIGINT) {
						key = p.parseBigIntLiteral()
					} else {
						msg := fmt.Sprintf("invalid object literal key: expected identifier, string, number, bigint, or '[', got %s", p.curToken.Type)
						p.addError(p.curToken, msg)
						return nil
					}
					// --- END MODIFICATION ---

					if key == nil {
						// Error should have been added by the respective parse function
						return nil
					} // Error parsing key

					// tsc: an identifier key not followed by ':' is a
					// shorthand property (`{ a.b }` is `a` then junk).
					if p.tscDiagnostics && p.canRecover() && !p.peekTokenIs(lexer.COLON) {
						if id, ok := key.(*Identifier); ok && id.Token.Type == lexer.IDENT {
							objLit.Properties = append(objLit.Properties, &ObjectProperty{Key: key, Value: &Identifier{Token: id.Token, Value: id.Value}})
							goto memberDone
						}
					}
					// Check for Colon *after* parsing the key (including potential closing ']')
					if !p.expectPeekRecover(lexer.COLON) {
						return nil // Expected ':'
					}
					// p.curToken is now COLON

					p.nextToken() // Consume ':' to get to the start of the value

					// Use COMMA precedence to allow assignment expressions (for destructuring defaults)
					// while still stopping at commas (for next property)
					value := p.parseExpression(COMMA)
					if value == nil {
						return nil
					} // Error parsing value

					// Append the property
					objLit.Properties = append(objLit.Properties, &ObjectProperty{Key: key, Value: value})
				}
			}
		}

	memberDone:
		// Expect ',' or '}'
		if !p.peekTokenIs(lexer.RBRACE) && !p.peekTokenIs(lexer.COMMA) {
			if p.canRecover() {
				// tsc: report the missing comma, then keep parsing members if the
				// next token can start one, else end the list here.
				p.addErrorWithCode(p.peekToken, errors.TS1005, "',' expected.")
				// tsc parses object literal members with
				// considerSemicolonAsDelimiter: a `;` on the same line is
				// skipped as if it were the missing comma.
				if p.tscDiagnostics && p.peekTokenIs(lexer.SEMICOLON) && p.peekToken.Line == p.curToken.Line {
					p.nextToken()
				}
				// abortParsingListOrMoveToNextToken: a token that starts
				// nothing here or in an enclosing list is skipped.
				for p.tscDiagnostics && !p.startsPropertyName(p.peekToken) && !listAbortsAt(p.peekToken) &&
					!p.peekTokenIs(lexer.COMMA) && !p.peekTokenIs(lexer.ILLEGAL) {
					p.addErrorWithCode(p.peekToken, "TS1136", "Property assignment expected.")
					p.nextToken()
				}
				if p.startsPropertyName(p.peekToken) {
					continue
				}
				if !p.tscDiagnostics || !p.peekTokenIs(lexer.COMMA) {
					break
				}
			}
			msg := fmt.Sprintf("expected ',' or '}' after object property value, got %s", p.peekToken.Type)
			p.addError(p.peekToken, msg)
			return nil
		}

		if p.peekTokenIs(lexer.COMMA) {
			p.nextToken() // Consume ','
			if p.peekTokenIs(lexer.RBRACE) {
				break // Allow trailing comma
			}
			// If not RBRACE after comma, loop will call nextToken again
		}
	}

	if !p.expectPeekRecover(lexer.RBRACE) {
		return nil
	} // Missing '}'

	return objLit
}

// startsObjectLiteralMember is tsc's isListElement for ObjectLiteralMembers
// (a private name is let through to its own grammar error).
func startsObjectLiteralMember(t *lexer.Token) bool {
	switch t.Type {
	case lexer.LBRACKET, lexer.ASTERISK, lexer.SPREAD, lexer.DOT, lexer.PRIVATE_IDENT,
		lexer.STRING, lexer.NUMBER, lexer.BIGINT, lexer.ILLEGAL:
		return true
	}
	return isWordToken(t)
}

// parseShorthandMethod parses a shorthand method like methodName() { ... }
func (p *Parser) parseShorthandMethod() *MethodDefinition {
	methodToken := p.curToken
	methodName := p.parsePropertyName()
	if methodName == nil {
		p.addError(p.curToken, "expected method name (identifier) for shorthand method")
		return nil
	}

	// Create a function literal for the method implementation
	funcLit := &FunctionLiteral{
		Token: methodToken,
	}

	// Optional type parameters for generic object literal methods: method<T>(...)
	if p.peekTokenIs(lexer.LT) {
		p.nextToken() // Move to '<'
		typeParams, err := p.parseTypeParameters()
		if err != nil {
			p.addError(p.curToken, fmt.Sprintf("failed to parse type parameters: %v", err))
			return nil
		}
		funcLit.TypeParameters = typeParams
	}

	// Expect '(' for parameters
	if !p.expectPeekParenRecover() {
		return nil
	}

	// Parse parameters
	funcLit.Parameters, funcLit.RestParameter, _ = p.parseMethodParameters()
	if funcLit.Parameters == nil && funcLit.RestParameter == nil {
		return nil // Error parsing parameters
	}

	// Check for optional return type annotation
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ')'
		p.nextToken() // Consume ':'
		funcLit.ReturnTypeAnnotation = p.parseTypeExpression()
		if funcLit.ReturnTypeAnnotation == nil {
			return nil // Error parsing return type
		}
	}

	// Expect '{' for method body
	if !p.expectPeekBraceRecover() {
		return nil
	}

	// Parse method body
	funcLit.Body = p.parseFunctionBody(funcLit.Parameters, funcLit.RestParameter, bodyMethod)
	if funcLit.Body == nil {
		return nil // Error parsing method body
	}

	// Transform function if it has destructuring parameters
	funcLit = p.transformFunctionWithDestructuring(funcLit)

	// Create MethodDefinition for object literal method
	method := &MethodDefinition{
		Token:       methodToken,
		Key:         methodName,
		Value:       funcLit,
		Kind:        "method",
		IsStatic:    false,
		IsPublic:    false,
		IsPrivate:   false,
		IsProtected: false,
		IsOverride:  false,
	}

	return method
}

// --- NEW: Interface Declaration Parsing ---
func (p *Parser) parseInterfaceDeclaration() *InterfaceDeclaration {
	stmt := &InterfaceDeclaration{Token: p.curToken} // 'interface' token

	if p.tscDiagnostics && (p.peekTokenIs(lexer.AWAIT) || p.peekTokenIs(lexer.YIELD)) {
		// Outside an async function or generator these are identifiers.
		tok := *p.peekToken
		tok.Type = lexer.IDENT
		p.peekToken = &tok
	}
	if isContextualKeywordType(p.peekToken.Type) {
		p.nextToken() // `interface type {}`
	} else if !p.expectPeek(lexer.IDENT) {
		return nil // Expected identifier after 'interface'
	}

	stmt.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}

	// Check for type parameters (same pattern as functions)
	stmt.TypeParameters = p.tryParseTypeParameters()

	if p.tscDiagnostics {
		p.parseInterfaceHeritageTsc(stmt)
	}

	// Check for extends clause
	if p.peekTokenIs(lexer.EXTENDS) {
		p.nextToken() // Consume 'extends'

		// Parse list of extended interfaces (supporting generic types)
		for {
			p.nextToken() // Move to start of type expression

			// Parse full type expression (supports both simple identifiers and generic types)
			extendedType := p.parseTypeExpression()
			if extendedType == nil {
				return nil // Failed to parse extended interface type
			}

			stmt.Extends = append(stmt.Extends, extendedType)

			// Check for comma to continue list, or break if not found
			if p.peekTokenIs(lexer.COMMA) {
				p.nextToken() // Consume ','
				continue
			} else {
				break
			}
		}
	}

	if !p.expectPeek(lexer.LBRACE) {
		return nil // Expected '{' after interface name or extends clause
	}

	// Parse interface body
	stmt.Properties = []*InterfaceProperty{}

	for !p.peekTokenIs(lexer.RBRACE) && !p.peekTokenIs(lexer.EOF) {
		p.nextToken() // Move to next property

		if p.curTokenIs(lexer.RBRACE) || p.curTokenIs(lexer.EOF) {
			break
		}

		memberStart := p.curToken.StartPos
		accessor := p.takeTypeAccessor()
		prop := p.parseInterfaceProperty()
		if prop != nil {
			if accessor != notAccessor && prop.IsMethod {
				prop.accessor, prop.IsMethod = accessor, false
				prop.Type, prop.Readonly = accessorPropertyType(accessor, prop.Type), accessor == getAccessor
			}
			prop.Doc = p.l.DocBefore(memberStart)
			stmt.Properties = append(stmt.Properties, prop)
		}

		// Skip optional semicolon or comma separator
		if p.peekTokenIs(lexer.SEMICOLON) || p.peekTokenIs(lexer.COMMA) {
			p.nextToken()
		}
	}

	if !p.expectPeek(lexer.RBRACE) {
		return nil // Expected '}' after interface body
	}
	stmt.Properties = pairInterfaceAccessors(stmt.Properties)

	return stmt
}

// parseInterfaceProperty parses a single property in an interface
func (p *Parser) parseInterfaceProperty() *InterfaceProperty {
	// `readonly` is a modifier unless it is itself the member name
	// (`readonly: T`, `readonly?: T`, `readonly(): T`, ...).
	if p.curTokenIs(lexer.READONLY) && !p.peekTokenIs(lexer.COLON) && !p.peekTokenIs(lexer.QUESTION) &&
		!p.peekTokenIs(lexer.LPAREN) && !p.peekTokenIs(lexer.LT) && !p.peekTokenIs(lexer.SEMICOLON) &&
		!p.peekTokenIs(lexer.COMMA) && !p.peekTokenIs(lexer.RBRACE) {
		p.nextToken()
		prop := p.parseInterfaceProperty()
		if prop != nil {
			prop.Readonly = true
		}
		return prop
	}
	// Check for invalid access modifiers on interface type members (TS1070)
	if (p.curTokenIs(lexer.PUBLIC) || p.curTokenIs(lexer.PRIVATE) ||
		p.curTokenIs(lexer.PROTECTED) || p.curTokenIs(lexer.STATIC) ||
		p.curTokenIs(lexer.OVERRIDE) || p.tscDiagnostics && p.curToken.Type == lexer.IDENT && p.curToken.Literal == "accessor" && !p.curToken.HasEscape) &&
		!p.peekTokenIs(lexer.LPAREN) && !p.peekTokenIs(lexer.QUESTION) &&
		!p.peekTokenIs(lexer.COLON) && !p.peekTokenIs(lexer.SEMICOLON) &&
		!p.peekTokenIs(lexer.RBRACE) && p.peekToken.Line == p.curToken.Line {
		modTok := p.curToken
		p.nextToken() // consume the invalid modifier and continue parsing the actual member
		if p.curTokenIs(lexer.LBRACKET) && p.isUnambiguouslyIndexSignature() {
			p.addError(modTok, fmt.Sprintf("'%s' modifier cannot appear on an index signature.", modTok.Literal))
		} else {
			p.addError(modTok, fmt.Sprintf("'%s' modifier cannot appear on a type member.", modTok.Literal))
		}
	}

	// Check for constructor signature first: `new (): T` or `new <T>(): T`
	// Only treat as constructor signature if followed by '(' or '<'
	if p.curTokenIs(lexer.NEW) && (p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT)) {
		prop := &InterfaceProperty{
			IsConstructorSignature: true,
		}

		// Parse interface constructor signature (uses ':' syntax)
		constructorType := p.parseInterfaceConstructorSignature()
		if constructorType == nil {
			return nil // Error parsing constructor signature
		}

		prop.Type = constructorType
		return prop
	}

	// Check for call signature first: `(): T`
	if p.curTokenIs(lexer.LPAREN) {
		// This is a call signature: (param: type, ...): returnType
		prop := &InterfaceProperty{
			// No name for call signatures
		}

		// Parse method type signature (interfaces use ':' syntax, not '=>')
		funcType := p.parseMethodTypeSignature()
		if funcType == nil {
			return nil // Error parsing method type
		}

		prop.Type = funcType
		return prop
	}

	// Check for generic call signature: `<T>(x: T): T`
	if p.curTokenIs(lexer.LT) {
		typeParams, err := p.parseTypeParameters()
		if err != nil {
			p.addError(p.curToken, fmt.Sprintf("failed to parse type parameters: %v", err))
			return nil
		}

		if !p.expectPeek(lexer.LPAREN) {
			return nil
		}

		funcType := p.parseMethodTypeSignature()
		if funcType == nil {
			return nil
		}
		if funcTypeExpr, ok := funcType.(*FunctionTypeExpression); ok {
			funcTypeExpr.TypeParameters = typeParams
		}

		return &InterfaceProperty{
			Type: funcType,
		}
	}

	// Check for index signature or computed property: [...]
	if p.curTokenIs(lexer.LBRACKET) {
		return p.parseInterfaceBracketProperty()
	}

	// Check for shorthand method syntax first (identifier, keyword, or string literal as property name)
	propName := p.parsePropertyName()
	var prop *InterfaceProperty
	p.reportPrivateTypeMemberName(propName)

	if propName != nil {
		prop = &InterfaceProperty{
			Name: propName,
		}
	} else if p.curTokenIs(lexer.STRING) {
		// Handle string literal property names
		stringLit := &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
		prop = &InterfaceProperty{
			ComputedName:       stringLit,
			IsComputedProperty: true,
		}
	} else if p.curTokenIs(lexer.NUMBER) {
		// Handle numeric literal property names like { 0: string; 1: number }
		numIdent := p.numericMemberName()
		prop = &InterfaceProperty{
			Name: numIdent,
		}
	} else {
		p.addError(p.curToken, "expected property name (identifier or string literal) or call signature '(' in interface")
		return nil
	}

	// Check for optional marker '?' first
	if p.peekTokenIs(lexer.QUESTION) {
		p.nextToken() // Consume '?'
		prop.Optional = true
	}

	// Check if this is a generic method signature: methodName<T, U>(...)
	var typeParams []*TypeParameter
	if p.peekTokenIs(lexer.LT) {
		p.nextToken() // Move to '<'
		var err error
		typeParams, err = p.parseTypeParameters()
		if err != nil {
			return nil // Error parsing type parameters
		}
	}

	// Check if this is a shorthand method signature
	if p.peekTokenIs(lexer.LPAREN) {
		// This is a shorthand method signature like methodName(): ReturnType or methodName<T>(): ReturnType
		p.nextToken() // Move to '('

		// Parse method type signature (uses ':' syntax, not '=>')
		funcType := p.parseMethodTypeSignature()
		if funcType == nil {
			return nil // Error parsing method type
		}

		// Add type parameters if this is a generic method
		if funcTypeExpr, ok := funcType.(*FunctionTypeExpression); ok && len(typeParams) > 0 {
			funcTypeExpr.TypeParameters = typeParams
		}

		prop.Type = funcType
		prop.IsMethod = true

		return prop
	}

	// Regular property: PropertyName : TypeExpression
	// If peek is not ':', this is a property without type annotation (defaults to any)
	// This handles: `;`, `,`, `}`, EOF, and ASI (newlines stripped by lexer)
	if !p.peekTokenIs(lexer.COLON) {
		return prop
	}

	p.nextToken() // Consume ':'

	// Parse the type expression
	p.nextToken() // Move to the start of the type expression
	prop.Type = p.parseTypeExpression()
	if prop.Type == nil {
		// Error should have been added by parseTypeExpression
		return nil
	}

	return prop
}

// parseInterfaceBracketProperty parses both index signatures and computed property names
func (p *Parser) parseInterfaceBracketProperty() *InterfaceProperty {
	if p.tscDiagnostics && p.canRecover() && p.isUnambiguouslyIndexSignature() {
		key, keyType, valueType, ok := p.parseIndexSignatureTsc()
		if !ok {
			return nil
		}
		return &InterfaceProperty{IsIndexSignature: true, KeyName: key, KeyType: keyType, ValueType: valueType}
	}
	// We're currently at '[', move to the content
	p.nextToken()

	// Parse index signatures directly before expression parsing can consume the
	// colon as part of a non-type expression.
	if p.curTokenIs(lexer.IDENT) && p.peekTokenIs(lexer.COLON) {
		prop := &InterfaceProperty{
			IsIndexSignature: true,
			KeyName:          &Identifier{Token: p.curToken, Value: p.curToken.Literal},
		}

		p.nextToken() // Consume ':'
		p.nextToken() // Move to the start of the key type expression
		prop.KeyType = p.parseTypeExpression()
		if prop.KeyType == nil {
			return nil
		}

		if !p.curTokenIs(lexer.RBRACKET) && !p.expectPeek(lexer.RBRACKET) {
			return nil
		}
		if !p.expectPeek(lexer.COLON) {
			return nil
		}

		p.nextToken() // Move to the start of the value type expression
		prop.ValueType = p.parseTypeExpression()
		if prop.ValueType == nil {
			return nil
		}

		return prop
	}

	// Parse the expression inside the brackets
	expr := p.parseExpression(LOWEST)
	if expr == nil {
		return nil
	}

	// Look ahead to see if this is an index signature [key: type]: valueType
	// or a computed property [expr]: type
	if p.peekTokenIs(lexer.COLON) {
		// This is an index signature: [key: type]: valueType
		// The expression should be an identifier
		ident, ok := expr.(*Identifier)
		if !ok {
			p.addError(p.curToken, "index signature key must be an identifier")
			return nil
		}

		// Continue parsing as index signature
		prop := &InterfaceProperty{
			IsIndexSignature: true,
			KeyName:          ident,
		}

		// Expect ':'
		if !p.expectPeek(lexer.COLON) {
			return nil
		}

		// Parse key type
		p.nextToken() // Move to the start of the key type expression
		prop.KeyType = p.parseTypeExpression()
		if prop.KeyType == nil {
			return nil
		}

		// Expect ']'
		if !p.expectPeek(lexer.RBRACKET) {
			return nil
		}

		// Expect ':'
		if !p.expectPeek(lexer.COLON) {
			return nil
		}

		// Parse value type
		p.nextToken() // Move to the start of the value type expression
		prop.ValueType = p.parseTypeExpression()
		if prop.ValueType == nil {
			return nil
		}

		return prop
	} else if p.peekTokenIs(lexer.RBRACKET) {
		// This is a computed property: [expr]: type or [expr](...): type
		prop := &InterfaceProperty{
			IsComputedProperty: true,
			ComputedName:       expr,
		}

		// Expect ']'
		if !p.expectPeek(lexer.RBRACKET) {
			return nil
		}

		// Check for optional marker '?'
		if p.peekTokenIs(lexer.QUESTION) {
			p.nextToken() // Consume '?'
			prop.Optional = true
		}

		// Check if this is a shorthand method signature like [expr](...): ReturnType
		// or a generic method signature like [expr]<T>(...): ReturnType
		if p.peekTokenIs(lexer.LPAREN) {
			// This is a shorthand method signature
			p.nextToken() // Move to '('

			// Parse method type signature (uses ':' syntax, not '=>')
			funcType := p.parseMethodTypeSignature()
			if funcType == nil {
				return nil // Error parsing method type
			}

			prop.Type = funcType
			prop.IsMethod = true
			return prop
		} else if p.peekTokenIs(lexer.LT) {
			// This is a generic method signature like [expr]<T>(...): ReturnType
			p.nextToken() // Move to '<'

			// Parse type parameters
			typeParams, err := p.parseTypeParameters()
			if err != nil {
				p.addError(p.curToken, fmt.Sprintf("failed to parse type parameters: %v", err))
				return nil
			}

			// Expect '(' for parameters
			if !p.expectPeek(lexer.LPAREN) {
				return nil
			}

			// Parse method type signature (uses ':' syntax, not '=>')
			funcType := p.parseMethodTypeSignature()
			if funcType == nil {
				return nil // Error parsing method type
			}

			// Add type parameters to the function type
			if methodType, ok := funcType.(*FunctionTypeExpression); ok {
				methodType.TypeParameters = typeParams
			}

			prop.Type = funcType
			prop.IsMethod = true
			return prop
		}

		// A computed property without a type annotation is `any`, like a
		// named one.
		if p.tscDiagnostics && (p.peekTokenIs(lexer.SEMICOLON) || p.peekTokenIs(lexer.COMMA) ||
			p.peekTokenIs(lexer.RBRACE) || p.peekTokenIs(lexer.EOF) || p.peekToken.Line != p.curToken.Line) {
			return prop
		}

		// Otherwise, expect ':' for property type
		if !p.expectPeek(lexer.COLON) {
			return nil
		}

		// Parse property type
		p.nextToken() // Move to the start of the type expression
		prop.Type = p.parseTypeExpression()
		if prop.Type == nil {
			return nil
		}

		return prop
	} else {
		p.addError(p.peekToken, "expected ':' or ']' after bracket expression in interface")
		return nil
	}
}

// parseInterfaceIndexSignature parses an interface index signature like [key: string]: Type
func (p *Parser) parseInterfaceIndexSignature() *InterfaceProperty {
	prop := &InterfaceProperty{
		IsIndexSignature: true,
	}

	// Expect identifier for key name
	if !p.expectPeek(lexer.IDENT) {
		return nil
	}
	prop.KeyName = &Identifier{Token: p.curToken, Value: p.curToken.Literal}

	// Expect ':'
	if !p.expectPeek(lexer.COLON) {
		return nil
	}

	// Parse key type
	p.nextToken() // Move to the start of the key type expression
	prop.KeyType = p.parseTypeExpression()
	if prop.KeyType == nil {
		return nil
	}

	// Expect ']'
	if !p.expectPeek(lexer.RBRACKET) {
		return nil
	}

	// Expect ':'
	if !p.expectPeek(lexer.COLON) {
		return nil
	}

	// Parse value type
	p.nextToken() // Move to the start of the value type expression
	prop.ValueType = p.parseTypeExpression()
	if prop.ValueType == nil {
		return nil
	}

	return prop
}

// parseConstructorTypeExpression parses constructor type signatures like `new (): T`
// or generic `new<T>(params): T`.
func (p *Parser) parseConstructorTypeExpression() Expression {
	cte := &ConstructorTypeExpression{
		Token: p.curToken, // The 'new' token
	}

	// Optional type parameters: new<T>(...)
	if p.peekTokenIs(lexer.LT) {
		p.nextToken() // consume '<'
		typeParams, err := p.parseTypeParameters()
		if err != nil {
			p.addError(p.curToken, err.Error())
			return nil
		}
		cte.TypeParameters = typeParams
	}

	// Expect '(' for parameters
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Parse parameter types (similar to function type parameters)
	params, restParam, err := p.parseFunctionTypeParameterList()
	cte.OptionalParams = append([]bool(nil), p.funcTypeOptional...)
	cte.ParameterNames = p.funcTypeNames
	if err != nil {
		return nil
	}
	cte.Parameters = params
	cte.RestParameter = restParam

	// Expect '=>' for return type (constructor types use arrow syntax)
	if !p.expectPeek(lexer.ARROW) {
		return nil
	}

	// Parse the constructed type
	p.nextToken() // Move to the start of the return type expression
	cte.ReturnType = p.parseTypeExpression()
	if cte.ReturnType == nil {
		return nil // Error should have been added by parseTypeExpression
	}

	return cte
}

// parseInterfaceConstructorSignature parses constructor signatures in interfaces like:
//
//	new (): T
//	new?(): T              (optional construct signature)
//	new<K, V>(params): T   (generic construct signature)
func (p *Parser) parseInterfaceConstructorSignature() Expression {
	cte := &ConstructorTypeExpression{
		Token: p.curToken, // The 'new' token
	}

	// Optional '?' marker: new?()
	if p.peekTokenIs(lexer.QUESTION) {
		p.nextToken() // consume '?'
	}

	// Optional type parameters: new<T>(params)
	if p.peekTokenIs(lexer.LT) {
		p.nextToken() // consume '<'
		typeParams, err := p.parseTypeParameters()
		if err != nil {
			p.addError(p.curToken, err.Error())
			return nil
		}
		cte.TypeParameters = typeParams
	}

	// Expect '(' for parameters
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Parse parameter types (similar to function type parameters)
	params, restParam, err := p.parseFunctionTypeParameterList()
	cte.OptionalParams = append([]bool(nil), p.funcTypeOptional...)
	cte.ParameterNames = p.funcTypeNames
	if err != nil {
		return nil
	}
	cte.Parameters = params
	cte.RestParameter = restParam

	// Return type is optional: `new (params): T` or just `new (params)`.
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // consume ':'
		p.nextToken() // move to return type
		cte.ReturnType = p.parseTypeExpression()
	}

	return cte
}

// parseObjectTypeExpression parses object type literals like { name: string; age: number }
// and mapped types like { [P in K]: T }.
func (p *Parser) parseObjectTypeExpression() Expression {
	startToken := p.curToken // The '{' token

	// Handle empty object type {}
	if p.peekTokenIs(lexer.RBRACE) {
		p.nextToken() // Consume '}'
		return &ObjectTypeExpression{
			Token:      startToken,
			Properties: []*ObjectTypeProperty{},
		}
	}

	// Check if this might be a mapped type by looking ahead
	// Pattern: { [readonly] [P in K][?: T }
	debugPrint("Checking if mapped type: cur=%s, peek=%s", p.curToken.Literal, p.peekToken.Literal)
	if p.peekTokenIs(lexer.LBRACKET) ||
		(p.peekTokenIs(lexer.READONLY) && p.peekTokenIs2(lexer.LBRACKET)) ||
		(p.peekTokenIs(lexer.MINUS) && p.peekTokenIs2(lexer.READONLY)) ||
		(p.peekTokenIs(lexer.PLUS) && p.peekTokenIs2(lexer.READONLY)) {

		debugPrint("Potential mapped type detected, checking pattern...")
		// Look ahead to check for 'in' keyword to distinguish mapped types from index signatures
		if isMappedType := p.isMappedTypePattern(); isMappedType {
			debugPrint("MAPPED TYPE DETECTED! Calling parseMappedTypeExpression")
			return p.parseMappedTypeExpression(startToken)
		} else {
			debugPrint("Not a mapped type pattern, continuing with object type")
		}
	} else {
		debugPrint("No bracket found, not a mapped type")
	}

	// Parse regular object type
	objType := &ObjectTypeExpression{
		Token:      startToken,
		Properties: []*ObjectTypeProperty{},
	}

	// Attach each member's JSDoc once the member is fully parsed; the loop body
	// has many exits, so the previous member is flushed at the next iteration.
	docIdx, docStart := -1, 0
	flushDoc := func() {
		if docIdx >= 0 && docIdx < len(objType.Properties) {
			objType.Properties[docIdx].Doc = p.l.DocBefore(docStart)
		}
		docIdx = -1
	}

	// Parse properties
	for !p.peekTokenIs(lexer.RBRACE) && !p.peekTokenIs(lexer.EOF) {
		flushDoc()
		p.nextToken() // Consume '{' or ';' to get to the property name or call signature
		docIdx, docStart = len(objType.Properties), p.curToken.StartPos
		accessor := p.takeTypeAccessor()

		// Check if this is a call signature starting with '('
		if p.curTokenIs(lexer.LPAREN) {
			// This is a call signature: (param: type, ...): returnType
			funcType := p.parseMethodTypeSignature()
			if funcType == nil {
				return nil
			}

			objType.Properties = append(objType.Properties, &ObjectTypeProperty{
				IsCallSignature: true,
				Type:            funcType,
			})
		} else if p.curTokenIs(lexer.LT) {
			// Generic call signature: <T>(param: T): T
			typeParams, err := p.parseTypeParameters()
			if err != nil {
				p.addError(p.curToken, fmt.Sprintf("failed to parse type parameters: %v", err))
				return nil
			}

			if !p.expectPeek(lexer.LPAREN) {
				return nil
			}

			funcType := p.parseMethodTypeSignature()
			if funcType == nil {
				return nil
			}
			if funcTypeExpr, ok := funcType.(*FunctionTypeExpression); ok {
				funcTypeExpr.TypeParameters = typeParams
			}

			objType.Properties = append(objType.Properties, &ObjectTypeProperty{
				IsCallSignature: true,
				Type:            funcType,
			})
		} else if p.curTokenIs(lexer.LBRACKET) || (p.curTokenIs(lexer.READONLY) && p.peekTokenIs(lexer.LBRACKET)) {
			// Handle both index signatures and computed properties; a leading
			// `readonly` modifies either (`readonly [n: number]: string`).
			isReadonly := false
			if p.curTokenIs(lexer.READONLY) {
				isReadonly = true
				p.nextToken()
			}
			prop := p.parseObjectTypeBracketProperty()
			if prop == nil {
				return nil
			}
			if isReadonly {
				prop.Readonly = true
			}
			objType.Properties = append(objType.Properties, prop)
		} else if p.curTokenIs(lexer.NEW) && (p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT) || p.peekTokenIs(lexer.QUESTION)) {
			// Construct signature: new (params): T  or  new<T>(params): T
			sig := p.parseInterfaceConstructorSignature()
			if sig == nil {
				return nil
			}
			prop := &ObjectTypeProperty{
				IsConstructSignature: true,
				Type:                 sig,
			}
			objType.Properties = append(objType.Properties, prop)
		} else {
			// Regular property or method signature - try to parse property name (allowing keywords and string literals)
			// tsc parses modifiers on any type member and refuses them in the
			// checker (TS1070).
			if (p.curTokenIs(lexer.PUBLIC) || p.curTokenIs(lexer.PRIVATE) ||
				p.curTokenIs(lexer.PROTECTED) || p.curTokenIs(lexer.STATIC) ||
				p.curTokenIs(lexer.OVERRIDE) || p.tscDiagnostics && p.curToken.Type == lexer.IDENT && p.curToken.Literal == "accessor" && !p.curToken.HasEscape) &&
				!p.peekTokenIs(lexer.LPAREN) && !p.peekTokenIs(lexer.QUESTION) && !p.peekTokenIs(lexer.LBRACKET) &&
				!p.peekTokenIs(lexer.COLON) && !p.peekTokenIs(lexer.SEMICOLON) && !p.peekTokenIs(lexer.COMMA) &&
				!p.peekTokenIs(lexer.LT) && !p.peekTokenIs(lexer.RBRACE) && p.peekToken.Line == p.curToken.Line {
				modTok := p.curToken
				p.nextToken()
				p.addError(modTok, fmt.Sprintf("'%s' modifier cannot appear on a type member.", modTok.Literal))
			}
			isReadonly := false
			if p.curTokenIs(lexer.READONLY) && !p.peekTokenIs(lexer.COLON) && !p.peekTokenIs(lexer.QUESTION) &&
				!p.peekTokenIs(lexer.LPAREN) && !p.peekTokenIs(lexer.LT) &&
				!p.peekTokenIs(lexer.SEMICOLON) && !p.peekTokenIs(lexer.COMMA) && !p.peekTokenIs(lexer.RBRACE) {
				isReadonly = true
				p.nextToken()
			}

			propName := p.parsePropertyName()
			var prop *ObjectTypeProperty
			p.reportPrivateTypeMemberName(propName)

			if propName != nil {
				prop = &ObjectTypeProperty{
					Name:     propName,
					Readonly: isReadonly,
				}
			} else if p.curTokenIs(lexer.STRING) {
				// Handle string literal property names by creating an identifier with the string value
				stringLit := &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
				// Create an identifier from the string literal for compatibility
				identFromString := &Identifier{Token: p.curToken, Value: stringLit.Value}
				prop = &ObjectTypeProperty{
					Name:     identFromString,
					Readonly: isReadonly,
				}
			} else if p.curTokenIs(lexer.NUMBER) {
				// Handle numeric literal property names
				numIdent := p.numericMemberName()
				prop = &ObjectTypeProperty{
					Name:     numIdent,
					Readonly: isReadonly,
				}
			} else {
				p.addError(p.curToken, "expected property name (identifier or string literal), call signature '(', or index signature '[' in object type")
				return nil
			}

			// Check for optional marker '?' first
			if p.peekTokenIs(lexer.QUESTION) {
				p.nextToken() // Consume '?'
				prop.Optional = true
			}

			// Check for shorthand method syntax (identifier followed by '(' or generic '<')
			if p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT) {
				// This is a shorthand method signature like methodName(): ReturnType or methodName?(): ReturnType
				var typeParams []*TypeParameter
				if p.peekTokenIs(lexer.LT) {
					p.nextToken() // Move to '<'
					parsedTypeParams, err := p.parseTypeParameters()
					if err != nil {
						p.addError(p.curToken, fmt.Sprintf("failed to parse type parameters: %v", err))
						return nil
					}
					typeParams = parsedTypeParams
					if !p.expectPeek(lexer.LPAREN) {
						return nil
					}
				} else {
					p.nextToken() // Move to '('
				}

				// Parse method type signature (uses ':' syntax, not '=>')
				funcType := p.parseMethodTypeSignature()
				if funcType == nil {
					return nil // Error parsing method type
				}
				if funcTypeExpr, ok := funcType.(*FunctionTypeExpression); ok {
					funcTypeExpr.TypeParameters = typeParams
				}

				prop.Type = funcType
			} else {
				// Regular property: PropertyName?: TypeExpression
				// If peek is not ':', this is a property without type annotation (defaults to any)
				if p.peekTokenIs(lexer.COLON) {
					p.nextToken() // Consume ':'

					// Parse the type expression
					p.nextToken() // Move to the start of the type expression
					prop.Type = p.parseTypeExpression()
					if prop.Type == nil {
						// Error should have been added by parseTypeExpression
						return nil
					}
				}
				// else: no type annotation - property defaults to 'any'
			}

			objType.Properties = append(objType.Properties, prop)
		}
		if accessor != notAccessor {
			prop := objType.Properties[len(objType.Properties)-1]
			if fn, ok := prop.Type.(*FunctionTypeExpression); ok && fn.IsMethodSignature {
				prop.accessor = accessor
				prop.Type, prop.Readonly = accessorPropertyType(accessor, fn), accessor == getAccessor
			}
		}

		// Expect ';', ',' or '}' next (newlines act as implicit separators)
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Consume ';'
		} else if p.peekTokenIs(lexer.COMMA) {
			p.nextToken() // Consume ','
		} else if p.peekTokenIs(lexer.RBRACE) {
			// End of object type, will be consumed by outer loop condition
			break
		} else if p.peekTokenIs(lexer.IDENT) || p.peekTokenIs(lexer.STRING) || p.peekTokenIs(lexer.NUMBER) || p.peekTokenIs(lexer.PRIVATE_IDENT) ||
			p.peekTokenIs(lexer.LBRACKET) || p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT) || p.peekTokenIs(lexer.NEW) ||
			p.peekTokenIs(lexer.READONLY) || p.isKeywordThatCanBeIdentifier(p.peekToken.Type) {
			// ASI: next token can start a new property, treat newline as separator
			if p.peekToken.Line == p.curToken.Line {
				if p.tscDiagnostics && p.canRecover() {
					// parseTypeMemberSemicolon: report and parse the next member.
					p.addErrorWithCode(p.peekToken, errors.TS1005, "';' expected.")
					continue
				}
				p.addError(p.peekToken, "expected ';', ',' or '}' after object type property")
				return nil
			}
		} else {
			p.addError(p.peekToken, "expected ';', ',' or '}' after object type property")
			return nil
		}
	}

	// Expect closing '}'
	if !p.expectPeek(lexer.RBRACE) {
		return nil // Error message already added by expectPeek
	}

	flushDoc()
	objType.Properties = pairObjectTypeAccessors(objType.Properties)
	return objType
}

// reportPrivateTypeMemberName is checkPropertySignature/checkMethodDeclaration:
// a type member cannot be named by a private identifier (TS18016).
func (p *Parser) reportPrivateTypeMemberName(name *Identifier) {
	if p.tscDiagnostics && name != nil && name.Token.Type == lexer.PRIVATE_IDENT && p.canRecover() {
		p.addSemanticErrorWithCode(name.Token, "TS18016", "Private identifiers are not allowed outside class bodies.")
	}
}

// parsePropertyName parses a property name, allowing keywords to be used as identifiers
func (p *Parser) parsePropertyName() *Identifier {
	// Keywords that can be used as property names
	switch p.curToken.Type {
	case lexer.IDENT:
		return &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	case lexer.PRIVATE_IDENT:
		// Support private field access: obj.#field
		return &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	case lexer.DELETE, lexer.GET, lexer.SET, lexer.IF, lexer.ELSE, lexer.FOR, lexer.WHILE, lexer.FUNCTION,
		lexer.RETURN, lexer.THROW, lexer.LET, lexer.CONST, lexer.TRUE, lexer.FALSE, lexer.NULL,
		lexer.UNDEFINED, lexer.THIS, lexer.NEW, lexer.TYPEOF, lexer.VOID, lexer.AS, lexer.SATISFIES,
		lexer.IN, lexer.INSTANCEOF, lexer.DO, lexer.ENUM, lexer.FROM, lexer.CATCH, lexer.FINALLY,
		lexer.TRY, lexer.SWITCH, lexer.CASE, lexer.DEFAULT, lexer.BREAK, lexer.CONTINUE, lexer.CLASS,
		lexer.STATIC, lexer.READONLY, lexer.PUBLIC, lexer.PRIVATE, lexer.PROTECTED, lexer.ABSTRACT,
		lexer.OVERRIDE, lexer.IMPORT, lexer.EXPORT, lexer.YIELD, lexer.AWAIT, lexer.VAR, lexer.TYPE, lexer.KEYOF,
		lexer.INFER, lexer.IS, lexer.OF, lexer.INTERFACE, lexer.EXTENDS, lexer.IMPLEMENTS, lexer.SUPER, lexer.WITH,
		lexer.ASYNC, lexer.DEBUGGER:
		// Allow keywords as property names
		return &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	default:
		return nil
	}
}

// parsePrivateIdent parses a standalone private identifier for use in 'in' expressions.
// Syntax: #field in obj - checks if private field exists on object
func (p *Parser) parsePrivateIdent() Expression {
	p.notePrivateReference(p.curToken)
	return &PrivateIdentifier{
		Token: p.curToken,
		Value: p.curToken.Literal, // includes the # prefix
	}
}

// parseVoidExpression parses a void expression.
func (p *Parser) parseVoidExpression() Expression {
	expression := &PrefixExpression{
		Token:    p.curToken, // The 'void' token
		Operator: "void",
	}

	p.nextToken() // Move past 'void'

	// Parse the operand with PREFIX precedence
	expression.Right = p.parseExpression(PREFIX)
	if expression.Right == nil {
		p.addError(p.curToken, "expected expression after 'void'")
		return nil
	}

	return expression
}

// parseVoidTypeLiteral parses 'void' as a type annotation.
func (p *Parser) parseVoidTypeLiteral() Expression {
	return &Identifier{Token: p.curToken, Value: "void"}
}

// --- NEW: Try to parse a function overload group ---
func (p *Parser) tryParseFunctionOverloadGroup() *FunctionOverloadGroup {
	// Save parser state in case we need to backtrack
	originalCurToken := p.curToken
	originalPeekToken := p.peekToken
	originalErrors := len(p.errors)

	var overloads []*FunctionSignature
	var functionName string
	var firstToken *lexer.Token

	// Try to parse function signatures
	for p.curToken.Type == lexer.FUNCTION {
		// Look ahead to see if this looks like a signature (no body)
		if !p.isLikelyFunctionSignature() {
			// This looks like a function implementation, not a signature
			break
		}

		sig := p.parseFunctionSignature()
		if sig == nil {
			// Failed to parse signature, restore state and return nil
			p.curToken = originalCurToken
			p.peekToken = originalPeekToken
			p.errors = p.errors[:originalErrors] // Remove any errors we added
			return nil
		}

		if len(overloads) == 0 {
			// First signature
			functionName = sig.Name.Value
			firstToken = sig.Token
		} else {
			// Check that the name matches previous signatures
			if sig.Name.Value != functionName {
				// Different function name, this is not part of the overload group
				// Put back the current function declaration for later parsing
				break
			}
		}

		overloads = append(overloads, sig)

		// Move to next statement
		if p.curToken.Type != lexer.EOF {
			p.nextToken()
		}
	}

	// If we didn't find any overload signatures, this isn't an overload group
	if len(overloads) == 0 {
		p.curToken = originalCurToken
		p.peekToken = originalPeekToken
		p.errors = p.errors[:originalErrors]
		return nil
	}

	// Now we should have a function implementation
	if p.curToken.Type != lexer.FUNCTION {
		// No implementation found, restore state
		p.curToken = originalCurToken
		p.peekToken = originalPeekToken
		p.errors = p.errors[:originalErrors]
		return nil
	}

	// Parse the implementation as a function literal
	funcLitExpr := p.parseFunctionLiteral(false)
	if funcLitExpr == nil {
		// Failed to parse implementation
		p.curToken = originalCurToken
		p.peekToken = originalPeekToken
		p.errors = p.errors[:originalErrors]
		return nil
	}

	funcLit, ok := funcLitExpr.(*FunctionLiteral)
	if !ok {
		// Unexpected type
		p.curToken = originalCurToken
		p.peekToken = originalPeekToken
		p.errors = p.errors[:originalErrors]
		return nil
	}

	// Check that implementation name matches overload signatures
	if funcLit.Name == nil || funcLit.Name.Value != functionName {
		msg := fmt.Sprintf("function implementation name '%s' does not match overload signatures '%s'",
			funcLit.Name.Value, functionName)
		p.addError(funcLit.Name.Token, msg)
		return nil
	}

	// Create the overload group
	group := &FunctionOverloadGroup{
		Token:          firstToken,
		Name:           &Identifier{Token: firstToken, Value: functionName},
		Overloads:      overloads,
		Implementation: funcLit,
	}

	return group
}

// --- NEW: Helper to determine if current function declaration looks like a signature ---
func (p *Parser) isLikelyFunctionSignature() bool {
	// Save current state
	savedCurToken := p.curToken
	savedPeekToken := p.peekToken

	debugPrint("isLikelyFunctionSignature: START cur='%s' peek='%s'", p.curToken.Literal, p.peekToken.Literal)

	// Skip past 'function'
	if p.curToken.Type != lexer.FUNCTION {
		debugPrint("isLikelyFunctionSignature: not a function token")
		return false
	}
	p.nextToken()
	debugPrint("isLikelyFunctionSignature: after function, cur='%s' peek='%s'", p.curToken.Literal, p.peekToken.Literal)

	// Skip past function name (if present)
	if p.curToken.Type == lexer.IDENT {
		p.nextToken()
		debugPrint("isLikelyFunctionSignature: after name, cur='%s' peek='%s'", p.curToken.Literal, p.peekToken.Literal)
	}

	// Skip past parameter list
	if p.curToken.Type == lexer.LPAREN {
		parenCount := 1
		p.nextToken()
		for parenCount > 0 && p.curToken.Type != lexer.EOF {
			if p.curToken.Type == lexer.LPAREN {
				parenCount++
			} else if p.curToken.Type == lexer.RPAREN {
				parenCount--
			}
			p.nextToken()
		}
		debugPrint("isLikelyFunctionSignature: after params, cur='%s' peek='%s'", p.curToken.Literal, p.peekToken.Literal)
	}

	// Skip past return type annotation if present
	if p.curToken.Type == lexer.COLON {
		p.nextToken()
		// Skip the type expression (simplified - just skip until semicolon or brace)
		for p.curToken.Type != lexer.SEMICOLON && p.curToken.Type != lexer.LBRACE && p.curToken.Type != lexer.EOF {
			p.nextToken()
		}
		debugPrint("isLikelyFunctionSignature: after return type, cur='%s' peek='%s'", p.curToken.Literal, p.peekToken.Literal)
	}

	// Check what comes next
	isSignature := p.curToken.Type == lexer.SEMICOLON

	debugPrint("isLikelyFunctionSignature: final decision: %t (cur='%s')", isSignature, p.curToken.Literal)

	// Restore state
	p.curToken = savedCurToken
	p.peekToken = savedPeekToken

	return isSignature
}

// parseOptionalChainingExpression handles optional chaining expressions (obj?.prop, obj?.[expr], func?.())
// It also captures any continuation chain (e.g., obj?.a.b.c) to enable proper short-circuiting.
func (p *Parser) parseOptionalChainingExpression(left Expression) Expression {
	// Current token should be OPTIONAL_CHAINING (?.)
	optToken := p.curToken // The '?.' token

	// Move to the next token to see what follows the ?.
	p.nextToken()

	switch p.curToken.Type {
	case lexer.LBRACKET:
		// Optional computed access: obj?.[expr]
		exp := p.parseOptionalIndexExpression(left, optToken)
		if exp != nil {
			// Check for continuation chain
			exp.(*OptionalIndexExpression).Continuation = p.parseOptionalChainContinuation()
		}
		return exp

	case lexer.LPAREN:
		// Optional call: func?.()
		exp := p.parseOptionalCallExpression(left, optToken)
		if exp != nil {
			// Check for continuation chain
			exp.(*OptionalCallExpression).Continuation = p.parseOptionalChainContinuation()
		}
		return exp

	case lexer.LT:
		// Optional call with type arguments: func?.<T>()
		typeArgs, err := p.parseTypeArguments()
		if err != nil || !p.expectPeek(lexer.LPAREN) {
			return nil
		}
		exp, ok := p.parseOptionalCallExpression(left, optToken).(*OptionalCallExpression)
		if !ok {
			return nil
		}
		exp.TypeArguments = typeArgs
		exp.Continuation = p.parseOptionalChainContinuation()
		return exp

	default:
		// Optional property access: obj?.prop (current behavior)
		exp := &OptionalChainingExpression{
			Token:  optToken,
			Object: left,
		}

		// Parse property name (allowing keywords as property names)
		propIdent := p.parsePropertyName()
		if propIdent == nil {
			// If the token after '?.' is not a valid property name, it's a syntax error.
			msg := fmt.Sprintf("expected identifier after '?.', got %s", p.curToken.Type)
			p.addError(p.curToken, msg)
			return nil
		}

		exp.Property = propIdent
		if propIdent.Token.Type == lexer.PRIVATE_IDENT {
			p.notePrivateReference(propIdent.Token)
		}
		// Check for continuation chain (e.g., obj?.a.b.c)
		exp.Continuation = p.parseOptionalChainContinuation()
		return exp
	}
}

// parseOptionalChainContinuation parses any continuation after an optional chain element.
// For example, in `a?.b.c.d`, after parsing `?.b`, this parses `.c.d`.
// The continuation is represented as nested MemberExpression/IndexExpression/CallExpression
// where the innermost Object is nil (a marker that gets filled in at compile time).
func (p *Parser) parseOptionalChainContinuation() Expression {
	// Build the continuation chain starting with a nil placeholder
	var result Expression = nil

	for {
		switch p.peekToken.Type {
		case lexer.DOT:
			// Member access: .prop
			p.nextToken() // consume '.'
			p.nextToken() // move to property name
			propIdent := p.parsePropertyName()
			if propIdent == nil {
				return result
			}
			if propIdent.Token.Type == lexer.PRIVATE_IDENT {
				p.notePrivateReference(propIdent.Token)
			}
			result = &MemberExpression{
				Token:    p.curToken,
				Object:   result, // nil for first element, previous for subsequent
				Property: propIdent,
			}

		case lexer.LBRACKET:
			// Index access: [expr]
			p.nextToken() // consume '['
			p.nextToken() // move to index expression
			index := p.parseExpression(LOWEST)
			if index == nil {
				return result
			}
			if !p.expectPeek(lexer.RBRACKET) {
				return result
			}
			result = &IndexExpression{
				Token: p.curToken,
				Left:  result, // nil for first element, previous for subsequent
				Index: index,
			}

		case lexer.LPAREN:
			// Call: (args)
			p.nextToken() // move to '('
			args := p.parseExpressionList(lexer.RPAREN)
			result = &CallExpression{
				Token:     p.curToken,
				Function:  result, // nil for first element, previous for subsequent
				Arguments: args,
			}

		case lexer.LT:
			// Call with type arguments: <T>(args)
			typeArgs := p.parseChainTypeArguments()
			if typeArgs == nil {
				return result
			}
			p.nextToken() // move to '('
			result = &CallExpression{
				Token:         p.curToken,
				Function:      result,
				TypeArguments: typeArgs,
				Arguments:     p.parseExpressionList(lexer.RPAREN),
			}

		case lexer.BANG:
			// A non-null assertion inside the chain: a?.b!.c
			if !p.assertsInsideChain() {
				return result
			}
			result = &NonNullExpression{Token: p.curToken, Expression: result}

		case lexer.OPTIONAL_CHAINING:
			// Another optional chain: ?.
			// This starts a NEW optional chain within the continuation
			// For now, just return what we have and let the main parser handle it
			return result

		default:
			return result
		}
	}
}

// parseChainTypeArguments parses the type arguments of a call in an optional
// chain, up to the '(' that follows, or returns nil and consumes nothing.
func (p *Parser) parseChainTypeArguments() []Expression {
	cur, peek, errs, state := p.curToken, p.peekToken, len(p.errors), p.l.SaveState()
	p.nextToken() // move to '<'
	if p.looksLikeGenericCall() {
		var typeArgs []Expression
		var err error
		p.speculatively(func() { typeArgs, err = p.parseTypeArguments() })
		if err == nil && len(typeArgs) > 0 && p.peekTokenIs(lexer.LPAREN) {
			return typeArgs
		}
	}
	p.l.RestoreState(state)
	p.curToken, p.peekToken, p.errors = cur, peek, p.errors[:errs]
	return nil
}

// assertsInsideChain moves to the '!' that comes next if the optional chain
// goes on after it.
func (p *Parser) assertsInsideChain() bool {
	if p.peekToken.Line > p.curToken.Line {
		return false
	}
	cur, peek, errs, state := p.curToken, p.peekToken, len(p.errors), p.l.SaveState()
	p.nextToken()
	switch p.peekToken.Type {
	case lexer.DOT, lexer.LBRACKET, lexer.LPAREN:
		return true
	}
	p.l.RestoreState(state)
	p.curToken, p.peekToken, p.errors = cur, peek, p.errors[:errs]
	return false
}

// parseOptionalIndexExpression handles optional computed access (obj?.[expr])
func (p *Parser) parseOptionalIndexExpression(left Expression, optToken *lexer.Token) Expression {
	exp := &OptionalIndexExpression{
		Token:  optToken, // The '?.' token
		Object: left,
	}

	// Current token is already '[', move past it to the index expression
	p.nextToken()
	exp.Index = p.parseExpression(LOWEST)
	if exp.Index == nil {
		return nil
	}

	// Expect closing bracket
	if !p.expectPeek(lexer.RBRACKET) {
		return nil
	}

	return exp
}

// parseOptionalCallExpression handles optional function calls (func?.())
func (p *Parser) parseOptionalCallExpression(left Expression, optToken *lexer.Token) Expression {
	exp := &OptionalCallExpression{
		Token:    optToken, // The '?.' token
		Function: left,
	}

	// Current token is '(', parse the arguments
	exp.Arguments = p.parseExpressionList(lexer.RPAREN)
	if exp.Arguments == nil {
		return nil
	}

	return exp
}

// isForOfLoop looks ahead to determine if this is a for...of loop
func (p *Parser) isForOfLoop() bool {
	// Simple heuristic: look at tokens after 'for ('
	// We'll parse minimally and reset if it's not for...of

	// We're currently at 'for', check if next is '('
	if !p.peekTokenIs(lexer.LPAREN) {
		return false
	}

	// We need to look ahead more carefully
	// For now, let's use a simpler approach: try to parse and handle errors
	return true // We'll detect inside parseForOfStatement and fallback
}

// parseForOfStatement parses for...of loops
func (p *Parser) parseForOfStatement() *ForOfStatement {
	stmt := &ForOfStatement{Token: p.curToken} // 'for'

	if !p.expectPeek(lexer.LPAREN) { // Consume '(', cur='('
		return nil
	}

	// Parse variable declaration or identifier
	p.nextToken() // Move past '('
	debugPrint("parseForOfStatement: Variable START, cur='%s'", p.curToken.Literal)

	if p.curTokenIs(lexer.LET) {
		// Parse let declaration
		letStmt := &LetStatement{Token: p.curToken}
		if !p.expectPeek(lexer.IDENT) {
			return nil
		}
		declarator := &VarDeclarator{}
		declarator.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		letStmt.Declarations = []*VarDeclarator{declarator}
		letStmt.Name = declarator.Name
		// Note: No type annotation or value assignment in for...of
		stmt.Variable = letStmt
	} else if p.curTokenIs(lexer.CONST) {
		// Parse const declaration
		constStmt := &ConstStatement{Token: p.curToken}
		if !p.expectPeek(lexer.IDENT) {
			return nil
		}
		declarator := &VarDeclarator{}
		declarator.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		constStmt.Declarations = []*VarDeclarator{declarator}
		constStmt.Name = declarator.Name
		stmt.Variable = constStmt
	} else if p.curTokenIs(lexer.VAR) {
		// Parse var declaration
		varStmt := &VarStatement{Token: p.curToken}
		if !p.expectPeek(lexer.IDENT) {
			return nil
		}
		declarator := &VarDeclarator{}
		declarator.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		varStmt.Declarations = []*VarDeclarator{declarator}
		varStmt.Name = declarator.Name
		stmt.Variable = varStmt
	} else if p.curTokenIs(lexer.IDENT) {
		// Parse bare identifier (reusing existing variable)
		ident := &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		exprStmt := &ExpressionStatement{Token: p.curToken, Expression: ident}
		stmt.Variable = exprStmt
	} else {
		return nil
	}

	// Expect 'of'
	if !p.expectPeek(lexer.OF) {
		return nil
	}
	debugPrint("parseForOfStatement: Found 'of', cur='%s'", p.curToken.Literal)

	// Parse iterable expression
	p.nextToken() // Move past 'of'
	debugPrint("parseForOfStatement: Parsing iterable, cur='%s'", p.curToken.Literal)
	// for-of takes an AssignmentExpression, not an Expression: no comma.
	stmt.Iterable = p.parseExpression(COMMA)

	// Expect ')'
	if !p.expectPeek(lexer.RPAREN) {
		return nil
	}
	debugPrint("parseForOfStatement: Found ')', cur='%s'", p.curToken.Literal)

	// Parse body (same logic as regular for loop)
	stmt.Body = p.parseForBody()

	debugPrint("parseForOfStatement: FINISHED")

	return stmt
}

// parseForStatementOrForOf determines if this is for...of, for...in, or regular for and parses accordingly
// tscEmptyForOfDeclList reports whether the declaration keyword at cur is
// followed by `of <identifier> )`, which tsc reads as an empty list before
// the for-of keyword (canFollowContextualOfKeyword).
func (p *Parser) tscEmptyForOfDeclList() bool {
	if p.tscDiagnostics && p.canRecover() && p.peekTokenIs(lexer.IN) && (p.curTokenIs(lexer.VAR) || p.curTokenIs(lexer.CONST)) {
		// `in` ends the declaration list (isVariableDeclaratorListTerminator).
		return true
	}
	if !p.tscDiagnostics || !p.canRecover() || !p.peekTokenIs(lexer.OF) {
		return false
	}
	if !p.curTokenIs(lexer.VAR) && !p.curTokenIs(lexer.CONST) && !p.curTokenIs(lexer.LET) {
		return false
	}
	next := p.lookAhead(1)
	return (next.Type == lexer.IDENT || p.isKeywordThatCanBeIdentifier(next.Type)) && p.lookAhead(2).Type == lexer.RPAREN
}

func (p *Parser) parseForStatementOrForOf(forToken *lexer.Token, isAsync bool) Statement {
	// We're positioned at the variable declaration or identifier
	// Parse the variable part and see what comes next

	var varStmt Statement
	var varName string

	if p.tscEmptyForOfDeclList() {
		// tsc's parseVariableDeclarationList: in `for (var of x)` the `of`
		// is the for-of keyword and the list is empty (TS1123, a grammar error).
		kw := p.curToken
		p.addGrammarErrorWithCode(&lexer.Token{Line: kw.Line, Column: kw.Column + len(kw.Literal), StartPos: kw.EndPos, EndPos: kw.EndPos}, "TS1123", "Variable declaration list cannot be empty.")
		varStmt = &VarStatement{Token: kw}
	} else if p.curTokenIs(lexer.LET) {
		// In non-strict mode, 'let' is an identifier when followed by 'in' or 'of'
		// Per ECMAScript spec: lookahead ∉ { let [ }
		// So "for (let in obj)" treats 'let' as an identifier, not a declaration
		if p.peekTokenIs(lexer.IN) || p.peekTokenIs(lexer.OF) {
			// 'let' is an identifier, not a declaration
			ident := &Identifier{Token: p.curToken, Value: p.curToken.Literal}
			exprStmt := &ExpressionStatement{Token: p.curToken, Expression: ident}
			varStmt = exprStmt
			varName = "let"
		} else {
			letToken := p.curToken
			p.nextToken() // Move past LET

			// Check for destructuring patterns
			if p.curTokenIs(lexer.LBRACKET) {
				// Array destructuring: for(let [a, b] ...)
				// Parse pattern without requiring initializer initially
				varStmt = p.parseArrayDestructuringDeclaration(letToken, false, false)
				varName = "" // Destructuring doesn't have a single name

				// If parsing failed (e.g., invalid syntax), varStmt holds a
				// typed nil - a *ArrayDestructuringDeclaration(nil) wrapped
				// in the Statement interface is itself non-nil (Go's
				// classic typed-nil-in-interface trap - see paserati#426),
				// so the check must type-assert back to the concrete
				// pointer, not compare the interface to nil directly.
				if varStmt.(*ArrayDestructuringDeclaration) == nil {
					return nil
				}

				// Check if there's an initializer for regular for loops: for(let [a,b] = [1,2]; ...)
				if p.peekTokenIs(lexer.ASSIGN) {
					p.nextToken() // consume '='
					p.nextToken() // move to RHS
					if arrayDecl, ok := varStmt.(*ArrayDestructuringDeclaration); ok {
						arrayDecl.Value = p.parseExpression(COMMA) // COMMA: an initializer stops at the declarator comma
					}
				}
			} else if p.curTokenIs(lexer.LBRACE) {
				// Object destructuring: for(let {a, b} ...)
				varStmt = p.parseObjectDestructuringDeclaration(letToken, false, false)
				varName = "" // Destructuring doesn't have a single name

				// See the identical comment for the ArrayDestructuringDeclaration
				// case above - the same typed-nil-in-interface concern applies.
				if varStmt.(*ObjectDestructuringDeclaration) == nil {
					return nil
				}

				// Check if there's an initializer for regular for loops: for(let {a,b} = obj; ...)
				if p.peekTokenIs(lexer.ASSIGN) {
					p.nextToken() // consume '='
					p.nextToken() // move to RHS
					if objDecl, ok := varStmt.(*ObjectDestructuringDeclaration); ok {
						objDecl.Value = p.parseExpression(COMMA) // COMMA: an initializer stops at the declarator comma
					}
				}
			} else if p.curTokenIs(lexer.IDENT) || p.isContextualKeywordAsIdent() {
				// Regular identifier (including contextual keywords like 'type')
				letStmt := &LetStatement{Token: letToken}
				declarator := &VarDeclarator{}
				declarator.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
				letStmt.Declarations = []*VarDeclarator{declarator}
				letStmt.Name = declarator.Name
				varStmt = letStmt
				varName = p.curToken.Literal
			} else {
				p.addError(p.curToken, fmt.Sprintf("expected identifier or destructuring pattern after 'let', got %s", p.curToken.Type))
				return nil
			}
		}
	} else if p.tscAwaitUsingOfAt(-1) && p.lookAheadIsNameThenRParen(2) {
		// tsc's parseVariableDeclarationList: in `for (await using of x)` the
		// `of` is the loop's and the list is empty (TS1123, a grammar error).
		usingToken := p.curToken
		p.nextToken() // Move to 'using'
		kw := p.curToken
		p.addGrammarErrorWithCode(&lexer.Token{Line: kw.Line, Column: kw.Column + len(kw.Literal), StartPos: kw.EndPos, EndPos: kw.EndPos}, "TS1123", "Variable declaration list cannot be empty.")
		varStmt = &LetStatement{Token: usingToken, IsUsing: true, IsAwaitUsing: true}
	} else if p.startsUsingDeclarationForLoop() || p.startsAwaitUsingDeclaration() || p.tscAwaitUsingOfAt(-1) {
		// `for (using d of xs)` disposes each iteration; `for (using d = e;;)`
		// disposes when the loop completes. Only a plain binding name is
		// allowed — no destructuring patterns.
		usingToken := p.curToken
		isAwaitUsing := p.startsAwaitUsingDeclaration() || p.tscAwaitUsingOfAt(-1)
		if isAwaitUsing {
			p.nextToken() // Move to 'using'
		}
		p.nextToken() // Move past 'using' to the binding name

		usingStmt := &LetStatement{Token: usingToken, IsUsing: true, IsAwaitUsing: isAwaitUsing}
		declarator := &VarDeclarator{}
		if p.curTokenIs(lexer.LBRACKET) || p.curTokenIs(lexer.LBRACE) {
			// See parseUsingStatement in parse_using.go: a binding pattern
			// isn't a valid `using` target, but is parsed anyway (as a
			// throwaway pattern) so the loop head still parses.
			patternToken := p.curToken
			kind := "'using'"
			if isAwaitUsing {
				kind = "'await using'"
			}
			p.addErrorWithCode(patternToken, errors.TS1492, fmt.Sprintf("%s declarations may not have binding patterns.", kind))
			if patternToken.Type == lexer.LBRACKET {
				p.parseArrayParameterPattern()
			} else {
				p.parseObjectParameterPattern()
			}
			declarator.Name = &Identifier{Token: patternToken, Value: "<pattern>"}
			varName = ""
		} else {
			declarator.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
			varName = p.curToken.Literal
		}
		usingStmt.Declarations = []*VarDeclarator{declarator}
		usingStmt.Name = declarator.Name
		varStmt = usingStmt
	} else if p.curTokenIs(lexer.CONST) {
		constToken := p.curToken
		p.nextToken() // Move past CONST

		// Check for destructuring patterns
		if p.curTokenIs(lexer.LBRACKET) {
			// Array destructuring: for(const [a, b] ...)
			varStmt = p.parseArrayDestructuringDeclaration(constToken, true, false)
			varName = "" // Destructuring doesn't have a single name

			// See the identical comment in the `let` branch above (the
			// typed-nil-in-interface concern applies here too).
			if varStmt.(*ArrayDestructuringDeclaration) == nil {
				return nil
			}

			// Check if there's an initializer for regular for loops
			if p.peekTokenIs(lexer.ASSIGN) {
				p.nextToken() // consume '='
				p.nextToken() // move to RHS
				if arrayDecl, ok := varStmt.(*ArrayDestructuringDeclaration); ok {
					arrayDecl.Value = p.parseExpression(COMMA) // COMMA: an initializer stops at the declarator comma
				}
			}
		} else if p.curTokenIs(lexer.LBRACE) {
			// Object destructuring: for(const {a, b} ...)
			varStmt = p.parseObjectDestructuringDeclaration(constToken, true, false)
			varName = "" // Destructuring doesn't have a single name

			// See the identical comment in the `let` branch above (the
			// typed-nil-in-interface concern applies here too).
			if varStmt.(*ObjectDestructuringDeclaration) == nil {
				return nil
			}

			// Check if there's an initializer for regular for loops
			if p.peekTokenIs(lexer.ASSIGN) {
				p.nextToken() // consume '='
				p.nextToken() // move to RHS
				if objDecl, ok := varStmt.(*ObjectDestructuringDeclaration); ok {
					objDecl.Value = p.parseExpression(COMMA) // COMMA: an initializer stops at the declarator comma
				}
			}
		} else if p.curTokenIs(lexer.IDENT) || p.isContextualKeywordAsIdent() {
			// Regular identifier (including contextual keywords like 'type')
			constStmt := &ConstStatement{Token: constToken}
			declarator := &VarDeclarator{}
			declarator.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
			constStmt.Declarations = []*VarDeclarator{declarator}
			constStmt.Name = declarator.Name
			varStmt = constStmt
			varName = p.curToken.Literal
		} else {
			p.addError(p.curToken, fmt.Sprintf("expected identifier or destructuring pattern after 'const', got %s", p.curToken.Type))
			return nil
		}
	} else if p.curTokenIs(lexer.VAR) {
		varToken := p.curToken
		p.nextToken() // Move past VAR

		// Check for destructuring patterns
		if p.curTokenIs(lexer.LBRACKET) {
			// Array destructuring: for(var [a, b] ...)
			arrayDecl := p.parseArrayDestructuringDeclaration(varToken, false, false)
			if arrayDecl == nil {
				return nil // Error already reported (e.g. a rest element with an initializer)
			}
			varStmt = arrayDecl
			varName = "" // Destructuring doesn't have a single name

			// Check if there's an initializer for regular for loops
			if p.peekTokenIs(lexer.ASSIGN) {
				p.nextToken() // consume '='
				p.nextToken() // move to RHS
				if arrayDecl, ok := varStmt.(*ArrayDestructuringDeclaration); ok && arrayDecl != nil {
					// COMMA, not LOWEST: a declarator initializer must stop at the
					// comma separating it from the next declarator.
					arrayDecl.Value = p.parseExpression(COMMA)
				}
			}
		} else if p.curTokenIs(lexer.LBRACE) {
			// Object destructuring: for(var {a, b} ...)
			objectDecl := p.parseObjectDestructuringDeclaration(varToken, false, false)
			if objectDecl == nil {
				return nil // Error already reported
			}
			varStmt = objectDecl
			varName = "" // Destructuring doesn't have a single name

			// Check if there's an initializer for regular for loops
			if p.peekTokenIs(lexer.ASSIGN) {
				p.nextToken() // consume '='
				p.nextToken() // move to RHS
				if objDecl, ok := varStmt.(*ObjectDestructuringDeclaration); ok && objDecl != nil {
					// COMMA, not LOWEST: see the ArrayDestructuringDeclaration case.
					objDecl.Value = p.parseExpression(COMMA)
				}
			}
		} else if p.curTokenIs(lexer.IDENT) || p.curTokenIs(lexer.LET) || p.isContextualKeywordAsIdent() {
			// Regular identifier (including contextual keywords like 'type', and 'let' in non-strict mode)
			varDeclaration := &VarStatement{Token: varToken}
			declarator := &VarDeclarator{}
			declarator.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
			varDeclaration.Declarations = []*VarDeclarator{declarator}
			varDeclaration.Name = declarator.Name
			varStmt = varDeclaration
			varName = p.curToken.Literal
		} else {
			p.addError(p.curToken, fmt.Sprintf("expected identifier or destructuring pattern after 'var', got %s", p.curToken.Type))
			return nil
		}
	} else if p.curTokenIs(lexer.THIS) {
		// 'this' followed by member access: for (this.x of items) or for (this.#field of items)
		if p.peekTokenIs(lexer.DOT) || p.peekTokenIs(lexer.LBRACKET) {
			// Member expression: parse it fully, but stop before 'in'/'of' operators
			expr := p.parseExpression(LESSGREATER)
			exprStmt := &ExpressionStatement{Token: p.curToken, Expression: expr}
			varStmt = exprStmt
			varName = "" // Member expression doesn't have a simple name
		} else if p.tscDiagnostics {
			// tsc parses any expression here; its checker judges the target.
			varStmt = &ExpressionStatement{Token: p.curToken, Expression: p.parseExpression(LESSGREATER)}
		} else {
			// 'this' alone cannot be assignment target
			p.addError(p.curToken, "'this' cannot be used as an assignment target in for-of/for-in")
			return nil
		}
	} else if p.curTokenIs(lexer.IDENT) || p.curTokenIs(lexer.LET) || p.isContextualKeywordAsIdent() {
		// Could be bare identifier or member expression (including 'let' as identifier in non-strict mode)
		// Check if followed by . [ ( ?. or a template to determine if it's a
		// member/call expression
		if p.peekTokenIs(lexer.DOT) || p.peekTokenIs(lexer.LBRACKET) || p.peekTokenIs(lexer.LPAREN) ||
			p.peekTokenIs(lexer.OPTIONAL_CHAINING) || p.peekTokenIs(lexer.TEMPLATE_START) {
			// Member expression: parse it fully, but stop before 'in'/'of' operators
			// Use LESSGREATER precedence so we don't consume 'in' as an infix operator
			expr := p.parseExpression(LESSGREATER)
			exprStmt := &ExpressionStatement{Token: p.curToken, Expression: expr}
			varStmt = exprStmt
			varName = "" // Member expression doesn't have a simple name
		} else {
			// Simple identifier
			ident := &Identifier{Token: p.curToken, Value: p.curToken.Literal}
			exprStmt := &ExpressionStatement{Token: p.curToken, Expression: ident}
			varStmt = exprStmt
			varName = p.curToken.Literal
		}
	} else if p.curTokenIs(lexer.LBRACKET) {
		// Could be array destructuring: for ([x] of items)
		// Or array literal with suffix: for ([let][0]; ; )
		// Parse as full expression, but stop before 'in'/'of' operators
		expr := p.parseExpression(LESSGREATER)
		exprStmt := &ExpressionStatement{Token: p.curToken, Expression: expr}
		varStmt = exprStmt
		varName = "" // Destructuring doesn't have a single name
	} else if p.curTokenIs(lexer.LBRACE) {
		// Could be object destructuring: for ({a} of items)
		// Or object literal with suffix: for ({}.x; ; )
		// Parse as full expression, but stop before 'in'/'of' operators
		expr := p.parseExpression(LESSGREATER)
		exprStmt := &ExpressionStatement{Token: p.curToken, Expression: expr}
		varStmt = exprStmt
		varName = "" // Destructuring doesn't have a single name
	} else if p.curTokenIs(lexer.LPAREN) {
		// Parenthesized expression: for ((x) in obj) or for ((x) of items)
		// Parse as full expression, but stop before 'in'/'of' operators
		expr := p.parseExpression(LESSGREATER)
		exprStmt := &ExpressionStatement{Token: p.curToken, Expression: expr}
		varStmt = exprStmt
		varName = "" // Parenthesized expression doesn't have a simple name
	} else if p.tscDiagnostics && !p.curTokenIs(lexer.SEMICOLON) {
		// tsc parses any expression as the initializer.
		expr := p.parseExpression(LESSGREATER)
		if expr == nil {
			return nil
		}
		varStmt = &ExpressionStatement{Token: p.curToken, Expression: expr}
	} else {
		return nil
	}

	// Check what comes after the variable
	if p.peekTokenIs(lexer.OF) {
		// This is a for...of loop!
		p.nextToken() // consume variable name, cur='of'

		stmt := &ForOfStatement{Token: forToken, IsAsync: isAsync}
		stmt.Variable = varStmt
		p.checkForInOfHead(varStmt, true)

		// ForInOfStatement's lookahead restrictions: a for-of LHS may not
		// start with `let`, nor (outside for-await) with `async of`.
		if es, ok := varStmt.(*ExpressionStatement); ok && es != nil {
			// Only a bare identifier: `for ((async) of x)` is fine.
			if id, ok := es.Expression.(*Identifier); ok && id.Token != nil && id.Token == es.Token {
				if id.Token.Type == lexer.LET {
					p.addError(id.Token, "SyntaxError: The left-hand side of a for-of loop may not be 'let'")
				} else if id.Token.Type == lexer.ASYNC && !isAsync && !p.tscDiagnostics {
					// (tsc's checker reports it: TS1106)
					p.addError(id.Token, "SyntaxError: The left-hand side of a for-of loop may not be 'async'")
				}
			}
		}

		// Parse iterable
		p.nextToken() // consume 'of', move to iterable
		// for-of takes an AssignmentExpression, not an Expression: no comma.
		stmt.Iterable = p.parseExpression(COMMA)

		// Expect ')'
		if !p.expectPeek(lexer.RPAREN) {
			return nil
		}

		// Parse body
		stmt.Body = p.parseForBody()

		// Return ForOfStatement properly
		return stmt
	} else if p.peekTokenIs(lexer.IN) {
		// This is a for...in loop!
		if isAsync {
			if !p.canRecover() {
				p.addError(p.curToken, "for-await can only be used with for-of loops, not for-in loops")
				return nil
			}
			// tsc: parseExpected(OfKeyword) fails, then it is a for-in.
			p.addErrorWithCode(p.peekToken, errors.TS1005, "'of' expected.")
		}
		p.nextToken() // consume variable name, cur='in'

		stmt := &ForInStatement{Token: forToken}
		stmt.Variable = varStmt
		p.checkForInOfHead(varStmt, false)

		// Parse object
		p.nextToken() // consume 'in', move to object
		stmt.Object = p.parseExpression(LOWEST)

		// Expect ')'
		if !p.expectPeek(lexer.RPAREN) {
			return nil
		}

		// Parse body
		stmt.Body = p.parseForBody()

		// Return ForInStatement properly
		return stmt
	} else {
		// This is a regular for loop with variable declaration
		// for-await cannot be used with regular for loops
		if isAsync {
			p.addError(p.curToken, "for-await can only be used with for-of loops, not regular for loops")
			return nil
		}
		// We need to continue parsing as regular for loop
		// Reset and parse as regular for statement
		return p.parseRegularForStatementWithVar(forToken, varStmt, varName)
	}
}

// parseRegularForStatement parses a standard C-style for loop
// Precondition: curToken is the first token after '(' or we're at '(' for empty initializer
// parseRegularForOrForIn is parseRegularForStatement, or the for-in it found
// instead (tsc mode, `for (expr in obj)`).
func (p *Parser) parseRegularForOrForIn(forToken *lexer.Token) Statement {
	st := p.parseRegularForStatement(forToken)
	if fi := p.tscForIn; fi != nil {
		p.tscForIn = nil
		return fi
	}
	return st
}

func (p *Parser) parseRegularForStatement(forToken *lexer.Token) *ForStatement {
	stmt := &ForStatement{Token: forToken}

	debugPrint("parseRegularForStatement: START")

	// --- 1. Parse Initializer ---
	// Check if we need to advance (for empty initializer case)
	if p.curTokenIs(lexer.LPAREN) {
		// We're still at '(', need to advance
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Move to ';'
			stmt.Initializer = nil
		} else {
			p.nextToken() // Move to start of initializer
		}
	}

	// Now parse initializer if curToken is not SEMICOLON.
	//
	// This is only ever an *expression* initializer. A let/const/var for-head is
	// routed to parseForStatementOrForOf by parseForStatement (which checks for
	// the keyword in peek position before it can get here), because deciding
	// between for-of/for-in and a regular for needs the head binding parsed
	// first. This function is only reached with an empty initializer, or with a
	// non-declaration one - so the three keyword branches that used to live here
	// were dead, and were a fourth stale copy of the declarator loop that
	// parseVariableDeclarationList now owns. Verified dead against the whole Go
	// test suite and all 23,523 test262 language/ tests before removal.
	if !p.curTokenIs(lexer.SEMICOLON) {
		exprStmt := &ExpressionStatement{Token: p.curToken}
		// tsc parses the initializer with `in` disallowed; an `in` after it
		// makes a for-in over any expression (its checker judges the target).
		p.noIn = p.tscDiagnostics
		exprStmt.Expression = p.parseExpression(LOWEST)
		p.noIn = false
		stmt.Initializer = exprStmt
		if p.tscDiagnostics && p.peekTokenIs(lexer.IN) {
			p.nextToken() // cur = 'in'
			forIn := &ForInStatement{Token: forToken, Variable: exprStmt}
			p.nextToken()
			forIn.Object = p.parseExpression(LOWEST)
			if !p.expectPeek(lexer.RPAREN) {
				return nil
			}
			forIn.Body = p.parseForBody()
			p.tscForIn = forIn
			return nil
		}
		if !p.expectPeek(lexer.SEMICOLON) {
			return nil
		}
	} else {
		// Empty initializer, curToken is already at ';'
		// Don't advance yet - let condition parsing handle it
	}

	// --- 2. Parse Condition ---
	// At this point, curToken is ';' (after initializer)
	// Advance past it to get to condition start (or second ';' if empty condition)
	p.nextToken()

	if !p.curTokenIs(lexer.SEMICOLON) {
		stmt.Condition = p.parseExpression(LOWEST)
		if !p.expectPeek(lexer.SEMICOLON) {
			return nil
		}
	} else {
		// Empty condition, curToken is already at second ';'
		// Don't advance yet - let update parsing handle it
		stmt.Condition = nil
	}

	// --- 3. Parse Update ---
	// At this point, curToken is ';' (after condition)
	// Advance past it to get to update start (or ')' if empty update)
	p.nextToken()

	if !p.curTokenIs(lexer.RPAREN) {
		stmt.Update = p.parseExpression(LOWEST)
		if !p.expectPeek(lexer.RPAREN) {
			return nil
		}
	} else {
		// Empty update, curToken is already at ')'
		// Don't advance yet - let body parsing handle it
		stmt.Update = nil
	}

	// Parse body
	stmt.Body = p.parseForBody()

	return stmt
}

// parseRegularForStatementWithVar parses regular for loop when we already parsed a variable
func (p *Parser) parseRegularForStatementWithVar(forToken *lexer.Token, varStmt Statement, varName string) Statement {
	stmt := &ForStatement{Token: forToken}
	stmt.Initializer = varStmt

	// A head that is a plain expression (member/this/bracket/brace/paren
	// prefixed) was parsed at LESSGREATER by parseForStatementOrForOf so that a
	// following `in`/`of` would not be consumed as an infix operator. Neither
	// followed, so this is a C-style for: resume the infix climb down to LOWEST
	// to pick up the rest of the initializer - `=`, compound assignment, `||`,
	// `&&`, `??`, `==`, `|`, `?:`, `,` (issue #194). Without this, `=` used to
	// be consumed below and its RHS silently discarded, and every other
	// operator below LESSGREATER was a "';' expected" parse error.
	if exprStmt, ok := varStmt.(*ExpressionStatement); ok && exprStmt.Expression != nil {
		// tsc parses the initializer with `in` disallowed: `for (a = 1 in b)`
		// is a for-in.
		p.noIn = p.tscDiagnostics
		exprStmt.Expression = p.parseInfixContinuation(exprStmt.Expression, LOWEST)
		p.noIn = false
		if exprStmt.Expression == nil {
			return nil
		}
		if p.tscDiagnostics && p.peekTokenIs(lexer.IN) {
			p.nextToken() // cur = 'in'
			forIn := &ForInStatement{Token: forToken, Variable: exprStmt}
			p.nextToken()
			forIn.Object = p.parseExpression(LOWEST)
			if !p.expectPeek(lexer.RPAREN) {
				return nil
			}
			forIn.Body = p.parseForBody()
			return forIn
		}
	}

	// Continue parsing the initializer (might have type annotation or assignment)
	if p.peekTokenIs(lexer.COLON) {
		// Handle type annotation for let statements
		if letStmt, ok := varStmt.(*LetStatement); ok {
			p.nextToken()
			p.nextToken()
			letStmt.TypeAnnotation = p.parseTypeExpression()
		}
		// Handle type annotation for var statements as in TypeScript
		if vs, ok := varStmt.(*VarStatement); ok {
			p.nextToken()
			p.nextToken()
			vs.TypeAnnotation = p.parseTypeExpression()
		}
	}
	if p.peekTokenIs(lexer.ASSIGN) {
		// Handle assignment
		p.nextToken()
		p.nextToken()
		p.noIn = p.tscDiagnostics
		if letStmt, ok := varStmt.(*LetStatement); ok {
			// Use COMMA precedence to stop at comma separators for multi-variable declarations
			letStmt.Value = p.parseExpression(COMMA)
		} else if constStmt, ok := varStmt.(*ConstStatement); ok {
			// Use COMMA precedence to stop at comma separators for multi-variable declarations
			constStmt.Value = p.parseExpression(COMMA)
		} else if vs, ok := varStmt.(*VarStatement); ok {
			// Use COMMA precedence to stop at comma separators for multi-variable declarations
			vs.Value = p.parseExpression(COMMA)
		}
		// An *ExpressionStatement head never reaches here with '=' pending:
		// parseInfixContinuation above already consumed it as an assignment.
		p.noIn = false
	}

	// Sync Declarations with legacy fields for all statement types
	switch s := varStmt.(type) {
	case *VarStatement:
		if len(s.Declarations) > 0 {
			s.Declarations[0].Value = s.Value
			s.Declarations[0].TypeAnnotation = s.TypeAnnotation
		}
	case *LetStatement:
		if len(s.Declarations) > 0 {
			s.Declarations[0].Value = s.Value
			s.Declarations[0].TypeAnnotation = s.TypeAnnotation
		}
	case *ConstStatement:
		if len(s.Declarations) > 0 {
			s.Declarations[0].Value = s.Value
			s.Declarations[0].TypeAnnotation = s.TypeAnnotation
		}
	}

	// tsc: a classic for-head `using` declaration still needs an
	// initializer (checkGrammarVariableDeclaration).
	if ls, ok := varStmt.(*LetStatement); ok && ls.IsUsing && ls.Value == nil && p.tscDiagnostics &&
		!p.peekTokenIs(lexer.OF) && !p.peekTokenIs(lexer.IN) && ls.Name != nil && ls.Name.Value != "<pattern>" {
		p.addGrammarErrorWithCode(ls.Name.Token, errors.TS1155, fmt.Sprintf("%s declarations must be initialized.", usingKind(ls.IsAwaitUsing)))
	}

	// Parse any additional comma-separated declarators:
	// for (let x = 1, y = 2; ...) and for (let i = 0, {a} = obj; ...).
	if kind, declToken, isDecl := forInitDeclKind(varStmt); isDecl {
		initializer := p.continueForInitDeclarators(varStmt, declToken, kind)
		if initializer == nil {
			return nil
		}
		stmt.Initializer = initializer
	}

	// tsc parses any declaration list before `of`/`in` and reports the
	// shapes a for-of/for-in head may not have as grammar errors.
	if (p.peekTokenIs(lexer.OF) || p.peekTokenIs(lexer.IN)) && p.tscDiagnostics {
		if _, _, isDecl := forInitDeclKind(stmt.Initializer); isDecl {
			return p.finishForInOfWithDeclList(forToken, stmt.Initializer)
		}
	}

	// Expect semicolon after initializer
	if !p.expectPeek(lexer.SEMICOLON) {
		return nil
	}

	// Continue with condition and update parsing
	if !p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken()
		stmt.Condition = p.parseExpression(LOWEST)
		if !p.expectPeek(lexer.SEMICOLON) {
			return nil
		}
	} else {
		p.nextToken()
		stmt.Condition = nil
	}

	if !p.peekTokenIs(lexer.RPAREN) {
		p.nextToken()
		stmt.Update = p.parseExpression(LOWEST)
		if !p.expectPeek(lexer.RPAREN) {
			return nil
		}
	} else {
		p.nextToken()
		stmt.Update = nil
	}

	stmt.Body = p.parseForBody()
	return stmt
}

// finishForInOfWithDeclList finishes a for-of/for-in whose head declaration
// list has more than one declarator, an initializer or a type annotation
// (checkGrammarForInOrForOfStatement and checkForInStatement/ForOf in tsc).
// curToken is the end of the list; `of` or `in` is next.
func (p *Parser) finishForInOfWithDeclList(forToken *lexer.Token, head Statement) Statement {
	isOf := p.peekTokenIs(lexer.OF)
	var decls []*VarDeclarator
	switch s := head.(type) {
	case *VarStatement:
		decls = s.Declarations
	case *LetStatement:
		decls = s.Declarations
	case *ConstStatement:
		decls = s.Declarations
	}
	if len(decls) > 1 && decls[1] != nil && decls[1].Name != nil {
		if isOf {
			p.addGrammarErrorWithCode(decls[1].Name.Token, "TS1188", "Only a single variable declaration is allowed in a 'for...of' statement.")
		} else {
			p.addGrammarErrorWithCode(decls[1].Name.Token, "TS1091", "Only a single variable declaration is allowed in a 'for...in' statement.")
		}
	} else if len(decls) == 1 && decls[0] != nil && decls[0].Name != nil {
		d := decls[0]
		if d.Value != nil {
			if isOf {
				p.addGrammarErrorWithCode(d.Name.Token, "TS1190", "The variable declaration of a 'for...of' statement cannot have an initializer.")
			} else {
				p.addGrammarErrorWithCode(d.Name.Token, "TS1189", "The variable declaration of a 'for...in' statement cannot have an initializer.")
			}
		} else if d.TypeAnnotation != nil {
			if isOf {
				p.addSemanticErrorWithCode(d.Name.Token, "TS2483", "The left-hand side of a 'for...of' statement cannot use a type annotation.")
			} else {
				p.addSemanticErrorWithCode(d.Name.Token, "TS2404", "The left-hand side of a 'for...in' statement cannot use a type annotation.")
			}
		}
	}
	p.nextToken() // cur = of/in
	p.nextToken() // the iterated expression
	var iter Expression
	if isOf {
		iter = p.parseExpression(COMMA)
	} else {
		iter = p.parseExpression(LOWEST)
	}
	if !p.expectPeek(lexer.RPAREN) {
		return nil
	}
	body := p.parseForBody()
	if isOf {
		return &ForOfStatement{Token: forToken, Variable: head, Iterable: iter, Body: body}
	}
	return &ForInStatement{Token: forToken, Variable: head, Object: iter, Body: body}
}

// parseForBody parses the body of any for loop
func (p *Parser) parseForBody() *BlockStatement {
	// curToken is the ')' closing the for-head (regular/for-of/for-in alike,
	// every caller reaches here via expectPeek(RPAREN)). An un-braced body
	// starting with `/` is a regex literal, not division - see
	// parseIfStatement's identical rescan for why (#235).
	p.rescanPeekAsRegex()
	if p.peekTokenIs(lexer.LBRACE) {
		if !p.expectPeek(lexer.LBRACE) {
			return nil
		}
		return p.parseBlockStatement()
	} else {
		// Single statement
		p.nextToken()
		bodyStmt := p.parseSubStatement(subStatementOther)
		if bodyStmt == nil {
			return nil
		}
		return &BlockStatement{
			Token:               p.curToken,
			Statements:          []Statement{bodyStmt},
			HoistedDeclarations: make(map[string]Expression),
		}
	}
}

// parseMethodTypeSignature parses method type signatures like methodName(param: Type): ReturnType
// This is different from parseFunctionTypeExpression which uses arrow syntax
func (p *Parser) parseMethodTypeSignature() Expression {
	// Current token should be '(' when this is called
	if !p.curTokenIs(lexer.LPAREN) {
		p.addError(p.curToken, "expected '(' for method signature")
		return nil
	}

	sig, ok := p.parseTypeSignatureParams()
	if !ok {
		return nil
	}
	params, optionalParams, restParam := sig.params, sig.optional, sig.rest

	// Check for ':' for return type (not '=>' like in arrow functions)
	// Return type is optional — if missing, defaults to void
	var returnType Expression
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Consume ':'
		p.nextToken() // Move to the start of the return type expression
		returnType = p.parseTypeExpression()
		if returnType == nil {
			return nil
		}
	}

	// Create a FunctionTypeExpression to represent the method signature
	funcType := &FunctionTypeExpression{
		Token:             &lexer.Token{Type: lexer.LPAREN, Literal: "("},
		Parameters:        params,
		OptionalParams:    optionalParams,
		RestParameter:     restParam,
		ParameterNames:    sig.paramNames,
		ThisType:          sig.this,
		ReturnType:        returnType,
		IsMethodSignature: true,
	}

	return funcType
}

// GetTokenFromNode attempts to extract the primary token associated with a parser node.
// This is useful for getting line numbers for error reporting.
// Returns nil if no specific token can be easily extracted.
func GetTokenFromNode(node Node) *lexer.Token {
	switch n := node.(type) {
	case *JSXElement:
		return n.Token
	case *JSXTagType:
		return n.Token
	case *JSXText:
		return n.Token
	case *JSXExpressionContainer:
		return n.Token
	case *JSXNamespacedName:
		return n.Token
	// Statements (use the primary keyword/token)
	case *LetStatement:
		return n.Token
	case *ConstStatement:
		return n.Token
	case *VarStatement:
		return n.Token
	case *ReturnStatement:
		return n.Token
	case *ExpressionStatement:
		if n.Expression != nil {
			return GetTokenFromNode(n.Expression) // Use expression's token recursively
		}
		return n.Token // Fallback to statement token (often start of expression)
	case *BlockStatement:
		return n.Token // The '{' token
	case *IfExpression:
		return n.Token // The 'if' token
	case *WhileStatement:
		return n.Token // 'while' token
	case *ForStatement:
		return n.Token // 'for' token
	case *ForOfStatement:
		return n.Token // 'for' token
	case *BreakStatement:
		return n.Token // 'break' token
	case *ContinueStatement:
		return n.Token // 'continue' token
	case *DoWhileStatement:
		return n.Token // 'do' token
	case *TypeAliasStatement:
		return n.Token // 'type' token
	case *InterfaceDeclaration:
		return n.Token // 'interface' token
	case *SwitchStatement:
		return n.Token // 'switch' token

	// Expressions (use the primary token where available)
	case *Identifier:
		return n.Token
	case *NumberLiteral:
		return n.Token
	case *StringLiteral:
		return n.Token
	case *TemplateLiteral:
		return n.Token
	case *BooleanLiteral:
		return n.Token
	case *NullLiteral:
		return n.Token
	case *UndefinedLiteral:
		return n.Token
	case *ThisExpression:
		return n.Token
	case *ObjectLiteral:
		return n.Token // The '{' token
	case *ShorthandMethod:
		return n.Token // The method name token
	case *FunctionLiteral:
		return n.Token // The 'function' token
	case *FunctionSignature:
		return n.Token // The 'function' token
	case *ArrowFunctionLiteral:
		return n.Token // The '=>' token
	case *PrefixExpression:
		return n.Token // The operator token
	case *TypeofExpression:
		return n.Token // The 'typeof' token
	case *InfixExpression:
		return n.Token // The operator token
	case *TernaryExpression:
		return n.Token // The '?' token
	case *CallExpression:
		return n.Token // The '(' token
	case *NewExpression:
		return n.Token // The 'new' token
	case *IndexExpression:
		return n.Token // The '[' token
	case *ArrayLiteral:
		return n.Token // The '[' token
	case *MemberExpression:
		return n.Token // The '.' token
	case *OptionalChainingExpression:
		return n.Token // The '?.' token
	case *AssignmentExpression:
		return n.Token // The assignment operator token
	case *UpdateExpression:
		return n.Token // The update operator token
	case *SpreadElement:
		return n.Token // The '...' token

	// Type expressions
	case *UnionTypeExpression:
		return n.Token // The '|' token
	case *ArrayTypeExpression:
		return n.Token // The '[' token
	case *ReadonlyTypeExpression:
		return n.Token // The 'readonly' token
	case *FunctionTypeExpression:
		return n.Token // The '(' token
	case *ObjectTypeExpression:
		return n.Token // The '{' token
	case *ConstructorTypeExpression:
		return n.Token // The 'new' token
	case *GenericTypeRef:
		return n.Token // The identifier token

	// Special cases
	case *Program:
		if len(n.Statements) > 0 {
			return GetTokenFromNode(n.Statements[0]) // Use first statement's token
		}
		return &lexer.Token{} // Empty program, return zero value

	case *ComputedPropertyName:
		// The node keeps no '[' token; it is taken to sit right before the
		// key expression, as it does unless whitespace separates them.
		if n.Expr == nil {
			return &lexer.Token{}
		}
		t := *GetTokenFromNode(n.Expr)
		if t.Column > 1 && t.StartPos > 0 {
			t.Column--
			t.StartPos--
		}
		t.Type, t.Literal = lexer.LBRACKET, "["
		return &t

	// Add other node types as needed
	default:
		// Fall back to the node's own `Token` field (most AST nodes - notably
		// the type-expression nodes - carry one), else a zero token.
		if tok := tokenFieldOf(node); tok != nil {
			return tok
		}
		return &lexer.Token{} // Return zero value
	}
}

// --- Type Parameter Parsing Helpers ---

// parseTypeParameters parses a type parameter list: <T, U extends string>
// Assumes current token is '<', consumes through '>'
func (p *Parser) parseTypeParameters() ([]*TypeParameter, error) {
	if !p.curTokenIs(lexer.LT) {
		return nil, fmt.Errorf("internal error: parseTypeParameters called without '<'")
	}

	var typeParams []*TypeParameter

	// Move to first type parameter
	p.nextToken()

	// Handle empty type parameter list
	if p.curTokenIs(lexer.GT) {
		p.addGrammarErrorWithCode(p.curToken, "TS1098", "Type parameter list cannot be empty.")
		return typeParams, nil
	}

	// Parse first type parameter
	firstParam := p.parseTypeParameter()
	if firstParam == nil {
		return nil, fmt.Errorf("failed to parse type parameter")
	}
	typeParams = append(typeParams, firstParam)

	// Parse remaining type parameters
	for p.peekTokenIs(lexer.COMMA) {
		p.nextToken() // consume comma

		// Check for trailing comma
		if p.peekTokenIs(lexer.GT) {
			break // Trailing comma before closing >
		}

		p.nextToken() // move to next type parameter

		param := p.parseTypeParameter()
		if param == nil {
			return nil, fmt.Errorf("failed to parse type parameter")
		}
		typeParams = append(typeParams, param)
	}

	// Expect closing '>'
	if !p.expectPeek(lexer.GT) {
		return nil, fmt.Errorf("expected '>' after type parameters")
	}

	return typeParams, nil
}

// parseTypeParameter parses a single type parameter: T or T extends string or T = DefaultType or T extends string = DefaultType
func (p *Parser) parseTypeParameter() *TypeParameter {
	isConst, isIn, isOut := false, false, false
	// Type parameter modifiers: `const` (TS 5.0), kept for inference, and the
	// variance annotations `in` / `out`, kept for relating instances. A modifier is only a modifier when the next
	// token is the parameter's name.
	for (p.curTokenIs(lexer.CONST) || p.curTokenIs(lexer.IN) || (p.curTokenIs(lexer.IDENT) && p.curToken.Literal == "out")) &&
		(p.peekTokenIs(lexer.IDENT) || p.peekTokenIs(lexer.IN) || p.peekTokenIs(lexer.CONST) || isContextualKeywordType(p.peekToken.Type)) {
		isConst = isConst || p.curTokenIs(lexer.CONST)
		isIn = isIn || p.curTokenIs(lexer.IN)
		isOut = isOut || p.curTokenIs(lexer.IDENT)
		p.nextToken()
	}

	if !p.curTokenIs(lexer.IDENT) {
		p.addError(p.curToken, "expected type parameter name")
		return nil
	}

	param := &TypeParameter{
		Token:   p.curToken,
		Name:    &Identifier{Token: p.curToken, Value: p.curToken.Literal},
		IsConst: isConst,
		IsIn:    isIn,
		IsOut:   isOut,
	}

	// Check for constraint: T extends SomeType
	if p.peekTokenIs(lexer.EXTENDS) {
		p.nextToken() // consume 'extends'
		p.nextToken() // move to constraint type

		constraint := p.parseTypeExpression()
		if constraint == nil {
			p.addError(p.curToken, "expected type after 'extends'")
			return nil
		}
		param.Constraint = constraint
	}

	// Check for default type: T = DefaultType (can be combined with constraint: T extends string = DefaultType)
	if p.peekTokenIs(lexer.ASSIGN) {
		p.nextToken() // consume '='
		p.nextToken() // move to default type

		defaultType := p.parseTypeExpression()
		if defaultType == nil {
			p.addError(p.curToken, "expected type after '='")
			return nil
		}

		param.DefaultType = defaultType
	}

	return param
}

// tryParseTypeParameters attempts to parse type parameters and returns them if successful
// If parsing fails, it backtracks and returns nil (used for disambiguation)
func (p *Parser) tryParseTypeParameters() []*TypeParameter {
	if !p.peekTokenIs(lexer.LT) {
		return nil // No type parameters
	}

	// Save current state for potential backtracking
	savedCur := p.curToken
	savedPeek := p.peekToken
	savedLexerState := p.l.SaveState()
	savedErrorCount := len(p.errors)

	// Try to parse type parameters
	p.nextToken() // consume '<'
	var typeParams []*TypeParameter
	var err error
	p.speculatively(func() { typeParams, err = p.parseTypeParameters() })

	if err != nil {
		// Backtrack on failure
		p.curToken = savedCur
		p.peekToken = savedPeek
		p.l.RestoreState(savedLexerState)
		// Remove any errors added during failed parse
		if len(p.errors) > savedErrorCount {
			p.errors = p.errors[:savedErrorCount]
		}
		return nil
	}

	return typeParams
}

// parseGenericArrowFunction parses arrow functions that start with type parameters
// Handles syntax like: <T>(x: T) => x or <T, U>(a: T, b: U) => [a, b]
// When the angle brackets turn out not to open type parameters, `<T>expr` is a
// type assertion.
func (p *Parser) parseGenericArrowFunction() Expression {
	if !p.curTokenIs(lexer.LT) {
		p.addError(p.curToken, "internal error: parseGenericArrowFunction called without '<'")
		return nil
	}
	startCur := p.curToken

	if p.jsx {
		// In a JSX file `<` starts JSX unless it reads as a generic arrow's
		// type parameters; there are no `<T>expr` type assertions.
		if p.isJSXGenericArrowStart() {
			if arrow, failed := p.tryParseGenericArrow(false, startCur); arrow != nil || !failed {
				return arrow
			}
		}
		return p.parseJSXElementExpression()
	}

	if arrow, failed := p.tryParseGenericArrow(false, startCur); arrow != nil || !failed {
		return arrow
	}

	p.nextToken() // Move to the asserted type
	var targetType Expression
	if p.curTokenIs(lexer.CONST) && p.peekTokenIs(lexer.GT) {
		// `<const>expr` is the const assertion `expr as const`
		targetType = &Identifier{Token: p.curToken, Value: "const"}
	} else {
		targetType = p.parseTypeExpression()
	}
	if targetType == nil {
		p.addError(p.curToken, "failed to parse type parameters")
		return nil
	}

	if !p.expectPeekGT() {
		return nil
	}

	p.nextToken() // Move to the asserted expression
	assertedExpr := p.parseExpression(PREFIX)
	if assertedExpr == nil {
		return nil
	}

	return &TypeAssertionExpression{
		Token:      &lexer.Token{Type: lexer.AS, Literal: "as", Line: startCur.Line, Column: startCur.Column},
		Expression: assertedExpr,
		TargetType: targetType,
	}
}

// tryParseGenericArrow attempts `<T,...>(params)[: R] => body` with cur at '<'.
// On success it returns the arrow function. On a mismatch the parser state is
// restored and failed is true; failed is false only when a committed parse
// returned nil after reporting an error.
func (p *Parser) tryParseGenericArrow(isAsync bool, start *lexer.Token) (arrow Expression, failed bool) {
	startState := p.l.SaveState()
	startCur := p.curToken
	startPeek := p.peekToken
	startErrors := len(p.errors)

	p.speculating++
	specDone := false
	endSpec := func() {
		if !specDone {
			specDone = true
			p.speculating--
		}
	}
	defer endSpec()

	// Parse type parameters
	typeParams, err := p.parseTypeParameters()
	if err == nil && p.expectPeek(lexer.LPAREN) {
		// Parse regular parameters
		params, restParam, parseErr := p.parseFunctionParameters(false) // No parameter properties in function type parameter lists
		if parseErr == nil {
			// Optional return type annotation
			var returnTypeAnnotation Expression
			if p.peekTokenIs(lexer.COLON) {
				p.nextToken() // consume ':'
				p.nextToken() // move to type
				returnTypeAnnotation = p.parseTypeExpression()
				if returnTypeAnnotation == nil {
					p.addError(p.curToken, "expected return type after ':'")
					return nil, false
				}
			}

			// Expect '=>'
			if p.expectPeek(lexer.ARROW) {
				p.errors = p.errors[:startErrors]
				endSpec()
				return p.parseArrowFunctionBodyAndFinish(start, typeParams, params, restParam, returnTypeAnnotation, isAsync), false
			}
		}
	}

	p.l.RestoreState(startState)
	p.curToken = startCur
	p.peekToken = startPeek
	p.errors = p.errors[:startErrors]
	return nil, true
}

// parseGenericFunctionTypeExpression parses generic function types in type annotation context
// Handles syntax like: <T>(x: T) => T or <T, U>(a: T, b: U) => [T, U]
func (p *Parser) parseGenericFunctionTypeExpression() Expression {
	if !p.curTokenIs(lexer.LT) {
		p.addError(p.curToken, "internal error: parseGenericFunctionTypeExpression called without '<'")
		return nil
	}

	// Parse type parameters
	typeParams, err := p.parseTypeParameters()
	if err != nil {
		p.addError(p.curToken, fmt.Sprintf("failed to parse type parameters: %v", err))
		return nil
	}

	// Expect '(' for parameters
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Parse function type parameters (for type annotations)
	params, restParam, parseErr := p.parseFunctionTypeParameterList()
	genericOptionals := append([]bool(nil), p.funcTypeOptional...)
	genericThis := p.funcTypeThis
	genericNames := p.funcTypeNames
	if parseErr != nil {
		return nil
	}

	// Expect '=>' (no optional return type annotation in type context)
	if !p.expectPeek(lexer.ARROW) {
		return nil
	}

	// Parse return type
	p.nextToken() // move to return type
	returnType := p.parseTypeExpression()
	if returnType == nil {
		p.addError(p.curToken, "expected return type after '=>'")
		return nil
	}

	// Create a FunctionTypeExpression with generics
	funcType := &FunctionTypeExpression{
		Token:          p.curToken, // Should be the '(' token
		TypeParameters: typeParams,
		Parameters:     params,
		OptionalParams: genericOptionals,
		RestParameter:  restParam,
		ParameterNames: genericNames,
		ThisType:       genericThis,
		ReturnType:     returnType,
	}

	return funcType
}

// isValidDestructuringTarget checks if an expression can be used as a destructuring target
// Valid targets: Identifier, ArrayLiteral (for nested array destructuring), ObjectLiteral (for nested object destructuring)
func (p *Parser) isValidDestructuringTarget(expr Expression) bool {
	switch expr.(type) {
	case *Identifier:
		// Simple variable assignment: [a] = [1]
		return true
	case *ArrayLiteral:
		// Nested array destructuring: [a, [b, c]] = [1, [2, 3]]
		return true
	case *ObjectLiteral:
		// Nested object destructuring: {user: {name, age}} = {user: {name: "John", age: 30}}
		return true
	case *UndefinedLiteral:
		// Elision in destructuring: [,] or [[,]]
		return true
	case *MemberExpression:
		// Member access: [obj.prop] = [1] or [obj[key]] = [1]
		return true
	case *IndexExpression:
		// Index access: [arr[0]] = [1]
		return true
	default:
		return false
	}
}

// destructuringPatternLiteral turns a nested pattern that was converted
// together with its default (`{a, ...b} = d` inside a larger pattern) back
// into the literal form an enclosing conversion expects, keeping element
// defaults and the rest element. ok is false for any other expression.
func destructuringPatternLiteral(expr Expression) (pattern, def Expression, ok bool) {
	withDefault := func(tok *lexer.Token, target, def Expression) Expression {
		if def == nil {
			return target
		}
		return &AssignmentExpression{Token: tok, Operator: "=", Left: target, Value: def}
	}
	switch d := expr.(type) {
	case *ObjectDestructuringAssignment:
		lit := &ObjectLiteral{Token: d.Token}
		for _, prop := range d.Properties {
			lit.Properties = append(lit.Properties, &ObjectProperty{Key: prop.Key, Value: withDefault(d.Token, prop.Target, prop.Default)})
		}
		if d.RestProperty != nil {
			lit.Properties = append(lit.Properties, &ObjectProperty{Key: &SpreadElement{Token: d.Token, Argument: d.RestProperty.Target}})
		}
		return lit, d.Value, true
	case *ArrayDestructuringAssignment:
		lit := &ArrayLiteral{Token: d.Token}
		for _, el := range d.Elements {
			switch {
			case el == nil || el.Target == nil:
				lit.Elements = append(lit.Elements, nil)
			case el.IsRest:
				lit.Elements = append(lit.Elements, &SpreadElement{Token: d.Token, Argument: el.Target})
			default:
				lit.Elements = append(lit.Elements, withDefault(d.Token, el.Target, el.Default))
			}
		}
		return lit, d.Value, true
	}
	return nil, nil, false
}

// GetSource returns the source file associated with this parser
func (p *Parser) GetSource() *source.SourceFile {
	return p.source
}

// --- Exception Handling Parsing ---

// parseTryStatement parses a try/catch/finally statement
func (p *Parser) parseTryStatement() *TryStatement {
	stmt := &TryStatement{Token: p.curToken} // 'try' token

	if !p.expectPeek(lexer.LBRACE) {
		return nil // Expected '{' after 'try'
	}

	stmt.Body = p.parseBlockStatement()
	if stmt.Body == nil {
		return nil
	}
	if !p.parseTryClauses(stmt) {
		return nil
	}
	return stmt
}

// parseTryClauses parses the catch and finally clauses of a try statement whose
// block ends at the current token.
func (p *Parser) parseTryClauses(stmt *TryStatement) bool {
	// Optional catch clause
	if p.peekTokenIs(lexer.CATCH) {
		p.nextToken() // consume 'catch'
		stmt.CatchClause = p.parseCatchClause()
		if stmt.CatchClause == nil {
			return false
		}
	}

	// Optional finally clause (Phase 3)
	if p.peekTokenIs(lexer.FINALLY) {
		p.nextToken() // consume 'finally'

		if !p.expectPeek(lexer.LBRACE) {
			if !p.tscDiagnostics {
				p.addError(p.curToken, "expected '{' after 'finally'")
			}
			return false
		}

		stmt.FinallyBlock = p.parseBlockStatement()
		if stmt.FinallyBlock == nil {
			return false
		}
	}

	// Must have either catch or finally
	if stmt.CatchClause == nil && stmt.FinallyBlock == nil {
		if p.canRecover() {
			// tsc: parseExpected(finally) with its own message; the finally
			// block is then missing.
			p.addErrorWithCode(p.peekToken, "TS1472", "'catch' or 'finally' expected.")
			stmt.FinallyBlock = &BlockStatement{Token: p.peekToken, HoistedDeclarations: map[string]Expression{}}
			return true
		}
		p.addError(stmt.Token, "try statement must have a catch clause, finally clause, or both")
		return false
	}

	return true
}

// parseCatchClause parses a catch clause
func (p *Parser) parseCatchClause() *CatchClause {
	clause := &CatchClause{Token: p.curToken} // 'catch' token

	// Optional parameter (ES2019+ allows catch without parameter)
	if p.peekTokenIs(lexer.LPAREN) {
		p.nextToken() // consume '('
		p.nextToken() // move to parameter

		// Parameter can be identifier or destructuring pattern
		// Note: await/yield can be identifiers in non-async/non-generator contexts
		switch p.curToken.Type {
		case lexer.IDENT:
			clause.Parameter = &Identifier{
				Token: p.curToken,
				Value: p.curToken.Literal,
			}
		case lexer.AWAIT:
			// await is valid as catch parameter in non-async context
			if p.inAsyncFunction == 0 {
				clause.Parameter = &Identifier{
					Token: p.curToken,
					Value: p.curToken.Literal,
				}
			} else {
				p.addError(p.curToken, "await is not allowed as catch parameter in async function")
				return nil
			}
		case lexer.YIELD:
			// yield is valid as catch parameter in non-generator context
			if p.inGenerator == 0 {
				clause.Parameter = &Identifier{
					Token: p.curToken,
					Value: p.curToken.Literal,
				}
			} else {
				p.addError(p.curToken, "yield is not allowed as catch parameter in generator function")
				return nil
			}
		case lexer.LBRACKET:
			// Array destructuring: catch ([x, y])
			clause.Parameter = p.parseArrayParameterPattern()
		case lexer.LBRACE:
			// Object destructuring: catch ({message, code})
			clause.Parameter = p.parseObjectParameterPattern()
		default:
			if p.canRecover() && p.reportMissingBindingIdentifier() {
				clause.Parameter = p.missingExpression()
				break
			}
			p.addError(p.curToken, fmt.Sprintf("expected identifier or destructuring pattern for catch parameter, got %s", p.curToken.Type))
			return nil
		}

		// Optional TypeScript type annotation: catch (e: unknown) / catch ({ message }: any).
		// The checker restricts it to 'any' or 'unknown' (TS1196).
		if p.peekTokenIs(lexer.COLON) {
			p.nextToken() // Consume ':'
			p.nextToken() // Move to the start of the type expression
			clause.TypeAnnotation = p.parseTypeExpression()
			if clause.TypeAnnotation == nil {
				return nil
			}
		}

		if !p.expectPeek(lexer.RPAREN) {
			return nil // Expected ')' after catch parameter
		}
	}

	if !p.expectPeek(lexer.LBRACE) {
		return nil // Expected '{' for catch body
	}

	clause.Body = p.parseBlockStatement()
	if clause.Body == nil {
		return nil
	}
	p.checkCatchScope(clause)

	return clause
}

// parseThrowStatement parses a throw statement
func (p *Parser) parseThrowStatement() *ThrowStatement {
	stmt := &ThrowStatement{Token: p.curToken} // 'throw' token
	throwLine := p.curToken.Line

	if p.canRecover() && p.peekToken.Line != throwLine {
		// tsc: the expression is missing (an empty identifier) and the
		// checker reports the line break.
		p.addGrammarErrorWithCode(&lexer.Token{Line: throwLine, Column: stmt.Token.Column + 5, StartPos: stmt.Token.EndPos, EndPos: stmt.Token.EndPos}, "TS1142", "Line break not permitted here.")
		stmt.Value = p.missingExpression()
		return stmt
	}

	// In JavaScript, throw requires an expression on the same line
	if (p.peekTokenIs(lexer.SEMICOLON) || p.peekTokenIs(lexer.EOF)) && !p.canRecover() {
		p.addError(p.curToken, "throw statement requires an expression")
		return nil
	}

	p.nextToken() // move to expression

	// ASI: If there's a line terminator after 'throw', it's a syntax error
	// This is a restricted production - no LineTerminator allowed after throw
	if p.curToken.Line != throwLine {
		p.addError(stmt.Token, "Illegal newline after throw")
		return nil
	}

	stmt.Value = p.parseExpression(LOWEST)
	if stmt.Value == nil {
		return nil
	}

	p.consumeStatementEnd()

	return stmt
}

// parseDebuggerStatement parses a debugger statement (no-op)
func (p *Parser) parseDebuggerStatement() *DebuggerStatement {
	stmt := &DebuggerStatement{Token: p.curToken} // 'debugger' token

	p.consumeStatementEnd()

	return stmt
}

func (p *Parser) tryParseTypeArguments() []Expression {
	// Check if we're currently at '<' or if peek is '<'
	if !p.curTokenIs(lexer.LT) && !p.peekTokenIs(lexer.LT) {
		return nil // No type arguments
	}

	// Save current state for potential backtracking (tokens and lexer)
	savedCur := p.curToken
	savedPeek := p.peekToken
	savedErrorCount := len(p.errors)
	lexerState := p.l.SaveState()

	// If we're not at '<', advance to it
	if !p.curTokenIs(lexer.LT) {
		p.nextToken() // consume current token to get to '<'
	}

	var typeArgs []Expression
	var err error
	p.speculatively(func() { typeArgs, err = p.parseTypeArguments() })

	if err != nil {
		// Backtrack on failure
		p.l.RestoreState(lexerState)
		p.curToken = savedCur
		p.peekToken = savedPeek
		// Remove any errors added during failed parse
		if len(p.errors) > savedErrorCount {
			p.errors = p.errors[:savedErrorCount]
		}
		return nil
	}

	return typeArgs
}

// parseTypeArguments parses a comma-separated list of type arguments: <T, U, V>
func (p *Parser) parseTypeArguments() ([]Expression, error) {
	if !p.curTokenIs(lexer.LT) {
		return nil, fmt.Errorf("internal error: parseTypeArguments called without '<'")
	}

	var typeArgs []Expression

	// Move to first type argument
	p.nextToken()

	// Handle empty type argument list (not typically valid, but graceful handling)
	if p.curTokenIs(lexer.GT) {
		return typeArgs, nil // Empty list
	}

	// Parse first type argument
	firstArg := p.parseTypeExpression()
	if firstArg == nil {
		return nil, fmt.Errorf("failed to parse type argument")
	}
	typeArgs = append(typeArgs, firstArg)

	// Parse remaining type arguments
	for p.peekTokenIs(lexer.COMMA) {
		p.nextToken() // consume comma
		p.nextToken() // move to next type argument

		arg := p.parseTypeExpression()
		if arg == nil {
			return nil, fmt.Errorf("failed to parse type argument")
		}
		typeArgs = append(typeArgs, arg)
	}

	// Expect closing '>' - handle >> and >>> splitting
	if !p.expectPeekGT() {
		return nil, fmt.Errorf("expected '>' after type arguments")
	}

	return typeArgs, nil
}

// looksLikeGenericCall does a simple lookahead to determine if the current '<' token
// is likely the start of a generic call (identifier<Type>) rather than a comparison (a < b)
func (p *Parser) looksLikeGenericCall() bool {
	// We're currently at '<', peek should be the first token after it

	// String literals are valid type arguments (literal types like "x" | "y")
	if p.peekTokenIs(lexer.STRING) {
		return true
	}

	// Number literals can also be type arguments (literal types like 1 | 2 | 3)
	if p.peekTokenIs(lexer.NUMBER) {
		return true
	}

	// Parentheses can start a grouped type or tuple type
	if p.peekTokenIs(lexer.LPAREN) {
		return true
	}

	// Square bracket starts array/tuple type
	if p.peekTokenIs(lexer.LBRACKET) {
		return true
	}

	// Curly brace starts object type
	if p.peekTokenIs(lexer.LBRACE) {
		return true
	}

	// Keywords that can start type expressions
	if p.peekTokenIs(lexer.TYPEOF) || p.peekTokenIs(lexer.KEYOF) ||
		p.peekTokenIs(lexer.VOID) || p.peekTokenIs(lexer.NULL) ||
		p.peekTokenIs(lexer.UNDEFINED) || p.peekTokenIs(lexer.INFER) ||
		p.peekTokenIs(lexer.TRUE) || p.peekTokenIs(lexer.FALSE) {
		return true
	}

	// Identifiers that look like type names
	if p.peekTokenIs(lexer.IDENT) {
		typeName := p.peekToken.Literal

		// Common TypeScript type names (built-in types)
		if typeName == "string" || typeName == "number" || typeName == "boolean" ||
			typeName == "object" || typeName == "any" || typeName == "unknown" ||
			typeName == "void" || typeName == "never" || typeName == "undefined" ||
			typeName == "null" || typeName == "bigint" || typeName == "symbol" {
			return true
		}

		// Type names that start with a capital letter (e.g., Array, Map, Set, custom types)
		if len(typeName) > 0 && typeName[0] >= 'A' && typeName[0] <= 'Z' {
			return true
		}

		// Single-letter type parameters (common: T, U, V, K, V, etc.)
		if len(typeName) == 1 && typeName[0] >= 'A' && typeName[0] <= 'Z' {
			return true
		}

		// Reject lowercase multi-letter identifiers (likely variables in comparisons)
		return false
	}

	return false
}

// parseKeyofTypeExpression parses a keyof type expression like 'keyof T'
func (p *Parser) parseKeyofTypeExpression() Expression {
	kte := &KeyofTypeExpression{
		Token: p.curToken, // The 'keyof' token
	}

	// Move to the type expression after 'keyof'
	p.nextToken()

	// Parse the type that we're getting keys from. A type operator binds
	// tighter than & and |: `keyof T & string` is (keyof T) & string, while
	// `keyof T[]` is keyof (T[]).
	kte.Type = p.parseTypeExpressionRecursive(TYPE_INTERSECTION)
	if kte.Type == nil {
		p.addError(p.curToken, "expected type expression after 'keyof'")
		return nil
	}

	return kte
}

// parseTypeofTypeExpression parses a typeof type expression like 'typeof someVariable'
// or a dotted path like 'typeof M2.Point'.
func (p *Parser) parseTypeofTypeExpression() Expression {
	tte := &TypeofTypeExpression{
		Token: p.curToken, // The 'typeof' token
	}

	p.nextToken()

	var path []string
	if p.curTokenIs(lexer.IMPORT) {
		// typeof import("x").a.b
		imp, ok := p.parseImportTypeExpression().(*ImportTypeExpression)
		if !ok {
			return nil
		}
		tte.Import = imp
		path = []string{}
	} else if !p.curTokenIsIdentLike() && !p.curTokenIs(lexer.THIS) && p.canRecover() && p.isIdentifierNameToken(p.curToken) {
		// tsc's parseEntityName(allowReservedWords): any keyword names it.
		path = []string{p.curToken.Literal}
	} else if !p.curTokenIsIdentLike() && !p.curTokenIs(lexer.THIS) && p.canRecover() {
		// A missing name; the token is left for what follows.
		p.addErrorWithCode(p.curToken, errors.TS1003, "Identifier expected.")
		if !p.stepBackForMissing() {
			return nil
		}
		// The query has no name to resolve: stand in an error type.
		return p.missingExpression()
	} else if !p.curTokenIsIdentLike() && !p.curTokenIs(lexer.THIS) {
		p.addError(p.curToken, "expected identifier after 'typeof'")
		return nil
	} else {
		path = []string{p.curToken.Literal}
	}
	for p.peekTokenIs(lexer.DOT) {
		p.nextToken() // consume '.'
		p.nextToken() // move to next segment
		if !p.curTokenIsIdentLike() && !p.isKeywordThatCanBeIdentifier(p.curToken.Type) {
			if p.tscDiagnostics && p.canRecover() {
				// tsc's parseRightSideOfDot: a missing name.
				p.addErrorWithCode(p.curToken, errors.TS1003, "Identifier expected.")
				p.stepBackForMissing()
				break
			}
			p.addError(p.curToken, fmt.Sprintf("expected identifier after '.' in typeof expression, got %s", p.curToken.Type))
			return nil
		}
		path = append(path, p.curToken.Literal)
	}

	// Type arguments (an instantiation expression in a type query): `typeof f<T>`.
	// They are erased.
	p.splitPeekLess()
	if p.peekTokenIs(lexer.LT) && p.peekToken.Line == p.curToken.Line {
		p.tryParseTypeArguments()
	}

	tte.Path = path
	if tte.Import == nil {
		tte.Identifier = path[0]
	}
	return tte
}

// parseImportTypeExpression parses `import("x")` in a type, with an optional
// import attributes argument (`import("x", { with: { ... } })`), which is
// skipped.
func (p *Parser) parseImportTypeExpression() Expression {
	tok := p.curToken
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}
	if !p.expectPeek(lexer.STRING) {
		return nil
	}
	ite := &ImportTypeExpression{Token: tok, Specifier: p.curToken.Literal, Source: &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}}
	if p.peekTokenIs(lexer.COMMA) {
		p.nextToken() // ','
		depth := 0
		for !p.peekTokenIs(lexer.EOF) && !(depth == 0 && p.peekTokenIs(lexer.RPAREN)) {
			p.nextToken()
			if p.curToken.Type == lexer.STRING && p.curToken.Literal == "resolution-mode" && p.peekTokenIs(lexer.COLON) {
				p.nextToken() // ':'
				if p.peekTokenIs(lexer.STRING) {
					p.nextToken()
					ite.ResolutionMode = p.curToken.Literal
				}
				continue
			}
			switch p.curToken.Type {
			case lexer.LBRACE, lexer.LPAREN, lexer.LBRACKET:
				depth++
			case lexer.RBRACE, lexer.RPAREN, lexer.RBRACKET:
				depth--
			}
		}
	}
	if !p.expectPeek(lexer.RPAREN) {
		return nil
	}
	return ite
}

// parseInferTypeExpression parses an infer type expression like 'infer R'
func (p *Parser) parseInferTypeExpression() Expression {
	ite := &InferTypeExpression{
		Token: p.curToken, // The 'infer' token
	}

	// Move to the type parameter name after 'infer'
	p.nextToken()

	// The next token should be an identifier (the type parameter name)
	if p.curToken.Type != lexer.IDENT {
		p.addError(p.curToken, "expected identifier after 'infer'")
		return nil
	}

	ite.TypeParameter = p.curToken.Literal

	// `infer U extends C`: tsc takes the constraint when in the extends clause of
	// a conditional, and elsewhere only if it is not followed by '?'.
	if p.peekTokenIs(lexer.EXTENDS) {
		savedCur, savedPeek := p.curToken, p.peekToken
		savedState := p.l.SaveState()
		savedErrs := len(p.errors)
		p.nextToken() // 'extends'
		p.nextToken() // first token of the constraint
		savedDisallow := p.disallowCondType
		p.disallowCondType = true
		var constraint Expression
		p.speculatively(func() { constraint = p.parseTypeExpressionRecursive(TYPE_CONDITIONAL) })
		p.disallowCondType = savedDisallow
		if constraint != nil && len(p.errors) == savedErrs && (p.disallowCondType || !p.peekTokenIs(lexer.QUESTION)) {
			ite.Constraint = constraint
		} else {
			p.curToken, p.peekToken = savedCur, savedPeek
			p.l.RestoreState(savedState)
			if len(p.errors) > savedErrs {
				p.errors = p.errors[:savedErrs]
			}
		}
	}

	return ite
}

// parseTemplateLiteralType parses template literal types like `Hello ${T}!`
func (p *Parser) parseTemplateLiteralType() Expression {
	tlte := &TemplateLiteralTypeExpression{Token: p.curToken} // TEMPLATE_START token
	tlte.Parts = []Node{}

	// Consume the opening backtick
	p.nextToken()

	// Always start with a string part (can be empty)
	expectingString := true

	for !p.curTokenIs(lexer.TEMPLATE_END) && !p.curTokenIs(lexer.EOF) {
		if p.curTokenIs(lexer.TEMPLATE_STRING) {
			if !expectingString {
				p.addError(p.curToken, "unexpected string in template literal type")
				return nil
			}
			// String part of the template (include both cooked and raw values)
			stringPart := &TemplateStringPart{
				Value:             p.curToken.Literal,
				Raw:               p.curToken.RawLiteral,
				CookedIsUndefined: p.curToken.CookedIsUndefined,
			}
			tlte.Parts = append(tlte.Parts, stringPart)
			expectingString = false
			p.nextToken()
		} else if p.curTokenIs(lexer.TEMPLATE_INTERPOLATION) {
			// If we were expecting a string but got interpolation, add empty string
			if expectingString {
				emptyString := &TemplateStringPart{Value: "", Raw: "", CookedIsUndefined: false}
				tlte.Parts = append(tlte.Parts, emptyString)
			}

			p.nextToken() // Move past ${

			// Parse the TYPE expression inside the interpolation (not value expression!)
			typeExpr := p.parseTypeExpression()
			if typeExpr == nil {
				p.addError(p.curToken, "failed to parse type expression in template literal type interpolation")
				return nil
			}
			tlte.Parts = append(tlte.Parts, typeExpr)

			// Expect closing brace }
			if !p.expectPeek(lexer.RBRACE) {
				p.addError(p.curToken, "expected '}' to close template literal type interpolation")
				return nil
			}
			p.nextToken()          // Move past }
			expectingString = true // After type expression, we expect a string
		} else {
			// Unexpected token
			p.addError(p.curToken, fmt.Sprintf("unexpected token in template literal type: %s", p.curToken.Type))
			return nil
		}
	}

	if !p.curTokenIs(lexer.TEMPLATE_END) {
		p.addError(p.curToken, "unterminated template literal type, expected closing backtick")
		return nil
	}

	// If we were expecting a string at the end, add empty string
	if expectingString {
		emptyString := &TemplateStringPart{Value: "", Raw: "", CookedIsUndefined: false}
		tlte.Parts = append(tlte.Parts, emptyString)
	}

	// Don't consume the closing backtick here - let the caller handle it
	return tlte
}

// parseTypePredicateExpression parses a type predicate like 'x is string'
func (p *Parser) parseTypePredicateExpression(left Expression) Expression {
	// left should be an identifier representing the parameter
	param, ok := left.(*Identifier)
	if te, isThis := left.(*ThisExpression); isThis {
		// `this is T`
		param, ok = &Identifier{Token: te.Token, Value: "this"}, true
	}
	if !ok {
		p.addError(p.curToken, "type predicate parameter must be an identifier")
		return nil
	}

	tpe := &TypePredicateExpression{
		Token:     p.curToken, // The 'is' token
		Parameter: param,
	}

	// Move to the type expression after 'is'
	p.nextToken()

	// Parse the type that we're checking for
	tpe.Type = p.parseTypeExpression()
	if tpe.Type == nil {
		p.addError(p.curToken, "expected type expression after 'is' in type predicate")
		return nil
	}

	return tpe
}

// parseGenericCallOrComparison handles the ambiguity between generic calls (func<T>()) and comparisons (a < b)
func (p *Parser) parseGenericCallOrComparison(left Expression) Expression {
	// Try generic call parsing if left is an identifier or member expression
	// This handles both foo<T>() and obj.method<T>() patterns
	_, isIdent := left.(*Identifier)
	_, isMember := left.(*MemberExpression)
	_, isIndex := left.(*IndexExpression)
	_, isNumberLit := left.(*NumberLiteral)
	_, isStringLit := left.(*StringLiteral)
	_, isAssign := left.(*AssignmentExpression)
	_, isInfix := left.(*InfixExpression)
	_ = isIdent
	_ = isMember
	_ = isIndex
	if !isNumberLit && !isStringLit && !isAssign && !isInfix {
		// Check if this looks like a generic call by doing a simple lookahead
		// We need to look for pattern: callee < TypeExpr > (
		if p.looksLikeGenericCall() {
			// Save current state for potential backtracking (tokens and lexer)
			savedCur := p.curToken
			savedPeek := p.peekToken
			savedErrorCount := len(p.errors)
			lexerState := p.l.SaveState()

			// Try to parse type arguments (current token is '<')
			var typeArgs []Expression
			var err error
			p.speculatively(func() { typeArgs, err = p.parseTypeArguments() })
			if err == nil && typeArgs != nil && p.peekTokenIs(lexer.LPAREN) {
				// Success! This is a generic call: callee<types>(args)
				p.nextToken() // consume '('
				callExpr := &CallExpression{
					Token:         p.curToken, // The '(' token
					Function:      left,       // Can be Identifier or MemberExpression
					TypeArguments: typeArgs,
				}
				callExpr.Arguments = p.parseExpressionList(lexer.RPAREN)
				return callExpr
			} else {
				// Failed to parse as generic call, backtrack lexer and tokens, then parse as comparison
				p.l.RestoreState(lexerState)
				p.curToken = savedCur
				p.peekToken = savedPeek
				// Remove any errors added during failed parse
				if len(p.errors) > savedErrorCount {
					p.errors = p.errors[:savedErrorCount]
				}
			}
		}

		// Tagged templates may also carry erased type arguments: tag<T> `...`.
		savedCur := p.curToken
		savedPeek := p.peekToken
		savedErrorCount := len(p.errors)
		lexerState := p.l.SaveState()

		var tagArgs []Expression
		var tagErr error
		p.speculatively(func() { tagArgs, tagErr = p.parseTypeArguments() })
		// Type arguments with no call - a tagged template or an instantiation
		// expression (`f<number>`): erased, only the callee remains.
		if tagErr == nil && len(tagArgs) > 0 && p.peekTokenIs(lexer.LPAREN) && p.inHeritage == 0 {
			// A generic call the lookahead above did not take for one
			// (`createCallerFactory<$Root>()`): type arguments then '(' are
			// a call, as tsc parses them.
			p.nextToken() // consume '('
			callExpr := &CallExpression{Token: p.curToken, Function: left, TypeArguments: tagArgs}
			callExpr.Arguments = p.parseExpressionList(lexer.RPAREN)
			return callExpr
		}
		if tagErr == nil && len(tagArgs) > 0 && (p.peekTokenIs(lexer.TEMPLATE_START) || p.canFollowTypeArgumentsInExpression()) {
			if p.inHeritage > 0 {
				// `extends React.Component<P>`: the checker needs them.
				p.heritageTypeArgs = tagArgs
			} else if p.peekTokenIs(lexer.TEMPLATE_START) {
				p.tagTypeArgs = typeArgsOf{left, tagArgs}
			} else if p.tscDiagnostics && p.peekTokenIs(lexer.DOT) {
				// tsc's parsePropertyAccessExpressionRest
				p.addErrorWithCode(savedCur, "TS1477", "An instantiation expression cannot be followed by a property access.")
			}
			return left
		}

		p.l.RestoreState(lexerState)
		p.curToken = savedCur
		p.peekToken = savedPeek
		if len(p.errors) > savedErrorCount {
			p.errors = p.errors[:savedErrorCount]
		}
	}

	// Fall back to regular infix expression (comparison)
	return p.parseInfixExpression(left)
}

// isMappedTypePattern looks ahead to determine if we're parsing a mapped type vs index signature
// Mapped type: [P in K] vs Index signature: [key: string]
// We use a simple temporary parser approach
func (p *Parser) isMappedTypePattern() bool {
	debugPrint("isMappedTypePattern: starting check from cur=%s, peek=%s", p.curToken.Literal, p.peekToken.Literal)

	// Simple logic: if we see '[' followed eventually by 'in', it's a mapped type
	// We'll create a temporary lexer instance to check without affecting our state

	// Save complete lexer state
	savedState := p.l.SaveState()

	// Skip optional modifiers and look for [ IDENT in pattern
	found := false

	// Start from peekToken position
	token := *p.peekToken
	tokenCount := 0

	// Skip readonly/+/- modifiers
	for token.Type == lexer.READONLY || token.Type == lexer.PLUS || token.Type == lexer.MINUS {
		token = p.l.NextToken()
		tokenCount++
		if tokenCount > 10 { // Safety limit
			break
		}
	}

	// Expect '['
	if token.Type == lexer.LBRACKET {
		token = p.l.NextToken() // Get identifier
		tokenCount++

		// Expect identifier
		if token.Type == lexer.IDENT {
			token = p.l.NextToken() // Check for 'in'
			_ = tokenCount          // Used above for safety limit

			// Check for 'in' - this distinguishes mapped types from index signatures
			if token.Type == lexer.IN {
				found = true
			}
		}
	}

	// Restore complete lexer state
	p.l.RestoreState(savedState)

	debugPrint("isMappedTypePattern: result=%t", found)
	return found
}

// parseMappedTypeExpression parses mapped types like { [P in K]: T } or { readonly [P in keyof T]?: T[P] }
func (p *Parser) parseMappedTypeExpression(startToken *lexer.Token) Expression {
	debugPrint("=== STARTING MAPPED TYPE PARSING ===")
	debugPrint("startToken: %s, cur: %s, peek: %s", startToken.Literal, p.curToken.Literal, p.peekToken.Literal)

	mappedType := &MappedTypeExpression{
		Token: startToken, // The '{' token
	}

	p.nextToken() // Move past '{'
	debugPrint("After moving past '{': cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)

	// Parse optional readonly modifier at the beginning
	if p.curTokenIs(lexer.PLUS) && p.peekTokenIs(lexer.READONLY) {
		mappedType.ReadonlyModifier = "+"
		p.nextToken() // Move to 'readonly'
		p.nextToken() // Move past 'readonly'
	} else if p.curTokenIs(lexer.MINUS) && p.peekTokenIs(lexer.READONLY) {
		mappedType.ReadonlyModifier = "-"
		p.nextToken() // Move to 'readonly'
		p.nextToken() // Move past 'readonly'
	} else if p.curTokenIs(lexer.READONLY) {
		mappedType.ReadonlyModifier = "+"
		p.nextToken() // Move past 'readonly'
	}

	// Expect '['
	if !p.curTokenIs(lexer.LBRACKET) {
		p.addError(p.curToken, "expected '[' in mapped type")
		return nil
	}

	// Expect type parameter (P in [P in K])
	if !p.expectPeek(lexer.IDENT) {
		return nil
	}
	mappedType.TypeParameter = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	debugPrint("Parsed type parameter: %s, cur: %s, peek: %s", mappedType.TypeParameter.Value, p.curToken.Literal, p.peekToken.Literal)

	// Expect 'in'
	if !p.expectPeek(lexer.IN) {
		return nil
	}
	debugPrint("Found 'in', cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)

	// Parse constraint type (K in [P in K])
	p.nextToken() // Move to start of constraint type
	debugPrint("About to parse constraint type, cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)

	// Debug: check what token we're at
	if p.curToken.Type == lexer.EOF {
		p.addError(p.curToken, "unexpected EOF while parsing mapped type constraint")
		return nil
	}

	mappedType.ConstraintType = p.parseTypeExpression()
	if mappedType.ConstraintType == nil {
		return nil
	}
	debugPrint("Parsed constraint type, cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)

	// Key remapping: [P in K as N]
	if p.peekTokenIs(lexer.AS) {
		p.nextToken() // 'as'
		p.nextToken() // first token of the name type
		mappedType.NameType = p.parseTypeExpression()
		if mappedType.NameType == nil {
			return nil
		}
	}

	// After parseTypeExpression, we should be positioned at the last token of the constraint
	// and peeking at ']'
	if !p.expectPeek(lexer.RBRACKET) {
		return nil
	}
	debugPrint("Found ']', cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)
	// Now: cur=']', peek=next token (could be '?', ':', etc.)

	// Parse optional '?' modifier
	if p.peekTokenIs(lexer.QUESTION) {
		mappedType.OptionalModifier = "+"
		p.nextToken() // Now: cur='?', peek=':'
		debugPrint("Found '?', cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)
	} else if p.peekTokenIs(lexer.MINUS) {
		// Check if it's -?
		if p.peekTokenIs2(lexer.QUESTION) {
			mappedType.OptionalModifier = "-"
			p.nextToken() // Move to '-'
			p.nextToken() // Move to '?'
			debugPrint("Found '-?', cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)
		}
	} else if p.peekTokenIs(lexer.PLUS) {
		// Check if it's +?
		if p.peekTokenIs2(lexer.QUESTION) {
			mappedType.OptionalModifier = "+"
			p.nextToken() // Move to '+'
			p.nextToken() // Move to '?'
			debugPrint("Found '+?', cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)
		}
	}

	// Now we should be peeking at ':' (or cur=? and peek=:)
	debugPrint("About to expect ':', cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)
	if !p.expectPeek(lexer.COLON) {
		return nil
	}
	debugPrint("Found ':', cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)
	// Now: cur=':', peek=value type start

	// Parse value type
	p.nextToken() // Move to start of value type
	debugPrint("About to parse value type, cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)
	mappedType.ValueType = p.parseTypeExpression()
	if mappedType.ValueType == nil {
		return nil
	}
	debugPrint("Parsed value type, cur: %s, peek: %s", p.curToken.Literal, p.peekToken.Literal)

	if p.peekTokenIs(lexer.SEMICOLON) || p.peekTokenIs(lexer.COMMA) {
		p.nextToken()
	}

	// Expect '}'
	if !p.expectPeek(lexer.RBRACE) {
		return nil
	}

	return mappedType
}

// ----------------------------------------------------------------------------
// Module System: Import/Export Parsing Methods
// ----------------------------------------------------------------------------
// parseImportDeclaration parses various import statement forms:
// import defaultImport from "module"
// import * as name from "module"
// import { export1, export2 } from "module"
// import { export1 as alias1 } from "module"
// import defaultImport, { export1, export2 } from "module"
// import defaultImport, * as name from "module"
// isImportEquals reports whether the `import` at curToken starts an
// import-equals declaration: `import x =` or `import type x =`.
func (p *Parser) isImportEquals() bool {
	if p.peekTokenIs(lexer.TYPE) {
		next := p.lookAhead(1)
		return (next.Type == lexer.IDENT || p.isKeywordThatCanBeIdentifier(next.Type)) && next.Type != lexer.FROM && p.lookAhead(2).Type == lexer.ASSIGN
	}
	return (p.peekTokenIs(lexer.IDENT) || p.isKeywordThatCanBeIdentifier(p.peekToken.Type)) && p.peekTokenIs2(lexer.ASSIGN)
}

// parseImportEqualsDeclaration parses `import x = require("m");` or
// `import x = N.M;` (curToken is 'import').
func (p *Parser) parseImportEqualsDeclaration(exported bool) *ImportEqualsDeclaration {
	decl := &ImportEqualsDeclaration{Token: p.curToken, IsExported: exported}
	p.nextToken()
	if p.curTokenIs(lexer.TYPE) && !p.peekTokenIs(lexer.ASSIGN) {
		decl.IsTypeOnly = true
		p.nextToken()
	}
	decl.Name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	if !p.expectPeek(lexer.ASSIGN) {
		return nil
	}
	p.nextToken()
	if p.curTokenIs(lexer.IDENT) && p.curToken.Literal == "require" && p.peekTokenIs(lexer.LPAREN) {
		p.nextToken() // '('
		if !p.expectPeek(lexer.STRING) {
			return nil
		}
		decl.Require = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
		if !p.expectPeek(lexer.RPAREN) {
			return nil
		}
	} else {
		if !p.curTokenIsIdentLike() && !p.isKeywordThatCanBeIdentifier(p.curToken.Type) {
			p.addError(p.curToken, "Identifier expected.")
			return nil
		}
		var entity Expression = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		for p.peekTokenIs(lexer.DOT) {
			dot := p.peekToken
			p.nextToken()
			p.nextToken()
			if !p.isIdentifierNameToken(p.curToken) {
				p.addError(p.curToken, "Identifier expected.")
				return nil
			}
			entity = &MemberExpression{Token: dot, Object: entity, Property: &Identifier{Token: p.curToken, Value: p.curToken.Literal}}
		}
		decl.Entity = entity
	}
	if p.peekTokenIs(lexer.SEMICOLON) {
		p.nextToken()
	}
	return decl
}

func (p *Parser) parseImportDeclaration() *ImportDeclaration {
	stmt := &ImportDeclaration{Token: p.curToken}

	// Move to the next token to see what kind of import this is
	p.nextToken()
	stmt.ClauseToken = p.curToken

	// Check for type-only import: import type { ... } from "module".
	// `type` directly followed by `from` or `,` is a default binding named "type".
	if p.curToken.Type == lexer.TYPE && p.peekToken.Type != lexer.FROM && p.peekToken.Type != lexer.COMMA {
		stmt.IsTypeOnly = true
		p.nextToken() // consume 'type' keyword
	}

	// Check for deferred namespace import: import defer * as ns from "module"
	// Note: defer is a contextual keyword - only treated as keyword if followed by *
	// If followed by anything else (e.g., 'from'), defer is an identifier (default binding name)
	if p.curToken.Type == lexer.IDENT && p.curToken.Literal == "defer" && (p.peekToken.Type == lexer.ASTERISK || p.tscDeferPhaseClause()) {
		stmt.IsDeferred = true
		p.nextToken() // consume 'defer', now on '*'
	}

	// Source phase import: import source x from "module". `source` is
	// contextual: `import source from "m"` is a default import named source,
	// while `import source from from "m"` binds `from` in the source phase.
	if !stmt.IsTypeOnly && !stmt.IsDeferred && p.curToken.Type == lexer.IDENT && p.curToken.Literal == "source" &&
		isImportBindingName(p.peekToken.Type) && (p.peekToken.Type != lexer.FROM || p.peekTokenIs2(lexer.FROM)) {
		stmt.IsSource = true
		p.nextToken() // consume 'source', now on the binding
		stmt.Specifiers = []ImportSpecifier{&ImportDefaultSpecifier{
			Token: p.curToken,
			Local: &Identifier{Token: p.curToken, Value: p.curToken.Literal},
		}}
		if !p.expectPeek(lexer.FROM) || !p.expectPeek(lexer.STRING) {
			return nil
		}
		stmt.Source = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
		if p.peekToken.Type == lexer.SEMICOLON {
			p.nextToken()
		}
		return stmt
	}

	// Check for bare import: import "module-name"
	if p.curToken.Type == lexer.STRING {
		// This is a bare import with no specifiers
		stmt.Source = &StringLiteral{
			Token: p.curToken,
			Value: p.curToken.Literal,
		}
		stmt.Specifiers = []ImportSpecifier{} // Empty specifiers for bare import

		// Parse import attributes for bare imports too
		if p.peekToken.Type == lexer.WITH {
			stmt.AttributesToken = p.peekToken
			p.nextToken() // consume source string
			p.nextToken() // consume 'with'

			// parseImportAttributes expects current token to be before '{'
			stmt.Attributes = p.parseImportAttributes()
			if stmt.Attributes == nil {
				return nil
			}
		}

		// Optional semicolon
		if p.peekToken.Type == lexer.SEMICOLON {
			p.nextToken()
		}
		return stmt
	}

	// Parse import specifiers for non-bare imports
	var specifiers []ImportSpecifier

	// Check for different import patterns
	if isImportBindingName(p.curToken.Type) {
		// Default import: import defaultName from "module"
		// Or mixed: import defaultName, { named } from "module"
		// Or mixed: import defaultName, * as name from "module"
		defaultSpec := &ImportDefaultSpecifier{
			Token: p.curToken,
			Local: &Identifier{Token: p.curToken, Value: p.curToken.Literal},
		}
		specifiers = append(specifiers, defaultSpec)

		// Check for comma (mixed imports)
		if p.peekToken.Type == lexer.COMMA {
			p.nextToken() // consume identifier
			p.nextToken() // consume comma

			// Parse additional specifiers after comma
			additionalSpecs := p.parseImportSpecifierList()
			if additionalSpecs == nil {
				return nil
			}
			specifiers = append(specifiers, additionalSpecs...)
		}
	} else {
		// Parse non-default imports: { named }, * as namespace
		additionalSpecs := p.parseImportSpecifierList()
		if additionalSpecs == nil {
			return nil
		}
		specifiers = append(specifiers, additionalSpecs...)
	}

	stmt.Specifiers = specifiers

	// Expect 'from' keyword
	if !p.expectPeek(lexer.FROM) {
		return nil
	}

	// Parse source string
	if !p.expectPeek(lexer.STRING) {
		return nil
	}

	stmt.Source = &StringLiteral{
		Token: p.curToken,
		Value: p.curToken.Literal,
	}

	// Parse import attributes (import assertions): with { type: "json" }
	if p.peekToken.Type == lexer.WITH {
		stmt.AttributesToken = p.peekToken
		p.nextToken() // consume source string
		p.nextToken() // consume 'with'

		// parseImportAttributes expects current token to be before '{'
		stmt.Attributes = p.parseImportAttributes()
		if stmt.Attributes == nil {
			return nil
		}
	}

	// Optional semicolon
	if p.peekToken.Type == lexer.SEMICOLON {
		p.nextToken()
	}

	return stmt
}

// parseImportAttributes parses import attributes: { type: "json", ... }
// Called after consuming 'with', current token should be '{'
func (p *Parser) parseImportAttributes() map[string]string {
	attributes := make(map[string]string)

	// Verify current token is '{'
	if p.curToken.Type != lexer.LBRACE {
		if p.tscDiagnostics && p.canRecover() {
			// parseExpected('{'): the attributes are missing, the import stays.
			p.addErrorWithCode(p.curToken, errors.TS1005, "'{' expected.")
			p.stepBackForMissing()
			return attributes
		}
		p.addError(p.curToken, fmt.Sprintf("Expected '{' to start import attributes, got %s", p.curToken.Type))
		return nil
	}

	// Move to first key or '}'
	p.nextToken()

	for p.curToken.Type != lexer.RBRACE {
		// Parse key (must be identifier, string, or certain keywords like 'type')
		// AttributeKey is an IdentifierName (reserved words included) or a
		// string literal.
		var key string
		if p.curToken.Type == lexer.STRING || p.isIdentifierNameToken(p.curToken) {
			key = p.curToken.Literal
		} else if p.curTokenIs(lexer.EOF) && p.tscDiagnostics && p.canRecover() {
			p.addErrorWithCode(p.curToken, errors.TS1005, "'}' expected.")
			p.stepBackForMissing()
			return attributes
		} else {
			p.addError(p.curToken, fmt.Sprintf("Expected identifier or string for import attribute key, got %s", p.curToken.Type))
			return nil
		}
		if _, dup := attributes[key]; dup {
			p.addError(p.curToken, fmt.Sprintf("SyntaxError: Duplicate import attribute key '%s'", key))
			return nil
		}

		// Expect colon
		if !p.expectPeek(lexer.COLON) {
			return nil
		}

		// Parse value (must be string literal)
		if !p.expectPeek(lexer.STRING) {
			p.addError(p.curToken, "Import attribute value must be a string literal")
			return nil
		}
		value := p.curToken.Literal

		attributes[key] = value

		// Check for comma or closing brace
		if p.peekToken.Type == lexer.COMMA {
			p.nextToken() // consume value
			p.nextToken() // consume comma
		} else if p.peekToken.Type == lexer.RBRACE {
			p.nextToken() // consume value
			break
		} else {
			p.addError(p.peekToken, fmt.Sprintf("Expected ',' or '}' in import attributes, got %s", p.peekToken.Type))
			return nil
		}
	}

	if p.curToken.Type != lexer.RBRACE {
		p.addError(p.curToken, "Expected '}' to close import attributes")
		return nil
	}

	return attributes
}

// parseImportSpecifierList parses { name1, name2 as alias } or * as namespace
func (p *Parser) parseImportSpecifierList() []ImportSpecifier {
	var specs []ImportSpecifier

	if p.curToken.Type == lexer.ASTERISK {
		// Namespace import: * as name
		if !p.expectPeek(lexer.AS) {
			return nil
		}
		if !isImportBindingName(p.peekToken.Type) {
			p.peekError(lexer.IDENT)
			return nil
		}
		p.nextToken()

		namespaceSpec := &ImportNamespaceSpecifier{
			Token: p.curToken,
			Local: &Identifier{Token: p.curToken, Value: p.curToken.Literal},
		}
		specs = append(specs, namespaceSpec)

	} else if p.curToken.Type == lexer.LBRACE {
		// Named imports: { name1, name2 as alias, "string name" as alias, default as alias }
		p.nextToken() // consume '{'

		// Empty named import list: import {} from 'module' - valid per spec,
		// equivalent to importing the module for its side effects only. Must
		// return a non-nil (but empty) slice: the caller treats a nil return
		// from this function as "parse failed" and aborts the whole import
		// declaration, but `specs` here is nil (Go zero value, never
		// appended to) rather than a deliberate failure signal.
		if p.curToken.Type == lexer.RBRACE {
			return []ImportSpecifier{}
		}

		for {
			var imported *Identifier
			var importedToken *lexer.Token

			// Check for type-only import: { type name }. Per TS's
			// disambiguation rule, a leading 'type' is the type-only
			// modifier only when followed by another binding name - not
			// when followed by 'as' (`{ type as alias }` imports the
			// binding literally named "type", aliased to "alias" - 'type'
			// itself is the imported name here, not a modifier; a distinct
			// type-only import of it would need `{ type type as alias }`)
			// or by ',' / '}' (`{ type }` imports the binding named
			// "type" under its own name). Unconditionally consuming 'type'
			// here used to make `{ type as osType }` (e.g. chokidar's
			// `import { type as osType } from 'node:os'`) fail to parse,
			// since 'as' isn't a valid binding name to land on afterward.
			isTypeOnlySpecifier := false
			if p.curToken.Type == lexer.TYPE && (isImportBindingName(p.peekToken.Type) && p.peekToken.Type != lexer.AS || p.peekToken.Type == lexer.STRING) {
				isTypeOnlySpecifier = true
				p.nextToken() // consume 'type'
			}

			// Handle different import name patterns
			if isImportBindingName(p.curToken.Type) {
				// Regular identifier, or a contextual keyword used as a binding
				// name (e.g. `{ from }`, `{ async as fn }`).
				imported = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
				importedToken = p.curToken
			} else if p.curToken.Type == lexer.STRING {
				// String named import: { "string name" as alias }
				imported = &Identifier{
					Token: p.curToken,
					Value: p.curToken.Literal, // Keep the quoted string
				}
				importedToken = p.curToken
			} else if p.curToken.Type == lexer.DEFAULT {
				// Default as alias: { default as alias }
				imported = &Identifier{Token: p.curToken, Value: "default"}
				importedToken = p.curToken
			} else if p.isIdentifierNameToken(p.curToken) && p.peekToken.Type == lexer.AS {
				// Any other IdentifierName, reserved words included, can name
				// the export as long as it is renamed: { if as if_ }
				imported = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
				importedToken = p.curToken
			} else {
				// Expected identifier, string, or default
				p.addError(p.curToken, "Expected identifier, string literal, or 'default' in import specifier")
				return nil
			}

			local := imported // Default: same as imported name

			// Check for 'as' alias
			if p.peekToken.Type == lexer.AS {
				p.nextToken() // consume imported name/string/default
				p.nextToken() // consume 'as'

				if !isImportBindingName(p.curToken.Type) {
					// curToken (not peekToken) is the offending token here: the
					// two nextToken() calls above already moved past 'as' onto it.
					p.addErrorWithCode(p.curToken, errors.TS1003, "Identifier expected.")
					return nil
				}
				local = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
			} else if p.curToken.Type == lexer.STRING {
				// String names MUST have an alias
				p.addError(p.curToken, "String-named imports must use 'as' to provide an alias")
				return nil
			} else if p.curToken.Type == lexer.DEFAULT {
				// Default imports without alias need special handling
				// This should be allowed: { default } (imports as 'default')
				// But commonly you'd use: { default as something }
			}

			namedSpec := &ImportNamedSpecifier{
				Token:      importedToken,
				Imported:   imported,
				Local:      local,
				IsTypeOnly: isTypeOnlySpecifier,
			}
			specs = append(specs, namedSpec)

			// Check for more specifiers
			if p.peekToken.Type != lexer.COMMA {
				break
			}
			p.nextToken() // consume current identifier/alias
			p.nextToken() // consume comma

			// Check for trailing comma: { x, }
			if p.curToken.Type == lexer.RBRACE {
				// Trailing comma allowed, we're already at RBRACE
				// Don't call expectPeek since we're already there
				return specs
			}

			// Next specifier should be an identifier, contextual keyword, string,
			// 'default', or 'type'.
			if !isImportBindingName(p.curToken.Type) && p.curToken.Type != lexer.STRING &&
				p.curToken.Type != lexer.DEFAULT && !p.isIdentifierNameToken(p.curToken) {
				p.addError(p.curToken, "Expected identifier, string literal, 'default', or 'type' in import specifier")
				return nil
			}
		}

		// Expect closing brace
		if !p.expectPeek(lexer.RBRACE) {
			return nil
		}
	} else {
		// Without this, an unexpected token here returned nil with no error
		// recorded, and the caller's nil *ImportDeclaration reached the
		// module loader as a non-nil Statement and dereferenced.
		p.addError(p.curToken, "Expected '{', '*', or an identifier after 'import'")
		return nil
	}

	return specs
}

// isImportBindingName reports whether a token can name an import binding.
// Contextual keywords (`from`, `type`, `satisfies`, `async`, `get`, `set`,
// `of`, `as`, `static`, `readonly`, `override`, `abstract`, `undefined`, `is`)
// are plain identifiers in this position: `import from from "m"` binds the
// default export as `from`, and likewise for the others.
func isImportBindingName(t lexer.TokenType) bool {
	return t == lexer.IDENT || isContextualKeywordType(t)
}

// parseExportDeclaration parses various export statement forms:
// export const x = 1;
// export function foo() {}
// export { name1, name2 };
// export { name1 as alias };
// export { name1 } from "module";
// export default expression;
// export * from "module";
// export * as name from "module";
func (p *Parser) parseExportDeclaration() Statement {
	exportToken := p.curToken

	// Move to the next token to see what kind of export this is
	p.nextToken()

	// Check for duplicate 'export' modifier (TS1030)
	if p.curTokenIs(lexer.EXPORT) {
		p.addGrammarErrorWithCode(p.curToken, "TS1030", "'export' modifier already seen.")
		p.nextToken() // consume the duplicate export
	}

	// tsc parses `export using` / `export await using` and its checker
	// rejects the modifier.
	if p.tscDiagnostics && p.canRecover() && (p.curToken.Literal == "using" || p.curTokenIs(lexer.AWAIT)) && p.tscIsDeclaration() {
		return p.parseModifiedUsing(exportToken)
	}

	// Check for type-only export: export type { ... } from "module" or export type * from "module"
	// But distinguish from type alias: export type TypeAlias = ...
	isTypeOnly := false
	if p.curToken.Type == lexer.TYPE {
		// Look ahead to see if this is a re-export or type alias
		if p.peekTokenIs(lexer.LBRACE) || p.peekTokenIs(lexer.ASTERISK) {
			// This is a re-export: export type { ... } or export type * from "module"
			isTypeOnly = true
			p.nextToken() // consume 'type' keyword
		}
		// If peek is not '{' or '*', this is a type alias declaration, so don't consume 'type'
		// Let it fall through to the case statement which will handle lexer.TYPE
	}

	if p.curTokenIs(lexer.AS) && p.peekTokenIs(lexer.IDENT) && p.peekToken.Literal == "namespace" {
		// export as namespace Lib; (a UMD global, declared by a declaration
		// file for script use). It declares nothing a module sees.
		p.nextToken() // 'namespace'
		if !p.expectPeek(lexer.IDENT) {
			return nil
		}
		name := &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken()
		}
		return &EmptyStatement{Token: exportToken, UMDName: name}
	}

	if p.curTokenIs(lexer.IMPORT) && p.isImportEquals() {
		// export import X = N.M; / export import x = require("m");
		if decl := p.parseImportEqualsDeclaration(true); decl != nil {
			return decl
		}
		return nil
	}

	switch p.curToken.Type {
	case lexer.DEFAULT:
		if p.peekTokenIs(lexer.INTERFACE) {
			// export default interface I {}
			p.nextToken() // 'interface'
			iface := p.parseInterfaceDeclaration()
			if iface == nil {
				return nil
			}
			return &ExportNamedDeclaration{Token: exportToken, Declaration: iface, IsDefault: true}
		}
		// export default expression;
		return p.parseExportDefaultDeclaration(exportToken)

	case lexer.ASTERISK:
		// export * from "module" or export * as name from "module" or export type * from "module"
		return p.parseExportAllDeclaration(exportToken, isTypeOnly)

	case lexer.LBRACE:
		// export { name1, name2 } or export { name1 } from "module"
		return p.parseExportNamedDeclarationWithSpecifiers(exportToken, isTypeOnly)

	case lexer.CONST, lexer.LET, lexer.VAR, lexer.FUNCTION, lexer.CLASS, lexer.INTERFACE, lexer.TYPE, lexer.ENUM, lexer.ASYNC, lexer.ABSTRACT:
		// export const x = 1; export function foo() {} export async function bar() {} export abstract class Foo {}
		return p.parseExportNamedDeclarationWithDeclaration(exportToken)

	case lexer.AT:
		// export @dec class C {}
		stmt := p.parseDecoratedExportedClass(exportToken, p.parseDecoratorList())
		p.rescanPeekAsRegex()
		return stmt

	case lexer.ASSIGN:
		// export = expr; (CommonJS module export assignment)
		p.nextToken() // consume '='
		if p.curTokenIs(lexer.SEMICOLON) || p.curTokenIs(lexer.EOF) {
			p.addError(exportToken, "Expression expected.")
			return nil
		}
		expr := p.parseExpression(LOWEST)
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken()
		}
		if expr != nil {
			return &ExportAssignment{Token: exportToken, Expression: expr}
		}
		return nil

	case lexer.IDENT:
		if p.curToken.Literal == "declare" {
			// export declare const x: number; — an exported ambient declaration
			decl := p.parseDeclareStatement()
			if decl == nil {
				return nil
			}
			if ns, ok := decl.(*NamespaceDeclaration); ok {
				ns.IsExported = true
			}
			return &ExportNamedDeclaration{Token: exportToken, Declaration: decl}
		}
		// export namespace X { ... } — TypeScript namespace export (also the
		// older `export module X { ... }` spelling)
		if (p.curToken.Literal == "namespace" || p.curToken.Literal == "module") &&
			(p.peekTokenIs(lexer.IDENT) || p.isKeywordThatCanBeIdentifier(p.peekToken.Type)) {
			ns := p.parseNamespaceDeclaration(false)
			if ns == nil {
				return nil
			}
			ns.IsExported = true
			return &ExportNamedDeclaration{Token: exportToken, Declaration: ns}
		}
		if p.curToken.HasEscape {
			// e.g. `export d\u0065fault 0`: an escaped keyword is just an identifier.
			p.addError(p.curToken, "Keyword must not contain escaped characters")
		} else if !p.exportStartsNothing(exportToken) {
			p.addError(p.curToken, "SyntaxError: Unexpected token '"+p.curToken.Literal+"' after export")
		}
		return nil

	default:
		if !p.exportStartsNothing(exportToken) {
			p.addError(p.curToken, "SyntaxError: Unexpected token '"+p.curToken.Literal+"' after export")
		}
		return nil
	}
}

// exportStartsNothing handles an `export` that does not begin a declaration
// (cur is the token after it): like tsc's statement list, report TS1128 at
// the 'export' and skip just that token. It reports false when recovery is
// not possible.
func (p *Parser) exportStartsNothing(exportToken *lexer.Token) bool {
	if !p.canRecover() || p.prevToken != exportToken {
		return false
	}
	p.addErrorWithCode(exportToken, errors.TS1128, "Declaration or statement expected.")
	return p.stepBackForMissing()
}

// parseExportDefaultDeclaration parses: export default expression;
func (p *Parser) parseExportDefaultDeclaration(exportToken *lexer.Token) *ExportDefaultDeclaration {
	stmt := &ExportDefaultDeclaration{Token: exportToken}

	p.nextToken() // Move past 'default'

	// export default abstract class C {}
	if p.curTokenIs(lexer.ABSTRACT) && p.peekTokenIs(lexer.CLASS) && p.peekToken.Line == p.curToken.Line {
		p.nextToken() // 'class'
		p.abstractClassPending = true
		cls, ok := p.prefixParseFns[lexer.CLASS]().(*ClassExpression)
		if !ok || cls == nil {
			return nil
		}
		cls.IsAbstract = true
		stmt.Declaration = cls
		stmt.IsDeclaration = true
		if p.peekToken.Type == lexer.SEMICOLON {
			p.nextToken()
		}
		return stmt
	}

	// `export default function ...` / `class ...` is a declaration: it ends at
	// its closing brace, so `export default function() {}()` is not a call.
	if p.curTokenIs(lexer.FUNCTION) || p.curTokenIs(lexer.CLASS) ||
		(p.curTokenIs(lexer.ASYNC) && p.peekTokenIs(lexer.FUNCTION) && p.peekToken.Line == p.curToken.Line) {
		stmt.Declaration = p.prefixParseFns[p.curToken.Type]()
		if stmt.Declaration == nil {
			return nil
		}
		stmt.IsDeclaration = true
		if p.peekToken.Type == lexer.SEMICOLON {
			p.nextToken()
		}
		return stmt
	}

	// Otherwise it is `export default AssignmentExpression ;`
	stmt.Declaration = p.parseExpression(ARG_SEPARATOR)
	if stmt.Declaration == nil {
		return nil
	}
	p.expectExportStatementEnd()
	return stmt
}

// expectExportStatementEnd consumes an export statement's terminating
// semicolon, reporting an error when none can be inserted automatically:
// the next token must be ';', '}', EOF or start a new line.
func (p *Parser) expectExportStatementEnd() {
	switch {
	case p.peekTokenIs(lexer.SEMICOLON):
		p.nextToken()
	case p.peekTokenIs(lexer.RBRACE), p.peekTokenIs(lexer.EOF), p.peekToken.Line > p.curToken.Line:
	default:
		p.addError(p.peekToken, "SyntaxError: Unexpected token '"+p.peekToken.Literal+"' after export declaration")
	}
}

// parseExportAllDeclaration parses: export * from "module" or export * as name from "module" or export type * from "module"
// Also handles: export * as "string" from "module" (arbitrary module namespace names)
// And: export * as default from "module"
func (p *Parser) parseExportAllDeclaration(exportToken *lexer.Token, isTypeOnly bool) *ExportAllDeclaration {
	stmt := &ExportAllDeclaration{Token: exportToken, IsTypeOnly: isTypeOnly}

	// Check for optional 'as name' or 'as "string"' or 'as default'
	if p.peekToken.Type == lexer.AS {
		p.nextToken() // consume '*'
		p.nextToken() // consume 'as'

		// Accept identifier, string literal, or any reserved word: per spec a
		// ModuleExportName binding is either a StringLiteral or an
		// IdentifierName, and IdentifierName explicitly includes reserved
		// words (e.g. 'export * as class from ...' is valid).
		if p.curToken.Type == lexer.STRING {
			// Arbitrary module namespace names: export * as "name" from "module"
			stmt.Exported = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
		} else if p.isIdentifierNameToken(p.curToken) {
			stmt.Exported = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		} else {
			p.addError(p.curToken, "expected identifier, string literal, or 'default' after 'as' in export declaration")
			return nil
		}
	}

	// Expect 'from' keyword
	if !p.expectPeek(lexer.FROM) {
		return nil
	}

	// Parse source string
	if !p.expectPeek(lexer.STRING) {
		return nil
	}

	stmt.Source = &StringLiteral{
		Token: p.curToken,
		Value: p.curToken.Literal,
	}

	// Parse import attributes (import assertions): with { type: "json" }
	if p.peekToken.Type == lexer.WITH {
		stmt.AttributesToken = p.peekToken
		p.nextToken() // consume source string
		p.nextToken() // consume 'with'

		stmt.Attributes = p.parseImportAttributes()
		if stmt.Attributes == nil {
			return nil
		}
	}

	p.expectExportStatementEnd()
	return stmt
}

// isExportSpecifierName checks if a token can be used as an export specifier name
// In ES modules, export specifier names can be identifiers, strings, or certain keywords
func isExportSpecifierName(t lexer.TokenType) bool {
	switch t {
	case lexer.IDENT, lexer.STRING:
		return true
	// Keywords that can be used as export names
	case lexer.DEFAULT, lexer.AS, lexer.FROM,
		lexer.IF, lexer.ELSE, lexer.FOR, lexer.WHILE, lexer.DO,
		lexer.SWITCH, lexer.CASE, lexer.BREAK, lexer.CONTINUE, lexer.RETURN,
		lexer.THROW, lexer.TRY, lexer.CATCH, lexer.FINALLY,
		lexer.FUNCTION, lexer.CLASS, lexer.CONST, lexer.LET, lexer.VAR,
		lexer.NEW, lexer.DELETE, lexer.TYPEOF, lexer.VOID, lexer.IN, lexer.INSTANCEOF,
		lexer.THIS, lexer.SUPER, lexer.NULL, lexer.TRUE, lexer.FALSE, lexer.UNDEFINED,
		lexer.IMPORT, lexer.EXPORT, lexer.EXTENDS, lexer.IMPLEMENTS,
		lexer.STATIC, lexer.GET, lexer.SET, lexer.ASYNC, lexer.AWAIT, lexer.YIELD,
		lexer.TYPE, lexer.INTERFACE, lexer.ENUM, lexer.SATISFIES,
		lexer.PRIVATE, lexer.PROTECTED, lexer.PUBLIC, lexer.READONLY, lexer.ABSTRACT,
		lexer.KEYOF, lexer.INFER, lexer.IS:
		return true
	}
	return false
}

// parseExportSpecifierExpr parses an export specifier name as an expression
func (p *Parser) parseExportSpecifierExpr() Expression {
	if p.curToken.Type == lexer.STRING {
		return &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
	}
	// For all other valid tokens (identifiers and keywords), create an identifier
	return &Identifier{Token: p.curToken, Value: p.curToken.Literal}
}

// parseExportNamedDeclarationWithSpecifiers parses: export { name1, name2 } [from "module"]
func (p *Parser) parseExportNamedDeclarationWithSpecifiers(exportToken *lexer.Token, isTypeOnly bool) *ExportNamedDeclaration {
	stmt := &ExportNamedDeclaration{Token: exportToken, IsTypeOnly: isTypeOnly}

	// Parse export specifiers - first specifier can be identifier, string, or keyword
	p.nextToken() // move past '{'

	var specifiers []ExportSpecifier

	// Handle empty export: export {}
	if p.curToken.Type == lexer.RBRACE {
		stmt.Specifiers = specifiers
		// Check for optional 'from' clause
		if p.peekToken.Type == lexer.FROM {
			p.nextToken() // consume '}'
			p.nextToken() // consume 'from'

			if p.curToken.Type != lexer.STRING {
				p.peekError(lexer.STRING)
				return nil
			}
			stmt.Source = &StringLiteral{
				Token: p.curToken,
				Value: p.curToken.Literal,
			}
		}
		if !p.parseExportFromAttributes(stmt) {
			return nil
		}
		p.expectExportStatementEnd()
		return stmt
	}

	if !isExportSpecifierName(p.curToken.Type) {
		p.addError(p.curToken, "expected identifier or string in export specifier")
		return nil
	}

	for {
		// Parse export specifier - can be identifier, string literal, or keyword
		var local Expression
		var exported Expression

		if !isExportSpecifierName(p.curToken.Type) {
			p.addError(p.curToken, "expected identifier or string in export specifier")
			return nil
		}
		// An inline type modifier: `export { type T }`. `type` itself is the
		// name when nothing (or only `as` and the alias) follows.
		specTypeOnly := false
		if p.curTokenIs(lexer.TYPE) && isExportSpecifierName(p.peekToken.Type) &&
			(!p.peekTokenIs(lexer.AS) || isExportSpecifierName(p.lookAhead(1).Type)) {
			specTypeOnly = true
			p.nextToken()
		}
		local = p.parseExportSpecifierExpr()
		exported = local // Default: same as local name

		// Check for 'as' alias
		if p.peekToken.Type == lexer.AS {
			p.nextToken() // consume local name
			p.nextToken() // consume 'as'

			// Exported name can be identifier, string literal, or keyword
			if !isExportSpecifierName(p.curToken.Type) {
				p.addError(p.curToken, "expected identifier or string after 'as' in export specifier")
				return nil
			}
			exported = p.parseExportSpecifierExpr()
		}

		namedSpec := &ExportNamedSpecifier{
			Token:      p.curToken,
			Local:      local,
			Exported:   exported,
			IsTypeOnly: specTypeOnly,
		}
		specifiers = append(specifiers, namedSpec)

		// Check for more specifiers
		if p.peekToken.Type != lexer.COMMA {
			break
		}
		p.nextToken() // consume current identifier/alias
		p.nextToken() // consume comma

		// Check for trailing comma: export { a, }
		if p.curToken.Type == lexer.RBRACE {
			// Trailing comma allowed, we're already at RBRACE
			stmt.Specifiers = specifiers
			// Now handle optional 'from' clause
			if p.peekToken.Type == lexer.FROM {
				p.nextToken() // consume '}'
				p.nextToken() // consume 'from'

				if p.curToken.Type != lexer.STRING {
					p.peekError(lexer.STRING)
					return nil
				}
				stmt.Source = &StringLiteral{
					Token: p.curToken,
					Value: p.curToken.Literal,
				}
			}
			if !p.parseExportFromAttributes(stmt) {
				return nil
			}
			p.expectExportStatementEnd()
			return stmt
		}

		if !isExportSpecifierName(p.curToken.Type) {
			p.addError(p.curToken, "expected identifier or string in export specifier")
			return nil
		}
	}

	stmt.Specifiers = specifiers

	// Expect closing brace
	if !p.expectPeek(lexer.RBRACE) {
		return nil
	}

	// Check for optional 'from' clause
	if p.peekToken.Type == lexer.FROM {
		p.nextToken() // consume '}'
		p.nextToken() // consume 'from'

		if p.curToken.Type != lexer.STRING {
			p.peekError(lexer.STRING)
			return nil
		}

		stmt.Source = &StringLiteral{
			Token: p.curToken,
			Value: p.curToken.Literal,
		}
	}

	if !p.parseExportFromAttributes(stmt) {
		return nil
	}
	p.expectExportStatementEnd()
	return stmt
}

// parseExportNamedDeclarationWithDeclaration parses: export const x = 1; export function foo() {}
func (p *Parser) parseExportNamedDeclarationWithDeclaration(exportToken *lexer.Token) Statement {
	// Parse the declaration statement
	declaration := p.parseStatement()
	if declaration == nil {
		return nil
	}

	// `export let a = 1, {b} = obj` desugars to several declaration statements
	// (see DeclarationGroup); each is exported in its own right, and the group
	// is spliced back into the enclosing statement list by
	// appendFlatteningGroups - export only ever appears in a statement list.
	if group, ok := declaration.(*DeclarationGroup); ok {
		exported := &DeclarationGroup{Token: group.Token}
		for _, d := range group.Declarations {
			exported.Declarations = append(exported.Declarations,
				&ExportNamedDeclaration{Token: exportToken, Declaration: d})
		}
		return exported
	}

	return &ExportNamedDeclaration{Token: exportToken, Declaration: declaration}
}

// parseLeadingPipeUnionType handles union types that start with | like:
// | A | B | C
// This is equivalent to A | B | C but with leading pipe formatting
func (p *Parser) parseLeadingPipeUnionType() Expression {
	// Current token is the first '|'
	// Move to the first type after the leading pipe
	p.nextToken()

	// Parse the first type
	leftType := p.parseTypeExpression()
	if leftType == nil {
		p.addError(p.curToken, "expected type after leading '|'")
		return nil
	}

	// Now check if there are more union members (more | tokens)
	for p.peekTokenIs(lexer.PIPE) {
		p.nextToken() // consume the '|'

		unionExp := &UnionTypeExpression{
			Token: p.curToken, // The '|' token
			Left:  leftType,
		}

		p.nextToken() // move to the right-hand type
		unionExp.Right = p.parseTypeExpression()
		if unionExp.Right == nil {
			p.addError(p.curToken, "expected type after '|'")
			return nil
		}

		leftType = unionExp // Set up for potential next iteration
	}

	return leftType
}

// parseEnumMemberTypeExpression handles qualified type access like 'Color.Red' or 'A.B.C' in type context.
// Left may be an *Identifier (e.g. A) or a *MemberExpression already built from a prior chain step (e.g. A.B),
// allowing arbitrarily deep qualified names like A.B.C.D.
func (p *Parser) parseEnumMemberTypeExpression(left Expression) Expression {
	debugPrint("parseEnumMemberTypeExpression: left=%T, cur='%s'", left, p.curToken.Literal)

	if !p.curTokenIs(lexer.DOT) {
		p.addError(p.curToken, fmt.Sprintf("internal error: parseEnumMemberTypeExpression called on non-DOT token %s", p.curToken.Type))
		return nil
	}

	switch left.(type) {
	case *Identifier, *MemberExpression, *ImportTypeExpression:
		// OK — simple name, already-chained qualified name, or import("x")
	default:
		p.addError(p.curToken, "enum member type access requires identifier before '.'")
		return nil
	}

	dotToken := p.curToken
	p.nextToken()

	// The right side of a qualified name is an IdentifierName, so keywords
	// are fine there: z.infer<T>, ts.default, N.type.
	if !p.isIdentifierNameToken(p.curToken) {
		p.addError(p.curToken, fmt.Sprintf("expected member name after '.', got %s", p.curToken.Type))
		return nil
	}

	memberName := &Identifier{
		Token: p.curToken,
		Value: p.curToken.Literal,
	}

	memberExpr := &MemberExpression{
		Token:    dotToken,
		Object:   left,
		Property: memberName,
	}

	if debugParser {
		debugPrint("parseEnumMemberTypeExpression: created %s.%s", left.String(), memberName.Value)
	}
	// Qualified generic reference: N.C<T>
	p.splitPeekLess()
	if p.peekTokenIs(lexer.LT) && p.peekToken.Line == p.curToken.Line {
		if g, ok := p.tryParseGenericTypeRef(memberName).(*GenericTypeRef); ok {
			g.Qualifier = left
			return g
		}
	}
	return memberExpr
}

// parseObjectTypeBracketProperty parses both index signatures and computed property names in object types
func (p *Parser) parseObjectTypeBracketProperty() *ObjectTypeProperty {
	if p.tscDiagnostics && p.canRecover() && p.isUnambiguouslyIndexSignature() {
		key, keyType, valueType, ok := p.parseIndexSignatureTsc()
		if !ok {
			return nil
		}
		return &ObjectTypeProperty{IsIndexSignature: true, KeyName: key, KeyType: keyType, ValueType: valueType}
	}
	// We're currently at '[', move to the content
	p.nextToken()

	// Parse index signatures directly before expression parsing can consume the
	// colon as part of a non-type expression.
	if p.curTokenIs(lexer.IDENT) && p.peekTokenIs(lexer.COLON) {
		prop := &ObjectTypeProperty{
			IsIndexSignature: true,
			KeyName:          &Identifier{Token: p.curToken, Value: p.curToken.Literal},
		}

		p.nextToken() // Consume ':'
		p.nextToken() // Move to the start of the key type expression
		prop.KeyType = p.parseTypeExpression()
		if prop.KeyType == nil {
			return nil
		}

		if !p.curTokenIs(lexer.RBRACKET) && !p.expectPeek(lexer.RBRACKET) {
			return nil
		}
		if !p.expectPeek(lexer.COLON) {
			return nil
		}

		p.nextToken() // Move to the start of the value type expression
		prop.ValueType = p.parseTypeExpression()
		if prop.ValueType == nil {
			return nil
		}

		return prop
	}

	// Parse the expression inside the brackets
	expr := p.parseExpression(LOWEST)
	if expr == nil {
		return nil
	}

	// Look ahead to see if this is an index signature [key: type]: valueType
	// or a computed property [expr]: type
	if p.peekTokenIs(lexer.COLON) {
		// This is an index signature: [key: type]: valueType
		// The expression should be an identifier
		ident, ok := expr.(*Identifier)
		if !ok {
			p.addError(p.curToken, "index signature key must be an identifier")
			return nil
		}

		// Continue parsing as index signature
		prop := &ObjectTypeProperty{
			IsIndexSignature: true,
			KeyName:          ident,
		}

		// Expect ':'
		if !p.expectPeek(lexer.COLON) {
			return nil
		}

		// Parse key type
		p.nextToken() // Move to the start of the key type expression
		prop.KeyType = p.parseTypeExpression()
		if prop.KeyType == nil {
			return nil
		}

		// Expect ']'
		if !p.expectPeek(lexer.RBRACKET) {
			return nil
		}

		// Expect ':'
		if !p.expectPeek(lexer.COLON) {
			return nil
		}

		// Parse value type
		p.nextToken() // Move to the start of the value type expression
		prop.ValueType = p.parseTypeExpression()
		if prop.ValueType == nil {
			return nil
		}

		return prop
	} else if p.peekTokenIs(lexer.RBRACKET) {
		// This is a computed property: [expr]: type
		prop := &ObjectTypeProperty{
			IsComputedProperty: true,
			ComputedName:       expr,
		}

		// Expect ']'
		if !p.expectPeek(lexer.RBRACKET) {
			return nil
		}

		// Check for optional marker '?'
		if p.peekTokenIs(lexer.QUESTION) {
			p.nextToken() // Consume '?'
			prop.Optional = true
		}

		// Check for method signature: [expr](): returnType
		if p.peekTokenIs(lexer.LPAREN) {
			// This is a computed method signature
			p.nextToken() // Move to '('
			sig := p.parseMethodTypeSignature()
			if sig != nil {
				prop.Type = sig
			}
			return prop
		}

		// Expect ':' for property type annotation
		if p.peekTokenIs(lexer.COLON) {
			p.nextToken() // consume ':'

			// Parse property type
			p.nextToken() // Move to the start of the type expression
			prop.Type = p.parseTypeExpression()
			if prop.Type == nil {
				return nil
			}
		}
		// else: no type annotation, property defaults to 'any'

		return prop
	} else {
		p.addError(p.curToken, "expected ':' or ']' after bracket expression in object type")
		return nil
	}
}

// isGetterMethod checks if the current 'get' token is part of a getter method
// Returns true for: get foo() or get [computed]()
// Returns false for: get: value
func (p *Parser) isGetterMethod() bool {
	// Look ahead to see what follows 'get'
	if p.peekTokenIs(lexer.COLON) {
		// get: value - this is a regular property, not a getter
		return false
	}
	// get identifier(...) or get [computed](...) or get keywordAsIdentifier(...) - this is a getter method
	// tsc parses a private name here and its checker rejects it (TS18016).
	return p.peekTokenIs(lexer.IDENT) || p.peekTokenIs(lexer.STRING) || p.peekTokenIs(lexer.NUMBER) ||
		p.peekTokenIs(lexer.BIGINT) || p.peekTokenIs(lexer.LBRACKET) ||
		(p.tscDiagnostics && p.peekTokenIs(lexer.PRIVATE_IDENT)) ||
		p.isKeywordThatCanBeIdentifier(p.peekToken.Type)
}

// isSetterMethod checks if the current 'set' token is part of a setter method
// Returns true for: set foo(param) or set [computed](param)
// Returns false for: set: value
func (p *Parser) isSetterMethod() bool {
	// Look ahead to see what follows 'set'
	if p.peekTokenIs(lexer.COLON) {
		// set: value - this is a regular property, not a setter
		return false
	}
	// set identifier(...) or set [computed](...) or set keywordAsIdentifier(...) - this is a setter method
	// tsc parses a private name here and its checker rejects it (TS18016).
	return p.peekTokenIs(lexer.IDENT) || p.peekTokenIs(lexer.STRING) || p.peekTokenIs(lexer.NUMBER) ||
		p.peekTokenIs(lexer.BIGINT) || p.peekTokenIs(lexer.LBRACKET) ||
		(p.tscDiagnostics && p.peekTokenIs(lexer.PRIVATE_IDENT)) ||
		p.isKeywordThatCanBeIdentifier(p.peekToken.Type)
}

// leftmostOperand follows member, index, call and tag chains down to the
// expression the chain starts from.
func leftmostOperand(e Expression) Expression {
	for {
		switch n := e.(type) {
		case *MemberExpression:
			e = n.Object
		case *IndexExpression:
			e = n.Left
		case *CallExpression:
			e = n.Function
		case *TaggedTemplateExpression:
			e = n.Tag
		default:
			return e
		}
	}
}

func isImportCall(e Expression) bool {
	switch e.(type) {
	case *DynamicImportExpression, *DeferredImportExpression:
		return true
	}
	return false
}

// safeFinishBinding runs the declaration binder; on a partial AST (parse
// errors) it must never take the parse down with it.
func (p *Parser) safeFinishBinding(program *Program) {
	defer func() { _ = recover() }()
	p.finishBinding(program)
}

// assignmentTokens are the assignment operators.
var assignmentTokens = map[lexer.TokenType]bool{
	lexer.ASSIGN: true, lexer.PLUS_ASSIGN: true, lexer.MINUS_ASSIGN: true, lexer.ASTERISK_ASSIGN: true,
	lexer.SLASH_ASSIGN: true, lexer.REMAINDER_ASSIGN: true, lexer.EXPONENT_ASSIGN: true,
	lexer.BITWISE_AND_ASSIGN: true, lexer.BITWISE_OR_ASSIGN: true, lexer.BITWISE_XOR_ASSIGN: true,
	lexer.LEFT_SHIFT_ASSIGN: true, lexer.RIGHT_SHIFT_ASSIGN: true, lexer.UNSIGNED_RIGHT_SHIFT_ASSIGN: true,
	lexer.LOGICAL_AND_ASSIGN: true, lexer.LOGICAL_OR_ASSIGN: true, lexer.COALESCE_ASSIGN: true,
}

// tscIsLeftHandSide is false for the expressions tsc's isLeftHandSideExpression
// rejects that an assignment could otherwise follow here: unparenthesized
// binary, unary, update, await and yield expressions.
func tscIsLeftHandSide(e Expression) bool {
	switch n := e.(type) {
	case *InfixExpression:
		return n.Parenthesized
	case *PrefixExpression:
		return n.Parenthesized
	case *TypeofExpression:
		return n.Parenthesized
	case *UpdateExpression, *AwaitExpression, *YieldExpression:
		return false
	}
	return true
}

// numericMemberName is the member name a numeric literal key denotes (cur is
// the NUMBER token): its value's ECMAScript ToString, as tsc names the
// property, so `1.0`, `1.` and `0x1` all name "1". The token keeps the
// source position.
func (p *Parser) numericMemberName() *Identifier {
	tok := p.curToken
	name := tok.Literal
	if lit, ok := p.parseNumberLiteral().(*NumberLiteral); ok && lit != nil {
		name = jsNumberString(lit.Value)
	}
	return &Identifier{Token: tok, Value: name}
}

// jsNumberString is ECMAScript Number::toString for a finite or infinite
// float64.
func jsNumberString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	if a := math.Abs(f); a < 1e-6 || a >= 1e21 {
		s := strconv.FormatFloat(f, 'e', -1, 64)
		mant, exp, _ := strings.Cut(s, "e")
		sign := exp[:1]
		digits := strings.TrimLeft(exp[1:], "0")
		return mant + "e" + sign + digits
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// isIdentifierLike reports whether s is spelled like an identifier (or a
// keyword), as a member name may be.
func isIdentifierLike(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '_' || r == '$' || unicode.IsLetter(r) || i > 0 && unicode.IsDigit(r) {
			continue
		}
		return false
	}
	return true
}
