package builtins

import (
	"fmt"
	"os"
	"time"

	"github.com/nooga/paserati/pkg/types"
	"github.com/nooga/paserati/pkg/vm"
)

type ConsoleInitializer struct{}

func (c *ConsoleInitializer) Name() string {
	return "console"
}

func (c *ConsoleInitializer) Priority() int {
	return PriorityConsole // 102 - After JSON
}

func (c *ConsoleInitializer) InitTypes(ctx *TypeContext) error {
	// Create console namespace type with all methods
	optional := func(params ...types.Type) types.Type {
		opt := make([]bool, len(params))
		for i := range opt {
			opt[i] = true
		}
		return types.NewOptionalFunction(params, types.Void, opt)
	}
	data := &types.ArrayType{ElementType: types.Any}
	withData := func(params ...types.Type) types.Type {
		sig := types.SigVariadic(nil, types.Void, data)
		for _, p := range params {
			sig.ParameterTypes = append(sig.ParameterTypes, types.NewUnionType(p, types.Undefined))
			sig.OptionalParams = append(sig.OptionalParams, true)
		}
		return types.NewFunctionType(sig)
	}
	consoleType := types.NewObjectType()
	for _, name := range []string{"log", "error", "warn", "info", "debug", "trace", "group", "groupCollapsed", "dirxml"} {
		consoleType.WithProperty(name, withData())
	}
	for _, name := range []string{"count", "countReset", "time", "timeEnd"} {
		consoleType.WithProperty(name, optional(types.String))
	}
	consoleType.
		WithProperty("timeLog", withData(types.String)).
		WithProperty("assert", withData(types.Boolean)).
		WithProperty("dir", optional(types.Any, types.Any)).
		WithProperty("table", optional(types.Any, &types.ArrayType{ElementType: types.String})).
		WithProperty("clear", optional()).
		WithProperty("groupEnd", optional())

	// Define console namespace in global environment
	return ctx.DefineGlobal("console", consoleType)
}

func (c *ConsoleInitializer) InitRuntime(ctx *RuntimeContext) error {
	vmInstance := ctx.VM

	// Create console object with Object.prototype as its prototype
	consoleObj := vm.NewObject(vmInstance.ObjectPrototype).AsPlainObject()

	// Timer storage for console.time/timeEnd
	timers := make(map[string]time.Time)

	// Helper function to format arguments for console output
	formatArgs := func(args []vm.Value) string {
		if len(args) == 0 {
			return ""
		}

		result := args[0].Inspect()
		for i := 1; i < len(args); i++ {
			result += " " + args[i].Inspect()
		}
		return result
	}

	// Add console methods
	consoleObj.SetOwnNonEnumerable("log", vm.NewNativeFunction(0, true, "log", func(args []vm.Value) (vm.Value, error) {
		output := formatArgs(args)
		fmt.Println(output)
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("error", vm.NewNativeFunction(0, true, "error", func(args []vm.Value) (vm.Value, error) {
		fmt.Fprintln(os.Stderr, formatArgs(args))
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("warn", vm.NewNativeFunction(0, true, "warn", func(args []vm.Value) (vm.Value, error) {
		fmt.Fprintln(os.Stderr, formatArgs(args))
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("info", vm.NewNativeFunction(0, true, "info", func(args []vm.Value) (vm.Value, error) {
		// info's destination (stdout) was already correct - only the
		// non-standard "INFO: " prefix needed to go, matching log's plain
		// formatting (#230's issue body called this out alongside error/warn).
		fmt.Println(formatArgs(args))
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("debug", vm.NewNativeFunction(0, true, "debug", func(args []vm.Value) (vm.Value, error) {
		fmt.Printf("DEBUG: %s\n", formatArgs(args))
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("trace", vm.NewNativeFunction(0, true, "trace", func(args []vm.Value) (vm.Value, error) {
		fmt.Printf("TRACE: %s\n", formatArgs(args))
		// TODO: Add stack trace
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("clear", vm.NewNativeFunction(0, false, "clear", func(args []vm.Value) (vm.Value, error) {
		// TODO: Implement console clear
		fmt.Print("\033[2J\033[H") // ANSI escape sequence to clear screen
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("count", vm.NewNativeFunction(1, false, "count", func(args []vm.Value) (vm.Value, error) {
		label := timerLabel(args)
		// TODO: Implement proper counter tracking
		fmt.Printf("%s: 1\n", label)
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("countReset", vm.NewNativeFunction(1, false, "countReset", func(args []vm.Value) (vm.Value, error) {
		label := timerLabel(args)
		// TODO: Implement proper counter reset
		fmt.Printf("%s: 0\n", label)
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("time", vm.NewNativeFunction(1, false, "time", func(args []vm.Value) (vm.Value, error) {
		label := timerLabel(args)
		timers[label] = time.Now()
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("timeEnd", vm.NewNativeFunction(1, false, "timeEnd", func(args []vm.Value) (vm.Value, error) {
		label := timerLabel(args)
		if startTime, exists := timers[label]; exists {
			elapsed := time.Since(startTime)
			fmt.Printf("%s: %.3fms\n", label, float64(elapsed.Nanoseconds())/1000000.0)
			delete(timers, label)
		} else {
			fmt.Printf("Timer '%s' does not exist\n", label)
		}
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("group", vm.NewNativeFunction(0, true, "group", func(args []vm.Value) (vm.Value, error) {
		fmt.Printf("▼ %s\n", formatArgs(args))
		// TODO: Implement proper grouping
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("groupCollapsed", vm.NewNativeFunction(0, true, "groupCollapsed", func(args []vm.Value) (vm.Value, error) {
		fmt.Printf("▶ %s\n", formatArgs(args))
		// TODO: Implement proper grouping
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("groupEnd", vm.NewNativeFunction(0, false, "groupEnd", func(args []vm.Value) (vm.Value, error) {
		// TODO: Implement proper group ending
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("timeLog", vm.NewNativeFunction(0, true, "timeLog", func(args []vm.Value) (vm.Value, error) {
		label := timerLabel(args)
		startTime, exists := timers[label]
		if !exists {
			fmt.Printf("Timer '%s' does not exist\n", label)
			return vm.Undefined, nil
		}
		line := fmt.Sprintf("%s: %.3fms", label, float64(time.Since(startTime).Nanoseconds())/1000000.0)
		if len(args) > 1 {
			line += " " + formatArgs(args[1:])
		}
		fmt.Println(line)
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("assert", vm.NewNativeFunction(0, true, "assert", func(args []vm.Value) (vm.Value, error) {
		if len(args) > 0 && !args[0].IsFalsey() {
			return vm.Undefined, nil
		}
		message := "Assertion failed"
		if len(args) > 1 {
			message += ": " + formatArgs(args[1:])
		}
		fmt.Fprintln(os.Stderr, message)
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("dir", vm.NewNativeFunction(0, false, "dir", func(args []vm.Value) (vm.Value, error) {
		fmt.Println(formatArgs(args[:min(len(args), 1)])) // the second argument holds options
		return vm.Undefined, nil
	}))

	consoleObj.SetOwnNonEnumerable("dirxml", vm.NewNativeFunction(0, true, "dirxml", func(args []vm.Value) (vm.Value, error) {
		fmt.Println(formatArgs(args))
		return vm.Undefined, nil
	}))

	// TODO: draw the rows; the data is printed as console.log prints it.
	consoleObj.SetOwnNonEnumerable("table", vm.NewNativeFunction(1, false, "table", func(args []vm.Value) (vm.Value, error) {
		fmt.Println(formatArgs(args[:min(len(args), 1)]))
		return vm.Undefined, nil
	}))

	// Register console object as global
	return ctx.DefineGlobal("console", vm.NewValueFromPlainObject(consoleObj))
}

// timerLabel is the label a counter or timer method is called with.
func timerLabel(args []vm.Value) string {
	if len(args) == 0 || args[0].Type() == vm.TypeUndefined {
		return "default"
	}
	return args[0].ToString()
}
