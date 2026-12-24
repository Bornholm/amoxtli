package runtime

import (
	"testing"

	"github.com/bornholm/amoxtli/internal/cli/config"
)

func TestVectorCacheSize(t *testing.T) {
	var cfg config.Config

	for name, tc := range map[string]struct {
		cacheSize int64
		funcs     []OptionFunc
		expected  int64
	}{
		"one-shot":                  {expected: -1},
		"one-shot, configured":      {cacheSize: 1 << 30, expected: -1},
		"long-running":              {funcs: []OptionFunc{WithLongRunning()}, expected: 0},
		"long-running, configured":  {cacheSize: 1 << 30, funcs: []OptionFunc{WithLongRunning()}, expected: 1 << 30},
		"long-running, deactivated": {cacheSize: -1, funcs: []OptionFunc{WithLongRunning()}, expected: -1},
	} {
		t.Run(name, func(t *testing.T) {
			rt := &Runtime{}
			for _, fn := range tc.funcs {
				fn(rt)
			}

			cfg.Index.Vector.CacheSize = tc.cacheSize
			if got := rt.vectorCacheSize(&cfg); got != tc.expected {
				t.Errorf("expected %d, got %d", tc.expected, got)
			}
		})
	}
}
