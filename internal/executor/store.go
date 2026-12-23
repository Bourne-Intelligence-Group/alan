package executor

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
	"github.com/Bourne-Intelligence-Group/alan/internal/protocol"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	_ "github.com/mattn/go-sqlite3"
)

var ErrConflict = errors.New("identity conflict")
var ErrStale = errors.New("stale authority")
var ErrLocked = errors.New("store already active")

// ErrOwnershipLost means the owner lock this store holds is no longer the file
// at its lock path (it was unlinked or replaced), so another process may have
// become a second owner. The store refuses every later write and dispatch.
var ErrOwnershipLost = errors.New("store ownership lost")

type Artifact struct {
	ID, Semantics string
	Bytes         []byte
}
type Subject struct {
	ID                      string
	Generation              int64
	Owner                   string
	Revision                int64
	Retired, RetryCancelled bool
}
type InitialRun struct {
	ID         RunID
	ProgramID  string
	Projection Projection
}
type Permission struct {
	Kind, Source, Target, Operation string
	Revision                        int64
	Obligation                      string
}
type Provision struct {
	Reconciliation *ReconciliationProfile `json:",omitempty"`
	Composition    *CompositionProvision  `json:",omitempty"`
	// AssetScopes binds each capability to retained asset IDs. An omitted capability receives no assets.
	AssetScopes map[string][]string `json:",omitempty"`
	Assets      []effects.Asset
	Programs    []Artifact
	Subjects    []Subject
	Runs        []InitialRun
	Permissions []Permission
	// UnknownRelease creates a release store (formats 146 and 148, or 170 and 172 with timers): the
	// ordinary line plus operator release of settled unknown adapter awaits
	// (Store.ReleaseUnknown). It cannot be combined with composition or
	// reconciliation.
	UnknownRelease bool `json:",omitempty"`
	// PeerSettlement creates a peer settlement store (formats 150 and 152, or
	// 154 and 156 with UnknownRelease): the ordinary line plus adoption of a
	// peer's statement about an unknown send (Store.AdoptStatement). It does
	// not enable UnknownRelease, and PeerRoutes says which peer may settle
	// which capability. With WithoutAdmissionLog or WithoutListSegments it
	// creates the earlier line (51 and 53), which implies UnknownRelease, has
	// no routes and adopts with Store.AdoptPeerAnswer.
	PeerSettlement bool `json:",omitempty"`
	// PeerRoutes gives, for each capability whose adapter delivers to another
	// ALAN store, the only peer whose statement can settle its calls. Routes
	// are fixed when the store is created. A call of a capability without a
	// route cannot be adopted. A store never answers for the calls of a peer
	// it has a route to (ErrFenceRefused): settlement between two stores runs
	// in one direction.
	PeerRoutes map[string]PeerRoute `json:",omitempty"`
	// TemplateAdmission creates a template-admission store (formats 57 and
	// 59): composition drain v2 plus Phase 4F template admission
	// (AdmitTemplate). It needs a v2 Composition without dispatch
	// admissions, continuations or request authority, and excludes
	// reconciliation and release.
	TemplateAdmission bool `json:",omitempty"`
	// WithoutAdmissionLog creates the format without an admission log. By
	// default Create gives the ordinary line (3, 17) and composition drain v2
	// (31, 35) and its reconciliation form (32) an admission log (formats
	// 110-119), so Replay detects out-of-band edits of observations, run
	// bindings and history. A release or peer settlement store has one too
	// (146-157), and is created in formats 47-54 without it. Other lines have
	// no log form and ignore this.
	WithoutAdmissionLog bool `json:",omitempty"`
	// ListSegments creates the list-segment form (formats 136-173) of the
	// admission-log format Create would otherwise make: every list value in
	// history rows and intent and attempt descriptors is stored once, in
	// append-only chained segments, so a run whose lists grow each step (a
	// tool loop's transcript) grows linearly instead of quadratically. Every
	// row reads back byte for byte as the twin format stores it. Create picks
	// that form by default wherever it makes an admission-log store; setting
	// ListSegments makes it a requirement, so a line without a log form, or
	// WithoutAdmissionLog, fails with ErrVersion.
	ListSegments bool `json:",omitempty"`
	// WithoutListSegments keeps the admission-log format (110-119) instead of
	// its list-segment form, which Create otherwise picks by default, and so
	// also keeps observation-ID order (admission_order.go). With
	// ListSegments it fails with ErrVersion.
	WithoutListSegments bool `json:",omitempty"`
	// Protocol creates a protocol store of that alan-protocol version
	// (protocol_store.go). The only version is ProtocolVersion.
	Protocol string `json:",omitempty"`
	// Upgrades creates a store whose open runs can move to another version of
	// their program (formats 166 and 168, Store.UpgradeRun). It is available
	// on the ordinary line only, with its admission log and list segments, and
	// not for a program with timed waits. An existing store cannot be
	// converted.
	Upgrades bool `json:",omitempty"`
}

// testWithoutAdmissionLog is false in every production binary. The executor's
// own tests predate the admission log and assert the formats without it, so
// they set it in an init function; admission-log tests opt back in through
// the context (withAdmissionLogForTest).
var testWithoutAdmissionLog bool

type admissionLogTestKey struct{}

// testWithoutListSegments is false in every production binary. The executor's
// admission-log tests assert the log formats (110-119), so they set it in an
// init function; list-segment tests opt back in through the context
// (withListSegmentsForTest).
var testWithoutListSegments bool

type listSegmentsTestKey struct{}

// listSegmentsDefault reports whether Create picks the list-segment twin of an
// admission-log format when the provision does not ask for one.
func listSegmentsDefault(ctx context.Context, p Provision) bool {
	if p.WithoutListSegments {
		return false
	}
	return !testWithoutListSegments || ctx.Value(listSegmentsTestKey{}) != nil
}

// testWithoutAdmissionOrder is false in every production binary. The
// executor's list-segment tests assert formats 126-135, which production no
// longer creates but still opens, so they set it in an init function;
// admission-order tests opt back in (withAdmissionOrderForTest).
var testWithoutAdmissionOrder bool

type admissionOrderTestKey struct{}

// namespaceTestKey lets a test choose a new store's namespace, for a scenario
// that names a peer before it creates it. No production caller can set it.
type namespaceTestKey struct{}

func admissionOrderDefault(ctx context.Context) bool {
	return !testWithoutAdmissionOrder || ctx.Value(admissionOrderTestKey{}) != nil
}

func admissionLogRequested(ctx context.Context, p Provision) bool {
	if p.WithoutAdmissionLog {
		return false
	}
	return !testWithoutAdmissionLog || ctx.Value(admissionLogTestKey{}) != nil
}

type Authority struct {
	Run                       RunID
	Epoch, Sequence, Revision int64
}
type RunState struct {
	ID                        RunID
	ProgramID                 string
	Epoch, Sequence, Revision int64
	Projection                Projection
}

func (r RunState) Authority() Authority { return Authority{r.ID, r.Epoch, r.Sequence, r.Revision} }

const SchemaVersion = 3
const ExternalKeyVersion = 2
const busyTimeoutMS = 5000

// Store owns one pinned SQLite connection and an OS lock. It is safe for concurrent
// callers; serialized transactions preserve the single-owner execution model.
type Store struct {
	ownerMu          sync.Mutex
	runDone          chan struct{}
	runWake          chan struct{}
	runCancel        context.CancelFunc
	closing          bool
	ownerClosing     chan struct{}                     // closed once by Close, under ownerMu
	ownerUsers       sync.WaitGroup                    // direct dispatch and Q, registered before closing
	liveDispatch     map[*dispatchOpportunity]struct{} // protected by mu
	dispatchFailures map[RunID]error                   // first accounting error per source, protected by mu
	mu               sync.Mutex
	db               *sql.DB
	conn             *sql.Conn
	lock             *os.File
	lockPath         string      // path+".lock" that lock was opened at
	ownershipLost    atomic.Bool // sticky once checkOwnership sees a different or missing lock file
	lockMu           sync.Mutex  // protects lockHolds and lockReleased
	lockHolds        int         // adapter calls still running, abandoned ones included
	lockReleased     bool        // Close ran; the last hold closes lock
	limits           Limits
	closed           bool
	namespace        string
	reconciliation   bool
	composition      *compositionProfile

	execution          *staticExecution
	intentKinds        *intentKindCache // protected by mu; see intent_kinds.go
	admissionOrder     bool             // receives consume in admission order (formats 136-173)
	timers             bool             // retains timed waits (formats 162-165, 170-173)
	callTimers         bool             // also retains deadlines on adapter calls (formats 170-173)
	segments           segmentCache     // list-segment writer cache, protected by mu; nil unless 126-145
	executionFallbacks uint64
	dispatchAdmissions bool // scoped ordinary adapter admissions are journaled in this format
	release            bool // formats 47-54 (Phase 4E release)
	peerSettlement     bool // formats 51-54 and 150-157 (peer adoption)
	permitsRelease     bool // release formats except 150-153 (ReleaseUnknown)
	statements         bool // formats 150-157 (routes and AdoptStatement)
	templateAdmission  bool // formats 57-60 (Phase 4F template admission)
	transitions        int  // upgrades this owner has committed, protected by mu
}

// Every protocol ledger is retained. Later protocol slices supply their operations;
// these tables do not grant authority merely by containing an opaque descriptor.
const schema = `
CREATE TABLE metadata (singleton INTEGER PRIMARY KEY CHECK(singleton=1), schema_version INTEGER NOT NULL, semantics TEXT NOT NULL, key_version INTEGER NOT NULL, namespace TEXT NOT NULL);
CREATE TABLE programs (id TEXT PRIMARY KEY, semantics TEXT NOT NULL, bytes BLOB NOT NULL);
CREATE TABLE subjects (id TEXT PRIMARY KEY, generation INTEGER NOT NULL CHECK(generation>0), owner TEXT NOT NULL, revision INTEGER NOT NULL CHECK(revision>0), retired INTEGER NOT NULL CHECK(retired IN (0,1)), retry_cancelled INTEGER NOT NULL CHECK(retry_cancelled IN (0,1)));
CREATE TABLE permissions (kind TEXT NOT NULL, source TEXT NOT NULL, target TEXT NOT NULL, operation TEXT NOT NULL, revision INTEGER NOT NULL, obligation TEXT NOT NULL, PRIMARY KEY(kind,source,target,operation,revision,obligation));
CREATE TABLE runs (subject TEXT NOT NULL REFERENCES subjects(id), generation INTEGER NOT NULL CHECK(generation>0), program_id TEXT NOT NULL REFERENCES programs(id), initial BLOB NOT NULL, epoch INTEGER NOT NULL CHECK(epoch>0), sequence INTEGER NOT NULL CHECK(sequence>=0), projection BLOB NOT NULL, PRIMARY KEY(subject,generation));
CREATE TABLE history (subject TEXT NOT NULL, generation INTEGER NOT NULL, sequence INTEGER NOT NULL CHECK(sequence>0), epoch INTEGER NOT NULL CHECK(epoch>0), source_revision INTEGER NOT NULL CHECK(source_revision>0), selected_observation TEXT REFERENCES observations(id), successor BLOB NOT NULL, intents BLOB NOT NULL, PRIMARY KEY(subject,generation,sequence), FOREIGN KEY(subject,generation) REFERENCES runs(subject,generation));
CREATE TABLE observations (id TEXT PRIMARY KEY, subject TEXT NOT NULL, generation INTEGER NOT NULL, descriptor BLOB NOT NULL, consumed_sequence INTEGER, FOREIGN KEY(subject,generation) REFERENCES runs(subject,generation), FOREIGN KEY(subject,generation,consumed_sequence) REFERENCES history(subject,generation,sequence) DEFERRABLE INITIALLY DEFERRED);
CREATE TABLE intents (id TEXT PRIMARY KEY, subject TEXT NOT NULL, generation INTEGER NOT NULL, sequence INTEGER NOT NULL, ordinal INTEGER NOT NULL CHECK(ordinal>=0), source_revision INTEGER NOT NULL CHECK(source_revision>0), descriptor BLOB NOT NULL, UNIQUE(subject,generation,sequence,ordinal), FOREIGN KEY(subject,generation,sequence) REFERENCES history(subject,generation,sequence));
CREATE TABLE terminal_obligations (subject TEXT NOT NULL, generation INTEGER NOT NULL, sequence INTEGER NOT NULL, outcome BLOB NOT NULL, destinations BLOB NOT NULL, delivery_status BLOB NOT NULL, operation_id TEXT REFERENCES lifecycle_results(id) DEFERRABLE INITIALLY DEFERRED, source_revision INTEGER NOT NULL CHECK(source_revision>0), PRIMARY KEY(subject,generation), FOREIGN KEY(subject,generation) REFERENCES runs(subject,generation));
CREATE TABLE admissions (id TEXT PRIMARY KEY, domain TEXT NOT NULL CHECK(domain IN ('input','message','terminal','lifecycle','receipt','adapter')), transport_id TEXT NOT NULL, descriptor BLOB NOT NULL, result BLOB NOT NULL, observation_id TEXT REFERENCES observations(id), UNIQUE(domain,transport_id));
CREATE TABLE message_acknowledgments (intent_id TEXT PRIMARY KEY REFERENCES intents(id), admission_id TEXT NOT NULL REFERENCES admissions(id));
CREATE TABLE attempts (id TEXT PRIMARY KEY, intent_id TEXT NOT NULL REFERENCES intents(id), descriptor BLOB NOT NULL, result BLOB NOT NULL);
CREATE TABLE lifecycle_results (id TEXT PRIMARY KEY, decision_sequence INTEGER NOT NULL UNIQUE CHECK(decision_sequence>0), descriptor BLOB NOT NULL, result BLOB NOT NULL);
CREATE TABLE run_origins (subject TEXT NOT NULL, generation INTEGER NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('root','retry')), operation_id TEXT REFERENCES lifecycle_results(id) DEFERRABLE INITIALLY DEFERRED, predecessor_generation INTEGER, descriptor BLOB NOT NULL, PRIMARY KEY(subject,generation), FOREIGN KEY(subject,generation) REFERENCES runs(subject,generation));
CREATE UNIQUE INDEX one_static_root ON run_origins(subject) WHERE kind='root';
CREATE TABLE external_attempts (intent_id TEXT PRIMARY KEY REFERENCES intents(id), descriptor BLOB NOT NULL);
CREATE TABLE external_receipts (intent_id TEXT PRIMARY KEY REFERENCES external_attempts(intent_id), descriptor BLOB NOT NULL);
CREATE TABLE corpus_assets (id TEXT PRIMARY KEY, descriptor BLOB NOT NULL);
CREATE TABLE adapter_attempts (intent_id TEXT PRIMARY KEY REFERENCES intents(id), descriptor BLOB NOT NULL);
CREATE TABLE adapter_results (intent_id TEXT PRIMARY KEY REFERENCES adapter_attempts(intent_id), descriptor BLOB NOT NULL);
CREATE TABLE settlements (id TEXT PRIMARY KEY, intent_id TEXT NOT NULL REFERENCES intents(id), descriptor BLOB NOT NULL, observation_id TEXT REFERENCES observations(id));
`

func canonicalPath(path string, creating bool) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		if !creating || !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		// A dangling symlink must not silently select a different lock identity.
		if _, e := os.Lstat(abs); e == nil {
			return "", fmt.Errorf("dangling database alias")
		}
		parent, e := filepath.EvalSymlinks(filepath.Dir(abs))
		if e != nil {
			return "", e
		}
		real = filepath.Join(parent, filepath.Base(abs))
	}
	if info, e := os.Stat(real); e == nil {
		if !info.Mode().IsRegular() {
			return "", fmt.Errorf("database is not a regular file")
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 {
			return "", fmt.Errorf("unsupported multiply linked database")
		}
	} else if !creating || !errors.Is(e, os.ErrNotExist) {
		return "", e
	}
	return real, nil
}

func acquire(path string) (*os.File, error) {
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.Mode().IsRegular() || !ok || stat.Nlink != 1 {
		return nil, errors.Join(fmt.Errorf("unsafe lock file"), f.Close())
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		closeErr := f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, errors.Join(ErrLocked, closeErr)
		}
		return nil, errors.Join(err, closeErr)
	}
	return f, nil
}

func connect(ctx context.Context, path string, readonly bool) (*Store, error) {
	q := url.Values{"_foreign_keys": {"on"}, "_synchronous": {"FULL"}, "_busy_timeout": {"5000"}}
	if readonly {
		q.Set("mode", "ro")
		q.Set("_query_only", "1")
	} else {
		q.Set("mode", "rw")
		q.Set("_journal_mode", "WAL")
	}
	dsn := (&url.URL{Scheme: "file", Path: path, RawQuery: q.Encode()}).String()
	db, err := sql.Open("sqlite3", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0)
	db.SetConnMaxIdleTime(0)
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, errors.Join(err, db.Close())
	}
	s := &Store{db: db, conn: conn}
	if _, _, err = verifyConnection(ctx, conn, readonly); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

// The store owns rollback while holding mu. database/sql's asynchronous rollback
// on context cancellation discards this driver's pinned connection. Detach only
// the transaction lifetime; each statement and the commit gate retain ctx.
func beginOwnedTx(ctx context.Context, conn *sql.Conn) (*sql.Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return conn.BeginTx(context.WithoutCancel(ctx), nil)
}
func (s *Store) commitOwnedTx(ctx context.Context, tx *sql.Tx, deltas ...executionDelta) error {
	var delta *executionDelta
	if len(deltas) == 1 {
		delta = &deltas[0]
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.commitExecutionTx(ctx, tx, delta); err != nil {
		return err
	}
	s.ownerMu.Lock()
	if s.runWake != nil {
		select {
		case s.runWake <- struct{}{}:
		default:
		}
	}
	s.ownerMu.Unlock()
	return nil
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func verifyConnection(ctx context.Context, q queryer, readonly bool) (string, string, error) {
	var mode, version, source string
	var syncMode, fk, busy, queryOnly int
	if err := q.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode); err != nil {
		return "", "", err
	}
	for _, v := range []struct {
		sql string
		dst *int
	}{{"PRAGMA synchronous", &syncMode}, {"PRAGMA foreign_keys", &fk}, {"PRAGMA busy_timeout", &busy}, {"PRAGMA query_only", &queryOnly}} {
		if err := q.QueryRowContext(ctx, v.sql).Scan(v.dst); err != nil {
			return "", "", err
		}
	}
	expectedQueryOnly := 0
	if readonly {
		expectedQueryOnly = 1
	}
	if strings.ToLower(mode) != "wal" || syncMode != 2 || fk != 1 || busy != busyTimeoutMS || queryOnly != expectedQueryOnly {
		return "", "", fmt.Errorf("unsafe SQLite settings: journal=%s synchronous=%d foreign_keys=%d busy_timeout=%d query_only=%d", mode, syncMode, fk, busy, queryOnly)
	}
	if err := q.QueryRowContext(ctx, "SELECT sqlite_version(),sqlite_source_id()").Scan(&version, &source); err != nil {
		return "", "", err
	}
	var major, minor, patch int
	if _, err := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch); err != nil {
		return "", "", err
	}
	// The supported bundled engine must include the WAL-reset fix (3.51.3+).
	if major < 3 || major == 3 && (minor < 51 || minor == 51 && patch < 3) {
		return "", "", fmt.Errorf("unsupported SQLite engine %s", version)
	}
	return version, source, nil
}

// Create provisions a new store in one transaction; it never re-provisions an
// existing file. Open is the only recovery path.
func Create(ctx context.Context, path string, p Provision, limits Limits) (*Store, error) {
	if p.Protocol != "" {
		if err := checkProtocolProvision(p); err != nil {
			return nil, err
		}
		return createStore(ctx, path, p, protocolLimits(), nil)
	}
	if p.Reconciliation != nil && (p.Composition == nil || p.Composition.RecordDispatchAdmissions) {
		return nil, ErrVersion
	}
	if p.Composition != nil {
		c := *p.Composition
		if c.Version != "" && !invocationProtocolVersion(c.Version) {
			return nil, ErrVersion
		}
		if c.Version == "" {
			c.Version = defaultCompositionVersion(c)
		}
		return createStore(ctx, path, p, limits, &c)
	}
	return createStore(ctx, path, p, limits, nil)
}

func createStore(ctx context.Context, path string, p Provision, limits Limits, composition *compositionProvision) (store *Store, err error) {
	real, err := canonicalPath(path, true)
	if err != nil {
		return nil, err
	}
	// Build the exact initial ledger in a private SQLite database first. Its
	// constraints and replay checks are the same ones used by the durable
	// executor, including checks that depend on joins across the provision.
	memory, err := sql.Open("sqlite3", ":memory:?_foreign_keys=on")
	if err != nil {
		return nil, err
	}
	defer memory.Close()
	src, err := memory.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	s, err := initialStoreImage(ctx, src, p, limits, composition)
	if err != nil {
		return nil, err
	}
	if err = boundary.Reached(ctx, boundary.Event{Boundary: "store.create", Phase: "validated"}); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	lock, err := acquire(real)
	if err != nil {
		return nil, err
	}
	defer func() {
		if store == nil {
			err = errors.Join(err, lock.Close())
		}
	}()
	// From exclusive reservation onward even a failed or interrupted copy
	// leaves the path in place. Never infer ownership from a missing schema.
	file, err := reserveStoreFile(real, lock)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = fmt.Errorf("initial store path %q reserved; recover with Open if committed: %w", real, err)
		}
	}()
	if err = file.Close(); err != nil {
		return nil, err
	}
	destination, err := connect(ctx, real, false)
	if err != nil {
		return nil, err
	}
	defer func() {
		if store == nil {
			err = errors.Join(err, destination.Close())
		}
	}()
	if err = persistStoreImage(ctx, destination.conn, src); err != nil {
		return nil, err
	}
	// A successful return covers the new directory entry as well as the
	// SQLite transaction. Failure here can occur after a successful commit.
	dir, err := os.Open(filepath.Dir(real))
	if err != nil {
		return nil, err
	}
	if err = errors.Join(dir.Sync(), dir.Close()); err != nil {
		return nil, err
	}
	if err = boundary.Reached(ctx, boundary.Event{Boundary: "store.create", Phase: "committed"}); err != nil {
		return nil, err
	}
	s.db, s.conn, s.lock, s.lockPath = destination.db, destination.conn, lock, real+".lock"
	s.initializeExecution(ctx)
	return s, nil
}

// reserveStoreFile runs under the new store's owner lock. SQLite may truncate
// or unlink a journal during initialization. Refuse an occupied journal name,
// including one occupied by an independently named store. Serialize reciprocal
// create attempts ("a" and "a-wal") on the same owner lock until O_EXCL wins.
func reserveStoreFile(path string, owner *os.File) (*os.File, error) {
	dir, name := filepath.Split(path)
	dash := strings.LastIndexByte(name, '-')
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := requireVacant(path + suffix); err != nil {
			return nil, err
		}
		if dash <= 0 {
			continue
		}
		base := filepath.Join(dir, name[:dash])
		// Our lock already exists. Ask the filesystem whether its name also
		// denotes the lock for this possible base's SQLite sidecar. Its case
		// and Unicode comparison rules may differ even between mounted volumes.
		possible, err := os.Lstat(base + suffix + ".lock")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		held, err := owner.Stat()
		if err != nil {
			return nil, err
		}
		if os.SameFile(held, possible) {
			lock, err := acquire(base)
			if err != nil {
				return nil, err
			}
			defer lock.Close()
			if err := requireVacant(base); err != nil {
				return nil, err
			}
		}
	}
	return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
}

func requireVacant(path string) error {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err == nil {
		return &os.PathError{Op: "reserve SQLite path", Path: path, Err: os.ErrExist}
	}
	return err
}

func initialStoreImage(ctx context.Context, conn *sql.Conn, p Provision, limits Limits, composition *compositionProvision) (*Store, error) {
	s := &Store{limits: limits}
	var namespaceBytes [32]byte
	if _, err := rand.Read(namespaceBytes[:]); err != nil {
		return nil, err
	}
	s.namespace = hex.EncodeToString(namespaceBytes[:])
	if chosen, ok := ctx.Value(namespaceTestKey{}).(string); ok {
		s.namespace = chosen
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := provisionInitialLedger(ctx, tx, s, p, limits, composition); err != nil {
		return nil, creationInputError(err)
	}
	if err := tx.Commit(); err != nil {
		return nil, creationInputError(err)
	}
	return s, nil
}

func provisionInitialLedger(ctx context.Context, tx *sql.Tx, s *Store, p Provision, limits Limits, composition *compositionProvision) error {
	var err error
	if _, err = tx.ExecContext(ctx, schema); err != nil {
		return err
	}
	version := SchemaVersion
	if composition != nil {
		version = compositionSchemaVersion
		ddl := compositionSchema
		if composition.RequestAuthority != "" {
			if !supportedRequestAuthority(composition.RequestAuthority) || composition.Version != compositionProtocolVersion || composition.RecordDispatchAdmissions || len(composition.Continuations) != 0 || len(composition.Templates) != 0 || p.Reconciliation != nil || len(p.Subjects) != 2 || len(p.Runs) != 2 {
				return ErrVersion
			}
			version = requestAuthoritySchema
			if composition.RequestAuthority == RequestAuthorityBindingVersion {
				version = requestAuthorityBindingSchema
				if _, err = tx.ExecContext(ctx, "CREATE INDEX admissions_observation_id ON admissions(observation_id)"); err != nil {
					return err
				}
			}
			ddl = compositionSchemaBeforeRead + ",'authority_admission'" + compositionSchemaAfterRead
		}
		if len(composition.Continuations) > 0 {
			if !composition.RecordDispatchAdmissions || !invocationProtocolVersion(composition.Version) {
				return ErrVersion
			}
			ddl = compositionContinuationSchema
		}
		if p.Reconciliation != nil {
			ddl = compositionReconciliationSchema
		}
		if _, err = tx.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	if composition != nil && invocationProtocolVersion(composition.Version) {
		if _, err = tx.ExecContext(ctx, invocationSchema); err != nil {
			return err
		}
		if composition.RecordDispatchAdmissions {
			version = dispatchAdmissionSchema
			if len(composition.Continuations) != 0 {
				version = continuationSchema
			}
			if _, err = tx.ExecContext(ctx, dispatchAdmissionDDL); err != nil {
				return err
			}
			s.dispatchAdmissions = true
		}
	}
	if p.Reconciliation != nil {
		version = reconciliationSchemaVersion
		s.reconciliation = true
		if err = createReconciliationProfile(ctx, tx, *p.Reconciliation); err != nil {
			return err
		}
	}
	scoped := len(p.Assets) > 0 || p.AssetScopes != nil
	if p.TemplateAdmission {
		if composition == nil || composition.Version != compositionDrainProtocolVersion || p.Reconciliation != nil || p.UnknownRelease || p.PeerSettlement ||
			composition.RecordDispatchAdmissions || len(composition.Continuations) != 0 || composition.RequestAuthority != "" {
			return ErrVersion
		}
		if _, err = tx.ExecContext(ctx, templateAdmissionDDL); err != nil {
			return err
		}
		s.templateAdmission = true
	}
	if composition != nil {
		for _, r := range composition.Roots {
			if r.Limits.MaxAdmissions < 0 || r.Limits.MaxAdmissionBytes < 0 {
				return fmt.Errorf("negative admission limit")
			}
			if !p.TemplateAdmission && (r.Limits.MaxAdmissions != 0 || r.Limits.MaxAdmissionBytes != 0) {
				return ErrVersion
			}
		}
	}
	timed, callTimers := timedPrograms(p)
	if p.UnknownRelease || p.PeerSettlement || callTimers {
		if composition != nil || p.Reconciliation != nil {
			return ErrVersion
		}
		if _, err = tx.ExecContext(ctx, releaseSchemaDDL); err != nil {
			return err
		}
		s.release, s.permitsRelease = true, true
		version = releaseCreationFormat(scoped)
		if p.PeerSettlement {
			if _, err = tx.ExecContext(ctx, peerSettlementDDL); err != nil {
				return err
			}
			s.peerSettlement = true
			version = peerSettlementCreationFormat(scoped)
		}
	} else if composition != nil && composition.Version == compositionDrainProtocolVersion {
		version = drainCreationFormat(p.Reconciliation != nil, scoped, composition.RecordDispatchAdmissions, len(composition.Continuations) != 0)
		if p.TemplateAdmission {
			version = templateAdmissionCreationFormat(scoped)
		}
	} else if scoped {
		version += assetScopeFormatOffset
	}
	body := version
	if admissionLogRequested(ctx, p) {
		if logged, ok := admissionLogFor(body); ok {
			version = logged
		}
	}
	if p.ListSegments && p.WithoutListSegments {
		return ErrVersion
	}
	if twin := segmentFormatFor(version); twin != 0 && (p.ListSegments || listSegmentsDefault(ctx, p)) {
		version = twin
	}
	if ordered := orderedFormatFor(version); ordered != 0 && admissionOrderDefault(ctx) {
		version = ordered
	}
	if timed {
		// Only the ordinary and the release line have a timed form, with the
		// log, list segments and admission order. The release line's allows an
		// operator release whether or not UnknownRelease is set.
		if s.release {
			version = 0
			if !p.PeerSettlement && p.Protocol == "" && admissionLogRequested(ctx, p) && (p.ListSegments || listSegmentsDefault(ctx, p)) && admissionOrderDefault(ctx) {
				version = settlementCreationFormat(true, false, scoped)
			}
		}
		if version = timedFormatFor(version); version == 0 {
			return fmt.Errorf("a program with timed waits needs a store without composition, reconciliation or peer settlement, with an admission log and list segments: %w", ErrVersion)
		}
	}
	if p.Upgrades {
		if p.Protocol != "" || s.release {
			version = 0
		}
		if version, err = upgradeCreationFormat(version); err != nil {
			return err
		}
	}
	if hasTimers(version) {
		// chosen above
	} else if s.release && admissionLogRequested(ctx, p) && (p.ListSegments || listSegmentsDefault(ctx, p)) && admissionOrderDefault(ctx) {
		// These lines have no log form without list segments and admission order.
		version = settlementCreationFormat(p.UnknownRelease, p.PeerSettlement, scoped)
		s.permitsRelease = p.UnknownRelease
	} else if p.ListSegments && !hasListSegments(version) {
		return ErrVersion
	}
	semantics, keyVersion := SemanticVersion, ExternalKeyVersion
	if p.Protocol != "" {
		version = protocolCreationFormat(p.UnknownRelease, p.PeerSettlement)
		semantics, keyVersion = protocolProfileName, protocolKeyVersion
		body = formatBody(version)
		s.permitsRelease = p.UnknownRelease
		if _, err = tx.ExecContext(ctx, receiptConflictDDL); err != nil {
			return err
		}
		if err = limits.protocol.checkDeployment(p); err != nil {
			return err
		}
	}
	if err = checkSettlementProvision(p, version); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO metadata VALUES(1,?,?,?,?)", version, semantics, keyVersion, s.namespace); err != nil {
		return err
	}
	if hasAdmissionLog(version) {
		if err = createAdmissionTables(ctx, tx, version); err != nil {
			return err
		}
	}
	if hasListSegments(version) {
		if _, err = tx.ExecContext(ctx, listSegmentSchema); err != nil {
			return err
		}
		s.segments = segmentCache{}
	}
	if consumesInAdmissionOrder(version) {
		if _, err = tx.ExecContext(ctx, pendingObservationsIndex); err != nil {
			return err
		}
		s.admissionOrder = true
	}
	if hasTimers(version) {
		if _, err = tx.ExecContext(ctx, timedSchema); err != nil {
			return err
		}
		s.timers = true
	}
	if hasCallTimers(version) {
		if _, err = tx.ExecContext(ctx, callTimerSchemaDDL); err != nil {
			return err
		}
		s.callTimers = true
	}
	if hasUpgrades(version) {
		if _, err = tx.ExecContext(ctx, upgradeSchema); err != nil {
			return err
		}
	}
	if adoptsStatements(version) {
		if err = createPeerRoutes(ctx, tx, p.PeerRoutes, s.namespace, isProtocolFormat(version)); err != nil {
			return err
		}
		s.statements = true
	}
	if hasAssetScopeFormat(body) {
		if err = writeAssetScopes(ctx, tx, p); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version=%d", version)); err != nil {
		return err
	}
	if err = effects.CheckAssets(p.Assets); err != nil {
		return err
	}
	for _, asset := range p.Assets {
		raw, e := json.Marshal(asset)
		if e != nil {
			return e
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO corpus_assets VALUES(?,?)", asset.ID, raw); err != nil {
			return err
		}
	}
	for _, a := range p.Programs {
		if p.Protocol != "" {
			if err = insertProtocolArtifact(ctx, tx, a, limits); err != nil {
				return err
			}
			continue
		}
		if a.Semantics == protocol.ProgramSemantics {
			return fmt.Errorf("a protocol program needs Provision.Protocol: %w", ErrVersion)
		}
		var program Program
		if err = decode(a.Bytes, &program); err != nil {
			return err
		}
		// Admission declarations and dynamic invocation sites need the
		// Phase 4F rules, which only the template-admission formats enforce.
		if programUsesAdmission(program) && !p.TemplateAdmission {
			return ErrVersion
		}
		if composition == nil && programHasInvocations(program) {
			return ErrVersion
		}
		if err = insertArtifact(ctx, tx, a, limits); err != nil {
			return err
		}
	}
	for _, v := range p.Subjects {
		if v.ID == "" || v.Owner == "" || v.Generation <= 0 || v.Revision <= 0 || v.Retired {
			return fmt.Errorf("invalid initial subject")
		}
		if v.ID == InputFenceTarget {
			return fmt.Errorf("subject %s is reserved for input fences", InputFenceTarget)
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO subjects VALUES(?,?,?,?,?,?)", v.ID, v.Generation, v.Owner, v.Revision, v.Retired, v.RetryCancelled); err != nil {
			return err
		}
	}
	for _, v := range p.Permissions {
		if v.Kind != "lifecycle" && v.Kind != "observation" && v.Kind != "message" && v.Kind != "input" && v.Kind != "external" && v.Kind != "adapter" {
			return fmt.Errorf("invalid permission kind")
		}
		if v.Kind == "input" {
			if v.Source != "local" || v.Operation != "input" || v.Revision != 0 {
				return fmt.Errorf("invalid local input permission")
			}
		} else {
			var exists int
			if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM subjects WHERE id=?", v.Source).Scan(&exists); err != nil {
				return err
			}
			if exists != 1 || v.Revision <= 0 {
				return fmt.Errorf("invalid permission source")
			}
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO permissions VALUES(?,?,?,?,?,?)", v.Kind, v.Source, v.Target, v.Operation, v.Revision, v.Obligation); err != nil {
			return err
		}
	}
	for _, v := range p.Runs {
		program, e := loadProgram(ctx, tx, v.ProgramID, limits)
		if e != nil {
			return e
		}
		if err = validateAuthorInitial(program, v.Projection); err != nil {
			return err
		}
		if err = validateProjection(v.Projection, program, limits); err != nil {
			return err
		}
		if v.Projection.Status != "open" {
			return fmt.Errorf("initial run must be open")
		}
		b, e := json.Marshal(v.Projection)
		if e != nil {
			return e
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO runs VALUES(?,?,?,?,1,0,?)", v.ID.Subject, v.ID.Generation, v.ProgramID, b, b); err != nil {
			return err
		}
		subject, e := loadSubject(ctx, tx, v.ID.Subject)
		if e != nil {
			return e
		}
		if subject.Generation != v.ID.Generation {
			return fmt.Errorf("static run must match initial subject generation")
		}
		origin, e := json.Marshal(rootOrigin{Subject: subject, ProgramID: v.ProgramID, Initial: v.Projection})
		if e != nil {
			return e
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO run_origins VALUES(?,?,'root',NULL,NULL,?)", v.ID.Subject, v.ID.Generation, origin); err != nil {
			return err
		}
	}
	if composition != nil && invocationProtocolVersion(composition.Version) {
		deployment, e := json.Marshal(compositionDeployment{Subjects: p.Subjects, Runs: p.Runs})
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO composition_deployment VALUES(1,?)", deployment); e != nil {
			return e
		}
		raw, e := json.Marshal(p.Permissions)
		if e != nil {
			return e
		}
		if _, e = tx.ExecContext(ctx, "INSERT INTO composition_permissions VALUES(1,?)", raw); e != nil {
			return e
		}
	}
	if composition != nil {
		s.composition, err = provisionComposition(ctx, tx, s.namespace, *composition, limits)
		if err != nil {
			return err
		}
	}
	// The store record binds the profiles, so the log is written after them.
	if hasAdmissionLog(version) {
		if err = createAdmissionLog(ctx, tx, version, s.namespace); err != nil {
			return err
		}
		for _, v := range p.Runs {
			if err = appendAdmission(ctx, tx, "run", admissionRef(v.ID.Subject, v.ID.Generation)); err != nil {
				return err
			}
		}
	}
	if composition != nil {
		_, err = validateCompositionStore(ctx, tx, limits)
	} else {
		_, err = validateLedger(ctx, tx, limits)
	}
	return err
}

func insertArtifact(ctx context.Context, tx *sql.Tx, a Artifact, l Limits) error {
	if !supportedSemantics(a.Semantics) {
		return ErrVersion
	}
	if a.ID != programHash(a.Bytes) {
		return fmt.Errorf("program ID does not match initial artifact bytes")
	}
	if len(a.Bytes) > l.MaxProgramBytes || l.MaxProgramBytes <= 0 {
		return ErrLimit
	}
	var p Program
	if err := decode(a.Bytes, &p); err != nil {
		return err
	}
	if p.Semantics != a.Semantics {
		return ErrVersion
	}
	if err := validateProgram(p); err != nil {
		return err
	}
	version, e := storedRequestAuthorityVersion(ctx, tx)
	if e != nil {
		return e
	}
	if e = validateRequestAuthorityProgram(p, version); e != nil {
		return e
	}
	physical, e := physicalSchemaNumber(ctx, tx)
	if e != nil {
		return e
	}
	if e = checkTimedProgram(p.Semantics, physical); e != nil {
		return e
	}
	if refusesAmbiguousPrograms(physical) {
		if e = strictProgramText(a.Bytes, p); e != nil {
			return e
		}
	}
	var sem string
	var existing []byte
	err := tx.QueryRowContext(ctx, "SELECT semantics,bytes FROM programs WHERE id=?", a.ID).Scan(&sem, &existing)
	if err == nil {
		if sem != a.Semantics || !bytes.Equal(existing, a.Bytes) {
			return ErrConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO programs VALUES(?,?,?)", a.ID, a.Semantics, a.Bytes)
	return err
}
func loadProgram(ctx context.Context, q queryer, id string, l Limits) (Program, error) {
	var a Artifact
	a.ID = id
	if err := q.QueryRowContext(ctx, "SELECT semantics,bytes FROM programs WHERE id=?", id).Scan(&a.Semantics, &a.Bytes); err != nil {
		return Program{}, err
	}
	if l.protocol != nil {
		return l.protocol.protocolArtifact(a)
	}
	if !supportedSemantics(a.Semantics) {
		return Program{}, ErrVersion
	}
	if a.ID != programHash(a.Bytes) {
		return Program{}, fmt.Errorf("artifact hash: %w", ErrCorrupt)
	}
	if len(a.Bytes) > l.MaxProgramBytes || l.MaxProgramBytes <= 0 {
		return Program{}, ErrLimit
	}
	var p Program
	if err := decode(a.Bytes, &p); err != nil {
		return Program{}, err
	}
	if p.Semantics != a.Semantics {
		return Program{}, ErrVersion
	}
	version, e := storedRequestAuthorityVersion(ctx, q)
	if e != nil {
		return p, e
	}
	if e = validateRequestAuthorityProgram(p, version); e != nil {
		return p, e
	}
	return p, validateProgram(p)
}

// Open validates the full retained ledger before advancing epochs. Epoch changes
// preserve every logical projection, pending identity and observation consumption.
func Open(ctx context.Context, path string, limits Limits) (*Store, error) {
	return openStore(ctx, path, limits, false)
}

func openStore(ctx context.Context, path string, limits Limits, composition bool) (store *Store, err error) {
	real, err := canonicalPath(path, false)
	if err != nil {
		return nil, err
	}
	lock, err := acquire(real)
	if err != nil {
		return nil, err
	}
	defer func() {
		if store == nil {
			err = errors.Join(err, lock.Close())
		}
	}()
	// Check the retained journal mode before the writer can change it. Keep
	// the reader alive across a failed writer close: otherwise SQLite can
	// checkpoint a killed owner's committed WAL even after a rollback.
	reader, err := connect(ctx, real, true)
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	s, err := connect(ctx, real, false)
	if err != nil {
		return nil, err
	}
	defer func() {
		if store == nil {
			err = errors.Join(err, s.Close())
		}
	}()
	// SQLite only applies its spill policy outside a transaction. Use a
	// separate writer for validation and activation so a failed large renewal
	// cannot leave uncommitted WAL frames, and normal execution keeps its
	// original pager settings. Both connections are under the same owner lock.
	renewal, err := connect(ctx, real, false)
	if err != nil {
		return nil, err
	}
	defer renewal.Close()
	if _, err = renewal.conn.ExecContext(ctx, "PRAGMA cache_spill=OFF"); err != nil {
		return nil, err
	}
	tx, err := renewal.conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	limits = storeLimits(ctx, tx, limits)
	s.limits = limits
	var report ReplayReport
	if composition {
		report, err = validateCompositionStore(ctx, tx, limits)
		if err == nil {
			s.composition, err = readCompositionProfile(ctx, tx, limits)
		}
	} else {
		report, err = validateLedger(ctx, tx, limits)
		if err == nil {
			n, e := schemaNumber(ctx, tx)
			if e != nil {
				return nil, e
			}
			if isCompositionSchema(n) {
				s.composition, err = readCompositionProfile(ctx, tx, limits)
			}
		}
	}
	if err != nil {
		return nil, err
	}
	stored, err := storedSchemaNumber(ctx, tx)
	if err != nil {
		return nil, err
	}
	s.reconciliation = protocolSchemaNumber(stored) == reconciliationSchemaVersion
	s.dispatchAdmissions = hasDispatchAdmissionSchema(stored)
	s.release = isReleaseFormat(stored)
	s.peerSettlement = isPeerSettlementFormat(stored)
	s.templateAdmission = isTemplateAdmissionFormat(stored)
	physical, err := physicalSchemaNumber(ctx, tx)
	if err != nil {
		return nil, err
	}
	if hasListSegments(physical) {
		s.segments = segmentCache{} // writer state comes only from committed rows
	}
	s.admissionOrder = consumesInAdmissionOrder(physical)
	s.timers = hasTimers(physical)
	s.callTimers = hasCallTimers(physical)
	s.permitsRelease = s.release && permitsRelease(physical)
	s.statements = adoptsStatements(physical)
	s.namespace = report.Namespace
	for _, r := range report.Runs {
		if r.Projection.Status != "open" {
			continue
		}
		if r.Epoch == math.MaxInt64 {
			return nil, ErrLimit
		}
		if _, err = tx.ExecContext(ctx, "UPDATE runs SET epoch=epoch+1 WHERE subject=? AND generation=?", r.ID.Subject, r.ID.Generation); err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	s.lock, s.lockPath = lock, real+".lock"
	s.initializeExecution(ctx)
	return s, nil
}

// checkOwnership detects loss of the owner lock: the open lock file must still
// be the file at the lock path. flock excludes a second owner only while every
// Open locks that same inode, so an unlinked or replaced lock file lets a second
// Open succeed (FR-20261205-2). This is detection, not exclusion. A loss that
// happens between this check and the commit or call that follows it is not
// seen until the next check.
func (s *Store) checkOwnership() error {
	if s.ownershipLost.Load() {
		return ErrOwnershipLost
	}
	s.lockMu.Lock()
	lock, released := s.lock, s.lockReleased
	var held os.FileInfo
	var err error
	if lock != nil && !released {
		held, err = lock.Stat()
	}
	s.lockMu.Unlock()
	if lock == nil || released {
		return nil // no owner lock to lose; a closed store refuses writes elsewhere
	}
	if err != nil {
		return fmt.Errorf("check owner lock: %w", err)
	}
	current, err := os.Lstat(s.lockPath)
	if errors.Is(err, os.ErrNotExist) || err == nil && !os.SameFile(held, current) {
		s.ownershipLost.Store(true)
		return ErrOwnershipLost
	}
	if err != nil {
		return fmt.Errorf("check owner lock: %w", err)
	}
	return nil
}
func (s *Store) Close() error {
	s.ownerMu.Lock()
	if !s.closing {
		s.closing = true
		if s.ownerClosing != nil {
			close(s.ownerClosing)
		}
	}
	done := s.runDone
	if s.runCancel != nil {
		s.runCancel()
	}
	s.ownerMu.Unlock()
	if done != nil {
		<-done
	}
	s.ownerUsers.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	s.execution = nil
	var errs []error
	if s.conn != nil {
		errs = append(errs, s.conn.Close())
	}
	if s.db != nil {
		errs = append(errs, s.db.Close())
	}
	// Never unlink the lock file: waiters must continue to refer to one inode.
	// An adapter call abandoned after ignoring cancellation may still send, so
	// this owner has not ended: the lock stays held until the call returns or
	// the process exits, and no later owner can open the store or release the
	// operation (Phase 4E R1) before then.
	s.lockMu.Lock()
	s.lockReleased = true
	closeLock := s.lockHolds == 0
	s.lockMu.Unlock()
	if closeLock && s.lock != nil {
		errs = append(errs, s.lock.Close())
	}
	return errors.Join(errs...)
}

// holdLock keeps the store lock held while one adapter call runs, past Close
// if need be. The returned function drops the hold exactly once.
func (s *Store) holdLock() func() {
	s.lockMu.Lock()
	s.lockHolds++
	s.lockMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.lockMu.Lock()
			s.lockHolds--
			closeLock := s.lockHolds == 0 && s.lockReleased
			s.lockMu.Unlock()
			if closeLock && s.lock != nil {
				_ = s.lock.Close() // no caller is left to report to; the fd is only the lock
			}
		})
	}
}

const loadRunSQL = `SELECT r.program_id,r.epoch,r.sequence,s.revision,r.projection,(SELECT schema_version FROM metadata WHERE singleton=1) FROM runs r JOIN subjects s ON s.id=r.subject WHERE r.subject=? AND r.generation=?`

// loadRun reads a run's current state. Its ProgramID is the version in force.
func loadRun(ctx context.Context, q queryer, id RunID) (RunState, error) {
	r := RunState{ID: id}
	var data []byte
	var physical int
	err := q.QueryRowContext(ctx, loadRunSQL, id.Subject, id.Generation).Scan(&r.ProgramID, &r.Epoch, &r.Sequence, &r.Revision, &data, &physical)
	if err != nil {
		return RunState{}, err
	}
	if hasUpgrades(physical) {
		// runs.program_id names the version the run started with.
		if r.ProgramID, err = versionInForce(ctx, q, id, r.ProgramID); err != nil {
			return RunState{}, err
		}
	}
	if err = decode(data, &r.Projection); err != nil {
		return RunState{}, err
	}
	return r, nil
}
func (s *Store) Snapshot(ctx context.Context, id RunID) (RunState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return RunState{}, sql.ErrConnDone
	}
	return loadRun(ctx, s.conn, id)
}

// recordObservation is a trusted runtime admission primitive, not a transport API.
// Its caller must establish provenance and original binding. Later message and
// settlement protocols perform that authentication before inserting observations.
func (s *Store) recordObservation(ctx context.Context, o Observation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return sql.ErrConnDone
	}
	tx, err := s.beginOwnedTx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = insertObservation(ctx, tx, o, s.limits); err != nil {
		return err
	}
	return s.commitOwnedTx(ctx, tx)
}

// insertObservation is the only function that admits an observation. In a timed
// store it first fires the target's wait if that is due, so that no caller can
// put a late observation ahead of a timeout (timers.go).
func insertObservation(ctx context.Context, tx *sql.Tx, o Observation, limits Limits) error {
	if o.ID == "" || o.Run.Subject == "" || o.Run.Generation <= 0 || o.Kind == "" || o.Provenance == "" || o.Source == "" || o.SourceGeneration <= 0 || o.Payload == nil {
		return fmt.Errorf("invalid observation")
	}
	for k, v := range o.Payload {
		if k == "" || !validValue(v) {
			return fmt.Errorf("invalid observation payload")
		}
	}
	if err := checkSize(o, limits.MaxObservationBytes); err != nil {
		return err
	}
	b, err := json.Marshal(o)
	if err != nil {
		return err
	}
	var old []byte
	err = tx.QueryRowContext(ctx, "SELECT descriptor FROM observations WHERE id=?", o.ID).Scan(&old)
	if err == nil {
		if !bytes.Equal(old, b) {
			return ErrConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	reading, err := beforeAdmission(ctx, tx, o.Run, limits)
	if err != nil {
		return err
	}
	return retainObservation(ctx, tx, o, b, reading)
}

// retainObservation writes a new observation, the reading taken for it if any,
// and its log record. descriptor is o's canonical encoding. Only
// insertObservation and fire call it.
func retainObservation(ctx context.Context, tx *sql.Tx, o Observation, descriptor []byte, reading *int64) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO observations(id,subject,generation,descriptor) VALUES(?,?,?,?)", o.ID, o.Run.Subject, o.Run.Generation, descriptor)
	if err != nil {
		return err
	}
	if reading != nil {
		if _, err = tx.ExecContext(ctx, "INSERT INTO observation_readings VALUES(?,?)", o.ID, *reading); err != nil {
			return err
		}
	}
	return appendAdmission(ctx, tx, "observation", admissionRef(o.ID))
}

// Commit selects at most one retained observation and evaluates inside the same
// transaction as consumption, history, successor, intents and terminal retention.
// No speculative result can dispatch through this API.
func (s *Store) Commit(ctx context.Context, a Authority, selected string) (RunState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return RunState{}, sql.ErrConnDone
	}
	tx, err := s.beginOwnedTx(ctx)
	if err != nil {
		return RunState{}, err
	}
	defer tx.Rollback()
	r, err := loadRun(ctx, tx, a.Run)
	if errors.Is(err, sql.ErrNoRows) {
		return RunState{}, ErrStale
	}
	if err != nil {
		return RunState{}, err
	}
	var generation int64
	var retired bool
	if err = tx.QueryRowContext(ctx, "SELECT generation,retired FROM subjects WHERE id=?", a.Run.Subject).Scan(&generation, &retired); err != nil {
		return RunState{}, err
	}
	if a != r.Authority() || generation != a.Run.Generation || retired {
		return RunState{}, ErrStale
	}
	if r.Projection.Status != "open" {
		return RunState{}, ErrClosed
	}
	if r.Sequence == math.MaxInt64 {
		return RunState{}, ErrLimit
	}
	p, err := loadProgram(ctx, tx, r.ProgramID, s.limits)
	if err == nil && s.invocationEnabled() {
		p, err = boundCompositionProgram(ctx, tx, p, r.ID, s.limits)
	}
	if err != nil {
		return RunState{}, err
	}
	var observation *Observation
	if selected != "" {
		var b []byte
		var consumed sql.NullInt64
		var subject string
		var gen int64
		if err = tx.QueryRowContext(ctx, "SELECT subject,generation,descriptor,consumed_sequence FROM observations WHERE id=?", selected).Scan(&subject, &gen, &b, &consumed); errors.Is(err, sql.ErrNoRows) {
			return RunState{}, ErrIneligible
		}
		if err != nil {
			return RunState{}, err
		}
		if consumed.Valid || subject != a.Run.Subject || gen != a.Run.Generation {
			return RunState{}, ErrIneligible
		}
		observation = &Observation{}
		if err = decode(b, observation); err != nil {
			return RunState{}, err
		}
		if observation.ID != selected || observation.Run != a.Run {
			return RunState{}, ErrCorrupt
		}
		released, err := releasedOperations(ctx, tx)
		if err != nil {
			return RunState{}, err
		}
		if supersededByRelease(released, *observation) {
			return RunState{}, ErrIneligible
		}
	}
	reduction, err := Reduce(p, r.Projection, observation, r.ID, r.Sequence+1, s.limits)
	if err != nil {
		return RunState{}, err
	}
	if s.admissionOrder && selected != "" {
		if err = checkAdmissionOrder(ctx, tx, p, r, selected, s.limits); err != nil {
			return RunState{}, err
		}
	}
	if slot, guarded := s.continuationSlot(r.ID); guarded {
		if err = checkContinuationIntents(ctx, tx, slot, r, reduction.Intents); err != nil {
			return RunState{}, err
		}
	}
	r.Sequence++
	r.Projection = reduction.Projection
	successor, err := json.Marshal(r.Projection)
	if err != nil {
		return RunState{}, err
	}
	intents, err := json.Marshal(reduction.Intents)
	if err != nil {
		return RunState{}, err
	}
	var selectedArg any
	if selected != "" {
		selectedArg = selected
	}
	if selected != "" {
		if _, err = tx.ExecContext(ctx, "UPDATE observations SET consumed_sequence=? WHERE id=?", r.Sequence, selected); err != nil {
			return RunState{}, err
		}
	}
	storedSuccessor, storedIntents := successor, intents
	if s.segments != nil {
		if storedSuccessor, err = storeDocument(ctx, tx, s.segments, r.ID, historySuccessorDoc(r.ID, r.Sequence), successor); err != nil {
			return RunState{}, err
		}
		if storedIntents, err = storeDocument(ctx, tx, s.segments, r.ID, historyIntentsDoc(r.ID, r.Sequence), intents); err != nil {
			return RunState{}, err
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO history VALUES(?,?,?,?,?,?,?,?)", r.ID.Subject, r.ID.Generation, r.Sequence, r.Epoch, r.Revision, selectedArg, storedSuccessor, storedIntents); err != nil {
		return RunState{}, err
	}
	if err = appendAdmission(ctx, tx, "commit", admissionRef(r.ID.Subject, r.ID.Generation, r.Sequence)); err != nil {
		return RunState{}, err
	}
	if reduction.Within != nil {
		if err = armWait(ctx, tx, p, r, *reduction.Within); err != nil {
			return RunState{}, err
		}
	}
	for _, intent := range reduction.Intents {
		if err = validateRequestAuthorityIntent(ctx, tx, intent, r.Revision); err != nil {
			return RunState{}, err
		}
		b, e := json.Marshal(intent)
		if e != nil {
			return RunState{}, e
		}
		if s.segments != nil {
			if b, err = storeDocument(ctx, tx, s.segments, r.ID, intentDoc(intent.ID), b); err != nil {
				return RunState{}, err
			}
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO intents VALUES(?,?,?,?,?,?,?)", intent.ID, r.ID.Subject, r.ID.Generation, r.Sequence, intent.Ordinal, r.Revision, b); err != nil {
			return RunState{}, err
		}
	}
	if _, err = tx.ExecContext(ctx, "UPDATE runs SET sequence=?,projection=? WHERE subject=? AND generation=?", r.Sequence, successor, r.ID.Subject, r.ID.Generation); err != nil {
		return RunState{}, err
	}
	unsupportedDestinations := false
	if r.Projection.Status != "open" {
		destinations, e := terminalDestinations(ctx, tx, r.ID.Subject, r.Revision)
		if e != nil {
			return RunState{}, e
		}
		unsupportedDestinations = len(destinations) != 0
		b, e := json.Marshal(destinations)
		if e != nil {
			return RunState{}, e
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO terminal_obligations VALUES(?,?,?,?,?,?,NULL,?)", r.ID.Subject, r.ID.Generation, r.Sequence, successor, b, []byte("{}"), r.Revision); err != nil {
			return RunState{}, err
		}
	}
	if err = s.recordCompositionExecution(ctx, tx, r.ID, r.Sequence); err != nil {
		return RunState{}, err
	}
	event := boundary.Event{Boundary: "execution.staged", Phase: "pre-commit", Subject: r.ID.Subject, Generation: r.ID.Generation, Epoch: r.Epoch, Sequence: r.Sequence}
	if len(reduction.Intents) > 0 {
		event.Intent = reduction.Intents[0].ID
	}
	if r.Projection.Status != "open" {
		event.Phase = "terminal"
	}
	if err = boundary.Reached(ctx, event); err != nil {
		return RunState{}, err
	}
	if err = s.commitOwnedTx(ctx, tx, executionDelta{run: r.ID, observations: []string{selected}, intents: reduction.Intents, unsupported: unsupportedDestinations}); err != nil {
		return RunState{}, err
	}
	event.Boundary = "execution.committed"
	if event.Phase != "terminal" {
		event.Phase = "post-commit"
	}
	if err = boundary.Reached(ctx, event); err != nil {
		// A post-commit notification failure does not undo the durable transition.
		return r, err
	}
	return r, nil
}
func terminalDestinations(ctx context.Context, q queryer, subject string, revision int64) ([]TerminalDestination, error) {
	rows, err := q.QueryContext(ctx, "SELECT DISTINCT target,obligation FROM permissions WHERE kind='observation' AND operation='terminal' AND source=? AND revision=? ORDER BY target,obligation", subject, revision)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	destinations := []TerminalDestination{}
	for rows.Next() {
		var destination TerminalDestination
		if err = rows.Scan(&destination.Target, &destination.Obligation); err != nil {
			return nil, err
		}
		destinations = append(destinations, destination)
	}
	return destinations, rows.Err()
}

// Namespace returns the immutable namespace assigned during provisioning.
// Renames and database copies retain it; independent concurrent use of copies is unsupported.
func (s *Store) Namespace() string { return s.namespace }

// ExternalKey canonically binds an external operation to a provisioned namespace
// and local intent identity. Physical epochs and workers do not change this key.
func ExternalKey(namespace, intentID string) string {
	raw, _ := json.Marshal([]any{ExternalKeyVersion, namespace, intentID})
	return string(raw)
}

// Read version fields first so version-1 metadata is rejected without querying
// columns that did not exist in that schema. No migration or historical rekey occurs.
func readNamespace(ctx context.Context, q queryer) (string, error) {
	if err := admissionGate(ctx, q); err != nil {
		return "", err
	}
	var schemaVersion, userVersion int
	var semantics string
	if err := q.QueryRowContext(ctx, "SELECT schema_version,semantics FROM metadata WHERE singleton=1").Scan(&schemaVersion, &semantics); err != nil {
		return "", err
	}
	if err := q.QueryRowContext(ctx, "PRAGMA user_version").Scan(&userVersion); err != nil {
		return "", err
	}
	base := protocolSchemaNumber(formatBody(schemaVersion))
	wantSemantics, wantKey := SemanticVersion, ExternalKeyVersion
	if isProtocolFormat(schemaVersion) {
		wantSemantics, wantKey = protocolProfileName, protocolKeyVersion
	}
	if (base != SchemaVersion && !isCompositionSchema(base)) || userVersion != schemaVersion || semantics != wantSemantics {
		return "", ErrVersion
	}
	var namespace string
	var keyVersion int
	if err := q.QueryRowContext(ctx, "SELECT key_version,namespace FROM metadata WHERE singleton=1").Scan(&keyVersion, &namespace); err != nil {
		return "", err
	}
	if keyVersion != wantKey {
		return "", ErrVersion
	}
	if !validNamespace(namespace) {
		return "", corrupt("invalid store namespace")
	}
	return namespace, nil
}

func validNamespace(namespace string) bool {
	decoded, err := hex.DecodeString(namespace)
	return err == nil && len(decoded) == 32 && hex.EncodeToString(decoded) == namespace
}
