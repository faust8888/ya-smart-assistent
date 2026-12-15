# Демонстрация ассистента с аудиозаписью

Команды ниже рассчитаны на macOS с `zsh`, Go 1.23+, Docker и доступом к GigaChat API. Перейдите из корня репозитория в каталог `smart-assistent`. Для проверки используйте короткую запись `.m4a`, `.mp3` или `.wav` до 25 МиБ.

## 1. Запустите PostgreSQL с pgvector

При первом запуске создайте контейнер:

```sh
docker run --name smart-assistent-demo-db \
  -e POSTGRES_PASSWORD=postgres \
  -e POSTGRES_DB=smart_assistent \
  -p 127.0.0.1:55432:5432 \
  -d pgvector/pgvector:pg16
```

При следующих запусках используйте `docker start smart-assistent-demo-db`. Проверьте готовность БД командой `docker exec smart-assistent-demo-db pg_isready -U postgres -d smart_assistent`.

## 2. Подготовьте файл настроек

Можно использовать YAML через `cp config.example.yaml config.yaml`. В нём задайте `speech_provider: gigachat`, `llm_provider: gigachat`, `embedding_provider: gigachat`, `gigachat_credentials` и абсолютный путь `gigachat_ca_file`. Затем запускайте команды из этой инструкции в обоих терминалах из каталога приложения. YAML читается автоматически. Загрузка `.env` нужна при выборе env-способа ниже или для передачи секретов. При совместном использовании env имеет приоритет.

Один раз скопируйте шаблон в локальный `.env`:

```sh
cd smart-assistent
cp example.env .env
chmod 600 .env
open -e .env
```

В `.env` замените `REPLACE_WITH_AUTHORIZATION_KEY_WITHOUT_BASIC_PREFIX` на ключ авторизации проекта GigaChat без префикса `Basic`. При необходимости поменяйте пароль и порт БД, `GIGACHAT_SCOPE` и путь к PEM-файлу. `LLM_PROVIDER` выбирает модель для выжимок и ответов, а `EMBEDDING_PROVIDER` и `EMBEDDING_MODEL` отдельно настраивают поиск по смыслу. `.env` исключён из Git. Не вставляйте ключ в команды терминала и не публикуйте содержимое `.env`.

Откройте два терминала. В **каждом** из каталога `smart-assistent` загрузите настройки:

```sh
set -a
source ./.env
set +a
test -r "$GIGACHAT_CA_FILE" && echo 'Сертификат доступен'
```

Во втором терминале проверьте локальные зависимости:

```sh
go run ./cmd/smart-assistent health
go run ./cmd/smart-assistent --user-id alice start
```

`health` проверяет БД и каталог загрузок. Вызов GigaChat произойдёт при обработке файла.

## 3. Запустите worker и загрузите аудио

В **первом** терминале запустите один worker на переднем плане:

```sh
go run ./cmd/smart-assistent worker
```

Оставьте его работающим. Во **втором** терминале загрузите файл:

```sh
go run ./cmd/smart-assistent --user-id alice load "$HOME/Downloads/1.m4a"
```

Команда выведет ID новой встречи и статус `created`. Сохраните только UUID из строки `Встреча создана`, без `MEETING_ID=`:

```sh
read 'MEETING_ID?Вставьте UUID встречи: '
go run ./cmd/smart-assistent --user-id alice status "$MEETING_ID"
```

Повторяйте `status`, пока не появится `completed`. В первом терминале должны пройти события `processing`, `transcribed`, `summarized` и `completed`. Если обработка завершилась ошибкой, причина будет в `status` и `history`:

```sh
go run ./cmd/smart-assistent --user-id alice history "$MEETING_ID"
```

## 4. Покажите результаты и вопросы по встрече

Все следующие команды выполняйте во втором терминале с загруженным `.env` и `--user-id alice`:

```sh
go run ./cmd/smart-assistent --user-id alice list
go run ./cmd/smart-assistent --user-id alice get "$MEETING_ID"
go run ./cmd/smart-assistent --user-id alice summary "$MEETING_ID"
go run ./cmd/smart-assistent --user-id alice find "слово из транскрипции"
go run ./cmd/smart-assistent --user-id alice ask "$MEETING_ID" "О чём договорились на встрече?"
go run ./cmd/smart-assistent --user-id alice qa-history "$MEETING_ID"
go run ./cmd/smart-assistent --user-id alice chat "Какие решения приняли на встречах?"
```

`get` показывает расшифровку, `summary` — выжимку, `find` — совпадения по ключевым словам. `ask` ищет подходящие фрагменты этой встречи через GigaChat Embeddings и pgvector. `chat` ищет по доступным завершённым встречам. Для `find` подставьте слово, которое действительно есть в расшифровке.

## Если обработка завершилась ошибкой

Исправьте причину из `status` или `history`, затем поставьте **ту же встречу** в очередь. Worker должен продолжать работать:

```sh
go run ./cmd/smart-assistent --user-id alice retry "$MEETING_ID"
go run ./cmd/smart-assistent --user-id alice status "$MEETING_ID"
```

При ошибке `x509` проверьте путь `GIGACHAT_CA_FILE` в `.env`. При ошибке модели проверьте `GIGACHAT_MODEL`. После редактирования `.env` повторно выполните `set -a; source ./.env; set +a` в каждом терминале и перезапустите worker. Если `retry` сообщает, что встреча недоступна, проверьте совпадение `DATABASE_URL` и `--user-id` с командами загрузки. Чтобы найти параллельные worker, выполните `pgrep -fl 'smart-assistent.*worker'`.

## Завершение

Остановите worker клавишами `Ctrl+C` в первом терминале. Данные встреч останутся в PostgreSQL. Чтобы остановить демонстрационную БД, выполните `docker stop smart-assistent-demo-db`.
