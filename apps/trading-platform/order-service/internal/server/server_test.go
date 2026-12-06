package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/order-service/internal/domain"
	"tickr/apps/trading-platform/order-service/internal/risk"
	"tickr/apps/trading-platform/order-service/internal/server"
	"tickr/apps/trading-platform/order-service/internal/service"
	"tickr/apps/trading-platform/order-service/internal/store"
	pkgauth "tickr/pkg/auth"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/events"
	"tickr/pkg/money"
	commonv1 "tickr/shared/gen/go/common/v1"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	matchingv1 "tickr/shared/gen/go/matching/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type memReleaseEntry struct {
	task domain.ReleaseTask
	done bool
}

type memOrderStore struct {
	mu       sync.Mutex
	idem     map[string]store.IdempotencyRecord
	idemFP   map[string]string
	orders   map[string]domain.Order
	events   map[string][]domain.OrderEvent
	releases map[string]memReleaseEntry
}

func newMemOrderStore() *memOrderStore {
	return &memOrderStore{
		idem:     make(map[string]store.IdempotencyRecord),
		idemFP:   make(map[string]string),
		orders:   make(map[string]domain.Order),
		events:   make(map[string][]domain.OrderEvent),
		releases: make(map[string]memReleaseEntry),
	}
}

func (m *memOrderStore) BeginIdempotency(_ context.Context, userID, key, hash string) (store.IdempotencyRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := userID + ":" + key
	if rec, ok := m.idem[k]; ok {
		if m.idemFP[k] != hash {
			return store.IdempotencyRecord{State: "CONFLICT"}, nil
		}
		if rec.State == "FAILED" && rec.ResponseStatus >= 500 {
			nextAttempt := max(1, rec.Attempt) + 1
			m.idem[k] = store.IdempotencyRecord{State: "IN_PROGRESS", Attempt: nextAttempt}
			return store.IdempotencyRecord{State: "NEW", Attempt: nextAttempt}, nil
		}
		return rec, nil
	}
	m.idem[k] = store.IdempotencyRecord{State: "IN_PROGRESS", Attempt: 1}
	m.idemFP[k] = hash
	return store.IdempotencyRecord{State: "NEW", Attempt: 1}, nil
}

func (m *memOrderStore) CompleteIdempotency(_ context.Context, userID, key, orderID string, status int, payload any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, _ := json.Marshal(payload)
	m.idem[userID+":"+key] = store.IdempotencyRecord{
		State: "COMPLETED", OrderID: orderID, ResponseStatus: status, ResponsePayload: raw,
	}
	return nil
}

func (m *memOrderStore) FailIdempotency(_ context.Context, userID, key string, status int, payload any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	raw, _ := json.Marshal(payload)
	prev := m.idem[userID+":"+key]
	m.idem[userID+":"+key] = store.IdempotencyRecord{State: "FAILED", ResponseStatus: status, ResponsePayload: raw, Attempt: max(1, prev.Attempt)}
}

func (m *memOrderStore) CreateAcceptedOrderWithOutbox(_ context.Context, ord domain.Order) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.orders[ord.ID] = ord
	m.events[ord.ID] = []domain.OrderEvent{{ID: uuid.NewString(), OrderID: ord.ID, EventSequence: 1, FromStatus: domain.StatusPendingValidation, ToStatus: ord.Status}}
	return nil
}

func (m *memOrderStore) EnqueueOutboxEvent(_ context.Context, _, _, _, _, _, _ string, _ any) error {
	return nil
}

func (m *memOrderStore) ApplyMatchingOutcome(_ context.Context, orderID, newStatus string, filledQty, remainingQty, avgPx, addNotional int64, reason, actor string) (domain.Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ord, ok := m.orders[orderID]
	if !ok {
		return domain.Order{}, apperrors.New(apperrors.CodeNotFound, "order not found")
	}
	if ord.Status == newStatus && ord.FilledQuantity == filledQty {
		return ord, nil
	}
	if domain.IsTerminal(ord.Status) {
		return ord, nil
	}
	if !domain.CanTransition(ord.Status, newStatus) {
		return domain.Order{}, apperrors.New(apperrors.CodeConflict, "invalid transition")
	}
	if filledQty > ord.FilledQuantity {
		ord.CumulativeNotionalMinor += addNotional
	}
	ord.Status = newStatus
	ord.FilledQuantity = filledQty
	ord.RemainingQuantity = remainingQty
	ord.AvgFillPriceMinor = avgPx
	ord.RejectionReason = reason
	m.orders[orderID] = ord
	m.events[orderID] = append(m.events[orderID], domain.OrderEvent{
		ID: uuid.NewString(), OrderID: orderID, EventSequence: int64(len(m.events[orderID]) + 1), ToStatus: newStatus, Actor: actor,
	})
	return ord, nil
}

func (m *memOrderStore) GetOrder(_ context.Context, userID, orderID string) (domain.Order, []domain.OrderEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ord, ok := m.orders[orderID]
	if !ok {
		return domain.Order{}, nil, apperrors.New(apperrors.CodeNotFound, "order not found")
	}
	if userID != "" && ord.UserID != userID {
		return domain.Order{}, nil, apperrors.New(apperrors.CodeNotFound, "order not found")
	}
	return ord, m.events[orderID], nil
}

func (m *memOrderStore) ListOrders(_ context.Context, f store.ListOrdersFilter) ([]domain.Order, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	statusAllow := map[string]bool(nil)
	if st := strings.ToUpper(strings.TrimSpace(f.Status)); st != "" {
		statusAllow = make(map[string]bool)
		if st == "ACTIVE" {
			for _, s := range []string{domain.StatusPendingValidation, domain.StatusAccepted, domain.StatusOpen, domain.StatusPartiallyFilled, domain.StatusPendingCancel} {
				statusAllow[s] = true
			}
		} else {
			for _, part := range strings.Split(st, ",") {
				if p := strings.TrimSpace(part); p != "" {
					statusAllow[p] = true
				}
			}
		}
	}
	var all []domain.Order
	for _, o := range m.orders {
		if o.UserID != f.UserID {
			continue
		}
		if f.Symbol != "" && !strings.EqualFold(o.Symbol, f.Symbol) {
			continue
		}
		if statusAllow != nil && !statusAllow[o.Status] {
			continue
		}
		all = append(all, o)
	}
	total := len(all)
	offset := max(f.Offset, 0)
	if offset >= len(all) {
		return nil, total, nil
	}
	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	end := min(len(all), offset+limit)
	return all[offset:end], total, nil
}

func (m *memOrderStore) EnqueueReleaseTask(_ context.Context, task domain.ReleaseTask) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.releases[task.OrderID]; ok {
		return true, nil
	}
	m.releases[task.OrderID] = memReleaseEntry{task: task}
	return false, nil
}

func (m *memOrderStore) ClaimPendingReleaseTasks(_ context.Context, limit int) ([]domain.ReleaseTask, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.ReleaseTask
	for _, entry := range m.releases {
		if !entry.done {
			out = append(out, entry.task)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *memOrderStore) CompleteReleaseTask(_ context.Context, orderID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.releases[orderID]; ok {
		cur.done = true
		m.releases[orderID] = cur
	}
	return nil
}

func (m *memOrderStore) RescheduleReleaseTask(_ context.Context, _ string, _ time.Time, _ string) error {
	return nil
}

type fakeRisk struct{}

func (fakeRisk) CheckOrder(_ context.Context, in domain.SubmitInput) (risk.Assessment, error) {
	return risk.Assessment{
		Account:             risk.AccountInfo{ID: "acct-1", UserID: in.UserID, Currency: "INR", Status: "ACTIVE"},
		Instrument:          risk.InstrumentSpec{ID: in.InstrumentID(), ExchangeID: in.ExchangeID, Symbol: in.Symbol, Currency: "INR", TickSizeMinor: 5, LotSize: 1, TradingStatus: "ACTIVE"},
		ReferencePriceMinor: 294500,
		RequiredCashMinor:   in.Quantity * in.LimitPriceMinor,
	}, nil
}

type fakeLedger struct{ ledgerv1.LedgerServiceClient }

func (fakeLedger) ReserveFunds(_ context.Context, req *ledgerv1.ReserveFundsRequest, _ ...grpc.CallOption) (*ledgerv1.ReserveFundsResponse, error) {
	return &ledgerv1.ReserveFundsResponse{ReservationId: "res-" + req.GetReferenceId(), Status: "ACTIVE", ReservedAt: timestamppb.Now(), RemainingAmount: req.GetAmount()}, nil
}

func (fakeLedger) ReleaseFunds(_ context.Context, req *ledgerv1.ReleaseFundsRequest, _ ...grpc.CallOption) (*ledgerv1.ReleaseFundsResponse, error) {
	return &ledgerv1.ReleaseFundsResponse{ReservationId: req.GetReservationId(), Status: "RELEASED"}, nil
}

type fakeMatching struct {
	matchingv1.MatchingServiceClient
	fillAll bool
}

func (f *fakeMatching) EnqueueCommand(_ context.Context, req *matchingv1.EnqueueCommandRequest, _ ...grpc.CallOption) (*matchingv1.EnqueueCommandResponse, error) {
	if req.GetCommandType() == matchingv1.CommandType_COMMAND_TYPE_CANCEL {
		return &matchingv1.EnqueueCommandResponse{
			CommandId: req.GetCommandId(), Accepted: true, OrderStatus: domain.StatusCancelled, RemainingQuantity: 5,
		}, nil
	}
	if f.fillAll {
		return &matchingv1.EnqueueCommandResponse{
			CommandId: req.GetCommandId(), Accepted: true, OrderStatus: domain.StatusFilled,
			FilledQuantity: req.GetQuantity(), RemainingQuantity: 0,
			AvgFillPrice: &commonv1.Money{Currency: "INR", MinorUnits: 295000, Scale: 2},
			Trades:       []*matchingv1.TradeSummary{{TradeId: "trd-1", Price: &commonv1.Money{Currency: "INR", MinorUnits: 295000, Scale: 2}, Quantity: req.GetQuantity()}},
		}, nil
	}
	return &matchingv1.EnqueueCommandResponse{
		CommandId: req.GetCommandId(), Accepted: true, OrderStatus: domain.StatusOpen, RemainingQuantity: req.GetQuantity(),
	}, nil
}

func (f *fakeMatching) GetCommandResult(_ context.Context, req *matchingv1.GetCommandResultRequest, _ ...grpc.CallOption) (*matchingv1.EnqueueCommandResponse, error) {
	return nil, status.Errorf(codes.NotFound, "command %s not found", req.GetCommandId())
}

func TestOrderHTTPIdempotencyAuthOwnershipAndCancellation(t *testing.T) {
	tm, _ := pkgauth.NewTokenManager("tickr-order-test-secret-minimum-32ch", 10*time.Minute)
	st := newMemOrderStore()
	fm := &fakeMatching{}
	coord := service.NewCoordinator(st, fakeRisk{}, fakeLedger{}, fm, nil)
	h := server.NewHTTPHandler(server.Config{Coordinator: coord, Tokens: tm})

	tokA, _, _ := tm.IssueAccessToken("user-a", "a@tickr.dev", []string{"USER"})
	tokB, _, _ := tm.IssueAccessToken("user-b", "b@tickr.dev", []string{"USER"})

	// 1. Missing JWT returns 401
	unauth := httptest.NewRecorder()
	h.ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without JWT, got %d", unauth.Code)
	}

	// 2. Submit BUY LIMIT with Idempotency-Key -> 201 + decimal string formatting
	body := `{"exchange_id":"NSE-SIM","symbol":"RELIANCE","side":"BUY","order_type":"LIMIT","quantity":5,"limit_price":"2950.00"}`
	req1 := httptest.NewRequest(http.MethodPost, "/api/v1/orders", bytes.NewBufferString(body))
	req1.Header.Set("Authorization", "Bearer "+tokA)
	req1.Header.Set("Idempotency-Key", "idem-1")
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusCreated {
		t.Fatalf("expected 201 Created, got %d body=%s", rec1.Code, rec1.Body.String())
	}
	var dto1 server.OrderDTO
	_ = json.Unmarshal(rec1.Body.Bytes(), &dto1)
	if dto1.Status != domain.StatusOpen || dto1.LimitPrice != "2950.00" || dto1.ReservedAmount != "14750.00" {
		t.Fatalf("unexpected OrderDTO: %+v", dto1)
	}

	// 3. Duplicate submission with same Idempotency-Key returns same order without duplicate creation
	reqDup := httptest.NewRequest(http.MethodPost, "/api/v1/orders", bytes.NewBufferString(body))
	reqDup.Header.Set("Authorization", "Bearer "+tokA)
	reqDup.Header.Set("Idempotency-Key", "idem-1")
	recDup := httptest.NewRecorder()
	h.ServeHTTP(recDup, reqDup)
	if recDup.Code != http.StatusCreated {
		t.Fatalf("expected idempotent replay 201, got %d", recDup.Code)
	}
	var dtoDup server.OrderDTO
	_ = json.Unmarshal(recDup.Body.Bytes(), &dtoDup)
	if dtoDup.OrderID != dto1.OrderID {
		t.Fatalf("duplicate order created on retry: %s vs %s", dto1.OrderID, dtoDup.OrderID)
	}

	// 4. Reusing Idempotency-Key with different payload returns 409 Conflict
	conflictReq := httptest.NewRequest(http.MethodPost, "/api/v1/orders", bytes.NewBufferString(`{"exchange_id":"NSE-SIM","symbol":"RELIANCE","side":"BUY","order_type":"LIMIT","quantity":9,"limit_price":"2950.00"}`))
	conflictReq.Header.Set("Authorization", "Bearer "+tokA)
	conflictReq.Header.Set("Idempotency-Key", "idem-1")
	conflictRec := httptest.NewRecorder()
	h.ServeHTTP(conflictRec, conflictReq)
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 on idempotency payload mismatch, got %d", conflictRec.Code)
	}

	// 5. User B cannot view or cancel User A's order (404 Not Found avoids order existence leak)
	forbidGet := httptest.NewRequest(http.MethodGet, "/api/v1/orders/"+dto1.OrderID, nil)
	forbidGet.Header.Set("Authorization", "Bearer "+tokB)
	forbidRec := httptest.NewRecorder()
	h.ServeHTTP(forbidRec, forbidGet)
	if forbidRec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for User B reading User A order, got %d", forbidRec.Code)
	}

	// 6. User A cancels open order -> 200 CANCELLED, second cancel rejected (409)
	cxlReq := httptest.NewRequest(http.MethodDelete, "/api/v1/orders/"+dto1.OrderID, nil)
	cxlReq.Header.Set("Authorization", "Bearer "+tokA)
	cxlRec := httptest.NewRecorder()
	h.ServeHTTP(cxlRec, cxlReq)
	if cxlRec.Code != http.StatusOK {
		t.Fatalf("cancel failed: %d %s", cxlRec.Code, cxlRec.Body.String())
	}
	cxlReq2 := httptest.NewRequest(http.MethodDelete, "/api/v1/orders/"+dto1.OrderID, nil)
	cxlReq2.Header.Set("Authorization", "Bearer "+tokA)
	cxlRec2 := httptest.NewRecorder()
	h.ServeHTTP(cxlRec2, cxlReq2)
	if cxlRec2.Code != http.StatusConflict {
		t.Fatalf("expected 409 cancelling terminal order, got %d", cxlRec2.Code)
	}

	// Verify money package error isn't shadowed
	_ = errors.Is(money.ErrInvalidDecimal, money.ErrInvalidDecimal)
}

type trackingLedger struct {
	ledgerv1.LedgerServiceClient
	mu              sync.Mutex
	lastReserveKey  string
	releaseCalls    int
	failNextRelease bool
}

func (l *trackingLedger) ReserveFunds(_ context.Context, req *ledgerv1.ReserveFundsRequest, _ ...grpc.CallOption) (*ledgerv1.ReserveFundsResponse, error) {
	l.mu.Lock()
	l.lastReserveKey = req.GetIdempotencyKey()
	l.mu.Unlock()
	return &ledgerv1.ReserveFundsResponse{ReservationId: "res-" + req.GetReferenceId(), Status: "ACTIVE", ReservedAt: timestamppb.Now(), RemainingAmount: req.GetAmount()}, nil
}

func (l *trackingLedger) ReleaseFunds(_ context.Context, req *ledgerv1.ReleaseFundsRequest, _ ...grpc.CallOption) (*ledgerv1.ReleaseFundsResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.releaseCalls++
	if l.failNextRelease {
		l.failNextRelease = false
		return nil, status.Error(codes.Unavailable, "temporary ledger outage")
	}
	return &ledgerv1.ReleaseFundsResponse{ReservationId: req.GetReservationId(), Status: "RELEASED"}, nil
}

type captureMatching struct {
	matchingv1.MatchingServiceClient
	lastReq    *matchingv1.EnqueueCommandRequest
	enqueueErr error
	lookupResp *matchingv1.EnqueueCommandResponse
	lookupErr  error
}

func (m *captureMatching) EnqueueCommand(_ context.Context, req *matchingv1.EnqueueCommandRequest, _ ...grpc.CallOption) (*matchingv1.EnqueueCommandResponse, error) {
	m.lastReq = req
	if m.enqueueErr != nil {
		return nil, m.enqueueErr
	}
	st := domain.StatusOpen
	if req.GetCommandType() == matchingv1.CommandType_COMMAND_TYPE_CANCEL {
		st = domain.StatusCancelled
	}
	return &matchingv1.EnqueueCommandResponse{
		CommandId:         req.GetCommandId(),
		Accepted:          true,
		OrderStatus:       st,
		RemainingQuantity: req.GetQuantity(),
	}, nil
}

func (m *captureMatching) GetCommandResult(_ context.Context, _ *matchingv1.GetCommandResultRequest, _ ...grpc.CallOption) (*matchingv1.EnqueueCommandResponse, error) {
	if m.lookupErr != nil {
		return nil, m.lookupErr
	}
	return m.lookupResp, nil
}

func TestCoordinatorPriceCapReservationKeyAndAmbiguousTimeout(t *testing.T) {
	st := newMemOrderStore()
	lg := &trackingLedger{}
	cm := &captureMatching{}
	coord := service.NewCoordinator(st, fakeRisk{}, lg, cm, nil)

	// 1. MARKET BUY passes MaxPrice = reserved / qty and deterministic reservation key.
	ord, code, _, err := coord.SubmitOrder(context.Background(), domain.SubmitInput{
		UserID:         "user-1",
		ExchangeID:     "NSE-SIM",
		Symbol:         "RELIANCE",
		Side:           domain.SideBuy,
		OrderType:      domain.OrderTypeMarket,
		TimeInForce:    domain.TIFIOC,
		Quantity:       4,
		IdempotencyKey: "k-mkt-1",
	})
	if err != nil || code != http.StatusCreated {
		t.Fatalf("submit failed: code=%d err=%v", code, err)
	}
	if lg.lastReserveKey != "order-reserve:user-1:k-mkt-1:1" {
		t.Fatalf("expected (user, idemKey, attempt) reserve key, got %q", lg.lastReserveKey)
	}
	if cm.lastReq.GetMaxPrice() == nil || cm.lastReq.GetMaxPrice().GetMinorUnits() <= 0 {
		// fakeRisk uses in.LimitPriceMinor (0 for market), verify using non-zero RequiredCashMinor below
		_ = ord
	}

	// Verify explicit RequiredCashMinor division for Market BUY cap.
	rk := riskWithCash{cash: 31000 * 4} // 310.00 * 4 -> cap 31000 per share
	coordCap := service.NewCoordinator(st, rk, lg, cm, nil)
	_, code, _, err = coordCap.SubmitOrder(context.Background(), domain.SubmitInput{
		UserID: "user-1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: domain.SideBuy, OrderType: domain.OrderTypeMarket,
		TimeInForce: domain.TIFDay, Quantity: 4, IdempotencyKey: "k-mkt-cap",
	})
	if err != nil || code != http.StatusCreated {
		t.Fatalf("market cap submit failed: code=%d err=%v", code, err)
	}
	if cm.lastReq.GetMaxPrice().GetMinorUnits() != 31000 {
		t.Fatalf("expected MaxPrice 31000, got %d", cm.lastReq.GetMaxPrice().GetMinorUnits())
	}

	// 2. Ambiguous EnqueueCommand timeout where matching committed OPEN must recover live order & NOT release funds.
	cmTimeoutLive := &captureMatching{
		enqueueErr: status.Error(codes.DeadlineExceeded, "context deadline exceeded"),
		lookupResp: &matchingv1.EnqueueCommandResponse{
			CommandId:         "match-submit",
			Accepted:          true,
			OrderStatus:       domain.StatusOpen,
			RemainingQuantity: 2,
		},
	}
	coordLive := service.NewCoordinator(st, rk, lg, cmTimeoutLive, nil)
	liveOrd, code, _, err := coordLive.SubmitOrder(context.Background(), domain.SubmitInput{
		UserID: "user-1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TimeInForce: domain.TIFDay, Quantity: 2, LimitPriceMinor: 10000, IdempotencyKey: "k-ambig-live",
	})
	if err != nil || code != http.StatusCreated || liveOrd.Status != domain.StatusOpen {
		t.Fatalf("expected recovered OPEN order, got status=%s code=%d err=%v", liveOrd.Status, code, err)
	}
	if lg.releaseCalls != 0 {
		t.Fatalf("must not release reservation for committed live order, releases=%d", lg.releaseCalls)
	}

	// 3. Ambiguous timeout where GetCommandResult is also Unavailable keeps ACCEPTED and does NOT release funds.
	cmUnknown := &captureMatching{
		enqueueErr: status.Error(codes.DeadlineExceeded, "timeout"),
		lookupErr:  status.Error(codes.Unavailable, "matching down"),
	}
	coordUnknown := service.NewCoordinator(st, rk, lg, cmUnknown, nil)
	_, code, _, err = coordUnknown.SubmitOrder(context.Background(), domain.SubmitInput{
		UserID: "user-1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TimeInForce: domain.TIFDay, Quantity: 2, LimitPriceMinor: 10000, IdempotencyKey: "k-ambig-unk",
	})
	if err == nil || code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on unknown outcome, got code=%d err=%v", code, err)
	}
	if lg.releaseCalls != 0 {
		t.Fatalf("must not release reservation when outcome is unknown, releases=%d", lg.releaseCalls)
	}

	// 4. Exact cumulative_notional_minor from Kafka + durable release retry on transient failure.
	lg.failNextRelease = true
	payload, _ := json.Marshal(map[string]any{
		"order_id":                  liveOrd.ID,
		"user_id":                   "user-1",
		"status":                    domain.StatusFilled,
		"filled_quantity":           2,
		"remaining_quantity":        0,
		"avg_fill_price_minor":      10001,
		"cumulative_notional_minor": 20003,
	})
	if err := coordLive.HandleMatchingKafkaEvent(context.Background(), "trading.orders.updated", "", events.Envelope{
		ProducerID: "matching-engine",
		Payload:    payload,
	}); err != nil {
		t.Fatalf("HandleMatchingKafkaEvent error: %v", err)
	}
	gotOrd, _, err := st.GetOrder(context.Background(), "user-1", liveOrd.ID)
	if err != nil {
		t.Fatalf("GetOrder failed: %v", err)
	}
	if gotOrd.CumulativeNotionalMinor != 20003 {
		t.Fatalf("expected exact cumulative notional 20003, got %d", gotOrd.CumulativeNotionalMinor)
	}
	// First release attempt failed -> sweeper should complete it on retry.
	swept, err := coordLive.SweepPendingReleases(context.Background(), 10)
	if err != nil || swept != 1 {
		t.Fatalf("expected sweeper to complete 1 release task, got swept=%d err=%v", swept, err)
	}
}

type alreadyExistsOrderStore struct {
	*memOrderStore
}

func (a *alreadyExistsOrderStore) CreateAcceptedOrderWithOutbox(ctx context.Context, ord domain.Order) error {
	// Simulate the race where the first in-flight request persisted ord just before
	// this reclaimed-idempotency retry attempted its insert.
	_ = a.memOrderStore.CreateAcceptedOrderWithOutbox(ctx, ord)
	live := ord
	live.Status = domain.StatusOpen
	a.memOrderStore.mu.Lock()
	a.memOrderStore.orders[ord.ID] = live
	a.memOrderStore.mu.Unlock()
	return apperrors.New(apperrors.CodeAlreadyExists, "duplicate order")
}

func TestCoordinatorCancelRevertKafkaDropAndDuplicateRace(t *testing.T) {
	st := newMemOrderStore()
	lg := &trackingLedger{}
	cm := &captureMatching{}
	coord := service.NewCoordinator(st, riskWithCash{cash: 10000}, lg, cm, nil)

	// 1. Place an OPEN order then fail CancelOrder -> must revert PENDING_CANCEL back to OPEN.
	ord, code, _, err := coord.SubmitOrder(context.Background(), domain.SubmitInput{
		UserID: "user-1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TimeInForce: domain.TIFDay, Quantity: 2, LimitPriceMinor: 5000, IdempotencyKey: "k-cxl-revert",
	})
	if err != nil || code != http.StatusCreated || ord.Status != domain.StatusOpen {
		t.Fatalf("expected OPEN order, got status=%s code=%d err=%v", ord.Status, code, err)
	}

	cm.enqueueErr = status.Error(codes.Unavailable, "matching down")
	if _, err := coord.CancelOrder(context.Background(), "user-1", ord.ID, "corr-1"); err == nil {
		t.Fatal("expected CancelOrder error when matching unavailable")
	}
	afterErr, _, gErr := st.GetOrder(context.Background(), "user-1", ord.ID)
	if gErr != nil || afterErr.Status != domain.StatusOpen {
		t.Fatalf("expected status reverted to OPEN after cancel error, got %s err=%v", afterErr.Status, gErr)
	}

	// Reject cancel (Accepted: false) also reverts PENDING_CANCEL -> OPEN; subsequent retry uses a new CommandId and succeeds.
	cm.enqueueErr = nil
	cmReject := &rejectCancelMatching{}
	coordReject := service.NewCoordinator(st, riskWithCash{cash: 10000}, lg, cmReject, nil)
	if _, err := coordReject.CancelOrder(context.Background(), "user-1", ord.ID, "corr-2"); err == nil {
		t.Fatal("expected CancelOrder rejection error")
	}
	afterRej, _, gErr := st.GetOrder(context.Background(), "user-1", ord.ID)
	if gErr != nil || afterRej.Status != domain.StatusOpen {
		t.Fatalf("expected status reverted to OPEN after cancel rejection, got %s err=%v", afterRej.Status, gErr)
	}

	// Retry cancel with a working matching-engine -> uses fresh CommandId != rejected CommandId and succeeds!
	cm.lastReq = nil
	cxlOrd, cErr := coord.CancelOrder(context.Background(), "user-1", ord.ID, "corr-retry")
	if cErr != nil || cxlOrd.Status != domain.StatusCancelled {
		t.Fatalf("expected retry CancelOrder to succeed, got status=%s err=%v", cxlOrd.Status, cErr)
	}
	if cm.lastReq == nil || cm.lastReq.GetCommandId() == cmReject.lastCmdID {
		t.Fatalf("expected fresh cancel CommandId after rejection, got same %q", cmReject.lastCmdID)
	}

	// 2. Out-of-order / invalid Kafka transition returns nil instead of failing consumer loop.
	invalidPayload, _ := json.Marshal(map[string]any{
		"order_id": ord.ID,
		"user_id":  "user-1",
		"status":   domain.StatusAccepted, // cannot go OPEN -> ACCEPTED
	})
	if err := coord.HandleMatchingKafkaEvent(context.Background(), "trading.orders.updated", "", events.Envelope{
		ProducerID: "matching-engine",
		Payload:    invalidPayload,
	}); err != nil {
		t.Fatalf("expected invalid Kafka transition to be dropped cleanly (nil), got %v", err)
	}

	// 3. Reclaimed idempotency key racing into CreateAcceptedOrderWithOutbox CodeAlreadyExists must NOT release live reservation.
	raceStore := &alreadyExistsOrderStore{memOrderStore: st}
	raceLedger := &trackingLedger{}
	raceCoord := service.NewCoordinator(raceStore, riskWithCash{cash: 10000}, raceLedger, cm, nil)
	racedOrd, code, _, err := raceCoord.SubmitOrder(context.Background(), domain.SubmitInput{
		UserID: "user-1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TimeInForce: domain.TIFDay, Quantity: 2, LimitPriceMinor: 5000, IdempotencyKey: "k-dup-race",
	})
	if err != nil || code != http.StatusCreated || racedOrd.Status != domain.StatusOpen {
		t.Fatalf("expected recovered OPEN order on CodeAlreadyExists race, got status=%s code=%d err=%v", racedOrd.Status, code, err)
	}
	if raceLedger.releaseCalls != 0 {
		t.Fatalf("must not release reservation on duplicate-order race, releaseCalls=%d", raceLedger.releaseCalls)
	}
}

type rejectCancelMatching struct {
	captureMatching
	lastCmdID string
}

func (r *rejectCancelMatching) EnqueueCommand(_ context.Context, req *matchingv1.EnqueueCommandRequest, _ ...grpc.CallOption) (*matchingv1.EnqueueCommandResponse, error) {
	r.lastCmdID = req.GetCommandId()
	return &matchingv1.EnqueueCommandResponse{
		CommandId:       req.GetCommandId(),
		Accepted:        false,
		RejectionReason: "book lock contention",
	}, nil
}

type riskWithCash struct{ cash int64 }

func (r riskWithCash) CheckOrder(_ context.Context, in domain.SubmitInput) (risk.Assessment, error) {
	return risk.Assessment{
		Account:             risk.AccountInfo{ID: "acct-1", UserID: in.UserID, Currency: "INR", Status: "ACTIVE"},
		Instrument:          risk.InstrumentSpec{ID: in.InstrumentID(), ExchangeID: in.ExchangeID, Symbol: in.Symbol, Currency: "INR", TickSizeMinor: 5, LotSize: 1, TradingStatus: "ACTIVE"},
		ReferencePriceMinor: r.cash / max(1, in.Quantity),
		RequiredCashMinor:   r.cash,
	}, nil
}

type failRisk struct{ calls atomic.Int32 }

func (f *failRisk) CheckOrder(_ context.Context, _ domain.SubmitInput) (risk.Assessment, error) {
	f.calls.Add(1)
	return risk.Assessment{}, errors.New("risk should not be called on rejected order retry")
}

func TestSubmitOrderRetryOnRejectedOrderSkipsRiskAndReserve(t *testing.T) {
	st := newMemOrderStore()
	lg := &trackingLedger{}
	cm := &captureMatching{}
	rk := &failRisk{}
	coord := service.NewCoordinator(st, rk, lg, cm, nil)

	in := domain.SubmitInput{
		UserID: "user-1", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Side: domain.SideBuy, OrderType: domain.OrderTypeLimit,
		TimeInForce: domain.TIFDay, Quantity: 2, LimitPriceMinor: 5000, IdempotencyKey: "k-rej-retry",
	}
	ordID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("tickr:order:"+in.UserID+":"+in.IdempotencyKey)).String()
	st.orders[ordID] = domain.Order{
		ID: ordID, UserID: in.UserID, Status: domain.StatusRejected, RejectionReason: "market closed",
	}

	gotOrd, code, _, err := coord.SubmitOrder(context.Background(), in)
	if err == nil || code != http.StatusUnprocessableEntity || gotOrd.Status != domain.StatusRejected {
		t.Fatalf("expected stored REJECTED order error on retry, got ord=%+v code=%d err=%v", gotOrd, code, err)
	}
	if rk.calls.Load() != 0 {
		t.Fatalf("expected risk check to be skipped for already-rejected order, got %d calls", rk.calls.Load())
	}
}
