package executor

// Release formats (Phase 4E port, ALN-56). Each is the ordinary line, 3 or its
// asset-scoped form 17, plus the release tables of release.go, and each has a
// receipt-conflict promotion. They are explicit constants from the block 47-56
// reserved in docs/releases/format-registry.md, looked up in releaseFormats and
// never computed by offset. They are not the numbers research uses for the
// same protocol (research 120 and 121).
const (
	releaseSchema               = 47
	releaseConflictSchema       = 48
	scopedReleaseSchema         = 49
	scopedReleaseConflictSchema = 50

	// Peer settlement lines (port of alan-research ALN-83, research formats
	// 124 and 125): the release line plus adoption of a peer's stable answer
	// for an unknown send (peer_settlement.go). Assigned 2026-12-14 from the
	// reserved block in docs/releases/format-registry.md.
	peerSettlementSchema               = 51
	peerSettlementConflictSchema       = 52
	scopedPeerSettlementSchema         = 53
	scopedPeerSettlementConflictSchema = 54
)

// releaseFormats rows use drainFormat's fields: Base is the protocol whose
// tables and rules the store shares, Line the unscoped number with the same
// features, Unscoped the number without asset scopes, Promoted the number
// after the first retained losing receipt.
var releaseFormats = map[int]drainFormat{
	releaseSchema:               {SchemaVersion, SchemaVersion, releaseSchema, releaseConflictSchema, false, false},
	releaseConflictSchema:       {SchemaVersion, SchemaVersion + receiptConflictSchemaOffset, releaseConflictSchema, releaseConflictSchema, false, true},
	scopedReleaseSchema:         {SchemaVersion, SchemaVersion, releaseSchema, scopedReleaseConflictSchema, true, false},
	scopedReleaseConflictSchema: {SchemaVersion, SchemaVersion + receiptConflictSchemaOffset, releaseConflictSchema, scopedReleaseConflictSchema, true, true},

	peerSettlementSchema:               {SchemaVersion, SchemaVersion, peerSettlementSchema, peerSettlementConflictSchema, false, false},
	peerSettlementConflictSchema:       {SchemaVersion, SchemaVersion + receiptConflictSchemaOffset, peerSettlementConflictSchema, peerSettlementConflictSchema, false, true},
	scopedPeerSettlementSchema:         {SchemaVersion, SchemaVersion, peerSettlementSchema, scopedPeerSettlementConflictSchema, true, false},
	scopedPeerSettlementConflictSchema: {SchemaVersion, SchemaVersion + receiptConflictSchemaOffset, peerSettlementConflictSchema, scopedPeerSettlementConflictSchema, true, true},
}

// peerSettlementFormats are the release formats that also hold adoptions.
var peerSettlementFormats = map[int]bool{peerSettlementSchema: true, peerSettlementConflictSchema: true, scopedPeerSettlementSchema: true, scopedPeerSettlementConflictSchema: true}

// The reserved block is 47-56; keep every assigned number inside it.
const _ = uint(releaseSchema - 47)
const _ = uint(56 - scopedReleaseConflictSchema)
const _ = uint(56 - scopedPeerSettlementConflictSchema)

// isReleaseFormat includes the peer settlement formats 51-54, which carry the
// release tables and rules unchanged.
func isReleaseFormat(stored int) bool {
	_, ok := releaseFormats[stored]
	return ok
}

// tableFormat returns the row for a drain or release number.
func tableFormat(v int) (drainFormat, bool) {
	if f, ok := drainFormats[v]; ok {
		return f, true
	}
	f, ok := releaseFormats[v]
	return f, ok
}

// releaseCreationFormat is the number a new release store starts with.
func releaseCreationFormat(scoped bool) int {
	if scoped {
		return scopedReleaseSchema
	}
	return releaseSchema
}

func isPeerSettlementFormat(stored int) bool { return peerSettlementFormats[stored] }

// peerSettlementCreationFormat is the number a new peer settlement store
// starts with.
func peerSettlementCreationFormat(scoped bool) int {
	if scoped {
		return scopedPeerSettlementSchema
	}
	return peerSettlementSchema
}
