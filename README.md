# EHO Center

Локальное приложение для массовых рассылок в MAX. Код и Go-модуль находятся в каталоге `eho-center/`; команды сборки и запуска выполняются из него.

## Требования

- Go версии из `go.mod` (сейчас `1.27`).
- C-компилятор для CGO: SQLCipher собирается из C-исходников. На Windows подойдёт w64devkit или MinGW, на Linux — `gcc`/`build-essential`.
- Docker — для сборки и запуска контейнера.
- `sqlcipher` CLI — только на машине, где выполняются бэкапы.
- Node.js 22+ — для проверок фронтенда.

## Сборка и запуск

Из корня репозитория перейдите в каталог `eho-center` и соберите бинарник:

```powershell
Set-Location '.\eho-center'
go build -trimpath -o eho-center.exe .
.\eho-center.exe
```

Перед запуском скопируйте `.env.example` в `.env` рядом с бинарником или в корень репозитория и заполните значения:

```powershell
Copy-Item .env.example .env
notepad .env
```

Приложение ищет `.env` в текущем каталоге, затем в родительском. Переменные окружения имеют приоритет над файлом. Значения `CHANGE_ME` считаются незаполненными: с ними приложение не запустится.

Не используйте реальные или ранее использовавшиеся токены MAX до их перевыпуска. Файл `.env` не коммитится.

Запуск без отдельного шага сборки:

```powershell
go run .
```

## Переменные окружения

Шаблон находится в `.env.example`.

| Переменная | Обязательна | Значение по умолчанию | Назначение |
|---|---|---|---|
| `MAX_BOT_TOKEN` | да | — | Токен бота MAX |
| `DB_PASSWORD` | да | — | Пароль шифрования SQLCipher; он же ключ восстановления бэкапа |
| `DB_PATH` | нет | `db/eho.db` | Путь к файлу базы данных |
| `LISTEN_ADDR` | нет | `127.0.0.1:3000` | Адрес и порт HTTP-сервера |
| `SESSION_TTL` | нет | `168h` | Время жизни сессии |
| `COOKIE_SECURE` | нет | `false` | Cookie только по HTTPS; включайте за TLS-прокси |
| `TRUSTED_PROXIES` | нет | пусто | IP/CIDR reverse proxy, которым доверяем `X-Forwarded-*`; пусто — forwarded-заголовкам не верим |
| `ALLOWED_ORIGINS` | нет | пусто | Разрешённые Origin через запятую, например `https://eho.example.ru`; задавайте, если внешний host отличается от Host приложения |
| `HISTORY_RETENTION_DAYS` | нет | `14` | Сколько дней хранить историю сообщений; очистка выполняется на старте и раз в час |
| `SCHEDULER_INTERVAL` | нет | `30s` | Период проверки отложенных рассылок |
| `SEND_CONCURRENCY` | нет | `3` | Число фоновых воркеров рассылки, 1–10 |
| `MAX_RPS` | нет | `20` | Средняя скорость запросов к MAX, 1–30; значение выше 30 запрещено |
| `MAX_RPS_BURST` | нет | `3` | Сколько запросов разрешено выполнить сразу, 1–10 |
| `MAX_UPLOAD_MB` | нет | `250` | Максимальный размер загружаемого файла |
| `MAX_RECIPIENTS` | нет | `5000` | Максимум уникальных получателей в одной рассылке |
| `MAX_TEXT_RUNES` | нет | `4000` | Максимум символов (рун) в тексте сообщения |
| `UPLOAD_ALLOWED_HOSTS` | нет | `max.ru,*.max.ru` | Хосты загрузки из ответа MAX; точные имена и маска `*.domain` |
| `ADMIN_USERNAME` | нет | `admin` | Имя первого администратора; действует только при создании первого администратора в пустой БД |
| `ADMIN_PASSWORD` | нет | генерируется | Пароль первого администратора; минимум 8 символов, максимум 72 байта; действует только при создании первого администратора в пустой БД |
| `HEALTH_DETAIL_TOKEN` | нет | пусто | Токен заголовка `X-Health-Detail-Token` для подробного `/healthz` и `/readyz`; пусто — подробности только с loopback без прокси-заголовков |

Если `ADMIN_PASSWORD` не задан или равен `CHANGE_ME`, при первом запуске создаётся случайный пароль. Он записывается в файл `.admin-bootstrap-password` в каталоге `DB_PATH` (в Compose — `/app/db`, права `0600`; путь можно переопределить `BOOTSTRAP_PASSWORD_FILE`), а учётная запись получает признак обязательной смены пароля. Файл лежит в томе с БД и переживает перезапуск; после успешной смены пароля он удаляется автоматически, в лог пишется `bootstrap password file removed`, а при создании — WARN с путём, но без самого пароля. Пароль `admin/admin` по умолчанию не создаётся.

`ADMIN_USERNAME` и `ADMIN_PASSWORD` действуют **только при создании первого администратора в пустой БД**. Если пользователи уже есть, значения из `.env` игнорируются, а в лог пишется INFO `ADMIN_PASSWORD игнорируется: администратор уже создан` (без значения пароля). Дальше пароль меняется в интерфейсе или командой `docker compose run --rm eho-center -reset-admin-password [-user NAME]`. После первого входа рекомендуется оставить `ADMIN_PASSWORD` пустым (или `CHANGE_ME`), чтобы `.env` не вводил в заблуждение.

## Рассылка и надёжность

Вложения для отправки, планирования и редактирования выбираются по SHA-256 или по ID строки вложения в истории. Имя, размер и тип берутся из БД. Локальный кеш соответствия SHA-256 → токен MAX живёт 7 дней; планировать рассылку с вложениями можно не более чем на 6 дней вперёд. [Документация MAX](https://dev.max.ru/docs-api/methods/POST/uploads) сообщает, что отправленные файлы хранятся до удаления из чата или канала, но не задаёт срок жизни токена до отправки.

Обе копии используют общий конвейер доставки:

- `POST /api/send-message` сохраняет рассылку и список получателей в зашифрованную БД и сразу возвращает `{ "success": true, "id": <id>, "count": <число> }`. Отправку выполняет фоновый пул воркеров размером `SEND_CONCURRENCY`.
- `POST /api/schedule-message` проверяет локальные дату и время, сохраняет их в UTC (`RFC3339`), а планировщик ставит рассылку в очередь при наступлении срока. Планировщик работает с периодом `SCHEDULER_INTERVAL`, восстанавливает задания, зависшие в `sending`/`running`, и сам сообщения не отправляет.
- `POST /api/broadcast/cancel` останавливает активную рассылку, `POST /api/broadcast/retry` повторяет только неуспешные адреса, `POST /api/broadcast/status` возвращает состояние и результаты по чатам. Все три принимают `{ "id": <id> }` и проверяют владельца.
- Прогресс передаётся через `/api/events` (SSE) с полями `id`, `current`, `total`, `failed`, `status`. В интерфейсе доступны кнопки «Отменить» и «Повторить ошибки».
- Запросы к MAX идут через единый клиент `internal/maxapi`: таймауты, повторы с экспоненциальной задержкой и джиттером, поддержка `Retry-After`, отмена через `context.Context`. `GET`/`PUT`/`DELETE` повторяются на `429/500/502/503/504`; `POST` (включая `/messages`) — только на `429` и на сетевые ошибки до отправки тела, чтобы не создать дубль сообщения.
- Загруженные файлы потоково пишутся во временный файл, хешируются SHA-256, дедуплицируются по `temp_storage.hash`, проверяются по лимитам и сигнатурам, затем отправляются в MAX. Временные файлы старше 7 дней удаляются. В ответе на загрузку возвращается `hash`, который клиент передаёт в `hashes` при создании рассылки. Адрес загрузки из ответа MAX допускается только для хоста API или HTTPS-хоста из `UPLOAD_ALLOWED_HOSTS` (по умолчанию `max.ru` и `*.max.ru`); токен бота по умолчанию уходит только на точный `host:port` базового URL. Если MAX потребует токен на другом хосте загрузки, его нужно явно разрешить опцией `maxapi.WithUploadAuthHosts("cdn.max.ru")` — по умолчанию список пуст.
- Все запросы к MAX проходят через общий ограничитель `MAX_RPS` с запасом `MAX_RPS_BURST`. MAX допускает не больше 30 запросов в секунду; по умолчанию выбрано 20, чтобы оставить запас на повторы после `429`, загрузку вложений и редактирование истории. При `429` клиент учитывает `Retry-After` (но не больше 30 секунд) или экспоненциальную паузу и сдвигает общий лимит, поэтому ни один запрос не стартует раньше разрешённого времени. Пауза между сообщениями одной рассылки задаётся в настройках интерфейса, по умолчанию 250 мс; значение `0` означает «без паузы, только общий лимит». Приблизительное время одной рассылки: `получатели / min(MAX_RPS, 1000 / пауза)` секунд, где пауза указана в миллисекундах.
- Перед постановкой рассылки в очередь проверяются `MAX_RECIPIENTS` (число уникальных чатов после дедупликации) и `MAX_TEXT_RUNES`. Лимит текста считается в рунах Unicode через `utf8.RuneCountInString`, а не в байтах: кириллица, эмодзи и составные символы не «съедают» лимит в четыре раза быстрее. Например, строка из 4000 символов «я» проходит, а 4001 — отклоняется, хотя в UTF-8 она занимает 8002 байта.

HTTP-сервер использует таймауты чтения заголовков, чтения, записи и простоя, а также корректно завершается по `SIGINT`/`SIGTERM`: сначала закрывается listener, затем очередь рассылки и база данных. Время отложенных рассылок хранится в UTC и отображается в браузере в локальном времени.

## База данных и бэкапы

База хранится по пути `DB_PATH` (по умолчанию `db/eho.db`). Git игнорирует `db/` и `*.db`. Для согласованного шифрованного снимка используйте `scripts/backup.sh` — в том числе на работающем сервисе. Не копируйте файл живой базы напрямую. Пароль SQLCipher храните отдельно в менеджере секретов: без него бэкап не восстановить.

### Пароль БД

Приложение обрезает пробелы по краям `DB_PASSWORD` при чтении конфигурации. Используйте пробелы только внутри пароля; в `.env` заключайте значение с внутренними пробелами в кавычки.

- `DB_PASSWORD` — ключ шифрования SQLCipher, а не обычный пароль входа. После создания базы смена `DB_PASSWORD` делает её недоступной: при старте приложение сообщает «Не удалось расшифровать БД: вероятно, изменился DB_PASSWORD. Файл БД не повреждён. Верните прежнее значение. Ничего не пересоздавайте» и завершается с кодом `78` (`EX_CONFIG`). Файл при этом не изменяется, новая база не создаётся. В Docker с `restart: unless-stopped` контейнер перезапускается с растущей паузой; причину смотрите в `docker compose logs --tail=20`, а после возврата пароля выполните `docker compose up -d`.
- Смена ключа «на месте» (`-rekey`) **не поддерживается**: приложение не перешифровывает базу. При необходимости используйте `PRAGMA rekey` вручную на остановленном сервисе. В образе нет `sqlcipher` CLI, поэтому возьмите временный контейнер с ним и передайте пароли через stdin, а не в аргументах командной строки:

  ```bash
  docker compose stop
  printf "PRAGMA key = '%s';\nPRAGMA rekey = '%s';\n" "$OLD_DB_PASSWORD" "$NEW_DB_PASSWORD" |
    docker run --rm -i -v eho-db:/data alpine:3.22 \
      sh -c 'apk add --no-cache sqlcipher >/dev/null && sqlcipher /data/eho.db'
  docker compose up -d --wait
  ```

  После смены обновите `DB_PASSWORD` в `.env` и проверьте вход. Это ручной сценарий вне поддержки: сначала сделайте проверенный бэкап (`scripts/backup.sh`) и убедитесь, что пароль не содержит переводов строк и одиночных кавычек.
- Храните `DB_PASSWORD` в менеджере паролей отдельно от бэкапов: бэкап без пароля бесполезен, а пароль рядом с бэкапом сводит шифрование на нет.
- Корневой `.env` и `eho-center/.env` не должны расходиться. Compose читает корневой файл, а `eho-center.exe` — файл в своём каталоге (или родительский). Один и тот же `DB_PASSWORD` должен быть в обоих местах, иначе один из запусков не откроет базу. Не создавайте расхождений при смене пароля и не храните в этих файлах разные значения «на всякий случай».

### Миграции, WAL и пул соединений

- Миграция `0009_attachment_ids.sql` добавляет устойчивый `attachments.id`, сохраняя существующие записи и индексы. Формы редактирования передают ID сохраняемых вложений; новые файлы разрешаются по hash.

- Схема хранится в `migrations/*.sql` и встраивается в бинарник. При старте каждый файл применяется в отдельной транзакции и записывается в `schema_migrations(version, applied_at)`; уже применённые файлы пропускаются. `0001_init.sql` — базовая схема, `0002_alter_legacy_columns.sql` добавляет `scheduled_messages.user_id` и другие колонки через `ALTER TABLE`, последующие миграции добавляют индексы, заполняют данные и ослабляют проверку `chats.id`.
- Соединение использует `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout=5000` и `foreign_keys=ON`. Пул намеренно ограничен одним соединением: SQLCipher, планировщик и очередь рассылки рассчитывают на одного писателя и не конкурируют за блокировки. Это описано в `database.Open`; увеличивать пул до 2–4 стоит только после нагрузочного тестирования чтения.
- WAL создаёт рядом с базой файлы `*.db-wal` и `*.db-shm`; оба игнорируются git. `scripts/backup.sh` использует `VACUUM INTO`, поэтому зафиксированные страницы WAL попадают в единый согласованный файл и отдельное копирование WAL не требуется.
- `chats.id` проверяется в Go функцией `database.NormalizeChatID`: 1–64 символа, без пробелов и управляющих символов. Ограничение `CHECK` в базе контролирует только длину.

### Пагинация, импорт и экспорт

- `GET /db/get_messages?limit=&offset=&date_from=&date_to=` возвращает `{ messages, total, limit, offset }`; даты в формате `YYYY-MM-DD`. `limit` по умолчанию 50, максимум 500. Интерфейс загружает по 50 записей и добавляет страницы кнопкой «Показать ещё».
- `GET /db/get_search?limit=&offset=&chatid=&address=&street=&house=&uk=` возвращает `{ chats, total, limit, offset }`. По умолчанию 1000 строк, максимум 5000, чтобы работал выбор всех чатов.
- Импорт Excel сначала проверяет весь лист: номера строк и сообщения об ошибках возвращаются в `errors`, дубликаты ID внутри файла обнаруживаются, содержимое строк не логируется. Запись выполняется upsert-ом в одной транзакции и возвращает количества `added` и `updated`.
- Экспорт Excel требует `table=chats` или `table=messages`; другое значение возвращает HTTP 400. Лист сообщений содержит `unic_id`, текст, дату и компактный список вложений.

## Тесты и CI

- Модульные и интеграционные тесты используют `testify`. Тесты с БД (`auth`, `database_module`, `handlers`, `internal/queue`) создают шифрованную базу SQLCipher в `t.TempDir()` и требуют `CGO_ENABLED=1` и C-компилятор; они не трогают `DB_PATH` и существующие `.db`-файлы. Остальные наборы и тесты клиента MAX работают и при `CGO_ENABLED=0`.
- Тесты `internal/maxapi` и `internal/queue` работают через `httptest.Server` и покрывают успех, повтор при `429`, ошибку `500`, таймаут, частичный сбой, повтор, отмену и восстановление зависших заданий.
- `golangci-lint` использует `.golangci.yml` в корне: кроме `go vet` включены `staticcheck`, `errcheck`, `bodyclose`, `rowserrcheck`, `sqlclosecheck`, `nilerr`, `errorlint`, `misspell` и `unused`; все они обязательны для `eho-center`.
- Локально проверки запускаются так же, как в CI. Команды выполняются из каталога модуля:

  ```powershell
  gofmt -l .          # должно быть пусто
  go vet ./...
  go build ./...
  go test ./...
  go test -race ./...
  golangci-lint run --config=../.golangci.yml
  ```

- Проверка фронтенда выполняется из корня репозитория:

  ```powershell
  node scripts/check-static.mjs eho-center/static/script.js
  ```

- GitHub Actions (`.github/workflows/ci.yml`) запускает `gofmt`, `go vet`, `go build`, `go test -race` с профилем покрытия и `golangci-lint`, собирает Docker-образ, стартует контейнер и опрашивает `/healthz`, проверяет CLI-сброс пароля через `ENTRYPOINT` и отсутствие базы, а также проверяет фронтенд через `node --check` и `scripts/check-static.mjs`. Job `govulncheck` блокирует CI при найденных уязвимостях. Дополнительно CI падает, если `go mod tidy` меняет `go.mod`/`go.sum`, если тесты без CGO перестали проходить, или если покрытие пакетов `handlers`, `scheduler`, `internal/maxapi`, `database_module` опускается ниже порогов-«трещоток» (51%, 63%, 75%, 47%, итог по модулю 53%). Порог равен фактическому покрытию минус 2 пункта: при росте покрытия поднимайте его тем же коммитом. Профиль покрытия сохраняется артефактом `coverage-eho-center`. Dependabot (`.github/dependabot.yml`) обновляет `gomod`, GitHub Actions и Docker-образ. Проверка фронтенда подтверждает, что `escapeHtml` нейтрализует `<img src=x onerror=alert(1)>`, а шаблоны `innerHTML` экранируют подставляемые данные.

- Действия закреплены полными SHA, рядом указан точный тег (например, `# v4.4.0`). Проверить соответствие SHA тегу можно через GitHub API:

  ```bash
  gh api repos/actions/checkout/git/ref/tags/v4.4.0 --jq '.object.sha'
  ```

  Для аннотированных тегов сверяйте `object.type` и при необходимости `object.url` (тег указывает на commit, а не на tag-объект). Без `gh` используйте `git ls-remote --tags https://github.com/actions/checkout.git v4.4.0`.

  Проверить сразу все закреплённые действия можно скриптом из корня репозитория (он читает комментарии `# vX.Y.Z` и ничего не меняет):

  ```bash
  grep -Eo 'uses: [^ ]+@[0-9a-f]{40} *# *v[0-9.]+' .github/workflows/ci.yml |
  while read -r _ ref _ tag; do
    repo="${ref%@*}"
    sha="${ref#*@}"
    remote="$(git ls-remote --tags "https://github.com/$repo.git" "refs/tags/$tag^{}" | cut -f1)"
    [ -n "$remote" ] || remote="$(git ls-remote --tags "https://github.com/$repo.git" "refs/tags/$tag" | cut -f1)"
    if [ "$remote" = "$sha" ]; then
      echo "ok   $repo $tag"
    else
      echo "FAIL $repo $tag: ci=$sha remote=${remote:-not-found}"
    fi
  done
  ```

## Health-проверки

Оба эндпоинта не требуют аутентификации. Неавторизованному клиенту отдаётся только `{"status":"ok"}` (или `unhealthy`/`not_ready` с HTTP 503): без версии и состояния базы. Подробный ответ (`version`, `database`, `ready`) отдаётся только при одном из условий:

- заголовок `X-Health-Detail-Token` совпадает с `HEALTH_DETAIL_TOKEN` (сравнение constant-time); пустой `HEALTH_DETAIL_TOKEN` выключает это условие;
- `RemoteAddr` — loopback **и** в запросе нет ни одного из заголовков `X-Forwarded-For`, `X-Forwarded-Host`, `X-Real-IP`, `Forwarded`. Это покрывает Docker HEALTHCHECK и локальную отладку, но не reverse proxy на том же хосте: прокси добавляет один из этих заголовков, и подробности не отдаются.

- `GET /healthz` — liveness. Проверяет доступность SQLCipher; доверенному клиенту возвращает `{ "status": "ok", "version": "<версия сборки>", "database": "ok" }` с HTTP 200 либо HTTP 503, если база недоступна.
- `GET /readyz` — readiness. Выполняет ту же проверку базы и в подробном ответе дополнительно сообщает флаг `ready`, который выставляется после запуска планировщика и очереди рассылки и сбрасывается при завершении.

Docker `HEALTHCHECK` и CI проверяют только HTTP-код `/healthz`, поэтому минимального ответа достаточно. Версия приложения задаётся при сборке через `--build-arg VERSION=...` или `-ldflags "-X main.version=..."`.

## Развёртывание

### Docker Compose

Compose собирает `eho-center/`, публикует порт только на loopback и хранит базу в именованном томе `eho-db` (`/app/db`).

```bash
cp .env.example .env
# Заполните MAX_BOT_TOKEN, DB_PASSWORD, ADMIN_USERNAME и COOKIE_SECURE.
sudo install -d -m 0700 -o 10001 -g 10001 backups
docker compose up -d --build
docker compose ps
curl -fsS http://127.0.0.1:3000/healthz
```

Если контейнер не поднимается или перезапускается, сначала посмотрите причину:

```bash
docker compose logs --tail=20
```

При неверном `DB_PASSWORD` в логе будет «Не удалось расшифровать БД: вероятно, изменился DB_PASSWORD…», а процесс завершится с кодом `78` (`EX_CONFIG`). Compose использует `restart: unless-stopped`, поэтому Docker перезапускает контейнер с растущей паузой (до ~1 минуты), а перед выходом приложение дополнительно ждёт 30 секунд — одинаковые сообщения не забивают лог. Причину смотрите командой `docker compose logs --tail=20`. После исправления `DB_PASSWORD` в `.env` выполните `docker compose up -d`; файл базы в томе не пересоздаётся.

На Windows каталог создаётся обычной командой:

```powershell
New-Item -ItemType Directory -Force db | Out-Null
docker compose up -d --build
```

Образ работает от непривилегированного пользователя `app` (UID/GID 10001), содержит только статически слинкованный бинарник и встроенные фронтенд и сертификаты. `.env`, базы, загрузки и локальные бинарники исключены через `.dockerignore`; секреты передаются во время выполнения через `env_file`, секреты оркестратора или переменные окружения.

Порт на хосте намеренно привязан к `127.0.0.1`. Для доступа по сети поставьте сервис за TLS reverse proxy и включите `COOKIE_SECURE=true`; не публикуйте открытый HTTP-порт на внешний интерфейс. Укажите адрес или подсеть прокси в `TRUSTED_PROXIES`: приложение сверяет `Origin` с `X-Forwarded-Host` только для запросов от доверенного прокси. Если прокси не передаёт этот заголовок или внешний Origin отличается, перечислите внешние адреса в `ALLOWED_ORIGINS`.

#### Nginx и Caddy

Передайте приложению внешний Host и схему. Пример Nginx внутри HTTPS `server`:

```nginx
location / {
    proxy_pass http://127.0.0.1:3000;
    proxy_set_header Host $host;
    proxy_set_header X-Real-IP $remote_addr;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header X-Forwarded-Host $host;
}
```

Для Caddy достаточно reverse proxy в HTTPS-сайте:

```caddy
eho.example.ru {
    reverse_proxy 127.0.0.1:3000
}
```

Узнайте фактический адрес, с которого прокси подключается к приложению (в Docker это может быть адрес шлюза сети), и внесите его в `TRUSTED_PROXIES`. Например, для локального прокси задайте `COOKIE_SECURE=true` и `TRUSTED_PROXIES=127.0.0.1,::1`; для прокси в контейнере укажите только используемый Docker CIDR. Не доверяйте всей внутренней сети без необходимости.

#### Изоляция файловой системы

Корень контейнера смонтирован только для чтения (`read_only: true`), запись разрешена только в два места:

- том `eho-db` → `/app/db` — зашифрованная база (`DB_PATH=/app/db/eho.db`) и файл bootstrap-пароля. Том наследует владельца каталога из образа (`app`, UID/GID 10001), поэтому `read_only: true` не мешает записи;
- bind-mount `${BACKUP_DIR:-./backups}` → `/backups` — только готовые файлы бэкапов; каталог должен быть доступен на запись UID 10001;
- tmpfs `/tmp` (`size=768m`, `noexec`, `nosuid`) — только временные файлы загрузки (`UploadFile` → `os.CreateTemp`). Bootstrap-пароль хранится в томе рядом с БД: `<каталог DB_PATH>/.admin-bootstrap-password`.

Экспорт Excel собирается в памяти и стримится в HTTP-ответ, поэтому временных файлов не создаёт. Дополнительно заданы `mem_limit: 1g`, `pids_limit: 256`, `cap_drop: ALL` и `no-new-privileges`.

Smoke-проверка после `docker compose up -d --build`:

```bash
docker compose ps
curl -fsS http://127.0.0.1:3000/healthz
docker inspect -f '{{.HostConfig.ReadonlyRootfs}}' "$(docker compose ps -q eho-center)"   # true
docker compose exec eho-center sh -c 'touch /app/should-fail' \
  && echo "ОШИБКА: корень доступен на запись" || echo "ok: корень только для чтения"
docker compose exec eho-center cat /app/db/.admin-bootstrap-password   # если пароль сгенерирован
docker compose logs -f
```

Ручной чек-лист:

1. Войти с bootstrap-паролем и сменить его — файл `/app/db/.admin-bootstrap-password` исчезает.
2. Загрузить файл больше 10 МБ (например, видео 25 МБ) — загрузка проходит, `df -h /tmp` в контейнере остаётся в пределах 768 МБ.
3. Отправить рассылку в тестовый чат и увидеть запись в «Истории».
4. Нажать «Экспорт в xlsx» — файл скачивается, новых файлов в контейнере не появляется.
5. Выполнить `docker compose restart` — база и настройки сохраняются.
6. В `docker compose logs` нет ошибок `read-only file system` и `no space left on device`.

```bash
docker compose logs -f
docker compose down
```

#### Сброс пароля администратора

Если bootstrap-файл потерян или пароль забыт, новый пароль можно задать из командной строки. В образе задан `ENTRYPOINT ["/app/eho-center"]`, а в `docker-compose.yml` нет переопределения `entrypoint`/`command`, поэтому достаточно передать только флаги:

```bash
docker compose run --rm eho-center -reset-admin-password
docker compose run --rm eho-center -reset-admin-password -user admin
```

Явный вариант с `--entrypoint` работает так же и не зависит от `ENTRYPOINT` образа:

```bash
docker compose run --rm --entrypoint /app/eho-center eho-center -reset-admin-password
docker compose run --rm --entrypoint /app/eho-center eho-center -reset-admin-password -user admin
```

Не указывайте путь к бинарнику ещё раз (`docker compose run ... eho-center /app/eho-center -reset-admin-password`): он попадёт в позиционные аргументы, разбор флагов остановится, а сервер запустится. Начиная с этой версии такие аргументы отклоняются с кодом 2 и сообщением «неожиданные аргументы».

Команда не запускает HTTP-сервер: открывает БД из тома, генерирует новый пароль, ставит `must_change_password=1`, удаляет все сессии выбранного пользователя и печатает пароль только в stdout. В файлы и логи ничего не пишется; при `read_only` это работает, потому что база находится в томе `eho-db`. Без `-user` выбирается первый пользователь по `id`, с `-user NAME` — по имени. Код возврата 0 при успехе и 1 при ошибке (нет БД, неверный `DB_PASSWORD`, пользователь не найден).

#### Перенос существующей базы в том

Compose больше не использует bind-mount `./db`: SQLite в режиме WAL на диске Windows (`/mnt/c`) не гарантирует блокировки и fsync, поэтому база живёт в именованном томе `eho-db`. Перенос выполняется один раз, при остановленном сервисе:

```bash
docker compose stop
sudo install -d -m 0700 -o 10001 -g 10001 backups   # только если каталога ещё нет
docker run --rm \
  -v eho-db:/target \
  -v "$PWD/db:/source:ro" \
  alpine:3.22 sh -c 'cp -a /source/. /target/ && chown -R 10001:10001 /target && find /target -maxdepth 1 -name "eho.db*" -exec chmod 600 {} +'
docker compose up -d --wait
curl -fsS http://127.0.0.1:3000/healthz
```

Проверьте вход под прежним паролем. Старый `./db` не удаляйте: это резерв, храните его минимум 30 дней (например, `mv db db.backup-$(date +%F)`), удаляйте только после этого срока.

`-v eho-db:/target` подключает том по фиксированному имени (переопределяется `EHO_DB_VOLUME`). `cp -a /source/. /target/` переносит и `.admin-bootstrap-password`; `chown` возвращает владельца `10001:10001`, а `chmod 600` не расширяет права файлов БД. Не используйте `chmod -R 777`.

Просмотр содержимого тома:

```bash
docker run --rm -v eho-db:/data alpine:3.22 ls -la /data
```

Ручное копирование `eho.db` допустимо только при остановленном контейнере: WAL-файлы должны попасть в копию вместе с базой. Для работающего сервиса используйте `scripts/backup.sh` с `BACKUP_MODE=docker` — он делает `VACUUM INTO` внутри контейнера (см. «Бэкапы»).

Восстановление из тома:

```bash
docker compose stop
docker run --rm -v eho-db:/target -v "$PWD/backups:/backup:ro" alpine:3.22 \
  sh -c 'rm -f /target/eho.db /target/eho.db-wal /target/eho.db-shm && cp -a /backup/eho-20260101T030405Z.db /target/eho.db && chown 10001:10001 /target/eho.db && chmod 600 /target/eho.db'
docker compose up -d --wait
curl -fsS http://127.0.0.1:3000/readyz
```

**Не запускайте `eho-center.exe` (Windows) и контейнер на одной и той же базе одновременно.** У них разные владельцы файлов и блокировки, а WAL не рассчитан на два хоста: используйте один экземпляр или отдельные копии БД.

Сборка образа вручную:

```bash
docker build --build-arg VERSION=1.0.0 -t eho-center:1.0.0 eho-center
```

### Docker без Docker Desktop (WSL2 на Windows)

Контейнеры в этом проекте — Linux, поэтому на Windows нужен Linux, а не именно Docker Desktop. Достаточно Docker Engine, установленного в дистрибутив WSL2 (например, Ubuntu). Проверить, что WSL2 и systemd доступны:

```powershell
wsl -l -v
wsl --version
```

Установка Docker Engine внутри Ubuntu:

```bash
sudo apt-get update
sudo apt-get install -y ca-certificates curl gnupg
sudo install -m 0755 -d /etc/apt/keyrings
curl -fsSL https://download.docker.com/linux/ubuntu/gpg | sudo gpg --dearmor -o /etc/apt/keyrings/docker.gpg
sudo chmod a+r /etc/apt/keyrings/docker.gpg
echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.gpg] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo $VERSION_CODENAME) stable" | sudo tee /etc/apt/sources.list.d/docker.list > /dev/null
sudo apt-get update
sudo apt-get install -y docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
sudo systemctl enable --now docker
sudo usermod -aG docker "$USER"
```

После `sudo usermod` один раз перезапустите WSL из PowerShell (`wsl --shutdown`) и войдите снова, чтобы группа `docker` применилась. Проверка:

```bash
docker run --rm hello-world
docker compose version
```

Запуск приложения. Команды выполняются **внутри** дистрибутива WSL: `wsl` здесь уже не нужна, это программа Windows.

```bash
cd /mnt/c/путь/к/project-chat-bot
cp .env.example .env      # если файла ещё нет
docker compose up -d --build
docker compose ps
curl -fsS http://127.0.0.1:3000/healthz
```

Порт `127.0.0.1:3000` из WSL доступен и из Windows, поэтому браузер открывается как обычно: `http://127.0.0.1:3000`. Если порт занят (например, запущен нативный `eho-center.exe`), задайте другой:

```bash
EHO_PORT=3001 docker compose up -d --build
```

Compose хранит базу в именованном томе `eho-db`, а не в каталоге репозитория: SQLite WAL на `/mnt/c` (drvfs) не гарантирует блокировки и сброс на диск. Если база осталась в `./db` или `eho-center/db`, выполните «Перенос существующей базы в том».

Том находится в файловой системе Docker (в WSL2 — ext4 внутри виртуального диска), поэтому отдельный `docker-compose.override.yml` с `/home/<пользователь>/eho-db` больше не нужен. Для второй копии задайте другой том и порт:

```bash
EHO_DB_VOLUME=eho-db-2 EHO_PORT=3001 docker compose up -d
```

Если Docker Desktop установлен, но не нужен, отключите в нём интеграцию с WSL (Settings, раздел Resources, пункт WSL integration), иначе он будет переопределять `/usr/bin/docker` и переменные окружения.

Для повседневных операций есть обёртка `scripts/docker.sh`. Она проверяет наличие демона, `.env` и compose-плагина, а после запуска опрашивает `/healthz` и `/readyz`:

```bash
scripts/docker.sh up            # собрать при необходимости и запустить
scripts/docker.sh up --build    # принудительная пересборка
scripts/docker.sh ps            # состояние контейнера
scripts/docker.sh health        # проверки /healthz и /readyz
scripts/docker.sh logs -f       # логи
scripts/docker.sh restart       # перезапуск
scripts/docker.sh stop          # остановить, контейнер сохраняется
scripts/docker.sh down          # удалить контейнер и сеть
scripts/docker.sh shell         # sh внутри контейнера
scripts/docker.sh db            # файлы в томе eho-db
```

Порт задаётся переменной `EHO_PORT` (`EHO_PORT=3001 scripts/docker.sh up`), тег образа — `EHO_VERSION`.

### systemd

Пример unit-файла — `deploy/eho-center.service`. Он запускает бинарник от пользователя `eho-center`, использует `/var/lib/eho-center` как рабочий каталог и читает секреты из `/etc/eho-center/eho-center.env`.

```bash
sudo useradd --system --home-dir /var/lib/eho-center --shell /usr/sbin/nologin eho-center
sudo install -d -m 0700 -o eho-center -g eho-center /var/lib/eho-center /etc/eho-center /opt/eho-center
go build -trimpath -o eho-center .
sudo install -m 0755 eho-center /opt/eho-center/eho-center
sudo install -m 0600 -o root -g root .env /etc/eho-center/eho-center.env
# В env-файле задайте DB_PATH=/var/lib/eho-center/db/eho.db.
sudo install -m 0644 deploy/eho-center.service /etc/systemd/system/eho-center.service
sudo systemctl daemon-reload
sudo systemctl enable --now eho-center
sudo systemctl status eho-center
curl -fsS http://127.0.0.1:3000/healthz
```

Unit включает `ProtectSystem=strict`, `ProtectHome`, `NoNewPrivileges`, приватный `/tmp` и state-каталог, доступный на запись только сервисному пользователю. Автозапуск браузера по умолчанию выключен; флаг `-open-browser` предназначен только для интерактивного использования на рабочем столе.

### Ручной запуск и остановка

Сначала соберите бинарник, затем используйте скрипты в каталоге модуля:

```bash
go build -trimpath -o eho-center .
./start.sh
./stop.sh
```

`start.sh` проверяет наличие и исполнимость бинарника, не даёт запустить вторую копию, сохраняет PID дочернего процесса в `eho-center.pid` и передаёт `SIGTERM` для корректного завершения. `stop.sh` читает PID-файл, проверяет командную строку процесса и ждёт завершения до 30 секунд. Пути можно переопределить через `EHO_BINARY` и `EHO_PIDFILE`.

## Бэкапы

`scripts/backup.sh` создаёт шифрованный снимок базы SQLCipher. Скрипт использует `VACUUM INTO`, поэтому зафиксированные страницы WAL попадают в снимок, а сервис может продолжать работу. Затем выполняются `PRAGMA integrity_check` и проверка наличия таблиц `users`, `chats`, `broadcasts`, `schema_migrations`; в host-режиме дополнительно сравнивается количество пользователей и миграций с исходной базой. В docker-режиме приложение само пишет файл `.partial`, проверяет его и переименовывает в итоговый; хост-скрипт файлы не перемещает, поэтому ему не нужен write-доступ к каталогу `BACKUP_DIR`.

Режимы (`BACKUP_MODE`):

- `docker` — `VACUUM INTO`, проверка и переименование `.partial` выполняются внутри контейнера самим приложением (`-vacuum-into`), `sqlcipher` на хосте не нужен. `BACKUP_DIR` — путь на хосте; compose монтирует его в `/backups` (`${BACKUP_DIR:-./backups}:/backups`). Каталог должен быть доступен на запись UID 10001: `sudo install -d -m 0700 -o 10001 -g 10001 backups`.
- `host` — прежний путь через `sqlcipher` CLI для systemd или локального запуска; расположение базы не меняется.
- `auto` (по умолчанию) — `docker`, если compose-сервис запущен (`docker compose ps --status running --services` содержит `eho-center`), иначе `host`. Если контейнер остановлен, укажите `BACKUP_MODE=docker` явно.

**Не храните бэкапы на диске Windows в WSL (`/mnt/c` и другие `/mnt/<буква>`).** Это drvfs: `chmod 0600` там не защищает файлы, права не применяются, а `VACUUM INTO` может завершиться ошибкой прав. Скрипт выводит предупреждение, но не останавливается. Держите каталог внутри WSL и копируйте готовые файлы на другой диск:

```bash
mkdir -p ~/eho-backups
sudo chown 10001:10001 ~/eho-backups
sudo chmod 700 ~/eho-backups
BACKUP_DIR=$HOME/eho-backups BACKUP_MODE=docker bash scripts/backup.sh
```

Полная команда выше создаёт и проверяет бэкап; переименование `.partial` делает приложение внутри контейнера. Каталог `~/eho-backups` принадлежит UID 10001 и имеет права `0700`, поэтому готовые файлы читайте и копируйте через `sudo`:

```bash
sudo ls -l ~/eho-backups
sudo cp ~/eho-backups/eho-20260101T030405Z.db /путь/для/копии/
```

`$HOME` внутри WSL — это ext4, где `0600` действительно работает; `BACKUP_DIR` из окружения перекрывает значение из `.env`.

Приоритет параметров: **переменные окружения перекрывают `.env`**; `.env` читается как данные и не исполняется. При запуске из cron или systemd помните, что `EnvironmentFile`/cron может задать другой `DB_PASSWORD`, `DB_PATH` или `BACKUP_DIR`, чем `.env`, — победят значения окружения. Проверить итоговые пути без обращения к базе: `scripts/backup.sh --print-config`.

На хосте для `host`-режима должен быть установлен `sqlcipher` CLI:

```bash
# Debian/Ubuntu
sudo apt-get install sqlcipher
# Alpine
sudo apk add sqlcipher
```

Использование:

```bash
# auto: docker при запущенном compose, иначе host
scripts/backup.sh

# Принудительно внутри контейнера (в том числе если сервис остановлен)
BACKUP_MODE=docker scripts/backup.sh

# Проверяет существующий бэкап, не изменяя исходную базу.
scripts/backup.sh --verify backups/eho-20260101T030405Z.db

# Показывает mode, DB_PATH и BACKUP_DIR, не печатает пароль.
scripts/backup.sh --print-config
```

`BACKUP_DIR` меняет каталог назначения, `BACKUP_RETENTION_DAYS` по умолчанию равен 14 дням (`0` отключает очистку), `ENV_FILE` и `APP_DIR` помогают, если база лежит вне стандартного расположения. Если `.env` находится в каталоге модуля, а не в корне репозитория, укажите его явно:

```bash
ENV_FILE=eho-center/.env scripts/backup.sh
```

Пароль `DB_PASSWORD` храните в менеджере секретов: без того же ключа бэкап не восстановить.

Восстановление для systemd: остановите сервис, замените файл базы проверенным бэкапом, исправьте владельца и запустите сервис.

```bash
sudo systemctl stop eho-center
sudo cp backups/eho-20260101T030405Z.db /var/lib/eho-center/db/eho.db
sudo chown eho-center:eho-center /var/lib/eho-center/db/eho.db
sudo systemctl start eho-center
curl -fsS http://127.0.0.1:3000/readyz
```

Восстановление для Docker-тома:

```bash
docker compose stop
docker run --rm -v eho-db:/target -v "$PWD/backups:/backup:ro" alpine:3.22 \
  sh -c 'rm -f /target/eho.db /target/eho.db-wal /target/eho.db-shm && cp -a /backup/eho-20260101T030405Z.db /target/eho.db && chown 10001:10001 /target/eho.db && chmod 600 /target/eho.db'
docker compose up -d --wait
curl -fsS http://127.0.0.1:3000/readyz
```

Не копируйте файл работающей базы во время записи — используйте снимок `VACUUM INTO`, который создаёт скрипт.

## Проверка перед релизом

Ручной чек-лист для приёмочной проверки сборки: загрузка вложений, лимиты текста и получателей, отложенная рассылка, редактирование и удаление сообщений, вход и сброс пароля, перезапуск и восстановление из бэкапа — `docs/RELEASE_CHECKLIST.md`.

CSP разрешает стили только из файлов (`style-src 'self'`). При ручной проверке откройте интерфейс и убедитесь, что в консоли браузера нет сообщений `Refused to apply inline style` на всех вкладках: отправка, история, чаты, запланированные, настройки, импорт, модальные окна и тосты.

## Роли и модель доступа

Первый аккаунт создаётся при старте. Если `ADMIN_PASSWORD` не задан или равен `CHANGE_ME`, случайный пароль записывается в `<каталог DB_PATH>/.admin-bootstrap-password` (в Compose — `/app/db`, права `0600`) и переживает перезапуск, а аккаунт помечается как требующий смены пароля. До смены пароля все аутентифицированные API, кроме `/api/change-password` и `/api/logout`, возвращают ошибку. После смены пароля файл удаляется автоматически. Если файл потерян, используйте `-reset-admin-password`. Не задавайте общий или стандартный пароль `admin/admin`.

Каждый пользователь владеет своими отложенными рассылками: чтение и удаление ограничены `user_id` владельца, проверка выполняется на уровне базы. Список чатов и история сообщений общие для всех аутентифицированных пользователей. Попытки входа ограничены по IP и имени пользователя и при превышении возвращают HTTP 429 с `Retry-After`. IP клиента берётся из `RemoteAddr`; `X-Forwarded-For` учитывается только за адресами из `TRUSTED_PROXIES` — цепочка разбирается справа налево, поэтому подделанный клиентом левый адрес не обходит лимит. Cookie сессии имеют `HttpOnly` и `SameSite=Lax`, а при `COOKIE_SECURE=true` — ещё и `Secure`. Запросы, изменяющие состояние, требуют CSRF-токен; ответы содержат ограничивающую Content Security Policy.

Встроенный фронтенд содержит Marked 18.2.0 и DOMPurify 3.4.17 в `static/vendor/`; тексты лицензий лежат рядом. Предпросмотр Markdown санитизируется перед вставкой в документ, а данные, отображаемые через `innerHTML`, экранируются.
