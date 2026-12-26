package zrelay

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/wentf9/xops-cli/core/domain/security"
	domzmodem "github.com/wentf9/xops-cli/core/domain/zmodem"
	"github.com/wentf9/xops-cli/core/internal/gate"
	"github.com/wentf9/xops-cli/core/ports"
)

func recordInlineFileSubAudit(
	ctx context.Context,
	g gate.Authorizer,
	baseline gate.AuthorizedBaseline,
	rec AuditFileRecord,
) error {
	if g == nil || !baseline.IsValid() {
		return nil
	}
	auditCtx := context.WithoutCancel(ctx)
	baseBind := baseline.Binding()
	action := "zmodem_inline_download"
	if rec.Direction == domzmodem.DirectionSend {
		action = "zmodem_inline_upload"
	}
	safeName := domzmodem.DisplaySafeName(rec.FileName)
	params := map[string]string{
		"file_name":         safeName,
		"bytes_transferred": strconv.FormatUint(rec.BytesTransferred, 10),
		"total_size":        strconv.FormatUint(rec.TotalSize, 10),
		"resumed_from":      strconv.FormatUint(rec.ResumedFrom, 10),
		"status":            rec.Status,
	}
	if rec.LocalPath != "" {
		params["local_path"] = domzmodem.DisplaySafeName(rec.LocalPath)
	}
	if dig, ok := rec.Digest.Get(); ok && dig.IsValid() {
		params["sha256"] = dig.String()
	}
	subBind, err := security.NewOperationBinding(security.OperationBindingSpec{
		Capability: baseBind.Capability(),
		Tool:       "zmodem",
		Action:     action,
		NodeID:     baseBind.NodeID(),
		NodeIDs:    baseBind.NodeIDs(),
		Endpoint:   baseBind.Endpoint(),
		PlanDigest: baseBind.PlanDigest(),
		Parameters: params,
	})
	if err != nil {
		return err
	}
	nodeLabel := baseBind.NodeID()
	if nodeLabel == "" {
		nodeLabel = "unknown"
	}
	spec := gate.SubAuditSpec{
		Binding: subBind,
		Summary: fmt.Sprintf("%s %s on %s (%d bytes)", action, safeName, nodeLabel, rec.BytesTransferred),
		Reason:  action,
	}
	return gate.WithBaselineSubAudit(auditCtx, g, baseline, spec, func(context.Context) error { return nil })
}

func recordInlineBatchSubAudits(
	ctx context.Context,
	g gate.Authorizer,
	baseline gate.AuthorizedBaseline,
	records []AuditFileRecord,
) error {
	var firstErr error
	for _, rec := range records {
		if err := recordInlineFileSubAudit(ctx, g, baseline, rec); err != nil {
			if isCriticalAuditErr(err) {
				return err
			}
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func isCriticalAuditErr(err error) bool {
	return errors.Is(err, gate.ErrGateHalted) || errors.Is(err, ports.ErrAuditPostWrite)
}
