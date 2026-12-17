package collector

import (
	"context"
	"encoding/json"
	"sync"
)

// A scheduler pass can share identical application reads even when each
// subscriber has a different "only mine" filter. Never persist unfiltered
// responses. Each subscriber gets its own decoded copy after authorization.
type batchKey struct{}
type readBatch struct {
	mu      sync.Mutex
	entries map[string]*batchRead
	size    int
}
type batchRead struct {
	ready chan struct{}
	data  []byte
}

func withReadBatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, batchKey{}, &readBatch{entries: map[string]*batchRead{}})
}
func (b *readBatch) get(ctx context.Context, key string, fetch func() (map[string]any, error)) (map[string]any, error) {
	b.mu.Lock()
	if existing := b.entries[key]; existing != nil {
		b.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-existing.ready:
		}
		if existing.data == nil {
			return fetch()
		}
		var data map[string]any
		err := json.Unmarshal(existing.data, &data)
		return data, err
	}
	if len(b.entries) >= 1024 || b.size >= 16<<20 {
		b.mu.Unlock()
		return fetch()
	}
	current := &batchRead{ready: make(chan struct{})}
	b.entries[key] = current
	b.mu.Unlock()
	data, err := fetch()
	var encoded []byte
	if err == nil {
		encoded, _ = json.Marshal(data)
	}
	b.mu.Lock()
	if len(encoded) > 0 && b.size+len(encoded) <= 16<<20 {
		current.data = encoded
		b.size += len(encoded)
	} else {
		delete(b.entries, key)
	}
	close(current.ready)
	b.mu.Unlock()
	return data, err
}
