// Package pool keeps one entry per key in the order they came, where an entry
// can go by several keys.
package pool

import "sync"

type Pool[T comparable] struct {
	mu    sync.Mutex
	byKey map[string]T
	order []string
}

// All are the entries in the order they came, each once.
func (p *Pool[T]) All() []T {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]T, 0, len(p.order))
	seen := make(map[T]bool, len(p.order))
	for _, key := range p.order {
		if entry := p.byKey[key]; !seen[entry] {
			seen[entry] = true
			out = append(out, entry)
		}
	}
	return out
}

// Get is the entry filed under key, or the zero value.
func (p *Pool[T]) Get(key string) T {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.byKey[key]
}

// Ensure returns the entry filed under key. Without one it files the entry
// that same accepts under key too, or else the one create makes. Both run
// with the pool locked.
func (p *Pool[T]) Ensure(key string, same func(T) bool, create func() T) T {
	p.mu.Lock()
	defer p.mu.Unlock()
	if entry, ok := p.byKey[key]; ok {
		return entry
	}
	for _, filed := range p.order {
		if entry := p.byKey[filed]; same(entry) {
			p.file(key, entry)
			return entry
		}
	}
	entry := create()
	p.file(key, entry)
	return entry
}

// Add files entry under key, unless the key is taken.
func (p *Pool[T]) Add(key string, entry T) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, taken := p.byKey[key]; !taken {
		p.file(key, entry)
	}
}

func (p *Pool[T]) Reset() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.byKey, p.order = nil, nil
}

func (p *Pool[T]) file(key string, entry T) {
	if p.byKey == nil {
		p.byKey = map[string]T{}
	}
	p.byKey[key] = entry
	p.order = append(p.order, key)
}
