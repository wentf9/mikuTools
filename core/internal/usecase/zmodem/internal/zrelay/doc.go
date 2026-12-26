// Package zrelay implements the three-stage single-ownership inline interactive
// SSH ZMODEM relay controller, coordinating zero-latency stream detection,
// cooked-mode file picking and download confirmation with a bounded remote
// heartbeat keeper, and raw-mode active transfer with cancelable Ctrl+C
// interruption, progress rendering, and Gate sub-audit recording.
package zrelay

import (
	"context"
	"io"
	"time"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/usecase/zmodem/internal/zproto"
	"github.com/wentf9/xops-cli/core/ports"
)

// ConfirmAction encodes an interactive operator confirmation verdict for an
// offered inline ZMODEM download file.
type ConfirmAction uint8

const (
	ConfirmInvalid ConfirmAction = iota
	ConfirmAccept
	ConfirmAcceptAll
	ConfirmSkip
	ConfirmAbort
)

// OverwriteAction encodes an interactive operator conflict resolution choice
// when an inline ZMODEM download target already exists locally.
type OverwriteAction uint8

const (
	OverwriteInvalid OverwriteAction = iota
	OverwriteReplace
	OverwriteRename
	OverwriteResume
	OverwriteSkip
	OverwriteReplaceAll
	OverwriteSkipAll
	OverwriteAbort
)

// ConfirmFunc prompts the operator in cooked terminal mode to accept, skip,
// accept-all, or abort an offered download file.
type ConfirmFunc func(ctx context.Context, meta domzmodem.FileMeta, destDir pathalg.LocalDir) (ConfirmAction, error)

// OverwriteFunc prompts the operator in cooked terminal mode how to resolve a
// local file conflict for an offered download file.
type OverwriteFunc func(ctx context.Context, meta domzmodem.FileMeta, existingSize int64, canResume bool) (OverwriteAction, error)

// AuditFileRecord captures sanitized per-file metadata recorded via Gate
// baseline sub-audits after inline ZMODEM transfers.
type AuditFileRecord struct {
	Direction        domzmodem.Direction
	FileName         string
	LocalPath        string
	BytesTransferred uint64
	TotalSize        uint64
	ResumedFrom      uint64
	Status           string
	Digest           algebraic.Option[security.Digest]
	Error            string
}

// UploadBatch holds prepared local files ready for a zproto.Sender pass.
type UploadBatch interface {
	Sources() []zproto.SendSource
	TotalBytes() uint64
	Finalize(ctx context.Context, protoResults []zproto.FileResult, dur time.Duration) []AuditFileRecord
	Release()
}

// DownloadSession bridges zproto.Receiver file callbacks to safe local storage.
type DownloadSession interface {
	DownloadDir() pathalg.LocalDir
	OnFileOffer(ctx context.Context, raw zproto.FileMeta) (zproto.FileDecision, error)
	OnFileComplete(ctx context.Context, res zproto.FileResult) error
	Cleanup()
	Results() []AuditFileRecord
}

// Backend adapts local file preparation and safe receive staging for zrelay.
type Backend interface {
	PrepareUpload(ctx context.Context, paths []pathalg.LocalSourcePath) (UploadBatch, error)
	NewDownloadSession(confirmFn ConfirmFunc, overwriteFn OverwriteFunc) (DownloadSession, error)
}

// Transport binds the inline ZMODEM controller to a concrete interactive SSH
// session (regular PTY session or privileged prepared stream).
type Transport struct {
	TermPort     ports.TerminalPort
	OnResize     func(ctx context.Context, size ports.TerminalSize) error
	Abort        func()
	StartSession func(rawCtx context.Context, term ports.TerminalHandle) (remoteIn io.WriteCloser, remoteOut io.Reader, remoteErr io.Reader, err error)
	RelayNormal  func(phaseCtx context.Context, term ports.TerminalHandle, rawRemoteIn io.WriteCloser, normalOut io.Reader, isHandover func() bool, onAbort func()) error
	EmitStdout   func(ctx context.Context, data []byte)
	StderrDst    io.Writer
	EmitStderr   func(ctx context.Context, data []byte)
}

// TestHooks exposes optional read-only lifecycle notifications used by unit
// and concurrency tests to observe phase handover ordering without changing
// production behavior. All fields are nil in production.
type TestHooks struct {
	OnPhaseEnter       func(phase string)
	OnKeeperStarted    func()
	OnKeeperStopped    func()
	OnReaderCreated    func(r *BufferedContextReader)
	OnTransferStarting func(dir domzmodem.Direction)
}

// ControllerConfig configures a session-scoped inline ZMODEM relay Controller.
type ControllerConfig struct {
	Config                 domzmodem.Config
	HostLabel              string
	Clock                  ports.Clock
	FilePicker             ports.FilePickerPort
	Interaction            ports.InteractionPort
	Gate                   gate.Authorizer
	Baseline               gate.AuthorizedBaseline
	AuditBaseCtx           context.Context
	Backend                Backend
	SniffTimeout           time.Duration
	ProgressInterval       time.Duration
	PostCancelDrainTimeout time.Duration
	Hooks                  *TestHooks
}
