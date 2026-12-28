package transfer

import (
	"fmt"
	"math"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/nagare-project/nagare/internal/library"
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
	if strings.EqualFold(cleanParts[0], library.IncompleteDirName) {
		return "", fmt.Errorf("reserved incomplete directory rejected")
	}
	return norm.NFC.String(path.Join(cleanParts...)), nil
}

func sanitizeSegment(seg string) string {
	var b strings.Builder
	b.Grow(len(seg))
	for _, r := range seg {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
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

const (
	maxJobFolderBytes      = 180
	maxJobFolderUTF16      = 180
	maxPreservedExtBytes   = 16
	maxNumberedFolderTries = 999
)

func isReservedDeviceName(seg string) bool {
	upper := strings.ToUpper(strings.TrimRight(seg, ". "))
	if dot := strings.IndexByte(upper, '.'); dot > 0 {
		upper = strings.TrimRight(upper[:dot], ". ")
	}
	_, reserved := windowsReservedNames[upper]
	return reserved
}

func utf16Len(s string) int {
	return len(utf16.Encode([]rune(s)))
}

// truncateUTF8AndUTF16 truncates s on valid grapheme-safe rune boundaries
// (never splitting combining marks from their base rune) within both UTF-8
// byte and UTF-16 code-unit budgets.
func truncateUTF8AndUTF16(s string, maxBytes, maxUTF16 int) string {
	if maxBytes <= 0 || maxUTF16 <= 0 {
		return ""
	}
	if len(s) <= maxBytes && utf16Len(s) <= maxUTF16 {
		return s
	}
	runes := []rune(s)
	var b strings.Builder
	bytesUsed := 0
	utf16Used := 0
	lastBaseEnd := 0
	breakIdx := len(runes)
	for i, r := range runes {
		if r == utf8.RuneError {
			continue
		}
		rb := utf8.RuneLen(r)
		ru := utf16.RuneLen(r)
		if rb < 0 || ru < 0 {
			continue
		}
		if bytesUsed+rb > maxBytes || utf16Used+ru > maxUTF16 {
			breakIdx = i
			break
		}
		isCombining := unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Mc, r)
		if !isCombining && b.Len() > 0 {
			lastBaseEnd = b.Len()
		}
		b.WriteRune(r)
		bytesUsed += rb
		utf16Used += ru
	}
	out := b.String()
	// If the next rune in s would be a combining mark, back up to the last base
	// rune boundary so we don't leave a truncated grapheme cluster.
	if breakIdx < len(runes) {
		next := runes[breakIdx]
		if (unicode.Is(unicode.Mn, next) || unicode.Is(unicode.Mc, next)) && lastBaseEnd > 0 {
			out = out[:lastBaseEnd]
		}
	}
	return out
}

func stripAllVideoExts(name string) string {
	cur := strings.TrimRight(strings.TrimSpace(name), ". ")
	for {
		if !library.IsVideoFile(cur) {
			return cur
		}
		next := stripVideoExt(cur)
		next = strings.TrimRight(strings.TrimSpace(next), ". ")
		if next == "" || next == cur {
			return cur
		}
		cur = next
	}
}

// sanitizeFolderName normalizes an arbitrary torrent title or filename into a
// single safe non-hidden directory segment bounded in both UTF-8 bytes and UTF-16 units.
func sanitizeFolderName(raw string, preserveExt bool) (string, bool) {
	replaced := strings.NewReplacer("/", "_", "\\", "_").Replace(raw)
	cleaned := norm.NFC.String(replaced)
	cleaned = strings.TrimRight(strings.TrimSpace(sanitizeSegment(cleaned)), ". ")
	if !preserveExt {
		cleaned = stripAllVideoExts(cleaned)
	}
	if cleaned == "" {
		return "", false
	}

	if len(cleaned) > maxJobFolderBytes || utf16Len(cleaned) > maxJobFolderUTF16 {
		if preserveExt {
			ext := filepath.Ext(cleaned)
			if ext != "" && len(ext) <= maxPreservedExtBytes && ext != cleaned {
				stem := strings.TrimSuffix(cleaned, ext)
				stem = truncateUTF8AndUTF16(stem, maxJobFolderBytes-len(ext), maxJobFolderUTF16-utf16Len(ext))
				stem = strings.TrimRight(strings.TrimSpace(stem), ". ")
				if stem == "" {
					return "", false
				}
				cleaned = stem + ext
			} else {
				cleaned = truncateUTF8AndUTF16(cleaned, maxJobFolderBytes, maxJobFolderUTF16)
			}
		} else {
			cleaned = truncateUTF8AndUTF16(cleaned, maxJobFolderBytes, maxJobFolderUTF16)
		}
		cleaned = strings.TrimRight(strings.TrimSpace(cleaned), ". ")
		if !preserveExt {
			cleaned = stripAllVideoExts(cleaned)
		}
	}

	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".") {
		return "", false
	}
	if isReservedDeviceName(cleaned) {
		return "", false
	}
	out, err := SanitizeRelativePath(cleaned)
	if err != nil || strings.Contains(out, "/") || strings.HasPrefix(out, ".") || strings.EqualFold(out, library.IncompleteDirName) {
		return "", false
	}
	return out, true
}

// NumberedFolderName appends " (N)" for collision disambiguation, inserting
// the suffix before the extension for video-extension bundle directories.
func NumberedFolderName(name string, index int) string {
	if index <= 1 {
		return name
	}
	if library.IsVideoFile(name) {
		ext := filepath.Ext(name)
		if stem := strings.TrimRight(strings.TrimSuffix(name, ext), " ."); stem != "" {
			return fmt.Sprintf("%s (%d)%s", stem, index, ext)
		}
	}
	return fmt.Sprintf("%s (%d)", name, index)
}

func stripVideoExt(name string) string {
	if !library.IsVideoFile(name) {
		return name
	}
	ext := filepath.Ext(name)
	stem := strings.TrimRight(strings.TrimSuffix(name, ext), ". ")
	if stem == "" {
		return name
	}
	return stem
}

func stripAnyExt(name string) string {
	ext := filepath.Ext(name)
	stem := strings.TrimRight(strings.TrimSuffix(name, ext), ". ")
	if stem == "" {
		return name
	}
	return stem
}

func hasSharedTopDir(resolvedTargets []string) bool {
	if len(resolvedTargets) == 0 {
		return false
	}
	shared := ""
	for _, rel := range resolvedTargets {
		slash := filepath.ToSlash(rel)
		idx := strings.IndexByte(slash, '/')
		if idx <= 0 {
			return false
		}
		top := slash[:idx]
		if top == "." || top == ".." || strings.HasPrefix(top, ".") || strings.EqualFold(top, library.IncompleteDirName) {
			return false
		}
		if shared == "" {
			shared = top
			continue
		}
		if top != shared {
			return false
		}
	}
	return shared != ""
}

// ResolveJobFolder selects the per-job subfolder under root so completed v2
// downloads match legacy layout and group cleanly inside the library scanner.
// Returns "" when all resolved targets already share a single safe non-hidden top-level directory.
func ResolveJobFolder(job Job, allFiles []JobFile, selected []JobFile, resolvedTargets []string) string {
	if hasSharedTopDir(resolvedTargets) {
		return ""
	}
	// Single-file torrent: preserve full filename (with extension) as an ExFAT-style
	// single-episode bundle directory so scan.go recognizes it identically to legacy.
	if len(allFiles) == 1 && len(selected) == 1 {
		base := filepath.Base(filepath.FromSlash(selected[0].RelativePath))
		if folder, ok := sanitizeFolderName(base, true); ok {
			return folder
		}
		return job.ID
	}
	// Multi-file torrent (or subset selection): prefer job title without video extension
	// so scan.go treats it as a regular folder instead of a single-episode bundle.
	if strings.TrimSpace(job.Title) != "" {
		if folder, ok := sanitizeFolderName(strings.TrimSpace(job.Title), false); ok {
			return folder
		}
	}
	for _, f := range selected {
		base := filepath.Base(filepath.FromSlash(f.RelativePath))
		if library.IsVideoFile(base) {
			if folder, ok := sanitizeFolderName(stripAnyExt(base), false); ok {
				return folder
			}
		}
	}
	for _, f := range allFiles {
		base := filepath.Base(filepath.FromSlash(f.RelativePath))
		if library.IsVideoFile(base) {
			if folder, ok := sanitizeFolderName(stripAnyExt(base), false); ok {
				return folder
			}
		}
	}
	if len(selected) > 0 {
		base := filepath.Base(filepath.FromSlash(selected[0].RelativePath))
		if folder, ok := sanitizeFolderName(stripAnyExt(base), false); ok {
			return folder
		}
	}
	return job.ID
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
