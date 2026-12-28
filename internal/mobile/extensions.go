package mobile

import (
	"net/http"
	"sync"

	"github.com/nagare-project/nagare/internal/api"
	"github.com/nagare-project/nagare/internal/store"
)

// ExtraDeps exposes zero-dependency extension hooks during mobile Core startup.
// Extensions (such as internal/mobile/androidsources) use these hooks to attach
// platform-specific routes, stream handlers, settings views, and lifecycle
// cleanup without introducing imports into internal/mobile itself.
type ExtraDeps struct {
	Store                   *store.Store
	Player                  api.PlayerAPI
	APIHandler              *api.Handler
	Lib                     *api.LibraryService
	DataDir                 string
	CacheDir                string
	Version                 string
	BundledSourceExecutable string
	BundledSourceRoot       string
	BTMode                  string
	V2Port                  int
	V2Instance              string
	V2Token                 string
	StreamBase              func() string
	RegisterRoutes          func(func(*http.ServeMux))
	RegisterStreamHandler   func(http.Handler)
	RegisterTorrentSettings func(func() map[string]any)
	RegisterOnStop          func(func())
	RegisterOnSuspend       func(func())
	RegisterOnResume        func(func())
	RegisterOnSessionEnd    func(func())
}

// ExtensionFactory constructs and wires an optional mobile extension into Core.
type ExtensionFactory func(deps ExtraDeps) error

var (
	extMu      sync.RWMutex
	extensions []ExtensionFactory
)

// RegisterExtension registers an extension factory (typically from an extension
// package's init() function). Nil factories are ignored.
func RegisterExtension(factory ExtensionFactory) {
	if factory == nil {
		return
	}
	extMu.Lock()
	extensions = append(extensions, factory)
	extMu.Unlock()
}

func registeredExtensions() []ExtensionFactory {
	extMu.RLock()
	defer extMu.RUnlock()
	if len(extensions) == 0 {
		return nil
	}
	out := make([]ExtensionFactory, len(extensions))
	copy(out, extensions)
	return out
}

func resetExtensionsForTest() {
	extMu.Lock()
	extensions = nil
	extMu.Unlock()
}
