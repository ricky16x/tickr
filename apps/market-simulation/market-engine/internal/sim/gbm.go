package sim

import (
	"hash/fnv"
	"math"
	"math/rand/v2"
)

const tradingSecondsPerYear = 252.0 * 6.5 * 3600.0

// instrumentState tracks per-instrument deterministic PRNG, price, and volatility regime state.
// Each instrument state is owned by at most one worker execution at a time per tick step.
type instrumentState struct {
	spec             InstrumentSpec
	rng              *rand.Rand
	lastPriceMinor   int64
	regimeVolMult    float64
	pendingShockBPS  int32
	shockDecayTicks  int
}

func newInstrumentState(spec InstrumentSpec, masterSeed int64) *instrumentState {
	price := spec.InitialPriceMinor
	if price <= 0 {
		price = spec.BasePriceMinor
	}
	return &instrumentState{
		spec:           spec,
		rng:            newDeterministicRNG(masterSeed, spec.ID),
		lastPriceMinor: roundToTick(price, spec.TickSizeMinor),
		regimeVolMult:  1.0,
	}
}

func newDeterministicRNG(masterSeed int64, instrumentID string) *rand.Rand {
	h := fnv.New64a()
	_, _ = h.Write([]byte(instrumentID))
	stream := h.Sum64() ^ 0x9e3779b97f4a7c15
	return rand.New(rand.NewPCG(uint64(masterSeed), stream))
}

// stepPrice advances the instrument price using Geometric Brownian Motion with
// mean-reverting volatility clustering, active scenario modifiers, and any applied price shock.
func (s *instrumentState) stepPrice(dtSeconds float64, scen ScenarioParams) (newPrice int64, volume int64, effectiveVol float64) {
	// Mean-reverting volatility clustering (Ornstein-Uhlenbeck style multiplier in [0.6, 2.8])
	volShock := s.rng.NormFloat64() * 0.05
	s.regimeVolMult = clamp(0.96*s.regimeVolMult+0.04*1.0+volShock, 0.6, 2.8)

	baseMu := float64(s.spec.DriftAnnualBPS+scen.DriftOffsetBPS) / 10000.0
	baseSigma := (float64(s.spec.VolatilityAnnualBPS) / 10000.0) * scen.VolatilityMultiplier * s.regimeVolMult

	dt := math.Max(dtSeconds, 0.001) / tradingSecondsPerYear
	z := s.rng.NormFloat64()

	logReturn := (baseMu-0.5*baseSigma*baseSigma)*dt + baseSigma*math.Sqrt(dt)*z

	if s.pendingShockBPS != 0 {
		logReturn += float64(s.pendingShockBPS) / 10000.0
		s.pendingShockBPS = 0
		s.shockDecayTicks = 6
	}

	rawNext := float64(s.lastPriceMinor) * math.Exp(logReturn)
	nextMinor := roundToTick(int64(math.Round(rawNext)), s.spec.TickSizeMinor)
	if nextMinor < s.spec.TickSizeMinor {
		nextMinor = s.spec.TickSizeMinor
	}
	s.lastPriceMinor = nextMinor

	// Synthetic volume scales with volatility regime, shocks, and randomized log-normal noise
	volFactor := 1.0 + math.Abs(z)*0.65 + (s.regimeVolMult-1.0)*0.5
	if s.shockDecayTicks > 0 {
		volFactor *= 2.2
		s.shockDecayTicks--
	}
	baseVol := float64(s.spec.LotSize) * 150.0 * scen.LiquidityMultiplier
	volume = int64(math.Max(1, math.Round(baseVol*volFactor*(0.5+s.rng.Float64()))))

	return nextMinor, volume, baseSigma
}

// buildSyntheticOrderBook generates multi-level bid/ask depth around midMinor.
// Every level is explicitly marked IsSynthetic=true and represents synthetic liquidity only.
func (s *instrumentState) buildSyntheticOrderBook(midMinor int64, effectiveVol float64, scen ScenarioParams, levels int) (bidTop, askTop int64, bids, asks []BookLevel) {
	if levels <= 0 {
		levels = 5
	}
	tick := maxInt64(1, s.spec.TickSizeMinor)

	// Base half-spread in bps scales with volatility and scenario spread multiplier
	halfSpreadBps := math.Max(2.0, (effectiveVol*100.0)*0.12*scen.SpreadMultiplier)
	if s.shockDecayTicks > 0 {
		halfSpreadBps *= 1.8
	}
	halfSpreadMinor := int64(math.Round(float64(midMinor) * (halfSpreadBps / 10000.0)))
	if halfSpreadMinor < tick {
		halfSpreadMinor = tick
	}
	halfSpreadMinor = roundToTick(halfSpreadMinor, tick)

	bestBid := roundToTick(midMinor-halfSpreadMinor, tick)
	if bestBid < tick {
		bestBid = tick
	}
	bestAsk := roundToTick(midMinor+halfSpreadMinor, tick)
	if bestAsk <= bestBid {
		bestAsk = bestBid + tick
	}

	bids = make([]BookLevel, 0, levels)
	asks = make([]BookLevel, 0, levels)
	for lvl := 0; lvl < levels; lvl++ {
		offset := int64(lvl) * tick * maxInt64(1, int64(math.Ceil(scen.SpreadMultiplier)))
		bidPx := bestBid - offset
		if bidPx < tick {
			bidPx = tick
		}
		askPx := bestAsk + offset

		depthScale := scen.LiquidityMultiplier * float64(lvl+1)
		bidQty := int64(math.Max(1, math.Round(float64(s.spec.LotSize)*80.0*depthScale*(0.7+0.6*s.rng.Float64()))))
		askQty := int64(math.Max(1, math.Round(float64(s.spec.LotSize)*80.0*depthScale*(0.7+0.6*s.rng.Float64()))))

		bids = append(bids, BookLevel{PriceMinor: bidPx, Quantity: bidQty, IsSynthetic: true})
		asks = append(asks, BookLevel{PriceMinor: askPx, Quantity: askQty, IsSynthetic: true})
	}

	return bestBid, bestAsk, bids, asks
}

func roundToTick(price, tickSize int64) int64 {
	if tickSize <= 1 {
		if price < 1 {
			return 1
		}
		return price
	}
	rem := price % tickSize
	rounded := price - rem
	if rem*2 >= tickSize {
		rounded += tickSize
	}
	if rounded < tickSize {
		return tickSize
	}
	return rounded
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
