package executor

// Composition drain (alan/composition/v2) is the runtime port of research
// commit 3d1d63fa. Under v2, a composition root that succeeds no longer fences
// its accepted descendants: they keep running until they publish, and the
// root's own publication waits for them as before. Under v1 the same schedule
// leaves the root pending indefinitely.
//
// v2 changes only when a scope counts as closed. Its tables are those of the
// v1 composition (4) and reconciliation (5) lines, so protocolSchemaNumber maps
// each v2 number to that base and the rest of the decoder reads the store as
// it reads 4 or 5. The profile's version string is the lineage marker:
// readCompositionProfile requires alan/composition/v2 exactly when the stored
// number is in this table, and v1 exactly when it is not.
//
// These numbers are explicit constants from the block 31-40 that
// docs/releases/format-registry.md reserves for this port. They are not
// offsets of 3-30 and are not the numbers research uses for the same protocol
// (research 17-20). Dispatch admission (9-12) and request authority (13-16)
// have no v2 line.
const compositionDrainProtocolVersion = "alan/composition/v2"

const (
	compositionDrainSchema                  = 31
	reconciliationDrainSchema               = 32
	compositionDrainConflictSchema          = 33
	reconciliationDrainConflictSchema       = 34
	scopedCompositionDrainSchema            = 35
	scopedReconciliationDrainSchema         = 36
	scopedCompositionDrainConflictSchema    = 37
	scopedReconciliationDrainConflictSchema = 38
)

// drainFormat describes one v2 number. Base is the v1 protocol whose tables
// and receipt rules it shares. Unscoped is the number without asset scopes.
// Promoted is the number after the first retained losing receipt, or the
// number itself when it already retains conflicts.
type drainFormat struct {
	Base, Unscoped, Promoted int
	Scoped, Conflict         bool
}

var drainFormats = map[int]drainFormat{
	compositionDrainSchema:                  {compositionSchemaVersion, compositionDrainSchema, compositionDrainConflictSchema, false, false},
	reconciliationDrainSchema:               {reconciliationSchemaVersion, reconciliationDrainSchema, reconciliationDrainConflictSchema, false, false},
	compositionDrainConflictSchema:          {compositionSchemaVersion, compositionDrainConflictSchema, compositionDrainConflictSchema, false, true},
	reconciliationDrainConflictSchema:       {reconciliationSchemaVersion, reconciliationDrainConflictSchema, reconciliationDrainConflictSchema, false, true},
	scopedCompositionDrainSchema:            {compositionSchemaVersion, compositionDrainSchema, scopedCompositionDrainConflictSchema, true, false},
	scopedReconciliationDrainSchema:         {reconciliationSchemaVersion, reconciliationDrainSchema, scopedReconciliationDrainConflictSchema, true, false},
	scopedCompositionDrainConflictSchema:    {compositionSchemaVersion, compositionDrainConflictSchema, scopedCompositionDrainConflictSchema, true, true},
	scopedReconciliationDrainConflictSchema: {reconciliationSchemaVersion, reconciliationDrainConflictSchema, scopedReconciliationDrainConflictSchema, true, true},
}

// The block is reserved as 31-40; keep every assigned number inside it.
const _ = uint(scopedReconciliationDrainConflictSchema - compositionDrainSchema)
const _ = uint(40 - scopedReconciliationDrainConflictSchema)
const _ = uint(compositionDrainSchema - scopedFormatBandLast - 1)

func isDrainFormat(v int) bool {
	_, ok := drainFormats[v]
	return ok
}

// drainCreationFormat is the number a new v2 store starts with.
func drainCreationFormat(reconciliation, scoped bool) int {
	switch {
	case reconciliation && scoped:
		return scopedReconciliationDrainSchema
	case reconciliation:
		return reconciliationDrainSchema
	case scoped:
		return scopedCompositionDrainSchema
	default:
		return compositionDrainSchema
	}
}

func invocationProtocolVersion(v string) bool {
	return v == compositionProtocolVersion || v == compositionDrainProtocolVersion
}

// defaultCompositionVersion is the protocol Create gives a composition that
// names none. v2 has no dispatch-admission or request-authority line, so those
// provisions keep v1.
func defaultCompositionVersion(c compositionProvision) string {
	if c.RecordDispatchAdmissions || len(c.Continuations) != 0 || c.RequestAuthority != "" {
		return compositionProtocolVersion
	}
	return compositionDrainProtocolVersion
}
