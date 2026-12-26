package zmodem

import (
	"strings"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
)

const displayUnnamedFallback = "<unnamed>"

// SanitizeRemoteFilename validates a single-component remote filename received in a ZFILE offer.
// It fails closed on empty/whitespace-only names, path separators ('/' or '\'), traversal segments
// ('.', '..'), invalid UTF-8, NUL/control/format/Bidi characters, names > 255 bytes, and
// platform-forbidden Windows characters/reserved device names/trailing dot or space.
func SanitizeRemoteFilename(raw string, flavor pathalg.LocalPathFlavor) (pathalg.LocalRootedDest, error) {
	if !flavor.IsValid() {
		return algebraic.Zero[pathalg.LocalRootedDest](), domi18n.EF(
			ErrInvalidFilename,
			domi18n.KeyCommonFieldValueInvalid,
			domi18n.Str("field", "local_path_flavor"),
		)
	}
	if raw == "" || strings.TrimSpace(raw) == "" {
		return algebraic.Zero[pathalg.LocalRootedDest](), domi18n.EF(
			ErrInvalidFilename,
			domi18n.KeyCommonFieldEmpty,
			domi18n.Str("field", "filename"),
		)
	}
	dest, err := pathalg.LocalRootedDestFromComponentsFor(flavor, raw)
	if err != nil {
		return algebraic.Zero[pathalg.LocalRootedDest](), domi18n.WrapSentinel(ErrInvalidFilename, err)
	}
	return dest, nil
}

// DisplaySafeName strips ANSI/VT escape sequences, C0/C1 control characters, invalid UTF-8,
// and Unicode format/Bidi spoofing characters from an untrusted remote filename before display.
func DisplaySafeName(raw string) string {
	cleaned := security.StripTerminalEscapes(raw, security.TerminalStripOptions{
		MaxBytes: MaxDisplayNameBytes,
	})
	if strings.TrimSpace(cleaned) == "" {
		return displayUnnamedFallback
	}
	return cleaned
}

type FileMetaSpec struct {
	Name           pathalg.LocalRootedDest
	RawName        string
	Size           algebraic.Option[uint64]
	ModTime        algebraic.Option[time.Time]
	Mode           algebraic.Option[uint32]
	RemainingFiles algebraic.Option[uint32]
	RemainingBytes algebraic.Option[uint64]
}

// FileMeta is a validated, immutable ZMODEM file offer descriptor.
//
//xops:opaque
//xops:failclosed
type FileMeta struct {
	name           pathalg.LocalRootedDest
	rawName        string
	size           algebraic.Option[uint64]
	modTime        algebraic.Option[time.Time]
	mode           algebraic.Option[uint32]
	remainingFiles algebraic.Option[uint32]
	remainingBytes algebraic.Option[uint64]
	valid          bool
}

func NewFileMeta(spec FileMetaSpec) (FileMeta, error) {
	if !spec.Name.IsValid() || spec.Name.Depth() != 1 {
		return FileMeta{}, domi18n.EF(
			ErrInvalidFilename,
			domi18n.KeyCommonFieldValueInvalid,
			domi18n.Str("field", "name"),
		)
	}
	rawName := spec.RawName
	if rawName == "" {
		rawName = spec.Name.String()
	}
	if len(rawName) > MaxRawFilenameBytes {
		return FileMeta{}, domi18n.EF(
			ErrInvalidFilename,
			domi18n.KeyCommonSizeLimit,
			domi18n.Str("kind", "raw_filename"),
			domi18n.Int("size", len(rawName)),
			domi18n.Int("limit", MaxRawFilenameBytes),
		)
	}
	modTime := algebraic.None[time.Time]()
	if mt, ok := spec.ModTime.Get(); ok {
		if mt.IsZero() || !security.IsValidRFC3339Time(mt) {
			return FileMeta{}, domi18n.EF(
				ErrInvalidConfig,
				domi18n.KeyCommonFieldValueInvalid,
				domi18n.Str("field", "mod_time"),
			)
		}
		modTime = algebraic.Some(mt.UTC().Round(0))
	}
	return FileMeta{
		name:           spec.Name,
		rawName:        rawName,
		size:           spec.Size,
		modTime:        modTime,
		mode:           spec.Mode,
		remainingFiles: spec.RemainingFiles,
		remainingBytes: spec.RemainingBytes,
		valid:          true,
	}, nil
}

func (m FileMeta) IsValid() bool {
	if !m.valid || !m.name.IsValid() || m.name.Depth() != 1 || m.rawName == "" || len(m.rawName) > MaxRawFilenameBytes {
		return false
	}
	if mt, ok := m.modTime.Get(); ok && (mt.IsZero() || !security.IsValidRFC3339Time(mt)) {
		return false
	}
	return true
}

func (m FileMeta) IsZero() bool { return !m.IsValid() }
func (m FileMeta) Name() pathalg.LocalRootedDest {
	return algebraic.OrZero(m.IsValid(), m.name)
}
func (m FileMeta) RawName() string {
	return algebraic.OrZero(m.IsValid(), m.rawName)
}
func (m FileMeta) DisplayName() string {
	if !m.IsValid() {
		return displayUnnamedFallback
	}
	return DisplaySafeName(m.rawName)
}
func (m FileMeta) Size() algebraic.Option[uint64] {
	return algebraic.OrZero(m.IsValid(), m.size)
}
func (m FileMeta) ModTime() algebraic.Option[time.Time] {
	return algebraic.OrZero(m.IsValid(), m.modTime)
}
func (m FileMeta) Mode() algebraic.Option[uint32] {
	return algebraic.OrZero(m.IsValid(), m.mode)
}
func (m FileMeta) RemainingFiles() algebraic.Option[uint32] {
	return algebraic.OrZero(m.IsValid(), m.remainingFiles)
}
func (m FileMeta) RemainingBytes() algebraic.Option[uint64] {
	return algebraic.OrZero(m.IsValid(), m.remainingBytes)
}

func (m FileMeta) Equal(o FileMeta) bool {
	return m.IsValid() && o.IsValid() &&
		m.name.Equal(o.name) &&
		m.rawName == o.rawName &&
		algebraic.EqualOption(m.size, o.size) &&
		optTimeEqual(m.modTime, o.modTime) &&
		algebraic.EqualOption(m.mode, o.mode) &&
		algebraic.EqualOption(m.remainingFiles, o.remainingFiles) &&
		algebraic.EqualOption(m.remainingBytes, o.remainingBytes)
}

func optTimeEqual(a, b algebraic.Option[time.Time]) bool {
	va, okA := a.Get()
	vb, okB := b.Get()
	return okA == okB && (!okA || va.Equal(vb))
}
