package toolbridge

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/sonroyaalmerol/endmin-cli/internal/llm/mcp"
)

type deferringHandler struct {
	mcp.Handler
	host Host
	set  func() mcp.DeferredSet
}

func deferring(tools mcp.Handler, host Host) *deferringHandler {
	return &deferringHandler{Handler: tools, host: host, set: sync.OnceValue(func() mcp.DeferredSet {
		return deferredSet(tools.Tools(), host)
	})}
}

func deferredSet(offered []mcp.Tool, host Host) mcp.DeferredSet {
	specs := host.Describe().Tools
	var deferred []mcp.DeferredTool
	for _, spec := range specs {
		if !spec.Deferred {
			continue
		}
		if i := slices.IndexFunc(offered, func(tool mcp.Tool) bool { return tool.Name == spec.Name }); i >= 0 {
			deferred = append(deferred, mcp.DeferredTool{Tool: offered[i], Label: spec.Label, Prompt: spec.Prompt})
		}
	}
	set, err := mcp.NewDeferredSet(deferred)
	if err != nil {
		host.Log().Warn("workflow: deferred tools", fieldError, err)
	}
	return set
}

func (d *deferringHandler) Parallel(name string) bool { return mcp.RunsParallel(d.Handler, name) }

func (d *deferringHandler) ReadOnly(name string) bool { return mcp.ReadsOnly(d.Handler, name) }

func (d *deferringHandler) Tools() []mcp.Tool {
	set := d.set()
	listed := slices.DeleteFunc(d.Handler.Tools(), func(tool mcp.Tool) bool { return set.Has(tool.Name) })
	return append(listed, set.Tools()...)
}

func (d *deferringHandler) Call(ctx context.Context, name string, args json.RawMessage, progress func(string)) (mcp.Result, error) {
	switch name {
	case mcp.LoadToolName:
		started := time.Now()
		tool, result := d.set().PermittingOnly(d.host.ToolActive).Load(args)
		if d.set().Has(tool) && !d.host.ToolActive(tool) {
			result = mcp.Result{IsError: true, Text: d.host.InactiveTool(tool)}
		}
		return d.answer(name, args, result, started), nil
	case mcp.RunToolName:
		started := time.Now()
		tool, inner, refusal := d.set().Unwrap(args)
		if refusal != nil {
			return d.answer(name, args, *refusal, started), nil
		}
		return d.Handler.Call(ctx, tool, inner, progress)
	}
	return d.Handler.Call(ctx, name, args, progress)
}

func (d *deferringHandler) answer(name string, args json.RawMessage, result mcp.Result, started time.Time) mcp.Result {
	if text, ended := d.host.PastEnd(); ended {
		result = mcp.Result{IsError: true, Text: text}
	}
	if !d.host.APISession() {
		d.host.RecordTool(name, args, result.IsError, started, len(result.Text))
	}
	return result
}
