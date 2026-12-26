package zmodem

import (
	"errors"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
)

var (
	ErrInvalidConfig        = domi18n.Sentinel(domi18n.KeyZModemInvalidConfig)
	ErrInvalidFilename      = domi18n.Sentinel(domi18n.KeyZModemInvalidFilename)
	ErrDisabled             = domi18n.Sentinel(domi18n.KeyZModemDisabled)
	ErrAborted              = domi18n.Sentinel(domi18n.KeyZModemAborted)
	ErrProtocol             = domi18n.Sentinel(domi18n.KeyZModemProtocol)
	ErrChecksum             = domi18n.Sentinel(domi18n.KeyZModemChecksum)
	ErrTimeout              = domi18n.Sentinel(domi18n.KeyZModemTimeout)
	ErrRejected             = domi18n.Sentinel(domi18n.KeyZModemRejected)
	ErrNoFilesSelected      = domi18n.Sentinel(domi18n.KeyZModemNoFilesSelected)
	ErrUnsupportedDirectTTY = domi18n.Sentinel(domi18n.KeyZModemUnsupportedDirectTTY)
	ErrLimitExceeded        = domi18n.Sentinel(domi18n.KeyZModemLimitExceeded)
	ErrResumeOffsetOverflow = domi18n.Sentinel(domi18n.KeyZModemResumeOffsetOverflow)
	ErrNilReceiver          = errors.New("zmodem: unmarshal receiver must not be nil")
)
