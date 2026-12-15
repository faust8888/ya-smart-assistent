package app

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"smart-assistent/internal/domain"
)

var (
	ErrInvalidMeetingID       = errors.New("invalid meeting identifier")
	ErrNotFound               = errors.New("meeting not found")
	ErrTranscriptNotReady     = errors.New("transcript is not ready")
	ErrSummaryNotReady        = errors.New("summary is not ready")
	ErrNoMeetingContext       = errors.New("no completed meetings available for chat")
	ErrNotRetryable           = errors.New("meeting processing is not failed")
	ErrMeetingProcessing      = errors.New("cannot delete a meeting while it is processing")
	ErrQuestionEmpty          = errors.New("question must not be empty")
	ErrMeetingNotReady        = errors.New("meeting materials are not ready for questions")
	ErrDatabaseUnavailable    = errors.New("database unavailable")
	ErrFileStorageUnavailable = errors.New("file storage unavailable")
	ErrCommitOutcomeUnknown   = errors.New("database commit outcome is unknown")
	ErrShareTargetNotFound    = errors.New("share recipient is not registered")
	ErrCannotShareWithSelf    = errors.New("cannot share a meeting with its owner")
	ErrShareNotFound          = errors.New("meeting share not found")
)

type ContextSearch interface {
	Context(context.Context, string, string, string) (string, error)
}

func (s *Service) UseContextSearch(search ContextSearch) { s.search = search }

type Service struct {
	llmOperations LLMOperationManagement
	search        ContextSearch
	repository    Repository
	files         FileStorage
	llm           LLMClient
	logger        *slog.Logger
}

func NewService(repository Repository, files FileStorage, llm LLMClient, logger *slog.Logger) *Service {
	return &Service{repository: repository, files: files, llm: llm, logger: logger}
}

func (s *Service) Health(ctx context.Context) error {
	checkContext, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.repository.Ping(checkContext); err != nil {
		wrappedErr := fmt.Errorf("%w: %w", ErrDatabaseUnavailable, err)
		if s.logger != nil {
			s.logger.Error("health check failed", "dependency", "postgresql", "error", err)
		}
		return wrappedErr
	}
	if s.logger != nil {
		s.logger.Info("health check passed", "dependency", "postgresql")
	}
	if err := s.files.Check(checkContext); err != nil {
		wrappedErr := fmt.Errorf("%w: %w", ErrFileStorageUnavailable, err)
		if s.logger != nil {
			s.logger.Error("health check failed", "dependency", "upload_storage", "error", err)
		}
		return wrappedErr
	}
	if s.logger != nil {
		s.logger.Info("health check passed", "dependency", "upload_storage")
	}
	return nil
}

func (s *Service) Share(ctx context.Context, ownerExternalID, meetingID, recipientExternalID string) error {
	if err := validateMeetingID(meetingID); err != nil {
		return err
	}
	ownerExternalID = strings.TrimSpace(ownerExternalID)
	owner, err := s.Start(ctx, ownerExternalID)
	if err != nil {
		return err
	}
	if err := s.repository.CheckMeetingOwner(ctx, owner.ID, meetingID); err != nil {
		return fmt.Errorf("checking meeting owner: %w", err)
	}
	recipientExternalID = strings.TrimSpace(recipientExternalID)
	if recipientExternalID == "" {
		return ErrShareTargetNotFound
	}
	if recipientExternalID == ownerExternalID {
		return ErrCannotShareWithSelf
	}
	recipient, err := s.repository.FindUser(ctx, recipientExternalID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrShareTargetNotFound
		}
		return fmt.Errorf("finding share recipient: %w", err)
	}
	if err := s.repository.ShareMeeting(ctx, owner.ID, meetingID, recipient.ID); err != nil {
		return fmt.Errorf("sharing meeting: %w", err)
	}
	if s.logger != nil {
		s.logger.Info("meeting access granted", "meeting_id", meetingID, "owner_id", owner.ID, "recipient_id", recipient.ID)
	}
	return nil
}

func (s *Service) Unshare(ctx context.Context, ownerExternalID, meetingID, recipientExternalID string) error {
	if err := validateMeetingID(meetingID); err != nil {
		return err
	}
	ownerExternalID = strings.TrimSpace(ownerExternalID)
	recipientExternalID = strings.TrimSpace(recipientExternalID)
	owner, err := s.Start(ctx, ownerExternalID)
	if err != nil {
		return err
	}
	if err := s.repository.CheckMeetingOwner(ctx, owner.ID, meetingID); err != nil {
		return fmt.Errorf("checking meeting owner: %w", err)
	}
	if recipientExternalID == "" {
		return ErrShareTargetNotFound
	}
	recipient, err := s.repository.FindUser(ctx, strings.TrimSpace(recipientExternalID))
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrShareTargetNotFound
		}
		return fmt.Errorf("finding share recipient: %w", err)
	}
	if err := s.repository.UnshareMeeting(ctx, owner.ID, meetingID, recipient.ID); err != nil {
		return fmt.Errorf("revoking meeting access: %w", err)
	}
	if s.logger != nil {
		s.logger.Info("meeting access revoked", "meeting_id", meetingID, "owner_id", owner.ID, "recipient_id", recipient.ID)
	}
	return nil
}

func (s *Service) Start(ctx context.Context, externalUserID string) (domain.User, error) {
	user, created, err := s.repository.EnsureUser(ctx, externalUserID)
	if err != nil {
		return domain.User{}, fmt.Errorf("registering user: %w", err)
	}
	if created && s.logger != nil {
		s.logger.Info("user registered", "user_id", user.ID)
	}
	return user, nil
}

func (s *Service) Load(ctx context.Context, externalUserID, sourcePath string) (domain.Meeting, error) {
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return domain.Meeting{}, err
	}
	absPath, err := filepath.Abs(sourcePath)
	if err != nil {
		return domain.Meeting{}, fmt.Errorf("resolving source path: %w", err)
	}
	file, err := s.files.Save(ctx, absPath)
	if err != nil {
		return domain.Meeting{}, fmt.Errorf("storing meeting file: %w", err)
	}
	meeting, err := s.repository.CreateMeetingWithTask(ctx, user.ID, file)
	if err != nil {
		if errors.Is(err, ErrCommitOutcomeUnknown) {
			if s.logger != nil {
				s.logger.Warn("uploaded file retained because meeting commit outcome is unknown", "user_id", user.ID)
			}
			return domain.Meeting{}, fmt.Errorf("creating meeting and processing task: %w", err)
		}
		cleanupContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		cleanupErr := s.files.Delete(cleanupContext, file.Path)
		cancel()
		if cleanupErr != nil {
			if s.logger != nil {
				s.logger.Error("removing uploaded file after meeting creation failed", "user_id", user.ID, "error", cleanupErr)
			}
			cleanupErr = fmt.Errorf("cleaning up uploaded file: %w", cleanupErr)
			return domain.Meeting{}, fmt.Errorf("creating meeting and processing task: %w", errors.Join(err, cleanupErr))
		}
		return domain.Meeting{}, fmt.Errorf("creating meeting and processing task: %w", err)
	}
	if s.logger != nil {
		s.logger.Info("meeting file stored and processing task created",
			"meeting_id", meeting.ID,
			"user_id", meeting.UserID,
			"file_size_bytes", meeting.FileSizeBytes,
			"status", meeting.Status,
		)
	}
	return meeting, nil
}

func (s *Service) List(ctx context.Context, externalUserID string) ([]domain.Meeting, error) {
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return nil, err
	}
	meetings, err := s.repository.ListMeetings(ctx, user.ID)
	if err != nil {
		return nil, fmt.Errorf("listing meetings: %w", err)
	}
	return meetings, nil
}

func (s *Service) Status(ctx context.Context, externalUserID, meetingID string) (domain.Meeting, error) {
	return s.get(ctx, externalUserID, meetingID)
}

func (s *Service) History(ctx context.Context, externalUserID, meetingID string) ([]domain.ProcessingEvent, error) {
	if err := validateMeetingID(meetingID); err != nil {
		return nil, err
	}
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return nil, err
	}
	events, err := s.repository.MeetingHistory(ctx, user.ID, meetingID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("loading meeting status history: %w", err)
	}
	return events, nil
}

func (s *Service) Retry(ctx context.Context, externalUserID, meetingID string) error {
	if err := validateMeetingID(meetingID); err != nil {
		return err
	}
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return err
	}
	if err := s.repository.RetryMeeting(ctx, user.ID, meetingID); err != nil {
		return fmt.Errorf("retrying meeting processing: %w", err)
	}
	if s.logger != nil {
		s.logger.Info("processing status changed",
			"meeting_id", meetingID,
			"user_id", user.ID,
			"from_status", domain.StatusFailed,
			"to_status", domain.StatusCreated,
			"reason", "retry requested",
		)
	}
	return nil
}

func (s *Service) Delete(ctx context.Context, externalUserID, meetingID string) error {
	if err := validateMeetingID(meetingID); err != nil {
		return err
	}
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return err
	}
	storedPath, err := s.repository.DeleteMeeting(ctx, user.ID, meetingID)
	if err != nil {
		if errors.Is(err, ErrNotFound) || errors.Is(err, ErrMeetingProcessing) {
			return err
		}
		return fmt.Errorf("deleting meeting: %w", err)
	}
	return removeQueuedFile(ctx, s.repository, s.files, domain.FileDeletion{MeetingID: meetingID, SourcePath: storedPath})
}

func removeQueuedFile(ctx context.Context, repo Repository, files FileStorage, job domain.FileDeletion) error {
	if err := files.Delete(ctx, job.SourcePath); err != nil {
		return fmt.Errorf("данные встречи удалены, файл ожидает повторной очистки: %w", err)
	}
	if err := repo.FinishFileDeletion(ctx, job.MeetingID); err != nil {
		return fmt.Errorf("подтверждение удаления файла: %w", err)
	}
	return nil
}

func (s *Service) Transcript(ctx context.Context, externalUserID, meetingID string) (string, error) {
	meeting, err := s.get(ctx, externalUserID, meetingID)
	if err != nil {
		return "", err
	}
	if meeting.Transcript == "" {
		return "", ErrTranscriptNotReady
	}
	return meeting.Transcript, nil
}

func (s *Service) Summary(ctx context.Context, externalUserID, meetingID string) (string, error) {
	meeting, err := s.get(ctx, externalUserID, meetingID)
	if err != nil {
		return "", err
	}
	if meeting.Summary == "" {
		return "", ErrSummaryNotReady
	}
	return meeting.Summary, nil
}

func (s *Service) Find(ctx context.Context, externalUserID, query string) ([]domain.Meeting, error) {
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return nil, err
	}
	meetings, err := s.repository.FindMeetings(ctx, user.ID, strings.TrimSpace(query))
	if err != nil {
		return nil, fmt.Errorf("searching meetings: %w", err)
	}
	return meetings, nil
}

func (s *Service) Metrics(ctx context.Context, externalUserID string) (domain.ProcessingMetrics, error) {
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return domain.ProcessingMetrics{}, err
	}
	metrics, err := s.repository.ProcessingMetrics(ctx, user.ID)
	if err != nil {
		return domain.ProcessingMetrics{}, fmt.Errorf("loading processing metrics: %w", err)
	}
	return metrics, nil
}

func (s *Service) Chat(ctx context.Context, externalUserID, question string) (string, error) {
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return "", err
	}
	var contextText string
	if s.search != nil {
		contextText, err = s.search.Context(ctx, user.ID, "", question)
	} else {
		contextText, err = s.repository.ChatContext(ctx, user.ID, 5)
	}
	if err != nil {
		return "", fmt.Errorf("loading meeting context: %w", err)
	}
	if strings.TrimSpace(contextText) == "" {
		return "", ErrNoMeetingContext
	}
	if s.logger != nil {
		s.logger.Info("LLM chat request started", "user_id", user.ID)
	}
	startedAt := time.Now()
	answer, err := s.llm.Answer(domain.WithLLMScope(ctx, domain.LLMScope{UserID: user.ID, Stage: "chat"}), contextText, question)
	if err != nil {
		if s.logger != nil {
			s.logger.Error("LLM chat request failed", "user_id", user.ID, "duration_ms", time.Since(startedAt).Milliseconds(), "error", err)
		}
		return "", fmt.Errorf("answering from meeting materials: %w", err)
	}
	if s.logger != nil {
		s.logger.Info("LLM chat request completed", "user_id", user.ID, "duration_ms", time.Since(startedAt).Milliseconds())
	}
	return answer, nil
}

func (s *Service) Ask(ctx context.Context, externalUserID, meetingID, question string) (string, error) {
	if err := validateMeetingID(meetingID); err != nil {
		return "", err
	}
	question = strings.TrimSpace(question)
	if question == "" {
		return "", ErrQuestionEmpty
	}
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return "", err
	}
	meeting, err := s.repository.GetMeeting(ctx, user.ID, meetingID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("getting meeting for question: %w", err)
	}
	if meeting.Status != domain.StatusCompleted || (meeting.Summary == "" && meeting.Transcript == "") {
		return "", ErrMeetingNotReady
	}
	contextText := fmt.Sprintf("Встреча %s. Выжимка: %s. Транскрипция: %s", meeting.ID, meeting.Summary, meeting.Transcript)
	if s.search != nil {
		contextText, err = s.search.Context(ctx, user.ID, meeting.ID, question)
		if err != nil {
			return "", fmt.Errorf("searching meeting fragments: %w", err)
		}
		if contextText == "" {
			return "", ErrNoMeetingContext
		}
	}
	if s.logger != nil {
		s.logger.Info("LLM meeting question request started", "user_id", user.ID, "meeting_id", meeting.ID)
	}
	startedAt := time.Now()
	answer, err := s.llm.Answer(domain.WithLLMScope(ctx, domain.LLMScope{UserID: user.ID, MeetingID: meeting.ID, Stage: "ask"}), contextText, question)
	if err != nil {
		if s.logger != nil {
			s.logger.Error("LLM meeting question request failed", "user_id", user.ID, "meeting_id", meeting.ID, "duration_ms", time.Since(startedAt).Milliseconds(), "error", err)
		}
		return "", fmt.Errorf("answering from meeting materials: %w", err)
	}
	if err := s.repository.SaveQuestionAnswer(ctx, user.ID, meeting.ID, question, answer); err != nil {
		return "", fmt.Errorf("saving meeting question and answer: %w", err)
	}
	if s.logger != nil {
		s.logger.Info("LLM meeting question request completed", "user_id", user.ID, "meeting_id", meeting.ID, "duration_ms", time.Since(startedAt).Milliseconds())
	}
	return answer, nil
}

func (s *Service) QuestionHistory(ctx context.Context, externalUserID, meetingID string) ([]domain.QuestionAnswer, error) {
	if err := validateMeetingID(meetingID); err != nil {
		return nil, err
	}
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return nil, err
	}
	meeting, err := s.repository.GetMeeting(ctx, user.ID, meetingID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("getting meeting for question history: %w", err)
	}
	history, err := s.repository.QuestionAnswerHistory(ctx, user.ID, meeting.ID)
	if err != nil {
		return nil, fmt.Errorf("loading meeting question history: %w", err)
	}
	return history, nil
}

func (s *Service) get(ctx context.Context, externalUserID, meetingID string) (domain.Meeting, error) {
	if err := validateMeetingID(meetingID); err != nil {
		return domain.Meeting{}, err
	}
	user, err := s.Start(ctx, externalUserID)
	if err != nil {
		return domain.Meeting{}, err
	}
	meeting, err := s.repository.GetMeeting(ctx, user.ID, meetingID)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return domain.Meeting{}, ErrNotFound
		}
		return domain.Meeting{}, fmt.Errorf("getting meeting: %w", err)
	}
	return meeting, nil
}

// Meeting IDs use the canonical UUID form emitted by the repository.
func validateMeetingID(id string) error {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return ErrInvalidMeetingID
	}
	compact := strings.ReplaceAll(id, "-", "")
	if len(compact) != 32 {
		return ErrInvalidMeetingID
	}
	if _, err := hex.DecodeString(compact); err != nil {
		return ErrInvalidMeetingID
	}
	return nil
}
