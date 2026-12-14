// benchload measures HTTP completions and SSE streams without provider credentials.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

type sample struct {
	latency, first float64
	status         int
	valid          bool
}
type distribution struct {
	Mean float64 `json:"mean_ms"`
	P50  float64 `json:"p50_ms"`
	P95  float64 `json:"p95_ms"`
	P99  float64 `json:"p99_ms"`
}

func stats(v []float64) distribution {
	if len(v) == 0 {
		return distribution{}
	}
	sort.Float64s(v)
	var total float64
	for _, x := range v {
		total += x
	}
	percentile := func(p float64) float64 { return v[max(0, int(math.Ceil(p*float64(len(v))))-1)] }
	return distribution{total / float64(len(v)), percentile(.5), percentile(.95), percentile(.99)}
}
func execute(c *http.Client, url, payload, key string, cache bool) sample {
	start := time.Now()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(payload))
	if err != nil {
		return sample{}
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if cache {
		req.Header.Set("X-InferGate-Cache", "allow")
	}
	resp, err := c.Do(req)
	if err != nil {
		return sample{latency: float64(time.Since(start).Microseconds()) / 1000}
	}
	defer func() { _ = resp.Body.Close() }()
	out := sample{status: resp.StatusCode}
	if resp.StatusCode == 200 {
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
			scanner := bufio.NewScanner(io.LimitReader(resp.Body, 8<<20))
			done, finished, malformed := false, false, false
			for scanner.Scan() {
				line := scanner.Text()
				if !strings.HasPrefix(line, "data:") {
					continue
				}
				data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
				if data == "[DONE]" {
					if done || !finished {
						malformed = true
						break
					}
					done = true
					continue
				}
				var event struct {
					Choices []struct {
						Delta  struct{ Content string }
						Finish *string `json:"finish_reason"`
					}
				}
				if done || finished || json.Unmarshal([]byte(data), &event) != nil || len(event.Choices) != 1 {
					malformed = true
					break
				}
				finished = event.Choices[0].Finish != nil && *event.Choices[0].Finish != ""
				if event.Choices[0].Delta.Content != "" && out.first == 0 {
					out.first = float64(time.Since(start).Microseconds()) / 1000
				}
			}
			out.valid = !malformed && done && finished && scanner.Err() == nil && out.first > 0
		} else {
			var body struct {
				Choices []struct {
					Message struct{ Role string }
					Finish  string `json:"finish_reason"`
				}
			}
			out.valid = json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body) == nil && len(body.Choices) == 1 && body.Choices[0].Message.Role == "assistant" && body.Choices[0].Finish != ""
		}
	} else {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	}
	out.latency = float64(time.Since(start).Microseconds()) / 1000
	return out
}
func main() {
	urls := flag.String("urls", "http://127.0.0.1:8080/v1/chat/completions", "comma-separated endpoints")
	duration := flag.Duration("duration", 10*time.Second, "admission duration")
	concurrency := flag.Int("concurrency", 16, "fixed workers")
	rate := flag.Int("rate", 0, "global maximum request starts per second, 0 uses closed loop")
	payload := flag.String("payload", `{"model":"auto","messages":[{"role":"user","content":"x"}],"max_tokens":1}`, "JSON payload")
	cache := flag.Bool("cache", false, "request explicit caching")
	flag.Parse()
	if *duration <= 0 || *concurrency < 1 || *rate < 0 || *rate > 1000000 {
		fmt.Fprintln(os.Stderr, "invalid load settings")
		os.Exit(2)
	}
	endpoints := strings.Split(*urls, ",")
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = *concurrency * len(endpoints)
	transport.MaxIdleConnsPerHost = *concurrency
	client := &http.Client{Transport: transport, Timeout: 30 * time.Second}
	defer transport.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), *duration)
	defer cancel()
	var ticks <-chan time.Time
	if *rate > 0 {
		ticker := time.NewTicker(time.Second / time.Duration(*rate))
		defer ticker.Stop()
		ticks = ticker.C
	}
	samples := make(chan sample, *concurrency)
	var workers sync.WaitGroup
	start := time.Now()
	for w := 0; w < *concurrency; w++ {
		workers.Go(func() {
			i := w
			for ctx.Err() == nil {
				if ticks != nil {
					select {
					case <-ctx.Done():
						return
					case <-ticks:
					}
				}
				if ctx.Err() != nil {
					return
				}
				samples <- execute(client, endpoints[i%len(endpoints)], *payload, os.Getenv("INFERGATE_BENCH_KEY"), *cache)
				i++
			}
		})
	}
	go func() { workers.Wait(); close(samples) }()
	counts := map[int]int{}
	var latencies, first []float64
	total, success := 0, 0
	var firstCompletion float64
	for s := range samples {
		total++
		counts[s.status]++
		if s.valid {
			success++
			if firstCompletion == 0 {
				firstCompletion = time.Since(start).Seconds()
			}
			latencies = append(latencies, s.latency)
		}
		if s.first > 0 {
			first = append(first, s.first)
		}
	}
	elapsed := time.Since(start).Seconds()
	result := map[string]any{"time_to_first_completion_seconds": firstCompletion, "attempted": total, "completed": success, "statuses": counts, "failed_or_rejected": total - success, "elapsed_seconds": elapsed, "duration_seconds": duration.Seconds(), "concurrency": *concurrency, "maximum_arrival_rate": *rate, "completion_per_second": float64(success) / elapsed, "latency": stats(latencies), "ttft": stats(first), "payload_bytes": len(*payload)}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
