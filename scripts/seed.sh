#!/usr/bin/env bash
set -euo pipefail

if [ -f .env ]; then
  set -a
  # shellcheck disable=SC1091
  source .env
  set +a
fi

PG_USER="${POSTGRES_USER:-tickr}"
echo "==> Seeding tickr_market_sim (idempotent)..."
docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U "${PG_USER}" -d tickr_market_sim < infrastructure/postgres/migrations/market_simulation/000003_seed_markets_instruments.up.sql
echo "==> Seed completed."
