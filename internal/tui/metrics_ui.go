package tui

import (
	tea "charm.land/bubbletea/v2"
)

// openMetricsPage shows the full-screen metrics dashboard on a fresh scope
// list, loading stored runs in the background.
func (a *ui) openMetricsPage() tea.Cmd {
	if a.metricsPage != nil {
		return nil
	}
	a.metricsPage = newMetricsPage(a.opts.Metrics)
	a.metricsPage.rebuildScopes(a.activeSession, a.currentRunID())
	a.metricsTickGen++
	a.metricsTickArmed = true
	return tea.Batch(a.metricsPage.loadStoredRuns(), metricsTickCmd(a.metricsTickGen))
}

func (a *ui) closeMetricsPage() {
	if a.metricsPage == nil {
		return
	}
	a.metricsPage = nil
	a.metricsTickArmed = false
}

func (a *ui) toggleMetricsPage() tea.Cmd {
	if a.metricsPage != nil {
		a.closeMetricsPage()
		return nil
	}
	return a.openMetricsPage()
}

// currentRunID names the live workflow run the active run belongs to, if any.
func (a *ui) currentRunID() string {
	if a.run == nil {
		return ""
	}
	return a.run.Checkpoint().WorkflowRunID
}

// metricsTick refreshes a live scope once a second until the page closes; a
// tick from an earlier generation is dropped.
func (a *ui) metricsTick(msg metricsTickMsg) tea.Cmd {
	if a.metricsPage == nil || !a.metricsTickArmed || msg.gen != a.metricsTickGen {
		return nil
	}
	return metricsTickCmd(msg.gen)
}

func (a *ui) metricsStoredRuns(msg metricsStoredRunsMsg) tea.Cmd {
	if a.metricsPage == nil {
		return nil
	}
	a.metricsPage.applyStoredRuns(msg)
	a.metricsPage.rebuildScopes(a.activeSession, a.currentRunID())
	return a.metricsPage.ensureLoaded()
}

func (a *ui) metricsRunLoaded(msg metricsRunLoadedMsg) tea.Cmd {
	if a.metricsPage == nil {
		return nil
	}
	return a.metricsPage.applyRunLoaded(msg)
}
