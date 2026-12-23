package executor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// ReductionRef identifies one committed reduction within a logical run.
type ReductionRef struct {
	Run      RunID
	Sequence int64
}

// ExecutionStep records a causal transition. Epoch is the owner activation at
// commit, which can differ from the run's current activation after recovery.
type ExecutionStep struct {
	ReductionRef
	Epoch, SourceRevision                      int64
	BeforePC, AfterPC                          int
	Instruction, Status, SelectedObservationID string
	OperationIDs                               []string
}

// HistoryPage is a window in this snapshot's append order. Next is an offset
// for the same snapshot. Slicing diagnostics never limits the causal indexes.
type HistoryPage struct {
	Steps       []ExecutionStep
	Next, Total int
	More        bool
}

const MaxHistoryPage = 1000

// ReceiveWait identifies the exact receive contract at the current instruction.
// Resolved is false when a dynamic operand cannot be read from the retained data.
// SourceGeneration is zero when the receive matches any generation of Source.
// Kind is "timer" for a sleep, which only its own timeout ends.
type ReceiveWait struct {
	Kind, Provenance, Source string
	SourceGeneration         int64
	Obligation, OperationID  string
	Resolved                 bool
	MatchingObservationIDs   []string
	// Deadline is when a timed wait ends without an answer, or zero. Its timer
	// fires at the first Run at or after it, so it can lie in the past.
	Deadline time.Time `json:",omitzero"`

	where  map[string]Value // payload fields a message must have to match
	firing *Observation     // the one timeout that can end this wait
	// firingAt is the position of the commit that reached the wait, from
	// which its timeout is derived.
	firingAt int64

	// anyGeneration marks a message receive of a program that follows
	// generations and names none.
	anyGeneration bool

	// anyOperation marks a protocol store's receive, which matches an input
	// under any operation.
	anyOperation bool
}

// InspectionFeatures identifies optional protocols actually present in this
// storage format. A missing older protocol differs from an empty newer journal.
type InspectionFeatures struct {
	RequestAuthority                           bool `json:",omitempty"`
	Composition, ReceiptReads, ConflictJournal bool
	DispatchAdmissions                         bool `json:",omitempty"`
	// AdmissionLog reports a store that keeps an admission log. Test this
	// field, not StorageVersion: later versions add formats with a log.
	AdmissionLog bool `json:",omitempty"`
}

// ExecutionRun describes a logical generation, its current subject authority,
// and its original parentage. InvocationIDs are original invocation operations.
type ExecutionRun struct {
	RunState
	LocalState                                                       RunLocalState
	UnresolvedConsequences                                           []string
	Initial                                                          Projection
	Subject                                                          Subject
	Semantics, Origin, RootID, OwningInvocationID, OriginOperationID string
	Predecessor                                                      *RunID
	Instruction                                                      string
	Wait                                                             *ReceiveWait
	OperationIDs, InvocationIDs, EffectIDs                           []string
	// Upgrades lists the run's changes of version in order (Store.UpgradeRun).
	// ProgramID is the version in force; the first upgrade's FromProgramID is
	// the one the run started with.
	Upgrades []RunUpgrade `json:",omitempty"`
}

// PendingObligation is a retained dependency or outstanding local delivery.
// DependsOn is an original operation or observation identity, when applicable.
type PendingObligation struct {
	Kind                                  string
	Run                                   RunID
	OperationID, ObservationID, DependsOn string
	DependsOnRun                          *RunID
	AdmissionIDs                          []string
}

// ExecutionDeployment is the original static root work specification of a
// composed store. Its permissions precede any generated member permissions.
type ExecutionDeployment struct {
	Subjects    []Subject
	Runs        []InitialRun
	Permissions []Permission
}

// ExecutionSnapshot is detached from its database. Treat its caller-owned
// slices and pointed-to values as immutable when sharing it between readers.
type ExecutionSnapshot struct {
	Features  InspectionFeatures
	Namespace string
	// StorageVersion is the store format number on disk, admission log
	// included. docs/releases/compatibility.md lists the numbers.
	StorageVersion     int
	Runs               []*ExecutionRun
	Invocations        []*InvocationView
	Effects            []*ExecutionEffect
	Observations       []*ObservationView
	Admissions         []*AdmissionView
	Continuations      []*ContinuationView `json:",omitempty"`
	LifecycleDecisions []LifecycleResult
	Operations         []Intent
	Roots              []RootCompletion
	// AssetScopes lists sorted retained asset IDs by capability. Nil identifies legacy whole-corpus semantics.
	AssetScopes      map[string][]string `json:",omitempty"`
	Assets           []effects.Asset
	Composition      *CompositionProvision
	Deployment       *ExecutionDeployment
	Permissions      []Permission
	Reconciliation   *ReconciliationProfile
	Pending          []PendingObligation
	byInvocationID   map[string]*InvocationView
	operationIndex   map[string]*Intent
	admissionIndex   map[string]*AdmissionView
	reductionIndex   map[ReductionRef]*ExecutionStep
	rootIndex        map[string]*RootCompletion
	lifecycleIndex   map[string]LifecycleResult
	runIndex         map[RunID]*ExecutionRun
	invocationIndex  map[string]*InvocationView
	effectIndex      map[string]*ExecutionEffect
	observationIndex map[string]*ObservationView
	assetIndex       map[string]*effects.Asset
	history          []ExecutionStep
	body             int // StorageVersion without its admission log
}

// Run looks up one original logical generation.
func (s *ExecutionSnapshot) Run(id RunID) (*ExecutionRun, bool) {
	v, ok := s.runIndex[id]
	return v, ok
}

// Invocation looks up the original operation handle returned to the caller.
func (s *ExecutionSnapshot) Invocation(operationID string) (*InvocationView, bool) {
	v, ok := s.invocationIndex[operationID]
	return v, ok
}

// Effect follows the original adapter or external operation handle.
func (s *ExecutionSnapshot) Effect(operationID string) (*ExecutionEffect, bool) {
	v, ok := s.effectIndex[operationID]
	return v, ok
}

// Observation looks up an admitted logical envelope.
func (s *ExecutionSnapshot) Observation(id string) (*ObservationView, bool) {
	v, ok := s.observationIndex[id]
	return v, ok
}

// Asset returns a retained versioned source document.
func (s *ExecutionSnapshot) Asset(id string) (*effects.Asset, bool) {
	v, ok := s.assetIndex[id]
	return v, ok
}

// InvocationByID takes the namespace-bound invocation identity recorded at admission.
func (s *ExecutionSnapshot) InvocationByID(id string) (*InvocationView, bool) {
	v, ok := s.byInvocationID[id]
	return v, ok
}

// Reduction follows an observation's actual selection to a retained commit.
func (s *ExecutionSnapshot) Reduction(ref ReductionRef) (*ExecutionStep, bool) {
	v, ok := s.reductionIndex[ref]
	return v, ok
}

// Operation returns an original commit output.
func (s *ExecutionSnapshot) Operation(id string) (*Intent, bool) {
	v, ok := s.operationIndex[id]
	return v, ok
}

// Admission looks up a single delivery attempt by its domain-bound ID.
func (s *ExecutionSnapshot) Admission(id string) (*AdmissionView, bool) {
	v, ok := s.admissionIndex[id]
	return v, ok
}

// Root returns the structured publication and resource account by resource-root ID.
func (s *ExecutionSnapshot) Root(id string) (*RootCompletion, bool) {
	v, ok := s.rootIndex[id]
	return v, ok
}

// LifecycleDecision returns the original target decision by its requesting
// operation. A missing-target decision has no Before witness even if a later
// invocation created that subject.
func (s *ExecutionSnapshot) LifecycleDecision(operationID string) (LifecycleResult, bool) {
	r, ok := s.lifecycleIndex[operationID]
	return r, ok
}

// History returns up to limit committed steps starting at offset.
func (s *ExecutionSnapshot) History(offset, limit int) (HistoryPage, error) {
	if offset < 0 || offset > len(s.history) || limit < 1 || limit > MaxHistoryPage {
		return HistoryPage{}, fmt.Errorf("history offset or page size: %w", ErrLimit)
	}
	end := offset + min(limit, len(s.history)-offset)
	return HistoryPage{Steps: s.history[offset:end:end], Next: end, Total: len(s.history), More: end < len(s.history)}, nil
}

type inspectionBuilder struct {
	authorityValidated bool
	continuations      *continuationIndex
	limits             Limits
	tables             map[string][]map[string]any
	snap               *ExecutionSnapshot
	runs               map[RunID]*ExecutionRun
	programs           map[string]Program
	resolved           map[RunID]Program
	upgrades           map[RunID][]runTransition
	intents            map[string]retainedIntent
	steps              map[ReductionRef]*ExecutionStep
	before, after      map[ReductionRef]Projection
	deadlines          map[ReductionRef]int64 // of timed waits, in milliseconds
	observations       map[string]*ObservationView
	invocations        map[string]*InvocationView
	effects            map[string]*ExecutionEffect
	membership         map[RunID]string
	facts              map[string]compositionFact
	authorizations     map[string]Authorization
	lifecycle          map[string]LifecycleResult
	// admissions holds the template admissions of a template-admission
	// store (formats 57-60), by operation, after validateTemplateAdmissions
	// has checked them. Nil for every other format.
	admissions map[string]TemplateAdmission
	// spawnGraph is the retained template and binding graph the F4 rule
	// reads, for the same formats.
	spawnGraph *replayTemplates
	// admittedTemplates are the catalogue entries that accepted admissions
	// added. The snapshot's Composition stays the provisioned profile.
	admittedTemplates map[string]compositionTemplate
}

// InspectExecution reads one coherent SQLite cut without acquiring an owner,
// interpreting reductions, servicing effects, or replaying the computation.
func InspectExecution(ctx context.Context, path string, limits Limits) (snapshot *ExecutionSnapshot, err error) {
	real, err := canonicalPath(path, false)
	if err != nil {
		return nil, err
	}
	store, err := connect(ctx, real, true)
	if err != nil {
		return nil, err
	}
	defer func() {
		err = errors.Join(err, store.Close())
		if err != nil {
			snapshot = nil
		}
	}()
	tx, err := store.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	limits = storeLimits(ctx, tx, limits)
	s := &ExecutionSnapshot{}
	if s.Namespace, err = readNamespace(ctx, tx); err != nil {
		return nil, err
	}
	if s.StorageVersion, err = physicalSchemaNumber(ctx, tx); err != nil {
		return nil, err
	}
	s.body = formatBody(s.StorageVersion)
	base := protocolSchemaNumber(s.body)

	s.Features = InspectionFeatures{
		Composition:        isCompositionSchema(base),
		ReceiptReads:       base == reconciliationSchemaVersion,
		ConflictJournal:    hasReceiptConflictSchema(s.body),
		DispatchAdmissions: hasDispatchAdmissionSchema(s.body),
		RequestAuthority:   hasRequestAuthoritySchema(s.body),
		AdmissionLog:       hasAdmissionLog(s.StorageVersion),
	}
	tables := protocolTables(s.body)
	tables = append(tables, timedTablesOf(s.StorageVersion)...)
	if hasUpgrades(s.StorageVersion) {
		tables = append(tables, upgradeTables...)
	}
	if err := checkProtocolTables(ctx, tx, s.body); err != nil {
		return nil, err
	}
	if err := checkForeignKeys(ctx, tx); err != nil {
		return nil, err
	}
	b := inspectionBuilder{
		limits:       limits,
		snap:         s,
		tables:       make(map[string][]map[string]any),
		runs:         make(map[RunID]*ExecutionRun),
		programs:     make(map[string]Program),
		resolved:     make(map[RunID]Program),
		intents:      make(map[string]retainedIntent),
		steps:        make(map[ReductionRef]*ExecutionStep),
		before:       make(map[ReductionRef]Projection),
		after:        make(map[ReductionRef]Projection),
		observations: make(map[string]*ObservationView),
		invocations:  make(map[string]*InvocationView),
		effects:      make(map[string]*ExecutionEffect),
		membership:   make(map[RunID]string),
		facts:        make(map[string]compositionFact),
	}
	for _, name := range tables {
		if b.tables[name], err = scanInspectionTable(ctx, tx, name, true); err != nil {
			return nil, err
		}
	}
	if s.Features.RequestAuthority {
		if err = validateRequestAuthorityHistory(ctx, tx); err != nil {
			return nil, err
		}
		b.authorityValidated = true
	}
	if isReleaseFormat(s.body) {
		// Each release is checked against its gate and its run here; the
		// causality builder then explains the release observation by its row.
		if _, err = validateReleases(ctx, tx, limits); err != nil {
			return nil, err
		}
	}
	if isPeerSettlementFormat(s.body) {
		// Likewise for each adoption; the causality builder explains the
		// adoption observation by its row.
		if err = validatePeerAdoptions(ctx, tx, limits); err != nil {
			return nil, err
		}
	}
	if isTemplateAdmissionFormat(s.body) {
		// The F7 check recomputes every admission and every spawn over an
		// edge the provisioned catalogue did not approve. The builders below
		// then accept exactly the admitted templates, admission intents and
		// admission observations it vouched for.
		if err = validateTemplateAdmissions(ctx, tx, limits); err != nil {
			return nil, err
		}
		list, err := readTemplateAdmissions(ctx, tx)
		if err != nil {
			return nil, err
		}
		if b.spawnGraph, err = loadReplayTemplates(ctx, tx, limits); err != nil {
			return nil, err
		}
		b.admissions = make(map[string]TemplateAdmission, len(list))
		for _, a := range list {
			b.admissions[a.Operation] = a
		}
	}
	// Everything used below came from this transaction. Release the read mark
	// before constructing the in-memory indexes so a writer can checkpoint.
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	for _, build := range []func() error{b.buildRuns, b.buildDeployment, b.buildHistory, b.buildCausality, b.buildEffects, b.finishContinuations, b.checkCreationChronology, b.finishInspection} {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		if err = build(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func inspectionDecode[T any](row map[string]any, column string) (T, error) {
	var v T
	raw, ok := row[column].(string)
	if !ok || decode([]byte(raw), &v) != nil || !sameJSON([]byte(raw), v) {
		return v, corrupt("invalid canonical %s", column)
	}
	return v, nil
}

func inspectionRun(row map[string]any) RunID {
	s, _ := row["subject"].(string)
	g, _ := row["generation"].(int64)
	return RunID{s, g}
}

func inspectInt(row map[string]any, key string) int64   { v, _ := row[key].(int64); return v }
func inspectText(row map[string]any, key string) string { v, _ := row[key].(string); return v }

func runLess(a, b RunID) int {
	if a.Subject < b.Subject {
		return -1
	}
	if a.Subject > b.Subject {
		return 1
	}
	if a.Generation < b.Generation {
		return -1
	}
	if a.Generation > b.Generation {
		return 1
	}
	return 0
}

func (b *inspectionBuilder) buildRuns() error {
	subjects := make(map[string]Subject)
	for _, r := range b.tables["subjects"] {
		s := Subject{ID: inspectText(r, "id"), Generation: inspectInt(r, "generation"), Owner: inspectText(r, "owner"), Revision: inspectInt(r, "revision"), Retired: inspectInt(r, "retired") == 1, RetryCancelled: inspectInt(r, "retry_cancelled") == 1}
		if s.ID == "" || s.Owner == "" || s.Generation < 1 || s.Revision < 1 {
			return corrupt("invalid subject authority")
		}
		subjects[s.ID] = s
	}
	for _, row := range b.tables["permissions"] {
		g := Permission{Kind: inspectText(row, "kind"), Source: inspectText(row, "source"), Target: inspectText(row, "target"), Operation: inspectText(row, "operation"), Revision: inspectInt(row, "revision"), Obligation: inspectText(row, "obligation")}
		b.snap.Permissions = append(b.snap.Permissions, g)
	}
	for _, r := range b.tables["programs"] {
		raw, id := inspectText(r, "bytes"), inspectText(r, "id")
		if len(raw) > b.limits.MaxProgramBytes {
			return ErrLimit
		}
		if b.limits.protocol != nil {
			p, err := b.limits.protocol.protocolArtifact(Artifact{ID: id, Semantics: inspectText(r, "semantics"), Bytes: []byte(raw)})
			if err != nil {
				return fmt.Errorf("retained program %s: %w", id, errors.Join(ErrCorrupt, err))
			}
			b.programs[id] = p
			continue
		}
		var p Program
		if programHash([]byte(raw)) != id || decode([]byte(raw), &p) != nil || p.Semantics != r["semantics"] {
			return corrupt("invalid retained program %s", id)
		}
		if err := validateRequestAuthorityProgram(p, requestAuthorityVersionForSchema(b.snap.body)); err != nil {
			return err
		}
		if err := validateProgram(p); err != nil {
			return err
		}
		if err := checkTimedProgram(p.Semantics, b.snap.StorageVersion); err != nil {
			return err
		}
		if !b.snap.Features.Composition && programHasInvocations(p) {
			return ErrVersion
		}
		b.programs[id] = p
	}
	if err := b.readUpgrades(); err != nil {
		return err
	}
	for _, r := range b.tables["runs"] {
		id := inspectionRun(r)
		subject, ok := subjects[id.Subject]
		pid := inspectText(r, "program_id")
		p, found := b.programs[pid]
		if !ok || !found || id.Generation < 1 || id.Generation > subject.Generation {
			return corrupt("invalid run origin %+v", id)
		}
		initial, err := inspectionDecode[Projection](r, "initial")
		if err != nil {
			return err
		}
		current, err := inspectionDecode[Projection](r, "projection")
		if err != nil {
			return err
		}
		if err = validateProjection(initial, p, b.limits); err != nil {
			return fmt.Errorf("initial projection: %w", errors.Join(ErrCorrupt, err))
		}
		if err = validateAuthorInitial(p, initial); err != nil {
			return corrupt("invalid authored initial data for %+v: %v", id, err)
		}
		first, epoch, sequence := pid, inspectInt(r, "epoch"), inspectInt(r, "sequence")
		if pid, err = b.checkUpgrades(id, first, sequence, epoch); err != nil {
			return err
		}
		p = b.programs[pid]
		if err = validateProjection(current, p, b.limits); err != nil {
			return fmt.Errorf("current projection: %w", errors.Join(ErrCorrupt, err))
		}
		run := &ExecutionRun{RunState: RunState{ID: id, ProgramID: pid, Epoch: epoch, Sequence: sequence, Revision: subject.Revision, Projection: current}, Initial: initial, Subject: subject, Semantics: p.Semantics}
		for _, t := range b.upgrades[id] {
			run.Upgrades = append(run.Upgrades, RunUpgrade{After: t.after, FromProgramID: t.from, ToProgramID: t.to})
		}
		if run.Epoch < 1 || run.Sequence < 0 || initial.Status != "open" {
			return corrupt("invalid run activation %+v", id)
		}
		b.runs[id] = run
		b.resolved[id] = p
		b.snap.Runs = append(b.snap.Runs, run)
	}
	for _, subject := range subjects {
		if b.runs[RunID{subject.ID, subject.Generation}] == nil {
			return corrupt("subject %s has no current generation", subject.ID)
		}
	}
	slices.SortFunc(b.snap.Runs, func(a, c *ExecutionRun) int { return runLess(a.ID, c.ID) })
	for _, r := range b.tables["corpus_assets"] {
		a, err := inspectionDecode[effects.Asset](r, "descriptor")
		if err != nil {
			return err
		}
		if a.ID != r["id"] {
			return corrupt("asset identity")
		}
		b.snap.Assets = append(b.snap.Assets, a)
	}
	if err := effects.CheckAssets(b.snap.Assets); err != nil {
		return corrupt("invalid retained assets: %v", err)
	}
	slices.SortFunc(b.snap.Assets, func(a, c effects.Asset) int { return strings.Compare(a.ID, c.ID) })
	if hasAssetScopeFormat(b.snap.body) {
		rows := b.tables["capability_asset_scopes"]
		if len(rows) != 1 || inspectInt(rows[0], "singleton") != 1 {
			return corrupt("asset scope manifest row")
		}
		metadata := b.tables["metadata"]
		if len(metadata) != 1 {
			return corrupt("asset scope metadata")
		}
		m, err := decodeAssetScopes([]byte(inspectText(rows[0], "descriptor")), inspectText(metadata[0], "asset_scope_digest"))
		if err != nil {
			return err
		}
		if err = m.verify(b.snap.Assets); err != nil {
			return err
		}
		b.snap.AssetScopes = map[string][]string{}
		for cap, refs := range m {
			ids := make([]string, 0, len(refs))
			for _, r := range refs {
				ids = append(ids, r.ID)
			}
			b.snap.AssetScopes[cap] = ids
		}
	}
	b.snap.assetIndex = map[string]*effects.Asset{}
	for i := range b.snap.Assets {
		a := &b.snap.Assets[i]
		b.snap.assetIndex[a.ID] = a
	}
	return nil
}

func protocolTables(stored int) []string {
	tables := slices.Clone(inspectionTables)
	base := protocolSchemaNumber(stored)
	if isCompositionSchema(base) {
		tables = append(tables, compositionInspectionTables...)
		if base == reconciliationSchemaVersion {
			tables = append(tables, "reconciliation_profile", "receipt_read_ordinals")
		}
	}
	if hasReceiptConflictSchema(stored) {
		tables = append(tables, "receipt_conflicts")
	}
	if hasDispatchAdmissionSchema(stored) {
		tables = append(tables, "adapter_dispatch_admissions")
	}
	if hasAssetScopeFormat(stored) {
		tables = append(tables, "capability_asset_scopes")
	}
	if isReleaseFormat(stored) {
		tables = append(tables, releaseTables...)
	}
	if isPeerSettlementFormat(stored) {
		tables = append(tables, peerSettlementTables...)
	}
	if isTemplateAdmissionFormat(stored) {
		tables = append(tables, templateAdmissionTables...)
	}
	return tables
}

// Check the physical format before selecting validators. Editing both version
// numbers cannot hide retained membership, expenditure or receipt evidence.
func checkProtocolTables(ctx context.Context, q queryer, version int) error {
	if err := validateRequestBindingIndex(ctx, q, version); err != nil {
		return err
	}
	// Formats 9 and 11 have the same tables. The journal CHECK independently
	// distinguishes the continuation contract even before its first approval.
	rows, err := q.QueryContext(ctx, `SELECT lower(name), type,
		CASE lower(name) WHEN 'composition_facts' THEN instr(lower(sql),?)>0 WHEN 'metadata' THEN instr(lower(sql),'asset_scope_digest')>0 ELSE 0 END
		FROM sqlite_schema WHERE type IN ('table','view')`, "'continuation'")
	if err != nil {
		return err
	}
	have := map[string]bool{}
	var continuationJournal, assetScopeColumn bool
	for rows.Next() {
		var name, kind string
		var permits bool
		if err := rows.Scan(&name, &kind, &permits); err != nil {
			rows.Close()
			return err
		}
		have[name] = kind == "table"
		switch name {
		case "composition_facts":
			continuationJournal = permits
		case "metadata":
			assetScopeColumn = permits
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	if continuationJournal != hasContinuationSchema(version) || assetScopeColumn != hasAssetScopeFormat(version) {
		return ErrVersion
	}
	var authorityJournal bool
	if have["composition_facts"] {
		if err := q.QueryRowContext(ctx, "SELECT instr(lower(sql),?)>0 FROM sqlite_schema WHERE lower(name)='composition_facts'", "'authority_admission'").Scan(&authorityJournal); err != nil {
			return err
		}
	}
	if authorityJournal != hasRequestAuthoritySchema(version) {
		return ErrVersion
	}
	required := map[string]bool{}
	for _, name := range protocolTables(version) {
		required[name] = true
		if !have[name] {
			return ErrVersion
		}
	}
	for _, group := range [][]string{compositionInspectionTables, {"reconciliation_profile", "receipt_read_ordinals", "receipt_conflicts", "adapter_dispatch_admissions", "capability_asset_scopes"}, releaseTables, peerSettlementTables, templateAdmissionTables} {
		for _, name := range group {
			if _, exists := have[name]; exists && !required[name] {
				return ErrVersion
			}
		}
	}
	return nil
}

func checkForeignKeys(ctx context.Context, q queryer) error {
	rows, err := q.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	broken := rows.Next()
	err = errors.Join(rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	if broken {
		return corrupt("broken retained foreign key")
	}
	return nil
}
