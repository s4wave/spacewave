//go:build !js

package git_cli

import (
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// optionArg is how an option takes a value.
type optionArg int

const (
	// noArg options take no value.
	noArg optionArg = iota
	// needsArg options take a value, attached or as the next argument.
	needsArg
	// mayArg options take a value only when it is attached.
	mayArg
)

// options maps the spellings of each option of a command, separated by spaces,
// to how it takes a value. The last spelling is its name in the parsed result.
type options map[string]optionArg

// option is one parsed option.
type option struct {
	// name is the last spelling of the option.
	name string
	// value is the value of the option, if it has one.
	value string
}

// arguments are the parsed arguments of a command.
type arguments struct {
	// options are the options in the order given.
	options []option
	// args are the arguments before "--" that are not options.
	args []string
	// paths are the arguments after "--".
	paths []string
	// dashes is set when the arguments contain "--".
	dashes bool
}

// has reports whether the option name was given.
func (a *arguments) has(name string) bool {
	for _, opt := range a.options {
		if opt.name == name {
			return true
		}
	}
	return false
}

// last returns the last value given for the option name.
func (a *arguments) last(name string) (string, bool) {
	for _, v := range slices.Backward(a.options) {
		if v.name == name {
			return v.value, true
		}
	}
	return "", false
}

// parse splits args into options and other arguments. An option it does not
// know is an unsupportedError, so the caller can hand the command to Git.
func (o options) parse(args []string) (*arguments, error) {
	// Index the options by spelling.
	names := make(map[string]option)
	kinds := make(map[string]optionArg)
	for spellings, kind := range o {
		all := strings.Fields(spellings)
		for _, spelling := range all {
			names[spelling] = option{name: all[len(all)-1]}
			kinds[spelling] = kind
		}
	}

	// Read the arguments in order.
	out := &arguments{}
	for i := 0; i < len(args); i++ {
		// Collect what is not an option.
		arg := args[i]
		if arg == "--" {
			out.dashes = true
			out.paths = args[i+1:]
			return out, nil
		}
		if len(arg) < 2 || arg[0] != '-' {
			out.args = append(out.args, arg)
			continue
		}

		// Read a long option with an attached or separate value.
		if strings.HasPrefix(arg, "--") {
			spelling, value, attached := strings.Cut(arg, "=")
			opt, ok := names[spelling]
			if !ok || attached && kinds[spelling] == noArg {
				return nil, unsupportedError(arg)
			}
			if kinds[spelling] == needsArg && !attached {
				if i++; i == len(args) {
					return nil, errors.Errorf("option `%s' requires a value", strings.TrimLeft(spelling, "-"))
				}
				value = args[i]
			}
			out.options = append(out.options, option{name: opt.name, value: value})
			continue
		}

		// Read a group of short options. One that takes a value ends it.
		for rest := arg[1:]; rest != ""; {
			spelling := "-" + rest[:1]
			rest = rest[1:]
			opt, ok := names[spelling]
			if !ok {
				return nil, unsupportedError(arg)
			}
			if kinds[spelling] != noArg {
				opt.value, rest = rest, ""
			}
			if kinds[spelling] == needsArg && opt.value == "" {
				if i++; i == len(args) {
					return nil, errors.Errorf("switch `%s' requires a value", spelling[1:])
				}
				opt.value = args[i]
			}
			out.options = append(out.options, opt)
		}
	}
	return out, nil
}
