package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// stdioConn is newline-delimited JSON-RPC over a server process's standard
// streams.
type stdioConn struct {
	cmd   *exec.Cmd
	stdin io.WriteCloser
	// cancelParams builds the params of notifications/cancelled for the
	// negotiated revision.
	cancelParams func(id int64) json.RawMessage

	writeMu sync.Mutex
	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan message
	closed  bool
	failure error
	done    chan struct{}
}

func startStdio(s Server) (*stdioConn, error) {
	cmd := exec.Command(s.Command, s.Args...)
	cmd.Env, cmd.Dir = s.Env, s.Dir
	cmd.Stderr = s.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("mcp: start %s: %w", s.Name, err)
	}
	c := &stdioConn{cmd: cmd, stdin: stdin, pending: map[int64]chan message{}, done: make(chan struct{})}
	go c.read(stdout)
	return c, nil
}

// call writes one request and waits for its response. It returns errNotSent
// (wrapped) only if nothing was written.
func (c *stdioConn) call(ctx context.Context, out outgoing) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("%w: %v", errNotSent, err)
	}
	c.mu.Lock()
	if c.closed || c.failure != nil {
		err := c.failure
		c.mu.Unlock()
		return nil, fmt.Errorf("%w: connection closed: %v", errNotSent, err)
	}
	c.nextID++
	id := c.nextID
	ch := make(chan message, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	raw, _ := json.Marshal(message{JSONRPC: "2.0", ID: json.RawMessage(strconv.FormatInt(id, 10)), Method: out.method, Params: out.params})
	if written, err := c.write(raw); err != nil {
		if written == 0 {
			return nil, fmt.Errorf("%w: %v", errNotSent, err)
		}
		return nil, err
	}
	select {
	case m := <-ch:
		return m.outcome()
	case <-ctx.Done():
		if c.cancelParams != nil {
			_ = c.notify("notifications/cancelled", c.cancelParams(id), "")
		}
		return nil, ctx.Err()
	case <-c.done:
		return nil, fmt.Errorf("mcp: server exited: %v", c.dead())
	}
}

func (c *stdioConn) notify(method string, params json.RawMessage, _ string) error {
	raw, _ := json.Marshal(message{JSONRPC: "2.0", Method: method, Params: params})
	_, err := c.write(raw)
	return err
}

func (c *stdioConn) write(raw []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.stdin.Write(append(raw, '\n'))
}

// read delivers responses to waiting requests. A legacy server may also send
// requests (ping, sampling, roots); ping is answered, the rest refused.
func (c *stdioConn) read(stdout io.Reader) {
	r := bufio.NewReaderSize(stdout, 64<<10)
	var err error
	for {
		var line []byte
		line, err = readLine(r)
		if err != nil {
			break
		}
		var m message
		if json.Unmarshal(line, &m) != nil || m.JSONRPC != "2.0" {
			continue
		}
		if m.Method != "" {
			if len(m.ID) > 0 {
				raw, _ := json.Marshal(answerServerRequest(m))
				_, _ = c.write(raw)
			}
			continue
		}
		id, perr := strconv.ParseInt(string(m.ID), 10, 64)
		if perr != nil {
			continue
		}
		c.mu.Lock()
		ch := c.pending[id]
		delete(c.pending, id)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
	c.mu.Lock()
	if c.failure == nil {
		c.failure = err
	}
	c.mu.Unlock()
	close(c.done)
}

func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		line = append(line, chunk...)
		if len(line) > MaxMessageBytes {
			return nil, errors.New("mcp: message over MaxMessageBytes")
		}
		if !isPrefix {
			return line, nil
		}
	}
}

func (c *stdioConn) dead() error {
	select {
	case <-c.done:
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.failure == nil {
			return io.EOF
		}
		return c.failure
	default:
		return nil
	}
}

// close closes the server's stdin, waits up to two seconds for it to exit,
// then kills it.
func (c *stdioConn) close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.mu.Unlock()
	_ = c.stdin.Close()
	exited := make(chan error, 1)
	go func() { exited <- c.cmd.Wait() }()
	select {
	case err := <-exited:
		return ignoreExit(err)
	case <-time.After(2 * time.Second):
		_ = c.cmd.Process.Signal(os.Kill)
		return ignoreExit(<-exited)
	}
}

func ignoreExit(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return nil
	}
	return err
}
