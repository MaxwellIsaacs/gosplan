// Owned by task 3.c of OPERATION_VITTLES; stub until then.

package budget

// CalibrateInput is every input of `nr budget calibrate` (spec §15.3).
type CalibrateInput struct{}

// Calibration is the result of Calibrate (spec §15.3).
type Calibration struct{}

// Calibrate checks whether the budget model is working (spec §15.3).
func Calibrate(in CalibrateInput) Calibration { return Calibration{} }
