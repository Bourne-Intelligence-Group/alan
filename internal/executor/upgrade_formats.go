package executor

// Upgrade formats 166-169 (ALN-151; alan-research
// phase5a/04-production-design). Each is an admission-order format of the
// ordinary line in which an open run can move to another version of its
// program (upgrade.go). Create chooses one exactly when Provision.Upgrades is
// set. No other line has an upgrade form, and nothing migrates into or out of
// these numbers.

import (
	"context"
	"fmt"
)

// Upgrade formats, registered in docs/releases/format-registry.md and in
// alan-research's registry.
const (
	ordinaryUpgradeSchema               = 166
	ordinaryUpgradeConflictSchema       = 167
	scopedOrdinaryUpgradeSchema         = 168
	scopedOrdinaryUpgradeConflictSchema = 169
)

// The assigned block is 166-169; keep every number inside it.
const _ = uint(ordinaryUpgradeSchema - 166)
const _ = uint(169 - scopedOrdinaryUpgradeConflictSchema)

// upgradeTwins maps each upgrade format to its admission-order twin.
var upgradeTwins = map[int]int{
	ordinaryUpgradeSchema:               ordinaryOrderedSchema,
	ordinaryUpgradeConflictSchema:       ordinaryOrderedConflictSchema,
	scopedOrdinaryUpgradeSchema:         scopedOrdinaryOrderedSchema,
	scopedOrdinaryUpgradeConflictSchema: scopedOrdinaryOrderedConflictSchema,
}

// addUpgradeLines derives the upgrade lines from their twins. The init
// function in segments.go calls it once the twins exist.
func addUpgradeLines() {
	for n, twin := range upgradeTwins {
		line := admissionLines[twin]
		promoted := 0
		if line.promoted != 0 {
			promoted = upgradeFormatFor(line.promoted)
		}
		admissionLines[n] = admissionLine{lineageWith(line.lineage, "/upgrades-v1"), line.body, promoted}
	}
}

// upgradeFormatFor maps an admission-order format to its upgrade twin, or 0.
func upgradeFormatFor(ordered int) int {
	for n, twin := range upgradeTwins {
		if twin == ordered {
			return n
		}
	}
	return 0
}

// hasUpgrades reports whether a stored number retains run transitions.
func hasUpgrades(physical int) bool {
	_, ok := upgradeTwins[physical]
	return ok
}

// upgradeStore reports whether q's store retains run transitions.
func upgradeStore(ctx context.Context, q queryer) (bool, error) {
	physical, err := physicalSchemaNumber(ctx, q)
	return hasUpgrades(physical), err
}

// upgradeCreationFormat picks the format for Provision.Upgrades. ordered is
// the format Create would make without it.
func upgradeCreationFormat(ordered int) (int, error) {
	if version := upgradeFormatFor(ordered); version != 0 {
		return version, nil
	}
	return 0, fmt.Errorf("agent upgrades need a store without composition, reconciliation, release, peer settlement, a protocol or timed waits, with an admission log and list segments: %w", ErrVersion)
}

// upgradeTables are the tables only upgrade formats have.
var upgradeTables = []string{"run_transitions"}

// A transition follows the commit at sequence `after` and precedes the next
// one. Several at one place are ordered by ordinal. successor is the state the
// run continues from.
const upgradeSchema = `
CREATE TABLE run_transitions(subject TEXT NOT NULL, generation INTEGER NOT NULL, after INTEGER NOT NULL CHECK(after>=0), ordinal INTEGER NOT NULL CHECK(ordinal>=0), from_program TEXT NOT NULL REFERENCES programs(id), to_program TEXT NOT NULL REFERENCES programs(id), epoch INTEGER NOT NULL CHECK(epoch>0), carried BLOB NOT NULL, guard TEXT NOT NULL, successor BLOB NOT NULL, PRIMARY KEY(subject,generation,after,ordinal), FOREIGN KEY(subject,generation) REFERENCES runs(subject,generation));
`
