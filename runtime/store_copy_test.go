package runtime_test

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/mattn/go-sqlite3"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// These tests are the evidence for docs/store-operations.md: what each way of
// moving, copying, backing up and restoring a store does to its identity and
// to its record of external calls.

var seat = schema.Record{"seat": {Kind: "string", MaxBytes: 8}}

func bookerProvision(t *testing.T) runtime.Provision {
	t.Helper()
	program, err := author.Compile(author.Definition{
		Name:    "booker",
		Outputs: seat,
		Ports:   map[string]author.Port{"orders": {Peer: "local", Local: true, Obligation: "order", Receive: seat}},
		Effects: map[string]author.Effect{"book": {Capability: "booking", Input: seat, Output: seat}},
		Steps: []author.Step{
			author.Receive("orders", map[string]string{"seat": "wanted"}),
			author.Request("booking", "book", map[string]author.Expr{"seat": author.Var("wanted")}, nil),
			author.Await("book", "booking", map[string]string{"seat": "seat", schema.ResultValid: "booked"}),
			author.IfEqual(author.Var("booked"), author.Boolean(true), []author.Step{author.Success()}, []author.Step{author.Failure()}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := (author.Application{"booker": {Artifact: program}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func newBooker(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent.sqlite")
	s, err := runtime.Create(t.Context(), path, bookerProvision(t), runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func order(t *testing.T, path, id, wanted string) {
	t.Helper()
	s, err := runtime.Open(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	r, err := s.AdmitInput(t.Context(), runtime.Input{TransportID: id, LogicalID: id, Target: "booker", Generation: 1,
		Obligation: "order", Payload: map[string]schema.Value{"seat": schema.Text(wanted)}})
	if err != nil || !r.Accepted {
		t.Fatalf("admit: %+v %v", r, err)
	}
}

// booking is the outside world: it records the key and seat of every call.
type booking struct {
	keys, seats []string
	during      func() // runs while a call is in flight
}

func (b *booking) run(t *testing.T, path string) runtime.RunReport {
	t.Helper()
	s, err := runtime.Open(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	report, err := s.Run(t.Context(), runtime.RunOptions{MaxSteps: 100, MaxDispatch: 100, Adapters: map[string]effects.Adapter{
		"booking": effects.Func("test/booking/v1", map[string]effects.ToolFunc{
			"book": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
				b.keys, b.seats = append(b.keys, r.Key), append(b.seats, r.Payload["seat"].Text)
				if b.during != nil {
					b.during()
				}
				return r.Payload, nil
			},
		})}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err != nil {
		t.Fatalf("replay: %v", err)
	}
	return report
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(out, in); err == nil {
		err = out.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
}

// onlineBackup is SQLite's backup API, which the sqlite3 shell's .backup uses.
func onlineBackup(t *testing.T, from, to string) {
	t.Helper()
	open := func(dsn string) (*sql.DB, *sql.Conn) {
		db, err := sql.Open("sqlite3", dsn)
		if err != nil {
			t.Fatal(err)
		}
		c, err := db.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return db, c
	}
	src, sc := open("file:" + from + "?mode=ro")
	defer src.Close()
	defer sc.Close()
	dst, dc := open(to)
	defer dst.Close()
	defer dc.Close()
	err := dc.Raw(func(d any) error {
		return sc.Raw(func(s any) error {
			b, err := d.(*sqlite3.SQLiteConn).Backup("main", s.(*sqlite3.SQLiteConn), "main")
			if err != nil {
				return err
			}
			if _, err = b.Step(-1); err != nil {
				return err
			}
			return b.Finish()
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

// A copy taken while a call is in flight is what a kill leaves behind.
func TestStoreCopiedDuringACall(t *testing.T) {
	for _, c := range []struct {
		name string
		copy func(t *testing.T, from, to string)
		sent int // calls the copy makes when it runs
	}{
		{"database and WAL", func(t *testing.T, from, to string) { copyFile(t, from, to); copyFile(t, from+"-wal", to+"-wal") }, 0},
		{"SQLite online backup", onlineBackup, 0},
		{"database without its WAL", copyFile, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := newBooker(t)
			order(t, path, "o1", "1A")
			copied := filepath.Join(t.TempDir(), "copy.sqlite")
			world := &booking{}
			world.during = func() { world.during = nil; c.copy(t, path, copied) }
			world.run(t, path)
			report := world.run(t, copied)
			if got := len(world.keys) - 1; got != c.sent {
				t.Fatalf("the copy sent %d calls, want %d", got, c.sent)
			}
			if c.sent == 0 {
				if len(report.UnknownAdapters) != 1 {
					t.Fatalf("the copy lost the call in flight: %+v", report)
				}
			} else if world.keys[0] != world.keys[1] {
				t.Fatal("the lost call was repeated under another key")
			}
		})
	}
}

// VACUUM INTO writes a complete file that is not in WAL mode, so it is not a
// store until its journal mode is set.
func TestVacuumIntoIsNotAStoreBackup(t *testing.T) {
	path := newBooker(t)
	copied := filepath.Join(t.TempDir(), "copy.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("VACUUM INTO ?", copied); err != nil {
		t.Fatal(err)
	}
	if s, err := runtime.Open(t.Context(), copied, runtime.DefaultLimits()); err == nil {
		s.Close()
		t.Fatal("opened a VACUUM INTO copy; docs/store-operations.md says it is refused")
	}
}

// After a clean Close with no reader the database file is the whole store, and
// a moved store goes on as the same agent.
func TestMovedStoreContinues(t *testing.T) {
	path := newBooker(t)
	order(t, path, "o1", "1A")
	if _, err := os.Stat(path + "-wal"); !os.IsNotExist(err) {
		t.Fatalf("a WAL is left after Close: %v", err)
	}
	moved := filepath.Join(t.TempDir(), "moved.sqlite")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	world := &booking{}
	if r := world.run(t, moved); len(r.OpenRuns) != 0 || len(world.keys) != 1 {
		t.Fatalf("moved store: %+v, %d calls", r, len(world.keys))
	}
}

// Copies of one provisioned store are one agent: they give different requests
// the same key. Stores made by Create are different agents.
func TestCopiedTemplateSharesKeys(t *testing.T) {
	keys := func(first, second string) []string {
		world := &booking{}
		order(t, first, "ada", "1A")
		world.run(t, first)
		order(t, second, "bob", "9F")
		world.run(t, second)
		if len(world.keys) != 2 || world.seats[0] == world.seats[1] {
			t.Fatalf("calls: %v %v", world.keys, world.seats)
		}
		return world.keys
	}
	template := newBooker(t)
	ada, bob := filepath.Join(t.TempDir(), "ada.sqlite"), filepath.Join(t.TempDir(), "bob.sqlite")
	copyFile(t, template, ada)
	copyFile(t, template, bob)
	if k := keys(ada, bob); k[0] != k[1] {
		t.Error("copies of a template have different keys; docs/store-operations.md says they share them")
	}
	if k := keys(newBooker(t), newBooker(t)); k[0] == k[1] {
		t.Error("two created stores share a key")
	}
}

// A restored backup has forgotten the calls made since it was taken. It opens,
// replays, and sends them again.
func TestRestoredBackupForgetsLaterCalls(t *testing.T) {
	path := newBooker(t)
	order(t, path, "o1", "1A")
	backup := filepath.Join(t.TempDir(), "backup.sqlite")
	onlineBackup(t, path, backup)
	world := &booking{}
	world.run(t, path)
	world.run(t, backup) // Replay accepts it; nothing reports the rollback
	if len(world.keys) != 2 || world.keys[0] != world.keys[1] {
		t.Fatalf("calls after a restore: %v", world.keys)
	}
}
