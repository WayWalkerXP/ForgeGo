package identity

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// SafeModifyFile stages a copy of path in the same directory, runs mutate on
// the temporary copy, verifies via verify (if non-nil), preserves permissions,
// and atomically renames the staged copy over path.
//
// When safe is false, mutate runs directly on path.
func SafeModifyFile(path string, safe bool, mutate func(targetPath string) error, verify func(targetPath string) error) error {
	if !safe {
		if err := mutate(path); err != nil {
			return err
		}
		if verify != nil {
			return verify(path)
		}
		return nil
	}

	origInfo, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat %q before tag write: %w", path, err)
	}

	dir := filepath.Dir(path)
	ext := filepath.Ext(path)
	base := filepath.Base(path)
	tmpFile, err := os.CreateTemp(dir, "."+base+".forge-tmp-*"+ext)
	if err != nil {
		return fmt.Errorf("creating temp file for %q: %w", path, err)
	}
	tmpPath := tmpFile.Name()

	cleanup := func() {
		_ = os.Remove(tmpPath)
	}

	if err := copyToFile(path, tmpFile); err != nil {
		_ = tmpFile.Close()
		cleanup()
		return fmt.Errorf("staging copy of %q: %w", path, err)
	}
	if err := tmpFile.Close(); err != nil {
		cleanup()
		return fmt.Errorf("closing staged copy of %q: %w", path, err)
	}

	if err := mutate(tmpPath); err != nil {
		cleanup()
		return err
	}

	if verify != nil {
		if err := verify(tmpPath); err != nil {
			cleanup()
			return fmt.Errorf("verifying modified %q: %w", path, err)
		}
	}

	if err := os.Chmod(tmpPath, origInfo.Mode().Perm()); err != nil {
		cleanup()
		return fmt.Errorf("preserving permissions on %q: %w", path, err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		cleanup()
		return fmt.Errorf("replacing %q atomically: %w", path, err)
	}

	return nil
}

func copyToFile(srcPath string, dst *os.File) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	if _, err := io.Copy(dst, src); err != nil {
		return err
	}
	return dst.Sync()
}
