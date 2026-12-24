package httpapi

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"time"

	"labops/internal/config"
	"labops/internal/dataops"
	"labops/internal/db"
	"labops/internal/k8s"

	"golang.org/x/sync/errgroup"
)

func Serve(parent context.Context, c config.Config, api *k8s.Client, store *db.Store) error {
	s := newServer(api, store, c.Mutations)
	s.dataops = dataops.New(c.DataOpsInternalURL, c.DataOpsOpsToken, os.Getenv("DATAOPS_AI_CONTROL_TOKEN"), os.Getenv("AI_CONTROL_TOKEN"))
	s.dataopsStore = store
	s.dataopsMutations = c.DataOpsMutations
	g, ctx := errgroup.WithContext(parent)
	s.root = ctx
	for _, run := range []func(context.Context){s.runBackups, s.trackCassetto, s.runWatchdog} {
		g.Go(func() error { run(ctx); return nil })
	}
	if s.dataops != nil {
		g.Go(func() error {
			s.dataops.RunReconciler(ctx, store)
			return nil
		})
	}
	mux := s.routes()
	for _, side := range []struct {
		addr     string
		internal bool
	}{{c.Internal, true}, {c.Ingress, false}} {
		srv := &http.Server{Addr: side.addr, Handler: s.guard(mux, side.internal), BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 3 * time.Minute, IdleTimeout: time.Minute}
		g.Go(func() error {
			if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
				return err
			}
			return nil
		})
		g.Go(func() error {
			<-ctx.Done()
			drain, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := srv.Shutdown(drain); err != nil {
				return srv.Close()
			}
			return nil
		})
	}
	err := g.Wait()
	// No new verification may start after the HTTP handlers drain.
	s.cassettoMu.Lock()
	s.background.Wait()
	s.cassettoMu.Unlock()
	return err
}
