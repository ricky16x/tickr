package server

import (
	"context"
	"time"

	"tickr/apps/market-simulation/market-data-api/internal/service"
	"tickr/apps/market-simulation/market-data-api/internal/stream"
	apperrors "tickr/pkg/errors"
	commonv1 "tickr/shared/gen/go/common/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// GRPCServer implements marketv1.MarketDataServiceServer.
type GRPCServer struct {
	marketv1.UnimplementedMarketDataServiceServer
	repo        service.Repository
	broadcaster *stream.Broadcaster
}

// NewGRPCServer constructs a MarketDataService gRPC server.
func NewGRPCServer(repo service.Repository, broadcaster *stream.Broadcaster) *GRPCServer {
	return &GRPCServer{repo: repo, broadcaster: broadcaster}
}

func (s *GRPCServer) ListExchanges(ctx context.Context, _ *marketv1.ListExchangesRequest) (*marketv1.ListExchangesResponse, error) {
	items, err := s.repo.ListExchanges(ctx)
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := &marketv1.ListExchangesResponse{Exchanges: make([]*marketv1.Exchange, 0, len(items))}
	for _, ex := range items {
		out.Exchanges = append(out.Exchanges, &marketv1.Exchange{
			ExchangeId: ex.ExchangeID, Name: ex.Name, Currency: ex.Currency,
			Timezone: ex.Timezone, SessionOpen: ex.SessionOpen, SessionClose: ex.SessionClose, Status: ex.Status,
		})
	}
	return out, nil
}

func (s *GRPCServer) ListInstruments(ctx context.Context, req *marketv1.ListInstrumentsRequest) (*marketv1.ListInstrumentsResponse, error) {
	items, err := s.repo.ListInstruments(ctx, req.GetExchangeId(), req.GetTradingStatus())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := &marketv1.ListInstrumentsResponse{Instruments: make([]*marketv1.Instrument, 0, len(items))}
	for _, inst := range items {
		out.Instruments = append(out.Instruments, toProtoInstrument(inst))
	}
	return out, nil
}

func (s *GRPCServer) GetInstrument(ctx context.Context, req *marketv1.GetInstrumentRequest) (*marketv1.GetInstrumentResponse, error) {
	inst, err := s.repo.GetInstrument(ctx, req.GetExchangeId(), req.GetSymbol())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &marketv1.GetInstrumentResponse{Instrument: toProtoInstrument(inst)}, nil
}

func (s *GRPCServer) GetQuote(ctx context.Context, req *marketv1.GetQuoteRequest) (*marketv1.GetQuoteResponse, error) {
	q, err := s.repo.GetQuote(ctx, req.GetExchangeId(), req.GetSymbol())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	return &marketv1.GetQuoteResponse{Quote: toProtoQuote(q)}, nil
}

func (s *GRPCServer) GetQuoteHistory(ctx context.Context, req *marketv1.GetQuoteHistoryRequest) (*marketv1.GetQuoteHistoryResponse, error) {
	hq := service.HistoryQuery{
		ExchangeID: req.GetExchangeId(),
		Symbol:     req.GetSymbol(),
		Limit:      int(req.GetLimit()),
		Offset:     int(req.GetOffset()),
		From:       protoTimePtr(req.GetFromTime()),
		To:         protoTimePtr(req.GetToTime()),
	}
	items, total, err := s.repo.GetQuoteHistory(ctx, hq)
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := &marketv1.GetQuoteHistoryResponse{
		Quotes: make([]*marketv1.Quote, 0, len(items)),
		Total:  int32(total),
	}
	for _, q := range items {
		out.Quotes = append(out.Quotes, toProtoQuote(q))
	}
	return out, nil
}

func (s *GRPCServer) GetHistoricalData(ctx context.Context, req *marketv1.GetHistoricalDataRequest) (*marketv1.GetHistoricalDataResponse, error) {
	hq := service.HistoryQuery{
		ExchangeID: req.GetExchangeId(),
		Symbol:     req.GetSymbol(),
		Interval:   req.GetInterval(),
		Limit:      int(req.GetLimit()),
		Offset:     int(req.GetOffset()),
		From:       protoTimePtr(req.GetFromTime()),
		To:         protoTimePtr(req.GetToTime()),
	}
	quotes, _, err := s.repo.GetQuoteHistory(ctx, hq)
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	candles, err := s.repo.GetCandles(ctx, hq)
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	resp := &marketv1.GetHistoricalDataResponse{
		Quotes:  make([]*marketv1.Quote, 0, len(quotes)),
		Candles: make([]*marketv1.Candle, 0, len(candles)),
	}
	for _, q := range quotes {
		resp.Quotes = append(resp.Quotes, toProtoQuote(q))
	}
	for _, c := range candles {
		resp.Candles = append(resp.Candles, toProtoCandle(c))
	}
	return resp, nil
}

func (s *GRPCServer) GetCandles(ctx context.Context, req *marketv1.GetCandlesRequest) (*marketv1.GetCandlesResponse, error) {
	hq := service.HistoryQuery{
		ExchangeID: req.GetExchangeId(),
		Symbol:     req.GetSymbol(),
		Interval:   req.GetInterval(),
		Limit:      int(req.GetLimit()),
		Offset:     int(req.GetOffset()),
		From:       protoTimePtr(req.GetFromTime()),
		To:         protoTimePtr(req.GetToTime()),
	}
	items, err := s.repo.GetCandles(ctx, hq)
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := &marketv1.GetCandlesResponse{Candles: make([]*marketv1.Candle, 0, len(items))}
	for _, c := range items {
		out.Candles = append(out.Candles, toProtoCandle(c))
	}
	return out, nil
}

func (s *GRPCServer) GetOrderBook(ctx context.Context, req *marketv1.GetOrderBookRequest) (*marketv1.GetOrderBookResponse, error) {
	b, err := s.repo.GetOrderBook(ctx, req.GetExchangeId(), req.GetSymbol(), int(req.GetDepth()))
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := &marketv1.GetOrderBookResponse{
		ExchangeId:     b.ExchangeID,
		Symbol:         b.Symbol,
		Sequence:       b.Sequence,
		SimulationTime: timestamppb.New(b.SimulationTime),
		Bids:           make([]*marketv1.OrderBookLevel, 0, len(b.Bids)),
		Asks:           make([]*marketv1.OrderBookLevel, 0, len(b.Asks)),
	}
	for _, lvl := range b.Bids {
		out.Bids = append(out.Bids, &marketv1.OrderBookLevel{
			Price: &commonv1.Money{Currency: b.Currency, MinorUnits: lvl.PriceMinor, Scale: 2}, Quantity: lvl.Quantity, IsSynthetic: lvl.IsSynthetic,
		})
	}
	for _, lvl := range b.Asks {
		out.Asks = append(out.Asks, &marketv1.OrderBookLevel{
			Price: &commonv1.Money{Currency: b.Currency, MinorUnits: lvl.PriceMinor, Scale: 2}, Quantity: lvl.Quantity, IsSynthetic: lvl.IsSynthetic,
		})
	}
	return out, nil
}

func (s *GRPCServer) GetSessions(ctx context.Context, req *marketv1.GetSessionsRequest) (*marketv1.GetSessionsResponse, error) {
	items, err := s.repo.GetSessions(ctx, req.GetExchangeId())
	if err != nil {
		return nil, apperrors.ToGRPCError(err)
	}
	out := &marketv1.GetSessionsResponse{Sessions: make([]*marketv1.MarketSession, 0, len(items))}
	for _, sess := range items {
		out.Sessions = append(out.Sessions, &marketv1.MarketSession{
			ExchangeId: sess.ExchangeID, Timezone: sess.Timezone, SessionOpen: sess.SessionOpen,
			SessionClose: sess.SessionClose, State: sess.State, LogicalTime: timestamppb.New(sess.LogicalTime),
		})
	}
	return out, nil
}

func (s *GRPCServer) StreamQuotes(req *marketv1.StreamQuotesRequest, streamSrv marketv1.MarketDataService_StreamQuotesServer) error {
	if s.broadcaster == nil {
		return apperrors.ToGRPCError(apperrors.New(apperrors.CodeUnavailable, "quote streaming broadcaster not initialized"))
	}
	ch, unsub := s.broadcaster.Subscribe(req.GetInstrumentIds())
	defer unsub()

	ctx := streamSrv.Context()
	for {
		select {
		case <-ctx.Done():
			return nil
		case msg, ok := <-ch:
			if !ok {
				return nil
			}
			if err := streamSrv.Send(msg); err != nil {
				return err
			}
		}
	}
}

func toProtoInstrument(inst service.InstrumentDTO) *marketv1.Instrument {
	return &marketv1.Instrument{
		Id: inst.ID, ExchangeId: inst.ExchangeID, Symbol: inst.Symbol, Name: inst.Name,
		Sector: inst.Sector, Currency: inst.Currency, TickSizeMinor: inst.TickSizeMinor,
		LotSize: inst.LotSize, BasePrice: &commonv1.Money{Currency: inst.Currency, MinorUnits: inst.BasePriceMinor, Scale: 2},
		VolatilityAnnualBps: inst.VolatilityAnnualBPS, DriftAnnualBps: inst.DriftAnnualBPS, TradingStatus: inst.TradingStatus,
	}
}

func toProtoQuote(q service.QuoteDTO) *marketv1.Quote {
	return &marketv1.Quote{
		ExchangeId: q.ExchangeID, Symbol: q.Symbol,
		LastPrice:      &commonv1.Money{Currency: q.Currency, MinorUnits: q.LastPriceMinor, Scale: 2},
		BidPrice:       &commonv1.Money{Currency: q.Currency, MinorUnits: q.BidPriceMinor, Scale: 2},
		AskPrice:       &commonv1.Money{Currency: q.Currency, MinorUnits: q.AskPriceMinor, Scale: 2},
		PriceChange:    &commonv1.Money{Currency: q.Currency, MinorUnits: q.PriceChangeMinor, Scale: 2},
		ChangePercent:  q.ChangePercent,
		IsStale:        q.IsStale,
		Volume:         q.Volume,
		TickSequence:   q.TickSequence,
		Scenario:       q.Scenario,
		SimulationTime: timestamppb.New(q.SimulationTime),
	}
}

func toProtoCandle(c service.CandleDTO) *marketv1.Candle {
	return &marketv1.Candle{
		OpenTime:  timestamppb.New(c.OpenTime),
		EndTime:   timestamppb.New(c.EndTime),
		Open:      &commonv1.Money{Currency: c.Currency, MinorUnits: c.OpenMinor, Scale: 2},
		High:      &commonv1.Money{Currency: c.Currency, MinorUnits: c.HighMinor, Scale: 2},
		Low:       &commonv1.Money{Currency: c.Currency, MinorUnits: c.LowMinor, Scale: 2},
		Close:     &commonv1.Money{Currency: c.Currency, MinorUnits: c.CloseMinor, Scale: 2},
		Volume:    c.Volume,
		TickCount: c.TickCount,
	}
}

func protoTimePtr(ts *timestamppb.Timestamp) *time.Time {
	if ts == nil || !ts.IsValid() {
		return nil
	}
	t := ts.AsTime().UTC()
	return &t
}
