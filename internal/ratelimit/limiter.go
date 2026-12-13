// Package ratelimit coordinates per-tenant request and token buckets across replicas.
package ratelimit

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

//go:embed bucket.lua
var script string
var bucket = redis.NewScript(script)

// Keep scaled balances and individual adjustments within Lua's exact integer range.
const MaxUnits = 1_000_000_000

type LimitError struct {
	RetryAfterSeconds int64 // zero means the reservation exceeds the entire bucket
}

func (e *LimitError) Error() string { return "quota exceeded" }

type Limiter struct {
	client   *redis.Client
	prefix   string
	rpm, tpm int
	ttl      time.Duration
}

func New(client *redis.Client, tenant string, rpm, tpm int, lifetime time.Duration) *Limiter {
	return &Limiter{client: client, prefix: "infergate:{" + tenant + "}:", rpm: rpm, tpm: tpm, ttl: lifetime}
}

type Reservation struct {
	limiter *Limiter
	id      string
}

// Reserve atomically charges a full token estimate on every attempt and one
// request on the first. The server creates all IDs, never an untrusted client.
func (l *Limiter) Reserve(ctx context.Context, estimate int, first bool) (*Reservation, error) {
	charge := 0
	if first {
		charge = 1
	}
	r := &Reservation{l, rand.Text()}
	if estimate < 1 {
		return nil, errors.New("invalid token estimate")
	}
	if estimate > l.tpm {
		return nil, &LimitError{}
	}
	result, err := r.run(ctx, "reserve", estimate, charge)
	if err != nil {
		return nil, err
	}
	switch result {
	case 0:
		return r, nil
	case -1:
		return nil, errors.New("reservation already exists")
	case -2:
		return nil, &LimitError{}
	default:
		return nil, &LimitError{RetryAfterSeconds: 1 + (result-1)/1000}
	}
}

func (r *Reservation) run(ctx context.Context, mode string, amount, charge int) (int64, error) {
	l := r.limiter
	keys := []string{l.prefix + "buckets", l.prefix + "reservation:" + r.id}
	return bucket.Run(ctx, l.client, keys, l.rpm, l.tpm, mode, amount, charge, l.ttl.Milliseconds()+60000).Int64()
}

// Reconcile applies one adjustment at most. A nil total leaves the original
// estimate charged. Expired or already settled reservations are harmless.
func (r *Reservation) Reconcile(ctx context.Context, total *int) error {
	mode, amount := "unknown", 0
	if total != nil {
		if *total < 0 || *total > MaxUnits {
			return errors.New("invalid provider token count")
		}
		mode, amount = "reported", *total
	}
	_, err := r.run(ctx, mode, amount, 0)
	return err
}
