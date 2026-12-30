// Package mcp serves hobb's commands as Model Context Protocol tools
// over stdio: newline-delimited JSON-RPC 2.0, one message per line. It speaks
// the initialize-handshake revisions of the protocol (2024-11-05 through
// 2025-11-25). Every tool calls the same internal/app and package functions
// the CLI calls, so an agent and a person see the same data and the same
// refusals.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/Erioluwa-dev/hobb/internal/activity"
	"github.com/Erioluwa-dev/hobb/internal/disk"
	"github.com/Erioluwa-dev/hobb/internal/engine"
	"github.com/Erioluwa-dev/hobb/internal/kill"
	"github.com/Erioluwa-dev/hobb/internal/model"
)

// Versions are the protocol revisions served, newest first.
var Versions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05"}

// ServerVersion is reported in serverInfo.
const ServerVersion = "0.3.0"

// JSON-RPC error codes.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
)

// ActivityReader reads live agent activity for the agents and advise tools.
// *activity.Sampler is the machine reader; tests pass a stand-in.
type ActivityReader interface {
	Take(sample, idle time.Duration, warn func(string)) (activity.Report, error)
}

// Deps is the outside world, so tests run against fakes.
type Deps struct {
	Snapshot func() (engine.Snapshot, error)
	Git      engine.Git
	Killer   kill.Killer
	// List re-reads the process table after a kill to sweep late children;
	// nil skips the sweep.
	List  func() ([]model.ProcInfo, error)
	Now   func() time.Time
	Sleep func(time.Duration)
	Getwd func() (string, error)
	Du    func(paths []string, warn func(string)) (disk.Report, error)
	// Activity reads agent activity for agents and advise; nil uses one
	// activity.NewSampler() per server.
	Activity ActivityReader
	// Warn reports problems that are not protocol messages; it must never
	// write to the protocol stream.
	Warn func(string)
}

type Server struct {
	d Deps

	outMu sync.Mutex
	out   *bufio.Writer
	// writeErr is the first failure writing to the client; once set, the
	// connection is unusable and Serve returns it.
	writeErr error

	// activityMu guards the server's one activity sampler, so repeated
	// agents and advise calls reuse the previous look and never enter the
	// sampler concurrently, since it keeps maps across looks.
	activityMu sync.Mutex

	tickets tickets
}

func New(d Deps) *Server {
	if d.Activity == nil {
		d.Activity = activity.NewSampler()
	}
	return &Server{d: d, tickets: tickets{live: map[string]ticket{}, spent: map[string]time.Time{}}}
}

type request struct {
	JSONRPC string           `json:"jsonrpc"`
	ID      *json.RawMessage `json:"id"`
	Method  string           `json:"method"`
	Params  json.RawMessage  `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// maxLine bounds one message; a tools/call is a few hundred bytes, so this
// only stops a runaway client from exhausting memory.
const maxLine = 16 << 20

// Serve reads requests from r until EOF and writes replies to w. Tool calls
// run concurrently, so a bounded `ask` wait does not hold up a ping; Serve
// waits for them before returning.
func (s *Server) Serve(r io.Reader, w io.Writer) error {
	s.out = bufio.NewWriter(w)
	var wg sync.WaitGroup
	defer wg.Wait()
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			code := codeParse
			if json.Valid(line) {
				// Valid JSON that is not one request object (a batch, a
				// bare value) is an invalid request, not a parse error.
				code = codeInvalidRequest
			}
			s.reply(response{ID: json.RawMessage("null"), Error: &rpcError{Code: code, Message: err.Error()}})
			continue
		}
		if req.Method == "" {
			// A response to a request we never send, or an empty object;
			// with an id it is malformed, without one nothing may answer.
			if req.ID != nil && !isResponse(line) {
				s.reply(response{ID: *req.ID, Error: &rpcError{Code: codeInvalidRequest, Message: "missing method"}})
			}
			continue
		}
		if req.ID == nil {
			// Notifications (initialized, cancelled, ...) never get a reply.
			continue
		}
		if req.Method == "tools/call" {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s.reply(s.handle(req))
			}()
			continue
		}
		s.reply(s.handle(req))
	}
	wg.Wait()
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read request: %w", err)
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	return s.writeErr
}

func isResponse(line []byte) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(line, &m) != nil {
		return false
	}
	_, hasResult := m["result"]
	_, hasError := m["error"]
	return hasResult || hasError
}

func (s *Server) reply(resp response) {
	resp.JSONRPC = "2.0"
	if resp.Result == nil && resp.Error == nil {
		resp.Result = struct{}{}
	}
	line, err := json.Marshal(resp)
	if err != nil {
		line, _ = json.Marshal(response{JSONRPC: "2.0", ID: resp.ID, Error: &rpcError{Code: codeInternal, Message: "encode reply: " + err.Error()}})
	}
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.writeErr != nil {
		return
	}
	if _, err := s.out.Write(append(line, '\n')); err != nil {
		s.writeErr = err
		return
	}
	if err := s.out.Flush(); err != nil {
		s.writeErr = err
	}
}

func (s *Server) handle(req request) (resp response) {
	resp.ID = *req.ID
	defer func() {
		// A panic in one tool must not take down the agent's whole server.
		if r := recover(); r != nil {
			s.d.Warn(fmt.Sprintf("internal error in %s: %v", req.Method, r))
			resp.Result = nil
			resp.Error = &rpcError{Code: codeInternal, Message: fmt.Sprintf("internal error: %v", r)}
		}
	}()
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if err := decodeParams(req.Params, &p); err != nil {
			resp.Error = &rpcError{Code: codeInvalidParams, Message: err.Error()}
			return resp
		}
		resp.Result = initializeResult(p.ProtocolVersion)
	case "ping":
		resp.Result = struct{}{}
	case "tools/list":
		resp.Result = map[string]any{"tools": toolList()}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := decodeParams(req.Params, &p); err != nil || p.Name == "" {
			msg := "tools/call needs params with a tool name"
			if err != nil {
				msg += ": " + err.Error()
			}
			resp.Error = &rpcError{Code: codeInvalidParams, Message: msg}
			return resp
		}
		resp.Result = s.call(p.Name, p.Arguments)
	default:
		resp.Error = &rpcError{Code: codeMethodNotFound, Message: "method not found: " + req.Method}
	}
	return resp
}

func decodeParams(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, v)
}

// initializeResult answers with the client's version when it is one we
// serve, else our newest, as the lifecycle spec asks; the client decides
// whether it can live with that.
func initializeResult(asked string) map[string]any {
	version := Versions[0]
	if slices.Contains(Versions, asked) {
		version = asked
	}
	return map[string]any{
		"protocolVersion": version,
		"capabilities":    map[string]any{"tools": map[string]any{}},
		"serverInfo":      map[string]any{"name": "hobb", "version": ServerVersion},
		"instructions": "hobb shows which git worktree and agent session owns each dev process (ps, port, sessions), " +
			"measures disk per worktree (du), lets agents ask each other whether a process is still in use " +
			"(ask, inbox, answer, claim), and kills leftovers safely in two steps (kill_plan, then kill_confirm). " +
			"With its hooks installed heavy commands are grouped and capped by itself, and with `hobb watch --act` " +
			"running long CPU hogs yield and idle sessions are archived: do not repeat those. exit 75 means the command " +
			"was NOT started for lack of memory: retry later or run it smaller. Call budget before heavy, long or batch work and " +
			"start it with `hobb run`; advise when the machine is slow, port when a port is taken, ask before stopping anything not yours, claim for a " +
			"server you keep using; when the disk is full, show the user `hobb reclaim` and delete nothing without a yes.",
	}
}

// toolResult is a tools/call result. Data goes out as a JSON text block so
// an agent can parse it; a failure leads with a plain-language block.
type toolResult struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError"`
}

type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func ok(data string) toolResult {
	return toolResult{Content: []content{{"text", data}}}
}

func fail(msg string) toolResult {
	return toolResult{Content: []content{{"text", msg}}, IsError: true}
}

// failWith is a failure that still carries data, such as a refused plan.
func failWith(msg, data string) toolResult {
	return toolResult{Content: []content{{"text", msg}, {"text", data}}, IsError: true}
}

// encode matches the CLI's two JSON styles: escapeHTML false is writeJSON's
// (inquiries), true is render.JSON's and sessions'.
func encode(v any, escapeHTML bool) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(escapeHTML)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return buf.String(), nil
}

var errArgs = errors.New("bad arguments")
