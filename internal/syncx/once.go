package syncx

import (
	"context"
	"sync/atomic"

	"github.com/pkg/errors"
)

// OnceSuccess returns a function that runs fn until it succeeds once. Unlike
// with sync.Once, a failure is not remembered: the next call runs fn again, so
// an error that does not last, such as a locked database or a cancelled context,
// does not outlive the call it happened in.
//
// Concurrent calls run fn one at a time. A call waiting for another one stops
// when its context is done.
func OnceSuccess(fn func(ctx context.Context) error) func(ctx context.Context) error {
	var done atomic.Bool
	lock := make(chan struct{}, 1)

	return func(ctx context.Context) error {
		if done.Load() {
			return nil
		}

		select {
		case lock <- struct{}{}:
		case <-ctx.Done():
			return errors.Wrap(ctx.Err(), "stopped waiting for an initialization in progress")
		}
		defer func() { <-lock }()

		if done.Load() {
			return nil
		}
		if err := fn(ctx); err != nil {
			return err
		}
		done.Store(true)

		return nil
	}
}
