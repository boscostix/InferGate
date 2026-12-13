package tenant

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func database(t *testing.T) *Store {
	t.Helper()
	url := os.Getenv("INFERGATE_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("INFERGATE_TEST_DATABASE_URL required for PostgreSQL tests")
	}
	s, err := Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestCredentialLifecycle(t *testing.T) {
	s := database(t)
	other := database(t)
	ctx := t.Context()
	a, err := s.Create(ctx, Policy{Name: "test", Status: "enabled", Models: []string{"auto"}, RPM: 1, TPM: 50, Routing: "adaptive"})
	if err != nil {
		t.Fatal(err)
	}
	k, err := s.Issue(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	var hash, prefix string
	if err := s.db.QueryRow(ctx, "SELECT key_hash,key_prefix FROM api_keys WHERE id=$1", k.ID).Scan(&hash, &prefix); err != nil || hash != digest(k.Key) || len(prefix) != prefixLen || !strings.HasPrefix(k.Key, prefix) {
		t.Fatal("unexpected stored key format", err)
	}
	if _, err := other.Authenticate(ctx, prefix+strings.Repeat(".", len(k.Key)-prefixLen)); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("accepted wrong secret")
	}
	if x, err := other.Authenticate(ctx, k.Key); err != nil || x.ID != a.ID {
		t.Fatal("cross-replica auth", err)
	}
	if _, err := s.Update(ctx, a.ID, func(p *Policy) error { p.Status = "disabled"; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Authenticate(ctx, k.Key); !errors.Is(err, ErrDisabled) {
		t.Fatal("accepted disabled tenant")
	}
	if err := s.Revoke(ctx, k.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Authenticate(ctx, k.Key); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal("accepted revoked key")
	}
}

func TestUsage(t *testing.T) {
	s := database(t)
	ctx := t.Context()
	a, err := s.Create(ctx, Policy{Name: "usage", Status: "enabled", Models: []string{"auto"}, RPM: 10, TPM: 100, Routing: "adaptive"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r, err := s.Begin(ctx, a.ID, "auto", now)
	if err != nil {
		t.Fatal(err)
	}
	in, out, cost := 5, 6, int64(33)
	for _, att := range []Attempt{
		{Number: 1, Provider: "primary", Model: "m", Started: now, Status: "failed"},
		{Number: 2, Provider: "backup", Model: "m", Started: now, Status: "success", Input: &in, Output: &out, Cost: &cost},
	} {
		if err := s.Record(ctx, r.ID, att); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Finish(ctx, r, "success"); err != nil {
		t.Fatal(err)
	}
	totals, err := s.Usage(ctx, a.ID)
	if err != nil || len(totals) != 1 {
		t.Fatal("usage lookup", err)
	}
	u := totals[0]
	if u.Requests != 1 || u.Attempts != 2 || u.Unknown != 1 || u.Unpriced != 1 || u.Input != 5 || u.Output != 6 || u.Cost != 33 {
		t.Fatalf("wrong totals: %+v", u)
	}
}
