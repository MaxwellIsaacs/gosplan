// Owned by task 2.a of OPERATION_VITTLES; stub until then.

package budget

import "time"

// BurnRate is a pool's burn rate over its segments (spec §8.2).
func BurnRate(segs [][]Obs, now time.Time, lookback time.Duration, fit Fit) Rate {
	return Rate{Basis: "unimplemented"}
}

// ViewPool is one pool at decision time (spec §7, §8).
func ViewPool(pool string, rows []Obs, floor *Obs, fit Fit, now time.Time, c Config) PoolView {
	return PoolView{Pool: pool, Rate: Rate{Basis: "unimplemented"}, HorizonBasis: "unimplemented", Fit: fit}
}

// Applies reports whether pool applies to model (spec §7.2).
func Applies(pool, model string, families []string) bool { return false }
