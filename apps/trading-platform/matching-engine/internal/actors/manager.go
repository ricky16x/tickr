// Package actors implements bounded per-instrument single-writer actor goroutines
// guaranteeing sequential per-instrument matching and safe concurrent processing across instruments.
package actors

import (
	"context"
	"errors"
	"sync"
	"time"

	"tickr/apps/trading-platform/matching-engine/internal/matching"
	"tickr/apps/trading-platform/matching-engine/internal/orderbook"
	apperrors "tickr/pkg/errors"
)

var (
	// ErrQueueFull is returned when an instrument actor inbox reaches bounded capacity.
	ErrQueueFull = apperrors.New(apperrors.CodeUnavailable, "matching actor queue saturated; retry with backoff")
	// ErrManagerClosed is returned when dispatching commands after graceful shutdown begins.
	ErrManagerClosed = apperrors.New(apperrors.CodeUnavailable, "matching actor manager is shutting down")
)

// Persister durably stores committed command outcomes and snapshots before results are acknowledged.
// Implementations MUST honor ctx.Done() cancellation so Manager.Close() can terminate cleanly.
type Persister interface {
	PersistCommandResult(ctx context.Context, cmd matching.Command, res matching.CommandResult, snapshot *matching.EngineSnapshot) error
}

// CommandReader verifies whether a command_id was durably persisted (used on conflict or ambiguous errors).
type CommandReader interface {
	LookupCommandResult(ctx context.Context, commandID string) (matching.CommandResult, bool, error)
}

// DuplicateCommandError signals that PersistCommandResult hit an existing command_id conflict
// and returns the previously stored authoritative CommandResult.
type DuplicateCommandError struct {
	StoredResult matching.CommandResult
}

func (e *DuplicateCommandError) Error() string {
	return "command already persisted"
}

// Config tunes actor queue capacity, snapshotting cadence, and persistence timeouts.
type Config struct {
	QueueSize        int
	SnapshotInterval int64
	// PersistTimeout bounds a single PersistCommandResult call (defaults to 10s when Persister is set).
	PersistTimeout time.Duration
	Persister      Persister
	CommandReader  CommandReader
}

type actorRequest struct {
	ctx   context.Context
	cmd   matching.Command
	reply chan dispatchOutcome
}

type depthOutcome struct {
	snap orderbook.DepthSnapshot
	seq  int64
}

type depthRequest struct {
	levels int
	reply  chan depthOutcome
}

type snapRequest struct {
	reply chan matching.EngineSnapshot
}

type dispatchOutcome struct {
	res matching.CommandResult
	err error
}

type instrumentActor struct {
	instrumentID  string
	engine        *matching.InstrumentEngine
	inbox         chan actorRequest
	depthCh       chan depthRequest
	snapCh        chan snapRequest
	stopCh        chan struct{}
	cmdsSinceSnap int64
	// unresolved holds a command applied in memory whose PostgreSQL commit outcome is unknown.
	// It must be confirmed or rolled back before the actor applies anything else, and the engine
	// must not be snapshotted while it is set.
	unresolved *unresolvedCommand
}

type unresolvedCommand struct {
	cmd  matching.Command
	undo *matching.CommandUndo
}

// Manager routes commands by instrument_id to dedicated sequential actors.
type Manager struct {
	cfg       Config
	mu        sync.RWMutex
	actors    map[string]*instrumentActor
	closed    bool
	ctx       context.Context
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	stoppedCh chan struct{}

	// inflight counts command IDs queued or executing, so a durable-log miss is not
	// mistaken for "never processed" while an actor still owns the command.
	inflightMu sync.Mutex
	inflight   map[string]int
}

func (m *Manager) trackInflight(commandID string) {
	if commandID == "" {
		return
	}
	m.inflightMu.Lock()
	m.inflight[commandID]++
	m.inflightMu.Unlock()
}

func (m *Manager) untrackInflight(commandID string) {
	if commandID == "" {
		return
	}
	m.inflightMu.Lock()
	if m.inflight[commandID]--; m.inflight[commandID] <= 0 {
		delete(m.inflight, commandID)
	}
	m.inflightMu.Unlock()
}

func (m *Manager) isInflight(commandID string) bool {
	m.inflightMu.Lock()
	defer m.inflightMu.Unlock()
	return m.inflight[commandID] > 0
}

// NewManager creates an ActorManager ready to dispatch commands across instruments.
func NewManager(parentCtx context.Context, cfg Config) *Manager {
	if cfg.QueueSize <= 0 {
		cfg.QueueSize = 256
	}
	if cfg.SnapshotInterval <= 0 {
		cfg.SnapshotInterval = 50
	}
	if cfg.PersistTimeout <= 0 {
		cfg.PersistTimeout = 10 * time.Second
	}
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithCancel(parentCtx)
	return &Manager{
		cfg:       cfg,
		actors:    make(map[string]*instrumentActor),
		ctx:       ctx,
		cancel:    cancel,
		stoppedCh: make(chan struct{}),
		inflight:  make(map[string]int),
	}
}

// RestoreEngine registers a pre-recovered InstrumentEngine prior to serving live traffic.
func (m *Manager) RestoreEngine(eng *matching.InstrumentEngine) error {
	if eng == nil {
		return errors.New("engine cannot be nil")
	}
	snap := eng.ExportSnapshot()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrManagerClosed
	}
	if _, exists := m.actors[snap.InstrumentID]; exists {
		return nil
	}
	m.spawnActorLocked(eng)
	return nil
}

// Dispatch enqueues a command onto the instrument's sequential actor and waits for durable completion.
func (m *Manager) Dispatch(ctx context.Context, cmd matching.Command) (matching.CommandResult, error) {
	if cmd.InstrumentID == "" {
		return matching.CommandResult{}, apperrors.New(apperrors.CodeInvalidArgument, "instrument_id is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := m.ctx.Err(); err != nil {
		return matching.CommandResult{}, ErrManagerClosed
	}
	if err := ctx.Err(); err != nil {
		return matching.CommandResult{}, err
	}

	actor, err := m.getOrCreateActor(cmd.InstrumentID, cmd.ExchangeID, cmd.Symbol, cmd.Currency)
	if err != nil {
		return matching.CommandResult{}, err
	}

	reply := make(chan dispatchOutcome, 1)
	req := actorRequest{ctx: ctx, cmd: cmd, reply: reply}

	m.trackInflight(cmd.CommandID)
	select {
	case actor.inbox <- req:
	default:
		m.untrackInflight(cmd.CommandID)
		if m.ctx.Err() != nil {
			return matching.CommandResult{}, ErrManagerClosed
		}
		if ctx.Err() != nil {
			return matching.CommandResult{}, ctx.Err()
		}
		return matching.CommandResult{}, ErrQueueFull
	}

	select {
	case out := <-reply:
		return out.res, out.err
	case <-ctx.Done():
		return matching.CommandResult{}, ctx.Err()
	case <-m.ctx.Done():
		return matching.CommandResult{}, ErrManagerClosed
	}
}

// BroadcastAllInstruments dispatches a tick command sequentially per registered instrument actor
// (used for global stop/expiration evaluation).
func (m *Manager) BroadcastAllInstruments(ctx context.Context, buildCmd func(instrumentID string) matching.Command) map[string]matching.CommandResult {
	m.mu.RLock()
	ids := make([]string, 0, len(m.actors))
	for id := range m.actors {
		ids = append(ids, id)
	}
	m.mu.RUnlock()

	results := make(map[string]matching.CommandResult, len(ids))
	for _, id := range ids {
		cmd := buildCmd(id)
		res, err := m.Dispatch(ctx, cmd)
		if err == nil {
			results[id] = res
		}
	}
	return results
}

// Depth queries the aggregated order book depth safely through the instrument actor loop.
func (m *Manager) Depth(ctx context.Context, instrumentID string, levels int) (orderbook.DepthSnapshot, int64, bool) {
	m.mu.RLock()
	actor, ok := m.actors[instrumentID]
	closed := m.closed
	m.mu.RUnlock()
	if !ok || closed {
		return orderbook.DepthSnapshot{InstrumentID: instrumentID}, 0, false
	}
	reply := make(chan depthOutcome, 1)
	select {
	case actor.depthCh <- depthRequest{levels: levels, reply: reply}:
	case <-ctx.Done():
		return orderbook.DepthSnapshot{InstrumentID: instrumentID}, 0, false
	case <-m.ctx.Done():
		return orderbook.DepthSnapshot{InstrumentID: instrumentID}, 0, false
	}
	select {
	case out := <-reply:
		return out.snap, out.seq, true
	case <-ctx.Done():
		return orderbook.DepthSnapshot{InstrumentID: instrumentID}, 0, false
	case <-m.ctx.Done():
		return orderbook.DepthSnapshot{InstrumentID: instrumentID}, 0, false
	}
}

// ExportSnapshots collects snapshots across all active instrument actors safely through each actor loop.
func (m *Manager) ExportSnapshots() []matching.EngineSnapshot {
	m.mu.RLock()
	actors := make([]*instrumentActor, 0, len(m.actors))
	closed := m.closed
	for _, a := range m.actors {
		actors = append(actors, a)
	}
	m.mu.RUnlock()

	snaps := make([]matching.EngineSnapshot, 0, len(actors))
	if closed {
		// Wait until Close() has joined every actor goroutine before reading engines directly.
		<-m.stoppedCh
		for _, a := range actors {
			if a.unresolved != nil {
				// Memory may hold a command PostgreSQL never committed; recover from the durable log instead.
				continue
			}
			snaps = append(snaps, a.engine.ExportSnapshot())
		}
		return snaps
	}
	for _, a := range actors {
		reply := make(chan matching.EngineSnapshot, 1)
		select {
		case a.snapCh <- snapRequest{reply: reply}:
		case <-m.ctx.Done():
			continue
		}
		select {
		case s := <-reply:
			snaps = append(snaps, s)
		case <-m.ctx.Done():
		}
	}
	return snaps
}

// Close initiates graceful shutdown of all instrument actors: cancels in-flight persistence
// contexts (rolling back any uncommitted state), drains unstarted queued commands with ErrManagerClosed,
// and waits until every actor goroutine has exited cleanly. Calling Close multiple times is idempotent.
func (m *Manager) Close() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	m.cancel()
	for _, a := range m.actors {
		close(a.stopCh)
	}
	m.mu.Unlock()
	m.wg.Wait()
	close(m.stoppedCh)
}

func (m *Manager) getOrCreateActor(instrumentID, exchangeID, symbol, currency string) (*instrumentActor, error) {
	m.mu.RLock()
	if m.closed {
		m.mu.RUnlock()
		return nil, ErrManagerClosed
	}
	actor, ok := m.actors[instrumentID]
	m.mu.RUnlock()
	if ok {
		return actor, nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrManagerClosed
	}
	if actor, ok = m.actors[instrumentID]; ok {
		return actor, nil
	}
	eng := matching.NewInstrumentEngine(instrumentID, exchangeID, symbol, currency)
	return m.spawnActorLocked(eng), nil
}

func (m *Manager) spawnActorLocked(eng *matching.InstrumentEngine) *instrumentActor {
	snap := eng.ExportSnapshot()
	actor := &instrumentActor{
		instrumentID: snap.InstrumentID,
		engine:       eng,
		inbox:        make(chan actorRequest, m.cfg.QueueSize),
		depthCh:      make(chan depthRequest, 32),
		snapCh:       make(chan snapRequest, 16),
		stopCh:       make(chan struct{}),
	}
	m.actors[snap.InstrumentID] = actor
	m.wg.Go(func() {
		m.runActor(actor)
	})
	return actor
}

func (m *Manager) runActor(a *instrumentActor) {
	defer m.drainQueuedRequests(a)

	for {
		select {
		case <-a.stopCh:
			return
		case <-m.ctx.Done():
			return
		case dReq := <-a.depthCh:
			dReq.reply <- depthOutcome{
				snap: a.engine.Depth(dReq.levels),
				seq:  a.engine.LastSequence(),
			}
		case sReq := <-a.snapCh:
			sReq.reply <- a.engine.ExportSnapshot()
		case req := <-a.inbox:
			m.processActorRequest(a, req)
			m.untrackInflight(req.cmd.CommandID)
		}
	}
}

func (m *Manager) processActorRequest(a *instrumentActor, req actorRequest) {
	if m.ctx.Err() != nil {
		req.reply <- dispatchOutcome{err: ErrManagerClosed}
		return
	}

	if err := m.resolvePending(a); err != nil {
		req.reply <- dispatchOutcome{err: err}
		return
	}

	// Stamp deterministic execution timestamp before Apply + Persist so crash replay sees the exact same Now.
	if req.cmd.Now.IsZero() {
		req.cmd.Now = time.Now().UTC()
	}

	// Record a compact incremental undo journal before matching when persistence is attached
	// so rollback runs in O(touched orders) without copying the full book or dropping dedupe cache.
	var res matching.CommandResult
	var undo *matching.CommandUndo
	if m.cfg.Persister != nil {
		res, undo = a.engine.ApplyCommandWithUndo(req.cmd)
	} else {
		res = a.engine.ApplyCommand(req.cmd)
	}
	if m.cfg.Persister != nil && !res.Duplicate {
		a.cmdsSinceSnap++
		var snapPtr *matching.EngineSnapshot
		if (res.SequenceNumber > 0 && res.SequenceNumber%m.cfg.SnapshotInterval == 0) ||
			(req.cmd.Type == matching.CmdPriceTick && req.cmd.LastPriceMinor > 0 && a.cmdsSinceSnap >= m.cfg.SnapshotInterval) {
			s := a.engine.ExportSnapshot()
			snapPtr = &s
			a.cmdsSinceSnap = 0
		}

		// Anchor persistence context to manager shutdown ctx (not caller RPC ctx) so a client
		// timeout cannot abort a PostgreSQL commit mid-flight or trigger rollback on committed state.
		persistCtx, cancelPersist := context.WithTimeout(m.ctx, m.cfg.PersistTimeout)
		persistErr := m.cfg.Persister.PersistCommandResult(persistCtx, req.cmd, res, snapPtr)
		cancelPersist()

		if persistErr != nil {
			var dupErr *DuplicateCommandError
			if errors.As(persistErr, &dupErr) {
				a.engine.Rollback(undo)
				if req.cmd.CommandID != "" {
					a.engine.SeedProcessedCommands(map[string]matching.CommandResult{
						req.cmd.CommandID: dupErr.StoredResult,
					})
				}
				dupRes := dupErr.StoredResult
				dupRes.Duplicate = true
				req.reply <- dispatchOutcome{res: dupRes}
				return
			}

			if m.ctx.Err() != nil {
				a.unresolved = &unresolvedCommand{cmd: req.cmd, undo: undo}
				req.reply <- dispatchOutcome{err: ErrManagerClosed}
				return
			}

			reader := m.commandReader()
			if reader != nil && req.cmd.CommandID != "" {
				lookupCtx, cancelLookup := context.WithTimeout(m.ctx, 2*time.Second)
				stored, found, lErr := reader.LookupCommandResult(lookupCtx, req.cmd.CommandID)
				cancelLookup()
				if lErr == nil && found {
					a.engine.SeedProcessedCommands(map[string]matching.CommandResult{
						req.cmd.CommandID: stored,
					})
					req.reply <- dispatchOutcome{res: stored}
					return
				}
				if lErr != nil {
					// Persistence outcome unknown: hold the undo journal until the durable log can be read.
					a.unresolved = &unresolvedCommand{cmd: req.cmd, undo: undo}
					req.reply <- dispatchOutcome{err: apperrors.Wrap(apperrors.CodeUnavailable, "matching persistence outcome unknown", persistErr)}
					return
				}
				// Verified not persisted: safe to revert in-memory book.
				a.engine.Rollback(undo)
				req.reply <- dispatchOutcome{err: apperrors.Wrap(apperrors.CodeInternal, "persist matching command", persistErr)}
				return
			}

			// Without a CommandReader, never roll back on ambiguous timeout/cancel errors.
			if errors.Is(persistErr, context.DeadlineExceeded) || errors.Is(persistErr, context.Canceled) {
				req.reply <- dispatchOutcome{err: apperrors.Wrap(apperrors.CodeUnavailable, "matching persistence outcome unknown", persistErr)}
				return
			}
			a.engine.Rollback(undo)
			req.reply <- dispatchOutcome{err: apperrors.Wrap(apperrors.CodeInternal, "persist matching command", persistErr)}
			return
		}
	}

	req.reply <- dispatchOutcome{res: res}
}

// resolvePending settles a command whose commit outcome was unknown before new work is applied,
// so later commands never build on (and persist sequence numbers after) uncommitted state.
func (m *Manager) resolvePending(a *instrumentActor) error {
	if a.unresolved == nil {
		return nil
	}
	pending := a.unresolved
	lookupCtx, cancel := context.WithTimeout(m.ctx, 2*time.Second)
	defer cancel()
	_, found, err := m.commandReader().LookupCommandResult(lookupCtx, pending.cmd.CommandID)
	if err != nil {
		return apperrors.Wrap(apperrors.CodeUnavailable, "matching persistence outcome unknown", err)
	}
	if !found {
		a.engine.Rollback(pending.undo)
	}
	a.unresolved = nil
	return nil
}

func (m *Manager) commandReader() CommandReader {
	if m.cfg.CommandReader != nil {
		return m.cfg.CommandReader
	}
	if r, ok := m.cfg.Persister.(CommandReader); ok {
		return r
	}
	return nil
}

// LookupCommandResult queries the durable command log for an ambiguous command_id.
func (m *Manager) LookupCommandResult(ctx context.Context, commandID string) (matching.CommandResult, bool, error) {
	reader := m.commandReader()
	if reader == nil || commandID == "" {
		return matching.CommandResult{}, false, nil
	}
	// Sample before reading: a command finishing in between is then visible in the durable log.
	pending := m.isInflight(commandID)
	res, found, err := reader.LookupCommandResult(ctx, commandID)
	if err == nil && !found && pending {
		return matching.CommandResult{}, false, apperrors.New(apperrors.CodeUnavailable, "command is still being processed")
	}
	return res, found, err
}

func (m *Manager) drainQueuedRequests(a *instrumentActor) {
	for {
		select {
		case req := <-a.inbox:
			m.untrackInflight(req.cmd.CommandID)
			req.reply <- dispatchOutcome{err: ErrManagerClosed}
		default:
			return
		}
	}
}
