// Package recovery reconstructs deterministic per-instrument order-book state
// from PostgreSQL snapshots and subsequent command/event history.
package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tickr/apps/trading-platform/matching-engine/internal/matching"
)

// RecoverAll reconstructs all known instrument engines from latest valid snapshots and
// deterministic replay of subsequent matching_commands, verifying book invariants for every instrument.
func RecoverAll(ctx context.Context, pool *pgxpool.Pool) ([]*matching.InstrumentEngine, error) {
	rows, err := pool.Query(ctx, `
		SELECT DISTINCT instrument_id FROM (
			SELECT instrument_id FROM order_book_snapshots
			UNION
			SELECT instrument_id FROM matching_commands
		) AS instruments
		ORDER BY instrument_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("list recoverable instruments: %w", err)
	}
	defer rows.Close()

	var instruments []string
	for rows.Next() {
		var inst string
		if err := rows.Scan(&inst); err != nil {
			return nil, err
		}
		instruments = append(instruments, inst)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	engines := make([]*matching.InstrumentEngine, 0, len(instruments))
	for _, inst := range instruments {
		eng, err := RecoverInstrument(ctx, pool, inst)
		if err != nil {
			return nil, fmt.Errorf("recover instrument %s: %w", inst, err)
		}
		engines = append(engines, eng)
	}
	return engines, nil
}

// RecoverInstrument restores one instrument from its latest snapshot + command replay.
func RecoverInstrument(ctx context.Context, pool *pgxpool.Pool, instrumentID string) (*matching.InstrumentEngine, error) {
	var rawSnap []byte
	var eng *matching.InstrumentEngine
	var snapSeq int64

	err := pool.QueryRow(ctx, `
		SELECT snapshot_payload, last_sequence
		FROM order_book_snapshots
		WHERE instrument_id = $1
		ORDER BY last_sequence DESC, created_at DESC
		LIMIT 1`, instrumentID,
	).Scan(&rawSnap, &snapSeq)
	if err == nil {
		var snap matching.EngineSnapshot
		if err := json.Unmarshal(rawSnap, &snap); err != nil {
			return nil, fmt.Errorf("decode snapshot: %w", err)
		}
		eng, err = matching.RestoreFromSnapshot(snap)
		if err != nil {
			return nil, fmt.Errorf("restore snapshot: %w", err)
		}
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("query latest snapshot: %w", err)
	}

	// Load prior processed command results at or before snapSeq for idempotency dedup on restart.
	if eng != nil {
		seedRows, err := pool.Query(ctx, `
			SELECT command_id, result_payload
			FROM matching_commands
			WHERE instrument_id = $1 AND sequence_number <= $2
			ORDER BY sequence_number DESC
			LIMIT 2000`, instrumentID, snapSeq)
		if err != nil {
			return nil, fmt.Errorf("query snapshot command history: %w", err)
		}
		seedMap := make(map[string]matching.CommandResult)
		for seedRows.Next() {
			var cid string
			var rawRes []byte
			if err := seedRows.Scan(&cid, &rawRes); err != nil {
				seedRows.Close()
				return nil, err
			}
			var cr matching.CommandResult
			if err := json.Unmarshal(rawRes, &cr); err == nil {
				seedMap[cid] = cr
			}
		}
		seedRows.Close()
		eng.SeedProcessedCommands(seedMap)
	}

	// Replay every command strictly after snapSeq in authoritative sequence order.
	replayRows, err := pool.Query(ctx, `
		SELECT command_id, payload, sequence_number
		FROM matching_commands
		WHERE instrument_id = $1 AND sequence_number > $2
		ORDER BY sequence_number ASC`, instrumentID, snapSeq)
	if err != nil {
		return nil, fmt.Errorf("query replay commands: %w", err)
	}
	defer replayRows.Close()

	for replayRows.Next() {
		var cid string
		var rawCmd []byte
		var seq int64
		if err := replayRows.Scan(&cid, &rawCmd, &seq); err != nil {
			return nil, err
		}
		var cmd matching.Command
		if err := json.Unmarshal(rawCmd, &cmd); err != nil {
			return nil, fmt.Errorf("unmarshal replay command %s: %w", cid, err)
		}
		if eng == nil {
			eng = matching.NewInstrumentEngine(instrumentID, cmd.ExchangeID, cmd.Symbol, cmd.Currency)
		}
		res := eng.ApplyCommand(cmd)
		if res.SequenceNumber != seq {
			return nil, fmt.Errorf("replay sequence divergence for %s: expected %d got %d", cid, seq, res.SequenceNumber)
		}
	}
	if err := replayRows.Err(); err != nil {
		return nil, err
	}

	if eng == nil {
		return matching.NewInstrumentEngine(instrumentID, "", "", ""), nil
	}
	if err := eng.Book().VerifyInvariants(); err != nil {
		return nil, fmt.Errorf("post-recovery invariant check failed: %w", err)
	}
	return eng, nil
}
