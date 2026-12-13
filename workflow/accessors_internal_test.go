package workflow

import (
	"slices"

	"github.com/sonroyaalmerol/endmin-cli/agent"
)

func (h *Host) governanceNotices() []string {
	return h.queue.notices()
}

func (h *Host) policy() agent.PermissionPolicy {
	return &StagePolicy{host: h, profile: h.opts.AgentProfile}
}

func (h *Host) pending() int {
	return h.queue.pending()
}

func (h *Host) lastSent() []string {
	return h.queue.sentTexts()
}

func (q *runQueue) wasAborted() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.aborted
}

func (q *runQueue) sentTexts() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.sent)
}

func (q *runQueue) notices() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return slices.Clone(q.governance)
}
