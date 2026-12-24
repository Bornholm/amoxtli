// Package mcpserver exposes an amoxtli workspace over the Model Context
// Protocol (stdio), so an LLM agent can search the local corpus.
package mcpserver

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/bornholm/amoxtli/internal/build"
	"github.com/bornholm/amoxtli/internal/cli/config"
	"github.com/bornholm/amoxtli/internal/cli/runtime"
	"github.com/bornholm/amoxtli/internal/cli/workspace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pkg/errors"
)

// shutdownTimeout bounds how long RunHTTP waits for in-flight requests to
// drain when the context is cancelled.
const shutdownTimeout = 10 * time.Second

// Server bundles a live Codex with an MCP server exposing it.
type Server struct {
	rt  *runtime.Runtime
	mcp *mcp.Server
	// maxSectionsPerResult bounds how many sections of a matched document the
	// search tool returns inline; 0 returns them all
	// (cf. config.MCPConfig.MaxSectionsPerResult).
	maxSectionsPerResult int
	// maxContentChars bounds the total inline section content of one search
	// response; 0 returns every section whole
	// (cf. config.MCPConfig.MaxContentChars).
	maxContentChars int
}

// New opens the workspace runtime and registers the MCP tools.
func New(ctx context.Context, ws *workspace.Workspace, cfg *config.Config) (*Server, error) {
	rt, err := runtime.Open(ctx, ws, cfg, "mcp", runtime.WithLongRunning())
	if err != nil {
		return nil, err
	}

	mcpServer := mcp.NewServer(&mcp.Implementation{
		Name:    "amoxtli",
		Title:   "amoxtli local search",
		Version: build.Version,
	}, nil)

	srv := &Server{
		rt:                   rt,
		mcp:                  mcpServer,
		maxSectionsPerResult: cfg.MaxSectionsPerResult(),
		maxContentChars:      cfg.MaxContentChars(),
	}
	srv.registerTools(cfg.IterativeRetrievalEnabled(), cfg.GroundingEnabled())

	return srv, nil
}

// RunStdio serves the protocol over stdio until the context is cancelled. Use
// it when the MCP client spawns amoxtli as a subprocess (one process per
// client).
func (s *Server) RunStdio(ctx context.Context) error {
	if err := s.mcp.Run(ctx, &mcp.StdioTransport{}); err != nil {
		return errors.WithStack(err)
	}

	return nil
}

// RunHTTP serves the protocol over the streamable HTTP transport on addr,
// until the context is cancelled. A single long-lived process handles many
// concurrent client sessions (the search path is read-only), which is what
// makes a shared, multi-user deployment possible.
func (s *Server) RunHTTP(ctx context.Context, addr string) error {
	handler := mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return s.mcp },
		&mcp.StreamableHTTPOptions{Logger: slog.Default()},
	)

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return errors.WithStack(err)
	}

	slog.InfoContext(ctx, "serving MCP over HTTP", slog.String("addr", addr))

	return serveHTTP(ctx, listener, handler)
}

// serveHTTP serves handler until the context is cancelled (e.g. SIGINT) or the
// listener fails. Either way it then waits for the in-flight requests, up to
// shutdownTimeout: the caller closes the runtime they use right after.
func serveHTTP(ctx context.Context, listener net.Listener, handler http.Handler) error {
	ctx, stop := context.WithCancel(ctx)

	srv := &http.Server{Handler: endStreams(ctx, handler)}

	drained := make(chan struct{})
	go func() {
		defer close(drained)

		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			slog.WarnContext(ctx, "could not shut down http server cleanly", slog.Any("error", err))
		}
	}()

	// Serve returns as soon as the shutdown starts, or without one when the
	// listener fails.
	err := srv.Serve(listener)
	stop()
	<-drained

	if !errors.Is(err, http.ErrServerClosed) {
		return errors.WithStack(err)
	}

	return nil
}

// endStreams cancels the GET requests when ctx is done. A client holds one open
// to receive the server's messages: the shutdown would wait for it in vain.
func endStreams(ctx context.Context, handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			streamCtx, cancel := context.WithCancel(r.Context())
			defer cancel()
			defer context.AfterFunc(ctx, cancel)()

			r = r.WithContext(streamCtx)
		}

		handler.ServeHTTP(w, r)
	})
}

// Close releases the underlying runtime.
func (s *Server) Close() error {
	return s.rt.Close()
}
