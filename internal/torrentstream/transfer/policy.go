package transfer

import (
	"fmt"
	"math"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

const (
	// Default concurrency caps per Plan Section 5.2.
	DefaultDesktopMaxConcurrent = 2
	DefaultAndroidMaxConcurrent = 1

	// MinFreeSpaceReserveBytes enforces the fixed 200 MiB floor for volume headroom.
	MinFreeSpaceReserveBytes int64 = 200 * 1024 * 1024
	// ReserveVolumePercent enforces the 5% volume capacity headroom requirement.
	ReserveVolumePercent = 5
)

// DefaultMaxConcurrent returns the platform default concurrent download limit.
func DefaultMaxConcurrent() int {
	if runtime.GOOS == "android" {
		return DefaultAndroidMaxConcurrent
	}
	return DefaultDesktopMaxConcurrent
}

func satAddInt64(a, b int64) int64 {
	if a <= 0 {
		return max(b, 0)
	}
	if b <= 0 {
		return a
	}
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

// RequiredFreeBytes computes the required free space budget with saturating addition:
// max(5% of totalBytes, 200 MiB) + pendingBytes + reservedBytes + tempCopyBytes.
func RequiredFreeBytes(totalBytes, pendingBytes, reservedBytes, tempCopyBytes int64) int64 {
	reserve := MinFreeSpaceReserveBytes
	if totalBytes > 0 {
		pct := totalBytes / 100 * ReserveVolumePercent
		if pct > reserve {
			reserve = pct
		}
	}
	need := reserve
	need = satAddInt64(need, max(pendingBytes, 0))
	need = satAddInt64(need, max(reservedBytes, 0))
	need = satAddInt64(need, max(tempCopyBytes, 0))
	return need
}

var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"CONIN$": {}, "CONOUT$": {},
	"COM0": {}, "COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT0": {}, "LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// SanitizeRelativePath validates and normalizes a torrent relative path.
// Rejects absolute paths, `..`, NUL bytes, Windows drive/UNC prefixes, and reserved device names.
func SanitizeRelativePath(raw string) (string, error) {
	if raw == "" || strings.ContainsRune(raw, '\x00') {
		return "", fmt.Errorf("empty or NUL relative path")
	}
	normSep := strings.ReplaceAll(raw, "\\", "/")
	if strings.HasPrefix(normSep, "/") || strings.HasPrefix(normSep, "//") {
		return "", fmt.Errorf("absolute or UNC path rejected")
	}
	// Reject Windows drive prefixes like C: or D:/foo.
	if len(normSep) >= 2 && ((normSep[0] >= 'a' && normSep[0] <= 'z') || (normSep[0] >= 'A' && normSep[0] <= 'Z')) && normSep[1] == ':' {
		return "", fmt.Errorf("windows drive prefix rejected")
	}

	parts := strings.Split(normSep, "/")
	cleanParts := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" || p == "." {
			continue
		}
		if p == ".." {
			return "", fmt.Errorf("parent directory traversal rejected")
		}
		cleaned := sanitizeSegment(p)
		if cleaned == "" || cleaned == "." || cleaned == ".." {
			return "", fmt.Errorf("invalid path segment")
		}
		upper := strings.ToUpper(strings.TrimRight(cleaned, ". "))
		if dot := strings.IndexByte(upper, '.'); dot > 0 {
			upper = strings.TrimRight(upper[:dot], ". ")
		}
		if _, reserved := windowsReservedNames[upper]; reserved {
			return "", fmt.Errorf("reserved device name %q rejected", cleaned)
		}
		cleanParts = append(cleanParts, cleaned)
	}
	if len(cleanParts) == 0 {
		return "", fmt.Errorf("relative path has no components")
	}
	return norm.NFC.String(path.Join(cleanParts...)), nil
}

func sanitizeSegment(seg string) string {
	var b strings.Builder
	b.Grow(len(seg))
	for _, r := range seg {
		if unicode.IsControl(r) {
			continue
		}
		switch r {
		case '<', '>', ':', '"', '|', '?', '*':
			b.WriteByte('_')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimRight(b.String(), ". ")
}

// ResolveUniqueTargetPaths resolves case- and Unicode-normalized collisions deterministically
// among a job's selected relative paths by appending `-2`, `-3`, ... before the extension.
func ResolveUniqueTargetPaths(relPaths []string) ([]string, error) {
	used := make(map[string]int, len(relPaths))
	out := make([]string, len(relPaths))
	for i, raw := range relPaths {
		clean, err := SanitizeRelativePath(raw)
		if err != nil {
			return nil, fmt.Errorf("file %d: %w", i, err)
		}
		key := strings.ToLower(norm.NFC.String(clean))
		if count, dup := used[key]; !dup {
			used[key] = 1
			out[i] = filepath.FromSlash(clean)
			continue
		} else {
			ext := path.Ext(clean)
			stem := strings.TrimSuffix(clean, ext)
			for n := count + 1; ; n++ {
				cand := fmt.Sprintf("%s-%d%s", stem, n, ext)
				ck := strings.ToLower(norm.NFC.String(cand))
				if _, taken := used[ck]; !taken {
					used[key] = n
					used[ck] = 1
					out[i] = filepath.FromSlash(cand)
					break
				}
			}
		}
	}
	return out, nil
}
