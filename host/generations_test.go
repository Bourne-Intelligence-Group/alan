package host_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// A store in which a FollowGenerations program received a message is valid,
// and status must not call it corrupt (ALN-147).
func TestStatusAfterFollowGenerationsReceive(t *testing.T) {
	bind := map[string]string{"n": "n"}
	t.Run("receive", func(t *testing.T) {
		checkFollowStatus(t, author.Receive("in", bind), "worker/1 open waiting for message ask\n")
	})
	t.Run("receive within", func(t *testing.T) {
		// Its first commit fixes the deadline, before it waits.
		checkFollowStatus(t, author.ReceiveWithin("in", author.For(48*time.Hour), bind, nil, nil), "worker/1 open\n")
	})
}

func checkFollowStatus(t *testing.T, receive author.Step, before string) {
	t.Helper()
	a := host.App{Name: "test", Provision: func([]string) (runtime.Provision, error) {
		sender, err := author.Compile(author.Definition{
			Name:  "sender",
			Ports: map[string]author.Port{"out": {Peer: "worker", Obligation: "ask", Send: job}},
			Steps: []author.Step{author.Send("out", map[string]author.Expr{"n": author.Integer(1)}), author.Success()},
		})
		if err != nil {
			return runtime.Provision{}, err
		}
		worker, err := author.Compile(author.Definition{
			Name: "worker", FollowGenerations: true,
			Ports: map[string]author.Port{
				"in":   {Peer: "sender", Obligation: "ask", Receive: job},
				"jobs": {Peer: "local", Local: true, Obligation: "job", Receive: schema.Record{"n": {Kind: "int"}}},
			},
			Steps: []author.Step{
				receive,
				author.Receive("jobs", map[string]string{"n": "m"}),
				author.Success(),
			},
		})
		if err != nil {
			return runtime.Provision{}, err
		}
		return author.Application{"sender": {Artifact: sender}, "worker": {Artifact: worker}}.Provision()
	}}
	store := filepath.Join(t.TempDir(), "s.sqlite")
	execute(t, a, "init", store)
	if out := execute(t, a, "status", store); out != "sender/1 open\n"+before {
		t.Fatalf("status before the message: %q", out)
	}
	execute(t, a, "run", store)
	if out := execute(t, a, "status", store); out != "sender/1 succeeded\nworker/1 open waiting for input job\n" {
		t.Fatalf("status after the message: %q", out)
	}
}
