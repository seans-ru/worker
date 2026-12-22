package engine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Geardung/seans-worker/internal/backend"
	"github.com/Geardung/seans-worker/internal/config"
	"github.com/Geardung/seans-worker/internal/media"
	"github.com/Geardung/seans-worker/internal/qbit"
	"github.com/Geardung/seans-worker/internal/s3uploader"
	"github.com/Geardung/seans-worker/internal/stream"
	"github.com/Geardung/seans-worker/internal/transcode"
)

type Stage string

const (
	StagePreparing   Stage = "preparing"
	StageDownloading Stage = "downloading"
	StageUploading   Stage = "uploading"
	StageDone        Stage = "done"
)

type HLSAssetRecord struct {
	AssetID     string
	EpisodeID   string
	Season      int
	Episode     int
	EpisodeSub  int
	S3Prefix    string
	MasterKey   string
	ManifestKey string
}

type TaskState struct {
	mu              sync.Mutex
	TaskID          string
	Stage           Stage
	ProgressPct     float64
	SpeedMbps       float64
	ETAMin          int
	Message         string
	TorrentHash     string
	Files           []qbit.TorrentFile
	StartedAt       time.Time
	DownloadStart   time.Time
	UploadStart     time.Time
	DownloadSeconds int
	UploadSeconds   int

	// Stream holds progressive download/seek window for the primary video file.
	Stream *backend.StreamProgress
	// StreamFileIndex is the torrent file index of the primary streamable video.
	StreamFileIndex int
	// SegmentSize for progressive S3 upload (0 = default).
	SegmentSize int64
	// Selected holds torrent file indices the task will download/upload
	// (honors claim file_paths; empty selection with a non-empty filter fails).
	Selected map[int]bool

	// Unified fMP4 HLS v7 compilation progress and completed catalog assets.
	HLSEpisodesTotal  int
	HLSEpisodesDone   int
	HLSEpisodesFailed int
	HLSAssets         []HLSAssetRecord
}

func (s *TaskState) Update(fn func(*TaskState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s)
}

func (s *TaskState) Snapshot() *TaskState {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := &TaskState{
		TaskID:            s.TaskID,
		Stage:             s.Stage,
		ProgressPct:       s.ProgressPct,
		SpeedMbps:         s.SpeedMbps,
		ETAMin:            s.ETAMin,
		Message:           s.Message,
		TorrentHash:       s.TorrentHash,
		Files:             s.Files,
		StartedAt:         s.StartedAt,
		DownloadStart:     s.DownloadStart,
		UploadStart:       s.UploadStart,
		DownloadSeconds:   s.DownloadSeconds,
		UploadSeconds:     s.UploadSeconds,
		StreamFileIndex:   s.StreamFileIndex,
		SegmentSize:       s.SegmentSize,
		HLSEpisodesTotal:  s.HLSEpisodesTotal,
		HLSEpisodesDone:   s.HLSEpisodesDone,
		HLSEpisodesFailed: s.HLSEpisodesFailed,
	}
	if len(s.HLSAssets) > 0 {
		cp.HLSAssets = make([]HLSAssetRecord, len(s.HLSAssets))
		copy(cp.HLSAssets, s.HLSAssets)
	}
	if s.Stream != nil {
		sp := *s.Stream
		cp.Stream = &sp
	}
	return cp
}

type taskRunner struct {
	cfg      *config.Config
	bc       *backend.Client
	qc       *qbit.Client
	uploader *s3uploader.Uploader
	task     *backend.Task
	state    *TaskState
	logger   *slog.Logger

	// items is the ordered S3 upload queue content (built in prepare).
	items []uploadItem
	// queue uploads files one at a time, starting in the download phase.
	queue *uploadQueue
	// queueErr / segErr receive results of the background workers.
	queueErr chan error
	segErr   chan error
	// filmOnS3 is closed when the primary video is fully uploaded to S3.
	filmOnS3 chan struct{}
	filmOnce sync.Once

	catalog *media.MediaCatalog
	groups  []*media.EpisodeGroup

	epLayouts  map[int][]stream.FileLayout
	epEnqueued map[int]bool
	epReadyCh  chan int
	epClosed   bool
	hlsDoneCh  chan error

	capsOnce sync.Once
	caps     transcode.Capabilities

	compileFn    func(ctx context.Context, spec transcode.EpisodeSpec) (*transcode.CompileResult, error)
	uploadDirFn  func(ctx context.Context, localDir, destPrefix, excludePattern string, transfers int, maxAttempts int, logFile string) error
	uploadFileFn func(ctx context.Context, localPath, destKey string, maxAttempts int, logFile string) error
}

func newTaskRunner(cfg *config.Config, bc *backend.Client, qc *qbit.Client, up *s3uploader.Uploader, task *backend.Task, state *TaskState, logger *slog.Logger) *taskRunner {
	return &taskRunner{
		cfg:      cfg,
		bc:       bc,
		qc:       qc,
		uploader: up,
		task:     task,
		state:    state,
		logger:   logger.With("task_id", task.TaskID),
	}
}

func (tr *taskRunner) run(ctx context.Context) {
	// Per-task context so background workers (upload queue, segment loop)
	// stop when the task ends.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	tr.logger.Info("task started", "stage", "preparing")

	if err := tr.prepare(ctx); err != nil {
		tr.failTask(ctx, err)
		return
	}
	if err := tr.download(ctx); err != nil {
		tr.failTask(ctx, err)
		return
	}
	if err := tr.upload(ctx); err != nil {
		tr.failTask(ctx, err)
		return
	}
	tr.complete(ctx)
}

func (tr *taskRunner) prepare(ctx context.Context) error {
	tr.state.Stage = StagePreparing
	tr.state.Message = "preparing task environment"

	taskID := tr.task.TaskID
	if taskID == "" || taskID == "." || taskID == ".." || strings.ContainsAny(taskID, `/\`) {
		return fmt.Errorf("invalid task_id %q", taskID)
	}
	stagingPath := filepath.Join(tr.cfg.StagingDir, taskID)
	savePath := filepath.Join(tr.cfg.QBitDownloads, taskID)

	os.RemoveAll(stagingPath)

	existing, err := tr.qc.GetTorrentBySavePath(ctx, "seans", savePath)
	if err != nil {
		return fmt.Errorf("check existing torrents: %w", err)
	}
	if existing != nil {
		tr.logger.Info("removing leftover torrent", "hash", existing.Hash)
		if delErr := tr.qc.DeleteTorrent(ctx, existing.Hash, true); delErr != nil {
			tr.logger.Warn("failed to delete leftover torrent", "error", delErr)
		}
	}

	if err := tr.qc.AddTorrentMagnet(ctx, tr.task.Magnet, savePath, "seans"); err != nil {
		return fmt.Errorf("add magnet: %w", err)
	}

	torrent, err := tr.waitForTorrent(ctx, savePath)
	if err != nil {
		return err
	}
	tr.state.TorrentHash = torrent.Hash

	if torrent.State == "metaDL" {
		tr.logger.Info("waiting for torrent metadata", "timeout", tr.cfg.TorrentMetadataTimeout)
		if err := tr.waitForMetadata(ctx, torrent.Hash); err != nil {
			return err
		}
	}

	files, err := tr.qc.GetFiles(ctx, torrent.Hash)
	if err != nil {
		return fmt.Errorf("get files: %w", err)
	}
	tr.state.Files = files

	// Classify media (series episodes, external audio, subtitles) and pick stream target.
	paths := make([]string, len(files))
	sizes := make([]int64, len(files))
	for i, f := range files {
		paths[i] = f.Name
		sizes[i] = f.Size
	}
	cat := media.Classify(paths, sizes, tr.task.FilePaths)
	tr.catalog = cat
	tr.groups = cat.RankedGroups()
	selected, primary := cat.SelectDownloadPriorities(false)

	// Non-empty file_paths must match at least one torrent file; otherwise the
	// task cannot honor the request (do not fall back to the full torrent).
	if media.HasPathFilter(tr.task.FilePaths) && len(selected) == 0 {
		return &TaskError{
			Reason:    "no files matched task.file_paths",
			Permanent: true,
		}
	}
	tr.state.Selected = make(map[int]bool, len(selected))
	for _, idx := range selected {
		tr.state.Selected[idx] = true
	}

	// Upload queue: selected files go up to S3 one at a time, in episode
	// priority order (first episode first, media before video in each group).
	tr.items = buildUploadItems(files, cat, tr.state.Selected, stagingPath)

	// Download priorities by episode order: first episode (or movie) is
	// critical, second is high, the rest are normal; samples stay off.
	prioMap := cat.DownloadPriorities()
	byPrio := make(map[int][]int)
	for idx, p := range prioMap {
		byPrio[p] = append(byPrio[p], idx)
	}
	for _, level := range []int{media.FilePrioMaximal, media.FilePrioHigh, media.FilePrioNormal, media.FilePrioSkip} {
		idxs := byPrio[level]
		if len(idxs) == 0 {
			continue
		}
		if err := tr.qc.SetFilePriority(ctx, torrent.Hash, idxs, level); err != nil {
			tr.logger.Warn("set file priority failed", "priority", level, "error", err)
		}
	}
	tr.logger.Info("download priorities set",
		"critical", len(byPrio[media.FilePrioMaximal]),
		"high", len(byPrio[media.FilePrioHigh]),
		"normal", len(byPrio[media.FilePrioNormal]),
		"skip", len(byPrio[media.FilePrioSkip]),
	)

	// Sequential download so contiguous prefix grows — required for seekable streaming.
	if err := tr.qc.EnableSequentialDownload(ctx, torrent.Hash); err != nil {
		tr.logger.Warn("enable sequential download failed", "error", err)
	}
	if err := tr.qc.EnableFirstLastPiecePrio(ctx, torrent.Hash); err != nil {
		tr.logger.Warn("enable first/last piece prio failed", "error", err)
	}

	// Pick primary video for progressive stream upload.
	if len(primary) > 0 {
		tr.state.StreamFileIndex = primary[0]
	} else if g := cat.FirstPlayable(); g != nil && g.Primary != nil {
		tr.state.StreamFileIndex = g.Primary.Index
	} else {
		// Fallback: largest video file.
		best := -1
		var bestSize int64
		for _, f := range files {
			m := media.ParsePath(f.Name, f.Size, f.Index)
			if m.Kind == media.KindVideo && f.Size > bestSize {
				best, bestSize = f.Index, f.Size
			}
		}
		tr.state.StreamFileIndex = best
	}
	tr.state.SegmentSize = tr.cfg.StreamSegmentSize

	// Send manifest to backend and get upload slots. Only report files this
	// task will actually download/upload (claim file_paths / media selection).
	manifestFiles := make([]backend.ManifestFile, 0, len(selected))
	for _, f := range files {
		if !tr.state.Selected[f.Index] {
			continue
		}
		m := media.ParsePath(f.Name, f.Size, f.Index)
		kind := string(m.Kind)
		lang := string(m.Language)
		isPrimary := m.Index == tr.state.StreamFileIndex && m.Kind == media.KindVideo
		mf := backend.ManifestFile{
			Path:       f.Name,
			SizeBytes:  f.Size,
			Kind:       kind,
			Season:     m.Season,
			Episode:    m.Episode,
			EpisodeEnd: m.EpisodeEnd,
			Language:   lang,
			Flags:      m.Flags,
			Primary:    isPrimary,
		}
		manifestFiles = append(manifestFiles, mf)
	}

	catalog := map[string]any{
		"groups": describeGroups(cat),
	}
	if _, err := tr.bc.Manifest(ctx, tr.task.TaskID, manifestFiles, catalog); err != nil {
		return fmt.Errorf("send manifest: %w", err)
	}

	tr.logger.Info("preparing complete",
		"files", len(files),
		"stream_file_index", tr.state.StreamFileIndex,
		"groups", len(cat.Groups),
		"upload_items", len(tr.items),
	)
	return nil
}

func describeGroups(cat *media.MediaCatalog) []map[string]any {
	out := make([]map[string]any, 0, len(cat.Groups))
	for _, g := range cat.Groups {
		item := map[string]any{
			"season":  g.Key.Season,
			"episode": g.Key.Episode,
			"year":    g.Key.MovieYear,
		}
		if g.Key.EpisodeSub != 0 {
			item["episode_sub"] = g.Key.EpisodeSub
		}
		if g.Primary != nil {
			item["primary_path"] = g.Primary.Path
			item["primary_size"] = g.Primary.Size
			item["primary_index"] = g.Primary.Index
			if g.Primary.EpisodeEnd > 0 {
				item["episode_end"] = g.Primary.EpisodeEnd
			}
		}
		var alts []map[string]any
		for _, av := range g.AltVideos {
			alts = append(alts, map[string]any{
				"path": av.Path, "size": av.Size, "language": string(av.Language), "flags": av.Flags,
			})
		}
		var audios []map[string]any
		for _, a := range g.ExternalAudio {
			audios = append(audios, map[string]any{
				"path": a.Path, "language": string(a.Language), "flags": a.Flags,
				"studio": a.Studio, "track_name": a.TrackName,
			})
		}
		var subs []map[string]any
		for _, s := range g.Subtitles {
			subs = append(subs, map[string]any{
				"path": s.Path, "language": string(s.Language),
				"sub_kind": s.SubKind, "track_name": s.TrackName,
			})
		}
		var fonts []string
		for _, f := range g.Fonts {
			fonts = append(fonts, f.Path)
		}
		var artwork []map[string]any
		for _, art := range g.Artwork {
			artwork = append(artwork, map[string]any{
				"path": art.Path, "role": art.ArtworkRole,
			})
		}
		item["alt_videos"] = alts
		item["external_audio"] = audios
		item["subtitles"] = subs
		item["fonts"] = fonts
		item["artwork"] = artwork
		out = append(out, item)
	}
	return out
}

func (tr *taskRunner) waitForTorrent(ctx context.Context, savePath string) (*qbit.TorrentInfo, error) {
	deadline := time.After(2 * time.Minute)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-deadline:
			return nil, fmt.Errorf("torrent did not appear within 2 minutes")
		case <-ticker.C:
			torrent, err := tr.qc.GetTorrentBySavePath(ctx, "seans", savePath)
			if err != nil {
				return nil, err
			}
			if torrent != nil {
				return torrent, nil
			}
		}
	}
}

func (tr *taskRunner) waitForMetadata(ctx context.Context, hash string) error {
	deadline := time.After(tr.cfg.TorrentMetadataTimeout)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return &TaskError{Reason: "metadata timeout: torrent files not available", Permanent: false}
		case <-ticker.C:
			files, err := tr.qc.GetFiles(ctx, hash)
			if err != nil {
				continue
			}
			if len(files) > 0 {
				return nil
			}
		}
	}
}

// signalFilmOnS3 stops the segment loop (the film is fully on S3 now).
func (tr *taskRunner) signalFilmOnS3() {
	tr.filmOnce.Do(func() {
		if tr.filmOnS3 != nil {
			close(tr.filmOnS3)
		}
	})
}

func (tr *taskRunner) download(ctx context.Context) error {
	tr.state.Stage = StageDownloading
	tr.state.DownloadStart = time.Now()
	tr.state.Message = "downloading torrent"
	tr.logger.Info("download started",
		"stream_file_index", tr.state.StreamFileIndex,
		"segment_size", tr.cfg.StreamSegmentSize,
	)

	// Background workers start right away:
	//   - uploadQueue: files go up one at a time ("по очереди") in priority
	//     order as soon as each file is fully downloaded — in parallel with
	//     segment uploads and fMP4 HLS compilation;
	//   - segmentLoop: progressive segment upload of the primary video, which
	//     keeps running until the film is fully on S3;
	//   - unified fMP4 HLS v7 compiler: compiles each episode in RankedGroups()
	//     as soon as its files finish downloading and uploads via rclone copy + HLSComplete.
	destPrefix := "users/" + tr.task.TaskID + "/"
	logFile := filepath.Join(tr.cfg.StateDir, "rclone.log")
	su := newStreamUploader(tr.uploader, destPrefix, tr.cfg.StreamSegmentSize, logFile, tr.logger)
	tr.queue = newUploadQueue(tr.uploader, destPrefix, logFile, tr.items, tr.state, tr.logger)
	tr.filmOnS3 = make(chan struct{})
	tr.queueErr = make(chan error, 1)
	tr.segErr = make(chan error, 1)

	tr.queue.onUploaded = func(it uploadItem) {
		if it.FileIndex == tr.state.StreamFileIndex {
			tr.signalFilmOnS3()
		}
	}

	streamEnabled := tr.state.StreamFileIndex >= 0 && tr.state.StreamFileIndex < len(tr.state.Files)
	if streamEnabled {
		go func() { tr.segErr <- tr.segmentLoop(ctx, su) }()
	} else {
		tr.logger.Warn("stream upload disabled: no primary video file selected")
		tr.segErr <- nil
	}

	go func() {
		err := tr.queue.run(ctx)
		if err == nil {
			// Make sure the segment loop always gets its stop signal.
			tr.signalFilmOnS3()
		}
		tr.queueErr <- err
	}()

	tr.startHLSWorker(ctx)
	defer tr.stopHLSWorker(false)

	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	var lastDownloaded int64
	lastProgressTime := time.Now()
	taskDeadline := time.After(tr.cfg.TaskMaxDuration)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-taskDeadline:
			return &TaskError{Reason: "task timeout exceeded", Permanent: false}
		case <-ticker.C:
			torrent, err := tr.qc.GetTorrentBySavePath(ctx, "seans", filepath.Join(tr.cfg.QBitDownloads, tr.task.TaskID))
			if err != nil {
				tr.logger.Warn("poll error", "error", err)
				continue
			}
			if torrent == nil {
				return fmt.Errorf("torrent disappeared")
			}

			tr.state.Update(func(s *TaskState) {
				s.ProgressPct = torrent.Progress * 100
				s.SpeedMbps = float64(torrent.DlSpeed) / (1024 * 1024)
				if torrent.Size > 0 && torrent.DlSpeed > 0 {
					remaining := float64(torrent.Size-int64(float64(torrent.Size)*torrent.Progress)) / float64(torrent.DlSpeed)
					s.ETAMin = int(math.Ceil(remaining / 60))
				}
			})

			if torrent.Downloaded > lastDownloaded {
				lastDownloaded = torrent.Downloaded
				lastProgressTime = time.Now()
			}
			if time.Since(lastProgressTime) > tr.cfg.DownloadStallTimeout {
				return &TaskError{Reason: "stalled: no download progress", Permanent: true}
			}

			// Feed the upload queue with fully downloaded files.
			if qfiles, ferr := tr.qc.GetFiles(ctx, torrent.Hash); ferr == nil {
				ready := make([]int, 0, len(qfiles))
				for _, f := range qfiles {
					if tr.state.Selected[f.Index] && f.Progress >= 1.0 {
						ready = append(ready, f.Index)
					}
				}
				tr.queue.SetReady(ready)
			}

			// Build piece layouts for per-episode HLS readiness once pieceSize is known
			// (segmentLoop builds its own layout for progressive streaming).
			if tr.epReadyCh != nil && tr.epLayouts == nil && len(tr.state.Files) > 0 {
				pieceSize, perr := tr.qc.GetPieceSize(ctx, torrent.Hash)
				if perr != nil {
					tr.logger.Warn("hls: get piece size failed", "error", perr)
				} else if pieceSize > 0 {
					layouts := fileLayoutsFromQBit(tr.state.Files, pieceSize)
					tr.epLayouts = buildEpisodeLayouts(tr.groups, layouts)
				}
			}

			downloadDone := torrent.Progress >= 1.0 && !isActiveState(string(torrent.State))
			if downloadDone {
				tr.state.Update(func(s *TaskState) {
					s.ProgressPct = 100
					s.DownloadSeconds = int(time.Since(tr.state.DownloadStart).Seconds())
				})
				tr.queue.MarkAllReady()
				// Enqueue all remaining playable episodes and drain HLS compilation before moving on.
				if hlsErr := tr.stopHLSWorker(true); hlsErr != nil {
					return &TaskError{Reason: fmt.Sprintf("hls compile/upload failed: %v", hlsErr), Permanent: false}
				}
				tr.logger.Info("download and hls compilation complete", "seconds", tr.state.Snapshot().DownloadSeconds)
				return nil
			}

			// Check if any episode group has completed all its pieces to start HLS compilation early.
			if tr.epReadyCh != nil && tr.epLayouts != nil {
				if states, serr := tr.qc.GetPieceStates(ctx, torrent.Hash); serr == nil {
					tr.enqueueReadyEpisodes(toPieceStates(states))
				}
			}
		}
	}
}

// segmentLoop uploads progressive segments of the primary video to S3 while
// the torrent downloads AND while the full film object is still uploading.
// It stops only when the film is fully on S3 (filmOnS3), then marks the
// stream index complete.
func (tr *taskRunner) segmentLoop(ctx context.Context, su *streamUploader) error {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	var layout *stream.FileLayout
	var layouts []stream.FileLayout
	var streamReadyLogged bool
	var lastContiguous int64
	var lastSegUploads int

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tr.filmOnS3:
			// The film is fully on S3 — no more segment uploads needed.
			if layout != nil {
				states, serr := tr.qc.GetPieceStates(ctx, tr.state.TorrentHash)
				if serr == nil {
					if sp, ferr := su.Finalize(ctx, tr.task.TaskID, *layout, toPieceStates(states)); ferr == nil && sp != nil {
						tr.state.Update(func(s *TaskState) { s.Stream = sp })
					} else if ferr != nil {
						tr.logger.Warn("stream: finalize failed", "error", ferr)
					}
				} else if tr.state.Stream != nil {
					tr.state.Stream.Complete = true
					tr.state.Stream.ContiguousBytes = tr.state.Stream.SizeBytes
					tr.state.Stream.PercentSeekable = 100
					tr.state.Stream.PercentDownloaded = 100
				}
			}
			tr.logger.Info("stream: segment uploads stopped", "reason", "film fully on S3")
			return nil
		case <-ticker.C:
			if tr.state.StreamFileIndex < 0 || tr.state.StreamFileIndex >= len(tr.state.Files) {
				continue
			}
			if layouts == nil {
				pieceSize, perr := tr.qc.GetPieceSize(ctx, tr.state.TorrentHash)
				if perr != nil {
					tr.logger.Warn("stream: get piece size failed", "error", perr)
				} else if pieceSize <= 0 {
					tr.logger.Warn("stream: invalid piece size", "piece_size", pieceSize)
				} else {
					layouts = fileLayoutsFromQBit(tr.state.Files, pieceSize)
					for i := range layouts {
						if layouts[i].Index == tr.state.StreamFileIndex {
							layout = &layouts[i]
							break
						}
					}
					if layout == nil {
						tr.logger.Warn("stream: no layout for stream file",
							"stream_file_index", tr.state.StreamFileIndex, "layouts", len(layouts))
					} else {
						tr.logger.Info("stream: layout ready",
							"file", layout.Path,
							"size_bytes", layout.Size,
							"piece_size", layout.PieceSize,
							"piece_range", fmt.Sprintf("%d-%d", layout.PieceStart, layout.PieceEnd),
							"local_path", filepath.Join(tr.cfg.StagingDir, tr.task.TaskID, filepath.FromSlash(layout.Path)),
						)
					}
				}
			}
			if layout == nil {
				continue
			}
			states, serr := tr.qc.GetPieceStates(ctx, tr.state.TorrentHash)
			if serr != nil {
				tr.logger.Warn("stream: get piece states failed", "error", serr)
				continue
			}
			localPath := filepath.Join(tr.cfg.StagingDir, tr.task.TaskID, filepath.FromSlash(layout.Path))
			sp, uerr := su.UploadPending(ctx, tr.task.TaskID, *layout, localPath, toPieceStates(states))
			if uerr != nil {
				tr.logger.Warn("stream: segment upload failed", "error", uerr)
			}
			if sp != nil {
				tr.state.Update(func(s *TaskState) { s.Stream = sp })
				uploadsNow := sp.SegmentsUploaded
				if uploadsNow > lastSegUploads || sp.ContiguousBytes > lastContiguous {
					tr.logger.Info("stream: progress",
						"file", sp.FilePath,
						"segments_uploaded", sp.SegmentsUploaded,
						"segments_available", sp.SegmentsAvailable,
						"segments_total", sp.SegmentsTotal,
						"contiguous_bytes", sp.ContiguousBytes,
						"percent_seekable", fmt.Sprintf("%.2f", sp.PercentSeekable),
						"percent_downloaded", fmt.Sprintf("%.2f", sp.PercentDownloaded),
						"stream_ready", sp.StreamReady,
					)
					lastSegUploads = uploadsNow
					lastContiguous = sp.ContiguousBytes
				}
				if sp.StreamReady && !streamReadyLogged {
					tr.logger.Info("stream: ready for playback",
						"contiguous_bytes", sp.ContiguousBytes,
						"max_seekable_bytes", sp.ContiguousBytes,
					)
					streamReadyLogged = true
				}
			}
		}
	}
}

func isActiveState(state string) bool {
	switch state {
	case "downloading", "forcedDL", "stalledDL", "checkingDL", "queuedDL", "metaDL":
		return true
	default:
		return false
	}
}

func (tr *taskRunner) upload(ctx context.Context) error {
	tr.state.Stage = StageUploading
	tr.state.UploadStart = time.Now()
	tr.state.Message = "uploading to S3"
	tr.logger.Info("upload started",
		"items", len(tr.items),
		"bytes", tr.queue.totalBytes(),
	)

	// Files have been uploading since the download phase — the queue processes
	// them one at a time, in episode priority order. Wait until it drains.
	if err := <-tr.queueErr; err != nil {
		return &TaskError{Reason: fmt.Sprintf("upload failed: %v", err), Permanent: false}
	}
	// The segment loop exits right after the film lands on S3 (finalize).
	if err := <-tr.segErr; err != nil && !errors.Is(err, context.Canceled) {
		tr.logger.Warn("segment loop ended with error", "error", err)
	}

	tr.state.UploadSeconds = tr.queue.Seconds()
	tr.logger.Info("upload complete",
		"seconds", tr.state.UploadSeconds,
		"files", len(tr.items),
		"bytes", tr.queue.totalBytes(),
	)

	stagingPath := filepath.Join(tr.cfg.StagingDir, tr.task.TaskID)
	os.RemoveAll(stagingPath)

	if tr.state.TorrentHash != "" {
		if err := tr.qc.DeleteTorrent(ctx, tr.state.TorrentHash, true); err != nil {
			tr.logger.Warn("failed to delete torrent after upload", "error", err)
		}
	}

	return nil
}

func (tr *taskRunner) complete(ctx context.Context) {
	files := make([]backend.FileInfo, 0)
	for _, f := range tr.state.Files {
		// Only files this task selected (file_paths / media pick) were downloaded.
		if tr.state.Selected != nil && !tr.state.Selected[f.Index] {
			continue
		}
		files = append(files, backend.FileInfo{
			Path:      f.Name,
			SizeBytes: f.Size,
		})
	}

	if err := tr.bc.Complete(ctx, tr.task.TaskID, files); err != nil {
		tr.logger.Error("failed to report completion", "error", err)
		return
	}

	tr.state.Stage = StageDone
	tr.state.Message = "task completed"
	tr.logger.Info("task completed",
		"download_sec", tr.state.DownloadSeconds,
		"upload_sec", tr.state.UploadSeconds,
		"files", len(files),
	)
}

func (tr *taskRunner) failTask(ctx context.Context, err error) {
	var taskErr *TaskError
	reason := err.Error()

	if errors.As(err, &taskErr) {
		reason = taskErr.Reason
	}

	tr.logger.Error("task failed", "reason", reason)
	if reportErr := tr.bc.Fail(ctx, tr.task.TaskID, reason); reportErr != nil {
		tr.logger.Error("failed to report failure", "error", reportErr)
	}
}

type TaskError struct {
	Reason    string
	Permanent bool
}

func (e *TaskError) Error() string {
	return e.Reason
}

func relativePath(name string) string {
	return strings.TrimPrefix(name, "/")
}

func (tr *taskRunner) shouldCompileHLS() bool {
	if tr.cfg == nil || !tr.cfg.TranscodeEnabled {
		return false
	}
	if tr.cfg.WorkerHLSEnabled {
		return true
	}
	return tr.task != nil && tr.task.HLS != nil && tr.task.HLS.Enabled
}

func (tr *taskRunner) isCatalogHLS() bool {
	return tr.cfg == nil || !strings.EqualFold(strings.TrimSpace(tr.cfg.HLSLayout), "legacy")
}

func (tr *taskRunner) detectCapabilities(ctx context.Context) transcode.Capabilities {
	tr.capsOnce.Do(func() {
		ff := tr.cfg.FFmpegPath
		fp := tr.cfg.FFprobePath
		if ff == "" {
			ff = "ffmpeg"
		}
		if fp == "" {
			fp = "ffprobe"
		}
		tr.caps = transcode.DetectCapabilities(ctx, ff, fp)
	})
	return tr.caps
}

func (tr *taskRunner) startHLSWorker(ctx context.Context) {
	if !tr.shouldCompileHLS() || len(tr.groups) == 0 {
		return
	}
	tr.epReadyCh = make(chan int, len(tr.groups))
	tr.hlsDoneCh = make(chan error, 1)
	tr.epEnqueued = make(map[int]bool, len(tr.groups))
	tr.epClosed = false

	tr.state.Update(func(s *TaskState) {
		s.HLSEpisodesTotal = len(tr.groups)
		s.HLSEpisodesDone = 0
		s.HLSEpisodesFailed = 0
	})

	go func() {
		var firstErr error
		for epIdx := range tr.epReadyCh {
			if ctx.Err() != nil {
				if firstErr == nil {
					firstErr = ctx.Err()
				}
				continue
			}
			if err := tr.processEpisodeHLS(ctx, epIdx, tr.groups[epIdx]); err != nil {
				tr.logger.Error("episode HLS compilation failed", "ep_idx", epIdx, "error", err)
				tr.state.Update(func(s *TaskState) { s.HLSEpisodesFailed++ })
				if firstErr == nil {
					firstErr = err
				}
			}
		}
		tr.hlsDoneCh <- firstErr
	}()
}

func (tr *taskRunner) stopHLSWorker(enqueueRemaining bool) error {
	if tr.epReadyCh == nil || tr.epClosed {
		return nil
	}
	if enqueueRemaining {
		for i := range tr.groups {
			if !tr.epEnqueued[i] {
				tr.epEnqueued[i] = true
				tr.epReadyCh <- i
			}
		}
	}
	tr.epClosed = true
	close(tr.epReadyCh)
	err := <-tr.hlsDoneCh
	return err
}

func (tr *taskRunner) enqueueReadyEpisodes(states []stream.PieceState) {
	if tr.epReadyCh == nil || tr.epClosed {
		return
	}
	stagingRoot := filepath.Join(tr.cfg.StagingDir, tr.task.TaskID)
	for epIdx, epLayouts := range tr.epLayouts {
		if tr.epEnqueued[epIdx] || len(epLayouts) == 0 {
			continue
		}
		allReady := true
		for _, fl := range epLayouts {
			fp := stream.BuildProgress(fl, states, tr.cfg.StreamSegmentSize, nil)
			if !fp.Complete {
				allReady = false
				break
			}
			localPath := filepath.Join(stagingRoot, filepath.FromSlash(relativePath(fl.Path)))
			if info, err := os.Stat(localPath); err != nil || info.Size() <= 0 {
				allReady = false
				break
			}
		}
		if allReady {
			tr.epEnqueued[epIdx] = true
			tr.logger.Info("episode pieces complete, enqueueing HLS compile", "ep_idx", epIdx)
			tr.epReadyCh <- epIdx
		}
	}
}

func buildEpisodeLayouts(groups []*media.EpisodeGroup, allLayouts []stream.FileLayout) map[int][]stream.FileLayout {
	byIdx := make(map[int]stream.FileLayout, len(allLayouts))
	for _, fl := range allLayouts {
		byIdx[fl.Index] = fl
	}
	out := make(map[int][]stream.FileLayout, len(groups))
	for epIdx, g := range groups {
		var list []stream.FileLayout
		seen := map[int]bool{}
		add := func(m *media.FileMeta) {
			if m == nil || seen[m.Index] {
				return
			}
			if fl, ok := byIdx[m.Index]; ok {
				seen[m.Index] = true
				list = append(list, fl)
			}
		}
		add(g.Primary)
		for _, v := range g.AltVideos {
			add(v)
		}
		for _, a := range g.ExternalAudio {
			add(a)
		}
		for _, s := range g.Subtitles {
			add(s)
		}
		for _, f := range g.Fonts {
			add(f)
		}
		out[epIdx] = list
	}
	return out
}

func (tr *taskRunner) processEpisodeHLS(ctx context.Context, epIdx int, g *media.EpisodeGroup) error {
	if g == nil || g.Primary == nil {
		return nil
	}
	if tr.cfg.TranscodeUploadConcurrency <= 0 {
		tr.cfg.TranscodeUploadConcurrency = 6
	}

	var epEnd int
	if g.Primary.EpisodeEnd > 0 {
		epEnd = g.Primary.EpisodeEnd
	}
	epTitle := episodeDisplayTitle(tr.task.MediaTitle, g)

	var assetID, episodeID, s3Prefix, outDir string
	if tr.isCatalogHLS() {
		initResp, err := tr.bc.HLSInit(ctx, tr.task.TaskID, g.Key.Season, g.Key.Episode, epEnd, epTitle)
		if err != nil {
			return fmt.Errorf("hls init ep %d: %w", epIdx, err)
		}
		assetID = initResp.AssetID
		episodeID = initResp.EpisodeID
		s3Prefix = initResp.S3Prefix
		outDir = filepath.Join(tr.cfg.StagingDir, tr.task.TaskID, "hls", assetID)
	} else {
		epSlug := fmt.Sprintf("ep_%03d", epIdx)
		s3Prefix = fmt.Sprintf("users/%s/hls/%s/", tr.task.TaskID, epSlug)
		outDir = filepath.Join(tr.cfg.StagingDir, tr.task.TaskID, "hls", epSlug)
	}
	defer os.RemoveAll(outDir)

	spec := tr.buildEpisodeSpec(g, outDir)

	tr.logger.Info("compiling episode to fMP4 HLS v7",
		"ep_idx", epIdx,
		"season", g.Key.Season,
		"episode", g.Key.Episode,
		"source", g.Primary.Path,
		"s3_prefix", s3Prefix,
	)

	var res *transcode.CompileResult
	var err error
	if tr.compileFn != nil {
		res, err = tr.compileFn(ctx, spec)
	} else {
		caps := tr.detectCapabilities(ctx)
		spec.Capabilities = &caps
		res, err = transcode.CompileEpisode(ctx, spec)
	}
	if err != nil {
		return fmt.Errorf("compile ep %d: %w", epIdx, err)
	}

	logFile := filepath.Join(tr.cfg.StateDir, "rclone.log")
	uploadDir := tr.uploadDirFn
	if uploadDir == nil {
		uploadDir = tr.uploader.CopyWithExclude
	}
	uploadFile := tr.uploadFileFn
	if uploadFile == nil {
		uploadFile = tr.uploader.CopyTo
	}

	// Upload all segments, init.mp4, playlists, subtitles, and sprites first (pre-flight <120 MiB enforced in CopyWithExclude).
	if err := uploadDir(ctx, outDir, s3Prefix, "manifest.json", tr.cfg.TranscodeUploadConcurrency, 3, logFile); err != nil {
		return fmt.Errorf("rclone copy ep %d: %w", epIdx, err)
	}
	// Upload manifest.json STRICTLY LAST.
	manifestLocal := filepath.Join(outDir, "manifest.json")
	manifestKey := joinS3Key(s3Prefix, "manifest.json")
	if err := uploadFile(ctx, manifestLocal, manifestKey, 3, logFile); err != nil {
		return fmt.Errorf("rclone copyto manifest ep %d: %w", epIdx, err)
	}

	if tr.isCatalogHLS() {
		if _, err := tr.bc.HLSComplete(ctx, tr.task.TaskID, assetID, res.Manifest); err != nil {
			return fmt.Errorf("hls complete ep %d: %w", epIdx, err)
		}
	}

	rec := HLSAssetRecord{
		AssetID:     assetID,
		EpisodeID:   episodeID,
		Season:      g.Key.Season,
		Episode:     g.Key.Episode,
		EpisodeSub:  g.Key.EpisodeSub,
		S3Prefix:    s3Prefix,
		MasterKey:   joinS3Key(s3Prefix, "master.m3u8"),
		ManifestKey: manifestKey,
	}
	tr.state.Update(func(s *TaskState) {
		s.HLSEpisodesDone++
		s.HLSAssets = append(s.HLSAssets, rec)
	})

	tr.logger.Info("episode HLS published",
		"ep_idx", epIdx,
		"asset_id", assetID,
		"season", g.Key.Season,
		"episode", g.Key.Episode,
		"variants", len(res.Manifest.Variants),
		"audio_tracks", len(res.Manifest.AudioTracks),
		"subtitle_tracks", len(res.Manifest.SubtitleTracks),
	)
	return nil
}

func (tr *taskRunner) buildEpisodeSpec(g *media.EpisodeGroup, outDir string) transcode.EpisodeSpec {
	stagingRoot := filepath.Clean(filepath.Join(tr.cfg.StagingDir, tr.task.TaskID))
	localFile := func(rel string) string {
		cleaned := filepath.FromSlash(relativePath(rel))
		full := filepath.Clean(filepath.Join(stagingRoot, cleaned))
		relCheck, err := filepath.Rel(stagingRoot, full)
		if err != nil || relCheck == "." || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
			return ""
		}
		return full
	}

	var extAudio []transcode.ExternalAudioInput
	for _, av := range g.AltVideos {
		p := localFile(av.Path)
		if p == "" {
			continue
		}
		extAudio = append(extAudio, transcode.ExternalAudioInput{
			Path:       p,
			Language:   string(av.Language),
			Flags:      av.Flags,
			TrackName:  firstNonEmptyStr(av.TrackName, av.Studio),
			IsAltVideo: true,
		})
	}
	for _, a := range g.ExternalAudio {
		p := localFile(a.Path)
		if p == "" {
			continue
		}
		extAudio = append(extAudio, transcode.ExternalAudioInput{
			Path:       p,
			Language:   string(a.Language),
			Flags:      a.Flags,
			TrackName:  firstNonEmptyStr(a.TrackName, a.Studio),
			IsAltVideo: false,
		})
	}

	var extSubs []transcode.ExternalSubtitleInput
	for _, s := range g.Subtitles {
		p := localFile(s.Path)
		if p == "" {
			continue
		}
		extSubs = append(extSubs, transcode.ExternalSubtitleInput{
			Path:      p,
			Language:  string(s.Language),
			Flags:     s.Flags,
			SubKind:   s.SubKind,
			TrackName: s.TrackName,
		})
	}

	var extFonts []string
	for _, f := range g.Fonts {
		if p := localFile(f.Path); p != "" {
			extFonts = append(extFonts, p)
		}
	}

	var artwork []transcode.ArtworkInput
	for _, art := range g.Artwork {
		if p := localFile(art.Path); p != "" {
			artwork = append(artwork, transcode.ArtworkInput{
				Path: p,
				Role: art.ArtworkRole,
			})
		}
	}

	allowedLadder := []string(nil)
	if tr.task != nil && tr.task.HLS != nil {
		allowedLadder = tr.task.HLS.Ladder
	}
	segSec := tr.cfg.TranscodeSegmentSec
	if tr.task != nil && tr.task.HLS != nil && tr.task.HLS.SegmentDurationSec >= 2 && tr.task.HLS.SegmentDurationSec <= 6 {
		segSec = tr.task.HLS.SegmentDurationSec
	}

	return transcode.EpisodeSpec{
		SourcePath:    localFile(g.Primary.Path),
		MediaHint:     inferMediaHint(tr.catalog),
		Title:         episodeDisplayTitle(tr.task.MediaTitle, g),
		OutDir:        outDir,
		AllowedLadder: allowedLadder,
		ExternalAudio: extAudio,
		ExternalSubs:  extSubs,
		ExternalFonts: extFonts,
		Artwork:       artwork,
		Options: transcode.Options{
			FFmpegPath:       tr.cfg.FFmpegPath,
			FFprobePath:      tr.cfg.FFprobePath,
			Encoder:          transcode.Encoder(tr.cfg.TranscodeEncoder),
			Profile:          transcode.Profile(tr.cfg.TranscodeProfile),
			SegmentSec:       segSec,
			AudioBitrate:     tr.cfg.TranscodeAudioBitrate,
			HEVC:             tr.cfg.TranscodeHEVC,
			HasWebP:          strings.EqualFold(tr.cfg.TranscodeScrubFormat, "webp"),
			IncludeHLSWebVTT: tr.cfg.TranscodeIncludeHLSWebVTT,
			ScrubFormat:      tr.cfg.TranscodeScrubFormat,
			WriteChecksums:   tr.cfg.TranscodeWriteChecksums,
		},
	}
}

func inferMediaHint(cat *media.MediaCatalog) string {
	if cat == nil || cat.FirstPlayable() == nil || cat.FirstPlayable().Primary == nil {
		return ""
	}
	g := cat.FirstPlayable()
	if g.Primary.ReleaseGroup != "" && g.Key.Episode > 0 {
		return "anime"
	}
	if g.Key.EpisodeSub != 0 {
		return "anime"
	}
	return ""
}

func episodeDisplayTitle(mediaTitle string, g *media.EpisodeGroup) string {
	mediaTitle = strings.TrimSpace(mediaTitle)
	if g == nil {
		return mediaTitle
	}
	if g.Key.Episode > 0 {
		ep := fmt.Sprintf("S%02dE%02d", g.Key.Season, g.Key.Episode)
		if g.Key.EpisodeSub > 0 {
			ep += fmt.Sprintf(".%d", g.Key.EpisodeSub/10)
		}
		if mediaTitle != "" {
			return mediaTitle + " " + ep
		}
		return ep
	}
	if g.Primary != nil && g.Primary.Name != "" {
		return g.Primary.Name
	}
	return mediaTitle
}

func joinS3Key(prefix, rel string) string {
	p := strings.ReplaceAll(prefix, "\\", "/")
	p = strings.TrimPrefix(p, "/")
	if p != "" && !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p + strings.TrimPrefix(strings.ReplaceAll(rel, "\\", "/"), "/")
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}
