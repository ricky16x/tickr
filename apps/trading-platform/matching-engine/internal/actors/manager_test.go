package actors_test

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tickr/apps/trading-platform/matching-engine/internal/actors"
	"tickr/apps/trading-platform/matching-engine/internal/matching"
	"tickr/apps/trading-platform/matching-engine/internal/orderbook"
)

func TestActorsConcurrentMultiInstrumentAndCancellationRace(t *testing.T) {
	mgr := actors.NewManager(context.Background(), actors.Config{QueueSize: 512, SnapshotInterval: 25})
	defer mgr.Close()

	ctx := context.Background()
	now := time.Now().UTC()
	instruments := []string{"NSE-SIM:RELIANCE", "NSE-SIM:TCS", "US-SIM:AAPL", "US-SIM:NVDA"}

	var wg sync.WaitGroup
	var accepted atomic.Int64
	for _, inst := range instruments {
		for i := range 25 {
			wg.Go(func() {
				side := orderbook.SideBuy
				px := int64(10000 + i*5)
				if i%2 == 1 {
					side = orderbook.SideSell
					px = int64(10010 + i*5)
				}
				ordID := fmt.Sprintf("%s-ord-%d", inst, i)
				res, err := mgr.Dispatch(ctx, matching.Command{
					CommandID:    "cmd-" + ordID,
					Type:         matching.CmdSubmit,
					InstrumentID: inst,
					ExchangeID:   "NSE-SIM",
					Symbol:       "SYM",
					Currency:     "INR",
					OrderID:      ordID,
					UserID:       "user-1",
					AccountID:    "acct-1",
					Side:         side,
					OrderType:    orderbook.OrderTypeLimit,
					Quantity:     10,
					PriceMinor:   px,
					Now:          now,
				})
				if err == nil && res.Accepted {
					accepted.Add(1)
				}
				if i%5 == 0 {
					_, _, _ = mgr.Depth(ctx, inst, 5)
					_, _ = mgr.Dispatch(ctx, matching.Command{
						CommandID:    "cxl-" + ordID,
						Type:         matching.CmdCancel,
						InstrumentID: inst,
						OrderID:      ordID,
						Now:          now,
					})
				}
			})
		}
	}
	wg.Wait()

	if accepted.Load() != 100 {
		t.Fatalf("expected all 100 concurrent commands accepted across 4 instruments, got %d", accepted.Load())
	}

	for _, snap := range mgr.ExportSnapshots() {
		bk, err := orderbook.RestoreSnapshot(snap.Book)
		if err != nil {
			t.Fatalf("restore snapshot %s: %v", snap.InstrumentID, err)
		}
		if err := bk.VerifyInvariants(); err != nil {
			t.Fatalf("book invariant failed for %s: %v", snap.InstrumentID, err)
		}
	}
}

type blockingPersister struct {
	started chan struct{}
	once    sync.Once
	gate    chan struct{}
	failErr error
}

func (b *blockingPersister) PersistCommandResult(ctx context.Context, _ matching.Command, _ matching.CommandResult, _ *matching.EngineSnapshot) error {
	if b.started != nil {
		b.once.Do(func() { close(b.started) })
	}
	if b.failErr != nil {
		return b.failErr
	}
	select {
	case <-b.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestActorQueueSaturationBackpressure(t *testing.T) {
	baseGoroutines := runtime.NumGoroutine()

	started := make(chan struct{})
	gate := make(chan struct{})
	mgr := actors.NewManager(context.Background(), actors.Config{
		QueueSize: 1,
		Persister: &blockingPersister{started: started, gate: gate},
	})

	// 1. First command enters runActor and blocks inside blockingPersister.
	done1 := make(chan error, 1)
	go func() {
		_, err := mgr.Dispatch(context.Background(), matching.Command{
			CommandID: "q1", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:TCS", OrderID: "o1",
			Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 1, PriceMinor: 10000,
		})
		done1 <- err
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for q1 to reach persister")
	}

	// 2. Second command fills the bounded inbox (capacity=1).
	done2 := make(chan error, 1)
	enqueued2 := make(chan struct{})
	go func() {
		close(enqueued2)
		_, err := mgr.Dispatch(context.Background(), matching.Command{
			CommandID: "q2", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:TCS", OrderID: "o2",
			Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 1, PriceMinor: 10000,
		})
		done2 <- err
	}()
	<-enqueued2
	// Give done2 goroutine a moment to push q2 into the 1-slot inbox.
	deadline := time.Now().Add(time.Second)
	var err error
	for time.Now().Before(deadline) {
		_, err = mgr.Dispatch(context.Background(), matching.Command{
			CommandID: "q3", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:TCS", OrderID: "o3",
			Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 1, PriceMinor: 10000,
		})
		if errors.Is(err, actors.ErrQueueFull) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !errors.Is(err, actors.ErrQueueFull) {
		t.Fatalf("expected ErrQueueFull under queue saturation, got %v", err)
	}

	// 3. Close while gate is still open: must cancel in-flight persistence immediately,
	// drain q2 deterministically, and finish Close() cleanly without deadlocking.
	closeDone := make(chan struct{})
	go func() {
		mgr.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
	case <-time.After(2 * time.Second):
		t.Fatal("Manager.Close() deadlocked while in-flight PersistCommandResult was blocked")
	}

	// Neither q1 (cancelled persistence) nor q2 (unprocessed queued command) may report success.
	if err1 := <-done1; err1 == nil {
		t.Fatal("expected error for q1 cancelled during Close, got nil")
	}
	if err2 := <-done2; !errors.Is(err2, actors.ErrManagerClosed) {
		t.Fatalf("expected ErrManagerClosed for queued q2 during Close, got %v", err2)
	}
	close(gate)

	// Allow runtime scheduler briefly to park/reap exited goroutines and verify no leaks.
	leakDeadline := time.Now().Add(500 * time.Millisecond)
	for runtime.NumGoroutine() > baseGoroutines+1 && time.Now().Before(leakDeadline) {
		runtime.Gosched()
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > baseGoroutines+1 {
		t.Fatalf("goroutine leak after Close(): before=%d after=%d", baseGoroutines, after)
	}
}

func TestActorPersistenceFailureRollbackAndShutdownDrain(t *testing.T) {
	failErr := errors.New("simulated db commit failure")
	mgr := actors.NewManager(context.Background(), actors.Config{
		QueueSize: 4,
		Persister: &blockingPersister{failErr: failErr},
	})
	defer mgr.Close()

	_, err := mgr.Dispatch(context.Background(), matching.Command{
		CommandID: "fail-1", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:INFY", OrderID: "ord-fail",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 185000,
	})
	if err == nil {
		t.Fatal("expected persistence error to fail Dispatch")
	}

	// Rolled-back book must NOT retain ord-fail in memory.
	depth, seq, ok := mgr.Depth(context.Background(), "NSE-SIM:INFY", 5)
	if !ok || seq != 0 || len(depth.Bids) != 0 {
		t.Fatalf("expected rolled-back empty book seq=0 after persist error, got ok=%v seq=%d depth=%+v", ok, seq, depth)
	}
}

type mockDupAndAmbiguousPersister struct {
	err    error
	stored matching.CommandResult
	found  bool
	lErr   error
}

func (p *mockDupAndAmbiguousPersister) PersistCommandResult(context.Context, matching.Command, matching.CommandResult, *matching.EngineSnapshot) error {
	return p.err
}

func (p *mockDupAndAmbiguousPersister) LookupCommandResult(context.Context, string) (matching.CommandResult, bool, error) {
	return p.stored, p.found, p.lErr
}

func TestActorDuplicateConflictRevertsGhostAndAmbiguousKeepsState(t *testing.T) {
	stored := matching.CommandResult{
		CommandID:      "cmd-dup",
		CommandType:    matching.CmdSubmit,
		SequenceNumber: 7,
		Accepted:       true,
		OrderStatus:    matching.StatusOpen,
	}
	dupP := &mockDupAndAmbiguousPersister{
		err: &actors.DuplicateCommandError{StoredResult: stored},
	}
	mgr := actors.NewManager(context.Background(), actors.Config{QueueSize: 4, Persister: dupP})
	defer mgr.Close()

	res, err := mgr.Dispatch(context.Background(), matching.Command{
		CommandID: "cmd-dup", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:TCS", OrderID: "ord-ghost",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 350000,
	})
	if err != nil || !res.Duplicate || res.SequenceNumber != 7 {
		t.Fatalf("expected stored duplicate result seq=7, got res=%+v err=%v", res, err)
	}
	depth, seq, ok := mgr.Depth(context.Background(), "NSE-SIM:TCS", 5)
	if !ok || seq != 0 || len(depth.Bids) != 0 {
		t.Fatalf("expected ghost order reverted from book after duplicate conflict, got seq=%d depth=%+v", seq, depth)
	}

	// Ambiguous timeout where DB commit actually succeeded must NOT roll back in-memory book.
	ambP := &mockDupAndAmbiguousPersister{
		err: context.DeadlineExceeded,
		stored: matching.CommandResult{
			CommandID:      "cmd-amb",
			CommandType:    matching.CmdSubmit,
			SequenceNumber: 1,
			Accepted:       true,
			OrderStatus:    matching.StatusOpen,
		},
		found: true,
	}
	mgr2 := actors.NewManager(context.Background(), actors.Config{QueueSize: 4, Persister: ambP})
	defer mgr2.Close()

	res2, err2 := mgr2.Dispatch(context.Background(), matching.Command{
		CommandID: "cmd-amb", Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:INFY", OrderID: "ord-live",
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 3, PriceMinor: 185000,
	})
	if err2 != nil || res2.OrderStatus != matching.StatusOpen {
		t.Fatalf("expected committed lookup result on ambiguous timeout, got res=%+v err=%v", res2, err2)
	}
	depth2, seq2, ok2 := mgr2.Depth(context.Background(), "NSE-SIM:INFY", 5)
	if !ok2 || seq2 != 1 || len(depth2.Bids) != 1 {
		t.Fatalf("expected committed order retained in book, got seq=%d depth=%+v", seq2, depth2)
	}
}

type snapSpyPersister struct {
	mu    sync.Mutex
	snaps []matching.EngineSnapshot
}

func (p *snapSpyPersister) PersistCommandResult(_ context.Context, _ matching.Command, _ matching.CommandResult, snapshot *matching.EngineSnapshot) error {
	if snapshot != nil {
		p.mu.Lock()
		p.snaps = append(p.snaps, *snapshot)
		p.mu.Unlock()
	}
	return nil
}

func TestActorExportSnapshotsShutdownRaceAndIdleTickCheckpoint(t *testing.T) {
	spy := &snapSpyPersister{}
	mgr := actors.NewManager(context.Background(), actors.Config{
		QueueSize:        16,
		SnapshotInterval: 3,
		Persister:        spy,
	})
	for i := 0; i < 3; i++ {
		if _, err := mgr.Dispatch(context.Background(), matching.Command{
			CommandID: fmt.Sprintf("tick-%d", i), Type: matching.CmdPriceTick,
			InstrumentID: "NSE-SIM:RELIANCE", LastPriceMinor: int64(295000 + i*100),
		}); err != nil {
			t.Fatalf("dispatch idle tick %d: %v", i, err)
		}
	}
	spy.mu.Lock()
	snapCount := len(spy.snaps)
	var lastPx int64
	if snapCount > 0 {
		lastPx = spy.snaps[snapCount-1].LastMarketPrice
	}
	spy.mu.Unlock()
	if snapCount == 0 || lastPx != 295200 {
		t.Fatalf("expected periodic snapshot capturing lastMarketPrice 295200 after idle ticks, got count=%d lastPx=%d", snapCount, lastPx)
	}

	// Race-detector test for concurrent Close() + ExportSnapshots().
	var wg sync.WaitGroup
	wg.Go(func() { mgr.Close() })
	wg.Go(func() { _ = mgr.ExportSnapshots() })
	wg.Wait()
}

// switchablePersister simulates a database whose commit and lookup availability change over time.
type switchablePersister struct {
	mu         sync.Mutex
	persistErr error
	lookupErr  error
	committed  map[string]matching.CommandResult
}

func (p *switchablePersister) set(persistErr, lookupErr error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.persistErr, p.lookupErr = persistErr, lookupErr
}

func (p *switchablePersister) PersistCommandResult(_ context.Context, cmd matching.Command, res matching.CommandResult, _ *matching.EngineSnapshot) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.persistErr != nil {
		return p.persistErr
	}
	p.committed[cmd.CommandID] = res
	return nil
}

func (p *switchablePersister) LookupCommandResult(_ context.Context, id string) (matching.CommandResult, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lookupErr != nil {
		return matching.CommandResult{}, false, p.lookupErr
	}
	res, ok := p.committed[id]
	return res, ok, nil
}

func limitBuy(id string) matching.Command {
	return matching.Command{
		CommandID: "cmd-" + id, Type: matching.CmdSubmit, InstrumentID: "NSE-SIM:TCS", OrderID: id,
		Side: orderbook.SideBuy, OrderType: orderbook.OrderTypeLimit, Quantity: 5, PriceMinor: 350000,
	}
}

func TestActorResolvesUnknownOutcomeBeforeApplyingNewCommands(t *testing.T) {
	p := &switchablePersister{committed: map[string]matching.CommandResult{}}
	mgr := actors.NewManager(context.Background(), actors.Config{QueueSize: 4, Persister: p})
	defer mgr.Close()

	dbDown := errors.New("db down")
	p.set(dbDown, dbDown)
	if _, err := mgr.Dispatch(context.Background(), limitBuy("ghost")); err == nil {
		t.Fatal("expected unknown outcome error")
	}
	// A retry while the outcome is still unknown must not report the uncommitted result as success.
	if res, err := mgr.Dispatch(context.Background(), limitBuy("ghost")); err == nil {
		t.Fatalf("uncommitted command acknowledged: %+v", res)
	}

	p.set(nil, nil)
	res, err := mgr.Dispatch(context.Background(), limitBuy("live"))
	if err != nil || res.SequenceNumber != 1 {
		t.Fatalf("expected ghost rolled back and seq=1, got res=%+v err=%v", res, err)
	}
	depth, _, _ := mgr.Depth(context.Background(), "NSE-SIM:TCS", 5)
	if len(depth.Bids) != 1 || depth.Bids[0].UserQuantity != 5 {
		t.Fatalf("ghost order still in book: %+v", depth)
	}
}

func TestShutdownSnapshotExcludesUncommittedCommandAndLookupReportsInflight(t *testing.T) {
	started := make(chan struct{})
	p := &hangingPersister{started: started}
	mgr := actors.NewManager(context.Background(), actors.Config{QueueSize: 4, Persister: p})

	done := make(chan error, 1)
	go func() {
		_, err := mgr.Dispatch(context.Background(), limitBuy("ghost"))
		done <- err
	}()
	<-started

	// Still executing: "not found" would make order-service reject an order that may yet trade.
	if _, found, err := mgr.LookupCommandResult(context.Background(), "cmd-ghost"); err == nil || found {
		t.Fatalf("expected in-flight command to be reported as unknown, found=%v err=%v", found, err)
	}

	mgr.Close()
	if err := <-done; !errors.Is(err, actors.ErrManagerClosed) {
		t.Fatalf("expected ErrManagerClosed, got %v", err)
	}
	if snaps := mgr.ExportSnapshots(); len(snaps) != 0 {
		t.Fatalf("uncommitted state leaked into shutdown snapshot: %+v", snaps)
	}
	if _, found, err := mgr.LookupCommandResult(context.Background(), "cmd-ghost"); err != nil || found {
		t.Fatalf("expected finished command lookup to be definitive, found=%v err=%v", found, err)
	}
}

type hangingPersister struct{ started chan struct{} }

func (p *hangingPersister) PersistCommandResult(ctx context.Context, _ matching.Command, _ matching.CommandResult, _ *matching.EngineSnapshot) error {
	close(p.started)
	<-ctx.Done()
	return ctx.Err()
}

func (p *hangingPersister) LookupCommandResult(context.Context, string) (matching.CommandResult, bool, error) {
	return matching.CommandResult{}, false, nil
}
