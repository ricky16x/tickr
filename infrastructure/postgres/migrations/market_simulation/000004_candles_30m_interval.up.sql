-- Extend candles interval_code check constraint to include 30m intervals.
ALTER TABLE candles DROP CONSTRAINT IF EXISTS candles_interval_code_check;
ALTER TABLE candles ADD CONSTRAINT candles_interval_code_check
    CHECK (interval_code IN ('1m', '5m', '15m', '30m', '1h', '1d'));
