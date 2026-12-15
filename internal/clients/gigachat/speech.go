package gigachat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"os"
	"path/filepath"
	"strings"
	"time"

	"smart-assistent/internal/clients/mock"
)

// Transcribe sends an audio attachment with a transcription request.
func (c *Client) Transcribe(ctx context.Context, path string) (string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext == ".txt" {
		return mock.NewSpeech().Transcribe(ctx, path)
	}
	types := map[string]string{".mp3": "audio/mpeg", ".wav": "audio/wav", ".m4a": "audio/x-m4a", ".ogg": "audio/x-ogg", ".mp4": "audio/mp4", ".webm": "audio/webm"}
	media, ok := types[ext]
	if !ok {
		return "", fmt.Errorf("unsupported audio format %s", ext)
	}
	if c.attachments == nil {
		return "", fmt.Errorf("GigaChat audio requires a persistent attachment cleanup queue")
	}
	// Bound the lifetime of an attachment even if the caller has no deadline.
	timeout := c.http.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	token, err := c.accessToken(ctx)
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("purpose", "general"); err != nil {
		return "", err
	}
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": filepath.Base(path)}))
	header.Set("Content-Type", media)
	part, err := writer.CreatePart(header)
	if err != nil {
		return "", err
	}
	const limit = 25 << 20
	n, err := io.Copy(part, io.LimitReader(file, limit+1))
	if err != nil {
		return "", err
	}
	if n > limit {
		return "", fmt.Errorf("аудиофайл превышает лимит клиента 25 МиБ")
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"/files", &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	var uploaded struct{ ID string }
	if err := c.send(req, &uploaded); err != nil {
		return "", fmt.Errorf("uploading GigaChat audio: %w", err)
	}
	if uploaded.ID == "" {
		return "", fmt.Errorf("missing GigaChat attachment ID")
	}
	deadline, _ := ctx.Deadline()
	if err := c.queueAttachmentDeletion(ctx, uploaded.ID, deadline.Add(10*time.Second)); err != nil {
		// Do not start a paid recognition without durable cleanup registration.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if cleanupErr := c.DeleteFile(cleanup, uploaded.ID); cleanupErr != nil {
			c.logger.Error("removing untracked GigaChat attachment failed", "file_id", uploaded.ID, "error", cleanupErr)
		}
		return "", fmt.Errorf("registering GigaChat attachment cleanup: %w", err)
	}
	defer func() {
		if err := c.queueAttachmentDeletion(ctx, uploaded.ID, time.Now()); err != nil {
			// The initial job remains and becomes due after the request deadline.
			c.logger.Error("scheduling GigaChat attachment cleanup failed", "file_id", uploaded.ID, "error", err)
		}
	}()
	data, err := json.Marshal(map[string]any{"model": c.model, "messages": []any{map[string]any{"role": "user", "content": "Расшифруй аудиозапись дословно. Верни только транскрипцию.", "attachments": []string{uploaded.ID}}}})
	if err != nil {
		return "", err
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	var result struct {
		Choices []struct{ Message struct{ Content string } }
	}
	if err := c.send(req, &result); err != nil {
		return "", fmt.Errorf("requesting GigaChat transcription with model %q: %w", c.model, err)
	}
	if len(result.Choices) == 0 || strings.TrimSpace(result.Choices[0].Message.Content) == "" {
		return "", fmt.Errorf("empty GigaChat transcription")
	}
	return strings.TrimSpace(result.Choices[0].Message.Content), nil
}
