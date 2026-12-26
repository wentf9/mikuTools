// Package zmodem implements the core ZMODEM file transfer usecase service,
// safe local filesystem sink/source adapters, remote SSH rz/sz command
// orchestration, and standalone local stdio rz/sz execution.
package zmodem

import (
	"context"
	"errors"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
)

var (
	ErrNilContext            = domi18n.Sentinel(domi18n.KeyCommonNilContext)
	ErrInvalidConfig         = domzmodem.ErrInvalidConfig
	ErrServiceNotInitialized = domi18n.Sentinel(domi18n.KeyCommonNotInitialized)
	ErrInvalidRequest        = domi18n.Sentinel(domi18n.KeyCommonInvalidArgument)
)

func mapProtoErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	for _, m := range [...]struct {
		src error
		dst error
	}{
		{zproto.ErrResumeOffsetOverflow, domzmodem.ErrResumeOffsetOverflow},
		{zproto.ErrLimitExceeded, domzmodem.ErrLimitExceeded},
		{zproto.ErrChecksum, domzmodem.ErrChecksum},
		{zproto.ErrTimeout, domzmodem.ErrTimeout},
		{zproto.ErrAborted, domzmodem.ErrAborted},
		{zproto.ErrRejected, domzmodem.ErrRejected},
		{zproto.ErrInvalidConfig, domzmodem.ErrInvalidConfig},
		{zproto.ErrProtocol, domzmodem.ErrProtocol},
	} {
		if errors.Is(err, m.src) {
			if errors.Is(err, m.dst) {
				return err
			}
			return domi18n.WrapSentinel(m.dst, err)
		}
	}
	return err
}
