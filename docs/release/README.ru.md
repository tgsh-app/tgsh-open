# Кандидаты в релиз tgsh-open

[English](README.md) · **Русский**

В пакеты включена SQLite. Для запуска не нужны Go и SQLite CLI. Для баз данных и временного каталога проверки используйте локальную файловую систему с блокировками и жёсткими ссылками, например NTFS в Windows. Для именованных часовых поясов IANA в Linux и macOS используются системные данные zoneinfo. Сборка для Windows включает данные IANA из Go через `timetzdata`. Для индексации текста PDF нужен `pdftotext` из Poppler в `PATH`. Импорт архива, обычный поиск и извлечение вложений работают без Poppler.

## Требования к платформам и статус проверок

В таблице приведены минимальные требования среды выполнения Go. Для подтверждения совместимости приложения с конкретной версией ОС нужно запустить на ней бинарник из пакета. [Минимальные требования Go](https://go.dev/wiki/MinimumRequirements) · [Примечания к Go 1.26](https://go.dev/doc/go1.26)

| Цель | Минимальные требования среды выполнения и пакет | Нативная проверка |
| --- | --- | --- |
| `linux-amd64` | 64-разрядный x86 с `GOAMD64=v1`, ядро Linux 3.2 или новее, статический ELF в `.tar.gz` | `ubuntu-24.04` |
| `windows-amd64` | 64-разрядный x86 с `GOAMD64=v1`, Windows 10 или новее, PE32+ `.exe` в `.zip` | `windows-2025` |
| `darwin-arm64` | Apple silicon с `GOARM64=v8.0`, macOS 12 Monterey или новее, Mach-O в `.tar.gz` | `macos-15` |
| `darwin-amd64` | Intel Mac с `GOAMD64=v1`, macOS 12 Monterey или новее, Mach-O в `.tar.gz` | `macos-15-intel` |

Сборщик проверяет формат и архитектуру исполняемых файлов на Linux. В таблице указаны среды, настроенные для проверки. Успех фиксируйте по завершённому нативному заданию с указанием коммита кандидата и SHA-256 архива. Проверки минимальной версии ОС, обычной установки, ACL сессии на Windows, а также миграции и отката базы с WAL на Linux можно выполнить отдельно по инструкциям ниже. У кандидатов для macOS нет подписи Developer ID и нотариального заверения Apple.

## Ручной запуск CI для кандидатов

Когда workflow появится в основной ветке репозитория, откройте **Actions → Release candidates → Run workflow** и выберите ветку или тег. Для запуска в форке включите в нём Actions. Workflow использует доступ к репозиторию на чтение и не требует настраивать секреты. На Linux выполняются `go test -mod=readonly ./...` и сборка всех четырёх архивов из коммита запуска с помощью `build-linux-amd64.sh`. Установка Go и загрузка модулей на раннере требуют сети. Сборщик работает офлайн с подготовленным кэшем.

Архивы и их контрольные суммы передаются между заданиями через артефакт этого запуска Actions со сроком хранения один день. Пока артефакт хранится, его могут скачать пользователи с достаточными правами доступа к запуску. Каждое нативное задание проверяет подходящий архив и выводит в журнал версию ОС, архитектуру, версию кандидата и SHA-256 архива. В артефакт входят пакеты из публичных исходников и синтетические примеры. Для smoke-теста используются изолированный профиль, временные файлы и синтетический ввод. На раннерах GitHub доступ к сети сохраняется.

Этап GitHub Releases закрыт до отдельного решения владельца репозитория.

## Локальная проверка исходного архива

Используйте установленный Go 1.26 и копию исходников кандидата. Положите рядом архив сборщика и файл `.sha256`. Та же проверка, что в CI, сверит SHA-256 архива и `SHA256SUMS` внутри пакета, сопоставит версию и платформу с данными о сборке, затем извлечёт и запустит только упакованный бинарник. Достаточно стандартной библиотеки Go.

На Linux x86-64 выполните команды из каталога исходников после сборки или переноса кандидата. В `archive` укажите фактический путь. На macOS используйте те же команды с архивом `darwin-arm64` или `darwin-amd64` под архитектуру компьютера.

```bash
set -e
revision=$(git rev-parse --verify HEAD)
archive="path to candidates/tgsh-open-commit-${revision}-linux-amd64.tar.gz"
export GO111MODULE=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0
go test ./scripts/release/...
go run ./scripts/release/verify-binary.go -archive -expected-version "commit-$revision" "$archive"
```

На Windows x86-64 выполните аналогичные команды из каталога исходников в PowerShell.

```powershell
$revision = git rev-parse --verify HEAD
$archive = "path to candidates/tgsh-open-commit-${revision}-windows-amd64.zip"
$env:GO111MODULE = 'off'
$env:GOTOOLCHAIN = 'local'
$env:GOPROXY = 'off'
$env:GOSUMDB = 'off'
$env:CGO_ENABLED = '0'
go test ./scripts/release/...
if ($LASTEXITCODE -ne 0) { throw 'Release script tests failed' }
go run ./scripts/release/verify-binary.go -archive -expected-version "commit-$revision" "$archive"
if ($LASTEXITCODE -ne 0) { throw 'Candidate verification failed' }
```

Если архив собран из тега, передайте тег в `-expected-version`. Для полного набора тестов исходников на Linux с подготовленным кэшем модулей выполните `GO111MODULE=on go test -mod=readonly ./...` с теми же офлайн-настройками Go.

## Проверка и установка на Linux

Поместите архив и файл `.sha256` в отдельный каталог. Перед распаковкой сверьте SHA-256 с контрольной суммой, полученной по доверенному каналу. Команды рассчитаны на GNU tar, gzip и coreutils в Linux.

```bash
set -e
sha256sum --check --strict tgsh-open-*-linux-amd64.tar.gz.sha256
tar -tzf tgsh-open-*-linux-amd64.tar.gz
tar -xzf tgsh-open-*-linux-amd64.tar.gz
cd tgsh-open-*-linux-amd64/
sha256sum --check --strict SHA256SUMS
install -D -m 755 tgsh-open "$HOME/.local/bin/tgsh-open"
"$HOME/.local/bin/tgsh-open" --version
```

В `PROVENANCE.txt` указаны основной публичный репозиторий исходников, точный коммит, тег при его использовании, время исходного коммита, версия Go и параметры сборки. Для сборки из форка сам форк указан в запуске Actions. Сверьте коммит с ожидаемой ревизией. Вывод `--version` совпадает с полем `version` в этом файле. `SHA256SUMS` покрывает бинарник и остальные файлы пакета за исключением самого списка сумм. В `LICENSE` находится лицензия MIT проекта. В `MODULES.tsv` записаны пути, версии и контрольные суммы модулей Go, вошедших в бинарник. В `licenses/` находятся их лицензии и уведомления, а также лицензии и уведомления Go.

## Проверка пакета для Windows или macOS

Сверьте SHA-256 архива с контрольной суммой, полученной по доверенному каналу. Выполните команды в новом каталоге с выбранным архивом и файлом его контрольной суммы. Сравните выведенную версию с `PROVENANCE.txt`.

В Windows используйте PowerShell.

```powershell
$ErrorActionPreference = 'Stop'
$archive = Get-Item -LiteralPath 'tgsh-open-v0.1.0-rc.1-windows-amd64.zip'
$expected = ((Get-Content -LiteralPath "$($archive.FullName).sha256" -Raw) -split '\s+')[0]
if ((Get-FileHash -LiteralPath $archive.FullName -Algorithm SHA256).Hash -ne $expected) {
    throw 'Archive checksum mismatch'
}
Expand-Archive -LiteralPath $archive.FullName -DestinationPath unpacked
$package = (Resolve-Path (Join-Path unpacked $archive.BaseName)).Path
Get-Content -LiteralPath (Join-Path $package 'SHA256SUMS') -Encoding UTF8 | ForEach-Object {
    if ($_ -notmatch '^([0-9a-f]{64})  \./(.+)$') { throw 'Invalid checksum entry' }
    $file = Join-Path $package $Matches[2]
    if ((Get-FileHash -LiteralPath $file -Algorithm SHA256).Hash -ne $Matches[1]) {
        throw "Package checksum mismatch for $file"
    }
}
& (Join-Path $package 'tgsh-open.exe') --version
```

Для macOS выберите архив под архитектуру компьютера.

```bash
set -e
archive=tgsh-open-v0.1.0-rc.1-darwin-arm64.tar.gz
shasum -a 256 -c "$archive.sha256"
tar -tzf "$archive"
tar -xzf "$archive"
cd "${archive%.tar.gz}"
shasum -a 256 -c SHA256SUMS
./tgsh-open --version
```

## Проверка офлайн на чистой машине

Используйте отключённое от сети окружение Linux x86-64 без Go, gotd/cli и аккаунта Telegram. Выполните команду из распакованного пакета. Для проверки нужны Bash, GNU coreutils, findutils и SQLite CLI версии 3.37 или новее с поддержкой `.dbconfig no_ckpt_on_close`. Если временный каталог смонтирован с `noexec`, задайте `TMPDIR` с разрешённым запуском программ.

```bash
./verify.sh
```

Сценарий устанавливает временную копию бинарника, запускает её с пустым `HOME` и проверяет версию и статус отсутствующей конфигурации в `doctor`. Он импортирует синтетическую выгрузку Desktop, находит сообщение 2 в канале 725, перемещает исходное вложение из каталога выгрузки и сравнивает извлечённое вложение с оригиналом побайтно. Затем он сохраняет резервную копию синтетического архива схемы v1 с зафиксированными страницами в WAL, обновляет восстановленную копию импортом примера и проверяет оба вложения. В конце сценарий восстанавливает резервную копию по новому пути и сравнивает содержимое со старым архивом. Сценарий проверяет версии схемы, целостность SQLite и внешние ключи.

## Проверка готового бинарника для разработчиков и CI

Запустите переносимую проверку из дерева исходников с локально установленным Go 1.26. Достаточно стандартной библиотеки Go. Bash, SQLite CLI, аккаунт Telegram и сеть не нужны. Используйте доверенный бинарник `tgsh-open`, который запускается на текущей ОС и архитектуре. Системный временный каталог должен быть доступен для записи и находиться на локальной файловой системе с поддержкой блокировок и жёстких ссылок.

```text
go run ./scripts/release/verify-binary.go -expected-version v0.1.0-rc.1 "path with spaces/tgsh-open"
```

В Windows укажите путь к `tgsh-open.exe`. Подставьте ожидаемую версию или опустите `-expected-version`, чтобы проверить только наличие непустой версии. Общий лимит времени на проверки бинарника составляет одну минуту. Если среде CI нужно больше времени, укажите `-timeout 2m` перед путём к бинарнику.

Сценарий запускает бинарник напрямую с минимальным окружением, пустым временным профилем и временным рабочим каталогом. Он проверяет ответы `doctor` при отсутствии конфигурации, при отсутствии файла сессии, при подстановке каталога и при неверном содержимом файла. На Unix запустите сценарий с обычными правами, чтобы проверить статус `session_unreadable` для файла с режимом `0000`, когда ОС запрещает чтение.

Сценарий импортирует синтетическую выгрузку Desktop по путям с пробелами и символами Unicode. Он проверяет, что поиск с часовым поясом `America/New_York` находит сообщение по его локальной дате, что `archive index-pdf` сообщает об отсутствии `pdftotext` и что после удаления исходного вложения из архива извлекаются исходные байты. Импорт повреждённого `result.json` должен завершиться ошибкой и оставить путь к новой базе свободным. Сценарий удаляет временный каталог при успехе и сбое и возвращает ненулевой код при сбое.

Для проверки ACL в Windows используйте новый каталог на NTFS и обычную учётную запись, от имени которой запускается кандидат. Запишите в `synthetic config.yaml` строки `keychain: false` и `app_id: 41`, а в соседний файл `gotd.session.default.user.e2d82b69c20f92e586daf09225696352.json` поместите произвольный тестовый текст. Команда `doctor --account default --config "synthetic config.yaml"` должна вернуть код 1 и статус `session_invalid`. В свойствах безопасности файла или через `icacls` запретите этой учётной записи читать тестовый файл сессии. Повторите команду и проверьте код 1 и статус `session_unreadable`. Удалите правило запрета, снова проверьте статус `session_invalid`, затем удалите тестовый каталог.

Эта проверка охватывает офлайн-команды CLI. Сценарий `verify.sh` из распакованного Linux-пакета также проверяет целостность пакета, миграцию и откат. Если нужна принудительная сетевая изоляция процесса, запускайте проверку в окружении с отключённой сетью.

Команда `go test ./scripts/release/...` запускает тесты переносимой проверки, целостности архивов, форматов бинарников и упаковки ZIP. В офлайн-среде CI для команд Go задайте `GOTOOLCHAIN=local`, `GOPROXY=off` и `GOSUMDB=off`.

## Резервное копирование и восстановление SQLite

Перед обновлением закройте приложения, использующие базы, и приостановите фоновые задания. Сохраните прежний бинарник и сделайте резервную копию каждой базы архива или списка чатов при остановленных процессах записи. Команда `.backup` использует API резервного копирования SQLite. Если рядом с базой есть файлы `-wal`, `-shm` или `-journal`, оставьте их на месте, чтобы SQLite прочитала полное состояние. Копирование одного основного файла может пропустить зафиксированные данные из WAL. Храните резервную копию приватно и используйте новые имена файлов для копии, проверки и восстановления.

```bash
set -e
sqlite3 -batch -bail -readonly archive.sqlite '.backup archive.before-rc.sqlite'
sqlite3 -batch -bail -readonly archive.before-rc.sqlite \
  'PRAGMA integrity_check; PRAGMA foreign_key_check; PRAGMA user_version;'
sqlite3 -batch -bail archive.trial.sqlite '.restore archive.before-rc.sqlite'
```

Ожидается `ok`, отсутствие строк об ошибках внешних ключей и исходная версия схемы. Проверьте кандидат на `archive.trial.sqlite`. Успешная запись, например `archive import`, может обновить поддерживаемую старую схему архива. Проверьте знакомые результаты поиска и извлеките вложение. Повторите проверку пробной базы теми же PRAGMA и сохраните оригинал и резервную копию до завершения проверки.

Для отката снова остановите работу приложений с базой и восстановите резервную копию по новому пути. Проверьте целостность и версию схемы, затем передайте этот путь прежнему бинарнику через `--db`. Новый путь позволяет восстановленной базе работать отдельно от журналов обновлённой базы.

```bash
sqlite3 -batch -bail archive.restored.sqlite '.restore archive.before-rc.sqlite'
sqlite3 -batch -bail -readonly archive.restored.sqlite \
  'PRAGMA integrity_check; PRAGMA foreign_key_check; PRAGMA user_version;'
```

## Подключение своего аккаунта Telegram

Для сетевых команд нужны сеть и файловая пользовательская сессия. Выполните нативный `account login` со своими Telegram API ID и hash или создайте сессию с помощью gotd/cli v0.12.1. Храните файл сессии рядом с YAML. Передайте `--account default` для основной сессии или метку именованной пользовательской сессии. Параметр `--config FILE` задаёт путь к YAML явно. В Linux по умолчанию используется `$XDG_CONFIG_HOME/gotd/gotd.cli.yaml` или `$HOME/.config/gotd/gotd.cli.yaml`. [Нативный вход по QR](../../README.ru.md#войти-по-qr-и-создать-отдельную-сессию) · [Настройка gotd/cli](https://github.com/gotd/cli/blob/v0.12.1/README.md#quick-start) · [Реквизиты приложения Telegram](https://core.telegram.org/api/obtaining_api_id)

Кандидат для Windows по умолчанию использует `%APPDATA%\gotd\gotd.cli.yaml`. Кандидаты для macOS используют `$HOME/Library/Application Support/gotd/gotd.cli.yaml`. В macOS задайте `keychain: false` для работы с файловой сессией. Предоставляйте доступ к сессии и конфигурации только нужной учётной записи. На Unix используйте режим `0600` для этих файлов и `0700` для каталога. В Windows ограничьте доступ через ACL NTFS. Команда `doctor` проверяет чтение и локальную корректность сессии. Доступ других пользователей проверяйте отдельно по правам или ACL.

Полная пара `app_id` и `app_hash` в выбранной конфигурации gotd/cli имеет приоритет. Свои `APP_ID` и `APP_HASH` также можно передать через переменные окружения. Команда `tgsh-open doctor --account default` проверяет локальную конфигурацию и доступность файла сессии для чтения. Сетевые команды проверяют авторизацию в Telegram.

Для сетевых команд с поддержкой прокси используйте URL `socks5://` или `socks5h://` с адресом сервера и числовым портом. Сначала используется `--proxy URL`, затем `TG_PROXY`, затем `proxy` выбранной учётной записи в YAML. Явный параметр `--proxy=` выбирает значение из YAML. Пустое итоговое значение означает прямое соединение.

## Сборка кандидата офлайн

На Linux нужны полная локальная копия Git-репозитория с чистыми отслеживаемыми файлами, Git, Bash, GNU tar, gzip, GNU coreutils и findutils и установленный Go 1.26.x в `PATH`. Для цели Linux amd64 также нужен `readelf`. Граф модулей и исходники зависимостей должны быть в локальном кэше модулей Go. Для отдельного подготовленного кэша явно задайте `GOMODCACHE`. Сборщик отключает загрузки Go и берёт исходники через `git archive` выбранного коммита. Неотслеживаемые файлы, метаданные Git и локальная конфигурация репозитория остаются вне пакета. Подстановки модулей Go запрещены. Все цели собираются с `CGO_ENABLED=0`. Для кросс-сборки Windows и macOS достаточно Go для Linux и его стандартной библиотеки.

```bash
set -e
revision=$(git rev-parse --verify HEAD)
output=$(mktemp -d)
scripts/release/build-linux-amd64.sh "$revision" "$output/rc"
(cd "$output/rc" && sha256sum --check --strict *.tar.gz.sha256)
```

Вызов с двумя аргументами собирает Linux amd64. Для сборки одной кросс-цели укажите третьим аргументом `windows-amd64`, `darwin-arm64` или `darwin-amd64`.

```bash
scripts/release/build-linux-amd64.sh "$revision" "$output/rc-windows" windows-amd64
(cd "$output/rc-windows" && sha256sum --check --strict *.zip.sha256)
```

Вместо полного идентификатора коммита можно указать существующий тег версии, например `v0.1.0-rc.1` или `refs/tags/v0.1.0-rc.1`. Имя тега начинается с `v` и цифры, далее могут идти буквы ASCII, цифры, точки, подчёркивания, плюсы и дефисы. Сборщик определяет коммит тега и использует имя тега в `--version`. Если передан полный идентификатор, версия имеет вид `commit-<полный идентификатор>`. Сценарий сборки в выбранной ревизии должен совпадать со сценарием в рабочей копии. Для каждого запуска нужен новый выходной каталог внутри существующего каталога.

Повторите сборку с той же ревизией или тегом, целью, патч-версией Go и теми же утилитами GNU, затем сравните архивы через `cmp`. Проверьте состав архива, включая `PROVENANCE.txt`, `MODULES.tsv`, `licenses/` и три файла в `examples/`. Сборщик проверяет статическую линковку ELF для Linux, заголовки PE или Mach-O для кросс-целей, а также параметры цели Go и отсутствие локальных путей сборки для каждого бинарника. Проверку пакета и нативный запуск выполните отдельно на целевой ОС.

## Сборка закрытого кандидата с реквизитами издателя

Публичный релизный процесс и обычная самостоятельная сборка используют только реквизиты пользователя для нативного входа по QR. Отдельная локальная команда собирает закрытый кандидат на Linux с теми же проверками ревизии, цели, версии Go и сведений о лицензиях. Подготовьте защищённый файл вне Git с десятичным ID приложения в первой строке и 32 шестнадцатеричными цифрами хеша во второй. Используйте окончания строк Unix и режим `0600` или `0400`. Две строки также можно подать через канал от доверенного источника. Храните значения вне аргументов команд, переменных окружения, истории команд и записей терминала.

```bash
revision=$(git rev-parse --verify HEAD)
scripts/release/build-publisher-candidate.sh "$revision" "$private_dir/candidate" < "$protected_pair_file"
```

Укажите в `private_dir` существующий закрытый каталог вне рабочей копии, а в `protected_pair_file` путь к входному файлу. Необязательный аргумент цели работает как для обычной сборки. На выходе будет закрытый каталог с исполняемым файлом, сведениями о сборке, списком модулей, уведомлениями о лицензиях и контрольными суммами. Сборщик встраивает данные из временного файла и использует отдельный временный кэш сборки Go. При обычном завершении он удаляет оба. Используйте защищённую временную файловую систему вне рабочей копии и проверьте её после принудительной остановки. Реквизиты можно извлечь из исполняемого файла. Ограничивайте доступ к его копиям и резервным копиям. Значения не попадают в параметры сборки и `PROVENANCE.txt`.

В закрытом кандидате `account login --online --config FILE --publisher` читает со stdin `{}` или JSON с одним полем `password`. Полная корректная пара пользователя, если она указана, всегда имеет приоритет. Неполная или некорректная пара приводит к ошибке до подключения. В YAML сессии издателя сохраняется ID приложения для имени файла сессии, а `app_hash` остаётся пустым. Последующие команды используют сохранённую сессию по действующим правилам YAML и переменных окружения. Чтобы использовать сохранённый ID, оставьте `APP_ID` незаданной. Ограничьте доступ к YAML и файлу сессии. Пароль не записывается в YAML, а `TG_PROXY` работает так же, как при входе со своими реквизитами.

Для проверки используйте только фиктивные значения. Реквизиты издателя для этого режима не выдавались. Включение режима с настоящими реквизитами требует успешного разрешённого прогона с ними и явного разрешения на распространение настроенного файла.

### Офлайн-проверка двух сборок

На Linux amd64 нужны чистая рабочая копия ревизии с обоими сборщиками, Go 1.26.x с подготовленным кэшем модулей и `script` из util-linux для псевдотерминала. Запустите проверку с отключённой сетью. Заведомо неверный `TG_PROXY` останавливает команду после выбора реквизитов и до подключения или записи сессии. Сценарий генерирует фиктивную пару и использует один путь назначения, который должен оставаться свободным.

```bash
set -euo pipefail
umask 077
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
revision=$(git rev-parse --verify HEAD)
export GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off

printf '%s\n' "$(( (1 << 31) - 953 ))" > "$work/pair"
printf %s 'tgsh-open publisher QR fixture' | sha256sum | cut -c1-32 >> "$work/pair"
printf '{}\n' > "$work/empty.json"
printf '{"app_id":1}\n' > "$work/partial.json"
awk 'NR == 1 { id = $0 - 1 } NR == 2 {
    printf "{\"app_id\":%d,\"app_hash\":\"%s\"}\n", id, toupper($0)
}' "$work/pair" > "$work/personal.json"

scripts/release/build-linux-amd64.sh "$revision" "$work/stock" > "$work/stock.log" 2>&1
scripts/release/build-publisher-candidate.sh "$revision" "$work/private" \
    < "$work/pair" > "$work/private.log" 2>&1
tar -xzf "$work/stock/tgsh-open-commit-$revision-linux-amd64.tar.gz" -C "$work"
stock="$work/tgsh-open-commit-$revision-linux-amd64/tgsh-open"
candidate="$work/private/tgsh-open"
(cd "$work/private" && sha256sum --check --strict --quiet SHA256SUMS)
"$stock" --version > "$work/stock.version"
"$candidate" --version > "$work/private.version"
cmp "$work/stock.version" "$work/private.version"
grep -Fq -- "commit-$revision" "$work/private.version"
go version -m "$stock" "$candidate" > "$work/build-info"

check_absent() {
    if "$@"; then
        printf '%s\n' 'Фиктивный реквизит издателя найден в исходниках или диагностике.' >&2
        return 1
    else
        test "$?" -eq 1
    fi
}

probe() {
    if QR_BIN=$1 QR_INPUT=$2 QR_DEST="$work/new/account.yaml" QR_OPT_IN=$3 \
        QR_RESULT="$work/result.json" TERM=xterm TG_PROXY=invalid \
        script -q -e -c 'exec "$QR_BIN" account login --online --config "$QR_DEST" ${QR_OPT_IN:+--publisher} < "$QR_INPUT" > "$QR_RESULT"' \
        /dev/null < /dev/null > "$work/preflight.log"; then
        return 1
    else
        test "$?" -eq 1
    fi
    grep -Fq -- "$4" "$work/preflight.log"
    test ! -s "$work/result.json"
    test ! -e "$work/new"
    check_absent grep -Fq -f "$work/pair" "$work/preflight.log" "$work/result.json"
}

probe "$stock" "$work/empty.json" yes 'publisher application credentials are unavailable'
probe "$candidate" "$work/empty.json" '' 'provide a positive'
probe "$candidate" "$work/partial.json" yes 'provide a positive'
probe "$candidate" "$work/empty.json" yes 'invalid TG_PROXY'
probe "$stock" "$work/personal.json" yes 'invalid TG_PROXY'
check_absent git grep -Fq -f "$work/pair" "$revision" -- .
check_absent grep -Fq -f "$work/pair" "$work/stock.log" "$work/private.log" "$work/build-info" \
    "$work/stock.version" "$work/private.version" \
    "$work/private/PROVENANCE.txt" "$work/private/MODULES.tsv" "$work/private/SHA256SUMS"
```

В той же офлайн-среде запустите `go test -mod=readonly ./cmd/tgsh-open ./internal/gotdconfig`. Тесты проверяют приоритет пары, валидацию, отсутствие значений в ошибках и запись сессии с имитацией авторизации. Для этих проверок аккаунт Telegram не нужен.
