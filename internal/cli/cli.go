package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"smart-assistent/internal/app"
	"smart-assistent/internal/domain"
	"smart-assistent/internal/textutil"
)

type Runner struct {
	Service       *app.Service
	Worker        *app.Worker
	Concurrency   int
	DefaultUserID string
	Logger        *slog.Logger
	Out           io.Writer
	Err           io.Writer
	In            io.Reader
}

func PrintUsage(writer io.Writer) {
	fmt.Fprint(writer, `Умный помощник для конспектирования встреч

Использование:
  smart-assistent [--user-id ID] start
  smart-assistent [--user-id ID] load <path>
  smart-assistent [--user-id ID] list
  smart-assistent [--user-id ID] status <meeting-id>
  smart-assistent [--user-id ID] history <meeting-id>
  smart-assistent [--user-id ID] get <meeting-id>
  smart-assistent [--user-id ID] export <meeting-id> <path>
  smart-assistent [--user-id ID] summary <meeting-id>
  smart-assistent [--user-id ID] find <keyword or phrase>
  smart-assistent [--user-id ID] metrics
  smart-assistent [--user-id ID] chat <question>
  smart-assistent [--user-id ID] ask <meeting-id> <question>
  smart-assistent [--user-id ID] qa-history <meeting-id>
  smart-assistent [--user-id ID] tui
  smart-assistent [--user-id ID] health
  smart-assistent [--user-id ID] retry <meeting-id>
  smart-assistent [--user-id ID] llm-operations
  smart-assistent [--user-id ID] llm-retry <operation-id> --accept-possible-charge
  smart-assistent [--user-id ID] delete <meeting-id>
  smart-assistent [--user-id ID] share <meeting-id> <user-id>
  smart-assistent [--user-id ID] unshare <meeting-id> <user-id>
  smart-assistent worker

Переменные окружения:
  DATABASE_URL                 строка подключения PostgreSQL
  SMART_ASSISTANT_USER_ID      пользователь по умолчанию (local)
  WORKER_CONCURRENCY           число фоновых workers (по умолчанию 2)
  UPLOAD_DIR                   локальное хранилище файлов (по умолчанию ./data/uploads)
  MAX_UPLOAD_BYTES             максимальный размер файла (по умолчанию 2147483648)
  SPEECH_PROVIDER              gigachat, mock или openai-audio
  SPEECH_BASE_URL              базовый URL API распознавания аудио
  SPEECH_API_KEY               ключ API (необязательно для локального endpoint)
  SPEECH_MODEL                 имя модели распознавания для openai-audio
  LLM_PROVIDER                 gigachat, mock или openai-compatible
  GIGACHAT_CREDENTIALS         ключ авторизации OAuth (выбирает gigachat по умолчанию)
  GIGACHAT_SCOPE               область доступа (по умолчанию GIGACHAT_API_PERS)
  GIGACHAT_MODEL               модель генерации и обработки аудио
  EMBEDDING_PROVIDER           gigachat или none
  EMBEDDING_MODEL              модель эмбеддингов GigaChat (по умолчанию Embeddings)
  LLM_BASE_URL                 базовый URL API совместимого LLM-провайдера
  LLM_API_KEY                  ключ API (необязательно для локального endpoint)
  LLM_MODEL                    имя модели для openai-compatible
  CLIENT_TIMEOUT               таймаут клиента, например 30s или 2m (по умолчанию 2m)
  TASK_RECOVERY_AFTER          возраст зависшей задачи для возврата в очередь (по умолчанию 5m)
  PPROF_ADDR                   адрес loopback для pprof, например 127.0.0.1:6060 (необязательно)

Фоновая обработка:
  Запустите smart-assistent worker в отдельном терминале.
  Команда load копирует файл в UPLOAD_DIR до создания задачи.
  Для тестовой транскрипции используйте .txt; остальные файлы получают
  заранее подготовленный результат mock speech-клиента.
`)
}

func HelpRequested(args []string) bool {
	for _, arg := range args {
		if arg == "--help" || arg == "-h" {
			return true
		}
	}
	return false
}

func UserFacingError(err error) string {
	switch {
	case errors.Is(err, app.ErrLLMOperationUnknown):
		return "Исход LLM-запроса неизвестен. Автоматический повтор остановлен из-за риска повторной оплаты. Посмотрите llm-operations; явный повтор: llm-retry <operation-id> --accept-possible-charge."
	case errors.Is(err, app.ErrLLMOperationBusy):
		return "LLM-запрос ещё выполняется. Новый запрос не отправлен. Проверьте llm-operations позже."
	case errors.Is(err, app.ErrLLMOperationNotUnknown):
		return "Явный повтор разрешён только для LLM-операции с неизвестным исходом (unknown)."
	case errors.Is(err, app.ErrInvalidLLMOperationID):
		return "Некорректный ID LLM-операции. Скопируйте его из llm-operations."
	case errors.Is(err, app.ErrInvalidMeetingID):
		return "Некорректный ID встречи. Укажите UUID из команды list или load."
	case errors.Is(err, context.DeadlineExceeded):
		return "Время ожидания истекло. Повторите попытку позже."
	case errors.Is(err, context.Canceled):
		return "Операция отменена."
	case errors.Is(err, app.ErrNotFound):
		return "Встреча не найдена или недоступна текущему пользователю."
	case errors.Is(err, app.ErrTranscriptNotReady):
		return "Транскрипция ещё не готова. Проверьте статус встречи."
	case errors.Is(err, app.ErrSummaryNotReady):
		return "Выжимка ещё не готова. Проверьте статус встречи."
	case errors.Is(err, app.ErrNoMeetingContext):
		return "Нет завершённых встреч с материалами для ответа."
	case errors.Is(err, app.ErrNotRetryable):
		return "Повторный запуск доступен только для встреч со статусом failed."
	case errors.Is(err, app.ErrMeetingProcessing):
		return "Нельзя удалить встречу во время обработки."
	case errors.Is(err, app.ErrQuestionEmpty):
		return "Укажите текст вопроса."
	case errors.Is(err, app.ErrMeetingNotReady):
		return "Задавать вопросы можно после завершения обработки встречи."
	case errors.Is(err, app.ErrDatabaseUnavailable):
		return "База данных временно недоступна. Повторите попытку позже."
	case errors.Is(err, app.ErrFileStorageUnavailable):
		return "Каталог загрузок недоступен для записи. Проверьте UPLOAD_DIR и права доступа."
	case errors.Is(err, app.ErrShareTargetNotFound):
		return "Получатель не зарегистрирован. Попросите его сначала выполнить команду start."
	case errors.Is(err, app.ErrCannotShareWithSelf):
		return "Нельзя предоставить доступ владельцу встречи повторно."
	case errors.Is(err, app.ErrShareNotFound):
		return "Указанный пользователь не имеет доступа к этой встрече."
	default:
		return err.Error()
	}
}

func (r Runner) Run(ctx context.Context, args []string) error {
	userIDDefault := r.DefaultUserID
	if userIDDefault == "" {
		userIDDefault = os.Getenv("SMART_ASSISTANT_USER_ID")
	}
	if userIDDefault == "" {
		userIDDefault = "local"
	}

	flags := flag.NewFlagSet("smart-assistent", flag.ContinueOnError)
	flags.SetOutput(r.Err)
	userID := flags.String("user-id", userIDDefault, "идентификатор пользователя")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			PrintUsage(r.Out)
			return nil
		}
		return err
	}
	commandArgs := flags.Args()
	if len(commandArgs) == 0 {
		PrintUsage(r.Err)
		return fmt.Errorf("не указана команда")
	}
	command, arguments := commandArgs[0], commandArgs[1:]

	switch command {
	case "start":
		if err := requireArgs(command, arguments, 0); err != nil {
			return err
		}
		user, err := r.Service.Start(ctx, *userID)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(r.Out, "Пользователь готов: %s\n", user.ExternalID)
		return err

	case "load":
		if err := requireArgs(command, arguments, 1); err != nil {
			return err
		}
		if err := validateFile(arguments[0]); err != nil {
			return err
		}
		meeting, err := r.Service.Load(ctx, *userID, arguments[0])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(r.Out, "Встреча создана: %s\nСтатус: %s\nЗадача ожидает worker.\n", meeting.ID, meeting.Status)
		return err

	case "list":
		if err := requireArgs(command, arguments, 0); err != nil {
			return err
		}
		meetings, err := r.Service.List(ctx, *userID)
		if err != nil {
			return err
		}
		return printMeetings(r.Out, meetings)

	case "status":
		if err := requireArgs(command, arguments, 1); err != nil {
			return err
		}
		meeting, err := r.Service.Status(ctx, *userID, arguments[0])
		if err != nil {
			return err
		}
		fmt.Fprintf(r.Out, "Встреча: %s\nСоздана: %s\nСтатус: %s\nСтатус изменён: %s\n",
			meeting.ID,
			meeting.CreatedAt.Format(time.RFC3339),
			meeting.Status,
			meeting.StatusUpdatedAt.Format(time.RFC3339),
		)
		if meeting.ChunksTotal > 0 {
			fmt.Fprintf(r.Out, "Распознано фрагментов: %d из %d (длительность %s)\n", meeting.ChunksDone, meeting.ChunksTotal, time.Duration(meeting.DurationMS)*time.Millisecond)
		}
		if meeting.Error != "" {
			fmt.Fprintf(r.Out, "Ошибка обработки: %s\n", meeting.Error)
		}
		return nil

	case "history":
		if err := requireArgs(command, arguments, 1); err != nil {
			return err
		}
		events, err := r.Service.History(ctx, *userID, arguments[0])
		if err != nil {
			return err
		}
		for _, event := range events {
			if _, err := fmt.Fprintf(r.Out, "%s\t%s", event.CreatedAt.Format(time.RFC3339), event.Status); err != nil {
				return err
			}
			if event.Message != "" {
				if _, err := fmt.Fprintf(r.Out, "\t%s", event.Message); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintln(r.Out); err != nil {
				return err
			}
		}
		return nil

	case "get":
		if err := requireArgs(command, arguments, 1); err != nil {
			return err
		}
		transcript, err := r.Service.Transcript(ctx, *userID, arguments[0])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(r.Out, transcript)
		return err

	case "export":
		if err := requireArgs(command, arguments, 2); err != nil {
			return err
		}
		transcript, err := r.Service.Transcript(ctx, *userID, arguments[0])
		if err != nil {
			return err
		}
		if err := exportTranscript(arguments[1], transcript); err != nil {
			return err
		}
		_, err = fmt.Fprintf(r.Out, "Транскрипция сохранена: %s\n", arguments[1])
		return err

	case "summary":
		if err := requireArgs(command, arguments, 1); err != nil {
			return err
		}
		summary, err := r.Service.Summary(ctx, *userID, arguments[0])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(r.Out, summary)
		return err

	case "find":
		if len(arguments) == 0 {
			return fmt.Errorf("команда find требует ключевое слово или фразу")
		}
		meetings, err := r.Service.Find(ctx, *userID, strings.Join(arguments, " "))
		if err != nil {
			return err
		}
		return printMeetings(r.Out, meetings)

	case "metrics":
		if err := requireArgs(command, arguments, 0); err != nil {
			return err
		}
		metrics, err := r.Service.Metrics(ctx, *userID)
		if err != nil {
			return err
		}
		for _, status := range []domain.ProcessingStatus{
			domain.StatusCreated,
			domain.StatusProcessing,
			domain.StatusTranscribed,
			domain.StatusSummarized,
			domain.StatusCompleted,
			domain.StatusFailed,
		} {
			if _, err := fmt.Fprintf(r.Out, "%s\t%d\n", status, metrics.ByStatus[status]); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintf(r.Out, "processed_files\t%d\nerrors\t%d\naverage_processing_seconds\t%.2f\n",
			metrics.ProcessedFiles,
			metrics.ErrorCount,
			metrics.AverageProcessingSeconds,
		); err != nil {
			return err
		}
		return nil

	case "chat":
		if len(arguments) == 0 {
			return fmt.Errorf("команда chat требует вопрос")
		}
		answer, err := r.Service.Chat(ctx, *userID, strings.Join(arguments, " "))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(r.Out, answer)
		return err

	case "ask":
		if len(arguments) < 2 {
			return fmt.Errorf("команда ask требует идентификатор встречи и вопрос")
		}
		answer, err := r.Service.Ask(ctx, *userID, arguments[0], strings.Join(arguments[1:], " "))
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(r.Out, answer)
		return err

	case "qa-history":
		if err := requireArgs(command, arguments, 1); err != nil {
			return err
		}
		history, err := r.Service.QuestionHistory(ctx, *userID, arguments[0])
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

	case "llm-operations":
		if err := requireArgs(command, arguments, 0); err != nil {
			return err
		}
		operations, err := r.Service.LLMOperations(ctx, *userID)
		if err != nil {
			return err
		}
		if len(operations) == 0 {
			_, err := fmt.Fprintln(r.Out, "LLM-операций пока нет.")
			return err
		}
		for _, op := range operations {
			if _, err := fmt.Fprintf(r.Out, "%s\t%s\t%s\t%s\tпопыток: %d\n", op.ID, op.MeetingID, op.Stage, op.State, op.Executions); err != nil {
				return err
			}
		}
		return nil
	case "llm-retry":
		if err := requireArgs(command, arguments, 2); err != nil {
			return err
		}
		if arguments[1] != "--accept-possible-charge" {
			return fmt.Errorf("для повтора укажите --accept-possible-charge: запрос мог быть выполнен и оплачен ранее")
		}
		if err := r.Service.RetryLLMOperation(ctx, *userID, arguments[0]); err != nil {
			return err
		}
		_, err := fmt.Fprintln(r.Out, "Повтор LLM-операции разрешён с риском повторной оплаты. Для выжимки запустите worker; для вопроса повторите исходную команду ask или chat.")
		return err
	case "retry":
		if err := requireArgs(command, arguments, 1); err != nil {
			return err
		}
		if err := r.Service.Retry(ctx, *userID, arguments[0]); err != nil {
			return err
		}
		_, err := fmt.Fprintf(r.Out, "Повторная обработка запланирована: %s\n", arguments[0])
		return err

	case "delete":
		if err := requireArgs(command, arguments, 1); err != nil {
			return err
		}
		if err := r.Service.Delete(ctx, *userID, arguments[0]); err != nil {
			return err
		}
		_, err := fmt.Fprintf(r.Out, "Встреча удалена: %s\n", arguments[0])
		return err

	case "share":
		if err := requireArgs(command, arguments, 2); err != nil {
			return err
		}
		if err := r.Service.Share(ctx, *userID, arguments[0], arguments[1]); err != nil {
			return err
		}
		_, err := fmt.Fprintf(r.Out, "Доступ к встрече %s предоставлен пользователю %s.\n", arguments[0], arguments[1])
		return err

	case "unshare":
		if err := requireArgs(command, arguments, 2); err != nil {
			return err
		}
		if err := r.Service.Unshare(ctx, *userID, arguments[0], arguments[1]); err != nil {
			return err
		}
		_, err := fmt.Fprintf(r.Out, "Доступ пользователя %s к встрече %s отозван.\n", arguments[1], arguments[0])
		return err

	case "worker":
		if err := requireArgs(command, arguments, 0); err != nil {
			return err
		}
		return r.Worker.Run(ctx, r.Concurrency)

	case "tui":
		if err := requireArgs(command, arguments, 0); err != nil {
			return err
		}
		return r.RunTUI(ctx, *userID)

	case "health":
		if err := requireArgs(command, arguments, 0); err != nil {
			return err
		}
		if err := r.Service.Health(ctx); err != nil {
			return err
		}
		_, err := fmt.Fprintln(r.Out, "Состояние системы: OK\nБаза данных PostgreSQL: доступна\nКаталог загрузок: доступен для записи")
		return err

	default:
		return fmt.Errorf("неизвестная команда %q", command)
	}
}

func exportTranscript(path, transcript string) error {
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("определение пути экспорта: %w", err)
	}
	directory := filepath.Dir(absolutePath)
	name := filepath.Base(absolutePath)
	if name == "." || name == string(filepath.Separator) {
		return fmt.Errorf("путь экспорта должен указывать на файл")
	}
	temporaryFile, err := os.CreateTemp(directory, "."+name+".tmp-*")
	if err != nil {
		return fmt.Errorf("создание файла экспорта: %w", err)
	}
	temporaryPath := temporaryFile.Name()
	keepTemporary := false
	defer func() {
		if !keepTemporary {
			_ = os.Remove(temporaryPath)
		}
	}()
	if _, err := temporaryFile.WriteString(transcript); err != nil {
		_ = temporaryFile.Close()
		return fmt.Errorf("запись транскрипции: %w", err)
	}
	if err := temporaryFile.Sync(); err != nil {
		_ = temporaryFile.Close()
		return fmt.Errorf("синхронизация файла экспорта: %w", err)
	}
	if err := temporaryFile.Close(); err != nil {
		return fmt.Errorf("закрытие файла экспорта: %w", err)
	}
	if err := os.Rename(temporaryPath, absolutePath); err != nil {
		return fmt.Errorf("сохранение файла экспорта: %w", err)
	}
	keepTemporary = true
	return nil
}

func requireArgs(command string, args []string, count int) error {
	if len(args) != count {
		return fmt.Errorf("команда %s ожидает аргументов: %d; получено: %d", command, count, len(args))
	}
	return nil
}

func validateFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("файл %q недоступен: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("путь %q не является файлом", path)
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".txt", ".wav", ".mp3", ".m4a", ".ogg", ".webm", ".mp4":
		return nil
	default:
		return fmt.Errorf("формат файла %q не поддерживается (допустимы txt, wav, mp3, m4a, ogg, webm, mp4)", filepath.Ext(path))
	}
}

func printMeetings(writer io.Writer, meetings []domain.Meeting) error {
	if len(meetings) == 0 {
		_, err := fmt.Fprintln(writer, "Встречи не найдены.")
		return err
	}
	table := tabwriter.NewWriter(writer, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "ID\tСОЗДАНА\tСТАТУС\tВЫЖИМКА")
	for _, meeting := range meetings {
		summary := strings.ReplaceAll(meeting.SearchSnippet, "\n", " ")
		if summary == "" {
			summary = strings.ReplaceAll(meeting.Summary, "\n", " ")
		}
		if summary == "" {
			summary = strings.ReplaceAll(meeting.Transcript, "\n", " ")
		}
		if meeting.SearchSnippet == "" {
			summary = textutil.Truncate(summary, 90)
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", meeting.ID, meeting.CreatedAt.Format(time.RFC3339), meeting.Status, summary)
	}
	return table.Flush()
}
