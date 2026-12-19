package app

// openMetricsPage shows the full-screen metrics dashboard on a fresh scope
// list, loading stored runs in the background.
func (a *App) openMetricsPage() Cmd {
	if a.metricsPage != nil {
		return nil
	}
	a.usagePage = nil
	a.metricsPage = newMetricsPage(a.opts.Metrics)
	a.metricsPage.rebuildScopes(a.activeSession, a.currentRunID())
	a.metricsTickGen++
	a.metricsTickArmed = true
	return Batch(a.metricsPage.loadStoredRuns(), a.metricsTickCmd(a.metricsTickGen))
}

func (a *App) closeMetricsPage() {
	if a.metricsPage == nil {
		return
	}
	a.metricsPage = nil
	a.metricsTickArmed = false
}

func (a *App) toggleMetricsPage() Cmd {
	if a.metricsPage != nil {
		a.closeMetricsPage()
		return nil
	}
	return a.openMetricsPage()
}

// currentRunID names the live workflow run the active run belongs to, if any.
func (a *App) currentRunID() string {
	if a.run == nil {
		return ""
	}
	return a.run.Checkpoint().WorkflowRunID
}

// metricsTick refreshes a live scope once a second until the page closes; a
// tick from an earlier generation is dropped.
func (a *App) metricsTick(msg metricsTickMsg) Cmd {
	if a.metricsPage == nil || !a.metricsTickArmed || msg.gen != a.metricsTickGen {
		return nil
	}
	return a.metricsTickCmd(msg.gen)
}

func (a *App) metricsStoredRuns(msg metricsStoredRunsMsg) Cmd {
	if a.metricsPage == nil {
		return nil
	}
	a.metricsPage.applyStoredRuns(msg)
	a.metricsPage.rebuildScopes(a.activeSession, a.currentRunID())
	return a.metricsPage.ensureLoaded()
}

func (a *App) metricsRunLoaded(msg metricsRunLoadedMsg) Cmd {
	if a.metricsPage == nil {
		return nil
	}
	return a.metricsPage.applyRunLoaded(msg)
}
