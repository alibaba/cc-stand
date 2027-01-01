package pluginrpc

import (
	"context"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Leave room for Base64, the JSON envelope and the opaque continuation.
const MediaChunkSize = 750 * 1024

// MaxMediaBytes is the hard ceiling across all chunks, on both ends.
const MaxMediaBytes = 500 << 20

const (
	maxMediaChunks = 65536
	maxCursorBytes = 8 << 20
)

func mediaLimit(n int64) int64 {
	if n > 0 && n < MaxMediaBytes {
		return n
	}
	return MaxMediaBytes
}

type download struct {
	source            Source
	message, resource string
	file              *os.File
	left              int64
	dir               string
	idle              *time.Timer
}

func (d *download) close() {
	_ = d.file.Close()
	if d.dir != "" {
		_ = os.RemoveAll(d.dir)
	}
}

type mediaTransfers struct {
	mu      sync.Mutex
	pending map[string]*download
}

func (m *mediaTransfers) take(id string) *download {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.pending[id]
	if d != nil {
		delete(m.pending, id)
		d.idle.Stop()
	}
	return d
}

func (m *mediaTransfers) save(d *download) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.pending) >= maxCalls {
		return "", ErrBusy
	}
	if m.pending == nil {
		m.pending = make(map[string]*download)
	}
	id := rand.Text()
	d.idle = time.AfterFunc(time.Minute, func() {
		if old := m.take(id); old != nil {
			old.close()
		}
	})
	m.pending[id] = d
	return id, nil
}

func (m *mediaTransfers) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, d := range m.pending {
		d.idle.Stop()
		d.close()
		delete(m.pending, id)
	}
}

func startDownload(ctx context.Context, fetch func(context.Context, string) error, q *MediaRequest, maxBytes int64) (*download, error) {
	dir, e := os.MkdirTemp("", "pluginrpc-media-")
	if e != nil {
		return nil, e
	}
	// Serve recovers connector panics. Drop partial files on that path too.
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(dir)
		}
	}()
	path := filepath.Join(dir, "content")
	if e = fetch(ctx, path); e != nil {
		return nil, e
	}
	info, e := os.Lstat(path)
	if e != nil || !info.Mode().IsRegular() {
		return nil, ErrProtocol
	}
	if info.Size() < 0 || info.Size() > maxBytes {
		return nil, ErrOversize
	}
	file, e := os.Open(path)
	if e != nil {
		return nil, e
	}
	keep = true
	// Unix can unlink while reading, so even a process crash leaves no file.
	if os.Remove(path) == nil {
		if os.Remove(dir) == nil {
			dir = ""
		}
	}
	return &download{file: file, dir: dir, left: info.Size(), source: q.Source, message: q.MessageID, resource: q.ResourceID}, nil
}

// Chunk stages a single resource on the connector side. Serve owns the
// transfer table. Only the first request calls fetch, with a private path.
func (q *MediaRequest) Chunk(ctx context.Context, fetch func(context.Context, string) error) (Result, error) {
	return q.chunk(ctx, fetch, MaxMediaBytes)
}

func (q *MediaRequest) chunk(ctx context.Context, fetch func(context.Context, string) error, maxBytes int64) (Result, error) {
	m := q.transfers
	if m == nil || (q.Cursor == "" && fetch == nil) {
		return Result{}, ErrProtocol
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	var d *download
	var err error
	if q.Cursor == "" {
		d, err = startDownload(ctx, fetch, q, mediaLimit(maxBytes))
		if err != nil {
			return Result{}, err
		}
	} else {
		d = m.take(q.Cursor)
		if d == nil {
			return Result{}, ErrProtocol
		}
	}
	keep := false
	defer func() {
		if !keep {
			d.close()
		}
	}()
	if d.source != q.Source || d.resource != q.ResourceID || d.message != q.MessageID {
		return Result{}, ErrProtocol
	}
	if ctx.Err() != nil {
		return Result{}, ctx.Err()
	}
	chunk := &MediaChunk{Data: make([]byte, min(d.left, MediaChunkSize)), Provenance: UntrustedExternal}
	if _, err = io.ReadFull(d.file, chunk.Data); err != nil {
		return Result{}, err
	}
	d.left -= int64(len(chunk.Data))
	if d.left > 0 {
		chunk.Cursor, err = m.save(d)
		if err != nil {
			return Result{}, err
		}
		keep = true
	}
	return Result{Media: chunk}, nil
}

// DownloadMedia receives all chunks into a sibling temporary file. Only
// a complete transfer replaces the destination. The path stays local.
func (h *Host) DownloadMedia(ctx context.Context, q MediaRequest, path string) error {
	return h.downloadMedia(ctx, q, path, MaxMediaBytes)
}

func (h *Host) downloadMedia(ctx context.Context, q MediaRequest, path string, limit int64) error {
	if !h.info.Supports(Media) {
		return ErrUnsupported
	}
	if q.Cursor != "" {
		return ErrProtocol
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".pluginrpc-media-*")
	if e != nil {
		return e
	}
	defer func() { _ = f.Close(); _ = os.Remove(f.Name()) }()
	seen := map[string]bool{}
	maxBytes := mediaLimit(limit)
	var total int64
	// A broken peer can also send one-byte chunks with very large cursors.
	cursorBytes := 0
	for {
		v, e := h.Call(ctx, &q, nil)
		if e != nil {
			return e
		}
		part := v.Media
		total += int64(len(part.Data))
		cursorBytes += len(part.Cursor)
		if total > maxBytes || cursorBytes > maxCursorBytes || len(seen) >= maxMediaChunks {
			return ErrOversize
		}
		if len(part.Data) > MediaChunkSize || part.Cursor != "" && (len(part.Data) == 0 || seen[part.Cursor]) {
			return ErrProtocol
		}
		if _, e = f.Write(part.Data); e != nil {
			return e
		}
		if part.Cursor == "" {
			break
		}
		seen[part.Cursor] = true
		q.Cursor = part.Cursor
		q.Message = nil
	}
	if e = f.Close(); e != nil {
		return e
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return os.Rename(f.Name(), path)
}
