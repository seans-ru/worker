package transcode

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

// ProgressSample represents one parsed block from FFmpeg `-progress pipe:1 -nostats`.
type ProgressSample struct {
	Frame      int64
	FPS        float64
	Bitrate    string
	TotalSize  int64
	OutTimeUs  int64
	OutTimeSec float64
	Speed      string
	Done       bool
}

// ParseProgressPipe parses FFmpeg `-progress pipe:1 -nostats` output.
// It prefers `out_time_us` and falls back to parsing `out_time` (HH:MM:SS.uuuuuu),
// deliberately ignoring `out_time_ms` which FFmpeg emits in microseconds.
func ParseProgressPipe(r io.Reader, onUpdate func(ProgressSample)) (ProgressSample, error) {
	var current ProgressSample
	var last ProgressSample
	var hasBlock bool

	scanner := bufio.NewScanner(r)
	// Allow long lines without failing.
	scanner.Buffer(make([]byte, 0, 16*1024), 256*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:eq])
		v := strings.TrimSpace(line[eq+1:])

		switch k {
		case "frame":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				current.Frame = n
			}
		case "fps":
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				current.FPS = f
			}
		case "bitrate":
			if v != "" && v != "N/A" {
				current.Bitrate = v
			}
		case "total_size":
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				current.TotalSize = n
			}
		case "out_time_us":
			if v != "N/A" && v != "" {
				if us, err := strconv.ParseInt(v, 10, 64); err == nil && us >= 0 {
					current.OutTimeUs = us
					current.OutTimeSec = float64(us) / 1_000_000.0
				}
			}
		case "out_time":
			if current.OutTimeUs == 0 && v != "N/A" && v != "" {
				if sec, ok := parseFFmpegTimestamp(v); ok {
					current.OutTimeSec = sec
					current.OutTimeUs = int64(sec * 1_000_000.0)
				}
			}
		case "speed":
			if v != "" && v != "N/A" {
				current.Speed = v
			}
		case "progress":
			current.Done = (v == "end")
			hasBlock = true
			last = current
			if onUpdate != nil {
				onUpdate(current)
			}
			current = ProgressSample{}
		}
	}

	if err := scanner.Err(); err != nil {
		return last, err
	}
	if !hasBlock && current.Frame > 0 {
		return current, nil
	}
	return last, nil
}

func parseFFmpegTimestamp(s string) (float64, bool) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 3 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	sec, err3 := strconv.ParseFloat(parts[2], 64)
	if err1 != nil || err2 != nil || err3 != nil {
		return 0, false
	}
	return float64(h*3600+m*60) + sec, true
}

// tailBuffer keeps the last N bytes of stderr for clean FFmpeg error reporting.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if t.max <= 0 {
		t.max = 4096
	}
	if len(p) >= t.max {
		t.buf = append(t.buf[:0], p[len(p)-t.max:]...)
		return n, nil
	}
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-t.max:]...)
	}
	return n, nil
}

func (t *tailBuffer) String() string {
	return strings.TrimSpace(string(t.buf))
}

func runFFmpegWithProgress(ctx context.Context, bin string, args []string, onProgress func(ProgressSample)) error {
	return runFFmpegInDirWithProgress(ctx, bin, "", args, onProgress)
}

func runFFmpegInDirWithProgress(ctx context.Context, bin, dir string, args []string, onProgress func(ProgressSample)) error {
	cmd := exec.CommandContext(ctx, bin, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("ffmpeg stdout pipe: %w", err)
	}
	tb := &tailBuffer{max: 4096}
	cmd.Stderr = tb

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("ffmpeg start: %w", err)
	}

	_, parseErr := ParseProgressPipe(stdout, onProgress)
	waitErr := cmd.Wait()
	if waitErr != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		stderr := tb.String()
		if stderr != "" {
			return fmt.Errorf("ffmpeg exit: %w: %s", waitErr, stderr)
		}
		return fmt.Errorf("ffmpeg exit: %w", waitErr)
	}
	if parseErr != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	return nil
}
