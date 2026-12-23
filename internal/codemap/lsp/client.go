package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kennyjsa/kluzo/internal/platform/exec"
)

// client is a minimal JSON-RPC client of one language server over stdio.
type client struct {
	proc    *exec.Process
	wmu     sync.Mutex
	pmu     sync.Mutex
	next    int64
	pending map[int64]chan reply
	done    chan struct{} // closed when the server's output ends
}

type reply struct {
	result json.RawMessage
	err    error
}

type message struct {
	ID     *json.RawMessage `json:"id,omitempty"`
	Method string           `json:"method,omitempty"`
	Params json.RawMessage  `json:"params,omitempty"`
	Result json.RawMessage  `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func startClient(spec exec.Spec) (*client, error) {
	p, err := exec.Start(spec)
	if err != nil {
		return nil, err
	}
	c := &client{proc: p, pending: map[int64]chan reply{}, done: make(chan struct{})}
	go c.read()
	return c, nil
}

// read dispatches what the server sends until its output ends.
func (c *client) read() {
	defer close(c.done)
	defer c.failPending()
	r := bufio.NewReader(c.proc.Stdout())
	for {
		n := -1
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			line = strings.TrimSpace(line)
			if line == "" {
				break
			}
			if v, ok := strings.CutPrefix(line, "Content-Length:"); ok {
				n, _ = strconv.Atoi(strings.TrimSpace(v))
			}
		}
		if n < 0 {
			return
		}
		body := make([]byte, n)
		if _, err := io.ReadFull(r, body); err != nil {
			return
		}
		var m message
		if json.Unmarshal(body, &m) != nil {
			continue
		}
		switch {
		case m.Method != "" && m.ID != nil:
			c.answer(m)
		case m.ID != nil:
			c.deliver(m)
		}
	}
}

// answer replies to a request of the server: the client has nothing to
// configure, so every answer is empty.
func (c *client) answer(m message) {
	var result any
	if m.Method == "workspace/configuration" {
		var p struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(m.Params, &p)
		result = make([]any, len(p.Items))
	}
	_ = c.write(map[string]any{"jsonrpc": "2.0", "id": m.ID, "result": result})
}

func (c *client) deliver(m message) {
	var id int64
	if json.Unmarshal(*m.ID, &id) != nil {
		return
	}
	c.pmu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.pmu.Unlock()
	if ch == nil {
		return
	}
	if m.Error != nil {
		ch <- reply{err: fmt.Errorf("language server: %s", m.Error.Message)}
		return
	}
	ch <- reply{result: m.Result}
}

func (c *client) failPending() {
	c.pmu.Lock()
	defer c.pmu.Unlock()
	for id, ch := range c.pending {
		ch <- reply{err: errors.New("language server stopped: " + c.proc.Stderr())}
		delete(c.pending, id)
	}
}

func (c *client) write(v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_, err = fmt.Fprintf(c.proc.Stdin(), "Content-Length: %d\r\n\r\n%s", len(body), body)
	return err
}

// call sends a request and decodes the result into out (nil to drop it).
func (c *client) call(ctx context.Context, method string, params, out any) error {
	ch := make(chan reply, 1)
	c.pmu.Lock()
	select {
	case <-c.done:
		c.pmu.Unlock()
		return errors.New("language server stopped: " + c.proc.Stderr())
	default:
	}
	c.next++
	id := c.next
	c.pending[id] = ch
	c.pmu.Unlock()
	if err := c.write(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		return err
	}
	select {
	case r := <-ch:
		if r.err != nil || out == nil || len(r.result) == 0 {
			return r.err
		}
		return json.Unmarshal(r.result, out)
	case <-ctx.Done():
		c.pmu.Lock()
		delete(c.pending, id)
		c.pmu.Unlock()
		return ctx.Err()
	}
}

func (c *client) notify(method string, params any) error {
	return c.write(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

// close asks the server to exit and stops its process group.
func (c *client) close() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = c.call(ctx, "shutdown", nil, nil)
	_ = c.notify("exit", nil)
	_ = c.proc.Stdin().Close()
	c.proc.Terminate(time.Second)
	<-c.done
	c.proc.Wait()
}
