package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/spf13/cobra"

	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/audible"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/secrets"
	"github.com/waywalkerxp/forgego/internal/version"
)

func newServeCmd(app *appContext) *cobra.Command {
	var (
		host string
		port int
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the headless forge HTTP/SSE API and embedded Web UI",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			st, err := app.openStore(ctx)
			if err != nil {
				return fmt.Errorf("opening store: %w", err)
			}
			defer st.Close()

			bus := jobs.NewEventBus()
			defer bus.Close()

			runner := jobs.NewRunner(app.cfg.Concurrency, st, bus, app.logger)
			pipe := pipeline.New(app.cfg, st, app.logger)
			sec := secrets.Open(app.cfg.Paths.StateDir)
			var aud *audible.Client
			if app.cfg.Audible.Enabled {
				aud = audible.NewClient(audible.ClientOptions{
					Store:          st,
					DefaultRegion:  app.cfg.Audible.Region,
					CacheTTL:       app.cfg.Audible.CacheTTL,
					RequestTimeout: app.cfg.Audible.RequestTimeout,
				})
			}

			srv, err := api.NewServer(api.ServerOptions{
				Config:   app.cfg,
				Store:    st,
				Pipeline: pipe,
				Runner:   runner,
				Bus:      bus,
				Audible:  aud,
				Secrets:  sec,
				Logger:   app.logger,
			})
			if err != nil {
				return fmt.Errorf("initializing API server: %w", err)
			}

			ln, err := net.Listen("tcp", app.cfg.ListenAddr())
			if err != nil {
				return fmt.Errorf("listening on %s: %w", app.cfg.ListenAddr(), err)
			}

			httpSrv := &http.Server{
				Handler:           srv.Handler(),
				ReadHeaderTimeout: 10 * time.Second,
				IdleTimeout:       120 * time.Second,
			}

			if err := writeLine(cmd.OutOrStdout(), "forge %s serving at http://%s (db=%s, secrets=%s)", version.Short(), ln.Addr().String(), st.Path(), sec.Backend()); err != nil {
				_ = ln.Close()
				return err
			}

			errCh := make(chan error, 1)
			go func() {
				if err := httpSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
					errCh <- err
					return
				}
				errCh <- nil
			}()

			select {
			case <-ctx.Done():
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = httpSrv.Shutdown(shutdownCtx)
				_ = runner.Shutdown(shutdownCtx)
				return <-errCh
			case serveErr := <-errCh:
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = runner.Shutdown(shutdownCtx)
				return serveErr
			}
		},
	}

	cmd.Flags().StringVar(&host, "host", "", "listen host override")
	cmd.Flags().IntVar(&port, "port", 0, "listen port override")

	return cmd
}
