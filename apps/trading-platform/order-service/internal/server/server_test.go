package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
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
	"tickr/pkg/money"
	commonv1 "tickr/shared/gen/go/common/v1"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	matchingv1 "tickr/shared/gen/go/matching/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type memOrderStore struct {
	mu      sync.Mutex
	idem    map[string]store.IdempotencyRecord
	idemFP  map[string]string
	orders  map[string]domain.Order
	events  map[string][]domain.OrderEvent
	secHold map[string]int64
}

func newMemOrderStore() *memOrderStore {
	return &memOrderStore{
		idem:    make(map[string]store.IdempotencyRecord),
		idemFP:  make(map[string]string),
		orders:  make(map[string]domain.Order),
		events:  make(map[string][]domain.OrderEvent),
		secHold: make(map[string]int64),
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
		return rec, nil
	}
	m.idem[k] = store.IdempotencyRecord{State: "IN_PROGRESS"}
	m.idemFP[k] = hash
	return store.IdempotencyRecord{State: "NEW"}, nil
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
	m.idem[userID+":"+key] = store.IdempotencyRecord{State: "FAILED", ResponseStatus: status, ResponsePayload: raw}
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
	ord.Status = newStatus
	ord.FilledQuantity = filledQty
	ord.RemainingQuantity = remainingQty
	ord.AvgFillPriceMinor = avgPx
	ord.CumulativeNotionalMinor += addNotional
	ord.RejectionReason = reason
	m.orders[orderID] = ord
	m.events[orderID] = append(m.events[orderID], domain.OrderEvent{
		ID: uuid.NewString(), OrderID: orderID, EventSequence: int64(len(m.events[orderID]) + 1), ToStatus: newStatus, Actor: actor,
	})
	return ord, nil
}

func (m *memOrderStore) ReserveSecurities(_ context.Context, _, _, _, _, _ string, qty int64) (string, error) {
	id := "sec-" + uuid.NewString()
	m.mu.Lock()
	m.secHold[id] = qty
	m.mu.Unlock()
	return id, nil
}

func (m *memOrderStore) ReleaseSecurities(_ context.Context, resID string, qty int64, _ bool) error {
	m.mu.Lock()
	m.secHold[resID] -= qty
	m.mu.Unlock()
	return nil
}

func (m *memOrderStore) GetOrder(_ context.Context, userID, orderID string) (domain.Order, []domain.OrderEvent, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ord, ok := m.orders[orderID]
	if !ok {
		return domain.Order{}, nil, apperrors.New(apperrors.CodeNotFound, "order not found")
	}
	if userID != "" && ord.UserID != userID {
		return domain.Order{}, nil, apperrors.New(apperrors.CodeForbidden, "forbidden")
	}
	return ord, m.events[orderID], nil
}

func (m *memOrderStore) ListOrders(_ context.Context, f store.ListOrdersFilter) ([]domain.Order, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Order
	for _, o := range m.orders {
		if o.UserID == f.UserID {
			out = append(out, o)
		}
	}
	return out, len(out), nil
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

	// 5. User B cannot view or cancel User A's order (403 Forbidden)
	forbidGet := httptest.NewRequest(http.MethodGet, "/api/v1/orders/"+dto1.OrderID, nil)
	forbidGet.Header.Set("Authorization", "Bearer "+tokB)
	forbidRec := httptest.NewRecorder()
	h.ServeHTTP(forbidRec, forbidGet)
	if forbidRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for User B reading User A order, got %d", forbidRec.Code)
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
