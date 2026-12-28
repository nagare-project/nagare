//go:build !ios

package rqbit

import (
	"os"
	"strings"
)

// EnvBTMode selects the torrent engine mode for development and CI validation.
const EnvBTMode = "NAGARE_BT_MODE"

// BTMode controls which torrent backend handles streaming and downloads.
type BTMode string

const (
	BTModeLegacy BTMode = "legacy"
	BTModeStream BTMode = "stream"
	BTModeDual   BTMode = "dual"
)

// ParseBTMode normalizes a raw mode string. Empty values default to dual;
// unknown non-empty values fall back to legacy for safety.
func ParseBTMode(raw string) BTMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return BTModeDual
	case string(BTModeStream):
		return BTModeStream
	case string(BTModeDual):
		return BTModeDual
	case string(BTModeLegacy):
		return BTModeLegacy
	default:
		return BTModeLegacy
	}
}

// CurrentBTMode reads the process environment for NAGARE_BT_MODE.
func CurrentBTMode() BTMode {
	return ParseBTMode(os.Getenv(EnvBTMode))
}
