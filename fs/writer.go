package fs

import (
	"encoding/binary"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/koykov/bytealg"
	"github.com/koykov/byteconv"
	"github.com/koykov/clock"
	"github.com/koykov/dlqdump"
)

const (
	defaultFileMask  = "%Y-%m-%d--%H-%M-%S--%i.bin"
	defaultBlockSize = 4096
)

// Writer is file system implementation of dlqdump.Writer interface.
type Writer struct {
	// Max buffer size in bytes.
	// Writer will move buffered data to destination file on overflow.
	Buffer dlqdump.MemorySize
	// Destination directory for dump files.
	Directory string
	// Write file mask.
	// Supports strftime patterns (see https://github.com/koykov/clock#format).
	// If this param omit defaultFileMask ("%Y-%m-%d--%H-%M-%S--%i.bin") will use by default.
	FileMask string

	once sync.Once
	bs   dlqdump.MemorySize
	dir  string
	mask string
	sz   uint64
	bsz  int64

	mux sync.Mutex
	f   *os.File
	ft  string
	fd  string
	buf []byte
	// pending indicates that a file was created/closed but not yet renamed from ft to fd.
	pending bool

	err error
}

func (d *Writer) Write(version dlqdump.Version, p []byte) (n int, err error) {
	if len(p) == 0 {
		return 0, nil
	}
	d.once.Do(d.init)
	if d.err != nil {
		return 0, d.err
	}

	d.mux.Lock()
	defer d.mux.Unlock()

	off := len(d.buf)

	if off == 0 {
		// First write, encode version to header.
		d.buf = bytealg.GrowDelta(d.buf, 8)
		binary.LittleEndian.PutUint64(d.buf[off:], uint64(version))
		off += 8
	}

	// Write item length.
	d.buf = bytealg.GrowDelta(d.buf, 4)
	binary.LittleEndian.PutUint32(d.buf[off:], uint32(len(p)))
	// Write item body.
	d.buf = append(d.buf, p...)
	n = len(d.buf) - off
	atomic.AddUint64(&d.sz, uint64(n))

	if dlqdump.MemorySize(len(d.buf)) >= d.bs {
		// Buffer size reached limit, so flush it to the disk.
		if err = d.flushBuf(); err != nil {
			return
		}
	}

	return
}

func (d *Writer) Size() dlqdump.MemorySize {
	return dlqdump.MemorySize(atomic.LoadUint64(&d.sz))
}

func (d *Writer) Flush() (err error) {
	d.once.Do(d.init)
	if d.err != nil {
		return d.err
	}

	d.mux.Lock()
	defer d.mux.Unlock()

	// Nothing is collected and no rename is pending: nothing to flush. This makes Flush safe to call on an
	// empty queue and idempotent (a repeated call after the data is flushed is a no-op).
	if d.f == nil && len(d.buf) == 0 && !d.pending {
		atomic.StoreUint64(&d.sz, 0)
		return nil
	}

	if len(d.buf) > 0 {
		if err = d.flushBuf(); err != nil {
			return
		}
	}
	d.buf = d.buf[:0]

	if d.f != nil {
		// Make the data durable before closing. Without Sync the data may stay in the OS page cache and get
		// lost on a crash or power loss even though Flush returned successfully.
		if err = d.f.Sync(); err != nil {
			_ = d.f.Close()
			d.f = nil
			d.pending = true
			return
		}
		if err = d.f.Close(); err != nil {
			d.f = nil
			d.pending = true
			return
		}
		d.f = nil
		d.pending = true
	}

	// Rename the temporary file. Size() is only reset after a successful rename, so a failed rename
	// can be retried by a subsequent flush instead of permanently orphaning the data.
	if d.pending {
		if err = os.Rename(d.ft, d.fd); err != nil {
			return
		}
		d.pending = false
	}

	atomic.StoreUint64(&d.sz, 0)
	return
}

func (d *Writer) init() {
	d.err = nil
	if len(d.Directory) == 0 {
		d.err = fmt.Errorf("no destination directory provided: dir=%q", d.Directory)
		return
	}
	if !isDirWR(d.Directory) {
		d.err = fmt.Errorf("directory doesn't exists or writable: dir=%q", d.Directory)
		return
	}
	if d.bsz = blockSizeOf(d.Directory); d.bsz == 0 {
		d.bsz = defaultBlockSize
	}
	if len(d.FileMask) == 0 {
		d.FileMask = defaultFileMask
	}

	d.bs = d.Buffer
	d.dir = d.Directory
	d.mask = d.FileMask
	d.sz = 0
	if d.bs > 0 {
		d.buf = make([]byte, 0, d.bs)
	}
}

func (d *Writer) flushBuf() (err error) {
	lo, hi := 4, len(d.buf)
	if d.f == nil {
		// Retry a previously failed rename before opening a new file, otherwise the pending .tmp would be
		// overwritten and its data lost.
		if d.pending {
			if err = os.Rename(d.ft, d.fd); err != nil {
				return
			}
			d.pending = false
		}
		d.buf = append(d.buf, d.dir...)
		d.buf = append(d.buf, os.PathSeparator)
		if d.buf, err = clock.AppendFormat(d.buf, d.mask, time.Now()); err != nil {
			return
		}
		filepath := byteconv.B2S(d.buf[hi:])
		d.fd = bytealg.Copy(filepath)
		d.buf = append(d.buf, ".tmp"...)
		filepathTmp := byteconv.B2S(d.buf[hi:])
		d.ft = bytealg.Copy(filepathTmp)
		if d.f, err = os.Create(filepathTmp); err != nil {
			return
		}
		d.pending = true
		lo = 0
	}

	p := d.buf[lo:hi]
	for len(p) >= int(d.bsz) {
		if _, err = d.f.Write(p[:d.bsz]); err != nil {
			return
		}
		p = p[d.bsz:]
	}
	if len(p) > 0 {
		if _, err = d.f.Write(p); err != nil {
			return
		}
	}
	d.buf = d.buf[:4]

	return
}
