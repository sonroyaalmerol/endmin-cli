package quota

import (
	"time"
)

// PlanKind is how a provider charges an account.
type PlanKind string

const (
	// PlanSubscription is a plan whose limits refill on a schedule.
	PlanSubscription PlanKind = "subscription"
	// PlanBalance is prepaid credit that use spends until it is topped up.
	PlanBalance PlanKind = "balance"
	// PlanAllowance is pay as you go with a free share that refills.
	PlanAllowance PlanKind = "allowance"
)

// QuotaGroup is one pool of quota: models in it share each bucket.
type QuotaGroup struct {
	Name    string
	Models  []string
	Kind    PlanKind
	Plan    string
	Buckets []QuotaBucket
	Balance *Balance
	// Note is what the provider said that the numbers do not, such as why
	// there are none.
	Note string
}

// QuotaBucket is one limit of a quota group that refills at Reset.
type QuotaBucket struct {
	Window    string    `json:"window"`
	Remaining float64   `json:"remaining_fraction"`
	Reset     time.Time `json:"reset_time"`
	// Scope narrows the limit to part of the group, such as "Opus".
	Scope string `json:"-"`
	// Used and Limit count Unit, when the provider says.
	Used  float64 `json:"-"`
	Limit float64 `json:"-"`
	Unit  string  `json:"-"`
}

// Balance is money held with a provider.
type Balance struct {
	Currency string
	// Amount is what is left to spend.
	Amount float64
	// Granted is the part of Amount that was given rather than bought.
	Granted float64
	// Spent is what was spent so far, when the provider says.
	Spent float64
}
