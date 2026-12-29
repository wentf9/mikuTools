package sftp

import (
	"sync"
	"sync/atomic"
)

const (
	// smallFrameBufCap 覆盖控制包及常规 SFTP 状态回复帧（<= 4 KiB）。
	smallFrameBufCap = 4 * 1024
	// largeFrameBufCap 覆盖最大数据块（256 KiB）加协议帧头与句柄余量。
	largeFrameBufCap = maxChunkBytes + 4*1024

	// smallFramePoolCap 与 largeFramePoolCap 为单 Client 有界空闲链表容量。
	// 活跃连接使用有界通道而非 sync.Pool，避免上游 ssh 收包分配触发 GC 时
	// 反复清空大帧缓冲池；Client 关闭时通过 drain() 立即释放全部滞留内存。
	smallFramePoolCap = 16
	largeFramePoolCap = 24
)

// frameBufPool 为单个 Client 持有的分档有界帧缓冲池，避免包级可变全局变量（xopsvet/noimplicit）。
// 仅在调用方确保无其他协程持有切片引用且底层读写已完成返回后才允许归还。
// 内部通道永不关闭，保证并发或关闭后迟到的 put 永不 panic。
type frameBufPool struct {
	initOnce sync.Once
	small    chan *[]byte
	large    chan *[]byte
	drained  atomic.Bool
}

func (p *frameBufPool) init() {
	if p == nil {
		return
	}
	p.initOnce.Do(func() {
		p.small = make(chan *[]byte, smallFramePoolCap)
		p.large = make(chan *[]byte, largeFramePoolCap)
	})
}

func (p *frameBufPool) get(minCap int) *[]byte {
	if minCap <= smallFrameBufCap {
		if p != nil && !p.drained.Load() {
			p.init()
			if bp := popFrameBuf(p.small, smallFrameBufCap); bp != nil {
				return bp
			}
		}
		b := make([]byte, 0, smallFrameBufCap)
		return &b
	}
	if minCap <= largeFrameBufCap {
		if p != nil && !p.drained.Load() {
			p.init()
			if bp := popFrameBuf(p.large, largeFrameBufCap); bp != nil {
				return bp
			}
		}
		b := make([]byte, 0, largeFrameBufCap)
		return &b
	}
	b := make([]byte, 0, minCap)
	return &b
}

func (p *frameBufPool) put(bp *[]byte) {
	if p == nil || bp == nil || p.drained.Load() {
		return
	}
	var ch chan *[]byte
	switch cap(*bp) {
	case smallFrameBufCap:
		p.init()
		ch = p.small
	case largeFrameBufCap:
		p.init()
		ch = p.large
	default:
		return
	}
	*bp = (*bp)[:0]
	select {
	case ch <- bp:
		if p.drained.Load() {
			drainFrameBufChan(ch)
		}
	default:
	}
}

// drain 永久清空并停用缓冲池（不关闭通道），确保 Client 关闭后不再滞留帧缓冲，
// 且并发或迟到的 put 永不 panic 或重新填充。
func (p *frameBufPool) drain() {
	if p == nil {
		return
	}
	p.drained.Store(true)
	p.init()
	drainFrameBufChan(p.small)
	drainFrameBufChan(p.large)
}

func popFrameBuf(ch chan *[]byte, tierCap int) *[]byte {
	select {
	case bp := <-ch:
		if bp != nil && cap(*bp) == tierCap {
			*bp = (*bp)[:0]
			return bp
		}
	default:
	}
	return nil
}

func drainFrameBufChan(ch chan *[]byte) {
	if ch == nil {
		return
	}
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}
