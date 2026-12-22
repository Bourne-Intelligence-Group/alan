package executor

// Protocol stores (ALN-139): stores that conform to alan-protocol 0.1,
// formats 158-161. Provision.Protocol creates them. They keep the tables and
// rules of the ordinary, release and peer settlement lines with an admission
// log, list segments and admission order, with these differences:
//
//   - a program is the canonical bytes of a protocol program document, and its
//     ID is the protocol's program identity (protocol_program.go);
//   - intent, observation and external key identities are the protocol's;
//   - the protocol's object limits apply where an object enters, and Replay
//     checks them again. The caller's Limits do not apply, so that two
//     deployments never disagree about whether a store is valid;
//   - the table for conflicting receipts exists from creation, so the number
//     never changes.
//
// Every other format keeps its own programs, identities and limits.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"sync"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/protocol"
	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

// Protocol formats, registered in docs/releases/format-registry.md and in
// alan-research's registry.
const (
	protocolSchema                 = 158
	protocolReleaseSchema          = 159
	protocolStatementSchema        = 160
	protocolStatementReleaseSchema = 161
)

// ProtocolVersion is the alan-protocol version Provision.Protocol accepts.
const ProtocolVersion = "0.1"

// protocolProfileName is the metadata.semantics of a protocol store. It names
// the version whose limits and rules the store is verified against (ENC-27).
const protocolProfileName = "alan-protocol/" + ProtocolVersion

// protocolKeyVersion is the metadata.key_version of enc-1 identities.
const protocolKeyVersion = 3

// protocolStorageBytes bounds one row of a protocol store. The runtime's JSON
// is at most about six times an object's canonical bytes, so the protocol's
// own limits are always reached first.
const protocolStorageBytes = 16 << 20

func isProtocolFormat(physical int) bool {
	return physical >= protocolSchema && physical <= protocolStatementReleaseSchema
}

func protocolCreationFormat(release, statements bool) int {
	switch {
	case release && statements:
		return protocolStatementReleaseSchema
	case statements:
		return protocolStatementSchema
	case release:
		return protocolReleaseSchema
	}
	return protocolSchema
}

// checkProtocolProvision refuses options that a protocol store does not have.
func checkProtocolProvision(p Provision) error {
	if p.Protocol != ProtocolVersion {
		return fmt.Errorf("alan-protocol version %q: %w", p.Protocol, ErrVersion)
	}
	if p.Composition != nil || p.Reconciliation != nil || p.TemplateAdmission || p.AssetScopes != nil || len(p.Assets) != 0 || p.WithoutAdmissionLog || p.WithoutListSegments {
		return fmt.Errorf("a protocol store has no composition, reconciliation, template admission or assets, and always keeps an admission log: %w", ErrVersion)
	}
	return nil
}

// protocolProfile marks the Limits of a protocol store. A nil profile means
// the runtime's own rules, so each method also serves every other store.
type protocolProfile struct {
	mu sync.Mutex
	// programs caches lowered programs by identity. Loading still reads and
	// hashes the retained bytes each time.
	programs map[string]Program
}

func protocolLimits() Limits {
	return Limits{MaxProgramBytes: protocol.MaxProgramBytes, MaxDataBytes: protocolStorageBytes, MaxObservationBytes: protocolStorageBytes, MaxOutputBytes: protocolStorageBytes,
		protocol: &protocolProfile{programs: map[string]Program{}}}
}

// storeLimits returns the limits that apply to q's store: the caller's, or a
// protocol store's own. A store whose format cannot be read keeps the
// caller's, and the reader reports the fault.
func storeLimits(ctx context.Context, q queryer, l Limits) Limits {
	if physical, err := physicalSchemaNumber(ctx, q); err == nil && isProtocolFormat(physical) {
		return protocolLimits()
	}
	return l
}

// storeProfile is the profile alone, for checks that take no Limits.
func storeProfile(ctx context.Context, q queryer) (*protocolProfile, error) {
	physical, err := physicalSchemaNumber(ctx, q)
	if err != nil || !isProtocolFormat(physical) {
		return nil, err
	}
	return &protocolProfile{}, nil
}

// errObjectLimit reports an object over a protocol limit, or one that has no
// protocol form at all. In a step it is a step fault, so it never matches
// fs.ErrInvalid or ErrLimit by itself.
var errObjectLimit = errors.New("not a protocol object")

func objectFault(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", errObjectLimit, err)
}

// invalidArgument classes a fault in an operation's arguments (ENC-25).
func invalidArgument(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", fs.ErrInvalid, err)
}

// checkValues applies a canonical size limit to a payload or run data.
func (p *protocolProfile) checkValues(values map[string]Value, limit int) error {
	if p == nil {
		return nil
	}
	return checkProtocolValues(values, limit)
}

func checkProtocolValues(values map[string]Value, limit int) error {
	converted := make(map[string]protocol.Value, len(values))
	for name, v := range values {
		if !v.Valid() {
			return objectFault(fmt.Errorf("invalid value %q", name))
		}
		switch v.Kind {
		case "int":
			converted[name] = protocol.Int(v.Number)
		case "string":
			converted[name] = protocol.Str(v.Text)
		case "bool":
			converted[name] = protocol.Bool(v.Flag)
		default:
			return objectFault(fmt.Errorf("%q has kind %q", name, v.Kind))
		}
	}
	_, err := protocol.EncodeValues(converted, limit)
	return objectFault(err)
}

func (p *protocolProfile) checkPayload(payload map[string]Value) error {
	return p.checkValues(payload, protocol.MaxPayloadBytes)
}

func (p *protocolProfile) checkIdentifiers(names ...string) error {
	if p == nil {
		return nil
	}
	for _, name := range names {
		if err := protocol.CheckIdentifier(name); err != nil {
			return objectFault(err)
		}
	}
	return nil
}

// checkInput applies the limits to an input admission (OP-ADMIT-6). A fence
// is this runtime's own row and has no subject or payload of the protocol's.
func (p *protocolProfile) checkInput(d AdmissionDescriptor) error {
	if p == nil {
		return nil
	}
	if err := protocol.CheckTransportIdentity(d.TransportID); err != nil {
		return objectFault(err)
	}
	if isFenceDescriptor(d) {
		return nil
	}
	if d.Attempt != 0 {
		if err := protocol.CheckStructural(d.Attempt); err != nil {
			return objectFault(err)
		}
	}
	if err := p.checkIdentifiers(d.LogicalID, d.Target, d.Obligation, d.Operation); err != nil {
		return err
	}
	return p.checkPayload(d.Payload)
}

// checkStatement applies the limits to a peer's statement (EFF-29).
func (p *protocolProfile) checkStatement(st PeerStatement) error {
	if p == nil {
		return nil
	}
	if err := p.checkIdentifiers(st.Issuer); err != nil {
		return err
	}
	if err := protocol.CheckTransportIdentity(st.Key); err != nil {
		return objectFault(err)
	}
	for _, name := range []string{st.Subject, st.Obligation} {
		if name != "" {
			if err := p.checkIdentifiers(name); err != nil {
				return err
			}
		}
	}
	return p.checkPayload(st.Payload)
}

// checkDeployment applies the limits to the names and initial data of a
// provision (OP-CREATE-2). Its programs are checked where they are retained.
func (p *protocolProfile) checkDeployment(d Provision) error {
	if p == nil {
		return nil
	}
	for _, s := range d.Subjects {
		if err := p.checkIdentifiers(s.ID); err != nil {
			return fmt.Errorf("subject: %w", err)
		}
	}
	for _, g := range d.Permissions {
		if err := p.checkIdentifiers(g.Source, g.Target, g.Operation, g.Obligation); err != nil {
			return fmt.Errorf("permission: %w", err)
		}
	}
	for capability, r := range d.PeerRoutes {
		if err := p.checkIdentifiers(capability, r.Namespace, r.Subject, r.Obligation); err != nil {
			return fmt.Errorf("peer route: %w", err)
		}
	}
	return nil
}

// intentID names the request a run makes at sequence.
func (p *protocolProfile) intentID(run RunID, sequence int64, ordinal int) (string, error) {
	if p == nil {
		return identity(run.Subject, run.Generation, sequence, ordinal), nil
	}
	id, err := protocol.IntentIdentity(run.Subject, run.Generation, sequence, int64(ordinal))
	return id, objectFault(err)
}

// externalKey binds one call to the store's namespace.
func (p *protocolProfile) externalKey(namespace, intentID string) string {
	if p == nil {
		return ExternalKey(namespace, intentID)
	}
	// Both parts were checked when they were retained. A part that is not
	// Unicode gives an empty key, which matches no retained one.
	key, _ := protocol.ExternalKey(namespace, intentID)
	return key
}

// observationFor is the observation an accepted admission delivers.
func (p *protocolProfile) observationFor(d AdmissionDescriptor, bound RunID) Observation {
	o := observationFor(d, bound)
	if p != nil {
		o.ID = p.observationID(d.Kind, d.LogicalID)
	}
	return o
}

func (p *protocolProfile) observationID(kind, logicalID string) string {
	if p == nil {
		return identity("observation", kind, logicalID)
	}
	id, _ := protocol.ObservationIdentity(kind, logicalID)
	return id
}

// boundCandidate drops an answer that is over a limit or has no protocol
// form, so that its result record is schema_invalid (EFF-5) and the row stays
// bounded.
func (p *protocolProfile) boundCandidate(c effects.Candidate) effects.Candidate {
	if p != nil && c.Disposition == "validated" && p.checkPayload(c.Payload) != nil {
		c.Disposition, c.Payload = "schema_invalid", nil
	}
	return c
}

// validateResult checks a result record. The protocol does not count the two
// runtime fields against a record's field limit (VAL-6, ENC-25), and
// schema.ValidateResult does.
func (p *protocolProfile) validateResult(output recordschema.Record, values map[string]Value) error {
	if p == nil {
		return recordschema.ValidateResult(output, values)
	}
	return validateProtocolResult(output, values)
}

func validateProtocolResult(output recordschema.Record, values map[string]Value) error {
	valid, ok1 := values[recordschema.ResultValid]
	disposition, ok2 := values[recordschema.ResultDisposition]
	if !ok1 || !ok2 || len(values) != len(output)+2 {
		return errors.New("result fields differ")
	}
	if !valid.Valid() || valid.Kind != "bool" || !disposition.Valid() || disposition.Kind != "string" || len(disposition.Text) > recordschema.MaxDispositionBytes {
		return errors.New("result envelope")
	}
	payload := make(map[string]Value, len(output))
	for name, f := range output {
		v, ok := values[name]
		if !ok {
			return fmt.Errorf("missing result %q", name)
		}
		if !valid.Flag && !v.Equal(recordschema.Default(f)) {
			return fmt.Errorf("invalid result requires typed default %q", name)
		}
		payload[name] = v
	}
	if !valid.Flag {
		return nil
	}
	return output.Validate(payload)
}

// conflictingObservation refuses an admission whose observation identity is
// taken by different content. The protocol checks this before any reason to
// refuse the admission (OP-ADMIT-7).
func conflictingObservation(ctx context.Context, q queryer, d AdmissionDescriptor, l Limits) error {
	if d.Kind != "input" || isFenceDescriptor(d) {
		return nil
	}
	var raw []byte
	err := q.QueryRowContext(ctx, "SELECT descriptor FROM observations WHERE id=?", l.protocol.observationID(d.Kind, d.LogicalID)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !sameJSON(raw, l.protocol.observationFor(d, RunID{d.Target, 1})) {
		return ErrConflict
	}
	return nil
}

// checkRetainedNames checks the names Replay reads nowhere else.
func (p *protocolProfile) checkRetainedNames(ctx context.Context, q queryer) error {
	if p == nil {
		return nil
	}
	for _, query := range []string{"SELECT id FROM subjects", "SELECT source FROM permissions UNION SELECT target FROM permissions UNION SELECT operation FROM permissions UNION SELECT obligation FROM permissions"} {
		names, err := stringList(ctx, q, query)
		if err != nil {
			return err
		}
		if err = p.checkIdentifiers(names...); err != nil {
			return err
		}
	}
	return nil
}
