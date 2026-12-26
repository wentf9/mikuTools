package zmodem

import (
	"encoding"
	"strings"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
)

var (
	_ encoding.TextAppender    = OverwriteMode(0)
	_ encoding.TextMarshaler   = OverwriteMode(0)
	_ encoding.TextUnmarshaler = (*OverwriteMode)(nil)
	_ encoding.TextAppender    = FilePickerMode(0)
	_ encoding.TextMarshaler   = FilePickerMode(0)
	_ encoding.TextUnmarshaler = (*FilePickerMode)(nil)
	_ encoding.TextAppender    = Direction(0)
	_ encoding.TextMarshaler   = Direction(0)
	_ encoding.TextUnmarshaler = (*Direction)(nil)
)

// OverwriteMode defines conflict resolution policy when a received file already exists locally.
//
//xops:opaque
//xops:failclosed
type OverwriteMode uint8

const (
	OverwriteInvalid OverwriteMode = iota
	OverwriteAsk
	OverwriteNoClobber
	OverwriteRename
	OverwriteForce
	OverwriteResume
)

func (m OverwriteMode) IsValid() bool { return m >= OverwriteAsk && m <= OverwriteResume }
func (m OverwriteMode) IsZero() bool  { return m == OverwriteInvalid }

func (m OverwriteMode) String() string {
	switch m {
	case OverwriteAsk:
		return "ask"
	case OverwriteNoClobber:
		return "no_clobber"
	case OverwriteRename:
		return "rename"
	case OverwriteForce:
		return "force"
	case OverwriteResume:
		return "resume"
	default:
		return "invalid"
	}
}

func ParseOverwriteMode(raw string) (OverwriteMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "ask":
		return OverwriteAsk, nil
	case "no_clobber", "no-clobber", "noclobber":
		return OverwriteNoClobber, nil
	case "rename":
		return OverwriteRename, nil
	case "force":
		return OverwriteForce, nil
	case "resume":
		return OverwriteResume, nil
	default:
		return OverwriteInvalid, domi18n.EF(
			ErrInvalidConfig,
			domi18n.KeyCommonFieldInvalid,
			domi18n.Str("field", "overwrite"),
			domi18n.BoundStr("value", raw),
		)
	}
}

func (m OverwriteMode) AppendText(b []byte) ([]byte, error) {
	if !m.IsValid() {
		return nil, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "overwrite"))
	}
	return append(b, m.String()...), nil
}

func (m OverwriteMode) MarshalText() ([]byte, error) { return m.AppendText(nil) }

func (m *OverwriteMode) UnmarshalText(text []byte) error {
	if m == nil {
		return ErrNilReceiver
	}
	v, err := ParseOverwriteMode(string(text))
	if err != nil {
		*m = OverwriteInvalid
		return err
	}
	*m = v
	return nil
}

// FilePickerMode selects the preferred local file picker tier for remote rz upload triggers.
//
//xops:opaque
//xops:failclosed
type FilePickerMode uint8

const (
	FilePickerInvalid FilePickerMode = iota
	FilePickerAuto
	FilePickerNative
	FilePickerTUI
	FilePickerPrompt
)

func (m FilePickerMode) IsValid() bool { return m >= FilePickerAuto && m <= FilePickerPrompt }
func (m FilePickerMode) IsZero() bool  { return m == FilePickerInvalid }

func (m FilePickerMode) String() string {
	switch m {
	case FilePickerAuto:
		return "auto"
	case FilePickerNative:
		return "native"
	case FilePickerTUI:
		return "tui"
	case FilePickerPrompt:
		return "prompt"
	default:
		return "invalid"
	}
}

func ParseFilePickerMode(raw string) (FilePickerMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto":
		return FilePickerAuto, nil
	case "native":
		return FilePickerNative, nil
	case "tui":
		return FilePickerTUI, nil
	case "prompt":
		return FilePickerPrompt, nil
	default:
		return FilePickerInvalid, domi18n.EF(
			ErrInvalidConfig,
			domi18n.KeyCommonFieldInvalid,
			domi18n.Str("field", "file_picker"),
			domi18n.BoundStr("value", raw),
		)
	}
}

func (m FilePickerMode) AppendText(b []byte) ([]byte, error) {
	if !m.IsValid() {
		return nil, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "file_picker"))
	}
	return append(b, m.String()...), nil
}

func (m FilePickerMode) MarshalText() ([]byte, error) { return m.AppendText(nil) }

func (m *FilePickerMode) UnmarshalText(text []byte) error {
	if m == nil {
		return ErrNilReceiver
	}
	v, err := ParseFilePickerMode(string(text))
	if err != nil {
		*m = FilePickerInvalid
		return err
	}
	*m = v
	return nil
}

// Direction classifies a ZMODEM transfer as local-to-remote send or remote-to-local receive.
//
//xops:opaque
//xops:failclosed
type Direction uint8

const (
	DirectionInvalid Direction = iota
	DirectionSend
	DirectionReceive
)

func (d Direction) IsValid() bool { return d == DirectionSend || d == DirectionReceive }
func (d Direction) IsZero() bool  { return d == DirectionInvalid }

func (d Direction) String() string {
	switch d {
	case DirectionSend:
		return "send"
	case DirectionReceive:
		return "receive"
	default:
		return "invalid"
	}
}

func ParseDirection(raw string) (Direction, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "send":
		return DirectionSend, nil
	case "receive", "recv":
		return DirectionReceive, nil
	default:
		return DirectionInvalid, domi18n.EF(
			ErrInvalidConfig,
			domi18n.KeyCommonFieldInvalid,
			domi18n.Str("field", "direction"),
			domi18n.BoundStr("value", raw),
		)
	}
}

func (d Direction) AppendText(b []byte) ([]byte, error) {
	if !d.IsValid() {
		return nil, domi18n.EF(ErrInvalidConfig, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "direction"))
	}
	return append(b, d.String()...), nil
}

func (d Direction) MarshalText() ([]byte, error) { return d.AppendText(nil) }

func (d *Direction) UnmarshalText(text []byte) error {
	if d == nil {
		return ErrNilReceiver
	}
	v, err := ParseDirection(string(text))
	if err != nil {
		*d = DirectionInvalid
		return err
	}
	*d = v
	return nil
}
