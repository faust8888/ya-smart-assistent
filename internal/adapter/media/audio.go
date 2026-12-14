package media

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Audio operates on the immutable local upload and extracts one interval at a time.
type Audio struct {
	ChunkDuration time.Duration `koanf:"chunk_duration"`
	ChunkMaxBytes int64         `koanf:"chunk_max_bytes"`
	Bitrate       string        `koanf:"audio_bitrate"`
	Timeout       time.Duration `koanf:"preparation_timeout"`
	Enabled       bool          `koanf:"enabled"`
}

func (a Audio) Validate() error {
	kb, err := strconv.Atoi(strings.TrimSuffix(a.Bitrate, "k"))
	if err != nil || kb < 16 || kb > 128 || a.Bitrate != fmt.Sprintf("%dk", kb) || a.Timeout <= 0 || a.ChunkDuration < time.Second || a.ChunkDuration > time.Hour || a.ChunkMaxBytes > 24_000_000 || a.ChunkMaxBytes < int64(a.ChunkDuration.Seconds()*float64(kb)*125)+4096 {
		return fmt.Errorf("invalid media configuration: check bitrate, chunk duration, byte limit and preparation timeout")
	}
	return nil
}
func (a Audio) Duration(ctx context.Context, path string) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, a.Timeout)
	defer cancel()
	data, err := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-protocol_whitelist", "file", "-format_whitelist", "mov,matroska,webm,mp3,wav,ogg", "-select_streams", "a:0", "-show_entries", "stream=index,duration:format=duration", "-of", "json", path).Output()
	if err != nil {
		return 0, fmt.Errorf("ffprobe: %w", err)
	}
	var metadata struct {
		Streams []struct{ Duration string }
		Format  struct{ Duration string }
	}
	if err := json.Unmarshal(data, &metadata); err != nil {
		return 0, fmt.Errorf("parse ffprobe output: %w", err)
	}
	if len(metadata.Streams) == 0 {
		return 0, fmt.Errorf("в файле нет аудиодорожки")
	}
	seconds, err := strconv.ParseFloat(metadata.Streams[0].Duration, 64)
	if err != nil {
		seconds, err = strconv.ParseFloat(metadata.Format.Duration, 64)
	}
	if err != nil || !(seconds > 0 && seconds <= float64(math.MaxInt32)) {
		return 0, fmt.Errorf("неизвестна длительность аудиодорожки")
	}
	return int64(math.Ceil(seconds * 1000)), nil
}
func (a Audio) Extract(ctx context.Context, path string, start, end int64) (string, func(), error) {
	ctx, cancel := context.WithTimeout(ctx, a.Timeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "smart-assistent-audio-")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	out := filepath.Join(dir, "part.mp3")
	seconds := func(ms int64) string { return strconv.FormatFloat(float64(ms)/1000, 'f', 3, 64) }
	err = exec.CommandContext(ctx, "ffmpeg", "-nostdin", "-v", "error", "-protocol_whitelist", "file", "-format_whitelist", "mov,matroska,webm,mp3,wav,ogg", "-ss", seconds(start), "-i", path, "-t", seconds(end-start), "-map", "0:a:0", "-map_metadata", "-1", "-ac", "1", "-ar", "16000", "-c:a", "libmp3lame", "-b:a", a.Bitrate, out).Run()
	if err != nil {
		cleanup()
		return "", nil, fmt.Errorf("ffmpeg audio extraction: %w", err)
	}
	info, err := os.Stat(out)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	if info.Size() == 0 || info.Size() > a.ChunkMaxBytes {
		cleanup()
		return "", nil, fmt.Errorf("invalid audio chunk size: %d", info.Size())
	}
	return out, cleanup, nil
}
