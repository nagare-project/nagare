package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nagare-project/nagare/internal/httpserver"
)

func browseEnv() *testEnv {
	mux := http.NewServeMux()
	New(Deps{}).Register(mux)
	return &testEnv{mux: mux}
}

func getListing(t *testing.T, path string) (int, dirListing, string) {
	t.Helper()
	rec := browseEnv().do(t, http.MethodGet, "/api/fs/dirs?path="+url.QueryEscape(path), "")
	env := decode(t, rec)
	var listing dirListing
	if rec.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(env.Data, &listing))
	}
	return rec.Code, listing, env.Error
}

func mkdirs(t *testing.T, root string, names ...string) {
	t.Helper()
	for _, n := range names {
		require.NoError(t, os.MkdirAll(filepath.Join(root, n), 0o755))
	}
}

func TestBrowseListsVisibleSubdirectoriesInNaturalOrder(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "Season 10", "Season 2", ".hidden", "Anime")
	require.NoError(t, os.WriteFile(filepath.Join(root, "ep01.mkv"), []byte("x"), 0o644))
	elsewhere := t.TempDir()
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(root, "Linked")))

	code, listing, _ := getListing(t, root)

	require.Equal(t, http.StatusOK, code)
	names := []string{}
	for _, d := range listing.Dirs {
		names = append(names, d.Name)
		assert.Equal(t, filepath.Join(root, d.Name), d.Path)
	}
	// 文件与隐藏目录不列；指向目录的符号链接要列（媒体库常用软链接）
	assert.Equal(t, []string{"Anime", "Linked", "Season 2", "Season 10"}, names)
	assert.Equal(t, filepath.Dir(root), listing.Parent)
	assert.False(t, listing.Truncated)
}

func TestBrowseRejectsRelativeMissingAndFilePaths(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.mkv")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))

	cases := []struct {
		name string
		path string
		code int
		msg  string
	}{
		{"相对路径", "Movies/Anime", http.StatusBadRequest, "请输入绝对路径"},
		{"不存在", filepath.Join(t.TempDir(), "nope"), http.StatusNotFound, "文件夹不存在"},
		{"是文件", file, http.StatusBadRequest, "这不是文件夹"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, _, msg := getListing(t, tc.path)
			assert.Equal(t, tc.code, code)
			assert.Contains(t, msg, tc.msg)
		})
	}
}

func TestBrowseFilesystemRootHasNoParent(t *testing.T) {
	root := string(filepath.Separator)
	if v := filepath.VolumeName(os.TempDir()); v != "" {
		root = v + string(filepath.Separator)
	}
	listing, err := listDir(root)
	require.NoError(t, err)
	assert.Equal(t, "", listing.Parent)
}

func TestBrowseTruncatesHugeDirectories(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < maxBrowseEntries+5; i++ {
		require.NoError(t, os.Mkdir(filepath.Join(root, fmt.Sprintf("d%04d", i)), 0o755))
	}
	listing, err := listDir(root)
	require.NoError(t, err)
	assert.Len(t, listing.Dirs, maxBrowseEntries)
	assert.True(t, listing.Truncated)
}

func TestBrowsePlacesListExistingHomeFoldersAndVolumes(t *testing.T) {
	home := t.TempDir()
	mkdirs(t, home, "Movies", "Downloads") // 没有 Desktop：不列
	volumes := t.TempDir()
	mkdirs(t, volumes, "Samsung_T5", ".Trashes")
	// macOS 的系统盘在 /Volumes 里是指回 / 的符号链接，不该列出来
	require.NoError(t, os.Symlink(string(filepath.Separator), filepath.Join(volumes, "Macintosh HD")))
	orig := volumeRoots
	volumeRoots = func(string) []string { return []string{volumes} }
	t.Cleanup(func() { volumeRoots = orig })

	got := placeDirs("darwin", home)

	assert.Equal(t, []dirEntry{
		{Name: "主目录", Path: home},
		{Name: "影片", Path: filepath.Join(home, "Movies")},
		{Name: "下载", Path: filepath.Join(home, "Downloads")},
		{Name: "Samsung_T5", Path: filepath.Join(volumes, "Samsung_T5")},
	}, got)
}

func TestBrowseWithoutPathReturnsPlaces(t *testing.T) {
	code, listing, _ := getListing(t, "")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "", listing.Path)
	assert.Equal(t, "", listing.Parent)
	assert.NotNil(t, listing.Dirs)
}

func TestBrowseKeepsTrailingSpacesInServerProducedPaths(t *testing.T) {
	root := t.TempDir()
	mkdirs(t, root, "Anime ", "Anime")
	mkdirs(t, filepath.Join(root, "Anime "), "inner")

	code, listing, _ := getListing(t, filepath.Join(root, "Anime "))

	// 修掉尾部空格会列出（并添加）隔壁那个「Anime」
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, filepath.Join(root, "Anime "), listing.Path)
	require.Len(t, listing.Dirs, 1)
	assert.Equal(t, "inner", listing.Dirs[0].Name)
}

func TestBrowseTimesOutInsteadOfHangingOnADeadMount(t *testing.T) {
	orig := browseTimeout
	browseTimeout = 30 * time.Millisecond
	t.Cleanup(func() { browseTimeout = orig })
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	_, err := withBrowseTimeout(context.Background(), func() (dirListing, error) {
		<-release // 模拟卡在离线网络盘上的 stat / readdir
		return dirListing{}, nil
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "超时")
}

func TestBrowseRefusesWhenStuckReadsUseEverySlot(t *testing.T) {
	for i := 0; i < cap(browseSlots); i++ {
		browseSlots <- struct{}{}
	}
	t.Cleanup(func() {
		for i := 0; i < cap(browseSlots); i++ {
			<-browseSlots
		}
	})

	_, err := withBrowseTimeout(context.Background(), func() (dirListing, error) {
		t.Fatal("名额用完时不该再开新的读取")
		return dirListing{}, nil
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "卡着没回来")
}

func TestBrowseStopsReadingHugeDirectoriesEarly(t *testing.T) {
	orig := maxScanEntries
	maxScanEntries = 10
	t.Cleanup(func() { maxScanEntries = orig })
	root := t.TempDir()
	for i := 0; i < 600; i++ {
		require.NoError(t, os.Mkdir(filepath.Join(root, fmt.Sprintf("d%04d", i)), 0o755))
	}

	listing, err := listDir(root)

	require.NoError(t, err)
	assert.True(t, listing.Truncated)
	// 分批读（每批 512），读满上限就停，不会把 600 项全读进来
	assert.Less(t, len(listing.Dirs), 600)
}

func TestBrowseRejectsWindowsDeviceNamespacePaths(t *testing.T) {
	assert.True(t, deviceNamespace(`\\.\C:`))
	assert.True(t, deviceNamespace(`\\?\UNC\nas\share`))
	// 普通网络共享照常放行：NAS 上放番很常见
	assert.False(t, deviceNamespace(`\\nas\share\Anime`))
	assert.False(t, deviceNamespace("/Volumes/nas"))
}

// 这条走真实的 httpserver 处理链，钉住「目录浏览挂在鉴权链之内」：
// 只在裸 mux 上测的话，哪天注册位置挪到鉴权链外面，测试照样全绿。
func TestBrowseRequiresTokenThroughTheRealServerChain(t *testing.T) {
	const token = "9f86d081884c7d659a2feaa0c55ad015"
	srv := httpserver.New(httpserver.Options{Token: token, Port: 8590, RegisterAPI: New(Deps{}).Register})
	call := func(withToken bool) int {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8590/api/fs/dirs?path=", nil)
		req.Host = "127.0.0.1:8590"
		if withToken {
			req.Header.Set("X-Nagare-Token", token)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}

	assert.Equal(t, http.StatusUnauthorized, call(false))
	assert.Equal(t, http.StatusOK, call(true))
}

// ── 系统原生文件夹选择（POST /api/fs/pick-dir） ──

func stubNativeDirPicker(t *testing.T, fn func(ctx context.Context, prompt, initialDir string) (PickDirResult, error)) {
	t.Helper()
	orig := runNativeDirPicker
	runNativeDirPicker = fn
	t.Cleanup(func() { runNativeDirPicker = orig })
}

func TestPickDirSuccessAndInputSanitization(t *testing.T) {
	initial := t.TempDir()
	var gotPrompt, gotInitial string
	stubNativeDirPicker(t, func(_ context.Context, prompt, initialDir string) (PickDirResult, error) {
		gotPrompt, gotInitial = prompt, initialDir
		return PickDirResult{Supported: true, Cancelled: false, Path: "/Volumes/Samsung_T5/animePlayList"}, nil
	})

	env := browseEnv()
	// 含控制字符、换行与超长文本的 prompt 应被清洗并截断；合法存在的 initialDir 原样传给选择器。
	longPrompt := "  选择\n番剧\t目录\x00" + strings.Repeat("啊", 150)
	body, err := json.Marshal(map[string]string{
		"initialDir": initial + string(filepath.Separator),
		"prompt":     longPrompt,
	})
	require.NoError(t, err)

	rec := env.do(t, http.MethodPost, "/api/fs/pick-dir", string(body))
	require.Equal(t, http.StatusOK, rec.Code)

	var res PickDirResult
	require.NoError(t, json.Unmarshal(decode(t, rec).Data, &res))
	assert.Equal(t, PickDirResult{
		Supported: true,
		Cancelled: false,
		Path:      "/Volumes/Samsung_T5/animePlayList",
	}, res)
	assert.Equal(t, filepath.Clean(initial), gotInitial)
	assert.Equal(t, maxPickDirPromptRunes, len([]rune(gotPrompt)))
	assert.True(t, strings.HasPrefix(gotPrompt, "选择番剧目录"))
	assert.NotContains(t, gotPrompt, "\n")
	assert.NotContains(t, gotPrompt, "\t")
	assert.NotContains(t, gotPrompt, "\x00")
}

func TestPickDirEmptyBodyUsesDefaultPrompt(t *testing.T) {
	var gotPrompt, gotInitial string
	stubNativeDirPicker(t, func(_ context.Context, prompt, initialDir string) (PickDirResult, error) {
		gotPrompt, gotInitial = prompt, initialDir
		return PickDirResult{Supported: true, Cancelled: false, Path: "/tmp/anime"}, nil
	})

	rec := browseEnv().do(t, http.MethodPost, "/api/fs/pick-dir", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, defaultPickDirPrompt, gotPrompt)
	assert.Equal(t, "", gotInitial)
}

func TestPickDirCancelledOmitsPath(t *testing.T) {
	stubNativeDirPicker(t, func(context.Context, string, string) (PickDirResult, error) {
		return PickDirResult{Supported: true, Cancelled: true}, nil
	})

	rec := browseEnv().do(t, http.MethodPost, "/api/fs/pick-dir", `{}`)
	require.Equal(t, http.StatusOK, rec.Code)

	rawData := decode(t, rec).Data
	var rawMap map[string]any
	require.NoError(t, json.Unmarshal(rawData, &rawMap))
	assert.Equal(t, true, rawMap["supported"])
	assert.Equal(t, true, rawMap["cancelled"])
	_, hasPath := rawMap["path"]
	assert.False(t, hasPath, "取消时响应不应包含 path 字段")
}

func TestPickDirUnsupportedFallbackOmitsPath(t *testing.T) {
	stubNativeDirPicker(t, func(context.Context, string, string) (PickDirResult, error) {
		return PickDirResult{Supported: false, Cancelled: false}, nil
	})

	rec := browseEnv().do(t, http.MethodPost, "/api/fs/pick-dir", `{}`)
	require.Equal(t, http.StatusOK, rec.Code)

	rawData := decode(t, rec).Data
	var rawMap map[string]any
	require.NoError(t, json.Unmarshal(rawData, &rawMap))
	assert.Equal(t, false, rawMap["supported"])
	assert.Equal(t, false, rawMap["cancelled"])
	_, hasPath := rawMap["path"]
	assert.False(t, hasPath, "不支持时响应不应包含 path 字段")
}

func TestPickDirIgnoresInvalidAndMissingInitialDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "ep01.mkv")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))

	cases := []struct {
		name string
		dir  string
	}{
		{"相对路径", "Movies/Anime"},
		{"不存在的路径", filepath.Join(t.TempDir(), "does-not-exist")},
		{"普通文件而非目录", file},
		{"含空字节", "/tmp/\x00evil"},
		{"Windows 设备路径", `\\.\C:`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotInitial string
			stubNativeDirPicker(t, func(_ context.Context, _, initialDir string) (PickDirResult, error) {
				gotInitial = initialDir
				return PickDirResult{Supported: true, Cancelled: true}, nil
			})
			body, err := json.Marshal(map[string]string{"initialDir": tc.dir})
			require.NoError(t, err)

			rec := browseEnv().do(t, http.MethodPost, "/api/fs/pick-dir", string(body))
			require.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, "", gotInitial)
		})
	}
}

func TestPickDirRejectsInvalidJSON(t *testing.T) {
	stubNativeDirPicker(t, func(context.Context, string, string) (PickDirResult, error) {
		t.Fatal("非法 JSON 不应调起原生选择框")
		return PickDirResult{}, nil
	})

	rec := browseEnv().do(t, http.MethodPost, "/api/fs/pick-dir", `{bad json`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, decode(t, rec).Error, "JSON")
}

func TestPickDirConcurrentBusyGuardReturns409(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	stubNativeDirPicker(t, func(context.Context, string, string) (PickDirResult, error) {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return PickDirResult{Supported: true, Cancelled: false, Path: "/tmp/chosen"}, nil
	})

	env := browseEnv()
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		firstDone <- env.do(t, http.MethodPost, "/api/fs/pick-dir", `{}`)
	}()

	// 等第一个请求确定进入选择框内部后再并发发起第二个请求
	<-entered
	second := env.do(t, http.MethodPost, "/api/fs/pick-dir", `{}`)
	assert.Equal(t, http.StatusConflict, second.Code)
	assert.Contains(t, decode(t, second).Error, "文件夹选择窗口已打开")

	close(release)
	first := <-firstDone
	require.Equal(t, http.StatusOK, first.Code)

	// 第一个结束后锁已释放，后续调用可正常执行
	third := env.do(t, http.MethodPost, "/api/fs/pick-dir", `{}`)
	assert.Equal(t, http.StatusOK, third.Code)
}

func TestParseDarwinPickDirResult(t *testing.T) {
	t.Run("正常路径去掉末尾斜杠", func(t *testing.T) {
		res, err := parseDarwinPickDirResult("/Volumes/Samsung_T5/animePlayList/\n", "", nil)
		require.NoError(t, err)
		assert.Equal(t, PickDirResult{
			Supported: true,
			Cancelled: false,
			Path:      "/Volumes/Samsung_T5/animePlayList",
		}, res)
	})

	t.Run("根目录保留单个斜杠", func(t *testing.T) {
		res, err := parseDarwinPickDirResult("/\n", "", nil)
		require.NoError(t, err)
		assert.Equal(t, "/", res.Path)
	})

	t.Run("保留目录名自身的尾部空格", func(t *testing.T) {
		res, err := parseDarwinPickDirResult("/tmp/Anime /\n", "", nil)
		require.NoError(t, err)
		assert.Equal(t, "/tmp/Anime ", res.Path)
	})

	t.Run("用户取消(-128)返回 cancelled", func(t *testing.T) {
		for _, stderr := range []string{
			"execution error: User canceled. (-128)\n",
			"execution error: 用户已取消。 (-128)\n",
		} {
			res, err := parseDarwinPickDirResult("", stderr, errors.New("exit status 1"))
			require.NoError(t, err)
			assert.Equal(t, PickDirResult{Supported: true, Cancelled: true}, res)
		}
	})

	t.Run("非取消错误返回分类错误", func(t *testing.T) {
		_, err := parseDarwinPickDirResult("", "execution error: Not authorized (-1743)\n", errors.New("exit status 1"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "无法打开系统文件夹选择窗口")
	})

	t.Run("空输出报错", func(t *testing.T) {
		_, err := parseDarwinPickDirResult("\n", "", nil)
		require.Error(t, err)
	})
}

func TestPickDirRequiresTokenThroughTheRealServerChain(t *testing.T) {
	stubNativeDirPicker(t, func(context.Context, string, string) (PickDirResult, error) {
		return PickDirResult{Supported: true, Cancelled: true}, nil
	})
	const token = "9f86d081884c7d659a2feaa0c55ad015"
	srv := httpserver.New(httpserver.Options{Token: token, Port: 8590, RegisterAPI: New(Deps{}).Register})
	call := func(withToken bool) int {
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8590/api/fs/pick-dir", strings.NewReader(`{}`))
		req.Host = "127.0.0.1:8590"
		req.Header.Set("Content-Type", "application/json")
		if withToken {
			req.Header.Set("X-Nagare-Token", token)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec.Code
	}

	assert.Equal(t, http.StatusUnauthorized, call(false))
	assert.Equal(t, http.StatusOK, call(true))
}

func TestPickDirPrefersInjectedPickerAndFallsBack(t *testing.T) {
	t.Run("注入的进程内选择器处理后不再走 osascript", func(t *testing.T) {
		stubNativeDirPicker(t, func(context.Context, string, string) (PickDirResult, error) {
			t.Fatal("Deps.PickDir 已接管，不应再落回默认实现")
			return PickDirResult{}, nil
		})
		mux := http.NewServeMux()
		New(Deps{
			PickDir: func(_ context.Context, prompt, initialDir string) (PickDirResult, bool, error) {
				assert.Equal(t, "选择下载目录", prompt)
				assert.Equal(t, "", initialDir)
				return PickDirResult{Supported: true, Path: "/Volumes/Samsung_T5/animePlayList"}, true, nil
			},
		}).Register(mux)
		rec := (&testEnv{mux: mux}).do(t, http.MethodPost, "/api/fs/pick-dir", `{"prompt":"选择下载目录"}`)
		require.Equal(t, http.StatusOK, rec.Code)
		var res PickDirResult
		require.NoError(t, json.Unmarshal(decode(t, rec).Data, &res))
		assert.Equal(t, PickDirResult{Supported: true, Path: "/Volumes/Samsung_T5/animePlayList"}, res)
	})

	t.Run("注入的选择器返回 handled=false 时自动回退到默认实现", func(t *testing.T) {
		fallbackCalled := false
		stubNativeDirPicker(t, func(context.Context, string, string) (PickDirResult, error) {
			fallbackCalled = true
			return PickDirResult{Supported: true, Path: "/tmp/fallback"}, nil
		})
		mux := http.NewServeMux()
		New(Deps{
			PickDir: func(context.Context, string, string) (PickDirResult, bool, error) {
				return PickDirResult{}, false, nil
			},
		}).Register(mux)
		rec := (&testEnv{mux: mux}).do(t, http.MethodPost, "/api/fs/pick-dir", `{}`)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.True(t, fallbackCalled)
		var res PickDirResult
		require.NoError(t, json.Unmarshal(decode(t, rec).Data, &res))
		assert.Equal(t, "/tmp/fallback", res.Path)
	})

	t.Run("注入选择器返回用户取消时不回退到默认实现", func(t *testing.T) {
		stubNativeDirPicker(t, func(context.Context, string, string) (PickDirResult, error) {
			t.Fatal("用户已取消，不应再回退到 osascript")
			return PickDirResult{}, nil
		})
		mux := http.NewServeMux()
		New(Deps{
			PickDir: func(context.Context, string, string) (PickDirResult, bool, error) {
				return PickDirResult{Supported: true, Cancelled: true}, true, nil
			},
		}).Register(mux)
		rec := (&testEnv{mux: mux}).do(t, http.MethodPost, "/api/fs/pick-dir", `{}`)
		require.Equal(t, http.StatusOK, rec.Code)
		var res PickDirResult
		require.NoError(t, json.Unmarshal(decode(t, rec).Data, &res))
		assert.Equal(t, PickDirResult{Supported: true, Cancelled: true}, res)
	})

	t.Run("注入选择器返回超时错误映射为 504 而不是 500", func(t *testing.T) {
		stubNativeDirPicker(t, func(context.Context, string, string) (PickDirResult, error) {
			t.Fatal("有错误时不应回退到 osascript")
			return PickDirResult{}, nil
		})
		mux := http.NewServeMux()
		New(Deps{
			PickDir: func(context.Context, string, string) (PickDirResult, bool, error) {
				return PickDirResult{}, true, context.DeadlineExceeded
			},
		}).Register(mux)
		rec := (&testEnv{mux: mux}).do(t, http.MethodPost, "/api/fs/pick-dir", `{}`)
		assert.Equal(t, http.StatusGatewayTimeout, rec.Code)
		assert.Contains(t, decode(t, rec).Error, "超时")
	})

	t.Run("注入选择器返回 handled=false 且带错时不吞错也不回退", func(t *testing.T) {
		stubNativeDirPicker(t, func(context.Context, string, string) (PickDirResult, error) {
			t.Fatal("带错误时不应落回默认实现")
			return PickDirResult{}, nil
		})
		mux := http.NewServeMux()
		New(Deps{
			PickDir: func(context.Context, string, string) (PickDirResult, bool, error) {
				return PickDirResult{}, false, context.DeadlineExceeded
			},
		}).Register(mux)
		rec := (&testEnv{mux: mux}).do(t, http.MethodPost, "/api/fs/pick-dir", `{}`)
		assert.Equal(t, http.StatusGatewayTimeout, rec.Code)
	})
}
