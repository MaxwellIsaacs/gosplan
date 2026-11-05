// Owned by task 2.a of OPERATION_VITTLES; stub until then.

package budget

// Quantile is the nearest-rank q-quantile of xs (unsorted, len >= 1).
func Quantile(xs []float64, q float64) float64 { return 0 }

// EstimateFor is model's token, duration and USD estimate (spec §9.1).
func EstimateFor(model string, samples []Sample, maxTurns int, c Config) Estimate {
	return Estimate{Model: model, TokensBasis: "unimplemented", DurationBasis: "unimplemented", USDBasis: "unimplemented"}
}
