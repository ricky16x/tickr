// TICKR MongoDB Initialization and Index Script
// MongoDB owns flexible document domains ONLY:
//   - backtest_runs
//   - strategy_definitions
//   - simulation_scenarios
//   - analytics_reports
//   - strategy_comparisons
// Authoritative financial balances, orders, trades, and positions remain strictly in PostgreSQL.

const dbName = process.env.MONGO_DATABASE || "tickr_analytics";
const tickrDb = db.getSiblingDB(dbName);

function ensureCollection(name, validator) {
  const existing = tickrDb.getCollectionInfos({ name });
  if (existing.length === 0) {
    tickrDb.createCollection(name, {
      validator,
      validationLevel: "strict",
      validationAction: "error",
    });
  } else {
    tickrDb.runCommand({
      collMod: name,
      validator,
      validationLevel: "strict",
      validationAction: "error",
    });
  }
}

ensureCollection("backtest_runs", {
  $jsonSchema: {
    bsonType: "object",
    required: ["run_id", "strategy_id", "owner_id", "schema_version", "status", "created_at"],
    properties: {
      run_id: { bsonType: "string" },
      strategy_id: { bsonType: "string" },
      owner_id: { bsonType: "string" },
      schema_version: { bsonType: "int", minimum: 1 },
      status: { enum: ["PENDING", "RUNNING", "COMPLETED", "FAILED"] },
      created_at: { bsonType: "date" },
      updated_at: { bsonType: "date" },
    },
  },
});
tickrDb.backtest_runs.createIndex({ run_id: 1 }, { unique: true, name: "ux_backtest_runs_run_id" });
tickrDb.backtest_runs.createIndex({ owner_id: 1, created_at: -1 }, { name: "ix_backtest_runs_owner_created" });
tickrDb.backtest_runs.createIndex({ strategy_id: 1, created_at: -1 }, { name: "ix_backtest_runs_strategy" });

ensureCollection("strategy_definitions", {
  $jsonSchema: {
    bsonType: "object",
    required: ["strategy_id", "owner_id", "name", "schema_version", "created_at"],
    properties: {
      strategy_id: { bsonType: "string" },
      owner_id: { bsonType: "string" },
      name: { bsonType: "string" },
      schema_version: { bsonType: "int", minimum: 1 },
      created_at: { bsonType: "date" },
      updated_at: { bsonType: "date" },
    },
  },
});
tickrDb.strategy_definitions.createIndex({ strategy_id: 1 }, { unique: true, name: "ux_strategy_definitions_id" });
tickrDb.strategy_definitions.createIndex({ owner_id: 1, name: 1 }, { name: "ix_strategy_definitions_owner_name" });

ensureCollection("simulation_scenarios", {
  $jsonSchema: {
    bsonType: "object",
    required: ["scenario_id", "name", "regime", "schema_version", "created_at"],
    properties: {
      scenario_id: { bsonType: "string" },
      name: { bsonType: "string" },
      regime: {
        enum: ["NORMAL", "BULL_MARKET", "BEAR_MARKET", "HIGH_VOLATILITY", "MARKET_CRASH", "RECOVERY_RALLY"],
      },
      schema_version: { bsonType: "int", minimum: 1 },
      created_at: { bsonType: "date" },
      updated_at: { bsonType: "date" },
    },
  },
});
tickrDb.simulation_scenarios.createIndex({ scenario_id: 1 }, { unique: true, name: "ux_simulation_scenarios_id" });
tickrDb.simulation_scenarios.createIndex({ regime: 1 }, { name: "ix_simulation_scenarios_regime" });

ensureCollection("analytics_reports", {
  $jsonSchema: {
    bsonType: "object",
    required: ["report_id", "owner_id", "report_type", "schema_version", "created_at"],
    properties: {
      report_id: { bsonType: "string" },
      owner_id: { bsonType: "string" },
      report_type: { bsonType: "string" },
      schema_version: { bsonType: "int", minimum: 1 },
      created_at: { bsonType: "date" },
    },
  },
});
tickrDb.analytics_reports.createIndex({ report_id: 1 }, { unique: true, name: "ux_analytics_reports_id" });
tickrDb.analytics_reports.createIndex({ owner_id: 1, created_at: -1 }, { name: "ix_analytics_reports_owner_created" });

ensureCollection("strategy_comparisons", {
  $jsonSchema: {
    bsonType: "object",
    required: ["comparison_id", "owner_id", "run_ids", "schema_version", "created_at"],
    properties: {
      comparison_id: { bsonType: "string" },
      owner_id: { bsonType: "string" },
      run_ids: { bsonType: "array", minItems: 2 },
      schema_version: { bsonType: "int", minimum: 1 },
      created_at: { bsonType: "date" },
    },
  },
});
tickrDb.strategy_comparisons.createIndex({ comparison_id: 1 }, { unique: true, name: "ux_strategy_comparisons_id" });
tickrDb.strategy_comparisons.createIndex({ owner_id: 1, created_at: -1 }, { name: "ix_strategy_comparisons_owner_created" });

print("Initialized TICKR MongoDB collections and indexes in database: " + dbName);
