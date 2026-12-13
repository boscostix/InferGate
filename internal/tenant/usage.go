package tenant

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

type Attempt struct {
	Number                  int
	Provider, Model, Status string
	Started                 time.Time
	Elapsed                 time.Duration
	Input, Output           *int
	Cost                    *int64
}

// Request is scoped to one handler. It carries no prompt or response data.
type Request struct {
	ID         string
	Started    time.Time
	FirstToken *int64
}

func (s *Store) Begin(ctx context.Context, id, alias string, started time.Time) (*Request, error) {
	r := &Request{Started: started}
	err := s.db.QueryRow(ctx, `INSERT INTO requests(tenant_id,requested_model,status,created_at) VALUES($1,$2,'pending',$3) RETURNING id::text`, id, alias, started).Scan(&r.ID)
	return r, err
}

func (s *Store) Record(ctx context.Context, id string, a Attempt) error {
	source := "unknown"
	if a.Input != nil && a.Output != nil {
		source = "reported"
	}
	_, err := s.db.Exec(ctx, `INSERT INTO provider_attempts(request_id,attempt_number,provider_id,resolved_model,input_tokens,output_tokens,estimated_cost_microusd,usage_source,status,latency_ms,created_at)
 VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		id, a.Number, a.Provider, a.Model, a.Input, a.Output, a.Cost, source, a.Status, a.Elapsed.Milliseconds(), a.Started)
	return err
}

func (s *Store) Finish(ctx context.Context, r *Request, status string) error {
	now := time.Now()
	_, err := s.db.Exec(ctx, `UPDATE requests SET status=$2,latency_ms=$3,time_to_first_token_ms=$4,completed_at=$5 WHERE id=$1`, r.ID, status, now.Sub(r.Started).Milliseconds(), r.FirstToken, now)
	return err
}

type Usage struct {
	Incomplete int64  `json:"incomplete_requests"`
	TenantID   string `json:"tenant_id"`
	Requests   int64  `json:"requests"`
	Attempts   int64  `json:"provider_attempts"`
	Cached     int64  `json:"cache_hits"`
	Unknown    int64  `json:"unknown_usage_attempts"`
	Unpriced   int64  `json:"unpriced_attempts"`
	Input      int64  `json:"input_tokens"`
	Output     int64  `json:"output_tokens"`
	Cost       int64  `json:"estimated_cost_microusd"`
}

func (s *Store) Usage(ctx context.Context, id string) ([]Usage, error) {
	// A retry adds cost but never increases the logical request count.
	rows, err := s.db.Query(ctx, `SELECT r.tenant_id::text,count(DISTINCT r.id),count(a.id),
 count(DISTINCT r.id) FILTER (WHERE r.status='cached'),
 count(DISTINCT r.id) FILTER (WHERE r.status IN ('pending','accounting_incomplete')),
 count(a.id) FILTER (WHERE a.usage_source='unknown'),
 count(a.id) FILTER (WHERE a.estimated_cost_microusd IS NULL),
 COALESCE(sum(a.input_tokens),0),COALESCE(sum(a.output_tokens),0),COALESCE(sum(a.estimated_cost_microusd),0)
 FROM requests r LEFT JOIN provider_attempts a ON a.request_id=r.id
 WHERE ($1::uuid IS NULL OR r.tenant_id=$1) GROUP BY r.tenant_id ORDER BY r.tenant_id`, optionalID(id))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Usage, error) {
		var u Usage
		err := row.Scan(&u.TenantID, &u.Requests, &u.Attempts, &u.Cached, &u.Incomplete, &u.Unknown, &u.Unpriced, &u.Input, &u.Output, &u.Cost)
		return u, err
	})
}

func optionalID(id string) any {
	if id == "" {
		return nil
	}
	return id
}
