//go:build unix

package torrentstream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeCompatClient struct {
	piece  *fakeCompatPiece
	closed atomic.Bool
}

func (c *fakeCompatClient) Close() error {
	c.closed.Store(true)
	return nil
}

func (c *fakeCompatClient) OpenTorrent(context.Context, *metainfo.Info, metainfo.Hash) (storage.TorrentImpl, error) {
	return storage.TorrentImpl{
		Piece: func(metainfo.Piece) storage.PieceImpl { return c.piece },
		PieceWithHash: func(metainfo.Piece, g.Option[[]byte]) storage.PieceImpl {
			return c.piece
		},
	}, nil
}

type fakeCompatPiece struct {
	data         []byte
	writeToErr   error
	writeToBytes int // 模拟 WriteTo 在报错前已经写出的字节数
	writeToCalls atomic.Int32
	readAtCalls  atomic.Int32
}

func (p *fakeCompatPiece) ReadAt(b []byte, off int64) (int, error) {
	p.readAtCalls.Add(1)
	if off >= int64(len(p.data)) {
		return 0, io.EOF
	}
	n := copy(b, p.data[off:])
	if off+int64(n) >= int64(len(p.data)) {
		return n, io.EOF
	}
	return n, nil
}

func (p *fakeCompatPiece) WriteAt(b []byte, _ int64) (int, error) { return len(b), nil }
func (p *fakeCompatPiece) MarkComplete() error                    { return nil }
func (p *fakeCompatPiece) MarkNotComplete() error                 { return nil }
func (p *fakeCompatPiece) Completion() storage.Completion         { return storage.Completion{} }

func (p *fakeCompatPiece) WriteTo(w io.Writer) (int64, error) {
	p.writeToCalls.Add(1)
	if p.writeToErr != nil {
		if p.writeToBytes > 0 {
			n, _ := w.Write(p.data[:p.writeToBytes])
			return int64(n), p.writeToErr
		}
		return 0, p.writeToErr
	}
	n, err := w.Write(p.data)
	return int64(n), err
}

func testMetainfoPiece(length int64) metainfo.Piece {
	info := &metainfo.Info{
		PieceLength: length,
		Length:      length,
		Pieces:      make([]byte, 20),
	}
	return info.Piece(0)
}

func TestCompatStorageFallbackOnSeekDataUnsupported(t *testing.T) {
	payload := bytes.Repeat([]byte("nagare-exfat-piece-"), 4096) // ~76 KiB，超过单次 32KiB 拷贝缓冲
	for _, errno := range []syscall.Errno{syscall.ENOTTY, syscall.EINVAL, syscall.ENOTSUP, syscall.EOPNOTSUPP} {
		t.Run(errno.Error(), func(t *testing.T) {
			fp := &fakeCompatPiece{
				data:       payload,
				writeToErr: fmt.Errorf("seeking to start of extent: %w", errno),
			}
			fc := &fakeCompatClient{piece: fp}
			wrapped := wrapCompatStorage(fc)
			t.Cleanup(func() { require.NoError(t, wrapped.Close()) })

			tor, err := wrapped.OpenTorrent(context.Background(), nil, metainfo.Hash{})
			require.NoError(t, err)
			mp := testMetainfoPiece(int64(len(payload)))
			piece := tor.Piece(mp)
			wt, ok := piece.(io.WriterTo)
			require.True(t, ok)

			// 第一次触发 SEEK_DATA 不支持后自动回退到 ReadAt
			var out bytes.Buffer
			n, err := wt.WriteTo(&out)
			require.NoError(t, err)
			assert.Equal(t, int64(len(payload)), n)
			assert.Equal(t, payload, out.Bytes())
			assert.Equal(t, int32(1), fp.writeToCalls.Load())
			assert.Greater(t, fp.readAtCalls.Load(), int32(0))

			// 后续校验直接走 ReadAt，不再调用失败的 WriteTo
			out.Reset()
			piece2 := tor.PieceWithHash(mp, g.None[[]byte]())
			n, err = piece2.(io.WriterTo).WriteTo(&out)
			require.NoError(t, err)
			assert.Equal(t, int64(len(payload)), n)
			assert.Equal(t, payload, out.Bytes())
			assert.Equal(t, int32(1), fp.writeToCalls.Load(), "记住不支持 SEEK_DATA 后不应再调原生 WriteTo")
		})
	}
}

func TestCompatStorageKeepsFastPathAndRespectsErrors(t *testing.T) {
	payload := []byte("fast-path-apfs-data")

	t.Run("正常文件系统走原生 WriteTo 快路径", func(t *testing.T) {
		fp := &fakeCompatPiece{data: payload}
		wrapped := wrapCompatStorage(&fakeCompatClient{piece: fp})
		tor, err := wrapped.OpenTorrent(context.Background(), nil, metainfo.Hash{})
		require.NoError(t, err)

		var out bytes.Buffer
		n, err := tor.Piece(testMetainfoPiece(int64(len(payload)))).(io.WriterTo).WriteTo(&out)
		require.NoError(t, err)
		assert.Equal(t, int64(len(payload)), n)
		assert.Equal(t, payload, out.Bytes())
		assert.Equal(t, int32(1), fp.writeToCalls.Load())
		assert.Zero(t, fp.readAtCalls.Load())
	})

	t.Run("真实 I/O 错误直接透传且不切换降级模式", func(t *testing.T) {
		fp := &fakeCompatPiece{
			data:       payload,
			writeToErr: fmt.Errorf("disk io: %w", syscall.EIO),
		}
		wrapped := wrapCompatStorage(&fakeCompatClient{piece: fp})
		tor, err := wrapped.OpenTorrent(context.Background(), nil, metainfo.Hash{})
		require.NoError(t, err)

		var out bytes.Buffer
		_, err = tor.Piece(testMetainfoPiece(int64(len(payload)))).(io.WriterTo).WriteTo(&out)
		require.ErrorIs(t, err, syscall.EIO)
		assert.Zero(t, fp.readAtCalls.Load())
	})

	t.Run("已向哈希流写出部分字节后遇到错误不得重放", func(t *testing.T) {
		fp := &fakeCompatPiece{
			data:         payload,
			writeToBytes: 4,
			writeToErr:   fmt.Errorf("seeking to start of extent: %w", syscall.ENOTTY),
		}
		wrapped := wrapCompatStorage(&fakeCompatClient{piece: fp})
		tor, err := wrapped.OpenTorrent(context.Background(), nil, metainfo.Hash{})
		require.NoError(t, err)

		var out bytes.Buffer
		n, err := tor.Piece(testMetainfoPiece(int64(len(payload)))).(io.WriterTo).WriteTo(&out)
		require.ErrorIs(t, err, syscall.ENOTTY)
		assert.Equal(t, int64(4), n)
		assert.Equal(t, payload[:4], out.Bytes())
		assert.Zero(t, fp.readAtCalls.Load())
	})

	t.Run("短文件回退 ReadAt 返回已读字节与 nil（匹配原生 WriteTo）", func(t *testing.T) {
		fp := &fakeCompatPiece{
			data:       []byte("short"),
			writeToErr: fmt.Errorf("seeking to start of extent: %w", syscall.ENOTTY),
		}
		wrapped := wrapCompatStorage(&fakeCompatClient{piece: fp})
		tor, err := wrapped.OpenTorrent(context.Background(), nil, metainfo.Hash{})
		require.NoError(t, err)

		var out bytes.Buffer
		n, err := tor.Piece(testMetainfoPiece(1024)).(io.WriterTo).WriteTo(&out)
		require.NoError(t, err)
		assert.Equal(t, int64(5), n)
		assert.Equal(t, "short", out.String())
	})

	t.Run("并发触发降级无数据竞争", func(t *testing.T) {
		fp := &fakeCompatPiece{
			data:       bytes.Repeat([]byte("concurrent-"), 2048),
			writeToErr: fmt.Errorf("seeking to start of extent: %w", syscall.ENOTTY),
		}
		wrapped := wrapCompatStorage(&fakeCompatClient{piece: fp})
		tor, err := wrapped.OpenTorrent(context.Background(), nil, metainfo.Hash{})
		require.NoError(t, err)
		mp := testMetainfoPiece(int64(len(fp.data)))

		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				var out bytes.Buffer
				n, err := tor.Piece(mp).(io.WriterTo).WriteTo(&out)
				assert.NoError(t, err)
				assert.Equal(t, int64(len(fp.data)), n)
				assert.Equal(t, fp.data, out.Bytes())
			}()
		}
		wg.Wait()
	})
}

func TestCompatFileStorageRealReadAtEdgeCases(t *testing.T) {
	t.Run("多文件种子含 0 字节文件跨分片时降级 ReadAt 不报 EINVAL", func(t *testing.T) {
		dir := t.TempDir()
		st := newCompatFileStorage(storage.NewFileClientOpts{
			ClientBaseDir:   dir,
			PieceCompletion: storage.NewMapPieceCompletion(),
			UsePartFiles:    g.Some(false),
		})
		t.Cleanup(func() { require.NoError(t, st.Close()) })
		// 强制切到 ReadAt 降级路径（模拟不支持 SEEK_DATA 的文件系统）
		st.(*compatStorageClient).noSeekData.Store(true)

		partA := []byte("alpha-data-12345")
		partB := []byte("omega-data-67890")
		info := &metainfo.Info{
			Name:        "Multi",
			PieceLength: int64(len(partA) + len(partB)),
			Files: []metainfo.FileInfo{
				{Path: []string{"a.bin"}, Length: int64(len(partA))},
				{Path: []string{"empty.nfo"}, Length: 0},
				{Path: []string{"b.bin"}, Length: int64(len(partB))},
			},
			Pieces: make([]byte, 20),
		}
		tor, err := st.OpenTorrent(context.Background(), info, metainfo.Hash{1})
		require.NoError(t, err)
		t.Cleanup(func() {
			if tor.Close != nil {
				_ = tor.Close()
			}
		})

		piece := tor.Piece(info.Piece(0))
		expected := append(append([]byte(nil), partA...), partB...)
		n, err := piece.WriteAt(expected, 0)
		require.NoError(t, err)
		require.Equal(t, len(expected), n)

		var out bytes.Buffer
		written, err := piece.(io.WriterTo).WriteTo(&out)
		require.NoError(t, err)
		assert.Equal(t, int64(len(expected)), written)
		assert.Equal(t, expected, out.Bytes())
	})

	t.Run("盘上残缺短文件（actualSize < piece.Offset）降级 ReadAt 不越界 panic", func(t *testing.T) {
		dir := t.TempDir()
		st := newCompatFileStorage(storage.NewFileClientOpts{
			ClientBaseDir:   dir,
			PieceCompletion: storage.NewMapPieceCompletion(),
			UsePartFiles:    g.Some(false),
		})
		t.Cleanup(func() { require.NoError(t, st.Close()) })
		st.(*compatStorageClient).noSeekData.Store(true)

		const pieceLen = 1024
		info := &metainfo.Info{
			Name:        "truncated.mkv",
			PieceLength: pieceLen,
			Length:      pieceLen * 3,
			Pieces:      make([]byte, 20*3),
		}
		// 预先放一个只有 100 字节的残缺文件，远小于第 2 片偏移（2048）
		require.NoError(t, os.WriteFile(filepath.Join(dir, "truncated.mkv"), bytes.Repeat([]byte{'x'}, 100), 0o600))

		tor, err := st.OpenTorrent(context.Background(), info, metainfo.Hash{2})
		require.NoError(t, err)
		t.Cleanup(func() {
			if tor.Close != nil {
				_ = tor.Close()
			}
		})

		var out bytes.Buffer
		written, err := tor.Piece(info.Piece(2)).(io.WriterTo).WriteTo(&out)
		require.NoError(t, err)
		assert.Zero(t, written)
		assert.Empty(t, out.Bytes())
	})
}
