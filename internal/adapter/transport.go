package adapter

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Config is the validated runtime configuration for one adapter executable.
type Config struct {
	ID      string
	Command string
	Args    []string
	Env     map[string]string
	Timeout time.Duration
}

// Transport supervises one adapter subprocess and speaks WUAP v1 NDJSON.
type Transport struct {
	cfg Config

	mu      sync.Mutex
	closed  bool
	proc    *process
	desc    *Descriptor
	descGen uint64
	descErr *Error

	descMu sync.Mutex
	reqSeq atomic.Uint64
}

var processSeq atomic.Uint64

const postTerminalGrace = 5 * time.Millisecond

type terminalMsg struct {
	data json.RawMessage
	err  *Error
}

type pendingRequest struct {
	events       chan Event
	terminal     chan terminalMsg
	protocolErr  chan *Error
	done         chan struct{}
	terminalSeen bool
}

func newPendingRequest() *pendingRequest {
	return &pendingRequest{
		events:      make(chan Event, 128),
		terminal:    make(chan terminalMsg, 1),
		protocolErr: make(chan *Error, 1),
		done:        make(chan struct{}),
	}
}

type process struct {
	t   *Transport
	gen uint64
	cmd *exec.Cmd

	stdin   io.WriteCloser
	stdinMu sync.Mutex

	mu       sync.Mutex
	pending  map[string]*pendingRequest
	fatal    *Error
	exited   bool
	exitErr  error
	exitedCh chan struct{}

	killOnce sync.Once
}

func NewTransport(cfg Config) (*Transport, error) {
	if !validAdapterID(cfg.ID) {
		return nil, fmt.Errorf("invalid adapter id %q", cfg.ID)
	}
	if strings.TrimSpace(cfg.Command) == "" {
		return nil, errors.New("adapter command is empty")
	}
	if !filepath.IsAbs(cfg.Command) {
		return nil, fmt.Errorf("adapter command %q must be an absolute path", cfg.Command)
	}
	if len(cfg.Args) > MaxArgs {
		return nil, fmt.Errorf("adapter args exceed %d entries", MaxArgs)
	}
	for i, arg := range cfg.Args {
		if runeLen(arg) > MaxArgLen {
			return nil, fmt.Errorf("adapter args[%d] exceeds %d characters", i, MaxArgLen)
		}
		if strings.ContainsAny(arg, "\x00") {
			return nil, fmt.Errorf("adapter args[%d] contains NUL", i)
		}
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultApplyTimeout
	}
	return &Transport{cfg: cfg}, nil
}

func (t *Transport) ID() string { return t.cfg.ID }

func (t *Transport) opTimeout(op string) time.Duration {
	switch op {
	case OpDescribe:
		return DescribeTimeout
	case OpStatus, OpCancel:
		return ControlTimeout
	case OpApply, OpRollback:
		return t.cfg.Timeout
	default:
		return MetadataTimeout
	}
}

func (t *Transport) ensureProcess() (*process, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return nil, &Error{Code: CodeUnavailable, AdapterID: t.cfg.ID, Message: "adapter transport is closed"}
	}
	if t.proc != nil && t.proc.alive() {
		return t.proc, nil
	}
	if t.proc != nil {
		old := t.proc
		t.proc = nil
		if t.descGen == old.gen {
			t.desc = nil
		}
		go old.kill()
	}
	cmd := exec.Command(t.cfg.Command, t.cfg.Args...)
	cmd.Env = BaselineEnv(t.cfg.Env)
	configureProcess(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, &Error{Code: CodeUnavailable, AdapterID: t.cfg.ID, Message: fmt.Sprintf("adapter stdin pipe: %v", err), Err: err}
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, &Error{Code: CodeUnavailable, AdapterID: t.cfg.ID, Message: fmt.Sprintf("adapter stdout pipe: %v", err), Err: err}
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, &Error{Code: CodeUnavailable, AdapterID: t.cfg.ID, Message: fmt.Sprintf("adapter stderr pipe: %v", err), Err: err}
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, &Error{Code: CodeUnavailable, AdapterID: t.cfg.ID, Message: fmt.Sprintf("start adapter %s: %v", t.cfg.ID, err), Err: err}
	}
	p := &process{
		t:        t,
		gen:      processSeq.Add(1),
		cmd:      cmd,
		stdin:    stdin,
		pending:  map[string]*pendingRequest{},
		exitedCh: make(chan struct{}),
	}
	t.proc = p
	go p.readLoop(stdout)
	go p.stderrLoop(stderr)
	go p.waitLoop()
	return p, nil
}

func (t *Transport) clearProc(p *process) {
	t.mu.Lock()
	if t.proc == p {
		t.proc = nil
	}
	if t.descGen == p.gen {
		t.desc = nil
	}
	t.mu.Unlock()
}

func (p *process) alive() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.exited && p.fatal == nil
}

func (p *process) kill() {
	p.killOnce.Do(func() {
		p.mu.Lock()
		if p.fatal == nil {
			p.fatal = &Error{Code: CodeUnavailable, AdapterID: p.t.cfg.ID, Message: "adapter process terminated"}
		}
		fatal := p.fatal
		for _, pending := range p.pending {
			select {
			case pending.protocolErr <- fatal:
			default:
			}
			if !pending.terminalSeen {
				pending.terminalSeen = true
				select {
				case pending.terminal <- terminalMsg{err: fatal}:
				default:
				}
			}
		}
		p.mu.Unlock()
		_ = p.stdin.Close()
		killProcess(p.cmd)
	})
}

func (p *process) waitLoop() {
	err := p.cmd.Wait()
	p.mu.Lock()
	p.exited = true
	p.exitErr = err
	if p.fatal == nil {
		if err != nil {
			p.fatal = &Error{Code: CodeUnavailable, AdapterID: p.t.cfg.ID, Message: fmt.Sprintf("adapter process exited: %v", err), Err: err}
		} else {
			p.fatal = &Error{Code: CodeUnavailable, AdapterID: p.t.cfg.ID, Message: "adapter process exited"}
		}
	}
	fatal := p.fatal
	for _, pending := range p.pending {
		select {
		case pending.protocolErr <- fatal:
		default:
		}
		if !pending.terminalSeen {
			pending.terminalSeen = true
			select {
			case pending.terminal <- terminalMsg{err: fatal}:
			default:
			}
		}
	}
	p.mu.Unlock()
	close(p.exitedCh)
	p.t.clearProc(p)
}

func (p *process) readLoop(r io.Reader) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64*1024), MaxLineBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		pe, err := parseEventLine(line)
		if err != nil {
			var ae *Error
			if !errors.As(err, &ae) {
				ae = &Error{Code: CodeProtocol, AdapterID: p.t.cfg.ID, Message: err.Error()}
			}
			p.protocolFault(ae)
			return
		}
		p.dispatch(pe)
	}
	if err := scanner.Err(); err != nil {
		// A process exit commonly closes stdout while Wait is still returning.
		// Give waitLoop a bounded moment to record the exit so a crash is
		// classified as adapter_unavailable instead of a protocol fault.
		select {
		case <-p.exitedCh:
			return
		case <-time.After(50 * time.Millisecond):
		}
		p.mu.Lock()
		exited := p.exited
		p.mu.Unlock()
		if !exited {
			p.protocolFault(protoError("read adapter stdout: %v", err))
		}
	}
}

func (p *process) stderrLoop(r io.Reader) {
	// Stderr is bounded diagnostics only: never parsed as protocol, but
	// surfaced to active requests as warning-level log events.
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 16*1024), 64*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if runeLen(line) > MaxMessageLen {
			line = string([]rune(line)[:MaxMessageLen])
		}
		ev := Event{Type: "log", Level: "warn", Message: "stderr: " + line}
		p.mu.Lock()
		var targets []*pendingRequest
		for _, pending := range p.pending {
			if !pending.terminalSeen {
				targets = append(targets, pending)
			}
		}
		p.mu.Unlock()
		for _, pending := range targets {
			select {
			case pending.events <- ev:
			case <-pending.done:
			case <-p.exitedCh:
			}
		}
	}
	// Drain any remaining oversized or trailing bytes so the child never blocks
	// writing to a full stderr pipe.
	_, _ = io.Copy(io.Discard, r)
}

func (p *process) register(id string, pending *pendingRequest) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.exited || p.fatal != nil {
		if p.fatal != nil {
			return p.fatal
		}
		return &Error{Code: CodeUnavailable, AdapterID: p.t.cfg.ID, Message: "adapter process is unavailable"}
	}
	if _, exists := p.pending[id]; exists {
		return protoError("duplicate request_id %q", id)
	}
	p.pending[id] = pending
	return nil
}

func (p *process) unregister(id string, pending *pendingRequest) {
	p.mu.Lock()
	if cur, ok := p.pending[id]; ok && cur == pending {
		delete(p.pending, id)
	}
	p.mu.Unlock()
	close(pending.done)
}

func (p *process) writeLine(ctx context.Context, data []byte) error {
	if len(data)+1 > MaxLineBytes {
		return protoError("adapter request exceeds %d bytes", MaxLineBytes)
	}
	line := make([]byte, 0, len(data)+1)
	line = append(line, data...)
	line = append(line, '\n')
	errCh := make(chan error, 1)
	go func() {
		p.stdinMu.Lock()
		defer p.stdinMu.Unlock()
		_, err := p.stdin.Write(line)
		errCh <- err
	}()
	select {
	case err := <-errCh:
		if err != nil {
			return &Error{Code: CodeUnavailable, AdapterID: p.t.cfg.ID, Message: fmt.Sprintf("write adapter stdin: %v", err), Err: err}
		}
		return nil
	case <-p.exitedCh:
		return &Error{Code: CodeUnavailable, AdapterID: p.t.cfg.ID, Message: "adapter process exited"}
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *process) protocolFault(err *Error) {
	if err == nil {
		return
	}
	if err.Code == "" {
		err.Code = CodeProtocol
	}
	if err.AdapterID == "" {
		err.AdapterID = p.t.cfg.ID
	}
	p.mu.Lock()
	if p.fatal == nil {
		p.fatal = err
	}
	fatal := p.fatal
	for _, pending := range p.pending {
		select {
		case pending.protocolErr <- fatal:
		default:
		}
		if !pending.terminalSeen {
			pending.terminalSeen = true
			select {
			case pending.terminal <- terminalMsg{err: fatal}:
			default:
			}
		}
	}
	p.mu.Unlock()
	p.kill()
}

func (p *process) dispatch(pe parsedEvent) {
	p.mu.Lock()
	if p.fatal != nil {
		p.mu.Unlock()
		return
	}
	pending, ok := p.pending[pe.RequestID]
	if !ok {
		p.mu.Unlock()
		p.protocolFault(protoError("event for unknown request_id %q", pe.RequestID))
		return
	}
	if pending.terminalSeen {
		err := protoError("event after terminal for request %q", pe.RequestID)
		select {
		case pending.protocolErr <- err:
		default:
		}
		p.mu.Unlock()
		p.protocolFault(err)
		return
	}
	switch pe.Kind {
	case "progress", "log", "warning":
		p.mu.Unlock()
		select {
		case pending.events <- pe.Event:
		case <-pending.done:
		case <-p.exitedCh:
		}
	case "result":
		pending.terminalSeen = true
		p.mu.Unlock()
		select {
		case pending.terminal <- terminalMsg{data: pe.Data}:
		case <-pending.done:
		}
	case "error":
		pending.terminalSeen = true
		ae := pe.Error
		perr := &Error{
			Code:          CodeFailed,
			AdapterID:     p.t.cfg.ID,
			AdapterCode:   ae.Code,
			Message:       ae.Message,
			Retryable:     ae.Retryable,
			StateModified: ae.StateModified,
		}
		p.mu.Unlock()
		select {
		case pending.terminal <- terminalMsg{err: perr}:
		case <-pending.done:
		}
	}
}

func (t *Transport) sendRaw(ctx context.Context, p *process, op string, input any, timeout time.Duration, onEvent EventCallback, allowCancel bool, cancelOpID string) (json.RawMessage, error) {
	if timeout <= 0 {
		timeout = t.opTimeout(op)
	}
	opCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	reqID := fmt.Sprintf("wml-%d-%d", p.gen, t.reqSeq.Add(1))
	pending := newPendingRequest()
	if err := p.register(reqID, pending); err != nil {
		return nil, err
	}
	defer p.unregister(reqID, pending)

	data, err := json.Marshal(requestEnvelope{
		Protocol:  ProtocolV1,
		RequestID: reqID,
		Operation: op,
		Input:     input,
	})
	if err != nil {
		return nil, protoError("encode %s request: %v", op, err)
	}
	if err := p.writeLine(opCtx, data); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if opCtx.Err() != nil {
			p.kill()
			return nil, &Error{Code: CodeTimeout, AdapterID: t.cfg.ID, Message: fmt.Sprintf("%s timed out after %s", op, timeout)}
		}
		return nil, err
	}

	for {
		select {
		case ev := <-pending.events:
			if onEvent != nil {
				onEvent(ev)
			}
		case err := <-pending.protocolErr:
			return nil, err
		case term := <-pending.terminal:
			timer := time.NewTimer(postTerminalGrace)
			for {
				select {
				case ev := <-pending.events:
					if onEvent != nil {
						onEvent(ev)
					}
				case err := <-pending.protocolErr:
					timer.Stop()
					return nil, err
				case <-timer.C:
					if term.err != nil {
						return nil, term.err
					}
					return term.data, nil
				}
			}
		case <-opCtx.Done():
			if ctx.Err() == nil {
				p.kill()
				return nil, &Error{Code: CodeTimeout, AdapterID: t.cfg.ID, Message: fmt.Sprintf("%s timed out after %s", op, timeout)}
			}
			if allowCancel && cancelOpID != "" {
				go func() {
					cctx, ccancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer ccancel()
					_, _ = t.sendRaw(cctx, p, OpCancel, CancelInput{OperationID: cancelOpID}, 5*time.Second, nil, false, "")
				}()
				waitTimer := time.NewTimer(5 * time.Second)
				for {
					select {
					case ev := <-pending.events:
						if onEvent != nil {
							onEvent(ev)
						}
					case err := <-pending.protocolErr:
						waitTimer.Stop()
						return nil, err
					case term := <-pending.terminal:
						waitTimer.Stop()
						if term.err != nil {
							return nil, term.err
						}
						return term.data, nil
					case <-waitTimer.C:
						p.kill()
						return nil, ctx.Err()
					}
				}
			}
			p.kill()
			return nil, ctx.Err()
		}
	}
}

func (t *Transport) rememberDescribeError(err error) {
	var ae *Error
	if errors.As(err, &ae) && (ae.Code == CodeProtocol || ae.Code == CodeConflict) {
		t.mu.Lock()
		if t.descErr == nil {
			t.descErr = ae
		}
		t.mu.Unlock()
	}
}

func cloneDescriptor(d Descriptor) Descriptor {
	out := d
	out.ManagerIDs = append([]string(nil), d.ManagerIDs...)
	return out
}

// Describe starts the adapter lazily and returns its validated descriptor.
func (t *Transport) Describe(ctx context.Context) (Descriptor, error) {
	t.descMu.Lock()
	defer t.descMu.Unlock()

	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return Descriptor{}, &Error{Code: CodeUnavailable, AdapterID: t.cfg.ID, Message: "adapter transport is closed"}
	}
	if t.descErr != nil {
		err := t.descErr
		t.mu.Unlock()
		return Descriptor{}, err
	}
	if t.proc != nil && t.proc.alive() && t.desc != nil && t.descGen == t.proc.gen {
		desc := cloneDescriptor(*t.desc)
		t.mu.Unlock()
		return desc, nil
	}
	t.mu.Unlock()

	p, err := t.ensureProcess()
	if err != nil {
		return Descriptor{}, err
	}
	raw, err := t.sendRaw(ctx, p, OpDescribe, struct{}{}, DescribeTimeout, nil, false, "")
	if err != nil {
		t.rememberDescribeError(err)
		return Descriptor{}, err
	}
	desc, err := ValidateDescriptor(raw, t.cfg.ID)
	if err != nil {
		t.rememberDescribeError(err)
		return Descriptor{}, err
	}
	t.mu.Lock()
	t.desc = &desc
	t.descGen = p.gen
	t.mu.Unlock()
	return desc, nil
}

func (t *Transport) prepare(ctx context.Context) (*process, error) {
	for attempt := 0; attempt < 2; attempt++ {
		if _, err := t.Describe(ctx); err != nil {
			return nil, err
		}
		t.mu.Lock()
		p := t.proc
		ok := p != nil && p.gen == t.descGen && p.alive()
		t.mu.Unlock()
		if ok {
			return p, nil
		}
	}
	return nil, &Error{Code: CodeUnavailable, AdapterID: t.cfg.ID, Message: "adapter process is unavailable"}
}

func (t *Transport) operation(ctx context.Context, op string, input any, onEvent EventCallback) (json.RawMessage, error) {
	p, err := t.prepare(ctx)
	if err != nil {
		return nil, err
	}
	return t.sendRaw(ctx, p, op, input, t.opTimeout(op), onEvent, false, "")
}

// Discover calls the adapter discover operation.
func (t *Transport) Discover(ctx context.Context, req DiscoverRequest, onEvent EventCallback) ([]Candidate, error) {
	raw, err := t.operation(ctx, OpDiscover, req, onEvent)
	if err != nil {
		return nil, err
	}
	out, err := ValidateDiscoverOutput(raw)
	if err != nil {
		return nil, err
	}
	return out.Candidates, nil
}

// Plan calls the adapter plan operation and returns the parsed plan plus its
// exact raw JSON for later apply.
func (t *Transport) Plan(ctx context.Context, req PlanRequest, onEvent EventCallback) (Plan, json.RawMessage, error) {
	raw, err := t.operation(ctx, OpPlan, req, onEvent)
	if err != nil {
		return Plan{}, nil, err
	}
	p, err := ValidatePlan(raw)
	if err != nil {
		return Plan{}, nil, err
	}
	return p, append(json.RawMessage(nil), raw...), nil
}

// Apply calls apply with the exact checked plan.
func (t *Transport) Apply(ctx context.Context, operationID string, plan json.RawMessage, onEvent EventCallback) (ApplyResult, error) {
	p, err := t.prepare(ctx)
	if err != nil {
		return ApplyResult{}, err
	}
	raw, err := t.sendRaw(ctx, p, OpApply, ApplyInput{OperationID: operationID, Plan: plan}, t.cfg.Timeout, onEvent, true, operationID)
	if err != nil {
		return ApplyResult{}, err
	}
	return ValidateApplyResult(raw)
}

// Status calls the optional status operation.
func (t *Transport) Status(ctx context.Context, operationID string) (OperationStatus, error) {
	raw, err := t.operation(ctx, OpStatus, map[string]string{"operation_id": operationID}, nil)
	if err != nil {
		return OperationStatus{}, err
	}
	return ValidateOperationStatus(raw)
}

// Cancel calls the optional cancel operation.
func (t *Transport) Cancel(ctx context.Context, operationID string) (CancelOutput, error) {
	raw, err := t.operation(ctx, OpCancel, CancelInput{OperationID: operationID}, nil)
	if err != nil {
		return CancelOutput{}, err
	}
	return ValidateCancelOutput(raw)
}

// Rollback calls the optional rollback operation.
func (t *Transport) Rollback(ctx context.Context, req RollbackRequest, onEvent EventCallback) (ApplyResult, error) {
	p, err := t.prepare(ctx)
	if err != nil {
		return ApplyResult{}, err
	}
	raw, err := t.sendRaw(ctx, p, OpRollback, req, t.cfg.Timeout, onEvent, false, "")
	if err != nil {
		return ApplyResult{}, err
	}
	return ValidateApplyResult(raw)
}

// Refresh calls the optional refresh operation. WML never invokes this
// implicitly.
func (t *Transport) Refresh(ctx context.Context) (RefreshResult, error) {
	raw, err := t.operation(ctx, OpRefresh, struct{}{}, nil)
	if err != nil {
		return RefreshResult{}, err
	}
	return ValidateRefreshOutput(raw)
}

// Close closes stdin, waits briefly for a clean exit, then kills the process
// group. It is idempotent.
func (t *Transport) Close() error {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil
	}
	t.closed = true
	p := t.proc
	t.proc = nil
	t.desc = nil
	t.descErr = &Error{Code: CodeUnavailable, AdapterID: t.cfg.ID, Message: "adapter transport is closed"}
	t.mu.Unlock()
	if p == nil {
		return nil
	}
	_ = p.stdin.Close()
	select {
	case <-p.exitedCh:
		return nil
	case <-time.After(200 * time.Millisecond):
	}
	p.kill()
	select {
	case <-p.exitedCh:
	case <-time.After(time.Second):
	}
	return nil
}
