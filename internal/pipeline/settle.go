package pipeline

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// UnsettledCandidate pairs a candidate with the reason it was deferred.
type UnsettledCandidate struct {
	Candidate Candidate
	Reason    string
}

// SettledSplit partitions candidates into ready-to-process vs still-changing.
type SettledSplit struct {
	Ready   []Candidate
	Pending []UnsettledCandidate
}

type fileSample struct {
	size  int64
	mtime time.Time
	err   error
}

// PartitionSettled checks both stability (size/mtime unchanged across settleWait)
// and minimum age (mtime at least minAge old) across all files in candidates.
// Hidden and in-flight temporary files (including .upload-*.part) are strictly ignored.
func PartitionSettled(ctx context.Context, candidates []Candidate, settleWait, minAge time.Duration) (SettledSplit, error) {
	filtered := make([]Candidate, 0, len(candidates))
	for _, cand := range candidates {
		if IsInProgress(cand.Path) {
			continue
		}
		validFiles := make([]string, 0, len(cand.Files))
		for _, f := range cand.Files {
			if IsInProgress(f) {
				continue
			}
			validFiles = append(validFiles, f)
		}
		if len(validFiles) == 0 {
			continue
		}
		c := cand
		c.Files = validFiles
		filtered = append(filtered, c)
	}

	before := make(map[string]fileSample)
	for _, cand := range filtered {
		for _, f := range cand.Files {
			before[f] = sampleFile(f)
		}
	}

	if settleWait > 0 && len(before) > 0 {
		timer := time.NewTimer(settleWait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return SettledSplit{}, ctx.Err()
		case <-timer.C:
		}
	}

	now := time.Now()
	var split SettledSplit
	for _, cand := range filtered {
		reason := ""
		for _, f := range cand.Files {
			if r := checkSettled(f, before[f], now, minAge); r != "" {
				reason = r
				break
			}
		}
		if reason != "" {
			split.Pending = append(split.Pending, UnsettledCandidate{
				Candidate: cand,
				Reason:    reason,
			})
		} else {
			split.Ready = append(split.Ready, cand)
		}
	}
	return split, nil
}

func sampleFile(path string) fileSample {
	info, err := os.Stat(path)
	if err != nil {
		return fileSample{err: err}
	}
	return fileSample{
		size:  info.Size(),
		mtime: info.ModTime(),
	}
}

func checkSettled(path string, prev fileSample, now time.Time, minAge time.Duration) string {
	base := filepath.Base(path)
	if prev.err != nil {
		return fmt.Sprintf("%s unreadable: %v", base, prev.err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Sprintf("%s disappeared during settle check", base)
	}
	if info.Size() != prev.size || !info.ModTime().Equal(prev.mtime) {
		return fmt.Sprintf("%s is still being written", base)
	}
	if minAge > 0 {
		age := now.Sub(info.ModTime())
		if age < minAge {
			return fmt.Sprintf("%s modified %s ago (waiting for %s)", base, age.Truncate(time.Second), minAge)
		}
	}
	return ""
}
