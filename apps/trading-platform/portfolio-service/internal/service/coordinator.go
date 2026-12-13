// Package service implements Phase 7 trade settlement orchestration, portfolio valuation,
// Kafka event consumption, RabbitMQ background task execution, Redis caching, and recovery.
package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/portfolio-service/internal/domain"
	"tickr/apps/trading-platform/portfolio-service/internal/store"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/events"
	"tickr/pkg/money"
	pkgredis "tickr/pkg/redis"
	commonv1 "tickr/shared/gen/go/common/v1"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc"
)

// TradePayload matches the matching-engine TradeRecord emitted onto trading.trades.executed.
type TradePayload struct {
	TradeID           string    `json:"trade_id"`
	InstrumentID      string    `json:"instrument_id"`
	ExchangeID        string    `json:"exchange_id"`
	Symbol            string    `json:"symbol"`
	Currency          string    `json:"currency"`
	MatchSequence     int64     `json:"match_sequence"`
	PriceMinor        int64     `json:"price_minor"`
	Quantity          int64     `json:"quantity"`
	BuyOrderID        string    `json:"buy_order_id"`
	SellOrderID       string    `json:"sell_order_id"`
	BuyerUserID       string    `json:"buyer_user_id"`
	SellerUserID      string    `json:"seller_user_id"`
	BuyerAccountID    string    `json:"buyer_account_id"`
	SellerAccountID   string    `json:"seller_account_id"`
	BuyReservationID  string    `json:"buy_reservation_id"`
	SellReservationID string    `json:"sell_reservation_id"`
	CorrelationID     string    `json:"correlation_id"`
	ExecutedAt        time.Time `json:"executed_at"`
}

// PortfolioStore defines persistent operations needed by Coordinator.
type PortfolioStore interface {
	LookupSettlement(ctx context.Context, tradeID, side string) (store.SettlementStatusRow, bool, error)
	IsEventProcessed(ctx context.Context, group, eventID string) (bool, error)
	RecordProcessedEvent(ctx context.Context, group, eventID, topic, eventType, aggID string) error
	FinalizeBuySettlement(ctx context.Context, leg store.TradeLeg, ledgerSettlementID, ledgerTxID string) (domain.Position, error)
	PrepareSellSettlement(ctx context.Context, leg store.TradeLeg) (bool, error)
	FinalizeSellSettlement(ctx context.Context, leg store.TradeLeg, ledgerSettlementID, ledgerTxID string) (domain.Position, int64, error)
	GetAvailableShares(ctx context.Context, accountID, instrumentID string) (int64, int64, error)
	ReserveSecurities(ctx context.Context, idempotencyKey, accountID, userID, instrumentID, orderID string, qty int64) (string, error)
	ReleaseSecurities(ctx context.Context, reservationID string, qty int64, expire bool) error
	ReleaseSecuritiesWithIdempotency(ctx context.Context, idempotencyKey, reservationID string, qty int64, expire bool) error
	MarkSettlementFailed(ctx context.Context, leg store.TradeLeg, cause error) error
	LookupOrderState(ctx context.Context, orderID string) (store.OrderState, error)
	ListUserAccounts(ctx context.Context, userID, currencyFilter string) ([]store.UserAccountInfo, error)
	ListPositions(ctx context.Context, userID, currency string, includeZero bool) ([]domain.Position, error)
	ListUserTrades(ctx context.Context, userID, instrumentID string, limit, offset int) ([]store.TradeView, int, error)
	SaveSnapshot(ctx context.Context, summary domain.AccountSummary, positions []domain.PositionValuation) (store.SnapshotRecord, error)
	ListSnapshots(ctx context.Context, userID, currency string, limit int) ([]store.SnapshotRecord, error)
	ListUnsettledTrades(ctx context.Context, userID string, limit int) ([]store.PendingTradeRow, error)
	CheckConsistency(ctx context.Context, userID string, repairedCount int64) (store.ReconciliationReport, error)
	RecordDeadLetter(ctx context.Context, transport, sourceName, eventID, aggID, errMsg string, raw []byte) error
}

// LedgerClient captures the LedgerService gRPC operations used by portfolio-service.
type LedgerClient interface {
	SettleTrade(ctx context.Context, in *ledgerv1.SettleTradeRequest, opts ...grpc.CallOption) (*ledgerv1.SettleTradeResponse, error)
	CreditTradeProceeds(ctx context.Context, in *ledgerv1.CreditTradeProceedsRequest, opts ...grpc.CallOption) (*ledgerv1.CreditTradeProceedsResponse, error)
	ReleaseFunds(ctx context.Context, in *ledgerv1.ReleaseFundsRequest, opts ...grpc.CallOption) (*ledgerv1.ReleaseFundsResponse, error)
	GetReservation(ctx context.Context, in *ledgerv1.GetReservationRequest, opts ...grpc.CallOption) (*ledgerv1.GetReservationResponse, error)
	ListUserBalances(ctx context.Context, in *ledgerv1.ListUserBalancesRequest, opts ...grpc.CallOption) (*ledgerv1.ListUserBalancesResponse, error)
	Reconcile(ctx context.Context, in *ledgerv1.ReconcileRequest, opts ...grpc.CallOption) (*ledgerv1.ReconcileResponse, error)
}

// MarketQuoteClient captures MarketDataService quote lookups for mark-to-market valuation.
type MarketQuoteClient interface {
	GetQuote(ctx context.Context, in *marketv1.GetQuoteRequest, opts ...grpc.CallOption) (*marketv1.GetQuoteResponse, error)
}

// TaskPublisher abstracts RabbitMQ durable background task publishing.
type TaskPublisher interface {
	Publish(ctx context.Context, exchange, routingKey string, env events.Envelope) error
}

// Coordinator ties PostgreSQL portfolio persistence, double-entry ledger settlement,
// Kafka event consumption, RabbitMQ background workers, and non-authoritative Redis caching together.
type Coordinator struct {
	store  PortfolioStore
	ledger LedgerClient
	market MarketQuoteClient
	cache  *pkgredis.Client
	tasks  TaskPublisher
	log    *slog.Logger

	priceMu sync.RWMutex
	prices  map[string]int64
}

// NewCoordinator constructs a Coordinator.
func NewCoordinator(
	st PortfolioStore,
	ledger LedgerClient,
	market MarketQuoteClient,
	cache *pkgredis.Client,
	tasks TaskPublisher,
	log *slog.Logger,
) *Coordinator {
	if log == nil {
		log = slog.Default()
	}
	return &Coordinator{
		store:  st,
		ledger: ledger,
		market: market,
		cache:  cache,
		tasks:  tasks,
		log:    log,
		prices: make(map[string]int64),
	}
}

// HandleKafkaEvent routes trading.trades.executed, trading.orders.*, and market.quotes.updated events.
func (c *Coordinator) HandleKafkaEvent(ctx context.Context, topic, _ string, env events.Envelope) error {
	if env.EventID != "" && topic != "market.quotes.updated" {
		if done, err := c.store.IsEventProcessed(ctx, "portfolio-service-settlement-v1", env.EventID); err == nil && done {
			return nil
		}
	}
	switch topic {
	case "market.quotes.updated":
		var q struct {
			ExchangeID     string `json:"exchange_id"`
			Symbol         string `json:"symbol"`
			InstrumentID   string `json:"instrument_id"`
			LastPriceMinor int64  `json:"last_price_minor"`
			PriceMinor     int64  `json:"price_minor"` // field actually emitted by market-engine ticks
		}
		err := json.Unmarshal(env.Payload, &q)
		if q.LastPriceMinor <= 0 {
			q.LastPriceMinor = q.PriceMinor
		}
		if err == nil && q.LastPriceMinor > 0 {
			instID := q.InstrumentID
			if instID == "" && q.ExchangeID != "" && q.Symbol != "" {
				instID = q.ExchangeID + ":" + q.Symbol
			}
			if instID != "" {
				c.setPrice(instID, q.LastPriceMinor)
			}
		}
		return nil

	case "trading.trades.executed":
		var tr TradePayload
		if err := json.Unmarshal(env.Payload, &tr); err != nil {
			return fmt.Errorf("decode trading.trades.executed payload: %w", err)
		}
		if tr.TradeID == "" || tr.Quantity <= 0 || tr.PriceMinor <= 0 {
			return fmt.Errorf("invalid trade execution payload: missing trade_id or positive qty/price")
		}
		return c.SettleTradeEvent(ctx, tr, env.EventID)

	case "trading.orders.updated", "trading.orders.cancelled":
		var upd struct {
			UserID string `json:"user_id"`
			Status string `json:"status"`
		}
		if err := json.Unmarshal(env.Payload, &upd); err == nil && upd.UserID != "" {
			c.invalidateUserCache(ctx, upd.UserID)
		}
		if env.EventID != "" {
			_ = c.store.RecordProcessedEvent(ctx, "portfolio-service-settlement-v1", env.EventID, topic, env.EventType, env.AggregateID)
		}
		return nil

	default:
		return nil
	}
}

// SettleTradeEvent settles user BUY and/or SELL legs of an execution idempotently in ledger + portfolio.
func (c *Coordinator) SettleTradeEvent(ctx context.Context, tr TradePayload, eventID string) error {
	if c.ledger == nil {
		return apperrors.New(apperrors.CodeUnavailable, "ledger client unavailable")
	}

	if tr.Quantity <= 0 || tr.PriceMinor <= 0 {
		return apperrors.New(apperrors.CodeInvalidArgument, "trade quantity and price must be positive")
	}
	notionalMoney, err := money.Money{MinorUnits: tr.PriceMinor, Currency: money.Currency(tr.Currency)}.MulQuantity(tr.Quantity)
	if err != nil {
		return apperrors.New(apperrors.CodeInvalidArgument, "trade notional overflows int64")
	}
	notional := notionalMoney.MinorUnits
	if tr.BuyerUserID != "" {
		resID := tr.BuyReservationID
		var ordState store.OrderState
		if state, err := c.store.LookupOrderState(ctx, tr.BuyOrderID); err == nil {
			ordState = state
			if resID == "" {
				resID = state.ReservationID
			}
		}
		leg := store.TradeLeg{
			TradeID:       tr.TradeID,
			Side:          "BUY",
			OrderID:       tr.BuyOrderID,
			UserID:        tr.BuyerUserID,
			AccountID:     tr.BuyerAccountID,
			InstrumentID:  tr.InstrumentID,
			ExchangeID:    tr.ExchangeID,
			Symbol:        tr.Symbol,
			Currency:      tr.Currency,
			ReservationID: resID,
			Quantity:      tr.Quantity,
			PriceMinor:    tr.PriceMinor,
			NotionalMinor: notional,
			EventID:       eventID,
			CorrelationID: tr.CorrelationID,
			ExecutedAt:    tr.ExecutedAt,
		}
		if err := c.settleBuyLeg(ctx, leg, ordState); err != nil {
			return err
		}
		c.invalidateUserCache(ctx, tr.BuyerUserID)
		c.enqueueBackgroundSnapshot(ctx, tr.BuyerUserID, tr.CorrelationID, tr.TradeID)
	}

	if tr.SellerUserID != "" {
		resID := tr.SellReservationID
		if resID == "" {
			if state, err := c.store.LookupOrderState(ctx, tr.SellOrderID); err == nil {
				resID = state.ReservationID
			}
		}
		leg := store.TradeLeg{
			TradeID:       tr.TradeID,
			Side:          "SELL",
			OrderID:       tr.SellOrderID,
			UserID:        tr.SellerUserID,
			AccountID:     tr.SellerAccountID,
			InstrumentID:  tr.InstrumentID,
			ExchangeID:    tr.ExchangeID,
			Symbol:        tr.Symbol,
			Currency:      tr.Currency,
			ReservationID: resID,
			Quantity:      tr.Quantity,
			PriceMinor:    tr.PriceMinor,
			NotionalMinor: notional,
			EventID:       eventID,
			CorrelationID: tr.CorrelationID,
			ExecutedAt:    tr.ExecutedAt,
		}
		if err := c.settleSellLeg(ctx, leg); err != nil {
			return err
		}
		c.invalidateUserCache(ctx, tr.SellerUserID)
		c.enqueueBackgroundSnapshot(ctx, tr.SellerUserID, tr.CorrelationID, tr.TradeID)
	}

	if eventID != "" {
		if err := c.store.RecordProcessedEvent(ctx, "portfolio-service-settlement-v1", eventID, "trading.trades.executed", "matching.trade.executed", tr.InstrumentID); err != nil {
			return err
		}
	}
	return nil
}

func (c *Coordinator) settleBuyLeg(ctx context.Context, leg store.TradeLeg, ordState store.OrderState) error {
	if existing, ok, err := c.store.LookupSettlement(ctx, leg.TradeID, "BUY"); err != nil {
		return err
	} else if ok && existing.Status == "SETTLED" {
		return nil
	}

	if leg.ReservationID == "" {
		err := apperrors.New(apperrors.CodeConflict, "missing buy fund reservation_id for trade "+leg.TradeID)
		_ = c.store.MarkSettlementFailed(ctx, leg, err)
		return err
	}

	resp, err := c.ledger.SettleTrade(ctx, &ledgerv1.SettleTradeRequest{
		IdempotencyKey:   "settle-buy:" + leg.TradeID,
		ReferenceId:      leg.TradeID,
		ReservationId:    leg.ReservationID,
		SettlementAmount: &commonv1.Money{Currency: leg.Currency, MinorUnits: leg.NotionalMinor, Scale: 2},
		CorrelationId:    leg.CorrelationID,
	})
	if err != nil {
		_ = c.store.MarkSettlementFailed(ctx, leg, err)
		return err
	}

	if _, err := c.store.FinalizeBuySettlement(ctx, leg, resp.GetSettlementId(), resp.GetLedgerTransactionId()); err != nil {
		_ = c.store.MarkSettlementFailed(ctx, leg, err)
		return err
	}

	// Safely release any residual unused BUY reservation once the order has no remaining unfilled shares.
	if ordState.OrderID != "" && ordState.Status == "FILLED" && resp.GetRemainingReserved().GetMinorUnits() > 0 {
		if latest, lErr := c.store.LookupOrderState(ctx, leg.OrderID); lErr == nil && latest.RemainingQuantity == 0 {
			res, gErr := c.ledger.GetReservation(ctx, &ledgerv1.GetReservationRequest{ReservationId: leg.ReservationID})
			if gErr == nil && res.GetRemainingAmount().GetMinorUnits() > 0 && res.GetSettledAmount().GetMinorUnits() >= latest.CumulativeNotionalMinor {
				_, _ = c.ledger.ReleaseFunds(ctx, &ledgerv1.ReleaseFundsRequest{
					IdempotencyKey: "post-settle-release:" + leg.OrderID,
					ReservationId:  leg.ReservationID,
					Amount: &commonv1.Money{
						Currency:   leg.Currency,
						MinorUnits: res.GetRemainingAmount().GetMinorUnits(),
						Scale:      2,
					},
					CorrelationId: leg.CorrelationID,
				})
			}
		}
	}
	return nil
}

func (c *Coordinator) settleSellLeg(ctx context.Context, leg store.TradeLeg) error {
	alreadySettled, err := c.store.PrepareSellSettlement(ctx, leg)
	if err != nil {
		_ = c.store.MarkSettlementFailed(ctx, leg, err)
		return err
	}
	if alreadySettled {
		return nil
	}

	resp, err := c.ledger.CreditTradeProceeds(ctx, &ledgerv1.CreditTradeProceedsRequest{
		IdempotencyKey:   "settle-sell:" + leg.TradeID,
		TradingAccountId: leg.AccountID,
		OwnerUserId:      leg.UserID,
		ReferenceId:      leg.TradeID,
		Proceeds:         &commonv1.Money{Currency: leg.Currency, MinorUnits: leg.NotionalMinor, Scale: 2},
		CorrelationId:    leg.CorrelationID,
	})
	if err != nil {
		_ = c.store.MarkSettlementFailed(ctx, leg, err)
		return err
	}

	if _, _, err := c.store.FinalizeSellSettlement(ctx, leg, resp.GetSettlementId(), resp.GetLedgerTransactionId()); err != nil {
		_ = c.store.MarkSettlementFailed(ctx, leg, err)
		return err
	}
	return nil
}

// GetSummary returns authoritative cash + mark-to-market portfolio valuation per currency for userID.
func (c *Coordinator) GetSummary(ctx context.Context, userID, currencyFilter string) ([]domain.AccountSummary, []domain.PositionValuation, error) {
	if strings.TrimSpace(userID) == "" {
		return nil, nil, apperrors.New(apperrors.CodeInvalidArgument, "user_id is required")
	}

	positions, err := c.store.ListPositions(ctx, userID, currencyFilter, true)
	if err != nil {
		return nil, nil, err
	}
	valuations := c.valuatePositions(ctx, positions)

	balances, err := c.fetchCashBalances(ctx, userID, currencyFilter)
	if err != nil {
		return nil, nil, err
	}

	summaries := make([]domain.AccountSummary, 0, len(balances))
	for _, bal := range balances {
		summaries = append(summaries, domain.ComputeAccountSummary(bal, valuations))
	}

	if c.cache != nil && currencyFilter == "" {
		_ = c.cache.SetJSON(ctx, "tickr:portfolio:summary:"+userID, map[string]any{
			"user_id":    userID,
			"summaries":  summaries,
			"updated_at": time.Now().UTC(),
		}, 30*time.Second)
	}
	return summaries, valuations, nil
}

// ListPositions returns authoritative user holdings valued at live or last known market prices.
func (c *Coordinator) ListPositions(ctx context.Context, userID, currency string, includeZero bool) ([]domain.PositionValuation, error) {
	positions, err := c.store.ListPositions(ctx, userID, currency, includeZero)
	if err != nil {
		return nil, err
	}
	return c.valuatePositions(ctx, positions), nil
}

// ListTrades delegates paginated execution & settlement history lookup.
func (c *Coordinator) ListTrades(ctx context.Context, userID, instrumentID string, limit, offset int) ([]store.TradeView, int, error) {
	return c.store.ListUserTrades(ctx, userID, instrumentID, limit, offset)
}

// GetPerformance returns durable historical valuation snapshots for userID.
func (c *Coordinator) GetPerformance(ctx context.Context, userID, currency string, limit int) ([]store.SnapshotRecord, error) {
	return c.store.ListSnapshots(ctx, userID, currency, limit)
}

// CaptureSnapshots persists portfolio_snapshots for userID (or all active users if userID is "" or "*").
func (c *Coordinator) CaptureSnapshots(ctx context.Context, userID string) (int, error) {
	accounts, err := c.store.ListUserAccounts(ctx, userID, "")
	if err != nil {
		return 0, err
	}
	seenUsers := make(map[string]struct{})
	created := 0
	for _, a := range accounts {
		if _, ok := seenUsers[a.UserID]; ok {
			continue
		}
		seenUsers[a.UserID] = struct{}{}
		summaries, vals, err := c.GetSummary(ctx, a.UserID, "")
		if err != nil {
			return created, err
		}
		for _, s := range summaries {
			curVals := make([]domain.PositionValuation, 0, len(vals))
			for _, v := range vals {
				if v.Currency == string(s.Currency) && v.TotalQuantity > 0 {
					curVals = append(curVals, v)
				}
			}
			if _, err := c.store.SaveSnapshot(ctx, s, curVals); err != nil {
				return created, err
			}
			created++
		}
	}
	return created, nil
}

// RecoverPendingSettlements replays all unsettled persisted trades chronologically (startup or manual recovery).
func (c *Coordinator) RecoverPendingSettlements(ctx context.Context, userID string) (int64, error) {
	pending, err := c.store.ListUnsettledTrades(ctx, userID, 500)
	if err != nil {
		return 0, err
	}
	var repaired, failed int64
	var firstErr error
	for _, t := range pending {
		tr := TradePayload{
			TradeID:           t.TradeID,
			InstrumentID:      t.InstrumentID,
			ExchangeID:        t.ExchangeID,
			Symbol:            t.Symbol,
			Currency:          t.Currency,
			PriceMinor:        t.PriceMinor,
			Quantity:          t.Quantity,
			BuyOrderID:        t.BuyOrderID,
			SellOrderID:       t.SellOrderID,
			BuyerUserID:       t.BuyerUserID,
			SellerUserID:      t.SellerUserID,
			BuyerAccountID:    t.BuyerAccountID,
			SellerAccountID:   t.SellerAccountID,
			BuyReservationID:  t.BuyReservationID,
			SellReservationID: t.SellReservationID,
			CorrelationID:     t.CorrelationID,
			ExecutedAt:        t.ExecutedAt,
		}
		if err := c.SettleTradeEvent(ctx, tr, ""); err != nil {
			failed++
			if firstErr == nil {
				firstErr = err
			}
			if c.log != nil {
				c.log.Warn("failed recovering unsettled trade", "trade_id", t.TradeID, "error", err)
			}
			continue
		}
		repaired++
	}
	if firstErr != nil {
		return repaired, fmt.Errorf("recovered %d trades with %d failures (first: %w)", repaired, failed, firstErr)
	}
	return repaired, nil
}

// ReconcilePortfolio replays unsettled trades if repair=true, verifies consistency across trades/positions/orders,
// and triggers ledger reconciliation.
func (c *Coordinator) ReconcilePortfolio(ctx context.Context, userID string, repair bool) (store.ReconciliationReport, error) {
	var repaired int64
	if repair {
		var err error
		repaired, err = c.RecoverPendingSettlements(ctx, userID)
		if err != nil {
			c.log.Warn("partial recovery during portfolio reconciliation", "user_id", userID, "error", err)
		}
	}
	rep, err := c.store.CheckConsistency(ctx, userID, repaired)
	if err != nil {
		return rep, err
	}
	if c.ledger != nil {
		if lRep, lErr := c.ledger.Reconcile(ctx, &ledgerv1.ReconcileRequest{}); lErr == nil && lRep.GetDiscrepancyCount() > 0 {
			rep.DiscrepancyCount += lRep.GetDiscrepancyCount()
			rep.Status = "DISCREPANCY_FOUND"
			rep.Details = append(rep.Details, fmt.Sprintf("ledger reported %d discrepancies (run %s)", lRep.GetDiscrepancyCount(), lRep.GetRunId()))
		}
	}
	return rep, nil
}

// HandleRabbitTask processes durable background jobs from portfolio.snapshots, system.reconciliation,
// reports.generate, and analytics.backfill queues.
func (c *Coordinator) HandleRabbitTask(ctx context.Context, queue string, env events.Envelope) error {
	switch queue {
	case "portfolio.snapshots":
		var req struct {
			UserID string `json:"user_id"`
		}
		_ = json.Unmarshal(env.Payload, &req)
		_, err := c.CaptureSnapshots(ctx, req.UserID)
		return err

	case "system.reconciliation":
		var req struct {
			UserID string `json:"user_id"`
			Repair bool   `json:"repair"`
		}
		_ = json.Unmarshal(env.Payload, &req)
		rep, err := c.ReconcilePortfolio(ctx, req.UserID, req.Repair)
		if err != nil {
			return err
		}
		c.log.Info("scheduled reconciliation completed", "run_id", rep.RunID, "status", rep.Status, "repaired", rep.RepairedCount, "discrepancies", rep.DiscrepancyCount)
		return nil

	case "reports.generate":
		var req struct {
			UserID   string `json:"user_id"`
			Currency string `json:"currency"`
		}
		if err := json.Unmarshal(env.Payload, &req); err != nil || req.UserID == "" {
			return fmt.Errorf("reports.generate requires user_id")
		}
		_, _, err := c.GetSummary(ctx, req.UserID, req.Currency)
		return err

	case "analytics.backfill":
		_, err := c.CaptureSnapshots(ctx, "")
		return err

	default:
		return nil
	}
}

// RecordDeadLetter delegates dead-letter inspection logging cleanly.
func (c *Coordinator) RecordDeadLetter(ctx context.Context, transport, source, eventID, aggID string, raw []byte, cause error) {
	if c.store == nil || cause == nil {
		return
	}
	_ = c.store.RecordDeadLetter(ctx, transport, source, eventID, aggID, cause.Error(), raw)
}

func (c *Coordinator) fetchCashBalances(ctx context.Context, userID, currencyFilter string) ([]domain.CashBalance, error) {
	if c.ledger == nil {
		return nil, apperrors.New(apperrors.CodeUnavailable, "ledger client unavailable")
	}
	resp, err := c.ledger.ListUserBalances(ctx, &ledgerv1.ListUserBalancesRequest{OwnerUserId: userID})
	if err != nil {
		return nil, err
	}
	out := make([]domain.CashBalance, 0, len(resp.GetAccounts()))
	for _, a := range resp.GetAccounts() {
		if currencyFilter != "" && !strings.EqualFold(a.GetCurrency(), currencyFilter) {
			continue
		}
		out = append(out, domain.CashBalance{
			AccountID:      a.GetAccountId(),
			UserID:         userID,
			Currency:       money.Currency(a.GetCurrency()),
			AvailableMinor: a.GetAvailable().GetMinorUnits(),
			ReservedMinor:  a.GetReserved().GetMinorUnits(),
			TotalMinor:     a.GetTotal().GetMinorUnits(),
			Status:         a.GetStatus(),
		})
	}
	return out, nil
}

func (c *Coordinator) valuatePositions(ctx context.Context, positions []domain.Position) []domain.PositionValuation {
	vals := make([]domain.PositionValuation, 0, len(positions))
	for _, p := range positions {
		px := c.lookupPrice(ctx, p.ExchangeID, p.Symbol, p.InstrumentID)
		vals = append(vals, domain.EvaluatePosition(p, px))
	}
	return vals
}

func (c *Coordinator) lookupPrice(ctx context.Context, exchangeID, symbol, instID string) int64 {
	c.priceMu.RLock()
	px := c.prices[instID]
	c.priceMu.RUnlock()
	if px > 0 {
		return px
	}
	if c.market != nil && symbol != "" {
		resp, err := c.market.GetQuote(ctx, &marketv1.GetQuoteRequest{
			ExchangeId: exchangeID,
			Symbol:     symbol,
		})
		if err == nil && resp.GetQuote() != nil && resp.GetQuote().GetLastPrice().GetMinorUnits() > 0 {
			px = resp.GetQuote().GetLastPrice().GetMinorUnits()
			c.setPrice(instID, px)
			return px
		}
	}
	return 0
}

func (c *Coordinator) setPrice(instID string, priceMinor int64) {
	c.priceMu.Lock()
	c.prices[instID] = priceMinor
	c.priceMu.Unlock()
}

func (c *Coordinator) invalidateUserCache(ctx context.Context, userID string) {
	if c.cache != nil && userID != "" {
		_ = c.cache.Delete(ctx, "tickr:portfolio:summary:"+userID)
	}
}

func (c *Coordinator) enqueueBackgroundSnapshot(ctx context.Context, userID, corrID, causID string) {
	if c.tasks == nil || userID == "" {
		return
	}
	env, err := events.NewEnvelope("portfolio.snapshot.requested", "v1", userID, corrID, causID, "portfolio-service", map[string]string{
		"user_id": userID,
	})
	if err != nil {
		return
	}
	if err := c.tasks.Publish(ctx, "tickr.tasks", "portfolio.snapshots", env); err != nil {
		c.log.Debug("failed enqueueing background portfolio snapshot", "user_id", userID, "event_id", uuid.NewString(), "error", err)
	}
}

// GetAvailableShares returns authoritative holdings and currently reserved share counts for an account/instrument.
func (c *Coordinator) GetAvailableShares(ctx context.Context, accountID, instrumentID string) (int64, int64, error) {
	return c.store.GetAvailableShares(ctx, accountID, instrumentID)
}

// ReserveSecurities reserves unencumbered shares in positions + security_reservations for SELL orders.
func (c *Coordinator) ReserveSecurities(ctx context.Context, idempotencyKey, accountID, userID, instrumentID, orderID string, qty int64) (string, error) {
	return c.store.ReserveSecurities(ctx, idempotencyKey, accountID, userID, instrumentID, orderID, qty)
}

// ReleaseSecurities releases unused reserved shares back to available holdings.
func (c *Coordinator) ReleaseSecurities(ctx context.Context, reservationID string, qty int64, expire bool) error {
	return c.store.ReleaseSecurities(ctx, reservationID, qty, expire)
}

// ReleaseSecuritiesWithIdempotency releases unused reserved shares idempotently when an idempotency key is provided.
func (c *Coordinator) ReleaseSecuritiesWithIdempotency(ctx context.Context, idempotencyKey, reservationID string, qty int64, expire bool) error {
	return c.store.ReleaseSecuritiesWithIdempotency(ctx, idempotencyKey, reservationID, qty, expire)
}
