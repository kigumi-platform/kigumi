package main

// aliases are other names of commands: short ones for the long, and the
// plurals. A command is named in the singular, after the thing it is about.
// Scripts and docs use the full names.
var aliases = map[string]string{
	"eol": "end-of-life",
	"ev":  "event",
	"pl":  "plugin",
	"sc":  "scorecard",
	"sec": "security",
	"wf":  "workflow",

	"events":     "event",
	"plugins":    "plugin",
	"scorecards": "scorecard",
	"workflows":  "workflow",
}

// unalias answers args with the command's full name first.
func unalias(args []string) []string {
	if len(args) == 0 || aliases[args[0]] == "" {
		return args
	}
	return append([]string{aliases[args[0]]}, args[1:]...)
}
