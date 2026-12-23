package runtime

import (
	"context"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
)

// ErrUpgradeRefused means Store.UpgradeRun refused an upgrade. The error is an
// *UpgradeRefusal, which names the reason. Nothing changed.
var ErrUpgradeRefused = executor.ErrUpgradeRefused

// UpgradeRefusal says why an upgrade was refused. Reason is one of the Upgrade
// constants, and Detail explains it for people. It matches ErrUpgradeRefused.
type UpgradeRefusal = executor.UpgradeRefusal

// Reasons for refusing an upgrade. docs/agent-upgrades.md explains each and
// what to do about it.
const (
	// UpgradeRunMissing: the store has no such run.
	UpgradeRunMissing = executor.UpgradeRunMissing
	// UpgradeRunNotCurrent: the run has ended, its subject is retired, or a
	// retry has replaced it.
	UpgradeRunNotCurrent = executor.UpgradeRunNotCurrent
	// UpgradeUnsupportedProgram: one of the versions uses something upgrades do
	// not cover, such as supervision.
	UpgradeUnsupportedProgram = executor.UpgradeUnsupportedProgram
	// UpgradeStartInvalid: the new version cannot start from the run's
	// recorded inputs.
	UpgradeStartInvalid = executor.UpgradeStartInvalid
	// UpgradeHistoryDiffers: given the same messages and results, the new
	// version would not have done what the run did.
	UpgradeHistoryDiffers = executor.UpgradeHistoryDiffers
	// UpgradeDeclarationChanged: the new version declares an effect the run
	// has already requested with another capability, input or output.
	UpgradeDeclarationChanged = executor.UpgradeDeclarationChanged
	// UpgradeResultAbandoned: the new version could not use the result of a
	// request that is still open and that the running version may wait for.
	UpgradeResultAbandoned = executor.UpgradeResultAbandoned
	// UpgradeProtocolChanged: the new version could show other agents, or the
	// run's outcome, something else.
	UpgradeProtocolChanged = executor.UpgradeProtocolChanged
	// UpgradeStateDiffers: the new version would decide what to show other
	// agents from different values.
	UpgradeStateDiffers = executor.UpgradeStateDiffers
	// UpgradePortsChanged: the new version accepts other messages or inputs.
	UpgradePortsChanged = executor.UpgradePortsChanged
	// UpgradeNotGranted: the new version can request an effect the store does
	// not permit this subject.
	UpgradeNotGranted = executor.UpgradeNotGranted
	// UpgradeLimit: the new version's state exceeds a store limit.
	UpgradeLimit = executor.UpgradeLimit
)

// UpgradeRun moves an open run to another version of its program, and returns
// its state under it. The store must have been created with
// Provision.Upgrades; otherwise the error matches ErrVersion. Compile the new
// version with package author and pass author.Artifact.Program.
//
// The store executes the new version again over what the run has recorded, and
// refuses the upgrade unless it made exactly the same requests and can show
// other agents only what the running version could. A refusal matches
// ErrUpgradeRefused, changes nothing, and can be overcautious. An upgrade
// sends nothing: requests that are still open stay open, and the new version
// receives their results.
//
// It takes effect in one transaction and is safe while Run is active.
// Upgrading to the version already in force does nothing, so the call can be
// repeated when its outcome is not known. A later retry of the run starts with
// the version in force. See docs/agent-upgrades.md.
func (s *Store) UpgradeRun(ctx context.Context, id RunID, program Artifact) (RunState, error) {
	if err := s.owned(); err != nil {
		return RunState{}, err
	}
	return s.owner.UpgradeRun(ctx, id, program)
}
