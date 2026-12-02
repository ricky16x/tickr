#!/bin/sh
# One-shot migration runner executed inside the `migrate` compose service (postgres client image).
# Applies *.up.sql in lexical order for each domain database; all migrations are idempotent.
set -eu

: "${PGHOST:=postgres}"
: "${PGUSER:=tickr}"
export PGHOST PGUSER PGPASSWORD

apply() {
  domain="$1"; db="$2"
  dir="/migrations/${domain}"
  [ -d "$dir" ] || return 0
  echo "==> ${domain} -> ${db}"
  for f in $(find "$dir" -maxdepth 1 -name '*.up.sql' | sort); do
    echo "    $f"
    psql -v ON_ERROR_STOP=1 -q -d "$db" -f "$f"
  done
}

apply market_simulation tickr_market_sim
apply trading tickr_trading
apply ledger tickr_ledger
echo "==> migrations complete"
