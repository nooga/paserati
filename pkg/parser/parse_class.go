package parser

import (
	"fmt"

	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/lexer"
)

// isValidMethodName checks if the current token can be used as a method name
// In JavaScript/TypeScript, keywords and string literals can be used as method names
func (p *Parser) isValidMethodName() bool {
	switch p.curToken.Type {
	case lexer.IDENT:
		return true
	case lexer.STRING:
		return true
	case lexer.NUMBER: // Allow numeric method names like 42()
		return true
	case lexer.BIGINT: // Allow bigint method names like 1n()
		return true
	case lexer.PRIVATE_IDENT: // Allow private identifiers like #privateName()
		return true
	// Allow keywords as method names
	case lexer.RETURN, lexer.IF, lexer.ELSE, lexer.FOR, lexer.WHILE, lexer.FUNCTION,
		lexer.LET, lexer.CONST, lexer.VAR, lexer.CLASS, lexer.INTERFACE, lexer.TYPE,
		lexer.IMPORT, lexer.EXPORT, lexer.EXTENDS, lexer.IMPLEMENTS, lexer.ABSTRACT,
		lexer.STATIC, lexer.PUBLIC, lexer.PRIVATE, lexer.PROTECTED, lexer.READONLY,
		lexer.YIELD, lexer.TRY, lexer.CATCH, lexer.FINALLY, lexer.THROW, lexer.BREAK,
		lexer.CONTINUE, lexer.SWITCH, lexer.CASE, lexer.DEFAULT, lexer.NEW, lexer.DELETE,
		lexer.TYPEOF, lexer.INSTANCEOF, lexer.IN, lexer.OF, lexer.THIS, lexer.SUPER,
		lexer.AS, lexer.SATISFIES, lexer.GET, lexer.SET, lexer.ENUM, lexer.DO, lexer.VOID,
		lexer.KEYOF, lexer.INFER, lexer.IS, lexer.FROM, lexer.TRUE, lexer.FALSE,
		lexer.WITH, lexer.ASYNC, lexer.AWAIT, lexer.NULL, lexer.UNDEFINED, lexer.DEBUGGER, lexer.OVERRIDE:
		return true
	default:
		return false
	}
}

// parseClassDeclaration parses a class declaration statement
// Syntax: class ClassName [extends SuperClass] { classBody }
func (p *Parser) parseClassDeclaration() Statement {
	classToken := p.curToken
	isAbstractClass := p.abstractClassPending
	p.abstractClassPending = false

	// All parts of a class, including its name and heritage, are strict mode code.
	savedStrict := p.strictMode
	p.strictMode = true
	defer func() { p.strictMode = savedStrict }()

	// Class name: must be an identifier-like token (includes contextual keywords
	// like 'abstract', 'from', 'of', 'type', 'async', etc. that are valid names).
	p.nextToken()
	if !p.curTokenIsIdentLike() {
		if p.canRecover() && !p.curTokenIs(lexer.LBRACE) && !p.curTokenIs(lexer.EXTENDS) && !p.curTokenIs(lexer.IMPLEMENTS) && !p.curTokenIs(lexer.LT) {
			// tsc: no name, then parseExpected('{') fails; the class is empty
			// and the token is left to the next statement.
			p.addErrorWithCode(p.curToken, errors.TS1005, "'{' expected.")
			p.stepBackForMissing()
			return nil
		}
		p.addError(p.curToken, fmt.Sprintf("expected class name, got %s", p.curToken.Type))
		return nil
	}

	name := &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	p.checkClassName(name)

	// Parse type parameters if present (same pattern as interfaces)
	typeParameters := p.tryParseTypeParameters()
	if p.jsFile && len(typeParameters) == 0 {
		// `@template T` on a JS class declares its type parameters.
		typeParameters = p.jsdocClassTemplates(classToken.StartPos)
	}
	savedClassTpl := p.classTplLocals
	p.classTplLocals = tpNames(typeParameters)
	defer func() { p.classTplLocals = savedClassTpl }()

	superClass, superTypeArgs, implements, ok := p.parseClassHeritage()
	if !ok {
		return nil
	}

	if !p.expectPeek(lexer.LBRACE) {
		return nil
	}

	p.classBodyName = name.Value
	p.classBodyAbstract = isAbstractClass
	body := p.parseClassBody()
	if body == nil {
		return nil
	}

	// parseClassBody leaves us at the '}' token, don't advance past it
	// Let the main parsing loop handle advancing to the next token

	return &ClassDeclaration{
		Token:          classToken,
		Name:           name,
		TypeParameters: typeParameters,
		SuperClass:     superClass,
		SuperTypeArgs:  superTypeArgs,
		Implements:     implements,
		Body:           body,
	}
}

// parseDeclareClassStatement parses a `declare class` (ambient class declaration).
// Validates ambient constraints and returns the ClassDeclaration with Declare=true
// so the checker registers the class type for inheritance/type checking, while the
// compiler skips code generation for it.
func (p *Parser) parseDeclareClassStatement() Statement {
	p.ambientClass++
	defer func() { p.ambientClass-- }()
	return p.finishDeclareClass(p.parseClassDeclaration())
}

// finishDeclareClass marks a parsed class ambient (`declare class`,
// `declare abstract class`) and reports what an ambient class body cannot
// contain.
func (p *Parser) finishDeclareClass(classStmt Statement) Statement {
	if classStmt == nil {
		return nil
	}
	cd, ok := classStmt.(*ClassDeclaration)
	if !ok || cd.Body == nil {
		return nil
	}
	cd.Declare = true
	// TS1183: method with a body in ambient context
	for _, method := range cd.Body.Methods {
		if method.Value != nil && method.Value.Body != nil {
			p.addError(method.Value.Body.Token, "An implementation cannot be declared in ambient contexts.")
		}
	}
	// TS2369: parameter property in constructor overload signature
	for _, sig := range cd.Body.ConstructorSigs {
		for _, param := range sig.Parameters {
			if param.IsPublic || param.IsPrivate || param.IsProtected || param.IsReadonly {
				p.addSemanticErrorWithCode(param.Token, "TS2369", "A parameter property is only allowed in a constructor implementation.")
			}
		}
	}
	// TS2371: default value in method/constructor overload signature
	for _, sig := range cd.Body.ConstructorSigs {
		for _, param := range sig.Parameters {
			if param.DefaultValue != nil {
				p.addSemanticErrorWithCode(param.Token, "TS2371", "A parameter initializer is only allowed in a function or constructor implementation.")
			}
		}
	}
	for _, sig := range cd.Body.MethodSigs {
		for _, param := range sig.Parameters {
			if param.DefaultValue != nil {
				p.addSemanticErrorWithCode(param.Token, "TS2371", "A parameter initializer is only allowed in a function or constructor implementation.")
			}
		}
	}
	// Check computed property/method keys in ambient class bodies: unknown
	// Symbol.X emit TS2339. (A bare identifier key is resolved by the
	// checker, which reports TS2304 if the name is undeclared.)
	checkComputedKey := func(keyExpr Expression) {
		cpn, ok := keyExpr.(*ComputedPropertyName)
		if !ok {
			return
		}
		switch expr := cpn.Expr.(type) {
		case *MemberExpression:
			if obj, ok := expr.Object.(*Identifier); ok && obj.Value == "Symbol" {
				if prop, ok := expr.Property.(*Identifier); ok {
					// The checker reports this (TS2339) in tsc mode.
					if !isWellKnownSymbol(prop.Value) && !p.tscDiagnostics {
						p.addError(prop.Token, fmt.Sprintf("Property '%s' does not exist on type 'SymbolConstructor'.", prop.Value))
					}
				}
			}
		}
	}
	for _, prop := range cd.Body.Properties {
		checkComputedKey(prop.Key)
	}
	for _, method := range cd.Body.Methods {
		checkComputedKey(method.Key)
	}
	for _, sig := range cd.Body.MethodSigs {
		checkComputedKey(sig.Key)
	}
	return cd
}

// isWellKnownSymbol returns true if name is a standard well-known Symbol property.
func isWellKnownSymbol(name string) bool {
	switch name {
	case "iterator", "asyncIterator", "hasInstance", "isConcatSpreadable",
		"species", "match", "matchAll", "replace", "search", "split",
		"toPrimitive", "toStringTag", "unscopables", "observable":
		return true
	}
	return false
}

// parseClassExpression parses a class expression
// Syntax: class [ClassName] [extends SuperClass] { classBody }
func (p *Parser) parseClassExpression() Expression {
	classToken := p.curToken
	isAbstractClass := p.abstractClassPending
	p.abstractClassPending = false

	// All parts of a class, including its name and heritage, are strict mode code.
	savedStrict := p.strictMode
	p.strictMode = true
	defer func() { p.strictMode = savedStrict }()

	var name *Identifier
	// Class expression name is optional; it can be any identifier-like token.
	// Peek ahead to see if the next token can start a class name.
	if p.peekToken.Type == lexer.IDENT || p.peekToken.Type == lexer.AWAIT ||
		p.peekToken.Type == lexer.YIELD || p.peekToken.Type == lexer.ABSTRACT ||
		p.peekToken.Type == lexer.ASYNC || p.peekToken.Type == lexer.FROM ||
		p.peekToken.Type == lexer.TYPE || p.peekToken.Type == lexer.OF ||
		p.peekToken.Type == lexer.OVERRIDE || p.peekToken.Type == lexer.READONLY {
		p.nextToken()
		name = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
		p.checkClassName(name)
	}

	// Parse type parameters if present (same pattern as interfaces)
	// Note: Anonymous classes (name == nil) can still have type parameters
	typeParameters := p.tryParseTypeParameters()

	superClass, superTypeArgs, implements, ok := p.parseClassHeritage()
	if !ok {
		return nil
	}

	if !p.expectPeek(lexer.LBRACE) {
		return nil
	}

	p.classBodyName = "(Anonymous class)"
	p.classBodyAbstract = isAbstractClass
	if name != nil {
		p.classBodyName = name.Value
	}
	body := p.parseClassBody()
	if body == nil {
		return nil
	}

	// parseClassBody leaves us at the '}' token, don't advance past it
	// Let the main parsing loop handle advancing to the next token

	return &ClassExpression{
		Token:          classToken,
		Name:           name,
		TypeParameters: typeParameters,
		SuperClass:     superClass,
		SuperTypeArgs:  superTypeArgs,
		Implements:     implements,
		Body:           body,
	}
}

// parseClassBody parses the body of a class containing methods and properties
func (p *Parser) parseClassBody() *ClassBody {
	bodyToken := p.curToken // The '{' token

	var methods []*MethodDefinition
	var properties []*PropertyDefinition
	var constructorSigs []*ConstructorSignature
	var methodSigs []*MethodSignature
	var staticInitializers []*BlockStatement
	var indexSignatures []*ClassIndexSignature

	scope := &privateNameScope{}
	p.privateScopes = append(p.privateScopes, scope)
	popped := false
	popScope := func() {
		if !popped {
			popped = true
			p.privateScopes = p.privateScopes[:len(p.privateScopes)-1]
		}
	}
	defer popScope()
	// Class bodies are strict code, and new.target and super properties are
	// legal throughout them (methods, field initializers, static blocks).
	p.classBodyDepth++
	p.newTargetDepth++
	savedSuperProp := p.superPropertyDepth
	p.superPropertyDepth = 1
	defer func() {
		p.classBodyDepth--
		p.newTargetDepth--
		p.superPropertyDepth = savedSuperProp
	}()

	p.nextToken() // move past '{'

	// Attach each member's JSDoc once the member is fully parsed; the loop body
	// has many exits, so the previous member is flushed at the next iteration.
	nMethods, nProps, nMethodSigs, docStart := 0, 0, 0, -1
	flushDoc := func() {
		if docStart < 0 {
			return
		}
		doc := p.l.DocBefore(docStart)
		docPos := docStart
		docStart = -1
		if doc == "" {
			return
		}
		switch {
		case len(methods) > nMethods:
			methods[nMethods].Doc = doc
			if k := methods[nMethods].Kind; p.jsFile && methods[nMethods].Value != nil && (k == "method" || k == "constructor") {
				fl := methods[nMethods].Value
				if ds, de, ok := p.l.DocRangeBefore(docPos); ok {
					p.applyJSDocToFunction([2]int{ds, de}, &fl.Parameters, &fl.ReturnTypeAnnotation, &fl.TypeParameters)
					p.checkJSDocParamTags([2]int{ds, de}, fl)
				}
			}
			if p.jsFile {
				if ds, de, ok := p.l.DocRangeBefore(docPos); ok {
					p.applyJSDocToClassMethod([2]int{ds, de}, methods[nMethods])
				}
			}
		case len(properties) > nProps:
			properties[nProps].Doc = doc
			if p.jsFile {
				if ds, de, ok := p.l.DocRangeBefore(docPos); ok {
					p.applyJSDocToClassField([2]int{ds, de}, properties[nProps])
				}
			}
		case len(methodSigs) > nMethodSigs:
			methodSigs[nMethodSigs].Doc = doc
		}
	}

	// An abstract member of a class not declared abstract (tsc's
	// checkGrammarModifiers): reported once the member's kind is known.
	abstractClass := p.classBodyAbstract
	var abstractTok *lexer.Token
	flushAbstract := func() {
		if abstractTok == nil {
			return
		}
		if len(properties) > nProps {
			p.addGrammarErrorWithCode(abstractTok, "TS1253", "Abstract properties can only appear within an abstract class.")
		} else {
			p.addGrammarErrorWithCode(abstractTok, "TS1244", "Abstract methods can only appear within an abstract class.")
		}
		abstractTok = nil
	}
	defer func() { p.abortToClassMember = false }()
	lastMemberStart := -1
	for !p.curTokenIs(lexer.RBRACE) && !p.curTokenIs(lexer.EOF) {
		// A member that failed to parse without consuming anything would be
		// tried again forever.
		if p.curToken.StartPos == lastMemberStart {
			p.nextToken()
			continue
		}
		lastMemberStart = p.curToken.StartPos
		// A member body that ended at a member modifier hands it back here.
		p.abortToClassMember = false
		flushDoc()
		flushAbstract()
		nMethods, nProps, nMethodSigs = len(methods), len(properties), len(methodSigs)
		docStart = p.curToken.StartPos
		// Skip semicolons
		if p.curTokenIs(lexer.SEMICOLON) {
			p.nextToken()
			continue
		}

		// tsc's parseList(ClassMembers): a token that cannot start a member is
		// reported and either skipped or ends the class body.
		if p.canRecover() && !p.isClassMemberStart() {
			if p.recoverClassMember() {
				break
			}
			continue
		}

		// Parse decorators on class elements: @dec method() {} or @dec field = val
		var memberDecorators []*Decorator
		if p.curTokenIs(lexer.AT) {
			memberDecorators = p.parseDecoratorList()
		}

		// Parse modifiers in any order
		isReadonly := false
		isStatic := false
		isPublic := false
		isPrivate := false
		isProtected := false
		isAbstract := false
		isOverride := false
		isAccessor := false
		isAsync := false
		asyncStart := -1 // byte offset of this member's 'async', if any
		var asyncTok *lexer.Token

		// Helper to check if current token is likely a field name (not a modifier)
		// A keyword is a field name if followed by tokens that indicate it's a name, not a modifier
		isFieldName := func() bool {
			return p.peekTokenIs(lexer.SEMICOLON) || p.peekTokenIs(lexer.ASSIGN) ||
				p.peekTokenIs(lexer.COLON) || p.peekTokenIs(lexer.QUESTION) ||
				p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT) ||
				p.peekTokenIs(lexer.RBRACE) || p.peekTokenIs(lexer.BANG) ||
				p.peekToken.Line > p.curToken.Line // ASI: newline means it's a name
		}

		// Check for static initializer block before parsing modifiers: static { ... }
		if p.curTokenIs(lexer.STATIC) && p.peekTokenIs(lexer.LBRACE) {
			if len(memberDecorators) > 0 {
				p.addErrorWithCode(memberDecorators[0].Token, errors.TS1206, "Decorators are not valid here.")
			}
			p.nextToken() // move to '{'
			block := p.parseFunctionBody(nil, nil, bodyStaticBlock)
			if block != nil {
				staticInitializers = append(staticInitializers, block)
			}
			p.nextToken() // move past '}'
			continue      // Done with this class member, continue to next
		}

		// Parse all modifiers until we hit something that's not a modifier
		hasAccessibility := false
		isDeclare := false
		var declareTok, abstractModTok *lexer.Token
		seenAsync := false
		seenOverride := false
		// tsc's checkGrammarModifiers stops at the first modifier error.
		modErrSeen := false
		modError := func(tok *lexer.Token, msg string) {
			if p.tscDiagnostics && modErrSeen {
				return
			}
			modErrSeen = true
			p.addError(tok, msg)
		}
		firstModTok := p.curToken
		staticBlockMods := false
		var overrideTok *lexer.Token
		var accessorTok *lexer.Token
		accErr := func(tok *lexer.Token, code, msg string) {
			if modErrSeen {
				return
			}
			modErrSeen = true
			p.addGrammarErrorWithCode(tok, code, msg)
		}
		for {
			if p.tscDiagnostics && p.curTokenIs(lexer.STATIC) && p.peekTokenIs(lexer.LBRACE) {
				// `public static {`: a static block after other modifiers.
				staticBlockMods = true
				break
			}
			if p.tscDiagnostics && accessorTok != nil && !isFieldName() {
				// checkGrammarModifiers: modifiers after 'accessor'
				switch p.curToken.Type {
				case lexer.PUBLIC, lexer.PRIVATE, lexer.PROTECTED, lexer.ABSTRACT, lexer.STATIC, lexer.OVERRIDE:
					accErr(p.curToken, "TS1029", "'"+p.curToken.Literal+"' modifier must precede 'accessor' modifier.")
				case lexer.READONLY:
					accErr(p.curToken, "TS1243", "'readonly' modifier cannot be used with 'accessor' modifier.")
				case lexer.IDENT:
					if p.curToken.Literal == "declare" {
						accErr(p.curToken, "TS1243", "'declare' modifier cannot be used with 'accessor' modifier.")
					}
				}
			}
			if p.tscDiagnostics && p.curTokenIs(lexer.READONLY) && isReadonly && !isFieldName() {
				accErr(p.curToken, "TS1030", "'readonly' modifier already seen.")
				p.nextToken()
				continue
			}
			if p.curTokenIs(lexer.READONLY) && !isReadonly && !isFieldName() {
				isReadonly = true
				p.nextToken()
			} else if p.curTokenIs(lexer.STATIC) && !isStatic && !isFieldName() {
				if seenOverride {
					modError(p.curToken, "'static' modifier must precede 'override' modifier.")
				} else if seenAsync {
					modError(p.curToken, "'static' modifier must precede 'async' modifier.")
				} else if isAbstract && p.tscDiagnostics {
					accErr(p.curToken, "TS1243", "'static' modifier cannot be used with 'abstract' modifier.")
				}
				isStatic = true
				p.nextToken()
			} else if p.curTokenIs(lexer.STATIC) && isStatic && !isFieldName() {
				// Duplicate 'static' modifier
				modError(p.curToken, "Unexpected keyword or identifier.")
				p.nextToken()
			} else if p.curTokenIs(lexer.EXPORT) && !isFieldName() {
				// 'export' is not a valid class element modifier
				exportTok := p.curToken
				p.nextToken()
				if p.curTokenIs(lexer.LBRACKET) && p.isUnambiguouslyIndexSignature() {
					modError(exportTok, "'export' modifier cannot appear on an index signature.")
				} else {
					modError(exportTok, "'export' modifier cannot appear on class elements of this kind.")
				}
			} else if p.curToken.Type == lexer.IDENT && p.curToken.Literal == "declare" && !isFieldName() {
				// 'declare' modifier on class member (valid for properties; only error if method has body)
				if seenOverride && p.tscDiagnostics {
					modError(overrideTok, "'override' modifier cannot be used in an ambient context.")
				}
				isDeclare = true
				declareTok = p.curToken
				p.nextToken()
			} else if (p.curTokenIs(lexer.PUBLIC) || p.curTokenIs(lexer.PRIVATE) || p.curTokenIs(lexer.PROTECTED)) && !isFieldName() {
				if hasAccessibility {
					modError(p.curToken, "Accessibility modifier already seen.")
				}
				if isStatic {
					modError(p.curToken, fmt.Sprintf("'%s' modifier must precede 'static' modifier.", p.curToken.Literal))
				}
				if seenOverride {
					modError(p.curToken, fmt.Sprintf("'%s' modifier must precede 'override' modifier.", p.curToken.Literal))
				} else if seenAsync {
					modError(p.curToken, fmt.Sprintf("'%s' modifier must precede 'async' modifier.", p.curToken.Literal))
				} else if isAbstract && p.tscDiagnostics {
					if p.curTokenIs(lexer.PRIVATE) {
						accErr(p.curToken, "TS1243", "'private' modifier cannot be used with 'abstract' modifier.")
					} else {
						accErr(p.curToken, "TS1029", "'"+p.curToken.Literal+"' modifier must precede 'abstract' modifier.")
					}
				}
				hasAccessibility = true
				if p.curTokenIs(lexer.PUBLIC) {
					isPublic = true
				} else if p.curTokenIs(lexer.PRIVATE) {
					isPrivate = true
				} else {
					isProtected = true
				}
				p.nextToken()
			} else if p.curTokenIs(lexer.ABSTRACT) && !isAbstract && !isFieldName() {
				if seenOverride {
					modError(p.curToken, "'abstract' modifier must precede 'override' modifier.")
				}
				isAbstract = true
				abstractModTok = p.curToken
				if abstractClass && p.tscDiagnostics && p.peekToken.Literal != "constructor" {
					if isStatic {
						p.addGrammarErrorWithCode(p.curToken, "TS1243", "'static' modifier cannot be used with 'abstract' modifier.")
					} else if isPrivate {
						p.addGrammarErrorWithCode(p.curToken, "TS1243", "'private' modifier cannot be used with 'abstract' modifier.")
					} else if seenAsync && asyncTok != nil {
						accErr(asyncTok, "TS1243", "'async' modifier cannot be used with 'abstract' modifier.")
					}
				}
				if !abstractClass && p.tscDiagnostics {
					abstractTok = p.curToken
				}
				p.nextToken()
			} else if p.curTokenIs(lexer.OVERRIDE) && isOverride && !isFieldName() && p.tscDiagnostics {
				modError(p.curToken, "'override' modifier already seen.")
				p.nextToken()
			} else if p.curTokenIs(lexer.OVERRIDE) && !isOverride && !isFieldName() {
				overrideTok = p.curToken
				if seenAsync {
					modError(p.curToken, "'override' modifier must precede 'async' modifier.")
				}
				// `override readonly` is the required order (#614); the
				// error is for `readonly override`.
				if isReadonly {
					modError(p.curToken, "'override' modifier must precede 'readonly' modifier.")
				}
				isOverride = true
				seenOverride = true
				p.nextToken()
			} else if p.curToken.Type == lexer.IDENT && p.curToken.Literal == "accessor" && !isFieldName() &&
				(p.tscDiagnostics || p.peekToken.Type != lexer.ASTERISK && p.peekToken.Type != lexer.GET && p.peekToken.Type != lexer.SET) {
				// Decorators proposal auto-accessor: `accessor x = v`.
				// FIXME: parsed as a plain field; the getter/setter pair backed
				// by a private slot is not implemented.
				if p.tscDiagnostics {
					switch {
					case accessorTok != nil:
						accErr(p.curToken, "TS1030", "'accessor' modifier already seen.")
					case isReadonly:
						accErr(p.curToken, "TS1243", "'accessor' modifier cannot be used with 'readonly' modifier.")
					case isDeclare:
						accErr(p.curToken, "TS1243", "'accessor' modifier cannot be used with 'declare' modifier.")
					}
					accessorTok = p.curToken
				}
				isAccessor = true
				p.nextToken()
			} else if p.curTokenIs(lexer.ASYNC) && !isAsync && !isFieldName() {
				if isAbstract && p.tscDiagnostics {
					accErr(p.curToken, "TS1243", "'async' modifier cannot be used with 'abstract' modifier.")
				}
				isAsync = true
				seenAsync = true
				asyncStart = p.curToken.StartPos
				asyncTok = p.curToken
				p.nextToken()
			} else {
				break // No more modifiers
			}
		}

		if accessorTok != nil {
			// 'accessor' on anything but a property: TS1275; on an optional
			// property: TS1276.
			notProperty := p.curTokenIs(lexer.ASTERISK) || p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT) ||
				((p.curTokenIs(lexer.GET) || p.curTokenIs(lexer.SET)) && !isFieldName())
			if notProperty {
				accErr(accessorTok, "TS1275", "'accessor' modifier can only appear on a property declaration.")
				isAccessor = false
			} else if p.peekTokenIs(lexer.QUESTION) {
				p.addGrammarErrorWithCode(p.peekToken, "TS1276", "An 'accessor' property cannot be declared optional.")
			}
		}
		if overrideTok != nil && p.tscDiagnostics && p.curToken.Literal == "constructor" && p.peekTokenIs(lexer.LPAREN) && !isStatic {
			modError(overrideTok, "'override' modifier cannot appear on a constructor declaration.")
		}
		if staticBlockMods {
			if !modErrSeen {
				p.addGrammarErrorWithCode(firstModTok, "TS1184", "Modifiers cannot appear here.")
			}
			p.nextToken() // move to '{'
			if block := p.parseFunctionBody(nil, nil, bodyStaticBlock); block != nil {
				staticInitializers = append(staticInitializers, block)
			}
			p.nextToken() // move past '}'
			continue
		}

		// Decorators that follow modifiers (`public @dec get x() {}`): tsc reports
		// TS1436 here and then parses the decorated member on its own.
		if p.curTokenIs(lexer.AT) && p.canRecover() {
			p.addErrorWithCode(p.curToken, "TS1436", "Decorators must precede the name and all keywords of property declarations.")
			continue
		}

		// Parse constructor, method, getter, setter, generator, or computed member
		// Per ECMAScript spec: "get [no LineTerminator here] ClassElementName"
		// If there's a newline after 'get', it's a field named "get", not a getter accessor
		// A method's source text (Function.prototype.toString, paserati#524)
		// starts after static/visibility modifiers, at 'async', '*', get/set,
		// the name, or '['.
		memberStart := p.curToken.StartPos
		if asyncStart >= 0 {
			memberStart = asyncStart
		}
		// Helper to attach decorators to a parsed method or property
		attachDecorators := func(node interface{}) {
			if m, ok := node.(*MethodDefinition); ok && m.Value != nil {
				m.Value.SourceStart = memberStart + 1
			}
			if prop, ok := node.(*PropertyDefinition); ok {
				prop.IsAbstract = isAbstract
			}
			if len(memberDecorators) == 0 {
				return
			}
			switch n := node.(type) {
			case *MethodDefinition:
				n.Decorators = memberDecorators
			case *PropertyDefinition:
				n.Decorators = memberDecorators
				// ES decorators cannot decorate abstract or ambient fields
				// (tsc's nodeCanBeDecorated).
				if p.tscDiagnostics && !p.experimentalDecorators && (isAbstract || isDeclare) {
					p.addErrorWithCode(memberDecorators[0].Token, errors.TS1206, "Decorators are not valid here.")
				}
			}
		}

		hasNewlineAfterCur := p.peekToken.Line > p.curToken.Line
		// A same-line terminator after 'get'/'set' means it's a field named "get"/"set",
		// not an accessor. Mirrors isFieldName() above but excludes LPAREN/LT, which for
		// get/set specifically mean "method named get/set" and "generic method", not a field.
		isGetSetFieldTerminator := p.peekTokenIs(lexer.SEMICOLON) || p.peekTokenIs(lexer.ASSIGN) ||
			p.peekTokenIs(lexer.COLON) || p.peekTokenIs(lexer.QUESTION) ||
			p.peekTokenIs(lexer.BANG) || p.peekTokenIs(lexer.RBRACE)
		if p.curTokenIs(lexer.GET) && !p.peekTokenIs(lexer.LPAREN) && !p.peekTokenIs(lexer.LT) && !hasNewlineAfterCur && !isGetSetFieldTerminator {
			// Parse getter method: get propertyName() {}
			// But NOT if followed by '(' - that's a method named "get": get() {}
			// And NOT if there's a newline (ASI) or a field terminator - that's a field named "get"
			if isAsync && asyncTok != nil {
				p.addErrorWithCode(asyncTok, errors.TS1042, "'async' modifier cannot be used here.")
			}
			if isDeclare && p.tscDiagnostics {
				p.addGrammarErrorWithCode(declareTok, "TS1031", "'declare' modifier cannot appear on class elements of this kind.")
			}
			switch m := p.parseGetter(isStatic, isPublic, isPrivate, isProtected, isOverride).(type) {
			case *MethodDefinition:
				if isAbstract && p.tscDiagnostics {
					p.addGrammarErrorWithCode(memberKeyToken(m.Key, m.Token), "TS1318", "An abstract accessor cannot have an implementation.")
				}
				attachDecorators(m)
				methods = append(methods, m)
			case *MethodSignature:
				m.IsAbstract = isAbstract
				p.noteDecoratedAccessorSignature(memberDecorators)
				methodSigs = append(methodSigs, m)
			}
		} else if p.curTokenIs(lexer.SET) && !p.peekTokenIs(lexer.LPAREN) && !p.peekTokenIs(lexer.LT) && !hasNewlineAfterCur && !isGetSetFieldTerminator {
			// Parse setter method: set propertyName(value) {}
			// But NOT if followed by '(' - that's a method named "set": set() {}
			// And NOT if there's a newline (ASI) or a field terminator - that's a field named "set"
			if isAsync && asyncTok != nil {
				p.addErrorWithCode(asyncTok, errors.TS1042, "'async' modifier cannot be used here.")
			}
			if isDeclare && p.tscDiagnostics {
				p.addGrammarErrorWithCode(declareTok, "TS1031", "'declare' modifier cannot appear on class elements of this kind.")
			}
			switch m := p.parseSetter(isStatic, isPublic, isPrivate, isProtected, isOverride).(type) {
			case *MethodDefinition:
				if isAbstract && p.tscDiagnostics {
					p.addGrammarErrorWithCode(memberKeyToken(m.Key, m.Token), "TS1318", "An abstract accessor cannot have an implementation.")
				}
				attachDecorators(m)
				methods = append(methods, m)
			case *MethodSignature:
				m.IsAbstract = isAbstract
				p.noteDecoratedAccessorSignature(memberDecorators)
				methodSigs = append(methodSigs, m)
			}
		} else if p.curTokenIs(lexer.ASTERISK) {
			// Parse generator method: *methodName() { ... }
			// Could be async generator if isAsync is true
			method := p.parseGeneratorMethod(isStatic, isPublic, isPrivate, isProtected, isAbstract, isOverride, isAsync)
			if method != nil {
				// Mark as async if we saw async keyword
				if isAsync && method.Value != nil {
					method.Value.IsAsync = true
				}
				attachDecorators(method)
				methods = append(methods, method)
			}
		} else if isAsync && p.curTokenIs(lexer.LBRACKET) {
			// async [expr]() { ... } — async computed method
			result := p.parseComputedClassMemberAsync(isStatic, isReadonly, isPublic, isPrivate, isProtected, isAbstract, isOverride, true)
			if result != nil {
				if sig, ok := result.(*MethodSignature); ok {
					p.noteDecoratedSignature(memberDecorators)
					methodSigs = append(methodSigs, sig)
				} else if method, ok := result.(*MethodDefinition); ok {
					attachDecorators(method)
					methods = append(methods, method)
				}
			}
		} else if isAsync {
			// async method (without asterisk): async methodName() { ... }
			// An overload signature (`async m(): Promise<T>;`) is kept as one.
			result := p.parseMethod(isStatic, isPublic, isPrivate, isProtected, isAbstract, isOverride, true)
			if sig, ok := result.(*MethodSignature); ok {
				p.noteDecoratedSignature(memberDecorators)
				methodSigs = append(methodSigs, sig)
			} else if method, ok := result.(*MethodDefinition); ok {
				if method.Value != nil {
					method.Value.IsAsync = true
				}
				attachDecorators(method)
				methods = append(methods, method)
			}
		} else if p.curTokenIs(lexer.LBRACKET) {
			// Computed property or method: [expr]: type or [expr]() {} or [expr] = value
			result := p.parseComputedClassMember(isStatic, isReadonly, isPublic, isPrivate, isProtected, isAbstract, isOverride)
			if result != nil {
				if sig, ok := result.(*MethodSignature); ok {
					p.noteDecoratedSignature(memberDecorators)
					methodSigs = append(methodSigs, sig)
				} else if method, ok := result.(*MethodDefinition); ok {
					attachDecorators(method)
					methods = append(methods, method)
				} else if property, ok := result.(*PropertyDefinition); ok {
					property.IsDeclare = isDeclare
					attachDecorators(property)
					properties = append(properties, property)
				} else if sig, ok := result.(*ClassIndexSignature); ok && sig != nil {
					indexSignatures = append(indexSignatures, sig)
				}
			}
		} else if p.curTokenIs(lexer.PRIVATE_IDENT) {
			// IMPORTANT: Check for private fields/methods (#name) BEFORE isValidMethodName()
			// because isValidMethodName() also matches PRIVATE_IDENT tokens
			// Private field or method: #fieldName or #methodName()
			// Private fields/methods are always implicitly private
			// They cannot have explicit access modifiers
			if isPublic || isPrivate || isProtected {
				if !p.canRecover() {
					p.addError(p.curToken, "private fields/methods (#name) cannot have explicit access modifiers")
					p.nextToken()
					continue
				}
				// tsc parses the member and its checker reports TS18010.
				p.addGrammarErrorWithCode(p.curToken, "TS18010", "An accessibility modifier cannot be used with a private identifier.")
			}

			// Check if this is a private method (followed by '(') or private field
			if p.peekTokenIs(lexer.LPAREN) {
				// Private method: #methodName()
				method := p.parsePrivateMethod(isStatic)
				if method != nil {
					attachDecorators(method)
					methods = append(methods, method)
				}
			} else {
				// Private field: #fieldName
				property := p.parsePrivateProperty(isStatic, isReadonly)
				if property != nil {
					property.IsAccessor = isAccessor
					attachDecorators(property)
					properties = append(properties, property)
				}
			}
		} else if p.curTokenIs(lexer.VAR) && p.peekTokenIs(lexer.IDENT) {
			// TS1068: 'var' declaration inside class body is invalid
			p.addError(p.curToken, "Unexpected token. A constructor, method, accessor, or property was expected.")
			// Skip until end of this declaration
			for !p.curTokenIs(lexer.SEMICOLON) && !p.curTokenIs(lexer.RBRACE) && !p.curTokenIs(lexer.EOF) {
				p.nextToken()
			}
			if p.curTokenIs(lexer.SEMICOLON) {
				p.nextToken()
			}
		} else if p.isValidMethodName() {
			if p.curToken.Literal == "constructor" {
				// Per ECMAScript spec, class fields named "constructor" are a SyntaxError
				// (both static and non-static fields)
				if p.peekTokenIs(lexer.SEMICOLON) || p.peekTokenIs(lexer.ASSIGN) ||
					p.peekTokenIs(lexer.COLON) || p.peekTokenIs(lexer.QUESTION) ||
					p.peekTokenIs(lexer.RBRACE) || p.peekTokenIs(lexer.EOF) {
					if p.tscDiagnostics && p.curToken.Type == lexer.IDENT && !p.curToken.HasEscape && !p.peekTokenIs(lexer.ASSIGN) && !p.peekTokenIs(lexer.QUESTION) {
						// tsc's parseConstructorName: the keyword always begins a
						// constructor, whose '(' is then missing.
						ctorTok := p.curToken
						p.addErrorWithCode(p.peekToken, "TS1005", "'(' expected.")
						var ret Expression
						if p.peekTokenIs(lexer.COLON) {
							p.nextToken()
							p.nextToken()
							ret = p.parseTypeExpression()
						}
						p.consumeSignatureEnd()
						constructorSigs = append(constructorSigs, &ConstructorSignature{Token: ctorTok, Parameters: []*Parameter{},
							ReturnTypeAnnotation: ret, IsStatic: isStatic, IsPublic: isPublic, IsPrivate: isPrivate, IsProtected: isProtected})
						continue
					}
					p.addGrammarErrorWithCode(p.curToken, "TS18006", "Classes may not have a field named 'constructor'.")
					// Skip past the problematic field
					p.nextToken()
					for !p.curTokenIs(lexer.SEMICOLON) && !p.curTokenIs(lexer.RBRACE) && !p.curTokenIs(lexer.EOF) {
						p.nextToken()
					}
					if p.curTokenIs(lexer.SEMICOLON) {
						p.nextToken()
					}
					continue
				}
				// Parse constructor - let it decide if it's signature or implementation
				if isDeclare {
					p.addError(p.curToken, "'declare' modifier cannot appear on class elements of this kind.")
				}
				if isAbstract && p.tscDiagnostics && abstractModTok != nil {
					p.addGrammarErrorWithCode(abstractModTok, "TS1242", "'abstract' modifier can only appear on a class, method, or property declaration.")
				}
				result := p.parseConstructor(isStatic, isPublic, isPrivate, isProtected)
				if result != nil {
					if sig, ok := result.(*ConstructorSignature); ok {
						// It's a signature
						constructorSigs = append(constructorSigs, sig)
					} else if method, ok := result.(*MethodDefinition); ok {
						// It's an implementation
						attachDecorators(method)
						methods = append(methods, method)
					}
				}
			} else {
				// Could be a method or property.
				// Look ahead to distinguish: `name(` or `name<` → method;
				// `name?(` or `name?<` → optional method; otherwise → property.
				isOptionalMethod := p.peekTokenIs(lexer.QUESTION) &&
					(p.peekTokenIs2(lexer.LPAREN) || p.peekTokenIs2(lexer.LT))
				if p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT) || isOptionalMethod {
					if isDeclare {
						p.addError(p.curToken, "'declare' modifier cannot appear on class elements of this kind.")
					}
					result := p.parseMethod(isStatic, isPublic, isPrivate, isProtected, isAbstract, isOverride, false)
					if result != nil {
						if sig, ok := result.(*MethodSignature); ok {
							// It's a method signature
							p.noteDecoratedSignature(memberDecorators)
							methodSigs = append(methodSigs, sig)
						} else if method, ok := result.(*MethodDefinition); ok {
							// It's a method implementation
							if isDeclare && method.Value != nil && method.Value.Body != nil {
								p.addError(method.Token, "An implementation cannot be declared in ambient contexts.")
							}
							attachDecorators(method)
							methods = append(methods, method)
						}
					}
				} else {
					// It's a property
					// checkGrammarModifiers failing (an invalid decorator, see
					// attachDecorators) skips tsc's checkGrammarProperty.
					p.propertyModifierError = len(memberDecorators) > 0 && !p.experimentalDecorators && (isAbstract || isDeclare)
					property := p.parseProperty(isStatic, isReadonly, isPublic, isPrivate, isProtected, isOverride, isDeclare)
					p.propertyModifierError = false
					if property != nil {
						if isAbstract && property.Value != nil && p.tscDiagnostics {
							if id, ok := property.Key.(*Identifier); ok {
								p.addSemanticErrorWithCode(id.Token, "TS1267", fmt.Sprintf("Property '%s' cannot have an initializer because it is marked abstract.", id.Value))
							}
						}
						property.IsAccessor = isAccessor
						attachDecorators(property)
						properties = append(properties, property)
					}
				}
			}
		} else {
			// Remove duplicate PRIVATE_IDENT check - now handled earlier in the chain
			debugPrint("ERROR: Unrecognized token in class body: cur='%s' (%s), peek='%s' (%s)", p.curToken.Literal, p.curToken.Type, p.peekToken.Literal, p.peekToken.Type)
			if p.tscDiagnostics && p.curTokenIs(lexer.EOF) {
				// Modifiers up to the end of input (`static public`): tsc
				// reads the last as a property name; the body's '}' is
				// what is missing.
				continue
			}
			p.addError(p.curToken, "Unexpected token. A constructor, method, accessor, or property was expected.")
			p.nextToken()
		}
	}

	flushDoc()
	flushAbstract()
	if !p.curTokenIs(lexer.RBRACE) {
		if !p.canRecover() {
			p.addError(p.curToken, "expected '}' to close class body")
			return nil
		}
		// tsc's parseExpected('}'): report and end the body here; the token is
		// left for the enclosing construct.
		p.missingCloseBrace()
		if !p.curTokenIs(lexer.EOF) && !p.stepBackForMissing() {
			return nil
		}
	}

	// The class body parsing is complete. We don't advance past the '}' here
	// to be consistent with other parsing functions like parseBlockStatement

	body := &ClassBody{
		Token:              bodyToken,
		EndPos:             p.curToken.EndPos, // curToken is the closing '}'
		Methods:            methods,
		Properties:         properties,
		ConstructorSigs:    constructorSigs,
		MethodSigs:         methodSigs,
		StaticInitializers: staticInitializers,
		IndexSignatures:    indexSignatures,
	}
	popScope()
	p.checkClassBodyEarlyErrors(body, scope)
	if p.jsFile {
		declareThisAssignments(body)
	}
	return body
}

// parseConstructor parses a constructor method or signature
// Returns either *ConstructorSignature or *MethodDefinition based on whether it ends with ';' or '{'
func (p *Parser) parseConstructor(isStatic, isPublic, isPrivate, isProtected bool) interface{} {
	constructorToken := p.curToken

	// Try to parse type parameters: constructor<T>()
	hasTypeParams := p.peekTokenIs(lexer.LT)
	typeParameters := p.tryParseTypeParameters()
	if hasTypeParams && len(typeParameters) == 0 && p.tscDiagnostics {
		// checkGrammarConstructorTypeParameters (the checker reports a
		// non-empty list)
		p.addGrammarErrorWithCode(p.curToken, "TS1092", "Type parameters cannot appear on a constructor declaration.")
	}

	// We're currently at the "constructor" token (or after type params), next should be (
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Parse parameters - we're now at the '(' token
	var parameters []*Parameter
	var restParameter *RestParameter
	var err error
	parameters, restParameter, err = p.parseFunctionParameters(true) // Allow parameter properties in constructors
	if err != nil {
		p.addError(p.curToken, fmt.Sprintf("failed to parse constructor parameters: %s", err.Error()))
		return nil
	}

	// Parse return type annotation if present
	var returnTypeAnnotation Expression
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // consume ':'
		p.nextToken() // move to start of type expression

		// Parse the return type using existing type parsing logic
		returnTypeAnnotation = p.parseTypeExpression()
		if returnTypeAnnotation == nil {
			return nil
		}
	}

	// Check if this is a constructor signature (ends with semicolon) or implementation (has body)
	if p.consumeSignatureEnd() {
		// This is a constructor signature, not an implementation

		sig := &ConstructorSignature{
			Token:                constructorToken,
			TypeParameters:       typeParameters,
			Parameters:           parameters,
			RestParameter:        restParameter,
			ReturnTypeAnnotation: returnTypeAnnotation,
			IsStatic:             isStatic,
			IsPublic:             isPublic,
			IsPrivate:            isPrivate,
			IsProtected:          isProtected,
		}
		return sig
	}

	// This is a constructor implementation - continue parsing the body
	missingBody := p.missingMemberBody()
	if !missingBody && !p.expectPeek(lexer.LBRACE) {
		return nil
	}

	body := &BlockStatement{Token: p.curToken}
	if !missingBody {
		p.tscCtorBody = true
		body = p.parseFunctionBody(parameters, restParameter, bodyMethod)
		// parseBlockStatement leaves us at '}', advance past it
		p.nextToken()
	}

	// Create function literal for the implementation
	functionLiteral := &FunctionLiteral{
		Token:                constructorToken,
		Name:                 nil, // Constructors don't have names like regular functions
		TypeParameters:       typeParameters,
		Parameters:           parameters,
		RestParameter:        restParameter,
		ReturnTypeAnnotation: returnTypeAnnotation,
		Body:                 body,
	}

	// Transform destructuring parameters
	functionLiteral = p.transformFunctionWithDestructuring(functionLiteral)

	return &MethodDefinition{
		Token:       constructorToken,
		Key:         &Identifier{Token: constructorToken, Value: "constructor"},
		Value:       functionLiteral,
		Kind:        "constructor",
		IsStatic:    isStatic,
		IsPublic:    isPublic,
		IsPrivate:   isPrivate,
		IsProtected: isProtected,
	}
}

// parseMethod parses a regular method or signature
// Returns either *MethodSignature or *MethodDefinition based on whether it ends with ';' or '{'
func (p *Parser) parseMethod(isStatic, isPublic, isPrivate, isProtected, isAbstract, isOverride, isAsync bool) interface{} {
	methodToken := p.curToken
	var methodName Expression
	if p.curToken.Type == lexer.STRING {
		// String literal method name: "methodName"()
		methodName = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
	} else if p.curToken.Type == lexer.NUMBER {
		// Numeric literal method name: 42()
		methodName = p.parseNumberLiteral()
	} else if p.curToken.Type == lexer.BIGINT {
		// Bigint literal method name: 1n()
		methodName = p.parseBigIntLiteral()
	} else {
		// Identifier method name
		methodName = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	}

	isOptional := false
	// Optional method marker: name?() — consume the '?' if present.
	if p.peekTokenIs(lexer.QUESTION) &&
		(p.peekTokenIs2(lexer.LPAREN) || p.peekTokenIs2(lexer.LT)) {
		p.nextToken() // consume '?'
		isOptional = true
	}

	// Try to parse type parameters: methodName<T, U>()
	typeParameters := p.tryParseTypeParameters()

	// We're currently at the method name token (or after type params), next should be (
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Parse parameters - we're now at the '(' token
	var parameters []*Parameter
	var restParameter *RestParameter
	var err error
	parameters, restParameter, err = p.parseFunctionParameters(false) // No parameter properties in regular methods
	if err != nil {
		p.addError(p.curToken, fmt.Sprintf("failed to parse method parameters: %s", err.Error()))
		return nil
	}

	// Parse return type annotation if present
	var returnTypeAnnotation Expression
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // consume ':'
		p.nextToken() // move to start of type expression

		// Parse the return type using existing type parsing logic
		returnTypeAnnotation = p.parseTypeExpression()
		if returnTypeAnnotation == nil {
			return nil
		}
	}

	// Check if this is a method signature (ends with semicolon) or implementation (has body)
	// Abstract methods must be signatures (no implementation)
	if ended := p.consumeSignatureEnd(); ended || isAbstract {
		// This is a method signature, not an implementation
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Consume semicolon
		}
		hasBody := !ended && p.peekTokenIs(lexer.LBRACE)
		if hasBody && p.canRecover() {
			// tsc parses the body; its checker reports it (TS1245).
			p.addSemanticErrorWithCode(methodToken, "TS1245", "Method '"+methodName.String()+"' cannot have an implementation because it is marked abstract.")
			p.nextToken()
			p.parseFunctionBody(parameters, restParameter, bodyMethod)
			p.nextToken()
		}

		sig := &MethodSignature{
			HasBody:              hasBody,
			Token:                methodToken,
			Key:                  methodName,
			TypeParameters:       typeParameters,
			Parameters:           parameters,
			RestParameter:        restParameter,
			ReturnTypeAnnotation: returnTypeAnnotation,
			Kind:                 "method",
			Optional:             isOptional,
			IsStatic:             isStatic,
			IsPublic:             isPublic,
			IsPrivate:            isPrivate,
			IsProtected:          isProtected,
			IsAbstract:           isAbstract,
			IsOverride:           isOverride,
		}
		return sig
	}

	// Abstract methods cannot have implementations
	if isAbstract {
		p.addError(p.curToken, "abstract methods cannot have implementations")
		return nil
	}

	// This is a method implementation - continue parsing the body
	missingBody := p.missingMemberBody()
	if !missingBody && !p.expectPeek(lexer.LBRACE) {
		return nil
	}

	// Track async/non-async function context for proper 'await' parsing
	savedAsyncContext := p.inAsyncFunction
	savedNonAsyncContext := p.inNonAsyncFunction
	if isAsync {
		p.inAsyncFunction++
	} else {
		p.inNonAsyncFunction++
	}

	body := &BlockStatement{Token: p.curToken}
	if !missingBody {
		body = p.parseFunctionBody(parameters, restParameter, bodyMethod)
	}

	// Restore context
	p.inAsyncFunction = savedAsyncContext
	p.inNonAsyncFunction = savedNonAsyncContext

	// parseBlockStatement leaves us at '}', advance past it
	if !missingBody {
		p.nextToken()
	}

	// Create function literal for the implementation
	functionLiteral := &FunctionLiteral{
		Token:                methodToken,
		Name:                 nil, // Methods don't have names in the traditional function sense
		IsAsync:              isAsync,
		TypeParameters:       typeParameters,
		Parameters:           parameters,
		RestParameter:        restParameter,
		ReturnTypeAnnotation: returnTypeAnnotation,
		Body:                 body,
	}

	// Transform destructuring parameters
	functionLiteral = p.transformFunctionWithDestructuring(functionLiteral)

	return &MethodDefinition{
		Token:       methodToken,
		Key:         methodName,
		Value:       functionLiteral,
		Kind:        "method",
		IsStatic:    isStatic,
		IsPublic:    isPublic,
		IsPrivate:   isPrivate,
		IsProtected: isProtected,
		IsOverride:  isOverride,
	}
}

// parseProperty parses a property declaration
func (p *Parser) parseProperty(isStatic, isReadonly, isPublic, isPrivate, isProtected, isOverride, isDeclare bool) *PropertyDefinition {
	propertyToken := p.curToken
	var propertyName Expression
	if p.curToken.Type == lexer.STRING {
		// String literal property name: "propertyName"
		propertyName = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
	} else if p.curToken.Type == lexer.NUMBER {
		// Numeric property name: `1.0 = x` names "1"
		propertyName = p.numericMemberName()
	} else {
		// Identifier property name
		propertyName = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	}

	// At this point: cur=fieldName, peek=next token
	// We need to check what comes after the field name

	// Check for optional marker '?' or definite-assignment '!' in peek position
	// (mutually exclusive — TS rejects `name?!:` and `name!?:`).
	var isOptional bool
	var hasDefiniteAssignment bool
	var bangTok, initTok *lexer.Token
	if p.peekTokenIs(lexer.QUESTION) {
		p.nextToken() // Move to '?'
		isOptional = true
	} else if p.peekTokenIs(lexer.BANG) {
		p.nextToken() // Move to '!'
		hasDefiniteAssignment = true
		bangTok = p.curToken
	}

	// Now we're either still at fieldName or at '?'/'!'
	// Advance past it
	p.nextToken()

	// Parse optional type annotation
	var typeAnnotation Expression
	if p.curTokenIs(lexer.COLON) {
		p.nextToken() // Move past ':'

		// Parse type
		typeAnnotation = p.parseTypeExpression()
		if typeAnnotation == nil {
			return nil
		}

		// After parsing type, advance to next token
		p.nextToken()
	}

	var initializer Expression
	if p.curTokenIs(lexer.ASSIGN) {
		p.nextToken() // move past '='
		initTok = p.curToken
		// Use COMMA precedence (lower than ASSIGNMENT) to allow assignment operators to be parsed
		// This allows chained assignments like: x = obj['lol'] = 42
		initializer = p.parseFieldInitializer()
		p.checkClassFieldEnd(p.curToken, p.peekToken)

		// After parseExpression, curToken is at the last token of the expression.
		// We need to advance to the next token for the class body parser.
		// Handle ASI: if there's a newline before the next token and no explicit semicolon,
		// treat it as if there was a semicolon (Automatic Semicolon Insertion).
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Move to semicolon
			p.nextToken() // Move past semicolon to next class member
		} else {
			// ASI case: no explicit semicolon, but we still need to advance
			// past the last token of the expression to the next class member
			p.nextToken()
		}
	} else {
		// No initializer
		p.checkTypedClassFieldEnd(typeAnnotation != nil)
		// Check for optional semicolon and skip it
		if p.curTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Move past semicolon
		}
		// Now curToken should be at the next member or '}'
		// No additional advancement needed
	}

	if p.tscDiagnostics && !p.propertyModifierError {
		p.checkGrammarPropertyTsc(bangTok, initTok, typeAnnotation != nil, isDeclare, isStatic, isReadonly)
	}

	return &PropertyDefinition{
		Token:              propertyToken,
		Key:                propertyName,
		TypeAnnotation:     typeAnnotation,
		Value:              initializer,
		IsStatic:           isStatic,
		Optional:           isOptional,
		Readonly:           isReadonly,
		DefiniteAssignment: hasDefiniteAssignment,
		IsPublic:           isPublic,
		IsPrivate:          isPrivate,
		IsProtected:        isProtected,
		IsOverride:         isOverride,
		IsDeclare:          isDeclare,
	}
}

// parsePrivateProperty parses a private field declaration (#fieldName)
// Private fields are implicitly private and cannot have explicit access modifiers
func (p *Parser) parsePrivateProperty(isStatic, isReadonly bool) *PropertyDefinition {
	propertyToken := p.curToken
	// Create identifier from PRIVATE_IDENT token (includes the '#')
	propertyName := &Identifier{Token: p.curToken, Value: p.curToken.Literal}

	// Check for optional marker '?' or definite-assignment '!' in peek position
	var isOptional bool
	var hasDefiniteAssignment bool
	if p.peekTokenIs(lexer.QUESTION) {
		p.nextToken() // Move to '?'
		isOptional = true
	} else if p.peekTokenIs(lexer.BANG) {
		p.nextToken() // Move to '!'
		hasDefiniteAssignment = true
	}

	// Advance past field name or '?'/'!'
	p.nextToken()

	// Parse optional type annotation
	var typeAnnotation Expression
	if p.curTokenIs(lexer.COLON) {
		p.nextToken() // Move past ':'

		// Parse type
		typeAnnotation = p.parseTypeExpression()
		if typeAnnotation == nil {
			return nil
		}

		// After parsing type, advance to next token
		p.nextToken()
	}

	var initializer Expression
	if p.curTokenIs(lexer.ASSIGN) {
		p.nextToken() // move past '='
		// Use COMMA precedence (lower than ASSIGNMENT) to allow assignment operators to be parsed
		// This allows chained assignments like: x = obj['lol'] = 42
		initializer = p.parseFieldInitializer()
		p.checkClassFieldEnd(p.curToken, p.peekToken)

		// After parseExpression, curToken is at the last token of the expression.
		// We need to advance to the next token for the class body parser.
		// Handle ASI: if there's a newline before the next token and no explicit semicolon,
		// treat it as if there was a semicolon (Automatic Semicolon Insertion).
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Move to semicolon
			p.nextToken() // Move past semicolon to next class member
		} else {
			// ASI case: no explicit semicolon, but we still need to advance
			// past the last token of the expression to the next class member
			p.nextToken()
		}
	} else {
		// No initializer
		p.checkTypedClassFieldEnd(typeAnnotation != nil)
		// Check for optional semicolon and skip it
		if p.curTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Move past semicolon
		}
		// Now curToken should be at the next member or '}'
		// No additional advancement needed
	}

	return &PropertyDefinition{
		Token:              propertyToken,
		Key:                propertyName,
		TypeAnnotation:     typeAnnotation,
		Value:              initializer,
		IsStatic:           isStatic,
		Optional:           isOptional,
		Readonly:           isReadonly,
		DefiniteAssignment: hasDefiniteAssignment,
		IsPublic:           false, // Private fields are never public
		IsPrivate:          true,  // Private fields are always private
		IsProtected:        false, // Private fields are never protected
	}
}

// parseGetter parses a getter method in a class
// Syntax: [static] get propertyName(): returnType { body } or [static] get [computed](): returnType { body }
func (p *Parser) parseGetter(isStatic, isPublic, isPrivate, isProtected, isOverride bool) interface{} {
	getToken := p.curToken // 'get' token

	// Move to property name token
	p.nextToken()
	nameTok := p.curToken

	var propertyName Expression
	if p.curToken.Type == lexer.STRING {
		// String literal property name: get "propertyName"()
		propertyName = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
	} else if p.curToken.Type == lexer.NUMBER {
		// Numeric literal property name: get 0x10() or get 42()
		// Use the existing number parsing logic from parseNumberLiteral
		numLit := p.parseNumberLiteral().(*NumberLiteral)
		propertyName = numLit
	} else if p.curToken.Type == lexer.LBRACKET {
		// Computed property name: get [expr]()
		p.nextToken() // move past '['
		keyExpr := p.parseExpression(COMMA)
		if keyExpr == nil {
			p.addError(p.curToken, "expected expression inside computed property brackets")
			return nil
		}
		if !p.expectPeek(lexer.RBRACKET) {
			return nil // Missing closing ']'
		}
		propertyName = &ComputedPropertyName{Expr: keyExpr}
	} else if p.curToken.Type == lexer.PRIVATE_IDENT {
		// Private identifier property name: get #privateName()
		propertyName = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	} else {
		// Try to parse as property name (handles IDENT and all keywords like 'return').
		// Check the concrete *Identifier for nil BEFORE assigning into the
		// Expression interface variable - parsePropertyName's declared
		// return type is *Identifier, not Expression, so assigning a nil
		// *Identifier directly into propertyName (as `propertyName =
		// p.parsePropertyName()` used to do here) produces a non-nil
		// Expression interface wrapping a nil pointer (Go's classic typed-
		// nil-in-interface trap - see paserati#426, which hit the identical
		// pattern in parseEnumDeclarationStatement). The `propertyName ==
		// nil` check below would then never be true, silently letting a nil
		// *Identifier through as this getter's property name.
		ident := p.parsePropertyName()
		if ident == nil {
			p.addError(p.curToken, "expected identifier, string literal, number, private identifier, or computed property after 'get'")
			return nil
		}
		propertyName = ident
	}

	p.skipAccessorTypeParams(p.curToken)
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Use existing function parameter parsing infrastructure
	functionLiteral := &FunctionLiteral{
		Token: getToken,
		Name:  nil,
	}

	// Parse parameters - we're now at the '(' token
	var err error
	functionLiteral.Parameters, functionLiteral.RestParameter, err = p.parseFunctionParameters(false) // No parameter properties in getters
	if err != nil {
		p.addError(p.curToken, fmt.Sprintf("failed to parse getter parameters: %s", err.Error()))
		return nil
	}

	// Validate that getters have no parameters (tsc's checker reports TS1054 at the
	// name); a leading `this` parameter is not counted.
	if nonThisParamCount(functionLiteral.Parameters) > 0 || functionLiteral.RestParameter != nil {
		if !p.canRecover() {
			p.addError(p.curToken, "getters cannot have parameters")
			return nil
		}
		p.addErrorWithCode(nameTok, "TS1054", "A 'get' accessor cannot have parameters.")
	}

	// Parse return type annotation if present
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // consume ':'
		p.nextToken() // move to start of type expression

		// Parse the return type using existing type parsing logic
		functionLiteral.ReturnTypeAnnotation = p.parseTypeExpression()
		if functionLiteral.ReturnTypeAnnotation == nil {
			return nil
		}
	}

	// Parse body - after parseFunctionParameters we should be at ')' with peek being '{'
	// An accessor without a body is a signature (ambient/abstract/overload).
	if !p.peekTokenIs(lexer.LBRACE) && p.consumeSignatureEnd() {
		return &MethodSignature{
			Token:                getToken,
			Key:                  propertyName,
			ReturnTypeAnnotation: functionLiteral.ReturnTypeAnnotation,
			Kind:                 "getter",
			IsStatic:             isStatic,
			IsPublic:             isPublic,
			IsPrivate:            isPrivate,
			IsProtected:          isProtected,
			IsOverride:           isOverride,
		}
	}
	if !p.expectPeek(lexer.LBRACE) {
		return nil
	}

	functionLiteral.Body = p.parseFunctionBody(functionLiteral.Parameters, functionLiteral.RestParameter, bodyMethod)

	// parseBlockStatement leaves us at '}', advance past it
	p.nextToken()

	return &MethodDefinition{
		Token:       getToken,
		Key:         propertyName,
		Value:       functionLiteral,
		Kind:        "getter",
		IsStatic:    isStatic,
		IsPublic:    isPublic,
		IsPrivate:   isPrivate,
		IsProtected: isProtected,
		IsOverride:  isOverride,
	}
}

// parseSetter parses a setter method in a class
// Syntax: [static] set propertyName(value: type) { body } or [static] set [computed](value: type) { body }
func (p *Parser) parseSetter(isStatic, isPublic, isPrivate, isProtected, isOverride bool) interface{} {
	setToken := p.curToken // 'set' token

	// Move to property name token
	p.nextToken()
	nameTok := p.curToken

	var propertyName Expression
	if p.curToken.Type == lexer.STRING {
		// String literal property name: set "propertyName"()
		propertyName = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
	} else if p.curToken.Type == lexer.NUMBER {
		// Numeric literal property name: set 0x10() or set 42()
		// Use the existing number parsing logic from parseNumberLiteral
		numLit := p.parseNumberLiteral().(*NumberLiteral)
		propertyName = numLit
	} else if p.curToken.Type == lexer.LBRACKET {
		// Computed property name: set [expr]()
		p.nextToken() // move past '['
		keyExpr := p.parseExpression(COMMA)
		if keyExpr == nil {
			p.addError(p.curToken, "expected expression inside computed property brackets")
			return nil
		}
		if !p.expectPeek(lexer.RBRACKET) {
			return nil // Missing closing ']'
		}
		propertyName = &ComputedPropertyName{Expr: keyExpr}
	} else if p.curToken.Type == lexer.PRIVATE_IDENT {
		// Private identifier property name: set #privateName()
		propertyName = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	} else {
		// Try to parse as property name (handles IDENT and all keywords like
		// 'return'). See the identical comment in parseGetter above for why
		// this must check the concrete *Identifier before assigning into
		// the Expression interface variable.
		ident := p.parsePropertyName()
		if ident == nil {
			p.addError(p.curToken, "expected identifier, string literal, number, private identifier, or computed property after 'set'")
			return nil
		}
		propertyName = ident
	}

	p.skipAccessorTypeParams(p.curToken)
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Use existing function parameter parsing infrastructure
	functionLiteral := &FunctionLiteral{
		Token: setToken,
		Name:  nil,
	}

	// Parse parameters - we're now at the '(' token
	var err error
	functionLiteral.Parameters, functionLiteral.RestParameter, err = p.parseFunctionParameters(false) // No parameter properties in setters
	if err != nil {
		p.addError(p.curToken, fmt.Sprintf("failed to parse setter parameters: %s", err.Error()))
		return nil
	}

	// Validate that setters have exactly one parameter (tsc's checker reports
	// TS1049 at the name)
	if nonThisParamCount(functionLiteral.Parameters) != 1 || functionLiteral.RestParameter != nil {
		if !p.canRecover() {
			p.addError(p.curToken, "setters must have exactly one parameter")
			return nil
		}
		p.addErrorWithCode(nameTok, "TS1049", "A 'set' accessor must have exactly one parameter.")
	}

	// Parse body - after parseFunctionParameters we should be at ')' with peek being '{'
	// An accessor without a body is a signature (ambient/abstract/overload).
	if !p.peekTokenIs(lexer.LBRACE) && p.consumeSignatureEnd() {
		return &MethodSignature{
			Token:       setToken,
			Key:         propertyName,
			Parameters:  functionLiteral.Parameters,
			Kind:        "setter",
			IsStatic:    isStatic,
			IsPublic:    isPublic,
			IsPrivate:   isPrivate,
			IsProtected: isProtected,
			IsOverride:  isOverride,
		}
	}
	if !p.expectPeek(lexer.LBRACE) {
		return nil
	}

	functionLiteral.Body = p.parseFunctionBody(functionLiteral.Parameters, functionLiteral.RestParameter, bodyMethod)

	// parseBlockStatement leaves us at '}', advance past it
	p.nextToken()

	// Transform destructuring parameters
	functionLiteral = p.transformFunctionWithDestructuring(functionLiteral)

	return &MethodDefinition{
		Token:       setToken,
		Key:         propertyName,
		Value:       functionLiteral,
		Kind:        "setter",
		IsStatic:    isStatic,
		IsPublic:    isPublic,
		IsPrivate:   isPrivate,
		IsProtected: isProtected,
		IsOverride:  isOverride,
	}
}

// parseComputedClassMember parses computed properties and methods in class bodies
// Syntax: [expression]: type = value or [expression]() { ... }
func (p *Parser) parseComputedClassMember(isStatic, isReadonly, isPublic, isPrivate, isProtected, isAbstract, isOverride bool) interface{} {
	// We're currently at the '[' token
	if !p.curTokenIs(lexer.LBRACKET) {
		p.addError(p.curToken, "internal error: parseComputedClassMember called without '['")
		return nil
	}

	bracketToken := p.curToken

	// Parse the computed key expression
	p.nextToken() // move past '['
	keyExpr := p.parseExpression(COMMA)
	if keyExpr == nil {
		p.addError(p.curToken, "expected expression inside computed property brackets")
		return nil
	}

	// Check for index signature pattern: [key: type]: valueType
	if p.peekTokenIs(lexer.COLON) {
		if _, ok := keyExpr.(*Identifier); ok {
			// Check for invalid modifier on index signature (TS1071)
			if isPublic || isPrivate || isProtected {
				modifier := "public"
				if isPrivate {
					modifier = "private"
				} else if isProtected {
					modifier = "protected"
				}
				p.addError(bracketToken, fmt.Sprintf("'%s' modifier cannot appear on an index signature.", modifier))
			}
			// An index signature: [key: KeyType]: ValueType
			sig := &ClassIndexSignature{Token: bracketToken, KeyName: keyExpr.(*Identifier), IsStatic: isStatic, Readonly: isReadonly}
			p.nextToken() // consume ':'
			p.nextToken() // move to key type
			sig.KeyType = p.parseTypeExpression()
			if !p.expectPeek(lexer.RBRACKET) {
				return nil
			}
			// Optionally parse ': valueType'
			if p.peekTokenIs(lexer.COLON) {
				p.nextToken() // consume ':'
				p.nextToken() // move to value type
				sig.ValueType = p.parseTypeExpression()
			}
			// Index signature must be followed by ';', '}', or newline (ASI)
			if !p.peekTokenIs(lexer.SEMICOLON) && !p.peekTokenIs(lexer.RBRACE) && !p.peekTokenIs(lexer.EOF) &&
				p.peekToken.Line == p.curToken.Line {
				// Same line: ';' is required (no ASI applies)
				p.addError(p.peekToken, "';' expected.")
			}
			if p.peekTokenIs(lexer.SEMICOLON) {
				p.nextToken()
			}
			p.nextToken() // members end past their last token
			if sig.KeyType == nil || sig.ValueType == nil {
				return nil
			}
			return sig
		}
	}

	if !p.expectPeek(lexer.RBRACKET) {
		return nil // Missing closing ']'
	}

	// An optional computed method: [expr]?(): T or [expr]?<K>(): T
	if p.peekTokenIs(lexer.QUESTION) {
		if next := p.lookAhead(1); next.Type == lexer.LPAREN || next.Type == lexer.LT {
			p.nextToken() // '?'
			member := p.parseComputedMethod(bracketToken, keyExpr, isStatic, isPublic, isPrivate, isProtected, isAbstract, isOverride, false)
			if sig, ok := member.(*MethodSignature); ok && sig != nil {
				sig.Optional = true
			}
			return member
		}
	}

	// Now determine if this is a method or property based on what follows
	if p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT) {
		// It's a computed method: [expr]() {} or [expr]<T>() {}
		return p.parseComputedMethod(bracketToken, keyExpr, isStatic, isPublic, isPrivate, isProtected, isAbstract, isOverride, false)
	} else {
		// It's a computed property: [expr]: type = value or [expr] = value
		return p.parseComputedProperty(bracketToken, keyExpr, isStatic, isReadonly, isPublic, isPrivate, isProtected, isOverride)
	}
}

// parseComputedClassMemberAsync is like parseComputedClassMember but passes isAsync through.
func (p *Parser) parseComputedClassMemberAsync(isStatic, isReadonly, isPublic, isPrivate, isProtected, isAbstract, isOverride, isAsync bool) interface{} {
	if !p.curTokenIs(lexer.LBRACKET) {
		p.addError(p.curToken, "internal error: parseComputedClassMemberAsync called without '['")
		return nil
	}

	bracketToken := p.curToken

	p.nextToken() // move past '['
	keyExpr := p.parseExpression(COMMA)
	if keyExpr == nil {
		p.addError(p.curToken, "expected expression inside computed property brackets")
		return nil
	}

	if !p.expectPeek(lexer.RBRACKET) {
		return nil
	}

	if p.peekTokenIs(lexer.LPAREN) || p.peekTokenIs(lexer.LT) {
		return p.parseComputedMethod(bracketToken, keyExpr, isStatic, isPublic, isPrivate, isProtected, isAbstract, isOverride, isAsync)
	}
	// Computed property (not method) — fall back to non-async handling
	return p.parseComputedProperty(bracketToken, keyExpr, isStatic, isReadonly, isPublic, isPrivate, isProtected, isOverride)
}

// parseComputedMethod parses a computed method in a class
func (p *Parser) parseComputedMethod(bracketToken *lexer.Token, keyExpr Expression, isStatic, isPublic, isPrivate, isProtected, isAbstract, isOverride, isAsync bool) interface{} {
	// Try to parse type parameters: [expr]<T, U>()
	typeParameters := p.tryParseTypeParameters()

	// We should be at the '(' token now
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Parse parameters - we're now at the '(' token
	var parameters []*Parameter
	var restParameter *RestParameter
	var err error
	parameters, restParameter, err = p.parseFunctionParameters(false) // No parameter properties in computed methods
	if err != nil {
		p.addError(p.curToken, fmt.Sprintf("failed to parse method parameters: %s", err.Error()))
		return nil
	}

	// Parse return type annotation if present
	var returnTypeAnnotation Expression
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // consume ':'
		p.nextToken() // move to start of type expression

		// Parse the return type using existing type parsing logic
		returnTypeAnnotation = p.parseTypeExpression()
		if returnTypeAnnotation == nil {
			return nil
		}
	}

	// Check if this is a method signature (ends with semicolon) or implementation (has body)
	// Abstract methods must be signatures (no implementation)
	if p.consumeSignatureEnd() || isAbstract {
		// This is a method signature, not an implementation
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Consume semicolon
		}

		sig := &MethodSignature{
			Token:                bracketToken,
			Key:                  &ComputedPropertyName{Expr: keyExpr}, // Use computed property name
			TypeParameters:       typeParameters,
			Parameters:           parameters,
			RestParameter:        restParameter,
			ReturnTypeAnnotation: returnTypeAnnotation,
			Kind:                 "method",
			IsStatic:             isStatic,
			IsPublic:             isPublic,
			IsPrivate:            isPrivate,
			IsProtected:          isProtected,
			IsAbstract:           isAbstract,
			IsOverride:           isOverride,
		}
		return sig
	}

	// Abstract methods cannot have implementations
	if isAbstract {
		p.addError(p.curToken, "abstract methods cannot have implementations")
		return nil
	}

	// This is a method implementation - continue parsing the body
	missingBody := p.missingMemberBody()
	if !missingBody && !p.expectPeek(lexer.LBRACE) {
		return nil
	}

	// Track async/non-async function context for proper 'await' parsing
	savedAsyncContext := p.inAsyncFunction
	savedNonAsyncContext := p.inNonAsyncFunction
	if isAsync {
		p.inAsyncFunction++
	} else {
		p.inNonAsyncFunction++
	}

	body := &BlockStatement{Token: p.curToken}
	if !missingBody {
		body = p.parseFunctionBody(parameters, restParameter, bodyMethod)
	}

	// Restore context
	p.inAsyncFunction = savedAsyncContext
	p.inNonAsyncFunction = savedNonAsyncContext

	// parseBlockStatement leaves us at '}', advance past it
	if !missingBody {
		p.nextToken()
	}

	// Create function literal for the implementation
	functionLiteral := &FunctionLiteral{
		Token:                bracketToken,
		Name:                 nil, // Methods don't have names in the traditional function sense
		IsAsync:              isAsync,
		TypeParameters:       typeParameters,
		Parameters:           parameters,
		RestParameter:        restParameter,
		ReturnTypeAnnotation: returnTypeAnnotation,
		Body:                 body,
	}

	// Transform destructuring parameters
	functionLiteral = p.transformFunctionWithDestructuring(functionLiteral)

	return &MethodDefinition{
		Token:       bracketToken,
		Key:         &ComputedPropertyName{Expr: keyExpr}, // Use computed property name
		Value:       functionLiteral,
		Kind:        "method",
		IsStatic:    isStatic,
		IsPublic:    isPublic,
		IsPrivate:   isPrivate,
		IsProtected: isProtected,
		IsOverride:  isOverride,
	}
}

// parseComputedProperty parses a computed property in a class
func (p *Parser) parseComputedProperty(bracketToken *lexer.Token, keyExpr Expression, isStatic, isReadonly, isPublic, isPrivate, isProtected, isOverride bool) *PropertyDefinition {
	// Check for optional marker '?' or definite-assignment '!' (mutually exclusive)
	var isOptional bool
	var hasDefiniteAssignment bool
	if p.peekTokenIs(lexer.QUESTION) {
		p.nextToken() // Consume '?'
		isOptional = true
	} else if p.peekTokenIs(lexer.BANG) {
		p.nextToken() // Consume '!'
		hasDefiniteAssignment = true
	}

	// Parse optional type annotation using interface pattern
	var typeAnnotation Expression
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // Move to ':'
		p.nextToken() // Move to the start of the type expression

		// Parse type
		typeAnnotation = p.parseTypeExpression()
		if typeAnnotation == nil {
			return nil
		}
	}

	var initializer Expression
	if p.peekTokenIs(lexer.ASSIGN) {
		p.nextToken() // Move to '='
		p.nextToken() // Move past '=' to the initializer expression
		// Use COMMA precedence (lower than ASSIGNMENT) to allow assignment operators to be parsed
		// This allows chained assignments like: x = obj['lol'] = 42
		initializer = p.parseFieldInitializer()

		// After parseExpression, curToken is at the last token of the
		// initializer. Handle ASI: consume an explicit semicolon and move
		// past it, or - if there isn't one - just advance past the
		// initializer's last token to reach the next class member.
		//
		// This used to skip that advance whenever curToken was already a
		// '}', on the theory that it must be the class body's own closing
		// brace. But a '}' ending the *initializer* itself (an arrow
		// function's block body, an object literal, ...) is exactly as
		// likely, and stopping there mistook that inner brace for the
		// class's, making parseClassBody return early right after this
		// member (paserati#292: `[k1] = (x) => { return x }` followed by
		// another computed member `[k2] () {}` on the next line - the
		// generic Pratt loop no longer swallows `[k2]` into the arrow
		// function once it isn't parenthesized, per the ArrowFunctionLiteral
		// check in parseInfixContinuation, but this advance still needs to
		// step past the arrow's own closing brace to reach `[k2]`).
		// parseProperty (the non-computed sibling of this function) never
		// had this special case and doesn't need it either.
		p.checkClassFieldEnd(p.curToken, p.peekToken)
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Move to semicolon
			p.nextToken() // Move past semicolon to next class member
		} else {
			p.nextToken()
		}
	} else {
		// No initializer - curToken is at the last token of the member so
		// far: the ']' from parseComputedClassMember, or - if there was a
		// type annotation - that type's own last token, which can just as
		// easily be a '}' (an object type literal, e.g. `[k1]: { a: number }`)
		// as the earlier initializer case above, and for the exact same
		// reason must not be special-cased as "must be the class body's
		// closing brace".
		p.checkClassFieldEnd(p.curToken, p.peekToken)
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken() // Move to semicolon
			p.nextToken() // Move past semicolon to next class member
		} else {
			p.nextToken()
		}
	}

	return &PropertyDefinition{
		Token:              bracketToken,
		Key:                &ComputedPropertyName{Expr: keyExpr}, // Use computed property name
		TypeAnnotation:     typeAnnotation,
		Value:              initializer,
		IsStatic:           isStatic,
		Optional:           isOptional,
		Readonly:           isReadonly,
		DefiniteAssignment: hasDefiniteAssignment,
		IsPublic:           isPublic,
		IsPrivate:          isPrivate,
		IsProtected:        isProtected,
		IsOverride:         isOverride,
	}
}

// parseGeneratorMethod parses a generator method in a class
// Syntax: [static] *methodName() { body }
func (p *Parser) parseGeneratorMethod(isStatic, isPublic, isPrivate, isProtected, isAbstract, isOverride, isAsync bool) *MethodDefinition {
	asteriskToken := p.curToken // '*' token

	// Move past '*' to get method name
	p.nextToken() // Consume '*'

	// Check that we have a valid method name token
	// Use isValidMethodName() to allow keywords like 'yield', 'await', etc. as method names
	var methodName Expression
	var methodToken *lexer.Token

	if p.tscDiagnostics && p.canRecover() && (p.curTokenIs(lexer.LPAREN) || p.curTokenIs(lexer.LT)) {
		// tsc: a missing name, then the method parses normally.
		p.addErrorWithCode(p.curToken, errors.TS1003, "Identifier expected.")
		missing := p.missingExpression()
		missing.Token.StartPos, missing.Token.EndPos = p.curToken.StartPos, p.curToken.StartPos
		missing.Token.Line, missing.Token.Column = p.curToken.Line, p.curToken.Column
		methodToken, methodName = missing.Token, missing
		p.stepBackForMissing()
	} else if !p.isValidMethodName() && !p.curTokenIs(lexer.LBRACKET) {
		if p.tscDiagnostics {
			p.addErrorWithCode(p.curToken, errors.TS1003, "Identifier expected.")
		} else {
			p.addError(p.curToken, "expected method name after '*' in generator method")
		}
		return nil
	}

	if methodName != nil {
		// recovered above
	} else if p.curTokenIs(lexer.LBRACKET) {
		// Computed generator method: *[expr]() { ... }
		methodToken = p.curToken
		p.nextToken() // Consume '['
		keyExpr := p.parseExpression(COMMA)
		if keyExpr == nil {
			return nil
		}
		if !p.expectPeek(lexer.RBRACKET) {
			return nil
		}
		methodName = &ComputedPropertyName{Expr: keyExpr}
	} else if p.curTokenIs(lexer.STRING) {
		// String literal generator method: *"methodName"() { ... }
		methodToken = p.curToken
		methodName = &StringLiteral{Token: p.curToken, Value: p.curToken.Literal}
	} else if p.curTokenIs(lexer.PRIVATE_IDENT) {
		// Private generator method: *#methodName() { ... }
		methodToken = p.curToken
		methodName = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	} else {
		// Regular identifier generator method: *methodName() { ... }
		methodToken = p.curToken
		methodName = &Identifier{Token: p.curToken, Value: p.curToken.Literal}
	}

	// Try to parse type parameters: *methodName<T, U>()
	typeParameters := p.tryParseTypeParameters()

	// Expect '(' for parameters
	if !p.expectPeek(lexer.LPAREN) {
		return nil
	}

	// Parse parameters
	var parameters []*Parameter
	var restParameter *RestParameter
	var err error
	// Parameters are in the generator's [Yield] context.
	p.inGenerator++
	parameters, restParameter, err = p.parseFunctionParameters(false) // No parameter properties in generator methods
	p.inGenerator--
	if err != nil {
		p.addError(p.curToken, fmt.Sprintf("failed to parse generator method parameters: %s", err.Error()))
		return nil
	}

	// Parse return type annotation if present
	var returnTypeAnnotation Expression
	if p.peekTokenIs(lexer.COLON) {
		p.nextToken() // consume ':'
		p.nextToken() // move to start of type expression

		// Parse the return type using existing type parsing logic
		returnTypeAnnotation = p.parseTypeExpression()
		if returnTypeAnnotation == nil {
			return nil
		}
	}

	// A generator signature (no body): tsc parses it and its
	// checkGrammarForGenerator reports the asterisk.
	if p.tscDiagnostics && p.canRecover() && !isAbstract && !p.peekTokenIs(lexer.LBRACE) &&
		(p.peekTokenIs(lexer.SEMICOLON) || p.peekTokenIs(lexer.RBRACE) || p.peekToken.Line > p.curToken.Line) {
		if p.ambientClass > 0 || p.inAmbientContext > 0 || p.ambientFile {
			p.addGrammarErrorWithCode(asteriskToken, "TS1221", "Generators are not allowed in an ambient context.")
		} else {
			p.addGrammarErrorWithCode(asteriskToken, "TS1222", "An overload signature cannot be declared as a generator.")
		}
		if p.peekTokenIs(lexer.SEMICOLON) {
			p.nextToken()
		}
		p.nextToken()
		return nil
	}

	// Abstract generator methods cannot have implementations
	if isAbstract {
		p.addError(p.curToken, "abstract generator methods cannot have implementations")
		return nil
	}

	// Expect '{' for method body
	if !p.expectPeek(lexer.LBRACE) {
		return nil
	}

	// Increment generator context before parsing body
	p.inGenerator++
	if debugParser {
		fmt.Printf("[PARSER] Entering generator context (class generator method), inGenerator=%d\n", p.inGenerator)
	}

	// An async generator body is an async context, even inside a non-async function
	savedAsyncContext := p.inAsyncFunction
	savedNonAsyncContext := p.inNonAsyncFunction
	if isAsync {
		p.inAsyncFunction++
	} else {
		p.inNonAsyncFunction++
	}
	body := p.parseFunctionBody(parameters, restParameter, bodyMethod)
	p.inAsyncFunction = savedAsyncContext
	p.inNonAsyncFunction = savedNonAsyncContext

	// Restore generator context
	p.inGenerator--
	if debugParser {
		fmt.Printf("[PARSER] Leaving generator context (class generator method), inGenerator=%d\n", p.inGenerator)
	}

	// parseBlockStatement leaves us at '}', advance past it
	p.nextToken()

	// Create function literal for the implementation with IsGenerator = true
	functionLiteral := &FunctionLiteral{
		Token:                asteriskToken, // Use the '*' token
		Name:                 nil,           // Methods don't have names in the traditional function sense
		IsGenerator:          true,          // This is a generator function
		TypeParameters:       typeParameters,
		Parameters:           parameters,
		RestParameter:        restParameter,
		ReturnTypeAnnotation: returnTypeAnnotation,
		Body:                 body,
	}

	// Transform destructuring parameters
	functionLiteral = p.transformFunctionWithDestructuring(functionLiteral)

	return &MethodDefinition{
		Token:       methodToken,
		Key:         methodName,
		Value:       functionLiteral,
		Kind:        "method",
		IsStatic:    isStatic,
		IsPublic:    isPublic,
		IsPrivate:   isPrivate,
		IsProtected: isProtected,
		IsOverride:  isOverride,
	}
}

// parseImplementsList parses `implements A, B.C, D<T>` (cur is 'implements' on
// entry). The checker only needs interface names, so type arguments are parsed
// and dropped and a qualified name is flattened into one dotted identifier.
func (p *Parser) parseImplementsList() ([]*Identifier, bool) {
	var list []*Identifier
	p.nextToken() // consume 'implements'
	for {
		if !p.peekIsIdentifierLike() && !p.peekTokenIs(lexer.IDENT) {
			p.peekError(lexer.IDENT)
			return nil, false
		}
		p.nextToken()
		t := p.parseTypeExpression()
		id := heritageIdentifier(t)
		if id == nil {
			return nil, false
		}
		list = append(list, id)
		if !p.peekTokenIs(lexer.COMMA) {
			return list, true
		}
		p.nextToken() // consume ','
	}
}

// heritageIdentifier reduces a heritage type reference to an identifier.
func heritageIdentifier(t Expression) *Identifier {
	switch n := t.(type) {
	case *Identifier:
		return n
	case *GenericTypeRef:
		id := &Identifier{Token: n.Name.Token, Value: n.Name.Value}
		if n.Qualifier != nil {
			id.Value = n.Qualifier.String() + "." + n.Name.Value
		}
		return id
	case *MemberExpression:
		if prop, ok := n.Property.(*Identifier); ok {
			return &Identifier{Token: prop.Token, Value: n.String()}
		}
	}
	return nil
}

// nonThisParamCount counts parameters other than an explicit `this` parameter.
func nonThisParamCount(params []*Parameter) int {
	n := 0
	for _, prm := range params {
		if !prm.IsThis {
			n++
		}
	}
	return n
}

// noteDecoratedSignature reports tsc's checker grammar error for a decorator on a
// method (or accessor) that has no body: only an implementation can be decorated.
// noteDecoratedAccessorSignature reports decorators on an accessor without a
// body; unlike a method overload, tsc calls these simply misplaced.
func (p *Parser) noteDecoratedAccessorSignature(decorators []*Decorator) {
	if len(decorators) > 0 && p.tscDiagnostics {
		p.addErrorWithCode(decorators[0].Token, errors.TS1206, "Decorators are not valid here.")
	}
}

func (p *Parser) noteDecoratedSignature(decorators []*Decorator) {
	if len(decorators) > 0 {
		p.addGrammarErrorWithCode(decorators[0].Token, "TS1249", "A decorator can only decorate a method implementation, not an overload.")
	}
}

// parseFieldInitializer parses a class field's initializer. For tsc a
// property declaration is a `this` container of its own, so new.target in it
// (outside a nested function) is an error.
func (p *Parser) parseFieldInitializer() Expression {
	saved := p.tscNewTargetBad
	p.tscNewTargetBad = true
	defer func() { p.tscNewTargetBad = saved }()
	return p.parseExpression(COMMA)
}

// parseClassHeritage parses a class's `extends` and `implements` clauses
// (peek is the first clause keyword, if any).
func (p *Parser) parseClassHeritage() (superClass Expression, superTypeArgs []Expression, implements []*Identifier, ok bool) {
	if p.tscDiagnostics {
		return p.parseClassHeritageTsc()
	}
	if p.peekTokenIs(lexer.EXTENDS) {
		p.nextToken() // consume 'extends'
		p.nextToken() // move to start of expression
		p.inHeritage++
		superClass, superTypeArgs = p.parseHeritageSuperClass()
		p.inHeritage--
		if superClass == nil {
			return nil, nil, nil, false // Failed to parse superclass expression
		}
		p.checkClassHeritage(superClass)
	}
	if p.peekTokenIs(lexer.IMPLEMENTS) {
		if implements, ok = p.parseImplementsList(); !ok {
			return nil, nil, nil, false
		}
	}
	return superClass, superTypeArgs, implements, true
}

// parseClassHeritageTsc is tsc's parseHeritageClauses (any number of
// clauses, each a delimited list) with checkGrammarClassDeclarationHeritageClauses:
// the first clause-order error stops the checks, an empty list is TS1097.
func (p *Parser) parseClassHeritageTsc() (superClass Expression, superTypeArgs []Expression, implements []*Identifier, ok bool) {
	seenExtends, seenImplements, stopped := false, false, false
	stop := func(tok *lexer.Token, code, msg string) {
		if !stopped {
			stopped = true
			p.addGrammarErrorWithCode(tok, code, msg)
		}
	}
	for p.peekTokenIs(lexer.EXTENDS) || p.peekTokenIs(lexer.IMPLEMENTS) {
		p.nextToken()
		clause := p.curToken
		isExtends := clause.Type == lexer.EXTENDS
		switch {
		case isExtends && seenExtends:
			stop(clause, "TS1172", "'extends' clause already seen.")
		case isExtends && seenImplements:
			stop(clause, "TS1173", "'extends' clause must precede 'implements' clause.")
		case !isExtends && seenImplements:
			stop(clause, "TS1175", "'implements' clause already seen.")
		}
		var types []*lexer.Token
		for {
			if !p.peekStartsHeritageElement() {
				if bad := p.peekToken; p.skipNonHeritageTokens() {
					types = append(types, bad)
					if !p.peekStartsHeritageElement() {
						break
					}
				} else {
					break
				}
			}
			p.nextToken()
			tok := p.curToken
			if isExtends {
				p.inHeritage++
				expr, args := p.parseHeritageSuperClass()
				p.inHeritage--
				if expr == nil {
					return nil, nil, nil, false
				}
				if superClass == nil && !seenExtends {
					superClass, superTypeArgs = expr, args
					p.checkClassHeritage(expr)
				}
			} else {
				// Only the first implements clause reaches the AST, like the
				// first extends clause.
				if id := heritageIdentifier(p.parseHeritageType()); id != nil && !seenImplements {
					implements = append(implements, id)
				}
			}
			types = append(types, tok)
			if !p.peekTokenIs(lexer.COMMA) {
				break
			}
			p.nextToken() // consume ','
			if !p.peekStartsHeritageElement() && !stopped {
				p.addGrammarErrorWithCode(p.curToken, "TS1009", "Trailing comma not allowed.")
			}
		}
		if isExtends && len(types) > 1 {
			stop(types[1], "TS1174", "Classes can only extend a single class.")
		}
		if len(types) == 0 && !stopped {
			p.addGrammarErrorWithCode(clause, "TS1097", fmt.Sprintf("'%s' list cannot be empty.", clause.Literal))
		}
		if isExtends {
			seenExtends = true
		} else {
			seenImplements = true
		}
	}
	return superClass, superTypeArgs, implements, true
}

// skipNonHeritageTokens is tsc's recovery for a heritage element that is
// not a left-hand-side expression (`extends void {}`): "Expression expected."
// at it, then its tokens are skipped up to the next element or the class
// body. It reports whether it skipped anything.
func (p *Parser) skipNonHeritageTokens() bool {
	stops := func() bool {
		switch p.peekToken.Type {
		case lexer.LBRACE, lexer.EOF, lexer.EXTENDS, lexer.IMPLEMENTS, lexer.COMMA, lexer.SEMICOLON, lexer.RBRACE:
			return true
		}
		return p.peekStartsHeritageElement()
	}
	if !p.canRecover() || stops() {
		return false
	}
	p.addErrorWithCode(p.peekToken, "TS1109", "Expression expected.")
	for !stops() {
		p.nextToken()
	}
	return true
}

// peekStartsHeritageElement is tsc's isHeritageClauseElement: a
// left-hand-side expression start (an object literal never is, here).
func (p *Parser) peekStartsHeritageElement() bool {
	switch p.peekToken.Type {
	case lexer.IDENT, lexer.THIS, lexer.SUPER, lexer.NEW, lexer.FUNCTION, lexer.CLASS, lexer.LPAREN,
		lexer.LBRACKET, lexer.STRING, lexer.NUMBER, lexer.NULL, lexer.TRUE, lexer.FALSE, lexer.IMPORT,
		lexer.UNDEFINED, lexer.BIGINT, lexer.REGEX_LITERAL, lexer.TEMPLATE_START, lexer.LT:
		return true
	case lexer.LBRACE, lexer.EXTENDS, lexer.IMPLEMENTS, lexer.EOF:
		return false
	}
	return p.peekIsIdentifierLike()
}

// parseHeritageSuperClass parses the expression of an `extends` clause; the
// current token is its first token.
func (p *Parser) parseHeritageSuperClass() (superClass Expression, superTypeArgs []Expression) {
	// ECMAScript spec: ClassHeritage takes a LeftHandSideExpression which includes:
	// - Identifiers (Container)
	// - Member expressions (a.b.Container)
	// - Call expressions (fn(), mixin(Base))
	// - Function/class expressions
	// - Parenthesized expressions
	//
	// For TypeScript, we also need to handle generic types (Container<T>).
	// We use parseTypeExpression for simple identifiers (with optional generics),
	// but parseExpression for call expressions and other runtime constructs.
	//
	// Detect call expression: identifier followed by '('
	isCallExpr := p.curTokenIs(lexer.IDENT) && p.peekTokenIs(lexer.LPAREN)
	// Also detect member expression that might become a call: a.b(...)
	isMemberCallExpr := p.curTokenIs(lexer.IDENT) && p.peekTokenIs(lexer.DOT)
	// Also detect computed member access: a["b"], a[0], etc. - always a runtime
	// expression, never a TS type construct.
	isIndexedMemberExpr := p.curTokenIs(lexer.IDENT) && p.peekTokenIs(lexer.LBRACKET)

	if p.curTokenIs(lexer.FUNCTION) || p.curTokenIs(lexer.CLASS) || p.curTokenIs(lexer.LPAREN) ||
		p.curTokenIs(lexer.THIS) || p.curTokenIs(lexer.SUPER) || p.curTokenIs(lexer.NEW) ||
		isCallExpr || isMemberCallExpr || isIndexedMemberExpr {
		// Runtime expression: function() {}, class {}, (expr), fn(), a.b.fn(), etc.
		p.heritageTypeArgs = nil
		superClass = p.parseExpression(COMMA) // a heritage is never a comma sequence
		if _, ok := superClass.(*MemberExpression); ok {
			superTypeArgs = p.heritageTypeArgs
		}
	} else {
		// Type expression: Container, Container<T>, etc.
		superClass = p.parseHeritageType()
		// Container<T>() — generic mixin call: wrap in CallExpression with explicit type args.
		// Flatten GenericTypeRef into CallExpression{Function, TypeArguments} so the checker
		// recognizes it as a generic call rather than a typed expression.
		if p.peekTokenIs(lexer.LPAREN) && superClass != nil {
			p.nextToken() // move to '('
			callExpr := &CallExpression{Token: p.curToken, Function: superClass}
			if genRef, ok := superClass.(*GenericTypeRef); ok {
				callExpr.Function = genRef.Name
				callExpr.TypeArguments = genRef.TypeArguments
			}
			callExpr.Arguments = p.parseExpressionList(lexer.RPAREN)
			superClass = callExpr
		}
	}

	return superClass, superTypeArgs
}

// parseHeritageType parses a heritage clause element's type form. tsc parses
// it as an expression with type arguments, so in tsc mode a following
// `extends` ends it instead of starting a conditional type.
func (p *Parser) parseHeritageType() Expression {
	if !p.tscDiagnostics {
		return p.parseTypeExpression()
	}
	saved := p.disallowCondType
	p.disallowCondType = false
	defer func() { p.disallowCondType = saved }()
	return p.parseTypeExpressionRecursive(TYPE_CONDITIONAL)
}

// parseInterfaceHeritageTsc is parseClassHeritageTsc for an interface, with
// checkGrammarInterfaceDeclaration's rules: one `extends` clause, no
// `implements` clause.
func (p *Parser) parseInterfaceHeritageTsc(stmt *InterfaceDeclaration) {
	seenExtends, stopped := false, false
	for p.peekTokenIs(lexer.EXTENDS) || p.peekTokenIs(lexer.IMPLEMENTS) {
		p.nextToken()
		clause := p.curToken
		isExtends := clause.Type == lexer.EXTENDS
		if !stopped && isExtends && seenExtends {
			stopped = true
			p.addGrammarErrorWithCode(clause, "TS1172", "'extends' clause already seen.")
		} else if !stopped && !isExtends {
			stopped = true
			p.addGrammarErrorWithCode(clause, "TS1176", "Interface declaration cannot have 'implements' clause.")
		}
		n := 0
		for p.peekStartsHeritageElement() {
			p.nextToken()
			if t := p.parseHeritageType(); t != nil && isExtends {
				stmt.Extends = append(stmt.Extends, t)
			}
			n++
			if !p.peekTokenIs(lexer.COMMA) {
				break
			}
			p.nextToken() // consume ','
			if !p.peekStartsHeritageElement() && !stopped {
				p.addGrammarErrorWithCode(p.curToken, "TS1009", "Trailing comma not allowed.")
			}
		}
		if n == 0 && !stopped {
			p.addGrammarErrorWithCode(clause, "TS1097", fmt.Sprintf("'%s' list cannot be empty.", clause.Literal))
		}
		if isExtends {
			seenExtends = true
		}
	}
}

// skipAccessorTypeParams parses type parameters written on an accessor (tsc
// parses them for any method-like member) and reports checkGrammarAccessor's
// TS1094 at the name.
func (p *Parser) skipAccessorTypeParams(name *lexer.Token) {
	if !p.tscDiagnostics || !p.peekTokenIs(lexer.LT) {
		return
	}
	p.tryParseTypeParameters()
	p.addGrammarErrorWithCode(name, "TS1094", "An accessor cannot have type parameters.")
}

// checkGrammarPropertyTsc is the ambient-initializer and definite-assignment
// part of tsc's checkGrammarProperty for a class property declaration.
func (p *Parser) checkGrammarPropertyTsc(bangTok, initTok *lexer.Token, hasType, isDeclare, isStatic, isReadonly bool) {
	if isDeclare && initTok != nil && (!isReadonly || hasType) {
		p.addGrammarErrorWithCode(initTok, "TS1039", "Initializers are not allowed in ambient contexts.")
	}
	if bangTok != nil && (!hasType || initTok != nil || isDeclare || isStatic) {
		switch {
		case initTok != nil:
			p.addGrammarErrorWithCode(bangTok, "TS1263", "Declarations with initializers cannot also have definite assignment assertions.")
		case !hasType:
			p.addGrammarErrorWithCode(bangTok, "TS1264", "Declarations with definite assignment assertions must also have type annotations.")
		default:
			p.addGrammarErrorWithCode(bangTok, "TS1255", "A definite assignment assertion '!' is not permitted in this context.")
		}
	}
}

// memberKeyToken is the token tsc's error span starts at for a member name.
func memberKeyToken(key Expression, fallback *lexer.Token) *lexer.Token {
	switch k := key.(type) {
	case *Identifier:
		return k.Token
	case *StringLiteral:
		return k.Token
	case *NumberLiteral:
		return k.Token
	case *ComputedPropertyName:
		return fallback
	}
	return fallback
}

// missingMemberBody handles a method or constructor whose body does not start
// at the next token (tsc's parseFunctionBlockOrSemicolon with "'{' or ';'
// expected."): the error is reported and the body is empty, the token left for
// the class body to deal with (its own error there is deduplicated).
func (p *Parser) missingMemberBody() bool {
	if !p.tscDiagnostics || !p.canRecover() || p.peekTokenIs(lexer.LBRACE) {
		return false
	}
	p.addErrorWithCode(p.peekToken, "TS1144", "'{' or ';' expected.")
	p.nextToken()
	return true
}
