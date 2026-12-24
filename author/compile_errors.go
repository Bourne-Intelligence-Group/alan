package author

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Where a step was written, for Compile's errors only. It is not part of the
// compiled program, so moving a line of code does not change an identity.

const modulePath = "github.com/Bourne-Intelligence-Group/alan"

// written records the callers of the function that built s.
func written(s Step) Step {
	var pcs [24]uintptr
	n := goruntime.Callers(3, pcs[:])
	s.callers = slices.Clone(pcs[:n])
	return s
}

// sourceOf is the file and line that built a step, outside the packages that
// build steps for others, or "".
func sourceOf(callers []uintptr) string {
	if len(callers) == 0 {
		return ""
	}
	frames := goruntime.CallersFrames(callers)
	for {
		f, more := frames.Next()
		builder := strings.HasPrefix(f.Function, modulePath+"/author.") || strings.HasPrefix(f.Function, modulePath+"/compose.")
		if f.File != "" && (!builder || strings.HasSuffix(f.File, "_test.go")) {
			// The directory and file are enough to find the line, and say
			// nothing about the machine that built the program.
			return filepath.Base(filepath.Dir(f.File)) + "/" + filepath.Base(f.File) + ":" + strconv.Itoa(f.Line)
		}
		if !more {
			return ""
		}
	}
}

// sourceError adds to an error the place where its step was written.
type sourceError struct {
	err    error
	source string
}

func (e *sourceError) Error() string { return e.err.Error() + " (step written at " + e.source + ")" }
func (e *sourceError) Unwrap() error { return e.err }

func withSource(err error, callers []uintptr) error {
	var located *sourceError
	if err == nil || errors.As(err, &located) {
		return err
	}
	if source := sourceOf(callers); source != "" {
		return &sourceError{err, source}
	}
	return err
}

// fieldsDiffer says which fields of a record a step leaves out or invents.
func fieldsDiffer[V any](want schema.Record, got map[string]V) string {
	var parts, missing, unknown []string
	for _, name := range keys(want) {
		if _, ok := got[name]; !ok {
			missing = append(missing, name)
		}
	}
	for _, name := range keys(got) {
		if _, ok := want[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(missing) > 0 {
		parts = append(parts, "missing "+quoted(missing))
	}
	if len(unknown) > 0 {
		parts = append(parts, "not declared "+quoted(unknown))
	}
	return strings.Join(parts, "; ") + ". Give exactly the declared fields: " + orNone(keys(want))
}

func orNone(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	return quoted(names)
}

// undeclared explains a name that the definition does not declare.
func undeclared(name string, declared []string) string {
	if near := nearest(name, declared); near != "" {
		return fmt.Sprintf("did you mean %q? Declared: %s", near, quoted(declared))
	}
	return "declared: " + orNone(declared)
}

// nearest is the declared name that a misspelled one probably means, or "".
func nearest(name string, declared []string) string {
	best, distance := "", max(1, len(name)/3)+1
	for _, d := range declared {
		if n := editDistance(name, d); n < distance {
			best, distance = d, n
		}
	}
	return best
}

// editDistance counts insertions, deletions, replacements and swaps of
// neighbors, in bytes. Long names are not compared.
func editDistance(a, b string) int {
	if len(a) > 64 || len(b) > 64 {
		return 64
	}
	var rows [3][65]int
	for j := range len(b) + 1 {
		rows[1][j] = j
	}
	for i := 1; i <= len(a); i++ {
		rows[2][0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			n := min(rows[1][j]+1, rows[2][j-1]+1, rows[1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				n = min(n, rows[0][j-2]+1)
			}
			rows[2][j] = n
		}
		rows[0], rows[1] = rows[1], rows[2]
	}
	return rows[1][len(b)]
}

// kindText names a compiler type for people.
func kindText(kind string) string {
	switch {
	case strings.HasPrefix(kind, "request:"):
		return "request identity"
	case strings.HasPrefix(kind, "list:"):
		return "list"
	}
	return kind
}

// unavailable explains a variable that has no value at an instruction.
func (c *compiler) unavailable(name string) string {
	known := map[string]bool{}
	for input := range c.program.Author.Inputs.Record {
		known[input] = true
	}
	for _, in := range c.program.Code {
		if in.Dst != "" {
			known[in.Dst] = true
		}
		for _, dst := range in.Bind {
			known[dst] = true
		}
		if in.Op == "emit" {
			for dst := range in.Updates {
				known[dst] = true
			}
		}
	}
	if known[name] {
		return "some path reaches this step without setting it. Set it on every path, or give it a starting value in Values"
	}
	if near := nearest(name, slices.Sorted(maps.Keys(known))); near != "" {
		return fmt.Sprintf("no input or step sets it; did you mean %q?", near)
	}
	return "no input or step sets it. Declare it in Inputs or Values, or bind it in an earlier step"
}

// tooWide explains why a variable's text may not fit a field.
func tooWide(b stringBounds, want schema.Field) string {
	longest, open := 0, false
	var extra []string
	for _, f := range b {
		longest = max(longest, f.MaxBytes)
		open = open || len(f.Enum) == 0
		for _, v := range f.Enum {
			if want.Validate(schema.Text(v)) != nil {
				extra = append(extra, v)
			}
		}
	}
	slices.Sort(extra)
	extra = slices.Compact(extra)
	switch {
	case len(want.Enum) > 0 && len(extra) > 0:
		return fmt.Sprintf("the value can be %s, and the field allows only %s", quotedSome(extra), quotedSome(want.Enum))
	case len(want.Enum) > 0:
		return fmt.Sprintf("the value can be any text, and the field allows only %s. Compare it with each allowed value first, or declare the same Enum at its source", quotedSome(want.Enum))
	case open && longest > want.MaxBytes:
		return fmt.Sprintf("the value can have %d bytes, and the field holds %d. Raise the field's MaxBytes, or lower it where the value comes from", longest, want.MaxBytes)
	}
	return fmt.Sprintf("the value can be %s, which does not fit in %d bytes", quotedSome(extra), want.MaxBytes)
}

func quoted(values []string) string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = strconv.Quote(v)
	}
	return strings.Join(out, ", ")
}

// quotedSome quotes a few short values, so that a message stays readable.
func quotedSome(values []string) string {
	var out []string
	for i, v := range values {
		if i == 5 {
			return strings.Join(out, ", ") + fmt.Sprintf(" and %d more", len(values)-i)
		}
		if len(v) > 40 {
			out = append(out, fmt.Sprintf("a text of %d bytes", len(v)))
			continue
		}
		out = append(out, strconv.Quote(v))
	}
	return strings.Join(out, ", ")
}

// mismatchHint helps with a comparison of two types.
func mismatchHint(in executor.Instruction, a, b string) string {
	for _, o := range []executor.Operand{in.A, in.B} {
		if o.Literal != nil && o.Literal.Kind == "string" && (a == "bool" || b == "bool") {
			return ". Compare a bool with Boolean(true) or Boolean(false)"
		}
	}
	return ". IfEqual compares two values of one type"
}

// notItsRequest explains an await on something else than its own request.
func notItsRequest(name, kind string) string {
	if other, ok := strings.CutPrefix(kind, "request:"); ok {
		return fmt.Sprintf("%q holds the request for %q", name, other)
	}
	return fmt.Sprintf("%q has type %s, not request identity", name, kindText(kind))
}
