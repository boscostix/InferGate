package tenant

import (
	"errors"
	"os"
	"strings"
	"testing"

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
