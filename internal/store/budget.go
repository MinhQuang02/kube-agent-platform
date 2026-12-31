package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// LeaseRequest asks for a lease of a budget for one pod.
type LeaseRequest struct {
	BudgetUID string
	Namespace string
	Budget    string
	// Subject is empty for shared budgets and the agent's name for per-agent
	// budgets.
	Subject string
	Agent   string
	// Holder identifies the pod, by its UID.
	Holder string

	// PeriodStart is the start of the current period.
	PeriodStart time.Time
	// ClaimPeriod is the period of the reported consumption; zero means the
	// current period.
	ClaimPeriod time.Time
	// ConsumedCost and ConsumedTokens are the pod's cumulative consumption
	// in ClaimPeriod.
	ConsumedCost   int64
	ConsumedTokens int64
	// Release returns the pod's unused allocation without granting more.
	Release bool

	// LimitCost and LimitTokens are the budget's limits; nil if unlimited.
	LimitCost   *int64
	LimitTokens *int64
	TTL         time.Duration
}

// LeaseResult is the pod's allocation for the current period.
type LeaseResult struct {
	// AllocatedCost and AllocatedTokens are the cumulative amounts the pod
	// may consume in the period; nil for unlimited dimensions.
	AllocatedCost   *int64
	AllocatedTokens *int64
	ExpiresAt       time.Time
	// UsedCost and UsedTokens are the consumption of all pods in the period.
	UsedCost   int64
	UsedTokens int64
	// Exhausted reports that nothing more can be allocated.
	Exhausted bool
}

// grantSize returns the amount to add to a lease, given the limit and the
// amount that is neither consumed nor allocated to other pods. Grants shrink
// as the budget approaches its limit, which bounds how much pods can hold
// without using it.
func grantSize(limit, remaining int64) int64 {
	if remaining <= 0 {
		return 0
	}
	floor := max(limit/1000, 1)
	ceiling := max(limit/20, 1)
	return min(max(remaining/8, floor), ceiling, remaining)
}

// Lease records the consumption a pod reports and allocates it a further
// amount of the budget. Reports are cumulative, so a retried request does not
// count consumption twice.
func (s *Store) Lease(ctx context.Context, req LeaseRequest) (LeaseResult, error) {
	now := s.now()
	var res LeaseResult
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		consumedCost, consumedTokens := req.ConsumedCost, req.ConsumedTokens
		if !req.ClaimPeriod.IsZero() && !req.ClaimPeriod.Equal(req.PeriodStart) {
			// Consumption reported for a past period closes the pod's lease
			// of that period; the new period starts from zero.
			if err := s.closeHolder(ctx, tx, req, req.ClaimPeriod, now); err != nil {
				return err
			}
			consumedCost, consumedTokens = 0, 0
		}
		if err := lockLedger(ctx, tx, req, req.PeriodStart); err != nil {
			return err
		}
		var holderCost, holderTokens int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO kap_budget_holders (budget_uid, subject, period_start, holder, agent, consumed_cost, consumed_tokens, expires_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (budget_uid, subject, period_start, holder) DO UPDATE SET
			    consumed_cost   = greatest(kap_budget_holders.consumed_cost, EXCLUDED.consumed_cost),
			    consumed_tokens = greatest(kap_budget_holders.consumed_tokens, EXCLUDED.consumed_tokens)
			RETURNING consumed_cost, consumed_tokens`,
			req.BudgetUID, req.Subject, req.PeriodStart, req.Holder, req.Agent, consumedCost, consumedTokens, now,
		).Scan(&holderCost, &holderTokens); err != nil {
			return err
		}

		var spentCost, spentTokens, heldCost, heldTokens int64
		if err := tx.QueryRow(ctx, `
			SELECT coalesce(sum(consumed_cost), 0)::bigint,
			       coalesce(sum(consumed_tokens), 0)::bigint,
			       coalesce(sum(greatest(allocated_cost - consumed_cost, 0)) FILTER (WHERE holder <> $4 AND expires_at > $5), 0)::bigint,
			       coalesce(sum(greatest(allocated_tokens - consumed_tokens, 0)) FILTER (WHERE holder <> $4 AND expires_at > $5), 0)::bigint
			FROM kap_budget_holders WHERE budget_uid = $1 AND subject = $2 AND period_start = $3`,
			req.BudgetUID, req.Subject, req.PeriodStart, req.Holder, now,
		).Scan(&spentCost, &spentTokens, &heldCost, &heldTokens); err != nil {
			return err
		}

		res.UsedCost, res.UsedTokens = spentCost, spentTokens

		allocCost, allocTokens := holderCost, holderTokens
		expires := now
		if !req.Release {
			expires = now.Add(req.TTL)
			if req.LimitCost != nil {
				remaining := *req.LimitCost - spentCost - heldCost
				res.Exhausted = res.Exhausted || remaining <= 0
				allocCost = holderCost + grantSize(*req.LimitCost, remaining)
			}
			if req.LimitTokens != nil {
				remaining := *req.LimitTokens - spentTokens - heldTokens
				res.Exhausted = res.Exhausted || remaining <= 0
				allocTokens = holderTokens + grantSize(*req.LimitTokens, remaining)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE kap_budget_holders SET allocated_cost = $5, allocated_tokens = $6, expires_at = $7
			WHERE budget_uid = $1 AND subject = $2 AND period_start = $3 AND holder = $4`,
			req.BudgetUID, req.Subject, req.PeriodStart, req.Holder, allocCost, allocTokens, expires); err != nil {
			return err
		}
		if req.LimitCost != nil {
			res.AllocatedCost = &allocCost
		}
		if req.LimitTokens != nil {
			res.AllocatedTokens = &allocTokens
		}
		res.ExpiresAt = expires
		return nil
	})
	return res, err
}

// lockLedger creates the ledger of a period if needed and locks it, which
// serializes allocations from the same budget.
func lockLedger(ctx context.Context, tx pgx.Tx, req LeaseRequest, period time.Time) error {
	if _, err := tx.Exec(ctx, `INSERT INTO kap_budget_ledgers (budget_uid, subject, period_start, namespace, budget)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING`,
		req.BudgetUID, req.Subject, period, req.Namespace, req.Budget); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT 1 FROM kap_budget_ledgers WHERE budget_uid = $1 AND subject = $2 AND period_start = $3 FOR UPDATE`,
		req.BudgetUID, req.Subject, period)
	return err
}

// closeHolder records the final consumption of a pod in a past period and
// returns its unused allocation.
func (s *Store) closeHolder(ctx context.Context, tx pgx.Tx, req LeaseRequest, period, now time.Time) error {
	if err := lockLedger(ctx, tx, req, period); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO kap_budget_holders (budget_uid, subject, period_start, holder, agent, consumed_cost, consumed_tokens,
		    allocated_cost, allocated_tokens, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $6, $7, $8)
		ON CONFLICT (budget_uid, subject, period_start, holder) DO UPDATE SET
		    consumed_cost    = greatest(kap_budget_holders.consumed_cost, EXCLUDED.consumed_cost),
		    consumed_tokens  = greatest(kap_budget_holders.consumed_tokens, EXCLUDED.consumed_tokens),
		    allocated_cost   = greatest(kap_budget_holders.consumed_cost, EXCLUDED.consumed_cost),
		    allocated_tokens = greatest(kap_budget_holders.consumed_tokens, EXCLUDED.consumed_tokens),
		    expires_at       = EXCLUDED.expires_at`,
		req.BudgetUID, req.Subject, period, req.Holder, req.Agent, req.ConsumedCost, req.ConsumedTokens, now)
	return err
}

// BudgetUsage is the consumption of a budget's subject in a period.
type BudgetUsage struct {
	Subject        string
	CostMicros     int64
	Tokens         int64
	AlertedPercent int
}

// BudgetUsage returns the consumption of every subject of a budget in a
// period.
func (s *Store) BudgetUsage(ctx context.Context, budgetUID string, periodStart time.Time) ([]BudgetUsage, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT l.subject, coalesce(sum(h.consumed_cost), 0)::bigint, coalesce(sum(h.consumed_tokens), 0)::bigint, l.alerted_percent
		FROM kap_budget_ledgers l
		LEFT JOIN kap_budget_holders h USING (budget_uid, subject, period_start)
		WHERE l.budget_uid = $1 AND l.period_start = $2
		GROUP BY l.subject, l.alerted_percent
		ORDER BY l.subject`, budgetUID, periodStart)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BudgetUsage, error) {
		var u BudgetUsage
		err := row.Scan(&u.Subject, &u.CostMicros, &u.Tokens, &u.AlertedPercent)
		return u, err
	})
}

// MarkAlerted records that an alert threshold of a subject's budget was
// reported. It returns false if the threshold, or a higher one, was already
// reported, so that each threshold is reported once across server replicas.
func (s *Store) MarkAlerted(ctx context.Context, budgetUID, subject string, periodStart time.Time, percent int) (bool, error) {
	err := s.pool.QueryRow(ctx, `UPDATE kap_budget_ledgers SET alerted_percent = $4
		WHERE budget_uid = $1 AND subject = $2 AND period_start = $3 AND alerted_percent < $4
		RETURNING alerted_percent`, budgetUID, subject, periodStart, percent).Scan(&percent)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
