package ws

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	marketv1 "tickr/shared/gen/go/market/v1"
)

// HubConfig configures connection limits, backpressure buffers, and heartbeat timings.
type HubConfig struct {
	MaxConnections          int
	MaxSubscriptionsPerConn int
	ClientSendBuffer        int
	PingInterval            time.Duration
	PongWait                time.Duration
	WriteWait               time.Duration
	MaxMessageBytes         int64
	AllowedOrigins          []string
}

func (c *HubConfig) withDefaults() HubConfig {
	out := *c
	if out.MaxConnections <= 0 {
		out.MaxConnections = 500
	}
	if out.MaxSubscriptionsPerConn <= 0 {
		out.MaxSubscriptionsPerConn = 100
	}
	if out.ClientSendBuffer <= 0 {
		out.ClientSendBuffer = 64
	}
	if out.PingInterval <= 0 {
		out.PingInterval = 20 * time.Second
	}
	if out.PongWait <= 0 {
		out.PongWait = 45 * time.Second
	}
	if out.WriteWait <= 0 {
		out.WriteWait = 5 * time.Second
	}
	if out.MaxMessageBytes <= 0 {
		out.MaxMessageBytes = 16 * 1024
	}
	return out
}

// Client represents a single connected WebSocket subscriber.
type Client struct {
	id     string
	userID string
	hub    *Hub
	conn   *websocket.Conn
	send   chan []byte

	subMu  sync.RWMutex
	subs   map[string]map[string]struct{} // channel -> set of instrumentIDs ("*" = all)
	closed chan struct{}
	once   sync.Once
}

// Hub coordinates WebSocket clients, subscriptions, and non-blocking event broadcasts.
type Hub struct {
	cfg      HubConfig
	log      *slog.Logger
	upgrader websocket.Upgrader

	mu      sync.RWMutex
	clients map[string]*Client
}

// NewHub creates a WebSocket Hub with the provided configuration.
func NewHub(cfg HubConfig, log *slog.Logger) *Hub {
	if log == nil {
		log = slog.Default()
	}
	return &Hub{
		cfg:     cfg.withDefaults(),
		log:     log,
		clients: make(map[string]*Client),
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin:     makeCheckOrigin(cfg.AllowedOrigins),
		},
	}
}

func makeCheckOrigin(allowed []string) func(*http.Request) bool {
	return func(r *http.Request) bool {
		origin := strings.TrimSpace(r.Header.Get("Origin"))
		if origin == "" {
			return true
		}
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			return false
		}
		for _, entry := range allowed {
			e := strings.TrimSpace(entry)
			if e == "*" || strings.EqualFold(origin, e) || strings.EqualFold(u.Host, e) {
				return true
			}
		}
		if strings.EqualFold(u.Host, r.Host) {
			return true
		}
		if len(allowed) == 0 {
			origHost := strings.ToLower(u.Hostname())
			reqHost := r.Host
			if h, _, splitErr := net.SplitHostPort(r.Host); splitErr == nil {
				reqHost = h
			}
			reqHost = strings.ToLower(reqHost)
			isLocal := func(h string) bool {
				return h == "localhost" || h == "127.0.0.1" || h == "::1"
			}
			if isLocal(origHost) && isLocal(reqHost) {
				return true
			}
		}
		return false
	}
}

// ClientCount returns the active number of WebSocket connections.
func (h *Hub) ClientCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}

// ServeWS upgrades an HTTP connection to WebSocket and starts separate read and write pumps.
// Optional userID attaches authenticated identity when available.
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request, userID string) {
	h.mu.RLock()
	atCapacity := len(h.clients) >= h.cfg.MaxConnections
	h.mu.RUnlock()
	if atCapacity {
		http.Error(w, "websocket connection limit reached", http.StatusServiceUnavailable)
		return
	}

	var respHeader http.Header
	for _, proto := range strings.Split(r.Header.Get("Sec-WebSocket-Protocol"), ",") {
		p := strings.TrimSpace(proto)
		if strings.HasPrefix(p, "bearer.") && len(p) > len("bearer.") {
			respHeader = http.Header{"Sec-WebSocket-Protocol": []string{p}}
			break
		}
	}

	conn, err := h.upgrader.Upgrade(w, r, respHeader)
	if err != nil {
		h.log.Warn("websocket upgrade failed", "error", err)
		return
	}

	client := &Client{
		id:     uuid.NewString(),
		userID: userID,
		hub:    h,
		conn:   conn,
		send:   make(chan []byte, h.cfg.ClientSendBuffer),
		subs:   make(map[string]map[string]struct{}),
		closed: make(chan struct{}),
	}

	h.mu.Lock()
	if len(h.clients) >= h.cfg.MaxConnections {
		h.mu.Unlock()
		_ = conn.Close()
		return
	}
	h.clients[client.id] = client
	h.mu.Unlock()

	client.enqueue(Event{
		Type:      "connection.ack",
		Version:   ProtocolVersion,
		EventID:   uuid.NewString(),
		Timestamp: time.Now().UTC(),
		Data: map[string]any{
			"client_id":     client.id,
			"authenticated": userID != "",
		},
	})

	go client.writePump()
	go client.readPump()
}

// Broadcast serializes ev once and dispatches it non-blockingly to matching subscribed clients.
// Slow clients whose bounded queue is full have the message dropped (and are disconnected if persistently blocked).
func (h *Hub) Broadcast(ev Event) {
	if ev.Version == 0 {
		ev.Version = ProtocolVersion
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}

	channel := channelForEventType(ev.Type)

	h.mu.RLock()
	snapshot := make([]*Client, 0, len(h.clients))
	for _, c := range h.clients {
		snapshot = append(snapshot, c)
	}
	h.mu.RUnlock()

	for _, c := range snapshot {
		if !c.matches(channel, ev.InstrumentID) {
			continue
		}
		select {
		case c.send <- raw:
		default:
			// Bounded buffer saturated: drop update for slow client without blocking other clients.
		}
	}
}

// BroadcastToUser dispatches a private order or account update strictly to authenticated
// WebSocket clients belonging to targetUserID.
func (h *Hub) BroadcastToUser(targetUserID string, ev Event) {
	if strings.TrimSpace(targetUserID) == "" {
		return
	}
	if ev.Version == 0 {
		ev.Version = ProtocolVersion
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}

	h.mu.RLock()
	snapshot := make([]*Client, 0, len(h.clients))
	for _, c := range h.clients {
		if c.userID == targetUserID {
			snapshot = append(snapshot, c)
		}
	}
	h.mu.RUnlock()

	for _, c := range snapshot {
		select {
		case c.send <- raw:
		default:
		}
	}
}

// CloseAll gracefully closes all active WebSocket client connections.
func (h *Hub) CloseAll() {
	h.mu.Lock()
	snapshot := make([]*Client, 0, len(h.clients))
	for _, c := range h.clients {
		snapshot = append(snapshot, c)
	}
	clear(h.clients)
	h.mu.Unlock()

	for _, c := range snapshot {
		c.close()
	}
}

// RelayFromMarketStream subscribes to market-data-api's gRPC StreamQuotes RPC
// and broadcasts updates into the Hub, reconnecting with backoff until ctx is cancelled.
func (h *Hub) RelayFromMarketStream(ctx context.Context, client marketv1.MarketDataServiceClient) {
	if client == nil {
		return
	}
	const minBackoff = 250 * time.Millisecond
	backoff := minBackoff
	for {
		if ctx.Err() != nil {
			return
		}
		stream, err := client.StreamQuotes(ctx, &marketv1.StreamQuotesRequest{})
		if err != nil {
			h.log.Warn("market stream connect failed; retrying", "error", err)
		} else {
			for {
				msg, err := stream.Recv()
				if err != nil {
					if err != io.EOF && ctx.Err() == nil {
						h.log.Warn("market stream interrupted; reconnecting", "error", err)
					}
					break
				}
				// Opening a stream succeeds even if the server rejects it, so only data proves health.
				backoff = minBackoff
				h.Broadcast(convertProtoStreamEvent(msg))
			}
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 5*time.Second {
			backoff *= 2
		}
	}
}

func convertProtoStreamEvent(msg *marketv1.StreamQuotesResponse) Event {
	ev := Event{
		Type:         msg.GetEventType(),
		Version:      ProtocolVersion,
		EventID:      msg.GetEventId(),
		InstrumentID: msg.GetInstrumentId(),
		Sequence:     msg.GetSequence(),
		Timestamp:    msg.GetTimestamp().AsTime().UTC(),
	}
	if q := msg.GetQuote(); q != nil {
		ev.Data = map[string]any{
			"exchange_id":    q.GetExchangeId(),
			"symbol":         q.GetSymbol(),
			"currency":       q.GetLastPrice().GetCurrency(),
			"last_price":     formatMoneyUnits(q.GetLastPrice().GetMinorUnits()),
			"bid_price":      formatMoneyUnits(q.GetBidPrice().GetMinorUnits()),
			"ask_price":      formatMoneyUnits(q.GetAskPrice().GetMinorUnits()),
			"price_change":   formatMoneyUnits(q.GetPriceChange().GetMinorUnits()),
			"change_percent": q.GetChangePercent(),
			"volume":         q.GetVolume(),
			"scenario":       q.GetScenario(),
			"is_stale":       q.GetIsStale(),
		}
	} else if ob := msg.GetOrderbook(); ob != nil {
		bids := make([]map[string]any, 0, len(ob.GetBids()))
		for _, b := range ob.GetBids() {
			bids = append(bids, map[string]any{
				"price":        formatMoneyUnits(b.GetPrice().GetMinorUnits()),
				"quantity":     b.GetQuantity(),
				"is_synthetic": b.GetIsSynthetic(),
			})
		}
		asks := make([]map[string]any, 0, len(ob.GetAsks()))
		for _, a := range ob.GetAsks() {
			asks = append(asks, map[string]any{
				"price":        formatMoneyUnits(a.GetPrice().GetMinorUnits()),
				"quantity":     a.GetQuantity(),
				"is_synthetic": a.GetIsSynthetic(),
			})
		}
		ev.Data = map[string]any{
			"exchange_id": ob.GetExchangeId(),
			"symbol":      ob.GetSymbol(),
			"bids":        bids,
			"asks":        asks,
		}
	} else if c := msg.GetCandle(); c != nil {
		ev.Data = map[string]any{
			"interval":   msg.GetInterval(),
			"open_time":  c.GetOpenTime().AsTime().UTC(),
			"end_time":   c.GetEndTime().AsTime().UTC(),
			"open":       formatMoneyUnits(c.GetOpen().GetMinorUnits()),
			"high":       formatMoneyUnits(c.GetHigh().GetMinorUnits()),
			"low":        formatMoneyUnits(c.GetLow().GetMinorUnits()),
			"close":      formatMoneyUnits(c.GetClose().GetMinorUnits()),
			"volume":     c.GetVolume(),
			"tick_count": c.GetTickCount(),
		}
	}
	return ev
}

func formatMoneyUnits(minor int64) string {
	sign := ""
	abs := minor
	if abs < 0 {
		sign = "-"
		abs = -abs
	}
	return fmt.Sprintf("%s%d.%02d", sign, abs/100, abs%100)
}

func (h *Hub) removeClient(id string) {
	h.mu.Lock()
	c, ok := h.clients[id]
	if ok {
		delete(h.clients, id)
	}
	h.mu.Unlock()
	if ok {
		c.close()
	}
}

func (c *Client) close() {
	c.once.Do(func() {
		close(c.closed)
		_ = c.conn.Close()
	})
}

func (c *Client) enqueue(ev Event) {
	raw, err := json.Marshal(ev)
	if err != nil {
		return
	}
	select {
	case <-c.closed:
	case c.send <- raw:
	default:
	}
}

func (c *Client) matches(channel, instrumentID string) bool {
	c.subMu.RLock()
	defer c.subMu.RUnlock()
	instSet, ok := c.subs[channel]
	if !ok || len(instSet) == 0 {
		return false
	}
	if _, all := instSet["*"]; all {
		return true
	}
	if instrumentID == "" {
		return true
	}
	if _, exact := instSet[strings.ToUpper(instrumentID)]; exact {
		return true
	}
	if _, after, ok := strings.Cut(instrumentID, ":"); ok {
		sym := strings.ToUpper(after)
		if _, matchSym := instSet[sym]; matchSym {
			return true
		}
	}
	return false
}

func (c *Client) applyCommand(cmd ClientCommand) {
	if err := ValidateCommand(cmd); err != nil {
		c.enqueue(Event{
			Type:      "error",
			Version:   ProtocolVersion,
			Timestamp: time.Now().UTC(),
			Data: map[string]string{
				"code":    "INVALID_MESSAGE",
				"message": err.Error(),
			},
		})
		return
	}

	switch strings.ToLower(strings.TrimSpace(cmd.Action)) {
	case "ping":
		c.enqueue(Event{Type: "pong", Version: ProtocolVersion, Timestamp: time.Now().UTC()})
	case "subscribe":
		instruments := cmd.Instruments
		if len(instruments) == 0 {
			instruments = []string{"*"}
		}
		c.subMu.Lock()
		total := 0
		for _, set := range c.subs {
			total += len(set)
		}
		for _, ch := range cmd.Channels {
			chKey := strings.ToLower(strings.TrimSpace(ch))
			if IsProtectedChannel(chKey) && strings.TrimSpace(c.userID) == "" {
				c.subMu.Unlock()
				c.enqueue(Event{
					Type:      "error",
					Version:   ProtocolVersion,
					Timestamp: time.Now().UTC(),
					Data: map[string]string{
						"code":    "UNAUTHORIZED",
						"message": "authentication required for protected channel",
					},
				})
				return
			}
			set, ok := c.subs[chKey]
			if !ok {
				set = make(map[string]struct{})
				c.subs[chKey] = set
			}
			for _, inst := range instruments {
				norm := strings.ToUpper(strings.TrimSpace(inst))
				if norm == "" {
					continue
				}
				if _, exists := set[norm]; !exists {
					if total >= c.hub.cfg.MaxSubscriptionsPerConn {
						c.subMu.Unlock()
						c.enqueue(Event{
							Type:      "error",
							Version:   ProtocolVersion,
							Timestamp: time.Now().UTC(),
							Data: map[string]string{
								"code":    "SUBSCRIPTION_LIMIT",
								"message": "per-client subscription limit exceeded",
							},
						})
						return
					}
					set[norm] = struct{}{}
					total++
				}
			}
		}
		c.subMu.Unlock()
		c.enqueue(Event{
			Type:      "subscription.updated",
			Version:   ProtocolVersion,
			Timestamp: time.Now().UTC(),
			Data:      map[string]any{"action": "subscribed", "channels": cmd.Channels, "instruments": instruments},
		})

	case "unsubscribe":
		instruments := cmd.Instruments
		c.subMu.Lock()
		for _, ch := range cmd.Channels {
			chKey := strings.ToLower(strings.TrimSpace(ch))
			if len(instruments) == 0 {
				delete(c.subs, chKey)
				continue
			}
			if set, ok := c.subs[chKey]; ok {
				for _, inst := range instruments {
					delete(set, strings.ToUpper(strings.TrimSpace(inst)))
				}
				if len(set) == 0 {
					delete(c.subs, chKey)
				}
			}
		}
		c.subMu.Unlock()
		c.enqueue(Event{
			Type:      "subscription.updated",
			Version:   ProtocolVersion,
			Timestamp: time.Now().UTC(),
			Data:      map[string]any{"action": "unsubscribed", "channels": cmd.Channels, "instruments": instruments},
		})
	}
}

func (c *Client) readPump() {
	defer c.hub.removeClient(c.id)

	c.conn.SetReadLimit(c.hub.cfg.MaxMessageBytes)
	_ = c.conn.SetReadDeadline(time.Now().Add(c.hub.cfg.PongWait))
	c.conn.SetPongHandler(func(string) error {
		return c.conn.SetReadDeadline(time.Now().Add(c.hub.cfg.PongWait))
	})

	for {
		_, payload, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var cmd ClientCommand
		if err := json.Unmarshal(payload, &cmd); err != nil {
			c.enqueue(Event{
				Type:      "error",
				Version:   ProtocolVersion,
				Timestamp: time.Now().UTC(),
				Data: map[string]string{
					"code":    "INVALID_JSON",
					"message": "malformed command JSON",
				},
			})
			continue
		}
		c.applyCommand(cmd)
	}
}

func (c *Client) writePump() {
	ticker := time.NewTicker(c.hub.cfg.PingInterval)
	defer func() {
		ticker.Stop()
		c.hub.removeClient(c.id)
	}()

	for {
		select {
		case <-c.closed:
			_ = c.conn.WriteControl(
				websocket.CloseMessage,
				websocket.FormatCloseMessage(websocket.CloseGoingAway, "server closing"),
				time.Now().Add(c.hub.cfg.WriteWait),
			)
			return
		case msg := <-c.send:
			_ = c.conn.SetWriteDeadline(time.Now().Add(c.hub.cfg.WriteWait))
			if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
				return
			}
		case <-ticker.C:
			_ = c.conn.SetWriteDeadline(time.Now().Add(c.hub.cfg.WriteWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}
