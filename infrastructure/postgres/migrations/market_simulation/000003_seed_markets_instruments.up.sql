-- Seed NSE-SIM (Indian simulated exchange), US-SIM (US simulated exchange),
-- 16 initial instruments, 6 market scenarios, and default simulation configuration.

INSERT INTO markets (exchange_id, name, currency, timezone, session_open, session_close, status)
VALUES
    ('NSE-SIM', 'National Simulated Exchange (India)', 'INR', 'Asia/Kolkata', '09:15:00', '15:30:00', 'ACTIVE'),
    ('US-SIM', 'US Simulated Equities Exchange', 'USD', 'America/New_York', '09:30:00', '16:00:00', 'ACTIVE')
ON CONFLICT (exchange_id) DO NOTHING;

INSERT INTO instruments (
    id, exchange_id, symbol, name, sector, currency,
    tick_size_minor, lot_size, base_price_minor, volatility_annual_bps, drift_annual_bps, trading_status
)
VALUES
    -- NSE-SIM (prices in paise, 100 paise = 1 INR)
    ('NSE-SIM:RELIANCE',  'NSE-SIM', 'RELIANCE',  'Reliance Industries Sim',      'Energy',             'INR', 5, 1, 294500, 2200,  850, 'ACTIVE'),
    ('NSE-SIM:TCS',       'NSE-SIM', 'TCS',       'Tata Consultancy Sim',         'Technology',         'INR', 5, 1, 412000, 1900,  900, 'ACTIVE'),
    ('NSE-SIM:INFY',      'NSE-SIM', 'INFY',      'Infosys Sim',                  'Technology',         'INR', 5, 1, 186500, 2100,  800, 'ACTIVE'),
    ('NSE-SIM:HDFCBANK',  'NSE-SIM', 'HDFCBANK',  'HDFC Bank Sim',                'Financial Services', 'INR', 5, 1, 174200, 1800,  750, 'ACTIVE'),
    ('NSE-SIM:ICICIBANK', 'NSE-SIM', 'ICICIBANK', 'ICICI Bank Sim',               'Financial Services', 'INR', 5, 1, 129800, 2000,  820, 'ACTIVE'),
    ('NSE-SIM:SBIN',      'NSE-SIM', 'SBIN',      'State Bank of India Sim',      'Financial Services', 'INR', 5, 1,  83400, 2500,  780, 'ACTIVE'),
    ('NSE-SIM:ITC',       'NSE-SIM', 'ITC',       'ITC Limited Sim',              'Consumer Staples',   'INR', 5, 1,  48200, 1600,  700, 'ACTIVE'),
    ('NSE-SIM:WIPRO',     'NSE-SIM', 'WIPRO',     'Wipro Limited Sim',            'Technology',         'INR', 5, 1,  57600, 2300,  720, 'ACTIVE'),

    -- US-SIM (prices in cents, 100 cents = 1 USD)
    ('US-SIM:AAPL',  'US-SIM', 'AAPL',  'Apple Inc. Sim',               'Technology',         'USD', 1, 1, 22850, 2100,  950, 'ACTIVE'),
    ('US-SIM:MSFT',  'US-SIM', 'MSFT',  'Microsoft Corp. Sim',          'Technology',         'USD', 1, 1, 42400, 2000, 1000, 'ACTIVE'),
    ('US-SIM:NVDA',  'US-SIM', 'NVDA',  'NVIDIA Corp. Sim',             'Semiconductors',     'USD', 1, 1, 13850, 3800, 1400, 'ACTIVE'),
    ('US-SIM:AMZN',  'US-SIM', 'AMZN',  'Amazon.com Inc. Sim',          'Consumer Cyclical',  'USD', 1, 1, 21040, 2600, 1050, 'ACTIVE'),
    ('US-SIM:TSLA',  'US-SIM', 'TSLA',  'Tesla Inc. Sim',               'Automotive',         'USD', 1, 1, 34520, 4500, 1100, 'ACTIVE'),
    ('US-SIM:META',  'US-SIM', 'META',  'Meta Platforms Inc. Sim',      'Communication',      'USD', 1, 1, 59200, 2900, 1150, 'ACTIVE'),
    ('US-SIM:GOOGL', 'US-SIM', 'GOOGL', 'Alphabet Inc. Sim',            'Communication',      'USD', 1, 1, 17320, 2400,  920, 'ACTIVE'),
    ('US-SIM:AMD',   'US-SIM', 'AMD',   'Advanced Micro Devices Sim',   'Semiconductors',     'USD', 1, 1, 14180, 3600, 1100, 'ACTIVE')
ON CONFLICT (id) DO NOTHING;

INSERT INTO simulation_scenarios (
    scenario_code, name, description, drift_offset_bps, volatility_multiplier, spread_multiplier, liquidity_multiplier
)
VALUES
    ('NORMAL',          'Normal Market',    'Baseline GBM drift and volatility regime',               0, 1.00, 1.00, 1.00),
    ('BULL_MARKET',     'Bull Market',      'Positive drift regime with tight spreads',            1800, 0.90, 0.85, 1.25),
    ('BEAR_MARKET',     'Bear Market',      'Negative drift with moderately wider spreads',       -1800, 1.25, 1.30, 0.80),
    ('HIGH_VOLATILITY', 'High Volatility',  'Elevated stochastic volatility and wide spreads',        0, 2.20, 2.00, 0.55),
    ('MARKET_CRASH',    'Market Crash',     'Severe negative drift, volatility spike, thin book', -5500, 3.00, 3.20, 0.30),
    ('RECOVERY_RALLY',  'Recovery Rally',   'Strong rebound drift with elevated volatility',       3200, 1.50, 1.20, 0.95)
ON CONFLICT (scenario_code) DO NOTHING;

-- 2026-12-01T04:00:00Z = 09:30:00 IST (NSE-SIM OPEN), 23:00:00 EST (US-SIM CLOSED)
INSERT INTO simulation_configs (
    id, status, speed_multiplier, tick_interval_ms, active_scenario, prng_seed, tick_sequence, logical_time
)
VALUES
    ('default', 'STOPPED', 1.0, 250, 'NORMAL', 42026, 0, '2026-12-01T04:00:00Z')
ON CONFLICT (id) DO NOTHING;

INSERT INTO market_sessions (exchange_id, state, logical_time)
VALUES
    ('NSE-SIM', 'OPEN',   '2026-12-01T04:00:00Z'),
    ('US-SIM',  'CLOSED', '2026-12-01T04:00:00Z')
ON CONFLICT (exchange_id) DO NOTHING;
