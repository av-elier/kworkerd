package controller

import (
	"math"
	"strconv"
	"testing"
)

func TestInt32PointerClampsBounds(t *testing.T) {
	if got := *int32Pointer(42); got != 42 {
		t.Fatalf("got %d, want 42", got)
	}
	if strconv.IntSize > 32 {
		hi := int64(math.MaxInt32) + 100
		lo := int64(math.MinInt32) - 100
		if got := *int32Pointer(int(hi)); got != math.MaxInt32 {
			t.Fatalf("overflow clamp got %d, want %d", got, math.MaxInt32)
		}
		if got := *int32Pointer(int(lo)); got != math.MinInt32 {
			t.Fatalf("underflow clamp got %d, want %d", got, math.MinInt32)
		}
	}
}
