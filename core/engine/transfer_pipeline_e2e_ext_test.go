package engine_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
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
	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/netaddr"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/security"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/pool"
	"github.com/wentf9/xops-cli/core/internal/sim"
	"github.com/wentf9/xops-cli/core/internal/sshnet/sftp"
	"github.com/wentf9/xops-cli/core/internal/usecase/transfer"
	"github.com/wentf9/xops-cli/core/osfs"
	"github.com/wentf9/xops-cli/core/ports"
)

const (
	tpFxpInit          byte = 1
	tpFxpVersion       byte = 2
	tpFxpOpen          byte = 3
	tpFxpClose         byte = 4
	tpFxpRead          byte = 5
	tpFxpWrite         byte = 6
	tpFxpLstat         byte = 7
	tpFxpFstat         byte = 8
	tpFxpSetstat       byte = 9
	tpFxpFsetstat      byte = 10
	tpFxpOpendir       byte = 11
	tpFxpReaddir       byte = 12
	tpFxpRemove        byte = 13
	tpFxpMkdir         byte = 14
	tpFxpRmdir         byte = 15
	tpFxpRealpath      byte = 16
	tpFxpStat          byte = 17
	tpFxpRename        byte = 18
	tpFxpReadlink      byte = 19
	tpFxpStatus        byte = 101
	tpFxpHandle        byte = 102
	tpFxpData          byte = 103
	tpFxpName          byte = 104
	tpFxpAttrs         byte = 105
	tpFxpExtended      byte = 200
	tpFxpExtendedReply byte = 201

	tpFxOK          uint32 = 0
	tpFxEOF         uint32 = 1
	tpFxNoSuchFile  uint32 = 2
	tpFxFailure     uint32 = 4
	tpFxUnsupported uint32 = 8

	tpFxfWrite uint32 = 0x02
	tpFxfCreat uint32 = 0x08
	tpFxfExcl  uint32 = 0x20
)

type pipeSFTPNode struct {
	isDir bool
	perm  uint32
	data  []byte
	mtime uint32
	ino   uint64
}

type pipeSFTPHandle struct {
	path    string
	node    *pipeSFTPNode
	isDir   bool
	dirRead bool
}

type pipeSFTPStats struct {
	fsyncCount     int
	lstatPaths     []string
	openFlagsByPfx map[string][]uint32
	writeCount     int
	readCount      int
}

type pipeSFTPServer struct {
	mu             sync.Mutex
	nodes          map[string]*pipeSFTPNode
	handles        map[string]*pipeSFTPHandle
	nextIno        uint64
	nextHnd        uint64
	fsyncCount     int
	lstatPaths     []string
	openFlagsByPfx map[string][]uint32
	writeCount     int
	readCount      int
	failRenameOnce atomic.Bool
	failReadAfter  atomic.Int64 // >0: fail read when offset >= value
	gateFirstData  atomic.Pointer[chan struct{}]
	onFsyncWait    atomic.Pointer[func()]
	onRenameWait   atomic.Pointer[func()]
}

func newPipeSFTPServer() *pipeSFTPServer {
	now := uint32(time.Date(2026, time.May, 1, 12, 0, 0, 0, time.UTC).Unix())
	return &pipeSFTPServer{
		nodes: map[string]*pipeSFTPNode{
			"/": {isDir: true, perm: 0o040755, mtime: now, ino: 1},
		},
		handles:        make(map[string]*pipeSFTPHandle),
		nextIno:        10,
		openFlagsByPfx: make(map[string][]uint32),
	}
}

func (s *pipeSFTPServer) resetStats() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fsyncCount = 0
	s.lstatPaths = nil
	s.openFlagsByPfx = make(map[string][]uint32)
	s.writeCount = 0
	s.readCount = 0
}

func (s *pipeSFTPServer) snapshotStats() pipeSFTPStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	flags := make(map[string][]uint32, len(s.openFlagsByPfx))
	for k, v := range s.openFlagsByPfx {
		flags[k] = slices.Clone(v)
	}
	return pipeSFTPStats{
		fsyncCount:     s.fsyncCount,
		lstatPaths:     slices.Clone(s.lstatPaths),
		openFlagsByPfx: flags,
		writeCount:     s.writeCount,
		readCount:      s.readCount,
	}
}

func (s *pipeSFTPServer) fileData(p string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nd := s.nodes[path.Clean(p)]
	if nd == nil || nd.isDir {
		return nil, false
	}
	return slices.Clone(nd.data), true
}

func (s *pipeSFTPServer) findStagePath(dir string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cleanDir := path.Clean(dir)
	for k, nd := range s.nodes {
		if !nd.isDir && path.Dir(k) == cleanDir && strings.HasPrefix(path.Base(k), ".xops-stage-") {
			return k, true
		}
	}
	return "", false
}

func (s *pipeSFTPServer) mutateFileData(p string, fn func([]byte) []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nd := s.nodes[path.Clean(p)]
	if nd != nil {
		nd.data = fn(slices.Clone(nd.data))
	}
}

func (s *pipeSFTPServer) serve(rw io.ReadWriteCloser) {
	defer func() { _ = rw.Close() }()
	pt, body, err := readPipePkt(rw)
	if err != nil || pt != tpFxpInit || len(body) < 4 {
		return
	}
	var ver []byte
	ver = binary.BigEndian.AppendUint32(ver, 3)
	for _, ext := range [][2]string{
		{"posix-rename@openssh.com", "1"},
		{"hardlink@openssh.com", "1"},
		{"fsync@openssh.com", "1"},
		{"limits@openssh.com", "1"},
	} {
		ver = appendPipeStr(appendPipeStr(ver, ext[0]), ext[1])
	}
	if err := writePipePkt(rw, tpFxpVersion, ver); err != nil {
		return
	}
	for {
		pt, body, err := readPipePkt(rw)
		if err != nil || len(body) < 4 {
			return
		}
		s.waitPacketHook(pt, body[4:])
		reqID := binary.BigEndian.Uint32(body[:4])
		rt, rb := s.dispatch(pt, reqID, body[4:])
		if err := writePipePkt(rw, rt, rb); err != nil {
			return
		}
	}
}

func (s *pipeSFTPServer) waitPacketHook(pt byte, payload []byte) {
	switch pt {
	case tpFxpWrite, tpFxpRead:
		if chPtr := s.gateFirstData.Load(); chPtr != nil {
			<-*chPtr
		}
	case tpFxpRename:
		if fnPtr := s.onRenameWait.Load(); fnPtr != nil {
			(*fnPtr)()
		}
	case tpFxpExtended:
		extName, _, ok := readPipeStr(payload)
		if !ok {
			return
		}
		switch extName {
		case "fsync@openssh.com":
			if fnPtr := s.onFsyncWait.Load(); fnPtr != nil {
				(*fnPtr)()
			}
		case "posix-rename@openssh.com":
			if fnPtr := s.onRenameWait.Load(); fnPtr != nil {
				(*fnPtr)()
			}
		}
	}
}

func (s *pipeSFTPServer) dispatch(pt byte, reqID uint32, body []byte) (byte, []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch pt {
	case tpFxpRealpath:
		p, _, ok := readPipeStr(body)
		if !ok {
			return pipeStatus(reqID, tpFxFailure)
		}
		clean := path.Clean("/" + strings.TrimPrefix(p, "/"))
		nd := s.nodes[clean]
		if nd == nil {
			return pipeStatus(reqID, tpFxNoSuchFile)
		}
		return pipeSingleName(reqID, clean, encodePipeAttrs(nd))
	case tpFxpLstat:
		p, _, ok := readPipeStr(body)
		if !ok {
			return pipeStatus(reqID, tpFxFailure)
		}
		clean := path.Clean("/" + strings.TrimPrefix(p, "/"))
		s.lstatPaths = append(s.lstatPaths, clean)
		return s.replyStatLocked(reqID, clean)
	case tpFxpStat:
		p, _, ok := readPipeStr(body)
		if !ok {
			return pipeStatus(reqID, tpFxFailure)
		}
		return s.replyStatLocked(reqID, path.Clean("/"+strings.TrimPrefix(p, "/")))
	case tpFxpFstat:
		hid, _, ok := readPipeStr(body)
		h := s.handles[hid]
		if !ok || h == nil || h.node == nil {
			return pipeStatus(reqID, tpFxFailure)
		}
		return tpFxpAttrs, append(binary.BigEndian.AppendUint32(nil, reqID), encodePipeAttrs(h.node)...)
	case tpFxpOpendir:
		return s.doOpendirLocked(reqID, body)
	case tpFxpReaddir:
		return s.doReaddirLocked(reqID, body)
	case tpFxpOpen:
		return s.doOpenLocked(reqID, body)
	case tpFxpRead:
		return s.doReadLocked(reqID, body)
	case tpFxpWrite:
		return s.doWriteLocked(reqID, body)
	case tpFxpClose:
		hid, _, _ := readPipeStr(body)
		delete(s.handles, hid)
		return pipeStatus(reqID, tpFxOK)
	case tpFxpMkdir:
		return s.doMkdirLocked(reqID, body)
	case tpFxpRemove, tpFxpRmdir:
		p, _, ok := readPipeStr(body)
		if !ok {
			return pipeStatus(reqID, tpFxFailure)
		}
		clean := path.Clean("/" + strings.TrimPrefix(p, "/"))
		if _, exists := s.nodes[clean]; !exists {
			return pipeStatus(reqID, tpFxNoSuchFile)
		}
		delete(s.nodes, clean)
		return pipeStatus(reqID, tpFxOK)
	case tpFxpRename:
		return s.doRenameLocked(reqID, body, false)
	case tpFxpSetstat, tpFxpFsetstat:
		return s.doSetstatLocked(reqID, pt == tpFxpFsetstat, body)
	case tpFxpExtended:
		return s.doExtendedLocked(reqID, body)
	default:
		return pipeStatus(reqID, tpFxUnsupported)
	}
}

func (s *pipeSFTPServer) replyStatLocked(reqID uint32, clean string) (byte, []byte) {
	nd := s.nodes[clean]
	if nd == nil {
		return pipeStatus(reqID, tpFxNoSuchFile)
	}
	return tpFxpAttrs, append(binary.BigEndian.AppendUint32(nil, reqID), encodePipeAttrs(nd)...)
}

func (s *pipeSFTPServer) doOpendirLocked(reqID uint32, body []byte) (byte, []byte) {
	p, _, ok := readPipeStr(body)
	if !ok {
		return pipeStatus(reqID, tpFxFailure)
	}
	clean := path.Clean("/" + strings.TrimPrefix(p, "/"))
	nd := s.nodes[clean]
	if nd == nil {
		return pipeStatus(reqID, tpFxNoSuchFile)
	}
	if !nd.isDir {
		return pipeStatus(reqID, tpFxFailure)
	}
	s.nextHnd++
	hid := "d" + strconv.FormatUint(s.nextHnd, 10)
	s.handles[hid] = &pipeSFTPHandle{path: clean, node: nd, isDir: true}
	return tpFxpHandle, appendPipeStr(binary.BigEndian.AppendUint32(nil, reqID), hid)
}

func (s *pipeSFTPServer) doReaddirLocked(reqID uint32, body []byte) (byte, []byte) {
	hid, _, ok := readPipeStr(body)
	h := s.handles[hid]
	if !ok || h == nil || !h.isDir {
		return pipeStatus(reqID, tpFxFailure)
	}
	if h.dirRead {
		return pipeStatus(reqID, tpFxEOF)
	}
	h.dirRead = true
	var names []string
	for k := range s.nodes {
		if k != "/" && path.Dir(k) == h.path {
			names = append(names, path.Base(k))
		}
	}
	slices.Sort(names)
	out := binary.BigEndian.AppendUint32(nil, reqID)
	out = binary.BigEndian.AppendUint32(out, uint32(len(names)))
	for _, nm := range names {
		nd := s.nodes[path.Join(h.path, nm)]
		out = appendPipeStr(appendPipeStr(out, nm), nm)
		out = append(out, encodePipeAttrs(nd)...)
	}
	return tpFxpName, out
}

func (s *pipeSFTPServer) doOpenLocked(reqID uint32, body []byte) (byte, []byte) {
	p, rest, ok := readPipeStr(body)
	if !ok || len(rest) < 8 {
		return pipeStatus(reqID, tpFxFailure)
	}
	pflags := binary.BigEndian.Uint32(rest[:4])
	clean := path.Clean("/" + strings.TrimPrefix(p, "/"))
	s.openFlagsByPfx[clean] = append(s.openFlagsByPfx[clean], pflags)
	if pnd := s.nodes[path.Dir(clean)]; pnd == nil || !pnd.isDir {
		return pipeStatus(reqID, tpFxNoSuchFile)
	}
	nd := s.nodes[clean]
	if nd != nil && pflags&tpFxfCreat != 0 && pflags&tpFxfExcl != 0 {
		return pipeStatus(reqID, tpFxFailure)
	}
	if nd == nil {
		if pflags&tpFxfCreat == 0 {
			return pipeStatus(reqID, tpFxNoSuchFile)
		}
		s.nextIno++
		now := uint32(time.Date(2026, time.May, 1, 12, 0, 0, 0, time.UTC).Unix())
		nd = &pipeSFTPNode{perm: 0o100600, mtime: now, ino: s.nextIno}
		s.nodes[clean] = nd
	}
	if nd.isDir {
		return pipeStatus(reqID, tpFxFailure)
	}
	s.nextHnd++
	hid := "f" + strconv.FormatUint(s.nextHnd, 10)
	s.handles[hid] = &pipeSFTPHandle{path: clean, node: nd}
	return tpFxpHandle, appendPipeStr(binary.BigEndian.AppendUint32(nil, reqID), hid)
}

func (s *pipeSFTPServer) doWriteLocked(reqID uint32, body []byte) (byte, []byte) {
	hid, rest, ok := readPipeStr(body)
	h := s.handles[hid]
	if !ok || h == nil || len(rest) < 12 {
		return pipeStatus(reqID, tpFxFailure)
	}
	off := binary.BigEndian.Uint64(rest[:8])
	dLen := binary.BigEndian.Uint32(rest[8:12])
	if len(rest) < 12+int(dLen) {
		return pipeStatus(reqID, tpFxFailure)
	}
	s.writeCount++
	end := int(off) + int(dLen)
	if end > len(h.node.data) {
		grown := make([]byte, end)
		copy(grown, h.node.data)
		h.node.data = grown
	}
	copy(h.node.data[off:], rest[12:12+dLen])
	return pipeStatus(reqID, tpFxOK)
}

func (s *pipeSFTPServer) doReadLocked(reqID uint32, body []byte) (byte, []byte) {
	hid, rest, ok := readPipeStr(body)
	h := s.handles[hid]
	if !ok || h == nil || len(rest) < 12 {
		return pipeStatus(reqID, tpFxFailure)
	}
	off := binary.BigEndian.Uint64(rest[:8])
	ln := binary.BigEndian.Uint32(rest[8:12])
	if failAt := s.failReadAfter.Load(); failAt > 0 && int64(off) >= failAt {
		return pipeStatus(reqID, tpFxFailure)
	}
	s.readCount++
	if off >= uint64(len(h.node.data)) {
		return pipeStatus(reqID, tpFxEOF)
	}
	end := min(off+uint64(ln), uint64(len(h.node.data)))
	chunk := h.node.data[off:end]
	out := binary.BigEndian.AppendUint32(nil, reqID)
	out = binary.BigEndian.AppendUint32(out, uint32(len(chunk)))
	out = append(out, chunk...)
	return tpFxpData, out
}

func (s *pipeSFTPServer) doMkdirLocked(reqID uint32, body []byte) (byte, []byte) {
	p, _, ok := readPipeStr(body)
	if !ok {
		return pipeStatus(reqID, tpFxFailure)
	}
	clean := path.Clean("/" + strings.TrimPrefix(p, "/"))
	if _, exists := s.nodes[clean]; exists {
		return pipeStatus(reqID, tpFxFailure)
	}
	if pnd := s.nodes[path.Dir(clean)]; pnd == nil || !pnd.isDir {
		return pipeStatus(reqID, tpFxNoSuchFile)
	}
	s.nextIno++
	now := uint32(time.Date(2026, time.May, 1, 12, 0, 0, 0, time.UTC).Unix())
	s.nodes[clean] = &pipeSFTPNode{isDir: true, perm: 0o040755, mtime: now, ino: s.nextIno}
	return pipeStatus(reqID, tpFxOK)
}

func (s *pipeSFTPServer) doRenameLocked(reqID uint32, body []byte, overwrite bool) (byte, []byte) {
	oldP, rest, ok1 := readPipeStr(body)
	newP, _, ok2 := readPipeStr(rest)
	if !ok1 || !ok2 {
		return pipeStatus(reqID, tpFxFailure)
	}
	if s.failRenameOnce.CompareAndSwap(true, false) {
		return pipeStatus(reqID, tpFxFailure)
	}
	oldC := path.Clean("/" + strings.TrimPrefix(oldP, "/"))
	newC := path.Clean("/" + strings.TrimPrefix(newP, "/"))
	src := s.nodes[oldC]
	if src == nil {
		return pipeStatus(reqID, tpFxNoSuchFile)
	}
	if !overwrite && s.nodes[newC] != nil {
		return pipeStatus(reqID, tpFxFailure)
	}
	s.nodes[newC] = src
	delete(s.nodes, oldC)
	return pipeStatus(reqID, tpFxOK)
}

func (s *pipeSFTPServer) doSetstatLocked(reqID uint32, isHandle bool, body []byte) (byte, []byte) {
	key, rest, ok := readPipeStr(body)
	if !ok || len(rest) < 4 {
		return pipeStatus(reqID, tpFxFailure)
	}
	var nd *pipeSFTPNode
	if isHandle {
		if h := s.handles[key]; h != nil {
			nd = h.node
		}
	} else {
		nd = s.nodes[path.Clean("/"+strings.TrimPrefix(key, "/"))]
	}
	if nd == nil {
		return pipeStatus(reqID, tpFxNoSuchFile)
	}
	flags := binary.BigEndian.Uint32(rest[:4])
	pos := 4
	if flags&0x01 != 0 && len(rest) >= pos+8 {
		pos += 8
	}
	if flags&0x02 != 0 && len(rest) >= pos+8 {
		pos += 8
	}
	if flags&0x04 != 0 && len(rest) >= pos+4 {
		mode := binary.BigEndian.Uint32(rest[pos : pos+4])
		if nd.isDir {
			nd.perm = 0o040000 | (mode & 0o777)
		} else {
			nd.perm = 0o100000 | (mode & 0o777)
		}
		pos += 4
	}
	if flags&0x08 != 0 && len(rest) >= pos+8 {
		nd.mtime = binary.BigEndian.Uint32(rest[pos+4 : pos+8])
	}
	return pipeStatus(reqID, tpFxOK)
}

func (s *pipeSFTPServer) doExtendedLocked(reqID uint32, body []byte) (byte, []byte) {
	name, rest, ok := readPipeStr(body)
	if !ok {
		return pipeStatus(reqID, tpFxFailure)
	}
	switch name {
	case "limits@openssh.com":
		out := binary.BigEndian.AppendUint32(nil, reqID)
		out = binary.BigEndian.AppendUint64(out, 262144)
		out = binary.BigEndian.AppendUint64(out, 65536)
		out = binary.BigEndian.AppendUint64(out, 65536)
		out = binary.BigEndian.AppendUint64(out, 64)
		return tpFxpExtendedReply, out
	case "fsync@openssh.com":
		s.fsyncCount++
		return pipeStatus(reqID, tpFxOK)
	case "posix-rename@openssh.com":
		return s.doRenameLocked(reqID, rest, true)
	case "hardlink@openssh.com":
		oldP, rem, ok1 := readPipeStr(rest)
		newP, _, ok2 := readPipeStr(rem)
		if !ok1 || !ok2 {
			return pipeStatus(reqID, tpFxFailure)
		}
		oldC := path.Clean("/" + strings.TrimPrefix(oldP, "/"))
		newC := path.Clean("/" + strings.TrimPrefix(newP, "/"))
		if s.nodes[oldC] == nil || s.nodes[newC] != nil {
			return pipeStatus(reqID, tpFxFailure)
		}
		s.nodes[newC] = s.nodes[oldC]
		return pipeStatus(reqID, tpFxOK)
	default:
		return pipeStatus(reqID, tpFxUnsupported)
	}
}

func encodePipeAttrs(nd *pipeSFTPNode) []byte {
	var b []byte
	b = binary.BigEndian.AppendUint32(b, 0x01|0x04|0x08) // size | perm | acmodtime
	b = binary.BigEndian.AppendUint64(b, uint64(len(nd.data)))
	b = binary.BigEndian.AppendUint32(b, nd.perm)
	b = binary.BigEndian.AppendUint32(b, nd.mtime)
	b = binary.BigEndian.AppendUint32(b, nd.mtime)
	return b
}

func pipeStatus(reqID, code uint32) (byte, []byte) {
	b := binary.BigEndian.AppendUint32(nil, reqID)
	b = binary.BigEndian.AppendUint32(b, code)
	b = appendPipeStr(appendPipeStr(b, ""), "en")
	return tpFxpStatus, b
}

func pipeSingleName(reqID uint32, name string, attrs []byte) (byte, []byte) {
	b := binary.BigEndian.AppendUint32(nil, reqID)
	b = binary.BigEndian.AppendUint32(b, 1)
	b = appendPipeStr(appendPipeStr(b, name), name)
	b = append(b, attrs...)
	return tpFxpName, b
}

func appendPipeStr(b []byte, s string) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(s)))
	return append(b, s...)
}

func readPipeStr(b []byte) (string, []byte, bool) {
	if len(b) < 4 {
		return "", nil, false
	}
	n := binary.BigEndian.Uint32(b[:4])
	if uint64(len(b)-4) < uint64(n) {
		return "", nil, false
	}
	return string(b[4 : 4+n]), b[4+n:], true
}

func readPipePkt(r io.Reader) (byte, []byte, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[:])
	if n == 0 || n > 1<<20 {
		return 0, nil, io.ErrUnexpectedEOF
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return buf[0], buf[1:], nil
}

func writePipePkt(w io.Writer, pktType byte, body []byte) error {
	hdr := make([]byte, 5)
	binary.BigEndian.PutUint32(hdr[:4], uint32(1+len(body)))
	hdr[4] = pktType
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	_, err := w.Write(body)
	return err
}

type realPipeSFTPDialer struct {
	srv     *pipeSFTPServer
	rng     ports.Entropy
	nursery *conc.Nursery
}

func (d *realPipeSFTPDialer) DialHop(_ context.Context, hop plan.HopSpec, dig plan.HopDigest, _ ports.TransportConn) (ports.TransportConn, error) {
	c := &realPipeTransportConn{dialer: d, dig: dig, ep: hop.Endpoint()}
	c.alive.Store(true)
	return c, nil
}

type realPipeTransportConn struct {
	dialer *realPipeSFTPDialer
	dig    plan.HopDigest
	ep     netaddr.Endpoint
	alive  atomic.Bool
}

func (c *realPipeTransportConn) HopDigest() plan.HopDigest           { return c.dig }
func (c *realPipeTransportConn) Endpoint() netaddr.Endpoint          { return c.ep }
func (c *realPipeTransportConn) IsAlive() bool                       { return c.alive.Load() }
func (c *realPipeTransportConn) SendKeepalive(context.Context) error { return nil }
func (c *realPipeTransportConn) Close() error                        { c.alive.Store(false); return nil }
func (c *realPipeTransportConn) OpenSession(context.Context) (ports.RemoteSession, error) {
	return nil, ports.ErrUnsupported
}
func (c *realPipeTransportConn) DialTCP(context.Context, netaddr.HostPort) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *realPipeTransportConn) ListenTCP(context.Context, string) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *realPipeTransportConn) DialStreamLocal(context.Context, pathalg.RemotePath) (net.Conn, error) {
	return nil, ports.ErrUnsupported
}
func (c *realPipeTransportConn) ListenStreamLocal(context.Context, pathalg.RemotePath) (net.Listener, error) {
	return nil, ports.ErrUnsupported
}
func (c *realPipeTransportConn) OpenTUN(context.Context, ports.TUNSpec) (io.ReadWriteCloser, error) {
	return nil, ports.ErrUnsupported
}
func (c *realPipeTransportConn) OpenRemoteFS(ctx context.Context) (ports.RemoteFSPort, error) {
	cliEnd, srvEnd := net.Pipe()
	if err := c.dialer.nursery.Go(func(context.Context) error {
		c.dialer.srv.serve(srvEnd)
		return nil
	}); err != nil {
		_ = cliEnd.Close()
		_ = srvEnd.Close()
		return nil, err
	}
	client, err := sftp.OpenStream(ctx, cliEnd, sftp.Config{Entropy: c.dialer.rng})
	if err != nil {
		_ = cliEnd.Close()
		return nil, err
	}
	return client, nil
}

type realTransferE2ERig struct {
	srv       *pipeSFTPServer
	nursery   *conc.Nursery
	scopedFS  *osfs.ScopedFS
	localRoot pathalg.LocalDir
	pool      *pool.Pool
	bus       *events.SystemBus
	auditSink *sim.SimAuditSink
	svc       *transfer.Service
	plan      plan.SealedConnectionPlan
	rng       *sim.SeededRand
}

func newRealTransferE2ERig(t *testing.T) *realTransferE2ERig {
	t.Helper()
	clk := sim.NewSimClock(time.Date(2026, time.May, 1, 12, 0, 0, 0, time.UTC))
	rng := sim.NewSeededRand(20261229)
	nursery, err := conc.NewNursery(context.Background())
	if err != nil {
		t.Fatalf("NewNursery: %v", err)
	}
	srv := newPipeSFTPServer()
	bus, err := events.NewSystemBus(events.SystemBusConfig{DefaultSubscriberBuffer: 128})
	if err != nil {
		t.Fatalf("NewSystemBus: %v", err)
	}
	cluster := sim.NewSimAuditCluster()
	sink, err := cluster.NewSinkFromEntropy(rng)
	if err != nil {
		t.Fatalf("NewSinkFromEntropy: %v", err)
	}
	dialer := &realPipeSFTPDialer{srv: srv, rng: rng, nursery: nursery}
	p, err := pool.NewPool(context.Background(), pool.PoolConfig{Dialer: dialer, Clock: clk, Entropy: rng, Bus: bus})
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	pol, err := gate.NewGuardrailPolicy(gate.GuardrailPolicySpec{ApprovalThreshold: security.RiskDangerous})
	if err != nil {
		t.Fatalf("NewGuardrailPolicy: %v", err)
	}
	g, err := gate.NewGate(gate.GateConfig{
		Profile: gate.PolicyProfileDirectOperator, Policy: pol, AuditSink: sink, Clock: clk, Entropy: rng, SystemBus: bus,
	})
	if err != nil {
		t.Fatalf("NewGate: %v", err)
	}
	sfs := osfs.NewScopedRootFS()
	localRoot, err := pathalg.ParseLocalDirFor(t.TempDir(), osfs.HostLocalPathFlavor())
	if err != nil {
		t.Fatalf("ParseLocalDirFor: %v", err)
	}
	svc, err := transfer.NewService(transfer.ServiceConfig{
		Gate: g, Pool: p, Clock: clk, Entropy: rng, ScopedFS: sfs, SystemBus: bus,
		DefaultChunkSize: 256 << 10, DefaultConcurrency: 4,
	})
	if err != nil {
		t.Fatalf("transfer.NewService: %v", err)
	}
	ch, _ := netaddr.ParseCanonicalHost("198.51.100.77")
	ep, _ := netaddr.NewEndpoint(ch, 22)
	user, _ := option.ParseUsername("ops")
	auth, _ := inventory.NewAuthAgent(algebraic.None[inventory.AgentSpec]())
	unset := option.UnsetOptionLayer()
	eff, _ := option.ResolveEffectivePolicy(option.OriginManaged, ep, unset, unset, unset, unset)
	hop, _ := plan.NewHopSpecFromAuth(0, "node-real-sftp", user, auth, eff)
	pl, err := plan.SealConnectionPlan(hop)
	if err != nil {
		t.Fatalf("SealConnectionPlan: %v", err)
	}
	return &realTransferE2ERig{
		srv: srv, nursery: nursery, scopedFS: sfs, localRoot: localRoot,
		pool: p, bus: bus, auditSink: sink, svc: svc, plan: pl, rng: rng,
	}
}

func (r *realTransferE2ERig) close() {
	_ = r.pool.Close()
	_ = r.nursery.Close()
	_ = r.auditSink.Close()
	r.bus.Close()
}

func (r *realTransferE2ERig) callBase(stream *events.OperationStream) transfer.CallBase {
	return transfer.CallBase{Plan: r.plan, NodeID: "node-real-sftp", OperationStream: stream}
}

func (r *realTransferE2ERig) writeLocalFile(t *testing.T, rel string, data []byte) {
	t.Helper()
	dest, err := pathalg.ParseLocalRootedDestFor(rel, osfs.HostLocalPathFlavor())
	if err != nil {
		t.Fatalf("ParseLocalRootedDestFor(%q): %v", rel, err)
	}
	if err := r.scopedFS.WithRoot(r.localRoot, func(root ports.RootHandle) error {
		if parent, ok := dest.Parent(); ok {
			if mErr := root.MkdirAll(parent, 0o755); mErr != nil {
				return mErr
			}
		}
		_, wErr := root.WriteChunk(dest, 0, bytes.NewReader(data), int64(len(data)), 0o644)
		return wErr
	}); err != nil {
		t.Fatalf("writeLocalFile(%q): %v", rel, err)
	}
}

func (r *realTransferE2ERig) readLocalFile(t *testing.T, rel string) []byte {
	t.Helper()
	dest, err := pathalg.ParseLocalRootedDestFor(rel, osfs.HostLocalPathFlavor())
	if err != nil {
		t.Fatalf("ParseLocalRootedDestFor(%q): %v", rel, err)
	}
	lim, _ := ports.NewReadLimits(16 << 20)
	var out []byte
	if err := r.scopedFS.WithRoot(r.localRoot, func(root ports.RootHandle) error {
		var rErr error
		out, rErr = root.ReadAllBounded(dest, lim)
		return rErr
	}); err != nil {
		t.Fatalf("readLocalFile(%q): %v", rel, err)
	}
	return out
}

func (r *realTransferE2ERig) listLocalStageFiles(t *testing.T, dirRel string) []string {
	t.Helper()
	var opt algebraic.Option[pathalg.LocalRootedDest]
	if dirRel != "" {
		d, err := pathalg.ParseLocalRootedDestFor(dirRel, osfs.HostLocalPathFlavor())
		if err != nil {
			t.Fatalf("ParseLocalRootedDestFor(%q): %v", dirRel, err)
		}
		opt = algebraic.Some(d)
	}
	var stages []string
	if err := r.scopedFS.WithRoot(r.localRoot, func(root ports.RootHandle) error {
		ents, err := root.ReadDir(opt)
		if err != nil {
			return err
		}
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), ".xops-stage-") {
				stages = append(stages, e.Name())
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("listLocalStageFiles(%q): %v", dirRel, err)
	}
	return stages
}

func runWithCollectedProgress(t *testing.T, ctx context.Context, srv *pipeSFTPServer, op func(context.Context, *events.OperationStream) error) ([]*events.TransferProgressEvent, error) {
	t.Helper()
	tCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tid, err := security.ParseTraceID("trace-real-e2e")
	if err != nil {
		t.Fatalf("ParseTraceID: %v", err)
	}
	opID, err := security.ParseOperationID("fedcba9876543210")
	if err != nil {
		t.Fatalf("ParseOperationID: %v", err)
	}
	stream, err := events.NewOperationStream(events.OperationStreamConfig{TraceID: tid, OperationID: opID, OperationBuffer: 512})
	if err != nil {
		t.Fatalf("NewOperationStream: %v", err)
	}
	firstZeroCh := make(chan struct{})
	var firstZeroOnce sync.Once
	if srv != nil {
		srv.gateFirstData.Store(&firstZeroCh)
		defer func() {
			firstZeroOnce.Do(func() { close(firstZeroCh) })
			srv.gateFirstData.Store(nil)
		}()
	}
	var prog []*events.TransferProgressEvent
	runErr := conc.RunWait(tCtx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(c context.Context) error {
			for {
				ev, ok, nErr := stream.Next(c)
				if nErr != nil || !ok {
					firstZeroOnce.Do(func() { close(firstZeroCh) })
					return nErr
				}
				if tp, isTP := ev.(*events.TransferProgressEvent); isTP {
					prog = append(prog, tp)
					if tp.BytesTransferred() == 0 {
						firstZeroOnce.Do(func() { close(firstZeroCh) })
					}
				}
			}
		}); gErr != nil {
			firstZeroOnce.Do(func() { close(firstZeroCh) })
			return gErr
		}
		return op(wCtx, stream)
	})
	return prog, runErr
}

func makeDeterministicE2EPayload(n int, seed byte) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = byte((i*41 + int(seed)*19 + 3) & 0xff)
	}
	return out
}

func mustE2ERemote(t *testing.T, raw string) pathalg.RemotePath {
	t.Helper()
	p, err := pathalg.ParseRemotePath(raw)
	if err != nil {
		t.Fatalf("ParseRemotePath(%q): %v", raw, err)
	}
	return p
}

func mustE2ELocalDest(t *testing.T, raw string) pathalg.LocalRootedDest {
	t.Helper()
	d, err := pathalg.ParseLocalRootedDestFor(raw, osfs.HostLocalPathFlavor())
	if err != nil {
		t.Fatalf("ParseLocalRootedDestFor(%q): %v", raw, err)
	}
	return d
}

func TestTransferPipeline_RealSFTPAndOSFS_EndToEnd(t *testing.T) {
	defer goleak.VerifyNone(t)
	ctx := context.Background()
	rig := newRealTransferE2ERig(t)
	defer rig.close()

	t.Run("single_file_upload_download_fsync_exclusive_digest_and_zero_progress", func(t *testing.T) {
		assertRealSingleFileUploadDownload(t, ctx, rig)
	})
	t.Run("recursive_fresh_and_existing_root_lstat_reduction_prompt_order_and_download", func(t *testing.T) {
		assertRealRecursiveUploadDownload(t, ctx, rig)
	})
	t.Run("resume_upload_and_download_match_and_tampered_prefix_rollback", func(t *testing.T) {
		assertRealResumeUploadAndDownload(t, ctx, rig)
	})
	t.Run("post_commit_100_percent_deferred_across_real_sftp_fsync_and_rename", func(t *testing.T) {
		assertRealSFTPPostCommitProgress(t, ctx, rig)
	})
}

func assertRealSFTPPostCommitProgress(t *testing.T, ctx context.Context, rig *realTransferE2ERig) {
	t.Helper()
	payload := makeDeterministicE2EPayload(600*1024+99, 17)
	wantTotal := uint64(len(payload))
	wantDig := security.DigestBytes(payload)
	rig.writeLocalFile(t, "post_commit_src.bin", payload)
	src, err := transfer.NewScopedUploadSource(rig.localRoot, mustE2ELocalDest(t, "post_commit_src.bin"))
	if err != nil {
		t.Fatalf("NewScopedUploadSource: %v", err)
	}

	assertRealSFTPPutDeferredUntilRename(t, ctx, rig, src, wantTotal, wantDig)
	assertRealSFTPFailureNeverEmits100(t, ctx, rig, src, wantTotal)
}

type e2eProgressTracker struct {
	mu                  sync.Mutex
	maxSeen             uint64
	seen100BeforeRename bool
	renameReleased      atomic.Bool
}

func (tr *e2eProgressTracker) observe(tp *events.TransferProgressEvent, wantTotal uint64) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tp.BytesTransferred() > tr.maxSeen {
		tr.maxSeen = tp.BytesTransferred()
	}
	if tp.BytesTransferred() >= wantTotal && !tr.renameReleased.Load() {
		tr.seen100BeforeRename = true
	}
}

func (tr *e2eProgressTracker) snapshotMax() uint64 {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.maxSeen
}

func assertRealSFTPPutDeferredUntilRename(t *testing.T, ctx context.Context, rig *realTransferE2ERig, src transfer.LocalUploadSource, wantTotal uint64, wantDig security.Digest) {
	t.Helper()
	fsyncEntered, releaseFsync := make(chan struct{}), make(chan struct{})
	renameEntered, releaseRename := make(chan struct{}), make(chan struct{})
	var fsyncOnce, renameOnce, relFsyncOnce, relRenameOnce sync.Once
	fsyncHook := func() { fsyncOnce.Do(func() { close(fsyncEntered) }); <-releaseFsync }
	renameHook := func() { renameOnce.Do(func() { close(renameEntered) }); <-releaseRename }
	rig.srv.onFsyncWait.Store(&fsyncHook)
	rig.srv.onRenameWait.Store(&renameHook)
	defer func() {
		relFsyncOnce.Do(func() { close(releaseFsync) })
		relRenameOnce.Do(func() { close(releaseRename) })
		rig.srv.onFsyncWait.Store(nil)
		rig.srv.onRenameWait.Store(nil)
	}()

	tid, _ := security.ParseTraceID("trace-post-commit-e2e")
	opID, _ := security.ParseOperationID("1122334455667788")
	stream, err := events.NewOperationStream(events.OperationStreamConfig{TraceID: tid, OperationID: opID, OperationBuffer: 512})
	if err != nil {
		t.Fatalf("NewOperationStream: %v", err)
	}
	var tracker e2eProgressTracker
	tCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	runErr := conc.RunWait(tCtx, func(wCtx context.Context, n *conc.Nursery) error {
		if gErr := n.Go(func(c context.Context) error {
			return consumeE2EProgress(c, stream, &tracker, wantTotal)
		}); gErr != nil {
			return gErr
		}
		if gErr := n.Go(func(c context.Context) error {
			defer func() {
				relFsyncOnce.Do(func() { close(releaseFsync) })
				relRenameOnce.Do(func() { close(releaseRename) })
			}()
			return gateFsyncAndRenameProgress(t, c, &tracker, wantTotal, fsyncEntered, renameEntered,
				func() { relFsyncOnce.Do(func() { close(releaseFsync) }) },
				func() { relRenameOnce.Do(func() { close(releaseRename) }) })
		}); gErr != nil {
			return gErr
		}
		_, uErr := rig.svc.SCPUpload(wCtx, transfer.SCPUploadRequest{
			CallBase: rig.callBase(stream), Source: src, RemoteDest: mustE2ERemote(t, "/post_commit.bin"),
			ChunkSize: 256 << 10, Concurrency: 4, ExpectedDigest: algebraic.Some(wantDig),
		})
		return uErr
	})
	if runErr != nil {
		t.Fatalf("real SFTP PUT post-commit test failed: %v", runErr)
	}
	if tracker.seen100BeforeRename || tracker.snapshotMax() != wantTotal {
		t.Fatalf("real SFTP PUT progress mismatch: seen100BeforeRename=%v maxSeen=%d want=%d",
			tracker.seen100BeforeRename, tracker.snapshotMax(), wantTotal)
	}
}

func consumeE2EProgress(ctx context.Context, stream *events.OperationStream, tracker *e2eProgressTracker, wantTotal uint64) error {
	for {
		ev, ok, nErr := stream.Next(ctx)
		if nErr != nil || !ok {
			return nErr
		}
		if tp, isTP := ev.(*events.TransferProgressEvent); isTP {
			tracker.observe(tp, wantTotal)
		}
	}
}

func gateFsyncAndRenameProgress(
	t *testing.T, ctx context.Context, tracker *e2eProgressTracker, wantTotal uint64,
	fsyncEntered, renameEntered <-chan struct{}, releaseFsync, releaseRename func(),
) error {
	t.Helper()
	select {
	case <-fsyncEntered:
	case <-ctx.Done():
		return ctx.Err()
	}
	if got := tracker.snapshotMax(); got >= wantTotal {
		t.Errorf("real SFTP PUT emitted 100%% (%d/%d) before fsync@openssh.com completed", got, wantTotal)
	}
	releaseFsync()

	select {
	case <-renameEntered:
	case <-ctx.Done():
		return ctx.Err()
	}
	if got := tracker.snapshotMax(); got >= wantTotal {
		t.Errorf("real SFTP PUT emitted 100%% (%d/%d) before RenameAtomic completed", got, wantTotal)
	}
	tracker.renameReleased.Store(true)
	releaseRename()
	return nil
}

func assertRealSFTPFailureNeverEmits100(t *testing.T, ctx context.Context, rig *realTransferE2ERig, src transfer.LocalUploadSource, wantTotal uint64) {
	t.Helper()
	rig.srv.failRenameOnce.Store(true)
	failProg, failErr := runWithCollectedProgress(t, ctx, rig.srv, func(c context.Context, st *events.OperationStream) error {
		_, uErr := rig.svc.SCPUpload(c, transfer.SCPUploadRequest{
			CallBase: rig.callBase(st), Source: src, RemoteDest: mustE2ERemote(t, "/post_commit_fail.bin"),
			ChunkSize: 256 << 10, Concurrency: 4,
		})
		return uErr
	})
	if failErr == nil {
		t.Fatalf("expected RenameAtomic failure")
	}
	assertNoE2E100(t, "real SFTP PUT rename failure", failProg, wantTotal)

	badDig := security.DigestBytes([]byte("bad-digest"))
	dlFailProg, dlFailErr := runWithCollectedProgress(t, ctx, rig.srv, func(c context.Context, st *events.OperationStream) error {
		_, dErr := rig.svc.SCPDownload(c, transfer.SCPDownloadRequest{
			CallBase: rig.callBase(st), RemoteSource: mustE2ERemote(t, "/post_commit.bin"),
			LocalRoot: rig.localRoot, LocalDest: mustE2ELocalDest(t, "post_commit_bad_dl.bin"),
			ChunkSize: 256 << 10, Concurrency: 4, ExpectedDigest: algebraic.Some(badDig),
		})
		return dErr
	})
	if !errors.Is(dlFailErr, transfer.ErrDigestMismatch) {
		t.Fatalf("expected ErrDigestMismatch on real GET, got %v", dlFailErr)
	}
	assertNoE2E100(t, "real GET digest failure", dlFailProg, wantTotal)
}

func assertNoE2E100(t *testing.T, label string, evs []*events.TransferProgressEvent, wantTotal uint64) {
	t.Helper()
	for i, ev := range evs {
		if ev.BytesTransferred() >= wantTotal {
			t.Fatalf("%s emitted premature 100%% at event[%d]: %d/%d", label, i, ev.BytesTransferred(), wantTotal)
		}
	}
}

func assertRealSingleFileUploadDownload(t *testing.T, ctx context.Context, rig *realTransferE2ERig) {
	t.Helper()
	payload := makeDeterministicE2EPayload((1<<20)+(256<<10)+333, 5)
	wantDig := security.DigestBytes(payload)
	rig.writeLocalFile(t, "single_src.bin", payload)
	assertRealSingleUpload(t, ctx, rig, payload, wantDig)
	assertRealSingleDownload(t, ctx, rig, payload, wantDig)
	assertRealDownloadDigestMismatchDeletesStage(t, ctx, rig)
}

func assertRealSingleUpload(t *testing.T, ctx context.Context, rig *realTransferE2ERig, payload []byte, wantDig security.Digest) {
	t.Helper()
	rig.srv.resetStats()
	src, err := transfer.NewScopedUploadSource(rig.localRoot, mustE2ELocalDest(t, "single_src.bin"))
	if err != nil {
		t.Fatalf("NewScopedUploadSource: %v", err)
	}
	var upRes transfer.SCPUploadResult
	upProg, err := runWithCollectedProgress(t, ctx, rig.srv, func(c context.Context, st *events.OperationStream) error {
		var uErr error
		upRes, uErr = rig.svc.SCPUpload(c, transfer.SCPUploadRequest{
			CallBase: rig.callBase(st), Source: src, RemoteDest: mustE2ERemote(t, "/single.bin"),
			ChunkSize: 256 << 10, Concurrency: 4, PreserveMode: true, PreserveTimes: true,
			ExpectedDigest: algebraic.Some(wantDig),
		})
		return uErr
	})
	if err != nil {
		t.Fatalf("real SCPUpload: %v", err)
	}
	if !upRes.Digest.Equal(wantDig) || upRes.BytesTransferred != int64(len(payload)) || upRes.ChunksTransferred != 6 {
		t.Fatalf("real SCPUpload unexpected result: %+v", upRes)
	}
	if gotRemote, ok := rig.srv.fileData("/single.bin"); !ok || !bytes.Equal(gotRemote, payload) {
		t.Fatalf("remote uploaded bytes mismatch (ok=%v len=%d)", ok, len(gotRemote))
	}
	assertSingleUploadRPCStats(t, rig.srv.snapshotStats())
	if len(upProg) < 2 || upProg[0].BytesTransferred() != 0 || upProg[len(upProg)-1].BytesTransferred() != uint64(len(payload)) {
		t.Fatalf("single upload must emit immediate 0%% frame and converge to 100%%: len=%d", len(upProg))
	}
}

func assertSingleUploadRPCStats(t *testing.T, stats pipeSFTPStats) {
	t.Helper()
	if stats.fsyncCount != 1 {
		t.Fatalf("single-file pipelined upload must execute exactly 1 fsync, got %d", stats.fsyncCount)
	}
	stageOpenedExcl := false
	for p, flags := range stats.openFlagsByPfx {
		if strings.HasPrefix(path.Base(p), ".xops-stage-") && len(flags) == 1 && flags[0]&tpFxfExcl != 0 {
			stageOpenedExcl = true
		}
	}
	stageLstats := 0
	for _, lp := range stats.lstatPaths {
		if strings.HasPrefix(path.Base(lp), ".xops-stage-") {
			stageLstats++
		}
	}
	if !stageOpenedExcl || stageLstats != 1 {
		t.Fatalf("ExclusiveCreate must open stage with O_EXCL and skip pre-open LSTAT (only 1 LSTAT in RenameAtomic): excl=%v stageLstats=%d", stageOpenedExcl, stageLstats)
	}
}

func assertRealSingleDownload(t *testing.T, ctx context.Context, rig *realTransferE2ERig, payload []byte, wantDig security.Digest) {
	t.Helper()
	var dlRes transfer.SCPDownloadResult
	dlProg, err := runWithCollectedProgress(t, ctx, rig.srv, func(c context.Context, st *events.OperationStream) error {
		var dErr error
		dlRes, dErr = rig.svc.SCPDownload(c, transfer.SCPDownloadRequest{
			CallBase: rig.callBase(st), RemoteSource: mustE2ERemote(t, "/single.bin"),
			LocalRoot: rig.localRoot, LocalDest: mustE2ELocalDest(t, "dl/single.bin"),
			ChunkSize: 256 << 10, Concurrency: 4, PreserveTimes: true,
			ExpectedDigest: algebraic.Some(wantDig),
		})
		return dErr
	})
	if err != nil {
		t.Fatalf("real SCPDownload: %v", err)
	}
	if dlRes.BytesTransferred != int64(len(payload)) || !dlRes.Digest.OrElse(algebraic.Zero[security.Digest]()).Equal(wantDig) || !dlRes.ModTimePreserved {
		t.Fatalf("real SCPDownload unexpected result: %+v", dlRes)
	}
	if !bytes.Equal(rig.readLocalFile(t, "dl/single.bin"), payload) {
		t.Fatalf("downloaded local file bytes mismatch")
	}
	if len(dlProg) < 2 || dlProg[0].BytesTransferred() != 0 || dlProg[len(dlProg)-1].BytesTransferred() != uint64(len(payload)) {
		t.Fatalf("single download must emit immediate 0%% frame and converge to 100%%: len=%d", len(dlProg))
	}
}

func assertRealDownloadDigestMismatchDeletesStage(t *testing.T, ctx context.Context, rig *realTransferE2ERig) {
	t.Helper()
	badDig := security.DigestBytes([]byte("wrong-digest"))
	for _, resume := range []bool{false, true} {
		dirRel := fmt.Sprintf("dl_bad_%v", resume)
		_, dErr := rig.svc.SCPDownload(ctx, transfer.SCPDownloadRequest{
			CallBase: rig.callBase(nil), RemoteSource: mustE2ERemote(t, "/single.bin"),
			LocalRoot: rig.localRoot, LocalDest: mustE2ELocalDest(t, dirRel+"/out.bin"),
			Resume: resume, ExpectedDigest: algebraic.Some(badDig),
		})
		if !errors.Is(dErr, transfer.ErrDigestMismatch) {
			t.Fatalf("resume=%v expected ErrDigestMismatch, got %v", resume, dErr)
		}
		if stages := rig.listLocalStageFiles(t, dirRel); len(stages) != 0 {
			t.Fatalf("resume=%v staged file MUST be deleted on ExpectedDigest mismatch, leftover=%v", resume, stages)
		}
	}
}

func assertRealRecursiveUploadDownload(t *testing.T, ctx context.Context, rig *realTransferE2ERig) {
	t.Helper()
	const fileCount = 16
	wantData, totalBytes := seedRealRecursiveFixture(t, rig, fileCount)
	src, err := transfer.NewScopedUploadSource(rig.localRoot, mustE2ELocalDest(t, "rec_src"))
	if err != nil {
		t.Fatalf("NewScopedUploadSource: %v", err)
	}
	assertRealFreshRecursiveUpload(t, ctx, rig, src, fileCount, totalBytes)
	assertRealExistingRecursiveUpload(t, ctx, rig, src, fileCount)
	assertRealRecursiveDownload(t, ctx, rig, wantData, fileCount, totalBytes)
}

func seedRealRecursiveFixture(t *testing.T, rig *realTransferE2ERig, fileCount int) (map[string][]byte, uint64) {
	t.Helper()
	wantData := make(map[string][]byte, fileCount)
	var totalBytes uint64
	for i := range fileCount {
		var rel string
		switch i % 3 {
		case 1:
			rel = fmt.Sprintf("rec_src/sub1/f%02d.bin", i)
		case 2:
			rel = fmt.Sprintf("rec_src/sub1/sub2/f%02d.bin", i)
		default:
			rel = fmt.Sprintf("rec_src/f%02d.bin", i)
		}
		data := makeDeterministicE2EPayload(12000+i*137, byte(i+1))
		rig.writeLocalFile(t, rel, data)
		wantData[strings.TrimPrefix(rel, "rec_src/")] = data
		totalBytes += uint64(len(data))
	}
	return wantData, totalBytes
}

func assertRealFreshRecursiveUpload(t *testing.T, ctx context.Context, rig *realTransferE2ERig, src transfer.LocalUploadSource, fileCount int, totalBytes uint64) {
	t.Helper()
	rig.srv.resetStats()
	var freshRes transfer.SCPUploadResult
	freshProg, err := runWithCollectedProgress(t, ctx, rig.srv, func(c context.Context, st *events.OperationStream) error {
		var uErr error
		freshRes, uErr = rig.svc.SCPUpload(c, transfer.SCPUploadRequest{
			CallBase: rig.callBase(st), Source: src, RemoteDest: mustE2ERemote(t, "/fresh_tree"),
			Recursive: true, Concurrency: 4, OverwritePolicy: transfer.OverwriteForce,
		})
		return uErr
	})
	if err != nil || freshRes.FilesUploaded != fileCount || freshRes.DirsCreated != 3 {
		t.Fatalf("fresh recursive upload failed: res=%+v err=%v", freshRes, err)
	}
	freshStats := rig.srv.snapshotStats()
	if freshStats.fsyncCount != fileCount {
		t.Fatalf("fresh recursive upload fsyncCount=%d, want %d (1 per file)", freshStats.fsyncCount, fileCount)
	}
	// Exact LSTAT count: 2 on /fresh_tree (plan + root probe) + 2 per file (RenameAtomic src + dst).
	if len(freshStats.lstatPaths) != 2+2*fileCount {
		t.Fatalf("fresh recursive upload LSTAT count=%d, want %d (paths=%v)", len(freshStats.lstatPaths), 2+2*fileCount, freshStats.lstatPaths)
	}
	if len(freshProg) < 2 || freshProg[0].BytesTransferred() != 0 || freshProg[0].TotalBytes() != totalBytes ||
		freshProg[0].FilesCompleted() != 0 || freshProg[0].FilesTotal() != uint32(fileCount) || freshProg[0].FilePath() == "" {
		t.Fatalf("fresh recursive upload must emit immediate 0%% dir frame: len=%d first=%+v", len(freshProg), freshProg)
	}
}

func assertRealExistingRecursiveUpload(t *testing.T, ctx context.Context, rig *realTransferE2ERig, src transfer.LocalUploadSource, fileCount int) {
	t.Helper()
	rig.srv.resetStats()
	var promptOrder []string
	existRes, err := rig.svc.SCPUpload(ctx, transfer.SCPUploadRequest{
		CallBase: rig.callBase(nil), Source: src, RemoteDest: mustE2ERemote(t, "/fresh_tree"),
		Recursive: true, Concurrency: 4, OverwritePolicy: transfer.OverwriteAsk,
		OverwritePrompt: func(_ context.Context, target string, _ bool) (transfer.OverwriteDecision, error) {
			promptOrder = append(promptOrder, target)
			return transfer.OverwriteDecisionOverwrite, nil
		},
	})
	if err != nil || existRes.FilesUploaded != fileCount || len(promptOrder) != fileCount {
		t.Fatalf("existing-root recursive upload failed: res=%+v prompts=%d err=%v", existRes, len(promptOrder), err)
	}
	var secondOrder []string
	_, err = rig.svc.SCPUpload(ctx, transfer.SCPUploadRequest{
		CallBase: rig.callBase(nil), Source: src, RemoteDest: mustE2ERemote(t, "/fresh_tree"),
		Recursive: true, Concurrency: 4, OverwritePolicy: transfer.OverwriteAsk,
		OverwritePrompt: func(_ context.Context, target string, _ bool) (transfer.OverwriteDecision, error) {
			secondOrder = append(secondOrder, target)
			return transfer.OverwriteDecisionSkip, nil
		},
	})
	if err != nil || !slices.Equal(promptOrder, secondOrder) {
		t.Fatalf("existing-root overwrite prompt order not deterministic: err=%v\nfirst=%v\nsecond=%v", err, promptOrder, secondOrder)
	}
	existStats := rig.srv.snapshotStats()
	sub1Lstats, sub2Lstats := 0, 0
	for _, lp := range existStats.lstatPaths {
		switch lp {
		case "/fresh_tree/sub1":
			sub1Lstats++
		case "/fresh_tree/sub1/sub2":
			sub2Lstats++
		}
	}
	if sub1Lstats != 2 || sub2Lstats != 2 {
		t.Fatalf("subdir LSTATs across 2 runs = (%d, %d), want (2, 2) (no duplicate dir InspectUploadTarget)", sub1Lstats, sub2Lstats)
	}
}

func assertRealRecursiveDownload(t *testing.T, ctx context.Context, rig *realTransferE2ERig, wantData map[string][]byte, fileCount int, totalBytes uint64) {
	t.Helper()
	var dlRes transfer.SCPDownloadResult
	dlProg, err := runWithCollectedProgress(t, ctx, rig.srv, func(c context.Context, st *events.OperationStream) error {
		var dErr error
		dlRes, dErr = rig.svc.SCPDownload(c, transfer.SCPDownloadRequest{
			CallBase: rig.callBase(st), RemoteSource: mustE2ERemote(t, "/fresh_tree"),
			LocalRoot: rig.localRoot, LocalDest: mustE2ELocalDest(t, "rec_dl"),
			Recursive: true, Concurrency: 4,
		})
		return dErr
	})
	if err != nil || dlRes.FilesDownloaded != fileCount {
		t.Fatalf("recursive download failed: res=%+v err=%v", dlRes, err)
	}
	for rel, want := range wantData {
		if got := rig.readLocalFile(t, "rec_dl/"+rel); !bytes.Equal(got, want) {
			t.Fatalf("recursive download mismatch on %s", rel)
		}
	}
	if len(dlProg) < 2 || dlProg[0].BytesTransferred() != 0 || dlProg[0].TotalBytes() != totalBytes ||
		dlProg[0].FilesCompleted() != 0 || dlProg[0].FilesTotal() != uint32(fileCount) || dlProg[0].FilePath() == "" {
		t.Fatalf("recursive download must emit immediate 0%% dir frame: len=%d first=%+v", len(dlProg), dlProg)
	}
}

func assertRealResumeUploadAndDownload(t *testing.T, ctx context.Context, rig *realTransferE2ERig) {
	t.Helper()
	const chunkSz = int64(256 << 10)
	payload := makeDeterministicE2EPayload(int(4*chunkSz+1234), 11)
	wantDig := security.DigestBytes(payload)
	rig.writeLocalFile(t, "resume_src.bin", payload)
	src, err := transfer.NewScopedUploadSource(rig.localRoot, mustE2ELocalDest(t, "resume_src.bin"))
	if err != nil {
		t.Fatalf("NewScopedUploadSource: %v", err)
	}

	// Upload --resume (matching prefix): interrupt rename once to leave stage on server, truncate to 2 chunks, then resume.
	rig.srv.failRenameOnce.Store(true)
	if _, err := rig.svc.SCPUpload(ctx, transfer.SCPUploadRequest{
		CallBase: rig.callBase(nil), Source: src, RemoteDest: mustE2ERemote(t, "/res_match.bin"),
		ChunkSize: chunkSz, Concurrency: 4, Resume: true,
	}); err == nil {
		t.Fatalf("expected injected rename failure to leave stage for --resume")
	}
	stagePath, ok := rig.srv.findStagePath("/")
	if !ok {
		t.Fatalf("expected remote stage file preserved when Resume=true")
	}
	rig.srv.mutateFileData(stagePath, func(b []byte) []byte { return b[:2*chunkSz] })
	rig.srv.resetStats()
	resUpMatch, err := rig.svc.SCPUpload(ctx, transfer.SCPUploadRequest{
		CallBase: rig.callBase(nil), Source: src, RemoteDest: mustE2ERemote(t, "/res_match.bin"),
		ChunkSize: chunkSz, Concurrency: 4, Resume: true, ExpectedDigest: algebraic.Some(wantDig),
	})
	if err != nil || resUpMatch.ResumedBytes != 2*chunkSz || !resUpMatch.Digest.Equal(wantDig) {
		t.Fatalf("resume upload (matching prefix) failed: res=%+v err=%v", resUpMatch, err)
	}
	if stats := rig.srv.snapshotStats(); stats.fsyncCount != 1 {
		t.Fatalf("resume upload tail must call 1 fsync, got %d", stats.fsyncCount)
	}
	if got, _ := rig.srv.fileData("/res_match.bin"); !bytes.Equal(got, payload) {
		t.Fatalf("resume upload (matching prefix) content mismatch")
	}

	// Upload --resume (mid-prefix tampered rollback): tamper byte inside chunk 1 of a 3-chunk stage.
	rig.srv.failRenameOnce.Store(true)
	if _, err := rig.svc.SCPUpload(ctx, transfer.SCPUploadRequest{
		CallBase: rig.callBase(nil), Source: src, RemoteDest: mustE2ERemote(t, "/res_tamper.bin"),
		ChunkSize: chunkSz, Concurrency: 4, Resume: true,
	}); err == nil {
		t.Fatalf("expected injected rename failure for tamper test")
	}
	stageTamper, ok := rig.srv.findStagePath("/")
	if !ok {
		t.Fatalf("expected remote stage file for tamper test")
	}
	rig.srv.mutateFileData(stageTamper, func(b []byte) []byte {
		out := append([]byte(nil), b[:3*chunkSz]...)
		out[chunkSz+100] ^= 0xFF
		return out
	})
	resUpTamper, err := rig.svc.SCPUpload(ctx, transfer.SCPUploadRequest{
		CallBase: rig.callBase(nil), Source: src, RemoteDest: mustE2ERemote(t, "/res_tamper.bin"),
		ChunkSize: chunkSz, Concurrency: 4, Resume: true, ExpectedDigest: algebraic.Some(wantDig),
	})
	if err != nil || resUpTamper.ResumedBytes != chunkSz || !resUpTamper.Digest.Equal(wantDig) {
		t.Fatalf("resume upload (tampered prefix rollback) failed: res=%+v err=%v", resUpTamper, err)
	}
	if got, _ := rig.srv.fileData("/res_tamper.bin"); !bytes.Equal(got, payload) {
		t.Fatalf("resume upload (tampered prefix) content mismatch")
	}

	// Download --resume (matching prefix): fail read after 2 chunks to leave real OS stage file, then resume.
	rig.srv.failReadAfter.Store(2 * chunkSz)
	if _, err := rig.svc.SCPDownload(ctx, transfer.SCPDownloadRequest{
		CallBase: rig.callBase(nil), RemoteSource: mustE2ERemote(t, "/res_match.bin"),
		LocalRoot: rig.localRoot, LocalDest: mustE2ELocalDest(t, "dl_res_match/out.bin"),
		ChunkSize: chunkSz, Concurrency: 4, Resume: true,
	}); err == nil {
		t.Fatalf("expected interrupted download to leave local stage")
	}
	rig.srv.failReadAfter.Store(0)
	if stages := rig.listLocalStageFiles(t, "dl_res_match"); len(stages) != 1 {
		t.Fatalf("expected 1 preserved local stage file, got %v", stages)
	}
	resDlMatch, err := rig.svc.SCPDownload(ctx, transfer.SCPDownloadRequest{
		CallBase: rig.callBase(nil), RemoteSource: mustE2ERemote(t, "/res_match.bin"),
		LocalRoot: rig.localRoot, LocalDest: mustE2ELocalDest(t, "dl_res_match/out.bin"),
		ChunkSize: chunkSz, Concurrency: 4, Resume: true, ExpectedDigest: algebraic.Some(wantDig),
	})
	if err != nil || resDlMatch.ResumedBytes == 0 || !resDlMatch.Digest.OrElse(algebraic.Zero[security.Digest]()).Equal(wantDig) {
		t.Fatalf("resume download (matching prefix) failed: res=%+v err=%v", resDlMatch, err)
	}
	if !bytes.Equal(rig.readLocalFile(t, "dl_res_match/out.bin"), payload) {
		t.Fatalf("resume download (matching prefix) content mismatch")
	}

	// Download --resume (mid-prefix tampered rollback): interrupt after 3 chunks, corrupt chunk 1 in real OS stage file, then resume without ExpectedDigest so verifyLocalResumePrefix runs.
	rig.srv.failReadAfter.Store(3 * chunkSz)
	if _, err := rig.svc.SCPDownload(ctx, transfer.SCPDownloadRequest{
		CallBase: rig.callBase(nil), RemoteSource: mustE2ERemote(t, "/res_match.bin"),
		LocalRoot: rig.localRoot, LocalDest: mustE2ELocalDest(t, "dl_res_tamper/out.bin"),
		ChunkSize: chunkSz, Concurrency: 4, Resume: true,
	}); err == nil {
		t.Fatalf("expected interrupted download for tamper test")
	}
	rig.srv.failReadAfter.Store(0)
	tamperStages := rig.listLocalStageFiles(t, "dl_res_tamper")
	if len(tamperStages) != 1 {
		t.Fatalf("expected 1 local stage file for tamper test, got %v", tamperStages)
	}
	// Overwrite stage with 3 chunks where chunk 1 has a corrupted byte.
	corrupted := append([]byte(nil), payload[:3*chunkSz]...)
	corrupted[chunkSz+100] ^= 0xFF
	rig.writeLocalFile(t, "dl_res_tamper/"+tamperStages[0], corrupted)
	resDlTamper, err := rig.svc.SCPDownload(ctx, transfer.SCPDownloadRequest{
		CallBase: rig.callBase(nil), RemoteSource: mustE2ERemote(t, "/res_match.bin"),
		LocalRoot: rig.localRoot, LocalDest: mustE2ELocalDest(t, "dl_res_tamper/out.bin"),
		ChunkSize: chunkSz, Concurrency: 4, Resume: true,
	})
	if err != nil || resDlTamper.ResumedBytes != chunkSz || !resDlTamper.Digest.OrElse(algebraic.Zero[security.Digest]()).Equal(wantDig) {
		t.Fatalf("resume download (tampered prefix rollback) failed: res=%+v err=%v", resDlTamper, err)
	}
	if !bytes.Equal(rig.readLocalFile(t, "dl_res_tamper/out.bin"), payload) {
		t.Fatalf("resume download (tampered prefix) content mismatch")
	}
}
