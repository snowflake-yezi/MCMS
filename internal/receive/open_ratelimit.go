package receive

import (
	"maps"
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
	mu          sync.Mutex
	buckets     map[string]openBucket
	nextSweep   time.Time
	authWindows map[string]*failureWindow
	authSweep   time.Time
}

// Reserve a slot before lookup so concurrent invalid requests cannot all
// slip past the threshold. Only invalid credentials consume it permanently.
func (l *openRateLimiter) beginAuth(ip string, now time.Time) (*failureWindow, int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.authWindows == nil {
		l.authWindows = make(map[string]*failureWindow)
	}
	if !now.Before(l.authSweep) {
		maps.DeleteFunc(l.authWindows, func(_ string, b *failureWindow) bool { return !now.Before(b.end) })
		l.authSweep = now.Add(10 * time.Second)
	}
	b := l.authWindows[ip]
	if b == nil || !now.Before(b.end) {
		if b == nil && len(l.authWindows) >= 16384 {
			return nil, 10
		}
		b = &failureWindow{end: now.Add(time.Minute)}
		l.authWindows[ip] = b
	}
	if b.count >= 20 {
		return nil, int(math.Ceil(b.end.Sub(now).Seconds()))
	}
	b.count++
	return b, 0
}

func (l *openRateLimiter) refundAuth(ip string, b *failureWindow) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.authWindows[ip] == b {
		b.count--
		if b.count == 0 {
			delete(l.authWindows, ip)
		}
	}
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
func (api *API) openQuota(method, id string) (key string, rpm, burst int) {
	rpm, burst = api.OpenReadRPM, 30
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
	return id, rpm, min(rpm, burst)
}

func (api *API) allowOpenRequest(w http.ResponseWriter, method, id string) bool {
	key, rpm, burst := api.openQuota(method, id)
	remaining, retry := api.openRates.take(key, rpm, burst, time.Now())
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(rpm))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(remaining))
	if retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		fail(w, 429, "API 调用频率超出限制，请稍后重试")
		return false
	}
	return true
}

// An unavailable credential store costs only the provisional admission.
func (l *openRateLimiter) refund(key string, burst int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if b, ok := l.buckets[key]; ok {
		b.tokens = min(float64(burst), b.tokens+1)
		l.buckets[key] = b
	}
}

// Only confirmed invalid credentials can discard both buckets.
func (l *openRateLimiter) forget(id string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.buckets, id)
	delete(l.buckets, id+"/write")
}
