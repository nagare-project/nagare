package procutil

import (
	"strings"
)

func normalizeProcName(name string) string {
	trimmed := strings.TrimSpace(name)
	if idx := strings.LastIndexAny(trimmed, `/\`); idx >= 0 {
		trimmed = trimmed[idx+1:]
	}
	if trimmed == "" || trimmed == "." || trimmed == ".." {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(trimmed), ".exe")
}

func matchesProcessName(actual, expected string) bool {
	a := normalizeProcName(actual)
	e := normalizeProcName(expected)
	if a == "" || e == "" {
		return false
	}
	return a == e
}
