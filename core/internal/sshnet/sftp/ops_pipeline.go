package sftp

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"net"
	"sync"
	"sync/atomic"

	"github.com/wentf9/xops-cli/core/conc"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/ports"
)

const maxConsecutiveEmptyReads = 100

var (
	_ ports.PipelinedRemoteFS = (*Client)(nil)
	_ ports.PipelinedRemoteFS = (*ownedPrivilegedRemoteFS)(nil)
)

type writeInFlight struct {
	reqID uint32
	ch    chan sftpReply
	n     int
}

type readInFlight struct {
	reqID  uint32
	ch     chan sftpReply
	offset uint64
	want   uint32
}

type pipeBase struct {
	c          *Client
	ctx        context.Context
	nCtx       context.Context
	handle     []byte
	revoked    *atomic.Bool
	sem        chan struct{}
	onProgress func(int64)
}

func (b *pipeBase) checkReady() (bool, error) {
	if isRevoked(b.revoked) {
		return true, ports.ErrHandleExpired
	}
	if err := b.ctx.Err(); err != nil {
		return true, err
	}
	if b.nCtx.Err() != nil {
		return true, nil
	}
	if !b.c.IsAlive() {
		return true, b.c.closedError()
	}
	return false, nil
}

func (b *pipeBase) waitReply(reqID uint32, ch chan sftpReply) (sftpReply, error) {
	if isRevoked(b.revoked) {
		b.c.discardPending(reqID, ch)
		return sftpReply{}, ports.ErrHandleExpired
	}
	select {
	case rep := <-ch:
		return rep, nil
	case <-b.c.closedCh:
		b.c.discardPending(reqID, ch)
		return sftpReply{}, b.c.closedError()
	case <-b.nCtx.Done():
		b.c.discardPending(reqID, ch)
		return sftpReply{}, cmp.Or(b.ctx.Err(), b.nCtx.Err())
	}
}

func (b *pipeBase) reportProgress(delta int64) {
	if delta > 0 && b.onProgress != nil {
		b.onProgress(delta)
	}
}

type writePipeState struct {
	pipeBase
	failed     atomic.Bool
	confirmed  atomic.Int64
	inFlightCh chan writeInFlight
}

type readPipeState struct {
	pipeBase
	curStep    atomic.Int64
	stopSendCh chan struct{}
	stopOnce   sync.Once
	inFlightCh chan readInFlight
}

func (s *readPipeState) stopSend() { s.stopOnce.Do(func() { close(s.stopSendCh) }) }

func (c *Client) StreamUploadRange(
	ctx context.Context, p pathalg.RemotePath, startOffset int64,
	//xops:borrowed
	r io.Reader, length int64, opts ports.StreamTransferOptions,
) error {
	return c.streamUploadRangeScoped(ctx, p, startOffset, r, length, nil, opts)
}

func (c *Client) streamUploadRangeScoped(
	ctx context.Context, p pathalg.RemotePath, startOffset int64,
	//xops:borrowed
	r io.Reader, length int64, revoked *atomic.Bool, opts ports.StreamTransferOptions,
) error {
	if err := c.checkPathOp(ctx, p); err != nil {
		return err
	}
	if startOffset < 0 || length < 0 || r == nil || startOffset > math.MaxInt64-length {
		return domi18n.EF(ports.ErrInvalidArgument, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "stream_upload_args"))
	}
	if isRevoked(revoked) {
		return ports.ErrHandleExpired
	}
	isWin, wirePath, err := c.resolveWirePath(ctx, p)
	if err != nil {
		return err
	}
	if isEffectiveRoot(p, isWin) {
		return ports.ErrRemoteIsDir
	}
	handle, err := c.openUploadTargetHandle(ctx, p, wirePath, opts.ExclusiveCreate)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			c.closeHandle(ctx, handle)
		}
	}()

	if err := c.verifyTempHandleRegular(ctx, handle); err != nil {
		return err
	}
	if isRevoked(revoked) {
		return ports.ErrHandleExpired
	}
	confirmed, err := c.writeHandlePipelined(ctx, handle, uint64(startOffset), r, length, revoked, opts)
	if err != nil {
		if confirmed > 0 && c.IsAlive() && !isRevoked(revoked) {
			c.tryFsyncHandleQuiet(ctx, handle)
		}
		return err
	}
	return c.finalizeUploadHandle(ctx, handle, revoked, &closed)
}

func (c *Client) finalizeUploadHandle(ctx context.Context, handle []byte, revoked *atomic.Bool, closed *bool) error {
	if isRevoked(revoked) {
		return ports.ErrHandleExpired
	}
	if err := c.tryFsyncHandle(ctx, handle); err != nil {
		return err
	}
	if isRevoked(revoked) {
		return ports.ErrHandleExpired
	}
	closeErr := c.expectStatusOK(ctx, fxpClose, appendWireBytes(nil, handle))
	if closeErr == nil || ctx.Err() == nil {
		*closed = true
	}
	return closeErr
}

func (c *Client) openUploadTargetHandle(ctx context.Context, p pathalg.RemotePath, wirePath string, exclusive bool) ([]byte, error) {
	openAttrs := wireAttrs{Flags: attrFlagPermissions, Perm: 0o600}
	if exclusive {
		handle, err := c.openHandle(ctx, wirePath, fxfWrite|fxfCreat|fxfExcl, openAttrs)
		if err != nil {
			if isSFTPStatusCode(err, fxFailure) {
				if _, sErr := c.Lstat(ctx, p); sErr == nil {
					return nil, ports.ErrAlreadyExists
				}
			}
			return nil, err
		}
		return handle, nil
	}
	if err := c.verifyWriteChunkTarget(ctx, p); err != nil {
		return nil, err
	}
	return c.openHandle(ctx, wirePath, fxfWrite|fxfCreat, openAttrs)
}

func (c *Client) tryFsyncHandleQuiet(parentCtx context.Context, handle []byte) {
	if !c.hasFsync || len(handle) == 0 || !c.IsAlive() {
		return
	}
	cCtx, cancel := cleanupContext(parentCtx)
	defer cancel()
	_ = c.tryFsyncHandle(cCtx, handle)
}

// writeHandlePipelined 在调用方协程同步读取 //xops:borrowed r 并发送 SSH_FXP_WRITE，
// 单一回收协程按 FIFO 顺序校验 SSH_FXP_STATUS 与上报进度；length < 0 表示 EOF 驱动模式。
func (c *Client) writeHandlePipelined(
	ctx context.Context, handle []byte, startOffset uint64,
	//xops:borrowed
	r io.Reader, length int64, revoked *atomic.Bool, opts ports.StreamTransferOptions,
) (int64, error) {
	if length == 0 {
		return 0, nil
	}
	stepMax := c.maxWriteLen
	win := c.boundedPipelineWindow(stepMax, opts.MaxInFlight, length)
	st := &writePipeState{
		pipeBase: pipeBase{
			c: c, ctx: ctx, handle: handle, revoked: revoked,
			sem: make(chan struct{}, win), onProgress: opts.OnProgress,
		},
		inFlightCh: make(chan writeInFlight, win),
	}

	var sendErr, reapErr error
	runErr := conc.RunWait(ctx, func(nCtx context.Context, n *conc.Nursery) error {
		st.nCtx = nCtx
		if err := n.Go(func(context.Context) error {
			defer st.failed.Store(true)
			reapErr = st.runReaper()
			return nil
		}); err != nil {
			close(st.inFlightCh)
			return err
		}
		defer close(st.inFlightCh)
		sendErr = st.runSender(startOffset, r, length, stepMax)
		return nil
	})
	for item := range st.inFlightCh {
		c.discardPending(item.reqID, item.ch)
	}
	return st.confirmed.Load(), combinePipelineErr(ctx, reapErr, sendErr, runErr)
}

func (c *Client) boundedPipelineWindow(stepMax, override int, length int64) int {
	win := c.pipelineWindow(stepMax, override)
	if length > 0 {
		step := int64(max(stepMax, 1))
		maxPkts := (length-1)/step + 1
		if int64(win) > maxPkts {
			win = int(maxPkts)
		}
	}
	return max(win, 1)
}

func (s *writePipeState) runSender(
	startOffset uint64,
	//xops:borrowed
	r io.Reader, length int64, stepMax int,
) error {
	exact := length >= 0
	offset := startOffset
	var dispatched int64

	for !exact || dispatched < length {
		if s.failed.Load() {
			return nil
		}
		if stop, err := s.checkReady(); stop || err != nil {
			return err
		}
		acquired, err := s.acquireSlot()
		if !acquired || err != nil {
			return err
		}
		step := stepMax
		if exact && length-dispatched < int64(step) {
			step = int(length - dispatched)
		}
		item, eof, err := s.dispatchPacket(offset, r, step, exact)
		if err != nil {
			<-s.sem
			return err
		}
		if item.n == 0 {
			<-s.sem
			return nil
		}
		// 持有 sem 令牌保证 len(inFlightCh) < cap(inFlightCh)，入队恒不阻塞。
		s.inFlightCh <- item
		offset += uint64(item.n)
		dispatched += int64(item.n)
		if !exact && eof {
			return nil
		}
	}
	return nil
}

func (s *writePipeState) acquireSlot() (bool, error) {
	select {
	case s.sem <- struct{}{}:
		return true, nil
	case <-s.c.closedCh:
		return false, s.c.closedError()
	case <-s.nCtx.Done():
		return false, s.ctx.Err()
	}
}

func (s *writePipeState) dispatchPacket(
	offset uint64,
	//xops:borrowed
	r io.Reader, step int, exact bool,
) (writeInFlight, bool, error) {
	if s.failed.Load() {
		return writeInFlight{}, false, nil
	}
	if isRevoked(s.revoked) {
		return writeInFlight{}, false, ports.ErrHandleExpired
	}
	hdrLen := 9 + 4 + len(s.handle) + 8 + 4
	bp := s.c.pool.get(hdrLen + step)
	buf := (*bp)[:hdrLen+step]
	n, eof, rErr := readUpTo(r, buf[hdrLen:hdrLen+step])
	if rErr != nil {
		s.c.pool.put(bp)
		return writeInFlight{}, false, rErr
	}
	if exact && n < step {
		s.c.pool.put(bp)
		return writeInFlight{}, false, io.ErrUnexpectedEOF
	}
	if !exact && n == 0 && eof {
		s.c.pool.put(bp)
		return writeInFlight{}, true, nil
	}
	if s.failed.Load() {
		s.c.pool.put(bp)
		return writeInFlight{}, false, nil
	}
	if isRevoked(s.revoked) {
		s.c.pool.put(bp)
		return writeInFlight{}, false, ports.ErrHandleExpired
	}

	reqID := s.c.nextID.Add(1)
	ch, err := s.c.registerPending(reqID)
	if err != nil {
		s.c.pool.put(bp)
		return writeInFlight{}, false, err
	}
	if err := s.c.writeRawFrame(s.ctx, encodeWriteFrame(buf, reqID, s.handle, offset, n)); err != nil {
		s.c.unregisterPending(reqID)
		return writeInFlight{}, false, err
	}
	s.c.pool.put(bp)
	return writeInFlight{reqID: reqID, ch: ch, n: n}, eof, nil
}

func (s *writePipeState) runReaper() error {
	var firstErr error
	for item := range s.inFlightCh {
		if firstErr != nil {
			s.c.discardPending(item.reqID, item.ch)
			<-s.sem
			continue
		}
		if err := s.reapOneReply(item); err != nil {
			firstErr = err
			s.failed.Store(true)
		}
		<-s.sem
	}
	return firstErr
}

func (s *writePipeState) reapOneReply(item writeInFlight) error {
	rep, err := s.waitReply(item.reqID, item.ch)
	if err != nil {
		return err
	}
	defer s.c.pool.put(rep.buf)
	if rep.err != nil {
		return rep.err
	}
	if stErr := parseStatusReply(rep); stErr != nil {
		return stErr
	}
	if isRevoked(s.revoked) {
		return ports.ErrHandleExpired
	}
	s.confirmed.Add(int64(item.n))
	s.reportProgress(int64(item.n))
	return nil
}

func encodeWriteFrame(buf []byte, reqID uint32, handle []byte, offset uint64, dataLen int) []byte {
	hdrLen := 9 + 4 + len(handle) + 8 + 4
	binary.BigEndian.PutUint32(buf[0:4], uint32(hdrLen-4+dataLen))
	buf[4] = fxpWrite
	binary.BigEndian.PutUint32(buf[5:9], reqID)
	binary.BigEndian.PutUint32(buf[9:13], uint32(len(handle)))
	copy(buf[13:], handle)
	offPos := 13 + len(handle)
	binary.BigEndian.PutUint64(buf[offPos:offPos+8], offset)
	binary.BigEndian.PutUint32(buf[offPos+8:offPos+12], uint32(dataLen))
	return buf[:hdrLen+dataLen]
}

// readUpTo 尽量填满 buf；仅在遇到真实 io.EOF 时返回 eof=true，不吞底层 reader 返回的 io.ErrUnexpectedEOF。
func readUpTo(
	//xops:borrowed
	r io.Reader, buf []byte,
) (int, bool, error) {
	total := 0
	emptyReads := 0
	for total < len(buf) {
		n, err := r.Read(buf[total:])
		if n > 0 {
			total += n
			emptyReads = 0
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return total, true, nil
			}
			return total, false, err
		}
		if n == 0 {
			emptyReads++
			if emptyReads >= maxConsecutiveEmptyReads {
				return total, false, io.ErrNoProgress
			}
		}
	}
	return total, false, nil
}

func parseStatusReply(rep sftpReply) error {
	if rep.pktType != fxpStatus {
		return domi18n.EF(ports.ErrCorruptData, domi18n.KeySFTPUnexpectedPacket, domi18n.Uint64("actual", uint64(rep.pktType)), domi18n.Str("expected", "SSH_FXP_STATUS"))
	}
	return decodeStatus(rep.payload)
}

func (c *Client) StreamDownloadRange(
	ctx context.Context, p pathalg.RemotePath, startOffset int64,
	//xops:borrowed
	dst io.Writer, length int64, opts ports.StreamTransferOptions,
) (int64, error) {
	return c.streamDownloadRangeScoped(ctx, p, startOffset, dst, length, nil, opts)
}

func (c *Client) streamDownloadRangeScoped(
	ctx context.Context, p pathalg.RemotePath, startOffset int64,
	//xops:borrowed
	dst io.Writer, length int64, revoked *atomic.Bool, opts ports.StreamTransferOptions,
) (int64, error) {
	if err := c.checkPathOp(ctx, p); err != nil {
		return 0, err
	}
	if startOffset < 0 || length < 0 || dst == nil || startOffset > math.MaxInt64-length {
		return 0, domi18n.EF(ports.ErrInvalidArgument, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "stream_download_args"))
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
	return c.readHandlePipelined(ctx, handle, uint64(startOffset), dst, length, revoked, opts)
}

// readHandlePipelined 由单一发送协程连续派发 SSH_FXP_READ，调用方协程按 FIFO 顺序交付至 //xops:borrowed dst。
func (c *Client) readHandlePipelined(
	ctx context.Context, handle []byte, startOffset uint64,
	//xops:borrowed
	dst io.Writer, length int64, revoked *atomic.Bool, opts ports.StreamTransferOptions,
) (int64, error) {
	if length == 0 {
		return 0, nil
	}
	initStep := c.maxReadLen
	win := c.boundedPipelineWindow(initStep, opts.MaxInFlight, length)
	st := &readPipeState{
		pipeBase: pipeBase{
			c: c, ctx: ctx, handle: handle, revoked: revoked,
			sem: make(chan struct{}, win), onProgress: opts.OnProgress,
		},
		stopSendCh: make(chan struct{}),
		inFlightCh: make(chan readInFlight, win),
	}
	st.curStep.Store(int64(initStep))

	var totalWritten int64
	var reapErr, sendErr error
	runErr := conc.RunWait(ctx, func(nCtx context.Context, n *conc.Nursery) error {
		st.nCtx = nCtx
		if err := n.Go(func(context.Context) error {
			defer close(st.inFlightCh)
			sendErr = st.runSender(startOffset, length)
			return nil
		}); err != nil {
			close(st.inFlightCh)
			return err
		}
		defer func() {
			st.stopSend()
			for item := range st.inFlightCh {
				c.discardPending(item.reqID, item.ch)
				<-st.sem
			}
		}()
		totalWritten, reapErr = st.runReaper(dst)
		return nil
	})
	return totalWritten, combinePipelineErr(ctx, reapErr, sendErr, runErr)
}

func (s *readPipeState) runSender(startOffset uint64, length int64) error {
	offset := startOffset
	remaining := length
	for remaining > 0 {
		if isClosedCh(s.stopSendCh) {
			return nil
		}
		if stop, err := s.checkReady(); stop || err != nil {
			return err
		}
		acquired, err := s.acquireSlot()
		if !acquired || err != nil {
			return err
		}
		want := uint32(min(max(s.curStep.Load(), 1), remaining))
		item, err := s.dispatchPacket(offset, want)
		if err != nil {
			<-s.sem
			return err
		}
		s.inFlightCh <- item
		offset += uint64(want)
		remaining -= int64(want)
	}
	return nil
}

func (s *readPipeState) acquireSlot() (bool, error) {
	select {
	case s.sem <- struct{}{}:
	case <-s.stopSendCh:
		return false, nil
	case <-s.c.closedCh:
		return false, s.c.closedError()
	case <-s.nCtx.Done():
		return false, s.ctx.Err()
	}
	if isClosedCh(s.stopSendCh) {
		<-s.sem
		return false, nil
	}
	if isRevoked(s.revoked) {
		<-s.sem
		return false, ports.ErrHandleExpired
	}
	return true, nil
}

func (s *readPipeState) dispatchPacket(offset uint64, want uint32) (readInFlight, error) {
	reqID := s.c.nextID.Add(1)
	ch, err := s.c.registerPending(reqID)
	if err != nil {
		return readInFlight{}, err
	}
	if err := s.c.writeReadRequest(s.ctx, reqID, s.handle, offset, want); err != nil {
		s.c.unregisterPending(reqID)
		return readInFlight{}, err
	}
	return readInFlight{reqID: reqID, ch: ch, offset: offset, want: want}, nil
}

func (s *readPipeState) runReaper(
	//xops:borrowed
	dst io.Writer,
) (int64, error) {
	var total int64
	for item := range s.inFlightCh {
		rep, err := s.waitReply(item.reqID, item.ch)
		<-s.sem
		if err != nil {
			return total, err
		}
		written, gotLen, dErr := s.deliverReadReply(rep, int64(item.want), dst)
		total += written
		if dErr != nil {
			return total, dErr
		}
		if uint32(gotLen) < item.want {
			filled, rErr := s.refillShortRead(item.offset+uint64(gotLen), int64(item.want)-int64(gotLen), int64(gotLen), dst)
			total += filled
			if rErr != nil {
				return total, rErr
			}
		}
	}
	return total, nil
}

func (s *readPipeState) deliverReadReply(
	rep sftpReply, want int64,
	//xops:borrowed
	dst io.Writer,
) (int64, int, error) {
	defer s.c.pool.put(rep.buf)
	if rep.err != nil {
		return 0, 0, rep.err
	}
	if isRevoked(s.revoked) {
		return 0, 0, ports.ErrHandleExpired
	}
	data, eof, pErr := parseReadReply(rep)
	if pErr != nil {
		return 0, 0, pErr
	}
	if eof || len(data) == 0 {
		return 0, 0, io.EOF
	}
	if int64(len(data)) > want {
		return 0, 0, oversizedReadDataErr(len(data), want)
	}
	written, wErr := writeChunkExact(dst, data)
	if wErr != nil {
		return written, len(data), wErr
	}
	s.reportProgress(written)
	return written, len(data), nil
}

// refillShortRead 同步补齐非 EOF 短读造成的缺失区间 [gapOff, gapOff+gapLen)，并自适应收缩后续预取步长。
func (s *readPipeState) refillShortRead(
	gapOff uint64, gapLen, firstLen int64,
	//xops:borrowed
	dst io.Writer,
) (int64, error) {
	var filled int64
	adapted := false
	for filled < gapLen {
		if isRevoked(s.revoked) {
			return filled, ports.ErrHandleExpired
		}
		want := min(gapLen-filled, max(s.curStep.Load(), 1))
		rep, err := s.c.readHandleAtPooled(s.ctx, s.handle, gapOff+uint64(filled), uint32(want))
		if err != nil {
			return filled, err
		}
		written, gotLen, dErr := s.deliverReadReply(rep, want, dst)
		filled += written
		if dErr != nil {
			return filled, dErr
		}
		// 首次补读返回非 EOF 数据，确认为真实短读上限而非文件尾；按两段较大值平滑收敛步长。
		if !adapted {
			shrinkAtomicStep(&s.curStep, max(firstLen, int64(gotLen)))
			adapted = true
		} else if int64(gotLen) < want {
			shrinkAtomicStep(&s.curStep, int64(gotLen))
		}
	}
	return filled, nil
}

func shrinkAtomicStep(curStep *atomic.Int64, target int64) {
	if target <= 0 {
		return
	}
	for {
		old := curStep.Load()
		if target >= old || curStep.CompareAndSwap(old, target) {
			return
		}
	}
}

func (c *Client) writeReadRequest(ctx context.Context, reqID uint32, handle []byte, offset uint64, length uint32) error {
	return c.writeFrameDirect(ctx, fxpRead, reqID, 16+len(handle), func(dst []byte) []byte {
		dst = appendWireBytes(dst, handle)
		dst = appendWireUint64(dst, offset)
		return appendWireUint32(dst, length)
	})
}

func (c *Client) readHandleAtPooled(ctx context.Context, handle []byte, offset uint64, length uint32) (sftpReply, error) {
	if err := c.checkOpen(ctx); err != nil {
		return sftpReply{}, err
	}
	reqID := c.nextID.Add(1)
	ch, err := c.registerPending(reqID)
	if err != nil {
		return sftpReply{}, err
	}
	if err := c.writeReadRequest(ctx, reqID, handle, offset, length); err != nil {
		c.unregisterPending(reqID)
		return sftpReply{}, err
	}
	select {
	case rep := <-ch:
		if rep.err != nil {
			c.pool.put(rep.buf)
			return sftpReply{}, rep.err
		}
		return rep, nil
	case <-c.closedCh:
		c.discardPending(reqID, ch)
		return sftpReply{}, c.closedError()
	case <-ctx.Done():
		c.discardPending(reqID, ch)
		return sftpReply{}, ctx.Err()
	}
}

func parseReadReply(rep sftpReply) ([]byte, bool, error) {
	if rep.pktType == fxpStatus {
		stErr := decodeStatus(rep.payload)
		if isSFTPStatusCode(stErr, fxEOF) {
			return nil, true, nil
		}
		if stErr != nil {
			return nil, false, stErr
		}
		return nil, false, domi18n.EF(ports.ErrCorruptData, domi18n.KeySFTPUnexpectedPacket, domi18n.Uint64("actual", uint64(rep.pktType)), domi18n.Str("expected", "SSH_FXP_DATA/STATUS"))
	}
	if rep.pktType != fxpData {
		return nil, false, domi18n.EF(ports.ErrCorruptData, domi18n.KeySFTPUnexpectedPacket, domi18n.Uint64("actual", uint64(rep.pktType)), domi18n.Str("expected", "SSH_FXP_DATA/STATUS"))
	}
	r := newWireReader(rep.payload)
	data, err := r.readBytes()
	return data, false, err
}

func oversizedReadDataErr(size int, limit int64) error {
	return domi18n.EF(ports.ErrCorruptData, domi18n.KeyCommonSizeLimit, domi18n.Str("kind", "SSH_FXP_DATA"), domi18n.Int("size", size), domi18n.Int64("limit", limit))
}

func combinePipelineErr(ctx context.Context, reapErr, sendErr, runErr error) error {
	if errors.Is(runErr, conc.ErrTaskPanicked) {
		return runErr
	}
	if errors.Is(reapErr, ports.ErrHandleExpired) || errors.Is(sendErr, ports.ErrHandleExpired) {
		return ports.ErrHandleExpired
	}
	err := cmp.Or(reapErr, sendErr, runErr)
	if err != nil && ctx != nil && ctx.Err() != nil && isTransportAbortErr(err) {
		return ctx.Err()
	}
	return err
}

func isTransportAbortErr(err error) bool {
	return errors.Is(err, ports.ErrClosed) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed)
}

func isRevoked(revoked *atomic.Bool) bool { return revoked != nil && revoked.Load() }

func isClosedCh(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}
