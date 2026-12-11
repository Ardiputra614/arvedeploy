package build

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/arvedeploy/arvedeploy/internal/models"
)

var (
	repoFullNameRegex  = regexp.MustCompile(`^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	branchRegex        = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,250}$`)
	commitSHARegex     = regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
	pathComponentRegex = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

// ValidateRepoFullName accepts only a GitHub owner/name pair.
func ValidateRepoFullName(v string) error {
	if !repoFullNameRegex.MatchString(v) {
		return errors.New("repo_full_name must be in owner/name format")
	}
	parts := strings.Split(v, "/")
	if len(parts) != 2 {
		return errors.New("repo_full_name must be in owner/name format")
	}
	for _, part := range parts {
		if part == "." || part == ".." || strings.Contains(part, "..") {
			return errors.New("repo_full_name contains an unsafe path segment")
		}
	}
	return nil
}

// ValidateBranch rejects branch names that could be interpreted as git options
// or escape a ref namespace.
func ValidateBranch(branch string) error {
	if branch == "" || !branchRegex.MatchString(branch) ||
		strings.Contains(branch, "..") || strings.HasPrefix(branch, "/") ||
		strings.HasSuffix(branch, "/") || strings.HasPrefix(branch, "-") {
		return errors.New("invalid branch name")
	}
	for _, part := range strings.Split(branch, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return errors.New("invalid branch name")
		}
	}
	return nil
}

// ValidateCommitSHA ensures a full 40-character git object ID.
func ValidateCommitSHA(v string) error {
	if !commitSHARegex.MatchString(v) {
		return errors.New("commit_sha must be a 40-character hex SHA")
	}
	return nil
}

// NormalizeOutputDir validates a static build output path relative to the
// repository root. Empty defaults to "dist".
func NormalizeOutputDir(preset models.RuntimePreset, v string) (string, error) {
	if preset == models.PresetGoBinary {
		// Optional: the built frontend (e.g. frontend/dist) shipped with the
		// Go binary as ./public.
		v = strings.TrimSpace(v)
		if v == "" {
			return "", nil
		}
		if !validRelativePath(v) || v == "." || !strings.Contains(v, "/") {
			return "", errors.New("frontend output must be a folder inside the frontend project, like frontend/dist")
		}
		return filepath.ToSlash(filepath.Clean(v)), nil
	}
	if preset != models.PresetReactStatic {
		return strings.TrimSpace(v), nil
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return "dist", nil
	}
	if !validRelativePath(v) || v == "." {
		return "", errors.New("output_dir must be a relative directory inside the repository")
	}
	return filepath.ToSlash(filepath.Clean(v)), nil
}

// NormalizeBuildTarget validates a Go main package path relative to the
// repository root. Empty defaults to ".".
func NormalizeBuildTarget(preset models.RuntimePreset, v string) (string, error) {
	if preset != models.PresetGoBinary {
		return strings.TrimSpace(v), nil
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return ".", nil
	}
	if v == "." || v == "./" {
		return ".", nil
	}
	trimmed := strings.TrimPrefix(v, "./")
	if !validRelativePath(trimmed) {
		return "", errors.New("build_target must be a relative Go package path inside the repository")
	}
	return "./" + filepath.ToSlash(filepath.Clean(trimmed)), nil
}

func validRelativePath(v string) bool {
	if v == "" || strings.HasPrefix(v, "/") || strings.ContainsAny(v, "\\\x00\r\n") {
		return false
	}
	cleaned := filepath.Clean(v)
	if cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(cleaned), "/") {
		if part == "" || part == "." || part == ".." || !pathComponentRegex.MatchString(part) {
			return false
		}
	}
	return true
}

func repoURL(repoFullName string) (string, error) {
	if err := ValidateRepoFullName(repoFullName); err != nil {
		return "", err
	}
	return fmt.Sprintf("https://github.com/%s.git", repoFullName), nil
}

// SettingsFingerprint identifies the build settings that change what a
// source build produces. A staged artifact is reused only when it was built
// with the same fingerprint as the project has now.
func SettingsFingerprint(p *models.Project) string {
	target, err := NormalizeBuildTarget(p.Preset, p.BuildTarget)
	if err != nil {
		target = p.BuildTarget
	}
	output, err := NormalizeOutputDir(p.Preset, p.OutputDir)
	if err != nil {
		output = p.OutputDir
	}
	key := "v1\x00" + string(p.Preset) + "\x00" + target + "\x00" + output
	// Version settings are added only when set, so projects without them
	// keep the fingerprint their staged builds were made with.
	if p.GoVersion != "" || p.NodeVersion != "" || p.PHPVersion != "" {
		key += "\x00versions\x00" + p.GoVersion + "\x00" + p.NodeVersion + "\x00" + p.PHPVersion
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}
