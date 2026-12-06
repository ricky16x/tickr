// Package orderbook implements a deterministic, zero-IO price-time priority limit order book
// supporting separate user FIFO price levels and synthetic liquidity levels.
package orderbook

import (
	"container/list"
	"fmt"
	"slices"
	"time"
)

const (
	SideBuy  = "BUY"
	SideSell = "SELL"

	OrderTypeMarket     = "MARKET"
	OrderTypeLimit      = "LIMIT"
	OrderTypeStopMarket = "STOP_MARKET"
	OrderTypeStopLimit  = "STOP_LIMIT"

	TIFDay = "DAY"
	TIFGTC = "GTC"
	TIFIOC = "IOC"
)

// RestingOrder represents an active resting limit order or triggered order in the book.
type RestingOrder struct {
	OrderID            string     `json:"order_id"`
	UserID             string     `json:"user_id"`
	AccountID          string     `json:"account_id"`
	InstrumentID       string     `json:"instrument_id"`
	ExchangeID         string     `json:"exchange_id"`
	Symbol             string     `json:"symbol"`
	Currency           string     `json:"currency"`
	Side               string     `json:"side"`
	OrderType          string     `json:"order_type"`
	TimeInForce        string     `json:"time_in_force"`
	PriceMinor         int64      `json:"price_minor"`
	StopPriceMinor     int64      `json:"stop_price_minor,omitempty"`
	MaxPriceMinor      int64      `json:"max_price_minor,omitempty"`
	OriginalQuantity   int64      `json:"original_quantity"`
	FilledQuantity     int64      `json:"filled_quantity"`
	RemainingQuantity  int64      `json:"remaining_quantity"`
	CumulativeNotional int64      `json:"cumulative_notional"`
	SequenceNumber     int64      `json:"sequence_number"`
	ReservationID      string     `json:"reservation_id,omitempty"`
	CorrelationID      string     `json:"correlation_id,omitempty"`
	ExpiresAt          *time.Time `json:"expires_at,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
}

// SyntheticLevel represents an aggregated synthetic market-maker price level.
type SyntheticLevel struct {
	PriceMinor int64 `json:"price_minor"`
	Quantity   int64 `json:"quantity"`
}

// DepthLevel summarizes aggregated user + synthetic liquidity at one price level.
type DepthLevel struct {
	PriceMinor        int64 `json:"price_minor"`
	UserQuantity      int64 `json:"user_quantity"`
	SyntheticQuantity int64 `json:"synthetic_quantity"`
	TotalQuantity     int64 `json:"total_quantity"`
	OrderCount        int   `json:"order_count"`
}

// DepthSnapshot captures visible top-of-book depth for queries.
type DepthSnapshot struct {
	InstrumentID string       `json:"instrument_id"`
	Bids         []DepthLevel `json:"bids"`
	Asks         []DepthLevel `json:"asks"`
}

// BookSnapshot captures serializable state for deterministic persistence and recovery.
type BookSnapshot struct {
	InstrumentID string           `json:"instrument_id"`
	Bids         []RestingOrder   `json:"bids"`
	Asks         []RestingOrder   `json:"asks"`
	SynBids      []SyntheticLevel `json:"syn_bids"`
	SynAsks      []SyntheticLevel `json:"syn_asks"`
}

type priceLevel struct {
	priceMinor int64
	orders     *list.List
	totalQty   int64
}

type orderRef struct {
	side  string
	level *priceLevel
	elem  *list.Element
}

// OpposingSource identifies the next best liquidity counter-party in the book.
type OpposingSource struct {
	PriceMinor    int64
	AvailableQty  int64
	IsSynthetic   bool
	RestingOrder  *RestingOrder
	SyntheticSlot int
}

// Book maintains price-time priority FIFO queues for bids and asks of one instrument,
// along with isolated synthetic bid/ask liquidity levels.
type Book struct {
	instrumentID string
	bidPrices    []int64 // descending
	askPrices    []int64 // ascending
	bids         map[int64]*priceLevel
	asks         map[int64]*priceLevel
	index        map[string]orderRef
	synBids      []SyntheticLevel // descending
	synAsks      []SyntheticLevel // ascending
	undo         *BookUndo
}

type bookOpKind uint8

const (
	opBookInsert bookOpKind = iota + 1
	opBookRestoreRemoved
	opBookMutate
)

type bookOp struct {
	kind        bookOpKind
	orderID     string
	orderCopy   RestingOrder
	nextOrderID string
}

// BookUndo captures minimal incremental mutations from a single command so rollback runs in O(touched orders).
type BookUndo struct {
	ops         []bookOp
	synSaved    bool
	origSynBids []SyntheticLevel
	origSynAsks []SyntheticLevel
}

// BeginUndo enables incremental mutation recording on the book and returns the undo journal.
func (b *Book) BeginUndo() *BookUndo {
	u := &BookUndo{}
	b.undo = u
	return u
}

// EndUndo detaches active undo recording from the book.
func (b *Book) EndUndo() {
	b.undo = nil
}

// Rollback reverts all book mutations recorded in u in reverse chronological order.
func (b *Book) Rollback(u *BookUndo) {
	b.undo = nil
	if u == nil {
		return
	}
	if u.synSaved {
		b.synBids = u.origSynBids
		b.synAsks = u.origSynAsks
	}
	for i := len(u.ops) - 1; i >= 0; i-- {
		op := u.ops[i]
		switch op.kind {
		case opBookInsert:
			_, _ = b.cancelDirect(op.orderID)
		case opBookMutate:
			ref, ok := b.index[op.orderCopy.OrderID]
			if !ok {
				continue
			}
			ord := ref.elem.Value.(*RestingOrder)
			delta := op.orderCopy.RemainingQuantity - ord.RemainingQuantity
			*ord = op.orderCopy
			ref.level.totalQty += delta
		case opBookRestoreRemoved:
			cp := op.orderCopy
			b.restoreRemovedOrder(&cp, op.nextOrderID)
		}
	}
}

// NewBook creates an empty order book for instrumentID.
func NewBook(instrumentID string) *Book {
	return &Book{
		instrumentID: instrumentID,
		bids:         make(map[int64]*priceLevel),
		asks:         make(map[int64]*priceLevel),
		index:        make(map[string]orderRef),
	}
}

// Insert adds a resting order at the back of its price-level FIFO queue.
func (b *Book) Insert(order *RestingOrder) error {
	if order == nil || order.OrderID == "" {
		return fmt.Errorf("order ID is required")
	}
	if order.PriceMinor <= 0 || order.RemainingQuantity <= 0 {
		return fmt.Errorf("resting order requires positive price and remaining quantity")
	}
	if _, exists := b.index[order.OrderID]; exists {
		return fmt.Errorf("duplicate resting order %s", order.OrderID)
	}

	levels, pricesPtr := b.sideMaps(order.Side)
	if levels == nil {
		return fmt.Errorf("unsupported order side %q", order.Side)
	}
	lvl, ok := levels[order.PriceMinor]
	if !ok {
		lvl = &priceLevel{priceMinor: order.PriceMinor, orders: list.New()}
		levels[order.PriceMinor] = lvl
		*pricesPtr = insertSortedPrice(*pricesPtr, order.PriceMinor, order.Side == SideBuy)
	}
	elem := lvl.orders.PushBack(order)
	lvl.totalQty += order.RemainingQuantity
	b.index[order.OrderID] = orderRef{side: order.Side, level: lvl, elem: elem}
	if b.undo != nil {
		b.undo.ops = append(b.undo.ops, bookOp{kind: opBookInsert, orderID: order.OrderID})
	}
	return nil
}

// Lookup returns a resting order by ID without mutating the book.
func (b *Book) Lookup(orderID string) (*RestingOrder, bool) {
	ref, ok := b.index[orderID]
	if !ok {
		return nil, false
	}
	return ref.elem.Value.(*RestingOrder), true
}

// Cancel removes a resting order by ID, cleaning up empty price levels immediately.
func (b *Book) Cancel(orderID string) (*RestingOrder, bool) {
	ref, ok := b.index[orderID]
	if !ok {
		return nil, false
	}
	ord := ref.elem.Value.(*RestingOrder)
	if b.undo != nil {
		var nextID string
		if nxt := ref.elem.Next(); nxt != nil {
			nextID = nxt.Value.(*RestingOrder).OrderID
		}
		b.undo.ops = append(b.undo.ops, bookOp{
			kind:        opBookRestoreRemoved,
			orderCopy:   *ord,
			nextOrderID: nextID,
		})
	}
	return b.cancelDirect(orderID)
}

func (b *Book) cancelDirect(orderID string) (*RestingOrder, bool) {
	ref, ok := b.index[orderID]
	if !ok {
		return nil, false
	}
	ord := ref.elem.Value.(*RestingOrder)
	ref.level.orders.Remove(ref.elem)
	ref.level.totalQty -= ord.RemainingQuantity
	delete(b.index, orderID)

	if ref.level.orders.Len() == 0 {
		b.removeEmptyLevel(ref.side, ref.level.priceMinor)
	}
	return ord, true
}

func (b *Book) restoreRemovedOrder(ord *RestingOrder, nextOrderID string) {
	if _, exists := b.index[ord.OrderID]; exists {
		return
	}
	levels, pricesPtr := b.sideMaps(ord.Side)
	if levels == nil {
		return
	}
	lvl, ok := levels[ord.PriceMinor]
	if !ok {
		lvl = &priceLevel{priceMinor: ord.PriceMinor, orders: list.New()}
		levels[ord.PriceMinor] = lvl
		*pricesPtr = insertSortedPrice(*pricesPtr, ord.PriceMinor, ord.Side == SideBuy)
	}
	var elem *list.Element
	if nextOrderID != "" {
		if nextRef, ok := b.index[nextOrderID]; ok && nextRef.level == lvl {
			elem = lvl.orders.InsertBefore(ord, nextRef.elem)
		}
	}
	if elem == nil {
		elem = lvl.orders.PushBack(ord)
	}
	lvl.totalQty += ord.RemainingQuantity
	b.index[ord.OrderID] = orderRef{side: ord.Side, level: lvl, elem: elem}
}

// ConsumeRestingFill reduces a resting user order's remaining quantity after a trade at ord.PriceMinor
// and removes it cleanly when completely filled.
func (b *Book) ConsumeRestingFill(orderID string, fillQty int64) (*RestingOrder, bool) {
	return b.ConsumeRestingFillAt(orderID, fillQty, 0)
}

// ConsumeRestingFillAt reduces a resting user order's remaining quantity after a trade at execPriceMinor
// (falling back to ord.PriceMinor if execPriceMinor <= 0) and removes it cleanly when completely filled.
func (b *Book) ConsumeRestingFillAt(orderID string, fillQty, execPriceMinor int64) (*RestingOrder, bool) {
	ref, ok := b.index[orderID]
	if !ok || fillQty <= 0 {
		return nil, false
	}
	ord := ref.elem.Value.(*RestingOrder)
	if fillQty > ord.RemainingQuantity {
		return nil, false
	}
	if b.undo != nil {
		if ord.RemainingQuantity == fillQty {
			var nextID string
			if nxt := ref.elem.Next(); nxt != nil {
				nextID = nxt.Value.(*RestingOrder).OrderID
			}
			b.undo.ops = append(b.undo.ops, bookOp{
				kind:        opBookRestoreRemoved,
				orderCopy:   *ord,
				nextOrderID: nextID,
			})
		} else {
			b.undo.ops = append(b.undo.ops, bookOp{
				kind:      opBookMutate,
				orderCopy: *ord,
			})
		}
	}
	px := ord.PriceMinor
	if execPriceMinor > 0 {
		px = execPriceMinor
	}
	ord.FilledQuantity += fillQty
	ord.RemainingQuantity -= fillQty
	ord.CumulativeNotional += px * fillQty
	ref.level.totalQty -= fillQty

	if ord.RemainingQuantity == 0 {
		ref.level.orders.Remove(ref.elem)
		delete(b.index, orderID)
		if ref.level.orders.Len() == 0 {
			b.removeEmptyLevel(ref.side, ref.level.priceMinor)
		}
	}
	return ord, true
}

// ModifyResult captures the priority behavior and resulting order on Modify.
type ModifyResult struct {
	Order        *RestingOrder
	LostPriority bool
}

// Modify updates a resting order's total quantity and/or limit price.
// Policy: decreasing remaining quantity at an unchanged price preserves FIFO queue priority;
// changing price or increasing quantity moves the order to the back of the queue with newSeq.
func (b *Book) Modify(orderID string, newOriginalQty, newPriceMinor, newSeq int64) (ModifyResult, error) {
	if newPriceMinor < 0 || newOriginalQty < 0 {
		return ModifyResult{}, fmt.Errorf("modified price and quantity must not be negative")
	}
	if newPriceMinor == 0 && newOriginalQty == 0 {
		return ModifyResult{}, fmt.Errorf("modify requires a positive price or quantity")
	}
	ord, ok := b.Lookup(orderID)
	if !ok {
		return ModifyResult{}, fmt.Errorf("resting order %s not found", orderID)
	}
	if newPriceMinor == 0 {
		newPriceMinor = ord.PriceMinor
	}
	if newOriginalQty == 0 {
		newOriginalQty = ord.OriginalQuantity
	}
	if newOriginalQty <= ord.FilledQuantity {
		return ModifyResult{}, fmt.Errorf("modified quantity %d must exceed filled quantity %d", newOriginalQty, ord.FilledQuantity)
	}

	newRemaining := newOriginalQty - ord.FilledQuantity
	if newPriceMinor == ord.PriceMinor && newOriginalQty <= ord.OriginalQuantity {
		// Size reduction in-place preserves exact FIFO priority.
		ref := b.index[orderID]
		if b.undo != nil {
			b.undo.ops = append(b.undo.ops, bookOp{
				kind:      opBookMutate,
				orderCopy: *ord,
			})
		}
		delta := ord.RemainingQuantity - newRemaining
		ord.OriginalQuantity = newOriginalQty
		ord.RemainingQuantity = newRemaining
		ref.level.totalQty -= delta
		return ModifyResult{Order: ord, LostPriority: false}, nil
	}

	// Price modification or size increase loses time priority and must re-enter at back.
	removed, _ := b.Cancel(orderID)
	removed.OriginalQuantity = newOriginalQty
	removed.RemainingQuantity = newRemaining
	removed.PriceMinor = newPriceMinor
	removed.SequenceNumber = newSeq
	return ModifyResult{Order: removed, LostPriority: true}, nil
}

// UpdateSynthetic replaces synthetic liquidity snapshots atomically while normalizing sort order.
func (b *Book) UpdateSynthetic(bids, asks []SyntheticLevel) {
	b.saveSyntheticUndo()
	cleanBids := make([]SyntheticLevel, 0, len(bids))
	for _, l := range bids {
		if l.PriceMinor > 0 && l.Quantity > 0 {
			cleanBids = append(cleanBids, l)
		}
	}
	slices.SortFunc(cleanBids, func(a, b SyntheticLevel) int {
		if a.PriceMinor > b.PriceMinor {
			return -1
		}
		if a.PriceMinor < b.PriceMinor {
			return 1
		}
		return 0
	})

	cleanAsks := make([]SyntheticLevel, 0, len(asks))
	for _, l := range asks {
		if l.PriceMinor > 0 && l.Quantity > 0 {
			cleanAsks = append(cleanAsks, l)
		}
	}
	slices.SortFunc(cleanAsks, func(a, b SyntheticLevel) int {
		if a.PriceMinor < b.PriceMinor {
			return -1
		}
		if a.PriceMinor > b.PriceMinor {
			return 1
		}
		return 0
	})

	b.synBids = cleanBids
	b.synAsks = cleanAsks
}

// ConsumeSynthetic decrements synthetic liquidity at slot and drops depleted levels.
func (b *Book) ConsumeSynthetic(opposingSide string, slot int, qty int64) {
	if qty <= 0 {
		return
	}
	b.saveSyntheticUndo()
	if opposingSide == SideBidSyn {
		if slot < 0 || slot >= len(b.synBids) {
			return
		}
		b.synBids[slot].Quantity -= qty
		if b.synBids[slot].Quantity <= 0 {
			b.synBids = slices.Delete(b.synBids, slot, slot+1)
		}
		return
	}
	if slot < 0 || slot >= len(b.synAsks) {
		return
	}
	b.synAsks[slot].Quantity -= qty
	if b.synAsks[slot].Quantity <= 0 {
		b.synAsks = slices.Delete(b.synAsks, slot, slot+1)
	}
}

const (
	SideBidSyn = "SYN_BID"
	SideAskSyn = "SYN_ASK"
)

func isSelfOrder(o *RestingOrder, userID, accountID string) bool {
	return (userID != "" && o.UserID == userID) || (accountID != "" && o.AccountID == accountID)
}

// WouldSelfCross reports whether inserting a resting LIMIT order at limitPrice would cross
// a live (unexpired) opposite-side resting order belonging to the same userID or accountID.
func (b *Book) WouldSelfCross(incomingSide string, limitPrice int64, userID, accountID string, now time.Time) bool {
	if limitPrice <= 0 || (userID == "" && accountID == "") {
		return false
	}
	var prices []int64
	var levels map[int64]*priceLevel
	if incomingSide == SideBuy {
		prices, levels = b.askPrices, b.asks
	} else {
		prices, levels = b.bidPrices, b.bids
	}
	for _, px := range prices {
		if (incomingSide == SideBuy && px > limitPrice) || (incomingSide == SideSell && px < limitPrice) {
			break
		}
		for e := levels[px].orders.Front(); e != nil; e = e.Next() {
			o := e.Value.(*RestingOrder)
			if o.ExpiresAt != nil && !o.ExpiresAt.IsZero() && !o.ExpiresAt.After(now) {
				continue
			}
			if isSelfOrder(o, userID, accountID) {
				return true
			}
		}
	}
	return false
}

// BestOpposing picks the single highest-priority opposing liquidity entry for an incoming BUY or SELL.
// Price priority governs first; at equal price, real user resting orders take priority over synthetic liquidity.
func (b *Book) BestOpposing(incomingSide string) (OpposingSource, bool) {
	return b.BestOpposingFor(incomingSide, "", "")
}

// BestResting returns the highest-priority resting user order on side without mutating the book.
func (b *Book) BestResting(side string) (*RestingOrder, bool) {
	levels, pricesPtr := b.sideMaps(side)
	if levels == nil || len(*pricesPtr) == 0 {
		return nil, false
	}
	lvl := levels[(*pricesPtr)[0]]
	if lvl == nil || lvl.orders.Len() == 0 {
		return nil, false
	}
	return lvl.orders.Front().Value.(*RestingOrder), true
}

// BestSynthetic returns the top synthetic level on synSide (SideBidSyn or SideAskSyn).
func (b *Book) BestSynthetic(synSide string) (SyntheticLevel, bool) {
	s := b.synAsks
	if synSide == SideBidSyn {
		s = b.synBids
	}
	if len(s) == 0 || s[0].Quantity <= 0 {
		return SyntheticLevel{}, false
	}
	return s[0], true
}

// BestOpposingFor picks the highest-priority opposing liquidity entry while enforcing self-trade prevention
// by skipping resting user orders belonging to the same userID or accountID.
func (b *Book) BestOpposingFor(incomingSide, userID, accountID string) (OpposingSource, bool) {
	if incomingSide == SideBuy {
		return bestOpposingSide(b.askPrices, b.asks, b.synAsks, userID, accountID, func(u, syn int64) bool { return u <= syn })
	}
	return bestOpposingSide(b.bidPrices, b.bids, b.synBids, userID, accountID, func(u, syn int64) bool { return u >= syn })
}

func bestOpposingSide(
	prices []int64,
	levels map[int64]*priceLevel,
	syn []SyntheticLevel,
	userID, accountID string,
	userHasPriority func(userPx, synPx int64) bool,
) (OpposingSource, bool) {
	var userOrd *RestingOrder
	for _, px := range prices {
		for e := levels[px].orders.Front(); e != nil; e = e.Next() {
			cand := e.Value.(*RestingOrder)
			if !isSelfOrder(cand, userID, accountID) {
				userOrd = cand
				break
			}
		}
		if userOrd != nil {
			break
		}
	}
	var synLvl SyntheticLevel
	hasSyn := len(syn) > 0 && syn[0].Quantity > 0
	if hasSyn {
		synLvl = syn[0]
	}
	if userOrd == nil && !hasSyn {
		return OpposingSource{}, false
	}
	if userOrd != nil && (!hasSyn || userHasPriority(userOrd.PriceMinor, synLvl.PriceMinor)) {
		return OpposingSource{
			PriceMinor:   userOrd.PriceMinor,
			AvailableQty: userOrd.RemainingQuantity,
			RestingOrder: userOrd,
		}, true
	}
	return OpposingSource{
		PriceMinor:    synLvl.PriceMinor,
		AvailableQty:  synLvl.Quantity,
		IsSynthetic:   true,
		SyntheticSlot: 0,
	}, true
}

// BestBid returns best bid price across user and synthetic bids.
func (b *Book) BestBid() (priceMinor int64, ok bool) {
	if len(b.bidPrices) > 0 {
		priceMinor = b.bidPrices[0]
		ok = true
	}
	if len(b.synBids) > 0 && (!ok || b.synBids[0].PriceMinor > priceMinor) {
		priceMinor = b.synBids[0].PriceMinor
		ok = true
	}
	return priceMinor, ok
}

// BestAsk returns best ask price across user and synthetic asks.
func (b *Book) BestAsk() (priceMinor int64, ok bool) {
	if len(b.askPrices) > 0 {
		priceMinor = b.askPrices[0]
		ok = true
	}
	if len(b.synAsks) > 0 && (!ok || b.synAsks[0].PriceMinor < priceMinor) {
		priceMinor = b.synAsks[0].PriceMinor
		ok = true
	}
	return priceMinor, ok
}

// ExpiredOrders returns all resting user orders whose ExpiresAt is at or before now.
func (b *Book) ExpiredOrders(now time.Time) []*RestingOrder {
	if now.IsZero() {
		return nil
	}
	var out []*RestingOrder
	for _, ref := range b.index {
		ord := ref.elem.Value.(*RestingOrder)
		if ord.ExpiresAt != nil && !ord.ExpiresAt.IsZero() && !ord.ExpiresAt.After(now) {
			out = append(out, ord)
		}
	}
	slices.SortFunc(out, func(a, b *RestingOrder) int {
		if a.SequenceNumber < b.SequenceNumber {
			return -1
		}
		if a.SequenceNumber > b.SequenceNumber {
			return 1
		}
		return 0
	})
	return out
}

// Depth builds aggregated user + synthetic price levels up to maxLevels per side.
func (b *Book) Depth(maxLevels int) DepthSnapshot {
	if maxLevels <= 0 {
		maxLevels = 10
	}
	return DepthSnapshot{
		InstrumentID: b.instrumentID,
		Bids:         b.aggregateSideDepth(true, maxLevels),
		Asks:         b.aggregateSideDepth(false, maxLevels),
	}
}

// ExportSnapshot exports all resting user orders (in strict FIFO order) and synthetic levels.
func (b *Book) ExportSnapshot() BookSnapshot {
	snap := BookSnapshot{
		InstrumentID: b.instrumentID,
		SynBids:      append([]SyntheticLevel(nil), b.synBids...),
		SynAsks:      append([]SyntheticLevel(nil), b.synAsks...),
	}
	for _, px := range b.bidPrices {
		lvl := b.bids[px]
		for e := lvl.orders.Front(); e != nil; e = e.Next() {
			o := *e.Value.(*RestingOrder)
			snap.Bids = append(snap.Bids, o)
		}
	}
	for _, px := range b.askPrices {
		lvl := b.asks[px]
		for e := lvl.orders.Front(); e != nil; e = e.Next() {
			o := *e.Value.(*RestingOrder)
			snap.Asks = append(snap.Asks, o)
		}
	}
	return snap
}

// RestoreSnapshot rebuilds the entire book deterministically from snap.
func RestoreSnapshot(snap BookSnapshot) (*Book, error) {
	book := NewBook(snap.InstrumentID)
	for i := range snap.Bids {
		cp := snap.Bids[i]
		if err := book.Insert(&cp); err != nil {
			return nil, fmt.Errorf("restore bid %s: %w", cp.OrderID, err)
		}
	}
	for i := range snap.Asks {
		cp := snap.Asks[i]
		if err := book.Insert(&cp); err != nil {
			return nil, fmt.Errorf("restore ask %s: %w", cp.OrderID, err)
		}
	}
	book.UpdateSynthetic(snap.SynBids, snap.SynAsks)
	return book, nil
}

// VerifyInvariants checks internal consistency of all cached totals, price indices, and counts.
func (b *Book) VerifyInvariants() error {
	seen := 0
	for i, px := range b.bidPrices {
		if i > 0 && b.bidPrices[i-1] <= px {
			return fmt.Errorf("bid prices not strictly descending at %d", i)
		}
		lvl, ok := b.bids[px]
		if !ok || lvl.orders.Len() == 0 {
			return fmt.Errorf("empty or missing bid level %d", px)
		}
		var sum int64
		for e := lvl.orders.Front(); e != nil; e = e.Next() {
			o := e.Value.(*RestingOrder)
			if o.RemainingQuantity <= 0 || o.FilledQuantity+o.RemainingQuantity != o.OriginalQuantity {
				return fmt.Errorf("invalid bid order qty invariant %s", o.OrderID)
			}
			sum += o.RemainingQuantity
			seen++
		}
		if sum != lvl.totalQty {
			return fmt.Errorf("bid level %d cached sum=%d actual=%d", px, lvl.totalQty, sum)
		}
	}
	for i, px := range b.askPrices {
		if i > 0 && b.askPrices[i-1] >= px {
			return fmt.Errorf("ask prices not strictly ascending at %d", i)
		}
		lvl, ok := b.asks[px]
		if !ok || lvl.orders.Len() == 0 {
			return fmt.Errorf("empty or missing ask level %d", px)
		}
		var sum int64
		for e := lvl.orders.Front(); e != nil; e = e.Next() {
			o := e.Value.(*RestingOrder)
			if o.RemainingQuantity <= 0 || o.FilledQuantity+o.RemainingQuantity != o.OriginalQuantity {
				return fmt.Errorf("invalid ask order qty invariant %s", o.OrderID)
			}
			sum += o.RemainingQuantity
			seen++
		}
		if sum != lvl.totalQty {
			return fmt.Errorf("ask level %d cached sum=%d actual=%d", px, lvl.totalQty, sum)
		}
	}
	if len(b.bidPrices) > 0 && len(b.askPrices) > 0 && b.bidPrices[0] >= b.askPrices[0] {
		return fmt.Errorf("crossed user book: best_bid=%d >= best_ask=%d", b.bidPrices[0], b.askPrices[0])
	}
	if seen != len(b.index) {
		return fmt.Errorf("index size %d != level order count %d", len(b.index), seen)
	}
	return nil
}

func (b *Book) aggregateSideDepth(isBid bool, maxLevels int) []DepthLevel {
	byPrice := make(map[int64]*DepthLevel)
	var syn []SyntheticLevel
	var prices []int64
	var levels map[int64]*priceLevel

	if isBid {
		levels = b.bids
		prices = b.bidPrices
		syn = b.synBids
	} else {
		levels = b.asks
		prices = b.askPrices
		syn = b.synAsks
	}

	for _, px := range prices {
		lvl := levels[px]
		byPrice[px] = &DepthLevel{
			PriceMinor:    px,
			UserQuantity:  lvl.totalQty,
			TotalQuantity: lvl.totalQty,
			OrderCount:    lvl.orders.Len(),
		}
	}
	for _, s := range syn {
		if dl, ok := byPrice[s.PriceMinor]; ok {
			dl.SyntheticQuantity += s.Quantity
			dl.TotalQuantity += s.Quantity
		} else {
			byPrice[s.PriceMinor] = &DepthLevel{
				PriceMinor:        s.PriceMinor,
				SyntheticQuantity: s.Quantity,
				TotalQuantity:     s.Quantity,
			}
		}
	}

	out := make([]DepthLevel, 0, len(byPrice))
	for _, dl := range byPrice {
		out = append(out, *dl)
	}
	slices.SortFunc(out, func(a, c DepthLevel) int {
		if isBid {
			if a.PriceMinor > c.PriceMinor {
				return -1
			}
			if a.PriceMinor < c.PriceMinor {
				return 1
			}
			return 0
		}
		if a.PriceMinor < c.PriceMinor {
			return -1
		}
		if a.PriceMinor > c.PriceMinor {
			return 1
		}
		return 0
	})
	if len(out) > maxLevels {
		out = out[:maxLevels]
	}
	return out
}

func (b *Book) sideMaps(side string) (map[int64]*priceLevel, *[]int64) {
	switch side {
	case SideBuy:
		return b.bids, &b.bidPrices
	case SideSell:
		return b.asks, &b.askPrices
	default:
		return nil, nil
	}
}

func (b *Book) removeEmptyLevel(side string, priceMinor int64) {
	levels, pricesPtr := b.sideMaps(side)
	delete(levels, priceMinor)
	prices := *pricesPtr
	for i, px := range prices {
		if px == priceMinor {
			*pricesPtr = slices.Delete(prices, i, i+1)
			return
		}
	}
}

func insertSortedPrice(prices []int64, px int64, descending bool) []int64 {
	idx := 0
	for idx < len(prices) {
		if descending {
			if prices[idx] < px {
				break
			}
		} else {
			if prices[idx] > px {
				break
			}
		}
		idx++
	}
	return slices.Insert(prices, idx, px)
}

func (b *Book) saveSyntheticUndo() {
	if b.undo != nil && !b.undo.synSaved {
		b.undo.synSaved = true
		b.undo.origSynBids = slices.Clone(b.synBids)
		b.undo.origSynAsks = slices.Clone(b.synAsks)
	}
}
