package cache

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Test-only helpers moved verbatim from production (#140): the production
// report path uses the bulk LookupAll query, ListStale classification, and
// RunGCWithOptions; these single-symbol/legacy forms existed only for tests.

// lookupForTest returns the cached summary and sync state for one canonical
// symbol ID. Production counterpart: LookupAll.
func (c *Cache) lookupForTest(ctx context.Context, id string) (Cached, error) {
	sym, err := c.workingSymbol(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Cached{State: StateMissing}, nil
	}
	if err != nil {
		return Cached{}, err
	}
	state := c.classify(ctx, sym)
	out := Cached{State: state, DepsChanged: state == StateSoftStale}
	if state == StateNotEligible || state == StateMissing {
		return out, nil
	}
	summary, hash, err := c.cachedForState(ctx, sym, state)
	if err != nil {
		return Cached{}, err
	}
	out.Summary = summary
	if hash != "" {
		c.touch(hash)
		if err := c.queryRowContext(ctx,
			"SELECT model_id FROM "+c.summaryTable("summary_cache")+" WHERE content_hash = ? AND prompt_version = ?",
			hash, PromptVersion).Scan(&out.ModelID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Cached{}, err
		}
	}
	return out, nil
}

// stateOfForTest classifies one working symbol. Production counterpart:
// ListStale / LookupAll state computation.
func (c *Cache) stateOfForTest(ctx context.Context, id string) (SyncState, error) {
	var state string
	query := "SELECT " + c.stateExpr() + " FROM working_symbols w WHERE w.id = ?"
	args := []any{PromptVersion, PromptVersion, PromptVersion, PromptVersion, id}
	if where, rootArgs := c.rootCondition("w"); where != "" {
		query += " AND " + where
		args = append(args, rootArgs...)
	}
	err := c.db.QueryRowContext(ctx, query, args...).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("symbol not found: %s", id)
	}
	return SyncState(state), err
}

// runGCForTest evicts with legacy RunGC arguments (zero ttl/capacity keeps
// the old "delete everything unreferenced" behavior). Production
// counterpart: RunGCWithOptions.
func (c *Cache) runGCForTest(ctx context.Context, now time.Time, ttl time.Duration, capacity int) error {
	if capacity < 0 {
		capacity = 0
	}
	_, err := c.runGCOptions(ctx, now, gcParams{
		ttl: ttl, ttlEnabled: true,
		capacity: capacity, capacityEnabled: true,
	})
	return err
}
