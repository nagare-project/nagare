package androidsources

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/mobile"
	"github.com/nagare-project/nagare/internal/store"
	"github.com/nagare-project/nagare/internal/torrentstream"
	"github.com/nagare-project/nagare/internal/torrentstream/rqbit"
	"github.com/nagare-project/nagare/internal/torrentstream/transfer"
)

func TestInstallExtensionDualModeReconcileAndFallback(t *testing.T) {
	t.Run("dual mode reconciles loopback nagare-rqbit and wires lifecycle routes", func(t *testing.T) {
		var reconcileCalls atomic.Int32
		var listCalls atomic.Int32
		const instance = "android-test-instance"
		const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get(rqbit.V2TokenHeader) != token {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/admin/download/reconcile":
				reconcileCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"removed": 0, "paused": 0, "kept": 0})
			case "/download/torrents":
				listCalls.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"torrents": []any{}})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		u, err := url.Parse(srv.URL)
		require.NoError(t, err)
		port, err := strconv.Atoi(u.Port())
		require.NoError(t, err)

		tmp := t.TempDir()
		st, err := store.Open(filepath.Join(tmp, "state.json"))
		require.NoError(t, err)

		var registeredRoutes []func(*http.ServeMux)
		var onSuspend, onStop []func()
		var gotSettings map[string]any

		err = installExtension(mobile.ExtraDeps{
			Store:      st,
			DataDir:    tmp,
			CacheDir:   t.TempDir(),
			Version:    "test",
			BTMode:     "dual",
			V2Port:     port,
			V2Instance: instance,
			V2Token:    token,
			StreamBase: func() string { return "http://127.0.0.1:0" },
			RegisterRoutes: func(fn func(*http.ServeMux)) {
				registeredRoutes = append(registeredRoutes, fn)
			},
			RegisterStreamHandler:   func(http.Handler) {},
			RegisterTorrentSettings: func(fn func() map[string]any) { gotSettings = fn() },
			RegisterOnSuspend:       func(fn func()) { onSuspend = append(onSuspend, fn) },
			RegisterOnStop:          func(fn func()) { onStop = append(onStop, fn) },
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			for _, fn := range onStop {
				fn()
			}
		})

		assert.GreaterOrEqual(t, reconcileCalls.Load(), int32(1))
		assert.Equal(t, "nagare-rqbit", gotSettings["engine"])

		mux := http.NewServeMux()
		for _, reg := range registeredRoutes {
			reg(mux)
		}

		// GET /api/downloads must succeed via transfer.Manager.
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/downloads", nil))
		assert.Equal(t, http.StatusOK, rec.Code)

		// GET /api/mobile/torrent/activity must succeed.
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/mobile/torrent/activity", nil))
		assert.Equal(t, http.StatusOK, rec.Code)

		// Suspend + pause route must report downloadingActive=false and not panic.
		for _, fn := range onSuspend {
			fn()
		}
		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/mobile/torrent/pause", nil))
		assert.Equal(t, http.StatusOK, rec.Code)

		rec = httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/mobile/torrent/activity", nil))
		assert.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), `"downloadingActive":false`)
	})

	t.Run("dual mode fails closed when v2 SQLite store cannot be opened", func(t *testing.T) {
		tmp := t.TempDir()
		// Create a conflicting symlink/file at rqbit-v2 to force transfer.OpenStore to fail.
		require.NoError(t, os.WriteFile(filepath.Join(tmp, "rqbit-v2"), []byte("not-a-dir"), 0o600))
		st, err := store.Open(filepath.Join(tmp, "state.json"))
		require.NoError(t, err)

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}))
		defer srv.Close()
		u, err := url.Parse(srv.URL)
		require.NoError(t, err)
		port, err := strconv.Atoi(u.Port())
		require.NoError(t, err)

		var registeredRoutes []func(*http.ServeMux)
		var onStop []func()
		err = installExtension(mobile.ExtraDeps{
			Store:      st,
			DataDir:    tmp,
			CacheDir:   t.TempDir(),
			Version:    "test",
			BTMode:     "dual",
			V2Port:     port,
			V2Instance: "android-store-fail",
			V2Token:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			StreamBase: func() string { return "http://127.0.0.1:0" },
			RegisterRoutes: func(fn func(*http.ServeMux)) {
				registeredRoutes = append(registeredRoutes, fn)
			},
			RegisterOnStop: func(fn func()) {
				onStop = append(onStop, fn)
			},
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			for _, fn := range onStop {
				fn()
			}
		})

		mux := http.NewServeMux()
		for _, reg := range registeredRoutes {
			reg(mux)
		}
		// Manager must fail closed (never accept new writes into legacy store).
		assert.NotNil(t, transfer.ErrConflict)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/downloads", nil))
		assert.GreaterOrEqual(t, rec.Code, 400)
	})

	t.Run("dual mode falls back to legacy when reconcile fails", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "boom", http.StatusInternalServerError)
		}))
		defer srv.Close()

		u, err := url.Parse(srv.URL)
		require.NoError(t, err)
		port, err := strconv.Atoi(u.Port())
		require.NoError(t, err)

		origNewEngine := newTorrentEngine
		origNewDL := newTorrentDownloader
		t.Cleanup(func() {
			newTorrentEngine = origNewEngine
			newTorrentDownloader = origNewDL
		})
		var fallbackCalled atomic.Bool
		newTorrentEngine = func(opts torrentstream.Options) (*torrentstream.Engine, error) {
			fallbackCalled.Store(true)
			return origNewEngine(opts)
		}

		tmp := t.TempDir()
		st, err := store.Open(filepath.Join(tmp, "state.json"))
		require.NoError(t, err)

		var onStop []func()
		err = installExtension(mobile.ExtraDeps{
			Store:      st,
			DataDir:    tmp,
			CacheDir:   t.TempDir(),
			Version:    "test",
			BTMode:     "dual",
			V2Port:     port,
			V2Instance: "android-fail-inst",
			V2Token:    "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			StreamBase: func() string { return "http://127.0.0.1:0" },
			RegisterOnStop: func(fn func()) {
				onStop = append(onStop, fn)
			},
		})
		require.NoError(t, err)
		t.Cleanup(func() {
			for _, fn := range onStop {
				fn()
			}
		})
		assert.True(t, fallbackCalled.Load(), "expected fallback to legacy engine when v2 reconcile fails")
	})
}
