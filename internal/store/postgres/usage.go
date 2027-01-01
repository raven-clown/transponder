package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/raven-clown/transponder/internal/store"
)

var _ store.UsageAdminStore = (*DB)(nil)

// RecordUsage stores one usage record.
func (db *DB) RecordUsage(ctx context.Context, r store.UsageRecord) error {
	teams, err := json.Marshal(nonNil(r.Teams))
	if err != nil {
		return err
	}
	_, err = db.q(ctx).Exec(ctx, `INSERT INTO usage
		(org_id, time, request_id, user_id, teams, key, project, route, provider, model, endpoint,
		 input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_nusd,
		 estimated, status, latency_ms, fallbacks)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)`,
		r.OrgID, r.Time.UnixMilli(), r.RequestID, r.User, teams, r.Key, r.Project, r.Route,
		r.Provider, r.Model, r.Endpoint, r.InputTokens, r.OutputTokens, r.CacheReadTokens,
		r.CacheWriteTokens, r.ReasoningTokens, r.CostNUSD, r.Estimated, r.Status, r.Latency.Milliseconds(), r.Fallbacks)
	return err
}

// RecentUsage returns up to limit records for orgID, newest first.
func (db *DB) RecentUsage(ctx context.Context, orgID string, limit int) ([]store.UsageRecord, error) {
	rows, err := db.q(ctx).Query(ctx, `SELECT org_id, time, request_id, user_id, teams, key, project,
		route, provider, model, endpoint, input_tokens, output_tokens, cache_read_tokens,
		cache_write_tokens, reasoning_tokens, cost_nusd, estimated, status, latency_ms, fallbacks
		FROM usage WHERE org_id = $1 ORDER BY time DESC, id DESC LIMIT $2`, orgID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.UsageRecord
	for rows.Next() {
		var (
			r      store.UsageRecord
			at, ms int64
			teams  []byte
		)
		if err := rows.Scan(&r.OrgID, &at, &r.RequestID, &r.User, &teams, &r.Key, &r.Project,
			&r.Route, &r.Provider, &r.Model, &r.Endpoint, &r.InputTokens, &r.OutputTokens,
			&r.CacheReadTokens, &r.CacheWriteTokens, &r.ReasoningTokens, &r.CostNUSD, &r.Estimated, &r.Status, &ms,
			&r.Fallbacks); err != nil {
			return nil, err
		}
		r.Time = time.UnixMilli(at)
		r.Latency = time.Duration(ms) * time.Millisecond
		if err := json.Unmarshal(teams, &r.Teams); err != nil {
			return nil, err
		}
		if len(r.Teams) == 0 {
			r.Teams = nil
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// usageFilter holds the conditions q selects records by.
func usageFilter(q store.UsageQuery) *filter {
	f := newFilter("org_id", q.OrgID)
	f.eq("user_id", q.User)
	f.eq("key", q.Key)
	f.eq("project", q.Project)
	f.timeRange(q.From, q.To)
	f.before(q.BeforeID)
	if q.Team != "" {
		f.conds = append(f.conds, "teams ? "+f.arg(q.Team))
	}
	return f
}

// ListUsage implements store.UsageAdminStore.
func (db *DB) ListUsage(ctx context.Context, q store.UsageQuery) ([]store.UsageRecord, error) {
	f := usageFilter(q)
	rows, err := db.q(ctx).Query(ctx, `SELECT id, org_id, time, request_id, user_id, teams, key, project,
		route, provider, model, endpoint, input_tokens, output_tokens, cache_read_tokens,
		cache_write_tokens, reasoning_tokens, cost_nusd, estimated, status, latency_ms, fallbacks
		FROM usage WHERE `+f.where()+` ORDER BY id DESC LIMIT `+f.arg(q.Limit), f.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.UsageRecord
	for rows.Next() {
		var (
			r      store.UsageRecord
			at, ms int64
			teams  []byte
		)
		if err := rows.Scan(&r.ID, &r.OrgID, &at, &r.RequestID, &r.User, &teams, &r.Key, &r.Project,
			&r.Route, &r.Provider, &r.Model, &r.Endpoint, &r.InputTokens, &r.OutputTokens,
			&r.CacheReadTokens, &r.CacheWriteTokens, &r.ReasoningTokens, &r.CostNUSD, &r.Estimated, &r.Status, &ms,
			&r.Fallbacks); err != nil {
			return nil, err
		}
		r.Time = time.UnixMilli(at)
		r.Latency = time.Duration(ms) * time.Millisecond
		if err := json.Unmarshal(teams, &r.Teams); err != nil {
			return nil, err
		}
		if len(r.Teams) == 0 {
			r.Teams = nil
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// usageGroups are the SQL of store.UsageGroups.
var usageGroups = map[string]string{
	"day":      "to_char(to_timestamp(time / 1000) AT TIME ZONE 'UTC', 'YYYY-MM-DD')",
	"key":      "key",
	"model":    "model",
	"project":  "project",
	"provider": "provider",
	"route":    "route",
	"team":     "team",
	"user":     "user_id",
}

// SumUsage implements store.UsageAdminStore.
func (db *DB) SumUsage(ctx context.Context, q store.UsageQuery, groupBy string) ([]store.UsageTotal, error) {
	group, ok := usageGroups[groupBy]
	if !ok {
		return nil, fmt.Errorf("unknown usage group %q", groupBy)
	}
	from := "usage"
	if groupBy == "team" {
		from += ", jsonb_array_elements_text(teams) AS team"
	}
	f := usageFilter(q)
	// The sum of a BIGINT column is NUMERIC.
	rows, err := db.q(ctx).Query(ctx, `SELECT `+group+`, COUNT(*), SUM(input_tokens)::BIGINT,
		SUM(output_tokens)::BIGINT, SUM(cache_read_tokens)::BIGINT, SUM(cache_write_tokens)::BIGINT,
		SUM(reasoning_tokens)::BIGINT, SUM(cost_nusd)::BIGINT
		FROM `+from+` WHERE `+f.where()+` GROUP BY 1`, f.args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.UsageTotal
	for rows.Next() {
		var t store.UsageTotal
		if err := rows.Scan(&t.Group, &t.Requests, &t.InputTokens, &t.OutputTokens, &t.CacheReadTokens,
			&t.CacheWriteTokens, &t.ReasoningTokens, &t.CostNUSD); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// filter builds a WHERE clause with numbered placeholders.
type filter struct {
	conds []string
	args  []any
}

func newFilter(orgColumn, orgID string) *filter {
	f := &filter{}
	f.conds = append(f.conds, orgColumn+" = "+f.arg(orgID))
	return f
}

func (f *filter) arg(v any) string {
	f.args = append(f.args, v)
	return "$" + strconv.Itoa(len(f.args))
}

// eq adds column = v unless v is empty.
func (f *filter) eq(column, v string) {
	if v != "" {
		f.conds = append(f.conds, column+" = "+f.arg(v))
	}
}

func (f *filter) timeRange(from, to time.Time) {
	if !from.IsZero() {
		f.conds = append(f.conds, "time >= "+f.arg(from.UnixMilli()))
	}
	if !to.IsZero() {
		f.conds = append(f.conds, "time < "+f.arg(to.UnixMilli()))
	}
}

func (f *filter) before(id int64) {
	if id > 0 {
		f.conds = append(f.conds, "id < "+f.arg(id))
	}
}

func (f *filter) where() string { return strings.Join(f.conds, " AND ") }

// UsageSince calls fn for each of orgID's records from since on, oldest first, with the fields
// the limiter needs to rebuild its counters.
func (db *DB) UsageSince(ctx context.Context, orgID string, since time.Time, fn func(store.UsageRecord) error) error {
	rows, err := db.q(ctx).Query(ctx, `SELECT time, user_id, teams, key, input_tokens, output_tokens,
		cache_read_tokens, cache_write_tokens, reasoning_tokens, cost_nusd
		FROM usage WHERE org_id = $1 AND time >= $2 ORDER BY time, id`, orgID, since.UnixMilli())
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		r := store.UsageRecord{OrgID: orgID}
		var at int64
		var teams []byte
		if err := rows.Scan(&at, &r.User, &teams, &r.Key, &r.InputTokens, &r.OutputTokens,
			&r.CacheReadTokens, &r.CacheWriteTokens, &r.ReasoningTokens, &r.CostNUSD); err != nil {
			return err
		}
		r.Time = time.UnixMilli(at).UTC()
		if err := json.Unmarshal(teams, &r.Teams); err != nil {
			return err
		}
		if err := fn(r); err != nil {
			return err
		}
	}
	return rows.Err()
}
