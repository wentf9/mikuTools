package ports

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"io/fs"
)

type (
	jEnc = *jsontext.Encoder
	jDec = *jsontext.Decoder
)

func epErr[T portEnum](raw string, err error) (T, error) { return parseEnum[T](raw, err) }
func eaErr[T portEnum](b []byte, v T, e error) ([]byte, error) {
	return appendEnumText(b, v, e)
}
func euErr[T portEnum](dst *T, t []byte, err error) error {
	return unmarshalEnumText(dst, t, ErrNilReceiver, err)
}
func ep[T portEnum](s string) (T, error)           { return epErr[T](s, ErrInvalidArgument) }
func epA[T portEnum](s string) (T, error)          { return epErr[T](s, ErrInvalidAuditEntry) }
func ea[T portEnum](b []byte, v T) ([]byte, error) { return eaErr(b, v, ErrInvalidArgument) }
func eu[T portEnum](dst *T, t []byte) error        { return euErr(dst, t, ErrInvalidArgument) }
func enc(e jEnc, ok bool, w any) error {
	return marshalValidJSON(e, ok, ErrInvalidArgument, ErrInvalidArgument, w)
}
func encE(e jEnc, ok bool, err error, w any) error {
	return marshalValidJSON(e, ok, ErrInvalidArgument, err, w)
}
func decodeWire(c jDec, wire any) error {
	return decodeJSONWireNoNull(c, wire, ErrInvalidArgument)
}

func ParseLockMode(s string) (LockMode, error)         { return epErr[LockMode](s, ErrInvalidLockMode) }
func (m LockMode) IsValid() bool                       { return inEnumRange(m, LockShared, LockExclusive) }
func (m LockMode) IsZero() bool                        { return m == LockModeInvalid }
func (m LockMode) String() string                      { return lockModeName(m) }
func (m LockMode) AppendText(b []byte) ([]byte, error) { return eaErr(b, m, ErrInvalidLockMode) }
func (m LockMode) MarshalText() ([]byte, error)        { return m.AppendText(nil) }
func (m *LockMode) UnmarshalText(t []byte) error       { return euErr(m, t, ErrInvalidLockMode) }
func ParseHostTrustStatus(s string) (HostTrustStatus, error) {
	return ep[HostTrustStatus](s)
}
func (s HostTrustStatus) IsValid() bool {
	return inEnumRange(s, HostTrustTrusted, HostTrustRevoked)
}
func (s HostTrustStatus) IsZero() bool                         { return s == HostTrustStatusInvalid }
func (s HostTrustStatus) String() string                       { return hostTrustStatusName(s) }
func (s HostTrustStatus) AppendText(b []byte) ([]byte, error)  { return ea(b, s) }
func (s HostTrustStatus) MarshalText() ([]byte, error)         { return s.AppendText(nil) }
func (s *HostTrustStatus) UnmarshalText(t []byte) error        { return eu(s, t) }
func ParseForwardDirection(s string) (ForwardDirection, error) { return ep[ForwardDirection](s) }
func (d ForwardDirection) IsValid() bool {
	return inEnumRange(d, ForwardLocal, ForwardTUN)
}
func (d ForwardDirection) IsZero() bool                        { return d == ForwardDirectionInvalid }
func (d ForwardDirection) String() string                      { return forwardDirectionName(d) }
func (d ForwardDirection) AppendText(b []byte) ([]byte, error) { return ea(b, d) }
func (d ForwardDirection) MarshalText() ([]byte, error)        { return d.AppendText(nil) }
func (d *ForwardDirection) UnmarshalText(t []byte) error       { return eu(d, t) }
func ParseForwardEndpointKind(s string) (ForwardEndpointKind, error) {
	return ep[ForwardEndpointKind](s)
}
func (k ForwardEndpointKind) IsValid() bool {
	return inEnumRange(k, ForwardEndpointTCP, ForwardEndpointUnix)
}
func (k ForwardEndpointKind) IsZero() bool                        { return k == ForwardEndpointInvalid }
func (k ForwardEndpointKind) String() string                      { return forwardEndpointKindName(k) }
func (k ForwardEndpointKind) AppendText(b []byte) ([]byte, error) { return ea(b, k) }
func (k ForwardEndpointKind) MarshalText() ([]byte, error)        { return k.AppendText(nil) }
func (k *ForwardEndpointKind) UnmarshalText(t []byte) error       { return eu(k, t) }
func ParseMuxControlAction(s string) (MuxControlAction, error)    { return ep[MuxControlAction](s) }
func (a MuxControlAction) IsValid() bool {
	return inEnumRange(a, MuxActionCheck, MuxActionChannels)
}
func (a MuxControlAction) IsZero() bool                        { return a == MuxActionInvalid }
func (a MuxControlAction) String() string                      { return muxControlActionName(a) }
func (a MuxControlAction) AppendText(b []byte) ([]byte, error) { return ea(b, a) }
func (a MuxControlAction) MarshalText() ([]byte, error)        { return a.AppendText(nil) }
func (a *MuxControlAction) UnmarshalText(t []byte) error       { return eu(a, t) }
func ParseRemoteFileType(s string) (RemoteFileType, error)     { return ep[RemoteFileType](s) }
func (t RemoteFileType) IsValid() bool {
	return inEnumRange(t, RemoteFileRegular, RemoteFileOther)
}
func (t RemoteFileType) IsZero() bool                        { return t == RemoteFileTypeInvalid }
func (t RemoteFileType) String() string                      { return remoteFileTypeName(t) }
func (t RemoteFileType) AppendText(b []byte) ([]byte, error) { return ea(b, t) }
func (t RemoteFileType) MarshalText() ([]byte, error)        { return t.AppendText(nil) }
func (t *RemoteFileType) UnmarshalText(b []byte) error       { return eu(t, b) }
func ParseAuditPhase(s string) (AuditPhase, error)           { return epA[AuditPhase](s) }
func (p AuditPhase) IsValid() bool {
	return inEnumRange(p, AuditPhaseDenied, AuditPhaseFinalized)
}
func (p AuditPhase) IsZero() bool                        { return p == AuditPhaseInvalid }
func (p AuditPhase) String() string                      { return auditPhaseName(p) }
func (p AuditPhase) AppendText(b []byte) ([]byte, error) { return eaErr(b, p, ErrInvalidAuditEntry) }
func (p AuditPhase) MarshalText() ([]byte, error)        { return p.AppendText(nil) }
func (p *AuditPhase) UnmarshalText(t []byte) error       { return euErr(p, t, ErrInvalidAuditEntry) }
func ParseAuditOutcome(s string) (AuditOutcome, error)   { return epA[AuditOutcome](s) }
func (o AuditOutcome) IsValid() bool {
	return inEnumRange(o, AuditOutcomePending, AuditOutcomeUnknown)
}
func (o AuditOutcome) IsZero() bool                        { return o == AuditOutcomeInvalid }
func (o AuditOutcome) String() string                      { return auditOutcomeName(o) }
func (o AuditOutcome) AppendText(b []byte) ([]byte, error) { return eaErr(b, o, ErrInvalidAuditEntry) }
func (o AuditOutcome) MarshalText() ([]byte, error)        { return o.AppendText(nil) }
func (o *AuditOutcome) UnmarshalText(t []byte) error       { return euErr(o, t, ErrInvalidAuditEntry) }
func ParseVaultState(s string) (VaultState, error)         { return ep[VaultState](s) }
func (s VaultState) IsValid() bool {
	return inEnumRange(s, VaultStateUninitialized, VaultStateUnlocked)
}
func (s VaultState) IsZero() bool                        { return s == VaultStateInvalid }
func (s VaultState) String() string                      { return vaultStateName(s) }
func (s VaultState) AppendText(b []byte) ([]byte, error) { return ea(b, s) }
func (s VaultState) MarshalText() ([]byte, error)        { return s.AppendText(nil) }
func (s *VaultState) UnmarshalText(t []byte) error       { return eu(s, t) }
func ParseTUNMode(s string) (TUNMode, error)             { return ep[TUNMode](s) }
func (m TUNMode) IsValid() bool {
	return inEnumRange(m, TUNModePointToPoint, TUNModeEthernet)
}
func (m TUNMode) IsZero() bool                        { return m == TUNModeInvalid }
func (m TUNMode) String() string                      { return tunModeName(m) }
func (m TUNMode) AppendText(b []byte) ([]byte, error) { return ea(b, m) }
func (m TUNMode) MarshalText() ([]byte, error)        { return m.AppendText(nil) }
func (m *TUNMode) UnmarshalText(t []byte) error       { return eu(m, t) }

func (l ReadLimits) MarshalJSONTo(e jEnc) error {
	return encE(e, l.IsValid(), ErrInvalidReadLimits, limWire{MaxBytes: l.maxBytes})
}
func (l *ReadLimits) UnmarshalJSONFrom(c jDec) error {
	if l == nil || c == nil {
		return ErrNilReceiver
	}
	*l = ReadLimits{}
	var w limWire
	if err := decodeJSONWireNoNull(c, &w, ErrInvalidReadLimits); err != nil {
		return err
	}
	v, err := NewReadLimits(w.MaxBytes)
	if err != nil {
		return err
	}
	*l = v
	return nil
}
func (s VaultStatus) MarshalJSONTo(e jEnc) error { return enc(e, s.IsValid(), s.s) }
func (s *VaultStatus) UnmarshalJSONFrom(c jDec) error {
	if s == nil || c == nil {
		return ErrNilReceiver
	}
	*s = VaultStatus{}
	var w VaultStatusSpec
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := NewVaultStatus(w)
	if err != nil {
		return err
	}
	*s = v
	return nil
}
func (k PublicKeyInfo) MarshalJSONTo(e jEnc) error {
	return enc(e, k.IsValid(), pubKeyWire{Algorithm: k.s.Algorithm, Fingerprint: k.s.Fingerprint, WireBlobB64: base64.StdEncoding.EncodeToString(k.s.WireBlob), Comment: k.s.Comment})
}
func (k *PublicKeyInfo) UnmarshalJSONFrom(c jDec) error {
	if k == nil || c == nil {
		return ErrNilReceiver
	}
	*k = PublicKeyInfo{}
	var w pubKeyWire
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := decodePubKeyWire(w)
	if err != nil {
		return err
	}
	*k = v
	return nil
}
func (c HostTrustCheck) MarshalJSONTo(e jEnc) error { return enc(e, c.IsValid(), c.s) }
func (c *HostTrustCheck) UnmarshalJSONFrom(d jDec) error {
	if c == nil || d == nil {
		return ErrNilReceiver
	}
	*c = HostTrustCheck{}
	var w HostTrustCheckSpec
	if err := decodeWire(d, &w); err != nil {
		return err
	}
	v, err := NewHostTrustCheck(w)
	if err != nil {
		return err
	}
	*c = v
	return nil
}
func (p PTYRequest) MarshalJSONTo(e jEnc) error {
	return enc(e, p.IsValid(), ptyWire{Term: p.term, Size: p.size})
}
func (p *PTYRequest) UnmarshalJSONFrom(c jDec) error {
	if p == nil || c == nil {
		return ErrNilReceiver
	}
	*p = PTYRequest{}
	var w ptyWire
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := NewPTYRequest(w.Term, w.Size)
	if err != nil {
		return err
	}
	*p = v
	return nil
}
func (f ForwardSpec) MarshalJSONTo(e jEnc) error {
	return enc(e, f.IsValid(), fwdWire{Direction: f.direction, BindKind: f.bindKind, BindAddr: f.bindAddr, TargetKind: f.targetKind, TargetAddr: f.targetAddr, TUN: f.tun})
}
func (f *ForwardSpec) UnmarshalJSONFrom(c jDec) error {
	if f == nil || c == nil {
		return ErrNilReceiver
	}
	*f = ForwardSpec{}
	var w fwdWire
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := decodeForwardWire(w)
	if err != nil {
		return err
	}
	*f = v
	return nil
}
func (s TUNSpec) MarshalJSONTo(e jEnc) error {
	return enc(e, s.IsValid(), tunWire{Mode: s.mode, LocalUnit: &s.localUnit, RemoteUnit: &s.remoteUnit})
}
func (s *TUNSpec) UnmarshalJSONFrom(c jDec) error {
	if s == nil || c == nil {
		return ErrNilReceiver
	}
	*s = TUNSpec{}
	var w tunWire
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	if w.LocalUnit == nil || w.RemoteUnit == nil {
		return missingField(ErrInvalidArgument, "local_unit/remote_unit")
	}
	v, err := NewTUNSpec(w.Mode, *w.LocalUnit, *w.RemoteUnit)
	if err != nil {
		return err
	}
	*s = v
	return nil
}
func (o ForwardBindOptions) MarshalJSONTo(e jEnc) error { return enc(e, o.IsValid(), o.s) }
func (o *ForwardBindOptions) UnmarshalJSONFrom(c jDec) error {
	if o == nil || c == nil {
		return ErrNilReceiver
	}
	*o = ForwardBindOptions{}
	var w ForwardBindOptionsSpec
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := NewForwardBindOptions(w)
	if err != nil {
		return err
	}
	*o = v
	return nil
}
func (r PrivilegeRequest) MarshalJSONTo(e jEnc) error { return enc(e, r.IsValid(), r.s) }
func (r *PrivilegeRequest) UnmarshalJSONFrom(c jDec) error {
	if r == nil || c == nil {
		return ErrNilReceiver
	}
	*r = PrivilegeRequest{}
	var w PrivilegeRequestSpec
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := NewPrivilegeRequest(w)
	if err != nil {
		return err
	}
	*r = v
	return nil
}
func (r ShellProbeResult) MarshalJSONTo(e jEnc) error { return enc(e, r.IsValid(), r.s) }
func (r *ShellProbeResult) UnmarshalJSONFrom(c jDec) error {
	if r == nil || c == nil {
		return ErrNilReceiver
	}
	*r = ShellProbeResult{}
	var w ShellProbeResultSpec
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := NewShellProbeResult(w)
	if err != nil {
		return err
	}
	*r = v
	return nil
}
func (r MuxControlResponse) MarshalJSONTo(e jEnc) error {
	return enc(e, r.IsValid(), muxRespWire{Alive: &r.alive, MasterPID: r.masterPID, Detail: r.detail})
}
func (r *MuxControlResponse) UnmarshalJSONFrom(c jDec) error {
	if r == nil || c == nil {
		return ErrNilReceiver
	}
	*r = MuxControlResponse{}
	var w muxRespWire
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	if w.Alive == nil {
		return missingField(ErrInvalidArgument, "alive")
	}
	v, err := NewMuxControlResponse(*w.Alive, w.MasterPID, w.Detail)
	if err != nil {
		return err
	}
	*r = v
	return nil
}
func (a RemoteFileAnchor) MarshalJSONTo(e jEnc) error {
	return enc(e, a.IsValid(), anchorWire{FileType: a.fileType, HasDevIno: a.hasDevIno, Dev: a.dev, Ino: a.ino})
}
func (a *RemoteFileAnchor) UnmarshalJSONFrom(c jDec) error {
	if a == nil || c == nil {
		return ErrNilReceiver
	}
	*a = RemoteFileAnchor{}
	var w anchorWire
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := NewRemoteFileAnchor(w.FileType, w.HasDevIno, w.Dev, w.Ino)
	if err != nil {
		return err
	}
	*a = v
	return nil
}
func (s RemoteFileStat) MarshalJSONTo(e jEnc) error {
	mode := uint32(s.s.Mode)
	return enc(e, s.IsValid(), remoteStatWire{Path: s.s.Path, Size: &s.s.Size, Mode: &mode, ModTime: ptrModTime(s.s.ModTime), Anchor: s.s.Anchor})
}
func (s *RemoteFileStat) UnmarshalJSONFrom(c jDec) error {
	if s == nil || c == nil {
		return ErrNilReceiver
	}
	*s = RemoteFileStat{}
	var w remoteStatWire
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	if w.Size == nil || w.Mode == nil {
		return missingField(ErrInvalidArgument, "size/mode")
	}
	v, err := NewRemoteFileStat(RemoteFileStatSpec{w.Path, *w.Size, fs.FileMode(*w.Mode), derefModTime(w.ModTime), w.Anchor})
	if err != nil {
		return err
	}
	*s = v
	return nil
}
func (e RemoteDirEntry) MarshalJSONTo(x jEnc) error {
	mode := uint32(e.s.Mode)
	return enc(x, e.IsValid(), remoteDirWire{Name: e.s.Name, FileType: e.s.FileType, Size: &e.s.Size, Mode: &mode, ModTime: ptrModTime(e.s.ModTime)})
}
func (e *RemoteDirEntry) UnmarshalJSONFrom(c jDec) error {
	if e == nil || c == nil {
		return ErrNilReceiver
	}
	*e = RemoteDirEntry{}
	var w remoteDirWire
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	if w.Size == nil || w.Mode == nil {
		return missingField(ErrInvalidArgument, "size/mode")
	}
	v, err := NewRemoteDirEntry(RemoteDirEntrySpec{w.Name, w.FileType, *w.Size, fs.FileMode(*w.Mode), derefModTime(w.ModTime)})
	if err != nil {
		return err
	}
	*e = v
	return nil
}
func (s RemoteWriteSpec) MarshalJSONTo(e jEnc) error { return enc(e, s.IsValid(), s.in) }
func (s *RemoteWriteSpec) UnmarshalJSONFrom(c jDec) error {
	if s == nil || c == nil {
		return ErrNilReceiver
	}
	*s = RemoteWriteSpec{}
	var w RemoteWriteSpecInput
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	v, err := NewRemoteWriteSpec(w)
	if err != nil {
		return err
	}
	*s = v
	return nil
}
func (s RemoteRenameSpec) MarshalJSONTo(e jEnc) error {
	return enc(e, s.IsValid(), remoteRenameWire{ExpectedAnchor: s.in.ExpectedAnchor, NoClobber: &s.in.NoClobber})
}
func (r *RemoteRenameSpec) UnmarshalJSONFrom(c jDec) error {
	if r == nil || c == nil {
		return ErrNilReceiver
	}
	*r = RemoteRenameSpec{}
	var w remoteRenameWire
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	if w.NoClobber == nil {
		return missingField(ErrInvalidArgument, "no_clobber")
	}
	v, err := NewRemoteRenameSpec(RemoteRenameSpecInput{w.ExpectedAnchor, *w.NoClobber})
	if err != nil {
		return err
	}
	*r = v
	return nil
}
func (e AuditEntry) MarshalJSONTo(x jEnc) error {
	return encE(x, e.IsValid(), ErrInvalidAuditEntry, auditWire{
		ProcessID:   e.s.ProcessID,
		TraceID:     e.s.TraceID,
		OperationID: e.s.OperationID,
		Phase:       e.s.Phase,
		Outcome:     e.s.Outcome,
		Risk:        e.s.Risk,
		Decision:    &e.s.Decision,
		Binding:     e.s.Binding,
		Timestamp:   e.s.Timestamp.UTC(),
		Duration:    e.s.Duration,
		ErrorCode:   e.s.ErrorCode,
		Reason:      e.s.Reason,
		Summary:     e.s.Summary,
		Command:     e.s.Command,
	})
}
func (e *AuditEntry) UnmarshalJSONFrom(c jDec) error {
	if e == nil || c == nil {
		return ErrNilReceiver
	}
	*e = AuditEntry{}
	var w auditWire
	if err := decodeJSONWireNoNull(c, &w, ErrInvalidAuditEntry); err != nil {
		return err
	}
	if w.Decision == nil {
		return missingField(ErrInvalidAuditEntry, "decision")
	}
	v, err := NewAuditEntry(AuditEntrySpec{
		w.ProcessID,
		w.TraceID,
		w.OperationID,
		w.Phase,
		w.Outcome,
		w.Risk,
		*w.Decision,
		w.Binding,
		w.Timestamp,
		w.Duration,
		w.ErrorCode,
		w.Reason,
		w.Summary,
		w.Command,
	})
	if err != nil {
		return err
	}
	*e = v
	return nil
}
func (r CrashReconcileReport) MarshalJSONTo(e jEnc) error {
	return enc(e, r.IsValid(), crashRepWire{
		ScannedLocks:      &r.s.ScannedLocks,
		LiveLocksSkipped:  &r.s.LiveLocksSkipped,
		DeadLocksClaimed:  &r.s.DeadLocksClaimed,
		AbortedOperations: r.s.AbortedOperations,
	})
}
func (r *CrashReconcileReport) UnmarshalJSONFrom(c jDec) error {
	if r == nil || c == nil {
		return ErrNilReceiver
	}
	*r = CrashReconcileReport{}
	var w crashRepWire
	if err := decodeWire(c, &w); err != nil {
		return err
	}
	if w.ScannedLocks == nil || w.LiveLocksSkipped == nil || w.DeadLocksClaimed == nil {
		return missingField(ErrInvalidArgument, "scanned_locks/live_locks_skipped/dead_locks_claimed")
	}
	v, err := NewCrashReconcileReport(CrashReconcileReportSpec{*w.ScannedLocks, *w.LiveLocksSkipped, *w.DeadLocksClaimed, w.AbortedOperations})
	if err != nil {
		return err
	}
	*r = v
	return nil
}
