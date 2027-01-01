package telemetry

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestRunControlVariantBenchmark(t *testing.T) {
	// Measure the supplied delays exactly, independently of scheduler stalls.
	synctest.Test(t, checkControlVariantBenchmark)
}

func checkControlVariantBenchmark(t *testing.T) {
	controlFn := func() error {
		time.Sleep(50 * time.Millisecond)
		return nil
	}

	experimentFn := func() error {
		time.Sleep(60 * time.Millisecond) // 60ms = 20% overhead
		return nil
	}

	result, err := RunControlVariantBenchmark(controlFn, experimentFn, 30)
	if err != nil {
		t.Fatalf("RunControlVariantBenchmark() error = %v", err)
	}

	if result.SampleSize != 30 {
		t.Errorf("SampleSize = %d, want 30", result.SampleSize)
	}

	if result.ControlMean <= 0 {
		t.Errorf("ControlMean = %.2f, want > 0", result.ControlMean)
	}

	// With 20% overhead and 50ms base, experiment should always be measurably larger
	if result.ExperimentMean <= result.ControlMean {
		t.Errorf("ExperimentMean = %.2f should be > ControlMean %.2f", result.ExperimentMean, result.ControlMean)
	}

	if result.OverheadPercent != 20 {
		t.Errorf("OverheadPercent = %.2f%%, want 20%%", result.OverheadPercent)
	}

	if result.StatisticalPower < 0.75 {
		t.Errorf("StatisticalPower = %.2f, want >= 0.75 for n=30", result.StatisticalPower)
	}

	// With 20% overhead, regression should always be detected (threshold is 5%)
	if !result.RegressionDetected {
		t.Errorf("RegressionDetected = false, want true (overhead = %.2f%%)", result.OverheadPercent)
	}
}

func TestRegressionDetection(t *testing.T) {
	// The bubble's clock measures each delay exactly, so the cases can sit
	// right at the 5% threshold without depending on a busy runner.
	tests := []struct {
		name            string
		experimentDelay time.Duration
		wantRegression  bool
	}{
		{"faster", 40 * time.Millisecond, false},
		{"just below 5%", 52400 * time.Microsecond, false},
		{"5%", 52500 * time.Microsecond, true},
		{"20%", 60 * time.Millisecond, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				sleep := func(d time.Duration) func() error {
					return func() error {
						time.Sleep(d)
						return nil
					}
				}

				result, err := RunControlVariantBenchmark(sleep(50*time.Millisecond), sleep(tt.experimentDelay), 30)
				if err != nil {
					t.Fatalf("RunControlVariantBenchmark() error = %v", err)
				}

				if result.RegressionDetected != tt.wantRegression {
					t.Errorf("RegressionDetected = %v, want %v (overhead = %.2f%%)",
						result.RegressionDetected, tt.wantRegression, result.OverheadPercent)
				}
			})
		})
	}
}

func TestEstimatePower(t *testing.T) {
	tests := []struct {
		sampleSize int
		minPower   float64
		maxPower   float64
	}{
		{sampleSize: 10, minPower: 0.35, maxPower: 0.45},
		{sampleSize: 30, minPower: 0.75, maxPower: 0.85},
		{sampleSize: 50, minPower: 0.85, maxPower: 0.95},
		{sampleSize: 100, minPower: 0.90, maxPower: 1.00},
	}

	for _, tt := range tests {
		power := estimatePower(tt.sampleSize)
		if power < tt.minPower || power > tt.maxPower {
			t.Errorf("estimatePower(%d) = %.2f, want [%.2f, %.2f]",
				tt.sampleSize, power, tt.minPower, tt.maxPower)
		}
	}
}

func TestBenchmarkSampleSizeValidation(t *testing.T) {
	controlFn := func() error { return nil }
	experimentFn := func() error { return nil }

	_, err := RunControlVariantBenchmark(controlFn, experimentFn, 5)
	if err == nil {
		t.Error("Expected error for sample size < 10, got nil")
	}
}
