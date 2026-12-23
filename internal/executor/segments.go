package executor

// List segments: formats 126-135 (CX-20261215-1, Step 1 "C2", ALN-104).
//
// A list-segment format is an admission-log format (110-119) whose history
// rows, intent descriptors and attempt descriptors keep each list value's
// items once, in an append-only segment per run and list name, instead of a
// full copy in every row. A stored document is a skeleton: the canonical JSON
// with every list value's item array emptied ("List":[]). Its lists are
// referenced, in skeleton order, by list_refs rows naming a segment prefix
// and the chain value at its end. Reading a document splices the exact item
// bytes back, so every reader sees the bytes the twin format stores, and the
// admission log and every digest cover those reconstructed bytes.
//
// Each item carries a running SHA-256 chain. A read recomputes the chain over
// the items it splices and compares it with the reference, so an edited,
// missing or extra item fails with ErrCorrupt; a missing item is never read
// as a shorter list. Nothing here dispatches or decides an outcome.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json/jsontext"
	"errors"
	"strconv"
	"strings"
)

// List-segment formats, registered in docs/releases/format-registry.md and
// in alan-research's registry (ALN-104). Each is the twin of an
// admission-log format with the same body and rules.
const (
	ordinarySegmentSchema                       = 126
	compositionDrainSegmentSchema               = 127
	reconciliationDrainSegmentSchema            = 128
	ordinarySegmentConflictSchema               = 129
	compositionDrainSegmentConflictSchema       = 130
	reconciliationDrainSegmentConflictSchema    = 131
	scopedOrdinarySegmentSchema                 = 132
	scopedOrdinarySegmentConflictSchema         = 133
	scopedCompositionDrainSegmentSchema         = 134
	scopedCompositionDrainSegmentConflictSchema = 135
)

// The assigned block is 126-135; keep every number inside it.
const _ = uint(ordinarySegmentSchema - 126)
const _ = uint(135 - scopedCompositionDrainSegmentConflictSchema)

// segmentTwins maps each list-segment format to its admission-log twin.
var segmentTwins = map[int]int{
	ordinarySegmentSchema:                       ordinaryLogSchema,
	compositionDrainSegmentSchema:               compositionDrainLogSchema,
	reconciliationDrainSegmentSchema:            reconciliationDrainLogSchema,
	ordinarySegmentConflictSchema:               ordinaryLogConflictSchema,
	compositionDrainSegmentConflictSchema:       compositionDrainLogConflictSchema,
	reconciliationDrainSegmentConflictSchema:    reconciliationDrainLogConflictSchema,
	scopedOrdinarySegmentSchema:                 scopedOrdinaryLogSchema,
	scopedOrdinarySegmentConflictSchema:         scopedOrdinaryLogConflictSchema,
	scopedCompositionDrainSegmentSchema:         scopedCompositionDrainLogSchema,
	scopedCompositionDrainSegmentConflictSchema: scopedCompositionDrainLogConflictSchema,
}

func init() {
	// A segment format is an admission-log line with its own lineage and
	// its own promotion; everything else is its twin's.
	for n, twin := range segmentTwins {
		line := admissionLines[twin]
		promoted := 0
		if line.promoted != 0 {
			promoted = segmentFormatFor(line.promoted)
		}
		admissionLines[n] = admissionLine{lineageWith(line.lineage, "/segments-v1"), line.body, promoted}
	}
	addOrderedLines()
	addSettlementLines()
	addTimedLines()
	addUpgradeLines()
}

// lineageWith adds a suffix to a lineage marker, before any "+receipt-conflict".
func lineageWith(lineage, suffix string) string {
	line, conflict, promoted := strings.Cut(lineage, "+")
	if promoted {
		return line + suffix + "+" + conflict
	}
	return line + suffix
}

// segmentFormatFor maps an admission-log format to its list-segment twin, or 0.
func segmentFormatFor(logged int) int {
	for n, twin := range segmentTwins {
		if twin == logged {
			return n
		}
	}
	return 0
}

// hasListSegments reports whether a stored number keeps list segments: the
// segment formats, their admission-order twins, the settlement formats, the
// timed formats and the upgrade formats.
func hasListSegments(physical int) bool {
	if isSettlementLogFormat(physical) {
		return true
	}
	if twin, ok := timedTwins[physical]; ok {
		physical = twin
	}
	if twin, ok := upgradeTwins[physical]; ok {
		physical = twin
	}
	if twin, ok := orderedTwins[physical]; ok {
		physical = twin
	}
	_, ok := segmentTwins[physical]
	return ok
}

// segmentedStore reports whether q's store keeps list segments.
func segmentedStore(ctx context.Context, q queryer) (bool, error) {
	n, err := physicalSchemaNumber(ctx, q)
	return hasListSegments(n), err
}

const listSegmentSchema = `
CREATE TABLE list_segments(segment INTEGER PRIMARY KEY CHECK(segment>0), subject TEXT NOT NULL, generation INTEGER NOT NULL CHECK(generation>0), name TEXT NOT NULL);
CREATE INDEX list_segments_by_name ON list_segments(subject,generation,name,segment);
CREATE TABLE list_items(segment INTEGER NOT NULL REFERENCES list_segments(segment), idx INTEGER NOT NULL CHECK(idx>=0), item BLOB NOT NULL, chain BLOB NOT NULL CHECK(length(chain)=32), PRIMARY KEY(segment,idx)) WITHOUT ROWID;
CREATE TABLE list_refs(doc TEXT NOT NULL, ordinal INTEGER NOT NULL CHECK(ordinal>=0), segment INTEGER NOT NULL REFERENCES list_segments(segment), length INTEGER NOT NULL CHECK(length>=0), chain BLOB NOT NULL CHECK(length(chain)=32), PRIMARY KEY(doc,ordinal)) WITHOUT ROWID;
`

const listChainTag = "alan/list-chain/v1"

var emptyListChain = sha256.Sum256([]byte(listChainTag))

func listChain(previous [32]byte, item []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte(listChainTag))
	h.Write(previous[:])
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(item))))
	h.Write(item)
	var out [32]byte
	h.Sum(out[:0])
	return out
}

// Document identities in list_refs.
func historySuccessorDoc(id RunID, seq int64) string {
	return identity("list-doc", "history-successor", id.Subject, id.Generation, seq)
}
func historyIntentsDoc(id RunID, seq int64) string {
	return identity("list-doc", "history-intents", id.Subject, id.Generation, seq)
}
func intentDoc(id string) string         { return identity("list-doc", "intent", id) }
func attemptDoc(id string) string        { return identity("list-doc", "attempt", id) }
func adapterAttemptDoc(id string) string { return identity("list-doc", "adapter-attempt", id) }

// listValue is one list value lifted out of a document: the item bytes and
// the name it is tracked under (the last non-numeric element of its path).
type listValue struct {
	name  string
	items [][]byte
}

// splitLists returns raw with every list value's item array emptied, and the
// lifted lists in document order. A list value is an object whose "Kind" is
// "list" and that has a "List" array; its items are not descended into.
func splitLists(raw []byte) ([]byte, []listValue, error) {
	var lists []listValue
	out, err := walkLists(raw, func(path string, items [][]byte) ([][]byte, error) {
		lists = append(lists, listValue{name: listName(path), items: items})
		return nil, nil
	})
	return out, lists, err
}

// joinLists is the inverse of splitLists: it fills each emptied item array
// of skeleton, in order. Every array it fills must be empty in skeleton.
func joinLists(skeleton []byte, items [][][]byte) ([]byte, error) {
	i := 0
	out, err := walkLists(skeleton, func(_ string, have [][]byte) ([][]byte, error) {
		if len(have) != 0 || i >= len(items) {
			return nil, corrupt("list skeleton does not match its references")
		}
		i++
		return items[i-1], nil
	})
	if err == nil && i != len(items) {
		err = corrupt("list skeleton does not match its references")
	}
	return out, err
}

func listName(path string) string {
	parts := strings.Split(path, ".")
	for i := len(parts) - 1; i >= 0; i-- {
		if p := parts[i]; p != "" && (p[0] < '0' || p[0] > '9') {
			return p
		}
	}
	return path
}

// walkLists copies raw byte for byte, except that each list value's item
// array is replaced by the items replace returns for it.
func walkLists(raw []byte, replace func(path string, items [][]byte) ([][]byte, error)) ([]byte, error) {
	d := jsontext.NewDecoder(bytes.NewReader(raw), jsontext.AllowDuplicateNames(false))
	var out bytes.Buffer
	out.Grow(len(raw))
	if err := walkValue(d, raw, &out, "", replace); err != nil {
		return nil, corrupt("list document: %v", err)
	}
	if _, err := d.ReadToken(); err == nil {
		return nil, corrupt("list document: trailing JSON")
	}
	return out.Bytes(), nil
}

func walkValue(d *jsontext.Decoder, raw []byte, out *bytes.Buffer, path string, replace func(string, [][]byte) ([][]byte, error)) error {
	copySince := func(start int64) { out.Write(raw[start:d.InputOffset()]) }
	switch d.PeekKind() {
	case '{':
		start := d.InputOffset()
		if _, err := d.ReadToken(); err != nil {
			return err
		}
		copySince(start)
		isList := false
		for d.PeekKind() != '}' {
			before := d.InputOffset()
			name, err := d.ReadToken()
			if err != nil {
				return err
			}
			copySince(before)
			key := name.String()
			child := key
			if path != "" {
				child = path + "." + key
			}
			switch {
			case key == "List" && isList && d.PeekKind() == '[':
				at := d.InputOffset()
				if _, err = d.ReadToken(); err != nil {
					return err
				}
				span := raw[at:d.InputOffset()]
				out.Write(span[:len(span)-1]) // whitespace before '['
				var items [][]byte
				for d.PeekKind() != ']' {
					v, err := d.ReadValue()
					if err != nil {
						return err
					}
					items = append(items, bytes.Clone(v))
				}
				if _, err = d.ReadToken(); err != nil {
					return err
				}
				items, err = replace(path, items)
				if err != nil {
					return err
				}
				out.WriteByte('[')
				for j, item := range items {
					if j > 0 {
						out.WriteByte(',')
					}
					out.Write(item)
				}
				out.WriteByte(']')
			case key == "Kind" && d.PeekKind() == '"':
				at := d.InputOffset()
				v, err := d.ReadValue()
				if err != nil {
					return err
				}
				copySince(at)
				isList = string(v) == `"list"`
			default:
				if err := walkValue(d, raw, out, child, replace); err != nil {
					return err
				}
			}
		}
		start = d.InputOffset()
		if _, err := d.ReadToken(); err != nil {
			return err
		}
		copySince(start)
		return nil
	case '[':
		start := d.InputOffset()
		if _, err := d.ReadToken(); err != nil {
			return err
		}
		copySince(start)
		for i := 0; d.PeekKind() != ']'; i++ {
			if err := walkValue(d, raw, out, path+"."+strconv.Itoa(i), replace); err != nil {
				return err
			}
		}
		start = d.InputOffset()
		if _, err := d.ReadToken(); err != nil {
			return err
		}
		copySince(start)
		return nil
	default:
		start := d.InputOffset()
		if _, err := d.ReadValue(); err != nil {
			return err
		}
		copySince(start)
		return nil
	}
}

// --- writing ---

type execQueryer interface {
	queryer
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type segmentKey struct {
	run  RunID
	name string
}

// segmentTail is a writer's view of a run's current segment for one name:
// its id and the chain value after each item. It is a cache only: every use
// first checks it against the committed rows (writeList), so a rolled-back
// transaction, a reopen or an out-of-band write makes it reload, never lie.
type segmentTail struct {
	id     int64
	chains [][32]byte
}

// segmentCache is owned by a Store and used under its mutex.
type segmentCache map[segmentKey]*segmentTail

// storeDocument writes raw's lists as segment references under doc and
// returns the skeleton to store in raw's place.
func storeDocument(ctx context.Context, tx execQueryer, cache segmentCache, run RunID, doc string, raw []byte) ([]byte, error) {
	skeleton, lists, err := splitLists(raw)
	if err != nil {
		return nil, err
	}
	for i, l := range lists {
		seg, n, chain, err := writeList(ctx, tx, cache, segmentKey{run, l.name}, l.items)
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO list_refs VALUES(?,?,?,?,?)", doc, i, seg, n, chain[:]); err != nil {
			return nil, err
		}
	}
	return skeleton, nil
}

// writeList makes items a prefix of a segment of key: the current one if
// its items and items agree on their common prefix, else a new one. It
// appends only the items the segment lacks.
func writeList(ctx context.Context, tx execQueryer, cache segmentCache, key segmentKey, items [][]byte) (int64, int, [32]byte, error) {
	tail, err := currentSegment(ctx, tx, cache, key)
	if err != nil {
		return 0, 0, [32]byte{}, err
	}
	chains := make([][32]byte, len(items))
	previous := emptyListChain
	for i, item := range items {
		previous = listChain(previous, item)
		chains[i] = previous
	}
	common := min(len(items), len(tail.chains))
	if tail.id == 0 || (common > 0 && chains[common-1] != tail.chains[common-1]) {
		var id int64
		if err = tx.QueryRowContext(ctx, "SELECT coalesce(max(segment),0)+1 FROM list_segments").Scan(&id); err != nil {
			return 0, 0, [32]byte{}, err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO list_segments VALUES(?,?,?,?)", id, key.run.Subject, key.run.Generation, key.name); err != nil {
			return 0, 0, [32]byte{}, err
		}
		tail = &segmentTail{id: id}
		if cache != nil {
			cache[key] = tail
		}
	}
	for i := len(tail.chains); i < len(items); i++ {
		if _, err = tx.ExecContext(ctx, "INSERT INTO list_items VALUES(?,?,?,?)", tail.id, i, items[i], chains[i][:]); err != nil {
			return 0, 0, [32]byte{}, err
		}
		tail.chains = append(tail.chains, chains[i])
	}
	end := emptyListChain
	if len(items) > 0 {
		end = chains[len(items)-1]
	}
	return tail.id, len(items), end, nil
}

// currentSegment returns key's newest segment, from cache when the cache
// still matches the committed rows (the newest segment id and its last item),
// otherwise reloaded. A key without a segment yields id 0.
func currentSegment(ctx context.Context, q queryer, cache segmentCache, key segmentKey) (*segmentTail, error) {
	var id sql.NullInt64
	if err := q.QueryRowContext(ctx, "SELECT max(segment) FROM list_segments WHERE subject=? AND generation=? AND name=?", key.run.Subject, key.run.Generation, key.name).Scan(&id); err != nil {
		return nil, err
	}
	if !id.Valid {
		if cache != nil {
			delete(cache, key)
		}
		return &segmentTail{}, nil
	}
	if t, ok := cache[key]; ok && t.id == id.Int64 {
		var last int64
		var chain []byte
		err := q.QueryRowContext(ctx, "SELECT idx,chain FROM list_items WHERE segment=? ORDER BY idx DESC LIMIT 1", id.Int64).Scan(&last, &chain)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if len(t.chains) == 0 {
				return t, nil
			}
		case err != nil:
			return nil, err
		case int64(len(t.chains)) == last+1 && bytes.Equal(chain, t.chains[last][:]):
			return t, nil
		}
	}
	t := &segmentTail{id: id.Int64}
	rows, err := q.QueryContext(ctx, "SELECT idx,chain FROM list_items WHERE segment=? ORDER BY idx", id.Int64)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var idx int64
		var chain []byte
		if err = rows.Scan(&idx, &chain); err != nil {
			return nil, err
		}
		if idx != int64(len(t.chains)) || len(chain) != 32 {
			return nil, corrupt("list segment %d is not contiguous", id.Int64)
		}
		t.chains = append(t.chains, [32]byte(chain))
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if cache != nil {
		cache[key] = t
	}
	return t, nil
}

// --- reading ---

// loadDocument reconstructs the document stored as skeleton under doc. In a
// store without list segments it returns skeleton unchanged.
func loadDocument(ctx context.Context, q queryer, doc string, skeleton []byte) ([]byte, error) {
	segmented, err := segmentedStore(ctx, q)
	if err != nil || !segmented {
		return skeleton, err
	}
	return joinDocument(ctx, q, doc, skeleton)
}

type listRef struct {
	segment int64
	length  int
	chain   []byte
}

func joinDocument(ctx context.Context, q queryer, doc string, skeleton []byte) ([]byte, error) {
	rows, err := q.QueryContext(ctx, "SELECT ordinal,segment,length,chain FROM list_refs WHERE doc=? ORDER BY ordinal", doc)
	if err != nil {
		return nil, err
	}
	var refs []listRef
	for rows.Next() {
		var ordinal int
		var r listRef
		if err = rows.Scan(&ordinal, &r.segment, &r.length, &r.chain); err != nil {
			rows.Close()
			return nil, err
		}
		if ordinal != len(refs) {
			rows.Close()
			return nil, corrupt("list references of %s are not contiguous", doc)
		}
		refs = append(refs, r)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	items := make([][][]byte, len(refs))
	for i, r := range refs {
		if items[i], err = readSegmentPrefix(ctx, q, r); err != nil {
			return nil, err
		}
	}
	return joinLists(skeleton, items)
}

// readSegmentPrefix reads the first r.length items of r.segment and checks
// their chain, stored and recomputed, against the reference.
func readSegmentPrefix(ctx context.Context, q queryer, r listRef) ([][]byte, error) {
	rows, err := q.QueryContext(ctx, "SELECT idx,item,chain FROM list_items WHERE segment=? AND idx<? ORDER BY idx", r.segment, r.length)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([][]byte, 0, r.length)
	chain := emptyListChain
	for rows.Next() {
		var idx int
		var item, stored []byte
		if err = rows.Scan(&idx, &item, &stored); err != nil {
			return nil, err
		}
		chain = listChain(chain, item)
		if idx != len(items) || !bytes.Equal(stored, chain[:]) {
			return nil, corrupt("list segment %d item %d", r.segment, idx)
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	if len(items) != r.length || !bytes.Equal(r.chain, chain[:]) {
		return nil, corrupt("list segment %d does not match its reference (%d of %d items)", r.segment, len(items), r.length)
	}
	return items, nil
}

// joinScannedDocuments reconstructs the segmented columns of rows scanned
// whole (scanInspectionTable), so inspection sees the twin format's bytes.
func joinScannedDocuments(ctx context.Context, q queryer, table string, records []map[string]any) error {
	type column struct {
		name string
		doc  func(map[string]any) (string, bool)
	}
	str := func(r map[string]any, k string) (string, bool) { v, ok := r[k].(string); return v, ok }
	num := func(r map[string]any, k string) (int64, bool) { v, ok := r[k].(int64); return v, ok }
	historyDoc := func(f func(RunID, int64) string) func(map[string]any) (string, bool) {
		return func(r map[string]any) (string, bool) {
			subject, ok1 := str(r, "subject")
			generation, ok2 := num(r, "generation")
			sequence, ok3 := num(r, "sequence")
			return f(RunID{subject, generation}, sequence), ok1 && ok2 && ok3
		}
	}
	byKey := func(key string, f func(string) string) func(map[string]any) (string, bool) {
		return func(r map[string]any) (string, bool) { v, ok := str(r, key); return f(v), ok }
	}
	var columns []column
	switch table {
	case "history":
		columns = []column{{"successor", historyDoc(historySuccessorDoc)}, {"intents", historyDoc(historyIntentsDoc)}}
	case "intents":
		columns = []column{{"descriptor", byKey("id", intentDoc)}}
	case "attempts":
		columns = []column{{"descriptor", byKey("id", attemptDoc)}}
	case "adapter_attempts":
		columns = []column{{"descriptor", byKey("intent_id", adapterAttemptDoc)}}
	default:
		return nil
	}
	if len(records) == 0 {
		return nil
	}
	segmented, err := segmentedStore(ctx, q)
	if err != nil || !segmented {
		return err
	}
	for _, r := range records {
		for _, c := range columns {
			doc, ok := c.doc(r)
			skeleton, ok2 := str(r, c.name)
			if !ok || !ok2 {
				return corrupt("segmented %s row without identity", table)
			}
			raw, err := joinDocument(ctx, q, doc, []byte(skeleton))
			if err != nil {
				return err
			}
			r[c.name] = string(raw)
		}
	}
	return nil
}

// validateListSegments checks the segment tables as a whole, for Replay and
// Open: every segment's items are contiguous from 0, every item lies inside
// some reference (no orphans), every segment is referenced, and every
// reference belongs to a retained row and points into a segment of that
// row's run. Each reference's own content is checked when its row is
// reconstructed (readSegmentPrefix).
func validateListSegments(ctx context.Context, q queryer) error {
	if err := admissionGate(ctx, q); err != nil {
		return err
	}
	segmented, err := segmentedStore(ctx, q)
	if err != nil || !segmented {
		return err
	}
	var bad int
	if err = q.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT s.segment, coalesce(i.n,0) AS n, coalesce(i.top,-1) AS top, coalesce(r.longest,-1) AS longest
		FROM list_segments s
		LEFT JOIN (SELECT segment, count(*) AS n, max(idx) AS top FROM list_items GROUP BY segment) i ON i.segment=s.segment
		LEFT JOIN (SELECT segment, max(length) AS longest FROM list_refs GROUP BY segment) r ON r.segment=s.segment)
		WHERE top+1 != n OR longest != n`).Scan(&bad); err != nil {
		return err
	}
	if bad != 0 {
		return corrupt("%d list segments are not contiguous, unreferenced or hold unreferenced items", bad)
	}
	var stray int
	if err = q.QueryRowContext(ctx, `SELECT count(*) FROM list_items WHERE segment NOT IN (SELECT segment FROM list_segments)`).Scan(&stray); err != nil {
		return err
	}
	if stray != 0 {
		return corrupt("%d list items outside every segment", stray)
	}
	// Each retained row's documents, with the run that owns the row.
	docs := map[string]RunID{}
	add := func(query string, scan func(*sql.Rows) error) error {
		rows, err := q.QueryContext(ctx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			if err = scan(rows); err != nil {
				return err
			}
		}
		return rows.Err()
	}
	err = add("SELECT subject,generation,sequence FROM history", func(r *sql.Rows) error {
		var id RunID
		var seq int64
		err := r.Scan(&id.Subject, &id.Generation, &seq)
		docs[historySuccessorDoc(id, seq)], docs[historyIntentsDoc(id, seq)] = id, id
		return err
	})
	for _, t := range []struct {
		query string
		doc   func(string) string
	}{
		{"SELECT id,subject,generation FROM intents", intentDoc},
		{"SELECT a.id,i.subject,i.generation FROM attempts a JOIN intents i ON i.id=a.intent_id", attemptDoc},
		{"SELECT a.intent_id,i.subject,i.generation FROM adapter_attempts a JOIN intents i ON i.id=a.intent_id", adapterAttemptDoc},
	} {
		if err == nil {
			err = add(t.query, func(r *sql.Rows) error {
				var id string
				var run RunID
				err := r.Scan(&id, &run.Subject, &run.Generation)
				docs[t.doc(id)] = run
				return err
			})
		}
	}
	if err != nil {
		return err
	}
	// Every reference belongs to a retained row and to a segment of that
	// row's run, so a run's rows never read another run's items.
	rows, err := q.QueryContext(ctx, "SELECT r.doc,s.subject,s.generation FROM list_refs r LEFT JOIN list_segments s ON s.segment=r.segment")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var doc string
		var subject sql.NullString
		var generation sql.NullInt64
		if err = rows.Scan(&doc, &subject, &generation); err != nil {
			return err
		}
		owner, ok := docs[doc]
		if !ok {
			return corrupt("list references for no retained row")
		}
		if !subject.Valid || owner != (RunID{subject.String, generation.Int64}) {
			return corrupt("list reference of %s outside its run's segments", doc)
		}
	}
	return rows.Err()
}
