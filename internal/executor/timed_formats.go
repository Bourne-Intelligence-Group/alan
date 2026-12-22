package executor

// Timed formats 162-165 (ALN-146; alan-research phase5b/02-production-design).
// Each is an admission-order format of the ordinary line that also retains
// timed waits, their firings and the clock readings that justify them
// (timers.go). Create chooses one exactly when a provisioned program has
// TimedSemanticVersion. No other line has a timed form, and nothing migrates
// into or out of these numbers.

import "fmt"

// Timed formats, registered in docs/releases/format-registry.md and in
// alan-research's registry.
const (
	ordinaryTimedSchema               = 162
	ordinaryTimedConflictSchema       = 163
	scopedOrdinaryTimedSchema         = 164
	scopedOrdinaryTimedConflictSchema = 165
)

// The assigned block is 162-165; keep every number inside it.
const _ = uint(ordinaryTimedSchema - 162)
const _ = uint(165 - scopedOrdinaryTimedConflictSchema)

// timedTwins maps each timed format to its admission-order twin.
var timedTwins = map[int]int{
	ordinaryTimedSchema:               ordinaryOrderedSchema,
	ordinaryTimedConflictSchema:       ordinaryOrderedConflictSchema,
	scopedOrdinaryTimedSchema:         scopedOrdinaryOrderedSchema,
	scopedOrdinaryTimedConflictSchema: scopedOrdinaryOrderedConflictSchema,
}

// addTimedLines derives the timed lines from their twins. The init function
// in segments.go calls it once the twins exist.
func addTimedLines() {
	for n, twin := range timedTwins {
		line := admissionLines[twin]
		promoted := 0
		if line.promoted != 0 {
			promoted = timedFormatFor(line.promoted)
		}
		admissionLines[n] = admissionLine{lineageWith(line.lineage, "/timers-v1"), line.body, promoted}
	}
}

// timedFormatFor maps an admission-order format to its timed twin, or 0.
func timedFormatFor(ordered int) int {
	for n, twin := range timedTwins {
		if twin == ordered {
			return n
		}
	}
	return 0
}

// hasTimers reports whether a stored number retains timed waits.
func hasTimers(physical int) bool {
	_, ok := timedTwins[physical]
	return ok
}

// timedPrograms reports whether a provision holds a program that needs a
// timed store.
func timedPrograms(p Provision) bool {
	for _, a := range p.Programs {
		if a.Semantics == TimedSemanticVersion {
			return true
		}
	}
	return false
}

// checkTimedProgram refuses a program with timed waits in a store that cannot
// retain them.
func checkTimedProgram(semantics string, physical int) error {
	if semantics == TimedSemanticVersion && !hasTimers(physical) {
		return fmt.Errorf("a program with timed waits needs a timed store, and format %d is not one: %w", physical, ErrVersion)
	}
	return nil
}

// timedTables are the tables only timed formats have.
var timedTables = []string{"timed_waits", "observation_readings"}

const timedSchema = `
CREATE TABLE timed_waits(subject TEXT NOT NULL, generation INTEGER NOT NULL, sequence INTEGER NOT NULL, reading INTEGER NOT NULL, deadline INTEGER NOT NULL CHECK(deadline>=reading), PRIMARY KEY(subject,generation,sequence), FOREIGN KEY(subject,generation,sequence) REFERENCES history(subject,generation,sequence));
CREATE TABLE observation_readings(observation_id TEXT PRIMARY KEY REFERENCES observations(id), reading INTEGER NOT NULL);
`
