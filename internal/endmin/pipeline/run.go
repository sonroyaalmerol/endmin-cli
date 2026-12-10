package pipeline

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	ReviseCap           = 2
	outputDirName       = "output"
	outcomeFileSuffix   = ".outcome"
	runDirPerm          = 0o700
	stageOutputFilePerm = 0o600
)

var (
	ErrMissingOutput = errors.New("pipeline: no accepted output")
	ErrInvalidOutput = errors.New("pipeline: invalid output")
	ErrUnknownStage  = errors.New("pipeline: unknown stage")
	ErrNoDir         = errors.New("pipeline: run has no directory")
)

var stageFolders = map[StageID]string{
	StageResearch:  "01_research",
	StageDesign:    "02_design",
	StagePlan:      "03_plan",
	StageExecute:   "04_execute",
	StageDiscover:  "01_research",
	StageImplement: "04_execute",
	StageReview:    "04_execute",
	StageBrief:     "00_brief",
}

type Run struct {
	Dir     string
	Schemas Schemas
	Graph   Graph
	Files   Files

	mu        sync.Mutex
	revisions map[StageID]int
}

func (r *Run) files() Files {
	if r.Files != nil {
		return r.Files
	}
	return OSFiles{}
}

func (r *Run) Accept(o Output) ([]Violation, string, error) {
	schema, err := r.Schema(o.Stage)
	if err != nil {
		return nil, "", err
	}
	if violations := schema.Validate(o); len(violations) > 0 {
		return violations, "", nil
	}
	dir, err := r.outputDir(o.Stage)
	if err != nil {
		return nil, "", err
	}
	path := filepath.Join(dir, schema.File)
	if err := r.files().WriteFile(path, []byte(strings.TrimSpace(o.Markdown)+"\n"), stageOutputFilePerm); err != nil {
		return nil, "", err
	}
	sidecar := filepath.Join(dir, schema.File+outcomeFileSuffix)
	if err := r.files().WriteFile(sidecar, []byte(string(o.Outcome)+"\n"), stageOutputFilePerm); err != nil {
		return nil, "", err
	}
	return nil, path, nil
}

func (r *Run) Load(stage StageID) (Output, error) {
	schema, err := r.Schema(stage)
	if err != nil {
		return Output{}, err
	}
	dir, err := r.outputDir(stage)
	if err != nil {
		return Output{}, err
	}
	path := filepath.Join(dir, schema.File)
	data, err := r.files().ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Output{}, fmt.Errorf("%w: %s", ErrMissingOutput, stage)
		}
		return Output{}, err
	}
	outcomeData, err := r.files().ReadFile(filepath.Join(dir, schema.File+outcomeFileSuffix))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return Output{}, fmt.Errorf("%w: %s has no stored outcome", ErrInvalidOutput, stage)
		}
		return Output{}, err
	}
	o := Output{
		Stage:    stage,
		Outcome:  Outcome(strings.TrimSpace(string(outcomeData))),
		Markdown: string(data),
	}
	if violations := schema.Validate(o); len(violations) > 0 {
		return Output{}, fmt.Errorf("%w: %s: %s", ErrInvalidOutput, stage, violationText(violations))
	}
	return o, nil
}

func (r *Run) Advance(from StageID, verdict Verdict) (StageID, error) {
	parsed, err := ParseVerdict(string(verdict))
	if err != nil {
		return "", err
	}
	o, err := r.Load(from)
	if err != nil {
		return "", err
	}
	effective := parsed
	if parsed == VerdictRevise {
		r.mu.Lock()
		if r.revisions == nil {
			r.revisions = make(map[StageID]int)
		}
		if r.revisions[from] >= ReviseCap {
			effective = VerdictAccept
		} else {
			r.revisions[from]++
		}
		r.mu.Unlock()
	}
	next, err := r.Graph.Next(from, effective, o.Outcome)
	if err != nil {
		return "", err
	}
	if next != from {
		r.mu.Lock()
		delete(r.revisions, from)
		r.mu.Unlock()
	}
	return next, nil
}

func (r *Run) ReviseCount(stage StageID) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.revisions[stage]
}

func (r *Run) Schema(stage StageID) (Schema, error) {
	if schema, ok := r.Schemas[stage]; ok {
		return schema, nil
	}
	if schema, ok := Lookup(stage); ok {
		return schema, nil
	}
	return Schema{}, fmt.Errorf("%w: %q", ErrUnknownStage, stage)
}

func (r *Run) OutputPath(stage StageID) (string, error) {
	schema, err := r.Schema(stage)
	if err != nil {
		return "", err
	}
	dir, err := r.outputDir(stage)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, schema.File), nil
}

func (r *Run) outputDir(stage StageID) (string, error) {
	if strings.TrimSpace(r.Dir) == "" {
		return "", ErrNoDir
	}
	folder, ok := stageFolders[stage]
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrUnknownStage, stage)
	}
	return filepath.Join(r.Dir, folder, outputDirName), nil
}

func violationText(violations []Violation) string {
	details := make([]string, len(violations))
	for i, violation := range violations {
		details[i] = violation.Detail
	}
	return strings.Join(details, "; ")
}

func writeAtomic(path string, data []byte, perm fs.FileMode) (err error) {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	f, err := os.CreateTemp(dir, "."+base+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(tmp))
		}
	}()
	if _, err = f.Write(data); err != nil {
		return errors.Join(err, f.Close())
	}
	if err = f.Chmod(perm); err != nil {
		return errors.Join(err, f.Close())
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
