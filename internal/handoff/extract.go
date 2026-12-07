package handoff

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	DefaultMaxFiles      = 500
	DefaultMaxTotalBytes = 50 << 20 // 50 MiB
	safeFileMode         = 0o644
	safeDirMode          = 0o755
)

// ExtractOptions configures safe extraction of decrypted files to disk.
type ExtractOptions struct {
	Force           bool   // allow overwriting existing files
	MaxFiles        int    // default DefaultMaxFiles
	MaxTotalBytes   int64  // default DefaultMaxTotalBytes
	WorkdirBoundary string // optional: refuse writes outside this directory
}

// ExtractedFile records one file written to disk by ExtractFiles.
type ExtractedFile struct {
	RelPath string `json:"rel_path"`
	AbsPath string `json:"abs_path"`
	Bytes   int    `json:"bytes"`
}

// ValidateRelPath strictly validates a relative file path inside a bundle or
// handoff to prevent path traversal, Zip-Slip, Windows drive tricks, control
// characters, and .git metadata tampering.
func ValidateRelPath(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("empty path")
	}
	if strings.ContainsRune(raw, '\\') {
		return "", errors.New("backslashes are not allowed in portable paths")
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("control characters are not allowed in path")
		}
	}
	if strings.HasPrefix(raw, "/") {
		return "", errors.New("absolute paths are not allowed")
	}
	// Reject Windows drive-letter prefixes like "C:" or "C:/foo".
	if len(raw) >= 2 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) && raw[1] == ':' {
		return "", errors.New("drive-prefixed paths are not allowed")
	}

	parts := strings.Split(raw, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid path segment %q", seg)
		}
		if strings.EqualFold(seg, ".git") {
			return "", errors.New("writing into .git directories is forbidden")
		}
	}

	cleaned := path.Clean(raw)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("path escapes root: %q", raw)
	}
	return cleaned, nil
}

// ExtractFiles safely writes files into destDir using a two-pass check:
// every path, size cap, symlink check, boundary check, and overwrite check is
// validated BEFORE any bytes are written to disk.
func ExtractFiles(destDir string, files []File, opts ExtractOptions) ([]ExtractedFile, error) {
	if destDir == "" {
		return nil, errors.New("destination directory is required")
	}
	maxFiles := opts.MaxFiles
	if maxFiles <= 0 {
		maxFiles = DefaultMaxFiles
	}
	maxBytes := opts.MaxTotalBytes
	if maxBytes <= 0 {
		maxBytes = DefaultMaxTotalBytes
	}
	if len(files) > maxFiles {
		return nil, fmt.Errorf("bundle has %d files, exceeding limit of %d", len(files), maxFiles)
	}

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return nil, fmt.Errorf("resolve destination: %w", err)
	}
	if err := checkPathNoSymlink(absDest); err != nil {
		return nil, err
	}
	if opts.WorkdirBoundary != "" {
		if err := ensureWithinBoundary(absDest, opts.WorkdirBoundary); err != nil {
			return nil, err
		}
	}

	type prepared struct {
		rel  string
		abs  string
		data []byte
	}
	plan := make([]prepared, 0, len(files))
	seen := make(map[string]bool, len(files))
	var totalBytes int64

	// Pass 1: validate every file before touching disk.
	for _, f := range files {
		rel, err := ValidateRelPath(f.Title)
		if err != nil {
			return nil, fmt.Errorf("rejected unsafe path %q: %w", f.Title, err)
		}
		if seen[rel] {
			return nil, fmt.Errorf("duplicate file path %q", rel)
		}
		seen[rel] = true

		raw, err := DecodeFileBytes(f)
		if err != nil {
			return nil, err
		}
		totalBytes += int64(len(raw))
		if totalBytes > maxBytes {
			return nil, fmt.Errorf("total extracted size exceeds limit of %d bytes", maxBytes)
		}

		target := filepath.Join(absDest, filepath.FromSlash(rel))
		relCheck, err := filepath.Rel(absDest, target)
		if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
			return nil, fmt.Errorf("target path %q escapes destination", rel)
		}

		// Ensure no intermediate component or target itself is a symlink.
		if err := checkRelativeChainNoSymlink(absDest, rel); err != nil {
			return nil, err
		}

		// Overwrite check.
		if st, err := os.Lstat(target); err == nil {
			if st.Mode()&os.ModeSymlink != 0 {
				return nil, fmt.Errorf("refusing to write through symlink %q", rel)
			}
			if st.IsDir() {
				return nil, fmt.Errorf("target %q already exists as a directory", rel)
			}
			if !opts.Force {
				return nil, fmt.Errorf("file %q already exists (pass --force to overwrite)", rel)
			}
		} else if !os.IsNotExist(err) {
			return nil, fmt.Errorf("stat %q: %w", rel, err)
		}

		plan = append(plan, prepared{rel: rel, abs: target, data: raw})
	}

	// Pass 2: create directories and write non-executable files.
	if err := os.MkdirAll(absDest, safeDirMode); err != nil {
		return nil, fmt.Errorf("create destination dir: %w", err)
	}

	written := make([]ExtractedFile, 0, len(plan))
	for _, item := range plan {
		parent := filepath.Dir(item.abs)
		if err := os.MkdirAll(parent, safeDirMode); err != nil {
			return written, fmt.Errorf("create dir for %q: %w", item.rel, err)
		}
		flags := os.O_WRONLY | os.O_CREATE | os.O_TRUNC
		if !opts.Force {
			flags = os.O_WRONLY | os.O_CREATE | os.O_EXCL
		}
		f, err := os.OpenFile(item.abs, flags, safeFileMode)
		if err != nil {
			return written, fmt.Errorf("write %q: %w", item.rel, err)
		}
		_, werr := f.Write(item.data)
		cerr := f.Close()
		if werr != nil {
			return written, fmt.Errorf("write %q: %w", item.rel, werr)
		}
		if cerr != nil {
			return written, fmt.Errorf("close %q: %w", item.rel, cerr)
		}
		// Explicitly enforce non-executable mode even if Force overwrote an executable file.
		if err := os.Chmod(item.abs, safeFileMode); err != nil {
			return written, fmt.Errorf("chmod %q: %w", item.rel, err)
		}
		written = append(written, ExtractedFile{
			RelPath: item.rel,
			AbsPath: item.abs,
			Bytes:   len(item.data),
		})
	}
	return written, nil
}

// checkPathNoSymlink checks whether path itself (if it already exists) is a symlink.
func checkPathNoSymlink(p string) error {
	st, err := os.Lstat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat %s: %w", p, err)
	}
	if st.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to use symlink destination %q", p)
	}
	if !st.IsDir() {
		return fmt.Errorf("destination %q exists and is not a directory", p)
	}
	return nil
}

// checkRelativeChainNoSymlink walks each existing path component beneath base
// and rejects any symlink to prevent symlink traversal escapes.
func checkRelativeChainNoSymlink(base, rel string) error {
	parts := strings.Split(rel, "/")
	cur := base
	for i, seg := range parts {
		cur = filepath.Join(cur, seg)
		st, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return fmt.Errorf("lstat %q: %w", cur, err)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing to traverse symlink component %q in %q", seg, rel)
		}
		if i < len(parts)-1 && !st.IsDir() {
			return fmt.Errorf("parent component %q of %q is not a directory", seg, rel)
		}
	}
	return nil
}

// ensureWithinBoundary verifies absDest resides inside boundary (resolving
// symlinks on the deepest existing ancestor).
func ensureWithinBoundary(absDest, boundary string) error {
	absBound, err := filepath.Abs(boundary)
	if err != nil {
		return fmt.Errorf("resolve workdir boundary: %w", err)
	}
	realBound, err := filepath.EvalSymlinks(absBound)
	if err != nil {
		if os.IsNotExist(err) {
			realBound = absBound
		} else {
			return fmt.Errorf("eval boundary symlinks: %w", err)
		}
	}

	// Resolve symlinks on the deepest existing ancestor of absDest.
	cur := absDest
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
	realCur, err := filepath.EvalSymlinks(cur)
	if err != nil {
		realCur = cur
	}
	resolvedDest := filepath.Join(append([]string{realCur}, tail...)...)

	rel, err := filepath.Rel(realBound, resolvedDest)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return fmt.Errorf("destination %q is outside allowed workdir boundary %q", absDest, boundary)
	}
	return nil
}
