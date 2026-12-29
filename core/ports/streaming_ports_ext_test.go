package ports_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"math"
	"testing"

	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/ports"
)

type stubPipelinedRemoteFS struct {
	data        []byte
	lastOptions ports.StreamTransferOptions
}

func (s *stubPipelinedRemoteFS) StreamUploadRange(
	ctx context.Context,
	p pathalg.RemotePath,
	startOffset int64,
	//xops:borrowed
	r io.Reader,
	length int64,
	opts ports.StreamTransferOptions,
) error {
	if ctx == nil {
		return ports.ErrNilContext
	}
	if !p.IsValid() || startOffset < 0 || length < 0 || startOffset > math.MaxInt64-length || r == nil {
		return ports.ErrInvalidArgument
	}
	s.lastOptions = opts
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.EOF) {
			return io.ErrUnexpectedEOF
		}
		return err
	}
	end := int(startOffset + length)
	if len(s.data) < end {
		grown := make([]byte, end)
		copy(grown, s.data)
		s.data = grown
	}
	copy(s.data[startOffset:end], buf)
	if opts.OnProgress != nil && length > 0 {
		opts.OnProgress(length)
	}
	return nil
}

func (s *stubPipelinedRemoteFS) StreamDownloadRange(
	ctx context.Context,
	p pathalg.RemotePath,
	startOffset int64,
	//xops:borrowed
	dst io.Writer,
	length int64,
	opts ports.StreamTransferOptions,
) (int64, error) {
	if ctx == nil {
		return 0, ports.ErrNilContext
	}
	if !p.IsValid() || startOffset < 0 || length < 0 || startOffset > math.MaxInt64-length || dst == nil {
		return 0, ports.ErrInvalidArgument
	}
	s.lastOptions = opts
	if length == 0 {
		return 0, nil
	}
	if startOffset >= int64(len(s.data)) {
		return 0, io.EOF
	}
	avail := s.data[startOffset:]
	eof := false
	if int64(len(avail)) > length {
		avail = avail[:length]
	} else if int64(len(avail)) < length {
		eof = true
	}
	n, err := dst.Write(avail)
	if err != nil {
		return int64(n), err
	}
	if opts.OnProgress != nil && n > 0 {
		opts.OnProgress(int64(n))
	}
	if eof {
		return int64(n), io.EOF
	}
	return int64(n), nil
}

type stubStreamingStagedWriter struct {
	buf       bytes.Buffer
	offset    int64
	perm      fs.FileMode
	committed bool
}

//xops:syncclosure
//xops:borrowed
func (s *stubStreamingStagedWriter) WithStagedFileWriter(
	dest pathalg.LocalRootedDest,
	offset int64,
	perm fs.FileMode,
	fn func(w io.Writer) error,
) error {
	if fn == nil {
		return ports.ErrNilCallback
	}
	if !dest.IsValid() || offset < 0 || perm == 0 || perm != perm.Perm() {
		return ports.ErrInvalidArgument
	}
	s.offset = offset
	s.perm = perm
	err := fn(&s.buf)
	s.committed = true
	return err
}

//xops:syncclosure
//xops:borrowed
func withBorrowedTestReader(payload []byte, fn func(r io.Reader) error) error {
	return fn(bytes.NewReader(payload))
}

func TestStreamingOptionalCapabilities_ContractsAndBorrowedFlows(t *testing.T) {
	var (
		_ ports.PipelinedRemoteFS     = (*stubPipelinedRemoteFS)(nil)
		_ ports.StreamingStagedWriter = (*stubStreamingStagedWriter)(nil)
	)

	rfs := &stubPipelinedRemoteFS{}
	var prfs ports.PipelinedRemoteFS = rfs
	sw := &stubStreamingStagedWriter{}
	var staged ports.StreamingStagedWriter = sw

	remotePath, err := pathalg.ParseRemotePath("/tmp/stage.part")
	if err != nil {
		t.Fatalf("ParseRemotePath: %v", err)
	}
	localDest, err := pathalg.ParseLocalRootedDest("stage.part")
	if err != nil {
		t.Fatalf("ParseLocalRootedDest: %v", err)
	}

	payload := []byte("pipelined-streaming-contract-check")
	var uploadedDelta int64
	uploadHash := sha256.New()
	err = withBorrowedTestReader(payload, func(r io.Reader) error {
		tee := io.TeeReader(io.LimitReader(r, int64(len(payload))), uploadHash)
		return prfs.StreamUploadRange(
			context.Background(),
			remotePath,
			0,
			tee,
			int64(len(payload)),
			ports.StreamTransferOptions{
				MaxInFlight:     16,
				ExclusiveCreate: true,
				OnProgress: func(delta int64) {
					uploadedDelta += delta
				},
			},
		)
	})
	if err != nil {
		t.Fatalf("StreamUploadRange: %v", err)
	}
	if uploadedDelta != int64(len(payload)) || !rfs.lastOptions.ExclusiveCreate || rfs.lastOptions.MaxInFlight != 16 {
		t.Fatalf("upload progress/opts mismatch: delta=%d opts=%+v", uploadedDelta, rfs.lastOptions)
	}

	var downloadedDelta int64
	downloadHash := sha256.New()
	err = staged.WithStagedFileWriter(localDest, 0, 0o600, func(w io.Writer) error {
		dst := io.MultiWriter(w, downloadHash)
		n, dErr := prfs.StreamDownloadRange(
			context.Background(),
			remotePath,
			0,
			dst,
			int64(len(payload)),
			ports.StreamTransferOptions{
				OnProgress: func(delta int64) {
					downloadedDelta += delta
				},
			},
		)
		if dErr != nil {
			return dErr
		}
		if n != int64(len(payload)) {
			t.Fatalf("StreamDownloadRange n=%d want=%d", n, len(payload))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithStagedFileWriter: %v", err)
	}
	if !sw.committed || sw.perm != 0o600 || downloadedDelta != int64(len(payload)) {
		t.Fatalf("staged writer state mismatch: committed=%v perm=%#o delta=%d", sw.committed, sw.perm, downloadedDelta)
	}
	if !bytes.Equal(sw.buf.Bytes(), payload) {
		t.Fatalf("downloaded payload mismatch: got=%q want=%q", sw.buf.Bytes(), payload)
	}
	if !bytes.Equal(uploadHash.Sum(nil), downloadHash.Sum(nil)) {
		t.Fatalf("inline sha256 mismatch between upload and download")
	}

	var tail bytes.Buffer
	gotTail, eofErr := prfs.StreamDownloadRange(context.Background(), remotePath, int64(len(payload)-5), &tail, 16, ports.StreamTransferOptions{})
	if !errors.Is(eofErr, io.EOF) || gotTail != 5 || tail.String() != "check" {
		t.Fatalf("early EOF mismatch: n=%d err=%v data=%q", gotTail, eofErr, tail.String())
	}

	if uErr := prfs.StreamUploadRange(context.Background(), remotePath, 0, bytes.NewReader(nil), 4, ports.StreamTransferOptions{}); !errors.Is(uErr, io.ErrUnexpectedEOF) {
		t.Fatalf("short upload reader = %v, want io.ErrUnexpectedEOF", uErr)
	}
	if wErr := staged.WithStagedFileWriter(localDest, 0, 0o600, nil); !errors.Is(wErr, ports.ErrNilCallback) {
		t.Fatalf("nil callback = %v, want ErrNilCallback", wErr)
	}
	if wErr := staged.WithStagedFileWriter(localDest, -1, 0o600, func(io.Writer) error { return nil }); !errors.Is(wErr, ports.ErrInvalidArgument) {
		t.Fatalf("negative offset = %v, want ErrInvalidArgument", wErr)
	}
	if wErr := staged.WithStagedFileWriter(localDest, 0, fs.ModeSetuid|0o600, func(io.Writer) error { return nil }); !errors.Is(wErr, ports.ErrInvalidArgument) {
		t.Fatalf("special perm bits = %v, want ErrInvalidArgument", wErr)
	}
}
