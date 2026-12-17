package main

import (
	"context"
	"sync"
	"time"

	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/types"
)

var (
	seqPumpMu            sync.Mutex
	seqRegistered        = map[string]*torrent.File{}
	activeSeqKey         string
	activeSeqFile        *torrent.File
	activeSeqCancel      context.CancelFunc
	activeAudioSeqKey    string
	activeAudioSeqFile   *torrent.File
	activeAudioSeqCancel context.CancelFunc
)

func registerSequentialFile(source string, file *torrent.File) {
	if source == "" || file == nil {
		return
	}
	seqPumpMu.Lock()
	seqRegistered[source] = file
	seqPumpMu.Unlock()
}

func stopAllSequentialDownloads() {
	seqPumpMu.Lock()
	if activeSeqCancel != nil {
		activeSeqCancel()
		activeSeqCancel = nil
	}
	if activeAudioSeqCancel != nil {
		activeAudioSeqCancel()
		activeAudioSeqCancel = nil
	}
	activeSeqKey = ""
	activeSeqFile = nil
	activeAudioSeqKey = ""
	activeAudioSeqFile = nil
	for _, f := range seqRegistered {
		if f != nil {
			clearFilePriorities(f)
		}
	}
	seqRegistered = map[string]*torrent.File{}
	seqPumpMu.Unlock()
}

func clearFilePriorities(file *torrent.File) {
	if file == nil {
		return
	}
	tor := file.Torrent()
	if tor == nil || tor.Info() == nil {
		return
	}
	begin := file.BeginPieceIndex()
	end := file.EndPieceIndex()
	// Keep header (first 2 pieces) and tail (last piece) untouched so ffprobe
	// can still finish inspecting audio/subtitle tracks on secondary torrents
	// without downloading the video body.
	for i := begin + 2; i < end-1; i++ {
		if !tor.Piece(i).State().Complete {
			tor.Piece(i).SetPriority(types.PiecePriorityNone)
		}
	}
}

func activePlaybackByteRatio() float64 {
	swarmMu.RLock()
	defer swarmMu.RUnlock()
	if currentPlaybackWindow == nil || currentPlaybackWindow.EpisodeDuration <= 0 {
		return 0
	}
	if currentPlaybackSession.Generation != playbackGeneration || currentPlaybackSession.Revision <= 0 {
		return 0
	}
	pos := currentPlaybackSession.Position
	if !isFiniteWindowPosition(pos) || pos <= 0 {
		return 0
	}
	ratio := pos / currentPlaybackWindow.EpisodeDuration
	if ratio > 1 {
		return 1
	}
	return ratio
}

func sequentialAnchorPiece(begin, end int, startRatio float64) int {
	if end <= begin || startRatio <= 0 {
		return begin
	}
	if startRatio >= 1 {
		return end - 1
	}
	anchor := begin + int(float64(end-begin)*startRatio)
	if anchor > begin {
		anchor--
	}
	if anchor >= end {
		anchor = end - 1
	}
	return anchor
}

// applySequentialWindow prioritizes pieces of file strictly in sequential order
// starting from the first incomplete piece at or after the active playhead,
// while keeping header and tail pieces high-priority for instant probing and seeking.
func applySequentialWindow(file *torrent.File) (done bool) {
	return applySequentialWindowAt(file, activePlaybackByteRatio())
}

func applySequentialWindowAt(file *torrent.File, startRatio float64) (done bool) {
	if file == nil {
		return true
	}
	tor := file.Torrent()
	if tor == nil || tor.Info() == nil {
		return false
	}
	begin := file.BeginPieceIndex()
	end := file.EndPieceIndex()
	if end <= begin {
		return true
	}

	// If the episode's final HLS buffer is already complete, stop downloading
	// any remaining pieces on this torrent immediately.
	swarmMu.RLock()
	epBufferedComplete := currentPlaybackWindow != nil &&
		currentPlaybackWindow.EpisodeDuration > 60 &&
		currentPlaybackWindow.DeliveredDuration >= currentPlaybackWindow.EpisodeDuration-2.0
	swarmMu.RUnlock()
	if epBufferedComplete {
		for i := begin; i < end; i++ {
			if !tor.Piece(i).State().Complete {
				tor.Piece(i).SetPriority(types.PiecePriorityNone)
			}
		}
		return true
	}

	// Keep container header (first 2 pieces) and tail (last piece for MKV Cues)
	// at highest priority (PiecePriorityNow) so ffprobe and seeking never stall
	// behind body pieces.
	for i := begin; i < begin+2 && i < end; i++ {
		if !tor.Piece(i).State().Complete {
			tor.Piece(i).SetPriority(types.PiecePriorityNow)
		}
	}
	if end-1 >= begin && !tor.Piece(end-1).State().Complete {
		tor.Piece(end - 1).SetPriority(types.PiecePriorityNow)
	}

	// Cancel any incomplete pieces strictly BEFORE the current playhead anchor
	// (keeping header [begin, begin+2) and tail [end-1]) so seeks and resumes
	// stop downloading skipped earlier segments and focus 100% forward.
	anchor := sequentialAnchorPiece(begin, end, startRatio)
	for i := begin + 2; i < anchor && i < end-1; i++ {
		if !tor.Piece(i).State().Complete {
			tor.Piece(i).SetPriority(types.PiecePriorityNone)
		}
	}

	// Find first incomplete piece starting from the current playhead's estimated
	// piece index so resumes/seeks never waste bandwidth downloading skipped
	// earlier pieces.
	firstIncomplete := -1
	for i := anchor; i < end; i++ {
		if !tor.Piece(i).State().Complete {
			firstIncomplete = i
			break
		}
	}
	if firstIncomplete == -1 {
		return true
	}

	pieceLength := tor.Info().PieceLength
	spanPieces := func(targetBytes int64, minPieces, maxPieces int) int {
		if pieceLength <= 0 {
			return minPieces
		}
		count := int((targetBytes + pieceLength - 1) / pieceLength)
		if count < minPieces {
			return minPieces
		}
		if count > maxPieces {
			return maxPieces
		}
		return count
	}
	nowSpan := spanPieces(8<<20, 4, 16)
	readaheadSpan := spanPieces(24<<20, 12, 48)
	nextSpan := spanPieces(64<<20, 32, 128)
	for i := firstIncomplete; i < end; i++ {
		if i == end-1 || i < begin+2 {
			continue
		}
		if tor.Piece(i).State().Complete {
			continue
		}
		offset := i - firstIncomplete
		switch {
		case offset < nowSpan:
			tor.Piece(i).SetPriority(types.PiecePriorityNow)
		case offset < readaheadSpan:
			tor.Piece(i).SetPriority(types.PiecePriorityReadahead)
		case offset < nextSpan:
			tor.Piece(i).SetPriority(types.PiecePriorityNext)
		default:
			// Never downgrade pieces beyond nextSpan to PiecePriorityNone:
			// active ffmpeg/seek readers may have prioritized pieces near the
			// current seek position (e.g. 510s), and resetting them kills the seek.
		}
	}
	return false
}

// activateSequentialSource ensures ONLY the active playback source downloads
// sequentially, immediately pausing piece downloads on any previously probed
// or inactive source so 100% of bandwidth goes to the active player stream.
func activateSequentialSource(parent context.Context, source string) {
	if source == "" {
		return
	}
	seqPumpMu.Lock()
	file := seqRegistered[source]
	if file == nil {
		seqPumpMu.Unlock()
		return
	}
	if activeSeqKey == source && activeSeqCancel != nil {
		seqPumpMu.Unlock()
		return
	}
	if activeSeqCancel != nil {
		activeSeqCancel()
		activeSeqCancel = nil
	}
	// Pause every other registered source except the active video and active audio sources.
	for k, other := range seqRegistered {
		if k != source && other != nil && other != file && other != activeAudioSeqFile {
			clearFilePriorities(other)
		}
	}
	ctx, cancel := context.WithCancel(parent)
	activeSeqKey = source
	activeSeqFile = file
	activeSeqCancel = cancel
	seqPumpMu.Unlock()

	go func() {
		defer func() {
			seqPumpMu.Lock()
			if activeSeqKey == source {
				activeSeqCancel = nil
			}
			seqPumpMu.Unlock()
		}()
		if applySequentialWindow(file) {
			return
		}
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if applySequentialWindow(file) {
					return
				}
			}
		}
	}()
}

// activateAudioSequentialSource keeps an auxiliary audio torrent (e.g. a 1.8 GB
// MULTi MKV supplying PT-BR dub while video plays from a different source)
// actively prioritized so activateSequentialSource never starves audio demuxing.
func activateAudioSequentialSource(parent context.Context, source string) {
	if source == "" {
		return
	}
	seqPumpMu.Lock()
	file := seqRegistered[source]
	if file == nil || source == activeSeqKey || file == activeSeqFile {
		seqPumpMu.Unlock()
		return
	}
	if activeAudioSeqKey == source && activeAudioSeqCancel != nil {
		seqPumpMu.Unlock()
		return
	}
	if activeAudioSeqCancel != nil {
		activeAudioSeqCancel()
		activeAudioSeqCancel = nil
	}
	ctx, cancel := context.WithCancel(parent)
	activeAudioSeqKey = source
	activeAudioSeqFile = file
	activeAudioSeqCancel = cancel
	seqPumpMu.Unlock()

	go func() {
		defer func() {
			seqPumpMu.Lock()
			if activeAudioSeqKey == source {
				activeAudioSeqCancel = nil
				activeAudioSeqFile = nil
				activeAudioSeqKey = ""
			}
			seqPumpMu.Unlock()
		}()
		if applySequentialWindow(file) {
			return
		}
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if applySequentialWindow(file) {
					return
				}
			}
		}
	}()
}
