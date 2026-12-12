package provider

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRetryAfter(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	for _, v := range []string{"10", now.Add(10 * time.Second).Format(http.TimeFormat)} {
		if got := retryAfter(v, now); !got.Equal(now.Add(10 * time.Second)) {
			t.Error("bad delay", got)
		}
	}
	for _, v := range []string{"-1", "NaN", "999999999999999999999", "", now.Add(-time.Minute).Format(http.TimeFormat)} {
		if !retryAfter(v, now).IsZero() {
			t.Error("accepted invalid delay")
		}
	}
}

func TestRetryClassification(t *testing.T) {
	for _, tc := range []struct {
		code             int
		retry, ambiguous bool
	}{
		{200, false, true}, {0, false, true}, {400, false, false}, {401, false, false}, {403, false, false}, {404, false, false}, {409, false, false}, {422, false, false}, {429, true, false}, {500, true, false}, {501, false, false}, {502, true, false}, {503, true, false}, {504, true, false},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if tc.code == 0 {
				panic(http.ErrAbortHandler)
			}
			w.Header().Set("Retry-After", "12")
			w.WriteHeader(tc.code)
		}))
		p, err := NewHTTP("mock", "mock", s.URL, "", time.Second, 1)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, err = p.Complete(t.Context(), Request{})
		s.Close()
		if err == nil {
			t.Fatal("expected failure")
		}
		e := Normalize(err)
		if e.Retryable(false) != tc.retry || e.Retryable(true) != (tc.retry || tc.ambiguous) {
			t.Errorf("wrong retry classification for %d", tc.code)
		}
		if tc.code == 429 || tc.code == 503 {
			if e.RetryAt.Before(start.Add(12 * time.Second)) {
				t.Error("lost retry hint")
			}
			data, _ := json.Marshal(e)
			var m map[string]any
			if json.Unmarshal(data, &m) != nil || len(m) != 2 {
				t.Error("leaked private error metadata")
			}
		} else if !e.RetryAt.IsZero() {
			t.Error("accepted unrelated Retry-After")
		}
	}
}
