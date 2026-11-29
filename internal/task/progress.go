package task

import "math"

// NormalizeProgress clamps a percentage to [0, 100]. Values below 1 are
// percentages too; inferring a fraction would inflate early file progress.
func NormalizeProgress(progress float64) float64 {
	if math.IsNaN(progress) || math.IsInf(progress, 0) {
		return 0
	}
	if progress < 0 {
		return 0
	}
	if progress > 100 {
		return 100
	}
	return progress
}
