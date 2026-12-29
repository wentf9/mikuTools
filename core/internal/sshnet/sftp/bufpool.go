package sftp

import "sync"

const (
	// smallFrameBufCap 覆盖控制包及常规 SFTP 状态回复帧（<= 4 KiB）。
	smallFrameBufCap = 4 * 1024
	// largeFrameBufCap 覆盖最大数据块（256 KiB）加协议帧头与句柄余量。
	largeFrameBufCap = maxChunkBytes + 4*1024
)

// frameBufPool 为单个 Client 持有的分档帧缓冲池，避免包级可变全局变量（xopsvet/noimplicit）。
// 仅在调用方确保无其他协程持有切片引用且底层读写已完成返回后才允许归还。
type frameBufPool struct {
	small sync.Pool
	large sync.Pool
}

func (p *frameBufPool) get(minCap int) *[]byte {
	if minCap <= smallFrameBufCap {
		if v := p.small.Get(); v != nil {
			if bp, ok := v.(*[]byte); ok && bp != nil && cap(*bp) >= smallFrameBufCap {
				*bp = (*bp)[:0]
				return bp
			}
		}
		b := make([]byte, 0, smallFrameBufCap)
		return &b
	}
	if minCap <= largeFrameBufCap {
		if v := p.large.Get(); v != nil {
			if bp, ok := v.(*[]byte); ok && bp != nil && cap(*bp) >= largeFrameBufCap {
				*bp = (*bp)[:0]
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
	if bp == nil {
		return
	}
	c := cap(*bp)
	*bp = (*bp)[:0]
	switch c {
	case smallFrameBufCap:
		p.small.Put(bp)
	case largeFrameBufCap:
		p.large.Put(bp)
	}
}
