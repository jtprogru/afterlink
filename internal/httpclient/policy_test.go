package httpclient

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestPolicyEnvironment(t *testing.T) {
	for _, key := range []string{"MIN_DELAY", "MAX_DELAY", "MAX_ATTEMPTS", "BACKOFF_BASE", "JITTER", "TIMEOUT"} {
		k := "AFTERLINK_HTTP_" + key
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	p, err := LoadPolicy()
	if err != nil || p != DefaultPolicy() || p.Timeout != 30*time.Second || p.MaxAttempts != 3 {
		t.Fatal(p, err)
	}
	for _, tc := range []struct{ k, v string }{
		{"MIN_DELAY", ""}, {"MIN_DELAY", "4.19999"}, {"MIN_DELAY", "9"}, {"MAX_DELAY", "60.0001"}, {"MAX_DELAY", "1"},
		{"MAX_ATTEMPTS", "3.0"}, {"MAX_ATTEMPTS", "+2"}, {"MAX_ATTEMPTS", "0"}, {"MAX_ATTEMPTS", "9"},
		{"BACKOFF_BASE", "301"}, {"BACKOFF_BASE", "0"}, {"JITTER", "-0"}, {"JITTER", "61"}, {"TIMEOUT", "121"},
		{"TIMEOUT", "NaN"}, {"TIMEOUT", "Inf"}, {"TIMEOUT", "1s"}, {"TIMEOUT", "1e1"}, {"TIMEOUT", "2,5"}, {"TIMEOUT", strings.Repeat("9", 40)},
	} {
		t.Run(tc.k+tc.v, func(t *testing.T) {
			t.Setenv("AFTERLINK_HTTP_"+tc.k, tc.v)
			if _, err := LoadPolicy(); err == nil || !strings.Contains(err.Error(), tc.k) {
				t.Fatalf("error: %v", err)
			}
		})
	}
	for k, v := range map[string]string{"MIN_DELAY": "8", "MAX_DELAY": "8.0000", "BACKOFF_BASE": "9", "JITTER": "0", "TIMEOUT": "12", "MAX_ATTEMPTS": "1"} {
		t.Setenv("AFTERLINK_HTTP_"+k, v)
	}
	p, err = LoadPolicy()
	if err != nil || p.MinDelay != 8*time.Second || p.MaxDelay != p.MinDelay || p.Timeout != 12*time.Second || p.MaxAttempts != 1 || p.Jitter != 0 {
		t.Fatal(p, err)
	}
	c := Client{Policy: p}
	if c.retryAt(100000, 1, "") != 109000 || c.retryAt(109000, 2, "") != 127000 || c.retryAt(100000, 1, "60") != 160000 {
		t.Fatal("wrong backoff")
	}
	t.Setenv("AFTERLINK_HTTP_JITTER", "0.00000000001")
	if p, err = LoadPolicy(); err != nil || p.Jitter != time.Millisecond {
		t.Fatal(p, err)
	}
}

func TestBackoffJitter(t *testing.T) {
	for i := range 3 {
		c := Client{Policy: DefaultPolicy(), Random: func(lo, hi int64) int64 { return lo + (hi-lo)*int64(i)/2 }}
		first := c.retryAt(100000, 1, "")
		second := c.retryAt(first, 2, "")
		if c.spacing() != []int64{4200, 5100, 6000}[i] || first != []int64{105000, 106000, 107000}[i] || second != []int64{115000, 117000, 119000}[i] {
			t.Fatal(i, first, second)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	c := Client{Policy: DefaultPolicy(), Random: func(lo, hi int64) int64 { return lo }}
	for value, want := range map[string]int64{
		"2": 105000, "60": 160000,
		"Thu, 01 Jan 1970 00:02:40 GMT": 160000, "Thu, 01 Jan 1970 00:00:40 GMT": 105000,
		"bad": 105000, "-60": 105000, "+60": 105000, "60.0": 105000, strings.Repeat("9", 40): 105000,
		"9223372036854675": 9223372036854775000, "9223372036854676": 105000,
	} {
		if got := c.retryAt(100000, 1, value); got != want {
			t.Errorf("%q: %d != %d", value, got, want)
		}
	}
}
