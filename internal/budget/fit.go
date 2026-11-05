// Owned by task 2.a of OPERATION_VITTLES; stub until then.

package budget

import "time"

// Intervals builds the fit intervals of one pool (spec §9.3).
func Intervals(pool string, rows []Obs, spans []Span, families []string, eps float64, now time.Time, lookback time.Duration) []Interval {
	return nil
}

// FitRatio fits the pool's token->utilisation ratio (spec §9.3): min_points,
// max_interval, max_rel_se.
func FitRatio(pool string, iv []Interval, c Config) Fit {
	return Fit{Pool: pool, Basis: "unimplemented"}
}
