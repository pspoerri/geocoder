package main

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Prometheus metrics in the text exposition format, hand-written to keep the
// dependency list at three. ponytail: one mutex around everything; fine at
// this request rate, per-route atomics if it ever shows up in a profile.

// metricPaths are the routes counted by name; anything else is "other", so a
// scanner probing random URLs cannot mint a series per path.
var metricPaths = []string{"/", "/search", "/reverse", "/nearby", "/timezone", "/boundary", "/version", "/openapi.json", "/docs"}

// latencyBuckets (seconds) span a warm exact search to a cold broad one.
var latencyBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30}

type latency struct {
	buckets []uint64 // cumulative counts are computed on output
	sum     float64
	count   uint64
}

var metrics = struct {
	sync.Mutex
	requests    map[[3]string]uint64 // path, code, client
	latency     map[string]*latency  // path
	clients     map[string]bool      // client hosts given their own label
	emptySearch uint64
}{requests: map[[3]string]uint64{}, latency: map[string]*latency{}, clients: map[string]bool{}}

// maxClients caps the client label: any subdomain of an allowed domain
// passes CORS, and Origin is whatever the caller sends.
const maxClients = 20

func countEmptySearch() {
	metrics.Lock()
	metrics.emptySearch++
	metrics.Unlock()
}

// metricClient names who called: the browser origin when it is one of ours
// (the CORS allowlist, first maxClients hosts seen), "none" for server-side
// callers sending no Origin, "other" for anything else. Call under the lock.
func metricClient(origin string) string {
	if origin == "" {
		return "none"
	}
	if !allowedOrigin(origin) {
		return "other"
	}
	u, _ := url.Parse(origin)
	h := u.Hostname()
	if !metrics.clients[h] && len(metrics.clients) >= maxClients {
		return "other"
	}
	metrics.clients[h] = true
	return h
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (s *statusRecorder) WriteHeader(code int) {
	s.code = code
	s.ResponseWriter.WriteHeader(code)
}

// instrumented counts each request by route, status and client, and times
// it. CORS preflights and the kubelet's readiness probe are not usage.
func instrumented(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions || strings.HasPrefix(r.UserAgent(), "kube-probe/") {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(rec, r)
		secs := time.Since(start).Seconds()

		path := r.URL.Path
		if !slices.Contains(metricPaths, path) {
			path = "other"
		}
		metrics.Lock()
		defer metrics.Unlock()
		metrics.requests[[3]string{path, strconv.Itoa(rec.code), metricClient(r.Header.Get("Origin"))}]++
		l := metrics.latency[path]
		if l == nil {
			l = &latency{buckets: make([]uint64, len(latencyBuckets))}
			metrics.latency[path] = l
		}
		for i, b := range latencyBuckets {
			if secs <= b {
				l.buckets[i]++
				break
			}
		}
		l.sum += secs
		l.count++
	})
}

func metricsHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	metrics.Lock()
	defer metrics.Unlock()

	fmt.Fprintln(w, "# HELP geocoder_requests_total HTTP requests by route, status code and calling site.")
	fmt.Fprintln(w, "# TYPE geocoder_requests_total counter")
	keys := make([][3]string, 0, len(metrics.requests))
	for k := range metrics.requests {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b [3]string) int {
		return strings.Compare(strings.Join(a[:], "\x00"), strings.Join(b[:], "\x00"))
	})
	for _, k := range keys {
		fmt.Fprintf(w, "geocoder_requests_total{path=%q,code=%q,client=%q} %d\n", k[0], k[1], k[2], metrics.requests[k])
	}

	fmt.Fprintln(w, "# HELP geocoder_request_duration_seconds Time to answer a request, by route.")
	fmt.Fprintln(w, "# TYPE geocoder_request_duration_seconds histogram")
	paths := make([]string, 0, len(metrics.latency))
	for p := range metrics.latency {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		l := metrics.latency[p]
		var cum uint64
		for i, b := range latencyBuckets {
			cum += l.buckets[i]
			fmt.Fprintf(w, "geocoder_request_duration_seconds_bucket{path=%q,le=%q} %d\n", p, strconv.FormatFloat(b, 'g', -1, 64), cum)
		}
		fmt.Fprintf(w, "geocoder_request_duration_seconds_bucket{path=%q,le=\"+Inf\"} %d\n", p, l.count)
		fmt.Fprintf(w, "geocoder_request_duration_seconds_sum{path=%q} %g\n", p, l.sum)
		fmt.Fprintf(w, "geocoder_request_duration_seconds_count{path=%q} %d\n", p, l.count)
	}

	fmt.Fprintln(w, "# HELP geocoder_search_empty_total Searches that found nothing.")
	fmt.Fprintln(w, "# TYPE geocoder_search_empty_total counter")
	fmt.Fprintf(w, "geocoder_search_empty_total %d\n", metrics.emptySearch)
}
