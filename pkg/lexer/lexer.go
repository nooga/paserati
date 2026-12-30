package lexer

import (
	"fmt"
	"github.com/nooga/paserati/pkg/wtf8"
	"strconv" // Added for ParseInt
	"strings" // Added for strings.Builder
	"unicode"
	"unicode/utf8"

	"github.com/nooga/paserati/pkg/source"
)

// Pre-allocated single-character strings to avoid allocation in string(ch)
var singleCharStrings [128]string

func init() {
	for i := 0; i < 128; i++ {
		singleCharStrings[i] = string(rune(i))
	}
}

// charString returns a pre-allocated string for single ASCII characters
func charString(ch byte) string {
	if ch < 128 {
		return singleCharStrings[ch]
	}
	return string(ch)
}

// Debug flags
const debugLexer = false

// templateState represents the state of a template literal context
type templateState struct {
	inTemplate    bool
	braceDepth    int
	templateStart int
}

// LexerState captures the complete lexer state for backtracking
type LexerState struct {
	Position      int
	ReadPosition  int
	Ch            byte
	Line          int
	Column        int
	InTemplate    bool
	BraceDepth    int
	TemplateStart int
	TemplateStack []templateState
	PushedToken   *Token
	PrevToken     TokenType // Previous token for regex context determination
}

// --- Debug Flag ---
const lexerDebug = false

func debugPrintf(format string, args ...interface{}) {
	if lexerDebug {
		fmt.Printf("[Lexer Debug] "+format+"\n", args...)
	}
}

// --- End Debug Flag ---

// TokenType represents the type of a token.
type TokenType string

// Token represents a lexical token.
type Token struct {
	Type              TokenType
	Literal           string // The actual text of the token (lexeme)
	RawLiteral        string // For template strings: the unprocessed escape sequences (TRV)
	CookedIsUndefined bool   // For template strings: true if cooked value should be undefined (invalid escape)
	HasEscape         bool   // For string literals and identifiers: true if the source contained an escape sequence or line continuation (Literal is cooked either way)
	LegacyOctal       bool   // STRING: has a LegacyOctalEscapeSequence or NonOctalDecimalEscapeSequence; NUMBER: is a LegacyOctalIntegerLiteral or NonOctalDecimalIntegerLiteral. Both are strict mode errors.
	Line              int    // 1-based line number where the token starts
	Column            int    // 1-based column number (rune index) where the token starts
	StartPos          int    // 0-based byte offset where the token starts
	EndPos            int    // 0-based byte offset after the token ends

	// Diags are scanner diagnostics (bad escapes, unterminated strings, ...)
	// the parser reports when the token becomes current, like tsc's scanner
	// errors. The token itself is still produced so scanning can continue.
	Diags []TokenDiag
	// TemplateDiags are the escape diagnostics of a template string. They apply
	// only to untagged templates (a tagged template tolerates invalid escapes),
	// so the parser reports them from the template parser, not on advance.
	TemplateDiags []TokenDiag
}

// TokenDiag is a scanner diagnostic located inside (or at the end of) a token.
type TokenDiag struct {
	Line, Column int
	StartPos     int    // byte offset of the error
	Code         string // TypeScript diagnostic code, e.g. "TS1125"
	Msg          string
}

// --- Token Types ---
const (
	// Special
	ILLEGAL TokenType = "ILLEGAL" // Unknown token/character
	EOF     TokenType = "EOF"     // End Of File

	// Identifiers + Literals
	IDENT         TokenType = "IDENT"         // functionName, variableName
	PRIVATE_IDENT TokenType = "PRIVATE_IDENT" // #privateName
	NUMBER        TokenType = "NUMBER"        // 123, 45.67
	BIGINT        TokenType = "BIGINT"        // 123n
	STRING        TokenType = "STRING"        // "hello world"
	REGEX_LITERAL TokenType = "REGEX_LITERAL" // /pattern/flags
	NULL          TokenType = "NULL"          // Added
	UNDEFINED     TokenType = "UNDEFINED"     // Added

	// --- NEW: Template Literal Tokens ---
	TEMPLATE_START         TokenType = "TEMPLATE_START"         // ` (opening backtick)
	TEMPLATE_STRING        TokenType = "TEMPLATE_STRING"        // string parts between interpolations
	TEMPLATE_INTERPOLATION TokenType = "TEMPLATE_INTERPOLATION" // ${ (start of interpolation)
	TEMPLATE_END           TokenType = "TEMPLATE_END"           // ` (closing backtick)

	// Operators (add more later)
	ASSIGN   TokenType = "="
	PLUS     TokenType = "+"
	MINUS    TokenType = "-"
	BANG     TokenType = "!"
	ASTERISK TokenType = "*"
	SLASH    TokenType = "/"
	LT       TokenType = "<"
	GT       TokenType = ">"
	EQ       TokenType = "=="
	NOT_EQ   TokenType = "!="
	LE       TokenType = "<="
	GE       TokenType = ">="  // Added (assuming GT might become GE)
	DOT      TokenType = "."   // Added for member access
	SPREAD   TokenType = "..." // Added for spread/rest

	// Compound Assignment
	PLUS_ASSIGN     TokenType = "+=" // Added
	MINUS_ASSIGN    TokenType = "-=" // Added
	ASTERISK_ASSIGN TokenType = "*=" // Added
	SLASH_ASSIGN    TokenType = "/=" // Added

	// --- NEW: Remainder/Exponent Operators ---
	REMAINDER TokenType = "%"
	EXPONENT  TokenType = "**"

	// --- NEW: Remainder/Exponent Assign ---
	REMAINDER_ASSIGN TokenType = "%="
	EXPONENT_ASSIGN  TokenType = "**="

	// Increment/Decrement
	INC TokenType = "++" // Added
	DEC TokenType = "--" // Added

	// --- NEW: Bitwise Operators ---
	BITWISE_AND TokenType = "&"
	// BITWISE_OR           TokenType = "|" // Note: This might conflict with PIPE for Union Types if not handled carefully
	BITWISE_XOR          TokenType = "^"
	BITWISE_NOT          TokenType = "~"
	LEFT_SHIFT           TokenType = "<<"
	RIGHT_SHIFT          TokenType = ">>"
	UNSIGNED_RIGHT_SHIFT TokenType = ">>>"

	// --- NEW: Bitwise Assignment ---
	BITWISE_AND_ASSIGN          TokenType = "&="
	BITWISE_OR_ASSIGN           TokenType = "|="
	BITWISE_XOR_ASSIGN          TokenType = "^="
	LEFT_SHIFT_ASSIGN           TokenType = "<<="
	RIGHT_SHIFT_ASSIGN          TokenType = ">>="
	UNSIGNED_RIGHT_SHIFT_ASSIGN TokenType = ">>>="

	// --- NEW: Logical Assignment ---
	LOGICAL_AND_ASSIGN TokenType = "&&="
	LOGICAL_OR_ASSIGN  TokenType = "||="
	COALESCE_ASSIGN    TokenType = "??="

	// Type Operator
	PIPE TokenType = "|" // Added for Union Types - Retain for clarity, but NextToken needs careful handling

	// Delimiters
	COMMA     TokenType = ","
	SEMICOLON TokenType = ";"
	COLON     TokenType = ":"
	LPAREN    TokenType = "("
	RPAREN    TokenType = ")"
	LBRACE    TokenType = "{"
	RBRACE    TokenType = "}"
	LBRACKET  TokenType = "["  // Added for Arrays
	RBRACKET  TokenType = "]"  // Added for Arrays
	ARROW     TokenType = "=>" // Added for arrow functions
	AT        TokenType = "@"  // Decorator prefix

	// Keywords
	FUNCTION TokenType = "FUNCTION"
	LET      TokenType = "LET"
	CONST    TokenType = "CONST"
	VAR      TokenType = "VAR" // Added
	TRUE     TokenType = "TRUE"
	FALSE    TokenType = "FALSE"
	IF       TokenType = "IF"
	ELSE     TokenType = "ELSE"
	RETURN   TokenType = "RETURN"
	WHILE    TokenType = "WHILE"
	DO       TokenType = "DO" // Added for do...while
	FOR      TokenType = "FOR"
	WITH     TokenType = "WITH"     // Added for with statements
	BREAK    TokenType = "BREAK"    // Added
	CONTINUE TokenType = "CONTINUE" // Added
	TYPE     TokenType = "TYPE"     // Added for type aliases
	SWITCH   TokenType = "SWITCH"   // Added for switch statements
	CASE     TokenType = "CASE"     // Added for switch statements
	DEFAULT  TokenType = "DEFAULT"  // Added for switch statements
	TYPEOF   TokenType = "TYPEOF"   // Added for typeof operator
	VOID     TokenType = "VOID"     // Added for void operator
	KEYOF    TokenType = "KEYOF"    // Added for keyof operator
	INFER    TokenType = "INFER"    // Added for infer keyword in conditional types
	IS       TokenType = "IS"       // Added for type predicates (x is Type)

	// Logical Operators
	LOGICAL_AND TokenType = "&&" // Added
	LOGICAL_OR  TokenType = "||" // Added
	COALESCE    TokenType = "??" // Added

	// New Strict Equality Operators
	STRICT_EQ     TokenType = "==="
	STRICT_NOT_EQ TokenType = "!=="

	// New Ternary Operator Tokens
	QUESTION TokenType = "?"

	// Optional Chaining
	OPTIONAL_CHAINING TokenType = "?."

	// This keyword
	THIS TokenType = "THIS"
	// NEW keyword
	NEW TokenType = "NEW"
	// INTERFACE keyword
	INTERFACE TokenType = "INTERFACE"
	// EXTENDS keyword
	EXTENDS TokenType = "EXTENDS"
	// IMPLEMENTS keyword
	IMPLEMENTS TokenType = "IMPLEMENTS"
	// SUPER keyword
	SUPER TokenType = "SUPER"
	// OF keyword
	OF TokenType = "OF"
	// AS keyword
	AS TokenType = "AS"
	// SATISFIES keyword
	SATISFIES TokenType = "SATISFIES"
	// IN keyword
	IN TokenType = "IN"
	// INSTANCEOF keyword
	INSTANCEOF TokenType = "INSTANCEOF"
	// DELETE keyword
	DELETE TokenType = "DELETE"
	// Exception handling keywords
	TRY      TokenType = "TRY"
	CATCH    TokenType = "CATCH"
	THROW    TokenType = "THROW"
	FINALLY  TokenType = "FINALLY"
	DEBUGGER TokenType = "DEBUGGER"
	// Class keyword
	CLASS TokenType = "CLASS"
	// Enum keyword
	ENUM TokenType = "ENUM"
	// Static keyword (for future use)
	STATIC TokenType = "STATIC"
	// Readonly keyword
	READONLY TokenType = "READONLY"
	// Access modifier keywords
	PUBLIC    TokenType = "PUBLIC"
	PRIVATE   TokenType = "PRIVATE"
	PROTECTED TokenType = "PROTECTED"
	// Abstract and override keywords
	ABSTRACT TokenType = "ABSTRACT"
	OVERRIDE TokenType = "OVERRIDE"
	// Getter/Setter keywords
	GET TokenType = "GET"
	SET TokenType = "SET"
	// Module keywords
	IMPORT TokenType = "IMPORT"
	EXPORT TokenType = "EXPORT"
	FROM   TokenType = "FROM"
	// Generator keyword
	YIELD TokenType = "YIELD"
	// Async/Await keywords
	ASYNC TokenType = "ASYNC"
	AWAIT TokenType = "AWAIT"
)

var keywords = map[string]TokenType{
	"function":   FUNCTION,
	"let":        LET,
	"var":        VAR, // Added
	"const":      CONST,
	"true":       TRUE,
	"false":      FALSE,
	"if":         IF,
	"else":       ELSE,
	"return":     RETURN,
	"null":       NULL,
	"undefined":  UNDEFINED, // Added
	"while":      WHILE,
	"do":         DO, // Added for do...while
	"for":        FOR,
	"with":       WITH,       // Added for with statements
	"break":      BREAK,      // Added
	"continue":   CONTINUE,   // Added
	"type":       TYPE,       // Added
	"switch":     SWITCH,     // Added
	"case":       CASE,       // Added
	"default":    DEFAULT,    // Added
	"this":       THIS,       // Added for this keyword
	"new":        NEW,        // Added for NEW keyword
	"interface":  INTERFACE,  // Added for interface keyword
	"extends":    EXTENDS,    // Added for extends keyword
	"implements": IMPLEMENTS, // Added for implements keyword
	"super":      SUPER,      // Added for super keyword
	"typeof":     TYPEOF,     // Added for typeof operator
	"void":       VOID,       // Added for void operator
	"keyof":      KEYOF,      // Added for keyof operator
	"infer":      INFER,      // Added for infer keyword
	"is":         IS,         // Added for type predicates
	"of":         OF,         // Added for for...of loops
	"as":         AS,         // Added for type assertions
	"satisfies":  SATISFIES,  // Added for satisfies operator
	"in":         IN,         // Added for in operator
	"instanceof": INSTANCEOF, // Added for instanceof operator
	"delete":     DELETE,     // Added for delete operator
	"try":        TRY,        // Added for try statements
	"catch":      CATCH,      // Added for catch blocks
	"throw":      THROW,      // Added for throw statements
	"finally":    FINALLY,    // Added for finally blocks
	"debugger":   DEBUGGER,   // Added for debugger statement
	"class":      CLASS,      // Added for class declarations/expressions
	"enum":       ENUM,       // Added for enum declarations
	"static":     STATIC,     // Added for static members
	"readonly":   READONLY,   // Added for readonly modifier
	"public":     PUBLIC,     // Added for public access modifier
	"private":    PRIVATE,    // Added for private access modifier
	"protected":  PROTECTED,  // Added for protected access modifier
	"abstract":   ABSTRACT,   // Added for abstract classes and methods
	"override":   OVERRIDE,   // Added for method overriding
	"get":        GET,        // Added for getter methods
	"set":        SET,        // Added for setter methods
	"import":     IMPORT,     // Added for import statements
	"export":     EXPORT,     // Added for export statements
	"from":       FROM,       // Added for import from clauses
	"yield":      YIELD,      // Added for generator yield expressions
	"async":      ASYNC,      // Added for async functions
	"await":      AWAIT,      // Added for await expressions
}

// LookupIdent checks the keywords table for an identifier.
func LookupIdent(ident string) TokenType {
	if tokType, ok := keywords[ident]; ok {
		return tokType
	}
	return IDENT
}

// Lexer holds the state of the scanner.
type Lexer struct {
	source       *source.SourceFile // source file being lexed
	input        string             // source content (same as source.Content)
	position     int                // current position in input (points to current char's byte offset)
	readPosition int                // current reading position in input (byte offset after current char)
	ch           byte               // current char under examination
	line         int                // current 1-based line number
	column       int                // current 1-based column number (position of l.position on l.line)

	// identInvalidEscape is set by readIdentifierWithUnicode when a \u escape
	// inside an identifier does not denote an ID_Start/ID_Continue code point.
	identInvalidEscape bool

	// docByEnd holds every /** ... */ comment scanned so far, keyed by the
	// byte offset just past its closing '*/'. See DocBefore.
	docByEnd      map[int]string
	docRanges     [][2]int
	docStartByEnd map[int]int

	// --- NEW: Template literal state tracking ---
	inTemplate    bool // true when we're inside a template literal
	braceDepth    int  // tracks nested braces inside ${...} interpolations
	templateStart int  // position where current template started (for error reporting)

	// --- NEW: Template stack for nested template literals ---
	templateStack []templateState // stack to handle nested template literals

	// --- NEW: Token pushback for >> splitting in generics ---
	pushedToken *Token // Single token pushback buffer

	// --- NEW: Previous token tracking for regex context determination ---
	prevToken TokenType // tracks the previous token type to determine if '/' starts a regex

	// --- NEW: Parser-controlled regex context ---
	forceRegexContext bool // when true, next '/' is always treated as regex start

	stringLegacyOctal bool // set by readString: the literal had a legacy octal or \8/\9 escape

	diags []TokenDiag // scanner diagnostics collected for the token being scanned
}

// CurrentPosition returns the lexer's current byte position in the input.
// Needed for parser backtracking.
func (l *Lexer) CurrentPosition() int {
	return l.position
}

// SetPosition resets the lexer to a specific byte position and re-reads the character.
// Needed for parser backtracking.
// Warning: Does not recalculate line numbers accurately if jumping significantly.
// Assumes backtracking is local and line changes are minimal or irrelevant for the backtrack.
// SaveState captures the current lexer state for backtracking
func (l *Lexer) SaveState() LexerState {
	// Make a deep copy of the template stack
	stackCopy := make([]templateState, len(l.templateStack))
	copy(stackCopy, l.templateStack)

	return LexerState{
		Position:      l.position,
		ReadPosition:  l.readPosition,
		Ch:            l.ch,
		Line:          l.line,
		Column:        l.column,
		InTemplate:    l.inTemplate,
		BraceDepth:    l.braceDepth,
		TemplateStart: l.templateStart,
		TemplateStack: stackCopy,
		PushedToken:   l.pushedToken, // Note: shallow copy of token pointer
		PrevToken:     l.prevToken,   // Save for regex context determination
	}
}

// RestoreState restores the lexer to a previously saved state
func (l *Lexer) RestoreState(state LexerState) {
	l.position = state.Position
	l.readPosition = state.ReadPosition
	l.ch = state.Ch
	l.line = state.Line
	l.column = state.Column
	l.inTemplate = state.InTemplate
	l.braceDepth = state.BraceDepth
	l.templateStart = state.TemplateStart
	l.templateStack = state.TemplateStack
	l.pushedToken = state.PushedToken
	l.prevToken = state.PrevToken // Restore for regex context determination
}

// SetRegexContext tells the lexer that the next '/' should be interpreted as a regex literal start.
// This is called by the parser after parsing statement-ending braces (blocks, functions, classes).
// Input returns the source text being lexed.
func (l *Lexer) Input() string { return l.input }

func (l *Lexer) SetRegexContext() {
	l.forceRegexContext = true
}

// SetPosition sets lexer position (legacy method, use SaveState/RestoreState for proper backtracking)
func (l *Lexer) SetPosition(pos int) {
	if pos < 0 {
		pos = 0
	}
	if pos >= len(l.input) {
		l.position = len(l.input)
		l.readPosition = len(l.input)
		l.ch = 0 // EOF
		return
	}
	l.position = pos
	l.readPosition = pos + 1
	l.ch = l.input[l.position]
	// NOTE: Line number is NOT recalculated here. Backtracking assumes it's okay.

	// DEPRECATED: This method resets template state which breaks backtracking.
	// Use SaveState/RestoreState instead for proper template literal handling.
	l.inTemplate = false
	l.braceDepth = 0
	l.templateStart = 0
	l.templateStack = nil
}

// NewLexer creates a new Lexer.
func NewLexer(input string) *Lexer {
	// NOTE: Do NOT preprocess Unicode escapes here!
	// According to ECMAScript spec, identifiers with escape sequences should NOT be treated as keywords.
	// For example, `privat\u0065` should be the identifier "private", not the keyword PRIVATE.
	// Preprocessing would decode the escapes before we can detect them, defeating keyword detection.
	// The lexer's readIdentifierWithUnicode() handles Unicode escapes correctly and tracks whether
	// an identifier contained escapes.
	// input = PreprocessUnicodeEscapesContextAware(input)

	// Create a default source file for backward compatibility
	sourceFile := source.NewEvalSource(input)
	return NewLexerWithSource(sourceFile)
}

func NewLexerWithSource(sourceFile *source.SourceFile) *Lexer {
	l := &Lexer{
		source:    sourceFile,
		input:     sourceFile.Content,
		line:      1,
		column:    0,       // readChar below moves it to 1 for the first character
		prevToken: ILLEGAL, // Initialize to ILLEGAL to allow regex at start of input
	}
	l.readChar() // Initialize l.ch, l.position, l.readPosition, and potentially update line/column if input starts with newline
	return l
}

// newToken creates a new token with the current lexer state
func (l *Lexer) newToken(tokenType TokenType, literal string) Token {
	return Token{
		Type:     tokenType,
		Literal:  literal,
		Line:     l.line,
		Column:   l.column,
		StartPos: l.position,
		EndPos:   l.position + len(literal),
	}
}

// HasPushedToken reports whether a token is already waiting in the pushback buffer.
func (l *Lexer) HasPushedToken() bool { return l.pushedToken != nil }

// PushBackToken makes the next NextToken call return tok (the parser uses this to
// un-consume a token when it recovers from a missing expression). The pushback
// buffer must be empty.
func (l *Lexer) PushBackToken(tok Token) { l.pushedToken = &tok }

// SplitRightShiftToken converts a >> token into > and pushes the second > back
// This is used for nested generics like Array<Array<T>>
func (l *Lexer) SplitRightShiftToken(rsToken Token) Token {
	// Create the first > token
	firstGT := Token{
		Type:     GT,
		Literal:  ">",
		Line:     rsToken.Line,
		Column:   rsToken.Column,
		StartPos: rsToken.StartPos,
		EndPos:   rsToken.StartPos + 1,
	}

	// Create the second > token and push it back
	secondGT := Token{
		Type:     GT,
		Literal:  ">",
		Line:     rsToken.Line,
		Column:   rsToken.Column + 1,
		StartPos: rsToken.StartPos + 1,
		EndPos:   rsToken.EndPos,
	}

	l.pushedToken = &secondGT
	debugPrintf("SplitRightShiftToken: split >> into > and pushed > back")

	return firstGT
}

// SplitLeftShiftToken converts a << token into < and pushes the second < back.
// This is used where the second < opens the type parameters of a type
// argument: ReturnType<<T>(x: T) => T>
func (l *Lexer) SplitLeftShiftToken(ls Token) Token {
	first, second := ls, ls
	first.Type, first.Literal, first.EndPos = LT, "<", ls.StartPos+1
	second.Type, second.Literal = LT, "<"
	second.Column, second.StartPos = ls.Column+1, ls.StartPos+1
	l.pushedToken = &second
	return first
}

// SplitUnsignedRightShiftToken converts a >>> token into > and pushes >> back
func (l *Lexer) SplitUnsignedRightShiftToken(ursToken Token) Token {
	// Create the first > token
	firstGT := Token{
		Type:     GT,
		Literal:  ">",
		Line:     ursToken.Line,
		Column:   ursToken.Column,
		StartPos: ursToken.StartPos,
		EndPos:   ursToken.StartPos + 1,
	}

	// Create the remaining >> token and push it back
	remainingRS := Token{
		Type:     RIGHT_SHIFT,
		Literal:  ">>",
		Line:     ursToken.Line,
		Column:   ursToken.Column + 1,
		StartPos: ursToken.StartPos + 1,
		EndPos:   ursToken.EndPos,
	}

	l.pushedToken = &remainingRS
	debugPrintf("SplitUnsignedRightShiftToken: split >>> into > and pushed >> back")

	return firstGT
}

// SplitRightShiftAssignToken converts a >>= token into > and pushes >= back
// This is used for nested generics followed by assignment like Array<Array<T>> = []
func (l *Lexer) SplitRightShiftAssignToken(rsaToken Token) Token {
	// Create the first > token
	firstGT := Token{
		Type:     GT,
		Literal:  ">",
		Line:     rsaToken.Line,
		Column:   rsaToken.Column,
		StartPos: rsaToken.StartPos,
		EndPos:   rsaToken.StartPos + 1,
	}

	// Create the remaining >= token and push it back
	remainingGE := Token{
		Type:     GE,
		Literal:  ">=",
		Line:     rsaToken.Line,
		Column:   rsaToken.Column + 1,
		StartPos: rsaToken.StartPos + 1,
		EndPos:   rsaToken.EndPos,
	}

	l.pushedToken = &remainingGE
	debugPrintf("SplitRightShiftAssignToken: split >>= into > and pushed >= back")

	return firstGT
}

// SplitGreaterEqualToken converts a >= token into > and pushes = back
// This is used for deeply nested generics followed by assignment like Array<Array<Array<T>>> = []
func (l *Lexer) SplitGreaterEqualToken(geToken Token) Token {
	// Create the first > token
	firstGT := Token{
		Type:     GT,
		Literal:  ">",
		Line:     geToken.Line,
		Column:   geToken.Column,
		StartPos: geToken.StartPos,
		EndPos:   geToken.StartPos + 1,
	}

	// Create the remaining = token and push it back
	remainingAssign := Token{
		Type:     ASSIGN,
		Literal:  "=",
		Line:     geToken.Line,
		Column:   geToken.Column + 1,
		StartPos: geToken.StartPos + 1,
		EndPos:   geToken.EndPos,
	}

	l.pushedToken = &remainingAssign
	debugPrintf("SplitGreaterEqualToken: split >= into > and pushed = back")

	return firstGT
}

// readChar gives us the next character and advances our position in the input string.
// It also updates the line and column count.
func (l *Lexer) readChar() {
	// Before advancing, check if the current character was a line terminator
	// ECMAScript line terminators: U+000A (LF), U+000D (CR), U+2028 (LS), U+2029 (PS)
	// Note: \r\n together counts as a single line terminator
	if l.ch == '\n' {
		l.line++
		l.column = 0 // Reset column, it will be incremented below
	} else if l.ch == '\r' {
		// Carriage return is a line terminator, but \r\n together is a single
		// line terminator. Only increment if next char is NOT \n.
		if l.peekChar() != '\n' {
			l.line++
			l.column = 0
		}
	}

	if l.readPosition >= len(l.input) {
		l.ch = 0 // 0 is ASCII for NUL, signifies EOF
	} else {
		l.ch = l.input[l.readPosition]
	}
	l.position = l.readPosition
	l.readPosition++
	l.column++ // Increment column for the character now at l.position
}

// isEOF returns true if we've reached the end of the input.
// This is needed because literal null bytes (0x00) in source code
// should not be confused with EOF.
func (l *Lexer) isEOF() bool {
	return l.position >= len(l.input)
}

// peekChar looks ahead in the input without consuming the character.
func (l *Lexer) peekChar() byte {
	if l.readPosition >= len(l.input) {
		return 0
	} else {
		return l.input[l.readPosition]
	}
}

// peekCharN looks n characters ahead in the input without consuming.
func (l *Lexer) peekCharN(n int) byte {
	pos := l.readPosition + n - 1
	if pos >= len(l.input) {
		return 0
	}
	return l.input[pos]
}

// skipWhitespace consumes whitespace characters (space, tab, newline, carriage return, and Unicode whitespace).
// It relies on readChar to update line and column counts.
func (l *Lexer) skipWhitespace() {
	for {
		// ASCII whitespace and control characters (fast path)
		if l.ch == ' ' || l.ch == '\t' || l.ch == '\n' || l.ch == '\r' ||
			l.ch == '\f' || l.ch == '\v' { // Form feed and vertical tab
			l.readChar()
			continue
		}

		// Unicode whitespace characters
		if l.ch >= 128 {
			// Read UTF-8 rune to check if it's Unicode whitespace
			remaining := []byte(l.input[l.position:])
			r, size := utf8.DecodeRune(remaining)
			if r != utf8.RuneError && isUnicodeWhitespace(r) {
				// Check if this is a Unicode line terminator (U+2028 LS or U+2029 PS)
				isLineTerminator := (r == 0x2028 || r == 0x2029)
				// Skip the multi-byte Unicode whitespace character
				for i := 0; i < size; i++ {
					l.readChar()
				}
				// Increment line if this was a Unicode line terminator
				if isLineTerminator {
					l.line++
					l.column = 1 // Reset column (readChar already incremented it)
				}
				continue
			} else if r != utf8.RuneError && isInvalidInTokenStream(r) {
				// This is a Format control character that should not appear in token stream
				// Don't skip it - let the main tokenization handle it as illegal token
				break
			}
		}

		// Not whitespace, stop skipping
		break
	}
}

// skipWhitespaceAndPeek skips whitespace and returns the next non-whitespace character
// without consuming any characters - just looks ahead
func (l *Lexer) skipWhitespaceAndPeek() byte {
	savedPos := l.position
	savedReadPos := l.readPosition
	savedLine := l.line
	savedColumn := l.column
	savedCh := l.ch

	// First advance to the next character
	l.readChar()

	// Then skip any whitespace
	l.skipWhitespace()

	nextChar := l.ch

	// Restore position
	l.position = savedPos
	l.readPosition = savedReadPos
	l.line = savedLine
	l.column = savedColumn
	l.ch = savedCh // Restore the original character

	return nextChar
}

// PreprocessUnicodeEscapesContextAware replaces unicode escape sequences with actual characters,
// but only when NOT inside string literals, comments, or other contexts where they should remain as escapes
func PreprocessUnicodeEscapesContextAware(input string) string {
	result := strings.Builder{}
	i := 0
	inString := false
	stringChar := byte(0)
	inLineComment := false
	inBlockComment := false

	for i < len(input) {
		if inLineComment {
			// Inside line comment - copy everything until end of line
			// ECMAScript line terminators: LF, CR, LS (U+2028), PS (U+2029)
			isLineEnd := false
			if input[i] == '\n' || input[i] == '\r' {
				isLineEnd = true
			} else if input[i] == 0xE2 && i+2 < len(input) {
				// Check for Unicode line terminators (UTF-8: E2 80 A8 or E2 80 A9)
				if input[i+1] == 0x80 && (input[i+2] == 0xA8 || input[i+2] == 0xA9) {
					isLineEnd = true
				}
			}
			if isLineEnd {
				inLineComment = false
			}
			result.WriteByte(input[i])
			i++
			continue
		}

		if inBlockComment {
			// Inside block comment - copy everything until */
			if input[i] == '*' && i+1 < len(input) && input[i+1] == '/' {
				inBlockComment = false
				result.WriteByte(input[i])
				result.WriteByte(input[i+1])
				i += 2
				continue
			}
			result.WriteByte(input[i])
			i++
			continue
		}

		if inString {
			// Inside string literal
			if input[i] == stringChar {
				// End of string
				inString = false
				stringChar = 0
				result.WriteByte(input[i])
				i++
				continue
			} else if input[i] == '\\' && i+1 < len(input) {
				// Escape sequence inside string - keep as literal escape
				result.WriteByte(input[i])
				result.WriteByte(input[i+1])
				i += 2
				continue
			} else {
				// Regular character inside string
				result.WriteByte(input[i])
				i++
				continue
			}
		}

		// Not in any special context - check for string start
		if input[i] == '"' || input[i] == '\'' || input[i] == '`' {
			inString = true
			stringChar = input[i]
			result.WriteByte(input[i])
			i++
			continue
		}

		// Check for comments
		if input[i] == '/' && i+1 < len(input) {
			if input[i+1] == '/' {
				// Line comment start
				inLineComment = true
				result.WriteByte(input[i])
				result.WriteByte(input[i+1])
				i += 2
				continue
			} else if input[i+1] == '*' {
				// Block comment start
				inBlockComment = true
				result.WriteByte(input[i])
				result.WriteByte(input[i+1])
				i += 2
				continue
			}
		}

		// Process Unicode escapes in code context (not in strings/comments)
		if input[i] == '\\' && i+1 < len(input) && input[i+1] == 'u' {
			// Found unicode escape sequence
			i++ // Skip '\'
			i++ // Skip 'u'

			var unicodeHex string
			var isBraced bool

			if i < len(input) && input[i] == '{' {
				// \u{XXXX} format
				i++ // Skip '{'
				for i < len(input) && input[i] != '}' && isHexDigit(input[i]) {
					unicodeHex += string(input[i])
					i++
				}
				if i < len(input) && input[i] == '}' {
					i++ // Skip '}'
					isBraced = true
				}
			} else {
				// \uXXXX format
				for j := 0; j < 4 && i < len(input) && isHexDigit(input[i]); j++ {
					unicodeHex += string(input[i])
					i++
				}
			}

			// Convert hex to character
			if len(unicodeHex) > 0 {
				if codePoint, err := strconv.ParseInt(unicodeHex, 16, 32); err == nil {
					// Check if this is a lone surrogate (D800-DFFF)
					// Go's WriteRune would replace these with U+FFFD, so we need to
					// encode them using WTF-8 style (raw bytes) to preserve them
					if codePoint >= 0xD800 && codePoint <= 0xDFFF {
						// WTF-8 encoding for surrogates (3 bytes: ED XX XX)
						b1 := byte(0xE0 | ((codePoint >> 12) & 0x0F))
						b2 := byte(0x80 | ((codePoint >> 6) & 0x3F))
						b3 := byte(0x80 | (codePoint & 0x3F))
						result.WriteByte(b1)
						result.WriteByte(b2)
						result.WriteByte(b3)
					} else {
						result.WriteRune(rune(codePoint))
					}
				} else {
					// Invalid hex, keep original
					result.WriteString("\\u")
					if isBraced {
						result.WriteByte('{')
						result.WriteString(unicodeHex)
						result.WriteByte('}')
					} else {
						result.WriteString(unicodeHex)
					}
				}
			} else {
				// No hex digits found, keep original
				result.WriteString("\\u")
				if isBraced {
					result.WriteByte('{')
				}
			}
		} else {
			// Regular character
			result.WriteByte(input[i])
			i++
		}
	}

	return wtf8.JoinSurrogatePairs(result.String())
}

// isWhitespaceUnicodeEscape checks if the current position contains a Unicode escape
// sequence that resolves to a whitespace character
func (l *Lexer) isWhitespaceUnicodeEscape() bool {
	// Save current position
	savedPos := l.readPosition
	savedLine := l.line
	savedColumn := l.column

	// Skip '\u' part
	l.readChar() // Skip '\'
	l.readChar() // Skip 'u'

	var unicodeHex string
	if l.ch == '{' {
		// \u{XXXX} format
		l.readChar() // Skip '{'
		for l.ch != 0 && l.ch != '}' && isHexDigit(l.ch) {
			unicodeHex += charString(l.ch)
			l.readChar()
		}
		if l.ch == '}' {
			l.readChar() // Skip '}'
		}
	} else {
		// \uXXXX format
		for i := 0; i < 4 && isHexDigit(l.ch); i++ {
			unicodeHex += charString(l.ch)
			l.readChar()
		}
	}

	// Check if the hex value is a whitespace character
	if len(unicodeHex) > 0 {
		if codePoint, err := strconv.ParseInt(unicodeHex, 16, 32); err == nil {
			r := rune(codePoint)
			if isUnicodeWhitespace(r) {
				// Restore position and return true
				l.readPosition = savedPos
				l.line = savedLine
				l.column = savedColumn
				l.ch = l.input[savedPos-1]
				return true
			}
		}
	}

	// Restore position and return false
	l.readPosition = savedPos
	l.line = savedLine
	l.column = savedColumn
	l.ch = l.input[savedPos-1]
	return false
}

// isUnicodeWhitespace checks if a rune is considered whitespace in JavaScript/ECMAScript
func isUnicodeWhitespace(r rune) bool {
	// JavaScript whitespace characters according to ECMAScript specification
	switch r {
	case 0x0009, // Tab
		0x000B,                                                                                 // Vertical Tab
		0x000C,                                                                                 // Form Feed
		0x0020,                                                                                 // Space
		0x00A0,                                                                                 // Non-breaking space
		0x1680,                                                                                 // Ogham space mark
		0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200A, // Various Unicode spaces
		0x2028, // Line separator
		0x2029, // Paragraph separator
		0x202F, // Narrow no-break space
		0x205F, // Medium mathematical space
		0x3000, // Ideographic space
		0xFEFF: // Zero width no-break space (BOM)
		return true
	}
	return false
}

// isFormatControlCharacter checks if a rune is a Format control character that should not appear in token streams
func isFormatControlCharacter(r rune) bool {
	// Format control characters that should not appear in unexpected positions
	switch r {
	case 0x180E: // Mongolian Vowel Separator (U+180E) - should cause SyntaxError
		return true
	}
	return false
}

// isInvalidInTokenStream checks if a Unicode character is invalid in the token stream
func isInvalidInTokenStream(r rune) bool {
	// Characters that should not appear in the token stream and should cause SyntaxError
	if isFormatControlCharacter(r) {
		return true
	}
	// For debugging - log all Unicode characters >= 128
	if r >= 128 {
		debugPrintf("isInvalidInTokenStream: checking character U+%04X (%c)", r, r)
	}
	return false
}

// NextToken scans the input and returns the next token.
func (l *Lexer) NextToken() Token {
	debugPrintf("NextToken: pos=%d ch='%c' tmpl=%v", l.position, l.ch, l.inTemplate)
	// --- NEW: Check pushback buffer first ---
	if l.pushedToken != nil {
		tok := *l.pushedToken
		l.pushedToken = nil
		debugPrintf("NextToken: PUSHBACK - returning pushed token %s, ch='%c', position=%d", tok.Type, l.ch, l.position)

		// Update previous token for regex context determination
		l.prevToken = tok.Type

		return tok
	}

	var tok Token

	// --- MODIFIED: Don't skip whitespace inside template literals ---
	if !l.inTemplate || l.braceDepth > 0 {
		l.skipWhitespace()
	}

	// Capture token start position *after* skipping whitespace
	startLine := l.line
	startCol := l.column
	startPos := l.position

	// --- NEW: Handle template literal state ---
	// IMPORTANT: Handle template literals FIRST, before checking for invalid Unicode.
	// Format control characters (like U+180E) are allowed inside template literals
	// per ECMAScript spec section 11.1.
	if l.inTemplate && l.braceDepth == 0 {
		// We're inside a template literal but not in an interpolation
		// Check if we're at the start of an interpolation or template string
		if l.ch == '$' && l.peekChar() == '{' {
			// Start of interpolation: ${
			literal := l.input[startPos : l.position+2] // "${"
			l.readChar()                                // Consume '$'
			l.readChar()                                // Consume '{'
			l.braceDepth = 1                            // Start tracking braces
			// A regex may start the substitution: `${x} ${/b/.source}` (#707).
			l.prevToken = TEMPLATE_INTERPOLATION
			return Token{
				Type:     TEMPLATE_INTERPOLATION,
				Literal:  literal,
				Line:     startLine,
				Column:   startCol,
				StartPos: startPos,
				EndPos:   l.position,
			}
		} else if l.ch == '`' {
			// End of template literal - handle it directly here
			debugPrintf("NextToken: TEMPLATE MODE - calling readTemplateLiteral for closing backtick, ch='%c', position=%d", l.ch, l.position)
			result := l.readTemplateLiteral(startLine, startCol, startPos)
			l.prevToken = result.Type
			debugPrintf("NextToken: TEMPLATE MODE - got result from readTemplateLiteral, result=%s, ch='%c', position=%d", result.Type, l.ch, l.position)
			debugPrintf("NextToken: TEMPLATE MODE - about to return result")
			debugPrintf("NextToken: TEMPLATE MODE - RETURNING NOW")
			return result
		} else {
			// Read template string content
			result := l.readTemplateString(startLine, startCol, startPos)
			l.prevToken = result.Type
			return result
		}
	}

	// --- Check for invalid Unicode characters in token stream ---
	// This check comes AFTER template literal handling because format control
	// characters are allowed inside template literals per ECMAScript spec.
	if l.ch >= 128 {
		remaining := []byte(l.input[l.position:])
		r, size := utf8.DecodeRune(remaining)
		if r != utf8.RuneError && isInvalidInTokenStream(r) {
			// This is a Format control character that should not appear in token stream
			illegalLiteral := string(r)
			illegalToken := Token{
				Type:     ILLEGAL,
				Literal:  illegalLiteral,
				Line:     startLine,
				Column:   startCol,
				StartPos: startPos,
				EndPos:   startPos + size,
			}
			// Skip the invalid character
			for i := 0; i < size; i++ {
				l.readChar()
			}
			return illegalToken
		}
	}

	// --- MODIFIED: Handle closing braces in interpolation mode ---
	if l.inTemplate && l.braceDepth > 0 && l.ch == '}' {
		l.braceDepth--
		if l.braceDepth == 0 {
			// End of interpolation, back to template string mode
			literal := charString(l.ch)
			l.readChar()
			return Token{
				Type:     RBRACE,
				Literal:  literal,
				Line:     startLine,
				Column:   startCol,
				StartPos: startPos,
				EndPos:   l.position,
			}
		}
		// Fall through to normal brace handling
	}

	// --- MODIFIED: Track opening braces in interpolation mode ---
	if l.inTemplate && l.braceDepth > 0 && l.ch == '{' {
		l.braceDepth++
		// Fall through to normal brace handling
	}

	switch l.ch {
	case '=':
		if l.peekChar() == '=' {
			l.readChar() // Consume '='
			if l.peekChar() == '=' {
				l.readChar()                                // Consume second '='
				literal := l.input[startPos : l.position+1] // Read the actual '==='
				l.readChar()                                // Advance past '='
				tok = Token{Type: STRICT_EQ, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else {
				literal := l.input[startPos : l.position+1] // Read the actual '=='
				l.readChar()                                // Advance past '='
				tok = Token{Type: EQ, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			}
		} else if l.peekChar() == '>' {
			l.readChar()                                // Consume '>'
			literal := l.input[startPos : l.position+1] // Read the actual '=>'
			l.readChar()                                // Advance past '>'
			tok = Token{Type: ARROW, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else {
			literal := charString(l.ch) // Just '='
			l.readChar()                // Advance past '='
			tok = Token{Type: ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '!':
		if l.peekChar() == '=' {
			l.readChar() // Consume '='
			if l.peekChar() == '=' {
				l.readChar()                                // Consume second '='
				literal := l.input[startPos : l.position+1] // Read the actual '!=='
				l.readChar()                                // Advance past '='
				tok = Token{Type: STRICT_NOT_EQ, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else {
				literal := l.input[startPos : l.position+1] // Read the actual '!='
				l.readChar()                                // Advance past '='
				tok = Token{Type: NOT_EQ, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			}
		} else {
			literal := charString(l.ch) // Just '!'
			l.readChar()                // Advance past '!'
			tok = Token{Type: BANG, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '+':
		if l.peekChar() == '=' { // Check for +=
			l.readChar()                                // Consume '='
			literal := l.input[startPos : l.position+1] // Read the actual '+='
			l.readChar()                                // Advance past '='
			tok = Token{Type: PLUS_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else if l.peekChar() == '+' { // Check for ++
			l.readChar()                                // Consume second '+'
			literal := l.input[startPos : l.position+1] // Read the actual '++'
			l.readChar()                                // Advance past '+'
			tok = Token{Type: INC, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else {
			literal := charString(l.ch) // Just '+'
			l.readChar()                // Advance past '+'
			tok = Token{Type: PLUS, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '-':
		if l.peekChar() == '=' { // Check for -=
			l.readChar()                                // Consume '='
			literal := l.input[startPos : l.position+1] // Read the actual '-='
			l.readChar()                                // Advance past '='
			tok = Token{Type: MINUS_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else if l.peekChar() == '-' { // Check for --
			l.readChar()                                // Consume second '-'
			literal := l.input[startPos : l.position+1] // Read the actual '--'
			l.readChar()                                // Advance past '-'
			tok = Token{Type: DEC, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else {
			literal := charString(l.ch) // Just '-'
			l.readChar()                // Advance past '-'
			tok = Token{Type: MINUS, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '*':
		if l.peekChar() == '*' { // Potential ** or **=
			// Look two chars ahead for '='
			secondCharPos := l.readPosition + 1
			var thirdChar byte = 0
			if secondCharPos < len(l.input) {
				thirdChar = l.input[secondCharPos]
			}

			if thirdChar == '=' { // Check for **=
				l.readChar()                                // Consume second *
				l.readChar()                                // Consume =
				literal := l.input[startPos : l.position+1] // Read "**="
				l.readChar()                                // Advance past =
				tok = Token{Type: EXPONENT_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else { // Just **
				l.readChar()                                // Consume second *
				literal := l.input[startPos : l.position+1] // Read "**"
				l.readChar()                                // Advance past second *
				tok = Token{Type: EXPONENT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			}
		} else if l.peekChar() == '=' { // Check for *=
			l.readChar()                                // Consume =
			literal := l.input[startPos : l.position+1] // Read "*="
			l.readChar()                                // Advance past =
			tok = Token{Type: ASTERISK_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else { // Just *
			literal := charString(l.ch) // Read "*"
			l.readChar()                // Advance past *
			tok = Token{Type: ASTERISK, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '/':
		if l.peekChar() == '/' {
			l.skipComment()      // Skips to the end of the line or EOF
			return l.NextToken() // Recursively call NextToken to get the token after the comment
		} else if l.peekChar() == '*' {
			commentStart := l.position
			if !l.skipMultilineComment() { // Skips until '*/' or EOF
				// Unterminated comment, return an ILLEGAL token
				literal := "Unterminated multiline comment"
				// Use start position of the '/*' but the error ends at current position (EOF)
				tok = Token{Type: ILLEGAL, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
				return tok // Explicitly return, don't advance char
			}
			l.recordDocComment(commentStart, l.position)
			return l.NextToken() // Get the token after the multiline comment
		} else if l.forceRegexContext || canBeRegexStart(l.prevToken) {
			// Check for regex context BEFORE /= - patterns like /=/ are valid regex
			// forceRegexContext is set by parser after statement-ending braces
			l.forceRegexContext = false // Reset the flag
			debugPrintf("Attempting regex parse: prevToken=%s, position=%d", l.prevToken, l.position)
			// Try to read as regex literal
			pattern, flags, success, foundComplete := l.readRegexLiteral()
			if success {
				// Successfully read regex literal - skip any whitespace that follows
				l.skipWhitespace()
				literal := "/" + pattern + "/" + flags
				tok = Token{Type: REGEX_LITERAL, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else if foundComplete {
				// Found a complete regex pattern but with invalid flags/format
				// This is an error, not a division operator
				// Skip past the invalid regex content to avoid infinite loop
				l.readChar() // Advance past the opening '/'
				for l.ch != 0 && l.ch != '/' && l.ch != '\n' && l.ch != '\r' {
					if l.ch == '\\' {
						l.readChar() // Skip escaped char
					}
					l.readChar()
				}
				if l.ch == '/' {
					l.readChar() // Skip closing '/'
					// Skip any flags
					for isLetter(l.ch) {
						l.readChar()
					}
				}
				literal := "Invalid regex literal"
				tok = Token{Type: ILLEGAL, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else {
				// Failed to find complete regex pattern - backtrack and treat as division
				// readRegexLiteral already restored the lexer state
				literal := charString(l.ch) // Just '/'
				l.readChar()                // Advance past '/'
				tok = Token{Type: SLASH, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			}
		} else if l.peekChar() == '=' { // Check for /= only when NOT in regex context
			l.readChar()                                // Consume '='
			literal := l.input[startPos : l.position+1] // Read the actual '/='
			l.readChar()                                // Advance past '='
			tok = Token{Type: SLASH_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else {
			// Context doesn't allow regex, treat as division operator
			literal := charString(l.ch) // Just '/'
			l.readChar()                // Advance past '/'
			tok = Token{Type: SLASH, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '&':
		peek := l.peekChar()
		if peek == '&' { // Logical AND or Logical AND Assignment
			l.readChar()             // Consume second '&'
			if l.peekChar() == '=' { // Check for &&=
				l.readChar()                                // Consume '='
				literal := l.input[startPos : l.position+1] // Read "&&="
				l.readChar()                                // Advance past '='
				tok = Token{Type: LOGICAL_AND_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else { // Just &&
				literal := l.input[startPos : l.position+1] // Read "&&"
				l.readChar()                                // Advance past second '&'
				tok = Token{Type: LOGICAL_AND, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			}
		} else if peek == '=' { // Bitwise AND Assignment &=
			l.readChar()                                // Consume '='
			literal := l.input[startPos : l.position+1] // Read "&="
			l.readChar()                                // Advance past '='
			tok = Token{Type: BITWISE_AND_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else { // Bitwise AND &
			literal := charString(l.ch) // Read "&"
			l.readChar()                // Advance past '&'
			tok = Token{Type: BITWISE_AND, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '|':
		peek := l.peekChar()
		if peek == '|' { // Logical OR or Logical OR Assignment
			l.readChar()             // Consume second '|'
			if l.peekChar() == '=' { // Check for ||=
				l.readChar()                                // Consume '='
				literal := l.input[startPos : l.position+1] // Read "||="
				l.readChar()                                // Advance past '='
				tok = Token{Type: LOGICAL_OR_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else { // Just ||
				literal := l.input[startPos : l.position+1] // Read "||"
				l.readChar()                                // Advance past second '|'
				tok = Token{Type: LOGICAL_OR, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			}
		} else if peek == '=' { // Bitwise OR Assignment |=
			l.readChar()                                // Consume '='
			literal := l.input[startPos : l.position+1] // Read "|="
			l.readChar()                                // Advance past '='
			tok = Token{Type: BITWISE_OR_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else { // Single '|' is Union Type / Bitwise OR (Let's prioritize Union for now, maybe reconsider if needed)
			literal := charString(l.ch)
			l.readChar()
			// For now, assume PIPE for type context. If needed later, parser context can disambiguate.
			tok = Token{Type: PIPE, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			// Alternative: tok = Token{Type: BITWISE_OR, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '^':
		if l.peekChar() == '=' { // Bitwise XOR Assignment ^=
			l.readChar()                                // Consume '='
			literal := l.input[startPos : l.position+1] // Read "^="
			l.readChar()                                // Advance past '='
			tok = Token{Type: BITWISE_XOR_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else { // Bitwise XOR ^
			literal := charString(l.ch) // Read "^"
			l.readChar()                // Advance past '^'
			tok = Token{Type: BITWISE_XOR, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '~': // Bitwise NOT ~
		literal := charString(l.ch) // Read "~"
		l.readChar()                // Advance past '~'
		tok = Token{Type: BITWISE_NOT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
	case '@': // Decorator prefix
		literal := charString(l.ch)
		l.readChar()
		tok = Token{Type: AT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}

	case '<':
		// Check if next non-whitespace character is '=' for <=
		peekAfterWS := l.skipWhitespaceAndPeek()
		if peekAfterWS == '=' { // Less than or equal <=
			l.skipWhitespace()                          // Actually consume the whitespace
			l.readChar()                                // Consume '='
			literal := l.input[startPos : l.position+1] // Read the actual '<='
			l.readChar()                                // Advance past '='
			tok = Token{Type: LE, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else if peekAfterWS == '<' { // Left shift << or Left shift assignment <<=
			l.skipWhitespace() // Actually consume the whitespace
			l.readChar()       // Consume second '<'
			peek2AfterWS := l.skipWhitespaceAndPeek()
			if peek2AfterWS == '=' { // Check for <<=
				l.skipWhitespace()                          // Actually consume the whitespace
				l.readChar()                                // Consume '='
				literal := l.input[startPos : l.position+1] // Read "<<="
				l.readChar()                                // Advance past '='
				tok = Token{Type: LEFT_SHIFT_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else { // Just <<
				literal := l.input[startPos : l.position+1] // Read "<<"
				l.readChar()                                // Advance past second '<'
				tok = Token{Type: LEFT_SHIFT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			}
		} else { // Just Less than <
			literal := charString(l.ch) // Just '<'
			l.readChar()                // Advance past '<'
			tok = Token{Type: LT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '>':
		// Check for multi-character operators starting with >
		// ECMAScript requires no whitespace between characters of compound tokens
		if l.peekChar() == '=' { // >=
			l.readChar()
			literal := l.input[startPos : l.position+1]
			l.readChar()
			tok = Token{Type: GE, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else if l.peekChar() == '>' { // >> or >>> or >>= or >>>=
			l.readChar()             // Consume second '>'
			if l.peekChar() == '>' { // >>> or >>>=
				l.readChar()             // Consume third '>'
				if l.peekChar() == '=' { // >>>=
					l.readChar()
					literal := l.input[startPos : l.position+1]
					l.readChar()
					tok = Token{Type: UNSIGNED_RIGHT_SHIFT_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
				} else { // >>>
					literal := l.input[startPos : l.position+1]
					l.readChar()
					tok = Token{Type: UNSIGNED_RIGHT_SHIFT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
				}
			} else if l.peekChar() == '=' { // >>=
				l.readChar()
				literal := l.input[startPos : l.position+1]
				l.readChar()
				tok = Token{Type: RIGHT_SHIFT_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else { // >>
				literal := l.input[startPos : l.position+1]
				l.readChar()
				tok = Token{Type: RIGHT_SHIFT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			}
		} else { // Just >
			literal := charString(l.ch)
			l.readChar()
			tok = Token{Type: GT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case ';':
		literal := charString(l.ch)
		l.readChar()
		tok = Token{Type: SEMICOLON, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
	case ':':
		literal := charString(l.ch)
		l.readChar()
		tok = Token{Type: COLON, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
	case ',':
		literal := charString(l.ch)
		l.readChar()
		tok = Token{Type: COMMA, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
	case '(':
		literal := charString(l.ch)
		l.readChar()
		tok = Token{Type: LPAREN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
	case ')':
		literal := charString(l.ch)
		l.readChar()
		tok = Token{Type: RPAREN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
	case '{':
		literal := charString(l.ch)
		l.readChar()
		tok = Token{Type: LBRACE, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
	case '}':
		literal := charString(l.ch)
		l.readChar()
		tok = Token{Type: RBRACE, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
	case '[':
		literal := charString(l.ch)
		l.readChar()
		tok = Token{Type: LBRACKET, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
	case ']':
		literal := charString(l.ch)
		l.readChar()
		tok = Token{Type: RBRACKET, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
	case '"': // Double quoted string
		l.diags = nil
		literal, hasEscape, _ := l.readString('"')
		endPos := l.position // readString advances past the closing quote if successful
		tok = Token{Type: STRING, Literal: literal, HasEscape: hasEscape, LegacyOctal: l.stringLegacyOctal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: endPos, Diags: l.takeDiags()}
	case '\'': // Single quoted string
		l.diags = nil
		literal, hasEscape, _ := l.readString('\'')
		endPos := l.position // readString advances past the closing quote if successful
		tok = Token{Type: STRING, Literal: literal, HasEscape: hasEscape, LegacyOctal: l.stringLegacyOctal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: endPos, Diags: l.takeDiags()}
	case '?':
		peek := l.peekChar()
		if peek == '?' { // Nullish Coalescing ?? or Assignment ??=
			l.readChar()             // Consume second '?'
			if l.peekChar() == '=' { // Check for ??=
				l.readChar()                                // Consume '='
				literal := l.input[startPos : l.position+1] // Read "??="
				l.readChar()                                // Advance past '='
				tok = Token{Type: COALESCE_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else { // Just ??
				literal := l.input[startPos : l.position+1] // Read "??"
				l.readChar()                                // Advance past second '?'
				tok = Token{Type: COALESCE, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			}
		} else if peek == '.' && !isDigit(l.peekCharN(2)) { // Optional Chaining ?. (not followed by digit)
			// Per ECMAScript: OptionalChainingPunctuator :: ?. [lookahead ∉ DecimalDigit]
			l.readChar()                                // Consume '.'
			literal := l.input[startPos : l.position+1] // Read "?."
			l.readChar()                                // Advance past '.'
			tok = Token{Type: OPTIONAL_CHAINING, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else { // Original ternary operator ? (or ?.digit which is ternary + decimal number)
			literal := charString(l.ch)
			l.readChar()
			tok = Token{Type: QUESTION, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '.':
		if l.peekChar() == '.' {
			l.readChar() // Consume second '.'
			if l.peekChar() == '.' {
				l.readChar()                                // Consume third '.'
				literal := l.input[startPos : l.position+1] // Read the actual '...'
				l.readChar()                                // Advance past '.'
				tok = Token{Type: SPREAD, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
			} else {
				// Sequence like '..' is illegal. Treat the first dot as DOT.
				// We already consumed the second dot, so don't need SetPosition.
				// We just need to create the token for the *first* dot.
				literal := string(l.input[startPos])
				// Reset lexer to be positioned *after* the first dot for the next token
				l.SetPosition(startPos + 1) // This resets l.ch, l.position, l.readPosition, but NOT line/col
				// Manually fix column as SetPosition doesn't handle it well
				// We know we are on the same line, just one char after the start.
				l.line = startLine
				l.column = startCol + 1
				tok = Token{Type: DOT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: startPos + 1}
			}
		} else if isDigit(l.peekChar()) {
			// Decimal number starting with dot: .123 => 0.123
			tok = l.numberToken(startLine, startCol, startPos)
		} else {
			// Just a single dot
			literal := charString(l.ch)
			l.readChar()
			tok = Token{Type: DOT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '%':
		if l.peekChar() == '=' { // Check for %=
			l.readChar()                                // Consume '='
			literal := l.input[startPos : l.position+1] // Read "%="
			l.readChar()                                // Advance past '='
			tok = Token{Type: REMAINDER_ASSIGN, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else {
			literal := charString(l.ch) // Just '%'
			l.readChar()                // Advance past '%'
			tok = Token{Type: REMAINDER, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	case '`': // Template literal backtick
		debugPrintf("NextToken: SWITCH CASE ` - calling readTemplateLiteral, ch='%c', position=%d", l.ch, l.position)
		result := l.readTemplateLiteral(startLine, startCol, startPos)
		debugPrintf("NextToken: SWITCH CASE ` - got result from readTemplateLiteral, result=%s, ch='%c', position=%d", result.Type, l.ch, l.position)
		debugPrintf("NextToken: SWITCH CASE ` - about to return result")
		return result
	case 0: // EOF
		tok = Token{Type: EOF, Literal: "", Line: startLine, Column: startCol, StartPos: startPos, EndPos: startPos}
	default:
		if l.canStartIdentifier() {
			l.identInvalidEscape = false
			literal, hasEscape := l.readIdentifierWithUnicode() // Consumes letters/digits/_/$/unicode escapes/unicode chars
			// If identifier contains escape sequences, it should NOT be treated as a keyword
			tokType := IDENT
			if l.identInvalidEscape {
				tokType = ILLEGAL
			} else if !hasEscape {
				tokType = LookupIdent(literal)
			}
			// readIdentifierWithUnicode leaves l.position *after* the last char of the identifier.
			// HasEscape lets the parser reject an escaped reserved word used as an identifier.
			tok = Token{Type: tokType, Literal: literal, HasEscape: hasEscape, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		} else if isDigit(l.ch) {
			tok = l.numberToken(startLine, startCol, startPos)
		} else if l.ch == '#' {
			if l.peekChar() == '!' && l.line == 1 && (l.position == 0 || (l.position == 1 && startPos == 0)) {
				// Hashbang comment - only valid at very start of file
				l.skipHashbangComment()
				l.skipWhitespace()   // Skip any whitespace after the hashbang comment
				return l.NextToken() // Get the next token after the comment
			} else {
				// Try to read a private identifier: #identifier (including Unicode escapes)
				l.readChar() // Consume '#'

				// Save position in case we need to backtrack
				savedPosition := l.position
				savedCh := l.ch

				// Try to read an identifier (including Unicode escapes)
				l.identInvalidEscape = false
				identifierPart, _ := l.readIdentifierWithUnicode()

				if identifierPart != "" && l.identInvalidEscape {
					tok = Token{Type: ILLEGAL, Literal: "#" + identifierPart, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
				} else if identifierPart != "" {
					// Successfully read an identifier part
					literal := "#" + identifierPart
					tok = Token{Type: PRIVATE_IDENT, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
				} else {
					// No valid identifier after '#' - restore position and treat as illegal
					l.position = savedPosition
					l.ch = savedCh
					literal := string('#')
					tok = Token{Type: ILLEGAL, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
				}
			}
		} else {
			// Illegal character
			literal := charString(l.ch)
			size := 1
			if l.ch >= utf8.RuneSelf {
				// A non-ASCII character is one token, whatever its byte length.
				r, n := utf8.DecodeRuneInString(l.input[l.position:])
				literal, size = string(r), n
			}
			for i := 0; i < size; i++ {
				l.readChar() // Consume the illegal character
			}
			tok = Token{Type: ILLEGAL, Literal: literal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position}
		}
	}

	debugPrintf("NextToken: END - returning tok=%s, literal=%s", tok.Type, tok.Literal)
	debugPrintf("Token: %s, %s, %d, %d, %d, %d", tok.Type, tok.Literal, tok.Line, tok.Column, tok.StartPos, tok.EndPos)

	// Update previous token for regex context determination
	l.prevToken = tok.Type

	return tok
}

// readIdentifier reads an identifier (letters, digits, _) and advances the lexer's position.
// It returns the literal string found.
func (l *Lexer) readIdentifier() string {
	startPos := l.position
	for isLetter(l.ch) || isDigit(l.ch) || l.ch == '_' || l.ch == '$' {
		l.readChar()
	}
	return l.input[startPos:l.position]
}

// readIdentifierWithUnicode reads an identifier that may contain unicode escape sequences
// or Unicode characters, and returns the resolved identifier string (e.g., "\u0064o" becomes "do")
func (l *Lexer) readIdentifierWithUnicode() (string, bool) {
	startPos := l.position

	// Fast path: try to read a pure ASCII identifier (99%+ of cases)
	// This avoids strings.Builder allocation entirely
	for l.ch != 0 {
		if l.ch == '\\' || l.ch >= 128 {
			// Need slow path - unicode escape or non-ASCII character
			break
		}
		if isLetter(l.ch) || isDigit(l.ch) || l.ch == '_' || l.ch == '$' {
			l.readChar()
		} else {
			// End of identifier
			break
		}
	}

	// Check if we completed without hitting unicode
	if l.ch != '\\' && l.ch < 128 {
		// Pure ASCII identifier - return slice of input (zero allocation)
		return l.input[startPos:l.position], false
	}

	// Slow path: we hit a unicode escape or non-ASCII character
	// Copy what we've scanned so far into a Builder
	var result strings.Builder
	result.WriteString(l.input[startPos:l.position])
	hasEscape := false

	for l.ch != 0 {
		if l.ch == '\\' && l.peekChar() == 'u' {
			hasEscape = true
			// Parse unicode escape sequence \uXXXX or \u{...}
			l.readChar() // consume '\'
			l.readChar() // consume 'u'

			var unicodeHex string
			var validUnicode bool

			if l.ch == '{' {
				// \u{XXXX} format - variable length
				l.readChar() // consume '{'
				for l.ch != 0 && l.ch != '}' && isHexDigit(l.ch) {
					unicodeHex += charString(l.ch)
					l.readChar()
				}
				if l.ch == '}' {
					l.readChar() // consume '}'
					validUnicode = len(unicodeHex) > 0
				}
			} else {
				// \uXXXX format - exactly 4 hex digits
				for i := 0; i < 4; i++ {
					if l.ch != 0 && isHexDigit(l.ch) {
						unicodeHex += charString(l.ch)
						l.readChar()
					} else {
						break
					}
				}
				validUnicode = len(unicodeHex) == 4
			}

			if validUnicode {
				// Convert hex to rune
				if codePoint, err := strconv.ParseInt(unicodeHex, 16, 32); err == nil {
					r := rune(codePoint)
					// Check if the Unicode character is valid for identifiers
					if result.Len() == 0 {
						// First character - must be ID_Start
						if isUnicodeIDStart(r) {
							result.WriteRune(r)
							continue
						} else {
							// Invalid start character - fall back to literal
							l.identInvalidEscape = true
							result.WriteString("\\u")
							if unicodeHex != "" {
								result.WriteString(unicodeHex)
							}
							break
						}
					} else {
						// Continuation character - must be ID_Continue
						if isUnicodeIDContinue(r) {
							result.WriteRune(r)
							continue
						} else {
							// Invalid continue character: the escape was already
							// consumed, so the identifier is malformed.
							l.identInvalidEscape = true
							break
						}
					}
				} else {
					// Invalid hex - fall back to literal
					l.identInvalidEscape = true
					result.WriteString("\\u")
					result.WriteString(unicodeHex)
					break
				}
			} else {
				// Invalid unicode escape - fall back to literal
				l.identInvalidEscape = true
				result.WriteString("\\u")
				if unicodeHex != "" {
					result.WriteString(unicodeHex)
				}
				break
			}
		} else {
			// Check if current position starts a Unicode character
			if l.ch >= 128 { // Non-ASCII character
				// Read UTF-8 rune
				remaining := []byte(l.input[l.position:])
				r, size := utf8.DecodeRune(remaining)
				if r == utf8.RuneError {
					// Invalid UTF-8, treat as illegal
					break
				}

				// Check if this Unicode character is valid for identifiers
				if result.Len() == 0 {
					// First character - must be ID_Start
					if isUnicodeIDStart(r) {
						result.WriteRune(r)
						// Advance position by the UTF-8 character size
						for i := 0; i < size; i++ {
							l.readChar()
						}
					} else {
						// Not a valid identifier start character
						break
					}
				} else {
					// Continuation character - must be ID_Continue
					if isUnicodeIDContinue(r) {
						result.WriteRune(r)
						// Advance position by the UTF-8 character size
						for i := 0; i < size; i++ {
							l.readChar()
						}
					} else {
						// Not a valid identifier continue character
						break
					}
				}
			} else {
				// ASCII character - use existing logic
				if result.Len() == 0 {
					// First character
					if isLetter(l.ch) || l.ch == '$' {
						result.WriteByte(l.ch)
						l.readChar()
					} else {
						break
					}
				} else {
					// Continuation character
					if isLetter(l.ch) || isDigit(l.ch) || l.ch == '_' || l.ch == '$' {
						result.WriteByte(l.ch)
						l.readChar()
					} else if l.ch == '\\' && l.peekChar() == 'u' {
						// Unicode escape sequence - continue to top of loop to handle it
						continue
					} else {
						break
					}
				}
			}
		}
	}

	return wtf8.JoinSurrogatePairs(result.String()), hasEscape
}

// numberToken scans a numeric literal into a NUMBER or BIGINT token, or an
// ILLEGAL token whose Literal is the error message.
func (l *Lexer) numberToken(startLine, startCol, startPos int) Token {
	l.diags = nil
	literal, isBigInt, legacyOctal, errMsg := l.readNumber()
	typ := NUMBER
	switch {
	case errMsg != "":
		typ, literal = ILLEGAL, errMsg
	case isBigInt:
		typ = BIGINT
	}
	return Token{Type: typ, Literal: literal, LegacyOctal: legacyOctal, Line: startLine, Column: startCol, StartPos: startPos, EndPos: l.position, Diags: l.takeDiags()}
}

// readNumber scans a NumericLiteral (ECMAScript 12.9.3) starting at a digit,
// or at a '.' that is followed by a digit. It returns the raw literal text
// (including any BigInt 'n' suffix), whether the literal is a BigInt, whether
// it is a LegacyOctalIntegerLiteral / NonOctalDecimalIntegerLiteral (which
// strict mode code must reject), and a non-empty error message when the
// source is not a valid numeric literal - misplaced separators, a prefix
// with no digits, a leading-zero or fractional BigInt, or a literal
// immediately followed by an IdentifierStart or DecimalDigit.
func (l *Lexer) readNumber() (literal string, isBigInt bool, legacyOctal bool, errMsg string) {
	startPos := l.position

	fail := func(msg string) (string, bool, bool, string) {
		// Swallow the rest of the malformed literal so it yields one error.
		for isDigit(l.ch) || isLetter(l.ch) || l.ch == '$' {
			l.readChar()
		}
		return l.input[startPos:l.position], false, false, msg
	}

	// digits consumes a run of digits of the given base, with numeric
	// separators allowed only between two digits. It reports how many
	// digits were read and false on a misplaced separator.
	digits := func(base int) (int, bool) {
		n := 0
		for {
			if isDigitForBase(l.ch, base) {
				n++
				l.readChar()
			} else if l.ch == '_' {
				if n == 0 || !isDigitForBase(l.peekChar(), base) {
					return n, false
				}
				l.readChar()
			} else {
				return n, true
			}
		}
	}

	const badSeparator = "Numeric separators are only allowed between digits"
	intOnly := true
	leadingZero := false

	switch {
	case l.ch == '.':
		intOnly = false
		l.readChar()
		if _, ok := digits(10); !ok {
			return fail(badSeparator)
		}
	case l.ch == '0' && strings.IndexByte("xXoObB", l.peekChar()) >= 0:
		base := 16
		switch l.peekChar() {
		case 'o', 'O':
			base = 8
		case 'b', 'B':
			base = 2
		}
		l.readChar()
		l.readChar()
		n, ok := digits(base)
		if !ok {
			return fail(badSeparator)
		}
		if n == 0 {
			// tsc reports the missing digit and still yields a numeric literal.
			switch base {
			case 16:
				l.diagHere("TS1125", msgHexDigitExpected)
			case 2:
				l.diagHere("TS1177", "Binary digit expected.")
			default:
				l.diagHere("TS1178", "Octal digit expected.")
			}
			return "0", false, false, ""
		}
		if l.ch == 'n' {
			l.readChar()
			isBigInt = true
		}
		return l.finishNumber(startPos, isBigInt, false)
	case l.ch == '0' && isDigit(l.peekChar()):
		// LegacyOctalIntegerLiteral, or NonOctalDecimalIntegerLiteral once an
		// 8 or 9 appears. Neither admits separators or a BigInt suffix.
		leadingZero = true
		octal := true
		l.readChar()
		for isDigit(l.ch) {
			if l.ch >= '8' {
				octal = false
			}
			l.readChar()
		}
		if l.ch == '_' {
			return fail("Numeric separators are not allowed in numbers with a leading zero")
		}
		if l.ch == 'n' {
			return fail("BigInt literals cannot have a leading zero")
		}
		if octal {
			return l.finishNumber(startPos, false, true)
		}
	case l.ch == '0':
		l.readChar()
		if l.ch == '_' {
			return fail("Numeric separators are not allowed after a leading 0")
		}
	default:
		if _, ok := digits(10); !ok {
			return fail(badSeparator)
		}
	}

	if intOnly && l.ch == '.' {
		intOnly = false
		l.readChar()
		if l.ch == '_' {
			return fail(badSeparator)
		}
		if _, ok := digits(10); !ok {
			return fail(badSeparator)
		}
	}

	if l.ch == 'e' || l.ch == 'E' {
		intOnly = false
		l.readChar()
		if l.ch == '+' || l.ch == '-' {
			l.readChar()
		}
		n, ok := digits(10)
		if !ok {
			return fail(badSeparator)
		}
		if n == 0 {
			l.diagHere("TS1124", "Digit expected.")
			return "0", false, false, ""
		}
	}

	if l.ch == 'n' {
		if !intOnly {
			return fail("A BigInt literal must be an integer")
		}
		if leadingZero {
			return fail("BigInt literals cannot have a leading zero")
		}
		l.readChar()
		isBigInt = true
	}
	return l.finishNumber(startPos, isBigInt, leadingZero)
}

// finishNumber enforces that the SourceCharacter immediately following a
// NumericLiteral is neither an IdentifierStart nor a DecimalDigit (so `3in`
// and `0b12` are errors rather than two tokens).
func (l *Lexer) finishNumber(startPos int, isBigInt, legacyOctal bool) (string, bool, bool, string) {
	next := l.ch
	bad := isDigit(next) || isLetter(next) || next == '$' || next == '\\'
	if !bad && next >= 0x80 {
		r, _ := utf8.DecodeRuneInString(l.input[l.position:])
		bad = isUnicodeIDStart(r)
	}
	if bad {
		for isDigit(l.ch) || isLetter(l.ch) || l.ch == '$' {
			l.readChar()
		}
		return l.input[startPos:l.position], false, false, "An identifier or keyword cannot immediately follow a numeric literal"
	}
	return l.input[startPos:l.position], isBigInt, legacyOctal, ""
}

// diagAtOffset records a scanner diagnostic at byte offset off, which must lie
// on the current line at or after the current character.
func (l *Lexer) diagAtOffset(off int, code, msg string) {
	col := l.column + (off - l.position)
	if col < 1 {
		col = 1
	}
	l.diags = append(l.diags, TokenDiag{Line: l.line, Column: col, StartPos: off, Code: code, Msg: msg})
}

// diagHere records a scanner diagnostic at the current character.
func (l *Lexer) diagHere(code, msg string) { l.diagAtOffset(l.position, code, msg) }

// diagNext records a scanner diagnostic at the character after the current one.
func (l *Lexer) diagNext(code, msg string) { l.diagAtOffset(l.readPosition, code, msg) }

// takeDiags returns and clears the collected scanner diagnostics.
func (l *Lexer) takeDiags() []TokenDiag {
	d := l.diags
	l.diags = nil
	return d
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	default:
		return int(c-'A') + 10
	}
}

const (
	msgHexDigitExpected  = "Hexadecimal digit expected."
	msgUnterminatedUni   = "Unterminated Unicode escape sequence."
	msgUnicodeOutOfRange = "An extended Unicode escape value must be between 0x0 and 0x10FFFF inclusive."
)

// readUnicodeBraceEscape scans the digits and closing brace of `\u{...}` per
// tsc's scanExtendedUnicodeEscape. The current character is the '{'. It returns
// the code point and whether the escape was valid; diagnostics go to l.diags.
func (l *Lexer) readUnicodeBraceEscape() (rune, bool) {
	valid := true
	digitsStart := l.readPosition
	n, v := 0, 0
	for isHexDigit(l.peekChar()) {
		l.readChar()
		n++
		if v <= 0x10FFFF {
			v = v*16 + hexVal(l.ch)
		}
	}
	if n == 0 {
		l.diagNext("TS1125", msgHexDigitExpected)
		valid = false
	} else if v > 0x10FFFF {
		l.diagAtOffset(digitsStart, "TS1198", msgUnicodeOutOfRange)
		valid = false
	}
	switch {
	case l.readPosition >= len(l.input):
		l.diagNext("TS1126", "Unexpected end of text.")
		valid = false
	case l.peekChar() == '}':
		l.readChar()
	default:
		l.diagNext("TS1199", msgUnterminatedUni)
		valid = false
	}
	return rune(v), valid
}

// readHexEscapeDigits consumes up to count hex digits (for \uXXXX and \xXX)
// and reports TS1125 at the first non-hex character. ok is false on error.
func (l *Lexer) readHexEscapeDigits(count int) (val int, ok bool) {
	for i := 0; i < count; i++ {
		if !isHexDigit(l.peekChar()) {
			l.diagNext("TS1125", msgHexDigitExpected)
			return 0, false
		}
		l.readChar()
		val = val*16 + hexVal(l.ch)
	}
	return val, true
}

func appendCodePoint(b *strings.Builder, cp int) {
	if cp >= 0xD800 && cp <= 0xDFFF {
		// WTF-8 encoding for lone surrogates
		b.WriteByte(byte(0xE0 | ((cp >> 12) & 0x0F)))
		b.WriteByte(byte(0x80 | ((cp >> 6) & 0x3F)))
		b.WriteByte(byte(0x80 | (cp & 0x3F)))
		return
	}
	b.WriteRune(rune(cp))
}

// diagOctalEscape reports tsc's TS1487 for the legacy octal escape whose first
// digit is the current character; the offset reported is the backslash.
func (l *Lexer) diagOctalEscape() {
	start := l.position - 1
	end := l.position + 1
	maxMore := 2
	if l.ch >= '4' {
		maxMore = 1
	}
	for i := 0; i < maxMore && end < len(l.input) && l.input[end] >= '0' && l.input[end] <= '7'; i++ {
		end++
	}
	v := 0
	for _, c := range []byte(l.input[l.position:end]) {
		v = v*8 + int(c-'0')
	}
	l.diagAtOffset(start, "TS1487", fmt.Sprintf("Octal escape sequences are not allowed. Use the syntax '\\x%02x'.", v))
}

// readString reads a string literal enclosed in the given quote character.
// It handles basic escape sequences: \n, \t, \r, \\, and escaped quotes.
// Returns the unescaped string content and a boolean indicating success.
// Success is false if the string is unterminated or contains an invalid escape sequence.
// Advances the lexer's position to *after* the closing quote if successful.
// readString scans a single/double-quoted string literal and returns its
// cooked value. The second return value is true iff the source contained any
// escape sequence or line continuation - callers that need to distinguish a
// literal exactly matching some raw text (e.g. Directive Prologue detection
// of "use strict", which must NOT recognize "use strict" or a
// backslash-newline line continuation per spec) need this alongside the
// cooked value, since the cooked value alone loses that distinction.
func (l *Lexer) readString(quote byte) (string, bool, bool) {
	var builder strings.Builder
	hasEscape := false
	l.stringLegacyOctal = false
	// Consume the opening quote
	l.readChar()

	for {
		// Check for termination conditions *before* processing the character
		if l.ch == quote {
			l.readChar() // Consume the closing quote
			if hasEscape {
				// Escapes are decoded per \uXXXX unit, so a lead+trail pair written
				// as two escapes must be joined into the one character it denotes.
				return wtf8.JoinSurrogatePairs(builder.String()), true, true
			}
			return builder.String(), hasEscape, true
		}
		if l.isEOF() { // EOF - use isEOF() to distinguish from literal null bytes
			// Unterminated string: tsc still produces the string token
			l.diagHere("TS1002", "Unterminated string literal.")
			return builder.String(), hasEscape, true
		}

		if l.ch == '\\' { // Handle escape sequence
			hasEscape = true
			l.readChar() // Consume the backslash

			// Check for Unicode line terminators (U+2028, U+2029) for line continuation
			// These are multi-byte UTF-8 sequences: U+2028 = E2 80 A8, U+2029 = E2 80 A9
			if l.ch == 0xE2 && l.position+2 < len(l.input) {
				remaining := []byte(l.input[l.position:])
				r, size := utf8.DecodeRune(remaining)
				if r == 0x2028 || r == 0x2029 {
					// Line continuation with Unicode line terminator - skip the terminator
					for i := 0; i < size; i++ {
						l.readChar()
					}
					continue // Continue parsing the string
				}
			}

			switch l.ch {
			case 'n':
				builder.WriteByte('\n')
			case 't':
				builder.WriteByte('\t')
			case 'r':
				builder.WriteByte('\r')
			case 'f':
				builder.WriteByte('\f') // Form feed (U+000C)
			case 'v':
				builder.WriteByte('\v') // Vertical tab (U+000B)
			case 'b':
				builder.WriteByte('\b') // Backspace (U+0008)
			case '0', '1', '2', '3', '4', '5', '6', '7':
				// LegacyOctalEscapeSequence \0 through \377. A lone \0 not
				// followed by a decimal digit is the (strict-safe) NUL escape.
				if l.ch != '0' || isDigit(l.peekChar()) {
					l.stringLegacyOctal = true
				}
				octalValue := int(l.ch - '0')
				// Check for more octal digits (up to 3 digits total)
				for i := 0; i < 2; i++ {
					next := l.peekChar()
					if next >= '0' && next <= '7' {
						newVal := octalValue*8 + int(next-'0')
						if newVal > 255 {
							break // Would overflow a byte, stop here
						}
						octalValue = newVal
						l.readChar()
					} else {
						break
					}
				}
				builder.WriteRune(rune(octalValue))
			case '8', '9':
				// NonOctalDecimalEscapeSequence: the digit itself, but a strict mode error.
				l.stringLegacyOctal = true
				builder.WriteByte(l.ch)
			case '\n':
				// Escaped newline: Already consumed by readChar before the switch.
				// Line count was updated. Do nothing else.
			case '\r':
				// Escaped carriage return: Already consumed by readChar before the switch.
				// Check for a subsequent LF in CRLF sequence.
				if l.peekChar() == '\n' {
					l.readChar() // Consume the LF
				}
				// Do nothing else.
			case '\\':
				builder.WriteByte('\\')
			case '/':
				builder.WriteByte('/') // Allow escaped forward slash
			case quote: // Handle escaped quote (' or ")
				builder.WriteByte(quote)
			case 'u':
				// Unicode escape sequence \uXXXX or \u{XXXX}
				if l.peekChar() == '{' {
					l.readChar() // consume '{'
					if cp, ok := l.readUnicodeBraceEscape(); ok {
						appendCodePoint(&builder, int(cp))
					}
				} else if cp, ok := l.readHexEscapeDigits(4); ok {
					appendCodePoint(&builder, cp)
				}
			case 'x':
				// Hexadecimal escape sequence \xXX. \xXX names a *code point*
				// (U+0000-U+00FF), which for 0x80-0xFF needs a 2-byte UTF-8
				// encoding (see paserati#425).
				if cp, ok := l.readHexEscapeDigits(2); ok {
					builder.WriteRune(rune(cp))
				}
			case 0: // EOF after backslash
				if l.isEOF() {
					l.diagHere("TS1126", "Unexpected end of text.")
				} else {
					builder.WriteByte(0)
				}
			default:
				// Identity escape sequence: In JavaScript (non-strict mode), unknown escape
				// sequences like \A, \z, etc. are treated as the character itself.
				// The backslash is simply ignored. This is per ECMAScript spec.
				builder.WriteByte(l.ch)
			}
		} else {
			// Regular character
			// Check for unescaped newline within the string, which is often illegal
			if l.ch == '\n' || l.ch == '\r' {
				// An unescaped newline ends the (unterminated) string; tsc still
				// produces the token and scanning resumes at the line break.
				l.diagHere("TS1002", "Unterminated string literal.")
				return builder.String(), hasEscape, true
			}
			builder.WriteByte(l.ch)
		}

		// Advance to the next character *after* processing the current one
		l.readChar()
	}
	// The loop should only be exited via the successful termination check (l.ch == quote)
	// or via returning false for errors. This point should not be reached.
}

// readRegexLiteral reads a regular expression literal /pattern/flags
// Returns the pattern and flags separately, and a boolean indicating success.
// Advances the lexer's position to *after* the closing slash and flags if successful.
// If unsuccessful, the lexer position is restored to before the opening slash.
func (l *Lexer) readRegexLiteral() (pattern string, flags string, success bool, foundComplete bool) {
	var patternBuilder strings.Builder
	var flagsBuilder strings.Builder

	// Save the current position in case we need to backtrack
	savedPosition := l.position
	savedReadPosition := l.readPosition
	savedCh := l.ch
	savedLine := l.line
	savedColumn := l.column

	debugPrintf("readRegexLiteral: starting at position %d, ch='%c'", l.position, l.ch)

	// Consume the opening slash
	l.readChar()

	// Track whether we're inside a character class [...]
	// Inside a character class, '/' is a literal character, not the closing delimiter
	inCharClass := false

	// Read the pattern
	for {
		// Check for termination conditions
		// Only '/' outside of a character class terminates the regex
		if l.ch == '/' && !inCharClass {
			// Found closing slash - now read flags
			l.readChar() // Consume the closing slash

			// Read flags (letters only)
			for isLetter(l.ch) {
				flagsBuilder.WriteByte(l.ch)
				l.readChar()
			}

			// RegularExpressionFlags is IdentifierPart*, so the flags run on
			// through digits, '$', non-ASCII identifier characters and
			// \u escapes - none of which is ever a valid flag (an escape is an
			// early error even when it spells one).
			if next, _ := utf8.DecodeRuneInString(l.input[l.position:]); l.ch == '\\' || l.ch == '$' ||
				isDigit(l.ch) || (next >= utf8.RuneSelf && isUnicodeIDContinue(next)) {
				l.position = savedPosition
				l.readPosition = savedReadPosition
				l.ch = savedCh
				l.line = savedLine
				l.column = savedColumn
				return "", "", false, true
			}

			// Validate flags - check for duplicates and invalid flags
			flagsStr := flagsBuilder.String()
			seenFlags := make(map[byte]bool)
			for i := 0; i < len(flagsStr); i++ {
				flag := flagsStr[i]
				// Valid JavaScript regex flags: d, g, i, m, s, u, v, y (#195)
				if !strings.ContainsRune("dgimsuvy", rune(flag)) {
					debugPrintf("readRegexLiteral: invalid flag '%c' found, backtracking", flag)
					// Backtrack on invalid flag
					l.position = savedPosition
					l.readPosition = savedReadPosition
					l.ch = savedCh
					l.line = savedLine
					l.column = savedColumn
					return "", "", false, true // Invalid flag but complete regex
				}
				if seenFlags[flag] {
					// Backtrack on duplicate flag
					l.position = savedPosition
					l.readPosition = savedReadPosition
					l.ch = savedCh
					l.line = savedLine
					l.column = savedColumn
					return "", "", false, true // Duplicate flag but complete regex
				}
				seenFlags[flag] = true
			}
			// `u` and `v` are mutually exclusive: a pattern is in Unicode mode
			// or UnicodeSets mode, never both.
			if seenFlags['u'] && seenFlags['v'] {
				l.position = savedPosition
				l.readPosition = savedReadPosition
				l.ch = savedCh
				l.line = savedLine
				l.column = savedColumn
				return "", "", false, true // Conflicting flags but complete regex
			}

			return patternBuilder.String(), flagsStr, true, true
		}

		if l.ch == 0 && l.position >= len(l.input) { // EOF (a NUL is an ordinary pattern character)
			// Backtrack on EOF
			l.position = savedPosition
			l.readPosition = savedReadPosition
			l.ch = savedCh
			l.line = savedLine
			l.column = savedColumn
			return "", "", false, false // Unterminated regex
		}

		if l.ch == '\n' || l.ch == '\r' {
			// Backtrack on newline
			l.position = savedPosition
			l.readPosition = savedReadPosition
			l.ch = savedCh
			l.line = savedLine
			l.column = savedColumn
			return "", "", false, false // Unescaped newline in regex
		}

		// Check for Unicode line terminators U+2028 (LS) and U+2029 (PS)
		// UTF-8: U+2028 = E2 80 A8, U+2029 = E2 80 A9
		if l.ch == 0xE2 && l.readPosition+1 < len(l.input) {
			if l.input[l.readPosition] == 0x80 &&
				(l.input[l.readPosition+1] == 0xA8 || l.input[l.readPosition+1] == 0xA9) {
				// Backtrack on Unicode line terminator
				l.position = savedPosition
				l.readPosition = savedReadPosition
				l.ch = savedCh
				l.line = savedLine
				l.column = savedColumn
				return "", "", false, false // Unicode line terminator in regex
			}
		}

		// A lone surrogate (reaching here as its 3-byte WTF-8 form, from
		// eval of a string) is an ordinary RegularExpressionChar.

		if l.ch == '\\' { // Handle escape sequences
			patternBuilder.WriteByte('\\')
			l.readChar() // Consume the backslash

			if l.ch == 0 && l.position >= len(l.input) { // EOF after backslash
				// Backtrack on EOF after backslash
				l.position = savedPosition
				l.readPosition = savedReadPosition
				l.ch = savedCh
				l.line = savedLine
				l.column = savedColumn
				return "", "", false, false // EOF after backslash
			}

			// Line terminator after backslash is also invalid
			if l.ch == '\n' || l.ch == '\r' {
				l.position = savedPosition
				l.readPosition = savedReadPosition
				l.ch = savedCh
				l.line = savedLine
				l.column = savedColumn
				return "", "", false, false // Line terminator after backslash
			}

			// Check for Unicode line terminators after backslash
			if l.ch == 0xE2 && l.readPosition+1 < len(l.input) {
				if l.input[l.readPosition] == 0x80 &&
					(l.input[l.readPosition+1] == 0xA8 || l.input[l.readPosition+1] == 0xA9) {
					l.position = savedPosition
					l.readPosition = savedReadPosition
					l.ch = savedCh
					l.line = savedLine
					l.column = savedColumn
					return "", "", false, false // Unicode line terminator after backslash
				}
			}

			// In regex, we preserve the escape sequence as-is
			// The regex engine will interpret it
			// Note: escaped characters don't affect inCharClass state
			patternBuilder.WriteByte(l.ch)
		} else {
			// Regular character - track character class state
			if l.ch == '[' && !inCharClass {
				inCharClass = true
			} else if l.ch == ']' && inCharClass {
				inCharClass = false
			}
			patternBuilder.WriteByte(l.ch)
		}

		l.readChar()
	}
}

// skipComment reads until the end of the line.
func (l *Lexer) skipComment() {
	// Skip until end of line (ECMAScript line terminators: LF, CR, LS, PS).
	// A literal NUL is an ordinary comment character, so test for real EOF.
	for !l.isEOF() {
		// Check for standard line terminators
		if l.ch == '\n' || l.ch == '\r' {
			break
		}
		// Check for Unicode line terminators U+2028 (LS) and U+2029 (PS)
		// UTF-8: U+2028 = E2 80 A8, U+2029 = E2 80 A9
		if l.ch == 0xE2 && l.readPosition+1 < len(l.input) {
			if l.input[l.readPosition] == 0x80 &&
				(l.input[l.readPosition+1] == 0xA8 || l.input[l.readPosition+1] == 0xA9) {
				break // Unicode line terminator
			}
		}
		l.readChar()
	}
	// Don't skip the newline itself, let skipWhitespace handle it
}

// skipHashbangComment reads until the end of the line (similar to skipComment).
// Hashbang comments start with #! and are only valid at the very beginning of a file.
func (l *Lexer) skipHashbangComment() {
	// Consume the opening '#!'
	l.readChar() // Consume '#'
	l.readChar() // Consume '!'

	// Skip until end of line (ECMAScript line terminators: LF, CR, LS, PS).
	// A literal NUL is an ordinary comment character, so test for real EOF.
	for !l.isEOF() {
		// Check for standard line terminators
		if l.ch == '\n' || l.ch == '\r' {
			break
		}
		// Check for Unicode line terminators U+2028 (LS) and U+2029 (PS)
		// UTF-8: U+2028 = E2 80 A8, U+2029 = E2 80 A9
		if l.ch == 0xE2 && l.readPosition+1 < len(l.input) {
			if l.input[l.readPosition] == 0x80 &&
				(l.input[l.readPosition+1] == 0xA8 || l.input[l.readPosition+1] == 0xA9) {
				break // Unicode line terminator
			}
		}
		l.readChar()
	}
	// Don't skip the newline itself, let skipWhitespace handle it
}

// skipMultilineComment reads until the end of the multiline comment.
// It consumes the opening '/*' and the closing '*/'.
// Returns true if the comment is terminated successfully, false otherwise (EOF reached).
func (l *Lexer) skipMultilineComment() bool {
	// Consume the opening '/*'
	l.readChar() // Consume '/'
	l.readChar() // Consume '*'

	for {
		if l.isEOF() { // Reached EOF before finding closing */ - NextToken reports it
			return false
		}

		if l.ch == '*' && l.peekChar() == '/' {
			// Found closing */
			l.readChar() // Consume '*'
			l.readChar() // Consume '/'
			return true
		}

		// U+2028/U+2029 (E2 80 A8/A9) are line terminators too; readChar()
		// only counts LF/CR, and a comment containing one acts as a line
		// terminator for ASI.
		if l.ch == 0xE2 && l.peekChar() == 0x80 && (l.peekCharN(2) == 0xA8 || l.peekCharN(2) == 0xA9) {
			l.readChar()
			l.readChar()
			l.readChar()
			l.line++
			l.column = 1
			continue
		}

		// Consume the current character. readChar() handles line counting.
		l.readChar()
	}
}

// isLetter checks if the character is a letter or underscore.
func isLetter(ch byte) bool {
	return 'a' <= ch && ch <= 'z' || 'A' <= ch && ch <= 'Z' || ch == '_'
}

// isUnicodeIDStart checks if a rune can start a JavaScript identifier
// JavaScript identifiers can start with: letters, $, _, and certain Unicode categories
func isUnicodeIDStart(r rune) bool {
	// ASCII fast path
	if r < 128 {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_' || r == '$'
	}

	// ID_Start and ID_Continue exclude Pattern_Syntax and Pattern_White_Space
	// code points even when their general category would qualify (e.g. U+2E2F
	// VERTICAL TILDE is Lm).
	if unicode.Is(unicode.Pattern_Syntax, r) || unicode.Is(unicode.Pattern_White_Space, r) {
		return false
	}

	// Standard Unicode Letter categories
	if unicode.IsLetter(r) {
		return true
	}

	// Unicode Nl (Letter Number) category - valid for ID_Start per ECMAScript
	// Includes Roman numerals, Cuneiform numbers, etc.
	if unicode.Is(unicode.Nl, r) {
		return true
	}

	// Special cases: $ and _
	if r == '$' || r == '_' {
		return true
	}

	// ECMAScript Other_ID_Start characters
	// These are specific Unicode code points that are allowed to start identifiers
	switch r {
	case 0x2118, // ℘ SCRIPT CAPITAL P
		0x212E, // ℮ ESTIMATED SYMBOL
		0x309B, // ゛ KATAKANA-HIRAGANA VOICED SOUND MARK
		0x309C, // ゜ KATAKANA-HIRAGANA SEMI-VOICED SOUND MARK
		0x1885, // ᢅ (Unicode 9.0)
		0x1886: // ᢆ (Unicode 9.0)
		return true
	}

	// CJK Unified Ideographs and Extensions (may not be in Go's unicode tables)
	// These are valid ID_Start characters per Unicode standard
	if r >= 0x3400 && r <= 0x4DBF { // CJK Extension A
		return true
	}
	if r >= 0x4E00 && r <= 0x9FFF { // CJK Unified Ideographs (main block)
		return true
	}
	if r >= 0xF900 && r <= 0xFAFF { // CJK Compatibility Ideographs
		return true
	}
	if r >= 0x20000 && r <= 0x2A6DF { // CJK Extension B
		return true
	}
	if r >= 0x2A700 && r <= 0x2B73F { // CJK Extension C
		return true
	}
	if r >= 0x2B740 && r <= 0x2B81F { // CJK Extension D
		return true
	}
	if r >= 0x2B820 && r <= 0x2CEAF { // CJK Extension E
		return true
	}
	if r >= 0x2CEB0 && r <= 0x2EBEF { // CJK Extension F
		return true
	}
	if r >= 0x2EBF0 && r <= 0x2EE5F { // CJK Extension I (Unicode 15.1)
		return true
	}
	if r >= 0x30000 && r <= 0x3134F { // CJK Extension G
		return true
	}
	if r >= 0x31350 && r <= 0x323AF { // CJK Extension H
		return true
	}
	if r >= 0x2F800 && r <= 0x2FA1F { // CJK Compatibility Ideographs Supplement
		return true
	}

	// Unicode 16.0 additions (not yet in Go's unicode tables)
	if r >= 0x1C80 && r <= 0x1C8F { // Georgian Extended (Unicode 16.0)
		return true
	}
	if r >= 0x10D40 && r <= 0x10D8F { // Garay (Unicode 16.0)
		return true
	}
	if r >= 0x10E80 && r <= 0x10EBF { // Yezidi (Unicode 13.0, but may be missing)
		return true
	}
	if r >= 0x10EC0 && r <= 0x10EFF { // Arabic Extended-C (Unicode 16.0)
		return true
	}
	if r >= 0x11380 && r <= 0x113FF { // Tulu-Tigalari (Unicode 16.0)
		return true
	}
	if r >= 0x16100 && r <= 0x1613F { // Gurung Khema (Unicode 16.0)
		return true
	}
	if r >= 0x1E5D0 && r <= 0x1E5FF { // Todhri (Unicode 16.0)
		return true
	}
	if r >= 0x1E290 && r <= 0x1E2BF { // Toto (Unicode 14.0, may be missing)
		return true
	}
	if r >= 0x1DF00 && r <= 0x1DFFF { // Latin Extended-G (Unicode 14.0)
		return true
	}
	if r >= 0x10570 && r <= 0x105FF { // Vithkuqi + supplementary (Unicode 14.0/16.0)
		return true
	}

	// Latin Extended-D additions in Unicode 16.0
	// Specific characters added: U+A7CB-U+A7DC
	if r >= 0xA7CB && r <= 0xA7DC {
		return true
	}

	// Cypro-Minoan (Unicode 14.0) - U+12F90 to U+12FFF
	if r >= 0x12F90 && r <= 0x12FFF {
		return true
	}

	// Old Uyghur (Unicode 14.0) - U+10F70 to U+10FAF
	if r >= 0x10F70 && r <= 0x10FAF {
		return true
	}

	// Tangsa (Unicode 14.0) - U+16A70 to U+16ACF
	if r >= 0x16A70 && r <= 0x16ACF {
		return true
	}

	// Kawi (Unicode 15.0) - U+11F00 to U+11F5F
	if r >= 0x11F00 && r <= 0x11F5F {
		return true
	}

	// Nag Mundari (Unicode 15.0) - U+1E4D0 to U+1E4FF
	if r >= 0x1E4D0 && r <= 0x1E4FF {
		return true
	}

	// Unicode 16.0 script blocks
	if r >= 0x11BC0 && r <= 0x11BFF { // Sunuwar (Unicode 16.0)
		return true
	}
	if r >= 0x1E5E0 && r <= 0x1E5FF { // Sidetic (Unicode 16.0) - may overlap with earlier
		return true
	}
	if r >= 0x1CC00 && r <= 0x1CCFF { // Symbols for Legacy Computing Supplement
		return true
	}
	if r >= 0x11B00 && r <= 0x11B5F { // Devanagari Extended-A (Unicode 15.0)
		return true
	}
	if r >= 0x10D00 && r <= 0x10D3F { // Hanifi Rohingya (Unicode 11.0)
		return true
	}
	if r >= 0x10FB0 && r <= 0x10FDF { // Chorasmian (Unicode 13.0)
		return true
	}
	if r >= 0x10FE0 && r <= 0x10FFF { // Elymaic (Unicode 12.0)
		return true
	}
	if r >= 0x11900 && r <= 0x1195F { // Dives Akuru (Unicode 13.0)
		return true
	}
	if r >= 0x16FE4 && r <= 0x16FFF { // Symbols and Marks (Unicode 14.0)
		return true
	}
	if r >= 0x1AFF0 && r <= 0x1AFFF { // Kana Extended-B (Unicode 14.0)
		return true
	}
	if r >= 0x1B000 && r <= 0x1B0FF { // Kana Supplement (Unicode 6.0)
		return true
	}
	if r >= 0x1B100 && r <= 0x1B12F { // Kana Extended-A (Unicode 12.0)
		return true
	}
	if r >= 0x1B130 && r <= 0x1B16F { // Small Kana Extension (Unicode 12.0)
		return true
	}

	// Egyptian Hieroglyphs Extended-A (Unicode 14.0) and Extended-B
	if r >= 0x13460 && r <= 0x143FF {
		return true
	}

	// Kirat Rai (Unicode 16.0)
	if r >= 0x16D40 && r <= 0x16D7F {
		return true
	}

	// Khitan Small Script (Unicode 13.0)
	if r >= 0x18B00 && r <= 0x18CFF {
		return true
	}

	// Garay (Unicode 16.0) - extended range
	if r >= 0x10D40 && r <= 0x10D8F {
		return true
	}

	// Unicode 17.0.0 ID_Start additions
	if r == 0x088F { // Arabic Extended-B
		return true
	}
	if r == 0x0C5C || r == 0x0C5D { // Telugu
		return true
	}
	if r == 0x0CDC || r == 0x0CDD { // Kannada
		return true
	}
	if r == 0xA7CE || r == 0xA7CF || r == 0xA7D2 || r == 0xA7D4 || r == 0xA7F1 { // Latin Extended-F
		return true
	}
	if r >= 0x10940 && r <= 0x10948 { // Lydian Supplement (Unicode 17.0)
		return true
	}

	return false
}

// isUnicodeIDContinue checks if a rune can continue a JavaScript identifier
// JavaScript identifiers can continue with: ID_Start characters, digits, and certain Unicode categories
func isUnicodeIDContinue(r rune) bool {
	// ASCII fast path
	if r < 128 {
		return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '$'
	}

	// If it can start an identifier, it can also continue one
	if isUnicodeIDStart(r) {
		return true
	}

	// Standard Unicode categories for continuation
	if unicode.IsDigit(r) || unicode.IsMark(r) {
		return true
	}

	// ECMAScript Other_ID_Continue characters
	// These are specific Unicode code points that can continue (but not start) identifiers
	switch r {
	case 0x00B7, // · MIDDLE DOT
		0x0387,                                                                 // · GREEK ANO TELEIA
		0x1369, 0x136A, 0x136B, 0x136C, 0x136D, 0x136E, 0x136F, 0x1370, 0x1371, // Ethiopian digits
		0x19DA, // ᧚ NEW TAI LUE THAM DIGIT ONE
		0x200C, // ZWNJ - Zero Width Non-Joiner
		0x200D, // ZWJ - Zero Width Joiner
		0x30FB, // ・ KATAKANA MIDDLE DOT (Unicode 15.1 ID_Continue)
		0xFF65, // ･ HALFWIDTH KATAKANA MIDDLE DOT (Unicode 15.1 ID_Continue)
		0x0897: // Arabic Extended-B (Unicode 16.0)
		return true
	}

	// Unicode 16.0 ID_Continue ranges (combining marks, digits, etc.)
	if r >= 0x10D40 && r <= 0x10D6D { // Garay marks/digits
		return true
	}
	if r == 0x10EFC { // Arabic Extended-C mark
		return true
	}
	if r >= 0x113B8 && r <= 0x113E2 { // Tulu-Tigalari marks
		return true
	}
	if r >= 0x116D0 && r <= 0x116E3 { // Siddham marks
		return true
	}
	if r >= 0x11BF0 && r <= 0x11BF9 { // Sunuwar digits
		return true
	}
	if r == 0x11F5A { // Kawi mark
		return true
	}
	if r >= 0x1611E && r <= 0x16139 { // Gurung Khema marks
		return true
	}
	if r >= 0x16D70 && r <= 0x16D79 { // Kirat Rai digits
		return true
	}
	if r >= 0x1CCF0 && r <= 0x1CCF9 { // Legacy Computing digits
		return true
	}
	if r >= 0x1E5EE && r <= 0x1E5FA { // Todhri marks
		return true
	}

	// Unicode 17.0.0 ID_Continue ranges
	if r >= 0x1ACF && r <= 0x1AEB { // Myanmar Extended-B (combining marks)
		return true
	}
	if r >= 0x10EFA && r <= 0x10EFB { // Arabic Extended-C marks (Unicode 17.0)
		return true
	}
	if r >= 0x11B60 && r <= 0x11B67 { // Ahom digits (Unicode 17.0)
		return true
	}
	if r >= 0x11DE0 && r <= 0x11DE9 { // Masaram Gondi digits (Unicode 17.0)
		return true
	}
	if r >= 0x1E6E0 && r <= 0x1E6F5 { // Mende Kikakui combining marks (Unicode 17.0)
		return true
	}

	return false
}

// canStartIdentifier checks if the current lexer position can start an identifier
// This includes ASCII letters, $, _, \ (for unicode escapes), and Unicode identifier start characters
func (l *Lexer) canStartIdentifier() bool {
	// ASCII fast path
	if l.ch < 128 {
		return isLetter(l.ch) || l.ch == '$' || (l.ch == '\\' && l.peekChar() == 'u')
	}

	// Unicode character - decode and check
	remaining := []byte(l.input[l.position:])
	r, _ := utf8.DecodeRune(remaining)
	if r == utf8.RuneError {
		return false
	}

	return isUnicodeIDStart(r)
}

// canBeRegexStart checks if the previous token allows a regex literal to start
// In JavaScript, regex literals can appear after certain tokens but not others
func canBeRegexStart(prevTokenType TokenType) bool {
	switch prevTokenType {
	// After operators
	case ASSIGN, PLUS_ASSIGN, MINUS_ASSIGN, ASTERISK_ASSIGN, SLASH_ASSIGN,
		REMAINDER_ASSIGN, EXPONENT_ASSIGN, LEFT_SHIFT_ASSIGN, RIGHT_SHIFT_ASSIGN,
		UNSIGNED_RIGHT_SHIFT_ASSIGN, BITWISE_AND_ASSIGN, BITWISE_OR_ASSIGN,
		BITWISE_XOR_ASSIGN, LOGICAL_AND_ASSIGN, LOGICAL_OR_ASSIGN, COALESCE_ASSIGN,
		EQ, NOT_EQ, STRICT_EQ, STRICT_NOT_EQ, LT, GT, LE, GE,
		PLUS, MINUS, ASTERISK, REMAINDER, EXPONENT,
		BITWISE_AND, PIPE, BITWISE_XOR, BITWISE_NOT,
		LEFT_SHIFT, RIGHT_SHIFT, UNSIGNED_RIGHT_SHIFT,
		LOGICAL_AND, LOGICAL_OR, BANG, COALESCE, QUESTION:
		return true
	// After delimiters
	case LPAREN, LBRACKET, LBRACE, COMMA, SEMICOLON, COLON:
		return true
	// At the start of a template substitution: `${x} ${/b/.source}` (#707)
	case TEMPLATE_INTERPOLATION:
		return true
	// After keywords
	case RETURN, THROW, NEW, DELETE, TYPEOF, VOID, IF, ELSE, WHILE, DO, FOR, WITH, YIELD, AWAIT:
		return true
	// After arrows
	case ARROW:
		return true
	// Special case: beginning of input
	case ILLEGAL:
		return true
	default:
		return false
	}
}

// isDigit checks if the character is a digit.
func isDigit(ch byte) bool {
	return '0' <= ch && ch <= '9'
}

// isHexDigit checks if the character is a hexadecimal digit (0-9, a-f, A-F).
func isHexDigit(ch byte) bool {
	return ('0' <= ch && ch <= '9') || ('a' <= ch && ch <= 'f') || ('A' <= ch && ch <= 'F')
}

// isOctalDigit checks if the character is an octal digit (0-7).
func isOctalDigit(ch byte) bool {
	return '0' <= ch && ch <= '7'
}

// isBinaryDigit checks if the character is a binary digit (0-1).
func isBinaryDigit(ch byte) bool {
	return ch == '0' || ch == '1'
}

// isDigitForBase checks if the character is a valid digit for the given base.
func isDigitForBase(ch byte, base int) bool {
	switch base {
	case 16:
		return isHexDigit(ch)
	case 10:
		return isDigit(ch)
	case 8:
		return isOctalDigit(ch)
	case 2:
		return isBinaryDigit(ch)
	default:
		return false
	}
}

// readTemplateLiteral handles template literal tokenization
// Returns the appropriate token based on current template state
func (l *Lexer) readTemplateLiteral(startLine, startCol, startPos int) Token {
	debugPrintf("readTemplateLiteral: ENTER - inTemplate=%v, braceDepth=%d, ch='%c'", l.inTemplate, l.braceDepth, l.ch)
	if !l.inTemplate || l.braceDepth > 0 {
		// Opening backtick - start of template literal
		// Push current template state onto stack if we're already in a template
		if l.inTemplate {
			l.templateStack = append(l.templateStack, templateState{
				inTemplate:    l.inTemplate,
				braceDepth:    l.braceDepth,
				templateStart: l.templateStart,
			})
		}

		// Start new template literal
		l.inTemplate = true
		l.templateStart = startPos
		l.braceDepth = 0

		literal := charString(l.ch) // The opening backtick
		l.readChar()                // Consume the backtick
		debugPrintf("readTemplateLiteral: OPENING - returning TEMPLATE_START, new ch='%c', position=%d", l.ch, l.position)

		return Token{
			Type:     TEMPLATE_START,
			Literal:  literal,
			Line:     startLine,
			Column:   startCol,
			StartPos: startPos,
			EndPos:   l.position,
		}
	} else {
		// Closing backtick - end of template literal
		debugPrintf("readTemplateLiteral: CLOSING - before readChar, ch='%c', position=%d", l.ch, l.position)
		literal := charString(l.ch) // The closing backtick
		l.readChar()                // Consume the backtick
		debugPrintf("readTemplateLiteral: CLOSING - after readChar, ch='%c', position=%d", l.ch, l.position)

		// Pop previous template state from stack if it exists
		if len(l.templateStack) > 0 {
			debugPrintf("readTemplateLiteral: CLOSING - has template stack, length=%d", len(l.templateStack))
			prevState := l.templateStack[len(l.templateStack)-1]
			l.templateStack = l.templateStack[:len(l.templateStack)-1]
			l.inTemplate = prevState.inTemplate
			l.braceDepth = prevState.braceDepth
			l.templateStart = prevState.templateStart
			debugPrintf("readTemplateLiteral: CLOSING - popped state, inTemplate=%v", l.inTemplate)
		} else {
			debugPrintf("readTemplateLiteral: CLOSING - no template stack, resetting state")
			// No previous template state, we're completely done with templates
			l.inTemplate = false
			l.braceDepth = 0
			debugPrintf("readTemplateLiteral: CLOSING - reset state, inTemplate=%v", l.inTemplate)
		}

		debugPrintf("readTemplateLiteral: CLOSING - creating TEMPLATE_END token")
		result := Token{
			Type:     TEMPLATE_END,
			Literal:  literal,
			Line:     startLine,
			Column:   startCol,
			StartPos: startPos,
			EndPos:   l.position,
		}
		debugPrintf("readTemplateLiteral: CLOSING - returning TEMPLATE_END token")
		return result
	}
}

// readTemplateString reads string content within a template literal
// Stops at: backtick (`), interpolation start (${), or EOF
// Returns both cooked (Literal) and raw (RawLiteral) values for tagged templates
// For invalid escape sequences, sets CookedIsUndefined=true (ES2018+ tagged template behavior)
func (l *Lexer) readTemplateString(startLine, startCol, startPos int) Token {
	var cooked strings.Builder // TV (Template Value) - processed escape sequences
	var raw strings.Builder    // TRV (Template Raw Value) - literal source text
	hasInvalidEscape := false  // Track if we've seen an invalid escape sequence
	l.diags = nil

	for {
		// Stop conditions - use isEOF() to distinguish from literal null bytes in source
		if l.isEOF() {
			// Unterminated template literal
			l.inTemplate = false
			l.braceDepth = 0
			l.templateStack = nil
			l.diags = nil
			l.diagHere("TS1160", "Unterminated template literal.")
			return Token{
				Type:     ILLEGAL,
				Literal:  "Unterminated template literal",
				Line:     startLine,
				Column:   startCol,
				StartPos: startPos,
				EndPos:   l.position,
				Diags:    l.takeDiags(),
			}
		}

		if l.ch == '`' {
			// End of template - don't consume the backtick, let NextToken handle it
			break
		}

		if l.ch == '$' && l.peekChar() == '{' {
			// Start of interpolation - don't consume, let NextToken handle it
			break
		}

		// Handle escape sequences in template strings
		if l.ch == '\\' {
			raw.WriteByte('\\') // Raw always starts with the backslash
			l.readChar()        // Consume backslash
			raw.WriteByte(l.ch) // Raw includes the escape character
			switch l.ch {
			case 'n':
				cooked.WriteByte('\n')
			case 't':
				cooked.WriteByte('\t')
			case 'r':
				cooked.WriteByte('\r')
			case '\\':
				cooked.WriteByte('\\')
			case '`':
				cooked.WriteByte('`') // Escaped backtick
			case '$':
				cooked.WriteByte('$') // Escaped dollar sign
			case '0', '1', '2', '3', '4', '5', '6', '7':
				// \0 is valid only if NOT followed by a digit; any other octal
				// escape is invalid in a template (tsc: TS1487).
				if l.ch == '0' && !(l.peekChar() >= '0' && l.peekChar() <= '9') {
					cooked.WriteByte('\000') // Null character (U+0000)
				} else {
					hasInvalidEscape = true
					l.diagOctalEscape()
				}
			case '8', '9':
				// NonOctalDecimalEscapeSequence is invalid in a template (tsc: TS1488)
				hasInvalidEscape = true
				l.diagAtOffset(l.position-1, "TS1488", "Escape sequence '\\"+string(l.ch)+"' is not allowed.")
			case 'f':
				cooked.WriteByte('\f') // Form feed (U+000C)
			case 'v':
				cooked.WriteByte('\v') // Vertical tab (U+000B)
			case 'b':
				cooked.WriteByte('\b') // Backspace (U+0008)
			case '\'':
				cooked.WriteByte('\'') // Single quote
			case '"':
				cooked.WriteByte('"') // Double quote
			case 'u':
				// Unicode escape sequence \uXXXX or \u{XXXX}
				escStart := l.readPosition
				if l.peekChar() == '{' {
					l.readChar() // consume '{'
					if cp, ok := l.readUnicodeBraceEscape(); ok {
						appendCodePoint(&cooked, int(cp))
					} else {
						hasInvalidEscape = true
					}
				} else if cp, ok := l.readHexEscapeDigits(4); ok {
					appendCodePoint(&cooked, cp)
				} else {
					hasInvalidEscape = true
				}
				raw.WriteString(l.input[escStart : l.position+1])
			case 'x':
				// Hex escape sequence \xXX (a code point, U+0000-U+00FF; see paserati#425)
				escStart := l.readPosition
				if cp, ok := l.readHexEscapeDigits(2); ok {
					cooked.WriteRune(rune(cp))
				} else {
					hasInvalidEscape = true
				}
				raw.WriteString(l.input[escStart : l.position+1])
			case '\n':
				// Line continuation: backslash + LF
				// Cooked: empty (continuation)
				// Raw: backslash already written, but we need to normalize to LF
				// The raw builder already has '\' and '\n' from the WriteByte calls above
				// Nothing to write to cooked (line continuation produces empty)
			case '\r':
				// Line continuation: backslash + CR or CRLF
				// Cooked: empty (continuation)
				// Raw: normalize to LF (spec requires line terminators normalized in TRV)
				// We already wrote '\' and '\r' above, need to fix raw to use '\n'
				// Actually, we need to replace the '\r' we wrote with '\n'
				rawStr := raw.String()
				raw.Reset()
				// Replace the last byte (\r) with \n
				if len(rawStr) > 0 {
					raw.WriteString(rawStr[:len(rawStr)-1])
					raw.WriteByte('\n')
				}
				// Check for CRLF - skip the LF since we already normalized
				if l.peekChar() == '\n' {
					l.readChar()
				}
				// Nothing to write to cooked (line continuation produces empty)
			case 0xE2:
				// Possible Line Separator (U+2028) or Paragraph Separator (U+2029)
				// UTF-8: E2 80 A8 (LS) or E2 80 A9 (PS)
				// We already wrote '\' and 0xE2 to raw above
				if l.peekChar() == 0x80 {
					l.readChar() // consume 0x80
					raw.WriteByte(0x80)
					next := l.peekChar()
					if next == 0xA8 || next == 0xA9 {
						l.readChar() // consume 0xA8 or 0xA9
						raw.WriteByte(l.ch)
						// Line continuation with LS or PS
						// Raw: preserve LS/PS as-is (unlike CR/CRLF which normalize to LF)
						// Nothing to write to cooked (line continuation produces empty)
					} else {
						// Not LS/PS, write the bytes we consumed to cooked
						cooked.WriteByte('\\')
						cooked.WriteByte(0xE2)
						cooked.WriteByte(0x80)
					}
				} else {
					// Not a valid LS/PS sequence, write literally
					cooked.WriteByte('\\')
					cooked.WriteByte(l.ch)
				}
			case 0: // EOF after backslash
				l.inTemplate = false
				l.braceDepth = 0
				l.templateStack = nil
				return Token{
					Type:     ILLEGAL,
					Literal:  "Invalid escape sequence in template literal",
					Line:     startLine,
					Column:   startCol,
					StartPos: startPos,
					EndPos:   l.position,
				}
			default:
				// For other characters, include the backslash (JS behavior)
				cooked.WriteByte('\\')
				cooked.WriteByte(l.ch)
			}
		} else if l.ch == '\r' {
			// Carriage return - normalize to LF in both cooked and raw
			cooked.WriteByte('\n')
			raw.WriteByte('\n')
			// Check for CRLF - skip the LF since we already normalized
			if l.peekChar() == '\n' {
				l.readChar()
			}
		} else {
			// Regular character (including newlines, which are allowed in templates)
			cooked.WriteByte(l.ch)
			raw.WriteByte(l.ch)
		}

		l.readChar()
	}

	// Return the template string token with both cooked and raw values
	// If there was an invalid escape, the cooked value should be undefined (for tagged templates)
	return Token{
		Type:              TEMPLATE_STRING,
		Literal:           wtf8.JoinSurrogatePairs(cooked.String()),
		RawLiteral:        raw.String(),
		CookedIsUndefined: hasInvalidEscape,
		TemplateDiags:     l.takeDiags(),
		Line:              startLine,
		Column:            startCol,
		StartPos:          startPos,
		EndPos:            l.position,
	}
}

// GetSource returns the source file associated with this lexer
func (l *Lexer) GetSource() *source.SourceFile {
	return l.source
}

// --- TODO: Implement readString for string literals --- // Removed TODO
