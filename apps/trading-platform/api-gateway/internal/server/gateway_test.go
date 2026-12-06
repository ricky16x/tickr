package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"tickr/apps/trading-platform/api-gateway/internal/server"
	"tickr/apps/trading-platform/api-gateway/internal/ws"
	pkgauth "tickr/pkg/auth"
	"tickr/pkg/logger"
	commonv1 "tickr/shared/gen/go/common/v1"
	ledgerv1 "tickr/shared/gen/go/ledger/v1"
	"google.golang.org/grpc"
)

type fakeLedgerClient struct {
	ledgerv1.LedgerServiceClient
	lastOwnerRequested string
}

func (f *fakeLedgerClient) ListUserBalances(_ context.Context, req *ledgerv1.ListUserBalancesRequest, _ ...grpc.CallOption) (*ledgerv1.ListUserBalancesResponse, error) {
	f.lastOwnerRequested = req.GetOwnerUserId()
	return &ledgerv1.ListUserBalancesResponse{
		Accounts: []*ledgerv1.GetBalanceResponse{
			{
				AccountId: "acct-inr-1",
				Currency:  "INR",
				Available: &commonv1.Money{Currency: "INR", MinorUnits: 9500025, Scale: 2},
				Reserved:  &commonv1.Money{Currency: "INR", MinorUnits: 500000, Scale: 2},
				Total:     &commonv1.Money{Currency: "INR", MinorUnits: 10000025, Scale: 2},
				Status:    "ACTIVE",
			},
			{
				AccountId: "acct-usd-1",
				Currency:  "USD",
				Available: &commonv1.Money{Currency: "USD", MinorUnits: 1000000, Scale: 2},
				Reserved:  &commonv1.Money{Currency: "USD", MinorUnits: 0, Scale: 2},
				Total:     &commonv1.Money{Currency: "USD", MinorUnits: 1000000, Scale: 2},
				Status:    "ACTIVE",
			},
		},
	}, nil
}

func TestGatewayAuthUserIsolationDecimalBalancesAndProtectedWS(t *testing.T) {
	tm, _ := pkgauth.NewTokenManager("tickr-gateway-test-secret-minimum-32ch", 10*time.Minute)
	log := logger.New("api-gateway-test", "error", nil)
	hub := ws.NewHub(ws.HubConfig{}, log)
	defer hub.CloseAll()

	marketUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"exchange":"NSE-SIM"}`))
	}))
	defer marketUpstream.Close()

	userUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-User-ID") != "" {
			t.Fatalf("spoofed X-User-ID header was forwarded")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer userUpstream.Close()

	ledgerFake := &fakeLedgerClient{}
	orderUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-User-ID") != "" {
			t.Fatalf("spoofed X-User-ID header forwarded to order-service")
		}
		if r.Header.Get("X-Verified-User-ID") != "user-real-42" {
			t.Fatalf("expected X-Verified-User-ID=user-real-42, got %q", r.Header.Get("X-Verified-User-ID"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"order_id":"ord-1","status":"OPEN"}`))
	}))
	defer orderUpstream.Close()

	portfolioUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-User-ID") != "" || r.Header.Get("X-Verified-User-ID") != "user-real-42" {
			t.Fatalf("unexpected portfolio identity headers: X-User-ID=%q X-Verified-User-ID=%q", r.Header.Get("X-User-ID"), r.Header.Get("X-Verified-User-ID"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"user_id":"user-real-42","accounts":[]}`))
	}))
	defer portfolioUpstream.Close()

	analyticsUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-User-ID") != "" || r.Header.Get("X-Verified-User-ID") != "user-real-42" {
			t.Fatalf("unexpected analytics identity headers: X-User-ID=%q X-Verified-User-ID=%q", r.Header.Get("X-User-ID"), r.Header.Get("X-Verified-User-ID"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"backtests":[{"run_id":"run-1","status":"COMPLETED"}]}`))
	}))
	defer analyticsUpstream.Close()

	h := server.NewGatewayHandler(server.GatewayConfig{
		MarketDataHTTPURL:       marketUpstream.URL,
		UserServiceHTTPURL:      userUpstream.URL,
		OrderServiceHTTPURL:     orderUpstream.URL,
		PortfolioServiceHTTPURL: portfolioUpstream.URL,
		AnalyticsServiceHTTPURL: analyticsUpstream.URL,
		LedgerClient:            ledgerFake,
		Tokens:                  tm,
		Hub:                     hub,
	})

	// 1. Public market endpoint accessible anonymously
	mktRec := httptest.NewRecorder()
	h.ServeHTTP(mktRec, httptest.NewRequest(http.MethodGet, "/api/v1/market/exchanges", nil))
	if mktRec.Code != http.StatusOK {
		t.Fatalf("expected public market 200, got %d", mktRec.Code)
	}

	// 2. Unauthenticated balance & profile requests fail with 401
	unauthBal := httptest.NewRecorder()
	h.ServeHTTP(unauthBal, httptest.NewRequest(http.MethodGet, "/api/v1/account/balance", nil))
	if unauthBal.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated balance, got %d", unauthBal.Code)
	}
	unauthMe := httptest.NewRecorder()
	h.ServeHTTP(unauthMe, httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil))
	if unauthMe.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /users/me, got %d", unauthMe.Code)
	}

	// 3. Authenticated balance enforces JWT subject even if client passes ?user_id=attacker
	tok, _, err := tm.IssueAccessToken("user-real-42", "asha@tickr.dev", []string{"USER"})
	if err != nil {
		t.Fatalf("IssueAccessToken: %v", err)
	}
	balReq := httptest.NewRequest(http.MethodGet, "/api/v1/account/balance?user_id=user-victim-99", nil)
	balReq.Header.Set("Authorization", "Bearer "+tok)
	balRec := httptest.NewRecorder()
	h.ServeHTTP(balRec, balReq)
	if balRec.Code != http.StatusOK {
		t.Fatalf("expected 200 balance, got %d body=%s", balRec.Code, balRec.Body.String())
	}
	if ledgerFake.lastOwnerRequested != "user-real-42" {
		t.Fatalf("expected JWT user-real-42 to be enforced, got %q", ledgerFake.lastOwnerRequested)
	}
	var balPayload struct {
		UserID   string `json:"user_id"`
		Accounts []struct {
			Currency  string `json:"currency"`
			Available string `json:"available"`
			Reserved  string `json:"reserved"`
			Total     string `json:"total"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(balRec.Body.Bytes(), &balPayload); err != nil {
		t.Fatalf("decode balance: %v", err)
	}
	if balPayload.UserID != "user-real-42" || len(balPayload.Accounts) != 2 ||
		balPayload.Accounts[0].Available != "95000.25" || balPayload.Accounts[0].Total != "100000.25" {
		t.Fatalf("unexpected decimal balance payload: %+v", balPayload)
	}

	// 4. Protected WS channel denied for unauthenticated client, raw ?token= rejected, allowed with ticket / Bearer header
	gwSrv := httptest.NewServer(h)
	defer gwSrv.Close()
	wsURL := "ws" + strings.TrimPrefix(gwSrv.URL, "http") + "/ws/v1/market"

	// Raw ?token= query JWT must be rejected cleanly so tokens never hit access logs.
	_, badHTTPResp, badErr := websocket.DefaultDialer.Dial(wsURL+"?token="+tok, nil)
	if badErr == nil || badHTTPResp == nil || badHTTPResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 when passing raw ?token= in WS URL, got resp=%v err=%v", badHTTPResp, badErr)
	}
	// Invalid Bearer token rejected at HTTP upgrade
	badHdr := http.Header{"Authorization": []string{"Bearer invalid.jwt.token"}}
	_, badHdrResp, badHdrErr := websocket.DefaultDialer.Dial(wsURL, badHdr)
	if badHdrErr == nil || badHdrResp == nil || badHdrResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on invalid WS Bearer JWT, got resp=%v err=%v", badHdrResp, badHdrErr)
	}
	// Cross-site Origin rejected by WebSocket CheckOrigin
	evilHdr := http.Header{"Origin": []string{"https://evil.example.com"}}
	_, evilResp, evilErr := websocket.DefaultDialer.Dial(wsURL, evilHdr)
	if evilErr == nil || evilResp == nil || evilResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin WS dial, got resp=%v err=%v", evilResp, evilErr)
	}

	// Unauthenticated WS connects to public market, but subscribing to "account" returns UNAUTHORIZED
	anonConn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("anon WS dial: %v", err)
	}
	defer anonConn.Close()
	var ack ws.Event
	if err := anonConn.ReadJSON(&ack); err != nil || ack.Type != "connection.ack" {
		t.Fatalf("expected connection.ack, got %+v err=%v", ack, err)
	}
	if err := anonConn.WriteJSON(ws.ClientCommand{Action: "subscribe", Channels: []string{ws.ChannelAccount}}); err != nil {
		t.Fatalf("write subscribe account: %v", err)
	}
	var errEv ws.Event
	if err := anonConn.ReadJSON(&errEv); err != nil || errEv.Type != "error" {
		t.Fatalf("expected error event on unauthenticated protected channel, got %+v err=%v", errEv, err)
	}

	// Authenticated WS via single-use /api/v1/ws/ticket can subscribe to "account"
	issueTicket := func(accessTok string) string {
		tReq, _ := http.NewRequest(http.MethodPost, gwSrv.URL+"/api/v1/ws/ticket", nil)
		tReq.Header.Set("Authorization", "Bearer "+accessTok)
		tResp, tErr := http.DefaultClient.Do(tReq)
		if tErr != nil || tResp.StatusCode != http.StatusOK {
			t.Fatalf("failed issuing WS ticket: resp=%v err=%v", tResp, tErr)
		}
		defer tResp.Body.Close()
		var out struct {
			Ticket string `json:"ticket"`
		}
		_ = json.NewDecoder(tResp.Body).Decode(&out)
		if out.Ticket == "" {
			t.Fatal("empty WS ticket returned")
		}
		return out.Ticket
	}

	authTicket := issueTicket(tok)
	authConn, _, err := websocket.DefaultDialer.Dial(wsURL+"?ticket="+authTicket, nil)
	if err != nil {
		t.Fatalf("auth WS dial: %v", err)
	}
	defer authConn.Close()
	// Reusing the same single-use ticket must be rejected.
	_, reuseResp, reuseErr := websocket.DefaultDialer.Dial(wsURL+"?ticket="+authTicket, nil)
	if reuseErr == nil || reuseResp == nil || reuseResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 reusing one-time WS ticket, got resp=%v err=%v", reuseResp, reuseErr)
	}
	_ = authConn.ReadJSON(&ack)
	if err := authConn.WriteJSON(ws.ClientCommand{Action: "subscribe", Channels: []string{ws.ChannelAccount}}); err != nil {
		t.Fatalf("auth write subscribe account: %v", err)
	}
	var subAck ws.Event
	if err := authConn.ReadJSON(&subAck); err != nil || subAck.Type != "subscription.updated" {
		t.Fatalf("expected subscription.updated for authenticated WS, got %+v err=%v", subAck, err)
	}

	// 5. /api/v1/orders rejects unauthenticated 401 and forwards authenticated with verified identity
	unauthOrd := httptest.NewRecorder()
	h.ServeHTTP(unauthOrd, httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil))
	if unauthOrd.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /api/v1/orders, got %d", unauthOrd.Code)
	}
	ordReq := httptest.NewRequest(http.MethodGet, "/api/v1/orders", nil)
	ordReq.Header.Set("Authorization", "Bearer "+tok)
	ordReq.Header.Set("X-User-ID", "spoofed-victim")
	ordRec := httptest.NewRecorder()
	h.ServeHTTP(ordRec, ordReq)
	if ordRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on authenticated /api/v1/orders, got %d", ordRec.Code)
	}

	// 6. /ws/v1/orders requires valid JWT and isolates BroadcastToUser strictly
	ordersWSURL := "ws" + strings.TrimPrefix(gwSrv.URL, "http") + "/ws/v1/orders"
	_, ordWSResp, ordWSErr := websocket.DefaultDialer.Dial(ordersWSURL, nil)
	if ordWSErr == nil || ordWSResp == nil || ordWSResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on anonymous /ws/v1/orders, got resp=%v err=%v", ordWSResp, ordWSErr)
	}
	tokOther, _, _ := tm.IssueAccessToken("user-other-99", "other@tickr.dev", []string{"USER"})
	ordConnA, _, err := websocket.DefaultDialer.Dial(ordersWSURL+"?ticket="+issueTicket(tok), nil)
	if err != nil {
		t.Fatalf("dial ordConnA: %v", err)
	}
	defer ordConnA.Close()
	_ = ordConnA.ReadJSON(&ack)
	ordConnB, _, err := websocket.DefaultDialer.Dial(ordersWSURL, http.Header{"Authorization": []string{"Bearer " + tokOther}})
	if err != nil {
		t.Fatalf("dial ordConnB: %v", err)
	}
	defer ordConnB.Close()
	_ = ordConnB.ReadJSON(&ack)

	hub.BroadcastToUser("user-real-42", ws.Event{Type: "trading.orders.accepted", Version: 1, Data: map[string]string{"order_id": "ord-secret-a"}})
	_ = ordConnA.SetReadDeadline(time.Now().Add(time.Second))
	var evA ws.Event
	if err := ordConnA.ReadJSON(&evA); err != nil || evA.Type != "trading.orders.accepted" {
		t.Fatalf("expected private order event on user A WS, got %+v err=%v", evA, err)
	}
	_ = ordConnB.SetReadDeadline(time.Now().Add(80 * time.Millisecond))
	var evB ws.Event
	if err := ordConnB.ReadJSON(&evB); err == nil {
		t.Fatalf("user B leaked user A private order event: %+v", evB)
	}

	// 7. /api/v1/portfolio/* and /ws/v1/portfolio enforce strict JWT isolation
	unauthPort := httptest.NewRecorder()
	h.ServeHTTP(unauthPort, httptest.NewRequest(http.MethodGet, "/api/v1/portfolio/summary", nil))
	if unauthPort.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /api/v1/portfolio/summary, got %d", unauthPort.Code)
	}
	portReq := httptest.NewRequest(http.MethodGet, "/api/v1/portfolio/summary", nil)
	portReq.Header.Set("Authorization", "Bearer "+tok)
	portReq.Header.Set("X-User-ID", "spoofed-victim")
	portRec := httptest.NewRecorder()
	h.ServeHTTP(portRec, portReq)
	if portRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on authenticated /api/v1/portfolio/summary, got %d", portRec.Code)
	}

	portWSURL := "ws" + strings.TrimPrefix(gwSrv.URL, "http") + "/ws/v1/portfolio"
	_, pWSResp, pWSErr := websocket.DefaultDialer.Dial(portWSURL, nil)
	if pWSErr == nil || pWSResp == nil || pWSResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on anonymous /ws/v1/portfolio, got resp=%v err=%v", pWSResp, pWSErr)
	}

	// 8. /api/v1/analytics/* enforces JWT auth and forwards verified user identity
	unauthAnalytics := httptest.NewRecorder()
	h.ServeHTTP(unauthAnalytics, httptest.NewRequest(http.MethodGet, "/api/v1/analytics/backtests", nil))
	if unauthAnalytics.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /api/v1/analytics/backtests, got %d", unauthAnalytics.Code)
	}
	analyticsReq := httptest.NewRequest(http.MethodGet, "/api/v1/analytics/backtests", nil)
	analyticsReq.Header.Set("Authorization", "Bearer "+tok)
	analyticsReq.Header.Set("X-User-ID", "spoofed-victim")
	analyticsRec := httptest.NewRecorder()
	h.ServeHTTP(analyticsRec, analyticsReq)
	if analyticsRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on authenticated /api/v1/analytics/backtests, got %d", analyticsRec.Code)
	}

	// 9. WS ticket store enforces per-user cap (evicts only attacker's oldest ticket, never another user's)
	tokB, _, _ := tm.IssueAccessToken("user-victim-ws", "victim-ws@tickr.dev", []string{"USER"})
	victimTicket := issueTicket(tokB)
	attackerTickets := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		attackerTickets = append(attackerTickets, issueTicket(tok))
	}
	// Victim's ticket stays valid despite attacker spamming tickets.
	vicConn, _, vicErr := websocket.DefaultDialer.Dial(wsURL+"?ticket="+victimTicket, nil)
	if vicErr != nil {
		t.Fatalf("expected victim WS ticket to remain valid, got %v", vicErr)
	}
	vicConn.Close()
	// Attacker's oldest two tickets (0, 1) were evicted under cap=8; latest stays valid.
	if _, resp0, err0 := websocket.DefaultDialer.Dial(wsURL+"?ticket="+attackerTickets[0], nil); err0 == nil || resp0 == nil || resp0.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected attacker oldest ticket to be evicted under per-user cap, got resp=%v err=%v", resp0, err0)
	}
	latestConn, _, latestErr := websocket.DefaultDialer.Dial(wsURL+"?ticket="+attackerTickets[9], nil)
	if latestErr != nil {
		t.Fatalf("expected attacker latest ticket to remain valid, got %v", latestErr)
	}
	latestConn.Close()
}
