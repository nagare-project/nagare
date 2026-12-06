package torrentstream

import (
	"context"
	"io"
	"sync"
	"sync/atomic"

	g "github.com/anacrolix/generics"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

const compatCopyBufSize = 32 << 10

var compatCopyBufPool = sync.Pool{
	New: func() any {
		buf := make([]byte, compatCopyBufSize)
		return &buf
	},
}

// newCompatFileStorage 构造兼容非稀疏文件系统的本地文件存储。
//
// 做了两层防护：
//  1. 强制 DisableMmap=true（走 classicFileIo / pread）：一方面避免外接硬盘拔出或外部修改时
//     mmap 触发 SIGBUS 崩进程；另一方面绕开 anacrolix v1.62.0 mmapFileIo 在 ReadAt 路径上的
//     两处缺陷（0 字节文件 mmap 返回 EINVAL、残缺短文件切片越界 panic）。
//  2. 包装 WriteTo：绕过上游 sys-unix.go 在非稀疏文件系统（macOS exFAT / FAT32 / 部分网络盘）
//     调用 SEEK_DATA 返回 ENOTTY/EINVAL/ENOTSUP 导致分片校验死循环重下的问题。正常文件系统
//     （APFS / ext4 等）继续走原生 WriteTo 快路径；首次碰到 SEEK_DATA 不支持且尚未向哈希流写出
//     任何字节时，永久切换到 ReadAt 顺序读取校验。
func newCompatFileStorage(opts storage.NewFileClientOpts) storage.ClientImplCloser {
	opts.DisableMmap = true
	return wrapCompatStorage(storage.NewFileOpts(opts))
}

func wrapCompatStorage(inner storage.ClientImplCloser) storage.ClientImplCloser {
	return &compatStorageClient{inner: inner}
}

type compatStorageClient struct {
	inner      storage.ClientImplCloser
	noSeekData atomic.Bool
}

func (c *compatStorageClient) Close() error {
	return c.inner.Close()
}

func (c *compatStorageClient) OpenTorrent(
	ctx context.Context,
	info *metainfo.Info,
	infoHash metainfo.Hash,
) (storage.TorrentImpl, error) {
	t, err := c.inner.OpenTorrent(ctx, info, infoHash)
	if err != nil {
		return storage.TorrentImpl{}, err
	}
	if orig := t.Piece; orig != nil {
		t.Piece = func(p metainfo.Piece) storage.PieceImpl {
			return &compatPiece{
				PieceImpl:  orig(p),
				length:     p.Length(),
				noSeekData: &c.noSeekData,
			}
		}
	}
	if orig := t.PieceWithHash; orig != nil {
		t.PieceWithHash = func(p metainfo.Piece, pieceHash g.Option[[]byte]) storage.PieceImpl {
			return &compatPiece{
				PieceImpl:  orig(p, pieceHash),
				length:     p.Length(),
				noSeekData: &c.noSeekData,
			}
		}
	}
	return t, nil
}

type compatPiece struct {
	storage.PieceImpl
	length     int64
	noSeekData *atomic.Bool
}

var _ io.WriterTo = (*compatPiece)(nil)

func (p *compatPiece) WriteTo(w io.Writer) (int64, error) {
	if !p.noSeekData.Load() {
		if wt, ok := p.PieceImpl.(io.WriterTo); ok {
			n, err := wt.WriteTo(w)
			if err == nil {
				return n, nil
			}
			// 已经向哈希流写过字节时不能重放，直接把错误交回上游
			if n > 0 || !isSeekDataUnsupported(err) {
				return n, err
			}
			p.noSeekData.Store(true)
		}
	}
	if p.length <= 0 {
		return 0, nil
	}
	bufPtr := compatCopyBufPool.Get().(*[]byte)
	defer compatCopyBufPool.Put(bufPtr)
	// io.SectionReader 在缺失/短文件时返回 io.EOF，io.Copy 将其视为正常结束并返回已读字节数，
	// 与原生 filePieceImpl.WriteTo 的语义保持一致。
	return io.CopyBuffer(w, io.NewSectionReader(p.PieceImpl, 0, p.length), *bufPtr)
}
