package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const SnapshotName = "workflow-livebench.json"

var ErrNoModels = errors.New("snapshot has no models")

type Price struct {
	In  float64 `json:"in"`
	Out float64 `json:"out"`
}

type Snapshot struct {
	Release string                        `json:"release,omitempty"`
	Fetched time.Time                     `json:"fetched"`
	P10     map[string]float64            `json:"p10"`
	P90     map[string]float64            `json:"p90"`
	Models  map[string]map[string]float64 `json:"models"`
	Prices  map[string]Price              `json:"prices,omitempty"`
}

func SnapshotPath(agentDir string) string {
	return filepath.Join(agentDir, SnapshotName)
}

func LoadSnapshot(path string) (Snapshot, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Snapshot{}, err
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return Snapshot{}, fmt.Errorf("invalid JSON: %w", err)
	}
	if len(snap.Models) == 0 {
		return snap, ErrNoModels
	}
	return snap, nil
}

func (s Snapshot) Stale(now time.Time, days int) bool {
	if days <= 0 {
		return false
	}
	if s.Fetched.IsZero() {
		return true
	}
	return now.Sub(s.Fetched) > time.Duration(days)*24*time.Hour
}
