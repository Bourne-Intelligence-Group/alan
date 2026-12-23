package alantest_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func TestReviewLoop(t *testing.T) {
	call := alantest.Call("echo", map[string]schema.Value{"text_in": schema.Text("h")})
	// every option at once with the smallest text bound the tool allows
	o := loopOptions()
	setTool(&o, func(x *author.Tool) { x.Approval, x.ApprovalTimeout, x.Timeout = true, time.Hour, time.Minute })
	o.ModelTimeout, o.ModelAttempts, o.Turns = time.Minute, 3, 4
	slow := call
	slow.Unanswered = 2
	tool := alantest.NoAnswer(loopEcho())
	n := 0
	a := toolLoopAgent(t, o, alantest.Model(slow, call, call, alantest.Finish("d")), tool)
	a.Decide = func(author.ToolCall) (bool, string) { n++; return true, "ok" }
	snap := alantest.CheckRestarts(t, a)
	r, _ := snap.Run(agentRun)
	t.Log(r.Projection.Status, resultRows(t, snap))
	if resultRows(t, snap) != "timed_out unresolved_duplicate unresolved_duplicate" {
		t.Error("rows")
	}
	for _, attempts := range []int{10, 100, 1000, 100000} {
		o := loopOptions()
		o.ModelTimeout, o.ModelAttempts = time.Minute, attempts
		at := time.Now()
		d, err := author.ToolLoop(o)
		if err == nil {
			_, err = author.Compile(d)
		}
		msg := "ok"
		if err != nil {
			msg = err.Error()
		}
		t.Log("attempts", attempts, time.Since(at), msg[:min(len(msg), 160)])
	}
	_ = strings.Join
}
