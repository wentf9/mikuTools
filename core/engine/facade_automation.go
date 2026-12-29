package engine

import (
	"context"

	"github.com/wentf9/xops-cli/core/engine/internal/engineutil"
	ucauto "github.com/wentf9/xops-cli/core/internal/usecase/automation"
)

func (f *AutomationFacade) BatchExec(ctx context.Context, req BatchExecRequest) (BatchExecReport, error) {
	defer engineutil.CloseOpStreams(req.OperationStream, req.NodeStreams)
	e := f.engine()
	var out BatchExecReport
	err := runOpErr(e, ctx, func(c context.Context) error {
		nodes, err := engineutil.ToAutoTargetNodes(req.Targets)
		if err != nil {
			return err
		}
		out, err = e.automation.BatchExec(c, ucauto.BatchExecRequest{
			Targets: nodes, Selector: req.Selector, Selection: req.Selection, CLIOptions: req.CLIOptions,
			AllowDNSResolve: req.AllowDNSResolve, AllowAdHocRules: req.AllowAdHocRules,
			ExcludeNodes: req.ExcludeNodes, ExcludeTags: req.ExcludeTags,
			Command: req.Command, CommandIntent: req.CommandIntent, StdinData: req.StdinData, ExecutionOverride: req.ExecutionOverride,
			Privilege: req.Privilege, UseNodePrivilegeFallback: req.UseNodePrivilegeFallback, PrivilegeTargetUser: req.PrivilegeTargetUser,
			PrivilegePasswordRef: req.PrivilegePasswordRef, PrivilegePromptMode: req.PrivilegePromptMode,
			Concurrency: req.Concurrency, MaxOutputBytes: req.MaxOutputBytes, OutputDir: req.OutputDir, FailFast: req.FailFast,
			Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream, NodeStreams: req.NodeStreams, NodeStreamFactory: req.NodeStreamFactory,
			OutputTransform: req.OutputTransform, OnTargetsResolved: req.OnTargetsResolved,
		})
		return err
	})
	return out, err
}

func (f *AutomationFacade) RunPlaybook(ctx context.Context, req PlaybookRequest) (PlaybookRunResult, error) {
	defer engineutil.CloseOpStreams(req.OperationStream, req.NodeStreams)
	e := f.engine()
	var out PlaybookRunResult
	err := runOpErr(e, ctx, func(c context.Context) error {
		nodes, err := engineutil.ToAutoTargetNodes(req.Targets)
		if err != nil {
			return err
		}
		out, err = e.automation.RunPlaybook(c, ucauto.PlaybookRequest{
			Playbook: req.Playbook, Targets: nodes, Selection: req.Selection, CLIOptions: req.CLIOptions,
			AllowDNSResolve: req.AllowDNSResolve, AllowAdHocRules: req.AllowAdHocRules,
			DefaultProfile: req.DefaultProfile,
			Privilege:      req.Privilege, UseNodePrivilegeFallback: req.UseNodePrivilegeFallback, PrivilegePasswordRef: req.PrivilegePasswordRef,
			PrivilegeTargetUser: req.PrivilegeTargetUser, PrivilegePromptMode: req.PrivilegePromptMode,
			ScopedSourceRoot: req.ScopedSourceRoot, Concurrency: req.Concurrency, Timeout: req.Timeout, ExtraVars: req.ExtraVars,
			Risk: req.Risk, Approver: req.Approver, OperationStream: req.OperationStream, NodeStreams: req.NodeStreams, NodeStreamFactory: req.NodeStreamFactory,
		})
		return err
	})
	return out, err
}
