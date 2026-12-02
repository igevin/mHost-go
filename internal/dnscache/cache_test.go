package dnscache

import (
	"testing"
	"time"
)

func TestCacheGetAndPut(t *testing.T) {
	cases := []struct {
		name    string
		key     Key
		putKey  Key
		put     bool
		wantHit bool
	}{
		{"miss on empty cache", Key{Name: "example.com", Type: 1}, Key{Name: "example.com", Type: 1}, false, false},
		{"hit after put", Key{Name: "example.com", Type: 1}, Key{Name: "example.com", Type: 1}, true, true},
		{"different type misses", Key{Name: "example.com", Type: 28}, Key{Name: "example.com", Type: 1}, true, false},
		{"different name misses", Key{Name: "other.com", Type: 1}, Key{Name: "example.com", Type: 1}, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cache := New(Options{Now: func() time.Time { return time.Unix(0, 0) }})
			if tc.put {
				cache.Put(tc.putKey, []byte("payload"), time.Minute)
			}
			payload, ok := cache.Get(tc.key)
			if ok != tc.wantHit {
				t.Fatalf("Get() hit = %v, want %v", ok, tc.wantHit)
			}
			if tc.wantHit && string(payload) != "payload" {
				t.Fatalf("Get() = %q, want payload", payload)
			}
		})
	}
}

func TestCacheExpiresAfterTTL(t *testing.T) {
	now := time.Unix(0, 0)
	cache := New(Options{Now: func() time.Time { return now }})
	key := Key{Name: "example.com", Type: 1}
	cache.Put(key, []byte("payload"), 30*time.Second)

	if _, ok := cache.Get(key); !ok {
		t.Fatal("expected a hit before the TTL expires")
	}
	now = now.Add(31 * time.Second)
	if _, ok := cache.Get(key); ok {
		t.Fatal("expected a miss after the TTL expires")
	}
	if cache.Len() != 0 {
		t.Fatalf("Len() = %d, want the expired entry to be dropped", cache.Len())
	}
}

func TestCacheCapsTTL(t *testing.T) {
	now := time.Unix(0, 0)
	cache := New(Options{Now: func() time.Time { return now }, MaxTTL: time.Minute})
	key := Key{Name: "example.com", Type: 1}
	cache.Put(key, []byte("payload"), time.Hour)

	now = now.Add(61 * time.Second)
	if _, ok := cache.Get(key); ok {
		t.Fatal("expected the entry to expire with the capped TTL")
	}
}

func TestCacheNegativeEntryUsesItsOwnTTL(t *testing.T) {
	now := time.Unix(0, 0)
	cache := New(Options{Now: func() time.Time { return now }, NegativeTTL: 30 * time.Second})
	key := Key{Name: "missing.example.com", Type: 1}
	cache.PutNegative(key, []byte("nxdomain"), time.Hour)

	now = now.Add(31 * time.Second)
	if _, ok := cache.Get(key); ok {
		t.Fatal("expected the negative entry to expire with the negative TTL")
	}
}

func TestCacheDoesNotStoreZeroTTL(t *testing.T) {
	cache := New(Options{Now: func() time.Time { return time.Unix(0, 0) }})
	key := Key{Name: "example.com", Type: 1}
	cache.Put(key, []byte("payload"), 0)
	if _, ok := cache.Get(key); ok {
		t.Fatal("expected a zero TTL entry not to be stored")
	}
	if cache.Len() != 0 {
		t.Fatalf("Len() = %d, want 0", cache.Len())
	}
}

func TestCacheReturnsCopy(t *testing.T) {
	cache := New(Options{Now: func() time.Time { return time.Unix(0, 0) }})
	key := Key{Name: "example.com", Type: 1}
	cache.Put(key, []byte("payload"), time.Minute)

	payload, ok := cache.Get(key)
	if !ok {
		t.Fatal("expected a hit")
	}
	payload[0] = 'X'

	again, ok := cache.Get(key)
	if !ok {
		t.Fatal("expected a hit")
	}
	if string(again) != "payload" {
		t.Fatalf("cache content = %q, want payload", again)
	}
}

func TestCacheEvictsWhenFull(t *testing.T) {
	now := time.Unix(0, 0)
	cache := New(Options{Now: func() time.Time { return now }, MaxEntries: 2})
	cache.Put(Key{Name: "a.test", Type: 1}, []byte("a"), time.Minute)
	cache.Put(Key{Name: "b.test", Type: 1}, []byte("b"), 2*time.Minute)
	cache.Put(Key{Name: "c.test", Type: 1}, []byte("c"), 3*time.Minute)

	if cache.Len() > 2 {
		t.Fatalf("Len() = %d, want at most 2", cache.Len())
	}
	if _, ok := cache.Get(Key{Name: "a.test", Type: 1}); ok {
		t.Fatal("expected the earliest expiring entry to be evicted")
	}
	if _, ok := cache.Get(Key{Name: "c.test", Type: 1}); !ok {
		t.Fatal("expected the newest entry to be cached")
	}
}

func TestCacheClear(t *testing.T) {
	cache := New(Options{Now: func() time.Time { return time.Unix(0, 0) }})
	key := Key{Name: "example.com", Type: 1}
	cache.Put(key, []byte("payload"), time.Minute)
	cache.Clear()

	if cache.Len() != 0 {
		t.Fatalf("Len() = %d, want 0", cache.Len())
	}
	if _, ok := cache.Get(key); ok {
		t.Fatal("expected no hit after Clear")
	}
}
