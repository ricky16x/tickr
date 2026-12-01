#!/usr/bin/env bash
set -euo pipefail

DIRECTION="${1:-up}"
if [[ "${DIRECTION}" != "up" && "${DIRECTION}" != "down" ]]; then
  echo "Usage: $0 [up|down]" >&2
  exit 1
fi

if [ -f .env ]; then
  set -a
  # shellcheck disable=SC1091
  source .env
  set +a
fi

PG_USER="${POSTGRES_USER:-tickr}"

declare -A DOMAIN_DBS=(
  ["market_simulation"]="tickr_market_sim"
  ["trading"]="tickr_trading"
  ["ledger"]="tickr_ledger"
)

for domain in market_simulation trading ledger; do
  db="${DOMAIN_DBS[$domain]}"
  dir="infrastructure/postgres/migrations/${domain}"
  if [ ! -d "${dir}" ]; then
    continue
  fi
  echo "==> Applying ${DIRECTION} migrations for domain '${domain}' (db: ${db})..."
  if [ "${DIRECTION}" = "up" ]; then
    files=$(find "${dir}" -maxdepth 1 -name "*.up.sql" | sort)
  else
    files=$(find "${dir}" -maxdepth 1 -name "*.down.sql" | sort -r)
  fi
  for f in ${files}; do
    echo "    -> ${f}"
    docker compose exec -T postgres psql -v ON_ERROR_STOP=1 -U "${PG_USER}" -d "${db}" < "${f}"
  done
done
