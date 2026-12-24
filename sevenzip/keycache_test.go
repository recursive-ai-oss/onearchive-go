package sevenzip

import (
	"context"
	"testing"
)

// A full cache gives up the key used longest ago, and only that one.
func TestKeyCacheDropsTheLeastRecentlyUsed(t *testing.T) {
	r := &Reader{cfg: readerConfig{password: "secret"}}
	// derived reports whether asking for the key of salt n cost work.
	derived := func(n int) bool {
		before := r.keys.spent
		if _, err := r.key(context.Background(), aesProps{power: 0, salt: []byte{byte(n)}}); err != nil {
			t.Fatal(err)
		}
		return r.keys.spent != before
	}
	for n := range maxCachedKeys {
		derived(n)
	}
	if derived(0) { // a use, which leaves key 1 the oldest
		t.Fatal("key 0 was not cached")
	}
	derived(maxCachedKeys)
	for _, n := range []int{0, 2, maxCachedKeys - 1, maxCachedKeys} {
		if derived(n) {
			t.Errorf("key %d was dropped", n)
		}
	}
	if !derived(1) {
		t.Error("key 1 was kept")
	}
}
