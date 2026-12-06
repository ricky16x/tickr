export type CurrencyCode = "INR" | "USD" | string;

export interface MoneyAmount {
  currency: CurrencyCode;
  minorUnits: string;
}

export interface AuthUser {
  id: string;
  email: string;
  display_name?: string;
  roles?: string[];
}

export interface AuthSessionState {
  accessToken: string | null;
  refreshToken: string | null;
  expiresAt: string | null;
  user: AuthUser | null;
}

export interface AuthResponse {
  access_token: string;
  refresh_token?: string | null;
  expires_at?: string | null;
  user?: AuthUser | null;
}

export interface AccountBalance {
  trading_account_id: string;
  currency: CurrencyCode;
  available: string;
  reserved: string;
  total: string;
  available_minor: number;
  reserved_minor: number;
  total_minor: number;
  status: string;
}

export interface Instrument {
  id: string;
  exchange_id: string;
  symbol: string;
  name: string;
  sector?: string;
  currency: CurrencyCode;
  tick_size_minor: number;
  lot_size: number;
  volatility_annual_bps?: number;
  drift_annual_bps?: number;
  trading_status: string;
}

export interface ExchangeSession {
  exchange_id: string;
  state: string;
  session_open?: string;
  session_close?: string;
  logical_time?: string;
}

export interface LiveQuote {
  exchange_id?: string;
  currency?: CurrencyCode;
  last?: string;
  bid?: string;
  ask?: string;
  change?: string;
  changePct?: string | number;
  volume?: number;
  scenario?: string;
  stale?: boolean;
  dir: number;
  ts?: string;
  seq?: number;
}

export interface RestQuotePayload {
  symbol: string;
  exchange_id?: string;
  currency?: CurrencyCode;
  last_price?: string;
  last_price_minor?: number;
  bid_price?: string;
  bid_price_minor?: number;
  bid_minor?: number;
  ask_price?: string;
  ask_price_minor?: number;
  ask_minor?: number;
  price_change?: string;
  price_change_minor?: number;
  change_percent?: string | number;
  volume?: number;
  scenario?: string;
  is_stale?: boolean;
  simulation_time?: string;
  updated_at?: string;
  tick_sequence?: number;
}

export interface RawCandle {
  open_time: string;
  interval?: string;
  symbol?: string;
  open?: string | number;
  high?: string | number;
  low?: string | number;
  close?: string | number;
  volume: number;
  open_minor?: number;
  high_minor?: number;
  low_minor?: number;
  close_minor?: number;
}

export interface TapeEntry {
  ts?: string;
  price?: string;
  dir: number;
  id?: string;
}

export interface BookDepthLevel {
  price: string;
  price_minor: number;
  user_quantity: number;
  synthetic_quantity: number;
  total_quantity?: number;
  order_count?: number;
}

export interface MatchingBookResponse {
  instrument_id: string;
  last_sequence?: number;
  bids: BookDepthLevel[];
  asks: BookDepthLevel[];
}

export type OrderSide = "BUY" | "SELL";
export type OrderType = "MARKET" | "LIMIT" | "STOP_MARKET" | "STOP_LIMIT";
export type TimeInForce = "DAY" | "GTC" | "IOC";
export type OrderStatus =
  | "ACCEPTED"
  | "OPEN"
  | "PARTIALLY_FILLED"
  | "FILLED"
  | "PENDING_CANCEL"
  | "CANCELLED"
  | "REJECTED"
  | "EXPIRED";

export interface SubmitOrderRequest {
  exchange_id: string;
  symbol: string;
  side: OrderSide;
  order_type: OrderType;
  time_in_force: TimeInForce;
  quantity: number;
  limit_price?: string;
  stop_price?: string;
}

export interface OrderEvent {
  id: string;
  created_at: string;
  from_status?: string;
  to_status: string;
  actor?: string;
  reason?: string;
}

export interface OrderRecord {
  order_id: string;
  exchange_id?: string;
  symbol: string;
  currency?: CurrencyCode;
  side: OrderSide | string;
  order_type: OrderType | string;
  time_in_force?: TimeInForce | string;
  quantity: number;
  filled_quantity: number;
  remaining_quantity?: number;
  limit_price?: string;
  stop_price?: string;
  avg_fill_price?: string;
  reserved_amount?: string;
  status: OrderStatus | string;
  rejection_reason?: string;
  created_at: string;
  events?: OrderEvent[];
}

export interface PortfolioAccountSummary {
  account_id: string;
  currency: CurrencyCode;
  total_equity: string;
  total_equity_minor: number | string;
  cash_total?: string;
  cash_available: string;
  cash_available_minor?: number | string;
  cash_reserved: string;
  cash_reserved_minor?: number | string;
  holdings_market_value: string;
  holdings_market_minor?: number | string;
  total_cost_basis?: string;
  realized_pnl: string;
  realized_pnl_minor?: number | string;
  unrealized_pnl: string;
  unrealized_pnl_minor?: number | string;
  open_positions_count: number;
}

export interface PositionRecord {
  instrument_id: string;
  symbol: string;
  currency: CurrencyCode;
  total_quantity: number;
  available_quantity: number;
  avg_cost: string;
  avg_cost_minor?: number | string;
  market_price: string;
  market_price_minor?: number | string;
  market_value?: string;
  market_value_minor?: number | string;
  realized_pnl?: string;
  realized_pnl_minor?: number | string;
  unrealized_pnl: string;
  unrealized_pnl_minor?: number | string;
}

export interface SettledTradeRecord {
  trade_id: string;
  executed_at: string;
  symbol: string;
  currency: CurrencyCode;
  side: OrderSide | string;
  quantity: number;
  price: string;
  price_minor?: number | string;
  notional: string;
  notional_minor?: number | string;
  realized_pnl: string;
  realized_pnl_minor?: number | string;
  settlement_status: string;
}

export interface PortfolioSnapshotPoint {
  captured_at: string;
  total_equity_minor: number | string;
}

export interface ReconciliationReport {
  run_id: string;
  status: string;
  checked_trades: number;
  checked_positions: number;
  checked_orders: number;
  discrepancy_count: number;
  repaired_count: number;
  details?: unknown;
}

export interface NotificationRecord {
  id: string;
  created_at: string;
  event_type?: string;
  title: string;
  channel: string;
  severity?: string;
  delivery_status: string;
  attempts?: number;
  last_error?: string;
}

export interface IndicatorPoint {
  timestamp?: string;
  value?: number | null;
  valid?: boolean;
  upper?: number | null;
  middle?: number | null;
  lower?: number | null;
  macd_line?: number | null;
  signal_line?: number | null;
  histogram?: number | null;
}

export interface IndicatorsResponse {
  count: number;
  symbol?: string;
  sma?: IndicatorPoint[];
  ema?: IndicatorPoint[];
  bollinger?: IndicatorPoint[];
  rsi?: IndicatorPoint[];
  macd?: IndicatorPoint[];
}

export interface BacktestMetrics {
  total_return_pct: number;
  annualized_return_pct: number;
  annualized_volatility_pct: number;
  sharpe_ratio: number;
  sortino_ratio: number;
  max_drawdown_pct: number;
  value_at_risk_95_pct: number;
  win_rate_pct?: number;
  profit_factor?: number;
  total_trades?: number;
  winning_trades?: number;
  losing_trades?: number;
  final_equity?: number;
}

export interface BacktestTrade {
  entry_time: string;
  exit_time: string;
  side: string;
  quantity: number;
  entry_price: number;
  exit_price: number;
  pnl: number;
  return_pct: number;
  exit_reason: string;
}

export interface EquityCurvePoint {
  timestamp: string;
  equity: number;
  drawdown_pct: number;
}

export interface BacktestRun {
  run_id: string;
  strategy_id?: string;
  symbol: string;
  strategy_type: string;
  status?: string;
  metrics?: BacktestMetrics;
  win_rate_pct?: number;
  profit_factor?: number;
  trades?: BacktestTrade[];
  equity_curve?: EquityCurvePoint[];
}

export interface StrategyDefinition {
  strategy_id: string;
  owner_id?: string;
  name: string;
  strategy_type: "MA_CROSSOVER" | "RSI_MEAN_REVERSION" | string;
  description?: string;
  parameters?: Record<string, number | boolean | string>;
}

export interface ComparisonEntry {
  run_id: string;
  strategy_id: string;
  symbol: string;
  rank_by_sharpe: number;
  sharpe_ratio: number;
  total_return_pct: number;
  max_drawdown_pct: number;
  win_rate_pct: number;
}

export interface StrategyComparison {
  comparison_id: string;
  best_run_id: string;
  ranked_entries: ComparisonEntry[];
}

export interface RegimeResponse {
  regime: string;
  trend: string;
  observations: number;
  drift_annualized_pct: number;
  volatility_annualized_pct: number;
  slope_per_bar: number;
  recent_drawdown_pct: number;
}

export interface RiskMetricsResponse {
  total_return_pct: number;
  annualized_return_pct: number;
  annualized_volatility_pct: number;
  sharpe_ratio: number;
  sortino_ratio: number;
  max_drawdown_pct: number;
  confidence_level?: number;
  value_at_risk_pct: number;
  volume_statistics?: {
    vwap: number;
    total_volume: number;
  };
}

export interface SimulationScenario {
  scenario_id: string;
  name: string;
  regime: string;
  symbol?: string;
  drift_annualized_pct: number;
  volatility_annualized_pct: number;
  shock_pct: number;
}

export interface AnalyticsReport {
  report_id: string;
  report_type: string;
  summary?: {
    symbol?: string;
    total_return_pct?: number;
    sharpe_ratio?: number;
    total_trades?: number;
  };
}

export interface AdminSimulationStatus {
  status: string;
  logical_time: string;
  speed_multiplier: number;
  active_scenario: string;
  tick_interval_ms: number;
  tick_sequence: number;
  prng_seed: number;
  active_instruments: number;
}

export interface WsEnvelope {
  type?: string;
  event_id?: string;
  instrument_id?: string;
  timestamp?: string;
  sequence?: number;
  data?: Record<string, unknown>;
}
