package sftp

import (
	"context"
	"io"
	"math"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/ports"
)

func (c *Client) RealPath(ctx context.Context, p pathalg.RemotePath) (pathalg.RemotePath, error) {
	if err := c.checkPathOp(ctx, p); err != nil {
		return algebraic.Zero[pathalg.RemotePath](), err
	}
	_, wirePath, err := c.resolveWirePath(ctx, p)
	if err != nil {
		return algebraic.Zero[pathalg.RemotePath](), err
	}
	entry, err := c.singleNameOp(ctx, fxpRealpath, wirePath)
	if err != nil {
		return algebraic.Zero[pathalg.RemotePath](), err
	}
	resolved, err := pathalg.ParseRemotePath(entry.Filename)
	if err != nil {
		return algebraic.Zero[pathalg.RemotePath](), err
	}
	if p.String() == "." {
		c.recordNamespaceFromCWD(resolved)
	}
	return resolved, nil
}

func (c *Client) Stat(ctx context.Context, p pathalg.RemotePath) (ports.RemoteFileStat, error) {
	return c.statPath(ctx, fxpStat, p)
}

func (c *Client) Lstat(ctx context.Context, p pathalg.RemotePath) (ports.RemoteFileStat, error) {
	return c.statPath(ctx, fxpLstat, p)
}

func (c *Client) statPath(ctx context.Context, pktType byte, p pathalg.RemotePath) (ports.RemoteFileStat, error) {
	if err := c.checkPathOp(ctx, p); err != nil {
		return algebraic.Zero[ports.RemoteFileStat](), err
	}
	_, wirePath, err := c.resolveWirePath(ctx, p)
	if err != nil {
		return algebraic.Zero[ports.RemoteFileStat](), err
	}
	attrs, err := c.attrsOp(ctx, pktType, appendWireString(nil, wirePath))
	if err != nil {
		return algebraic.Zero[ports.RemoteFileStat](), err
	}
	return attrsToRemoteStat(p, attrs)
}

func (c *Client) ReadLink(ctx context.Context, p pathalg.RemotePath) (string, error) {
	if err := c.checkPathOp(ctx, p); err != nil {
		return "", err
	}
	_, wirePath, err := c.resolveWirePath(ctx, p)
	if err != nil {
		return "", err
	}
	entry, err := c.singleNameOp(ctx, fxpReadlink, wirePath)
	if err != nil {
		if isSFTPStatusCode(err, fxFailure) {
			if st, sErr := c.Lstat(ctx, p); sErr == nil && !st.IsSymlink() {
				return "", domi18n.EF(ports.ErrInvalidArgument, domi18n.KeySFTPNotSymlink, domi18n.BoundStr("path", p.String()))
			}
		}
		return "", err
	}
	return entry.Filename, nil
}

func (c *Client) ReadDir(ctx context.Context, dir pathalg.RemotePath) ([]ports.RemoteDirEntry, error) {
	if err := c.checkPathOp(ctx, dir); err != nil {
		return nil, err
	}
	handle, err := c.openDirHandle(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer c.closeHandle(ctx, handle)

	var out []ports.RemoteDirEntry
	for {
		batch, eof, err := c.readDirBatch(ctx, handle)
		if err != nil {
			return nil, err
		}
		if eof {
			break
		}
		if len(batch) == 0 {
			return nil, domi18n.EF(ports.ErrCorruptData, domi18n.KeyCommonFieldEmpty, domi18n.Str("field", "readdir_batch"))
		}
		out, err = appendValidatedDirEntries(out, batch)
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name().Compare(out[j].Name()) < 0 })
	return out, nil
}

func (c *Client) openDirHandle(ctx context.Context, dir pathalg.RemotePath) ([]byte, error) {
	_, wirePath, err := c.resolveWirePath(ctx, dir)
	if err != nil {
		return nil, err
	}
	respType, respBody, err := c.roundTrip(ctx, fxpOpendir, appendWireString(nil, wirePath))
	if err != nil {
		return nil, err
	}
	if respType == fxpStatus {
		stErr := decodeStatus(respBody)
		if isSFTPStatusCode(stErr, fxFailure) {
			if st, sErr := c.Stat(ctx, dir); sErr == nil && !st.IsDir() {
				return nil, domi18n.EF(ports.ErrInvalidArgument, domi18n.KeyOSFSNotDirectory, domi18n.BoundStr("path", dir.String()))
			}
		}
		return nil, stErr
	}
	if respType != fxpHandle {
		return nil, domi18n.EF(ports.ErrCorruptData, domi18n.KeySFTPUnexpectedPacket, domi18n.Uint64("actual", uint64(respType)), domi18n.Str("expected", "SSH_FXP_HANDLE"))
	}
	r := newWireReader(respBody)
	return r.readBytes()
}

func (c *Client) readDirBatch(ctx context.Context, handle []byte) ([]wireNameEntry, bool, error) {
	respType, respBody, err := c.roundTrip(ctx, fxpReaddir, appendWireBytes(nil, handle))
	if err != nil {
		return nil, false, err
	}
	if respType == fxpStatus {
		stErr := decodeStatus(respBody)
		if isSFTPStatusCode(stErr, fxEOF) {
			return nil, true, nil
		}
		return nil, false, stErr
	}
	if respType != fxpName {
		return nil, false, domi18n.EF(ports.ErrCorruptData, domi18n.KeySFTPUnexpectedPacket, domi18n.Uint64("actual", uint64(respType)), domi18n.Str("expected", "SSH_FXP_NAME/STATUS"))
	}
	entries, err := decodeNameList(respBody)
	return entries, false, err
}

func appendValidatedDirEntries(dst []ports.RemoteDirEntry, batch []wireNameEntry) ([]ports.RemoteDirEntry, error) {
	for _, item := range batch {
		if item.Filename == "." || item.Filename == ".." {
			continue
		}
		if len(dst) >= maxReadDirEntries {
			return nil, domi18n.EF(ports.ErrLimitExceeded, domi18n.KeySFTPDirEntriesLimit, domi18n.Int("count", len(dst)+1), domi18n.Int("limit", maxReadDirEntries))
		}
		rn, err := pathalg.ParseRemoteName(item.Filename)
		if err != nil {
			if item.Filename == "" || strings.ContainsRune(item.Filename, '/') {
				return nil, domi18n.WrapS(ports.ErrInvalidArgument, err, domi18n.KeyCommonFieldInvalid, domi18n.Str("field", "entry_name"), domi18n.BoundStr("value", item.Filename))
			}
			continue
		}
		ent, err := wireEntryToRemoteDirEntry(rn, item.Attrs)
		if err != nil {
			return nil, err
		}
		dst = append(dst, ent)
	}
	return dst, nil
}

func wireEntryToRemoteDirEntry(rn pathalg.RemoteName, a wireAttrs) (ports.RemoteDirEntry, error) {
	if a.Size > math.MaxInt64 {
		return algebraic.Zero[ports.RemoteDirEntry](), domi18n.EF(ports.ErrLimitExceeded, domi18n.KeySFTPRemoteSizeLimit, domi18n.Uint64("size", a.Size), domi18n.Int64("limit", math.MaxInt64))
	}
	ft, fm := posixModeToRemote(a)
	return ports.NewRemoteDirEntry(ports.RemoteDirEntrySpec{
		Name:     rn,
		FileType: ft,
		Size:     int64(a.Size),
		Mode:     fm,
		ModTime:  attrsModTime(a),
	})
}

//xops:syncclosure
//xops:borrowed
func (c *Client) WithReadFile(ctx context.Context, p pathalg.RemotePath, limits ports.ReadLimits, fn func(r io.Reader, size int64) error) error {
	if fn == nil {
		return ports.ErrNilCallback
	}
	return c.withReadFileScoped(ctx, p, limits, nil, func(r io.Reader, size int64) error { return fn(r, size) })
}

//xops:syncclosure
//xops:borrowed
func (c *Client) withReadFileScoped(ctx context.Context, p pathalg.RemotePath, limits ports.ReadLimits, revoked *atomic.Bool, fn func(r io.Reader, size int64) error) error {
	if fn == nil {
		return ports.ErrNilCallback
	}
	if err := c.checkOpen(ctx); err != nil {
		return err
	}
	if !limits.IsValid() {
		return ports.ErrInvalidReadLimits
	}
	if !p.IsValid() {
		return domi18n.EF(ports.ErrInvalidArgument, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "remote_path"))
	}
	_, wirePath, err := c.resolveWirePath(ctx, p)
	if err != nil {
		return err
	}
	handle, st, err := c.openRegularForReadWire(ctx, p, wirePath)
	if err != nil {
		return err
	}
	defer c.closeHandle(ctx, handle)

	if st.Size() > limits.MaxBytes() {
		allowSysFS, sErr := c.allowDeferredSysFSRead(ctx, p, st.Size())
		if sErr != nil {
			return sErr
		}
		if !allowSysFS {
			return domi18n.EF(ports.ErrLimitExceeded, domi18n.KeySFTPRemoteSizeLimit, domi18n.Int64("size", st.Size()), domi18n.Int64("limit", limits.MaxBytes()))
		}
	}
	sr := newSFTPScopedReader(c, ctx, handle, limits.MaxBytes(), revoked)
	defer sr.close()
	return fn(sr, st.Size())
}

func (c *Client) ReadChunk(ctx context.Context, p pathalg.RemotePath, offset int64, dst io.Writer, length int64) (int64, error) {
	return c.readChunkScoped(ctx, p, offset, dst, length, nil)
}

func (c *Client) readChunkScoped(ctx context.Context, p pathalg.RemotePath, offset int64, dst io.Writer, length int64, revoked *atomic.Bool) (int64, error) {
	if err := c.checkPathOp(ctx, p); err != nil {
		return 0, err
	}
	if offset < 0 || length < 0 || dst == nil || offset > math.MaxInt64-length {
		return 0, domi18n.EF(ports.ErrInvalidArgument, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "read_chunk_args"))
	}
	if isRevoked(revoked) {
		return 0, ports.ErrHandleExpired
	}
	_, wirePath, err := c.resolveWirePath(ctx, p)
	if err != nil {
		return 0, err
	}
	handle, _, err := c.openRegularForReadWire(ctx, p, wirePath)
	if err != nil {
		return 0, err
	}
	defer c.closeHandle(ctx, handle)
	if length == 0 {
		return 0, nil
	}
	return c.streamReadChunk(ctx, handle, uint64(offset), dst, length, revoked)
}

func (c *Client) streamReadChunk(ctx context.Context, handle []byte, off uint64, dst io.Writer, length int64, revoked *atomic.Bool) (int64, error) {
	return c.readHandlePipelined(ctx, handle, off, dst, length, revoked, ports.StreamTransferOptions{})
}

func writeChunkExact(dst io.Writer, chunk []byte) (int64, error) {
	if len(chunk) == 0 {
		return 0, nil
	}
	n, err := dst.Write(chunk)
	if err != nil {
		return int64(n), err
	}
	if n != len(chunk) {
		return int64(n), io.ErrShortWrite
	}
	return int64(n), nil
}

// openRegularForReadWire 先 STAT 拦截目录与 FIFO/设备（防打开 FIFO 阻塞单线程 sftp-server），打开后再 FSTAT 防 TOCTOU。
func (c *Client) openRegularForReadWire(ctx context.Context, p pathalg.RemotePath, wirePath string) ([]byte, ports.RemoteFileStat, error) {
	preStat, err := c.Stat(ctx, p)
	if err != nil {
		return nil, algebraic.Zero[ports.RemoteFileStat](), err
	}
	if preStat.IsDir() {
		return nil, algebraic.Zero[ports.RemoteFileStat](), ports.ErrRemoteIsDir
	}
	if !preStat.IsRegular() {
		return nil, algebraic.Zero[ports.RemoteFileStat](), ports.ErrNotRegularFile
	}
	handle, err := c.openHandle(ctx, wirePath, fxfRead, wireAttrs{})
	if err != nil {
		return nil, algebraic.Zero[ports.RemoteFileStat](), err
	}
	attrs, err := c.fstatHandle(ctx, handle)
	if err != nil {
		c.closeHandle(ctx, handle)
		return nil, algebraic.Zero[ports.RemoteFileStat](), err
	}
	st, err := attrsToRemoteStat(p, attrs)
	if err != nil {
		c.closeHandle(ctx, handle)
		return nil, algebraic.Zero[ports.RemoteFileStat](), err
	}
	if st.IsDir() {
		c.closeHandle(ctx, handle)
		return nil, algebraic.Zero[ports.RemoteFileStat](), ports.ErrRemoteIsDir
	}
	if !st.IsRegular() {
		c.closeHandle(ctx, handle)
		return nil, algebraic.Zero[ports.RemoteFileStat](), ports.ErrNotRegularFile
	}
	return handle, st, nil
}

const (
	scopedReaderInitWindow = 1
	scopedReaderMaxWindow  = 32
)

type sftpScopedReader struct {
	client       *Client
	ctx          context.Context
	handle       []byte
	maxBytes     int64
	readSoFar    int64
	nextOff      uint64
	step         int64
	prevShortLen int64
	targetWindow int
	maxWindow    int
	queue        []readInFlight
	curBuf       *[]byte
	buf          []byte
	latchedErr   error
	eof          bool
	dispatchDone bool
	expired      atomic.Bool
	revoked      *atomic.Bool
}

func newSFTPScopedReader(c *Client, ctx context.Context, handle []byte, maxBytes int64, revoked *atomic.Bool) *sftpScopedReader {
	maxWin := min(c.pipelineWindow(c.maxReadLen, 0), scopedReaderMaxWindow)
	return &sftpScopedReader{
		client:       c,
		ctx:          ctx,
		handle:       handle,
		maxBytes:     maxBytes,
		step:         int64(c.maxReadLen),
		targetWindow: scopedReaderInitWindow,
		maxWindow:    max(maxWin, scopedReaderInitWindow),
		revoked:      revoked,
	}
}

func (sr *sftpScopedReader) close() {
	if sr == nil {
		return
	}
	sr.expired.Store(true)
	sr.discardQueue()
	sr.releaseCurBuf()
}

func (sr *sftpScopedReader) releaseCurBuf() {
	if sr.curBuf != nil {
		sr.client.pool.put(sr.curBuf)
		sr.curBuf = nil
	}
	sr.buf = nil
}

func (sr *sftpScopedReader) discardQueue() {
	for _, item := range sr.queue {
		sr.client.discardPending(item.reqID, item.ch)
	}
	sr.queue = nil
}

func (sr *sftpScopedReader) Read(p []byte) (int, error) {
	if sr == nil || sr.expired.Load() || isRevoked(sr.revoked) {
		return 0, ports.ErrHandleExpired
	}
	if len(p) == 0 {
		return 0, nil
	}
	if len(sr.buf) > 0 {
		return sr.consumeBuffered(p), nil
	}
	if sr.latchedErr != nil {
		return 0, sr.latchedErr
	}
	if sr.eof {
		return 0, io.EOF
	}
	if err := sr.fillPrefetch(); err != nil {
		sr.failTerminal(err)
		return 0, err
	}
	if len(sr.queue) == 0 {
		err := sr.budgetExceededErr(1)
		sr.failTerminal(err)
		return 0, err
	}
	return sr.recvNextChunk(p)
}

func (sr *sftpScopedReader) failTerminal(err error) {
	sr.latchedErr = err
	sr.dispatchDone = true
	sr.discardQueue()
}

func (sr *sftpScopedReader) consumeBuffered(p []byte) int {
	n := copy(p, sr.buf)
	sr.buf = sr.buf[n:]
	if len(sr.buf) == 0 {
		sr.releaseCurBuf()
	}
	return n
}

func (sr *sftpScopedReader) fillPrefetch() error {
	// budgetCap = uint64(maxBytes) + 1 在 maxBytes == math.MaxInt64 时也不溢出，保证能探测超限 1 字节。
	budgetCap := uint64(sr.maxBytes) + 1
	for !sr.dispatchDone && len(sr.queue) < sr.targetWindow {
		if sr.expired.Load() || isRevoked(sr.revoked) {
			return ports.ErrHandleExpired
		}
		if err := sr.ctx.Err(); err != nil {
			return err
		}
		if sr.nextOff >= budgetCap {
			sr.dispatchDone = true
			return nil
		}
		remDispatch := budgetCap - sr.nextOff
		want := uint32(min(uint64(max(sr.step, 1)), remDispatch))
		item, err := sr.dispatchOne(want)
		if err != nil {
			if sr.ctx.Err() != nil && isTransportAbortErr(err) {
				return sr.ctx.Err()
			}
			return err
		}
		sr.queue = append(sr.queue, item)
		sr.nextOff += uint64(want)
		if sr.nextOff >= budgetCap {
			sr.dispatchDone = true
		}
	}
	return nil
}

func (sr *sftpScopedReader) dispatchOne(want uint32) (readInFlight, error) {
	if err := sr.client.checkOpen(sr.ctx); err != nil {
		return readInFlight{}, err
	}
	reqID := sr.client.nextID.Add(1)
	ch, err := sr.client.registerPending(reqID)
	if err != nil {
		return readInFlight{}, err
	}
	if err := sr.client.writeReadRequest(sr.ctx, reqID, sr.handle, sr.nextOff, want); err != nil {
		sr.client.unregisterPending(reqID)
		return readInFlight{}, err
	}
	return readInFlight{reqID: reqID, ch: ch, offset: sr.nextOff, want: want}, nil
}

func (sr *sftpScopedReader) recvNextChunk(p []byte) (int, error) {
	item := sr.queue[0]
	copy(sr.queue, sr.queue[1:])
	sr.queue[len(sr.queue)-1] = readInFlight{}
	sr.queue = sr.queue[:len(sr.queue)-1]

	rep, err := sr.waitItem(item)
	if err != nil {
		sr.failTerminal(err)
		return 0, err
	}
	if rep.err != nil {
		sr.client.pool.put(rep.buf)
		sr.failTerminal(rep.err)
		return 0, rep.err
	}
	if sr.expired.Load() || isRevoked(sr.revoked) {
		sr.client.pool.put(rep.buf)
		sr.failTerminal(ports.ErrHandleExpired)
		return 0, ports.ErrHandleExpired
	}
	return sr.applyReply(item, rep, p)
}

func (sr *sftpScopedReader) waitItem(item readInFlight) (sftpReply, error) {
	select {
	case rep := <-item.ch:
		return rep, nil
	case <-sr.client.closedCh:
		sr.client.discardPending(item.reqID, item.ch)
		return sftpReply{}, sr.client.closedError()
	case <-sr.ctx.Done():
		sr.client.discardPending(item.reqID, item.ch)
		return sftpReply{}, sr.ctx.Err()
	}
}

func (sr *sftpScopedReader) applyReply(item readInFlight, rep sftpReply, p []byte) (int, error) {
	data, eof, pErr := parseReadReply(rep)
	if pErr != nil {
		sr.client.pool.put(rep.buf)
		sr.failTerminal(pErr)
		return 0, pErr
	}
	if eof || len(data) == 0 {
		sr.client.pool.put(rep.buf)
		sr.discardQueue()
		sr.eof = true
		sr.dispatchDone = true
		return 0, io.EOF
	}
	if uint64(len(data)) > uint64(item.want) {
		sr.client.pool.put(rep.buf)
		err := oversizedReadDataErr(len(data), int64(item.want))
		sr.failTerminal(err)
		return 0, err
	}
	remBudget := sr.maxBytes - sr.readSoFar
	if int64(len(data)) > remBudget {
		sr.client.pool.put(rep.buf)
		err := sr.budgetExceededErr(int64(len(data)))
		sr.failTerminal(err)
		return 0, err
	}
	sr.readSoFar += int64(len(data))
	sr.adjustPrefetchAfterChunk(item, len(data))

	n := copy(p, data)
	if n < len(data) {
		sr.curBuf = rep.buf
		sr.buf = data[n:]
	} else {
		sr.client.pool.put(rep.buf)
	}
	return n, nil
}

func (sr *sftpScopedReader) adjustPrefetchAfterChunk(item readInFlight, gotLen int) {
	if uint32(gotLen) < item.want {
		// 非 EOF 短读或文件尾：撤销尚未消费的后续预取并回绕 nextOff，保证严格顺序无空洞。
		sr.discardQueue()
		sr.nextOff = item.offset + uint64(gotLen)
		sr.dispatchDone = false
		sr.targetWindow = scopedReaderInitWindow
		if sr.prevShortLen > 0 {
			sr.step = min(sr.step, max(sr.prevShortLen, int64(gotLen)))
			sr.prevShortLen = 0
		} else {
			sr.prevShortLen = int64(gotLen)
		}
		return
	}
	sr.prevShortLen = 0
	if sr.targetWindow < sr.maxWindow {
		sr.targetWindow = min(sr.targetWindow*2, sr.maxWindow)
	}
}

func (sr *sftpScopedReader) budgetExceededErr(chunkLen int64) error {
	reportedSize := sr.maxBytes
	if sr.readSoFar <= math.MaxInt64-chunkLen {
		reportedSize = sr.readSoFar + chunkLen
	}
	return domi18n.EF(ports.ErrLimitExceeded, domi18n.KeySFTPRemoteSizeLimit, domi18n.Int64("size", reportedSize), domi18n.Int64("limit", sr.maxBytes))
}

func (c *Client) checkPathOp(ctx context.Context, p pathalg.RemotePath) error {
	if err := c.checkOpen(ctx); err != nil {
		return err
	}
	if !p.IsValid() {
		return domi18n.EF(ports.ErrInvalidArgument, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "remote_path"))
	}
	return nil
}

func (c *Client) singleNameOp(ctx context.Context, pktType byte, rawPath string) (wireNameEntry, error) {
	respType, respBody, err := c.roundTrip(ctx, pktType, appendWireString(nil, rawPath))
	if err != nil {
		return wireNameEntry{}, err
	}
	if respType == fxpStatus {
		return wireNameEntry{}, decodeStatus(respBody)
	}
	if respType != fxpName {
		return wireNameEntry{}, domi18n.EF(ports.ErrCorruptData, domi18n.KeySFTPUnexpectedPacket, domi18n.Uint64("actual", uint64(respType)), domi18n.Str("expected", "SSH_FXP_NAME"))
	}
	entries, err := decodeNameList(respBody)
	if err != nil {
		return wireNameEntry{}, err
	}
	if len(entries) == 0 {
		return wireNameEntry{}, domi18n.EF(ports.ErrCorruptData, domi18n.KeyCommonFieldEmpty, domi18n.Str("field", "sftp_name_response"))
	}
	return entries[0], nil
}

func (c *Client) attrsOp(ctx context.Context, pktType byte, body []byte) (wireAttrs, error) {
	respType, respBody, err := c.roundTrip(ctx, pktType, body)
	if err != nil {
		return wireAttrs{}, err
	}
	if respType == fxpStatus {
		return wireAttrs{}, decodeStatus(respBody)
	}
	if respType != fxpAttrs {
		return wireAttrs{}, domi18n.EF(ports.ErrCorruptData, domi18n.KeySFTPUnexpectedPacket, domi18n.Uint64("actual", uint64(respType)), domi18n.Str("expected", "SSH_FXP_ATTRS"))
	}
	r := newWireReader(respBody)
	return decodeAttrs(&r)
}

func (c *Client) openHandle(ctx context.Context, rawPath string, pflags uint32, attrs wireAttrs) ([]byte, error) {
	body := appendWireString(nil, rawPath)
	body = appendWireUint32(body, pflags)
	body = appendWireAttrs(body, attrs)
	respType, respBody, err := c.roundTrip(ctx, fxpOpen, body)
	if err != nil {
		return nil, err
	}
	if respType == fxpStatus {
		return nil, decodeStatus(respBody)
	}
	if respType != fxpHandle {
		return nil, domi18n.EF(ports.ErrCorruptData, domi18n.KeySFTPUnexpectedPacket, domi18n.Uint64("actual", uint64(respType)), domi18n.Str("expected", "SSH_FXP_HANDLE"))
	}
	r := newWireReader(respBody)
	return r.readBytes()
}

func (c *Client) fstatHandle(ctx context.Context, handle []byte) (wireAttrs, error) {
	return c.attrsOp(ctx, fxpFstat, appendWireBytes(nil, handle))
}
