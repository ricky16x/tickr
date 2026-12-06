package sim

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

// EngineConfig configures the market simulation engine runtime.
type EngineConfig struct {
	PRNGSeed          int64
	TickInterval      time.Duration
	SpeedMultiplier   float64
	ActiveScenario    Scenario
	LogicalTime       time.Time
	TickSequence      int64
	WorkerCount       int
	OutboundQueueSize int
	BookDepth         int
	EnforceSessions   bool // When false, instruments continue generating ticks even outside local market hours for 24/7 local dev
}

const (
	minWallTickInterval = 40 * time.Millisecond
	maxWallTickInterval = time.Second
)

func effectiveWallInterval(base time.Duration, speed float64) time.Duration {
	if base <= 0 {
		base = 250 * time.Millisecond
	}
	if speed <= 0 {
		return base
	}
	d := time.Duration(float64(base) / speed)
	if d < minWallTickInterval {
		return minWallTickInterval
	}
	if d > maxWallTickInterval {
		return maxWallTickInterval
	}
	return d
}

// Engine drives concurrent per-instrument GBM price simulation, synthetic liquidity,
// logical clock progression, scenarios, shocks, and bounded event emission.
type Engine struct {
	mu sync.RWMutex

	status          Status
	speedMultiplier float64
	tickInterval    time.Duration
	activeScenario  Scenario
	scenarios       map[Scenario]ScenarioParams
	prngSeed        int64
	initialSeed     int64
	tickSequence    int64
	logicalTime     time.Time
	initialTime     time.Time
	workerCount     int
	bookDepth       int
	enforceSessions bool

	exchanges   map[string]ExchangeSpec
	sessions    map[string]string
	instruments map[string]*instrumentState
	specs       map[string]InstrumentSpec

	latestQuotes map[string]Tick
	latestBooks  map[string]OrderBook
	candles      *candleAggregator
	generation   uint64

	outbound       chan TickBatch
	scenarioEvents chan ScenarioChange
	speedCh        chan struct{}
	cancelLoop     context.CancelFunc
	loopDone       chan struct{}
}

// NewEngine constructs an Engine initialized in StatusStopped with the provided specs.
func NewEngine(cfg EngineConfig, exchanges []ExchangeSpec, instruments []InstrumentSpec) (*Engine, error) {
	if cfg.TickInterval <= 0 {
		cfg.TickInterval = 250 * time.Millisecond
	}
	if cfg.SpeedMultiplier <= 0 {
		cfg.SpeedMultiplier = 1.0
	}
	if cfg.WorkerCount <= 0 {
		cfg.WorkerCount = 4
	}
	if cfg.OutboundQueueSize <= 0 {
		cfg.OutboundQueueSize = 128
	}
	if cfg.BookDepth <= 0 {
		cfg.BookDepth = 5
	}
	if cfg.LogicalTime.IsZero() {
		cfg.LogicalTime = time.Date(2026, 12, 1, 4, 0, 0, 0, time.UTC)
	}
	if cfg.ActiveScenario == "" {
		cfg.ActiveScenario = ScenarioNormal
	}
	if _, err := ParseScenario(string(cfg.ActiveScenario)); err != nil {
		return nil, err
	}

	e := &Engine{
		status:          StatusStopped,
		speedMultiplier: cfg.SpeedMultiplier,
		tickInterval:    cfg.TickInterval,
		activeScenario:  cfg.ActiveScenario,
		scenarios:       DefaultScenarios(),
		prngSeed:        cfg.PRNGSeed,
		initialSeed:     cfg.PRNGSeed,
		tickSequence:    cfg.TickSequence,
		logicalTime:     cfg.LogicalTime.UTC(),
		initialTime:     cfg.LogicalTime.UTC(),
		workerCount:     cfg.WorkerCount,
		bookDepth:       cfg.BookDepth,
		enforceSessions: cfg.EnforceSessions,
		exchanges:       make(map[string]ExchangeSpec, len(exchanges)),
		sessions:        make(map[string]string, len(exchanges)),
		instruments:     make(map[string]*instrumentState, len(instruments)),
		specs:           make(map[string]InstrumentSpec, len(instruments)),
		latestQuotes:    make(map[string]Tick, len(instruments)),
		latestBooks:     make(map[string]OrderBook, len(instruments)),
		candles:         newCandleAggregator(),
		outbound:        make(chan TickBatch, cfg.OutboundQueueSize),
		scenarioEvents:  make(chan ScenarioChange, 32),
		speedCh:         make(chan struct{}, 1),
	}

	for _, ex := range exchanges {
		e.exchanges[ex.ExchangeID] = ex
		state, err := EvaluateSessionState(ex, e.logicalTime)
		if err != nil {
			state = "OPEN"
		}
		e.sessions[ex.ExchangeID] = state
	}

	for _, spec := range instruments {
		e.specs[spec.ID] = spec
		e.instruments[spec.ID] = newInstrumentState(spec, cfg.PRNGSeed)
	}

	return e, nil
}

// Outbound returns the bounded channel receiving generated tick batches.
func (e *Engine) Outbound() <-chan TickBatch {
	return e.outbound
}

// ScenarioChanges returns the bounded channel receiving scenario transitions.
func (e *Engine) ScenarioChanges() <-chan ScenarioChange {
	return e.scenarioEvents
}

// StatusSnapshot returns a thread-safe copy of the simulation status.
func (e *Engine) StatusSnapshot() StatusSnapshot {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.snapshotLocked()
}

// Sessions returns a snapshot of the current exchange session states keyed by exchange ID.
func (e *Engine) Sessions() map[string]string {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make(map[string]string, len(e.sessions))
	for k, v := range e.sessions {
		out[k] = v
	}
	return out
}

// Generation returns the monotonically increasing reset generation counter.
func (e *Engine) Generation() uint64 {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return e.generation
}

// Start begins the background ticker loop if not already running.
func (e *Engine) Start(parent context.Context) StatusSnapshot {
	e.mu.Lock()
	if e.cancelLoop != nil {
		if e.status == StatusPaused {
			e.status = StatusRunning
		}
		snap := e.snapshotLocked()
		e.mu.Unlock()
		return snap
	}
	e.status = StatusRunning
	loopCtx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	e.cancelLoop = cancel
	e.loopDone = done
	interval := effectiveWallInterval(e.tickInterval, e.speedMultiplier)
	snap := e.snapshotLocked()
	e.mu.Unlock()

	go e.runLoop(loopCtx, interval, done)
	return snap
}

// Stop halts the simulation loop and waits for any active tick to finish.
func (e *Engine) Stop() StatusSnapshot {
	e.mu.Lock()
	cancel := e.cancelLoop
	done := e.loopDone
	e.cancelLoop = nil
	e.loopDone = nil
	e.status = StatusStopped
	e.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
	return e.StatusSnapshot()
}

// Pause pauses tick progression while keeping the worker loop parked.
func (e *Engine) Pause() StatusSnapshot {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.status == StatusRunning {
		e.status = StatusPaused
	}
	return e.snapshotLocked()
}

// Resume resumes tick progression from PAUSED.
func (e *Engine) Resume(parent context.Context) StatusSnapshot {
	e.mu.Lock()
	hasLoop := e.cancelLoop != nil
	if e.status == StatusPaused {
		e.status = StatusRunning
	}
	e.mu.Unlock()
	if !hasLoop {
		return e.Start(parent)
	}
	return e.StatusSnapshot()
}

// SetSpeed updates the simulation logical clock multiplier and immediately re-paces the tick loop.
func (e *Engine) SetSpeed(multiplier float64) (StatusSnapshot, error) {
	if multiplier <= 0 || multiplier > 1000 {
		return StatusSnapshot{}, fmt.Errorf("speed_multiplier must be in (0, 1000], got %v", multiplier)
	}
	e.mu.Lock()
	e.speedMultiplier = multiplier
	snap := e.snapshotLocked()
	e.mu.Unlock()
	select {
	case e.speedCh <- struct{}{}:
	default:
	}
	return snap, nil
}

// SetScenario switches the active market scenario and emits a ScenarioChange event.
func (e *Engine) SetScenario(raw string) (StatusSnapshot, error) {
	scen, err := ParseScenario(strings.ToUpper(strings.TrimSpace(raw)))
	if err != nil {
		return StatusSnapshot{}, err
	}
	e.mu.Lock()
	prev := e.activeScenario
	e.activeScenario = scen
	logicalTime := e.logicalTime
	snap := e.snapshotLocked()
	e.mu.Unlock()

	if prev != scen {
		select {
		case e.scenarioEvents <- ScenarioChange{PrevScenario: prev, NewScenario: scen, LogicalTime: logicalTime}:
		default:
		}
	}
	return snap, nil
}

// ApplyShock schedules a basis-point price shock on the next tick for a symbol or whole exchange.
func (e *Engine) ApplyShock(exchangeID, symbol string, shockBPS int32) (int, time.Time, error) {
	if shockBPS == 0 || shockBPS < -9000 || shockBPS > 9000 {
		return 0, time.Time{}, fmt.Errorf("shock_bps must be non-zero within [-9000, 9000]")
	}
	exchangeID = strings.ToUpper(strings.TrimSpace(exchangeID))
	symbol = strings.ToUpper(strings.TrimSpace(symbol))

	e.mu.Lock()
	defer e.mu.Unlock()

	affected := 0
	for _, st := range e.instruments {
		if exchangeID != "" && st.spec.ExchangeID != exchangeID {
			continue
		}
		if symbol != "" && st.spec.Symbol != symbol && st.spec.ID != symbol {
			continue
		}
		st.addShock(shockBPS)
		affected++
	}
	if affected == 0 {
		return 0, time.Time{}, fmt.Errorf("no matching instruments for exchange=%q symbol=%q", exchangeID, symbol)
	}
	return affected, e.logicalTime, nil
}

// UpdateInstrument updates simulation parameters for a live instrument.
func (e *Engine) UpdateInstrument(spec InstrumentSpec) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.specs[spec.ID] = spec
	if st, ok := e.instruments[spec.ID]; ok {
		st.setSpec(spec)
	} else {
		e.instruments[spec.ID] = newInstrumentState(spec, e.prngSeed)
	}
}

// Reset restores all instrument prices and PRNG states to their deterministic initial state.
func (e *Engine) Reset(newSeed int64) StatusSnapshot {
	e.Stop()

	e.mu.Lock()
	e.generation++
	if newSeed != 0 {
		e.prngSeed = newSeed
	} else {
		e.prngSeed = e.initialSeed
	}
	e.tickSequence = 0
	e.logicalTime = e.initialTime
	e.activeScenario = ScenarioNormal
	e.speedMultiplier = 1.0
	clear(e.latestQuotes)
	clear(e.latestBooks)
	e.candles.reset()
	for exID, ex := range e.exchanges {
		state, err := EvaluateSessionState(ex, e.logicalTime)
		if err != nil {
			state = "OPEN"
		}
		e.sessions[exID] = state
	}
	for id, spec := range e.specs {
		spec.InitialPriceMinor = spec.BasePriceMinor
		e.specs[id] = spec
		e.instruments[id] = newInstrumentState(spec, e.prngSeed)
	}
	drainOutbound(e.outbound)
	drainScenarios(e.scenarioEvents)
	snap := e.snapshotLocked()
	e.mu.Unlock()
	select {
	case e.speedCh <- struct{}{}:
	default:
	}
	return snap
}

func drainOutbound(ch chan TickBatch) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func drainScenarios(ch chan ScenarioChange) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// LatestQuote returns the most recently generated quote for an exchange/symbol if available.
func (e *Engine) LatestQuote(exchangeID, symbol string) (Tick, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	key := resolveKey(exchangeID, symbol, e.latestQuotes)
	q, ok := e.latestQuotes[key]
	return q, ok
}

// LatestOrderBook returns the most recently generated synthetic order book for an exchange/symbol.
func (e *Engine) LatestOrderBook(exchangeID, symbol string) (OrderBook, bool) {
	e.mu.RLock()
	defer e.mu.RUnlock()
	for id, b := range e.latestBooks {
		if (exchangeID == "" || strings.EqualFold(b.ExchangeID, exchangeID)) &&
			(strings.EqualFold(b.Symbol, symbol) || strings.EqualFold(id, symbol)) {
			return b, true
		}
	}
	return OrderBook{}, false
}

// StepOnce deterministically advances the simulation clock by one tick using a bounded worker pool.
// Exposed for deterministic testing and controlled execution.
func (e *Engine) StepOnce(ctx context.Context) (TickBatch, error) {
	e.mu.Lock()
	e.tickSequence++
	seq := e.tickSequence
	gen := e.generation
	wallInterval := effectiveWallInterval(e.tickInterval, e.speedMultiplier)
	dtSec := wallInterval.Seconds() * e.speedMultiplier
	e.logicalTime = e.logicalTime.Add(time.Duration(dtSec * float64(time.Second)))
	logicalTime := e.logicalTime
	scenCode := e.activeScenario
	scenParams := e.scenarios[scenCode]

	sessionChanges := make([]SessionChange, 0, len(e.exchanges))
	for exID, ex := range e.exchanges {
		newState, err := EvaluateSessionState(ex, logicalTime)
		if err != nil {
			continue
		}
		if prev := e.sessions[exID]; prev != newState {
			e.sessions[exID] = newState
			sessionChanges = append(sessionChanges, SessionChange{
				ExchangeID:  exID,
				PrevState:   prev,
				NewState:    newState,
				LogicalTime: logicalTime,
			})
		}
	}

	// Snapshot active instrument states in sorted order for deterministic processing
	states := make([]*instrumentState, 0, len(e.instruments))
	for _, st := range e.instruments {
		if st.spec.TradingStatus != "ACTIVE" {
			continue
		}
		if e.enforceSessions && e.sessions[st.spec.ExchangeID] != "OPEN" {
			continue
		}
		states = append(states, st)
	}
	sort.Slice(states, func(i, j int) bool {
		return states[i].spec.ID < states[j].spec.ID
	})
	bookDepth := e.bookDepth
	e.mu.Unlock()

	type workResult struct {
		tick    Tick
		book    OrderBook
		candles []Candle
	}

	jobs := make(chan *instrumentState, len(states))
	results := make(chan workResult, len(states))

	workers := max(min(len(states), e.workerCount), 1)

	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for st := range jobs {
				if ctx.Err() != nil {
					return
				}
				price, vol, bidTop, askTop, bids, asks, spec := st.stepTick(dtSec, scenParams, bookDepth)

				t := Tick{
					TickID:       uuid.NewString(),
					InstrumentID: spec.ID,
					ExchangeID:   spec.ExchangeID,
					Symbol:       spec.Symbol,
					Currency:     spec.Currency,
					TickSequence: seq,
					LogicalTime:  logicalTime,
					PriceMinor:   price,
					BidMinor:     bidTop,
					AskMinor:     askTop,
					Volume:       vol,
					Scenario:     scenCode,
				}
				book := OrderBook{
					ExchangeID:     spec.ExchangeID,
					Symbol:         spec.Symbol,
					Currency:       spec.Currency,
					Bids:           bids,
					Asks:           asks,
					SimulationTime: logicalTime,
				}
				candles := e.candles.recordTick(t)
				results <- workResult{tick: t, book: book, candles: candles}
			}
		})
	}

	for _, st := range states {
		jobs <- st
	}
	close(jobs)
	wg.Wait()
	close(results)

	batch := TickBatch{
		TickSequence:   seq,
		Generation:     gen,
		LogicalTime:    logicalTime,
		ActiveScenario: scenCode,
		Ticks:          make([]Tick, 0, len(states)),
		OrderBooks:     make([]OrderBook, 0, len(states)),
		Candles:        make([]Candle, 0, len(states)*len(candleIntervals)),
		SessionChanges: sessionChanges,
	}

	e.mu.Lock()
	for r := range results {
		batch.Ticks = append(batch.Ticks, r.tick)
		batch.OrderBooks = append(batch.OrderBooks, r.book)
		batch.Candles = append(batch.Candles, r.candles...)
		e.latestQuotes[r.tick.InstrumentID] = r.tick
		e.latestBooks[r.tick.InstrumentID] = r.book
	}
	e.mu.Unlock()

	sort.Slice(batch.Ticks, func(i, j int) bool {
		return batch.Ticks[i].InstrumentID < batch.Ticks[j].InstrumentID
	})
	return batch, ctx.Err()
}

func (e *Engine) runLoop(ctx context.Context, interval time.Duration, done chan struct{}) {
	defer close(done)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-e.speedCh:
			e.mu.RLock()
			next := effectiveWallInterval(e.tickInterval, e.speedMultiplier)
			e.mu.RUnlock()
			ticker.Reset(next)
		case <-ticker.C:
			e.mu.RLock()
			paused := e.status != StatusRunning
			e.mu.RUnlock()
			if paused {
				continue
			}

			batch, err := e.StepOnce(ctx)
			if err != nil {
				return
			}
			// Bounded outbound channel applies backpressure or drops only on shutdown
			select {
			case e.outbound <- batch:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (e *Engine) snapshotLocked() StatusSnapshot {
	return StatusSnapshot{
		Status:            e.status,
		SpeedMultiplier:   e.speedMultiplier,
		TickIntervalMS:    effectiveWallInterval(e.tickInterval, e.speedMultiplier).Milliseconds(),
		ActiveScenario:    e.activeScenario,
		PRNGSeed:          e.prngSeed,
		TickSequence:      e.tickSequence,
		LogicalTime:       e.logicalTime,
		ActiveInstruments: len(e.instruments),
	}
}

func resolveKey(exchangeID, symbol string, m map[string]Tick) string {
	for id, t := range m {
		if (exchangeID == "" || strings.EqualFold(t.ExchangeID, exchangeID)) &&
			(strings.EqualFold(t.Symbol, symbol) || strings.EqualFold(id, symbol)) {
			return id
		}
	}
	return ""
}
