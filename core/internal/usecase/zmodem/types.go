package zmodem

import (
	"context"
	"encoding"
	"io"
	"strings"

	"github.com/wentf9/xops-cli/core/domain/algebraic"
	domi18n "github.com/wentf9/xops-cli/core/domain/i18n"
	"github.com/wentf9/xops-cli/core/domain/inventory"
	"github.com/wentf9/xops-cli/core/domain/option"
	"github.com/wentf9/xops-cli/core/domain/pathalg"
	"github.com/wentf9/xops-cli/core/domain/plan"
	"github.com/wentf9/xops-cli/core/domain/secret"
	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/events"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/internal/pool"
	"github.com/wentf9/xops-cli/core/ports"
)

var (
	_ encoding.TextAppender    = FileTransferStatus(0)
	_ encoding.TextMarshaler   = FileTransferStatus(0)
	_ encoding.TextUnmarshaler = (*FileTransferStatus)(nil)
)

// VerifiedPrivilegeHook notifies the outer orchestrator when an interactive
// privilege secret is verified on a remote session.
type VerifiedPrivilegeHook interface {
	//xops:syncclosure
	//xops:borrowed
	OnVerifiedPrivilegeSecret(
		ctx context.Context,
		nodeID string,
		method ports.PrivilegeMethod,
		targetUser algebraic.Option[option.Username],
		//xops:borrowed
		secretBox *secret.SecretBox,
	) error
}

// ServiceConfig supplies the dependencies required to construct a ZMODEM usecase Service.
type ServiceConfig struct {
	Gate                  gate.Authorizer
	Pool                  *pool.Pool
	Clock                 ports.Clock
	Entropy               ports.Entropy
	Env                   ports.EnvPort
	ScopedFS              ports.ScopedRootFS
	OperatorReadFS        ports.OperatorReadFS
	Terminal              ports.TerminalPort
	Interaction           ports.InteractionPort
	FilePicker            ports.FilePickerPort
	Escalator             ports.PrivilegeEscalationPort
	Vault                 ports.SecretVault
	ShellProbe            ports.ShellProbePort
	MuxSocket             ports.MuxSocketPort
	DiagnosticSink        ports.DiagnosticSink
	VerifiedPrivilegeHook VerifiedPrivilegeHook
	SystemBus             *events.SystemBus
	DefaultConfig         domzmodem.Config
}

// LocalStdioDeps holds the minimal local-only dependencies required to run
// standalone local stdio ZMODEM transfers (xops rz / xops sz) without an Engine.
type LocalStdioDeps struct {
	ScopedFS       ports.ScopedRootFS
	OperatorReadFS ports.OperatorReadFS
	Terminal       ports.TerminalPort
	Interaction    ports.InteractionPort
	Clock          ports.Clock
	Entropy        ports.Entropy
}

// FileTransferStatus classifies the terminal outcome of one ZMODEM file transfer.
//
//xops:opaque
//xops:failclosed
type FileTransferStatus uint8

const (
	FileStatusInvalid FileTransferStatus = iota
	FileStatusCompleted
	FileStatusResumed
	FileStatusSkipped
	FileStatusAborted
	FileStatusFailed
)

func (s FileTransferStatus) IsValid() bool {
	return s >= FileStatusCompleted && s <= FileStatusFailed
}

func (s FileTransferStatus) IsZero() bool { return s == FileStatusInvalid }

func (s FileTransferStatus) String() string {
	switch s {
	case FileStatusCompleted:
		return "completed"
	case FileStatusResumed:
		return "resumed"
	case FileStatusSkipped:
		return "skipped"
	case FileStatusAborted:
		return "aborted"
	case FileStatusFailed:
		return "failed"
	default:
		return "invalid"
	}
}

func ParseFileTransferStatus(raw string) (FileTransferStatus, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "completed":
		return FileStatusCompleted, nil
	case "resumed":
		return FileStatusResumed, nil
	case "skipped":
		return FileStatusSkipped, nil
	case "aborted":
		return FileStatusAborted, nil
	case "failed":
		return FileStatusFailed, nil
	default:
		return FileStatusInvalid, domi18n.EF(
			ErrInvalidRequest,
			domi18n.KeyCommonFieldInvalid,
			domi18n.Str("field", "file_transfer_status"),
			domi18n.BoundStr("value", raw),
		)
	}
}

func (s FileTransferStatus) AppendText(b []byte) ([]byte, error) {
	if !s.IsValid() {
		return nil, domi18n.EF(ErrInvalidRequest, domi18n.KeyCommonFieldValueInvalid, domi18n.Str("field", "file_transfer_status"))
	}
	return append(b, s.String()...), nil
}

func (s FileTransferStatus) MarshalText() ([]byte, error) { return s.AppendText(nil) }

func (s *FileTransferStatus) UnmarshalText(text []byte) error {
	if s == nil {
		return domzmodem.ErrNilReceiver
	}
	parsed, err := ParseFileTransferStatus(string(text))
	if err != nil {
		*s = FileStatusInvalid
		return err
	}
	*s = parsed
	return nil
}

// FileTransferResult summarizes the final state and digest of one transferred file.
type FileTransferResult struct {
	FileName         string                            `json:"file_name"`
	RemoteName       string                            `json:"remote_name,omitzero"`
	LocalPath        string                            `json:"local_path,omitzero"`
	BytesTransferred uint64                            `json:"bytes_transferred"`
	TotalSize        uint64                            `json:"total_size"`
	ResumedFrom      uint64                            `json:"resumed_from,omitzero"`
	Status           FileTransferStatus                `json:"status"`
	Digest           algebraic.Option[security.Digest] `json:"digest,omitzero"`
	ModTimePreserved bool                              `json:"mod_time_preserved,omitzero"`
	Duration         algebraic.Duration                `json:"duration"`
	Error            string                            `json:"error,omitzero"`
}

// TransferSummary aggregates per-file results for a ZMODEM session.
type TransferSummary struct {
	Direction        domzmodem.Direction  `json:"direction"`
	Files            []FileTransferResult `json:"files"`
	FilesSucceeded   int                  `json:"files_succeeded"`
	FilesSkipped     int                  `json:"files_skipped"`
	FilesFailed      int                  `json:"files_failed"`
	BytesTransferred uint64               `json:"bytes_transferred"`
	Duration         algebraic.Duration   `json:"duration"`
	RemoteStderr     string               `json:"remote_stderr,omitzero"`
}

// OverwriteAction represents an interactive operator decision when a target file exists.
//
//xops:opaque
//xops:failclosed
type OverwriteAction uint8

const (
	OverwriteActionInvalid OverwriteAction = iota
	OverwriteActionOverwrite
	OverwriteActionRename
	OverwriteActionResume
	OverwriteActionSkip
	OverwriteActionOverwriteAll
	OverwriteActionSkipAll
	OverwriteActionAbort
)

func (a OverwriteAction) IsValid() bool {
	return a >= OverwriteActionOverwrite && a <= OverwriteActionAbort
}

func (a OverwriteAction) IsZero() bool { return a == OverwriteActionInvalid }

func (a OverwriteAction) String() string {
	switch a {
	case OverwriteActionOverwrite:
		return "overwrite"
	case OverwriteActionRename:
		return "rename"
	case OverwriteActionResume:
		return "resume"
	case OverwriteActionSkip:
		return "skip"
	case OverwriteActionOverwriteAll:
		return "overwrite_all"
	case OverwriteActionSkipAll:
		return "skip_all"
	case OverwriteActionAbort:
		return "abort"
	default:
		return "invalid"
	}
}

// OverwritePromptFunc prompts the operator how to resolve a local file conflict.
type OverwritePromptFunc func(ctx context.Context, meta domzmodem.FileMeta, existingSize int64, canResume bool) (OverwriteAction, error)

// ConfirmAction represents an interactive operator decision for an offered download file.
//
//xops:opaque
//xops:failclosed
type ConfirmAction uint8

const (
	ConfirmActionInvalid ConfirmAction = iota
	ConfirmActionAccept
	ConfirmActionAcceptAll
	ConfirmActionSkip
	ConfirmActionAbort
)

func (a ConfirmAction) IsValid() bool {
	return a >= ConfirmActionAccept && a <= ConfirmActionAbort
}

func (a ConfirmAction) IsZero() bool { return a == ConfirmActionInvalid }

func (a ConfirmAction) String() string {
	switch a {
	case ConfirmActionAccept:
		return "accept"
	case ConfirmActionAcceptAll:
		return "accept_all"
	case ConfirmActionSkip:
		return "skip"
	case ConfirmActionAbort:
		return "abort"
	default:
		return "invalid"
	}
}

// ConfirmDownloadFunc prompts the operator to confirm accepting an offered download file.
type ConfirmDownloadFunc func(ctx context.Context, meta domzmodem.FileMeta, destDir pathalg.LocalDir) (ConfirmAction, error)

// ProgressSnapshot captures a real-time ZMODEM progress update for UI consumers.
type ProgressSnapshot struct {
	Direction        domzmodem.Direction
	FileIndex        int
	FileName         string
	BytesTransferred uint64
	FileBytes        uint64
	FileTotalBytes   int64
	ResumedFrom      uint64
	TotalBytes       uint64
	FilesCompleted   uint32
	FilesTotal       uint32
	Elapsed          algebraic.Duration
	RateBytesPerSec  uint64
	Stage            string
}

// ProgressFunc receives real-time transfer progress snapshots.
type ProgressFunc func(ProgressSnapshot)

// PrivilegeOptions configures optional privilege escalation for remote rz/sz execution.
type PrivilegeOptions struct {
	Policy         algebraic.Option[inventory.PrivilegePolicy]
	UseNodeDefault bool
	TargetUser     algebraic.Option[option.Username]
	PasswordRef    algebraic.Option[secret.Ref]
	PromptMode     ports.PrivilegePromptMode
	Timeout        algebraic.Option[algebraic.Duration]
}

func (p PrivilegeOptions) IsActive() bool {
	if p.UseNodeDefault {
		return true
	}
	pol, ok := p.Policy.Get()
	return ok && pol.IsValid() && pol.Method() != inventory.PrivilegePolicyNone
}

// RemoteSendRequest configures a standalone remote ZMODEM upload (local Sender -> remote rz).
type RemoteSendRequest struct {
	Plan            plan.SealedConnectionPlan
	NodeID          string
	LocalFiles      []pathalg.LocalSourcePath
	SymlinkPolicy   pathalg.SymlinkPolicy
	RemoteDir       algebraic.Option[pathalg.RemotePath]
	RemoteCmd       string
	RemoteOverwrite bool
	UsePTY          bool
	Term            string
	Privilege       PrivilegeOptions
	Config          algebraic.Option[domzmodem.Config]
	Override        algebraic.Option[domzmodem.SessionOverride]
	Risk            algebraic.Option[security.RiskLevel]
	Approver        ports.ApprovalPort
	OperationStream *events.OperationStream
	OnProgress      ProgressFunc
}

// RemoteRecvRequest configures a standalone remote ZMODEM download (remote sz -> local Receiver).
type RemoteRecvRequest struct {
	Plan            plan.SealedConnectionPlan
	NodeID          string
	RemoteFiles     []pathalg.RemotePath
	RemoteDir       algebraic.Option[pathalg.RemotePath]
	RemoteCmd       string
	LocalDir        algebraic.Option[pathalg.LocalDir]
	UsePTY          bool
	Term            string
	Privilege       PrivilegeOptions
	Config          algebraic.Option[domzmodem.Config]
	Override        algebraic.Option[domzmodem.SessionOverride]
	ConfirmPrompt   ConfirmDownloadFunc
	OverwritePrompt OverwritePromptFunc
	Risk            algebraic.Option[security.RiskLevel]
	Approver        ports.ApprovalPort
	OperationStream *events.OperationStream
	OnProgress      ProgressFunc
}

// LocalRZRequest configures a standalone local stdio ZMODEM receive session.
// Stdin and Stdout are both required (for interactive TTYs, Stdin is wrapped
// through TerminalPort.WrapCancelableStdin so timeouts and cancellation preempt
// cleanly even while the terminal is in raw mode).
type LocalRZRequest struct {
	Stdin           io.Reader
	Stdout          io.Writer
	DownloadDir     pathalg.LocalDir
	Config          algebraic.Option[domzmodem.Config]
	Override        algebraic.Option[domzmodem.SessionOverride]
	ConfirmPrompt   ConfirmDownloadFunc
	OverwritePrompt OverwritePromptFunc
	OperationStream *events.OperationStream
	OnProgress      ProgressFunc
	DisableRawTTY   bool
}

// LocalSZRequest configures a standalone local stdio ZMODEM send session.
// Stdin and Stdout are both required (for interactive TTYs, Stdin is wrapped
// through TerminalPort.WrapCancelableStdin so timeouts and cancellation preempt
// cleanly even while the terminal is in raw mode).
type LocalSZRequest struct {
	Stdin           io.Reader
	Stdout          io.Writer
	LocalFiles      []pathalg.LocalSourcePath
	SymlinkPolicy   pathalg.SymlinkPolicy
	Config          algebraic.Option[domzmodem.Config]
	Override        algebraic.Option[domzmodem.SessionOverride]
	SendRZPrefix    bool
	OperationStream *events.OperationStream
	OnProgress      ProgressFunc
	DisableRawTTY   bool
}
