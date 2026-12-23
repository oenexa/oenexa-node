package rpc

import (
	"strconv"
	"testing"
	"time"
)

func TestServerRateLimiterEvictionCap(t *testing.T) {
	srv := NewServer("127.0.0.1:0", nil, 5*time.Second, 5*time.Second)
	srv.SetRateLimit(10, 2)

	for i := 0; i < maxRateLimitBuckets+50; i++ {
		ip := "10.0." + strconv.Itoa(i/256) + "." + strconv.Itoa(i%256)
		if !srv.allowIP(ip) {
			t.Fatalf("first request from %s unexpectedly throttled", ip)
		}
	}

	srv.mu.Lock()
	bucketCount := len(srv.buckets)
	srv.mu.Unlock()
	if bucketCount > maxRateLimitBuckets {
		t.Fatalf("rate-limiter bucket count %d exceeds cap %d", bucketCount, maxRateLimitBuckets)
	}

	const hotIP = "192.0.2.99"
	for attempt := 1; attempt <= 2; attempt++ {
		if !srv.allowIP(hotIP) {
			t.Fatalf("expected burst=2 to allow request %d for %s", attempt, hotIP)
		}
	}
	if srv.allowIP(hotIP) {
		t.Fatalf("expected third immediate request for %s to be throttled", hotIP)
	}
}
