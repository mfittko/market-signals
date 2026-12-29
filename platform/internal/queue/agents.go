package queue

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/mfittko/market-signals/platform/internal/db"
)

// ErrUnknownStrategy: the agent names a strategy that does not exist or has every version archived.
var ErrUnknownStrategy = errors.New("unknown or archived strategy")

func (s *Store) UpsertAgent(ctx context.Context, a Agent) error {
	b, _ := json.Marshal(a.Budgets.WithDefaults())
	return db.Write(ctx, s.DB, func(tx *sql.Tx) error { return upsertAgentTx(ctx, tx, a, b, jsonList(a.AllowedTools)) })
}

// jsonList is the stored form of a list. A nil list binds SQL NULL, so the NOT NULL column refuses it.
func jsonList(v []string) any {
	if v == nil {
		return nil
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func upsertAgentTx(ctx context.Context, tx *sql.Tx, a Agent, b []byte, tools any) error {
	if a.StrategyName != "" {
		// An agent may only point at a strategy that has a live version. Archiving runs in db.Write too, so the
		// check and an archive never interleave.
		var live bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM strategies WHERE name=$1 AND NOT archived)`, a.StrategyName).Scan(&live); err != nil {
			return err
		}
		if !live {
			return ErrUnknownStrategy
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO agents (id,name,instrument,granularity,runtime,model,strategy_name,allowed_tools,budgets,enabled)
		VALUES ($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),$8,$9,$10)
		ON CONFLICT (id) DO UPDATE SET name=$2, instrument=$3, granularity=$4, runtime=$5, model=NULLIF($6,''),
		  strategy_name=NULLIF($7,''), allowed_tools=$8, budgets=$9, enabled=$10`,
		a.ID, a.Name, a.Instrument, a.Granularity, a.Runtime, a.Model, a.StrategyName, tools, string(b), a.Enabled)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO sessions (agent_id) VALUES ($1) ON CONFLICT (agent_id) DO NOTHING`, a.ID); err != nil {
		return err
	}
	return nil
}

const agentCols = `id,name,instrument,granularity,runtime,COALESCE(model,''),COALESCE(strategy_name,''),allowed_tools,budgets,enabled`

type scanner interface{ Scan(dest ...any) error }

// scanAgent reads allowed_tools and budgets as the JSON text SQLite stores.
func scanAgent(r scanner) (Agent, error) {
	var a Agent
	var tools, b []byte
	if err := r.Scan(&a.ID, &a.Name, &a.Instrument, &a.Granularity, &a.Runtime, &a.Model, &a.StrategyName, &tools, &b, &a.Enabled); err != nil {
		return a, err
	}
	_ = json.Unmarshal(tools, &a.AllowedTools)
	_ = json.Unmarshal(b, &a.Budgets)
	a.Budgets = a.Budgets.WithDefaults()
	return a, nil
}

func (s *Store) ListAgents(ctx context.Context) ([]Agent, error) {
	return ReadAgents(ctx, s.DB)
}

// ReadAgents lists the agents through the database or the transaction of the caller.
func ReadAgents(ctx context.Context, q rowQuerier) ([]Agent, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+agentCols+` FROM agents ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Agent{}
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetAgent(ctx context.Context, id string) (Agent, error) {
	a, err := scanAgent(s.DB.QueryRowContext(ctx, `SELECT `+agentCols+` FROM agents WHERE id=$1`, id))
	if err != nil {
		return a, ErrNotFound
	}
	return a, nil
}

func (s *Store) SetEnabled(ctx context.Context, id string, enabled bool) error {
	return db.Write(ctx, s.DB, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE agents SET enabled=$2 WHERE id=$1`, id, enabled)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}
