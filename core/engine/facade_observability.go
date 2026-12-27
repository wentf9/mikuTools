package engine

import (
	"context"

	"github.com/wentf9/xops-cli/core/domain/plan"
	ucobs "github.com/wentf9/xops-cli/core/internal/usecase/observability"
)

func (f *ObservabilityFacade) StreamMetrics(ctx context.Context, req MetricsStreamRequest) (MetricsStreamResult, error) {
	e := f.engine()
	var out MetricsStreamResult
	err := runTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.observability.StreamMetrics(c, ucobs.MetricsStreamRequest{
			Plan:            r.Plan(),
			NodeID:          r.NodeID(),
			Profile:         req.Profile,
			Interval:        req.Interval,
			MaxSamples:      req.MaxSamples,
			TopProcesses:    req.TopProcesses,
			SortBy:          req.SortBy,
			Timeout:         req.Timeout,
			OnFrame:         req.OnFrame,
			Risk:            req.Risk,
			Approver:        req.Approver,
			OperationStream: req.OperationStream,
		})
		return rErr
	})
	return out, err
}

func (f *ObservabilityFacade) StreamLogs(ctx context.Context, req LogStreamRequest) (LogStreamResult, error) {
	e := f.engine()
	var out LogStreamResult
	err := runTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.observability.StreamLogs(c, ucobs.LogStreamRequest{
			Plan:            r.Plan(),
			NodeID:          r.NodeID(),
			Profile:         req.Profile,
			Target:          req.Target,
			TailLines:       req.TailLines,
			Follow:          req.Follow,
			MaxBytes:        req.MaxBytes,
			Timeout:         req.Timeout,
			Output:          req.Output,
			Risk:            req.Risk,
			Approver:        req.Approver,
			OperationStream: req.OperationStream,
		})
		return rErr
	})
	return out, err
}

func (f *ObservabilityFacade) ExecuteGUI(ctx context.Context, req GUIExecRequest) (GUIExecResult, error) {
	e := f.engine()
	var out GUIExecResult
	err := runTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.observability.ExecuteGUI(c, ucobs.GUIExecRequest{
			Plan:            r.Plan(),
			NodeID:          r.NodeID(),
			Profile:         req.Profile,
			Spec:            req.Spec,
			Artifact:        req.Artifact,
			Timeout:         req.Timeout,
			Risk:            req.Risk,
			Approver:        req.Approver,
			OperationStream: req.OperationStream,
		})
		return rErr
	})
	return out, err
}

func (f *ObservabilityFacade) OpenGUISession(ctx context.Context, req OpenGUISessionRequest) (GUISessionInfo, error) {
	e := f.engine()
	var out GUISessionInfo
	err := runTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.observability.OpenGUISession(c, ucobs.OpenGUISessionRequest{
			Plan:            r.Plan(),
			NodeID:          r.NodeID(),
			Spec:            req.Spec,
			Risk:            req.Risk,
			Approver:        req.Approver,
			OperationStream: req.OperationStream,
		})
		return rErr
	})
	return out, err
}

func (f *ObservabilityFacade) InspectGUISession(ctx context.Context, handle plan.ManagedHandle[plan.KindTunnel]) (GUISessionStatus, error) {
	e := f.engine()
	var out GUISessionStatus
	err := runOpErr(e, ctx, func(c context.Context) error {
		var rErr error
		out, rErr = e.observability.InspectGUISession(c, handle)
		return rErr
	})
	return out, err
}

func (f *ObservabilityFacade) CloseGUISession(ctx context.Context, handle plan.ManagedHandle[plan.KindTunnel]) error {
	e := f.engine()
	return runOpErr(e, ctx, func(c context.Context) error { return e.observability.CloseGUISession(c, handle) })
}

func (f *ObservabilityFacade) ListDockerContainers(ctx context.Context, req ListDockerContainersRequest) (ListDockerContainersResult, error) {
	e := f.engine()
	var out ListDockerContainersResult
	err := runTargetOpErr(e, ctx, req.RemoteCall, func(c context.Context, r ResolvedTarget) error {
		var rErr error
		out, rErr = e.observability.ListDockerContainers(c, ucobs.ListDockerContainersRequest{
			Plan: r.Plan(), NodeID: r.NodeID(), IncludeStopped: req.IncludeStopped,
			MaxContainers: req.MaxContainers, Profile: req.Profile, Timeout: req.Timeout,
			Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream,
		})
		return rErr
	})
	return out, err
}
