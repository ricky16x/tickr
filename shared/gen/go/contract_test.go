package gen_test

import (
	"testing"

	commonv1 "tickr/shared/gen/go/common/v1"
	marketv1 "tickr/shared/gen/go/market/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestGeneratedProtoRoundTrip(t *testing.T) {
	quote := &marketv1.Quote{
		ExchangeId: "NSE-SIM",
		Symbol:     "RELIANCE",
		LastPrice:  &commonv1.Money{Currency: "INR", MinorUnits: 295050, Scale: 2},
		BidPrice:   &commonv1.Money{Currency: "INR", MinorUnits: 295000, Scale: 2},
		AskPrice:   &commonv1.Money{Currency: "INR", MinorUnits: 295100, Scale: 2},
		Volume:     12500,
		Scenario:   "NORMAL",
		SimulationTime: timestamppb.Now(),
	}

	raw, err := proto.Marshal(quote)
	if err != nil {
		t.Fatalf("proto.Marshal failed: %v", err)
	}

	var decoded marketv1.Quote
	if err := proto.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("proto.Unmarshal failed: %v", err)
	}
	if decoded.GetSymbol() != "RELIANCE" || decoded.GetLastPrice().GetMinorUnits() != 295050 {
		t.Fatalf("unexpected decoded quote: %+v", &decoded)
	}
}
