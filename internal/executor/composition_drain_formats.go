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
// These numbers are explicit constants registered in
// docs/releases/format-registry.md: 31-38 for composition and reconciliation,
// 39-46 for dispatch admission and continuation (ALN-52), 57-60 for template
// admission (ALN-63). They are not
// offsets of 3-30 and are not the numbers research uses for the same protocol
// (research 17-20). Request authority (13-16) has no v2 line: it admits no
// templates, so it has no accepted descendant for v2 to drain.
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

	dispatchDrainSchema                   = 39
	dispatchDrainConflictSchema           = 40
	continuationDrainSchema               = 41
	continuationDrainConflictSchema       = 42
	scopedDispatchDrainSchema             = 43
	scopedDispatchDrainConflictSchema     = 44
	scopedContinuationDrainSchema         = 45
	scopedContinuationDrainConflictSchema = 46
)

// drainFormat describes one v2 number. Base is the v1 protocol whose tables
// and receipt rules it shares. Line is the unscoped v1 number with the same
// features (dispatch admissions, continuations, receipt conflicts), so
// feature predicates read a v2 store as they read that line. Unscoped is the
// number without asset scopes. Promoted is the number after the first
// retained losing receipt, or the number itself when it already retains
// conflicts.
type drainFormat struct {
	Base, Line, Unscoped, Promoted int
	Scoped, Conflict               bool
}

var drainFormats = map[int]drainFormat{
	compositionDrainSchema:                  {compositionSchemaVersion, compositionSchemaVersion, compositionDrainSchema, compositionDrainConflictSchema, false, false},
	reconciliationDrainSchema:               {reconciliationSchemaVersion, reconciliationSchemaVersion, reconciliationDrainSchema, reconciliationDrainConflictSchema, false, false},
	compositionDrainConflictSchema:          {compositionSchemaVersion, compositionSchemaVersion + receiptConflictSchemaOffset, compositionDrainConflictSchema, compositionDrainConflictSchema, false, true},
	reconciliationDrainConflictSchema:       {reconciliationSchemaVersion, reconciliationSchemaVersion + receiptConflictSchemaOffset, reconciliationDrainConflictSchema, reconciliationDrainConflictSchema, false, true},
	scopedCompositionDrainSchema:            {compositionSchemaVersion, compositionSchemaVersion, compositionDrainSchema, scopedCompositionDrainConflictSchema, true, false},
	scopedReconciliationDrainSchema:         {reconciliationSchemaVersion, reconciliationSchemaVersion, reconciliationDrainSchema, scopedReconciliationDrainConflictSchema, true, false},
	scopedCompositionDrainConflictSchema:    {compositionSchemaVersion, compositionSchemaVersion + receiptConflictSchemaOffset, compositionDrainConflictSchema, scopedCompositionDrainConflictSchema, true, true},
	scopedReconciliationDrainConflictSchema: {reconciliationSchemaVersion, reconciliationSchemaVersion + receiptConflictSchemaOffset, reconciliationDrainConflictSchema, scopedReconciliationDrainConflictSchema, true, true},

	dispatchDrainSchema:                   {compositionSchemaVersion, dispatchAdmissionSchema, dispatchDrainSchema, dispatchDrainConflictSchema, false, false},
	dispatchDrainConflictSchema:           {compositionSchemaVersion, dispatchAdmissionConflictSchema, dispatchDrainConflictSchema, dispatchDrainConflictSchema, false, true},
	continuationDrainSchema:               {compositionSchemaVersion, continuationSchema, continuationDrainSchema, continuationDrainConflictSchema, false, false},
	continuationDrainConflictSchema:       {compositionSchemaVersion, continuationConflictSchema, continuationDrainConflictSchema, continuationDrainConflictSchema, false, true},
	scopedDispatchDrainSchema:             {compositionSchemaVersion, dispatchAdmissionSchema, dispatchDrainSchema, scopedDispatchDrainConflictSchema, true, false},
	scopedDispatchDrainConflictSchema:     {compositionSchemaVersion, dispatchAdmissionConflictSchema, dispatchDrainConflictSchema, scopedDispatchDrainConflictSchema, true, true},
	scopedContinuationDrainSchema:         {compositionSchemaVersion, continuationSchema, continuationDrainSchema, scopedContinuationDrainConflictSchema, true, false},
	scopedContinuationDrainConflictSchema: {compositionSchemaVersion, continuationConflictSchema, continuationDrainConflictSchema, scopedContinuationDrainConflictSchema, true, true},

	// Template admission (ALN-63, template_admission_formats.go): composition
	// drain plus the template admission tables.
	templateAdmissionSchema:               {compositionSchemaVersion, compositionSchemaVersion, templateAdmissionSchema, templateAdmissionConflictSchema, false, false},
	templateAdmissionConflictSchema:       {compositionSchemaVersion, compositionSchemaVersion + receiptConflictSchemaOffset, templateAdmissionConflictSchema, templateAdmissionConflictSchema, false, true},
	scopedTemplateAdmissionSchema:         {compositionSchemaVersion, compositionSchemaVersion, templateAdmissionSchema, scopedTemplateAdmissionConflictSchema, true, false},
	scopedTemplateAdmissionConflictSchema: {compositionSchemaVersion, compositionSchemaVersion + receiptConflictSchemaOffset, templateAdmissionConflictSchema, scopedTemplateAdmissionConflictSchema, true, true},
}

// The registered block is 31-46; keep every assigned number inside it.
const _ = uint(scopedContinuationDrainConflictSchema - compositionDrainSchema)
const _ = uint(46 - scopedContinuationDrainConflictSchema)
const _ = uint(compositionDrainSchema - scopedFormatBandLast - 1)

func isDrainFormat(v int) bool {
	_, ok := drainFormats[v]
	return ok
}

// drainCreationFormat is the number a new v2 store starts with. Dispatch
// admissions and reconciliation are never combined (Create refuses it), and
// continuations require dispatch admissions.
func drainCreationFormat(reconciliation, scoped, admissions, continuations bool) int {
	switch {
	case continuations && scoped:
		return scopedContinuationDrainSchema
	case continuations:
		return continuationDrainSchema
	case admissions && scoped:
		return scopedDispatchDrainSchema
	case admissions:
		return dispatchDrainSchema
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
// names none. v2 has no request-authority line, so those provisions keep v1.
func defaultCompositionVersion(c compositionProvision) string {
	if c.RequestAuthority != "" {
		return compositionProtocolVersion
	}
	return compositionDrainProtocolVersion
}

// featureLine is the unscoped v1 number whose features a store has: a drain
// number maps through its table row, any other number by removing scopes.
func featureLine(v int) int {
	if f, ok := tableFormat(v); ok {
		return f.Line
	}
	return unscopedFormat(v)
}
