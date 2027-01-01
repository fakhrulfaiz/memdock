package retrieval

import (
	"math"
	"time"
)

// EbbinghausDecay returns a retention factor in (0, 1] based on elapsed days since lastAccessed
// and the memory's stability half-life (in days):
//
//	retention = exp(-ln(2) * elapsedDays / stabilityDays)
//
// At elapsedDays == 0 -> 1.0; at elapsedDays == stabilityDays -> 0.5.
func EbbinghausDecay(lastAccessed, now time.Time, stabilityDays float64) float64 {
	if stabilityDays <= 0 || math.IsNaN(stabilityDays) || math.IsInf(stabilityDays, 0) {
		stabilityDays = 7.0
	}
	if lastAccessed.IsZero() || now.IsZero() || !now.After(lastAccessed) {
		return 1.0
	}
	elapsedDays := now.Sub(lastAccessed).Hours() / 24.0
	return math.Exp(-math.Ln2 * elapsedDays / stabilityDays)
}
