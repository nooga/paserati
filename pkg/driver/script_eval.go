package driver

import (
	"fmt"

	"github.com/nooga/paserati/pkg/compiler"
	"github.com/nooga/paserati/pkg/lexer"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/vm"
)

// EvalScriptCode parses source as a separate Script (not eval code) and
// runs it in the current realm, the way a host runs another <script>
// element: its top-level let/const/class join the realm's global lexical
// environment and its var/function declarations become global object
// properties, so later scripts see both (test262's $262.evalScript). A parse
// or early error comes back as errors with no exception value; a runtime
// exception comes back wrapped, as from the other Eval* methods.
func (p *Paserati) EvalScriptCode(code string) (vm.Value, []error) {
	lx := lexer.NewLexer(code)
	ps := parser.NewParser(lx)
	ps.SetDisallowModuleSyntax(true)
	prog, parseErrs := ps.ParseProgram()
	if len(parseErrs) > 0 {
		errs := make([]error, len(parseErrs))
		for i, e := range parseErrs {
			errs[i] = e
		}
		return vm.Undefined, errs
	}
	lexNames, varNames, funcNames := scriptDeclaredNames(prog)
	if err := p.globalDeclarationInstantiation(lexNames, varNames, funcNames); err != nil {
		return vm.Undefined, []error{err}
	}
	chunk, compileErrs := p.CompileProgramAsScript(prog)
	if len(compileErrs) > 0 {
		errs := make([]error, len(compileErrs))
		for i, e := range compileErrs {
			errs[i] = e
		}
		return vm.Undefined, errs
	}
	p.createGlobalVarAndFunctionBindings(varNames, funcNames)
	result, runtimeErrs := p.vmInstance.Interpret(chunk)
	if len(runtimeErrs) > 0 {
		errs := make([]error, len(runtimeErrs))
		for i, e := range runtimeErrs {
			errs[i] = e
		}
		return vm.Undefined, errs
	}
	return result, nil
}

// scriptDeclaredNames splits a Script's top-level declarations into its
// LexicallyDeclaredNames, its var names and its function declarations.
func scriptDeclaredNames(prog *parser.Program) (lex, vars, funcs []string) {
	for _, stmt := range prog.Statements {
		switch s := stmt.(type) {
		case *parser.LetStatement:
			for _, d := range s.Declarations {
				if d.Name != nil {
					lex = append(lex, d.Name.Value)
				}
			}
		case *parser.ConstStatement:
			for _, d := range s.Declarations {
				if d.Name != nil {
					lex = append(lex, d.Name.Value)
				}
			}
		case *parser.ClassDeclaration:
			if s.Name != nil {
				lex = append(lex, s.Name.Value)
			}
		}
	}
	for name := range prog.HoistedDeclarations {
		funcs = append(funcs, name)
	}
	isFunc := map[string]bool{}
	for _, f := range funcs {
		isFunc[f] = true
	}
	for _, v := range compiler.VarDeclaredNames(prog.Statements) {
		if !isFunc[v] {
			vars = append(vars, v)
		}
	}
	return lex, vars, funcs
}

// globalLexicallyDeclared reports whether name is a binding of the realm's
// global declarative record (a top-level let/const/class of an earlier
// Script): it has a global slot but, unlike var and function bindings, no
// property on the global object.
func (p *Paserati) globalLexicallyDeclared(name string) bool {
	heap := p.vmInstance.GetHeap()
	if heap == nil {
		return false
	}
	idx, ok := heap.GetNameToIndex()[name]
	if !ok {
		return false
	}
	if _, exists := heap.Get(idx); !exists {
		return false
	}
	g := p.vmInstance.GlobalObject
	return g != nil && !g.HasOwn(name)
}

// globalDeclarationInstantiation performs the checks of ECMA-262
// GlobalDeclarationInstantiation (16.1.7) that can fail, before any of the
// new Script's bindings exist: a lexical name clashing with an existing var,
// lexical or restricted (non-configurable) global is a SyntaxError, as is a
// var name clashing with a lexical one; a function or var that cannot be
// declared on the global object is a TypeError.
func (p *Paserati) globalDeclarationInstantiation(lexNames, varNames, funcNames []string) error {
	g := p.vmInstance.GlobalObject
	if g == nil {
		return nil
	}
	syntaxErr := func(name string) error {
		return p.vmInstance.NewSyntaxError(fmt.Sprintf("Identifier '%s' has already been declared", name))
	}
	for _, name := range lexNames {
		if p.globalLexicallyDeclared(name) {
			return syntaxErr(name)
		}
		if _, _, _, configurable, ok := g.GetOwnDescriptor(name); ok && !configurable {
			return syntaxErr(name)
		}
		if _, _, _, configurable, ok := g.GetOwnAccessor(name); ok && !configurable {
			return syntaxErr(name)
		}
	}
	for _, name := range append(append([]string{}, varNames...), funcNames...) {
		if p.globalLexicallyDeclared(name) {
			return syntaxErr(name)
		}
	}
	for _, name := range funcNames {
		// CanDeclareGlobalFunction
		if _, _, _, configurable, ok := g.GetOwnAccessor(name); ok {
			if !configurable {
				return p.vmInstance.NewTypeError(fmt.Sprintf("Cannot redefine global function '%s'", name))
			}
			continue
		}
		if _, writable, enumerable, configurable, ok := g.GetOwnDescriptor(name); ok {
			if !configurable && !(writable && enumerable) {
				return p.vmInstance.NewTypeError(fmt.Sprintf("Cannot redefine global function '%s'", name))
			}
			continue
		}
		if !g.IsExtensible() {
			return p.vmInstance.NewTypeError(fmt.Sprintf("Cannot define global function '%s': the global object is not extensible", name))
		}
	}
	for _, name := range varNames {
		// CanDeclareGlobalVar
		if !g.HasOwn(name) && !g.IsExtensible() {
			return p.vmInstance.NewTypeError(fmt.Sprintf("Cannot define global variable '%s': the global object is not extensible", name))
		}
	}
	return nil
}

// createGlobalVarAndFunctionBindings is CreateGlobalVarBinding and the
// property part of CreateGlobalFunctionBinding: a new var becomes
// {value: undefined, writable, enumerable, non-configurable}; a function
// binding over a configurable property (or none) redefines it the same way
// (the function value itself is stored when the Script runs).
func (p *Paserati) createGlobalVarAndFunctionBindings(varNames, funcNames []string) {
	g := p.vmInstance.GlobalObject
	if g == nil {
		return
	}
	t, f := true, false
	for _, name := range funcNames {
		if _, _, _, configurable, ok := g.GetOwnAccessor(name); ok && !configurable {
			continue
		}
		v, _, _, configurable, ok := g.GetOwnDescriptor(name)
		if ok && !configurable {
			continue
		}
		if !ok {
			v = vm.Undefined
		}
		g.DefineOwnProperty(name, v, &t, &t, &f)
	}
	for _, name := range varNames {
		if g.HasOwn(name) {
			continue
		}
		g.DefineOwnProperty(name, vm.Undefined, &t, &t, &f)
	}
}
