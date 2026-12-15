package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"smart-assistent/internal/domain"
)

type repositoryFake struct {
	user               domain.User
	userCreated        bool
	ensureUserErr      error
	meeting            domain.Meeting
	getMeetingErr      error
	createMeetingErr   error
	createdFile        domain.UploadedFile
	listMeetings       []domain.Meeting
	chatContext        string
	answerHistory      []domain.QuestionAnswer
	findQuery          string
	findResults        []domain.Meeting
	savedAnswerUserID  string
	savedAnswerMeeting string
	savedQuestion      string
	savedAnswer        string
	chatContextUserID  string
	chatContextLimit   int
	pingErr            error
	checkOwnerErr      error
	shareRecipientID   string
	unshareRecipientID string
	sharedMeetingID    string
}

func (r *repositoryFake) Ping(context.Context) error { return r.pingErr }
func (r *repositoryFake) EnsureUser(_ context.Context, externalID string) (domain.User, bool, error) {
	if r.ensureUserErr != nil {
		return domain.User{}, false, r.ensureUserErr
	}
	user := r.user
	if user.ExternalID == "" {
		user.ExternalID = externalID
	}
	return user, r.userCreated, nil
}
func (r *repositoryFake) FindUser(_ context.Context, externalID string) (domain.User, error) {
	user := r.user
	if user.ExternalID != externalID {
		return domain.User{}, ErrNotFound
	}
	return user, nil
}
func (r *repositoryFake) CheckMeetingOwner(context.Context, string, string) error {
	return r.checkOwnerErr
}
func (r *repositoryFake) CreateMeetingWithTask(_ context.Context, _ string, file domain.UploadedFile) (domain.Meeting, error) {
	r.createdFile = file
	return r.meeting, r.createMeetingErr
}
func (r *repositoryFake) ShareMeeting(_ context.Context, _, meetingID, sharedWithUserID string) error {
	r.sharedMeetingID = meetingID
	r.shareRecipientID = sharedWithUserID
	return nil
}
func (r *repositoryFake) UnshareMeeting(_ context.Context, _, meetingID, sharedWithUserID string) error {
	r.sharedMeetingID = meetingID
	r.unshareRecipientID = sharedWithUserID
	return nil
}
func (*repositoryFake) DeleteMeeting(context.Context, string, string) (string, error) {
	return "stored-file", nil
}
func (*repositoryFake) RetryMeeting(context.Context, string, string) error { return nil }
func (r *repositoryFake) ListMeetings(context.Context, string) ([]domain.Meeting, error) {
	return r.listMeetings, nil
}
func (r *repositoryFake) GetMeeting(context.Context, string, string) (domain.Meeting, error) {
	return r.meeting, r.getMeetingErr
}
func (*repositoryFake) MeetingHistory(context.Context, string, string) ([]domain.ProcessingEvent, error) {
	return nil, nil
}
func (r *repositoryFake) SaveQuestionAnswer(_ context.Context, userID, meetingID, question, answer string) error {
	r.savedAnswerUserID = userID
	r.savedAnswerMeeting = meetingID
	r.savedQuestion = question
	r.savedAnswer = answer
	return nil
}
func (r *repositoryFake) QuestionAnswerHistory(context.Context, string, string) ([]domain.QuestionAnswer, error) {
	return r.answerHistory, nil
}
func (r *repositoryFake) FindMeetings(_ context.Context, _ string, query string) ([]domain.Meeting, error) {
	r.findQuery = query
	return r.findResults, nil
}
func (*repositoryFake) ProcessingMetrics(context.Context, string) (domain.ProcessingMetrics, error) {
	return domain.ProcessingMetrics{}, nil
}
func (*repositoryFake) RecoverStaleTasks(context.Context, time.Time) (int, error) { return 0, nil }
func (r *repositoryFake) ChatContext(_ context.Context, userID string, limit int) (string, error) {
	r.chatContextUserID = userID
	r.chatContextLimit = limit
	return r.chatContext, nil
}
func (*repositoryFake) ClaimNextTask(context.Context) (domain.ProcessingTask, bool, error) {
	return domain.ProcessingTask{}, false, nil
}
func (*repositoryFake) SaveTranscript(context.Context, string, string) error { return nil }
func (*repositoryFake) SaveSummary(context.Context, string, string) error    { return nil }
func (*repositoryFake) CompleteTask(context.Context, string) error           { return nil }
func (*repositoryFake) FailTask(context.Context, string, string) error       { return nil }
func (*repositoryFake) RequeueTask(context.Context, string, string) (domain.ProcessingStatus, bool, error) {
	return domain.StatusProcessing, false, nil
}

type fileStorageFake struct {
	savedFile    domain.UploadedFile
	saveErr      error
	deleteErr    error
	checkErr     error
	savedPath    string
	deletedPath  string
	deleteCtxErr error
}

func (f *fileStorageFake) Check(context.Context) error { return f.checkErr }
func (f *fileStorageFake) Save(_ context.Context, path string) (domain.UploadedFile, error) {
	f.savedPath = path
	return f.savedFile, f.saveErr
}
func (f *fileStorageFake) Delete(ctx context.Context, path string) error {
	f.deletedPath = path
	f.deleteCtxErr = ctx.Err()
	return f.deleteErr
}

type llmFake struct {
	answer         string
	answerErr      error
	answerContext  string
	answerQuestion string
	answerCalls    int
}

func (*llmFake) Summarize(context.Context, string) (string, error) { return "summary", nil }
func (l *llmFake) Answer(_ context.Context, contextText, question string) (string, error) {
	l.answerCalls++
	l.answerContext = contextText
	l.answerQuestion = question
	return l.answer, l.answerErr
}

func newServiceFakes() (*Service, *repositoryFake, *fileStorageFake, *llmFake) {
	repository := &repositoryFake{user: domain.User{ID: "user-1", ExternalID: "alice"}}
	files := &fileStorageFake{}
	llm := &llmFake{answer: "answer"}
	return NewService(repository, files, llm, nil), repository, files, llm
}

func TestStartReturnsRegisteredUser(t *testing.T) {
	service, repository, _, _ := newServiceFakes()
	repository.userCreated = true

	user, err := service.Start(context.Background(), "alice")
	if err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	if user.ID != "user-1" || user.ExternalID != "alice" {
		t.Fatalf("Start() user = %#v, want registered alice", user)
	}
}

func TestLoadCreatesMeetingAndTaskFromStoredFile(t *testing.T) {
	service, repository, files, _ := newServiceFakes()
	files.savedFile = domain.UploadedFile{Path: "/uploads/random.txt", OriginalName: "notes.txt", SizeBytes: 12}
	repository.meeting = domain.Meeting{ID: "891ded82-653b-4136-bfc0-55859c2d65ba", UserID: "user-1", Status: domain.StatusCreated}
	sourcePath := filepath.Join(t.TempDir(), "notes.txt")

	meeting, err := service.Load(context.Background(), "alice", sourcePath)
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if meeting.ID != "891ded82-653b-4136-bfc0-55859c2d65ba" {
		t.Fatalf("Load() meeting ID = %q, want meeting-1", meeting.ID)
	}
	if files.savedPath != sourcePath {
		t.Fatalf("stored source path = %q, want %q", files.savedPath, sourcePath)
	}
	if repository.createdFile.Path != files.savedFile.Path {
		t.Fatalf("meeting task source = %q, want stored file %q", repository.createdFile.Path, files.savedFile.Path)
	}
	if files.deletedPath != "" {
		t.Fatalf("Load() deleted uploaded file after success: %q", files.deletedPath)
	}
}

func TestLoadRemovesStoredFileAfterDatabaseFailureEvenWhenRequestWasCanceled(t *testing.T) {
	service, repository, files, _ := newServiceFakes()
	files.savedFile = domain.UploadedFile{Path: "/uploads/random.txt"}
	repository.createMeetingErr = errors.New("database unavailable")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := service.Load(ctx, "alice", filepath.Join(t.TempDir(), "notes.txt"))
	if err == nil || !strings.Contains(err.Error(), "database unavailable") {
		t.Fatalf("Load() error = %v, want database failure", err)
	}
	if files.deletedPath != files.savedFile.Path {
		t.Fatalf("deleted path = %q, want uploaded path %q", files.deletedPath, files.savedFile.Path)
	}
	if files.deleteCtxErr != nil {
		t.Fatalf("cleanup context error = %v, want cleanup to ignore canceled request context", files.deleteCtxErr)
	}
}

func TestLoadRetainsFileWhenCommitOutcomeIsUnknown(t *testing.T) {
	service, repository, files, _ := newServiceFakes()
	files.savedFile = domain.UploadedFile{Path: "/uploads/random.txt"}
	repository.createMeetingErr = errors.Join(ErrCommitOutcomeUnknown, errors.New("connection lost during commit"))

	_, err := service.Load(context.Background(), "alice", filepath.Join(t.TempDir(), "notes.txt"))
	if !errors.Is(err, ErrCommitOutcomeUnknown) {
		t.Fatalf("Load() error = %v, want ErrCommitOutcomeUnknown", err)
	}
	if files.deletedPath != "" {
		t.Fatalf("Load() deleted file with an ambiguous commit result: %q", files.deletedPath)
	}
}

func TestAskUsesMeetingContextAndStoresAnswerForRequestingUser(t *testing.T) {
	service, repository, _, llm := newServiceFakes()
	repository.meeting = domain.Meeting{
		ID: "891ded82-653b-4136-bfc0-55859c2d65ba", UserID: "owner-1", Status: domain.StatusCompleted,
		Summary: "Discussed delivery dates", Transcript: "The team agreed on Friday.",
	}

	answer, err := service.Ask(context.Background(), "alice", "891ded82-653b-4136-bfc0-55859c2d65ba", "  What date?  ")
	if err != nil {
		t.Fatalf("Ask() error = %v", err)
	}
	if answer != "answer" {
		t.Fatalf("Ask() answer = %q, want answer", answer)
	}
	if llm.answerQuestion != "What date?" {
		t.Fatalf("LLM question = %q, want trimmed question", llm.answerQuestion)
	}
	if !strings.Contains(llm.answerContext, "Discussed delivery dates") || !strings.Contains(llm.answerContext, "Friday") {
		t.Fatalf("LLM context does not contain meeting materials: %q", llm.answerContext)
	}
	if repository.savedAnswerUserID != "user-1" || repository.savedAnswerMeeting != "891ded82-653b-4136-bfc0-55859c2d65ba" {
		t.Fatalf("saved Q&A scope = user %q, meeting %q", repository.savedAnswerUserID, repository.savedAnswerMeeting)
	}
	if repository.savedQuestion != "What date?" || repository.savedAnswer != "answer" {
		t.Fatalf("saved Q&A = %q -> %q", repository.savedQuestion, repository.savedAnswer)
	}
}

func TestAskRejectsEmptyQuestionAndUnreadyMeeting(t *testing.T) {
	service, repository, _, llm := newServiceFakes()
	if _, err := service.Ask(context.Background(), "alice", "891ded82-653b-4136-bfc0-55859c2d65ba", "  "); !errors.Is(err, ErrQuestionEmpty) {
		t.Fatalf("Ask() empty question error = %v, want ErrQuestionEmpty", err)
	}
	if llm.answerCalls != 0 {
		t.Fatalf("LLM called %d times for empty question", llm.answerCalls)
	}

	repository.meeting = domain.Meeting{ID: "891ded82-653b-4136-bfc0-55859c2d65ba", Status: domain.StatusProcessing}
	if _, err := service.Ask(context.Background(), "alice", "891ded82-653b-4136-bfc0-55859c2d65ba", "question"); !errors.Is(err, ErrMeetingNotReady) {
		t.Fatalf("Ask() unready meeting error = %v, want ErrMeetingNotReady", err)
	}
	if llm.answerCalls != 0 {
		t.Fatalf("LLM called %d times for unready meeting", llm.answerCalls)
	}
}

func TestChatRejectsMissingMeetingContext(t *testing.T) {
	service, repository, _, llm := newServiceFakes()
	repository.chatContext = "  \n"

	_, err := service.Chat(context.Background(), "alice", "question")
	if !errors.Is(err, ErrNoMeetingContext) {
		t.Fatalf("Chat() error = %v, want ErrNoMeetingContext", err)
	}
	if repository.chatContextUserID != "user-1" || repository.chatContextLimit != 5 {
		t.Fatalf("chat context request = user %q, limit %d", repository.chatContextUserID, repository.chatContextLimit)
	}
	if llm.answerCalls != 0 {
		t.Fatalf("LLM called %d times without meeting context", llm.answerCalls)
	}
}

func TestFindTrimsQueryBeforeRepositoryCall(t *testing.T) {
	service, repository, _, _ := newServiceFakes()
	repository.findResults = []domain.Meeting{{ID: "891ded82-653b-4136-bfc0-55859c2d65ba"}}

	meetings, err := service.Find(context.Background(), "alice", "  delivery dates  ")
	if err != nil {
		t.Fatalf("Find() error = %v", err)
	}
	if repository.findQuery != "delivery dates" {
		t.Fatalf("repository query = %q, want trimmed phrase", repository.findQuery)
	}
	if len(meetings) != 1 || meetings[0].ID != "891ded82-653b-4136-bfc0-55859c2d65ba" {
		t.Fatalf("Find() results = %#v, want meeting-1", meetings)
	}
}

func TestTranscriptDoesNotExposeMeetingToUnauthorizedUser(t *testing.T) {
	service, repository, _, _ := newServiceFakes()
	repository.getMeetingErr = ErrNotFound

	_, err := service.Transcript(context.Background(), "mallory", "891ded82-653b-4136-bfc0-55859c2d65ba")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Transcript() error = %v, want ErrNotFound", err)
	}
}

func TestHealthChecksDatabaseAndUploadStorage(t *testing.T) {
	service, repository, files, _ := newServiceFakes()
	if err := service.Health(context.Background()); err != nil {
		t.Fatalf("Health() error = %v", err)
	}

	repository.pingErr = errors.New("postgres unreachable")
	if err := service.Health(context.Background()); !errors.Is(err, ErrDatabaseUnavailable) {
		t.Fatalf("Health() database error = %v, want ErrDatabaseUnavailable", err)
	}
	repository.pingErr = nil
	files.checkErr = errors.New("upload directory is read-only")
	if err := service.Health(context.Background()); !errors.Is(err, ErrFileStorageUnavailable) {
		t.Fatalf("Health() storage error = %v, want ErrFileStorageUnavailable", err)
	}
}

func (*repositoryFake) PendingFileDeletions(context.Context) ([]domain.FileDeletion, error) {
	return nil, nil
}
func (*repositoryFake) FinishFileDeletion(context.Context, string) error { return nil }

func TestMeetingOperationsRejectInvalidIDBeforeRepositoryAccess(t *testing.T) {
	service := NewService(nil, nil, nil, nil)
	for _, id := range []string{"", "MEETING_ID=891ded82-653b-4136-bfc0-55859c2d65ba", "invalid", "891ded82-653b-4136-bfc0-55859c2d65bz"} {
		operations := map[string]func() error{
			"status":     func() error { _, err := service.Status(context.Background(), "alice", id); return err },
			"get":        func() error { _, err := service.Transcript(context.Background(), "alice", id); return err },
			"summary":    func() error { _, err := service.Summary(context.Background(), "alice", id); return err },
			"history":    func() error { _, err := service.History(context.Background(), "alice", id); return err },
			"retry":      func() error { return service.Retry(context.Background(), "alice", id) },
			"delete":     func() error { return service.Delete(context.Background(), "alice", id) },
			"share":      func() error { return service.Share(context.Background(), "alice", id, "bob") },
			"unshare":    func() error { return service.Unshare(context.Background(), "alice", id, "bob") },
			"ask":        func() error { _, err := service.Ask(context.Background(), "alice", id, "question"); return err },
			"qa-history": func() error { _, err := service.QuestionHistory(context.Background(), "alice", id); return err },
		}
		for name, operation := range operations {
			t.Run(name+"/"+id, func(t *testing.T) {
				if err := operation(); !errors.Is(err, ErrInvalidMeetingID) {
					t.Fatalf("error=%v, want invalid ID", err)
				}
			})
		}
	}
	for _, id := range []string{"891ded82-653b-4136-bfc0-55859c2d65ba", "891DED82-653B-4136-BFC0-55859C2D65BA"} {
		if err := validateMeetingID(id); err != nil {
			t.Fatalf("valid ID rejected: %v", err)
		}
	}
}
