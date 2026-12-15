//go:build storagestudy

package storagestudy

import (
	"bytes"
	"compress/flate"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// Row is one committed history row: the successor projection and the
// reduction's intents, each split into skeleton and list item arrays.
//
// Prefix, when non-nil, carries what the producer knows structurally: for the
// i-th list (successor lists first, then intent lists), Prefix[i] is the
// number of leading items known to equal the current value of the list with
// the same name, or -1 when unknown. A reducer knows this from the operation
// it applied (an append keeps the whole prior list); a parser does not, and
// then the representation compares bytes itself.
type Row struct {
	Run       string
	Seq       int64
	Succ, Int Doc
	Prefix    []int
}

// Materialize returns the canonical bytes of the row.
func (r Row) Materialize() (succ, intents []byte, err error) {
	if succ, err = Join(r.Succ.Skeleton, items(r.Succ.Lists)); err != nil {
		return nil, nil, err
	}
	intents, err = Join(r.Int.Skeleton, items(r.Int.Lists))
	return succ, intents, err
}

func items(ls []List) [][][]byte {
	out := make([][][]byte, len(ls))
	for i, l := range ls {
		out[i] = l.Items
	}
	return out
}

// allLists returns the successor lists followed by the intent lists.
func (r Row) allLists() []List { return append(append([]List{}, r.Succ.Lists...), r.Int.Lists...) }

// ListName is the name a list is tracked under: the last non-numeric path
// element ("Data.transcript" and "0.Payload.transcript" are both
// "transcript"), so a model request that carries the transcript shares the
// transcript's storage.
func ListName(path string) string {
	parts := strings.Split(path, ".")
	for i := len(parts) - 1; i >= 0; i-- {
		if p := parts[i]; p != "" && (p[0] < '0' || p[0] > '9') {
			return p
		}
	}
	return path
}

// Repr is a history representation. Commit writes one row inside tx; Read
// reconstructs a row's canonical bytes; Verify checks one row's integrity
// against what Commit recorded. Reset drops any in-memory state, as a writer
// must after a rolled-back transaction or a reopen.
type Repr interface {
	Name() string
	Schema() []string
	Commit(ctx context.Context, tx *sql.Tx, r Row) error
	Read(ctx context.Context, q Queryer, run string, seq int64) (succ, intents []byte, err error)
	Verify(ctx context.Context, q Queryer, run string, seq int64) error
	Reset()
}

type Queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

var ErrCorrupt = errors.New("corrupt history representation")

func digest(parts ...[]byte) []byte {
	h := sha256.New()
	for _, p := range parts {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(p)))
		h.Write(n[:])
		h.Write(p)
	}
	return h.Sum(nil)
}

// ---------------------------------------------------------------- C1

// Full is the current representation: every row retains its full successor
// and intents. The digest column stands for the admission-log record, which
// today hashes the full row.
type Full struct{ Compress bool }

func (f Full) Name() string {
	if f.Compress {
		return "C1z-full-flate"
	}
	return "C1-full"
}
func (Full) Schema() []string {
	return []string{"CREATE TABLE h1 (run TEXT NOT NULL, seq INTEGER NOT NULL, successor BLOB NOT NULL, intents BLOB NOT NULL, digest BLOB NOT NULL, PRIMARY KEY(run,seq))"}
}
func (f Full) Commit(ctx context.Context, tx *sql.Tx, r Row) error {
	succ, intents, err := r.Materialize()
	if err != nil {
		return err
	}
	d := digest(succ, intents)
	if f.Compress {
		succ, intents = deflate(succ), deflate(intents)
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO h1 VALUES(?,?,?,?,?)", r.Run, r.Seq, succ, intents, d)
	return err
}
func (f Full) Read(ctx context.Context, q Queryer, run string, seq int64) ([]byte, []byte, error) {
	var s, i []byte
	if err := q.QueryRowContext(ctx, "SELECT successor,intents FROM h1 WHERE run=? AND seq=?", run, seq).Scan(&s, &i); err != nil {
		return nil, nil, err
	}
	if f.Compress {
		return inflate(s), inflate(i), nil
	}
	return s, i, nil
}
func (f Full) Verify(ctx context.Context, q Queryer, run string, seq int64) error {
	s, i, err := f.Read(ctx, q, run, seq)
	if err != nil {
		return err
	}
	var d []byte
	if err := q.QueryRowContext(ctx, "SELECT digest FROM h1 WHERE run=? AND seq=?", run, seq).Scan(&d); err != nil {
		return err
	}
	if !bytes.Equal(d, digest(s, i)) {
		return ErrCorrupt
	}
	return nil
}
func (Full) Reset() {}

func deflate(b []byte) []byte {
	var buf bytes.Buffer
	w, _ := flate.NewWriter(&buf, flate.DefaultCompression)
	w.Write(b)
	w.Close()
	return buf.Bytes()
}
func inflate(b []byte) []byte {
	out, _ := io.ReadAll(flate.NewReader(bytes.NewReader(b)))
	return out
}

// ---------------------------------------------------------------- C2

// Segments persists each list item once, in an append-only segment per
// (run, list name). A row keeps its skeletons and, for each list, the segment
// and length it references. A list that does not extend its segment starts a
// new one. Each segment item carries a running chain value, so a row's digest
// covers its whole content in O(skeleton) work.
type Segments struct {
	segs   map[string]*segment // run + "\x00" + name
	nextID int64
}

type segment struct {
	id     int64
	items  [][]byte
	chains [][]byte
}

func NewSegments() *Segments { return &Segments{segs: map[string]*segment{}} }

func (*Segments) Name() string { return "C2-segments" }
func (*Segments) Schema() []string {
	return []string{
		"CREATE TABLE seg_items (seg INTEGER NOT NULL, idx INTEGER NOT NULL, item BLOB NOT NULL, chain BLOB NOT NULL, PRIMARY KEY(seg,idx)) WITHOUT ROWID",
		"CREATE TABLE segs (seg INTEGER PRIMARY KEY, run TEXT NOT NULL, name TEXT NOT NULL)",
		"CREATE TABLE h2 (run TEXT NOT NULL, seq INTEGER NOT NULL, skel BLOB NOT NULL, iskel BLOB NOT NULL, refs BLOB NOT NULL, digest BLOB NOT NULL, PRIMARY KEY(run,seq))",
	}
}

func (s *Segments) Reset() { s.segs = map[string]*segment{}; s.nextID = 0 }

func (s *Segments) load(ctx context.Context, tx *sql.Tx, run, name string) (*segment, error) {
	key := run + "\x00" + name
	if g, ok := s.segs[key]; ok {
		return g, nil
	}
	if s.nextID == 0 {
		if err := tx.QueryRowContext(ctx, "SELECT coalesce(max(seg),0)+1 FROM segs").Scan(&s.nextID); err != nil {
			return nil, err
		}
	}
	g := &segment{}
	var id sql.NullInt64
	if err := tx.QueryRowContext(ctx, "SELECT max(seg) FROM segs WHERE run=? AND name=?", run, name).Scan(&id); err != nil {
		return nil, err
	}
	if id.Valid {
		g.id = id.Int64
		rows, err := tx.QueryContext(ctx, "SELECT item,chain FROM seg_items WHERE seg=? ORDER BY idx", id.Int64)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var it, ch []byte
			rows.Scan(&it, &ch)
			g.items, g.chains = append(g.items, it), append(g.chains, ch)
		}
		rows.Close()
	}
	s.segs[key] = g
	return g, nil
}

func (s *Segments) Commit(ctx context.Context, tx *sql.Tx, r Row) error {
	lists := r.allLists()
	type ref struct {
		Seg   int64
		N     int
		Chain []byte
	}
	refs := make([]ref, len(lists))
	for i, l := range lists {
		name := ListName(l.Path)
		g, err := s.load(ctx, tx, r.Run, name)
		if err != nil {
			return err
		}
		k := -1
		if r.Prefix != nil {
			k = r.Prefix[i]
		}
		if k < 0 || k > len(g.items) {
			k = commonPrefix(g.items, l.Items)
		}
		if g.id == 0 || k < min(len(g.items), len(l.Items)) {
			// Not an extension (or a first use): start a new segment.
			g = &segment{id: s.nextID}
			s.nextID++
			s.segs[r.Run+"\x00"+name] = g
			if _, err := tx.ExecContext(ctx, "INSERT INTO segs VALUES(?,?,?)", g.id, r.Run, name); err != nil {
				return err
			}
			k = 0
		}
		for j := len(g.items); j < len(l.Items); j++ {
			prev := []byte{}
			if j > 0 {
				prev = g.chains[j-1]
			}
			chain := digest(prev, l.Items[j])
			if _, err := tx.ExecContext(ctx, "INSERT INTO seg_items VALUES(?,?,?,?)", g.id, j, l.Items[j], chain); err != nil {
				return err
			}
			g.items, g.chains = append(g.items, l.Items[j]), append(g.chains, chain)
		}
		refs[i] = ref{Seg: g.id, N: len(l.Items)}
		if len(l.Items) > 0 {
			refs[i].Chain = g.chains[len(l.Items)-1]
		}
	}
	rb, _ := json.Marshal(refs)
	d := digest(r.Succ.Skeleton, r.Int.Skeleton, rb)
	_, err := tx.ExecContext(ctx, "INSERT INTO h2 VALUES(?,?,?,?,?,?)", r.Run, r.Seq, r.Succ.Skeleton, r.Int.Skeleton, rb, d)
	return err
}

// commonPrefix returns how many leading items a and b share. It is the
// fallback when the producer gives no structural prefix.
func commonPrefix(a, b [][]byte) int {
	n := 0
	for n < len(a) && n < len(b) && bytes.Equal(a[n], b[n]) {
		n++
	}
	return n
}

type segRef struct {
	Seg   int64
	N     int
	Chain []byte
}

func (s *Segments) row(ctx context.Context, q Queryer, run string, seq int64) (skel, iskel, rb, d []byte, refs []segRef, err error) {
	if err = q.QueryRowContext(ctx, "SELECT skel,iskel,refs,digest FROM h2 WHERE run=? AND seq=?", run, seq).Scan(&skel, &iskel, &rb, &d); err != nil {
		return
	}
	err = json.Unmarshal(rb, &refs)
	return
}

func (s *Segments) fetch(ctx context.Context, q Queryer, ref segRef) (items, chains [][]byte, err error) {
	rows, err := q.QueryContext(ctx, "SELECT idx,item,chain FROM seg_items WHERE seg=? AND idx<? ORDER BY idx", ref.Seg, ref.N)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var idx int
		var it, ch []byte
		if err := rows.Scan(&idx, &it, &ch); err != nil {
			return nil, nil, err
		}
		if idx != len(items) {
			return nil, nil, fmt.Errorf("%w: segment %d missing item %d", ErrCorrupt, ref.Seg, len(items))
		}
		items, chains = append(items, it), append(chains, ch)
	}
	if len(items) != ref.N {
		return nil, nil, fmt.Errorf("%w: segment %d has %d of %d items", ErrCorrupt, ref.Seg, len(items), ref.N)
	}
	return items, chains, rows.Err()
}

func (s *Segments) Read(ctx context.Context, q Queryer, run string, seq int64) ([]byte, []byte, error) {
	skel, iskel, _, _, refs, err := s.row(ctx, q, run, seq)
	if err != nil {
		return nil, nil, err
	}
	all := make([][][]byte, len(refs))
	for i, ref := range refs {
		if all[i], _, err = s.fetch(ctx, q, ref); err != nil {
			return nil, nil, err
		}
	}
	ns := bytes.Count(skel, []byte("\x00L")) // placeholders in the successor skeleton
	succ, err := Join(skel, all[:ns])
	if err != nil {
		return nil, nil, err
	}
	intents, err := Join(iskel, all[ns:])
	return succ, intents, err
}

// Verify recomputes every referenced item's chain value and the row digest.
func (s *Segments) Verify(ctx context.Context, q Queryer, run string, seq int64) error {
	skel, iskel, rb, d, refs, err := s.row(ctx, q, run, seq)
	if err != nil {
		return err
	}
	if !bytes.Equal(d, digest(skel, iskel, rb)) {
		return fmt.Errorf("%w: row digest", ErrCorrupt)
	}
	for _, ref := range refs {
		items, chains, err := s.fetch(ctx, q, ref)
		if err != nil {
			return err
		}
		prev := []byte{}
		for j, it := range items {
			c := digest(prev, it)
			if !bytes.Equal(c, chains[j]) {
				return fmt.Errorf("%w: segment %d item %d", ErrCorrupt, ref.Seg, j)
			}
			prev = c
		}
		if ref.N > 0 && !bytes.Equal(prev, ref.Chain) {
			return fmt.Errorf("%w: segment %d chain head", ErrCorrupt, ref.Seg)
		}
	}
	return nil
}

// ---------------------------------------------------------------- C3

// Chains is content-addressed structural sharing: every item and skeleton is
// a blob keyed by its SHA-256, and a list is a hash-linked chain of nodes,
// node = H(prev node, item hash). Identical prefixes in any run share nodes.
type Chains struct {
	heads map[string][][]byte // run + "\x00" + name -> node hashes of its current value
	items map[string][][]byte
}

func NewChains() *Chains     { c := &Chains{}; c.Reset(); return c }
func (*Chains) Name() string { return "C3-content-addressed" }
func (c *Chains) Reset() {
	c.heads, c.items = map[string][][]byte{}, map[string][][]byte{}
}
func (*Chains) Schema() []string {
	return []string{
		"CREATE TABLE blobs (hash BLOB PRIMARY KEY, bytes BLOB NOT NULL) WITHOUT ROWID",
		"CREATE TABLE nodes (hash BLOB PRIMARY KEY, prev BLOB, item BLOB NOT NULL, depth INTEGER NOT NULL) WITHOUT ROWID",
		"CREATE TABLE h3 (run TEXT NOT NULL, seq INTEGER NOT NULL, skel BLOB NOT NULL, iskel BLOB NOT NULL, heads BLOB NOT NULL, PRIMARY KEY(run,seq))",
	}
}

func sum(b []byte) []byte { h := sha256.Sum256(b); return h[:] }

func (c *Chains) putBlob(ctx context.Context, tx *sql.Tx, b []byte) ([]byte, error) {
	h := sum(b)
	_, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO blobs VALUES(?,?)", h, b)
	return h, err
}

func (c *Chains) Commit(ctx context.Context, tx *sql.Tx, r Row) error {
	lists := r.allLists()
	heads := make([][]byte, len(lists))
	for i, l := range lists {
		key := r.Run + "\x00" + ListName(l.Path)
		nodes, prior := c.heads[key], c.items[key]
		k := -1
		if r.Prefix != nil {
			k = r.Prefix[i]
		}
		if k < 0 || k > len(prior) {
			k = commonPrefix(prior, l.Items)
		}
		k = min(k, len(l.Items))
		nodes = append([][]byte(nil), nodes[:k]...)
		for j := k; j < len(l.Items); j++ {
			ih, err := c.putBlob(ctx, tx, l.Items[j])
			if err != nil {
				return err
			}
			var prev []byte
			if j > 0 {
				prev = nodes[j-1]
			}
			nh := sum(append(append([]byte{}, prev...), ih...))
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO nodes VALUES(?,?,?,?)", nh, prev, ih, j+1); err != nil {
				return err
			}
			nodes = append(nodes, nh)
		}
		c.heads[key], c.items[key] = nodes, l.Items
		if len(nodes) > 0 {
			heads[i] = nodes[len(nodes)-1]
		}
	}
	sk, err := c.putBlob(ctx, tx, r.Succ.Skeleton)
	if err != nil {
		return err
	}
	ik, err := c.putBlob(ctx, tx, r.Int.Skeleton)
	if err != nil {
		return err
	}
	hb, _ := json.Marshal(heads)
	_, err = tx.ExecContext(ctx, "INSERT INTO h3 VALUES(?,?,?,?,?)", r.Run, r.Seq, sk, ik, hb)
	return err
}

func (c *Chains) blob(ctx context.Context, q Queryer, h []byte, verify bool) ([]byte, error) {
	var b []byte
	if err := q.QueryRowContext(ctx, "SELECT bytes FROM blobs WHERE hash=?", h).Scan(&b); err != nil {
		return nil, fmt.Errorf("%w: blob %x: %v", ErrCorrupt, h[:4], err)
	}
	if verify && !bytes.Equal(sum(b), h) {
		return nil, fmt.Errorf("%w: blob %x", ErrCorrupt, h[:4])
	}
	return b, nil
}

func (c *Chains) list(ctx context.Context, q Queryer, head []byte, verify bool) ([][]byte, error) {
	if head == nil {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `WITH RECURSIVE walk(hash,prev,item,depth) AS (
		SELECT hash,prev,item,depth FROM nodes WHERE hash=?
		UNION ALL SELECT n.hash,n.prev,n.item,n.depth FROM nodes n JOIN walk w ON n.hash=w.prev)
		SELECT walk.hash,walk.prev,walk.item,walk.depth,blobs.bytes FROM walk LEFT JOIN blobs ON blobs.hash=walk.item`, head)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rev [][]byte
	expect := []byte(nil)
	want := -1
	for rows.Next() {
		var h, prev, ih, b []byte
		var depth int
		if err := rows.Scan(&h, &prev, &ih, &depth, &b); err != nil {
			return nil, err
		}
		if want < 0 {
			want = depth
		}
		if b == nil {
			return nil, fmt.Errorf("%w: missing item blob", ErrCorrupt)
		}
		if verify {
			if expect != nil && !bytes.Equal(h, expect) {
				return nil, fmt.Errorf("%w: chain link", ErrCorrupt)
			}
			if !bytes.Equal(sum(append(append([]byte{}, prev...), ih...)), h) || !bytes.Equal(sum(b), ih) {
				return nil, fmt.Errorf("%w: node %x", ErrCorrupt, h[:4])
			}
			expect = prev
		}
		// Depth must fall by one per link and the walk must end at a root;
		// otherwise a missing node would silently truncate the list.
		if depth != want {
			return nil, fmt.Errorf("%w: chain depth %d, want %d", ErrCorrupt, depth, want)
		}
		want--
		rev = append(rev, b)
		if prev == nil && depth != 1 {
			return nil, fmt.Errorf("%w: chain root at depth %d", ErrCorrupt, depth)
		}
	}
	if want != 0 {
		return nil, fmt.Errorf("%w: chain ends %d links short", ErrCorrupt, want)
	}
	out := make([][]byte, len(rev))
	for i := range rev {
		out[i] = rev[len(rev)-1-i]
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%w: missing list head", ErrCorrupt)
	}
	return out, rows.Err()
}

func (c *Chains) read(ctx context.Context, q Queryer, run string, seq int64, verify bool) ([]byte, []byte, error) {
	var sk, ik, hb []byte
	if err := q.QueryRowContext(ctx, "SELECT skel,iskel,heads FROM h3 WHERE run=? AND seq=?", run, seq).Scan(&sk, &ik, &hb); err != nil {
		return nil, nil, err
	}
	var heads [][]byte
	if err := json.Unmarshal(hb, &heads); err != nil {
		return nil, nil, err
	}
	skel, err := c.blob(ctx, q, sk, verify)
	if err != nil {
		return nil, nil, err
	}
	iskel, err := c.blob(ctx, q, ik, verify)
	if err != nil {
		return nil, nil, err
	}
	all := make([][][]byte, len(heads))
	for i, h := range heads {
		if all[i], err = c.list(ctx, q, h, verify); err != nil {
			return nil, nil, err
		}
	}
	ns := bytes.Count(skel, []byte("\x00L"))
	succ, err := Join(skel, all[:ns])
	if err != nil {
		return nil, nil, err
	}
	intents, err := Join(iskel, all[ns:])
	return succ, intents, err
}

func (c *Chains) Read(ctx context.Context, q Queryer, run string, seq int64) ([]byte, []byte, error) {
	return c.read(ctx, q, run, seq, false)
}
func (c *Chains) Verify(ctx context.Context, q Queryer, run string, seq int64) error {
	_, _, err := c.read(ctx, q, run, seq, true)
	return err
}

// ---------------------------------------------------------------- C4

// Deltas stores each row as a delta against the previous row of its run
// (skeletons plus, for each list, the kept prefix and the new items), with a
// full materialized row every K commits as a reconstruction checkpoint.
type Deltas struct {
	K    int
	prev map[string][]List
}

func NewDeltas(k int) *Deltas  { d := &Deltas{K: k}; d.Reset(); return d }
func (d *Deltas) Name() string { return fmt.Sprintf("C4-delta-K%d", d.K) }
func (d *Deltas) Reset()       { d.prev = map[string][]List{} }
func (*Deltas) Schema() []string {
	return []string{"CREATE TABLE h4 (run TEXT NOT NULL, seq INTEGER NOT NULL, full INTEGER NOT NULL, successor BLOB NOT NULL, intents BLOB NOT NULL, delta BLOB, digest BLOB NOT NULL, PRIMARY KEY(run,seq))"}
}

type listDelta struct {
	Keep int
	New  [][]byte
}

func (d *Deltas) Commit(ctx context.Context, tx *sql.Tx, r Row) error {
	lists := r.allLists()
	prior := d.prev[r.Run]
	byName := map[string][][]byte{}
	for _, l := range prior {
		byName[ListName(l.Path)] = l.Items
	}
	succ, intents, err := r.Materialize() // the digest needs the bytes (O(row))
	if err != nil {
		return err
	}
	dg := digest(succ, intents)
	full := r.Seq%int64(d.K) == 1 || d.K == 1 || prior == nil
	if full {
		_, err = tx.ExecContext(ctx, "INSERT INTO h4 VALUES(?,?,1,?,?,NULL,?)", r.Run, r.Seq, succ, intents, dg)
	} else {
		deltas := make([]listDelta, len(lists))
		for i, l := range lists {
			p := byName[ListName(l.Path)]
			// C4 diffs against the previous row itself; it takes no hint.
			k := commonPrefix(p, l.Items)
			deltas[i] = listDelta{Keep: k, New: l.Items[k:]}
		}
		db, _ := json.Marshal(deltas)
		_, err = tx.ExecContext(ctx, "INSERT INTO h4 VALUES(?,?,0,?,?,?,?)", r.Run, r.Seq, r.Succ.Skeleton, r.Int.Skeleton, db, dg)
	}
	if err == nil {
		d.prev[r.Run] = lists
	}
	return err
}

func (d *Deltas) Read(ctx context.Context, q Queryer, run string, seq int64) ([]byte, []byte, error) {
	var start int64
	if err := q.QueryRowContext(ctx, "SELECT max(seq) FROM h4 WHERE run=? AND seq<=? AND full=1", run, seq).Scan(&start); err != nil {
		return nil, nil, err
	}
	rows, err := q.QueryContext(ctx, "SELECT seq,full,successor,intents,delta FROM h4 WHERE run=? AND seq>=? AND seq<=? ORDER BY seq", run, start, seq)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var state map[string][][]byte
	var succ, intents []byte
	for rows.Next() {
		var s int64
		var full bool
		var a, b, delta []byte
		if err := rows.Scan(&s, &full, &a, &b, &delta); err != nil {
			return nil, nil, err
		}
		if full {
			sd, err := Split(a)
			if err != nil {
				return nil, nil, err
			}
			id, err := Split(b)
			if err != nil {
				return nil, nil, err
			}
			state = map[string][][]byte{}
			for _, l := range append(sd.Lists, id.Lists...) {
				state[ListName(l.Path)] = l.Items
			}
			succ, intents = a, b
			continue
		}
		var deltas []listDelta
		if err := json.Unmarshal(delta, &deltas); err != nil {
			return nil, nil, err
		}
		ns := bytes.Count(a, []byte("\x00L"))
		names := listNames(a, b, ns, len(deltas))
		all := make([][][]byte, len(deltas))
		next := map[string][][]byte{}
		for i, dl := range deltas {
			p := state[names[i]]
			if dl.Keep > len(p) {
				return nil, nil, fmt.Errorf("%w: delta keeps %d of %d", ErrCorrupt, dl.Keep, len(p))
			}
			all[i] = append(append([][]byte{}, p[:dl.Keep]...), dl.New...)
			next[names[i]] = all[i]
		}
		for k, v := range next {
			state[k] = v
		}
		if succ, err = Join(a, all[:ns]); err != nil {
			return nil, nil, err
		}
		if intents, err = Join(b, all[ns:]); err != nil {
			return nil, nil, err
		}
	}
	return succ, intents, rows.Err()
}

// listNames recovers each placeholder's list name from the skeletons: the
// placeholder follows `"List":` inside the list's own object, whose name is
// the nearest enclosing key. The study generator and real rows both name
// lists by data variable or payload field, so the delta keeps names in a
// side list instead; here we re-split a reconstructed skeleton cheaply.
func listNames(skel, iskel []byte, ns, total int) []string {
	names := make([]string, 0, total)
	for _, sk := range [][]byte{skel, iskel} {
		rest := sk
		for {
			at := bytes.Index(rest, []byte("\x00L"))
			if at < 0 {
				break
			}
			names = append(names, enclosingKey(rest[:at]))
			rest = rest[at+2:]
		}
	}
	return names
}

// enclosingKey finds the object key that owns the list object containing the
// placeholder: the last `"name":{"Kind":"list"` before it.
func enclosingKey(prefix []byte) string {
	at := bytes.LastIndex(prefix, []byte(`:{"Kind":"list"`))
	if at < 0 {
		return ""
	}
	q := bytes.LastIndexByte(prefix[:at-1], '"')
	return string(prefix[q+1 : at-1])
}

func (d *Deltas) Verify(ctx context.Context, q Queryer, run string, seq int64) error {
	s, i, err := d.Read(ctx, q, run, seq)
	if err != nil {
		return err
	}
	var dg []byte
	if err := q.QueryRowContext(ctx, "SELECT digest FROM h4 WHERE run=? AND seq=?", run, seq).Scan(&dg); err != nil {
		return err
	}
	if !bytes.Equal(dg, digest(s, i)) {
		return ErrCorrupt
	}
	return nil
}
