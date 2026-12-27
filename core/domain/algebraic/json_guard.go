package algebraic

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"

	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
)

// RejectJSONNull rejects top-level JSON null while preserving syntax errors on malformed prefixes.
func RejectJSONNull(dec *jsontext.Decoder, baseErr error) (bool, error) {
	if dec.PeekKind() != 'n' {
		return false, nil
	}
	if _, err := dec.ReadToken(); err != nil {
		return true, err
	}
	return true, domi18n.EF(baseErr, domi18n.KeyCommonJSONNullForbidden)
}

// DecodeJSONNoNull decodes a non-null JSON value into dst using opts, rejecting top-level JSON null with baseErr.
//
//go:noinline
func DecodeJSONNoNull(
	dec *jsontext.Decoder,
	dst any,
	nilErr, baseErr error,
	opts ...jsonv2.Options,
) error {
	if dec == nil || dst == nil {
		return nilErr
	}
	if isNull, err := RejectJSONNull(dec, baseErr); isNull {
		return err
	}
	return jsonv2.UnmarshalDecode(dec, dst, opts...)
}

func UnmarshalJSONNoNull[T, W any](
	dst *T,
	dec *jsontext.Decoder,
	nilErr, baseErr error,
	build func(W) (T, error),
	opts ...jsonv2.Options,
) error {
	if dst == nil || dec == nil {
		return nilErr
	}
	var zero T
	*dst = zero
	var wire W
	if err := DecodeJSONNoNull(dec, &wire, nilErr, baseErr, opts...); err != nil {
		return err
	}
	parsed, err := build(wire)
	if err != nil {
		return err
	}
	*dst = parsed
	return nil
}

//go:noinline
func writeJSONNull(enc *jsontext.Encoder) error {
	return enc.WriteToken(jsontext.Null)
}

//go:noinline
func marshalJSONVal(enc *jsontext.Encoder, v any) error {
	return jsonv2.MarshalEncode(enc, v)
}

//go:noinline
func unmarshalOptionalJSON(dec *jsontext.Decoder, dst any) (bool, error) {
	if dec == nil {
		return false, ErrNilReceiver
	}
	if dec.PeekKind() == 'n' {
		if _, err := dec.ReadToken(); err != nil {
			return false, err
		}
		return false, nil
	}
	if err := jsonv2.UnmarshalDecode(dec, dst); err != nil {
		return false, err
	}
	return true, nil
}

//go:noinline
func unmarshalNonEmptyJSON(dec *jsontext.Decoder, dst any) error {
	if dec == nil {
		return ErrNilReceiver
	}
	if dec.PeekKind() == 'n' {
		if _, err := dec.ReadToken(); err != nil {
			return err
		}
		return ErrEmptySlice
	}
	return jsonv2.UnmarshalDecode(dec, dst)
}
