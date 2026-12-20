// Command loadgen sends chat completion requests to an OpenAI-compatible
// endpoint and reports latency percentiles as one JSON line per phase. The
// performance test runs it against the mock model server, directly and
// through the sidecar.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Result summarizes one phase.
type Result struct {
	Phase           string      `json:"phase"`
	Requests        int         `json:"requests"`
	Errors          int64       `json:"errors"`
	Concurrency     int         `json:"concurrency"`
	DurationSeconds float64     `json:"durationSeconds"`
	RequestsPerSec  float64     `json:"requestsPerSecond"`
	Latency         Percentiles `json:"latencyMs"`
	// TTFT is the time to the first streamed event, for streamed requests.
	TTFT *Percentiles `json:"ttftMs,omitempty"`
}

// Percentiles of a duration in milliseconds.
type Percentiles struct {
	P50 float64 `json:"p50"`
	P90 float64 `json:"p90"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

type sample struct {
	latency, ttft time.Duration
}

func main() {
	url := flag.String("url", "", "URL of the chat completions endpoint.")
	key := flag.String("key", os.Getenv("OPENAI_API_KEY"), "API key sent as a bearer token.")
	model := flag.String("model", "mock-1", "Model of the requests.")
	requests := flag.Int("requests", 2000, "Measured requests per phase.")
	warmup := flag.Int("warmup", 200, "Unmeasured requests before each phase.")
	concurrency := flag.Int("concurrency", 1, "Concurrent requests of the latency phases.")
	loadConcurrency := flag.Int("load-concurrency", 8, "Concurrent requests of the throughput phase.")
	delay := flag.Duration("delay", 0, "Wait before the first request.")
	flag.Parse()
	if *url == "" {
		log.Fatal("--url is required")
	}
	*url = os.ExpandEnv(*url)
	time.Sleep(*delay)

	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:               nil,
			MaxIdleConns:        *loadConcurrency,
			MaxIdleConnsPerHost: *loadConcurrency,
			IdleConnTimeout:     time.Minute,
		},
	}
	g := &generator{client: client, url: *url, key: *key, model: *model}
	out := json.NewEncoder(os.Stdout)
	// The latency phases send requests one at a time, as an agent waits for
	// each model response; the throughput phase saturates the endpoint.
	for _, ph := range []struct {
		name        string
		stream      bool
		concurrency int
	}{{"unary", false, *concurrency}, {"stream", true, *concurrency}, {"load", false, *loadConcurrency}} {
		g.run(*warmup, ph.concurrency, ph.stream)
		res := g.run(*requests, ph.concurrency, ph.stream)
		res.Phase = ph.name
		if err := out.Encode(res); err != nil {
			log.Fatal(err)
		}
	}
	fmt.Println("LOADGEN-DONE")
}

type generator struct {
	client          *http.Client
	url, key, model string
}

func (g *generator) run(n, concurrency int, stream bool) Result {
	samples := make([]sample, n)
	var errs atomic.Int64
	var next atomic.Int64
	var wg sync.WaitGroup
	start := time.Now()
	for range concurrency {
		wg.Go(func() {
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				s, err := g.request(stream)
				if err != nil {
					errs.Add(1)
					continue
				}
				samples[i] = s
			}
		})
	}
	wg.Wait()
	elapsed := time.Since(start)

	res := Result{
		Requests: n, Errors: errs.Load(), Concurrency: concurrency,
		DurationSeconds: elapsed.Seconds(), RequestsPerSec: float64(n) / elapsed.Seconds(),
	}
	var latencies, ttfts []time.Duration
	for _, s := range samples {
		if s.latency > 0 {
			latencies = append(latencies, s.latency)
		}
		if s.ttft > 0 {
			ttfts = append(ttfts, s.ttft)
		}
	}
	res.Latency = percentiles(latencies)
	if stream {
		p := percentiles(ttfts)
		res.TTFT = &p
	}
	return res
}

func (g *generator) request(stream bool) (sample, error) {
	body, _ := json.Marshal(map[string]any{
		"model":    g.model,
		"stream":   stream,
		"messages": []map[string]string{{"role": "user", "content": "Summarize the incident in one sentence."}},
	})
	req, err := http.NewRequest(http.MethodPost, g.url, bytes.NewReader(body))
	if err != nil {
		return sample{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+g.key)
	start := time.Now()
	resp, err := g.client.Do(req)
	if err != nil {
		return sample{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return sample{}, fmt.Errorf("status %d: %s", resp.StatusCode, msg)
	}
	var s sample
	if stream {
		r := bufio.NewReader(resp.Body)
		for {
			line, err := r.ReadString('\n')
			if s.ttft == 0 && strings.HasPrefix(line, "data:") {
				s.ttft = time.Since(start)
			}
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return sample{}, err
			}
		}
		if s.ttft == 0 {
			return sample{}, errors.New("no streamed event")
		}
	} else if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return sample{}, err
	}
	s.latency = time.Since(start)
	return s, nil
}

func percentiles(d []time.Duration) Percentiles {
	if len(d) == 0 {
		return Percentiles{}
	}
	slices.Sort(d)
	at := func(q float64) float64 {
		i := min(int(q*float64(len(d))), len(d)-1)
		return float64(d[i].Microseconds()) / 1000
	}
	return Percentiles{P50: at(0.50), P90: at(0.90), P99: at(0.99), Max: float64(d[len(d)-1].Microseconds()) / 1000}
}
