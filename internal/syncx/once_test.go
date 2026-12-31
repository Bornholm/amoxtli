package syncx

import (
	"context"
	"sync"
	"testing"

	"github.com/pkg/errors"
)

func TestOnceSuccess(t *testing.T) {
	failure := errors.New("failure")
	calls := 0
	once := OnceSuccess(func(context.Context) error {
		if calls++; calls == 1 {
			return failure
		}
		return nil
	})

	if err := once(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("first call: got %v", err)
	}

	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := once(context.Background()); err != nil {
				t.Errorf("after a failure: %+v", err)
			}
		})
	}
	wg.Wait()

	if calls != 2 {
		t.Errorf("got %d runs, want 2", calls)
	}
}

func TestOnceSuccessStopsWaiting(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	once := OnceSuccess(func(context.Context) error {
		close(started)
		<-release
		return nil
	})

	result := make(chan error)
	go func() { result <- once(context.Background()) }()
	<-started

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := once(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("waiting call: got %v", err)
	}

	close(release)
	if err := <-result; err != nil {
		t.Errorf("running call: %+v", err)
	}
}
