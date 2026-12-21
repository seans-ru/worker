package config

import (
	"testing"
)

func TestLoad_HLSDefaultsAndOverrides(t *testing.T) {
	t.Setenv("BACKEND_URL", "http://localhost:8000")
	t.Setenv("WORKER_REG_SECRET", "secret")
	t.Setenv("QBIT_API_KEY", "key")
	t.Setenv("S3_ACCESS_KEY", "ak")
	t.Setenv("S3_SECRET_KEY", "sk")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load defaults: %v", err)
	}
	if cfg.FFmpegPath != "ffmpeg" {
		t.Errorf("FFmpegPath=%q want ffmpeg", cfg.FFmpegPath)
	}
	if cfg.FFprobePath != "ffprobe" {
		t.Errorf("FFprobePath=%q want ffprobe", cfg.FFprobePath)
	}
	if !cfg.TranscodeEnabled {
		t.Error("TranscodeEnabled default want true")
	}
	if cfg.TranscodeProfile != "auto" {
		t.Errorf("TranscodeProfile=%q want auto", cfg.TranscodeProfile)
	}
	if cfg.TranscodeEncoder != "auto" {
		t.Errorf("TranscodeEncoder=%q want auto", cfg.TranscodeEncoder)
	}
	if cfg.TranscodeSegmentSec != 4 {
		t.Errorf("TranscodeSegmentSec=%d want 4", cfg.TranscodeSegmentSec)
	}
	if cfg.TranscodeAudioBitrate != "160k" {
		t.Errorf("TranscodeAudioBitrate=%q want 160k", cfg.TranscodeAudioBitrate)
	}
	if cfg.TranscodeHEVC {
		t.Error("TranscodeHEVC default want false")
	}
	if cfg.TranscodeUploadConcurrency != 6 {
		t.Errorf("TranscodeUploadConcurrency=%d want 6", cfg.TranscodeUploadConcurrency)
	}
	if !cfg.WorkerHLSEnabled {
		t.Error("WorkerHLSEnabled default want true")
	}
	if cfg.HLSLayout != "catalog" {
		t.Errorf("HLSLayout=%q want catalog", cfg.HLSLayout)
	}

	t.Setenv("FFPROBE_PATH", "/usr/local/bin/ffprobe")
	t.Setenv("TRANSCODE_PROFILE", "anime_10bit")
	t.Setenv("TRANSCODE_ENCODER", "h264_nvenc")
	t.Setenv("TRANSCODE_SEGMENT_SEC", "6")
	t.Setenv("TRANSCODE_AUDIO_BITRATE", "192k")
	t.Setenv("TRANSCODE_HEVC", "true")
	t.Setenv("TRANSCODE_UPLOAD_CONCURRENCY", "8")
	t.Setenv("WORKER_HLS_ENABLED", "false")

	cfg2, err := Load()
	if err != nil {
		t.Fatalf("Load overrides: %v", err)
	}
	if cfg2.FFprobePath != "/usr/local/bin/ffprobe" ||
		cfg2.TranscodeProfile != "anime_10bit" ||
		cfg2.TranscodeEncoder != "h264_nvenc" ||
		cfg2.TranscodeSegmentSec != 6 ||
		cfg2.TranscodeAudioBitrate != "192k" ||
		!cfg2.TranscodeHEVC ||
		cfg2.TranscodeUploadConcurrency != 8 ||
		cfg2.WorkerHLSEnabled {
		t.Errorf("overrides mismatch: %+v", cfg2)
	}
}
