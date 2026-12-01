-- TICKR PostgreSQL Initialization Script
-- Creates domain-separated databases to enforce service ownership boundaries:
--   1. tickr_market_sim: Market simulation metadata, instruments, candles, market events
--   2. tickr_trading:    Users, trading accounts, orders, executions, positions, outbox
--   3. tickr_ledger:     Double-entry ledger accounts, transactions, entries, reservations, settlements

SELECT 'CREATE DATABASE tickr_market_sim'
WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'tickr_market_sim')\gexec

SELECT 'CREATE DATABASE tickr_trading'
WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'tickr_trading')\gexec

SELECT 'CREATE DATABASE tickr_ledger'
WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'tickr_ledger')\gexec
