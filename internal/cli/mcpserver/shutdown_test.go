package mcpserver

import (
	"context"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/errors"
)

// await receives from ch, or fails the test rather than blocking it when what is
// expected does not happen.
func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()

	select {
	case value := <-ch:
		return value
	case <-time.After(shutdownTimeout / 2):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// TestServeHTTPDrainsRequests cancels the server while a client holds a stream
// open and another one waits for a response.
func TestServeHTTPDrainsRequests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	url := "http://" + listener.Addr().String()

	started := make(chan struct{}, 2)
	finish := make(chan struct{})
	var completed atomic.Bool

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}

		if r.Method == http.MethodGet {
			<-r.Context().Done()
			return
		}

		<-finish
		completed.Store(true)
		_, _ = io.WriteString(w, "done")
	})

	served := make(chan error, 1)
	go func() { served <- serveHTTP(ctx, listener, handler) }()

	stream := make(chan error, 1)
	go func() {
		res, err := http.Get(url)
		if err == nil {
			err = res.Body.Close()
		}
		stream <- err
	}()

	response := make(chan string, 1)
	go func() {
		res, err := http.Post(url, "text/plain", nil)
		if err != nil {
			response <- err.Error()
			return
		}
		defer res.Body.Close()

		body, _ := io.ReadAll(res.Body)
		response <- string(body)
	}()

	await(t, started, "the first request")
	await(t, started, "the second request")
	cancel()

	select {
	case <-served:
		t.Fatal("the server returned before the end of a request")
	case <-time.After(50 * time.Millisecond):
	}
	close(finish)

	if err := await(t, served, "the shutdown, despite the open stream"); err != nil {
		t.Errorf("%+v", err)
	}

	if !completed.Load() {
		t.Error("the server returned before the end of a request")
	}
	if body := await(t, response, "the response"); body != "done" {
		t.Errorf("response = %q, want %q", body, "done")
	}
	if err := await(t, stream, "the end of the stream"); err != nil {
		t.Errorf("the stream failed: %v", err)
	}
}

// failingListener accepts one connection, then fails once told to.
type failingListener struct {
	net.Listener
	accepted atomic.Bool
	fail     chan struct{}
}

var errListener = errors.New("listener failure")

func (l *failingListener) Accept() (net.Conn, error) {
	if l.accepted.Swap(true) {
		<-l.fail
		return nil, errListener
	}

	return l.Listener.Accept()
}

// TestServeHTTPDrainsRequestsOnListenerFailure checks that a request survives
// the failure of the listener.
func TestServeHTTPDrainsRequestsOnListenerFailure(t *testing.T) {
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listener := &failingListener{Listener: tcp, fail: make(chan struct{})}

	started, finish := make(chan struct{}), make(chan struct{})
	var completed atomic.Bool

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-finish
		completed.Store(true)
	})

	served := make(chan error, 1)
	go func() { served <- serveHTTP(context.Background(), listener, handler) }()

	response := make(chan error, 1)
	go func() {
		res, err := http.Post("http://"+tcp.Addr().String(), "text/plain", nil)
		if err == nil {
			err = res.Body.Close()
		}
		response <- err
	}()

	select {
	case <-started:
	case err := <-response:
		t.Fatalf("the request did not reach the handler: %v", err)
	case <-time.After(shutdownTimeout / 2):
		t.Fatal("timed out waiting for the request")
	}
	close(listener.fail)

	select {
	case <-served:
		t.Fatal("the server returned before the end of a request")
	case <-time.After(50 * time.Millisecond):
	}
	close(finish)

	if err := await(t, response, "the response"); err != nil {
		t.Errorf("the request failed: %v", err)
	}
	if err := await(t, served, "the shutdown"); !errors.Is(err, errListener) {
		t.Errorf("error = %v, want the listener's", err)
	}
	if !completed.Load() {
		t.Error("the server returned before the end of a request")
	}
}
