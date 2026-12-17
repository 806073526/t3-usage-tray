package usage

import (
	"sync"
	"testing"
	"time"
)

func TestConcurrentRefreshDoesNotPanic(t *testing.T) {
	dir := t.TempDir()
	store := NewStore(dir)
	now := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(force bool) {
			defer wg.Done()
			_ = store.Refresh(force)
			_, _ = store.Query(FilterParams{Range: "today"}, now)
		}(i%2 == 0)
	}
	wg.Wait()
}
