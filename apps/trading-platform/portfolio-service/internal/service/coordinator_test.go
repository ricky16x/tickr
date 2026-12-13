package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"tickr/apps/trading-platform/portfolio-service/internal/domain"
	"tickr/apps/trading-platform/portfolio-service/internal/server"
	"tickr/apps/trading-platform/portfolio-service/internal/service"
	"tickr/apps/trading-platform/portfolio-service/internal/store"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/events"
	"tickr/pkg/logger"
	commonv1 "tickr/shared/gen/go/common/v1"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type memPortfolioStore struct {
	mu          sync.Mutex
	settlements map[string]store.SettlementStatusRow
	positions   map[string]domain.Position
	orders      map[string]store.OrderState
	pending     []store.PendingTradeRow
	snapshots   []store.SnapshotRecord
	failedCalls int
}

func newMemStore() *memPortfolioStore {
	return &memPortfolioStore{
		settlements: make(map[string]store.SettlementStatusRow),
		positions:   make(map[string]domain.Position),
		orders:      make(map[string]store.OrderState),
	}
}

func (m *memPortfolioStore) LookupSettlement(_ context.Context, tradeID, side string) (store.SettlementStatusRow, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.settlements[tradeID+":"+side]
	return r, ok, nil
}
func (m *memPortfolioStore) GetAvailableShares(_ context.Context, accountID, instrumentID string) (int64, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.positions[accountID+":"+instrumentID]
	return p.TotalQuantity, p.ReservedQuantity, nil
}
func (m *memPortfolioStore) ReserveSecurities(_ context.Context, _, accountID, _, instrumentID, _ string, qty int64) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pk := accountID + ":" + instrumentID
	p := m.positions[pk]
	if p.TotalQuantity-p.ReservedQuantity < qty {
		return "", errors.New("insufficient unreserved shares")
	}
	p.ReservedQuantity += qty
	m.positions[pk] = p
	return "sec-res-" + accountID, nil
}
func (m *memPortfolioStore) ReleaseSecurities(_ context.Context, _ string, _ int64, _ bool) error {
	return nil
}
func (m *memPortfolioStore) ReleaseSecuritiesWithIdempotency(ctx context.Context, _ string, reservationID string, qty int64, expire bool) error {
	return m.ReleaseSecurities(ctx, reservationID, qty, expire)
}
func (m *memPortfolioStore) IsEventProcessed(_ context.Context, _, _ string) (bool, error) {
	return false, nil
}
func (m *memPortfolioStore) RecordProcessedEvent(_ context.Context, _, _, _, _, _ string) error {
	return nil
}
func (m *memPortfolioStore) FinalizeBuySettlement(_ context.Context, leg store.TradeLeg, lsID, ltID string) (domain.Position, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := leg.TradeID + ":BUY"
	if cur, ok := m.settlements[k]; ok && cur.Status == "SETTLED" {
		return m.positions[leg.AccountID+":"+leg.InstrumentID], nil
	}
	pk := leg.AccountID + ":" + leg.InstrumentID
	pos, ok := m.positions[pk]
	if !ok {
		pos = domain.Position{AccountID: leg.AccountID, UserID: leg.UserID, InstrumentID: leg.InstrumentID, ExchangeID: leg.ExchangeID, Symbol: leg.Symbol, Currency: leg.Currency}
	}
	next, err := domain.ApplyBuyFill(pos, leg.Quantity, leg.PriceMinor)
	if err != nil {
		return domain.Position{}, err
	}
	m.positions[pk] = next
	now := time.Now().UTC()
	m.settlements[k] = store.SettlementStatusRow{TradeID: leg.TradeID, Side: "BUY", Status: "SETTLED", LedgerSettlementID: lsID, LedgerTransactionID: ltID, SettledAt: &now}
	return next, nil
}
func (m *memPortfolioStore) PrepareSellSettlement(_ context.Context, leg store.TradeLeg) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := leg.TradeID + ":SELL"
	if cur, ok := m.settlements[k]; ok {
		if cur.Status == "SETTLED" {
			return true, nil
		}
		if cur.Status == "POSITION_DEBITED" {
			return false, nil
		}
	}
	pk := leg.AccountID + ":" + leg.InstrumentID
	pos := m.positions[pk]
	next, delta, err := domain.ApplySellFill(pos, leg.Quantity, leg.PriceMinor)
	if err != nil {
		return false, err
	}
	m.positions[pk] = next
	m.settlements[k] = store.SettlementStatusRow{TradeID: leg.TradeID, Side: "SELL", Status: "POSITION_DEBITED", RealizedPnLMinor: delta}
	return false, nil
}

func (m *memPortfolioStore) FinalizeSellSettlement(_ context.Context, leg store.TradeLeg, lsID, ltID string) (domain.Position, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := leg.TradeID + ":SELL"
	pk := leg.AccountID + ":" + leg.InstrumentID
	pos := m.positions[pk]
	if cur, ok := m.settlements[k]; ok && cur.Status == "POSITION_DEBITED" {
		now := time.Now().UTC()
		m.settlements[k] = store.SettlementStatusRow{TradeID: leg.TradeID, Side: "SELL", Status: "SETTLED", LedgerSettlementID: lsID, LedgerTransactionID: ltID, RealizedPnLMinor: cur.RealizedPnLMinor, SettledAt: &now}
		return pos, cur.RealizedPnLMinor, nil
	}
	next, delta, err := domain.ApplySellFill(pos, leg.Quantity, leg.PriceMinor)
	if err != nil {
		return domain.Position{}, 0, err
	}
	m.positions[pk] = next
	now := time.Now().UTC()
	m.settlements[k] = store.SettlementStatusRow{TradeID: leg.TradeID, Side: "SELL", Status: "SETTLED", LedgerSettlementID: lsID, LedgerTransactionID: ltID, RealizedPnLMinor: delta, SettledAt: &now}
	return next, delta, nil
}
func (m *memPortfolioStore) MarkSettlementFailed(_ context.Context, leg store.TradeLeg, cause error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failedCalls++
	k := leg.TradeID + ":" + leg.Side
	if cur, ok := m.settlements[k]; ok && (cur.Status == "SETTLED" || cur.Status == "POSITION_DEBITED") {
		cur.LastError = cause.Error()
		m.settlements[k] = cur
		return nil
	}
	m.settlements[k] = store.SettlementStatusRow{TradeID: leg.TradeID, Side: leg.Side, Status: "FAILED", LastError: cause.Error()}
	return nil
}
func (m *memPortfolioStore) LookupOrderState(_ context.Context, orderID string) (store.OrderState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.orders[orderID], nil
}
func (m *memPortfolioStore) ListUserAccounts(_ context.Context, userID, _ string) ([]store.UserAccountInfo, error) {
	return []store.UserAccountInfo{{AccountID: "acct-" + userID, UserID: userID, Currency: "INR"}}, nil
}
func (m *memPortfolioStore) ListPositions(_ context.Context, userID, _ string, includeZero bool) ([]domain.Position, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Position
	for _, p := range m.positions {
		if p.UserID == userID && (includeZero || p.TotalQuantity > 0) {
			out = append(out, p)
		}
	}
	return out, nil
}
func (m *memPortfolioStore) ListUserTrades(_ context.Context, _, _ string, _, _ int) ([]store.TradeView, int, error) {
	return nil, 0, nil
}
func (m *memPortfolioStore) SaveSnapshot(_ context.Context, s domain.AccountSummary, _ []domain.PositionValuation) (store.SnapshotRecord, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	rec := store.SnapshotRecord{AccountID: s.AccountID, Currency: s.Currency, TotalEquityMinor: s.TotalEquityMinor, CapturedAt: time.Now().UTC()}
	m.snapshots = append(m.snapshots, rec)
	return rec, nil
}
func (m *memPortfolioStore) ListSnapshots(_ context.Context, _, _ string, _ int) ([]store.SnapshotRecord, error) {
	return m.snapshots, nil
}
func (m *memPortfolioStore) ListUnsettledTrades(_ context.Context, _ string, _ int) ([]store.PendingTradeRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]store.PendingTradeRow(nil), m.pending...), nil
}
func (m *memPortfolioStore) CheckConsistency(_ context.Context, _ string, repaired int64) (store.ReconciliationReport, error) {
	return store.ReconciliationReport{Status: "CLEAN", RepairedCount: repaired}, nil
}
func (m *memPortfolioStore) RecordDeadLetter(_ context.Context, _, _, _, _, _ string, _ []byte) error {
	return nil
}

type fakeLedgerClient struct {
	mu               sync.Mutex
	failNextSettle   atomic.Bool
	settleCalls      atomic.Int32
	proceedsCalls    atomic.Int32
	releaseCalls     atomic.Int32
	settledByKey     map[string]int64
	remainingReserve int64
	availINR         int64
	acctID           string
}

func (f *fakeLedgerClient) SettleTrade(_ context.Context, in *ledgerv1.SettleTradeRequest, _ ...grpc.CallOption) (*ledgerv1.SettleTradeResponse, error) {
	if f.failNextSettle.Swap(false) {
		return nil, errors.New("simulated ledger outage")
	}
	f.settleCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.settledByKey == nil {
		f.settledByKey = make(map[string]int64)
	}
	if _, seen := f.settledByKey[in.IdempotencyKey]; !seen {
		f.settledByKey[in.IdempotencyKey] = in.SettlementAmount.MinorUnits
		f.remainingReserve -= in.SettlementAmount.MinorUnits
	}
	return &ledgerv1.SettleTradeResponse{
		SettlementId:        "ls-" + in.ReferenceId,
		LedgerTransactionId: "ltx-" + in.ReferenceId,
		SettledAt:           timestamppb.Now(),
		RemainingReserved:   &commonv1.Money{Currency: "INR", MinorUnits: f.remainingReserve, Scale: 2},
	}, nil
}
func (f *fakeLedgerClient) CreditTradeProceeds(_ context.Context, in *ledgerv1.CreditTradeProceedsRequest, _ ...grpc.CallOption) (*ledgerv1.CreditTradeProceedsResponse, error) {
	f.proceedsCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.availINR += in.Proceeds.MinorUnits
	return &ledgerv1.CreditTradeProceedsResponse{
		SettlementId:        "cs-" + in.ReferenceId,
		LedgerTransactionId: "ctx-" + in.ReferenceId,
		SettledAt:           timestamppb.Now(),
		AvailableBalance:    &commonv1.Money{Currency: "INR", MinorUnits: f.availINR, Scale: 2},
	}, nil
}
func (f *fakeLedgerClient) ReleaseFunds(_ context.Context, in *ledgerv1.ReleaseFundsRequest, _ ...grpc.CallOption) (*ledgerv1.ReleaseFundsResponse, error) {
	f.releaseCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.remainingReserve -= in.Amount.MinorUnits
	f.availINR += in.Amount.MinorUnits
	return &ledgerv1.ReleaseFundsResponse{ReservationId: in.ReservationId, Status: "RELEASED"}, nil
}
func (f *fakeLedgerClient) GetReservation(_ context.Context, in *ledgerv1.GetReservationRequest, _ ...grpc.CallOption) (*ledgerv1.GetReservationResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &ledgerv1.GetReservationResponse{
		ReservationId:   in.ReservationId,
		RemainingAmount: &commonv1.Money{Currency: "INR", MinorUnits: f.remainingReserve, Scale: 2},
		SettledAmount:   &commonv1.Money{Currency: "INR", MinorUnits: 95000, Scale: 2},
	}, nil
}
func (f *fakeLedgerClient) ListUserBalances(_ context.Context, in *ledgerv1.ListUserBalancesRequest, _ ...grpc.CallOption) (*ledgerv1.ListUserBalancesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.acctID
	if id == "" {
		id = "acct-" + in.OwnerUserId
	}
	return &ledgerv1.ListUserBalancesResponse{Accounts: []*ledgerv1.GetBalanceResponse{
		{
			AccountId: id,
			Currency:  "INR",
			Available: &commonv1.Money{Currency: "INR", MinorUnits: f.availINR, Scale: 2},
			Reserved:  &commonv1.Money{Currency: "INR", MinorUnits: f.remainingReserve, Scale: 2},
			Total:     &commonv1.Money{Currency: "INR", MinorUnits: f.availINR + f.remainingReserve, Scale: 2},
			Status:    "ACTIVE",
		},
	}}, nil
}
func (f *fakeLedgerClient) Reconcile(_ context.Context, _ *ledgerv1.ReconcileRequest, _ ...grpc.CallOption) (*ledgerv1.ReconcileResponse, error) {
	return &ledgerv1.ReconcileResponse{Status: "CLEAN"}, nil
}

type fakeMarketClient struct{}

func (f *fakeMarketClient) GetQuote(_ context.Context, _ *marketv1.GetQuoteRequest, _ ...grpc.CallOption) (*marketv1.GetQuoteResponse, error) {
	return &marketv1.GetQuoteResponse{
		Quote: &marketv1.Quote{LastPrice: &commonv1.Money{Currency: "INR", MinorUnits: 12000, Scale: 2}},
	}, nil
}

func TestSettlementIdempotencyFailureRetrySurplusReleaseAndHTTPAuth(t *testing.T) {
	st := newMemStore()
	ledger := &fakeLedgerClient{remainingReserve: 100000, availINR: 50000} // BUY LIMIT reserved 1000.00 INR
	coord := service.NewCoordinator(st, ledger, &fakeMarketClient{}, nil, nil, logger.New("port-test", "info", io.Discard))

	st.orders["ord-buy-1"] = store.OrderState{
		OrderID: "ord-buy-1", UserID: "user-a", AccountID: "acct-user-a", Side: "BUY", Currency: "INR",
		Status: "FILLED", Quantity: 10, FilledQuantity: 10, RemainingQuantity: 0,
		ReservationID: "res-1", ReservedAmountMinor: 100000, CumulativeNotionalMinor: 95000,
	}

	tr := service.TradePayload{
		TradeID: "tr-1", InstrumentID: "NSE-SIM:ITC", ExchangeID: "NSE-SIM", Symbol: "ITC", Currency: "INR",
		PriceMinor: 9500, Quantity: 10, BuyOrderID: "ord-buy-1", BuyerUserID: "user-a", BuyerAccountID: "acct-user-a", BuyReservationID: "res-1",
	}

	// 1. Force transient ledger failure: must fail without marking settled
	ledger.failNextSettle.Store(true)
	if err := coord.SettleTradeEvent(context.Background(), tr, "ev-1"); err == nil {
		t.Fatal("expected settlement failure when ledger returned error")
	}
	if st.failedCalls != 1 {
		t.Fatalf("expected failed settlement attempt recorded, got %d", st.failedCalls)
	}

	// 2. Retry succeeds, settles 95000, and releases 5000 price-improvement surplus cleanly
	if err := coord.SettleTradeEvent(context.Background(), tr, "ev-1"); err != nil {
		t.Fatalf("expected retry settlement to succeed: %v", err)
	}
	if ledger.settleCalls.Load() != 1 || ledger.releaseCalls.Load() != 1 || ledger.remainingReserve != 0 || ledger.availINR != 55000 {
		t.Fatalf("unexpected ledger state after settle+surplus release: calls=%d rel=%d rem=%d avail=%d",
			ledger.settleCalls.Load(), ledger.releaseCalls.Load(), ledger.remainingReserve, ledger.availINR)
	}

	// 3. Duplicate delivery of same trade event must NEVER double-settle
	if err := coord.SettleTradeEvent(context.Background(), tr, "ev-1"); err != nil {
		t.Fatalf("duplicate event failed: %v", err)
	}
	if ledger.settleCalls.Load() != 1 {
		t.Fatalf("duplicate trade settled twice! settleCalls=%d", ledger.settleCalls.Load())
	}

	// 4. Verify live market quote updates + HTTP JWT summary serialization
	qEnv, _ := events.NewEnvelope("quote.updated", "v1", "NSE-SIM:ITC", "c1", "", "market-engine", map[string]any{
		"instrument_id": "NSE-SIM:ITC", "price_minor": int64(11000), // payload shape emitted by market-engine
	})
	if err := coord.HandleKafkaEvent(context.Background(), "market.quotes.updated", "NSE-SIM:ITC", qEnv); err != nil {
		t.Fatalf("HandleKafkaEvent quote: %v", err)
	}

	tm, _ := pkgauth.NewTokenManager("test-secret-012345678901234567890123", 15*time.Minute)
	tok, _, _ := tm.IssueAccessToken("user-a", "a@tickr.dev", []string{"USER"})
	h := server.NewHTTPHandler(server.HTTPConfig{Coordinator: coord, Tokens: tm})

	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/v1/portfolio/summary", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 unauthenticated, got %d", unauthRec.Code)
	}

	// Spoofed X-Verified-User-ID without Bearer JWT must be rejected.
	spoofReq := httptest.NewRequest(http.MethodGet, "/api/v1/portfolio/summary", nil)
	spoofReq.Header.Set("X-Verified-User-ID", "user-a")
	spoofRec := httptest.NewRecorder()
	h.ServeHTTP(spoofRec, spoofReq)
	if spoofRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for spoofed X-Verified-User-ID without JWT, got %d", spoofRec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/portfolio/summary", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 summary, got %d body=%s", rec.Code, rec.Body.String())
	}
	var body struct {
		Accounts []struct {
			CashAvailable  string `json:"cash_available"`
			HoldingsMarket string `json:"holdings_market_value"`
			UnrealizedPnL  string `json:"unrealized_pnl"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Accounts) != 1 {
		t.Fatalf("bad summary response: %v body=%s", err, rec.Body.String())
	}
	if body.Accounts[0].CashAvailable != "550.00" || body.Accounts[0].HoldingsMarket != "1100.00" || body.Accounts[0].UnrealizedPnL != "150.00" {
		t.Fatalf("unexpected decimal summary figures: %+v", body.Accounts[0])
	}
}

func TestSellSettlementDebitsPositionBeforeCreditingProceeds(t *testing.T) {
	st := newMemStore()
	ledger := &fakeLedgerClient{availINR: 100000}
	coord := service.NewCoordinator(st, ledger, &fakeMarketClient{}, nil, nil, nil)

	// Missing/insufficient position on SELL leg must fail BEFORE CreditTradeProceeds is called.
	trBad := service.TradePayload{
		TradeID:         "trd-sell-missing",
		InstrumentID:    "NSE-SIM:RELIANCE",
		ExchangeID:      "NSE-SIM",
		Symbol:          "RELIANCE",
		Currency:        "INR",
		PriceMinor:      10000,
		Quantity:        5,
		SellOrderID:     "ord-s1",
		SellerUserID:    "seller-1",
		SellerAccountID: "acct-seller",
	}
	if err := coord.SettleTradeEvent(context.Background(), trBad, "ev-sell-missing"); err == nil {
		t.Fatal("expected SELL settlement to fail when position is missing")
	}
	if ledger.proceedsCalls.Load() != 0 {
		t.Fatalf("CreditTradeProceeds must NOT run when share debit fails, got %d calls", ledger.proceedsCalls.Load())
	}

	// Retry once position is funded, verify position debited only once even across retries.
	st.positions["acct-seller:NSE-SIM:RELIANCE"] = domain.Position{
		AccountID: "acct-seller", UserID: "seller-1", InstrumentID: "NSE-SIM:RELIANCE",
		ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
		TotalQuantity: 5, AvgCostMinor: 9000, TotalCostMinor: 45000,
	}
	if err := coord.SettleTradeEvent(context.Background(), trBad, "ev-sell-ok"); err != nil {
		t.Fatalf("expected SELL settlement to succeed: %v", err)
	}
	if ledger.proceedsCalls.Load() != 1 || st.positions["acct-seller:NSE-SIM:RELIANCE"].TotalQuantity != 0 {
		t.Fatalf("unexpected post-sell state: proceeds=%d qty=%d",
			ledger.proceedsCalls.Load(), st.positions["acct-seller:NSE-SIM:RELIANCE"].TotalQuantity)
	}
}

func TestRecoverPendingSettlementsContinuesAfterError(t *testing.T) {
	st := newMemStore()
	ledger := &fakeLedgerClient{availINR: 100000}
	coord := service.NewCoordinator(st, ledger, &fakeMarketClient{}, nil, nil, nil)

	now := time.Now().UTC()
	st.pending = []store.PendingTradeRow{
		{
			TradeID: "trd-bad-sell", InstrumentID: "NSE-SIM:RELIANCE", ExchangeID: "NSE-SIM", Symbol: "RELIANCE", Currency: "INR",
			PriceMinor: 1000, Quantity: 5, SellOrderID: "ord-s-bad", SellerUserID: "u1", SellerAccountID: "acct-missing", ExecutedAt: now,
		},
		{
			TradeID: "trd-good-buy", InstrumentID: "NSE-SIM:TCS", ExchangeID: "NSE-SIM", Symbol: "TCS", Currency: "INR",
			PriceMinor: 2000, Quantity: 3, BuyOrderID: "ord-b-good", BuyerUserID: "u2", BuyerAccountID: "acct-u2", BuyReservationID: "res-buy-good", ExecutedAt: now,
		},
	}

	repaired, err := coord.RecoverPendingSettlements(context.Background(), "")
	if err == nil {
		t.Fatal("expected error reporting the failed trade during partial recovery")
	}
	if repaired != 1 {
		t.Fatalf("expected 1 repaired trade after skipping first failing trade, got %d", repaired)
	}
	if got := st.positions["acct-u2:NSE-SIM:TCS"].TotalQuantity; got != 3 {
		t.Fatalf("expected second trade position settled to qty=3, got %d", got)
	}
}
