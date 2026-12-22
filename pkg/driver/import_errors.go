package driver

import (
	"github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/vm"
)

// importException is the error to report for a program that could not be
// loaded because the host refused one of its modules with a JavaScript
// exception (modules.ImportError): the program ends with that exception
// uncaught, before any of it has run. It is nil for any other failure.
func (p *Paserati) importException(err error) []errors.PaseratiError {
	if exc, ok := vm.ImportErrorValue(err); ok {
		return []errors.PaseratiError{p.vmInstance.UncaughtError(exc)}
	}
	return nil
}

// importExceptionIn is importException for the first of errs that has one.
func (p *Paserati) importExceptionIn(errs []errors.PaseratiError) []errors.PaseratiError {
	for _, err := range errs {
		if thrown := p.importException(err); thrown != nil {
			return thrown
		}
	}
	return nil
}
