package torrentstream

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/krpc"
	"github.com/anacrolix/torrent"
)

const (
	maxPersistedDHTNodes = 256
	dhtFlushInterval     = 15 * time.Minute
	dhtNodesFileName     = "nodes.json"
	dhtDirPerm           = fs.FileMode(0o700)
	dhtFilePerm          = fs.FileMode(0o600)
)

type persistedDHTNodes struct {
	Nodes []string `json:"nodes"`
}

// dhtNodeStore persists DHT routing table nodes outside the torrent piece cache
// directory so purgeCache never deletes routing state.
type dhtNodeStore struct {
	dir string
	mu  sync.Mutex
}

func defaultDHTCacheDir(cacheDir, explicit string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return filepath.Clean(trimmed)
	}
	return filepath.Join(filepath.Dir(filepath.Clean(cacheDir)), "torrent-dht")
}

func newDHTNodeStore(dir string) *dhtNodeStore {
	return &dhtNodeStore{dir: strings.TrimSpace(dir)}
}

func (s *dhtNodeStore) path() string {
	if s == nil || s.dir == "" {
		return ""
	}
	return filepath.Join(s.dir, dhtNodesFileName)
}

// Load reads saved DHT nodes from disk. Missing or corrupt files return nil
// without failing startup; corrupt files are removed to auto-reset state.
func (s *dhtNodeStore) Load() []string {
	path := s.path()
	if path == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			log.Printf("torrent/dht: 读取持久化节点失败，已忽略：%v", err)
		}
		return nil
	}
	var payload persistedDHTNodes
	if err := json.Unmarshal(raw, &payload); err != nil {
		log.Printf("torrent/dht: 持久化节点文件损坏，已重置：%v", err)
		_ = os.Remove(path)
		return nil
	}
	return sanitizeDHTNodes(payload.Nodes)
}

// Save writes up to maxPersistedDHTNodes deduplicated valid host:port nodes
// atomically to disk. Empty slices leave any existing saved cache intact.
func (s *dhtNodeStore) Save(nodes []string) error {
	path := s.path()
	if path == "" {
		return nil
	}
	clean := sanitizeDHTNodes(nodes)
	if len(clean) == 0 {
		return nil
	}

	data, err := json.Marshal(persistedDHTNodes{Nodes: clean})
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.dir, dhtDirPerm); err != nil {
		return err
	}
	return writeFileAtomic(s.dir, path, data, dhtFilePerm)
}

// SaveFromClient extracts live DHT routing table nodes from client and saves them.
func (s *dhtNodeStore) SaveFromClient(client *torrent.Client) error {
	if s == nil || client == nil {
		return nil
	}
	nodes := collectClientDHTNodes(client)
	return s.Save(nodes)
}

// ConfigureClient hooks ConfigureAnacrolixDhtServer so saved DHT nodes are
// merged ahead of default bootstrap nodes on startup.
func (s *dhtNodeStore) ConfigureClient(tc *torrent.ClientConfig) {
	if s == nil || tc == nil || s.dir == "" {
		return
	}
	prev := tc.ConfigureAnacrolixDhtServer
	tc.ConfigureAnacrolixDhtServer = func(sc *dht.ServerConfig) {
		if prev != nil {
			prev(sc)
		}
		defaultGetter := sc.StartingNodes
		sc.StartingNodes = func() ([]dht.Addr, error) {
			var merged []dht.Addr
			seen := make(map[string]struct{})
			appendUnique := func(addrs []dht.Addr) {
				for _, a := range addrs {
					if a == nil {
						continue
					}
					key := a.String()
					if _, dup := seen[key]; dup {
						continue
					}
					seen[key] = struct{}{}
					merged = append(merged, a)
				}
			}

			if saved := s.Load(); len(saved) > 0 {
				appendUnique(resolveSavedDHTAddrs(saved))
			}
			if defaultGetter != nil {
				defaults, err := defaultGetter()
				if err == nil {
					appendUnique(defaults)
				} else if len(merged) == 0 {
					return nil, err
				}
			}
			return merged, nil
		}
	}
}

func resolveSavedDHTAddrs(nodes []string) []dht.Addr {
	var out []dht.Addr
	var hostPorts []string
	for _, entry := range nodes {
		if ap, err := netip.ParseAddrPort(entry); err == nil {
			addr := ap.Addr().Unmap()
			if !addr.IsValid() || addr.IsUnspecified() || ap.Port() == 0 {
				continue
			}
			out = append(out, dht.NewAddr(&net.UDPAddr{
				IP:   addr.AsSlice(),
				Port: int(ap.Port()),
			}))
			continue
		}
		hostPorts = append(hostPorts, entry)
	}
	if len(hostPorts) > 0 {
		if resolved, err := dht.ResolveHostPorts(hostPorts); err == nil {
			out = append(out, resolved...)
		}
	}
	return out
}

func collectClientDHTNodes(client *torrent.Client) []string {
	type nodesProvider interface {
		Nodes() []krpc.NodeInfo
	}
	var raw []string
	for _, ds := range client.DhtServers() {
		np, ok := ds.(nodesProvider)
		if !ok {
			continue
		}
		for _, ni := range np.Nodes() {
			if ni.Addr.IP == nil || ni.Addr.Port <= 0 || ni.Addr.Port > 65535 {
				continue
			}
			addr, ok := netip.AddrFromSlice(ni.Addr.IP)
			if !ok {
				continue
			}
			addr = addr.Unmap()
			if !addr.IsValid() || addr.IsUnspecified() {
				continue
			}
			raw = append(raw, netip.AddrPortFrom(addr, uint16(ni.Addr.Port)).String())
		}
	}
	return sanitizeDHTNodes(raw)
}

func sanitizeDHTNodes(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	out := make([]string, 0, min(len(raw), maxPersistedDHTNodes))
	seen := make(map[string]struct{}, min(len(raw), maxPersistedDHTNodes))
	for _, entry := range raw {
		norm, ok := normalizeHostPort(entry)
		if !ok {
			continue
		}
		if _, dup := seen[norm]; dup {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
		if len(out) >= maxPersistedDHTNodes {
			break
		}
	}
	return out
}

func normalizeHostPort(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.ContainsAny(s, " \t\r\n") {
		return "", false
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		addr := ap.Addr().Unmap()
		if !addr.IsValid() || addr.IsUnspecified() || ap.Port() == 0 {
			return "", false
		}
		return netip.AddrPortFrom(addr, ap.Port()).String(), true
	}
	host, portStr, err := net.SplitHostPort(s)
	if err != nil {
		return "", false
	}
	host = strings.TrimSpace(host)
	if host == "" {
		return "", false
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 || port > 65535 {
		return "", false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		addr = addr.Unmap()
		if !addr.IsValid() || addr.IsUnspecified() {
			return "", false
		}
		return netip.AddrPortFrom(addr, uint16(port)).String(), true
	}
	return net.JoinHostPort(host, strconv.Itoa(port)), true
}

func writeFileAtomic(dir, target string, data []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}
