//go:build !goscript

package function_run

import (
	"bytes"
	"context"
	_ "embed"
	"strings"

	"github.com/aperturerobotics/fastjson"
	"github.com/aperturerobotics/isojs/engine"
	"github.com/aperturerobotics/isojs/vm"
	"github.com/pkg/errors"
	s4wave_function "github.com/s4wave/spacewave/sdk/function"
)

// Harness is the module that runs a PureFunction. The browser runner
// evaluates the same text.
//
//go:embed harness.js
var Harness string

// InputPlaceholder is the token in Harness that a runner replaces with the
// input in protobuf JSON form.
const InputPlaceholder = "__PURE_FUNCTION_INPUT__"

// harnessName is the module name of the harness.
const harnessName = "/harness.js"

// stepsPerInterruptCheck maps one QuickJS interrupt check (~10,000 VM ops) to
// IsoJS VM steps.
const stepsPerInterruptCheck uint64 = 10_000

// Runner runs PureFunctions, each in a fresh pure-Go IsoJS session, so one run
// cannot change the next and every run spends its budget from the start.
type Runner struct{}

// NewRunner returns a runner that evaluates function modules in fresh IsoJS
// sessions.
func NewRunner() *Runner {
	return &Runner{}
}

// RunJSON runs fn on the protobuf JSON input and returns its output as JSON.
func (r *Runner) RunJSON(ctx context.Context, fn *s4wave_function.PureFunction, input []byte) ([]byte, error) {
	// Check the function and its input.
	if err := fn.Validate(); err != nil {
		return nil, err
	}
	if fastjson.ValidateBytes(input) != nil {
		return nil, errors.New("the input is not JSON")
	}

	// Compute the run's memory and step budgets and prepare the harness source.
	budget := fn.GetBudget()
	memLimit := uint64(budget.GetMemoryLimit())
	maxSteps := uint64(budget.GetInterruptLimit()) * stepsPerInterruptCheck
	harness := strings.Replace(Harness, InputPlaceholder, string(input), 1)
	moduleSrc := fn.GetModule()

	// Start a fresh isolated IsoJS session with a two-module virtual resolver.
	var stdout, stderr bytes.Buffer
	sess := engine.NewSessionWithConfig(engine.SessionConfig{
		Stdout:           &stdout,
		Stderr:           &stderr,
		DefineGlobalThis: true,
		Limits: vm.Limits{
			MaxHeapBytes:              &memLimit,
			MaxSteps:                  &maxSteps,
			AllowCircular:             true,
			AllowFunctionConstructors: true,
		},
		ModuleResolver: func(_, specifier string) (engine.ModuleSource, error) {
			switch specifier {
			case harnessName:
				return engine.ModuleSource{ID: harnessName, Source: harness}, nil
			case s4wave_function.ModuleName:
				return engine.ModuleSource{ID: s4wave_function.ModuleName, Source: moduleSrc}, nil
			default:
				return engine.ModuleSource{}, errors.Errorf("imports are not allowed: %q", specifier)
			}
		},
	})
	defer sess.Interrupt()

	// Clear ambient host-like globals and provide print for the harness result line.
	sess.SetGlobal("require", vm.UndefValue())
	sess.SetGlobal("Buffer", vm.UndefValue())
	v := sess.VM()
	printFn := sess.RegisterNative("__pure_function_print", func(m *vm.Vm, _ vm.Value, args []vm.Value) vm.Res {
		if len(args) > 0 {
			s, err := m.ToString(args[0])
			if err != nil {
				return vm.ErrRes(m.ErrorValue(err))
			}
			stdout.WriteString(s)
		}
		stdout.WriteByte('\n')
		return vm.Ok(vm.UndefValue())
	})
	sess.SetGlobal("print", printFn)

	// Evaluate the harness module and map cancellation or budget exhaustion.
	_, runErr := sess.ImportModule(ctx, harnessName)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if fatal := v.Fatal; fatal != nil {
		switch fatal.Kind {
		case vm.DiagnosticStepExceeded:
			return nil, ErrInstructionBudget
		case vm.DiagnosticMemoryLimitExceeded:
			return nil, ErrMemoryBudget
		}
	}
	return parseResult(stdout.Bytes(), stderr.String(), runErr)
}

// parseResult reads the harness's last stdout line.
func parseResult(stdout []byte, stderr string, runErr error) ([]byte, error) {
	// A run that printed nothing failed in the harness itself.
	line := bytes.TrimSpace(stdout)
	if i := bytes.LastIndexByte(line, '\n'); i >= 0 {
		line = line[i+1:]
	}
	if len(line) == 0 {
		if strings.Contains(stderr, "out of memory") {
			return nil, ErrMemoryBudget
		}
		if runErr == nil {
			runErr = errors.New("the function returned no result")
		}
		return nil, errors.Wrap(runErr, strings.TrimSpace(stderr))
	}

	// Decode the result line: output is the function's output in protobuf
	// JSON form, or error is the string form of what it threw, with
	// outOfMemory set when that was the heap limit.
	var p fastjson.Parser
	res, err := p.ParseBytes(line)
	if err != nil {
		return nil, errors.Wrap(err, "decode result")
	}
	if res.GetBool("outOfMemory") {
		return nil, ErrMemoryBudget
	}
	if msg := res.GetStringBytes("error"); len(msg) != 0 {
		return nil, &FunctionError{Message: string(msg)}
	}
	output := res.Get("output")
	if output == nil {
		return nil, errors.New("the function returned no output")
	}
	return output.MarshalTo(nil), nil
}
