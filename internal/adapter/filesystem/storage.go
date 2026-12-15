package filesystem

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"smart-assistent/internal/domain"
)

type Storage struct {
	root     string
	maxBytes int64
}

func New(root string, maxBytes int64) (*Storage, error) {
	if maxBytes < 1 || maxBytes == math.MaxInt64 {
		return nil, fmt.Errorf("maximum upload size must be between 1 and %d bytes", int64(math.MaxInt64-1))
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolving upload directory: %w", err)
	}
	return &Storage{root: absRoot, maxBytes: maxBytes}, nil
}

func (s *Storage) Check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return fmt.Errorf("creating upload directory: %w", err)
	}
	file, err := os.CreateTemp(s.root, ".health-check-*")
	if err != nil {
		return fmt.Errorf("creating upload directory check file: %w", err)
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("closing upload directory check file: %w", err)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("removing upload directory check file: %w", err)
	}
	return nil
}

func (s *Storage) Save(ctx context.Context, sourcePath string) (domain.UploadedFile, error) {
	linkInfo, err := os.Lstat(sourcePath)
	if err != nil {
		return domain.UploadedFile{}, fmt.Errorf("inspecting source file: %w", err)
	}
	if !linkInfo.Mode().IsRegular() {
		return domain.UploadedFile{}, fmt.Errorf("source is not a regular file")
	}

	source, err := os.Open(sourcePath)
	if err != nil {
		return domain.UploadedFile{}, fmt.Errorf("opening source file: %w", err)
	}
	defer source.Close()

	info, err := source.Stat()
	if err != nil {
		return domain.UploadedFile{}, fmt.Errorf("reading source file metadata: %w", err)
	}
	if !info.Mode().IsRegular() {
		return domain.UploadedFile{}, fmt.Errorf("source is not a regular file")
	}
	if !supportedExtension(filepath.Ext(info.Name())) {
		return domain.UploadedFile{}, fmt.Errorf("unsupported meeting file format %q", filepath.Ext(info.Name()))
	}
	if info.Size() > s.maxBytes {
		return domain.UploadedFile{}, fmt.Errorf("meeting file exceeds the %d-byte limit", s.maxBytes)
	}
	if err := ctx.Err(); err != nil {
		return domain.UploadedFile{}, err
	}
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return domain.UploadedFile{}, fmt.Errorf("creating upload directory: %w", err)
	}

	extension := strings.ToLower(filepath.Ext(info.Name()))
	destination, err := os.CreateTemp(s.root, "meeting-*"+extension)
	if err != nil {
		return domain.UploadedFile{}, fmt.Errorf("creating stored meeting file: %w", err)
	}
	destinationPath := destination.Name()
	keepFile := false
	defer func() {
		if !keepFile {
			_ = destination.Close()
			_ = os.Remove(destinationPath)
		}
	}()

	bytesWritten, err := io.Copy(destination, io.LimitReader(contextReader{ctx: ctx, reader: source}, s.maxBytes+1))
	if err != nil {
		return domain.UploadedFile{}, fmt.Errorf("copying meeting file: %w", err)
	}
	if bytesWritten > s.maxBytes {
		return domain.UploadedFile{}, fmt.Errorf("meeting file exceeds the %d-byte limit", s.maxBytes)
	}
	if err := ctx.Err(); err != nil {
		return domain.UploadedFile{}, err
	}
	if err := destination.Sync(); err != nil {
		return domain.UploadedFile{}, fmt.Errorf("syncing stored meeting file: %w", err)
	}
	if err := destination.Close(); err != nil {
		return domain.UploadedFile{}, fmt.Errorf("closing stored meeting file: %w", err)
	}
	keepFile = true

	return domain.UploadedFile{
		Path:         destinationPath,
		OriginalName: filepath.Base(sourcePath),
		SizeBytes:    bytesWritten,
	}, nil
}

func (s *Storage) Delete(ctx context.Context, storedPath string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	absPath, err := filepath.Abs(storedPath)
	if err != nil {
		return fmt.Errorf("resolving stored file path: %w", err)
	}
	if filepath.Dir(absPath) != s.root {
		return fmt.Errorf("stored file path is outside the upload directory")
	}
	info, err := os.Lstat(absPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("inspecting stored file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("stored path is not a regular file")
	}
	if err := os.Remove(absPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("removing stored file: %w", err)
	}
	return nil
}

func supportedExtension(extension string) bool {
	switch strings.ToLower(extension) {
	case ".txt", ".wav", ".mp3", ".m4a", ".ogg", ".webm", ".mp4":
		return true
	default:
		return false
	}
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r contextReader) Read(buffer []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(buffer)
}
