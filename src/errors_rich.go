// Package esql – errors_rich.go
// Expands the hint-rules table and adds variable "did you mean?" suggestions.
//
// This file registers additional hint rules (appended to hintRules at init time)
// and provides SuggestVarName for typo recovery in the parser.

package esql

import (
	"fmt"
	"regexp"
	"strings"
)

func init() {
	hintRules = append(hintRules, extraHintRules...)
}

// extraHintRules is the extended hint table added beyond the base rules.
var extraHintRules = []hintRule{
	// ---- Set / variable -------------------------------------------------------
	{
		regexp.MustCompile(`expected value.*got EOF`),
		"The statement is incomplete — you may have forgotten to finish the expression.",
		"set x as number to 42",
	},
	{
		regexp.MustCompile(`bad number`),
		"Numbers must be plain digits, optionally with a decimal point: 42, 3.14, 0.5",
		"set price as number to 9.99",
	},
	{
		regexp.MustCompile(`expected '(number|text|bool|list|map|int|float)' type`),
		"The valid type names are: number, text, bool, list, map, int, float.",
		"set count as number to 0",
	},

	// ---- Print / output -------------------------------------------------------
	{
		regexp.MustCompile(`expected string or identifier after 'print'`),
		"print takes a quoted string or a variable name.\n  print \"hello\"  or  print myVar",
		"print \"Hello, World!\"",
	},

	// ---- If / conditions ------------------------------------------------------
	{
		regexp.MustCompile(`expected 'is'`),
		"Conditions use 'is' as the comparison verb:\n  if x is greater than 5 then",
		"if score is greater than 90 then\n    print \"excellent\"\nend",
	},
	{
		regexp.MustCompile(`expected '(greater|less|equal|not)'`),
		"Comparison keywords: greater than, less than, equal to, not equal to.",
		"if age is greater than 18 then",
	},
	{
		regexp.MustCompile(`expected 'than'`),
		"Use 'greater than' or 'less than' (both words are required).",
		"if x is greater than 10 then",
	},

	// ---- Match ----------------------------------------------------------------
	{
		regexp.MustCompile(`expected 'when'`),
		"A match block needs at least one 'when' clause:\n  match var\n  when \"value\" then\n    ...\n  end",
		"match status\nwhen \"active\" then\n    print \"running\"\nend",
	},

	// ---- Loops ----------------------------------------------------------------
	{
		regexp.MustCompile(`expected number after 'top'`),
		"'top N' requires an integer: show top 10 all rows from \"data.csv\"",
		"show top 5 all rows from \"employees.csv\"",
	},
	{
		regexp.MustCompile(`expected 'times'`),
		"'repeat' needs the word 'times': repeat 3 times do ... end",
		"repeat 10 times do\n    print \"loop\"\nend",
	},

	// ---- Tasks ----------------------------------------------------------------
	{
		regexp.MustCompile(`expected parameter name`),
		"Parameter names must be plain identifiers (letters and underscores only).",
		"define task greet expects name do\n    print \"Hello, {name}\"\nend",
	},
	{
		regexp.MustCompile(`expected return type`),
		"Return types come after 'returns': define task add expects a and b returns number do",
		"define task square expects n returns number do\n    return n multiplied by n\nend",
	},
	{
		regexp.MustCompile(`undefined task`),
		"Make sure the task is defined before it is called, or imported from another file.",
		"define task greet do\n    print \"hello\"\nend\nrun task greet",
	},

	// ---- File operations -------------------------------------------------------
	{
		regexp.MustCompile(`expected string.*path`),
		"File paths must be quoted strings: copy \"src.txt\" to \"dst.txt\"",
		"copy \"source.txt\" to \"backup/source.txt\"",
	},
	{
		regexp.MustCompile(`no C compiler found`),
		"Install GCC: sudo apt install gcc  (Linux) or winget install GnuWin32.GCC  (Windows)",
		"",
	},
	{
		regexp.MustCompile(`nasm not found`),
		"Install NASM: sudo apt install nasm  (Linux) or https://nasm.us (Windows)",
		"",
	},
	{
		regexp.MustCompile(`rustc not found`),
		"Install Rust from https://rustup.rs then run: rustup default stable",
		"",
	},

	// ---- Imports / modules ----------------------------------------------------
	{
		regexp.MustCompile(`import.*not found|cannot read.*esql`),
		"Check that the imported file exists and the path is relative to the importing file.",
		"import \"utils.esql\"",
	},
	{
		regexp.MustCompile(`circular import`),
		"File A imports B which imports A — break the cycle by extracting shared code to a third file.",
		"",
	},

	// ---- Try/catch ------------------------------------------------------------
	{
		regexp.MustCompile(`expected 'catch'`),
		"A 'try' block must be followed by 'catch errVar': try ... catch err ... end",
		"try\n    fetch \"https://example.com\" into result\ncatch err\n    print \"failed: {err}\"\nend",
	},

	// ---- Regex ----------------------------------------------------------------
	{
		regexp.MustCompile(`expected 'pattern' after 'matches'`),
		"Regex tests use: if varname matches pattern \"regex\" then",
		"if email matches pattern \"^[a-z]+@\" then",
	},

	// ---- Assert ---------------------------------------------------------------
	{
		regexp.MustCompile(`\[ASSERT FAIL\]`),
		"An assertion failed at runtime. Check the logic of the condition in your assert statement.",
		"assert score is greater than 0 with \"score must be positive\"",
	},

	// ---- Generic syntax -------------------------------------------------------
	{
		regexp.MustCompile(`expected '(IDENT|identifier)'`),
		"An identifier (variable or task name) was expected here. Names use only letters, digits and underscores.",
		"set myVariable as number to 0",
	},
	{
		regexp.MustCompile(`expected string or number`),
		"A value (quoted string or numeric literal) was expected here.",
		"print \"Hello\"   # or   set x as number to 42",
	},
}

// -----------------------------------------------------------------------
// Variable "did you mean?" suggestions
// -----------------------------------------------------------------------

// SuggestVarName returns the variable name from knownVars that is closest
// (by Levenshtein distance ≤ 2) to typo, or "" if no close match.
func SuggestVarName(typo string, knownVars []string) string {
	typo = strings.ToLower(typo)
	best, bestDist := "", 3
	for _, v := range knownVars {
		d := levenshtein(typo, strings.ToLower(v))
		if d < bestDist {
			best, bestDist = v, d
		}
	}
	return best
}

// -----------------------------------------------------------------------
// Rich parse-error builder
// -----------------------------------------------------------------------

// RichError builds a multi-line error message in Rust style:
//
//	error[E]: <message>
//	  --> file.esql:3:5
//	   |
//	 3 |     set foor as number to 0
//	   |         ^^^^ did you mean 'foo'?
//	   = hint: <hint text>
//	   = example: <example>
func RichError(file, msg string, line, col int, src string, hint, example string) string {
	var sb strings.Builder
	colourErr := colour.red(colour.bold("error"))
	sb.WriteString(fmt.Sprintf("%s: %s\n", colourErr, msg))
	if file != "" && line > 0 {
		sb.WriteString(fmt.Sprintf("  --> %s:%d:%d\n", file, line, col))
		sb.WriteString("   |\n")
		// Show the source line
		srcLines := strings.Split(src, "\n")
		if line-1 < len(srcLines) {
			srcLine := srcLines[line-1]
			sb.WriteString(fmt.Sprintf("%3d | %s\n", line, srcLine))
			// Caret
			caretPad := strings.Repeat(" ", col-1)
			sb.WriteString(fmt.Sprintf("    | %s%s\n", caretPad, colour.red("^")))
		}
		sb.WriteString("   |\n")
	}
	if hint != "" {
		sb.WriteString(fmt.Sprintf("   %s %s\n", colour.cyan("= hint:"), hint))
	}
	if example != "" {
		sb.WriteString(fmt.Sprintf("   %s\n", colour.dim("= example:")))
		for _, el := range strings.Split(example, "\n") {
			sb.WriteString(fmt.Sprintf("     %s\n", colour.dim(el)))
		}
	}
	return sb.String()
}

// ParseErrorRich returns a rich-formatted parse error string.
// If src is empty or mode < ModeBeginner, falls back to plain formatting.
func ParseErrorRich(file, msg string, line, col int, src string, mode CompileMode) string {
	if mode < ModeBeginner || src == "" {
		return fmt.Sprintf("%s:%d:%d: %s\n", file, line, col, msg)
	}
	hint, example := HintForMessage(msg)
	return RichError(file, msg, line, col, src, hint, example)
}
