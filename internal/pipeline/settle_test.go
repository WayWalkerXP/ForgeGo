package pipeline_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/waywalkerxp/forgego/internal/pipeline"
)

func TestPartitionSettled_StabilityAndAge(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	agedFile := filepath.Join(dir, "aged.m4b")
	freshFile := filepath.Join(dir, "fresh.m4b")
	changingFile := filepath.Join(dir, "changing.m4b")

	for _, p := range []string{agedFile, freshFile, changingFile} {
		if err := os.WriteFile(p, []byte("initial"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	oldTime := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(agedFile, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes aged: %v", err)
	}
	if err := os.Chtimes(changingFile, oldTime, oldTime); err != nil {
		t.Fatalf("chtimes changing: %v", err)
	}

	// Mutate changingFile mid-window so stability check catches it.
	done := make(chan struct{})
	go func() {
		defer close(done)
		time.Sleep(25 * time.Millisecond)
		_ = os.WriteFile(changingFile, []byte("initial + more bytes written"), 0o644)
	}()

	candidates := []pipeline.Candidate{
		{Path: agedFile, Files: []string{agedFile}},
		{Path: freshFile, Files: []string{freshFile}},
		{Path: changingFile, Files: []string{changingFile}},
	}

	split, err := pipeline.PartitionSettled(context.Background(), candidates, 80*time.Millisecond, 1*time.Minute)
	<-done
	if err != nil {
		t.Fatalf("PartitionSettled: %v", err)
	}

	if len(split.Ready) != 1 || split.Ready[0].Path != agedFile {
		t.Fatalf("Ready = %+v, want only %q", split.Ready, agedFile)
	}
	if len(split.Pending) != 2 {
		t.Fatalf("Pending count = %d, want 2 (%+v)", len(split.Pending), split.Pending)
	}
}
