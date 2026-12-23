// Package httpclient issues single, budgeted requests to admitted public HTTPS destinations.
package httpclient

import (
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type Policy struct {
	MinDelay, MaxDelay, BackoffBase, Jitter, Timeout time.Duration
	MaxAttempts                                      int
}

func DefaultPolicy() Policy {
	return Policy{MinDelay: 4200 * time.Millisecond, MaxDelay: 6 * time.Second, BackoffBase: 5 * time.Second, Jitter: 2 * time.Second, Timeout: 30 * time.Second, MaxAttempts: 3}
}

func LoadPolicy() (Policy, error) {
	p := DefaultPolicy()
	for _, opt := range []struct {
		name     string
		dest     *time.Duration
		min, max time.Duration
	}{
		{"MIN_DELAY", &p.MinDelay, 4200 * time.Millisecond, time.Minute},
		{"MAX_DELAY", &p.MaxDelay, 4200 * time.Millisecond, time.Minute},
		{"BACKOFF_BASE", &p.BackoffBase, time.Second, 5 * time.Minute},
		{"JITTER", &p.Jitter, 0, time.Minute},
		{"TIMEOUT", &p.Timeout, time.Second, 2 * time.Minute},
	} {
		key := "AFTERLINK_HTTP_" + opt.name
		if s, ok := os.LookupEnv(key); ok {
			d, valid := seconds(s, opt.min, opt.max)
			if !valid {
				return Policy{}, fmt.Errorf("%s: требуется число секунд от %s до %s", key, opt.min, opt.max)
			}
			*opt.dest = d
		}
	}
	if p.MaxDelay < p.MinDelay {
		return Policy{}, fmt.Errorf("AFTERLINK_HTTP_MAX_DELAY меньше AFTERLINK_HTTP_MIN_DELAY")
	}
	if s, ok := os.LookupEnv("AFTERLINK_HTTP_MAX_ATTEMPTS"); ok {
		n, err := strconv.ParseUint(s, 10, 8)
		if err != nil || n < 1 || n > 8 {
			return Policy{}, fmt.Errorf("AFTERLINK_HTTP_MAX_ATTEMPTS: требуется целое число от 1 до 8")
		}
		p.MaxAttempts = int(n)
	}
	return p, nil
}

// Check the lower bound before rounding the exact decimal up to a millisecond.
func seconds(s string, lo, hi time.Duration) (time.Duration, bool) {
	whole, frac, dot := strings.Cut(s, ".")
	n, err := strconv.ParseUint(whole, 10, 16)
	if err != nil || dot && frac == "" || strings.Trim(frac, "0123456789") != "" {
		return 0, false
	}
	ms, _ := strconv.Atoi((frac + "000")[:3])
	d := time.Duration(n)*time.Second + time.Duration(ms)*time.Millisecond
	if d < lo {
		return 0, false
	}
	if len(strings.TrimRight(frac, "0")) > 3 {
		d += time.Millisecond
	}
	return d, d <= hi
}

func (c *Client) uniform(lo, hi int64) int64 {
	if lo == hi {
		return lo
	}
	if c.Random != nil {
		return c.Random(lo, hi)
	}
	return lo + rand.Int64N(hi-lo+1)
}

func (c *Client) spacing() int64 {
	return c.uniform(c.Policy.MinDelay.Milliseconds(), c.Policy.MaxDelay.Milliseconds())
}

func (c *Client) retryAt(now int64, attempt int, header string) int64 {
	p := c.Policy
	delay := (p.BackoffBase.Milliseconds() << (attempt - 1)) + c.uniform(0, p.Jitter.Milliseconds())
	if now > math.MaxInt64-delay {
		return math.MaxInt64
	}
	next := now + delay
	if n, err := strconv.ParseUint(header, 10, 63); err == nil {
		if n <= math.MaxInt64/1000 && now <= math.MaxInt64-int64(n)*1000 {
			next = max(next, now+int64(n)*1000)
		}
	} else if date, err := http.ParseTime(header); err == nil {
		next = max(next, date.UnixMilli())
	}
	return next
}
