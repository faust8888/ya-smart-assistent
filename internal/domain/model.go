package domain

import "time"

type ProcessingStatus string

const (
	StatusCreated     ProcessingStatus = "created"
	StatusProcessing  ProcessingStatus = "processing"
	StatusTranscribed ProcessingStatus = "transcribed"
	StatusSummarized  ProcessingStatus = "summarized"
	StatusCompleted   ProcessingStatus = "completed"
	StatusFailed      ProcessingStatus = "failed"
)

type User struct {
	ID         string
	ExternalID string
	CreatedAt  time.Time
}

type UploadedFile struct {
	Path         string
	OriginalName string
	SizeBytes    int64
}

type Meeting struct {
	ID                      string
	UserID                  string
	SourcePath              string
	OriginalName            string
	FileSizeBytes           int64
	CreatedAt               time.Time
	StatusUpdatedAt         time.Time
	Status                  ProcessingStatus
	Error                   string
	Transcript              string
	Summary                 string
	SearchSnippet           string
	ChunksDone, ChunksTotal int
	DurationMS              int64
}

type ProcessingTask struct {
	UserID     string
	Attempt    int64
	ID         string
	MeetingID  string
	SourcePath string
	// Durable checkpoints loaded when the task is claimed again.
	Transcript string
	Summary    string
	Chunks     []AudioChunk
}

type ProcessingEvent struct {
	Status    ProcessingStatus
	Message   string
	CreatedAt time.Time
}

type QuestionAnswer struct {
	Question  string
	Answer    string
	CreatedAt time.Time
}

type ProcessingMetrics struct {
	ByStatus                 map[ProcessingStatus]int64
	AverageProcessingSeconds float64
	ErrorCount               int64
	ProcessedFiles           int64
}

type FileDeletion struct {
	MeetingID  string
	SourcePath string
}
