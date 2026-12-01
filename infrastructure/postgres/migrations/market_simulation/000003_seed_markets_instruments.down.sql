DELETE FROM market_sessions WHERE exchange_id IN ('NSE-SIM', 'US-SIM');
DELETE FROM simulation_configs WHERE id = 'default';
DELETE FROM simulation_scenarios WHERE scenario_code IN ('NORMAL', 'BULL_MARKET', 'BEAR_MARKET', 'HIGH_VOLATILITY', 'MARKET_CRASH', 'RECOVERY_RALLY');
DELETE FROM instruments WHERE exchange_id IN ('NSE-SIM', 'US-SIM');
DELETE FROM markets WHERE exchange_id IN ('NSE-SIM', 'US-SIM');
