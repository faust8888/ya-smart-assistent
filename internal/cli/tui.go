package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

type tuiLine struct {
	value string
	err   error
}

type tuiInput struct {
	reader io.Reader
	lines  chan tuiLine
	once   sync.Once
}

func newTUIInput(ctx context.Context, reader io.Reader) *tuiInput {
	input := &tuiInput{reader: reader, lines: make(chan tuiLine)}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), 2<<20)
	go func() {
		defer close(input.lines)
		for scanner.Scan() {
			select {
			case input.lines <- tuiLine{value: scanner.Text()}:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			select {
			case input.lines <- tuiLine{err: err}:
			case <-ctx.Done():
			}
		}
	}()
	return input
}

func (input *tuiInput) close() {
	input.once.Do(func() {
		if closer, ok := input.reader.(io.Closer); ok {
			_ = closer.Close()
		}
	})
}

func (input *tuiInput) read(ctx context.Context, writer io.Writer, prompt string) (string, error) {
	if _, err := fmt.Fprint(writer, prompt); err != nil {
		return "", err
	}
	select {
	case <-ctx.Done():
		input.close()
		return "", ctx.Err()
	case line, ok := <-input.lines:
		if !ok {
			return "", io.EOF
		}
		if line.err != nil {
			return "", fmt.Errorf("чтение ввода TUI: %w", line.err)
		}
		return strings.TrimSpace(line.value), nil
	}
}

func (r Runner) RunTUI(ctx context.Context, userID string) error {
	input := r.In
	if input == nil {
		input = strings.NewReader("")
	}
	reader := newTUIInput(ctx, input)
	defer reader.close()
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		if _, err := fmt.Fprint(r.Out, `
Умный помощник — меню
  1. Список встреч
  2. Статус встречи
  3. Транскрипция встречи
  4. Поиск по встречам
  5. Вопрос по встрече
  6. История вопросов
  7. Загрузить файл встречи
  0. Выход
`); err != nil {
			return err
		}
		choice, err := reader.read(ctx, r.Out, "Выберите действие: ")
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if choice == "0" {
			return nil
		}
		if err := r.runTUIAction(ctx, userID, choice, reader); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if _, writeErr := fmt.Fprintf(r.Out, "Ошибка: %s\n", UserFacingError(err)); writeErr != nil {
				return writeErr
			}
		}
	}
}

func (r Runner) runTUIAction(ctx context.Context, userID, choice string, input *tuiInput) error {
	switch choice {
	case "1":
		meetings, err := r.Service.List(ctx, userID)
		if err != nil {
			return err
		}
		return printMeetings(r.Out, meetings)
	case "2":
		meetingID, err := input.read(ctx, r.Out, "ID встречи: ")
		if err != nil {
			return err
		}
		meeting, err := r.Service.Status(ctx, userID, meetingID)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(r.Out, "Встреча: %s\nСоздана: %s\nСтатус: %s\nСтатус изменён: %s\nОшибка: %s\n",
			meeting.ID, meeting.CreatedAt.Format(time.RFC3339), meeting.Status, meeting.StatusUpdatedAt.Format(time.RFC3339), meeting.Error)
		if err == nil && meeting.ChunksTotal > 0 {
			_, err = fmt.Fprintf(r.Out, "Распознано фрагментов: %d из %d (длительность %s)\n", meeting.ChunksDone, meeting.ChunksTotal, time.Duration(meeting.DurationMS)*time.Millisecond)
		}
		return err
	case "3":
		meetingID, err := input.read(ctx, r.Out, "ID встречи: ")
		if err != nil {
			return err
		}
		transcript, err := r.Service.Transcript(ctx, userID, meetingID)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(r.Out, transcript)
		return err
	case "4":
		query, err := input.read(ctx, r.Out, "Ключевое слово или фраза: ")
		if err != nil {
			return err
		}
		meetings, err := r.Service.Find(ctx, userID, query)
		if err != nil {
			return err
		}
		return printMeetings(r.Out, meetings)
	case "5":
		meetingID, err := input.read(ctx, r.Out, "ID встречи: ")
		if err != nil {
			return err
		}
		question, err := input.read(ctx, r.Out, "Вопрос: ")
		if err != nil {
			return err
		}
		answer, err := r.Service.Ask(ctx, userID, meetingID, question)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(r.Out, answer)
		return err
	case "6":
		meetingID, err := input.read(ctx, r.Out, "ID встречи: ")
		if err != nil {
			return err
		}
		history, err := r.Service.QuestionHistory(ctx, userID, meetingID)
		if err != nil {
			return err
		}
		if len(history) == 0 {
			_, err := fmt.Fprintln(r.Out, "История вопросов пока пуста.")
			return err
		}
		for _, item := range history {
			if _, err := fmt.Fprintf(r.Out, "[%s]\nВопрос: %s\nОтвет: %s\n\n", item.CreatedAt.Format(time.RFC3339), item.Question, item.Answer); err != nil {
				return err
			}
		}
		return nil
	case "7":
		path, err := input.read(ctx, r.Out, "Путь к файлу: ")
		if err != nil {
			return err
		}
		meeting, err := r.Service.Load(ctx, userID, path)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(r.Out, "Встреча создана: %s (статус %s). Worker обработает её в фоне.\n", meeting.ID, meeting.Status)
		return err
	default:
		return fmt.Errorf("неизвестный пункт меню %q", choice)
	}
}
