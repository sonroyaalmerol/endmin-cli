package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"strings"
	"sync"
	"time"
)

// pprofEnv names the address the daemon serves its profiles on, such as
// 127.0.0.1:6060; unset serves none.
const pprofEnv = "ENDMIN_PPROF"

const errorKey = "error"

// servePprof serves the Go profiles on the address in pprofEnv until ctx ends,
// so the memory of a running daemon can be measured.
func servePprof(ctx context.Context, logger *slog.Logger) {
	addr := strings.TrimSpace(os.Getenv(pprofEnv))
	if addr == "" {
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		logger.Warn("serve profiles", "addr", addr, errorKey, err)
		return
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	serveCtx, stop := context.WithCancel(ctx)
	var closed sync.WaitGroup
	closed.Add(1)
	defer closed.Wait()
	defer stop()
	go func() {
		defer closed.Done()
		<-serveCtx.Done()
		if err := srv.Close(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Warn("close profiles", errorKey, err)
		}
	}()
	logger.Info("serving profiles", "addr", ln.Addr().String())
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Warn("serve profiles", errorKey, err)
	}
}
