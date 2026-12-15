package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/sonroyaalmerol/endmin-cli/internal/endmin/workflow"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

const (
	EventKnowledgeIndexed = "knowledge_indexed"
	EventKnowledgeFailed  = "knowledge_failed"

	knowledgeSnippetMax    = 400
	knowledgeEvidenceStage = "evidence"
)

type KnowledgeIndexedData struct {
	Run      string `json:"run"`
	Chunks   int    `json:"chunks"`
	Entities int    `json:"entities"`
}

type KnowledgeFailedData struct {
	Run   string `json:"run"`
	Error string `json:"error"`
}

type Indexer interface {
	Index(ctx context.Context, runID, cwd string, docs []workflow.KnowledgeDoc) (workflow.KnowledgeStats, error)
}

type workflowKnowledgeParams struct {
	Query string `json:"query"`
	K     int    `json:"k,omitempty"`
	Scope string `json:"scope,omitempty"`
}

func (e *Engine) indexKnowledge(ctx context.Context, id string) {
	if e.cfg.Knowledge == nil {
		return
	}
	cwd, err := e.runCwd(id)
	if err != nil {
		e.emit(EventKnowledgeFailed, KnowledgeFailedData{Run: id, Error: err.Error()})
		return
	}
	docs, err := e.knowledgeDocs(id)
	if err != nil {
		e.emit(EventKnowledgeFailed, KnowledgeFailedData{Run: id, Error: err.Error()})
		return
	}
	stats, err := e.cfg.Knowledge.Index(ctx, id, cwd, docs)
	if err != nil {
		e.emit(EventKnowledgeFailed, KnowledgeFailedData{Run: id, Error: err.Error()})
		return
	}
	e.emit(EventKnowledgeIndexed, KnowledgeIndexedData{Run: id, Chunks: stats.Chunks, Entities: stats.Entities})
}

func (e *Engine) HasKnowledgeMap(id string) bool {
	return e.hasKnowledgeMap(id)
}

func (e *Engine) hasKnowledgeMap(id string) bool {
	index := filepath.Join(e.store.RunDir(id), "knowledge", "index.md")
	_, err := e.store.Stat(index)
	return err == nil
}

func (e *Engine) runCwd(id string) (string, error) {
	data, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), "cwd.txt"))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func (e *Engine) knowledgeDocs(id string) ([]workflow.KnowledgeDoc, error) {
	var docs []workflow.KnowledgeDoc
	task, err := e.store.ReadFile(filepath.Join(e.store.RunDir(id), "task.md"))
	if err == nil && strings.TrimSpace(string(task)) != "" {
		docs = append(docs, workflow.KnowledgeDoc{Stage: "task", File: "task.md", Markdown: string(task)})
	}
	docs, err = e.appendEvidenceDocs(id, docs)
	if err != nil {
		return nil, err
	}
	stage := workflow.Stages[workflow.StageResearch]
	output := e.store.StageOutput(id, workflow.StageResearch)
	entries, err := e.store.ReadDir(output)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return docs, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		data, err := e.store.ReadFile(filepath.Join(output, name))
		if err != nil {
			return nil, err
		}
		docs = append(docs, workflow.KnowledgeDoc{
			Stage:    stage.Name,
			File:     stage.Folder + "/output/" + name,
			Markdown: string(data),
		})
	}
	return docs, nil
}

func (e *Engine) appendEvidenceDocs(id string, docs []workflow.KnowledgeDoc) ([]workflow.KnowledgeDoc, error) {
	dir := e.evidenceDir(id)
	entries, err := e.store.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return docs, nil
		}
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !entry.Type().IsRegular() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		names = append(names, entry.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		data, err := e.store.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		docs = append(docs, workflow.KnowledgeDoc{Stage: knowledgeEvidenceStage, File: evidenceDirRel + "/" + name, Markdown: string(data)})
	}
	return docs, nil
}

func (e *Engine) workflowKnowledgeSearch(ctx context.Context, raw json.RawMessage) (ToolResult, error) {
	var params workflowKnowledgeParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return ToolResult{}, err
	}
	if strings.TrimSpace(params.Query) == "" {
		return ToolResult{}, errors.New(ErrKnowledgeQuery)
	}
	marker, ok := e.liveMarker()
	if !ok {
		return ToolResult{}, errors.New(ErrNoActiveStage)
	}
	scope := workflow.KnowledgeScopeRun
	switch workflow.KnowledgeScope(strings.TrimSpace(params.Scope)) {
	case "", workflow.KnowledgeScopeRun:
	case workflow.KnowledgeScopeProject:
		scope = workflow.KnowledgeScopeProject
	default:
		return ToolResult{}, errors.New(ErrKnowledgeScope)
	}
	cwd, err := e.runCwd(marker.ID)
	if err != nil {
		return ToolResult{}, err
	}
	hits, err := workflow.KnowledgeSearch(ctx, e.store.DB(), params.Query, scope, marker.ID, cwd, params.K)
	if err != nil {
		return ToolResult{}, err
	}
	if len(hits) == 0 {
		return ToolResult{Text: ErrKnowledgeEmpty}, nil
	}
	lines := make([]string, 0, len(hits)*3)
	for _, hit := range hits {
		if hit.Run == marker.ID {
			path := filepath.Join(e.store.RunDir(hit.Run), "knowledge", "chunks", fmt.Sprintf("%d.md", hit.Ordinal))
			lines = append(lines, fmt.Sprintf("%s score=%.3f file=%s heading=%s", path, hit.Score, hit.File, hit.Heading))
		} else {
			lines = append(lines, fmt.Sprintf("run=%s snippet only score=%.3f file=%s heading=%s", hit.Run, hit.Score, hit.File, hit.Heading))
		}
		lines = append(lines, workflow.KnowledgeSnippet(hit.Text, knowledgeSnippetMax), "")
	}
	return ToolResult{Text: strings.Join(lines, "\n")}, nil
}
