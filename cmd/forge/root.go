package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/store"
	"github.com/waywalkerxp/forgego/internal/version"
)

type appContext struct {
	configPath string
	logLevel   string
	serverFlag string
	cfg        config.Config
	logger     *slog.Logger
}

// NewRootCmd builds a fresh forge CLI command tree with no shared global state.
func NewRootCmd() *cobra.Command {
	app := &appContext{}

	rootCmd := &cobra.Command{
		Use:           "forge",
		Short:         "Audiobook ingestion, normalization, and shelving engine",
		Long:          "forge manages deterministic audiobook processing, immutable FORGE_ID tracking, SQLite state, and AI-assisted metadata cleanup.",
		Version:       version.Full(),
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			return app.loadConfig(cmd)
		},
	}
	rootCmd.SetVersionTemplate("{{.Version}}\n")

	rootCmd.PersistentFlags().StringVar(&app.configPath, "config", "", "path to YAML or TOML config file")
	rootCmd.PersistentFlags().StringVar(&app.logLevel, "log-level", "", "log level override (debug, info, warn, error)")
	rootCmd.PersistentFlags().StringVar(&app.serverFlag, "server", "", "forge serve base URL (default: FORGE_SERVER_URL or http://<server.host>:<server.port>)")

	rootCmd.AddCommand(
		newServeCmd(app),
		newTUICmd(app),
		newCLICmd(app),
		newRunCmd(app),
		newVersionCmd(),
	)

	return rootCmd
}

func (a *appContext) loadConfig(cmd *cobra.Command) error {
	cfg, err := config.Load(config.LoadOptions{
		ConfigFile: a.configPath,
		BindHook: func(v *viper.Viper) error {
			if cmd.Flags().Changed("log-level") {
				v.Set("log_level", a.logLevel)
			}
			if f := cmd.Flags().Lookup("host"); f != nil && f.Changed {
				if err := v.BindPFlag("server.host", f); err != nil {
					return err
				}
			}
			if f := cmd.Flags().Lookup("port"); f != nil && f.Changed {
				if err := v.BindPFlag("server.port", f); err != nil {
					return err
				}
			}
			return nil
		},
	})
	if err != nil {
		return err
	}

	a.cfg = cfg
	a.logger = newLogger(cmd.ErrOrStderr(), cfg.LogLevel)
	return nil
}

func (a *appContext) openStore(ctx context.Context) (*store.Store, error) {
	return store.Open(ctx, a.cfg.EffectiveDBPath(), store.WithBusyTimeout(a.cfg.Database.BusyTimeout))
}

func (a *appContext) serverURL() string {
	if s := strings.TrimSpace(a.serverFlag); s != "" {
		return s
	}
	if s := strings.TrimSpace(os.Getenv("FORGE_SERVER_URL")); s != "" {
		return s
	}
	return "http://" + a.cfg.ListenAddr()
}

func (a *appContext) apiClient() *api.Client {
	return api.NewClient(a.serverURL(), nil)
}

func newLogger(w io.Writer, level string) *slog.Logger {
	lvl := slog.LevelInfo
	switch level {
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: lvl}))
}

func writeLine(w io.Writer, format string, args ...any) error {
	_, err := fmt.Fprintf(w, format+"\n", args...)
	return err
}
