package main

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/api"
	"github.com/waywalkerxp/forgego/internal/config"
	"github.com/waywalkerxp/forgego/internal/jobs"
	"github.com/waywalkerxp/forgego/internal/pipeline"
	"github.com/waywalkerxp/forgego/internal/secrets"
	"github.com/waywalkerxp/forgego/internal/store"
)

func TestCLI_Commands(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	incomingDir := filepath.Join(base, "incoming")
	outputDir := filepath.Join(base, "output")
	archiveDir := filepath.Join(base, "archive")
	stateDir := filepath.Join(base, "state")
	dbPath := filepath.Join(stateDir, "forge.sqlite3")
	if err := os.MkdirAll(incomingDir, 0o755); err != nil {
		t.Fatalf("mkdir incoming: %v", err)
	}

	cfgPath := filepath.Join(base, "config.yaml")
	err := os.WriteFile(cfgPath, []byte(`
paths:
  incoming_dir: `+incomingDir+`
  output_dir: `+outputDir+`
  archive_dir: `+archiveDir+`
  state_dir: `+stateDir+`
  db_path: `+dbPath+`
`), 0o600)
	if err != nil {
		t.Fatalf("write config: %v", err)
	}

	tests := []struct {
		name       string
		args       []string
		wantSubstr string
		wantErr    bool
	}{
		{
			name:       "version command",
			args:       []string{"version"},
			wantSubstr: "forge 0.2-b",
		},
		{
			name:       "version flag",
			args:       []string{"--version"},
			wantSubstr: "forge 0.2-b",
		},
		{
			name:       "cli status initializes db in WAL mode (local)",
			args:       []string{"cli", "status", "--local", "--config", cfgPath},
			wantSubstr: "journal_mode=wal, schema=v12",
		},
		{
			name:       "cli scan empty incoming dir (local)",
			args:       []string{"cli", "scan", "--local", "--config", cfgPath},
			wantSubstr: "scan complete: candidates=0",
		},
		{
			name:       "cli review empty queue (local)",
			args:       []string{"cli", "review", "--local", "--config", cfgPath},
			wantSubstr: "no proposals found",
		},
		{
			name:       "run command on empty incoming dir",
			args:       []string{"run", "--skip-settle", "--config", cfgPath},
			wantSubstr: "forge run complete: processed=0",
		},
		{
			name:    "tui errors clearly when daemon unreachable",
			args:    []string{"tui", "--server", "http://127.0.0.1:1", "--config", cfgPath},
			wantErr: true,
		},
		{
			name:    "cli revert requires operation id",
			args:    []string{"cli", "revert", "--local", "--config", cfgPath},
			wantErr: true,
		},
		{
			name:    "cli revert missing operation returns error",
			args:    []string{"cli", "revert", "999", "--local", "--config", cfgPath},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cmd := NewRootCmd()
			var outBuf, errBuf bytes.Buffer
			cmd.SetOut(&outBuf)
			cmd.SetErr(&errBuf)
			cmd.SetArgs(tt.args)

			err := cmd.ExecuteContext(context.Background())
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error for args %v, got nil", tt.args)
				}
				return
			}
			if err != nil {
				t.Fatalf("ExecuteContext(%v) error: %v (stderr=%s)", tt.args, err, errBuf.String())
			}
			if !strings.Contains(outBuf.String(), tt.wantSubstr) {
				t.Errorf("stdout = %q, want substring %q", outBuf.String(), tt.wantSubstr)
			}
		})
	}
}

func TestCLI_ServeGracefulShutdown(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	cfgPath := filepath.Join(base, "config.yaml")
	err := os.WriteFile(cfgPath, []byte(`
paths:
  state_dir: `+filepath.Join(base, "state")+`
  db_path: `+filepath.Join(base, "state", "forge.sqlite3")+`
server:
  host: 127.0.0.1
  port: 18484
`), 0o600)
	if err != nil {
		t.Fatalf("write config: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()

	cmd := NewRootCmd()
	var outBuf, errBuf bytes.Buffer
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"serve", "--config", cfgPath})

	if err := cmd.ExecuteContext(ctx); err != nil {
		t.Fatalf("serve ExecuteContext: %v (stderr=%s)", err, errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "serving at http://127.0.0.1:18484") {
		t.Errorf("stdout = %q, want serving banner", outBuf.String())
	}
}

func TestCLI_DaemonSyncCommands(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	base := t.TempDir()
	incoming := filepath.Join(base, "incoming")
	stateDir := filepath.Join(base, "state")
	dbPath := filepath.Join(stateDir, "forge.sqlite3")
	_ = os.MkdirAll(incoming, 0o755)
	_ = os.MkdirAll(stateDir, 0o755)

	cfg := config.Config{
		LogLevel: "info",
		Paths: config.PathsConfig{
			IncomingDir: incoming,
			OutputDir:   filepath.Join(base, "output"),
			ArchiveDir:  filepath.Join(base, "archive"),
			StateDir:    stateDir,
			DBPath:      dbPath,
		},
		Naming:      config.NamingConfig{ShelfTemplate: config.DefaultShelfTemplate, FilenameTemplate: config.DefaultFilenameTemplate},
		Encoding:    config.EncodingConfig{MaxBitrateKbps: 64, PreferredCodec: "libfdk_aac", FallbackCodec: "aac"},
		Safety:      config.SafetyConfig{SafeTagWrites: true},
		Concurrency: config.ConcurrencyConfig{FFmpegWorkers: 1, IOWorkers: 2, AIWorkers: 1},
		Server:      config.ServerConfig{Host: "127.0.0.1", Port: 8484},
		Database:    config.DatabaseConfig{BusyTimeout: 5 * time.Second},
	}

	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer st.Close()
	bus := jobs.NewEventBus()
	defer bus.Close()
	runner := jobs.NewRunner(cfg.Concurrency, st, bus, nil)
	defer func() { _ = runner.Shutdown(context.Background()) }()

	srv, err := api.NewServer(api.ServerOptions{
		Config:   cfg,
		Store:    st,
		Pipeline: pipeline.New(cfg, st, nil),
		Runner:   runner,
		Bus:      bus,
		Secrets:  secrets.Open(stateDir, secrets.WithForceFileBackend()),
	})
	if err != nil {
		t.Fatalf("api.NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// `forge cli status --server <url>` talks to daemon over REST API.
	cmd := NewRootCmd()
	var outBuf, errBuf bytes.Buffer
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs([]string{"cli", "status", "--server", ts.URL})
	if err := cmd.ExecuteContext(ctx); err != nil {
		t.Fatalf("cli status daemon: %v", err)
	}
	if !strings.Contains(outBuf.String(), "server: "+ts.URL) || !strings.Contains(outBuf.String(), "journal_mode=wal") {
		t.Errorf("unexpected daemon status output: %s", outBuf.String())
	}

	// `forge cli scan --server <url>` queues a scan job on the daemon.
	scanCmd := NewRootCmd()
	outBuf.Reset()
	scanCmd.SetOut(&outBuf)
	scanCmd.SetErr(&errBuf)
	scanCmd.SetArgs([]string{"cli", "scan", "--server", ts.URL})
	if err := scanCmd.ExecuteContext(ctx); err != nil {
		t.Fatalf("cli scan daemon: %v", err)
	}
	if !strings.Contains(outBuf.String(), "queued scan job #") {
		t.Errorf("unexpected daemon scan output: %s", outBuf.String())
	}
}
