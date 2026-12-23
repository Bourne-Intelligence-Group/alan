package executor

// Timed formats 162-165 (ALN-146; alan-research phase5b/02-production-design).
// Each is an admission-order format of the ordinary line that also retains
// timed waits, their firings and the clock readings that justify them
// (timers.go). Create chooses one exactly when a provisioned program has
// TimedSemanticVersion. No other line has a timed form, and nothing migrates
// into or out of these numbers.
//
// Call-deadline formats 170-173 (ALN-154; alan-research
// phase5b/03-call-deadlines-design) do the same for the release line, and also
// let a wait for an adapter call have a deadline (call_timers.go). Create
// chooses one when a program has CallTimerSemanticVersion, and for any timed
// program with Provision.UnknownRelease.

import (
	"fmt"
	"slices"
)

// Timed formats, registered in docs/releases/format-registry.md and in
// alan-research's registry.
const (
	ordinaryTimedSchema               = 162
	ordinaryTimedConflictSchema       = 163
	scopedOrdinaryTimedSchema         = 164
	scopedOrdinaryTimedConflictSchema = 165

	callTimerSchema               = 170
	callTimerConflictSchema       = 171
	scopedCallTimerSchema         = 172
	scopedCallTimerConflictSchema = 173
)

// The assigned blocks are 162-165 and 170-173; keep every number inside them.
const _ = uint(ordinaryTimedSchema - 162)
const _ = uint(165 - scopedOrdinaryTimedConflictSchema)
const _ = uint(callTimerSchema - 170)
const _ = uint(173 - scopedCallTimerConflictSchema)

// timedTwins maps each timed format to its admission-order twin.
var timedTwins = map[int]int{
	ordinaryTimedSchema:               ordinaryOrderedSchema,
	ordinaryTimedConflictSchema:       ordinaryOrderedConflictSchema,
	scopedOrdinaryTimedSchema:         scopedOrdinaryOrderedSchema,
	scopedOrdinaryTimedConflictSchema: scopedOrdinaryOrderedConflictSchema,

	callTimerSchema:               releaseOrderedSchema,
	callTimerConflictSchema:       releaseOrderedConflictSchema,
	scopedCallTimerSchema:         scopedReleaseOrderedSchema,
	scopedCallTimerConflictSchema: scopedReleaseOrderedConflictSchema,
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
		if !isSettlementLogFormat(twin) {
			admissionLines[n] = admissionLine{lineageWith(line.lineage, "/timers-v1"), line.body, promoted}
			continue
		}
		line = admissionLine{lineageWith(line.lineage, "/call-timers-v1"), line.body, promoted}
		admissionLines[n] = line
		settlementLines[n] = settlementLine{admissionLine: line, release: true}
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

// hasCallTimers reports whether a stored number also lets an adapter call's
// wait have a deadline.
func hasCallTimers(physical int) bool {
	return hasTimers(physical) && isSettlementLogFormat(physical)
}

// timedSemantics reports whether a semantics string includes the timed waits
// of TimedSemanticVersion.
func timedSemantics(s string) bool {
	return s == TimedSemanticVersion || s == CallTimerSemanticVersion
}

// timedPrograms reports whether a provision holds a program that needs a
// timed store, and whether one needs deadlines on calls.
func timedPrograms(p Provision) (timed, calls bool) {
	for _, a := range p.Programs {
		timed = timed || timedSemantics(a.Semantics)
		calls = calls || a.Semantics == CallTimerSemanticVersion
	}
	return timed, calls
}

// checkTimedProgram refuses a program with timed waits in a store that cannot
// retain them.
func checkTimedProgram(semantics string, physical int) error {
	if timedSemantics(semantics) && !hasTimers(physical) || semantics == CallTimerSemanticVersion && !hasCallTimers(physical) {
		return fmt.Errorf("a program with timed waits needs a timed store, and format %d cannot retain them: %w", physical, ErrVersion)
	}
	return nil
}

// timedTables are the tables only timed formats have, and callTimerTables
// those only call-deadline formats have.
var (
	timedTables     = []string{"timed_waits", "observation_readings"}
	callTimerTables = []string{"call_waits", "gate_readings", "withdrawn_calls"}
)

// timedTablesOf lists the tables that a stored number has for its timers.
func timedTablesOf(physical int) []string {
	switch {
	case hasCallTimers(physical):
		return slices.Concat(timedTables, callTimerTables)
	case hasTimers(physical):
		return timedTables
	}
	return nil
}

const timedSchema = `
CREATE TABLE timed_waits(subject TEXT NOT NULL, generation INTEGER NOT NULL, sequence INTEGER NOT NULL, reading INTEGER NOT NULL, deadline INTEGER NOT NULL CHECK(deadline>=reading), PRIMARY KEY(subject,generation,sequence), FOREIGN KEY(subject,generation,sequence) REFERENCES history(subject,generation,sequence));
CREATE TABLE observation_readings(observation_id TEXT PRIMARY KEY REFERENCES observations(id), reading INTEGER NOT NULL);
`

// call_waits names the call that a timed wait is for. It has no foreign key to
// intents: one commit can request a call and reach its wait, and Replay checks
// the name against the run's own state.
const callTimerSchemaDDL = `
CREATE TABLE call_waits(subject TEXT NOT NULL, generation INTEGER NOT NULL, sequence INTEGER NOT NULL, call TEXT NOT NULL, PRIMARY KEY(subject,generation,sequence), FOREIGN KEY(subject,generation,sequence) REFERENCES timed_waits(subject,generation,sequence));
CREATE TABLE gate_readings(intent_id TEXT PRIMARY KEY REFERENCES dispatch_gates(intent_id), reading INTEGER NOT NULL);
CREATE TABLE withdrawn_calls(intent_id TEXT PRIMARY KEY REFERENCES intents(id), subject TEXT NOT NULL, generation INTEGER NOT NULL, sequence INTEGER NOT NULL, observation_id TEXT NOT NULL UNIQUE REFERENCES observations(id), FOREIGN KEY(subject,generation,sequence) REFERENCES call_waits(subject,generation,sequence));
`
