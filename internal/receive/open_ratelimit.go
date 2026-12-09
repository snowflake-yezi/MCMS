package receive

import (
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"
)

type openBucket struct {
	tokens  float64
	updated time.Time
}
type openRateLimiter struct {
	mu        sync.Mutex
	buckets   map[string]openBucket
	nextSweep time.Time
}

func (l *openRateLimiter) take(key string, rpm, burst int, now time.Time) (remaining, retry int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.buckets == nil {
		l.buckets = make(map[string]openBucket)
	}
	if !now.Before(l.nextSweep) {
		for k, b := range l.buckets {
			if now.Sub(b.updated) >= 2*time.Minute {
				delete(l.buckets, k)
			}
		}
		l.nextSweep = now.Add(time.Minute)
	}
	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= 16384 {
			return 0, 60
		}
		b.tokens = float64(burst)
	} else {
		b.tokens = min(float64(burst), b.tokens+now.Sub(b.updated).Minutes()*float64(rpm))
	}
	b.updated = now
	if b.tokens < 1 {
		retry = int(math.Ceil((1 - b.tokens) * 60 / float64(rpm)))
	} else {
		b.tokens--
	}
	l.buckets[key] = b
	return int(b.tokens), retry
}
func (api *API) allowOpenRequest(w http.ResponseWriter, method, id string) bool {
	rpm, burst := api.OpenReadRPM, 30
	if rpm <= 0 {
		rpm = 120
	}
	switch method {
	case "POST", "PUT", "PATCH", "DELETE":
		id += "/write"
		rpm, burst = api.OpenWriteRPM, 10
		if rpm <= 0 {
			rpm = 30
		}
	}
	remaining, retry := api.openRates.take(id, rpm, min(rpm, burst), time.Now())
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(rpm))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	if retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		fail(w, 429, "API 调用频率超出限制，请稍后重试")
		return false
	}
	return true
}

// Discard provisional buckets if the credential lookup fails.
func (l *openRateLimiter) forget(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, id)
	delete(l.buckets, id+"/write")
}
