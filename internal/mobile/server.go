package mobile

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nagare-project/nagare/internal/api"
	"github.com/nagare-project/nagare/internal/httpserver"
	"github.com/nagare-project/nagare/internal/library"
)

// MobileNavTarget describes a neighbor episode returned by GET /api/mobile/episodes/nav.
type MobileNavTarget struct {
	FileID  string `json:"fileId"`
	Path    string `json:"path"`
	Title   string `json:"title"`
	Episode int    `json:"episode"`
}

// MobileEpisodeNavResponse is the payload for GET /api/mobile/episodes/nav.
type MobileEpisodeNavResponse struct {
	Prev *MobileNavTarget `json:"prev"`
	Next *MobileNavTarget `json:"next"`
}

// mobileMediaContentTypes maps container extensions to MIME types for loopback media streaming.
var mobileMediaContentTypes = map[string]string{
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".mov":  "video/quicktime",
	".webm": "video/webm",
	".mkv":  "video/x-matroska",
	".ts":   "video/mp2t",
	".m2ts": "video/mp2t",
	".flv":  "video/x-flv",
}

func (c *Core) startHTTPServerLocked() (Endpoint, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return Endpoint{}, fmt.Errorf("mobile: listen loopback: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || tcpAddr.Port <= 0 {
		_ = ln.Close()
		return Endpoint{}, errors.New("mobile: unexpected listener address")
	}
	port := tcpAddr.Port

	httpCtx, httpCancel := context.WithCancel(c.lifeCtx)

	srv := httpserver.New(httpserver.Options{
		Token:   c.token,
		Port:    port,
		WebFS:   nil,
		Version: c.cfg.Version,
		RegisterAPI: func(mux *http.ServeMux) {
			c.apiHandler.Register(mux)
			c.registerMobileRoutes(mux)
			for _, reg := range c.extraRoutes {
				reg(mux)
			}
		},
	})

	c.setStreamBase(fmt.Sprintf("http://127.0.0.1:%d/stream/%s", port, srv.StreamCapability()))
	if c.streamHandler != nil {
		srv.SetStreamHandler(c.streamHandler)
	}

	srv.SetMediaHandler(api.NewMediaHandler(c.lib))
	c.lib.SetMediaPrefix("/media/" + srv.MediaCapability())

	var artDone chan struct{}
	if c.art != nil {
		c.art.SetShutdownContext(httpCtx)
		artHandler := api.NewArtHandler(c.store, c.art, c.apiHandler.RemoteArtwork()).WithShutdownContext(httpCtx)
		srv.SetArtHandler(artHandler)
		artPrefix := "/art/" + srv.ArtCapability()
		c.apiHandler.SetCatalogArtPrefix(artPrefix)
		c.lib.SetArtPrefix(artPrefix)

		artDone = make(chan struct{})
		art := c.art
		go func() {
			defer close(artDone)
			art.Run(httpCtx)
		}()
	}

	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		if serveErr := srv.Serve(ln); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			log.Printf("mobile: loopback HTTP server exited with error: %v", serveErr)
		}
	}()

	c.srv = srv
	c.httpCancel = httpCancel
	c.srvDone = srvDone
	c.artDone = artDone

	return Endpoint{
		BaseURL: fmt.Sprintf("http://127.0.0.1:%d", port),
		Port:    port,
		Token:   c.token,
		Running: true,
	}, nil
}

func (c *Core) stopHTTPServerLocked() {
	c.setStreamBase("")
	if c.httpCancel != nil {
		c.httpCancel()
		c.httpCancel = nil
	}

	if c.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), httpShutdownGrace)
		if err := c.srv.Shutdown(ctx); err != nil {
			_ = c.srv.Close()
		}
		cancel()
		c.srv = nil
	}

	if c.srvDone != nil {
		<-c.srvDone
		c.srvDone = nil
	}

	if c.artDone != nil {
		timer := time.NewTimer(artCacheFlushGrace)
		select {
		case <-c.artDone:
		case <-timer.C:
			log.Printf("mobile: cover cache flush timed out after %s", artCacheFlushGrace)
		}
		timer.Stop()
		c.artDone = nil
	}
}

// handleMobileEpisodeNav handles GET /api/mobile/episodes/nav?fileId=<id>.
// It delegates to api.LibraryService.EpisodeNeighbors, which runs internal/episodenav.Pick
// over the current library cluster items.
func (c *Core) handleMobileEpisodeNav(w http.ResponseWriter, r *http.Request) {
	fileID := strings.TrimSpace(r.URL.Query().Get("fileId"))
	if fileID == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "缺少 fileId 参数")
		return
	}

	prevItem, nextItem := c.lib.EpisodeNeighbors(fileID)
	resp := MobileEpisodeNavResponse{
		Prev: c.navTargetFromItem(prevItem),
		Next: c.navTargetFromItem(nextItem),
	}
	httpserver.WriteJSON(w, http.StatusOK, resp)
}

func (c *Core) navTargetFromItem(it *library.Item) *MobileNavTarget {
	if it == nil {
		return nil
	}
	ep := 0
	if it.Episode != nil {
		ep = *it.Episode
	} else if it.ParsedNumber != nil {
		ep = *it.ParsedNumber
	}
	title := ""
	if b, ok := c.store.Binding(it.FileID); ok && strings.TrimSpace(b.Title) != "" {
		title = strings.TrimSpace(b.Title)
	}
	if title == "" && it.ParsedTitle != nil && strings.TrimSpace(*it.ParsedTitle) != "" {
		title = strings.TrimSpace(*it.ParsedTitle)
	}
	if title == "" {
		title = it.FileName
	}
	return &MobileNavTarget{
		FileID:  it.FileID,
		Path:    it.AbsPath,
		Title:   title,
		Episode: ep,
	}
}

// handleMobileMedia handles GET /api/mobile/media?fileId=<id>.
//
// Security boundary: clients supply an opaque fileId, NEVER a filesystem path or URL.
// Local files are resolved exclusively from scanned library items; temporary streams
// (torrent / source plugin) are resolved exclusively from mobilePlayerAPI's activeStream
// registry and proxied under scheme + SSRF validation.
func (c *Core) handleMobileMedia(w http.ResponseWriter, r *http.Request) {
	fileID := strings.TrimSpace(r.URL.Query().Get("fileId"))
	if fileID == "" {
		httpserver.WriteError(w, http.StatusBadRequest, "缺少 fileId 参数")
		return
	}

	item, ok := c.lib.Item(fileID)
	if !ok || item.AbsPath == "" {
		if c.player != nil {
			if stream, hasStream := c.player.StreamFor(fileID); hasStream {
				c.proxyActiveStream(w, r, stream)
				return
			}
		}
		http.NotFound(w, r)
		return
	}

	lst, err := os.Lstat(item.AbsPath)
	if err != nil || lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}

	f, err := os.Open(item.AbsPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}

	if ct, known := mobileMediaContentTypes[strings.ToLower(filepath.Ext(item.AbsPath))]; known {
		w.Header().Set("Content-Type", ct)
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	http.ServeContent(w, r, filepath.Base(item.AbsPath), st.ModTime(), f)
}
