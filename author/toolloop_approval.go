package author

import (
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// ToolCall is one call a ToolLoop model proposed for a tool with
// Tool.Approval, waiting for an operator's decision.
type ToolCall struct {
	Run runtime.RunID
	// Proposal is the identity of the model request whose reply proposed
	// the call. Decide derives the decision's identity from it.
	Proposal string
	// Turn counts from 0, as in the transcript.
	Turn int64
	Tool string
	// Arguments are the proposed scalar arguments. List arguments are in
	// the run's histories (ToolLoopHistory).
	Arguments map[string]schema.Value
}

// PendingToolCall returns the call that run is waiting to have decided: the
// run is open and stopped before a tool with Tool.Approval, and no decision
// on that proposal has been admitted. Show the call to the operator, then
// admit their decision with ToolCall.Decide.
func PendingToolCall(snapshot *runtime.ExecutionSnapshot, run runtime.RunID) (ToolCall, bool) {
	if snapshot == nil {
		return ToolCall{}, false
	}
	r, ok := snapshot.Run(run)
	if !ok || r.Projection.Status != "open" || r.Wait == nil || !r.Wait.Resolved ||
		r.Wait.Kind != "input" || r.Wait.Obligation != ToolLoopApprovalObligation || len(r.Wait.MatchingObservationIDs) != 0 {
		return ToolCall{}, false
	}
	data := r.Projection.Data
	turn, tool, proposal := data["turn"], data["tool"], data["proposal"]
	if turn.Kind != "int" || tool.Kind != "string" || proposal.Kind != "string" || proposal.Text == "" {
		return ToolCall{}, false
	}
	args := map[string]schema.Value{}
	for name, v := range data {
		if arg, ok := strings.CutPrefix(name, "arg_"); ok && v.Kind != "list" {
			args[arg] = v.Clone()
		}
	}
	return ToolCall{Run: run, Proposal: proposal.Text, Turn: turn.Number, Tool: tool.Text, Arguments: args}, true
}

// Decide returns the local input that approves or denies the call, with a
// note the model sees in the result row's ToolLoopApprovalNote column. Admit
// it with Store.AdmitInput; the next Run continues the loop.
//
// The decision names the call's turn and tool. A run proposes once per turn
// and retains the proposal, so these name exactly one proposed call with its
// arguments. The run takes the next decision admitted for it; one naming
// another turn or tool is used up without a call and recorded as
// ToolLoopApprovalMismatch, and the model chooses again. (In a loop with a
// Tool.ApprovalTimeout it is passed over, and so is one that comes after the
// timeout.) The input's
// transport and logical IDs are derived from Proposal, the identity of the
// model request, which exists only once the proposal is retained: take the
// ToolCall from PendingToolCall rather than writing one. The first decision
// on a proposal is final, and admitting a different one fails with
// runtime.ErrConflict.
func (c ToolCall) Decide(approved bool, note string) runtime.Input {
	id := ToolLoopApprovalObligation + "/" + c.Proposal
	return runtime.Input{
		TransportID: id,
		LogicalID:   id,
		Target:      c.Run.Subject,
		Generation:  c.Run.Generation,
		Obligation:  ToolLoopApprovalObligation,
		Payload: map[string]schema.Value{
			"turn":     schema.Int(c.Turn),
			"tool":     schema.Text(c.Tool),
			"approved": schema.Bool(approved),
			"note":     schema.Text(note),
		},
	}
}
