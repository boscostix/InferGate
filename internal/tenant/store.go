// Package tenant stores tenant policies, credential digests and request history.
package tenant

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/boscostix/InferGate/migrations"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Store struct{ db *pgxpool.Pool }

func Open(ctx context.Context, dsn string) (*Store, error) {
	db, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err = migrations.Apply(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db}, nil
}
func (s *Store) Close() { s.db.Close() }

type Policy struct {
	Name    string   `json:"name"`
	Status  string   `json:"status"`
	Models  []string `json:"allowed_models"`
	RPM     int      `json:"requests_per_minute"`
	TPM     int      `json:"tokens_per_minute"`
	Routing string   `json:"routing_policy"`
	Budget  *int64   `json:"monthly_budget_microusd"`
}
type Tenant struct {
	ID string `json:"id"`
	Policy
	CreatedAt time.Time `json:"created_at"`
}

const columns = "t.id::text,t.name,t.status,t.allowed_models,t.requests_per_minute,t.tokens_per_minute,t.routing_policy,t.monthly_budget_microusd,t.created_at"

func (t *Tenant) fields() []any {
	return []any{&t.ID, &t.Name, &t.Status, &t.Models, &t.RPM, &t.TPM, &t.Routing, &t.Budget, &t.CreatedAt}
}

func (s *Store) Create(ctx context.Context, p Policy) (Tenant, error) {
	t := Tenant{Policy: p}
	err := s.db.QueryRow(ctx, `INSERT INTO tenants(name,status,allowed_models,requests_per_minute,tokens_per_minute,routing_policy,monthly_budget_microusd)
 VALUES($1,$2,$3,$4,$5,$6,$7) RETURNING id::text,created_at`, p.Name, p.Status, p.Models, p.RPM, p.TPM, p.Routing, p.Budget).Scan(&t.ID, &t.CreatedAt)
	return t, err
}

func (s *Store) Update(ctx context.Context, id string, patch func(*Policy) error) (Tenant, error) {
	var t Tenant
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, "SELECT "+columns+" FROM tenants t WHERE t.id=$1 FOR UPDATE", id).Scan(t.fields()...); err != nil {
			return err
		}
		if err := patch(&t.Policy); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE tenants SET name=$2,status=$3,allowed_models=$4,requests_per_minute=$5,tokens_per_minute=$6,routing_policy=$7,monthly_budget_microusd=$8 WHERE id=$1`, t.ID, t.Name, t.Status, t.Models, t.RPM, t.TPM, t.Routing, t.Budget)
		return err
	})
	return t, err
}

func (s *Store) List(ctx context.Context) ([]Tenant, error) {
	rows, err := s.db.Query(ctx, "SELECT "+columns+" FROM tenants t ORDER BY created_at,id")
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Tenant, error) {
		var t Tenant
		err := row.Scan(t.fields()...)
		return t, err
	})
}

type Credential struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

func digest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

const prefixLen = 15

func (s *Store) Issue(ctx context.Context, id string) (Credential, error) {
	// Random bearer secrets have 256 bits of entropy. Only the prefix and
	// SHA-256 digest leave this function for storage.
	var raw [32]byte
	rand.Read(raw[:])
	key := "ig_" + base64.RawURLEncoding.EncodeToString(raw[:])
	var keyID string
	err := s.db.QueryRow(ctx, `INSERT INTO api_keys(tenant_id,key_prefix,key_hash)
 SELECT id,$2,$3 FROM tenants WHERE id=$1 RETURNING id::text`, id, key[:prefixLen], digest(key)).Scan(&keyID)
	if err != nil {
		return Credential{}, err
	}
	return Credential{keyID, key}, nil
}

func (s *Store) Revoke(ctx context.Context, id string) error {
	tag, err := s.db.Exec(ctx, "UPDATE api_keys SET revoked_at=COALESCE(revoked_at,now()) WHERE id=$1", id)
	if err == nil && tag.RowsAffected() == 0 {
		return pgx.ErrNoRows
	}
	return err
}

var ErrDisabled = errors.New("disabled tenant")

func (s *Store) Authenticate(ctx context.Context, key string) (Tenant, error) {
	if len(key) != 46 || !strings.HasPrefix(key, "ig_") {
		return Tenant{}, pgx.ErrNoRows
	}
	var t Tenant
	var hash string
	err := s.db.QueryRow(ctx, "SELECT "+columns+`, k.key_hash FROM tenants t JOIN api_keys k ON k.tenant_id=t.id
 WHERE k.key_prefix=$1 AND k.revoked_at IS NULL`, key[:prefixLen]).Scan(append(t.fields(), &hash)...)
	if err != nil {
		return Tenant{}, err
	}
	if subtle.ConstantTimeCompare([]byte(hash), []byte(digest(key))) != 1 {
		return Tenant{}, pgx.ErrNoRows
	}
	if t.Status != "enabled" {
		return Tenant{}, ErrDisabled
	}
	return t, nil
}
