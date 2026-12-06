package ws

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"tickr/pkg/logger"
	commonv1 "tickr/shared/gen/go/common/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestWebSocketSubscribeBroadcastUnsubscribeAndSlowClientIsolation(t *testing.T) {
	hub := NewHub(HubConfig{
		MaxConnections:          10,
		MaxSubscriptionsPerConn: 20,
		ClientSendBuffer:        4,
		PingInterval:            time.Second,
		PongWait:                3 * time.Second,
		WriteWait:               time.Second,
	}, logger.New("ws-test", "info", io.Discard))
	defer hub.CloseAll()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeWS(w, r, "")
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	c1, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	defer func() { _ = c1.Close() }()

	// Read connection.ack
	var ack Event
	if err := c1.ReadJSON(&ack); err != nil || ack.Type != "connection.ack" {
		t.Fatalf("expected connection.ack, got %+v err=%v", ack, err)
	}

	// Connect slow client c2 that subscribes but never reads (buffer=4)
	c2, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial c2: %v", err)
	}
	defer func() { _ = c2.Close() }()
	_ = c2.WriteJSON(ClientCommand{Action: "subscribe", Channels: []string{"quotes"}, Instruments: []string{"NSE-SIM:RELIANCE"}})

	// Subscribe c1 to quotes, orderbook, candles for NSE-SIM:RELIANCE
	if err := c1.WriteJSON(ClientCommand{
		Action:      "subscribe",
		Channels:    []string{"quotes", "orderbook", "candles"},
		Instruments: []string{"NSE-SIM:RELIANCE"},
	}); err != nil {
		t.Fatalf("subscribe c1: %v", err)
	}
	var subAck Event
	if err := c1.ReadJSON(&subAck); err != nil || subAck.Type != "subscription.updated" {
		t.Fatalf("expected subscription.updated, got %+v err=%v", subAck, err)
	}

	// Concurrently read c1 while flooding 25 events (far beyond buffer=4) so c1's writePump drains cleanly without slow-client blocking.
	gotCh := make(chan Event, 25)
	errCh := make(chan error, 1)
	go func() {
		for range 25 {
			var got Event
			_ = c1.SetReadDeadline(time.Now().Add(3 * time.Second))
			if err := c1.ReadJSON(&got); err != nil {
				errCh <- err
				return
			}
			gotCh <- got
		}
	}()

	for i := 1; i <= 25; i++ {
		hub.Broadcast(Event{
			Type:         "quote.updated",
			Version:      1,
			EventID:      "evt",
			InstrumentID: "NSE-SIM:RELIANCE",
			Sequence:     int64(i),
			Timestamp:    time.Now().UTC(),
			Data:         map[string]any{"last_price": "2950.00"},
		})
		time.Sleep(2 * time.Millisecond)
	}

	for i := 1; i <= 25; i++ {
		select {
		case err := <-errCh:
			t.Fatalf("c1 failed reading event %d: %v", i, err)
		case got := <-gotCh:
			if got.Type != "quote.updated" || got.Sequence != int64(i) {
				t.Fatalf("unexpected event %d: %+v", i, got)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for event %d", i)
		}
	}

	// Verify orderbook & candle updates also arrive
	hub.Broadcast(Event{Type: "orderbook.updated", Version: 1, InstrumentID: "NSE-SIM:RELIANCE", Sequence: 26})
	hub.Broadcast(Event{Type: "candle.updated", Version: 1, InstrumentID: "NSE-SIM:RELIANCE", Sequence: 26})
	var obEv, canEv Event
	_ = c1.ReadJSON(&obEv)
	_ = c1.ReadJSON(&canEv)
	if obEv.Type != "orderbook.updated" || canEv.Type != "candle.updated" {
		t.Fatalf("expected orderbook & candle events, got %s and %s", obEv.Type, canEv.Type)
	}

	// Unsubscribe quotes
	_ = c1.WriteJSON(ClientCommand{Action: "unsubscribe", Channels: []string{"quotes"}, Instruments: []string{"NSE-SIM:RELIANCE"}})
	var unsubAck Event
	_ = c1.ReadJSON(&unsubAck)
	if unsubAck.Type != "subscription.updated" {
		t.Fatalf("expected subscription.updated on unsubscribe, got %+v", unsubAck)
	}

	// Ping -> Pong
	_ = c1.WriteJSON(ClientCommand{Action: "ping"})
	var pong Event
	_ = c1.ReadJSON(&pong)
	if pong.Type != "pong" {
		t.Fatalf("expected pong, got %+v", pong)
	}

	// Invalid channel -> structured error
	_ = c1.WriteJSON(ClientCommand{Action: "subscribe", Channels: []string{"unknown_channel"}})
	var errEv Event
	_ = c1.ReadJSON(&errEv)
	if errEv.Type != "error" {
		t.Fatalf("expected error event, got %+v", errEv)
	}
}

type mockMarketDataStreamSrv struct {
	marketv1.UnimplementedMarketDataServiceServer
	seq atomic.Int64
}

func (m *mockMarketDataStreamSrv) StreamQuotes(_ *marketv1.StreamQuotesRequest, srv marketv1.MarketDataService_StreamQuotesServer) error {
	s := m.seq.Add(1)
	if err := srv.Send(&marketv1.StreamQuotesResponse{
		EventType:    "quote.updated",
		EventId:      "evt-stream",
		InstrumentId: "US-SIM:AAPL",
		Sequence:     s,
		Timestamp:    timestamppb.Now(),
		Quote: &marketv1.Quote{
			ExchangeId: "US-SIM",
			Symbol:     "AAPL",
			LastPrice:  &commonv1.Money{Currency: "USD", MinorUnits: 22900, Scale: 2},
			BidPrice:   &commonv1.Money{Currency: "USD", MinorUnits: 22895, Scale: 2},
			AskPrice:   &commonv1.Money{Currency: "USD", MinorUnits: 22905, Scale: 2},
		},
	}); err != nil {
		return err
	}
	<-srv.Context().Done()
	return nil
}

func TestWebSocketGRPCRelayDisconnectAndReconnect(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	grpcSrv := grpc.NewServer()
	marketv1.RegisterMarketDataServiceServer(grpcSrv, &mockMarketDataStreamSrv{})
	go func() { _ = grpcSrv.Serve(lis) }()
	defer grpcSrv.Stop()

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("grpc client: %v", err)
	}
	defer func() { _ = conn.Close() }()

	hub := NewHub(HubConfig{ClientSendBuffer: 16}, logger.New("ws-relay-test", "info", io.Discard))
	defer hub.CloseAll()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeWS(w, r, "")
	}))
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	// Connect client 1, subscribe, start gRPC relay, verify update arrives, disconnect, then reconnect
	c1, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial c1: %v", err)
	}
	var ack Event
	_ = c1.ReadJSON(&ack)
	_ = c1.WriteJSON(ClientCommand{Action: "subscribe", Channels: []string{"quotes"}, Instruments: []string{"US-SIM:AAPL"}})
	var subAck Event
	_ = c1.ReadJSON(&subAck)

	go hub.RelayFromMarketStream(ctx, marketv1.NewMarketDataServiceClient(conn))

	var qEv Event
	_ = c1.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := c1.ReadJSON(&qEv); err != nil {
		t.Fatalf("c1 failed reading relayed quote: %v", err)
	}
	if qEv.Type != "quote.updated" || qEv.InstrumentID != "US-SIM:AAPL" {
		t.Fatalf("unexpected relayed event: %+v", qEv)
	}

	// Disconnect client 1 and verify clean client count drop + reconnect
	_ = c1.Close()
	time.Sleep(50 * time.Millisecond)

	c2, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("reconnect c2: %v", err)
	}
	defer func() { _ = c2.Close() }()
	_ = c2.ReadJSON(&ack)
	if hub.ClientCount() != 1 {
		t.Fatalf("expected 1 active client after disconnect/reconnect, got %d", hub.ClientCount())
	}
}

func TestServeWSEchoesBearerSubprotocol(t *testing.T) {
	hub := NewHub(HubConfig{}, logger.New("ws-subproto-test", "info", io.Discard))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeWS(w, r, "user-1")
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")
	dialer := websocket.Dialer{
		Subprotocols: []string{"json", "bearer.test-token-123"},
	}
	conn, resp, err := dialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial with subprotocol failed: %v", err)
	}
	defer func() { _ = conn.Close() }()
	if got := resp.Header.Get("Sec-WebSocket-Protocol"); got != "bearer.test-token-123" {
		t.Fatalf("expected echoed Sec-WebSocket-Protocol bearer.test-token-123, got %q", got)
	}
}
