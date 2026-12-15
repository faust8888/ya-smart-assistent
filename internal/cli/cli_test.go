package cli

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"smart-assistent/internal/app"
)

func TestRunRejectsUnknownCommand(t *testing.T) {
	runner := Runner{Out: io.Discard, Err: io.Discard}
	err := runner.Run(context.Background(), []string{"unknown"})
	if err == nil || !strings.Contains(err.Error(), "неизвестная команда") {
		t.Fatalf("Run() error = %v, want unknown command", err)
	}
}

func TestRunValidatesCommandArgumentsBeforeUsingService(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "list rejects extra argument", args: []string{"list", "extra"}},
		{name: "status requires meeting ID", args: []string{"status"}},
		{name: "load requires file path", args: []string{"load"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			runner := Runner{Out: io.Discard, Err: io.Discard}
			if err := runner.Run(context.Background(), test.args); err == nil {
				t.Fatalf("Run(%v) succeeded, want argument validation error", test.args)
			}
		})
	}
}

func TestUserFacingErrorMapsUnauthorizedMeeting(t *testing.T) {
	if got, want := UserFacingError(app.ErrNotFound), "Встреча не найдена или недоступна текущему пользователю."; got != want {
		t.Fatalf("UserFacingError() = %q, want %q", got, want)
	}
}

type blockingInput struct {
	started chan struct{}
	closed  chan struct{}
	once    sync.Once
}

func (input *blockingInput) Read([]byte) (int, error) {
	input.once.Do(func() { close(input.started) })
	<-input.closed
	return 0, errors.New("input closed")
}

func (input *blockingInput) Close() error {
	select {
	case <-input.closed:
	default:
		close(input.closed)
	}
	return nil
}

func TestRunTUIStopsReadingWhenContextIsCanceled(t *testing.T) {
	input := &blockingInput{started: make(chan struct{}), closed: make(chan struct{})}
	runner := Runner{In: input, Out: io.Discard}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- runner.RunTUI(ctx, "user-1") }()

	select {
	case <-input.started:
	case <-time.After(time.Second):
		t.Fatal("TUI did not begin reading input")
	}
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("RunTUI() error = %v, want graceful cancellation", err)
		}
	case <-time.After(time.Second):
		t.Fatal("RunTUI() did not stop after cancellation")
	}
}

func TestMeetingIDErrorIsReadableInCLIAndTUI(t *testing.T) {
	const want = "Некорректный ID встречи. Укажите UUID из команды list или load."
	runner := Runner{Service: app.NewService(nil, nil, nil, nil), Out: io.Discard, Err: io.Discard}
	err := runner.Run(context.Background(), []string{"status", "not-a-uuid"})
	if !errors.Is(err, app.ErrInvalidMeetingID) || UserFacingError(err) != want {
		t.Fatalf("unexpected CLI error: %v", err)
	}
	var output strings.Builder
	runner.Out = &output
	runner.In = strings.NewReader("2\nnot-a-uuid\n0\n")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := runner.RunTUI(ctx, "alice"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), want) {
		t.Fatalf("missing readable TUI error: %s", output.String())
	}
}
