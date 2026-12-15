package app

import (
	"context"
	"time"

	"smart-assistent/internal/domain"
)

type Repository interface {
	PendingFileDeletions(ctx context.Context) ([]domain.FileDeletion, error)
	FinishFileDeletion(ctx context.Context, meetingID string) error
	Ping(ctx context.Context) error
	EnsureUser(ctx context.Context, externalID string) (domain.User, bool, error)
	FindUser(ctx context.Context, externalID string) (domain.User, error)
	CheckMeetingOwner(ctx context.Context, ownerID, meetingID string) error
	CreateMeetingWithTask(ctx context.Context, userID string, file domain.UploadedFile) (domain.Meeting, error)
	ShareMeeting(ctx context.Context, ownerID, meetingID, sharedWithUserID string) error
	UnshareMeeting(ctx context.Context, ownerID, meetingID, sharedWithUserID string) error
	DeleteMeeting(ctx context.Context, userID, meetingID string) (string, error)
	RetryMeeting(ctx context.Context, userID, meetingID string) error
	ListMeetings(ctx context.Context, userID string) ([]domain.Meeting, error)
	GetMeeting(ctx context.Context, userID, meetingID string) (domain.Meeting, error)
	MeetingHistory(ctx context.Context, userID, meetingID string) ([]domain.ProcessingEvent, error)
	SaveQuestionAnswer(ctx context.Context, userID, meetingID, question, answer string) error
	QuestionAnswerHistory(ctx context.Context, userID, meetingID string) ([]domain.QuestionAnswer, error)
	FindMeetings(ctx context.Context, userID, query string) ([]domain.Meeting, error)
	ProcessingMetrics(ctx context.Context, userID string) (domain.ProcessingMetrics, error)
	RecoverStaleTasks(ctx context.Context, staleBefore time.Time) (int, error)
	ChatContext(ctx context.Context, userID string, limit int) (string, error)
	ClaimNextTask(ctx context.Context) (domain.ProcessingTask, bool, error)
	// Worker writes require the claimed task's attempt in ctx via domain.WithAttempt.
	SaveTranscript(ctx context.Context, meetingID, transcript string) error
	SaveSummary(ctx context.Context, meetingID, summary string) error
	CompleteTask(ctx context.Context, meetingID string) error
	FailTask(ctx context.Context, meetingID, message string) error
	RequeueTask(ctx context.Context, meetingID, reason string) (domain.ProcessingStatus, bool, error)
}

type FileStorage interface {
	Check(ctx context.Context) error
	Save(ctx context.Context, sourcePath string) (domain.UploadedFile, error)
	Delete(ctx context.Context, storedPath string) error
}

type SpeechClient interface {
	Transcribe(ctx context.Context, sourcePath string) (string, error)
}

type LLMClient interface {
	Summarize(ctx context.Context, transcript string) (string, error)
	Answer(ctx context.Context, context, question string) (string, error)
}
