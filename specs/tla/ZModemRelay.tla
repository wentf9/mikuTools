---------------------------- MODULE ZModemRelay ----------------------------
(*
 * Formal TLA+ specification of XOps v2's three-stage single-ownership inline
 * interactive SSH ZMODEM relay controller (zrelay).
 *
 * Source mapping:
 *   - core/internal/usecase/zmodem/internal/zrelay/controller.go (Controller.Run)
 *   - core/internal/usecase/zmodem/internal/zrelay/phases.go (handleUploadTrigger, handleDownloadTrigger)
 *   - core/internal/usecase/zmodem/internal/zrelay/heartbeat.go (WithHeartbeatKeeper)
 *   - core/internal/usecase/zmodem/internal/zrelay/remote_reader.go (BufferedContextReader)
 *   - core/internal/usecase/zmodem/inline_bridge.go (Service.NewInlineHandler)
 *
 * Key protocol seams & properties modeled:
 *   1. Strict single-owner remoteOut reader handoff across all phases:
 *      - NormalRelay: detector pump goroutine owns remoteReader exclusively.
 *      - HandoverExitRaw: detector pump exits BEFORE entering PickOrConfirm.
 *      - PickOrConfirm: scoped RemoteHeartbeatKeeper owns remoteReader while
 *        absorbing remote ZRINIT/ZFILE retries and detecting 5xCAN/EOF.
 *      - StopKeeper: conc.RunScoped stop-and-wait barrier ensures keeper has
 *        completely exited and unread remaining bytes BEFORE ActiveTransfer
 *        hands remoteReader to zproto.Sender / zproto.Receiver.
 *      - Setting ModelSkipKeeperStop = TRUE omits the stop-and-wait barrier
 *        and immediately violates SingleRemoteReaderOwner.
 *   2. Strict single-owner local os.Stdin handoff & terminal mode discipline:
 *      - NormalRelay runs inside WithRawTerminal (raw mode) with term.Relay
 *        owning os.Stdin.
 *      - On CRC-16 verified ZRQINIT/ZRINIT, detector cancels phaseCtx and
 *        waits for term.Relay to exit and leave WithRawTerminal (cooked mode)
 *        BEFORE invoking FilePickerPort or cooked InteractionPort prompts.
 *      - Setting ModelSkipRelayStop = TRUE enters PickOrConfirm before
 *        term.Relay exits and immediately violates SingleStdinOwner.
 *      - ActiveTransfer re-enters WithRawTerminal (raw mode) with a scoped
 *        cancelable term.Relay Ctrl+C watcher owning os.Stdin, and exits raw
 *        mode before returning to NormalRelay, prompting for a subsequent
 *        multi-file download offer (WrapFileTransfer), or ending the session.
 *   3. NoTransferWithoutDecision:
 *      - ActiveTransfer (Sender/Receiver data engine) is never entered until
 *        PickOrConfirm produces an explicit accepted decision.
 *   4. Liveness under pure WF_vars (no strong fairness):
 *      - RemoteCancelUnblocksPicker: remote 5xCAN or EOF during PickOrConfirm
 *        unblocks the waiting picker/prompt via RemoteHeartbeatKeeper and
 *        converges cleanly to normal_raw or session_end even when the user
 *        never responds (UserPickerDecide has no fairness).
 *      - TransferEventuallyReturnsOrExits: every active transfer exits raw
 *        mode and transitions cleanly to normal_raw, the next cooked offer,
 *        or session_end; every abort_to_normal returns cleanly to normal_raw.
 *)
EXTENDS Naturals, FiniteSets

CONSTANTS
    MaxTransfers,        \* Finite bound on ZMODEM trigger/offer cycles (>= 2)
    MaxHeartbeats,       \* Finite bound on repeated remote heartbeats absorbed (>= 2)
    ModelSkipKeeperStop, \* Historical hazard: start transfer without waiting for keeper exit
    ModelSkipRelayStop   \* Historical hazard: start cooked picker/prompt before term.Relay exits

ASSUME MaxTransfers \in Nat /\ MaxTransfers >= 2
ASSUME MaxHeartbeats \in Nat /\ MaxHeartbeats >= 2
ASSUME ModelSkipKeeperStop \in BOOLEAN
ASSUME ModelSkipRelayStop \in BOOLEAN

Phases       == {
    "normal_raw", "handover_exit_raw", "pick_or_confirm", "stop_keeper",
    "abort_to_normal", "active_transfer", "transfer_exit_raw", "session_end"
}
TermModes    == {"cooked", "raw"}
TriggerKinds == {"upload", "download"}
AllTriggers  == {"none", "upload", "download"}
KeeperStates == {"idle", "running", "stopping"}
PickerStates == {"idle", "waiting", "accepted", "canceled", "unblocked"}
UserChoices  == {"accepted", "canceled"}

VARIABLES
    phase,          \* Main controller phase
    termMode,       \* Physical terminal mode ("raw" inside WithRawTerminal, "cooked" outside)
    detectorActive, \* Phase 1 remote detector pump goroutine active on remoteReader
    relayActive,    \* Phase 1 term.Relay goroutine active on os.Stdin
    keeper,         \* Phase 2 RemoteHeartbeatKeeper state on remoteReader
    picker,         \* Phase 2 cooked FilePicker / InteractionPort state on os.Stdin
    tx,             \* Phase 3 transfer engine (remoteReader) & Ctrl+C watcher (os.Stdin)
    remote,         \* Remote SSH peer wire trigger, heartbeats, abort (5xCAN), and EOF
    transfers       \* Count of ZMODEM trigger/offer cycles initiated (0..MaxTransfers)

vars == <<phase, termMode, detectorActive, relayActive, keeper, picker, tx, remote, transfers>>

phase1Vars == <<detectorActive, relayActive>>
phase2Vars == <<keeper, picker>>

\* Derived active-owner sets (non-circular, unbounded by 0..1 TypeOK counters)
RemoteReaderOwners ==
    (IF detectorActive THEN {"detector"} ELSE {})
    \cup (IF keeper.state \in {"running", "stopping"} THEN {"keeper"} ELSE {})
    \cup (IF tx.engineActive THEN {"engine"} ELSE {})

StdinOwners ==
    (IF relayActive THEN {"relay"} ELSE {})
    \cup (IF picker.state = "waiting" THEN {"picker"} ELSE {})
    \cup (IF tx.watcherActive THEN {"watcher"} ELSE {})

IdleKeeper == [state |-> "idle", sawAbort |-> FALSE, sawEOF |-> FALSE]
IdlePicker == [state |-> "idle", cancelNotified |-> FALSE]
IdleTx     == [engineActive |-> FALSE, watcherActive |-> FALSE, decisionMade |-> FALSE,
               userCtrlC |-> FALSE, done |-> FALSE]

Init ==
    /\ phase = "normal_raw"
    /\ termMode = "raw"
    /\ detectorActive = TRUE
    /\ relayActive = TRUE
    /\ keeper = IdleKeeper
    /\ picker = IdlePicker
    /\ tx = IdleTx
    /\ remote = [trigger |-> "none", eof |-> FALSE, aborted |-> FALSE, heartbeats |-> 0]
    /\ transfers = 0

\* ---------------------------------------------------------------------------
\* Phase 1: NormalRelay (inside WithRawTerminal) & HandoverExitRaw
\* ---------------------------------------------------------------------------

\* Detector observes CRC-16 verified ZRQINIT (download) or ZRINIT (upload),
\* unreads remaining bytes into BufferedContextReader, cancels phaseCtx, and exits.
DetectorTrigger(kind) ==
    /\ phase = "normal_raw"
    /\ detectorActive
    /\ ~remote.eof
    /\ transfers < MaxTransfers
    /\ detectorActive' = FALSE
    /\ remote' = [remote EXCEPT !.trigger = kind, !.aborted = FALSE]
    /\ transfers' = transfers + 1
    /\ phase' = "handover_exit_raw"
    /\ UNCHANGED <<termMode, relayActive, phase2Vars, tx>>

\* Remote SSH channel closes (or already hit EOF during PickOrConfirm); detector finishes.
NormalRemoteEOF ==
    /\ phase = "normal_raw"
    /\ detectorActive
    /\ detectorActive' = FALSE
    /\ remote' = [remote EXCEPT !.eof = TRUE]
    /\ UNCHANGED <<phase, termMode, relayActive, phase2Vars, tx, transfers>>

\* After remote EOF, term.Relay drains normalOut and leaves WithRawTerminal once.
NormalRelayExitOnEOF ==
    /\ phase = "normal_raw"
    /\ ~detectorActive
    /\ relayActive
    /\ remote.eof
    /\ relayActive' = FALSE
    /\ termMode' = "cooked"
    /\ phase' = "session_end"
    /\ UNCHANGED <<detectorActive, phase2Vars, tx, remote, transfers>>

\* On ZMODEM trigger handover, term.Relay unblocks via phaseCtx.Done(), releases
\* os.Stdin, and leaves WithRawTerminal to restore cooked terminal mode.
HandoverRelayStop ==
    /\ phase = "handover_exit_raw"
    /\ relayActive
    /\ relayActive' = FALSE
    /\ termMode' = "cooked"
    /\ UNCHANGED <<phase, detectorActive, phase2Vars, tx, remote, transfers>>

\* Enter Phase 2 (PickOrConfirm): starts RemoteHeartbeatKeeper on remoteReader
\* and cooked FilePicker/InteractionPort prompt on os.Stdin.
EnterPickOrConfirm ==
    /\ phase = "handover_exit_raw"
    /\ ~detectorActive
    /\ \/ /\ ModelSkipRelayStop                                          \* cov:hazard-only-start
          /\ relayActive                                                 \* cov:hazard-only-end
       \/ /\ ~relayActive
          /\ termMode = "cooked"
    /\ phase' = "pick_or_confirm"
    /\ keeper' = [state |-> "running", sawAbort |-> FALSE, sawEOF |-> FALSE]
    /\ picker' = [state |-> "waiting", cancelNotified |-> FALSE]
    /\ tx' = IdleTx
    /\ UNCHANGED <<termMode, phase1Vars, remote, transfers>>

\* ---------------------------------------------------------------------------
\* Phase 2: PickOrConfirm (cooked terminal) & RemoteHeartbeatKeeper Barrier
\* ---------------------------------------------------------------------------

\* Remote rz resends ZRINIT heartbeat (or sz resends ZFILE) while waiting for operator.
KeeperAbsorbHeartbeat ==
    /\ phase = "pick_or_confirm"
    /\ keeper.state = "running"
    /\ ~remote.eof
    /\ ~remote.aborted
    /\ remote.heartbeats < MaxHeartbeats
    /\ remote' = [remote EXCEPT !.heartbeats = @ + 1]
    /\ UNCHANGED <<phase, termMode, phase1Vars, phase2Vars, tx, transfers>>

\* Remote peer sends 5xCAN / ZABORT while operator is deciding in PickOrConfirm.
RemoteSendCancelInPick ==
    /\ phase = "pick_or_confirm"
    /\ ~remote.aborted
    /\ ~remote.eof
    /\ remote' = [remote EXCEPT !.aborted = TRUE]
    /\ UNCHANGED <<phase, termMode, phase1Vars, phase2Vars, tx, transfers>>

\* Remote peer disconnects (EOF) while operator is deciding in PickOrConfirm.
RemoteDisconnectInPick ==
    /\ phase = "pick_or_confirm"
    /\ ~remote.eof
    /\ ~remote.aborted
    /\ remote' = [remote EXCEPT !.eof = TRUE]
    /\ UNCHANGED <<phase, termMode, phase1Vars, phase2Vars, tx, transfers>>

\* RemoteHeartbeatKeeper observes remote 5xCAN or EOF, cancels decisionCtx,
\* unreads any trailing bytes, and exits cleanly.
KeeperObserveRemoteStop ==
    /\ phase = "pick_or_confirm"
    /\ keeper.state = "running"
    /\ (remote.aborted \/ remote.eof)
    /\ keeper' = [state |-> "idle", sawAbort |-> remote.aborted, sawEOF |-> remote.eof]
    /\ picker' = [picker EXCEPT !.cancelNotified = TRUE]
    /\ UNCHANGED <<phase, termMode, phase1Vars, tx, remote, transfers>>

\* FilePicker / Prompt unblocks promptly upon decisionCtx cancellation from keeper.
PickerUnblockOnCancel ==
    /\ phase = "pick_or_confirm"
    /\ picker.state = "waiting"
    /\ picker.cancelNotified
    /\ picker' = [picker EXCEPT !.state = "unblocked"]
    /\ phase' = "stop_keeper"
    /\ UNCHANGED <<termMode, phase1Vars, keeper, tx, remote, transfers>>

\* Operator selects files / confirms download or explicitly cancels (no fairness).
UserPickerDecide(choice) ==
    /\ phase = "pick_or_confirm"
    /\ picker.state = "waiting"
    /\ picker' = [picker EXCEPT !.state = choice]
    /\ keeper' = [keeper EXCEPT !.state = IF @ = "running" THEN "stopping" ELSE @]
    /\ phase' = "stop_keeper"
    /\ UNCHANGED <<termMode, phase1Vars, tx, remote, transfers>>

\* conc.RunScoped cancels keeperCtx and joins RemoteHeartbeatKeeper before returning.
KeeperFinishStopping ==
    /\ keeper.state = "stopping"
    /\ keeper' = [keeper EXCEPT !.state = "idle"]
    /\ UNCHANGED <<phase, termMode, phase1Vars, picker, tx, remote, transfers>>

\* Enter Phase 3 (ActiveTransfer): re-enter WithRawTerminal, start Sender/Receiver
\* on remoteReader and cancelable Ctrl+C watcher on os.Stdin.
StartActiveTransfer ==
    /\ phase = "stop_keeper"
    /\ picker.state = "accepted"
    /\ ~keeper.sawAbort
    /\ ~keeper.sawEOF
    /\ \/ /\ ModelSkipKeeperStop                                         \* cov:hazard-only-start
          /\ keeper.state = "stopping"                                   \* cov:hazard-only-end
       \/ keeper.state = "idle"
    /\ phase' = "active_transfer"
    /\ termMode' = "raw"
    /\ tx' = [engineActive |-> TRUE, watcherActive |-> TRUE, decisionMade |-> TRUE,
              userCtrlC |-> FALSE, done |-> FALSE]
    /\ picker' = IdlePicker
    /\ UNCHANGED <<phase1Vars, keeper, remote, transfers>>

\* After keeper stopped, canceled or remote-aborted decision routes to abort_to_normal
\* (or session_end on remote EOF).
RoutePickOutcomeToAbortOrEnd ==
    /\ phase = "stop_keeper"
    /\ keeper.state = "idle"
    /\ (picker.state \in {"canceled", "unblocked"} \/ keeper.sawAbort \/ keeper.sawEOF)
    /\ picker' = IdlePicker
    /\ phase' = IF keeper.sawEOF THEN "session_end" ELSE "abort_to_normal"
    /\ UNCHANGED <<termMode, phase1Vars, keeper, tx, remote, transfers>>

\* Send 8xCAN+10xBS+0x00 (when user canceled), drain cancel noise, re-enter NormalRelay.
AbortToNormalComplete ==
    /\ phase = "abort_to_normal"
    /\ phase' = "normal_raw"
    /\ termMode' = "raw"
    /\ detectorActive' = TRUE
    /\ relayActive' = TRUE
    /\ remote' = [remote EXCEPT !.trigger = "none", !.aborted = FALSE]
    /\ tx' = IdleTx
    /\ UNCHANGED <<phase2Vars, transfers>>

\* ---------------------------------------------------------------------------
\* Phase 3: ActiveTransfer (inside WithRawTerminal) & Clean Return
\* ---------------------------------------------------------------------------

\* Local raw watcher receives Ctrl+C (0x03) or Ctrl+X (0x18) during ActiveTransfer.
UserPressCtrlC ==
    /\ phase = "active_transfer"
    /\ tx.engineActive
    /\ tx.watcherActive
    /\ ~tx.userCtrlC
    /\ tx' = [tx EXCEPT !.userCtrlC = TRUE]
    /\ UNCHANGED <<phase, termMode, phase1Vars, phase2Vars, remote, transfers>>

\* Sender/Receiver completes file/batch (or aborts on Ctrl+C) and unreads tail bytes.
TransferEngineFinish ==
    /\ phase = "active_transfer"
    /\ tx.engineActive
    /\ tx' = [tx EXCEPT !.engineActive = FALSE, !.done = TRUE]
    /\ phase' = "transfer_exit_raw"
    /\ UNCHANGED <<termMode, phase1Vars, phase2Vars, remote, transfers>>

\* Remote SSH channel disconnects mid-transfer.
TransferEngineRemoteEOF ==
    /\ phase = "active_transfer"
    /\ tx.engineActive
    /\ ~remote.eof
    /\ remote' = [remote EXCEPT !.eof = TRUE]
    /\ tx' = [tx EXCEPT !.engineActive = FALSE, !.done = TRUE]
    /\ phase' = "transfer_exit_raw"
    /\ UNCHANGED <<termMode, phase1Vars, phase2Vars, transfers>>

\* conc.RunScoped stops cancelable term.Relay Ctrl+C watcher and leaves WithRawTerminal.
TransferWatcherStop ==
    /\ phase = "transfer_exit_raw"
    /\ tx.watcherActive
    /\ tx' = [tx EXCEPT !.watcherActive = FALSE]
    /\ termMode' = "cooked"
    /\ UNCHANGED <<phase, phase1Vars, phase2Vars, remote, transfers>>

\* After raw transfer exits to cooked mode, return cleanly to NormalRelay (or SessionEnd on EOF).
TransferReturnToNormal ==
    /\ phase = "transfer_exit_raw"
    /\ ~tx.engineActive
    /\ ~tx.watcherActive
    /\ termMode = "cooked"
    /\ tx' = IdleTx
    /\ IF remote.eof THEN
           /\ phase' = "session_end"
           /\ UNCHANGED <<termMode, phase1Vars, remote>>
       ELSE
           /\ phase' = "normal_raw"
           /\ termMode' = "raw"
           /\ detectorActive' = TRUE
           /\ relayActive' = TRUE
           /\ remote' = [remote EXCEPT !.trigger = "none", !.aborted = FALSE]
    /\ UNCHANGED <<phase2Vars, transfers>>

\* Multi-file sz download: after file #k exits raw mode cleanly (cooked), the next
\* ZFILE offer enters PickOrConfirm in cooked mode without re-entering NormalRelay.
TransferNextDownloadOffer ==
    /\ phase = "transfer_exit_raw"
    /\ ~tx.engineActive
    /\ ~tx.watcherActive
    /\ termMode = "cooked"
    /\ ~remote.eof
    /\ remote.trigger = "download"
    /\ ~tx.userCtrlC
    /\ transfers < MaxTransfers
    /\ transfers' = transfers + 1
    /\ phase' = "pick_or_confirm"
    /\ keeper' = [state |-> "running", sawAbort |-> FALSE, sawEOF |-> FALSE]
    /\ picker' = [state |-> "waiting", cancelNotified |-> FALSE]
    /\ tx' = IdleTx
    /\ UNCHANGED <<termMode, phase1Vars, remote>>

\* Terminal stutter once SSH session ends cleanly in cooked mode.
Terminated ==
    /\ phase = "session_end"
    /\ UNCHANGED vars

Next ==
    \/ \E k \in TriggerKinds : DetectorTrigger(k)
    \/ NormalRemoteEOF
    \/ NormalRelayExitOnEOF
    \/ HandoverRelayStop
    \/ EnterPickOrConfirm
    \/ KeeperAbsorbHeartbeat
    \/ RemoteSendCancelInPick
    \/ RemoteDisconnectInPick
    \/ KeeperObserveRemoteStop
    \/ PickerUnblockOnCancel
    \/ \E c \in UserChoices : UserPickerDecide(c)
    \/ KeeperFinishStopping
    \/ StartActiveTransfer
    \/ RoutePickOutcomeToAbortOrEnd
    \/ AbortToNormalComplete
    \/ UserPressCtrlC
    \/ TransferEngineFinish
    \/ TransferEngineRemoteEOF
    \/ TransferWatcherStop
    \/ TransferReturnToNormal
    \/ TransferNextDownloadOffer
    \/ Terminated

\* Pure weak fairness (zero SF_*) on protocol progress & cleanup actions only.
\* Optional user/environment actions (DetectorTrigger, NormalRemoteEOF,
\* KeeperAbsorbHeartbeat, RemoteSendCancelInPick, RemoteDisconnectInPick,
\* UserPickerDecide, UserPressCtrlC, TransferEngineRemoteEOF,
\* TransferNextDownloadOffer) intentionally have NO fairness so liveness
\* properties cannot be masked by user input or helper triggers.
Fairness ==
    /\ WF_vars(NormalRelayExitOnEOF)
    /\ WF_vars(HandoverRelayStop)
    /\ WF_vars(EnterPickOrConfirm)
    /\ WF_vars(KeeperObserveRemoteStop)
    /\ WF_vars(PickerUnblockOnCancel)
    /\ WF_vars(KeeperFinishStopping)
    /\ WF_vars(StartActiveTransfer)
    /\ WF_vars(RoutePickOutcomeToAbortOrEnd)
    /\ WF_vars(AbortToNormalComplete)
    /\ WF_vars(TransferEngineFinish)
    /\ WF_vars(TransferWatcherStop)
    /\ WF_vars(TransferReturnToNormal)

Spec == Init /\ [][Next]_vars /\ Fairness

\* ---------------------------------------------------------------------------
\* Safety Invariants
\* ---------------------------------------------------------------------------

TypeOK ==
    /\ phase \in Phases
    /\ termMode \in TermModes
    /\ detectorActive \in BOOLEAN
    /\ relayActive \in BOOLEAN
    /\ keeper \in [state : KeeperStates, sawAbort : BOOLEAN, sawEOF : BOOLEAN]
    /\ picker \in [state : PickerStates, cancelNotified : BOOLEAN]
    /\ tx \in [engineActive : BOOLEAN, watcherActive : BOOLEAN, decisionMade : BOOLEAN,
               userCtrlC : BOOLEAN, done : BOOLEAN]
    /\ remote \in [trigger : AllTriggers, eof : BOOLEAN, aborted : BOOLEAN, heartbeats : 0..MaxHeartbeats]
    /\ transfers \in 0..MaxTransfers

\* At most one goroutine ever reads remoteOut (BufferedContextReader) at any instant.
SingleRemoteReaderOwner ==
    Cardinality(RemoteReaderOwners) <= 1

\* At most one goroutine/prompt ever reads local os.Stdin at any instant.
SingleStdinOwner ==
    Cardinality(StdinOwners) <= 1

\* Physical terminal mode matches the active phase: cooked in PickOrConfirm,
\* StopKeeper, AbortToNormal, and SessionEnd; raw in NormalRelay and ActiveTransfer.
TerminalModeConsistent ==
    /\ (phase \in {"pick_or_confirm", "stop_keeper", "abort_to_normal", "session_end"}) => (termMode = "cooked")
    /\ (phase \in {"normal_raw", "active_transfer"}) => (termMode = "raw")
    /\ (picker.state = "waiting") => (termMode = "cooked")
    /\ (phase = "session_end") => (RemoteReaderOwners = {} /\ StdinOwners = {})

\* Active transfer engine never runs without an explicit accepted decision.
NoTransferWithoutDecision ==
    /\ tx.engineActive => (tx.decisionMade /\ remote.trigger /= "none")
    /\ (phase = "active_transfer") => tx.decisionMade

\* ---------------------------------------------------------------------------
\* Temporal / Liveness Properties
\* ---------------------------------------------------------------------------

\* Remote 5xCAN or EOF during PickOrConfirm always unblocks the waiting picker/prompt
\* via RemoteHeartbeatKeeper and converges cleanly to normal_raw or session_end,
\* even when the operator never interacts.
RemoteCancelUnblocksPicker ==
    ((phase = "pick_or_confirm") /\ (picker.state = "waiting") /\ (remote.aborted \/ remote.eof))
        ~> ((picker.state /= "waiting") /\ (phase \in {"normal_raw", "session_end"}))

\* Every active transfer exits raw mode and transitions cleanly to NormalRelay,
\* the next cooked file offer (multi-file sz), or SessionEnd; every abort returns
\* cleanly to NormalRelay.
TransferEventuallyReturnsOrExits ==
    /\ (phase = "active_transfer") ~> (phase \in {"normal_raw", "pick_or_confirm", "session_end"})
    /\ (phase = "abort_to_normal") ~> (phase = "normal_raw")

=============================================================================
