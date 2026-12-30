package modules

import (
	"fmt"
	"runtime/debug"

	paseratiErrors "github.com/nooga/paserati/pkg/errors"
	"github.com/nooga/paserati/pkg/types"
)

// EarlyExporter is implemented by a TypeChecker that can answer for its
// module's exports while it is still checking it.
type EarlyExporter interface {
	EarlyExport(name string) (types.Type, bool)
	EarlyExportNames() []string
	// SetDeclaredHook makes Check call hook once the module's declarations
	// are in place, before function bodies and statements are checked.
	SetDeclaredHook(hook func())
	// RefreshEarlyImports resolves again what the module imports from
	// modules that were still being declared.
	RefreshEarlyImports()
	// SettleHeritages resolves the extends clauses that waited for such a
	// module and can be resolved now, or have to be, and reports whether
	// there were any.
	SettleHeritages(force HeritageForce) (progress bool)
	// MergeEarlyAugmentations merges what the module's `declare module`
	// blocks add to modules that are still being checked.
	MergeEarlyAugmentations()
}

// HeritageForce is which of the extends clauses that wait for another
// interface to be complete are resolved nevertheless.
type HeritageForce int

const (
	ForceNone HeritageForce = iota
	// ForceArguments resolves a clause only the type arguments of which wait:
	// they may name what waits for it in turn (`interface A extends
	// Base<B>`, `interface B extends A`).
	ForceArguments
	// ForceAll resolves every clause: what is left names nothing, or extends
	// itself.
	ForceAll
)

// exposeEarlyExports lets importers see record's exports while checker
// checks it.
func exposeEarlyExports(record *ModuleRecord, checker TypeChecker) {
	if early, ok := checker.(EarlyExporter); ok {
		record.EarlyExport, record.EarlyExportNames = early.EarlyExport, early.EarlyExportNames
	}
}

// declaredCheck is a module's Check running ahead of its turn on its own
// goroutine, paused once its declarations are in place. Only one of it and
// the goroutine that started it runs at a time.
type declaredCheck struct {
	checker TypeChecker
	paused  chan struct{}
	resume  chan struct{}
	done    chan struct{}
	errs    []paseratiErrors.PaseratiError
	failure any
}

// DeclareModule starts checking record, a module that is loaded but not yet
// checked, ahead of its turn: a module it imports, directly or not, imports
// it back and is being checked first. It returns once record's declarations
// are in place, which importers then see through record.EarlyExport; the
// loader finishes the check when it reaches record.
func (ml *moduleLoader) DeclareModule(record *ModuleRecord) {
	if record == nil || record.declared != nil || record.EarlyExport != nil || record.Exports != nil ||
		record.AST == nil || record.isNative || record.IsJSON || (record.State != ModuleResolved && record.State != ModuleParsed) ||
		ml.checkerFactory == nil || ml.config.SkipTypeCheck {
		return
	}
	checker := ml.checkerFactory()
	early, ok := checker.(EarlyExporter)
	if !ok {
		return
	}
	checker.EnableModuleMode(record.ResolvedPath, ml)
	d := &declaredCheck{
		checker: checker,
		paused:  make(chan struct{}),
		resume:  make(chan struct{}),
		done:    make(chan struct{}),
	}
	early.SetDeclaredHook(func() {
		d.paused <- struct{}{}
		<-d.resume
	})
	record.declared = d
	exposeEarlyExports(record, checker)
	program := record.AST
	ml.declaring++
	defer func() { ml.declaring-- }()
	go func() {
		defer func() {
			if p := recover(); p != nil {
				d.failure = fmt.Sprintf("%v\n%s", p, debug.Stack())
			}
			close(d.done)
		}()
		d.errs = checker.Check(program)
	}()
	select {
	case <-d.paused:
		ml.paused = append(ml.paused, record)
		if ml.declaring == 1 && ml.undeclared == 0 {
			// Every module in progress is past its declarations, so none
			// is left to settle this one's.
			ml.settlePaused(nil)
		}
	case <-d.done:
		d.rethrow()
	}
}

// SettleDeclared is called by the checker of a module checked in its turn
// when the module's declarations are in place. Modules declared ahead of
// their turn may have interfaces waiting for a base from a module that had not
// declared it yet; once the last module checked in its turn has, all of them
// are resolved.
func (ml *moduleLoader) SettleDeclared(declared EarlyExporter) {
	if ml.undeclared > 0 {
		ml.undeclared--
	}
	if ml.undeclared == 0 {
		ml.settlePaused(declared)
	}
}

// settlePaused resolves the extends clauses that wait for another module, in
// the paused modules and the one declared checks. A base may wait for one of
// its own in another module, so the modules take turns until none can go on.
func (ml *moduleLoader) settlePaused(declared EarlyExporter) {
	var checkers []EarlyExporter
	for _, record := range ml.paused {
		if early, ok := record.declared.checker.(EarlyExporter); ok {
			early.RefreshEarlyImports()
			checkers = append(checkers, early)
		}
	}
	if declared != nil {
		checkers = append(checkers, declared)
	}
	settle := func(force HeritageForce) (progress bool) {
		for _, c := range checkers {
			progress = c.SettleHeritages(force) || progress
		}
		return progress
	}
	for settle(ForceNone) || settle(ForceArguments) {
	}
	settle(ForceAll)
	for _, c := range checkers {
		c.MergeEarlyAugmentations()
	}
}

// finish resumes the paused check and returns its diagnostics.
func (d *declaredCheck) finish() []paseratiErrors.PaseratiError {
	close(d.resume)
	<-d.done
	d.rethrow()
	return d.errs
}

func (d *declaredCheck) rethrow() {
	if d.failure != nil {
		panic(d.failure)
	}
}

// HoldChecks makes modules first loaded until release is called declared
// only, their checks deferred like those loaded while a module is declared
// ahead of its turn: a checker looking an export up through a module still
// being checked calls it, since what it loads would see that module's
// exports half known.
func (ml *moduleLoader) HoldChecks() (release func()) {
	ml.declaring++
	return func() { ml.declaring-- }
}
