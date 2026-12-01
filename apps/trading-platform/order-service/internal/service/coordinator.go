// Package service implements order submission orchestration, risk validation,
// fund/securities reservations, idempotency, matching dispatch, and execution sync.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"tickr/apps/trading-platform/order-service/internal/domain"
	"tickr/apps/trading-platform/order-service/internal/risk"
	"tickr/apps/trading-platform/order-service/internal/store"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/events"
	"tickr/pkg/money"
	commonv1 "tickr/shared/gen/go/common/v1"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	matchingv1 "tickr/shared/gen/go/matching/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// OrderStore defines authoritative order & idempotency persistence needed by Coordinator.
type OrderStore interface {
	BeginIdempotency(ctx context.Context, userID, key, requestHash string) (store.IdempotencyRecord, error)
	CompleteIdempotency(ctx context.Context, userID, key, orderID string, statusCode int, payload any) error
	FailIdempotency(ctx context.Context, userID, key string, statusCode int, errPayload any)
	CreateAcceptedOrderWithOutbox(ctx context.Context, ord domain.Order) error
	ApplyMatchingOutcome(ctx context.Context, orderID, newStatus string, filledQty, remainingQty, avgFillPriceMinor, addNotionalMinor int64, reason, actor string) (domain.Order, error)
	ReserveSecurities(ctx context.Context, idempotencyKey, accountID, userID, instrumentID, orderID string, qty int64) (string, error)
	ReleaseSecurities(ctx context.Context, reservationID string, qty int64, expire bool) error
	GetOrder(ctx context.Context, userID, orderID string) (domain.Order, []domain.OrderEvent, error)
	ListOrders(ctx context.Context, f store.ListOrdersFilter) ([]domain.Order, int, error)
	EnqueueOutboxEvent(ctx context.Context, topic, partKey, eventType, aggID, corrID, causID string, payload any) error
}

// Coordinator ties RiskEngine, OrderStore, LedgerService, and MatchingService together safely.
type Coordinator struct {
	store    OrderStore
	risk     risk.Checker
	ledger   ledgerv1.LedgerServiceClient
	matching matchingv1.MatchingServiceClient
	log      *slog.Logger
}

// NewCoordinator constructs a Coordinator.
func NewCoordinator(
	st OrderStore,
	r risk.Checker,
	ledger ledgerv1.LedgerServiceClient,
	matching matchingv1.MatchingServiceClient,
	log *slog.Logger,
) *Coordinator {
	if log == nil {
		log = slog.Default()
	}
	return &Coordinator{store: st, risk: r, ledger: ledger, matching: matching, log: log}
}

// SubmitOrder validates parameters, enforces idempotency, runs pre-trade risk, reserves funds/shares,
// persists accepted order + outbox, dispatches to matching-engine, and reconciles initial execution state.
func (c *Coordinator) SubmitOrder(ctx context.Context, raw domain.SubmitInput) (domain.Order, int, []byte, error) {
	in := raw.Normalize()
	if strings.TrimSpace(in.CorrelationID) == "" {
		in.CorrelationID = uuid.NewString()
	}
	if err := in.ValidateParams(risk.DefaultPolicy().MaxOrderQuantity); err != nil {
		return domain.Order{}, apperrors.HTTPStatusFromError(err), nil, err
	}

	fp := in.Fingerprint()
	idem, err := c.store.BeginIdempotency(ctx, in.UserID, in.IdempotencyKey, fp)
	if err != nil {
		return domain.Order{}, http.StatusInternalServerError, nil, err
	}
	switch idem.State {
	case "CONFLICT":
		return domain.Order{}, http.StatusConflict, nil, apperrors.New(apperrors.CodeConflict, "idempotency_key reused with different order parameters")
	case "IN_PROGRESS":
		return domain.Order{}, http.StatusConflict, nil, apperrors.New(apperrors.CodeConflict, "concurrent request with same idempotency_key is still processing")
	case "COMPLETED":
		return domain.Order{}, idem.ResponseStatus, idem.ResponsePayload, nil
	case "FAILED":
		return domain.Order{}, http.StatusConflict, idem.ResponsePayload, apperrors.New(apperrors.CodeConflict, "idempotency_key previously failed; submit with a new idempotency_key")
	}

	failAndReturn := func(err error) (domain.Order, int, []byte, error) {
		code := apperrors.HTTPStatusFromError(err)
		c.store.FailIdempotency(ctx, in.UserID, in.IdempotencyKey, code, map[string]any{"error": err.Error()})
		return domain.Order{}, code, nil, err
	}

	assess, err := c.risk.CheckOrder(ctx, in)
	if err != nil {
		if alertErr := c.store.EnqueueOutboxEvent(ctx, "trading.risk.alerts", in.UserID, "risk.order.rejected", in.UserID, in.CorrelationID, in.IdempotencyKey, map[string]any{
			"user_id":     in.UserID,
			"exchange_id": in.ExchangeID,
			"symbol":      in.Symbol,
			"side":        in.Side,
			"order_type":  in.OrderType,
			"quantity":    in.Quantity,
			"reason":      err.Error(),
			"severity":    "WARNING",
		}); alertErr != nil && c.log != nil {
			c.log.Warn("failed persisting risk alert outbox event", "user_id", in.UserID, "error", alertErr)
		}
		return failAndReturn(err)
	}

	orderID := uuid.NewString()
	now := time.Now().UTC()
	cur := assess.Instrument.Currency

	var reservationID string
	var reservedAmountMinor int64

	if in.Side == domain.SideBuy {
		if c.ledger == nil {
			return failAndReturn(apperrors.New(apperrors.CodeUnavailable, "ledger service unavailable"))
		}
		var expProto *timestamppb.Timestamp
		if in.ExpiresAt != nil && !in.ExpiresAt.IsZero() {
			expProto = timestamppb.New(*in.ExpiresAt)
		}
		resResp, rErr := c.ledger.ReserveFunds(ctx, &ledgerv1.ReserveFundsRequest{
			IdempotencyKey: "order-reserve:" + orderID,
			AccountId:      assess.Account.ID,
			OwnerUserId:    in.UserID,
			ReferenceId:    orderID,
			Amount:         &commonv1.Money{Currency: cur, MinorUnits: assess.RequiredCashMinor, Scale: 2},
			ExpiresAt:      expProto,
			CorrelationId:  in.CorrelationID,
		})
		if rErr != nil {
			return failAndReturn(mapGRPCError(rErr, "fund reservation rejected"))
		}
		reservationID = resResp.GetReservationId()
		reservedAmountMinor = assess.RequiredCashMinor
	} else {
		secID, sErr := c.store.ReserveSecurities(ctx, "sec-reserve:"+orderID, assess.Account.ID, in.UserID, assess.Instrument.ID, orderID, assess.RequiredQuantity)
		if sErr != nil {
			return failAndReturn(sErr)
		}
		reservationID = secID
	}

	var limPtr, stopPtr *int64
	if in.LimitPriceMinor > 0 {
		v := in.LimitPriceMinor
		limPtr = &v
	}
	if in.StopPriceMinor > 0 {
		v := in.StopPriceMinor
		stopPtr = &v
	}

	ord := domain.Order{
		ID:                  orderID,
		UserID:              in.UserID,
		AccountID:           assess.Account.ID,
		ExchangeID:          assess.Instrument.ExchangeID,
		Symbol:              assess.Instrument.Symbol,
		InstrumentID:        assess.Instrument.ID,
		Side:                in.Side,
		OrderType:           in.OrderType,
		TimeInForce:         in.TimeInForce,
		Currency:            cur,
		Quantity:            in.Quantity,
		FilledQuantity:      0,
		RemainingQuantity:   in.Quantity,
		LimitPriceMinor:     limPtr,
		StopPriceMinor:      stopPtr,
		Status:              domain.StatusAccepted,
		ReservationID:       reservationID,
		ReservedAmountMinor: reservedAmountMinor,
		IdempotencyKey:      in.IdempotencyKey,
		CorrelationID:       in.CorrelationID,
		ExpiresAt:           in.ExpiresAt,
		CreatedAt:           now,
		UpdatedAt:           now,
	}

	if err := c.store.CreateAcceptedOrderWithOutbox(ctx, ord); err != nil {
		c.releaseFullReservation(context.Background(), ord, false)
		return failAndReturn(err)
	}

	if c.matching != nil {
		var expProto *timestamppb.Timestamp
		if in.ExpiresAt != nil && !in.ExpiresAt.IsZero() {
			expProto = timestamppb.New(*in.ExpiresAt)
		}
		var pxProto, stopProto *commonv1.Money
		if in.LimitPriceMinor > 0 {
			pxProto = &commonv1.Money{Currency: cur, MinorUnits: in.LimitPriceMinor, Scale: 2}
		}
		if in.StopPriceMinor > 0 {
			stopProto = &commonv1.Money{Currency: cur, MinorUnits: in.StopPriceMinor, Scale: 2}
		}

		mResp, mErr := c.matching.EnqueueCommand(ctx, &matchingv1.EnqueueCommandRequest{
			CommandId:     "match-submit:" + orderID,
			OrderId:       orderID,
			ExchangeId:    ord.ExchangeID,
			Symbol:        ord.Symbol,
			CommandType:   matchingv1.CommandType_COMMAND_TYPE_SUBMIT,
			Quantity:      ord.Quantity,
			Price:         pxProto,
			UserId:        ord.UserID,
			AccountId:     ord.AccountID,
			Side:          ord.Side,
			OrderType:     ord.OrderType,
			TimeInForce:   ord.TimeInForce,
			StopPrice:     stopProto,
			ReservationId: ord.ReservationID,
			ExpiresAt:     expProto,
			CorrelationId: ord.CorrelationID,
		})
		if mErr != nil {
			// Matching rejected/unavailable before opening: transition cleanly to REJECTED and release reservation.
			rejOrd, rErr := c.store.ApplyMatchingOutcome(context.Background(), orderID, domain.StatusRejected, 0, ord.Quantity, 0, 0, mErr.Error(), "matching-engine")
			if rErr == nil {
				ord = rejOrd
			}
			c.releaseFullReservation(context.Background(), ord, false)
			return failAndReturn(mapGRPCError(mErr, "matching engine unavailable"))
		}

		if mResp.GetOrderStatus() != "" {
			var notionalDelta int64
			for _, tr := range mResp.GetTrades() {
				notionalDelta += tr.GetPrice().GetMinorUnits() * tr.GetQuantity()
			}
			updOrd, uErr := c.store.ApplyMatchingOutcome(
				ctx,
				orderID,
				mResp.GetOrderStatus(),
				mResp.GetFilledQuantity(),
				mResp.GetRemainingQuantity(),
				mResp.GetAvgFillPrice().GetMinorUnits(),
				notionalDelta,
				mResp.GetRejectionReason(),
				"matching-engine",
			)
			if uErr != nil {
				c.log.Error("failed persisting synchronous matching outcome", "order_id", orderID, "error", uErr)
			} else {
				ord = updOrd
			}
		}

		if ord.Status == domain.StatusCancelled || ord.Status == domain.StatusExpired || ord.Status == domain.StatusRejected ||
			(ord.Status == domain.StatusFilled && ord.Side == domain.SideBuy) {
			c.releaseUnusedAfterTerminal(context.Background(), ord, ord.Status == domain.StatusExpired)
		}
	}

	_ = c.store.CompleteIdempotency(ctx, in.UserID, in.IdempotencyKey, ord.ID, http.StatusCreated, ord)
	return ord, http.StatusCreated, nil, nil
}

// CancelOrder cancels an open or partially filled order through matching-engine coordination,
// preserving committed fills and releasing unused reservations.
func (c *Coordinator) CancelOrder(ctx context.Context, userID, orderID, correlationID string) (domain.Order, error) {
	ord, _, err := c.store.GetOrder(ctx, userID, orderID)
	if err != nil {
		return domain.Order{}, err
	}
	if domain.IsTerminal(ord.Status) {
		return domain.Order{}, apperrors.New(apperrors.CodeConflict, fmt.Sprintf("order %s is already terminal (%s)", orderID, ord.Status))
	}

	// Mark PENDING_CANCEL first when resting cleanly so concurrent readers see transition intent.
	if ord.Status == domain.StatusOpen || ord.Status == domain.StatusPartiallyFilled {
		if pend, pErr := c.store.ApplyMatchingOutcome(ctx, orderID, domain.StatusPendingCancel, ord.FilledQuantity, ord.RemainingQuantity, ord.AvgFillPriceMinor, 0, "cancel requested", "order-service"); pErr == nil {
			ord = pend
		}
	}

	if c.matching != nil {
		mResp, mErr := c.matching.EnqueueCommand(ctx, &matchingv1.EnqueueCommandRequest{
			CommandId:     "match-cancel:" + orderID,
			OrderId:       orderID,
			ExchangeId:    ord.ExchangeID,
			Symbol:        ord.Symbol,
			CommandType:   matchingv1.CommandType_COMMAND_TYPE_CANCEL,
			UserId:        userID,
			AccountId:     ord.AccountID,
			CorrelationId: correlationID,
		})
		if mErr != nil {
			return domain.Order{}, mapGRPCError(mErr, "matching engine cancel failed")
		}
		if !mResp.GetAccepted() {
			// Refresh authoritative order row in case it already FILLED right before cancel arrived!
			latest, _, _ := c.store.GetOrder(ctx, userID, orderID)
			if domain.IsTerminal(latest.Status) {
				return domain.Order{}, apperrors.New(apperrors.CodeConflict, fmt.Sprintf("order %s already %s", orderID, latest.Status))
			}
			return domain.Order{}, apperrors.New(apperrors.CodeConflict, mResp.GetRejectionReason())
		}
		ord, err = c.store.ApplyMatchingOutcome(
			ctx,
			orderID,
			mResp.GetOrderStatus(),
			mResp.GetFilledQuantity(),
			mResp.GetRemainingQuantity(),
			mResp.GetAvgFillPrice().GetMinorUnits(),
			0,
			"cancelled by user",
			"matching-engine",
		)
		if err != nil {
			return domain.Order{}, err
		}
	} else {
		ord, err = c.store.ApplyMatchingOutcome(ctx, orderID, domain.StatusCancelled, ord.FilledQuantity, ord.RemainingQuantity, ord.AvgFillPriceMinor, 0, "cancelled by user", "order-service")
		if err != nil {
			return domain.Order{}, err
		}
	}

	c.releaseUnusedAfterTerminal(ctx, ord, false)
	return ord, nil
}

// GetOrder retrieves a user-scoped order and event timeline.
func (c *Coordinator) GetOrder(ctx context.Context, userID, orderID string) (domain.Order, []domain.OrderEvent, error) {
	return c.store.GetOrder(ctx, userID, orderID)
}

// ListOrders lists paginated user-scoped orders.
func (c *Coordinator) ListOrders(ctx context.Context, f store.ListOrdersFilter) ([]domain.Order, int, error) {
	return c.store.ListOrders(ctx, f)
}

// HandleMatchingKafkaEvent consumes matching-engine order updates (passive fills, stop triggers, expirations)
// and synchronizes authoritative order rows & unused reservation releases idempotently.
func (c *Coordinator) HandleMatchingKafkaEvent(ctx context.Context, topic, _ string, env events.Envelope) error {
	if topic != "trading.orders.updated" && topic != "trading.orders.cancelled" {
		return nil
	}
	if env.ProducerID != "matching-engine" {
		return nil
	}
	var upd struct {
		OrderID           string `json:"order_id"`
		UserID            string `json:"user_id"`
		Status            string `json:"status"`
		FilledQuantity    int64  `json:"filled_quantity"`
		RemainingQuantity int64  `json:"remaining_quantity"`
		AvgFillPriceMinor int64  `json:"avg_fill_price_minor"`
		Reason            string `json:"reason"`
	}
	if err := json.Unmarshal(env.Payload, &upd); err != nil || upd.OrderID == "" || upd.Status == "" {
		return nil
	}

	cur, _, err := c.store.GetOrder(ctx, "", upd.OrderID)
	if err != nil {
		return nil // unknown or test order not created by this store
	}
	if cur.Status == upd.Status && cur.FilledQuantity == upd.FilledQuantity {
		return nil
	}

	addNotional := int64(0)
	if upd.FilledQuantity > cur.FilledQuantity && upd.AvgFillPriceMinor > 0 {
		targetCum := upd.FilledQuantity * upd.AvgFillPriceMinor
		if targetCum > cur.CumulativeNotionalMinor {
			addNotional = targetCum - cur.CumulativeNotionalMinor
		}
	}

	updated, err := c.store.ApplyMatchingOutcome(
		ctx,
		upd.OrderID,
		upd.Status,
		upd.FilledQuantity,
		upd.RemainingQuantity,
		upd.AvgFillPriceMinor,
		addNotional,
		upd.Reason,
		"matching-engine-event",
	)
	if err != nil {
		c.log.Warn("failed applying matching kafka event", "order_id", upd.OrderID, "status", upd.Status, "error", err)
		return err
	}
	if updated.Status == domain.StatusCancelled || updated.Status == domain.StatusExpired ||
		(updated.Status == domain.StatusFilled && updated.Side == domain.SideBuy) {
		c.releaseUnusedAfterTerminal(ctx, updated, updated.Status == domain.StatusExpired)
	}
	return nil
}

func (c *Coordinator) releaseFullReservation(ctx context.Context, ord domain.Order, expire bool) {
	if ord.ReservationID == "" {
		return
	}
	if ord.Side == domain.SideBuy && c.ledger != nil && ord.ReservedAmountMinor > 0 {
		if expire {
			_, _ = c.ledger.ExpireReservation(ctx, &ledgerv1.ExpireReservationRequest{
				IdempotencyKey: "order-expire:" + ord.ID,
				ReservationId:  ord.ReservationID,
				CorrelationId:  ord.CorrelationID,
			})
			return
		}
		_, _ = c.ledger.ReleaseFunds(ctx, &ledgerv1.ReleaseFundsRequest{
			IdempotencyKey: "order-release-full:" + ord.ID,
			ReservationId:  ord.ReservationID,
			Amount:         &commonv1.Money{Currency: ord.Currency, MinorUnits: ord.ReservedAmountMinor, Scale: 2},
			CorrelationId:  ord.CorrelationID,
		})
	} else if ord.Side == domain.SideSell {
		_ = c.store.ReleaseSecurities(ctx, ord.ReservationID, ord.Quantity, expire)
	}
}

func (c *Coordinator) releaseUnusedAfterTerminal(ctx context.Context, ord domain.Order, expire bool) {
	if ord.ReservationID == "" {
		return
	}
	if ord.Side == domain.SideBuy && c.ledger != nil && ord.ReservedAmountMinor > 0 {
		neededForFilled := min(ord.CumulativeNotionalMinor, ord.ReservedAmountMinor)
		if ord.FilledQuantity == 0 {
			neededForFilled = 0
		}
		releaseAmt := ord.ReservedAmountMinor - neededForFilled
		if releaseAmt <= 0 {
			return
		}
		if ord.FilledQuantity == 0 && expire {
			_, _ = c.ledger.ExpireReservation(ctx, &ledgerv1.ExpireReservationRequest{
				IdempotencyKey: "order-expire:" + ord.ID,
				ReservationId:  ord.ReservationID,
				CorrelationId:  ord.CorrelationID,
			})
			return
		}
		_, err := c.ledger.ReleaseFunds(ctx, &ledgerv1.ReleaseFundsRequest{
			IdempotencyKey: "order-release-unused:" + ord.ID,
			ReservationId:  ord.ReservationID,
			Amount:         &commonv1.Money{Currency: ord.Currency, MinorUnits: releaseAmt, Scale: 2},
			CorrelationId:  ord.CorrelationID,
		})
		if err != nil {
			c.log.Warn("failed releasing unused buy reservation", "order_id", ord.ID, "reservation_id", ord.ReservationID, "error", err)
		}
	} else if ord.Side == domain.SideSell && ord.RemainingQuantity > 0 {
		if err := c.store.ReleaseSecurities(ctx, ord.ReservationID, ord.RemainingQuantity, expire); err != nil {
			c.log.Warn("failed releasing unused sell securities reservation", "order_id", ord.ID, "error", err)
		}
	}
}

// Adapter implementations wrapping existing Phase 2/3/4 gRPC clients cleanly for risk.Engine.

// GRPCMarketReader implements risk.MarketReader backed by market-data-api MarketDataServiceClient.
type GRPCMarketReader struct {
	Client marketv1.MarketDataServiceClient
}

// GetInstrumentAndSession fetches instrument spec and current market session state.
func (g *GRPCMarketReader) GetInstrumentAndSession(ctx context.Context, exchangeID, symbol string) (risk.InstrumentSpec, string, error) {
	instResp, err := g.Client.GetInstrument(ctx, &marketv1.GetInstrumentRequest{
		ExchangeId: exchangeID,
		Symbol:     symbol,
	})
	if err != nil {
		return risk.InstrumentSpec{}, "", mapGRPCError(err, "instrument not found")
	}
	inst := instResp.GetInstrument()

	sessState := "UNKNOWN"
	sessResp, sErr := g.Client.GetSessions(ctx, &marketv1.GetSessionsRequest{ExchangeId: exchangeID})
	if sErr == nil {
		for _, s := range sessResp.GetSessions() {
			if strings.EqualFold(s.GetExchangeId(), exchangeID) {
				sessState = s.GetState()
				break
			}
		}
	}

	return risk.InstrumentSpec{
		ID:             inst.GetId(),
		ExchangeID:     inst.GetExchangeId(),
		Symbol:         inst.GetSymbol(),
		Currency:       inst.GetCurrency(),
		TickSizeMinor:  inst.GetTickSizeMinor(),
		LotSize:        inst.GetLotSize(),
		BasePriceMinor: inst.GetBasePrice().GetMinorUnits(),
		TradingStatus:  inst.GetTradingStatus(),
	}, sessState, nil
}

// GetReferencePrice retrieves last traded price and best bid/ask from MarketDataService.
func (g *GRPCMarketReader) GetReferencePrice(ctx context.Context, exchangeID, symbol string) (int64, int64, int64, error) {
	qResp, err := g.Client.GetQuote(ctx, &marketv1.GetQuoteRequest{ExchangeId: exchangeID, Symbol: symbol})
	if err == nil && qResp.GetQuote() != nil {
		q := qResp.GetQuote()
		return q.GetLastPrice().GetMinorUnits(), q.GetAskPrice().GetMinorUnits(), q.GetBidPrice().GetMinorUnits(), nil
	}
	obResp, obErr := g.Client.GetOrderBook(ctx, &marketv1.GetOrderBookRequest{ExchangeId: exchangeID, Symbol: symbol, Depth: 1})
	if obErr == nil {
		var ask, bid int64
		if len(obResp.GetAsks()) > 0 {
			ask = obResp.GetAsks()[0].GetPrice().GetMinorUnits()
		}
		if len(obResp.GetBids()) > 0 {
			bid = obResp.GetBids()[0].GetPrice().GetMinorUnits()
		}
		if ask > 0 || bid > 0 {
			mid := ask
			if ask > 0 && bid > 0 {
				mid = (ask + bid) / 2
			} else if bid > 0 {
				mid = bid
			}
			return mid, ask, bid, nil
		}
	}
	return 0, 0, 0, nil
}

// GRPCLedgerReader implements risk.BuyingPowerReader backed by LedgerServiceClient.
type GRPCLedgerReader struct {
	Client ledgerv1.LedgerServiceClient
}

// GetAvailableCashMinor reads authoritative available cash for accountID owned by userID.
func (g *GRPCLedgerReader) GetAvailableCashMinor(ctx context.Context, accountID, userID string, currency money.Currency) (int64, error) {
	resp, err := g.Client.GetBalance(ctx, &ledgerv1.GetBalanceRequest{
		AccountId:   accountID,
		OwnerUserId: userID,
		Currency:    string(currency),
	})
	if err != nil {
		return 0, mapGRPCError(err, "failed fetching ledger balance")
	}
	return resp.GetAvailable().GetMinorUnits(), nil
}

func mapGRPCError(err error, fallbackMsg string) error {
	if err == nil {
		return nil
	}
	var appErr *apperrors.AppError
	if errors.As(err, &appErr) {
		return err
	}
	st, ok := status.FromError(err)
	if !ok {
		return apperrors.Wrap(apperrors.CodeUnavailable, fallbackMsg, err)
	}
	switch st.Code() {
	case codes.InvalidArgument:
		return apperrors.New(apperrors.CodeInvalidArgument, st.Message())
	case codes.NotFound:
		return apperrors.New(apperrors.CodeNotFound, st.Message())
	case codes.AlreadyExists:
		return apperrors.New(apperrors.CodeAlreadyExists, st.Message())
	case codes.FailedPrecondition:
		return apperrors.New(apperrors.CodeConflict, st.Message())
	case codes.Unauthenticated:
		return apperrors.New(apperrors.CodeUnauthorized, st.Message())
	case codes.PermissionDenied:
		return apperrors.New(apperrors.CodeForbidden, st.Message())
	default:
		return apperrors.New(apperrors.CodeUnavailable, fmt.Sprintf("%s: %s", fallbackMsg, st.Message()))
	}
}
