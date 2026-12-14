package mobile

import (
	"encoding/json"
	"strings"
	"sync"
)

// cabiResponse is the JSON envelope returned by all C ABI lifecycle functions.
type cabiResponse struct {
	OK       bool      `json:"ok"`
	Endpoint *Endpoint `json:"endpoint,omitempty"`
	Error    string    `json:"error,omitempty"`
}

var (
	defaultCoreMu sync.Mutex
	defaultCore   = NewCore()
)

func getDefaultCore() *Core {
	defaultCoreMu.Lock()
	defer defaultCoreMu.Unlock()
	if defaultCore == nil {
		defaultCore = NewCore()
	}
	return defaultCore
}

// resetDefaultCoreForTest replaces the package singleton core cleanly in unit tests.
func resetDefaultCoreForTest() *Core {
	defaultCoreMu.Lock()
	prev := defaultCore
	next := NewCore()
	defaultCore = next
	defaultCoreMu.Unlock()
	if prev != nil {
		_ = prev.Stop()
	}
	return next
}

func marshalCABIResponse(resp cabiResponse) string {
	b, err := json.Marshal(resp)
	if err != nil {
		return `{"ok":false,"error":"failed to marshal response"}`
	}
	return string(b)
}

func cabiOK(ep Endpoint) string {
	return marshalCABIResponse(cabiResponse{
		OK:       true,
		Endpoint: &ep,
	})
}

func cabiErr(err error) string {
	msg := "unknown error"
	if err != nil {
		msg = err.Error()
	}
	return marshalCABIResponse(cabiResponse{
		OK:    false,
		Error: msg,
	})
}

func cabiDispatchStart(configJSON string) string {
	trimmed := strings.TrimSpace(configJSON)
	if trimmed == "" {
		return marshalCABIResponse(cabiResponse{
			OK:    false,
			Error: "mobile: config JSON is required",
		})
	}
	var cfg Config
	if err := json.Unmarshal([]byte(trimmed), &cfg); err != nil {
		return marshalCABIResponse(cabiResponse{
			OK:    false,
			Error: "mobile: invalid config JSON: " + err.Error(),
		})
	}
	ep, err := getDefaultCore().Start(cfg)
	if err != nil {
		return cabiErr(err)
	}
	return cabiOK(ep)
}

func cabiDispatchSuspend() string {
	core := getDefaultCore()
	if err := core.Suspend(); err != nil {
		return cabiErr(err)
	}
	return cabiOK(core.Status())
}

func cabiDispatchResume() string {
	ep, err := getDefaultCore().Resume()
	if err != nil {
		return cabiErr(err)
	}
	return cabiOK(ep)
}

func cabiDispatchStop() string {
	core := getDefaultCore()
	if err := core.Stop(); err != nil {
		return cabiErr(err)
	}
	return cabiOK(core.Status())
}

func cabiDispatchStatus() string {
	return cabiOK(getDefaultCore().Status())
}
