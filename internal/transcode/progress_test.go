package transcode

import (
	"math"
	"strings"
	"testing"
)

func TestParseProgressPipe(t *testing.T) {
	// Includes the classic out_time_ms microsecond trap: out_time_ms=5000000 (5,000,000 us)
	// while out_time_us=4850000 (4.85 s). Parser MUST prefer out_time_us (4.85s), NOT 5,000,000s.
	input := strings.Join([]string{
		"frame=48",
		"fps=23.98",
		"bitrate=2400.5kbits/s",
		"total_size=1428911",
		"out_time_us=4850000",
		"out_time_ms=4850000",
		"out_time=00:00:04.850000",
		"speed=1.21x",
		"progress=continue",
		"frame=96",
		"fps=24.00",
		"bitrate=2500.0kbits/s",
		"total_size=2950000",
		"out_time_us=10000000",
		"out_time=00:00:10.000000",
		"speed=1.30x",
		"progress=end",
		"",
	}, "\r\n")

	var samples []ProgressSample
	last, err := ParseProgressPipe(strings.NewReader(input), func(s ProgressSample) {
		samples = append(samples, s)
	})
	if err != nil {
		t.Fatalf("ParseProgressPipe: %v", err)
	}
	if len(samples) != 2 {
		t.Fatalf("samples=%d want 2", len(samples))
	}
	if math.Abs(samples[0].OutTimeSec-4.85) > 0.001 || samples[0].OutTimeUs != 4_850_000 {
		t.Errorf("sample[0] time=%f (us=%d) want 4.85s", samples[0].OutTimeSec, samples[0].OutTimeUs)
	}
	if samples[0].Done {
		t.Error("sample[0] should not be done")
	}
	if !last.Done || last.Frame != 96 || math.Abs(last.OutTimeSec-10.0) > 0.001 {
		t.Errorf("unexpected final sample: %+v", last)
	}
}

func TestParseProgressPipeFallbackToOutTime(t *testing.T) {
	input := strings.Join([]string{
		"frame=120",
		"out_time=00:01:23.456000",
		"out_time_ms=83456000",
		"speed=N/A",
		"progress=end",
	}, "\n")

	last, err := ParseProgressPipe(strings.NewReader(input), nil)
	if err != nil {
		t.Fatalf("ParseProgressPipe: %v", err)
	}
	if math.Abs(last.OutTimeSec-83.456) > 0.001 {
		t.Errorf("OutTimeSec=%f want 83.456 (must parse out_time, NOT out_time_ms)", last.OutTimeSec)
	}
	if last.Speed != "" {
		t.Errorf("N/A speed should be ignored, got %q", last.Speed)
	}
}
