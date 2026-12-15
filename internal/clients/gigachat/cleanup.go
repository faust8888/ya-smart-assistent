package gigachat

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"
)

const Provider = "gigachat"

type AttachmentCleanupQueue interface {
	QueueRemoteFileDeletion(context.Context, string, string, time.Time) error
}

// UseAttachmentCleanup must be called before processing audio.
func (c *Client) UseAttachmentCleanup(queue AttachmentCleanupQueue, logger *slog.Logger) {
	c.attachments = queue
	if logger == nil {
		logger = slog.Default()
	}
	c.logger = logger
}

func (c *Client) queueAttachmentDeletion(ctx context.Context, fileID string, notBefore time.Time) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return c.attachments.QueueRemoteFileDeletion(cleanup, Provider, fileID, notBefore)
}

// DeleteFile also succeeds when a previous cleanup already deleted the file.
func (c *Client) DeleteFile(ctx context.Context, fileID string) error {
	token, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL+"/files/"+url.PathEscape(fileID)+"/delete", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	err = c.send(req, nil)
	var apiErr *HTTPError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return nil
	}
	return err
}
