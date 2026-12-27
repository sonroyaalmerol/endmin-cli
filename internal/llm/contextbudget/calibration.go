package contextbudget

type Calibration struct {
	Reported  int64
	Estimated int64
}

func (c Calibration) underestimates() bool {
	return c.Estimated > 0 && c.Reported > c.Estimated
}

func (c Calibration) Tokens(estimated int64) int64 {
	if !c.underestimates() {
		return estimated
	}
	return estimated * c.Reported / c.Estimated
}

func (c Calibration) EstimateFor(tokens int64) int64 {
	if !c.underestimates() {
		return tokens
	}
	return max(tokens*c.Estimated/c.Reported, 1)
}

func (c Calibration) Grown(estimated int64) int64 {
	if !c.underestimates() {
		return estimated
	}
	return max(estimated, c.Reported+estimated-c.Estimated)
}

func (c Calibration) Rescaled(estimated int64) Calibration {
	return Calibration{Reported: c.Tokens(estimated), Estimated: estimated}
}
