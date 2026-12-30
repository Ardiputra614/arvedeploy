package artifact

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

const (
	MaxFileCount          = 10000
	MaxTotalExtractedSize = 512 * 1024 * 1024 // 512 MiB
	MaxDecompressionRatio = 25
)

var (
	ErrDigestMismatch  = errors.New("artifact digest mismatch")
	ErrPathTraversal   = errors.New("unsafe path traversal or absolute path in artifact")
	ErrUnsafeLink      = errors.New("unsafe symlink or hardlink in artifact")
	ErrUnsupportedType = errors.New("unsupported special file or device node in artifact")
	ErrRatioExceeded   = errors.New("artifact decompression ratio or size limit exceeded")
	ErrInvalidManifest = errors.New("invalid artifact manifest")
	sha256HexRegex     = regexp.MustCompile(`^[a-fA-F0-9]{64}$`)
	commitSHARegex     = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
	runtimeVerRegex    = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`)
	projectIDRegex     = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

// ValidateProjectID ensures a project identifier is safe to use as a path segment.
func ValidateProjectID(id string) error {
	if !projectIDRegex.MatchString(id) {
		return fmt.Errorf("%w: invalid project_id", ErrInvalidManifest)
	}
	return nil
}

type Manifest struct {
	SchemaVersion int                  `json:"schema_version"`
	ProjectID     string               `json:"project_id"`
	CommitSHA     string               `json:"commit_sha"`
	Preset        models.RuntimePreset `json:"preset"`
	Artifact      string               `json:"artifact"`
	SHA256        string               `json:"sha256"`
	CreatedAt     string               `json:"created_at"`
	Entrypoint    string               `json:"entrypoint"`
	// BuildSettings fingerprints the project's build settings (preset, Go
	// package, frontend folder) for artifacts built from source, so a staged
	// build is not reused after those settings change.
	BuildSettings string `json:"build_settings,omitempty"`
	// RuntimeTool (node or php) and RuntimeVersion name the toolchain the app
	// needs to run when it was built elsewhere, so the worker can install it
	// first. An empty version is the server's pinned one.
	RuntimeTool    string `json:"runtime_tool,omitempty"`
	RuntimeVersion string `json:"runtime_version,omitempty"`
}

// UploadedMarker is written next to manifest.json when an artifact was
// uploaded through the API rather than built from source on this server.
const UploadedMarker = "uploaded"

func ParseAndValidateManifest(data []byte, expectedProjectID string) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidManifest, err)
	}
	if m.SchemaVersion != 1 {
		return nil, fmt.Errorf("%w: unsupported schema_version %d", ErrInvalidManifest, m.SchemaVersion)
	}
	if m.ProjectID == "" || (expectedProjectID != "" && m.ProjectID != expectedProjectID) {
		return nil, fmt.Errorf("%w: project_id mismatch", ErrInvalidManifest)
	}
	if err := ValidateProjectID(m.ProjectID); err != nil {
		return nil, err
	}
	if !commitSHARegex.MatchString(m.CommitSHA) {
		return nil, fmt.Errorf("%w: commit_sha must be 40-char hex", ErrInvalidManifest)
	}
	if !m.Preset.Valid() {
		return nil, fmt.Errorf("%w: invalid preset %q", ErrInvalidManifest, m.Preset)
	}
	if !m.Preset.Supported() {
		return nil, fmt.Errorf("%w: preset %q is not supported", ErrInvalidManifest, m.Preset)
	}
	if !sha256HexRegex.MatchString(m.SHA256) {
		return nil, fmt.Errorf("%w: invalid sha256 digest", ErrInvalidManifest)
	}
	if filepath.IsAbs(m.Entrypoint) || strings.Contains(m.Entrypoint, "..") {
		return nil, fmt.Errorf("%w: entrypoint must be relative to release root", ErrInvalidManifest)
	}
	switch m.RuntimeTool {
	case "", "node", "php":
	default:
		return nil, fmt.Errorf("%w: invalid runtime_tool", ErrInvalidManifest)
	}
	if m.RuntimeVersion != "" && (m.RuntimeTool == "" || !runtimeVerRegex.MatchString(m.RuntimeVersion)) {
		return nil, fmt.Errorf("%w: invalid runtime_version", ErrInvalidManifest)
	}
	return &m, nil
}

// VerifyFileSHA256 verifies the SHA-256 hex digest of a file.
func VerifyFileSHA256(path, expectedHex string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(actual, expectedHex) {
		return fmt.Errorf("%w: expected %s, got %s", ErrDigestMismatch, expectedHex, actual)
	}
	return nil
}

// SafeExtractTarGz extracts a .tar.gz archive into destDir after enforcing strict security checks.
func SafeExtractTarGz(archivePath, destDir string, maxArchiveBytes int64) error {
	info, err := os.Stat(archivePath)
	if err != nil {
		return err
	}
	if info.Size() > maxArchiveBytes {
		return fmt.Errorf("%w: archive size %d exceeds limit %d", ErrRatioExceeded, info.Size(), maxArchiveBytes)
	}

	absDest, err := filepath.Abs(destDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(absDest, 0o750); err != nil {
		return err
	}

	f, err := os.Open(archivePath)
	if err != nil {
		return err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("gzip reader: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var fileCount int
	var totalExtracted int64
	compressedSize := info.Size()
	if compressedSize < 1 {
		compressedSize = 1
	}

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("tar read: %w", err)
		}

		fileCount++
		if fileCount > MaxFileCount {
			return fmt.Errorf("%w: file count exceeds %d", ErrRatioExceeded, MaxFileCount)
		}

		cleanRel, err := sanitizeTarPath(absDest, hdr.Name)
		if err != nil {
			return err
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(cleanRel, 0o750); err != nil {
				return err
			}
		case tar.TypeReg:
			if hdr.Size < 0 || totalExtracted+hdr.Size > MaxTotalExtractedSize {
				return fmt.Errorf("%w: total extracted size exceeds limit", ErrRatioExceeded)
			}
			if (totalExtracted+hdr.Size)/compressedSize > MaxDecompressionRatio && (totalExtracted+hdr.Size) > 10*1024*1024 {
				return fmt.Errorf("%w: suspicious decompression ratio", ErrRatioExceeded)
			}
			if err := os.MkdirAll(filepath.Dir(cleanRel), 0o750); err != nil {
				return err
			}
			mode := os.FileMode(hdr.Mode) & 0o755
			out, err := os.OpenFile(cleanRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err != nil {
				return err
			}
			n, copyErr := io.CopyN(out, tr, hdr.Size)
			closeErr := out.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
			totalExtracted += n
		case tar.TypeSymlink, tar.TypeLink:
			return fmt.Errorf("%w: %s -> %s", ErrUnsafeLink, hdr.Name, hdr.Linkname)
		default:
			return fmt.Errorf("%w: typeflag %v on %s", ErrUnsupportedType, hdr.Typeflag, hdr.Name)
		}
	}
	return nil
}

func sanitizeTarPath(absDest, name string) (string, error) {
	if name == "" || strings.HasPrefix(name, "/") || strings.HasPrefix(name, `\`) {
		return "", fmt.Errorf("%w: %s", ErrPathTraversal, name)
	}
	cleaned := filepath.Clean(name)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %s", ErrPathTraversal, name)
	}
	target := filepath.Join(absDest, cleaned)
	if target != absDest && !strings.HasPrefix(target, absDest+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: %s", ErrPathTraversal, name)
	}
	return target, nil
}
