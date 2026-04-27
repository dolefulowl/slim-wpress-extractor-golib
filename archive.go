// Package wpress extracts .wpress backup archives produced by
// All-in-One WP Migration. It supports only plain archives in both v1 and v2 format.
package wpress

import (
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const headerSize = 4377

// Entry holds metadata for a single file inside the archive.
type Entry struct {
	Name  string    // filename without path
	Path  string    // directory path inside the archive
	CRC32 string    // hex CRC32 (v2 only, empty otherwise)
	Mtime time.Time // modification time (zero if not set)
	Size  int64     // uncompressed file size in bytes
}

// FullPath returns the normalised path of the entry (Path + Name).
func (e Entry) FullPath() string {
	return normalizePath(e.Path, e.Name)
}

// Archive represents an open .wpress file.
type Archive struct {
	f    *os.File
	isV2 bool
}

// Open opens a .wpress archive and detects its format.
// The caller must call Close when done.
func Open(path string) (*Archive, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("wpress: cannot open file: %w", err)
	}

	a := &Archive{f: f}

	if err := a.validate(); err != nil {
		f.Close()
		return nil, err
	}

	return a, nil
}

// Close closes the underlying file.
func (a *Archive) Close() error {
	return a.f.Close()
}

// IsV2 reports whether the archive uses the v2 header format.
func (a *Archive) IsV2() bool {
	return a.isV2
}

// Extract extracts all files from the archive into destDir.
// progress is called with a value 0–100 after each file; pass nil to skip.
// Per-file CRC32 mismatches in v2 archives are returned as non-fatal
// warnings via the returned []error slice; a hard error stops extraction
// and is returned as the error return value.
func (a *Archive) Extract(destDir string, progress func(pct float64)) (warnings []error, err error) {
	stat, err := a.f.Stat()
	if err != nil {
		return nil, err
	}
	totalSize := stat.Size()

	if _, err := a.f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}

	for {
		hdr, err := a.readHeader()
		if err != nil {
			return warnings, fmt.Errorf("wpress: read header: %w", err)
		}
		if hdr.isEOF {
			break
		}

		outPath := safeOutputPath(destDir, hdr.entry.Name, hdr.entry.Path)
		if outPath == "" {
			warnings = append(warnings, fmt.Errorf("unsafe path skipped: %s", hdr.entry.FullPath()))
			if _, err := a.f.Seek(hdr.entry.Size, io.SeekCurrent); err != nil {
				return warnings, err
			}
			continue
		}

		if err := os.MkdirAll(filepath.Dir(outPath), 0755); err != nil {
			return warnings, fmt.Errorf("wpress: cannot create directory for %s: %w", outPath, err)
		}

		out, err := os.Create(outPath)
		if err != nil {
			return warnings, fmt.Errorf("wpress: cannot create %s: %w", outPath, err)
		}

		if err := a.streamContent(hdr.entry, out); err != nil {
			out.Close()
			return warnings, fmt.Errorf("wpress: extracting %s: %w", hdr.entry.FullPath(), err)
		}
		out.Close()

		// v2: verify per-file CRC32
		if a.isV2 && hdr.entry.CRC32 != "" {
			if actual, err := fileCRC32(outPath); err == nil && actual != hdr.entry.CRC32 {
				warnings = append(warnings, fmt.Errorf(
					"CRC32 mismatch for %s: expected %s, got %s",
					hdr.entry.FullPath(), hdr.entry.CRC32, actual,
				))
			}
		}

		if progress != nil && totalSize > 0 {
			cur, _ := a.f.Seek(0, io.SeekCurrent)
			progress(float64(cur) / float64(totalSize) * 100)
		}
	}
	return warnings, nil
}

// ── internal ──────────────────────────────────────────────────────────────────

type rawHeader struct {
	entry Entry
	isEOF bool
}

var hexRe = regexp.MustCompile(`^[0-9a-fA-F]{8}$`)

func isEOFBlock(b []byte) bool {
	if len(b) != headerSize {
		return false
	}
	if isV2EOFBlock(b) {
		return true
	}
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func isV2EOFBlock(b []byte) bool {
	if len(b) != headerSize {
		return false
	}
	for i := 0; i < 255; i++ {
		if b[i] != 0 {
			return false
		}
	}
	if strings.TrimSpace(nullStr(b[255:269])) == "" {
		return false
	}
	return hexRe.MatchString(string(b[4369:4377]))
}

func (a *Archive) validate() error {
	info, err := a.f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return nil
	}
	if info.Size() < headerSize {
		return fmt.Errorf("wpress: file too small to be a valid archive")
	}
	if _, err := a.f.Seek(-headerSize, io.SeekEnd); err != nil {
		return fmt.Errorf("wpress: corrupt archive: %w", err)
	}
	block := make([]byte, headerSize)
	if _, err := io.ReadFull(a.f, block); err != nil {
		return fmt.Errorf("wpress: cannot read EOF block: %w", err)
	}
	if !isEOFBlock(block) {
		return fmt.Errorf("wpress: not a valid .wpress archive (missing EOF marker)")
	}
	a.isV2 = isV2EOFBlock(block)

	if _, err := a.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return nil
}

func (a *Archive) readHeader() (rawHeader, error) {
	block := make([]byte, headerSize)
	if _, err := io.ReadFull(a.f, block); err != nil {
		return rawHeader{}, fmt.Errorf("read header block: %w", err)
	}

	if isEOFBlock(block) {
		return rawHeader{isEOF: true}, nil
	}

	var e Entry
	e.Name = nullStr(block[0:255])

	sizeStr := strings.TrimSpace(nullStr(block[255:269]))
	if sizeStr == "" {
		return rawHeader{}, fmt.Errorf("wpress: invalid size field in header")
	}
	if _, err := fmt.Sscanf(sizeStr, "%d", &e.Size); err != nil || e.Size < 0 {
		return rawHeader{}, fmt.Errorf("wpress: invalid file size: %q", sizeStr)
	}

	if mtimeStr := strings.TrimSpace(nullStr(block[269:281])); mtimeStr != "" {
		var mts int64
		if _, err := fmt.Sscanf(mtimeStr, "%d", &mts); err == nil && mts > 0 {
			e.Mtime = time.Unix(mts, 0).UTC()
		}
	}

	if a.isV2 {
		e.Path = nullStr(block[281:4369])
		e.CRC32 = strings.TrimSpace(string(block[4369:4377]))
	} else {
		e.Path = nullStr(block[281:4377])
	}

	return rawHeader{entry: e}, nil
}

// iterate calls fn for every entry. fn returns false to stop early.
func (a *Archive) iterate(fn func(Entry) bool) error {
	if _, err := a.f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	for {
		hdr, err := a.readHeader()
		if err != nil {
			return err
		}
		if hdr.isEOF {
			return nil
		}
		posAfter, _ := a.f.Seek(0, io.SeekCurrent)
		if !fn(hdr.entry) {
			return nil
		}
		// skip content if fn didn't consume it
		end := posAfter + hdr.entry.Size
		if cur, _ := a.f.Seek(0, io.SeekCurrent); cur < end {
			if _, err := a.f.Seek(end, io.SeekStart); err != nil {
				return err
			}
		}
	}
}

// streamContent copies entry.Size bytes from the current file position to dst.
func (a *Archive) streamContent(e Entry, dst io.Writer) error {
	_, err := io.CopyN(dst, a.f, e.Size)
	return err
}

// ── helpers ───────────────────────────────────────────────────────────────────

func nullStr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return strings.TrimSpace(string(b[:i]))
		}
	}
	return strings.TrimSpace(string(b))
}

func normalizePath(dir, name string) string {
	var p string
	if dir == "" || dir == "." {
		p = name
	} else {
		p = dir + "/" + name
	}
	for strings.HasPrefix(p, "./") {
		p = p[2:]
	}
	for strings.Contains(p, "//") {
		p = strings.ReplaceAll(p, "//", "/")
	}
	return p
}

var unsafeRe = regexp.MustCompile(`\.\./|\.\.\\|^/|^\\`)

func safeOutputPath(destDir, name, dir string) string {
	name = unsafeRe.ReplaceAllString(name, "")
	dir = unsafeRe.ReplaceAllString(dir, "")

	var full string
	if dir == "" || dir == "." {
		full = filepath.Join(destDir, name)
	} else {
		full = filepath.Join(destDir, dir, name)
	}

	absBase, _ := filepath.Abs(destDir)
	absOut, _ := filepath.Abs(full)
	if !strings.HasPrefix(absOut, absBase) {
		return ""
	}
	return full
}

func fileCRC32(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := crc32.NewIEEE()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%08x", h.Sum32()), nil
}


