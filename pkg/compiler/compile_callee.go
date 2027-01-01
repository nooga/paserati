package compiler

import (
	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/parser"
	"github.com/nooga/paserati/pkg/vm"
)

// isOptionalChain reports whether expr is a chain with a `?.` in it.
func isOptionalChain(expr parser.Expression) bool {
	switch expr.(type) {
	case *parser.OptionalChainingExpression, *parser.OptionalIndexExpression, *parser.OptionalCallExpression:
		return true
	}
	return false
}

// compileCallee evaluates a call's callee as a reference: the function goes to
// funcReg and, when the callee is a property access, the object it was read
// from goes to thisReg. It reports whether there is such an object. A callee
// whose own `?.` stops early leaves undefined in funcReg.
//
// The property a callee reads last is what matters, however the chain before
// it is written: `a?.b.c?.()` calls `c` on `a.b`, and so does `(a?.b.c)()`.
func (c *Compiler) compileCallee(callee parser.Expression, funcReg, thisReg Register, tempRegs *[]Register, line int) (bool, errors.PaseratiError) {
	callee = parser.UnwrapTypeAssertions(callee)
	temp := func() Register {
		reg := c.regAlloc.Alloc()
		*tempRegs = append(*tempRegs, reg)
		return reg
	}

	switch node := callee.(type) {
	case *parser.MemberExpression:
		if _, isSuper := node.Object.(*parser.SuperExpression); isSuper {
			return true, c.compileSuperCallee(node, funcReg, thisReg, line)
		}
		if _, err := c.compileNode(node.Object, thisReg); err != nil {
			return false, err
		}
		return true, c.compilePropertyRead(node.Property, thisReg, funcReg, tempRegs, line)

	case *parser.IndexExpression:
		if _, isSuper := node.Left.(*parser.SuperExpression); isSuper {
			return true, c.compileSuperCallee(node, funcReg, thisReg, line)
		}
		if _, err := c.compileNode(node.Left, thisReg); err != nil {
			return false, err
		}
		return true, c.compileIndexRead(node.Index, thisReg, funcReg, tempRegs, line)

	case *parser.OptionalChainingExpression, *parser.OptionalIndexExpression, *parser.OptionalCallExpression:
		// The value the `?.` tests, then what follows it.
		var (
			tested       = temp()
			value        = temp()
			receiver     = tested
			continuation parser.Expression
			read         func() errors.PaseratiError
		)
		switch chain := node.(type) {
		case *parser.OptionalChainingExpression:
			if _, err := c.compileNode(chain.Object, tested); err != nil {
				return false, err
			}
			continuation = chain.Continuation
			read = func() errors.PaseratiError {
				return c.compilePropertyRead(chain.Property, tested, value, tempRegs, line)
			}
		case *parser.OptionalIndexExpression:
			if _, err := c.compileNode(chain.Object, tested); err != nil {
				return false, err
			}
			continuation = chain.Continuation
			read = func() errors.PaseratiError {
				return c.compileIndexRead(chain.Index, tested, value, tempRegs, line)
			}
		case *parser.OptionalCallExpression:
			calleeThis := temp()
			hasThis, err := c.compileCallee(chain.Function, tested, calleeThis, tempRegs, line)
			if err != nil {
				return false, err
			}
			if !hasThis {
				calleeThis = BadRegister
			}
			receiver, continuation = BadRegister, chain.Continuation
			read = func() errors.PaseratiError {
				return c.compileCallWithReceiver(chain.Arguments, chain.Token, tested, calleeThis, value, tempRegs, line)
			}
		}

		missed := c.emitPlaceholderJump(vm.OpJumpIfNullish, tested, line)
		if err := read(); err != nil {
			return false, err
		}
		hasThis, err := c.compileContinuationCallee(continuation, value, receiver, funcReg, thisReg, tempRegs, line)
		if err != nil {
			return false, err
		}
		done := c.emitPlaceholderJump(vm.OpJump, 0, line)
		c.patchJump(missed)
		c.emitLoadUndefined(funcReg, line)
		c.patchJump(done)
		return hasThis, nil
	}

	_, err := c.compileNode(callee, funcReg)
	return false, err
}

// compileContinuationCallee is compileCallee for the part of a chain after its
// `?.`, applied to the value in baseReg, which was read from receiverReg
// (BadRegister: it is not a property's value).
func (c *Compiler) compileContinuationCallee(cont parser.Expression, baseReg, receiverReg, funcReg, thisReg Register, tempRegs *[]Register, line int) (bool, errors.PaseratiError) {
	cont = parser.UnwrapTypeAssertions(cont)
	object := func(of parser.Expression) errors.PaseratiError {
		_, err := c.compileOptionalContinuationWithReceiver(of, baseReg, receiverReg, thisReg, tempRegs, line)
		return err
	}
	switch node := cont.(type) {
	case nil:
		c.emitMove(funcReg, baseReg, line)
		if receiverReg == BadRegister {
			return false, nil
		}
		c.emitMove(thisReg, receiverReg, line)
		return true, nil
	case *parser.MemberExpression:
		if err := object(node.Object); err != nil {
			return false, err
		}
		return true, c.compilePropertyRead(node.Property, thisReg, funcReg, tempRegs, line)
	case *parser.IndexExpression:
		if err := object(node.Left); err != nil {
			return false, err
		}
		return true, c.compileIndexRead(node.Index, thisReg, funcReg, tempRegs, line)
	}
	_, err := c.compileOptionalContinuationWithReceiver(cont, baseReg, receiverReg, funcReg, tempRegs, line)
	return false, err
}

// compileSuperCallee reads super.name or super[expr], which is called on `this`.
func (c *Compiler) compileSuperCallee(node parser.Expression, funcReg, thisReg Register, line int) errors.PaseratiError {
	c.emitLoadThis(thisReg, line)
	_, err := c.compileNode(node, funcReg)
	return err
}

// compilePropertyRead emits dst = obj.property, for a name, a #private name or
// a computed key.
func (c *Compiler) compilePropertyRead(property parser.Expression, objReg, dst Register, tempRegs *[]Register, line int) errors.PaseratiError {
	if computed, ok := property.(*parser.ComputedPropertyName); ok {
		return c.compileIndexRead(computed.Expr, objReg, dst, tempRegs, line)
	}
	name := c.extractPropertyName(property)
	if len(name) > 0 && name[0] == '#' {
		c.emitGetPrivateField(dst, objReg, c.chunk.AddConstant(vm.String(c.getPrivateFieldKey(name[1:]))), line)
		return nil
	}
	c.emitGetProp(dst, objReg, c.chunk.AddConstant(vm.String(name)), line)
	return nil
}

// compileIndexRead emits dst = obj[index].
func (c *Compiler) compileIndexRead(index parser.Expression, objReg, dst Register, tempRegs *[]Register, line int) errors.PaseratiError {
	indexReg := c.regAlloc.Alloc()
	*tempRegs = append(*tempRegs, indexReg)
	if _, err := c.compileNode(index, indexReg); err != nil {
		return err
	}
	c.emitOpCode(vm.OpGetIndex, line)
	c.emitByte(byte(dst))
	c.emitByte(byte(objReg))
	c.emitByte(byte(indexReg))
	return nil
}
