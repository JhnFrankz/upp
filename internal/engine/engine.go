package engine

import (
	"runtime"
	"time"

	"github.com/JhnFrankz/upp/internal/adapters"
	"github.com/JhnFrankz/upp/internal/config"
)

// Engine coordinates headless tool discovery, checking, and planning.
type Engine struct {
	cfg        *config.Config
	osName     string
	numWorkers int
	adapters   []adapters.Adapter
	checkCache *checkCache
}

// Option configures an Engine instance.
type Option func(*Engine)

// CalculateWorkerCount calculates worker pool size clamped to [4, 8] based on CPU cores.
func CalculateWorkerCount(numCPU int) int {
	if numCPU < 4 {
		return 4
	}
	if numCPU > 8 {
		return 8
	}
	return numCPU
}

// WithConcurrency overrides the default worker pool size. Values < 1 are clamped to 1.
func WithConcurrency(workers int) Option {
	return func(e *Engine) {
		if workers < 1 {
			workers = 1
		}
		e.numWorkers = workers
	}
}

// WithAdapters overrides adapter discovery with a pre-configured adapter slice.
func WithAdapters(adapters []adapters.Adapter) Option {
	return func(e *Engine) {
		e.adapters = adapters
	}
}

// WithCheckCache enables short-TTL on-disk caching of successful check
// outcomes at path. A non-positive ttl or empty path leaves caching disabled.
func WithCheckCache(path string, ttl time.Duration) Option {
	return func(e *Engine) {
		e.checkCache = newCheckCache(path, ttl)
	}
}

// InvalidateCheckCache removes any persisted check cache entries so the next
// Check queries adapters live.
func (e *Engine) InvalidateCheckCache() {
	if e != nil && e.checkCache != nil {
		e.checkCache.Invalidate()
	}
}

// allAdapters returns the engine's full adapter list without filtering.
func (e *Engine) allAdapters() []adapters.Adapter {
	if e.adapters != nil {
		return e.adapters
	}
	all, _ := e.Resolve(Filter{})
	return all
}

// New creates and initializes an Engine instance.
func New(cfg *config.Config, osName string, opts ...Option) *Engine {
	e := &Engine{
		cfg:        cfg,
		osName:     osName,
		numWorkers: CalculateWorkerCount(runtime.NumCPU()),
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}
