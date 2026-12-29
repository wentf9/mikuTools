package sftp_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"

	"github.com/wentf9/xops-cli/core/conc"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/internal/sshnet/priv"
	"github.com/wentf9/xops-cli/core/internal/sshnet/sftp"
	"github.com/wentf9/xops-cli/core/ports"
)

var _ ports.PipelinedRemoteFS = (*sftp.Client)(nil)

type pendingPktReply struct {
	pktType byte
	body    []byte
}

type pipelineServerCfg struct {
	advertiseLimits   bool
	advertisePosix    bool
	limitsRead        uint64
	limitsWrite       uint64
	coalesceExtraVer  bool
	writeBarrierN     int
	failOpenStatus    uint32
	failWriteAt       int
	failWriteStatus   uint32
	fsyncStatus       uint32
	failClose         bool
	readReorderBatch  int
	readReorderAfter  int
	readReorderOnce   bool
	readMaxChunk      int
	readOversizedAt   int
	readZeroDataAt    int
	readStatusOKAt    int
	reportedFileSize  uint64
	stallAfterWrites  int
	stallAfterReads   int
	onWriteNum        func(idx int)
	onReadNum         func(idx int)
	releaseStallCh    <-chan struct{}
	drainWhileStalled bool
	noFsyncExt        bool
}

type pipelineServer struct {
	cfg          pipelineServerCfg
	mu           sync.Mutex
	files        map[string]*memSFTPNode
	handles      map[string]*memSFTPHandle
	nextHnd      uint64
	ops          []string
	openFlags    []uint32
	readReqLens  []uint32
	writeCount   int
	readCount    int
	maxInFlightW int
	maxInFlightR int
	heldWrites   []pendingPktReply
	heldReads    []pendingPktReply
}

func newPipelineServer(cfg pipelineServerCfg) *pipelineServer {
	return &pipelineServer{
		cfg: cfg,
		files: map[string]*memSFTPNode{
			"/": {kind: ports.RemoteFileDir, perm: 0o040755},
		},
		handles: make(map[string]*memSFTPHandle),
	}
}

func (s *pipelineServer) putFile(p string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path.Clean(p)] = &memSFTPNode{
		kind: ports.RemoteFileRegular,
		perm: 0o100644,
		data: slices.Clone(data),
	}
}

func (s *pipelineServer) putSymlink(p, target string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path.Clean(p)] = &memSFTPNode{kind: ports.RemoteFileSymlink, perm: 0o120777, target: target}
}

func (s *pipelineServer) putDir(p string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path.Clean(p)] = &memSFTPNode{kind: ports.RemoteFileDir, perm: 0o040755}
}

func (s *pipelineServer) putFIFO(p string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.files[path.Clean(p)] = &memSFTPNode{kind: ports.RemoteFileOther, perm: 0o010600}
}

func (s *pipelineServer) fileData(p string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nd, ok := s.files[path.Clean(p)]
	if !ok {
		return nil, false
	}
	return slices.Clone(nd.data), true
}

func (s *pipelineServer) snapshotStats() (ops []string, openHandles int, maxW, maxR int, readLens []uint32, openFlags []uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ops), len(s.handles), s.maxInFlightW, s.maxInFlightR, slices.Clone(s.readReqLens), slices.Clone(s.openFlags)
}

func (s *pipelineServer) serve(rw io.ReadWriteCloser) {
	defer func() { _ = rw.Close() }()
	pktType, body, err := readTestPkt(rw)
	if err != nil || pktType != fxpInit || len(body) < 4 {
		return
	}
	if err := s.writeVersionPacket(rw); err != nil {
		return
	}
	for {
		pktType, body, err := readTestPkt(rw)
		if err != nil || len(body) < 4 {
			return
		}
		reqID := binary.BigEndian.Uint32(body[:4])
		replies, stall := s.handlePacket(pktType, reqID, body[4:])
		if stall {
			s.waitStall(rw)
			return
		}
		for _, rep := range replies {
			if err := writeTestPkt(rw, rep.pktType, rep.body); err != nil {
				return
			}
		}
	}
}

func (s *pipelineServer) waitStall(rw io.Reader) {
	if s.cfg.drainWhileStalled {
		_, _ = io.Copy(io.Discard, rw)
		return
	}
	if s.cfg.releaseStallCh != nil {
		<-s.cfg.releaseStallCh
	}
}

func (s *pipelineServer) writeVersionPacket(w io.Writer) error {
	var b []byte
	b = binary.BigEndian.AppendUint32(b, 3)
	if !s.cfg.noFsyncExt {
		b = appendTestStr(appendTestStr(b, "fsync@openssh.com"), "1")
	}
	if s.cfg.advertisePosix {
		b = appendTestStr(appendTestStr(b, "posix-rename@openssh.com"), "1")
	}
	if s.cfg.advertiseLimits {
		b = appendTestStr(appendTestStr(b, "limits@openssh.com"), "1")
	}
	if !s.cfg.coalesceExtraVer {
		return writeTestPkt(w, fxpVersion, b)
	}
	// 将 SSH_FXP_VERSION 与一条未知 reqID 的无关状态包合并在单次 Write 中，验证 performHandshake 与 readLoop 共享同一 bufio.Reader 不丢字节。
	var merged bytes.Buffer
	if err := writeTestPkt(&merged, fxpVersion, b); err != nil {
		return err
	}
	stType, stBody := buildStatusPkt(999999, fxOK, "ignored-coalesced")
	if err := writeTestPkt(&merged, stType, stBody); err != nil {
		return err
	}
	_, err := w.Write(merged.Bytes())
	return err
}

func (s *pipelineServer) handlePacket(pktType byte, reqID uint32, body []byte) ([]pendingPktReply, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch pktType {
	case fxpLstat:
		s.ops = append(s.ops, "lstat")
		return s.singleReply(s.doStat(reqID, body)), false
	case fxpStat:
		s.ops = append(s.ops, "stat")
		return s.singleReply(s.doStat(reqID, body)), false
	case fxpOpen:
		s.ops = append(s.ops, "open")
		return s.singleReply(s.doOpen(reqID, body)), false
	case fxpFstat:
		s.ops = append(s.ops, "fstat")
		return s.singleReply(s.doFstat(reqID, body)), false
	case fxpFsetstat:
		s.ops = append(s.ops, "fsetstat")
		return s.singleReply(buildStatusPkt(reqID, fxOK, "")), false
	case fxpRemove:
		s.ops = append(s.ops, "remove")
		return s.singleReply(s.doRemove(reqID, body)), false
	case fxpRename:
		s.ops = append(s.ops, "rename")
		return s.singleReply(s.doRename(reqID, body, false)), false
	case fxpWrite:
		s.ops = append(s.ops, "write")
		return s.doWrite(reqID, body)
	case fxpRead:
		s.ops = append(s.ops, "read")
		return s.doRead(reqID, body)
	case fxpExtended:
		return s.singleReply(s.doExtended(reqID, body)), false
	case fxpClose:
		s.ops = append(s.ops, "close")
		out := s.flushHeldLocked()
		repType, repBody := s.doClose(reqID, body)
		out = append(out, pendingPktReply{pktType: repType, body: repBody})
		return out, false
	default:
		return s.singleReply(buildStatusPkt(reqID, fxUnsupported, "unsupported")), false
	}
}

func (s *pipelineServer) singleReply(t byte, b []byte) []pendingPktReply {
	out := s.flushHeldLocked()
	return append(out, pendingPktReply{pktType: t, body: b})
}

func (s *pipelineServer) flushHeldLocked() []pendingPktReply {
	var out []pendingPktReply
	if len(s.heldWrites) > 0 {
		out = append(out, s.heldWrites...)
		s.heldWrites = nil
	}
	if len(s.heldReads) > 0 {
		slices.Reverse(s.heldReads)
		out = append(out, s.heldReads...)
		s.heldReads = nil
	}
	return out
}

func (s *pipelineServer) doStat(reqID uint32, body []byte) (byte, []byte) {
	p, _, ok := readTestStr(body)
	if !ok {
		return buildStatusPkt(reqID, fxFailure, "bad path")
	}
	nd := s.files[path.Clean(p)]
	if nd == nil {
		return buildStatusPkt(reqID, fxNoSuchFile, "missing")
	}
	return fxpAttrs, append(binary.BigEndian.AppendUint32(nil, reqID), s.encodeAttrsLocked(nd)...)
}

func (s *pipelineServer) encodeAttrsLocked(nd *memSFTPNode) []byte {
	sz := uint64(len(nd.data))
	if nd.kind == ports.RemoteFileRegular && s.cfg.reportedFileSize > 0 {
		sz = s.cfg.reportedFileSize
	}
	var out []byte
	out = binary.BigEndian.AppendUint32(out, 0x01|0x04)
	out = binary.BigEndian.AppendUint64(out, sz)
	out = binary.BigEndian.AppendUint32(out, nd.perm)
	return out
}

func (s *pipelineServer) doRemove(reqID uint32, body []byte) (byte, []byte) {
	p, _, ok := readTestStr(body)
	if !ok {
		return buildStatusPkt(reqID, fxFailure, "bad path")
	}
	clean := path.Clean(p)
	if _, exists := s.files[clean]; !exists {
		return buildStatusPkt(reqID, fxNoSuchFile, "missing")
	}
	delete(s.files, clean)
	return buildStatusPkt(reqID, fxOK, "")
}

func (s *pipelineServer) doRename(reqID uint32, body []byte, allowOverwrite bool) (byte, []byte) {
	oldP, rest, ok1 := readTestStr(body)
	newP, _, ok2 := readTestStr(rest)
	if !ok1 || !ok2 {
		return buildStatusPkt(reqID, fxFailure, "bad rename")
	}
	oldC, newC := path.Clean(oldP), path.Clean(newP)
	src, exists := s.files[oldC]
	if !exists {
		return buildStatusPkt(reqID, fxNoSuchFile, "missing")
	}
	if !allowOverwrite && s.files[newC] != nil {
		return buildStatusPkt(reqID, fxFailure, "exists")
	}
	delete(s.files, oldC)
	s.files[newC] = src
	return buildStatusPkt(reqID, fxOK, "")
}

func (s *pipelineServer) doOpen(reqID uint32, body []byte) (byte, []byte) {
	p, rest, ok := readTestStr(body)
	if !ok || len(rest) < 8 {
		return buildStatusPkt(reqID, fxFailure, "bad open")
	}
	pflags := binary.BigEndian.Uint32(rest[:4])
	s.openFlags = append(s.openFlags, pflags)
	if s.cfg.failOpenStatus != 0 {
		return buildStatusPkt(reqID, s.cfg.failOpenStatus, "injected open failure")
	}
	clean := path.Clean(p)
	nd := s.files[clean]
	if nd != nil && pflags&fxfCreat != 0 && pflags&fxfExcl != 0 {
		return buildStatusPkt(reqID, fxFailure, "already exists")
	}
	if nd == nil {
		if pflags&fxfCreat == 0 {
			return buildStatusPkt(reqID, fxNoSuchFile, "not found")
		}
		nd = &memSFTPNode{kind: ports.RemoteFileRegular, perm: 0o100600}
		s.files[clean] = nd
	}
	if nd.kind == ports.RemoteFileDir {
		return buildStatusPkt(reqID, fxFailure, "is dir")
	}
	s.nextHnd++
	hid := "ph" + strconv.FormatUint(s.nextHnd, 10)
	s.handles[hid] = &memSFTPHandle{path: clean, node: nd, writable: pflags&fxfWrite != 0}
	return fxpHandle, appendTestStr(binary.BigEndian.AppendUint32(nil, reqID), hid)
}

func (s *pipelineServer) doFstat(reqID uint32, body []byte) (byte, []byte) {
	hid, _, ok := readTestStr(body)
	if !ok {
		return buildStatusPkt(reqID, fxFailure, "bad handle")
	}
	h := s.handles[hid]
	if h == nil || h.node == nil {
		return buildStatusPkt(reqID, fxFailure, "unknown handle")
	}
	return fxpAttrs, append(binary.BigEndian.AppendUint32(nil, reqID), s.encodeAttrsLocked(h.node)...)
}

func (s *pipelineServer) doWrite(reqID uint32, body []byte) ([]pendingPktReply, bool) {
	hid, rest, ok := readTestStr(body)
	if !ok || len(rest) < 12 {
		return s.singleReply(buildStatusPkt(reqID, fxFailure, "bad write")), false
	}
	h := s.handles[hid]
	if h == nil || !h.writable {
		return s.singleReply(buildStatusPkt(reqID, fxPermDenied, "not writable")), false
	}
	off := binary.BigEndian.Uint64(rest[:8])
	data, _, ok := readTestBytes(rest[8:])
	if !ok {
		return s.singleReply(buildStatusPkt(reqID, fxFailure, "bad data")), false
	}
	s.writeCount++
	idx := s.writeCount
	if s.cfg.onWriteNum != nil {
		s.cfg.onWriteNum(idx)
	}
	if s.cfg.stallAfterWrites > 0 && idx >= s.cfg.stallAfterWrites {
		return nil, true
	}
	rep := s.applyWriteLocked(reqID, h.node, off, data, idx)
	if s.cfg.writeBarrierN > 1 && s.maxInFlightW < s.cfg.writeBarrierN {
		s.heldWrites = append(s.heldWrites, rep)
		if len(s.heldWrites) > s.maxInFlightW {
			s.maxInFlightW = len(s.heldWrites)
		}
		if len(s.heldWrites) < s.cfg.writeBarrierN {
			return nil, false
		}
		out := s.heldWrites
		s.heldWrites = nil
		return out, false
	}
	return []pendingPktReply{rep}, false
}

func (s *pipelineServer) applyWriteLocked(reqID uint32, nd *memSFTPNode, off uint64, data []byte, idx int) pendingPktReply {
	if s.cfg.failWriteAt > 0 && idx == s.cfg.failWriteAt {
		code := s.cfg.failWriteStatus
		if code == 0 {
			code = fxFailure
		}
		rt, rb := buildStatusPkt(reqID, code, "injected ENOSPC")
		return pendingPktReply{pktType: rt, body: rb}
	}
	need := int(off) + len(data)
	if need > len(nd.data) {
		grown := make([]byte, need)
		copy(grown, nd.data)
		nd.data = grown
	}
	copy(nd.data[off:], data)
	rt, rb := buildStatusPkt(reqID, fxOK, "")
	return pendingPktReply{pktType: rt, body: rb}
}

func (s *pipelineServer) doRead(reqID uint32, body []byte) ([]pendingPktReply, bool) {
	hid, rest, ok := readTestStr(body)
	if !ok || len(rest) < 12 {
		return s.singleReply(buildStatusPkt(reqID, fxFailure, "bad read")), false
	}
	h := s.handles[hid]
	if h == nil || h.node == nil {
		return s.singleReply(buildStatusPkt(reqID, fxFailure, "bad handle")), false
	}
	off := binary.BigEndian.Uint64(rest[:8])
	want := binary.BigEndian.Uint32(rest[8:12])
	s.readReqLens = append(s.readReqLens, want)
	s.readCount++
	idx := s.readCount
	if s.cfg.onReadNum != nil {
		s.cfg.onReadNum(idx)
	}
	if s.cfg.stallAfterReads > 0 && idx >= s.cfg.stallAfterReads {
		return nil, true
	}
	rep := s.buildReadReplyLocked(reqID, h.node.data, off, want, idx)
	shouldReorder := s.cfg.readReorderBatch > 1 && idx > s.cfg.readReorderAfter && (!s.cfg.readReorderOnce || s.maxInFlightR < s.cfg.readReorderBatch)
	if shouldReorder {
		s.heldReads = append(s.heldReads, rep)
		if len(s.heldReads) > s.maxInFlightR {
			s.maxInFlightR = len(s.heldReads)
		}
		if len(s.heldReads) < s.cfg.readReorderBatch {
			return nil, false
		}
		slices.Reverse(s.heldReads)
		out := s.heldReads
		s.heldReads = nil
		return out, false
	}
	return []pendingPktReply{rep}, false
}

func (s *pipelineServer) buildReadReplyLocked(reqID uint32, data []byte, off uint64, want uint32, idx int) pendingPktReply {
	if s.cfg.readStatusOKAt > 0 && idx == s.cfg.readStatusOKAt {
		rt, rb := buildStatusPkt(reqID, fxOK, "bad-ok-for-read")
		return pendingPktReply{pktType: rt, body: rb}
	}
	if s.cfg.readZeroDataAt > 0 && idx == s.cfg.readZeroDataAt {
		out := appendTestBytes(binary.BigEndian.AppendUint32(nil, reqID), nil)
		return pendingPktReply{pktType: fxpData, body: out}
	}
	if s.cfg.readOversizedAt > 0 && idx == s.cfg.readOversizedAt {
		oversized := bytes.Repeat([]byte("X"), int(want)+7)
		out := appendTestBytes(binary.BigEndian.AppendUint32(nil, reqID), oversized)
		return pendingPktReply{pktType: fxpData, body: out}
	}
	if off >= uint64(len(data)) {
		rt, rb := buildStatusPkt(reqID, fxEOF, "eof")
		return pendingPktReply{pktType: rt, body: rb}
	}
	end := min(off+uint64(want), uint64(len(data)))
	chunk := data[off:end]
	if s.cfg.readMaxChunk > 0 && len(chunk) > s.cfg.readMaxChunk {
		chunk = chunk[:s.cfg.readMaxChunk]
	}
	out := appendTestBytes(binary.BigEndian.AppendUint32(nil, reqID), chunk)
	return pendingPktReply{pktType: fxpData, body: out}
}

func (s *pipelineServer) doExtended(reqID uint32, body []byte) (byte, []byte) {
	extName, rest, _ := readTestStr(body)
	s.ops = append(s.ops, "ext:"+extName)
	switch extName {
	case "posix-rename@openssh.com":
		return s.doRename(reqID, rest, true)
	case "fsync@openssh.com":
		if s.cfg.fsyncStatus != 0 {
			return buildStatusPkt(reqID, s.cfg.fsyncStatus, "injected fsync err")
		}
		return buildStatusPkt(reqID, fxOK, "")
	case "limits@openssh.com":
		rd := s.cfg.limitsRead
		if rd == 0 {
			rd = 64 * 1024
		}
		wr := s.cfg.limitsWrite
		if wr == 0 {
			wr = 64 * 1024
		}
		out := binary.BigEndian.AppendUint32(nil, reqID)
		out = binary.BigEndian.AppendUint64(out, 256*1024)
		out = binary.BigEndian.AppendUint64(out, rd)
		out = binary.BigEndian.AppendUint64(out, wr)
		out = binary.BigEndian.AppendUint64(out, 1024)
		return fxpExtendedReply, out
	default:
		return buildStatusPkt(reqID, fxUnsupported, "unknown ext")
	}
}

func (s *pipelineServer) doClose(reqID uint32, body []byte) (byte, []byte) {
	hid, _, ok := readTestStr(body)
	if !ok {
		return buildStatusPkt(reqID, fxFailure, "bad handle")
	}
	delete(s.handles, hid)
	if s.cfg.failClose {
		return buildStatusPkt(reqID, fxFailure, "close flush failed")
	}
	return buildStatusPkt(reqID, fxOK, "")
}

func openPipelineClient(t *testing.T, srv *pipelineServer, cfg sftp.Config) *sftp.Client {
	t.Helper()
	cR, sW := io.Pipe()
	sR, cW := io.Pipe()
	clientRW := &pipePairRWC{r: cR, w: cW}
	serverRW := &pipePairRWC{r: sR, w: sW}
	n, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	if err := n.Go(func(context.Context) error {
		srv.serve(serverRW)
		return nil
	}); err != nil {
		_ = n.Close()
		t.Fatalf("Nursery.Go: %v", err)
	}
	cli, err := sftp.OpenStream(context.Background(), clientRW, cfg)
	if err != nil {
		_ = clientRW.Close()
		_ = n.Close()
		t.Fatalf("OpenStream: %v", err)
	}
	t.Cleanup(func() {
		_ = cli.Close()
		_ = n.Close()
	})
	return cli
}

type failingWriter struct {
	limit int
	wrote int
	err   error
}

func (w *failingWriter) Write(p []byte) (int, error) {
	if w.wrote >= w.limit {
		return 0, w.err
	}
	rem := w.limit - w.wrote
	if len(p) <= rem {
		w.wrote += len(p)
		return len(p), nil
	}
	w.wrote += rem
	return rem, w.err
}

func TestSFTP_HandshakeReadsThroughBufioReader_CoalescedStream(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("coalesced_version_and_extra_frame", func(t *testing.T) {
		srv := newPipelineServer(pipelineServerCfg{coalesceExtraVer: true})
		srv.putFile("/hello.txt", []byte("coalesced-ok"))
		cli := openPipelineClient(t, srv, sftp.Config{})

		st, err := cli.Stat(context.Background(), mustParseRemotePath(t, "/hello.txt"))
		if err != nil || st.Size() != int64(len("coalesced-ok")) {
			t.Fatalf("Stat after coalesced handshake = (%+v, %v)", st, err)
		}
		if sftp.PendingCountForTest(cli) != 0 {
			t.Fatalf("pending leak: %d", sftp.PendingCountForTest(cli))
		}
	})
}

func TestSFTP_StreamUploadRange_PipelineConcurrencyAndSingleFsyncClose(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("exclusive_create_skips_lstat_and_pipelines", testUploadExclusivePipelines)
	t.Run("exclusive_create_rejects_existing_with_ErrAlreadyExists", testUploadExclusiveRejectsExisting)
	t.Run("exclusive_create_preserves_non_exists_open_failure", testUploadExclusivePreservesOpenFailure)
	t.Run("non_exclusive_resumes_at_offset_and_rejects_dir_symlink", testUploadNonExclusiveAndTypes)
}

func testUploadExclusivePipelines(t *testing.T) {
	ctx := context.Background()
	srv := newPipelineServer(pipelineServerCfg{writeBarrierN: 4})
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	payload := makePatternBytes(4096*6 + 321)
	var progressSum, progressCalls atomic.Int64
	var activeProgress atomic.Bool
	err := cli.StreamUploadRange(ctx, mustParseRemotePath(t, "/stage.part"), 0, bytes.NewReader(payload), int64(len(payload)), ports.StreamTransferOptions{
		MaxInFlight:     8,
		ExclusiveCreate: true,
		OnProgress: func(d int64) {
			if d <= 0 || !activeProgress.CompareAndSwap(false, true) {
				t.Errorf("invalid or concurrent OnProgress delta=%d", d)
			}
			progressSum.Add(d)
			progressCalls.Add(1)
			activeProgress.Store(false)
		},
	})
	if err != nil {
		t.Fatalf("StreamUploadRange: %v", err)
	}
	if progressSum.Load() != int64(len(payload)) || progressCalls.Load() != 7 {
		t.Fatalf("progress = (%d bytes, %d calls), want (%d, 7)", progressSum.Load(), progressCalls.Load(), len(payload))
	}
	got, ok := srv.fileData("/stage.part")
	if !ok || !bytes.Equal(got, payload) {
		t.Fatalf("uploaded bytes mismatch: ok=%v len=%d want=%d", ok, len(got), len(payload))
	}
	ops, openH, maxW, _, _, openFlags := srv.snapshotStats()
	if maxW < 4 || openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("stats: maxW=%d openH=%d pending=%d", maxW, openH, sftp.PendingCountForTest(cli))
	}
	wantOps := []string{"open", "fstat", "write", "write", "write", "write", "write", "write", "write", "ext:fsync@openssh.com", "close"}
	if !slices.Equal(ops, wantOps) || len(openFlags) != 1 || openFlags[0] != (fxfWrite|fxfCreat|fxfExcl) {
		t.Fatalf("ops=%v flags=%#x", ops, openFlags)
	}
}

func testUploadExclusiveRejectsExisting(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{})
	srv.putFile("/exists.part", []byte("old"))
	cli := openPipelineClient(t, srv, sftp.Config{})

	err := cli.StreamUploadRange(context.Background(), mustParseRemotePath(t, "/exists.part"), 0, strings.NewReader("new"), 3, ports.StreamTransferOptions{ExclusiveCreate: true})
	if !errors.Is(err, ports.ErrAlreadyExists) {
		t.Fatalf("ExclusiveCreate on existing file = %v, want ErrAlreadyExists", err)
	}
	if !cli.IsAlive() || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("client state after ErrAlreadyExists: alive=%v pending=%d", cli.IsAlive(), sftp.PendingCountForTest(cli))
	}
}

func testUploadExclusivePreservesOpenFailure(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{failOpenStatus: fxFailure})
	cli := openPipelineClient(t, srv, sftp.Config{})

	err := cli.StreamUploadRange(context.Background(), mustParseRemotePath(t, "/missing.part"), 0, strings.NewReader("x"), 1, ports.StreamTransferOptions{ExclusiveCreate: true})
	if err == nil || errors.Is(err, ports.ErrAlreadyExists) {
		t.Fatalf("FX_FAILURE on missing file must not map to ErrAlreadyExists, got %v", err)
	}
}

func testUploadNonExclusiveAndTypes(t *testing.T) {
	ctx := context.Background()
	srv := newPipelineServer(pipelineServerCfg{})
	srv.putFile("/resume.part", []byte("HEADER"))
	srv.putDir("/adir")
	srv.putSymlink("/alink", "/resume.part")
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	if err := cli.StreamUploadRange(ctx, mustParseRemotePath(t, "/resume.part"), 6, strings.NewReader("-TAIL"), 5, ports.StreamTransferOptions{}); err != nil {
		t.Fatalf("resume upload: %v", err)
	}
	got, _ := srv.fileData("/resume.part")
	if string(got) != "HEADER-TAIL" {
		t.Fatalf("resumed content = %q, want %q", got, "HEADER-TAIL")
	}
	if err := cli.StreamUploadRange(ctx, mustParseRemotePath(t, "/adir"), 0, strings.NewReader("x"), 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrRemoteIsDir) {
		t.Fatalf("dir upload = %v, want ErrRemoteIsDir", err)
	}
	if err := cli.StreamUploadRange(ctx, mustParseRemotePath(t, "/alink"), 0, strings.NewReader("x"), 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrSymlinkRejected) {
		t.Fatalf("symlink upload = %v, want ErrSymlinkRejected", err)
	}
}

func TestSFTP_StreamUploadRange_FaultIsolation_And_EdgeCases(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("server_ENOSPC_keeps_session_alive_and_zero_pending_leak", testUploadServerFaultIsolation)
	t.Run("reaper_onprogress_panic_never_deadlocks", testUploadReaperOnProgressPanic)
	t.Run("premature_eof_mid_chunk_and_boundary", testUploadPrematureEOF)
	t.Run("zero_length_creates_verifies_fsyncs_closes_without_write", testUploadZeroLength)
	t.Run("fsync_and_close_errors_and_arg_guards", testUploadFsyncCloseAndGuards)
}

func testUploadServerFaultIsolation(t *testing.T) {
	ctx := context.Background()
	srv := newPipelineServer(pipelineServerCfg{failWriteAt: 3, failWriteStatus: fxFailure})
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	payload := makePatternBytes(4096 * 12)
	err := cli.StreamUploadRange(ctx, mustParseRemotePath(t, "/enospc.part"), 0, bytes.NewReader(payload), int64(len(payload)), ports.StreamTransferOptions{
		MaxInFlight:     6,
		ExclusiveCreate: true,
	})
	if err == nil || errors.Is(err, context.Canceled) {
		t.Fatalf("expected server FX_FAILURE error, got %v", err)
	}
	if !cli.IsAlive() || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("session must stay alive with 0 pending: alive=%v pending=%d", cli.IsAlive(), sftp.PendingCountForTest(cli))
	}
	_, openH, _, _, _, _ := srv.snapshotStats()
	if openH != 0 {
		t.Fatalf("remote handle leaked after error: openHandles=%d", openH)
	}
	if _, sErr := cli.Stat(ctx, mustParseRemotePath(t, "/enospc.part")); sErr != nil {
		t.Fatalf("subsequent Stat on live session failed: %v", sErr)
	}
}

func testUploadReaperOnProgressPanic(t *testing.T) {
	for _, tc := range []struct {
		name        string
		maxInFlight int
		panicAt     int64
	}{
		{"max_in_flight_1", 1, 1},
		{"max_in_flight_4", 4, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newPipelineServer(pipelineServerCfg{})
			cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

			var calls atomic.Int64
			payload := makePatternBytes(4096 * 12)
			err := cli.StreamUploadRange(
				context.Background(), mustParseRemotePath(t, "/panic.part"), 0,
				bytes.NewReader(payload), int64(len(payload)),
				ports.StreamTransferOptions{
					MaxInFlight: tc.maxInFlight,
					OnProgress: func(int64) {
						if calls.Add(1) == tc.panicAt {
							panic("boom-progress")
						}
					},
				},
			)
			if !errors.Is(err, conc.ErrTaskPanicked) {
				t.Fatalf("reaper panic = %v, want conc.ErrTaskPanicked", err)
			}
			if pending := sftp.PendingCountForTest(cli); pending != 0 {
				t.Fatalf("pending leak after reaper panic: %d", pending)
			}
		})
	}
}

func testUploadPrematureEOF(t *testing.T) {
	ctx := context.Background()
	srv := newPipelineServer(pipelineServerCfg{})
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	err1 := cli.StreamUploadRange(ctx, mustParseRemotePath(t, "/short1.part"), 0, bytes.NewReader(makePatternBytes(5000)), 8192, ports.StreamTransferOptions{})
	if !errors.Is(err1, io.ErrUnexpectedEOF) {
		t.Fatalf("mid-chunk premature EOF = %v, want io.ErrUnexpectedEOF", err1)
	}
	err2 := cli.StreamUploadRange(ctx, mustParseRemotePath(t, "/short2.part"), 0, bytes.NewReader(makePatternBytes(4096)), 8192, ports.StreamTransferOptions{})
	if !errors.Is(err2, io.ErrUnexpectedEOF) {
		t.Fatalf("boundary premature EOF = %v, want io.ErrUnexpectedEOF", err2)
	}
	if !cli.IsAlive() || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("after premature EOF: alive=%v pending=%d", cli.IsAlive(), sftp.PendingCountForTest(cli))
	}
}

func testUploadZeroLength(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{})
	cli := openPipelineClient(t, srv, sftp.Config{})
	progCalled := false
	err := cli.StreamUploadRange(context.Background(), mustParseRemotePath(t, "/empty.part"), 0, bytes.NewReader(nil), 0, ports.StreamTransferOptions{
		ExclusiveCreate: true,
		OnProgress:      func(int64) { progCalled = true },
	})
	if err != nil || progCalled {
		t.Fatalf("zero-length StreamUploadRange = (%v, prog=%v)", err, progCalled)
	}
	ops, openH, _, _, _, _ := srv.snapshotStats()
	wantOps := []string{"open", "fstat", "ext:fsync@openssh.com", "close"}
	if !slices.Equal(ops, wantOps) || openH != 0 {
		t.Fatalf("zero-length ops=%v openH=%d, want %v / 0", ops, openH, wantOps)
	}
}

func testUploadFsyncCloseAndGuards(t *testing.T) {
	ctx := context.Background()
	cliClose := openPipelineClient(t, newPipelineServer(pipelineServerCfg{failClose: true}), sftp.Config{})
	if err := cliClose.StreamUploadRange(ctx, mustParseRemotePath(t, "/c.part"), 0, strings.NewReader("ok"), 2, ports.StreamTransferOptions{}); err == nil {
		t.Fatal("expected fail-closed CLOSE error")
	}

	cliFsyncFail := openPipelineClient(t, newPipelineServer(pipelineServerCfg{fsyncStatus: fxFailure}), sftp.Config{})
	if err := cliFsyncFail.StreamUploadRange(ctx, mustParseRemotePath(t, "/ff.part"), 0, strings.NewReader("ok"), 2, ports.StreamTransferOptions{}); err == nil {
		t.Fatal("expected fail-closed fsync FX_FAILURE error")
	}

	cliFsyncUnsup := openPipelineClient(t, newPipelineServer(pipelineServerCfg{fsyncStatus: fxUnsupported}), sftp.Config{})
	if err := cliFsyncUnsup.StreamUploadRange(ctx, mustParseRemotePath(t, "/u.part"), 0, strings.NewReader("ok"), 2, ports.StreamTransferOptions{}); err != nil {
		t.Fatalf("fsync FX_OP_UNSUPPORTED should be tolerated, got %v", err)
	}
	assertUploadArgGuards(t, cliFsyncUnsup)
}

func assertUploadArgGuards(t *testing.T, cli *sftp.Client) {
	t.Helper()
	ctx := context.Background()
	p := mustParseRemotePath(t, "/guard.part")
	var nilCtx context.Context
	if err := cli.StreamUploadRange(nilCtx, p, 0, strings.NewReader("a"), 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrNilContext) {
		t.Fatalf("nil ctx = %v, want ErrNilContext", err)
	}
	var invalidPath pathalg.RemotePath
	if err := cli.StreamUploadRange(ctx, invalidPath, 0, strings.NewReader("a"), 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("invalid path = %v, want ErrInvalidArgument", err)
	}
	if err := cli.StreamUploadRange(ctx, p, -1, strings.NewReader("a"), 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("neg offset = %v, want ErrInvalidArgument", err)
	}
	if err := cli.StreamUploadRange(ctx, p, 0, strings.NewReader("a"), -1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("neg length = %v, want ErrInvalidArgument", err)
	}
	if err := cli.StreamUploadRange(ctx, p, math.MaxInt64-5, strings.NewReader("a"), 10, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("overflow offset+length = %v, want ErrInvalidArgument", err)
	}
	if err := cli.StreamUploadRange(ctx, p, 0, nil, 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("nil reader = %v, want ErrInvalidArgument", err)
	}
	if err := cli.StreamUploadRange(ctx, mustParseRemotePath(t, "/"), 0, strings.NewReader("a"), 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrRemoteIsDir) {
		t.Fatalf("root path = %v, want ErrRemoteIsDir", err)
	}
	_ = cli.Close()
	if err := cli.StreamUploadRange(ctx, p, 0, strings.NewReader("a"), 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrClosed) {
		t.Fatalf("closed client upload = %v, want ErrClosed", err)
	}
}

func TestSFTP_StreamDownloadRange_OutOfOrder_ShortReadRefill_And_Boundaries(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("out_of_order_replies_delivered_in_order", testDownloadOutOfOrder)
	t.Run("short_read_seamless_refill_and_adaptive_step_shrink", testDownloadShortReadRefill)
	t.Run("early_eof_and_short_read_hitting_eof_mid_gap", testDownloadEarlyEOF)
	t.Run("max_int64_length_keeps_full_pipeline_window", testDownloadMaxInt64NoWindowCollapse)
	t.Run("oversized_data_and_protocol_violations_fail_closed", testDownloadProtocolViolations)
	t.Run("dst_write_error_keeps_session_alive_and_zero_pending", testDownloadDstWriteError)
	t.Run("zero_length_non_regular_and_arg_guards", testDownloadZeroLengthAndGuards)
}

func testDownloadOutOfOrder(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{readReorderBatch: 4})
	// 7*4096 + 123 = 8 个请求（2 个完整乱序批次，含末包不足整块边界）
	payload := makePatternBytes(4096*7 + 123)
	srv.putFile("/big.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	var dst bytes.Buffer
	var progressSum int64
	n, err := cli.StreamDownloadRange(context.Background(), mustParseRemotePath(t, "/big.bin"), 0, &dst, int64(len(payload)), ports.StreamTransferOptions{
		MaxInFlight: 8,
		OnProgress:  func(d int64) { progressSum += d },
	})
	if err != nil || n != int64(len(payload)) || progressSum != n || !bytes.Equal(dst.Bytes(), payload) {
		t.Fatalf("download mismatch: err=%v n=%d prog=%d len=%d want=%d", err, n, progressSum, dst.Len(), len(payload))
	}
	_, openH, _, maxR, _, _ := srv.snapshotStats()
	if maxR < 4 || openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("stats: maxR=%d openH=%d pending=%d", maxR, openH, sftp.PendingCountForTest(cli))
	}
}

func testDownloadShortReadRefill(t *testing.T) {
	const serverCap = 5 * 1024
	srv := newPipelineServer(pipelineServerCfg{readMaxChunk: serverCap})
	payload := makePatternBytes(32*1024*6 + 777)
	srv.putFile("/capped.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 32 * 1024})

	var dst bytes.Buffer
	var progressSum int64
	n, err := cli.StreamDownloadRange(context.Background(), mustParseRemotePath(t, "/capped.bin"), 0, &dst, int64(len(payload)), ports.StreamTransferOptions{
		MaxInFlight: 2,
		OnProgress:  func(d int64) { progressSum += d },
	})
	if err != nil || n != int64(len(payload)) || progressSum != n || !bytes.Equal(dst.Bytes(), payload) {
		t.Fatalf("short-read mismatch: err=%v n=%d prog=%d want=%d", err, n, progressSum, len(payload))
	}
	_, openH, _, _, readLens, _ := srv.snapshotStats()
	if openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("leak: openHandles=%d pending=%d", openH, sftp.PendingCountForTest(cli))
	}
	if !slices.Contains(readLens[2:], uint32(serverCap)) {
		t.Fatalf("expected adaptive Sender step shrink to %d, got readReqLens=%v", serverCap, readLens)
	}
}

func testDownloadEarlyEOF(t *testing.T) {
	ctx := context.Background()
	srv := newPipelineServer(pipelineServerCfg{readMaxChunk: 3000})
	payload := makePatternBytes(7500)
	srv.putFile("/short.bin", payload)
	srv.putFile("/zero.bin", nil)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 8192})

	var dst bytes.Buffer
	n, err := cli.StreamDownloadRange(ctx, mustParseRemotePath(t, "/short.bin"), 0, &dst, 128*1024, ports.StreamTransferOptions{MaxInFlight: 8})
	if !errors.Is(err, io.EOF) || n != int64(len(payload)) || !bytes.Equal(dst.Bytes(), payload) {
		t.Fatalf("early EOF = (%d, %v, equal=%v)", n, err, bytes.Equal(dst.Bytes(), payload))
	}
	if !cli.IsAlive() || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("after early EOF: alive=%v pending=%d", cli.IsAlive(), sftp.PendingCountForTest(cli))
	}

	dst.Reset()
	n, err = cli.StreamDownloadRange(ctx, mustParseRemotePath(t, "/zero.bin"), 0, &dst, 4096, ports.StreamTransferOptions{})
	if !errors.Is(err, io.EOF) || n != 0 {
		t.Fatalf("empty file download = (%d, %v), want (0, io.EOF)", n, err)
	}
}

func testDownloadMaxInt64NoWindowCollapse(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{readReorderBatch: 4})
	payload := makePatternBytes(4096 * 4)
	srv.putFile("/maxint.bin", payload)
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	var dst bytes.Buffer
	n, err := cli.StreamDownloadRange(context.Background(), mustParseRemotePath(t, "/maxint.bin"), 0, &dst, math.MaxInt64, ports.StreamTransferOptions{MaxInFlight: 8})
	if !errors.Is(err, io.EOF) || n != int64(len(payload)) || !bytes.Equal(dst.Bytes(), payload) {
		t.Fatalf("maxInt64 download = (%d, %v, equal=%v)", n, err, bytes.Equal(dst.Bytes(), payload))
	}
	_, openH, _, maxR, _, _ := srv.snapshotStats()
	if maxR < 4 || openH != 0 || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("maxInt64 window collapsed or leaked: maxR=%d openH=%d pending=%d", maxR, openH, sftp.PendingCountForTest(cli))
	}
}

func testDownloadProtocolViolations(t *testing.T) {
	ctx := context.Background()
	var dst bytes.Buffer

	srvOver := newPipelineServer(pipelineServerCfg{readOversizedAt: 2})
	srvOver.putFile("/over.bin", makePatternBytes(32*1024))
	cliOver := openPipelineClient(t, srvOver, sftp.Config{MaxPacketSize: 4096})
	if _, err := cliOver.StreamDownloadRange(ctx, mustParseRemotePath(t, "/over.bin"), 0, &dst, 32*1024, ports.StreamTransferOptions{MaxInFlight: 4}); !errors.Is(err, ports.ErrCorruptData) {
		t.Fatalf("oversized SSH_FXP_DATA = %v, want ErrCorruptData", err)
	}
	if !cliOver.IsAlive() || sftp.PendingCountForTest(cliOver) != 0 {
		t.Fatalf("after oversized data: alive=%v pending=%d", cliOver.IsAlive(), sftp.PendingCountForTest(cliOver))
	}

	srvBadOK := newPipelineServer(pipelineServerCfg{readStatusOKAt: 1})
	srvBadOK.putFile("/ok.bin", makePatternBytes(4096))
	cliBadOK := openPipelineClient(t, srvBadOK, sftp.Config{MaxPacketSize: 4096})
	if _, err := cliBadOK.StreamDownloadRange(ctx, mustParseRemotePath(t, "/ok.bin"), 0, &dst, 4096, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrCorruptData) {
		t.Fatalf("STATUS(FX_OK) for READ = %v, want ErrCorruptData", err)
	}

	srvZero := newPipelineServer(pipelineServerCfg{readZeroDataAt: 2})
	srvZero.putFile("/zdata.bin", makePatternBytes(16*1024))
	cliZero := openPipelineClient(t, srvZero, sftp.Config{MaxPacketSize: 4096})
	dst.Reset()
	n, err := cliZero.StreamDownloadRange(ctx, mustParseRemotePath(t, "/zdata.bin"), 0, &dst, 16*1024, ports.StreamTransferOptions{MaxInFlight: 4})
	if !errors.Is(err, io.EOF) || n != 4096 || sftp.PendingCountForTest(cliZero) != 0 {
		t.Fatalf("zero-len DATA = (%d, %v, pending=%d)", n, err, sftp.PendingCountForTest(cliZero))
	}
}

func testDownloadDstWriteError(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{})
	srv.putFile("/werr.bin", makePatternBytes(4096*10))
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	wantErr := io.ErrShortWrite
	fw := &failingWriter{limit: 5000, err: wantErr}
	n, err := cli.StreamDownloadRange(context.Background(), mustParseRemotePath(t, "/werr.bin"), 0, fw, 4096*10, ports.StreamTransferOptions{MaxInFlight: 6})
	if !errors.Is(err, wantErr) || n != 5000 {
		t.Fatalf("dst write error = (%d, %v), want (5000, %v)", n, err, wantErr)
	}
	if !cli.IsAlive() || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("after dst error: alive=%v pending=%d", cli.IsAlive(), sftp.PendingCountForTest(cli))
	}
}

func testDownloadZeroLengthAndGuards(t *testing.T) {
	ctx := context.Background()
	srv := newPipelineServer(pipelineServerCfg{})
	srv.putFile("/ok.bin", []byte("abcdef"))
	srv.putDir("/adir")
	srv.putFIFO("/afifo")
	cli := openPipelineClient(t, srv, sftp.Config{})

	var dst bytes.Buffer
	prog := false
	n, err := cli.StreamDownloadRange(ctx, mustParseRemotePath(t, "/ok.bin"), 2, &dst, 0, ports.StreamTransferOptions{
		OnProgress: func(int64) { prog = true },
	})
	if err != nil || n != 0 || prog {
		t.Fatalf("zero-length download = (%d, %v, prog=%v)", n, err, prog)
	}
	if _, err := cli.StreamDownloadRange(ctx, mustParseRemotePath(t, "/adir"), 0, &dst, 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrRemoteIsDir) {
		t.Fatalf("dir download = %v, want ErrRemoteIsDir", err)
	}
	if _, err := cli.StreamDownloadRange(ctx, mustParseRemotePath(t, "/afifo"), 0, &dst, 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrNotRegularFile) {
		t.Fatalf("fifo download = %v, want ErrNotRegularFile", err)
	}
	assertDownloadArgGuards(t, cli)
}

func assertDownloadArgGuards(t *testing.T, cli *sftp.Client) {
	t.Helper()
	ctx := context.Background()
	p := mustParseRemotePath(t, "/ok.bin")
	var dst bytes.Buffer
	var nilCtx context.Context
	if _, err := cli.StreamDownloadRange(nilCtx, p, 0, &dst, 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrNilContext) {
		t.Fatalf("nil ctx = %v, want ErrNilContext", err)
	}
	var invalidPath pathalg.RemotePath
	if _, err := cli.StreamDownloadRange(ctx, invalidPath, 0, &dst, 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("invalid path = %v, want ErrInvalidArgument", err)
	}
	if _, err := cli.StreamDownloadRange(ctx, p, -1, &dst, 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("neg offset = %v, want ErrInvalidArgument", err)
	}
	if _, err := cli.StreamDownloadRange(ctx, p, 0, &dst, -1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("neg length = %v, want ErrInvalidArgument", err)
	}
	if _, err := cli.StreamDownloadRange(ctx, p, math.MaxInt64-2, &dst, 5, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("overflow = %v, want ErrInvalidArgument", err)
	}
	if _, err := cli.StreamDownloadRange(ctx, p, 0, nil, 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrInvalidArgument) {
		t.Fatalf("nil dst = %v, want ErrInvalidArgument", err)
	}
	_ = cli.Close()
	if _, err := cli.StreamDownloadRange(ctx, p, 0, &dst, 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrClosed) {
		t.Fatalf("closed client download = %v, want ErrClosed", err)
	}
}

func TestSFTP_Pipeline_ContextCancel_And_ScopedRevocation(t *testing.T) {
	defer goleak.VerifyNone(t)
	t.Run("upload_ctx_cancel_reply_stall", testUploadCtxCancelReplyStall)
	t.Run("upload_ctx_cancel_write_stall", testUploadCtxCancelWriteStall)
	t.Run("download_ctx_cancel_cleans_up", testDownloadCtxCancel)
	t.Run("scoped_upload_revocation", testScopedUploadRevocation)
	t.Run("scoped_download_revocation", testScopedDownloadRevocation)
	t.Run("privileged_with_and_open_expose_PipelinedRemoteFS", testPrivilegedExposesPipelinedRemoteFS)
}

func testUploadCtxCancelReplyStall(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{stallAfterWrites: 2, drainWhileStalled: true})
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	cCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	err := cli.StreamUploadRange(cCtx, mustParseRemotePath(t, "/hang.part"), 0, bytes.NewReader(makePatternBytes(4096*10)), 4096*10, ports.StreamTransferOptions{MaxInFlight: 4})
	if !errors.Is(err, context.DeadlineExceeded) || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("upload ctx timeout = (%v, pending=%d)", err, sftp.PendingCountForTest(cli))
	}
}

func testUploadCtxCancelWriteStall(t *testing.T) {
	releaseCh := make(chan struct{})
	defer close(releaseCh)
	srv := newPipelineServer(pipelineServerCfg{stallAfterWrites: 1, releaseStallCh: releaseCh})
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	cCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	err := cli.StreamUploadRange(cCtx, mustParseRemotePath(t, "/hangw.part"), 0, bytes.NewReader(makePatternBytes(4096*10)), 4096*10, ports.StreamTransferOptions{MaxInFlight: 4})
	if !errors.Is(err, context.DeadlineExceeded) || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("upload blocked-write timeout = (%v, pending=%d)", err, sftp.PendingCountForTest(cli))
	}
}

func testDownloadCtxCancel(t *testing.T) {
	srv := newPipelineServer(pipelineServerCfg{stallAfterReads: 2, drainWhileStalled: true})
	srv.putFile("/hang.bin", makePatternBytes(4096*10))
	cli := openPipelineClient(t, srv, sftp.Config{MaxPacketSize: 4096})

	cCtx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	var dst bytes.Buffer
	_, err := cli.StreamDownloadRange(cCtx, mustParseRemotePath(t, "/hang.bin"), 0, &dst, 4096*10, ports.StreamTransferOptions{MaxInFlight: 4})
	if !errors.Is(err, context.DeadlineExceeded) || sftp.PendingCountForTest(cli) != 0 {
		t.Fatalf("download ctx timeout = (%v, pending=%d)", err, sftp.PendingCountForTest(cli))
	}
}

func testScopedUploadRevocation(t *testing.T) {
	ctx := context.Background()
	var revokeUpload func()
	srvW := newPipelineServer(pipelineServerCfg{
		onWriteNum: func(idx int) {
			if idx == 2 && revokeUpload != nil {
				revokeUpload()
			}
		},
	})
	cliW := openPipelineClient(t, srvW, sftp.Config{MaxPacketSize: 4096})
	scopedW, revW := sftp.NewScopedRemoteFSForTest(cliW)
	revokeUpload = revW
	prfsW, ok := scopedW.(ports.PipelinedRemoteFS)
	if !ok {
		t.Fatal("scopedRemoteFS must implement ports.PipelinedRemoteFS")
	}
	err := prfsW.StreamUploadRange(
		ctx, mustParseRemotePath(t, "/revw.part"), 0,
		bytes.NewReader(makePatternBytes(4096*8)), 4096*8,
		ports.StreamTransferOptions{MaxInFlight: 1},
	)
	if !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("mid-upload revoke = %v, want ErrHandleExpired", err)
	}
	if err := prfsW.StreamUploadRange(ctx, mustParseRemotePath(t, "/revw2.part"), 0, strings.NewReader("a"), 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("post-revoke upload = %v, want ErrHandleExpired", err)
	}
	if sftp.PendingCountForTest(cliW) != 0 {
		t.Fatalf("pending leak after upload revoke: %d", sftp.PendingCountForTest(cliW))
	}
}

func testScopedDownloadRevocation(t *testing.T) {
	ctx := context.Background()
	var revokeDownload func()
	srvR := newPipelineServer(pipelineServerCfg{
		onReadNum: func(idx int) {
			if idx == 2 && revokeDownload != nil {
				revokeDownload()
			}
		},
	})
	srvR.putFile("/revr.bin", makePatternBytes(4096*8))
	cliR := openPipelineClient(t, srvR, sftp.Config{MaxPacketSize: 4096})
	scopedR, revR := sftp.NewScopedRemoteFSForTest(cliR)
	revokeDownload = revR
	prfsR, ok := scopedR.(ports.PipelinedRemoteFS)
	if !ok {
		t.Fatal("scopedRemoteFS must implement ports.PipelinedRemoteFS")
	}
	var dst bytes.Buffer
	if _, err := prfsR.StreamDownloadRange(ctx, mustParseRemotePath(t, "/revr.bin"), 0, &dst, 4096*8, ports.StreamTransferOptions{MaxInFlight: 1}); !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("mid-download revoke = %v, want ErrHandleExpired", err)
	}
	if _, err := prfsR.StreamDownloadRange(ctx, mustParseRemotePath(t, "/revr.bin"), 0, &dst, 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("post-revoke download = %v, want ErrHandleExpired", err)
	}
	if sftp.PendingCountForTest(cliR) != 0 {
		t.Fatalf("pending leak after download revoke: %d", sftp.PendingCountForTest(cliR))
	}
}

func testPrivilegedExposesPipelinedRemoteFS(t *testing.T) {
	ctx := context.Background()
	esc, _ := priv.NewEscalator(priv.Config{HandshakeTimeout: 3 * time.Second})
	rfsOpener, _ := sftp.NewPrivilegedRemoteFSOpener(esc, sftp.Config{})
	sftpReq := mustSFTPStreamReq(t)
	stubSrv := newStubSFTPServer(stubSFTPServerOpts{emitDevIno: true})
	opener := &privSFTPOpener{cfg: privSFTPStubConfig{sftpSrv: stubSrv}}

	payload := makePatternBytes(200 * 1024)
	target := mustParseRemotePath(t, "/priv-pipe.bin")
	var leaked ports.PipelinedRemoteFS
	err := rfsOpener.WithPrivilegedRemoteFS(ctx, opener, sftpReq, nil, func(cbCtx context.Context, rfs ports.RemoteFSPort) error {
		prfs, ok := rfs.(ports.PipelinedRemoteFS)
		if !ok {
			t.Fatal("WithPrivilegedRemoteFS callback rfs must implement PipelinedRemoteFS")
		}
		leaked = prfs
		if err := prfs.StreamUploadRange(cbCtx, target, 0, bytes.NewReader(payload), int64(len(payload)), ports.StreamTransferOptions{ExclusiveCreate: true}); err != nil {
			return err
		}
		var got bytes.Buffer
		n, err := prfs.StreamDownloadRange(cbCtx, target, 0, &got, int64(len(payload)), ports.StreamTransferOptions{})
		if err != nil || n != int64(len(payload)) || !bytes.Equal(got.Bytes(), payload) {
			t.Fatalf("privileged pipeline download = (%d, %v, equal=%v)", n, err, bytes.Equal(got.Bytes(), payload))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithPrivilegedRemoteFS: %v", err)
	}
	if err := leaked.StreamUploadRange(ctx, target, 0, strings.NewReader("x"), 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("post-callback leaked upload = %v, want ErrHandleExpired", err)
	}
	var dummy bytes.Buffer
	if _, err := leaked.StreamDownloadRange(ctx, target, 0, &dummy, 1, ports.StreamTransferOptions{}); !errors.Is(err, ports.ErrHandleExpired) {
		t.Fatalf("post-callback leaked download = %v, want ErrHandleExpired", err)
	}

	ownedRFS, err := rfsOpener.OpenPrivilegedRemoteFS(ctx, opener, sftpReq, nil)
	if err != nil {
		t.Fatalf("OpenPrivilegedRemoteFS: %v", err)
	}
	defer func() { _ = ownedRFS.Close() }()
	if _, ok := ownedRFS.(ports.PipelinedRemoteFS); !ok {
		t.Fatal("ownedPrivilegedRemoteFS must implement PipelinedRemoteFS")
	}
}

func makePatternBytes(n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte((i*31 + 17) & 0xff)
	}
	return out
}
