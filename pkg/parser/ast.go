package parser

import (
	"bytes"
	"fmt"
	"github.com/nooga/paserati/pkg/errors"
	"os"
	"strings"

	"github.com/nooga/paserati/pkg/lexer"  // Need token types
	"github.com/nooga/paserati/pkg/source" // Need source package for SourceFile
	"github.com/nooga/paserati/pkg/types"  // Need types package for ComputedType
)

// --- Interfaces ---

// Node is the base interface for all AST nodes.
type Node interface {
	TokenLiteral() string // Returns the literal value of the token associated with the node
	String() string       // Returns a string representation of the node (for debugging)
}

// Statement represents a statement node in the AST.
type Statement interface {
	Node
	statementNode() // Dummy method for distinguishing statement types
}

// Expression represents an expression node in the AST.
type Expression interface {
	Node
	expressionNode() // Dummy method for distinguishing expression types
	// --- NEW: Field to store resolved type ---
	GetComputedType() types.Type
	SetComputedType(t types.Type)
}

// --- Base struct for Expressions to hold ComputedType --- (Optional but helps)
type BaseExpression struct {
	ComputedType types.Type
	// OpenParen is the outermost '(' the expression was written inside,
	// where its source text (and tsc's diagnostics on it) begins.
	OpenParen *lexer.Token
}

// ParenStart returns the outermost '(' wrapping the expression, if any.
func (be *BaseExpression) ParenStart() *lexer.Token {
	return be.OpenParen
}

func (be *BaseExpression) setParenStart(t *lexer.Token) {
	be.OpenParen = t
}

func (be *BaseExpression) GetComputedType() types.Type {
	return be.ComputedType
}

func (be *BaseExpression) SetComputedType(t types.Type) {
	be.ComputedType = t
}
func (be *BaseExpression) expressionNode() {} // Implement dummy method

// --- Program Node ---

// Program is the root node of the AST.
type Program struct {
	Statements          []Statement
	HoistedDeclarations map[string]Expression // Changed: Store hoisted Expression (e.g., FunctionLiteral)
	Source              *source.SourceFile    // Source file context for error reporting
	// BindErrors are the duplicate-declaration diagnostics (TS2300, TS2451,
	// TS2393, ...) found by the declaration binder. The type checker reports them.
	BindErrors []errors.PaseratiError
	// DeclaredTypeNames are the names of all interfaces, type aliases, classes,
	// enums and namespaces declared anywhere in the program.
	DeclaredTypeNames map[string]bool
	// UnresolvedPrivateNames are the tokens of private-name references
	// (obj.#x) that no enclosing class declares, mapped to whether the
	// reference is inside a class body. Only set by parsers in
	// tscDiagnostics mode, which leave these to the checker.
	UnresolvedPrivateNames map[*lexer.Token]bool
	// PrivateNameDecls maps the token of each private-name reference to the
	// innermost enclosing class body that declares the name.
	PrivateNameDecls map[*lexer.Token]*ClassBody
	// JSDocDiagnostics are the checker errors about a JS file's JSDoc tags
	// found while applying them (TS8024, ...): reported only when the file
	// is type-checked.
	JSDocDiagnostics []JSDocDiagnostic
	// UsesImportMeta is set when the program reads import.meta, which makes
	// a file a module for tsc's module detection.
	UsesImportMeta bool
	// HasParseErrors is set when parsing reported errors: the tree may be an
	// error-recovered partial one, fit for type checking (tsc checks such
	// files too) but not for code generation.
	HasParseErrors bool
	// HasParseDiagnostics is tsc's hasParseDiagnostics: a parse error proper,
	// not one of the grammar or binder diagnostics tsc reports from its
	// checker or binder (which the parser here reports early).
	HasParseDiagnostics bool
}

func (p *Program) TokenLiteral() string {
	if len(p.Statements) > 0 {
		return p.Statements[0].TokenLiteral()
	}
	return ""
}

func (p *Program) String() string {
	var out bytes.Buffer
	for _, s := range p.Statements {
		out.WriteString(s.String())
	}
	return out.String()
}

// --- Statement Nodes ---

// LetStatement represents a `let` variable declaration.
// let <Name> : <TypeAnnotation> = <Value>;
type LetStatement struct {
	Token        *lexer.Token     // The lexer.LET token
	Declarations []*VarDeclarator // List of variable declarations
	Declare      bool             // True for ambient declarations (declare let)
	// Explicit resource management (ES2026). `using x = expr` and
	// `await using x = expr` reuse this node with a const-like binding; the
	// compiler lowers blocks containing them into try/finally dispose calls.
	IsUsing      bool // True for `using x = expr`
	IsAwaitUsing bool // True for `await using x = expr` (implies IsUsing)
	// Legacy fields for backward compatibility (first declaration)
	Name           *Identifier // The variable name
	TypeAnnotation Expression  // Parsed type node (e.g., *Identifier)
	Value          Expression  // The expression being assigned
	ComputedType   types.Type  // Stores the resolved type from TypeAnnotation
}

func (ls *LetStatement) statementNode()       {}
func (ls *LetStatement) TokenLiteral() string { return ls.Token.Literal }
func (ls *LetStatement) String() string {
	var out bytes.Buffer
	out.WriteString(ls.TokenLiteral() + " ")
	if ls.Name != nil {
		out.WriteString(ls.Name.String())
	}
	if ls.TypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(ls.TypeAnnotation.String())
	}
	out.WriteString(" = ")
	if ls.Value != nil {
		out.WriteString(ls.Value.String())
	} else {
		// Indicate undefined if no value is provided (affects computed type later)
		// out.WriteString("undefined")
	}
	if ls.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ls.ComputedType.String()))
	}
	out.WriteString(";")
	return out.String()
}

// VarDeclarator represents a single variable declaration within a var statement
type VarDeclarator struct {
	Name               *Identifier // The variable name
	TypeAnnotation     Expression  // Parsed type node (e.g., *Identifier)
	Value              Expression  // The expression being assigned
	ComputedType       types.Type  // Stores the resolved type from TypeAnnotation or Value
	DefiniteAssignment bool        // Whether the declarator has a `!` assertion (let x!: T)
}

// VarStatement represents a `var` variable declaration.
// var <Name> : <TypeAnnotation> = <Value>;
// Supports multiple declarations: var x, y = 1, z: string = "hello";
type VarStatement struct {
	Token        *lexer.Token     // The lexer.VAR token
	Declarations []*VarDeclarator // List of variable declarations
	Declare      bool             // True for ambient declarations (declare var)
	// Legacy fields for backward compatibility
	Name           *Identifier // The variable name (first declaration)
	TypeAnnotation Expression  // Parsed type node (first declaration)
	Value          Expression  // The expression being assigned (first declaration)
	ComputedType   types.Type  // Stores the resolved type (first declaration)
}

func (vs *VarStatement) statementNode()       {}
func (vs *VarStatement) TokenLiteral() string { return vs.Token.Literal }
func (vs *VarStatement) String() string {
	var out bytes.Buffer
	out.WriteString(vs.TokenLiteral() + " ")
	if vs.Name != nil {
		out.WriteString(vs.Name.String())
	}
	if vs.TypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(vs.TypeAnnotation.String())
	}
	out.WriteString(" = ")
	if vs.Value != nil {
		out.WriteString(vs.Value.String())
	} else {
		// Indicate undefined if no value is provided (affects computed type later)
		// out.WriteString("undefined")
	}
	if vs.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", vs.ComputedType.String()))
	}
	out.WriteString(";")
	return out.String()
}

// ConstStatement represents a `const` variable declaration.
// const <Name> : <TypeAnnotation> = <Value>;
// Note: Structurally identical to LetStatement for now, but semantically different.
type ConstStatement struct {
	Token        *lexer.Token     // The lexer.CONST token
	Declarations []*VarDeclarator // List of variable declarations
	Declare      bool             // True for ambient declarations (declare const)
	// Legacy fields for backward compatibility (first declaration)
	Name           *Identifier // The variable name
	TypeAnnotation Expression  // Parsed type node
	Value          Expression  // The expression being assigned
	ComputedType   types.Type  // Stores the resolved type from TypeAnnotation
}

func (cs *ConstStatement) statementNode()       {}
func (cs *ConstStatement) TokenLiteral() string { return cs.Token.Literal }
func (cs *ConstStatement) String() string {
	var out bytes.Buffer
	out.WriteString(cs.TokenLiteral() + " ")
	out.WriteString(cs.Name.String())
	if cs.TypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(cs.TypeAnnotation.String())
	}
	out.WriteString(" = ")
	if cs.Value != nil {
		out.WriteString(cs.Value.String())
	}
	if cs.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", cs.ComputedType.String()))
	}
	out.WriteString(";")
	return out.String()
}

// ReturnStatement represents a `return` statement.
// return <ReturnValue>;
type ReturnStatement struct {
	Token       *lexer.Token // The lexer.RETURN token
	ReturnValue Expression   // The expression to return
}

func (rs *ReturnStatement) statementNode()       {}
func (rs *ReturnStatement) TokenLiteral() string { return rs.Token.Literal }
func (rs *ReturnStatement) String() string {
	var out bytes.Buffer
	out.WriteString(rs.TokenLiteral() + " ")
	if rs.ReturnValue != nil {
		out.WriteString(rs.ReturnValue.String())
	}
	out.WriteString(";")
	return out.String()
}

// ExpressionStatement represents a statement consisting of a single expression.
// <expression>;
type ExpressionStatement struct {
	Token      *lexer.Token // The first token of the expression
	Expression Expression
}

func (es *ExpressionStatement) statementNode()       {}
func (es *ExpressionStatement) TokenLiteral() string { return es.Token.Literal }
func (es *ExpressionStatement) String() string {
	if es.Expression != nil {
		str := es.Expression.String()
		if compType := es.Expression.GetComputedType(); compType != nil {
			str += fmt.Sprintf(" /* type: %s */", compType.String())
		}
		return str
	}
	return ""
}

// RunInitializersStatement is never produced by the parser: the compiler
// injects it at the start of a class's instance field initialization to run
// the initializers that non-static method decorators registered with
// addInitializer, with `this` bound to the new instance. Initializers names
// the hidden binding holding them.
type RunInitializersStatement struct {
	Token        *lexer.Token
	Initializers *Identifier
}

func (rs *RunInitializersStatement) statementNode()       {}
func (rs *RunInitializersStatement) TokenLiteral() string { return rs.Token.Literal }
func (rs *RunInitializersStatement) String() string {
	return "%runInitializers(" + rs.Initializers.Value + ")"
}

// --- Expression Nodes ---

// Identifier represents an identifier in the source code.
type Identifier struct {
	BaseExpression // Embed base for ComputedType
	Token          *lexer.Token
	Value          string // The name of the identifier
	IsConstant     bool   // Populated by Type Checker
	IsFromWith     bool   // True if this identifier comes from a with object (populated by Type Checker)
	// AwaitMissingOperand marks an `await` that tsc parses as an await
	// expression with no operand (TS1109), so it names no binding.
	AwaitMissingOperand bool
	// StableKey numbers the declaration of an identifier used as the key of
	// an element access that nothing reassigns, 0 for any other (populated
	// by the type checker).
	StableKey int
}

func (i *Identifier) expressionNode()      {}
func (i *Identifier) TokenLiteral() string { return i.Token.Literal }
func (i *Identifier) String() string       { return i.Value }

// PrivateIdentifier represents a standalone private identifier (#field) for use in 'in' expressions
// Syntax: #field in obj - checks if private field exists on object
type PrivateIdentifier struct {
	BaseExpression
	Token *lexer.Token
	Value string // The name including the # prefix (e.g., "#field")
}

func (pi *PrivateIdentifier) expressionNode()      {}
func (pi *PrivateIdentifier) TokenLiteral() string { return pi.Token.Literal }
func (pi *PrivateIdentifier) String() string       { return pi.Value }

// --- NEW: Parameter Node ---
// Represents a function parameter with an optional type annotation.
// <Name> : <TypeAnnotation>
// Also supports destructuring patterns: ([a, b]: [number, number]) or ({x, y}: Point)
type Parameter struct {
	Token          *lexer.Token // The token of the parameter name
	Name           *Identifier  // For simple parameters
	Pattern        Expression   // For destructuring patterns (ArrayParameterPattern/ObjectParameterPattern)
	TypeAnnotation Expression   // Parsed type node (e.g., *Identifier)
	ComputedType   types.Type   // Stores the resolved type from TypeAnnotation
	Optional       bool         // Whether this parameter is optional (param?)
	// JSDocParamTags marks the parameters of a JavaScript function whose doc
	// comment has @param tags, typed or not.
	JSDocParamTags bool
	// OptionalPattern marks the parameter a destructuring parameter written
	// optional (`({ a }?: T) {}`) was rewritten to: TS2463 in an
	// implementation.
	OptionalPattern bool
	DefaultValue    Expression // Default value expression (param = defaultValue)
	IsThis          bool       // Whether this is an explicit 'this' parameter
	IsDestructuring bool       // Whether this parameter uses destructuring pattern
	// SourcePattern is the destructuring pattern a synthesized parameter
	// (`__destructured_param_N`) stands for; signatures print it as the name.
	SourcePattern Expression

	// Parameter property modifiers (only valid in constructor context)
	IsPublic    bool // true if marked with 'public' (constructor parameter property)
	IsPrivate   bool // true if marked with 'private' (constructor parameter property)
	IsProtected bool // true if marked with 'protected' (constructor parameter property)
	IsReadonly  bool // true if marked with 'readonly' (constructor parameter property)
	IsOverride  bool // true if marked with 'override' (constructor parameter property)

	Decorators []*Decorator // parameter decorators (@dec x); parsed, not interpreted
}

func (p *Parameter) expressionNode()      {} // Parameters can appear in type expressions
func (p *Parameter) TokenLiteral() string { return p.Token.Literal }
func (p *Parameter) String() string {
	var out bytes.Buffer

	// Add access modifiers for parameter properties
	if p.IsPublic {
		out.WriteString("public ")
	}
	if p.IsPrivate {
		out.WriteString("private ")
	}
	if p.IsProtected {
		out.WriteString("protected ")
	}
	if p.IsReadonly {
		out.WriteString("readonly ")
	}

	if p.IsThis {
		out.WriteString("this")
	} else if p.IsDestructuring && p.Pattern != nil {
		out.WriteString(p.Pattern.String())
	} else if p.Name != nil {
		out.WriteString(p.Name.String())
	}
	if p.Optional {
		out.WriteString("?")
	}
	if p.TypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(p.TypeAnnotation.String())
	}
	if p.DefaultValue != nil {
		out.WriteString(" = ")
		out.WriteString(p.DefaultValue.String())
	}
	return out.String()
}

// RestParameter represents a rest parameter (...args) in function definitions
type RestParameter struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The '...' token
	Name           *Identifier  // The parameter name (e.g., 'args' in ...args)
	Pattern        Expression   // Optional destructuring pattern (e.g., ...[x, y] or ...{a, b})
	TypeAnnotation Expression   // Optional type annotation (e.g., 'string[]' in ...args: string[])
	ComputedType   types.Type   // Stores the resolved type (should be array type)
	// NotLast marks a rest parameter that more parameters follow (TS1014),
	// accepted by a speculative parse that reports it only once it commits.
	NotLast bool
}

func (rp *RestParameter) expressionNode()      {}
func (rp *RestParameter) TokenLiteral() string { return rp.Token.Literal }
func (rp *RestParameter) String() string {
	var out bytes.Buffer
	out.WriteString("...")
	if rp.Name != nil {
		out.WriteString(rp.Name.String())
	}
	if rp.TypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(rp.TypeAnnotation.String())
	}
	return out.String()
}

// --- NEW: TypeParameter Node ---
// Represents a type parameter in generic function declarations (e.g., T, U extends string, V = DefaultType)
// Used in function<T, U extends string, V = DefaultType>() syntax
type TypeParameter struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The identifier token (e.g., 'T')
	Name           *Identifier  // The type parameter name
	Constraint     Expression   // Optional constraint (e.g., 'string' in 'T extends string')
	DefaultType    Expression   // Optional default type (e.g., 'string' in 'T = string')
	IsConst        bool         // Whether it has the `const` modifier
	IsIn           bool         // Whether it has the `in` variance annotation
	IsOut          bool         // Whether it has the `out` variance annotation
	// JSDoc is where a JSDoc @template tag declares it, nil otherwise.
	JSDoc *TemplateTagPosition
}

// TemplateTagPosition has the source offsets of a @template tag and of the
// name of one of the type parameters it declares.
type TemplateTagPosition struct{ Tag, Name int }

func (tp *TypeParameter) expressionNode()      {}
func (tp *TypeParameter) TokenLiteral() string { return tp.Token.Literal }
func (tp *TypeParameter) String() string {
	var out bytes.Buffer
	if tp.Name != nil {
		out.WriteString(tp.Name.Value)
	}
	if tp.Constraint != nil {
		out.WriteString(" extends ")
		out.WriteString(tp.Constraint.String())
	}
	if tp.DefaultType != nil {
		out.WriteString(" = ")
		out.WriteString(tp.DefaultType.String())
	}
	return out.String()
}

// SpreadElement represents spread syntax (...arr) in function calls and other contexts
type SpreadElement struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The '...' token
	Argument       Expression   // The expression being spread (e.g., 'arr' in ...arr)
}

func (se *SpreadElement) expressionNode()      {}
func (se *SpreadElement) TokenLiteral() string { return se.Token.Literal }
func (se *SpreadElement) String() string {
	var out bytes.Buffer
	out.WriteString("...")
	if se.Argument != nil {
		out.WriteString(se.Argument.String())
	}
	return out.String()
}

// BooleanLiteral represents `true` or `false`.
type BooleanLiteral struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.TRUE or lexer.FALSE token
	Value          bool
}

func (b *BooleanLiteral) expressionNode()      {}
func (b *BooleanLiteral) TokenLiteral() string { return b.Token.Literal }
func (b *BooleanLiteral) String() string       { return b.Token.Literal }

// NumberLiteral represents numeric literals (integers or floats).
type NumberLiteral struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.NUMBER token
	Value          float64      // Store as float64 for simplicity
}

func (n *NumberLiteral) expressionNode()      {}
func (n *NumberLiteral) TokenLiteral() string { return n.Token.Literal }
func (n *NumberLiteral) String() string       { return n.Token.Literal }

// BigIntLiteral represents BigInt literals (e.g., 123n).
type BigIntLiteral struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.BIGINT token
	Value          string       // Store the numeric part (without 'n' suffix)
}

func (b *BigIntLiteral) expressionNode()      {}
func (b *BigIntLiteral) TokenLiteral() string { return b.Token.Literal }
func (b *BigIntLiteral) String() string       { return b.Token.Literal }

// StringLiteral represents string literals.
type StringLiteral struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.STRING token
	Value          string
	HasEscape      bool // True if the source literal contained an escape sequence or line continuation (see Directive Prologue detection, which must match raw source text)
}

func (s *StringLiteral) expressionNode()      {}
func (s *StringLiteral) TokenLiteral() string { return s.Token.Literal }
func (s *StringLiteral) String() string       { return s.Token.Literal } // Maybe add quotes?

// TemplateLiteral represents template literals with interpolations.
// `hello ${name} world` becomes: ["hello ", Expression("name"), " world"]
type TemplateLiteral struct {
	BaseExpression              // Embed base for ComputedType (always string)
	Token          *lexer.Token // The opening '`' token
	Parts          []Node       // Alternating string parts and expressions
	// EscapeDiags are the scanner diagnostics for invalid escapes in the string
	// parts; reported only when the template is untagged.
	EscapeDiags []lexer.TokenDiag
}

func (tl *TemplateLiteral) expressionNode()      {}
func (tl *TemplateLiteral) TokenLiteral() string { return tl.Token.Literal }
func (tl *TemplateLiteral) String() string {
	var out bytes.Buffer
	out.WriteString("`")
	for i, part := range tl.Parts {
		if i%2 == 0 {
			// String part - escape backticks and dollar signs
			str := part.String()
			str = strings.ReplaceAll(str, "`", "\\`")
			str = strings.ReplaceAll(str, "$", "\\$")
			out.WriteString(str)
		} else {
			// Expression part
			out.WriteString("${")
			out.WriteString(part.String())
			out.WriteString("}")
		}
	}
	out.WriteString("`")
	if tl.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", tl.ComputedType.String()))
	}
	return out.String()
}

// --- ADDED: Helper struct for template string parts ---
type TemplateStringPart struct {
	Value             string // The cooked string content (escape sequences processed)
	Raw               string // The raw string content (escape sequences preserved for TRV)
	CookedIsUndefined bool   // True if cooked value should be undefined (invalid escape in tagged template)
}

func (tsp *TemplateStringPart) TokenLiteral() string { return tsp.Value }
func (tsp *TemplateStringPart) String() string       { return tsp.Value }

// TaggedTemplateExpression represents a tagged template: tag`...`
type TaggedTemplateExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // token of the tag expression's first token (for position)
	Tag            Expression   // the tag function/expression
	TypeArguments  []Expression // type arguments between the two (tag<T>`...`)
	Template       *TemplateLiteral
}

func (tte *TaggedTemplateExpression) expressionNode()      {}
func (tte *TaggedTemplateExpression) TokenLiteral() string { return tte.Token.Literal }
func (tte *TaggedTemplateExpression) String() string {
	return tte.Tag.String() + tte.Template.String()
}

// NullLiteral represents the `null` keyword.
type NullLiteral struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.NULL token
}

func (nl *NullLiteral) expressionNode()      {}
func (nl *NullLiteral) TokenLiteral() string { return nl.Token.Literal }
func (nl *NullLiteral) String() string       { return nl.Token.Literal }

// UndefinedLiteral represents the `undefined` keyword.
type UndefinedLiteral struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.UNDEFINED token
}

func (ul *UndefinedLiteral) expressionNode()      {}
func (ul *UndefinedLiteral) TokenLiteral() string { return ul.Token.Literal }
func (ul *UndefinedLiteral) String() string       { return ul.Token.Literal }

// TypedPlaceholder is an expression of a fixed type the checker synthesizes,
// such as the strings array a tagged template passes to its tag. It never
// reaches the compiler.
type TypedPlaceholder struct {
	BaseExpression
	Token *lexer.Token
}

func (tp *TypedPlaceholder) expressionNode()      {}
func (tp *TypedPlaceholder) TokenLiteral() string { return tp.Token.Literal }
func (tp *TypedPlaceholder) String() string       { return "<placeholder>" }

// RegexLiteral represents a regular expression literal /pattern/flags.
type RegexLiteral struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.REGEX_LITERAL token
	Pattern        string       // The pattern part (without slashes)
	Flags          string       // The flags part
}

func (rl *RegexLiteral) expressionNode()      {}
func (rl *RegexLiteral) TokenLiteral() string { return rl.Token.Literal }
func (rl *RegexLiteral) String() string       { return rl.Token.Literal }

// ThisExpression represents the `this` keyword.
type ThisExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.THIS token
}

func (te *ThisExpression) expressionNode()      {}
func (te *ThisExpression) TokenLiteral() string { return te.Token.Literal }
func (te *ThisExpression) String() string       { return "this" }

// SuperExpression represents super keyword expressions (super(), super.method())
type SuperExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.SUPER token
}

func (se *SuperExpression) expressionNode()      {}
func (se *SuperExpression) TokenLiteral() string { return se.Token.Literal }
func (se *SuperExpression) String() string       { return "super" }

// NewTargetExpression represents the new.target meta-property
type NewTargetExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.NEW token
}

func (nte *NewTargetExpression) expressionNode()      {}
func (nte *NewTargetExpression) TokenLiteral() string { return nte.Token.Literal }
func (nte *NewTargetExpression) String() string       { return "new.target" }

// ImportMetaExpression represents the import.meta meta-property
type ImportMetaExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.IMPORT token
}

func (ime *ImportMetaExpression) expressionNode()      {}
func (ime *ImportMetaExpression) TokenLiteral() string { return ime.Token.Literal }
func (ime *ImportMetaExpression) String() string       { return "import.meta" }

// DynamicImportExpression represents the dynamic import() expression
// import(specifier) or import(specifier, options) returns a Promise that resolves to a module namespace object
type DynamicImportExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.IMPORT token
	Source         Expression   // The module specifier expression
	Options        Expression   // Optional import options expression (for import attributes)
	// ExtraArgs holds arguments past the second; only tsc-diagnostics parsing
	// produces them (and a nil Source for import()), the checker reports them.
	ExtraArgs []Expression
}

func (die *DynamicImportExpression) expressionNode()      {}
func (die *DynamicImportExpression) TokenLiteral() string { return die.Token.Literal }
func (die *DynamicImportExpression) String() string {
	if die.Source == nil {
		return "import()"
	}
	if die.Options != nil {
		return fmt.Sprintf("import(%s, %s)", die.Source.String(), die.Options.String())
	}
	return fmt.Sprintf("import(%s)", die.Source.String())
}

// DeferredImportExpression represents the deferred import.defer() expression
// import.defer(specifier) returns a Promise that resolves to a deferred module namespace object
type DeferredImportExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The lexer.IMPORT token
	Source         Expression   // The module specifier expression
	Phase          string       // "defer" or "source"
}

func (die *DeferredImportExpression) expressionNode()      {}
func (die *DeferredImportExpression) TokenLiteral() string { return die.Token.Literal }
func (die *DeferredImportExpression) String() string {
	return fmt.Sprintf("import.defer(%s)", die.Source.String())
}

// FunctionLiteral represents a function definition.
// function <Name>(<Parameters>) : <ReturnTypeAnnotation> { <Body> }
// Or anonymous: function(<Parameters>) : <ReturnTypeAnnotation> { <Body> }
type FunctionLiteral struct {
	Doc            string       // JSDoc comment directly before this node, delimiters stripped; "" if none
	BaseExpression              // Embed base for ComputedType (Function type)
	Token          *lexer.Token // The 'function' token
	// SourceStart / SourceEnd delimit the node's source text for
	// Function.prototype.toString (paserati#524), as byte offsets + 1 so the
	// zero value means "not recorded"; see FunctionSource.
	SourceStart, SourceEnd int
	Name                   *Identifier      // Optional function name
	IsGenerator            bool             // true for function* (generator functions)
	IsAsync                bool             // true for async functions
	IsFieldInitializer     bool             // true for class field initializer wrapper functions (eval forbids 'arguments')
	TypeParameters         []*TypeParameter // Generic type parameters (e.g., <T, U>)
	Parameters             []*Parameter     // Regular parameters
	RestParameter          *RestParameter   // Optional rest parameter (...args)
	ReturnTypeAnnotation   Expression       // << RENAMED & TYPE CHANGED
	Body                   *BlockStatement  // Function body

	// LoweredParams is the parameter list as written when destructuring
	// parameters were lowered into the first LoweredStmts body statements
	// (see transformFunctionWithDestructuring); early-error checks need the
	// original shape. Nil when nothing was lowered.
	LoweredParams []*Parameter
	LoweredStmts  int

	// Parenthesized is true for a function expression wrapped in its own
	// parentheses: `(function f() {});` is an expression statement, not a
	// function declaration - f is not bound in the enclosing scope and the
	// statement has a completion value (paserati#542).
	Parenthesized bool
}

func (fl *FunctionLiteral) expressionNode()      {} // Functions can be expressions
func (fl *FunctionLiteral) TokenLiteral() string { return fl.Token.Literal }
func (fl *FunctionLiteral) String() string {
	var out bytes.Buffer
	params := []string{}
	for _, p := range fl.Parameters {
		if p != nil {
			params = append(params, p.String())
		}
	}
	if fl.RestParameter != nil {
		params = append(params, fl.RestParameter.String())
	}
	out.WriteString(fl.TokenLiteral())
	if fl.Name != nil {
		out.WriteString(" ")
		out.WriteString(fl.Name.String())
	}

	// Add type parameters if present
	if len(fl.TypeParameters) > 0 {
		out.WriteString("<")
		typeParams := []string{}
		for _, tp := range fl.TypeParameters {
			if tp != nil {
				typeParams = append(typeParams, tp.String())
			}
		}
		out.WriteString(strings.Join(typeParams, ", "))
		out.WriteString(">")
	}

	out.WriteString("(")
	out.WriteString(strings.Join(params, ", "))
	out.WriteString(")")
	if fl.ReturnTypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(fl.ReturnTypeAnnotation.String())
	}
	if fl.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", fl.ComputedType.String()))
	}
	out.WriteString(" ")
	if fl.Body != nil {
		out.WriteString(fl.Body.String())
	}
	return out.String()
}

// AssignmentExpression represents assignment (e.g., x = 5).
// Note: For now, only assignment to identifiers is supported.
// <Left Expression (Identifier)> = <Value Expression>
type AssignmentExpression struct {
	BaseExpression                  // Embed base for ComputedType (usually type of Value)
	Token              *lexer.Token // The assignment token (e.g., '=', '+=')
	Operator           string       // The operator literal (e.g., "=", "+=")
	Left               Expression   // The target of the assignment (must be Identifier for now)
	Value              Expression   // The value being assigned
	IsFieldInitializer bool         // True for class field initializer assignments (eval forbids 'arguments')
	// JSDocType is the `@type {T}` tag of a JS assignment declaration
	// (`/** @type {T} */ this.x = v`): the declared type of the property.
	JSDocType Expression
}

func (ae *AssignmentExpression) expressionNode()      {}
func (ae *AssignmentExpression) TokenLiteral() string { return ae.Token.Literal }
func (ae *AssignmentExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	out.WriteString(ae.Left.String())
	out.WriteString(" " + ae.Operator + " ")
	out.WriteString(ae.Value.String())
	out.WriteString(")")
	if ae.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ae.ComputedType.String()))
	}
	return out.String()
}

// UpdateExpression represents prefix or postfix increment/decrement (e.g., ++x, x--).
// Currently restricted to identifiers as arguments.
type UpdateExpression struct {
	BaseExpression              // Embed base for ComputedType (usually number)
	Token          *lexer.Token // The '++' or '--' token
	Operator       string       // "++" or "--"
	Argument       Expression   // The expression being updated (e.g., Identifier)
	Prefix         bool         // true if operator is prefix (++x), false if postfix (x++)
}

func (ue *UpdateExpression) expressionNode()      {}
func (ue *UpdateExpression) TokenLiteral() string { return ue.Token.Literal }
func (ue *UpdateExpression) String() string {
	var out bytes.Buffer
	if ue.Prefix {
		out.WriteString(ue.Operator)
		out.WriteString(ue.Argument.String())
	} else {
		out.WriteString(ue.Argument.String())
		out.WriteString(ue.Operator)
	}
	if ue.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ue.ComputedType.String()))
	}
	return out.String()
}

// ArrowFunctionLiteral represents an arrow function definition.
// (<Parameters>) => <BodyExpression | BodyStatements>
type ArrowFunctionLiteral struct {
	BaseExpression              // Embed base for ComputedType (Function type)
	Token          *lexer.Token // The '=>' token
	Start          *lexer.Token // The first token: `(`, a parameter, `<` or `async`
	// SourceStart / SourceEnd delimit the node's source text for
	// Function.prototype.toString (paserati#524), as byte offsets + 1 so the
	// zero value means "not recorded"; see FunctionSource.
	SourceStart, SourceEnd int
	IsAsync                bool             // true for async arrow functions
	TypeParameters         []*TypeParameter // Generic type parameters (e.g., <T, U>)
	Parameters             []*Parameter     // Regular parameters
	RestParameter          *RestParameter   // Optional rest parameter (...args)
	ReturnTypeAnnotation   Expression       // << MODIFIED
	Body                   Node             // Can be Expression or *BlockStatement

	// LoweredParams / LoweredStmts: see FunctionLiteral.
	LoweredParams []*Parameter
	LoweredStmts  int
	// Parenthesized is true when this arrow function was wrapped in its own
	// parens, e.g. `((x) => {})`. An ArrowFunction is not a MemberExpression/
	// LeftHandSideExpression, so `.`, `?.`, `[`, `(`, and tagged templates
	// cannot apply directly to it (`(x) => {}[0]` is a syntax error in real
	// engines - see PrefixParseFns' parseInfixContinuation) unless it was
	// parenthesized first (`((x) => {})[0]` is fine). Mirrors
	// PrefixExpression.Parenthesized, which exists for the same reason
	// ((-x) ** y vs -x ** y).
	Parenthesized bool
}

func (afl *ArrowFunctionLiteral) expressionNode()      {}
func (afl *ArrowFunctionLiteral) TokenLiteral() string { return afl.Token.Literal }
func (afl *ArrowFunctionLiteral) String() string {
	var out bytes.Buffer
	params := []string{}
	for _, p := range afl.Parameters {
		if p != nil {
			params = append(params, p.String())
		}
	}
	if afl.RestParameter != nil {
		params = append(params, afl.RestParameter.String())
	}

	// Add type parameters if present
	if len(afl.TypeParameters) > 0 {
		out.WriteString("<")
		typeParams := []string{}
		for _, tp := range afl.TypeParameters {
			if tp != nil {
				typeParams = append(typeParams, tp.String())
			}
		}
		out.WriteString(strings.Join(typeParams, ", "))
		out.WriteString(">")
	}

	// If we have type parameters, always use parentheses
	// Otherwise, use the existing logic for single parameter optimization
	if len(afl.TypeParameters) > 0 || len(afl.Parameters) != 1 || afl.Parameters[0] == nil || afl.Parameters[0].TypeAnnotation != nil || afl.RestParameter != nil {
		out.WriteString("(")
		out.WriteString(strings.Join(params, ", "))
		out.WriteString(")")
	} else {
		out.WriteString(params[0])
	}

	if afl.ReturnTypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(afl.ReturnTypeAnnotation.String())
	}

	out.WriteString(" => ")
	if afl.Body != nil {
		out.WriteString(afl.Body.String())
	}
	if afl.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", afl.ComputedType.String()))
	}
	return out.String()
}

// BlockStatement represents a sequence of statements enclosed in braces.
// { <statement1>; <statement2>; ... }
type BlockStatement struct {
	Token               *lexer.Token // The { token
	EndPos              int          // Byte offset just past the closing '}' (0 if unknown); see FunctionSource
	Statements          []Statement
	HoistedDeclarations map[string]Expression // Changed: Store hoisted Expression within this block
}

func (bs *BlockStatement) statementNode()       {} // Can act as a statement
func (bs *BlockStatement) TokenLiteral() string { return bs.Token.Literal }
func (bs *BlockStatement) String() string {
	var out bytes.Buffer
	out.WriteString("{\n")
	for _, s := range bs.Statements {
		if s != nil {
			lines := strings.Split(s.String(), "\n")
			for i, line := range lines {
				out.WriteString("\t" + line)
				if i < len(lines)-1 {
					out.WriteString("\n")
				}
			}
			out.WriteString("\n")
		}
	}
	out.WriteString("}")
	return out.String()
}

// IfExpression represents an if/else conditional expression.
// if (<Condition>) { <Consequence> } else { <Alternative> }
type IfExpression struct {
	BaseExpression              // Embed base for ComputedType (Union of consequence/alternative types?)
	Token          *lexer.Token // The 'if' token
	Condition      Expression
	Consequence    *BlockStatement
	Alternative    *BlockStatement // Optional
}

func (ie *IfExpression) expressionNode()      {}
func (ie *IfExpression) TokenLiteral() string { return ie.Token.Literal }
func (ie *IfExpression) String() string {
	var out bytes.Buffer
	out.WriteString("if")
	out.WriteString(ie.Condition.String())
	out.WriteString(" ")
	out.WriteString(ie.Consequence.String())
	if ie.Alternative != nil {
		out.WriteString("else ")
		out.WriteString(ie.Alternative.String())
	}
	if ie.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ie.ComputedType.String()))
	}
	return out.String()
}

// --- New: IfStatement ---

// IfStatement represents a 'if (condition) { consequence } else { alternative }' statement.
type IfStatement struct {
	Token       *lexer.Token // The 'if' token
	Condition   Expression
	Consequence *BlockStatement
	Alternative *BlockStatement // Optional
}

func (is *IfStatement) statementNode()       {}
func (is *IfStatement) TokenLiteral() string { return is.Token.Literal }
func (is *IfStatement) String() string {
	var out bytes.Buffer
	out.WriteString("if")
	out.WriteString("(")
	if is.Condition != nil {
		out.WriteString(is.Condition.String())
	}
	out.WriteString(") ")
	if is.Consequence != nil {
		out.WriteString(is.Consequence.String())
	}
	if is.Alternative != nil {
		out.WriteString("else ")
		out.WriteString(is.Alternative.String())
	}
	return out.String()
}

// --- New: WhileStatement ---

// WhileStatement represents a 'while (condition) { body }' statement.
type WhileStatement struct {
	Token     *lexer.Token // The 'while' token
	Condition Expression
	Body      *BlockStatement
}

func (ws *WhileStatement) statementNode()       {}
func (ws *WhileStatement) TokenLiteral() string { return ws.Token.Literal }
func (ws *WhileStatement) String() string {
	var out bytes.Buffer
	out.WriteString("while")
	out.WriteString("(")
	if ws.Condition != nil {
		out.WriteString(ws.Condition.String())
	}
	out.WriteString(") ")
	if ws.Body != nil {
		out.WriteString(ws.Body.String())
	}
	return out.String()
}

// --- New: ForStatement ---

// ForStatement represents a C-style 'for (initializer; condition; update) { body }' statement.
// Initializer can be a LetStatement or an ExpressionStatement.
// Condition and Update are optional expressions.
type ForStatement struct {
	Token       *lexer.Token // The 'for' token
	Initializer Statement    // Can be *LetStatement or *ExpressionStatement or nil
	Condition   Expression   // Can be nil
	Update      Expression   // Can be nil
	Body        *BlockStatement
}

func (fs *ForStatement) statementNode()       {}
func (fs *ForStatement) TokenLiteral() string { return fs.Token.Literal }
func (fs *ForStatement) String() string {
	var out bytes.Buffer
	out.WriteString("for (")
	if fs.Initializer != nil {
		out.WriteString(fs.Initializer.String())
	} else {
		if fs.Condition != nil || fs.Update != nil {
			out.WriteString(";")
		}
	}
	if fs.Condition != nil {
		out.WriteString(" ")
		out.WriteString(fs.Condition.String())
	}
	out.WriteString(";")
	if fs.Update != nil {
		out.WriteString(" ")
		out.WriteString(fs.Update.String())
	}
	out.WriteString(") ")
	if fs.Body != nil {
		out.WriteString(fs.Body.String())
	}
	return out.String()
}

// --- New: ForOfStatement ---

// ForOfStatement represents a 'for (<variable> of <iterable>) { body }' statement.
// Variable can be either a *Identifier (e.g., for (item of items)) or
// a variable declaration like *LetStatement (e.g., for (let item of items))
// For async iteration, use 'for await (variable of asyncIterable)'
type ForOfStatement struct {
	Token    *lexer.Token    // The 'for' token
	Variable Statement       // Can be *LetStatement or *ConstStatement or *ExpressionStatement with *Identifier
	Iterable Expression      // The expression being iterated over (array, string, etc.)
	Body     *BlockStatement // The loop body
	IsAsync  bool            // True for 'for await...of' loops
}

func (fos *ForOfStatement) statementNode()       {}
func (fos *ForOfStatement) TokenLiteral() string { return fos.Token.Literal }
func (fos *ForOfStatement) String() string {
	var out bytes.Buffer
	out.WriteString("for (")
	if fos.Variable != nil {
		out.WriteString(fos.Variable.String())
	}
	out.WriteString(" of ")
	if fos.Iterable != nil {
		out.WriteString(fos.Iterable.String())
	}
	out.WriteString(") ")
	if fos.Body != nil {
		out.WriteString(fos.Body.String())
	}
	return out.String()
}

// --- New: ForInStatement ---

// ForInStatement represents a 'for (<variable> in <object>) { body }' statement.
// Variable can be either a *Identifier (e.g., for (key in obj)) or
// a variable declaration like *LetStatement (e.g., for (let key in obj))
type ForInStatement struct {
	Token    *lexer.Token    // The 'for' token
	Variable Statement       // Can be *LetStatement or *ConstStatement or *ExpressionStatement with *Identifier
	Object   Expression      // The object being iterated over
	Body     *BlockStatement // The loop body
}

func (fis *ForInStatement) statementNode()       {}
func (fis *ForInStatement) TokenLiteral() string { return fis.Token.Literal }
func (fis *ForInStatement) String() string {
	var out bytes.Buffer
	out.WriteString("for (")
	if fis.Variable != nil {
		out.WriteString(fis.Variable.String())
	}
	out.WriteString(" in ")
	if fis.Object != nil {
		out.WriteString(fis.Object.String())
	}
	out.WriteString(") ")
	if fis.Body != nil {
		out.WriteString(fis.Body.String())
	}
	return out.String()
}

// --- New: Labeled Statement ---
type LabeledStatement struct {
	Token     *lexer.Token // The label identifier token
	Label     *Identifier  // The label name
	Statement Statement    // The statement being labeled
}

func (ls *LabeledStatement) statementNode()       {}
func (ls *LabeledStatement) TokenLiteral() string { return ls.Token.Literal }
func (ls *LabeledStatement) String() string {
	var out bytes.Buffer
	out.WriteString(ls.Label.String())
	out.WriteString(": ")
	out.WriteString(ls.Statement.String())
	return out.String()
}

// --- New: Break Statement ---
type BreakStatement struct {
	Token *lexer.Token // The 'break' token
	Label *Identifier  // Optional label to break to
}

func (bs *BreakStatement) statementNode()       {}
func (bs *BreakStatement) TokenLiteral() string { return bs.Token.Literal }
func (bs *BreakStatement) String() string {
	var out bytes.Buffer
	out.WriteString(bs.Token.Literal)
	if bs.Label != nil {
		out.WriteString(" ")
		out.WriteString(bs.Label.String())
	}
	out.WriteString(";")
	return out.String()
}

// --- New: Empty Statement ---
type EmptyStatement struct {
	Token *lexer.Token // The ';' token
	// UMDName is the name `export as namespace Name;` (which parses to an
	// empty statement) declares as a UMD global; nil otherwise.
	UMDName *Identifier
}

func (es *EmptyStatement) statementNode()       {}
func (es *EmptyStatement) TokenLiteral() string { return es.Token.Literal }
func (es *EmptyStatement) String() string       { return ";" }

// --- New: Continue Statement ---
type ContinueStatement struct {
	Token *lexer.Token // The 'continue' token
	Label *Identifier  // Optional label to continue to
}

func (cs *ContinueStatement) statementNode()       {}
func (cs *ContinueStatement) TokenLiteral() string { return cs.Token.Literal }
func (cs *ContinueStatement) String() string {
	var out bytes.Buffer
	out.WriteString(cs.Token.Literal)
	if cs.Label != nil {
		out.WriteString(" ")
		out.WriteString(cs.Label.String())
	}
	out.WriteString(";")
	return out.String()
}

// --- New: DoWhileStatement ---

// DoWhileStatement represents a `do { ... } while (condition);` loop.
type DoWhileStatement struct {
	Token     *lexer.Token    // The 'do' token
	Body      *BlockStatement // The loop body
	Condition Expression      // The condition to check after the body
}

func (dws *DoWhileStatement) statementNode()       {}
func (dws *DoWhileStatement) TokenLiteral() string { return dws.Token.Literal }
func (dws *DoWhileStatement) String() string {
	var out bytes.Buffer
	out.WriteString("do ")
	out.WriteString(dws.Body.String())
	out.WriteString(" while (")
	out.WriteString(dws.Condition.String())
	out.WriteString(");")
	return out.String()
}

// --- With Statement ---

// WithStatement represents a 'with (expression) statement' statement.
type WithStatement struct {
	Token      *lexer.Token // The 'with' token
	Expression Expression   // The object expression to extend the scope with
	Body       Statement    // The statement to execute with the extended scope
}

func (ws *WithStatement) statementNode()       {}
func (ws *WithStatement) TokenLiteral() string { return ws.Token.Literal }
func (ws *WithStatement) String() string {
	var out bytes.Buffer
	out.WriteString("with (")
	if ws.Expression != nil {
		out.WriteString(ws.Expression.String())
	}
	out.WriteString(") ")
	if ws.Body != nil {
		out.WriteString(ws.Body.String())
	}
	return out.String()
}

// --- Exception Handling Statements ---

// TryStatement represents a try/catch/finally block.
type TryStatement struct {
	Token        *lexer.Token    // The 'try' token
	Body         *BlockStatement // The try block
	CatchClause  *CatchClause    // Optional catch clause
	FinallyBlock *BlockStatement // Optional finally block (Phase 3)
}

func (ts *TryStatement) statementNode()       {}
func (ts *TryStatement) TokenLiteral() string { return ts.Token.Literal }
func (ts *TryStatement) String() string {
	var out bytes.Buffer
	out.WriteString("try ")
	out.WriteString(ts.Body.String())
	if ts.CatchClause != nil {
		out.WriteString(" ")
		out.WriteString(ts.CatchClause.String())
	}
	if ts.FinallyBlock != nil {
		out.WriteString(" finally ")
		out.WriteString(ts.FinallyBlock.String())
	}
	return out.String()
}

// CatchClause represents a catch block.
type CatchClause struct {
	Token          *lexer.Token    // The 'catch' token
	Parameter      Expression      // Exception variable: identifier or destructuring pattern (optional in ES2019+)
	TypeAnnotation Expression      // Optional TS annotation on the binding: catch (e: unknown). Only any/unknown are legal (TS1196).
	Body           *BlockStatement // The catch block
}

func (cc *CatchClause) String() string {
	var out bytes.Buffer
	out.WriteString("catch")
	if cc.Parameter != nil {
		out.WriteString(" (")
		out.WriteString(cc.Parameter.String())
		if cc.TypeAnnotation != nil {
			out.WriteString(": ")
			out.WriteString(cc.TypeAnnotation.String())
		}
		out.WriteString(")")
	}
	out.WriteString(" ")
	out.WriteString(cc.Body.String())
	return out.String()
}

// ThrowStatement represents a throw statement.
type ThrowStatement struct {
	Token *lexer.Token // The 'throw' token
	Value Expression   // The expression to throw
}

func (ths *ThrowStatement) statementNode()       {}
func (ths *ThrowStatement) TokenLiteral() string { return ths.Token.Literal }
func (ths *ThrowStatement) String() string {
	var out bytes.Buffer
	out.WriteString(ths.Token.Literal)
	out.WriteString(" ")
	if ths.Value != nil {
		out.WriteString(ths.Value.String())
	}
	out.WriteString(";")
	return out.String()
}

// DebuggerStatement represents a debugger statement (no-op in runtime).
type DebuggerStatement struct {
	Token *lexer.Token // The 'debugger' token
}

func (ds *DebuggerStatement) statementNode()       {}
func (ds *DebuggerStatement) TokenLiteral() string { return ds.Token.Literal }
func (ds *DebuggerStatement) String() string       { return "debugger;" }

// --- TODO: Add more expression types later (Infix, Prefix, Call, If, etc.) ---

// PrefixExpression represents a prefix operator expression.
// <operator><Right>
// e.g., !true, -15
type PrefixExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The prefix token, e.g. ! or -
	Operator       string       // "!" or "-"
	Right          Expression   // The expression to the right of the operator
	Parenthesized  bool         // True if this expression was wrapped in parens: (-x)
}

func (pe *PrefixExpression) expressionNode()      {}
func (pe *PrefixExpression) TokenLiteral() string { return pe.Token.Literal }
func (pe *PrefixExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	out.WriteString(pe.Operator)
	if pe.Right != nil {
		out.WriteString(pe.Right.String())
	}
	out.WriteString(")")
	if pe.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", pe.ComputedType.String()))
	}
	return out.String()
}

// TypeofExpression represents a typeof operator expression.
// typeof <operand>
type TypeofExpression struct {
	BaseExpression              // Embed base for ComputedType (always string)
	Token          *lexer.Token // The 'typeof' token
	Operand        Expression   // The expression whose type we want to get
	Parenthesized  bool         // written as (typeof x), allowed left of **
}

func (te *TypeofExpression) expressionNode()      {}
func (te *TypeofExpression) TokenLiteral() string { return te.Token.Literal }
func (te *TypeofExpression) String() string {
	var out bytes.Buffer
	out.WriteString("typeof ")
	if te.Operand != nil {
		out.WriteString(te.Operand.String())
	}
	if te.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", te.ComputedType.String()))
	}
	return out.String()
}

// YieldExpression represents a yield expression in generator functions.
// yield [expression] or yield* [expression] for delegation
type YieldExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The 'yield' token
	Value          Expression   // The expression to yield (optional, can be nil)
	Delegate       bool         // True for yield* delegation
}

func (ye *YieldExpression) expressionNode()      {}
func (ye *YieldExpression) TokenLiteral() string { return ye.Token.Literal }
func (ye *YieldExpression) String() string {
	var out bytes.Buffer
	out.WriteString("yield")
	if ye.Delegate {
		out.WriteString("*")
	}
	if ye.Value != nil {
		out.WriteString(" ")
		out.WriteString(ye.Value.String())
	}
	if ye.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ye.ComputedType.String()))
	}
	return out.String()
}

// AwaitExpression represents an await expression (async/await).
// await <Argument>
type AwaitExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The 'await' token
	Argument       Expression   // The expression to await (typically a Promise)
}

func (ae *AwaitExpression) expressionNode()      {}
func (ae *AwaitExpression) TokenLiteral() string { return ae.Token.Literal }
func (ae *AwaitExpression) String() string {
	var out bytes.Buffer
	out.WriteString("await ")
	if ae.Argument != nil {
		out.WriteString(ae.Argument.String())
	}
	if ae.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ae.ComputedType.String()))
	}
	return out.String()
}

// TypeAssertionExpression represents a type assertion expression (value as Type)
type TypeAssertionExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The 'as' token
	Expression     Expression   // The expression being asserted
	TargetType     Expression   // The target type annotation
}

func (tae *TypeAssertionExpression) expressionNode()      {}
func (tae *TypeAssertionExpression) TokenLiteral() string { return tae.Token.Literal }
func (tae *TypeAssertionExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	if tae.Expression != nil {
		out.WriteString(tae.Expression.String())
	}
	out.WriteString(" as ")
	if tae.TargetType != nil {
		out.WriteString(tae.TargetType.String())
	}
	out.WriteString(")")
	if tae.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", tae.ComputedType.String()))
	}
	return out.String()
}

// SatisfiesExpression represents a satisfies expression (value satisfies Type)
type SatisfiesExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The 'satisfies' token
	Expression     Expression   // The expression being validated
	TargetType     Expression   // The target type annotation
}

func (se *SatisfiesExpression) expressionNode()      {}
func (se *SatisfiesExpression) TokenLiteral() string { return se.Token.Literal }
func (se *SatisfiesExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	if se.Expression != nil {
		out.WriteString(se.Expression.String())
	}
	out.WriteString(" satisfies ")
	if se.TargetType != nil {
		out.WriteString(se.TargetType.String())
	}
	out.WriteString(")")
	if se.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", se.ComputedType.String()))
	}
	return out.String()
}

// NonNullExpression represents a non-null assertion expression (value!)
// This is a TypeScript-only operator that asserts a value is not null/undefined
type NonNullExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The '!' token
	Expression     Expression   // The expression being asserted as non-null
}

func (nne *NonNullExpression) expressionNode()      {}
func (nne *NonNullExpression) TokenLiteral() string { return nne.Token.Literal }
func (nne *NonNullExpression) String() string {
	var out bytes.Buffer
	if nne.Expression != nil {
		out.WriteString(nne.Expression.String())
	}
	out.WriteString("!")
	if nne.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", nne.ComputedType.String()))
	}
	return out.String()
}

// InfixExpression represents an infix operator expression.
// <Left> <operator> <Right>
// e.g., 5 + 5, x == y
type InfixExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The operator token, e.g. +
	Left           Expression   // The expression to the left of the operator
	Operator       string       // e.g., "+", "-", "*", "/", "==", "!=", "<", ">"
	Right          Expression   // The expression to the right of the operator
	Parenthesized  bool         // True if wrapped in parens (distinguishes (a || b) ?? c from a || b ?? c)
}

func (ie *InfixExpression) expressionNode()      {}
func (ie *InfixExpression) TokenLiteral() string { return ie.Token.Literal }
func (ie *InfixExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	out.WriteString(ie.Left.String())
	out.WriteString(" " + ie.Operator + " ")
	out.WriteString(ie.Right.String())
	out.WriteString(")")
	if ie.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ie.ComputedType.String()))
	}
	return out.String()
}

// CallExpression represents a function call.
// <Function>(<Arguments>)
// Function can be an identifier or a function literal.
type CallExpression struct {
	BaseExpression                   // Embed base for ComputedType (Function's return type)
	Token               *lexer.Token // The '(' token
	Function            Expression   // Identifier or FunctionLiteral being called
	TypeArguments       []Expression // Type arguments (e.g., <string, number>)
	Arguments           []Expression // List of arguments
	IsDirectEval        bool         // True if this is a direct eval call: eval(...) where callee is plain Identifier "eval"
	ResolvedReflectType types.Type   // For Paserati.reflect<T>(): the fully resolved type T
}

func (ce *CallExpression) expressionNode()      {}
func (ce *CallExpression) TokenLiteral() string { return ce.Token.Literal }
func (ce *CallExpression) String() string {
	var out bytes.Buffer

	out.WriteString(ce.Function.String())

	// Add type arguments if present
	if len(ce.TypeArguments) > 0 {
		out.WriteString("<")
		for i, arg := range ce.TypeArguments {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(arg.String())
		}
		out.WriteString(">")
	}

	args := []string{}
	for _, arg := range ce.Arguments {
		if arg != nil {
			args = append(args, arg.String())
		}
	}
	out.WriteString("(")
	out.WriteString(strings.Join(args, ", "))
	out.WriteString(")")
	if ce.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ce.ComputedType.String()))
	}
	return out.String()
}

// NewExpression represents a constructor call with the `new` keyword.
// new <Constructor>(<Arguments>)
type NewExpression struct {
	BaseExpression              // Embed base for ComputedType (constructed object type)
	Token          *lexer.Token // The 'new' token
	Constructor    Expression   // Identifier or function being called as constructor
	TypeArguments  []Expression // Type arguments (e.g., <string, number>)
	Arguments      []Expression // List of arguments
}

func (ne *NewExpression) expressionNode()      {}
func (ne *NewExpression) TokenLiteral() string { return ne.Token.Literal }
func (ne *NewExpression) String() string {
	var out bytes.Buffer

	out.WriteString("new ")
	if ne.Constructor != nil {
		out.WriteString(ne.Constructor.String())
	} else {
		out.WriteString("<nil>")
	}

	// Add type arguments if present
	if len(ne.TypeArguments) > 0 {
		out.WriteString("<")
		for i, arg := range ne.TypeArguments {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(arg.String())
		}
		out.WriteString(">")
	}

	args := []string{}
	for _, arg := range ne.Arguments {
		if arg != nil {
			args = append(args, arg.String())
		}
	}
	out.WriteString("(")
	out.WriteString(strings.Join(args, ", "))
	out.WriteString(")")
	if ne.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ne.ComputedType.String()))
	}
	return out.String()
}

// TernaryExpression represents a conditional (ternary) expression.
// <Condition> ? <Consequence> : <Alternative>
type TernaryExpression struct {
	BaseExpression              // Embed base for ComputedType (Union of consequence/alternative types?)
	Token          *lexer.Token // The '?' token
	Condition      Expression
	Consequence    Expression
	Alternative    Expression
}

func (te *TernaryExpression) expressionNode()      {}
func (te *TernaryExpression) TokenLiteral() string { return te.Token.Literal }
func (te *TernaryExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	out.WriteString(te.Condition.String())
	out.WriteString(" ? ")
	out.WriteString(te.Consequence.String())
	out.WriteString(" : ")
	out.WriteString(te.Alternative.String())
	out.WriteString(")")
	if te.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", te.ComputedType.String()))
	}
	return out.String()
}

// --- NEW: TypeAliasStatement ---

// TypeAliasStatement represents a `type Name = Type;` declaration.
type TypeAliasStatement struct {
	Doc            string           // JSDoc comment directly before this node, delimiters stripped; "" if none
	Token          *lexer.Token     // The 'type' token
	Name           *Identifier      // The name of the alias
	TypeParameters []*TypeParameter // Generic type parameters (e.g., <T, U>)
	Type           Expression       // The type expression being aliased
}

func (tas *TypeAliasStatement) statementNode()       {}
func (tas *TypeAliasStatement) TokenLiteral() string { return tas.Token.Literal }
func (tas *TypeAliasStatement) String() string {
	var out bytes.Buffer
	out.WriteString(tas.TokenLiteral() + " ")
	out.WriteString(tas.Name.String())

	// Add type parameters if present
	if len(tas.TypeParameters) > 0 {
		out.WriteString("<")
		for i, tp := range tas.TypeParameters {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(tp.String())
		}
		out.WriteString(">")
	}

	out.WriteString(" = ")
	out.WriteString(tas.Type.String())
	out.WriteString(";")
	return out.String()
}

// --- NEW: UnionTypeExpression ---

// UnionTypeExpression represents a union type (e.g., string | number).
// For now, just binary unions (A | B). Can be nested for more types.
type UnionTypeExpression struct {
	BaseExpression              // Embed base for ComputedType (which will be a UnionType)
	Token          *lexer.Token // The '|' token
	Left           Expression   // The type expression on the left
	Right          Expression   // The type expression on the right
}

func (ute *UnionTypeExpression) expressionNode()      {}
func (ute *UnionTypeExpression) TokenLiteral() string { return ute.Token.Literal }
func (ute *UnionTypeExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	out.WriteString(ute.Left.String())
	out.WriteString(" | ")
	out.WriteString(ute.Right.String())
	out.WriteString(")")
	if ute.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ute.ComputedType.String()))
	}
	return out.String()
}

// --- NEW: IntersectionTypeExpression ---

// IntersectionTypeExpression represents an intersection type (e.g., A & B).
// For now, just binary intersections (A & B). Can be nested for more types.
type IntersectionTypeExpression struct {
	BaseExpression              // Embed base for ComputedType (which will be an IntersectionType)
	Token          *lexer.Token // The '&' token
	Left           Expression   // The type expression on the left
	Right          Expression   // The type expression on the right
}

func (ite *IntersectionTypeExpression) expressionNode()      {}
func (ite *IntersectionTypeExpression) TokenLiteral() string { return ite.Token.Literal }
func (ite *IntersectionTypeExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	out.WriteString(ite.Left.String())
	out.WriteString(" & ")
	out.WriteString(ite.Right.String())
	out.WriteString(")")
	if ite.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ite.ComputedType.String()))
	}
	return out.String()
}

// --- NEW: GenericTypeRef ---

// GenericTypeRef represents a generic type reference (e.g., Array<string>, Promise<number>).
type GenericTypeRef struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The identifier token
	Name           *Identifier  // The generic type name (e.g., "Array")
	TypeArguments  []Expression // The type arguments (e.g., [string] in Array<string>)
	// Qualifier is the namespace path for a qualified reference such as
	// `N.C<T>` (Name is then the rightmost identifier, `C`). Nil otherwise.
	Qualifier Expression
}

func (g *GenericTypeRef) expressionNode()      {}
func (g *GenericTypeRef) TokenLiteral() string { return g.Token.Literal }
func (g *GenericTypeRef) String() string {
	var out bytes.Buffer
	if g.Qualifier != nil {
		out.WriteString(g.Qualifier.String())
		out.WriteString(".")
	}
	out.WriteString(g.Name.Value)
	out.WriteString("<")
	args := []string{}
	for _, arg := range g.TypeArguments {
		args = append(args, arg.String())
	}
	out.WriteString(strings.Join(args, ", "))
	out.WriteString(">")
	if g.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", g.ComputedType.String()))
	}
	return out.String()
}

// --- NEW: ArrayLiteral ---

// ArrayLiteral represents an array literal expression (e.g., [1, "two"]).
type ArrayLiteral struct {
	BaseExpression              // Embed base for ComputedType (e.g., types.ArrayType)
	Token          *lexer.Token // The '[' token
	Elements       []Expression
	Parenthesized  bool // True if wrapped in parens: ([a]) is not an assignment pattern
	// CommaAfterSpread records that a spread element was directly followed by
	// a comma (`[...x,]`), which is fine in a literal but an early error once
	// the literal is reinterpreted as a destructuring pattern.
	CommaAfterSpread bool
	// Elisions marks which of Elements is a genuine elision - a real hole
	// written in source as an empty slot between commas ([1,,3], a
	// trailing [1,2,,], or new Array-style leading/only commas [,,,]) -
	// rather than an explicit `undefined`. Elements still holds an
	// UndefinedLiteral placeholder at that position (so every other AST
	// consumer - the checker, tuple-context checking, for-of spread
	// compilation, and the cover-grammar conversion to a destructuring
	// target - sees the exact same non-nil node shape it always has and
	// needs no changes); only compileArrayLiteral (compile_literal.go)
	// consults this parallel slice, to emit a real Hole value (paserati#300)
	// instead of Undefined at that position. nil (not every literal has
	// elisions) or, when non-nil, always the same length as Elements.
	Elisions []bool
}

func (al *ArrayLiteral) expressionNode()      {}
func (al *ArrayLiteral) TokenLiteral() string { return al.Token.Literal }
func (al *ArrayLiteral) String() string {
	var out bytes.Buffer
	elements := []string{}
	for _, el := range al.Elements {
		if el != nil {
			elements = append(elements, el.String())
		}
	}
	out.WriteString("[")
	out.WriteString(strings.Join(elements, ", "))
	out.WriteString("]")
	if al.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", al.ComputedType.String()))
	}
	return out.String()
}

// --- NEW: ArrayTypeExpression ---

// ArrayTypeExpression represents an array type syntax (e.g., number[]).
type ArrayTypeExpression struct {
	BaseExpression              // Embed base for ComputedType (types.ArrayType)
	Token          *lexer.Token // The '[' token
	ElementType    Expression   // The type expression for the elements
}

func (ate *ArrayTypeExpression) expressionNode()      {}
func (ate *ArrayTypeExpression) TokenLiteral() string { return ate.Token.Literal }
func (ate *ArrayTypeExpression) String() string {
	var out bytes.Buffer
	out.WriteString(ate.ElementType.String())
	out.WriteString("[]")
	if ate.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ate.ComputedType.String()))
	}
	return out.String()
}

// --- NEW: TupleTypeExpression ---

// TupleElementNode is one element of a tuple type: `A`, `A?` or `...A`.
type TupleElementNode struct {
	Type     Expression
	Optional bool
	Spread   bool
}

// TupleTypeExpression represents a tuple type syntax (e.g., [string, number, boolean?]).
type TupleTypeExpression struct {
	BaseExpression                    // Embed base for ComputedType (types.TupleType)
	Token          *lexer.Token       // The '[' token
	ElementTypes   []Expression       // The type expressions for each element
	OptionalFlags  []bool             // Which elements are optional (same length as ElementTypes)
	RestElement    Expression         // Optional rest element type (...T[])
	RestToken      *lexer.Token       // The '...' of the rest element
	Trailing       []Expression       // Elements after the rest: [...A, B, C]
	Elements       []TupleElementNode // Every element, in the order written
	// Unmodelled marks a variadic tuple the tuple type cannot express: a
	// second spread or an optional element after the rest.
	Unmodelled bool
	// InPattern marks a tuple in the extends clause of a conditional type;
	// the checker sets it.
	InPattern bool
}

func (tte *TupleTypeExpression) expressionNode()      {}
func (tte *TupleTypeExpression) TokenLiteral() string { return tte.Token.Literal }
func (tte *TupleTypeExpression) String() string {
	var out bytes.Buffer
	out.WriteString("[")

	for i, elemType := range tte.ElementTypes {
		if elemType != nil {
			out.WriteString(elemType.String())
		} else {
			out.WriteString("<nil>")
		}

		// Add optional marker if this element is optional
		if i < len(tte.OptionalFlags) && tte.OptionalFlags[i] {
			out.WriteString("?")
		}

		if i < len(tte.ElementTypes)-1 {
			out.WriteString(", ")
		}
	}

	// Add rest element if present
	if tte.RestElement != nil {
		if len(tte.ElementTypes) > 0 {
			out.WriteString(", ")
		}
		out.WriteString("...")
		out.WriteString(tte.RestElement.String())
	}
	for _, t := range tte.Trailing {
		out.WriteString(", ")
		out.WriteString(t.String())
	}

	out.WriteString("]")
	if tte.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", tte.ComputedType.String()))
	}
	return out.String()
}

// --- NEW: IndexExpression ---

// IndexExpression represents accessing an element by index (e.g., myArray[i]).
type IndexExpression struct {
	BaseExpression              // Embed base for ComputedType (element type)
	Token          *lexer.Token // The '[' token
	Left           Expression   // The expression evaluating to the array/object being indexed
	Index          Expression   // The expression evaluating to the index
}

func (ie *IndexExpression) expressionNode()      {}
func (ie *IndexExpression) TokenLiteral() string { return ie.Token.Literal }
func (ie *IndexExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	// Left is nil for the continuation segment of an optional chain (`a?.b[x]`).
	if ie.Left != nil {
		out.WriteString(ie.Left.String())
	}
	out.WriteString("[")
	if ie.Index != nil {
		out.WriteString(ie.Index.String())
	}
	out.WriteString("])")
	if ie.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ie.ComputedType.String()))
	}
	return out.String()
}

// --- NEW: MemberExpression ---

// MemberExpression represents accessing a property (e.g., object.property).
type MemberExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The '.' token
	Object         Expression   // The expression on the left (e.g., identifier, call result)
	Property       Expression   // The property access (identifier or computed expression)
}

func (me *MemberExpression) expressionNode()      {}
func (me *MemberExpression) TokenLiteral() string { return me.Token.Literal }
func (me *MemberExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	// Object is nil for the continuation segment of an optional chain (`a?.b.c`).
	if me.Object != nil {
		out.WriteString(me.Object.String())
	}
	out.WriteString(".")
	if me.Property != nil {
		out.WriteString(me.Property.String())
	}
	out.WriteString(")")
	if me.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", me.ComputedType.String()))
	}
	return out.String()
}

// ChainBase stands in for the missing receiver at the root of an optional
// chain's continuation while the checker types it. It never appears in a parsed
// tree: the checker installs it temporarily and restores the nil root.
type ChainBase struct {
	BaseExpression
	Token *lexer.Token
	// Receiver is the object the chain head's property was read from, which a
	// method call in the continuation passes as `this`.
	Receiver Expression
	// Operand is the expression this node stands for, by which narrowings
	// find it and errors name it.
	Operand Expression
}

func (cb *ChainBase) expressionNode()      {}
func (cb *ChainBase) TokenLiteral() string { return "" }
func (cb *ChainBase) String() string       { return "<chain>" }

// OptionalChainingExpression represents optional chaining property access (e.g., object?.property).
// For long chains like obj?.a.b.c, the entire chain after ?. is captured to enable proper short-circuiting.
type OptionalChainingExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The '?.' token
	Object         Expression   // The expression on the left (e.g., identifier, call result)
	Property       Expression   // The property access (identifier or computed expression)
	Continuation   Expression   // Optional: continuation of the chain (.b.c, [x], (), etc.) that should short-circuit together
	Parenthesized  bool         // True if wrapped in parens
}

func (oce *OptionalChainingExpression) expressionNode()      {}
func (oce *OptionalChainingExpression) TokenLiteral() string { return oce.Token.Literal }
func (oce *OptionalChainingExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	out.WriteString(oce.Object.String())
	out.WriteString("?.")
	out.WriteString(oce.Property.String())
	if oce.Continuation != nil {
		out.WriteString(oce.Continuation.String())
	}
	out.WriteString(")")
	if oce.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", oce.ComputedType.String()))
	}
	return out.String()
}

// OptionalIndexExpression represents optional computed property access (e.g., object?.[expression]).
type OptionalIndexExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The '?.' token
	Object         Expression   // The expression on the left (e.g., identifier, call result)
	Index          Expression   // The index expression (e.g., string, number, variable)
	Continuation   Expression   // Optional: continuation of the chain that should short-circuit together
	Parenthesized  bool         // True if wrapped in parens
}

func (oie *OptionalIndexExpression) expressionNode()      {}
func (oie *OptionalIndexExpression) TokenLiteral() string { return oie.Token.Literal }
func (oie *OptionalIndexExpression) String() string {
	var out bytes.Buffer
	out.WriteString("(")
	out.WriteString(oie.Object.String())
	out.WriteString("?.[")
	out.WriteString(oie.Index.String())
	out.WriteString("]")
	if oie.Continuation != nil {
		out.WriteString(oie.Continuation.String())
	}
	out.WriteString(")")
	if oie.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", oie.ComputedType.String()))
	}
	return out.String()
}

// OptionalCallExpression represents optional function call (e.g., func?.()).
type OptionalCallExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The '?.' token
	Function       Expression   // The function expression on the left
	TypeArguments  []Expression // Type arguments (e.g., func?.<string>())
	Arguments      []Expression // The function arguments
	Continuation   Expression   // Optional: continuation of the chain that should short-circuit together
	Parenthesized  bool         // True if wrapped in parens
}

func (oce *OptionalCallExpression) expressionNode()      {}
func (oce *OptionalCallExpression) TokenLiteral() string { return oce.Token.Literal }
func (oce *OptionalCallExpression) String() string {
	var out bytes.Buffer
	out.WriteString(oce.Function.String())
	out.WriteString("?.(")
	var args []string
	for _, a := range oce.Arguments {
		args = append(args, a.String())
	}
	out.WriteString(strings.Join(args, ", "))
	out.WriteString(")")
	if oce.Continuation != nil {
		out.WriteString(oce.Continuation.String())
	}
	if oce.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", oce.ComputedType.String()))
	}
	return out.String()
}

// --- NEW: Switch Statement Nodes ---

// SwitchCase represents a single case or default clause within a switch statement.
type SwitchCase struct {
	Token     *lexer.Token    // The 'case' or 'default' token
	Condition Expression      // The expression to match (nil for default)
	Body      *BlockStatement // The block of statements to execute
}

// Not a full Node, but needs String() for debugging SwitchStatement.String()
func (sc *SwitchCase) String() string {
	var out bytes.Buffer
	if sc.Condition != nil {
		out.WriteString("case ")
		out.WriteString(sc.Condition.String())
	} else {
		out.WriteString("default")
	}
	out.WriteString(":\n") // Use newline for better readability
	if sc.Body != nil {
		// Indent the body for clarity
		bodyStr := sc.Body.String()
		indentedBody := strings.ReplaceAll(bodyStr, "\n", "\n  ") // Indent lines
		out.WriteString("  ")
		out.WriteString(indentedBody)
		out.WriteString("\n")
	}
	return out.String()
}

// SwitchStatement represents a switch statement.
// switch (Expression) { Case* Default? Case* }
type SwitchStatement struct {
	Token      *lexer.Token  // The 'switch' token
	Expression Expression    // The expression being evaluated
	Cases      []*SwitchCase // The list of case/default clauses
}

func (ss *SwitchStatement) statementNode()       {}
func (ss *SwitchStatement) TokenLiteral() string { return ss.Token.Literal }
func (ss *SwitchStatement) String() string {
	var out bytes.Buffer
	out.WriteString("switch (")
	if ss.Expression != nil {
		out.WriteString(ss.Expression.String())
	}
	out.WriteString(") {\n")
	for _, c := range ss.Cases {
		// Indent cases slightly
		caseStr := c.String()
		indentedCase := strings.ReplaceAll(caseStr, "\n", "\n  ")
		out.WriteString("  ")
		out.WriteString(indentedCase)
	}
	out.WriteString("}")
	return out.String()
}

// ----------------------------------------------------------------------------
// Module System: Import/Export Statements
// ----------------------------------------------------------------------------

// ImportDeclaration represents an import statement
// import defaultImport from "module"
// import * as name from "module"
// import { export1, export2 } from "module"
// import { export1 as alias1 } from "module"
// import defaultImport, { export1, export2 } from "module"
// import defaultImport, * as name from "module"
type ImportDeclaration struct {
	Token      *lexer.Token      // The 'import' token
	Specifiers []ImportSpecifier // What to import (default, named, namespace)
	Source     *StringLiteral    // From where ("./module")
	IsTypeOnly bool              // true for "import type" statements
	IsDeferred bool              // true for "import defer * as ns" statements
	IsSource   bool              // true for "import source x" (source phase) statements
	Attributes map[string]string // Import attributes (e.g., { type: "json" })
	// ClauseToken is the first token after `import` (tsc's import clause
	// start), where grammar errors about the clause are reported.
	ClauseToken *lexer.Token
	// AttributesToken is the `with` keyword of the attributes, if any.
	AttributesToken *lexer.Token
}

func (id *ImportDeclaration) statementNode()       {}
func (id *ImportDeclaration) TokenLiteral() string { return id.Token.Literal }
func (id *ImportDeclaration) String() string {
	var out bytes.Buffer
	out.WriteString("import ")
	if id.IsTypeOnly {
		out.WriteString("type ")
	}
	if id.IsDeferred {
		out.WriteString("defer ")
	}

	if len(id.Specifiers) > 0 {
		specStrs := make([]string, len(id.Specifiers))
		for i, spec := range id.Specifiers {
			specStrs[i] = spec.String()
		}

		// Group specifiers by type for cleaner output
		hasDefault := false
		hasNamed := false
		hasNamespace := false

		for _, spec := range id.Specifiers {
			switch spec.(type) {
			case *ImportDefaultSpecifier:
				hasDefault = true
			case *ImportNamedSpecifier:
				hasNamed = true
			case *ImportNamespaceSpecifier:
				hasNamespace = true
			}
		}

		// Output in TypeScript order: default, named, namespace
		parts := []string{}
		for _, spec := range id.Specifiers {
			if _, ok := spec.(*ImportDefaultSpecifier); ok && hasDefault {
				parts = append(parts, spec.String())
				hasDefault = false // Only add once
			}
		}

		if hasNamed {
			namedParts := []string{}
			for _, spec := range id.Specifiers {
				if named, ok := spec.(*ImportNamedSpecifier); ok {
					namedParts = append(namedParts, named.String())
				}
			}
			if len(namedParts) > 0 {
				parts = append(parts, "{ "+strings.Join(namedParts, ", ")+" }")
			}
		}

		for _, spec := range id.Specifiers {
			if _, ok := spec.(*ImportNamespaceSpecifier); ok && hasNamespace {
				parts = append(parts, spec.String())
				hasNamespace = false // Only add once
			}
		}

		out.WriteString(strings.Join(parts, ", "))
	}

	if id.Source != nil {
		out.WriteString(" from ")
		out.WriteString(id.Source.String())
	}
	out.WriteString(";")
	return out.String()
}

// ImportSpecifier is the interface for different import specifier types
type ImportSpecifier interface {
	Node
	importSpecifier() // Marker method
}

// ImportDefaultSpecifier represents: import defaultName from "module"
type ImportDefaultSpecifier struct {
	Token *lexer.Token // The identifier token
	Local *Identifier  // Local binding name
}

func (ids *ImportDefaultSpecifier) importSpecifier()     {}
func (ids *ImportDefaultSpecifier) TokenLiteral() string { return ids.Token.Literal }
func (ids *ImportDefaultSpecifier) String() string       { return ids.Local.String() }

// ImportNamedSpecifier represents: import { name } or import { name as alias }
type ImportNamedSpecifier struct {
	Token      *lexer.Token // The imported name token
	Imported   *Identifier  // Original export name
	Local      *Identifier  // Local binding name (same as Imported if no alias)
	IsTypeOnly bool         // true for "import { type name }" syntax
}

func (ins *ImportNamedSpecifier) importSpecifier()     {}
func (ins *ImportNamedSpecifier) TokenLiteral() string { return ins.Token.Literal }
func (ins *ImportNamedSpecifier) String() string {
	if ins.Imported.Value != ins.Local.Value {
		return ins.Imported.String() + " as " + ins.Local.String()
	}
	return ins.Imported.String()
}

// ImportNamespaceSpecifier represents: import * as name from "module"
type ImportNamespaceSpecifier struct {
	Token *lexer.Token // The '*' token
	Local *Identifier  // Local binding name
}

func (ins *ImportNamespaceSpecifier) importSpecifier()     {}
func (ins *ImportNamespaceSpecifier) TokenLiteral() string { return ins.Token.Literal }
func (ins *ImportNamespaceSpecifier) String() string       { return "* as " + ins.Local.String() }

// ExportDeclaration is the interface for different export declaration types
type ExportDeclaration interface {
	Statement
	exportDeclaration() // Marker method
}

// ExportNamedDeclaration represents various named export forms:
// export const x = 1;
// export function foo() {}
// export { name1, name2 };
// export { name1 as alias1 };
// export { name1 } from "module";
type ExportNamedDeclaration struct {
	Token       *lexer.Token      // The 'export' token
	Declaration Statement         // Direct export: export const x = 1
	Specifiers  []ExportSpecifier // Named exports: export { x, y }
	Source      *StringLiteral    // Re-export source: export { x } from "mod"
	IsTypeOnly  bool              // true for "export type" statements
	// IsDefault marks `export default interface I {}`: Declaration is the
	// interface, exported as `default` only.
	IsDefault bool
	// Attributes are the import attributes of `export { x } from "m" with {...}`.
	Attributes      map[string]string
	AttributesToken *lexer.Token // the `with` keyword of the attributes, if any
}

func (end *ExportNamedDeclaration) statementNode()       {}
func (end *ExportNamedDeclaration) exportDeclaration()   {}
func (end *ExportNamedDeclaration) TokenLiteral() string { return end.Token.Literal }
func (end *ExportNamedDeclaration) String() string {
	var out bytes.Buffer
	out.WriteString("export ")
	if end.IsTypeOnly {
		out.WriteString("type ")
	}

	if end.Declaration != nil {
		// Direct export: export const x = 1;
		out.WriteString(end.Declaration.String())
	} else if len(end.Specifiers) > 0 {
		// Named exports: export { x, y }
		out.WriteString("{ ")
		specStrs := make([]string, len(end.Specifiers))
		for i, spec := range end.Specifiers {
			specStrs[i] = spec.String()
		}
		out.WriteString(strings.Join(specStrs, ", "))
		out.WriteString(" }")

		if end.Source != nil {
			out.WriteString(" from ")
			out.WriteString(end.Source.String())
		}
		out.WriteString(";")
	}

	return out.String()
}

// ExportDefaultDeclaration represents: export default expression
type ExportDefaultDeclaration struct {
	Token       *lexer.Token // The 'export' token
	Declaration Expression   // The default export expression
	// IsDeclaration is true for the `export default function/class ...`
	// declaration forms (a named one binds its name in the module scope),
	// false for `export default AssignmentExpression`.
	IsDeclaration bool
}

func (edd *ExportDefaultDeclaration) statementNode()       {}
func (edd *ExportDefaultDeclaration) exportDeclaration()   {}
func (edd *ExportDefaultDeclaration) TokenLiteral() string { return edd.Token.Literal }
func (edd *ExportDefaultDeclaration) String() string {
	var out bytes.Buffer
	out.WriteString("export default ")
	if edd.Declaration != nil {
		out.WriteString(edd.Declaration.String())
	}
	out.WriteString(";")
	return out.String()
}

// ExportAllDeclaration represents: export * from "module" or export * as name from "module"
// Also handles: export * as "string" from "module" (arbitrary module namespace names)
// And: export * from "module" with { type: "json" } (import attributes)
type ExportAllDeclaration struct {
	Token      *lexer.Token      // The 'export' token
	Exported   Expression        // Optional: export * as name from "module" or export * as "string" from "module"
	Source     *StringLiteral    // The module source
	IsTypeOnly bool              // true for "export type * from" statements
	Attributes map[string]string // Optional import attributes (e.g., { type: "json" })
	// AttributesToken is the `with` keyword of the attributes, if any.
	AttributesToken *lexer.Token
}

func (ead *ExportAllDeclaration) statementNode()       {}
func (ead *ExportAllDeclaration) exportDeclaration()   {}
func (ead *ExportAllDeclaration) TokenLiteral() string { return ead.Token.Literal }
func (ead *ExportAllDeclaration) String() string {
	var out bytes.Buffer
	out.WriteString("export ")
	if ead.IsTypeOnly {
		out.WriteString("type ")
	}
	out.WriteString("* ")
	if ead.Exported != nil {
		out.WriteString("as ")
		out.WriteString(ead.Exported.String())
		out.WriteString(" ")
	}
	if ead.Source != nil {
		out.WriteString("from ")
		out.WriteString(ead.Source.String())
	}
	out.WriteString(";")
	return out.String()
}

// ExportSpecifier represents individual export specifiers in export { ... }
type ExportSpecifier interface {
	Node
	exportSpecifier() // Marker method
}

// ExportNamedSpecifier represents: export { name } or export { name as alias } or export { name as "string" }
type ExportNamedSpecifier struct {
	Token    *lexer.Token // The exported name token
	Local    Expression   // Local name being exported (Identifier or StringLiteral)
	Exported Expression   // Export name (Identifier or StringLiteral, same as Local if no alias)
	// IsTypeOnly marks an inline `type` modifier: `export { type T, v }`.
	IsTypeOnly bool
}

func (ens *ExportNamedSpecifier) exportSpecifier()     {}
func (ens *ExportNamedSpecifier) TokenLiteral() string { return ens.Token.Literal }
func (ens *ExportNamedSpecifier) String() string {
	localStr := ens.Local.String()
	exportedStr := ens.Exported.String()
	if localStr != exportedStr {
		return localStr + " as " + exportedStr
	}
	return localStr
}

// ----------------------------------------------------------------------------
// Type Expressions (Used in Type Annotations and Type Aliases)
// ----------------------------------------------------------------------------

// FunctionTypeExpression represents a type like (number, string) => boolean
type FunctionTypeExpression struct {
	BaseExpression                  // Embed base for ComputedType (Function type)
	Token          *lexer.Token     // The '(' token starting the parameter list
	TypeParameters []*TypeParameter // Generic type parameters (e.g., <T, U>)
	Parameters     []Expression     // Slice of Expression nodes representing parameter types
	OptionalParams []bool           // Tracks optional parameters in method/call signatures
	RestParameter  Expression       // Optional rest parameter type (e.g., ...args: string[])
	// ParameterNames is each parameter's written name, then the rest
	// parameter's (types.Signature.ParameterNames convention).
	ParameterNames []string
	ThisType       Expression // Optional explicit `this` parameter type
	ReturnType     Expression // Expression node for the return type
	// IsMethodSignature marks `m(x: T): U` members of type literals and
	// interfaces, whose parameters stay bivariant under strictFunctionTypes.
	IsMethodSignature bool
}

func (fte *FunctionTypeExpression) expressionNode()      {}
func (fte *FunctionTypeExpression) TokenLiteral() string { return fte.Token.Literal }
func (fte *FunctionTypeExpression) String() string {
	var out bytes.Buffer

	// Add type parameters if present
	if len(fte.TypeParameters) > 0 {
		out.WriteString("<")
		for i, tp := range fte.TypeParameters {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(tp.String())
		}
		out.WriteString(">")
	}

	params := []string{}
	for _, p := range fte.Parameters {
		params = append(params, p.String())
	}

	if fte.RestParameter != nil {
		params = append(params, "..."+fte.RestParameter.String())
	}

	out.WriteString("(")
	out.WriteString(strings.Join(params, ", "))
	out.WriteString(") => ")
	out.WriteString(fte.ReturnType.String())

	return out.String()
}

// GetComputedType satisfies the Expression interface (placeholder)
// The actual type is determined during type checking.
func (fte *FunctionTypeExpression) GetComputedType() types.Type { return nil }

// --- NEW: MappedTypeExpression ---

// MappedTypeExpression represents a mapped type like { [P in K]: T }
// This is used for utility types like Partial<T>, Readonly<T>, etc.
type MappedTypeExpression struct {
	BaseExpression              // Embed base for ComputedType (types.MappedType)
	Token          *lexer.Token // The '{' token
	TypeParameter  *Identifier  // The iteration variable (e.g., "P" in [P in K])
	ConstraintType Expression   // The type being iterated over (e.g., K in [P in K])
	ValueType      Expression   // The resulting value type for each property
	NameType       Expression   // Optional key remapping: `[P in K as N]` (parsed, not yet applied by the checker)

	// Modifiers for the mapped type
	ReadonlyModifier string // "+", "-", or "" (for readonly modifier)
	OptionalModifier string // "+", "-", or "" (for optional modifier)
}

func (mte *MappedTypeExpression) expressionNode()      {}
func (mte *MappedTypeExpression) TokenLiteral() string { return mte.Token.Literal }
func (mte *MappedTypeExpression) String() string {
	var out bytes.Buffer

	out.WriteString("{ ")

	// Add modifiers
	if mte.ReadonlyModifier == "+" {
		out.WriteString("readonly ")
	} else if mte.ReadonlyModifier == "-" {
		out.WriteString("-readonly ")
	}

	out.WriteString("[")
	if mte.TypeParameter != nil {
		out.WriteString(mte.TypeParameter.String())
	}
	out.WriteString(" in ")
	if mte.ConstraintType != nil {
		out.WriteString(mte.ConstraintType.String())
	}
	out.WriteString("]")

	// Add optional modifier
	if mte.OptionalModifier == "+" {
		out.WriteString("?")
	} else if mte.OptionalModifier == "-" {
		out.WriteString("-?")
	}

	out.WriteString(": ")
	if mte.ValueType != nil {
		out.WriteString(mte.ValueType.String())
	}

	out.WriteString(" }")

	if mte.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", mte.ComputedType.String()))
	}

	return out.String()
}

// GetComputedType satisfies the Expression interface (placeholder)
// The actual type is determined during type checking.
func (mte *MappedTypeExpression) GetComputedType() types.Type { return mte.ComputedType }

// --- NEW: ConditionalTypeExpression ---

// ConditionalTypeExpression represents a conditional type like T extends U ? X : Y
type ConditionalTypeExpression struct {
	BaseExpression              // Embed base for ComputedType (types.ConditionalType)
	CheckType      Expression   // The type being checked (T in T extends U ? X : Y)
	ExtendsToken   *lexer.Token // The 'extends' token
	ExtendsType    Expression   // The type being extended/checked against (U in T extends U ? X : Y)
	QuestionToken  *lexer.Token // The '?' token
	TrueType       Expression   // The type when condition is true (X in T extends U ? X : Y)
	ColonToken     *lexer.Token // The ':' token
	FalseType      Expression   // The type when condition is false (Y in T extends U ? X : Y)
}

func (cte *ConditionalTypeExpression) expressionNode()      {}
func (cte *ConditionalTypeExpression) TokenLiteral() string { return cte.ExtendsToken.Literal }
func (cte *ConditionalTypeExpression) String() string {
	var out bytes.Buffer

	if cte.CheckType != nil {
		out.WriteString(cte.CheckType.String())
	}
	out.WriteString(" extends ")
	if cte.ExtendsType != nil {
		out.WriteString(cte.ExtendsType.String())
	}
	out.WriteString(" ? ")
	if cte.TrueType != nil {
		out.WriteString(cte.TrueType.String())
	}
	out.WriteString(" : ")
	if cte.FalseType != nil {
		out.WriteString(cte.FalseType.String())
	}

	if cte.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", cte.ComputedType.String()))
	}

	return out.String()
}

// GetComputedType satisfies the Expression interface
func (cte *ConditionalTypeExpression) GetComputedType() types.Type { return cte.ComputedType }

// --- NEW: TemplateLiteralTypeExpression ---

// TemplateLiteralTypeExpression represents a template literal type like `Hello ${T}!`
type TemplateLiteralTypeExpression struct {
	BaseExpression              // Embed base for ComputedType (types.TemplateLiteralType)
	Token          *lexer.Token // The opening '`' token
	Parts          []Node       // Alternating string parts and type expressions
}

func (tlte *TemplateLiteralTypeExpression) expressionNode()      {}
func (tlte *TemplateLiteralTypeExpression) TokenLiteral() string { return tlte.Token.Literal }
func (tlte *TemplateLiteralTypeExpression) String() string {
	var out bytes.Buffer
	out.WriteString("`")
	for i, part := range tlte.Parts {
		if i%2 == 0 {
			// String part - escape backticks and dollar signs
			str := part.String()
			str = strings.ReplaceAll(str, "`", "\\`")
			str = strings.ReplaceAll(str, "$", "\\$")
			out.WriteString(str)
		} else {
			// Type expression part
			out.WriteString("${")
			out.WriteString(part.String())
			out.WriteString("}")
		}
	}
	out.WriteString("`")
	if tlte.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", tlte.ComputedType.String()))
	}
	return out.String()
}

// GetComputedType satisfies the Expression interface
func (tlte *TemplateLiteralTypeExpression) GetComputedType() types.Type { return tlte.ComputedType }

// ReadonlyTypeExpression is the `readonly` type operator: `readonly T[]`,
// `readonly [A, B]`.
type ReadonlyTypeExpression struct {
	BaseExpression
	Token *lexer.Token // The 'readonly' token
	Type  Expression   // The array or tuple type it applies to
}

func (rte *ReadonlyTypeExpression) expressionNode()      {}
func (rte *ReadonlyTypeExpression) TokenLiteral() string { return rte.Token.Literal }
func (rte *ReadonlyTypeExpression) String() string {
	if rte.Type == nil {
		return "readonly"
	}
	return "readonly " + rte.Type.String()
}
func (rte *ReadonlyTypeExpression) GetComputedType() types.Type { return rte.ComputedType }

// --- NEW: KeyofTypeExpression ---

// KeyofTypeExpression represents a keyof type operator like keyof T
type KeyofTypeExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The 'keyof' token
	Type           Expression   // The type to get keys from
}

func (kte *KeyofTypeExpression) expressionNode()      {}
func (kte *KeyofTypeExpression) TokenLiteral() string { return kte.Token.Literal }
func (kte *KeyofTypeExpression) String() string {
	var out bytes.Buffer

	out.WriteString("keyof ")
	if kte.Type != nil {
		out.WriteString(kte.Type.String())
	}

	if kte.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", kte.ComputedType.String()))
	}

	return out.String()
}

// GetComputedType satisfies the Expression interface (placeholder)
// The actual type is determined during type checking.
func (kte *KeyofTypeExpression) GetComputedType() types.Type { return kte.ComputedType }

// --- NEW: TypeofTypeExpression ---

// TypeofTypeExpression represents a typeof type operator like typeof someVariable
// Used in type contexts to extract the type of a value
// ImportEqualsDeclaration is `import x = require("m")` (the module's
// `export =` value, or its namespace) or `import x = N.M` (an alias of an
// entity name), optionally `export`ed or `type`-only.
type ImportEqualsDeclaration struct {
	Token      *lexer.Token // The 'import' token
	Name       *Identifier
	Require    *StringLiteral // the module specifier of require("m"); nil for an entity alias
	Entity     Expression     // N.M (Identifier or MemberExpression); nil for require
	IsExported bool
	IsTypeOnly bool
}

func (ied *ImportEqualsDeclaration) statementNode()       {}
func (ied *ImportEqualsDeclaration) TokenLiteral() string { return ied.Token.Literal }
func (ied *ImportEqualsDeclaration) String() string {
	target := ""
	if ied.Require != nil {
		target = fmt.Sprintf("require(%q)", ied.Require.Value)
	} else if ied.Entity != nil {
		target = ied.Entity.String()
	}
	return fmt.Sprintf("import %s = %s;", ied.Name.Value, target)
}

// ExportAssignment is `export = expr;`: the module's whole export (CommonJS
// style, as declaration files for CommonJS packages use).
type ExportAssignment struct {
	Token      *lexer.Token // The 'export' token
	Expression Expression
}

func (ea *ExportAssignment) statementNode()       {}
func (ea *ExportAssignment) TokenLiteral() string { return ea.Token.Literal }
func (ea *ExportAssignment) String() string       { return "export = " + ea.Expression.String() + ";" }

// ImportTypeExpression is `import("specifier")` in a type: the module's
// namespace. It is used qualified (`import("x").T<A>`) or in a type query
// (`typeof import("x")`).
type ImportTypeExpression struct {
	BaseExpression
	Token     *lexer.Token // The 'import' token
	Specifier string
	Source    *StringLiteral // The specifier literal, for diagnostics
	// ResolutionMode is the "resolution-mode" import attribute ("import" or
	// "require"), or "".
	ResolutionMode string
}

func (ite *ImportTypeExpression) expressionNode()      {}
func (ite *ImportTypeExpression) TokenLiteral() string { return ite.Token.Literal }
func (ite *ImportTypeExpression) String() string {
	return fmt.Sprintf("import(%q)", ite.Specifier)
}

type TypeofTypeExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The 'typeof' token
	Identifier     string       // The identifier whose type we want (first segment, or full name for simple case)
	Path           []string     // Full dotted path segments, e.g. ["M2", "Point"] for typeof M2.Point
	// Import is set for `typeof import("x").a.b`: Path then holds the
	// segments after the import (empty for the module itself).
	Import *ImportTypeExpression
}

func (tte *TypeofTypeExpression) expressionNode()      {}
func (tte *TypeofTypeExpression) TokenLiteral() string { return tte.Token.Literal }
func (tte *TypeofTypeExpression) String() string {
	var out bytes.Buffer
	out.WriteString("typeof ")
	if len(tte.Path) > 0 {
		for i, seg := range tte.Path {
			if i > 0 {
				out.WriteByte('.')
			}
			out.WriteString(seg)
		}
	} else {
		out.WriteString(tte.Identifier)
	}
	if tte.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", tte.ComputedType.String()))
	}
	return out.String()
}

// GetComputedType satisfies the Expression interface (placeholder)
// The actual type is determined during type checking.
func (tte *TypeofTypeExpression) GetComputedType() types.Type { return tte.ComputedType }

// --- NEW: InferTypeExpression ---

// InferTypeExpression represents an infer type in conditional types like infer R
// Used within conditional types to infer and capture types
type InferTypeExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The 'infer' token
	TypeParameter  string       // The type parameter being inferred (e.g., 'R' in 'infer R')
	Constraint     Expression   // Optional constraint: `infer R extends string` (parsed, not yet checked)
}

func (ite *InferTypeExpression) expressionNode()      {}
func (ite *InferTypeExpression) TokenLiteral() string { return ite.Token.Literal }
func (ite *InferTypeExpression) String() string {
	var out bytes.Buffer

	out.WriteString("infer ")
	out.WriteString(ite.TypeParameter)

	if ite.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ite.ComputedType.String()))
	}

	return out.String()
}

// GetComputedType satisfies the Expression interface (placeholder)
// The actual type is determined during type checking.
func (ite *InferTypeExpression) GetComputedType() types.Type { return ite.ComputedType }

// --- NEW: TypePredicateExpression ---

// TypePredicateExpression represents a type predicate like 'x is string'
// Used in function return types to indicate that the function is a type guard
type TypePredicateExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The 'is' token
	Parameter      *Identifier  // The parameter being tested (e.g., "x" in "x is string")
	Type           Expression   // The type being tested for
	Asserts        bool         // `asserts x is T` / `asserts x` (an assertion signature)
}

func (tpe *TypePredicateExpression) expressionNode()      {}
func (tpe *TypePredicateExpression) TokenLiteral() string { return tpe.Token.Literal }
func (tpe *TypePredicateExpression) String() string {
	var out bytes.Buffer

	if tpe.Asserts {
		out.WriteString("asserts ")
	}
	if tpe.Parameter != nil {
		out.WriteString(tpe.Parameter.String())
	}
	out.WriteString(" is ")
	if tpe.Type != nil {
		out.WriteString(tpe.Type.String())
	}

	if tpe.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", tpe.ComputedType.String()))
	}

	return out.String()
}

// GetComputedType satisfies the Expression interface (placeholder)
// The actual type is determined during type checking.
func (tpe *TypePredicateExpression) GetComputedType() types.Type { return tpe.ComputedType }

// --- NEW: IndexedAccessTypeExpression ---

// IndexedAccessTypeExpression represents an indexed access type like T[K]
// Used to access properties of a type using a key type (e.g., Person["name"])
type IndexedAccessTypeExpression struct {
	BaseExpression              // Embed base for ComputedType
	Token          *lexer.Token // The '[' token
	ObjectType     Expression   // The type being indexed into (e.g., T in T[K])
	IndexType      Expression   // The key type used for indexing (e.g., K in T[K])
}

func (iate *IndexedAccessTypeExpression) expressionNode()      {}
func (iate *IndexedAccessTypeExpression) TokenLiteral() string { return iate.Token.Literal }
func (iate *IndexedAccessTypeExpression) String() string {
	var out bytes.Buffer

	if iate.ObjectType != nil {
		out.WriteString(iate.ObjectType.String())
	}
	out.WriteString("[")
	if iate.IndexType != nil {
		out.WriteString(iate.IndexType.String())
	}
	out.WriteString("]")

	if iate.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", iate.ComputedType.String()))
	}

	return out.String()
}

// GetComputedType satisfies the Expression interface (placeholder)
// The actual type is determined during type checking.
func (iate *IndexedAccessTypeExpression) GetComputedType() types.Type { return iate.ComputedType }

// ----------------------------------------------------------------------------
// END Type Expressions
// ----------------------------------------------------------------------------

// --- NEW: ObjectProperty (Helper for ObjectLiteral) ---
// Represents a single key-value pair within an object literal.
// For spread elements, Key will be a SpreadElement and Value will be nil.
type ObjectProperty struct {
	Key   Expression
	Value Expression
}

// String() for ObjectProperty (optional, but helpful for debugging)
func (op *ObjectProperty) String() string {
	// Check if this is a spread element
	if spreadElement, isSpread := op.Key.(*SpreadElement); isSpread {
		return fmt.Sprintf("...%s", spreadElement.Argument.String())
	}

	// Regular property
	keyStr := ""
	if op.Key != nil {
		keyStr = op.Key.String()
	}
	valStr := ""
	if op.Value != nil {
		valStr = op.Value.String()
	}
	return fmt.Sprintf("%s: %s", keyStr, valStr)
}

// --- END NEW: ObjectProperty ---

// ShorthandMethod represents a shorthand method in object literals like { method() { ... } }
type ShorthandMethod struct {
	BaseExpression              // Embed base for ComputedType (Function type)
	Token          *lexer.Token // The identifier token (method name)
	// SourceStart / SourceEnd delimit the node's source text for
	// Function.prototype.toString (paserati#524), as byte offsets + 1 so the
	// zero value means "not recorded"; see FunctionSource.
	SourceStart, SourceEnd int
	Name                   *Identifier     // Method name
	Parameters             []*Parameter    // Regular method parameters
	RestParameter          *RestParameter  // Optional rest parameter (...args)
	ReturnTypeAnnotation   Expression      // Optional return type annotation
	Body                   *BlockStatement // Method body
}

func (sm *ShorthandMethod) expressionNode()      {}
func (sm *ShorthandMethod) TokenLiteral() string { return sm.Token.Literal }
func (sm *ShorthandMethod) String() string {
	var out bytes.Buffer
	params := []string{}
	for _, p := range sm.Parameters {
		if p != nil {
			params = append(params, p.String())
		}
	}
	if sm.RestParameter != nil {
		params = append(params, sm.RestParameter.String())
	}

	out.WriteString(sm.Name.String())
	out.WriteString("(")
	out.WriteString(strings.Join(params, ", "))
	out.WriteString(")")

	if sm.ReturnTypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(sm.ReturnTypeAnnotation.String())
	}

	if sm.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", sm.ComputedType.String()))
	}

	out.WriteString(" ")
	if sm.Body != nil {
		out.WriteString(sm.Body.String())
	}
	return out.String()
}

// --- END NEW: ShorthandMethod ---

// ObjectLiteral represents an object literal expression (e.g., { key: value, "str_key": 1 }).
type ObjectLiteral struct {
	BaseExpression              // Embed base for ComputedType (e.g., types.ObjectType)
	Token          *lexer.Token // The '{' token
	// --- MODIFIED: Use slice instead of map to preserve order ---
	Properties    []*ObjectProperty
	Parenthesized bool // True if wrapped in parens: ({a}) is not an assignment pattern
}

func (ol *ObjectLiteral) expressionNode()      {}
func (ol *ObjectLiteral) TokenLiteral() string { return ol.Token.Literal }
func (ol *ObjectLiteral) String() string {
	var out bytes.Buffer
	propStrings := []string{}
	// --- MODIFIED: Iterate over properties ---
	for _, prop := range ol.Properties {
		propStrings = append(propStrings, prop.String())
	}

	out.WriteString("{")
	out.WriteString(strings.Join(propStrings, ", "))
	out.WriteString("}")
	if ol.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ol.ComputedType.String()))
	}
	return out.String()
}

// --- END NEW: ObjectLiteral ---

// ObjectTypeExpression represents an object type literal (e.g., { name: string; age: number }).
type ObjectTypeExpression struct {
	BaseExpression              // Embed base for ComputedType (which will be an ObjectType)
	Token          *lexer.Token // The '{' token
	Properties     []*ObjectTypeProperty
}

func (ote *ObjectTypeExpression) expressionNode()      {}
func (ote *ObjectTypeExpression) TokenLiteral() string { return ote.Token.Literal }
func (ote *ObjectTypeExpression) String() string {
	var out bytes.Buffer
	propStrings := []string{}
	for _, prop := range ote.Properties {
		propStrings = append(propStrings, prop.String())
	}

	out.WriteString("{ ")
	out.WriteString(strings.Join(propStrings, "; "))
	out.WriteString(" }")
	if ote.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ote.ComputedType.String()))
	}
	return out.String()
}

// ObjectTypeProperty represents a property in an object type literal.
type ObjectTypeProperty struct {
	Doc                  string      // JSDoc comment directly before this node, delimiters stripped; "" if none
	Name                 *Identifier // Property name (nil for call signatures and index signatures)
	Type                 Expression  // Property type annotation or function type for call signatures
	Optional             bool        // Whether the property is optional (for future use)
	Readonly             bool        // Whether the property is readonly
	WriteType            Expression  // What a `set` accessor paired with this getter takes
	accessor             typeAccessorKind
	IsCallSignature      bool         // Whether this is a call signature like (param: type): returnType
	IsConstructSignature bool         // Whether this is a construct signature like new (param: type): T
	Parameters           []Expression // Parameters for call/construct signatures
	ReturnType           Expression   // Return type for call/construct signatures

	// Index signature fields
	IsIndexSignature bool        // Whether this is an index signature like [key: string]: Type
	KeyName          *Identifier // The key parameter name (e.g., "key" in [key: string]: Type)
	KeyType          Expression  // The key type (e.g., "string" in [key: string]: Type)
	ValueType        Expression  // The value type (e.g., "Type" in [key: string]: Type)

	// Computed property fields
	IsComputedProperty bool       // Whether this is a computed property [expr]: Type
	ComputedName       Expression // The computed property expression
}

func (otp *ObjectTypeProperty) String() string {
	var out bytes.Buffer

	if otp.IsCallSignature {
		// Call signature: (param1: type1, param2: type2): returnType
		params := []string{}
		for _, p := range otp.Parameters {
			params = append(params, p.String())
		}
		out.WriteString("(")
		out.WriteString(strings.Join(params, ", "))
		out.WriteString("): ")
		if otp.ReturnType != nil {
			out.WriteString(otp.ReturnType.String())
		}
	} else if otp.IsIndexSignature {
		// Index signature: [key: string]: Type
		out.WriteString("[")
		if otp.KeyName != nil {
			out.WriteString(otp.KeyName.String())
		}
		out.WriteString(": ")
		if otp.KeyType != nil {
			out.WriteString(otp.KeyType.String())
		}
		out.WriteString("]: ")
		if otp.ValueType != nil {
			out.WriteString(otp.ValueType.String())
		}
	} else {
		// Regular property: name?: type
		if otp.Readonly {
			out.WriteString("readonly ")
		}
		if otp.Name != nil {
			out.WriteString(otp.Name.String())
		}
		if otp.Optional {
			out.WriteString("?")
		}
		out.WriteString(": ")
		if otp.Type != nil {
			out.WriteString(otp.Type.String())
		}
	}
	return out.String()
}

// --- END NEW: ObjectTypeExpression ---

// InterfaceDeclaration represents an interface declaration.
// interface Name { property: Type; method(): ReturnType; }
type InterfaceDeclaration struct {
	Doc            string               // JSDoc comment directly before this node, delimiters stripped; "" if none
	Token          *lexer.Token         // The 'interface' token
	Name           *Identifier          // Interface name
	TypeParameters []*TypeParameter     // Generic type parameters (e.g., <T, U>)
	Extends        []Expression         // Interfaces this interface extends (supports generic types)
	Properties     []*InterfaceProperty // Interface properties/methods
}

func (id *InterfaceDeclaration) statementNode()       {}
func (id *InterfaceDeclaration) TokenLiteral() string { return id.Token.Literal }
func (id *InterfaceDeclaration) String() string {
	var out bytes.Buffer
	out.WriteString("interface ")
	out.WriteString(id.Name.String())

	// Add type parameters if present
	if len(id.TypeParameters) > 0 {
		out.WriteString("<")
		for i, tp := range id.TypeParameters {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(tp.String())
		}
		out.WriteString(">")
	}

	// Add extends clause if present
	if len(id.Extends) > 0 {
		out.WriteString(" extends ")
		for i, ext := range id.Extends {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(ext.String())
		}
	}

	out.WriteString(" {\n")
	for _, prop := range id.Properties {
		out.WriteString("  ")
		out.WriteString(prop.String())
		out.WriteString(";\n")
	}
	out.WriteString("}")
	return out.String()
}

// InterfaceProperty represents a property or method signature in an interface.
type InterfaceProperty struct {
	Doc                    string      // JSDoc comment directly before this node, delimiters stripped; "" if none
	Name                   *Identifier // Property/method name
	ComputedName           Expression  // Computed property name for [expression]: syntax
	Type                   Expression  // Type annotation (for properties) or function type (for methods)
	IsMethod               bool        // Whether this is a method signature
	Optional               bool        // Whether the property is optional (Name?)
	Readonly               bool        // Whether the member is marked 'readonly'
	WriteType              Expression  // What a `set` accessor paired with this getter takes
	accessor               typeAccessorKind
	IsConstructorSignature bool // Whether this is a constructor signature (new (): T)
	IsComputedProperty     bool // Whether this is a computed property name [expr]:

	// Index signature fields
	IsIndexSignature bool        // Whether this is an index signature like [key: string]: Type
	KeyName          *Identifier // The key parameter name (e.g., "key" in [key: string]: Type)
	KeyType          Expression  // The key type (e.g., "string" in [key: string]: Type)
	ValueType        Expression  // The value type (e.g., "Type" in [key: string]: Type)
}

func (ip *InterfaceProperty) String() string {
	var out bytes.Buffer
	if ip.IsConstructorSignature {
		out.WriteString("new ")
		out.WriteString(ip.Type.String()) // This should be a function type for the constructor
	} else if ip.IsIndexSignature {
		// Index signature: [key: string]: Type
		out.WriteString("[")
		if ip.KeyName != nil {
			out.WriteString(ip.KeyName.String())
		}
		out.WriteString(": ")
		if ip.KeyType != nil {
			out.WriteString(ip.KeyType.String())
		}
		out.WriteString("]: ")
		if ip.ValueType != nil {
			out.WriteString(ip.ValueType.String())
		}
	} else if ip.IsComputedProperty {
		// Computed property: [expr]: Type
		out.WriteString("[")
		if ip.ComputedName != nil {
			out.WriteString(ip.ComputedName.String())
		}
		out.WriteString("]")
		if ip.Optional {
			out.WriteString("?")
		}
		out.WriteString(": ")
		out.WriteString(ip.Type.String())
	} else {
		out.WriteString(ip.Name.String())
		if ip.Optional {
			out.WriteString("?")
		}
		out.WriteString(": ")
		out.WriteString(ip.Type.String())
	}
	return out.String()
}

// ConstructorTypeExpression represents a constructor type signature like `new () => T`
type ConstructorTypeExpression struct {
	BaseExpression                  // Embed base for ComputedType
	Token          *lexer.Token     // The 'new' token
	TypeParameters []*TypeParameter // Optional type parameters: new<T>(...)
	Parameters     []Expression     // Parameter types for the constructor
	OptionalParams []bool           // Which parameters were written `name?: T`
	RestParameter  Expression       // Rest parameter type for variadic constructors
	ParameterNames []string         // as FunctionTypeExpression.ParameterNames
	ReturnType     Expression       // The constructed type (T in `new (): T`)
	IsAbstract     bool             // `abstract new (...) => T`
}

func (cte *ConstructorTypeExpression) expressionNode()      {}
func (cte *ConstructorTypeExpression) TokenLiteral() string { return cte.Token.Literal }
func (cte *ConstructorTypeExpression) String() string {
	var out bytes.Buffer
	params := []string{}
	for _, p := range cte.Parameters {
		params = append(params, p.String())
	}
	if cte.RestParameter != nil {
		params = append(params, "..."+cte.RestParameter.String())
	}

	out.WriteString("new (")
	out.WriteString(strings.Join(params, ", "))
	out.WriteString("): ")
	out.WriteString(cte.ReturnType.String())

	return out.String()
}

// --- END NEW ---

// --- NEW: Destructuring Assignment Support ---

// DestructuringElement represents a single element in destructuring pattern
type DestructuringElement struct {
	Target  Expression // Target variable (Identifier for now)
	Default Expression // Default value (nil if no default)
	IsRest  bool       // true if this is a rest element (...target)
}

// String() for DestructuringElement (helpful for debugging)
func (de *DestructuringElement) String() string {
	var out bytes.Buffer
	if de.IsRest {
		out.WriteString("...")
	}
	if de.Target != nil {
		out.WriteString(de.Target.String())
	}
	if de.Default != nil {
		out.WriteString(" = ")
		out.WriteString(de.Default.String())
	}
	return out.String()
}

// ArrayDestructuringAssignment represents [a, b, c] = expr
type ArrayDestructuringAssignment struct {
	BaseExpression                         // Embed base for ComputedType
	Token          *lexer.Token            // The '[' token
	Elements       []*DestructuringElement // Target variables/patterns
	Value          Expression              // RHS expression to destructure
}

func (ada *ArrayDestructuringAssignment) expressionNode()      {}
func (ada *ArrayDestructuringAssignment) TokenLiteral() string { return ada.Token.Literal }
func (ada *ArrayDestructuringAssignment) String() string {
	var out bytes.Buffer
	elements := []string{}
	for _, el := range ada.Elements {
		if el != nil {
			elements = append(elements, el.String())
		}
	}
	out.WriteString("[")
	out.WriteString(strings.Join(elements, ", "))
	out.WriteString("] = ")
	if ada.Value != nil {
		out.WriteString(ada.Value.String())
	}
	if ada.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", ada.ComputedType.String()))
	}
	return out.String()
}

// DestructuringProperty represents key: target in object destructuring
type DestructuringProperty struct {
	Key     Expression // Property name (Identifier or ComputedPropertyName)
	Target  Expression // Target variable (can be different from key)
	Default Expression // Default value (nil if no default)
}

// String() for DestructuringProperty (helpful for debugging)
func (dp *DestructuringProperty) String() string {
	var out bytes.Buffer
	if dp.Key != nil {
		out.WriteString(dp.Key.String())
	}
	if dp.Target != nil && dp.Target != dp.Key {
		out.WriteString(": ")
		out.WriteString(dp.Target.String())
	}
	if dp.Default != nil {
		out.WriteString(" = ")
		out.WriteString(dp.Default.String())
	}
	return out.String()
}

// ObjectDestructuringAssignment represents {a, b} = expr
type ObjectDestructuringAssignment struct {
	BaseExpression                          // Embed base for ComputedType
	Token          *lexer.Token             // The '{' token
	Properties     []*DestructuringProperty // Target properties/patterns
	RestProperty   *DestructuringElement    // Rest property (...rest) - optional
	Value          Expression               // RHS expression to destructure
}

func (oda *ObjectDestructuringAssignment) expressionNode()      {}
func (oda *ObjectDestructuringAssignment) TokenLiteral() string { return oda.Token.Literal }
func (oda *ObjectDestructuringAssignment) String() string {
	var out bytes.Buffer
	properties := []string{}
	for _, prop := range oda.Properties {
		if prop != nil {
			properties = append(properties, prop.String())
		}
	}
	if oda.RestProperty != nil {
		properties = append(properties, "..."+oda.RestProperty.String())
	}
	out.WriteString("{")
	out.WriteString(strings.Join(properties, ", "))
	out.WriteString("} = ")
	if oda.Value != nil {
		out.WriteString(oda.Value.String())
	}
	if oda.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", oda.ComputedType.String()))
	}
	return out.String()
}

// --- END NEW: Destructuring Assignment Support ---

// --- NEW: Destructuring Declaration Support ---

// ArrayDestructuringDeclaration represents let/const/var [a, b, c] = expr
type ArrayDestructuringDeclaration struct {
	Token          *lexer.Token            // The 'let', 'const', or 'var' token
	IsConst        bool                    // true for const, false for let/var
	Elements       []*DestructuringElement // Target variables/patterns
	TypeAnnotation Expression              // Optional type annotation (e.g., : [number, string])
	Value          Expression              // RHS expression to destructure
}

func (add *ArrayDestructuringDeclaration) statementNode()       {}
func (add *ArrayDestructuringDeclaration) TokenLiteral() string { return add.Token.Literal }
func (add *ArrayDestructuringDeclaration) String() string {
	var out bytes.Buffer
	out.WriteString(add.Token.Literal)
	out.WriteString(" ")

	elements := []string{}
	for _, el := range add.Elements {
		if el != nil {
			elements = append(elements, el.String())
		}
	}
	out.WriteString("[")
	out.WriteString(strings.Join(elements, ", "))
	out.WriteString("]")

	if add.TypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(add.TypeAnnotation.String())
	}

	if add.Value != nil {
		out.WriteString(" = ")
		out.WriteString(add.Value.String())
	}

	return out.String()
}

// DeclarationGroup represents a single let/const/var clause whose declarator
// list mixes plain bindings with destructuring patterns, e.g.
// `let r = 1, {a} = obj, b = 2`. There is no single AST node that can hold both
// kinds of declarator (VarDeclarator.Name is an *Identifier, and the
// destructuring declarations are statements in their own right), so the parser
// desugars such a clause into one declaration statement per declarator and
// groups them here, in source order.
//
// A DeclarationGroup introduces no scope of its own: its members must be
// checked/compiled exactly as if they were siblings in the enclosing statement
// list. In statement position the parser splices the members straight into that
// list, so a group normally only survives where a single Statement is required -
// most notably a `for` initializer (`for (let i = 0, {a} = obj; ...)`).
type DeclarationGroup struct {
	Token        *lexer.Token // The 'let', 'const', or 'var' token
	Declarations []Statement  // One declaration statement per declarator, in source order
}

func (dg *DeclarationGroup) statementNode()       {}
func (dg *DeclarationGroup) TokenLiteral() string { return dg.Token.Literal }
func (dg *DeclarationGroup) String() string {
	parts := []string{}
	for _, d := range dg.Declarations {
		if d != nil {
			parts = append(parts, d.String())
		}
	}
	return strings.Join(parts, "; ")
}

// ObjectDestructuringDeclaration represents let/const/var {a, b} = expr
type ObjectDestructuringDeclaration struct {
	Token          *lexer.Token             // The 'let', 'const', or 'var' token
	IsConst        bool                     // true for const, false for let/var
	Properties     []*DestructuringProperty // Target properties/patterns
	RestProperty   *DestructuringElement    // Rest property (...rest) - optional
	TypeAnnotation Expression               // Optional type annotation (e.g., : {a: number, b: string})
	Value          Expression               // RHS expression to destructure
}

func (odd *ObjectDestructuringDeclaration) statementNode()       {}
func (odd *ObjectDestructuringDeclaration) TokenLiteral() string { return odd.Token.Literal }
func (odd *ObjectDestructuringDeclaration) String() string {
	if odd == nil {
		return "<nil ObjectDestructuringDeclaration>"
	}
	var out bytes.Buffer
	out.WriteString(odd.Token.Literal)
	out.WriteString(" ")

	properties := []string{}
	for _, prop := range odd.Properties {
		if prop != nil {
			properties = append(properties, prop.String())
		}
	}
	if odd.RestProperty != nil {
		properties = append(properties, "..."+odd.RestProperty.String())
	}
	out.WriteString("{")
	out.WriteString(strings.Join(properties, ", "))
	out.WriteString("}")

	if odd.TypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(odd.TypeAnnotation.String())
	}

	if odd.Value != nil {
		out.WriteString(" = ")
		out.WriteString(odd.Value.String())
	}

	return out.String()
}

// --- END NEW: Destructuring Declaration Support ---

// --- NEW: Parameter Pattern Support ---

// ArrayParameterPattern represents array destructuring in function parameters
// Examples: ([a, b]: [number, number]) => {}
type ArrayParameterPattern struct {
	BaseExpression                         // Embed base for ComputedType
	Token          *lexer.Token            // The '[' token
	Elements       []*DestructuringElement // Parameter elements (can have defaults and rest)
}

func (app *ArrayParameterPattern) expressionNode()      {}
func (app *ArrayParameterPattern) TokenLiteral() string { return app.Token.Literal }
func (app *ArrayParameterPattern) String() string {
	if app == nil {
		return "[nil]"
	}
	var out bytes.Buffer
	elements := []string{}
	for _, el := range app.Elements {
		if el != nil {
			elements = append(elements, el.String())
		}
	}
	out.WriteString("[")
	out.WriteString(strings.Join(elements, ", "))
	out.WriteString("]")
	return out.String()
}

// ObjectParameterPattern represents object destructuring in function parameters
// Examples: ({x, y}: Point) => {}, ({name = "Unknown"}: {name?: string}) => {}
type ObjectParameterPattern struct {
	BaseExpression                          // Embed base for ComputedType
	Token          *lexer.Token             // The '{' token
	Properties     []*DestructuringProperty // Parameter properties (can have defaults)
	RestProperty   *DestructuringElement    // Rest property (...rest) - optional
}

func (opp *ObjectParameterPattern) expressionNode()      {}
func (opp *ObjectParameterPattern) TokenLiteral() string { return opp.Token.Literal }
func (opp *ObjectParameterPattern) String() string {
	if opp == nil {
		return "{<nil>}"
	}
	var out bytes.Buffer
	elements := []string{}
	for _, prop := range opp.Properties {
		if prop != nil {
			elements = append(elements, prop.String())
		}
	}
	if opp.RestProperty != nil {
		elements = append(elements, opp.RestProperty.String())
	}
	out.WriteString("{")
	out.WriteString(strings.Join(elements, ", "))
	out.WriteString("}")
	return out.String()
}

// --- END NEW: Parameter Pattern Support ---

// --- Function Overload Support ---

// FunctionSignature represents a function signature without a body (used in overloads)
type FunctionSignature struct {
	BaseExpression                    // Embed base for ComputedType (so it can be an Expression too)
	Token                *lexer.Token // The 'function' token
	Name                 *Identifier  // Function name (must match other overloads)
	TypeParameters       []*TypeParameter
	Parameters           []*Parameter   // Regular function parameters with type annotations
	RestParameter        *RestParameter // Optional rest parameter (...args)
	ReturnTypeAnnotation Expression     // Return type annotation (required for overloads)
	Declare              bool           // True for ambient `declare function` signatures
	HasBody              bool           // a body followed anyway (an error), parsed apart
}

func (fs *FunctionSignature) statementNode()       {}
func (fs *FunctionSignature) expressionNode()      {} // NEW: Also implement Expression interface
func (fs *FunctionSignature) TokenLiteral() string { return fs.Token.Literal }
func (fs *FunctionSignature) String() string {
	var out bytes.Buffer
	params := []string{}
	for _, p := range fs.Parameters {
		if p != nil {
			params = append(params, p.String())
		}
	}
	if fs.RestParameter != nil {
		params = append(params, fs.RestParameter.String())
	}

	out.WriteString(fs.TokenLiteral())
	if fs.Name != nil {
		out.WriteString(" ")
		out.WriteString(fs.Name.String())
	}
	out.WriteString("(")
	out.WriteString(strings.Join(params, ", "))
	out.WriteString(")")
	if fs.ReturnTypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(fs.ReturnTypeAnnotation.String())
	}
	if fs.ComputedType != nil {
		out.WriteString(fmt.Sprintf(" /* type: %s */", fs.ComputedType.String()))
	}
	out.WriteString(";")
	return out.String()
}

// FunctionOverloadGroup represents a group of function overload signatures plus an implementation
type FunctionOverloadGroup struct {
	Token          *lexer.Token         // The token of the first function declaration
	Name           *Identifier          // Function name (shared by all overloads)
	Overloads      []*FunctionSignature // The overload signatures (without bodies)
	Implementation *FunctionLiteral     // The implementation (with body)
}

func (fog *FunctionOverloadGroup) statementNode()       {}
func (fog *FunctionOverloadGroup) TokenLiteral() string { return fog.Token.Literal }
func (fog *FunctionOverloadGroup) String() string {
	var out bytes.Buffer

	// Print all overload signatures
	for _, overload := range fog.Overloads {
		out.WriteString(overload.String())
		out.WriteString("\n")
	}

	// Print implementation
	if fog.Implementation != nil {
		out.WriteString(fog.Implementation.String())
	}

	return out.String()
}

// --- Class-related AST Nodes ---

// Decorator represents a decorator applied to a class or class element: @expression
type Decorator struct {
	BaseExpression
	Token      *lexer.Token // The '@' token
	Expression Expression   // The decorator expression (identifier, member, call, paren)
}

func (d *Decorator) TokenLiteral() string { return d.Token.Literal }
func (d *Decorator) String() string {
	return "@" + d.Expression.String()
}

// ClassDeclaration represents a class declaration statement
type ClassDeclaration struct {
	Doc   string       // JSDoc comment directly before this node, delimiters stripped; "" if none
	Token *lexer.Token // The 'class' token
	// SourceStart / SourceEnd delimit the node's source text for
	// Function.prototype.toString (paserati#524), as byte offsets + 1 so the
	// zero value means "not recorded"; see FunctionSource.
	SourceStart, SourceEnd int
	Name                   *Identifier      // Class name
	TypeParameters         []*TypeParameter // Generic type parameters (e.g., <T, U>)
	SuperClass             Expression       // nil for basic classes (supports generic extends)
	// SuperTypeArgs are the type arguments of a qualified superclass
	// (`extends React.Component<P>`), which SuperClass leaves out.
	SuperTypeArgs []Expression
	Implements    []Expression // the types this class implements: names, qualified names and GenericTypeRefs
	Body          *ClassBody   // Class body containing methods and properties
	IsAbstract    bool         // true if this is an abstract class
	Declare       bool         // true for `declare class` (ambient, type-only)
	Decorators    []*Decorator // Decorators applied to the class
	// Expression is the class expression the checker made this declaration
	// of, nil for a class that was declared.
	Expression *ClassExpression
}

func (cd *ClassDeclaration) statementNode()       {}
func (cd *ClassDeclaration) TokenLiteral() string { return cd.Token.Literal }
func (cd *ClassDeclaration) String() string {
	var out bytes.Buffer
	if cd.IsAbstract {
		out.WriteString("abstract ")
	}
	out.WriteString("class ")
	if cd.Name != nil {
		out.WriteString(cd.Name.String())
	}

	// Add type parameters if present
	if len(cd.TypeParameters) > 0 {
		out.WriteString("<")
		for i, tp := range cd.TypeParameters {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(tp.String())
		}
		out.WriteString(">")
	}
	if cd.SuperClass != nil {
		out.WriteString(" extends ")
		out.WriteString(cd.SuperClass.String())
	}
	if len(cd.Implements) > 0 {
		out.WriteString(" implements ")
		for i, iface := range cd.Implements {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(iface.String())
		}
	}
	out.WriteString(" ")
	if cd.Body != nil {
		out.WriteString(cd.Body.String())
	}
	return out.String()
}

// ClassExpression represents a class expression (can be anonymous)
type ClassExpression struct {
	BaseExpression
	Token *lexer.Token // The 'class' token
	// SourceStart / SourceEnd delimit the node's source text for
	// Function.prototype.toString (paserati#524), as byte offsets + 1 so the
	// zero value means "not recorded"; see FunctionSource.
	SourceStart, SourceEnd int
	Name                   *Identifier      // nil for anonymous classes
	TypeParameters         []*TypeParameter // Generic type parameters (e.g., <T, U>)
	SuperClass             Expression       // nil for basic classes (supports generic extends)
	// SuperTypeArgs are the type arguments of a qualified superclass
	// (`extends React.Component<P>`), which SuperClass leaves out.
	SuperTypeArgs []Expression
	Implements    []Expression // the types this class implements: names, qualified names and GenericTypeRefs
	Body          *ClassBody   // Class body containing methods and properties
	IsAbstract    bool         // true if this is an abstract class
	Decorators    []*Decorator // Decorators applied to the class
}

func (ce *ClassExpression) TokenLiteral() string { return ce.Token.Literal }
func (ce *ClassExpression) String() string {
	var out bytes.Buffer
	if ce.IsAbstract {
		out.WriteString("abstract ")
	}
	out.WriteString("class")
	if ce.Name != nil {
		out.WriteString(" ")
		out.WriteString(ce.Name.String())
	}

	// Add type parameters if present
	if len(ce.TypeParameters) > 0 {
		out.WriteString("<")
		for i, tp := range ce.TypeParameters {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(tp.String())
		}
		out.WriteString(">")
	}
	if ce.SuperClass != nil {
		out.WriteString(" extends ")
		out.WriteString(ce.SuperClass.String())
	}
	if len(ce.Implements) > 0 {
		out.WriteString(" implements ")
		for i, iface := range ce.Implements {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(iface.String())
		}
	}
	out.WriteString(" ")
	if ce.Body != nil {
		out.WriteString(ce.Body.String())
	}
	return out.String()
}

// ClassBody represents the body of a class containing methods and properties
type ClassBody struct {
	Token              *lexer.Token            // The '{' token
	EndPos             int                     // Byte offset just past the closing '}'; see FunctionSource
	Methods            []*MethodDefinition     // Class method implementations
	Properties         []*PropertyDefinition   // Class properties
	ConstructorSigs    []*ConstructorSignature // Constructor overload signatures
	MethodSigs         []*MethodSignature      // Method overload signatures
	StaticInitializers []*BlockStatement       // Static initializer blocks: static { ... }
	IndexSignatures    []*ClassIndexSignature  // Index signatures: [key: K]: V
}

// ClassIndexSignature is an index signature member of a class body,
// `[key: K]: V`, optionally static and/or readonly. It declares no runtime
// member; it only shapes the instance (or constructor) type.
type ClassIndexSignature struct {
	Token     *lexer.Token // The '[' token
	KeyName   *Identifier
	KeyType   Expression
	ValueType Expression
	IsStatic  bool
	Readonly  bool
}

func (cb *ClassBody) TokenLiteral() string { return cb.Token.Literal }
func (cb *ClassBody) String() string {
	var out bytes.Buffer
	out.WriteString("{\n")

	for _, prop := range cb.Properties {
		out.WriteString("  ")
		out.WriteString(prop.String())
		out.WriteString("\n")
	}

	for _, method := range cb.Methods {
		out.WriteString("  ")
		out.WriteString(method.String())
		out.WriteString("\n")
	}

	out.WriteString("}")
	return out.String()
}

// MethodDefinition represents a method in a class
type MethodDefinition struct {
	Doc string // JSDoc comment directly before this node, delimiters stripped; "" if none
	BaseExpression
	Token       *lexer.Token     // The method name token
	Key         Expression       // Method name (Identifier or ComputedPropertyName)
	Value       *FunctionLiteral // Function implementation
	Kind        string           // "constructor", "method"
	IsStatic    bool             // For static method support
	IsPublic    bool             // For public access modifier
	IsPrivate   bool             // For private access modifier
	IsProtected bool             // For protected access modifier
	IsAbstract  bool             // For abstract methods (no implementation)
	IsOverride  bool             // For override keyword
	Decorators  []*Decorator     // Decorators applied to this method
}

func (md *MethodDefinition) TokenLiteral() string { return md.Token.Literal }
func (md *MethodDefinition) String() string {
	var out bytes.Buffer

	// Add access modifiers
	if md.IsPrivate {
		out.WriteString("private ")
	} else if md.IsProtected {
		out.WriteString("protected ")
	} else if md.IsPublic {
		out.WriteString("public ")
	}

	if md.IsAbstract {
		out.WriteString("abstract ")
	}
	if md.IsOverride {
		out.WriteString("override ")
	}
	if md.IsStatic {
		out.WriteString("static ")
	}
	if md.Kind == "constructor" {
		out.WriteString("constructor")
	} else if md.Kind == "getter" {
		out.WriteString("get ")
		if md.Key != nil {
			out.WriteString(md.Key.String())
		}
	} else if md.Kind == "setter" {
		out.WriteString("set ")
		if md.Key != nil {
			out.WriteString(md.Key.String())
		}
	} else if md.Key != nil {
		out.WriteString(md.Key.String())
	}
	if md.Value != nil {
		// Print function signature without 'function' keyword
		out.WriteString("(")
		if md.Value.Parameters != nil {
			for i, param := range md.Value.Parameters {
				if i > 0 {
					out.WriteString(", ")
				}
				out.WriteString(param.String())
			}
		}
		out.WriteString(") ")
		if md.Value.Body != nil {
			out.WriteString(md.Value.Body.String())
		}
	}
	return out.String()
}

// ConstructorSignature represents a constructor overload signature in a class
type ConstructorSignature struct {
	Token                *lexer.Token     // The 'constructor' token
	TypeParameters       []*TypeParameter // Generic type parameters (e.g., <T, U>)
	Parameters           []*Parameter     // Parameter list
	RestParameter        *RestParameter   // Rest parameter (if any)
	ReturnTypeAnnotation Expression       // Optional return type
	IsStatic             bool             // Access modifiers
	IsPublic             bool
	IsPrivate            bool
	IsProtected          bool
}

func (cs *ConstructorSignature) statementNode()       {}
func (cs *ConstructorSignature) TokenLiteral() string { return cs.Token.Literal }
func (cs *ConstructorSignature) String() string {
	var out bytes.Buffer

	// Add access modifiers
	if cs.IsPrivate {
		out.WriteString("private ")
	} else if cs.IsProtected {
		out.WriteString("protected ")
	} else if cs.IsPublic {
		out.WriteString("public ")
	}
	if cs.IsStatic {
		out.WriteString("static ")
	}

	out.WriteString("constructor(")
	if cs.Parameters != nil {
		for i, param := range cs.Parameters {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(param.String())
		}
	}
	out.WriteString(")")

	if cs.ReturnTypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(cs.ReturnTypeAnnotation.String())
	}
	out.WriteString(";")

	return out.String()
}

// MethodSignature represents a method overload signature in a class
type MethodSignature struct {
	Doc                  string           // JSDoc comment directly before this node, delimiters stripped; "" if none
	Token                *lexer.Token     // The method name token
	Key                  Expression       // Method name (Identifier or ComputedPropertyName)
	TypeParameters       []*TypeParameter // Generic type parameters (e.g., <T, U>)
	Parameters           []*Parameter     // Parameter list
	RestParameter        *RestParameter   // Rest parameter (if any)
	ReturnTypeAnnotation Expression       // Optional return type
	Kind                 string           // "method", "getter", "setter"
	Optional             bool             // Optional method marker (name?(): T)
	IsStatic             bool             // Access modifiers
	IsPublic             bool
	IsPrivate            bool
	IsProtected          bool
	IsAbstract           bool // Abstract method modifier
	IsOverride           bool // Override method modifier
	HasBody              bool // an abstract method written with a body (an error)
}

func (ms *MethodSignature) statementNode()       {}
func (ms *MethodSignature) TokenLiteral() string { return ms.Token.Literal }
func (ms *MethodSignature) String() string {
	var out bytes.Buffer

	// Add access modifiers
	if ms.IsPrivate {
		out.WriteString("private ")
	} else if ms.IsProtected {
		out.WriteString("protected ")
	} else if ms.IsPublic {
		out.WriteString("public ")
	}
	if ms.IsStatic {
		out.WriteString("static ")
	}
	if ms.IsAbstract {
		out.WriteString("abstract ")
	}
	if ms.IsOverride {
		out.WriteString("override ")
	}

	if ms.Kind == "getter" {
		out.WriteString("get ")
	} else if ms.Kind == "setter" {
		out.WriteString("set ")
	}

	if ms.Key != nil {
		out.WriteString(ms.Key.String())
	}
	if ms.Optional {
		out.WriteString("?")
	}

	out.WriteString("(")
	if ms.Parameters != nil {
		for i, param := range ms.Parameters {
			if i > 0 {
				out.WriteString(", ")
			}
			out.WriteString(param.String())
		}
	}
	out.WriteString(")")

	if ms.ReturnTypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(ms.ReturnTypeAnnotation.String())
	}
	out.WriteString(";")

	return out.String()
}

// ComputedPropertyName represents a computed property name [expression]
type ComputedPropertyName struct {
	BaseExpression
	Expr Expression // The computed expression
}

func (cpn *ComputedPropertyName) TokenLiteral() string { return "[" }
func (cpn *ComputedPropertyName) String() string       { return "[" + cpn.Expr.String() + "]" }

// PropertyDefinition represents a property declaration in a class
type PropertyDefinition struct {
	Doc string // JSDoc comment directly before this node, delimiters stripped; "" if none
	BaseExpression
	Token              *lexer.Token // The property name token
	Key                Expression   // Property name (Identifier or ComputedPropertyName)
	TypeAnnotation     Expression   // Type annotation (can be nil)
	Value              Expression   // Initializer expression (can be nil)
	IsStatic           bool         // For static property support
	Optional           bool         // Whether the property is optional (prop?)
	Readonly           bool         // Whether the property is readonly
	DefiniteAssignment bool         // Whether the property has a `!` definite-assignment assertion (prop!: T)
	IsPublic           bool         // For public access modifier
	IsPrivate          bool         // For private access modifier
	IsProtected        bool         // For private access modifier
	IsOverride         bool         // For override keyword
	IsDeclare          bool         // For declare keyword
	IsAbstract         bool         // For abstract keyword
	IsAccessor         bool         // For the auto-accessor `accessor` keyword
	Decorators         []*Decorator // Decorators applied to this property
	// FromThisAssignment marks a property synthesized in a JavaScript class
	// from a `this.name = value` statement; it was not written in the source.
	FromThisAssignment bool
}

func (pd *PropertyDefinition) TokenLiteral() string { return pd.Token.Literal }
func (pd *PropertyDefinition) String() string {
	var out bytes.Buffer

	// Add access modifiers
	if pd.IsPrivate {
		out.WriteString("private ")
	} else if pd.IsProtected {
		out.WriteString("protected ")
	} else if pd.IsPublic {
		out.WriteString("public ")
	}

	if pd.Readonly {
		out.WriteString("readonly ")
	}
	if pd.IsOverride {
		out.WriteString("override ")
	}
	if pd.IsStatic {
		out.WriteString("static ")
	}
	if pd.Key != nil {
		out.WriteString(pd.Key.String())
	}
	if pd.Optional {
		out.WriteString("?")
	}
	if pd.DefiniteAssignment {
		out.WriteString("!")
	}
	if pd.TypeAnnotation != nil {
		out.WriteString(": ")
		out.WriteString(pd.TypeAnnotation.String())
	}
	if pd.Value != nil {
		out.WriteString(" = ")
		out.WriteString(pd.Value.String())
	}
	out.WriteString(";")
	return out.String()
}

// --- AST Dump Utility ---

// DumpASTEnabled controls whether AST dumping is enabled
var DumpASTEnabled = false

// DumpAST prints a structured representation of the AST to stderr if enabled
func DumpAST(program *Program, title string) {
	if !DumpASTEnabled {
		return
	}

	fmt.Fprintf(os.Stderr, "\n=== AST DUMP: %s ===\n", title)
	if program == nil {
		fmt.Fprintf(os.Stderr, "Program: null\n")
		return
	}

	fmt.Fprintf(os.Stderr, "Program {\n")
	fmt.Fprintf(os.Stderr, "  statements: [\n")

	for i, stmt := range program.Statements {
		fmt.Fprintf(os.Stderr, "    [%d] ", i)
		dumpNode(stmt, "    ")
		if i < len(program.Statements)-1 {
			fmt.Fprintf(os.Stderr, ",")
		}
		fmt.Fprintf(os.Stderr, "\n")
	}

	fmt.Fprintf(os.Stderr, "  ]")

	if len(program.HoistedDeclarations) > 0 {
		fmt.Fprintf(os.Stderr, ",\n  hoistedDeclarations: {\n")
		count := 0
		for name, decl := range program.HoistedDeclarations {
			fmt.Fprintf(os.Stderr, "    %s: ", name)
			dumpNode(decl, "    ")
			if count < len(program.HoistedDeclarations)-1 {
				fmt.Fprintf(os.Stderr, ",")
			}
			fmt.Fprintf(os.Stderr, "\n")
			count++
		}
		fmt.Fprintf(os.Stderr, "  }")
	}

	fmt.Fprintf(os.Stderr, "\n}\n=== END AST DUMP ===\n\n")
}

// EnumDeclaration represents an enum declaration (enum Name { ... })
type EnumDeclaration struct {
	Doc string // JSDoc comment directly before this node, delimiters stripped; "" if none
	BaseExpression
	Token   *lexer.Token  // The 'enum' token
	Name    *Identifier   // Enum name
	Members []*EnumMember // Enum members
	IsConst bool          // true for const enums
	Declare bool          // `declare enum`: ambient
}

func (ed *EnumDeclaration) statementNode()       {}
func (ed *EnumDeclaration) TokenLiteral() string { return ed.Token.Literal }
func (ed *EnumDeclaration) String() string {
	var out bytes.Buffer
	if ed.IsConst {
		out.WriteString("const ")
	}
	out.WriteString("enum ")
	if ed.Name != nil {
		out.WriteString(ed.Name.String())
	}
	out.WriteString(" {\n")
	for i, member := range ed.Members {
		if i > 0 {
			out.WriteString(",\n")
		}
		out.WriteString("  ")
		out.WriteString(member.String())
	}
	out.WriteString("\n}")
	return out.String()
}

// EnumMember represents a member of an enum
type EnumMember struct {
	Doc   string       // JSDoc comment directly before this node, delimiters stripped; "" if none
	Token *lexer.Token // The member name token
	Name  *Identifier  // Member name
	Value Expression   // Optional initializer (nil for auto-increment)
}

func (em *EnumMember) TokenLiteral() string { return em.Token.Literal }
func (em *EnumMember) String() string {
	var out bytes.Buffer
	if em.Name != nil {
		out.WriteString(em.Name.String())
	}
	if em.Value != nil {
		out.WriteString(" = ")
		out.WriteString(em.Value.String())
	}
	return out.String()
}

// NamespaceDeclaration represents a TypeScript namespace declaration:
//
//	namespace Foo { ... }
//	export namespace Foo { ... }
//	declare namespace Foo { ... }
//
// Dotted forms (`namespace A.B.C { ... }`) are desugared at parse time into
// nested NamespaceDeclarations whose inner blocks carry IsExported=true.
type NamespaceDeclaration struct {
	BaseExpression
	Token      *lexer.Token    // The 'namespace' token
	Name       *Identifier     // Simple name (one segment)
	Body       *BlockStatement // Body block; statements may be ExportNamedDeclaration wrappers
	Declare    bool            // True for `declare namespace`
	IsExported bool            // True if declared as `export namespace ...`
	// AmbientModule is set for `declare module "m" { ... }` and
	// `declare global { ... }`: Name holds "m" (or "global") but binds nothing.
	AmbientModule bool
	// Shorthand marks `declare module "m";`, an ambient module without a
	// body: everything imported from it is any.
	Shorthand bool
}

func (n *NamespaceDeclaration) statementNode()       {}
func (n *NamespaceDeclaration) TokenLiteral() string { return n.Token.Literal }
func (n *NamespaceDeclaration) String() string {
	var out bytes.Buffer
	if n.Declare {
		out.WriteString("declare ")
	}
	if n.IsExported {
		out.WriteString("export ")
	}
	out.WriteString("namespace ")
	if n.Name != nil {
		out.WriteString(n.Name.String())
	}
	out.WriteString(" ")
	if n.Body != nil {
		out.WriteString(n.Body.String())
	}
	return out.String()
}

// dumpNode prints a structured representation of an AST node
func dumpNode(node Node, indent string) {
	if node == nil {
		fmt.Fprintf(os.Stderr, "null")
		return
	}

	switch n := node.(type) {
	case *LetStatement:
		fmt.Fprintf(os.Stderr, "LetStatement {\n")
		fmt.Fprintf(os.Stderr, "%s  name: ", indent)
		dumpNode(n.Name, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  typeAnnotation: ", indent)
		dumpNode(n.TypeAnnotation, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  value: ", indent)
		dumpNode(n.Value, indent+"  ")
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *VarStatement:
		fmt.Fprintf(os.Stderr, "VarStatement {\n")
		fmt.Fprintf(os.Stderr, "%s  name: ", indent)
		dumpNode(n.Name, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  typeAnnotation: ", indent)
		dumpNode(n.TypeAnnotation, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  value: ", indent)
		dumpNode(n.Value, indent+"  ")
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *ConstStatement:
		fmt.Fprintf(os.Stderr, "ConstStatement {\n")
		fmt.Fprintf(os.Stderr, "%s  name: ", indent)
		dumpNode(n.Name, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  typeAnnotation: ", indent)
		dumpNode(n.TypeAnnotation, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  value: ", indent)
		dumpNode(n.Value, indent+"  ")
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *ExpressionStatement:
		fmt.Fprintf(os.Stderr, "ExpressionStatement {\n")
		fmt.Fprintf(os.Stderr, "%s  expression: ", indent)
		dumpNode(n.Expression, indent+"  ")
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *ClassDeclaration:
		fmt.Fprintf(os.Stderr, "ClassDeclaration {\n")
		fmt.Fprintf(os.Stderr, "%s  name: ", indent)
		dumpNode(n.Name, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  superClass: ", indent)
		if n.SuperClass != nil {
			dumpNode(n.SuperClass, indent+"  ")
		} else {
			fmt.Fprintf(os.Stderr, "null")
		}
		fmt.Fprintf(os.Stderr, ",\n%s  body: ", indent)
		dumpNode(n.Body, indent+"  ")
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *ClassExpression:
		fmt.Fprintf(os.Stderr, "ClassExpression {\n")
		fmt.Fprintf(os.Stderr, "%s  name: ", indent)
		if n.Name != nil {
			dumpNode(n.Name, indent+"  ")
		} else {
			fmt.Fprintf(os.Stderr, "null")
		}
		fmt.Fprintf(os.Stderr, ",\n%s  superClass: ", indent)
		if n.SuperClass != nil {
			dumpNode(n.SuperClass, indent+"  ")
		} else {
			fmt.Fprintf(os.Stderr, "null")
		}
		fmt.Fprintf(os.Stderr, ",\n%s  body: ", indent)
		dumpNode(n.Body, indent+"  ")
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *ClassBody:
		fmt.Fprintf(os.Stderr, "ClassBody {\n")
		fmt.Fprintf(os.Stderr, "%s  properties: [", indent)
		for i, prop := range n.Properties {
			if i > 0 {
				fmt.Fprintf(os.Stderr, ", ")
			}
			dumpNode(prop, indent+"  ")
		}
		fmt.Fprintf(os.Stderr, "],\n%s  methods: [", indent)
		for i, method := range n.Methods {
			if i > 0 {
				fmt.Fprintf(os.Stderr, ", ")
			}
			dumpNode(method, indent+"  ")
		}
		fmt.Fprintf(os.Stderr, "]\n%s}", indent)

	case *PropertyDefinition:
		fmt.Fprintf(os.Stderr, "PropertyDefinition {\n")
		fmt.Fprintf(os.Stderr, "%s  key: ", indent)
		dumpNode(n.Key, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  typeAnnotation: ", indent)
		dumpNode(n.TypeAnnotation, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  value: ", indent)
		dumpNode(n.Value, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  isStatic: %t", indent, n.IsStatic)
		fmt.Fprintf(os.Stderr, ",\n%s  optional: %t", indent, n.Optional)
		fmt.Fprintf(os.Stderr, ",\n%s  readonly: %t", indent, n.Readonly)
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *MethodDefinition:
		fmt.Fprintf(os.Stderr, "MethodDefinition {\n")
		fmt.Fprintf(os.Stderr, "%s  key: ", indent)
		dumpNode(n.Key, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  kind: %q", indent, n.Kind)
		fmt.Fprintf(os.Stderr, ",\n%s  value: ", indent)
		dumpNode(n.Value, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  isStatic: %t", indent, n.IsStatic)
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *NewExpression:
		fmt.Fprintf(os.Stderr, "NewExpression {\n")
		fmt.Fprintf(os.Stderr, "%s  constructor: ", indent)
		dumpNode(n.Constructor, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  typeArguments: [", indent)
		for i, arg := range n.TypeArguments {
			if i > 0 {
				fmt.Fprintf(os.Stderr, ", ")
			}
			dumpNode(arg, indent+"  ")
		}
		fmt.Fprintf(os.Stderr, "]\n%s}", indent)

	case *CallExpression:
		fmt.Fprintf(os.Stderr, "CallExpression {\n")
		fmt.Fprintf(os.Stderr, "%s  function: ", indent)
		dumpNode(n.Function, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  typeArguments: [", indent)
		for i, arg := range n.TypeArguments {
			if i > 0 {
				fmt.Fprintf(os.Stderr, ", ")
			}
			dumpNode(arg, indent+"  ")
		}
		fmt.Fprintf(os.Stderr, "],\n%s  arguments: [", indent)
		for i, arg := range n.Arguments {
			if i > 0 {
				fmt.Fprintf(os.Stderr, ", ")
			}
			dumpNode(arg, indent+"  ")
		}
		fmt.Fprintf(os.Stderr, "]\n%s}", indent)

	case *MemberExpression:
		fmt.Fprintf(os.Stderr, "MemberExpression {\n")
		fmt.Fprintf(os.Stderr, "%s  object: ", indent)
		dumpNode(n.Object, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  property: ", indent)
		dumpNode(n.Property, indent+"  ")
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *AssignmentExpression:
		fmt.Fprintf(os.Stderr, "AssignmentExpression {\n")
		fmt.Fprintf(os.Stderr, "%s  operator: %q", indent, n.Operator)
		fmt.Fprintf(os.Stderr, ",\n%s  left: ", indent)
		dumpNode(n.Left, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  value: ", indent)
		dumpNode(n.Value, indent+"  ")
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *Identifier:
		fmt.Fprintf(os.Stderr, "Identifier { name: %q }", n.Value)

	case *StringLiteral:
		fmt.Fprintf(os.Stderr, "StringLiteral { value: %q }", n.Value)

	case *NumberLiteral:
		fmt.Fprintf(os.Stderr, "NumberLiteral { value: %g }", n.Value)

	case *BigIntLiteral:
		fmt.Fprintf(os.Stderr, "BigIntLiteral { value: %q }", n.Value)

	case *BooleanLiteral:
		fmt.Fprintf(os.Stderr, "BooleanLiteral { value: %t }", n.Value)

	case *NullLiteral:
		fmt.Fprintf(os.Stderr, "NullLiteral")

	case *UndefinedLiteral:
		fmt.Fprintf(os.Stderr, "UndefinedLiteral")

	case *ThisExpression:
		fmt.Fprintf(os.Stderr, "ThisExpression")

	case *FunctionLiteral:
		fmt.Fprintf(os.Stderr, "FunctionLiteral {\n")
		fmt.Fprintf(os.Stderr, "%s  name: ", indent)
		if n.Name != nil {
			dumpNode(n.Name, indent+"  ")
		} else {
			fmt.Fprintf(os.Stderr, "null")
		}
		fmt.Fprintf(os.Stderr, ",\n%s  typeParameters: [", indent)
		for i, typeParam := range n.TypeParameters {
			if i > 0 {
				fmt.Fprintf(os.Stderr, ", ")
			}
			dumpNode(typeParam, indent+"  ")
		}
		fmt.Fprintf(os.Stderr, "],\n%s  parameters: [", indent)
		for i, param := range n.Parameters {
			if i > 0 {
				fmt.Fprintf(os.Stderr, ", ")
			}
			dumpNode(param, indent+"  ")
		}
		fmt.Fprintf(os.Stderr, "],\n%s  restParameter: ", indent)
		if n.RestParameter != nil {
			dumpNode(n.RestParameter, indent+"  ")
		} else {
			fmt.Fprintf(os.Stderr, "null")
		}
		fmt.Fprintf(os.Stderr, ",\n%s  returnTypeAnnotation: ", indent)
		if n.ReturnTypeAnnotation != nil {
			dumpNode(n.ReturnTypeAnnotation, indent+"  ")
		} else {
			fmt.Fprintf(os.Stderr, "null")
		}
		fmt.Fprintf(os.Stderr, ",\n%s  body: ", indent)
		if n.Body != nil {
			dumpNode(n.Body, indent+"  ")
		} else {
			fmt.Fprintf(os.Stderr, "null")
		}
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *BlockStatement:
		fmt.Fprintf(os.Stderr, "BlockStatement {\n")
		fmt.Fprintf(os.Stderr, "%s  statements: [", indent)
		for i, stmt := range n.Statements {
			if i > 0 {
				fmt.Fprintf(os.Stderr, ", ")
			}
			fmt.Fprintf(os.Stderr, "\n%s    ", indent)
			dumpNode(stmt, indent+"    ")
		}
		if len(n.Statements) > 0 {
			fmt.Fprintf(os.Stderr, "\n%s  ", indent)
		}
		fmt.Fprintf(os.Stderr, "]\n%s}", indent)

	case *Parameter:
		fmt.Fprintf(os.Stderr, "Parameter {\n")
		fmt.Fprintf(os.Stderr, "%s  name: ", indent)
		dumpNode(n.Name, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  typeAnnotation: ", indent)
		dumpNode(n.TypeAnnotation, indent+"  ")
		fmt.Fprintf(os.Stderr, ",\n%s  optional: %t", indent, n.Optional)
		fmt.Fprintf(os.Stderr, ",\n%s  defaultValue: ", indent)
		dumpNode(n.DefaultValue, indent+"  ")
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	case *RestParameter:
		fmt.Fprintf(os.Stderr, "RestParameter {\n")
		fmt.Fprintf(os.Stderr, "%s  name: ", indent)
		if n.Name != nil {
			dumpNode(n.Name, indent+"  ")
		} else {
			fmt.Fprintf(os.Stderr, "null")
		}
		fmt.Fprintf(os.Stderr, ",\n%s  typeAnnotation: ", indent)
		if n.TypeAnnotation != nil {
			dumpNode(n.TypeAnnotation, indent+"  ")
		} else {
			fmt.Fprintf(os.Stderr, "null")
		}
		fmt.Fprintf(os.Stderr, "\n%s}", indent)

	default:
		// Fallback for unhandled node types
		fmt.Fprintf(os.Stderr, "%T { /* details not implemented */ }", node)
	}
}

// FunctionSourceSpan returns the byte span [start, end) of a function-like
// node's source text - what Function.prototype.toString returns for the
// function it creates (paserati#524). A recorded SourceStart/SourceEnd wins;
// otherwise the span runs from the node's own token to the end of its body.
// ok is false when the span is unknown.
func FunctionSourceSpan(n Node) (start, end int, ok bool) {
	pick := func(recStart, recEnd int, tok *lexer.Token, bodyEnd int) (int, int, bool) {
		start, end := recStart-1, recEnd-1
		if recStart == 0 && tok != nil {
			start = tok.StartPos
		}
		if recEnd == 0 {
			end = bodyEnd
		}
		return start, end, start >= 0 && end > start
	}
	switch f := n.(type) {
	case *FunctionLiteral:
		bodyEnd := 0
		if f.Body != nil {
			bodyEnd = f.Body.EndPos
		}
		return pick(f.SourceStart, f.SourceEnd, f.Token, bodyEnd)
	case *ArrowFunctionLiteral:
		bodyEnd := 0
		if b, isBlock := f.Body.(*BlockStatement); isBlock && b != nil {
			bodyEnd = b.EndPos
		}
		return pick(f.SourceStart, f.SourceEnd, nil, bodyEnd)
	case *ShorthandMethod:
		bodyEnd := 0
		if f.Body != nil {
			bodyEnd = f.Body.EndPos
		}
		return pick(f.SourceStart, f.SourceEnd, f.Token, bodyEnd)
	case *ClassDeclaration:
		bodyEnd := 0
		if f.Body != nil {
			bodyEnd = f.Body.EndPos
		}
		return pick(f.SourceStart, f.SourceEnd, f.Token, bodyEnd)
	case *ClassExpression:
		bodyEnd := 0
		if f.Body != nil {
			bodyEnd = f.Body.EndPos
		}
		return pick(f.SourceStart, f.SourceEnd, f.Token, bodyEnd)
	}
	return 0, 0, false
}
