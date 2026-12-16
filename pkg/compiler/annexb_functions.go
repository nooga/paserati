package compiler

import (
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/vm"
)

// Annex B.3.2 (formerly B.3.3): block-level function declarations in sloppy
// code. A plain FunctionDeclaration nested in a block (or switch case, or
// if-statement clause) of sloppy function, script or eval code also gets a
// var binding of its name in the enclosing variable environment, provided a
// `var F` in its place would not be an early error and F is not a parameter.
// The var starts out undefined (unless the name is already bound) and takes
// the block binding's value when the declaration itself is evaluated.

// annexBBlockFunctions returns the declarations of stmts (the top-level
// statements of a sloppy body) that get the extra var binding. blocked holds
// names that never do (parameter names, enclosing lexical bindings of eval).
func annexBBlockFunctions(stmts []parser.Statement, blocked map[string]bool) map[*parser.FunctionLiteral]bool {
	result := map[*parser.FunctionLiteral]bool{}
	top := map[string]bool{}
	for _, n := range lexicalDeclNames(stmts) {
		top[n] = true
	}
	conflicts := func(name string, scopes []map[string]bool) bool {
		if blocked[name] {
			return true
		}
		for _, s := range scopes {
			if s[name] {
				return true
			}
		}
		return false
	}
	var visit func(stmt parser.Statement, scopes []map[string]bool)
	walkBlock := func(list []parser.Statement, scopes []map[string]bool) {
		own := map[string]bool{}
		for _, n := range lexicalDeclNames(list) {
			own[n] = true
		}
		for _, st := range list {
			if fl := functionDeclOf(st); fl != nil {
				own[fl.Name.Value] = true
			}
		}
		for _, st := range list {
			if fl := functionDeclOf(st); fl != nil && !fl.IsGenerator && !fl.IsAsync && !conflicts(fl.Name.Value, scopes) {
				result[fl] = true
			}
		}
		inner := append(append([]map[string]bool{}, scopes...), own)
		for _, st := range list {
			visit(st, inner)
		}
	}
	block := func(b *parser.BlockStatement, scopes []map[string]bool) {
		if b != nil {
			walkBlock(b.Statements, scopes)
		}
	}
	with := func(scopes []map[string]bool, names []string) []map[string]bool {
		if len(names) == 0 {
			return scopes
		}
		m := map[string]bool{}
		for _, n := range names {
			m[n] = true
		}
		return append(append([]map[string]bool{}, scopes...), m)
	}
	lexicalHead := func(st parser.Statement) []string {
		switch h := st.(type) {
		case *parser.LetStatement, *parser.ConstStatement:
			return parser.DeclaredNames(h)
		case *parser.ObjectDestructuringDeclaration:
			if h.Token.Type == lexer.LET || h.Token.Type == lexer.CONST {
				return extractDestructuringVarNames(h)
			}
		case *parser.ArrayDestructuringDeclaration:
			if h.Token.Type == lexer.LET || h.Token.Type == lexer.CONST {
				return extractArrayDestructuringVarNames(h)
			}
		}
		return nil
	}
	visit = func(stmt parser.Statement, scopes []map[string]bool) {
		switch s := stmt.(type) {
		case *parser.BlockStatement:
			block(s, scopes)
		case *parser.IfStatement:
			block(s.Consequence, scopes)
			block(s.Alternative, scopes)
		case *parser.WhileStatement:
			block(s.Body, scopes)
		case *parser.DoWhileStatement:
			block(s.Body, scopes)
		case *parser.ForStatement:
			block(s.Body, with(scopes, lexicalHead(s.Initializer)))
		case *parser.ForInStatement:
			block(s.Body, with(scopes, lexicalHead(s.Variable)))
		case *parser.ForOfStatement:
			block(s.Body, with(scopes, lexicalHead(s.Variable)))
		case *parser.SwitchStatement:
			var all []parser.Statement
			for _, cc := range s.Cases {
				if cc != nil && cc.Body != nil {
					all = append(all, cc.Body.Statements...)
				}
			}
			walkBlock(all, scopes)
		case *parser.TryStatement:
			block(s.Body, scopes)
			if s.CatchClause != nil {
				catchScopes := scopes
				// B.3.4: a var may redeclare a simple catch parameter, but
				// not a name bound by a destructuring one.
				if s.CatchClause.Parameter != nil {
					if _, simple := s.CatchClause.Parameter.(*parser.Identifier); !simple {
						var names []string
						parser.CollectPatternNames(s.CatchClause.Parameter, map[string]bool{}, &names)
						catchScopes = with(scopes, names)
					}
				}
				block(s.CatchClause.Body, catchScopes)
			}
			block(s.FinallyBlock, scopes)
		case *parser.LabeledStatement:
			if s.Statement != nil {
				visit(s.Statement, scopes)
			}
		case *parser.WithStatement:
			if s.Body != nil {
				visit(s.Body, scopes)
			}
		}
	}
	for _, st := range stmts {
		visit(st, []map[string]bool{top})
	}
	return result
}

// functionDeclOf returns the FunctionDeclaration a statement is, if any.
func functionDeclOf(st parser.Statement) *parser.FunctionLiteral {
	es, ok := st.(*parser.ExpressionStatement)
	if !ok || es == nil {
		return nil
	}
	fl, ok := es.Expression.(*parser.FunctionLiteral)
	if !ok || fl == nil || fl.Name == nil || fl.Parenthesized {
		return nil
	}
	return fl
}

// addAnnexBNames records the Annex B functions of a sloppy body and returns
// varNames extended with their names (each once).
func (c *Compiler) addAnnexBNames(stmts []parser.Statement, blocked map[string]bool, varNames []string) []string {
	funcs := annexBBlockFunctions(stmts, blocked)
	if len(funcs) == 0 {
		return varNames
	}
	if c.annexBFuncs == nil {
		c.annexBFuncs = map[*parser.FunctionLiteral]bool{}
	}
	seen := make(map[string]bool, len(varNames))
	for _, n := range varNames {
		seen[n] = true
	}
	// Deterministic order: walk the source again.
	var order []string
	var collect func(stmt parser.Statement)
	collect = func(stmt parser.Statement) {
		if fl := functionDeclOf(stmt); fl != nil && funcs[fl] && !seen[fl.Name.Value] {
			seen[fl.Name.Value] = true
			order = append(order, fl.Name.Value)
		}
		switch s := stmt.(type) {
		case *parser.BlockStatement:
			for _, x := range s.Statements {
				collect(x)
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
			if s.Body != nil {
				collect(s.Body)
			}
		case *parser.ForInStatement:
			if s.Body != nil {
				collect(s.Body)
			}
		case *parser.ForOfStatement:
			if s.Body != nil {
				collect(s.Body)
			}
		case *parser.SwitchStatement:
			for _, cc := range s.Cases {
				if cc != nil && cc.Body != nil {
					collect(cc.Body)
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
		case *parser.LabeledStatement:
			if s.Statement != nil {
				collect(s.Statement)
			}
		case *parser.WithStatement:
			if s.Body != nil {
				collect(s.Body)
			}
		}
	}
	for _, st := range stmts {
		// Top-level declarations are ordinary var-scoped functions.
		if functionDeclOf(st) != nil {
			continue
		}
		collect(st)
	}
	for fl := range funcs {
		c.annexBFuncs[fl] = true
	}
	return append(varNames, order...)
}

// emitAnnexBCopy evaluates an Annex B block function declaration: the
// current (block) binding's value is copied to the var binding.
func (c *Compiler) emitAnnexBCopy(funcLit *parser.FunctionLiteral) {
	if !c.annexBFuncs[funcLit] {
		return
	}
	name := funcLit.Name.Value
	line := funcLit.Token.Line
	valReg := c.regAlloc.Alloc()
	defer c.regAlloc.Free(valReg)
	if _, err := c.compileNode(&parser.Identifier{Token: funcLit.Name.Token, Value: name}, valReg); err != nil {
		return
	}
	root := c.varHoistTable()
	if c.enclosing == nil {
		if c.evalHoistsToEnv() {
			if sym, ok := root.store[name]; ok && sym.IsCallerLocal && !sym.IsCallerUpvalue {
				c.emitMove(sym.Register, valReg, line)
				c.emitSetCallerBinding(sym.CallerLocalIndex, false, valReg, line)
				return
			}
			envReg := c.regAlloc.Alloc()
			defer c.regAlloc.Free(envReg)
			c.emitLoadEvalEnv(c.evalEnvSyms[0], envReg, line)
			c.emitSetProp(envReg, valReg, c.chunk.AddConstant(vm.String(name)), line)
			return
		}
		if sym, ok := root.store[name]; ok && !sym.IsGlobal {
			c.storeToSymbol(sym, valReg, line)
			return
		}
		globalIdx := c.GetOrAssignGlobalIndex(c.moduleGlobalKey(name))
		c.emitSetGlobal(globalIdx, valReg, line)
		return
	}
	if sym, ok := root.store[name]; ok {
		c.storeToSymbol(sym, valReg, line)
	}
}

// storeToSymbol writes src into a local register or spill slot binding.
func (c *Compiler) storeToSymbol(sym Symbol, src Register, line int) {
	if sym.IsSpilled {
		c.emitStoreSpill(sym.SpillIndex, src, line)
		return
	}
	if sym.Register != nilRegister && sym.Register != src {
		c.emitMove(sym.Register, src, line)
	}
}
