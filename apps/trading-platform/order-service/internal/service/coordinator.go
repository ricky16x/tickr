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
	pkgauth "tickr/pkg/auth"
	apperrors "tickr/pkg/errors"
	"tickr/pkg/events"
	"tickr/pkg/money"
	commonv1 "tickr/shared/gen/go/common/v1"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	matchingv1 "tickr/shared/gen/go/matching/v1"
	portfoliov1 "tickr/shared/gen/go/portfolio/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// SecuritiesClient isolates securities reservation/release against portfolio-service
// so order-service never mutates positions or security_reservations tables directly.
type SecuritiesClient interface {
	ReserveSecurities(ctx context.Context, idempotencyKey, accountID, userID, instrumentID, orderID string, qty int64) (string, error)
	ReleaseSecurities(ctx context.Context, idempotencyKey, reservationID string, qty int64, expire bool) error
}

// OrderStore defines authoritative order & idempotency persistence needed by Coordinator.
type OrderStore interface {
	BeginIdempotency(ctx context.Context, userID, key, requestHash string) (store.IdempotencyRecord, error)
	CompleteIdempotency(ctx context.Context, userID, key, orderID string, statusCode int, payload any) error
	FailIdempotency(ctx context.Context, userID, key string, statusCode int, errPayload any)
	CreateAcceptedOrderWithOutbox(ctx context.Context, ord domain.Order) error
	ApplyMatchingOutcome(ctx context.Context, orderID, newStatus string, filledQty, remainingQty, avgFillPriceMinor, cumNotionalMinor int64, reason, actor string) (domain.Order, error)
	GetOrder(ctx context.Context, userID, orderID string) (domain.Order, []domain.OrderEvent, error)
	ListOrders(ctx context.Context, f store.ListOrdersFilter) ([]domain.Order, int, error)
	EnqueueOutboxEvent(ctx context.Context, topic, partKey, eventType, aggID, corrID, causID string, payload any) error
	EnqueueReleaseTask(ctx context.Context, task domain.ReleaseTask) (bool, error)
	ClaimPendingReleaseTasks(ctx context.Context, limit int) ([]domain.ReleaseTask, error)
	CompleteReleaseTask(ctx context.Context, orderID string) error
	RescheduleReleaseTask(ctx context.Context, orderID string, nextAttempt time.Time, lastErr string) error
}

// Coordinator ties RiskEngine, OrderStore, LedgerService, PortfolioService, and MatchingService together safely.
type Coordinator struct {
	store      OrderStore
	risk       risk.Checker
	ledger     ledgerv1.LedgerServiceClient
	matching   matchingv1.MatchingServiceClient
	securities SecuritiesClient
	log        *slog.Logger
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

// WithSecurities configures the external portfolio-service securities reservation client.
func (c *Coordinator) WithSecurities(sec SecuritiesClient) *Coordinator {
	c.securities = sec
	return c
}

func detachContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}

func isAppCode(err error, target apperrors.Code) bool {
	var appErr *apperrors.AppError
	return errors.As(err, &appErr) && appErr.Code == target
}

// SubmitOrder validates parameters, enforces idempotency, runs pre-trade risk, reserves funds/shares,
// persists accepted order + outbox, dispatches to matching-engine, and reconciles initial execution state.
func (c *Coordinator) SubmitOrder(ctx context.Context, raw domain.SubmitInput) (domain.Order, int, []byte, error) {
	in := raw.Normalize()
	if strings.TrimSpace(in.CorrelationID) == "" {
		in.CorrelationID = uuid.NewString()
	}
	// The quantity ceiling belongs to the configured risk policy and is enforced by CheckOrder.
	if err := in.ValidateParams(0); err != nil {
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
		failCtx, cancel := detachContext(ctx, 5*time.Second)
		defer cancel()
		c.store.FailIdempotency(failCtx, in.UserID, in.IdempotencyKey, code, map[string]any{"error": err.Error()})
		return domain.Order{}, code, nil, err
	}

	orderID := uuid.NewSHA1(uuid.NameSpaceOID, []byte("tickr:order:"+in.UserID+":"+in.IdempotencyKey)).String()
	attempt := max(1, idem.Attempt)
	reserveIdemKey := fmt.Sprintf("order-reserve:%s:%s:%d", in.UserID, in.IdempotencyKey, attempt)
	secReserveIdemKey := fmt.Sprintf("sec-reserve:%s:%s:%d", in.UserID, in.IdempotencyKey, attempt)

	var ord domain.Order
	if existingOrd, _, gErr := c.store.GetOrder(ctx, in.UserID, orderID); gErr == nil {
		if existingOrd.Status != domain.StatusAccepted {
			if existingOrd.Status != domain.StatusRejected {
				completeCtx, cancel := detachContext(ctx, 5*time.Second)
				_ = c.store.CompleteIdempotency(completeCtx, in.UserID, in.IdempotencyKey, existingOrd.ID, http.StatusCreated, existingOrd)
				cancel()
				return existingOrd, http.StatusCreated, nil, nil
			}
			return failAndReturn(apperrors.New(apperrors.CodeConflict, "idempotency_key order was already rejected"))
		}
		ord = existingOrd
	} else if !isAppCode(gErr, apperrors.CodeNotFound) {
		// A failed lookup is not proof of absence: continuing could reserve funds twice for one order.
		return failAndReturn(apperrors.Wrap(apperrors.CodeUnavailable, "order lookup failed", gErr))
	} else {
		assess, err := c.risk.CheckOrder(ctx, in)
		if err != nil {
			alertCtx, cancel := detachContext(ctx, 5*time.Second)
			alertErr := c.store.EnqueueOutboxEvent(alertCtx, "trading.risk.alerts", in.UserID, "risk.order.rejected", in.UserID, in.CorrelationID, in.IdempotencyKey, map[string]any{
				"user_id":     in.UserID,
				"exchange_id": in.ExchangeID,
				"symbol":      in.Symbol,
				"side":        in.Side,
				"order_type":  in.OrderType,
				"quantity":    in.Quantity,
				"reason":      err.Error(),
				"severity":    "WARNING",
			})
			cancel()
			if alertErr != nil && c.log != nil {
				c.log.Warn("failed persisting risk alert outbox event", "user_id", in.UserID, "error", alertErr)
			}
			return failAndReturn(err)
		}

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
				IdempotencyKey: reserveIdemKey,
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
			if c.securities == nil {
				return failAndReturn(apperrors.New(apperrors.CodeUnavailable, "portfolio service unavailable for securities reservation"))
			}
			secID, sErr := c.securities.ReserveSecurities(ctx, secReserveIdemKey, assess.Account.ID, in.UserID, assess.Instrument.ID, orderID, assess.RequiredQuantity)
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

		ord = domain.Order{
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

		createCtx, createCancel := detachContext(ctx, 5*time.Second)
		createErr := c.store.CreateAcceptedOrderWithOutbox(createCtx, ord)
		createCancel()
		if createErr != nil {
			if isAppCode(createErr, apperrors.CodeAlreadyExists) {
				// Reclaimed idempotency key raced with an in-flight first request that already
				// persisted the order; reload it without releasing the live order's reservation.
				reloadCtx, reloadCancel := detachContext(ctx, 5*time.Second)
				existingOrd, _, gErr := c.store.GetOrder(reloadCtx, in.UserID, orderID)
				reloadCancel()
				if gErr == nil {
					if existingOrd.Status != domain.StatusAccepted {
						if existingOrd.Status != domain.StatusRejected {
							completeCtx, completeCancel := detachContext(ctx, 5*time.Second)
							_ = c.store.CompleteIdempotency(completeCtx, in.UserID, in.IdempotencyKey, existingOrd.ID, http.StatusCreated, existingOrd)
							completeCancel()
							return existingOrd, http.StatusCreated, nil, nil
						}
						return failAndReturn(apperrors.New(apperrors.CodeConflict, "idempotency_key order was already rejected"))
					}
					ord = existingOrd
				} else {
					return failAndReturn(gErr)
				}
			} else {
				c.releaseFullReservation(context.Background(), ord, false)
				return failAndReturn(createErr)
			}
		}
	}

	if c.matching != nil {
		cur := ord.Currency
		var expProto *timestamppb.Timestamp
		if ord.ExpiresAt != nil && !ord.ExpiresAt.IsZero() {
			expProto = timestamppb.New(*ord.ExpiresAt)
		}
		var pxProto, stopProto, maxPriceProto *commonv1.Money
		if ord.LimitPriceMinor != nil && *ord.LimitPriceMinor > 0 {
			pxProto = &commonv1.Money{Currency: cur, MinorUnits: *ord.LimitPriceMinor, Scale: 2}
		}
		if ord.StopPriceMinor != nil && *ord.StopPriceMinor > 0 {
			stopProto = &commonv1.Money{Currency: cur, MinorUnits: *ord.StopPriceMinor, Scale: 2}
		}
		if ord.Side == domain.SideBuy &&
			(ord.OrderType == domain.OrderTypeMarket || ord.OrderType == domain.OrderTypeStopMarket) &&
			ord.ReservedAmountMinor > 0 && ord.Quantity > 0 {
			if capUnit := ord.ReservedAmountMinor / ord.Quantity; capUnit > 0 {
				maxPriceProto = &commonv1.Money{Currency: cur, MinorUnits: capUnit, Scale: 2}
			}
		}

		cmdID := "match-submit:" + orderID
		matchCtx := pkgauth.WithVerifiedUserMetadata(ctx, ord.UserID)
		mResp, mErr := c.matching.EnqueueCommand(matchCtx, &matchingv1.EnqueueCommandRequest{
			CommandId:     cmdID,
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
			MaxPrice:      maxPriceProto,
		})
		if mErr != nil {
			if isAmbiguousMatchError(mErr) {
				lookupCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				lookupResp, lookupErr := c.matching.GetCommandResult(lookupCtx, &matchingv1.GetCommandResultRequest{CommandId: cmdID})
				cancel()
				if lookupErr == nil && lookupResp != nil {
					mResp = lookupResp
					mErr = nil
				} else if status.Code(lookupErr) != codes.NotFound {
					// Outcome unknown or matching unreachable: keep order ACCEPTED and reservation active.
					c.log.Warn("matching outcome ambiguous after RPC error; keeping order ACCEPTED and reservation active",
						"order_id", orderID, "error", mErr, "lookup_error", lookupErr)
					return failAndReturn(mapGRPCError(mErr, "matching outcome unknown"))
				}
			}
			if mErr != nil {
				// Matching rejected before committing: transition cleanly to REJECTED and release reservation.
				rejOrd, rErr := c.store.ApplyMatchingOutcome(context.Background(), orderID, domain.StatusRejected, 0, ord.Quantity, 0, 0, mErr.Error(), "matching-engine")
				if rErr == nil {
					ord = rejOrd
				}
				c.releaseFullReservation(context.Background(), ord, false)
				return failAndReturn(mapGRPCError(mErr, "matching engine unavailable"))
			}
		}

		if mResp.GetOrderStatus() != "" {
			cumNotional := mResp.GetCumulativeNotionalMinor()
			if cumNotional <= 0 {
				for _, tr := range mResp.GetTrades() {
					cumNotional += tr.GetPrice().GetMinorUnits() * tr.GetQuantity()
				}
			}
			persistCtx, persistCancel := detachContext(ctx, 5*time.Second)
			updOrd, uErr := c.store.ApplyMatchingOutcome(
				persistCtx,
				orderID,
				mResp.GetOrderStatus(),
				mResp.GetFilledQuantity(),
				mResp.GetRemainingQuantity(),
				mResp.GetAvgFillPrice().GetMinorUnits(),
				cumNotional,
				mResp.GetRejectionReason(),
				"matching-engine",
			)
			persistCancel()
			if uErr != nil {
				c.log.Error("failed persisting synchronous matching outcome", "order_id", orderID, "error", uErr)
			} else {
				ord = updOrd
			}
		}

		if isReleasableTerminal(ord) {
			c.releaseUnusedAfterTerminal(context.Background(), ord, ord.Status == domain.StatusExpired)
		}
	}

	completeCtx, completeCancel := detachContext(ctx, 5*time.Second)
	_ = c.store.CompleteIdempotency(completeCtx, in.UserID, in.IdempotencyKey, ord.ID, http.StatusCreated, ord)
	completeCancel()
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
	priorStatus := ord.Status
	if ord.Status == domain.StatusOpen || ord.Status == domain.StatusPartiallyFilled {
		pendCtx, pendCancel := detachContext(ctx, 5*time.Second)
		if pend, pErr := c.store.ApplyMatchingOutcome(pendCtx, orderID, domain.StatusPendingCancel, ord.FilledQuantity, ord.RemainingQuantity, ord.AvgFillPriceMinor, 0, "cancel requested", "order-service"); pErr == nil {
			ord = pend
		}
		pendCancel()
	}

	revertPendingCancel := func(cur domain.Order) {
		if cur.Status != domain.StatusPendingCancel ||
			(priorStatus != domain.StatusOpen && priorStatus != domain.StatusPartiallyFilled) {
			return
		}
		revCtx, revCancel := detachContext(ctx, 5*time.Second)
		defer revCancel()
		if _, rErr := c.store.ApplyMatchingOutcome(revCtx, orderID, priorStatus, cur.FilledQuantity, cur.RemainingQuantity, cur.AvgFillPriceMinor, 0, "cancel request failed; reverted to prior status", "order-service"); rErr != nil && c.log != nil {
			c.log.Warn("failed reverting PENDING_CANCEL status", "order_id", orderID, "prior_status", priorStatus, "error", rErr)
		}
	}

	if c.matching != nil {
		cancelCtx := pkgauth.WithVerifiedUserMetadata(ctx, userID)
		mResp, mErr := c.matching.EnqueueCommand(cancelCtx, &matchingv1.EnqueueCommandRequest{
			CommandId:     "match-cancel:" + orderID + ":" + uuid.NewString(),
			OrderId:       orderID,
			ExchangeId:    ord.ExchangeID,
			Symbol:        ord.Symbol,
			CommandType:   matchingv1.CommandType_COMMAND_TYPE_CANCEL,
			UserId:        userID,
			AccountId:     ord.AccountID,
			CorrelationId: correlationID,
		})
		if mErr != nil {
			revertPendingCancel(ord)
			return domain.Order{}, mapGRPCError(mErr, "matching engine cancel failed")
		}
		if !mResp.GetAccepted() {
			// Refresh authoritative order row in case it already FILLED right before cancel arrived!
			latestCtx, latestCancel := detachContext(ctx, 5*time.Second)
			latest, _, _ := c.store.GetOrder(latestCtx, userID, orderID)
			latestCancel()
			if domain.IsTerminal(latest.Status) {
				return domain.Order{}, apperrors.New(apperrors.CodeConflict, fmt.Sprintf("order %s already %s", orderID, latest.Status))
			}
			revertPendingCancel(ord)
			return domain.Order{}, apperrors.New(apperrors.CodeConflict, mResp.GetRejectionReason())
		}
		targetCum := mResp.GetCumulativeNotionalMinor()
		if targetCum <= 0 {
			for _, tr := range mResp.GetTrades() {
				targetCum += tr.GetPrice().GetMinorUnits() * tr.GetQuantity()
			}
		}
		applyCtx, applyCancel := detachContext(ctx, 5*time.Second)
		updOrd, uErr := c.store.ApplyMatchingOutcome(
			applyCtx,
			orderID,
			mResp.GetOrderStatus(),
			mResp.GetFilledQuantity(),
			mResp.GetRemainingQuantity(),
			mResp.GetAvgFillPrice().GetMinorUnits(),
			targetCum,
			"cancelled by user",
			"matching-engine",
		)
		applyCancel()
		if uErr != nil {
			return domain.Order{}, uErr
		}
		ord = updOrd
	} else {
		applyCtx, applyCancel := detachContext(ctx, 5*time.Second)
		updOrd, uErr := c.store.ApplyMatchingOutcome(applyCtx, orderID, domain.StatusCancelled, ord.FilledQuantity, ord.RemainingQuantity, ord.AvgFillPriceMinor, 0, "cancelled by user", "order-service")
		applyCancel()
		if uErr != nil {
			revertPendingCancel(ord)
			return domain.Order{}, uErr
		}
		ord = updOrd
	}

	c.releaseUnusedAfterTerminal(context.Background(), ord, false)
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
		OrderID                 string `json:"order_id"`
		UserID                  string `json:"user_id"`
		Status                  string `json:"status"`
		FilledQuantity          int64  `json:"filled_quantity"`
		RemainingQuantity       int64  `json:"remaining_quantity"`
		AvgFillPriceMinor       int64  `json:"avg_fill_price_minor"`
		CumulativeNotionalMinor int64  `json:"cumulative_notional_minor"`
		Reason                  string `json:"reason"`
	}
	if err := json.Unmarshal(env.Payload, &upd); err != nil || upd.OrderID == "" || upd.Status == "" {
		return nil
	}

	cur, _, err := c.store.GetOrder(ctx, "", upd.OrderID)
	if isAppCode(err, apperrors.CodeNotFound) {
		return nil // unknown or test order not created by this store
	}
	if err != nil {
		return err // transient store failure: let the consumer retry instead of losing the fill
	}
	if cur.Status == upd.Status && cur.FilledQuantity == upd.FilledQuantity {
		if isReleasableTerminal(cur) {
			c.releaseUnusedAfterTerminal(ctx, cur, cur.Status == domain.StatusExpired)
		}
		return nil
	}

	updated, err := c.store.ApplyMatchingOutcome(
		ctx,
		upd.OrderID,
		upd.Status,
		upd.FilledQuantity,
		upd.RemainingQuantity,
		upd.AvgFillPriceMinor,
		upd.CumulativeNotionalMinor,
		upd.Reason,
		"matching-engine-event",
	)
	if err != nil {
		if isAppCode(err, apperrors.CodeConflict) {
			c.log.Warn("dropping out-of-order matching kafka transition", "order_id", upd.OrderID, "status", upd.Status, "error", err)
			return nil
		}
		c.log.Warn("failed applying matching kafka event", "order_id", upd.OrderID, "status", upd.Status, "error", err)
		return err
	}
	if isReleasableTerminal(updated) {
		c.releaseUnusedAfterTerminal(ctx, updated, updated.Status == domain.StatusExpired)
	}
	return nil
}

func isReleasableTerminal(ord domain.Order) bool {
	return ord.Status == domain.StatusCancelled ||
		ord.Status == domain.StatusExpired ||
		ord.Status == domain.StatusRejected ||
		(ord.Status == domain.StatusFilled && ord.Side == domain.SideBuy)
}

func (c *Coordinator) releaseFullReservation(ctx context.Context, ord domain.Order, expire bool) {
	if ord.ReservationID == "" {
		return
	}
	var task domain.ReleaseTask
	switch {
	case ord.Side == domain.SideBuy && ord.ReservedAmountMinor > 0:
		idemKey := "order-release-full:" + ord.ID + ":" + ord.ReservationID
		if expire {
			idemKey = "order-expire:" + ord.ID + ":" + ord.ReservationID
		}
		task = domain.ReleaseTask{
			OrderID:            ord.ID,
			UserID:             ord.UserID,
			AccountID:          ord.AccountID,
			Side:               ord.Side,
			Currency:           ord.Currency,
			ReservationID:      ord.ReservationID,
			CorrelationID:      ord.CorrelationID,
			ReleaseAmountMinor: ord.ReservedAmountMinor,
			Expire:             expire,
			IdempotencyKey:     idemKey,
		}
	case ord.Side == domain.SideSell && ord.Quantity > 0:
		task = domain.ReleaseTask{
			OrderID:            ord.ID,
			UserID:             ord.UserID,
			AccountID:          ord.AccountID,
			Side:               ord.Side,
			Currency:           ord.Currency,
			ReservationID:      ord.ReservationID,
			CorrelationID:      ord.CorrelationID,
			ReleaseAmountMinor: ord.Quantity,
			Expire:             expire,
			IdempotencyKey:     "sec-release-full:" + ord.ID + ":" + ord.ReservationID,
		}
	default:
		return
	}
	c.dispatchReleaseTask(ctx, task)
}

func (c *Coordinator) releaseUnusedAfterTerminal(ctx context.Context, ord domain.Order, expire bool) {
	if ord.ReservationID == "" {
		return
	}
	var task domain.ReleaseTask
	switch {
	case ord.Side == domain.SideBuy && ord.ReservedAmountMinor > 0:
		neededForFilled := min(ord.CumulativeNotionalMinor, ord.ReservedAmountMinor)
		if ord.FilledQuantity == 0 {
			neededForFilled = 0
		}
		releaseAmt := ord.ReservedAmountMinor - neededForFilled
		if releaseAmt <= 0 {
			return
		}
		useExpire := ord.FilledQuantity == 0 && expire
		idemKey := "order-release-unused:" + ord.ID + ":" + ord.ReservationID
		if useExpire {
			idemKey = "order-expire:" + ord.ID + ":" + ord.ReservationID
		}
		task = domain.ReleaseTask{
			OrderID:            ord.ID,
			UserID:             ord.UserID,
			AccountID:          ord.AccountID,
			Side:               ord.Side,
			Currency:           ord.Currency,
			ReservationID:      ord.ReservationID,
			CorrelationID:      ord.CorrelationID,
			ReleaseAmountMinor: releaseAmt,
			Expire:             useExpire,
			IdempotencyKey:     idemKey,
		}
	case ord.Side == domain.SideSell && ord.RemainingQuantity > 0:
		task = domain.ReleaseTask{
			OrderID:            ord.ID,
			UserID:             ord.UserID,
			AccountID:          ord.AccountID,
			Side:               ord.Side,
			Currency:           ord.Currency,
			ReservationID:      ord.ReservationID,
			CorrelationID:      ord.CorrelationID,
			ReleaseAmountMinor: ord.RemainingQuantity,
			Expire:             expire,
			IdempotencyKey:     "sec-release-unused:" + ord.ID + ":" + ord.ReservationID,
		}
	default:
		return
	}
	c.dispatchReleaseTask(ctx, task)
}

func (c *Coordinator) dispatchReleaseTask(ctx context.Context, task domain.ReleaseTask) {
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()

	alreadyDone, enqErr := c.store.EnqueueReleaseTask(releaseCtx, task)
	if enqErr != nil {
		c.log.Warn("failed persisting durable release task", "order_id", task.OrderID, "error", enqErr)
	} else if alreadyDone {
		return
	}

	if err := c.executeReleaseTask(releaseCtx, task); err != nil {
		if c.isReleaseAlreadySettled(releaseCtx, task, err) {
			if enqErr == nil {
				_ = c.store.CompleteReleaseTask(releaseCtx, task.OrderID)
			}
			return
		}
		c.log.Warn("failed executing reservation release; queued for sweeper retry",
			"order_id", task.OrderID, "reservation_id", task.ReservationID, "error", err)
		if enqErr == nil {
			_ = c.store.RescheduleReleaseTask(releaseCtx, task.OrderID, time.Now().Add(2*time.Second), err.Error())
		}
		return
	}
	if enqErr == nil {
		_ = c.store.CompleteReleaseTask(releaseCtx, task.OrderID)
	}
}

func (c *Coordinator) executeReleaseTask(ctx context.Context, task domain.ReleaseTask) error {
	if task.Side == domain.SideBuy {
		if c.ledger == nil {
			return nil
		}
		if task.Expire {
			_, err := c.ledger.ExpireReservation(ctx, &ledgerv1.ExpireReservationRequest{
				IdempotencyKey: task.IdempotencyKey,
				ReservationId:  task.ReservationID,
				CorrelationId:  task.CorrelationID,
			})
			return err
		}
		_, err := c.ledger.ReleaseFunds(ctx, &ledgerv1.ReleaseFundsRequest{
			IdempotencyKey: task.IdempotencyKey,
			ReservationId:  task.ReservationID,
			Amount:         &commonv1.Money{Currency: task.Currency, MinorUnits: task.ReleaseAmountMinor, Scale: 2},
			CorrelationId:  task.CorrelationID,
		})
		return err
	}
	if c.securities == nil {
		return nil
	}
	return c.securities.ReleaseSecurities(ctx, task.IdempotencyKey, task.ReservationID, task.ReleaseAmountMinor, task.Expire)
}

func (c *Coordinator) isReleaseAlreadySettled(ctx context.Context, task domain.ReleaseTask, releaseErr error) bool {
	if task.Side != domain.SideBuy || c.ledger == nil || status.Code(releaseErr) != codes.FailedPrecondition {
		return false
	}
	resp, err := c.ledger.GetReservation(ctx, &ledgerv1.GetReservationRequest{ReservationId: task.ReservationID})
	if err != nil {
		return false
	}
	st := resp.GetStatus()
	return (st == "RELEASED" || st == "EXPIRED" || st == "SETTLED") && resp.GetRemainingAmount().GetMinorUnits() == 0
}

// SweepPendingReleases retries due reservation releases queued by failed/terminal orders.
func (c *Coordinator) SweepPendingReleases(ctx context.Context, limit int) (int, error) {
	tasks, err := c.store.ClaimPendingReleaseTasks(ctx, limit)
	if err != nil {
		return 0, err
	}
	completed := 0
	for _, task := range tasks {
		if err := c.executeReleaseTask(ctx, task); err != nil {
			if c.isReleaseAlreadySettled(ctx, task, err) {
				if cErr := c.store.CompleteReleaseTask(ctx, task.OrderID); cErr == nil {
					completed++
				}
				continue
			}
			c.log.Warn("release sweeper retry failed", "order_id", task.OrderID, "reservation_id", task.ReservationID, "error", err)
			_ = c.store.RescheduleReleaseTask(ctx, task.OrderID, time.Now().Add(5*time.Second), err.Error())
			continue
		}
		if err := c.store.CompleteReleaseTask(ctx, task.OrderID); err != nil {
			c.log.Warn("failed marking release task complete", "order_id", task.OrderID, "error", err)
			continue
		}
		completed++
	}
	return completed, nil
}

// RunReleaseSweeper runs SweepPendingReleases periodically until ctx is cancelled.
func (c *Coordinator) RunReleaseSweeper(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sweepCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			_, err := c.SweepPendingReleases(sweepCtx, 25)
			cancel()
			if err != nil && ctx.Err() == nil {
				c.log.Warn("order release sweeper error", "error", err)
			}
		}
	}
}

func isAmbiguousMatchError(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	switch status.Code(err) {
	case codes.DeadlineExceeded, codes.Unavailable, codes.Canceled, codes.Unknown:
		return true
	default:
		return false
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

// GRPCPortfolioSecurities implements both risk.SecuritiesReader and SecuritiesClient
// via PortfolioService gRPC so order-service never queries/mutates positions directly.
type GRPCPortfolioSecurities struct {
	Client portfoliov1.PortfolioServiceClient
}

// GetAvailableShares queries portfolio-service for total and reserved share quantities.
func (g *GRPCPortfolioSecurities) GetAvailableShares(ctx context.Context, accountID, instrumentID string) (int64, int64, error) {
	resp, err := g.Client.GetAvailableShares(ctx, &portfoliov1.GetAvailableSharesRequest{
		AccountId:    accountID,
		InstrumentId: instrumentID,
	})
	if err != nil {
		return 0, 0, mapGRPCError(err, "failed fetching available securities")
	}
	return resp.GetTotalQuantity(), resp.GetReservedQuantity(), nil
}

// ReserveSecurities reserves unencumbered shares via portfolio-service.
func (g *GRPCPortfolioSecurities) ReserveSecurities(ctx context.Context, idempotencyKey, accountID, userID, instrumentID, orderID string, qty int64) (string, error) {
	resp, err := g.Client.ReserveSecurities(ctx, &portfoliov1.ReserveSecuritiesRequest{
		IdempotencyKey: idempotencyKey,
		AccountId:      accountID,
		UserId:         userID,
		InstrumentId:   instrumentID,
		OrderId:        orderID,
		Quantity:       qty,
	})
	if err != nil {
		return "", mapGRPCError(err, "securities reservation rejected")
	}
	return resp.GetReservationId(), nil
}

// ReleaseSecurities releases unused reserved shares idempotently via portfolio-service.
func (g *GRPCPortfolioSecurities) ReleaseSecurities(ctx context.Context, idempotencyKey, reservationID string, qty int64, expire bool) error {
	if strings.TrimSpace(reservationID) == "" {
		return nil
	}
	if strings.TrimSpace(idempotencyKey) != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, "x-idempotency-key", strings.TrimSpace(idempotencyKey))
	}
	_, err := g.Client.ReleaseSecurities(ctx, &portfoliov1.ReleaseSecuritiesRequest{
		ReservationId: reservationID,
		Quantity:      qty,
		Expire:        expire,
	})
	if err != nil {
		return mapGRPCError(err, "failed releasing securities reservation")
	}
	return nil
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
