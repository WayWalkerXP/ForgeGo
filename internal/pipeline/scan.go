package pipeline

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

var (
	supportedAudioExts = map[string]struct{}{
		".m4b":  {},
		".m4a":  {},
		".mp3":  {},
		".flac": {},
		".ogg":  {},
		".oga":  {},
		".opus": {},
		".aac":  {},
	}

	inProgressStemRe = regexp.MustCompile(`(?i)\.(tmp|part|partial|forge-tmp)$`)
)

// Candidate represents one discovered audiobook (either a single audio file
// or a directory containing one or more sorted audio tracks).
type Candidate struct {
	Path     string
	IsFolder bool
	Files    []string
}

// ScanResult holds all discovered candidates, pending archives, and non-fatal issues.
type ScanResult struct {
	Candidates        []Candidate
	Archives          []string
	SkippedInProgress []string
	Errors            []string
}

// IsAudioFile reports whether path has a supported audiobook extension.
func IsAudioFile(path string) bool {
	_, ok := supportedAudioExts[strings.ToLower(filepath.Ext(path))]
	return ok
}

// IsUploadTempFile reports whether path matches ForgeGo's in-flight upload
// staging pattern (.upload-*.part) or ends with a .part temporary suffix.
func IsUploadTempFile(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	return strings.HasPrefix(base, ".upload-") || strings.HasSuffix(base, ".part")
}

// IsInProgress reports whether path looks like a hidden or in-flight temporary file.
func IsInProgress(path string) bool {
	base := filepath.Base(path)
	if strings.HasPrefix(base, ".") || IsUploadTempFile(base) {
		return true
	}
	if inProgressStemRe.MatchString(base) {
		return true
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return inProgressStemRe.MatchString(stem)
}

// Scan walks root to discover audio candidates and archive files without mutating disk,
// skipping hidden directories and the default "duplicates" subdirectory.
func Scan(root string) (ScanResult, error) {
	return ScanDir(root, true)
}

// ScanDir walks root to discover audio candidates and archive files without mutating disk.
// When skipDuplicatesSubdir is true, child directories named "duplicates" are skipped
// (used for incoming_dir scans); holding scans of archive_dir / duplicates_dir pass false.
func ScanDir(root string, skipDuplicatesSubdir bool) (ScanResult, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return ScanResult{}, err
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return ScanResult{}, err
	}
	if !info.IsDir() {
		return ScanResult{}, &os.PathError{Op: "scan", Path: absRoot, Err: fs.ErrInvalid}
	}

	var result ScanResult
	folderFiles := make(map[string][]string)

	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			result.Errors = append(result.Errors, walkErr.Error())
			return nil
		}
		if path == absRoot {
			return nil
		}

		name := d.Name()
		if d.IsDir() {
			// Ignore hidden dirs (and default duplicates subdir when scanning incoming).
			if strings.HasPrefix(name, ".") || (skipDuplicatesSubdir && strings.EqualFold(name, "duplicates")) {
				return filepath.SkipDir
			}
			return nil
		}

		if IsInProgress(path) {
			result.SkippedInProgress = append(result.SkippedInProgress, path)
			return nil
		}

		if IsArchive(path) {
			result.Archives = append(result.Archives, path)
			return nil
		}

		if !IsAudioFile(path) {
			return nil
		}

		dir := filepath.Dir(path)
		if dir == absRoot {
			// Single audio file sitting directly in incoming root is its own book.
			result.Candidates = append(result.Candidates, Candidate{
				Path:     path,
				IsFolder: false,
				Files:    []string{path},
			})
		} else {
			folderFiles[dir] = append(folderFiles[dir], path)
		}
		return nil
	})
	if err != nil {
		return result, err
	}

	dirs := make([]string, 0, len(folderFiles))
	for dir := range folderFiles {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)

	for _, dir := range dirs {
		files := folderFiles[dir]
		sort.Slice(files, func(i, j int) bool {
			return NaturalLess(files[i], files[j])
		})
		result.Candidates = append(result.Candidates, Candidate{
			Path:     dir,
			IsFolder: true,
			Files:    files,
		})
	}

	sort.Slice(result.Candidates, func(i, j int) bool {
		return result.Candidates[i].Path < result.Candidates[j].Path
	})
	sort.Strings(result.Archives)
	sort.Strings(result.SkippedInProgress)

	return result, nil
}

// NaturalLess compares two strings with embedded integer chunks ordered numerically
// (so "Chapter 2.mp3" sorts before "Chapter 10.mp3").
func NaturalLess(a, b string) bool {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		ra, rb := rune(a[ia]), rune(b[ib])
		if unicode.IsDigit(ra) && unicode.IsDigit(rb) {
			ja := ia
			for ja < len(a) && unicode.IsDigit(rune(a[ja])) {
				ja++
			}
			jb := ib
			for jb < len(b) && unicode.IsDigit(rune(b[jb])) {
				jb++
			}
			na, errA := strconv.Atoi(a[ia:ja])
			nb, errB := strconv.Atoi(b[ib:jb])
			if errA == nil && errB == nil && na != nb {
				return na < nb
			}
			if a[ia:ja] != b[ib:jb] {
				return a[ia:ja] < b[ib:jb]
			}
			ia, ib = ja, jb
			continue
		}
		if a[ia] != b[ib] {
			return a[ia] < b[ib]
		}
		ia++
		ib++
	}
	return len(a) < len(b)
}
