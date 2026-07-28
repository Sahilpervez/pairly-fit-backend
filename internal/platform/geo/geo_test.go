package geo

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEncode_UsesDefaultPrecision(t *testing.T) {
	// Bangalore.
	h := Encode(12.9716, 77.5946)
	assert.Len(t, h, defaultPrecision)

	// Same cell for a nearby point, different cell for a far one.
	assert.Equal(t, h, Encode(12.9720, 77.5950))
	assert.NotEqual(t, h, Encode(48.8566, 2.3522)) // Paris
}

// TestNeighbors_IncludesSelfFirst pins the contract discovery relies on: the
// returned slice is the 3x3 block, with the center cell at index 0.
func TestNeighbors_IncludesSelfFirst(t *testing.T) {
	h := Encode(12.9716, 77.5946)
	n := Neighbors(h)

	require.Len(t, n, 9, "center cell plus its 8 neighbors")
	assert.Equal(t, h, n[0], "the viewer's own cell must be searched first")

	seen := make(map[string]bool, len(n))
	for _, c := range n {
		assert.False(t, seen[c], "neighbor list must not repeat a cell: %s", c)
		seen[c] = true
	}
}

func TestDistance(t *testing.T) {
	cases := []struct {
		name                   string
		lat1, lng1, lat2, lng2 float64
		wantKm                 float64
		tolKm                  float64
	}{
		{"identical point is zero", 12.9716, 77.5946, 12.9716, 77.5946, 0, 0.0001},
		// Great-circle reference distances.
		{"bangalore to mumbai", 12.9716, 77.5946, 19.0760, 72.8777, 845, 15},
		{"london to paris", 51.5074, -0.1278, 48.8566, 2.3522, 344, 5},
		{"equator quarter turn", 0, 0, 0, 90, 10007, 20},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Distance(tc.lat1, tc.lng1, tc.lat2, tc.lng2)
			assert.InDelta(t, tc.wantKm, got, tc.tolKm)
		})
	}
}

// TestDistance_IsSymmetric: the feed sorts on this value, so an asymmetry
// would make A→B and B→A disagree about who is nearer.
func TestDistance_IsSymmetric(t *testing.T) {
	ab := Distance(12.9716, 77.5946, 19.0760, 72.8777)
	ba := Distance(19.0760, 72.8777, 12.9716, 77.5946)
	assert.InDelta(t, ab, ba, 1e-9)
}

// TestDistance_AntipodalIsHalfCircumference guards the haversine's numerically
// awkward case, where a naive acos implementation loses precision or NaNs.
func TestDistance_AntipodalIsHalfCircumference(t *testing.T) {
	got := Distance(0, 0, 0, 180)
	assert.False(t, math.IsNaN(got), "antipodal points must not produce NaN")
	assert.InDelta(t, math.Pi*earthRadiusKm, got, 1)
}
