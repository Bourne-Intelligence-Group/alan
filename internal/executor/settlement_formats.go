package executor

// Settlement formats 146-157 (ALN-137), and the lines of the protocol formats
// 158-161 (protocol_store.go): the release and peer settlement lines
// with an admission log, list segments and admission order. Each keeps the
// tables and rules of an earlier line as its body, with these differences:
//
//   - release and peer settlement are independent. Formats 150-153 hold
//     adoptions but refuse ReleaseUnknown;
//   - the log also covers dispatch gates, releases, adoptions, retained
//     conflicts and late-result marks;
//   - a peer settlement store retains a route per capability, bound by the
//     log's store record, and adopts only a peer statement that applies to
//     the call (statement.go). The bodies 51-54 adopt an unchecked answer.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"unicode/utf8"

	"github.com/Bourne-Intelligence-Group/alan/internal/protocol"
)

// Settlement formats, registered in docs/releases/format-registry.md and in
// alan-research's registry.
const (
	releaseOrderedSchema                        = 146
	releaseOrderedConflictSchema                = 147
	scopedReleaseOrderedSchema                  = 148
	scopedReleaseOrderedConflictSchema          = 149
	statementOrderedSchema                      = 150
	statementOrderedConflictSchema              = 151
	scopedStatementOrderedSchema                = 152
	scopedStatementOrderedConflictSchema        = 153
	statementReleaseOrderedSchema               = 154
	statementReleaseOrderedConflictSchema       = 155
	scopedStatementReleaseOrderedSchema         = 156
	scopedStatementReleaseOrderedConflictSchema = 157
)

// The assigned block is 146-157; keep every number inside it.
const _ = uint(releaseOrderedSchema - 146)
const _ = uint(157 - scopedStatementReleaseOrderedConflictSchema)

const settlementSuffix = "/log-v1/segments-v1/admission-order-v1"

type settlementLine struct {
	admissionLine
	release, statements bool
}

var settlementLines = map[int]settlementLine{
	releaseOrderedSchema:               {admissionLine{"alan/release" + settlementSuffix, releaseSchema, releaseOrderedConflictSchema}, true, false},
	releaseOrderedConflictSchema:       {admissionLine{"alan/release" + settlementSuffix + "+receipt-conflict", releaseConflictSchema, 0}, true, false},
	scopedReleaseOrderedSchema:         {admissionLine{"alan/scoped-release" + settlementSuffix, scopedReleaseSchema, scopedReleaseOrderedConflictSchema}, true, false},
	scopedReleaseOrderedConflictSchema: {admissionLine{"alan/scoped-release" + settlementSuffix + "+receipt-conflict", scopedReleaseConflictSchema, 0}, true, false},

	statementOrderedSchema:               {admissionLine{"alan/peer-settlement" + settlementSuffix, peerSettlementSchema, statementOrderedConflictSchema}, false, true},
	statementOrderedConflictSchema:       {admissionLine{"alan/peer-settlement" + settlementSuffix + "+receipt-conflict", peerSettlementConflictSchema, 0}, false, true},
	scopedStatementOrderedSchema:         {admissionLine{"alan/scoped-peer-settlement" + settlementSuffix, scopedPeerSettlementSchema, scopedStatementOrderedConflictSchema}, false, true},
	scopedStatementOrderedConflictSchema: {admissionLine{"alan/scoped-peer-settlement" + settlementSuffix + "+receipt-conflict", scopedPeerSettlementConflictSchema, 0}, false, true},

	statementReleaseOrderedSchema:               {admissionLine{"alan/release-peer-settlement" + settlementSuffix, peerSettlementSchema, statementReleaseOrderedConflictSchema}, true, true},
	statementReleaseOrderedConflictSchema:       {admissionLine{"alan/release-peer-settlement" + settlementSuffix + "+receipt-conflict", peerSettlementConflictSchema, 0}, true, true},
	scopedStatementReleaseOrderedSchema:         {admissionLine{"alan/scoped-release-peer-settlement" + settlementSuffix, scopedPeerSettlementSchema, scopedStatementReleaseOrderedConflictSchema}, true, true},
	scopedStatementReleaseOrderedConflictSchema: {admissionLine{"alan/scoped-release-peer-settlement" + settlementSuffix + "+receipt-conflict", scopedPeerSettlementConflictSchema, 0}, true, true},

	// Protocol stores (protocol_store.go) have the conflict bodies from
	// creation, so they have no promotion.
	protocolSchema:                 {admissionLine{"alan/protocol" + settlementSuffix, SchemaVersion + receiptConflictSchemaOffset, 0}, false, false},
	protocolReleaseSchema:          {admissionLine{"alan/protocol-release" + settlementSuffix, releaseConflictSchema, 0}, true, false},
	protocolStatementSchema:        {admissionLine{"alan/protocol-peer-settlement" + settlementSuffix, peerSettlementConflictSchema, 0}, false, true},
	protocolStatementReleaseSchema: {admissionLine{"alan/protocol-release-peer-settlement" + settlementSuffix, peerSettlementConflictSchema, 0}, true, true},
}

func addSettlementLines() {
	for n, line := range settlementLines {
		admissionLines[n] = line.admissionLine
	}
}

func isSettlementLogFormat(physical int) bool {
	_, ok := settlementLines[physical]
	return ok
}

// settlementCreationFormat is the settlement format a new store starts with.
func settlementCreationFormat(release, statements, scoped bool) int {
	for n, line := range settlementLines {
		if hasTimers(n) {
			continue // only a timed program selects these
		}
		if line.release == release && line.statements == statements && line.promoted != 0 && hasAssetScopeFormat(line.body) == scoped {
			return n
		}
	}
	return 0
}

// permitsRelease reports whether a store with dispatch gates may release an
// unknown call. The earlier peer settlement lines (51-54) always may.
func permitsRelease(physical int) bool {
	line, ok := settlementLines[physical]
	return !ok || line.release
}

// adoptsStatements reports whether a store holds routes and adopts peer
// statements, rather than the unchecked answers of formats 51-54.
func adoptsStatements(physical int) bool { return settlementLines[physical].statements }

func adoptsStatementsIn(ctx context.Context, q queryer) (bool, error) {
	stored, err := physicalSchemaNumber(ctx, q)
	return adoptsStatements(stored), err
}

// PeerRoute names the one peer that can settle a capability's calls: the
// peer's namespace, and the subject and obligation the capability's adapter
// delivers to there (alan-protocol STATE-18).
type PeerRoute struct {
	Namespace  string
	Subject    string
	Obligation string
}

const peerRoutesDDL = `CREATE TABLE peer_routes(capability TEXT PRIMARY KEY, namespace TEXT NOT NULL, subject TEXT NOT NULL, obligation TEXT NOT NULL)`

// check reports why r cannot be a route of the store own. A protocol store's
// peer may be another implementation, whose namespace is any identifier.
func (r PeerRoute) check(own string, protocolStore bool) error {
	switch {
	case protocolStore && protocol.CheckIdentifier(r.Namespace) != nil, !protocolStore && !validNamespace(r.Namespace):
		return errors.New("its namespace is not a store namespace")
	case r.Namespace == own:
		return errors.New("it leads to the store itself")
	case r.Subject == "" || !utf8.ValidString(r.Subject) || r.Subject == InputFenceTarget:
		return errors.New("its subject is not a possible target")
	case r.Obligation == "" || !utf8.ValidString(r.Obligation):
		return errors.New("its obligation is invalid")
	}
	return nil
}

// createPeerRoutes retains the routes of a new store. They never change.
func createPeerRoutes(ctx context.Context, tx *sql.Tx, routes map[string]PeerRoute, own string, protocolStore bool) error {
	if _, err := tx.ExecContext(ctx, peerRoutesDDL); err != nil {
		return err
	}
	for _, capability := range slices.Sorted(maps.Keys(routes)) {
		r := routes[capability]
		if capability == "" || !utf8.ValidString(capability) {
			return errors.New("invalid peer route capability")
		}
		if err := r.check(own, protocolStore); err != nil {
			return fmt.Errorf("peer route for capability %q: %w", capability, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO peer_routes VALUES(?,?,?,?)", capability, r.Namespace, r.Subject, r.Obligation); err != nil {
			return err
		}
	}
	return nil
}

func readPeerRoutes(ctx context.Context, q queryer) (map[string]PeerRoute, error) {
	rows, err := q.QueryContext(ctx, "SELECT capability,namespace,subject,obligation FROM peer_routes")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]PeerRoute{}
	for rows.Next() {
		var capability string
		var r PeerRoute
		if err = rows.Scan(&capability, &r.Namespace, &r.Subject, &r.Obligation); err != nil {
			return nil, err
		}
		out[capability] = r
	}
	return out, rows.Err()
}

// validatePeerRoutes checks the retained routes. The store record of the
// admission log binds them.
func validatePeerRoutes(ctx context.Context, q queryer, namespace string) (map[string]PeerRoute, error) {
	routes, err := readPeerRoutes(ctx, q)
	if err != nil {
		return nil, err
	}
	physical, err := physicalSchemaNumber(ctx, q)
	if err != nil {
		return nil, err
	}
	for capability, r := range routes {
		if capability == "" || r.check(namespace, isProtocolFormat(physical)) != nil {
			return nil, corrupt("peer route for capability %q", capability)
		}
	}
	return routes, nil
}

// peerRoutesDigestField encodes every route, in capability order, for the
// store record of the admission log.
func peerRoutesDigestField(ctx context.Context, q queryer) ([]byte, error) {
	routes, err := readPeerRoutes(ctx, q)
	if err != nil {
		return nil, err
	}
	fields := [][]byte{}
	for _, capability := range slices.Sorted(maps.Keys(routes)) {
		r := routes[capability]
		fields = append(fields, encodeAdmission([]byte(capability), []byte(r.Namespace), []byte(r.Subject), []byte(r.Obligation)))
	}
	return append([]byte{}, encodeAdmission(fields...)...), nil
}

// checkSettlementProvision checks the settlement options of a provision that
// will be created in format physical.
func checkSettlementProvision(p Provision, physical int) error {
	if len(p.PeerRoutes) == 0 || adoptsStatements(physical) {
		return nil
	}
	if !p.PeerSettlement {
		return errors.New("PeerRoutes needs PeerSettlement")
	}
	return fmt.Errorf("format %d cannot hold peer routes: %w", physical, ErrVersion)
}

// settlementRecords are the log records only settlement formats have: for
// each kind, the query that reads its row by operation and the one that lists
// the operations.
type settlementRecord struct{ row, list string }

var settlementRecords = map[string]settlementRecord{
	"gate":     {"SELECT intent_id,epoch FROM dispatch_gates WHERE intent_id=?", "SELECT intent_id,0,0 FROM dispatch_gates"},
	"release":  {"SELECT intent_id,decision,descriptor,observation_id FROM unknown_releases WHERE intent_id=?", "SELECT intent_id,0,0 FROM unknown_releases"},
	"late":     {"SELECT l.intent_id,r.descriptor FROM late_results l JOIN adapter_results r ON r.intent_id=l.intent_id WHERE l.intent_id=?", "SELECT intent_id,0,0 FROM late_results"},
	"adoption": {"SELECT intent_id,decision,descriptor,observation_id FROM peer_adoptions WHERE intent_id=?", "SELECT intent_id,0,0 FROM peer_adoptions"},
	"conflict": {"SELECT position,intent_id,descriptor FROM peer_adoption_conflicts WHERE intent_id=? AND position=?", "SELECT intent_id,position,0 FROM peer_adoption_conflicts"},
	// A call that its deadline withdrew before it was sent (170-173).
	"withdraw": {"SELECT intent_id,subject,generation,sequence,observation_id FROM withdrawn_calls WHERE intent_id=?", "SELECT intent_id,0,0 FROM withdrawn_calls"},
	// A late result of an adopted call.
	"peer-late": {"SELECT l.intent_id,r.descriptor FROM peer_late_results l JOIN adapter_results r ON r.intent_id=l.intent_id WHERE l.intent_id=?", "SELECT intent_id,0,0 FROM peer_late_results"},
}

// settlementRecordKinds are the kinds a format logs, in a fixed order.
func settlementRecordKinds(physical int) []string {
	line, ok := settlementLines[physical]
	switch {
	case !ok, !line.release && !line.statements:
		return nil
	case line.statements:
		return []string{"gate", "release", "late", "adoption", "conflict", "peer-late"}
	}
	if hasCallTimers(physical) {
		return []string{"gate", "release", "late", "withdraw"}
	}
	return []string{"gate", "release", "late"}
}
