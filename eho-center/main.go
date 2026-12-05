package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/crypto/bcrypt"

	"eho-center/auth"
	database "eho-center/database_module"
	"eho-center/handlers"
	"eho-center/internal/config"
	"eho-center/internal/health"
	"eho-center/internal/logging"
	"eho-center/internal/maxapi"
	"eho-center/internal/queue"
	"eho-center/internal/security"
	"eho-center/scheduler"
)

// version is overridden at build time with:
//
//	go build -ldflags "-X main.version=1.2.3"
var version = "dev"

//go:embed static
var staticFiles embed.FS

//go:embed ministry_certs.pem
var bundledMinistryCert []byte

// configureHTTPTransport собирает отдельный транспорт для запросов к MAX:
// системные корневые сертификаты плюс сертификат ведомства. Глобальный
// http.DefaultTransport не меняется, чтобы сторонние клиенты не получили
// неожиданный набор доверенных сертификатов.
func configureHTTPTransport() (*http.Transport, error) {
	certPool, err := x509.SystemCertPool()
	if err != nil || certPool == nil {
		certPool = x509.NewCertPool()
	}
	if !certPool.AppendCertsFromPEM(bundledMinistryCert) {
		executable, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("locate executable for certificate fallback: %w", err)
		}
		certData, err := os.ReadFile(filepath.Join(filepath.Dir(executable), "ministry_certs.pem"))
		if err != nil {
			return nil, fmt.Errorf("read embedded or adjacent ministry certificate: %w", err)
		}
		if !certPool.AppendCertsFromPEM(certData) {
			return nil, fmt.Errorf("embedded and adjacent ministry certificates are invalid")
		}
	}
	transport, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, fmt.Errorf("unexpected default HTTP transport type")
	}
	transport = transport.Clone()
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.RootCAs = certPool
	return transport, nil
}

func main() {
	openBrowserOnStart := flag.Bool("open-browser", false, "open the web UI in the default browser after startup")
	resetAdmin := flag.Bool("reset-admin-password", false, "reset an administrator password, print it to stdout, and exit")
	resetUser := flag.String("user", "", "username for -reset-admin-password (default: first user by id)")
	vacuumInto := flag.String("vacuum-into", "", "write an encrypted snapshot of the database to FILE and exit")
	verifyBackup := flag.String("verify-backup", "", "verify an encrypted backup FILE and exit")
	flag.Usage = func() {
		out := flag.CommandLine.Output()
		fmt.Fprintf(out, "Usage: eho-center [flags]\n\n")
		flag.PrintDefaults()
		fmt.Fprintln(out, "\nDocker: docker compose run --rm --entrypoint /app/eho-center eho-center -reset-admin-password")
	}
	flag.Parse()
	if err := checkUnexpectedArgs(flag.Args()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		flag.Usage()
		os.Exit(2)
	}

	slog.SetDefault(slog.New(logging.NewHandler(os.Stderr)))
	cliMode := *resetAdmin || *vacuumInto != "" || *verifyBackup != ""
	var cfg config.Config
	var err error
	if cliMode {
		// CLI-командам нужны только DB_PATH и DB_PASSWORD: токен бота не
		// требуется, чтобы сброс и бэкап работали без секрета MAX.
		cfg, err = config.LoadCLI()
	} else {
		cfg, err = config.Load()
	}
	if err != nil {
		slog.Error("invalid application configuration", "error", err)
		os.Exit(1)
	}
	if cliMode {
		var cliErr error
		switch {
		case *resetAdmin:
			cliErr = resetAdminPassword(cfg, *resetUser, os.Stdout)
		case *vacuumInto != "":
			cliErr = vacuumDatabase(cfg, *vacuumInto, os.Stdout)
		default:
			cliErr = verifyBackupFile(cfg, *verifyBackup, os.Stdout)
		}
		if cliErr != nil {
			fmt.Fprintf(os.Stderr, "eho-center: %v\n", cliErr)
			os.Exit(1)
		}
		return
	}
	transport, err := configureHTTPTransport()
	if err != nil {
		slog.Error("failed to configure trusted certificates", "error", err)
		os.Exit(1)
	}
	auth.ConfigureSession(cfg.SessionTTL, cfg.CookieSecure)
	security.Configure(cfg.CookieSecure, cfg.TrustedProxies, cfg.AllowedOrigins)
	apiClient := maxapi.NewWithOptions(cfg.MaxBotToken,
		maxapi.WithHTTPClient(&http.Client{
			Transport: transport,
			Timeout:   maxapi.DefaultHTTPTimeout,
		}),
		maxapi.WithUploadAllowedHosts(cfg.UploadAllowedHosts...),
		maxapi.WithRateLimit(cfg.MaxRPS, cfg.MaxRPSBurst),
	)
	handlers.ConfigureRuntime(apiClient, cfg.MaxUploadMB)
	handlers.ConfigureLimits(cfg.MaxRecipients, cfg.MaxTextRunes, cfg.MaxRPS)

	staticFS, err := fs.Sub(staticFiles, "static")
	if err != nil {
		slog.Error("failed to mount embedded static files", "error", err)
		os.Exit(1)
	}
	staticFiles := http.StripPrefix("/static/", http.FileServer(http.FS(staticFS)))
	http.Handle("/static/", methods(http.MethodGet, staticFiles.ServeHTTP))

	dbExisted := databaseFileExists(cfg.DBPath)
	if err := database.Init(database.Config{Path: cfg.DBPath, Password: cfg.DBPassword}); err != nil {
		message, code := classifyDatabaseOpenError(dbExisted, err)
		if code == exitConfig {
			slog.Error(message)
			// Пауза перед выходом: Docker всё равно перезапустит контейнер,
			// но без неё одинаковое сообщение писалось бы почти непрерывно.
			sleepIfConfigError(code, time.Sleep)
		} else {
			slog.Error(message, "error", err)
		}
		os.Exit(code)
	}
	if _, err := database.CleanOldMessages(cfg.HistoryRetentionDays); err != nil {
		slog.Error("failed to prune message history", "error", err)
	}
	generated, err := ensureAdminUser(cfg)
	if err != nil {
		slog.Error("failed to ensure administrator account", "error", err)
		os.Exit(1)
	}
	if generated {
		slog.Warn("generated first administrator password; retrieve it from the bootstrap file and change it immediately", "file", config.BootstrapPasswordPath(), "must_change_password", true)
	}

	ready := &atomic.Bool{}
	healthHandler := health.New(version, database.GetDB(), ready.Load, cfg.HealthDetailToken)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Отдельный контекст только для SSE: при остановке он закрывает
	// долгоживущие потоки, не прерывая обычные запросы, которые должен
	// дождаться server.Shutdown.
	sseCtx, cancelSSE := context.WithCancel(context.Background())
	defer cancelSSE()

	// Историю чистим не только на старте: долгоживущий процесс иначе
	// копил бы сообщения сверх retention до следующего перезапуска.
	go runHistoryCleanup(ctx, cfg.HistoryRetentionDays, time.Hour)

	broadcastQueue := queue.New(ctx, apiClient, cfg.SendConcurrency)
	handlers.ConfigureQueue(broadcastQueue)
	broadcastQueue.Start()
	messageOperations := queue.NewOperationManagerWithPool(ctx, apiClient)
	handlers.ConfigureMessageOperations(messageOperations)
	messageOperations.Start()
	go scheduler.New(broadcastQueue, cfg.SchedulerInterval).Start(ctx)
	auth.StartSessionCleanup(ctx)
	ready.Store(true)

	http.HandleFunc("/healthz", methods(http.MethodGet, healthHandler.Healthz))
	http.HandleFunc("/readyz", methods(http.MethodGet, healthHandler.Readyz))
	http.HandleFunc("/", methods(http.MethodGet, exactPath("/", auth.RequireAuth(servePage(staticFS, "index.html")))))
	http.HandleFunc("/login", methods(http.MethodGet, servePage(staticFS, "index1.html")))
	http.HandleFunc("/api/login", methods(http.MethodPost, handlers.LoginAPI))
	http.HandleFunc("/api/logout", methods(http.MethodPost, auth.RequireAuth(handlers.LogoutAPI)))
	http.HandleFunc("/api/schedule-message", methods(http.MethodPost, auth.RequireAuth(handlers.ScheduleMessages)))
	http.HandleFunc("/db/get_scheduled", methods(http.MethodGet, auth.RequireAuth(handlers.GetScheduledList)))
	http.HandleFunc("/db/delete_scheduled", methods(http.MethodPost, auth.RequireAuth(handlers.DeleteScheduled)))
	http.HandleFunc("/api/upload_file", methods(http.MethodPost, auth.RequireAuth(handlers.UploadFile)))
	http.HandleFunc("/api/uploads/check", methods(http.MethodPost, auth.RequireAuth(handlers.CheckUploads)))
	http.HandleFunc("/api/send-message", methods(http.MethodPost, auth.RequireAuth(handlers.SendMessages)))
	http.HandleFunc("/api/edit-message", methods(http.MethodPost, auth.RequireAuth(handlers.EditMessages)))
	http.HandleFunc("/api/delete-message", methods(http.MethodPost, auth.RequireAuth(handlers.DeleteMessages)))
	http.HandleFunc("/api/events", methods(http.MethodGet, auth.RequireAuth(sseShutdownHandler(sseCtx, handlers.EventsStream))))
	http.HandleFunc("/db/add_chat", methods(http.MethodPost, auth.RequireAuth(handlers.AddChatToDb)))
	http.HandleFunc("/db/get_search", methods(http.MethodGet, auth.RequireAuth(handlers.GetSearch)))
	http.HandleFunc("/db/get_messages", methods(http.MethodGet, auth.RequireAuth(handlers.GetMessages)))
	http.HandleFunc("/db/delete_chat", methods(http.MethodPost, auth.RequireAuth(handlers.DeleteChatToDb)))
	http.HandleFunc("/db/edit_chat", methods(http.MethodPost, auth.RequireAuth(handlers.EditChatToDb)))
	http.HandleFunc("/api/export/excel", methods(http.MethodGet, auth.RequireAuth(handlers.ExportExcel)))
	http.HandleFunc("/api/import/excel", methods(http.MethodPost, auth.RequireAuth(handlers.ImportExcel)))
	http.HandleFunc("/api/change-password", methods(http.MethodPost, auth.RequireAuth(handlers.ChangePassword)))
	http.HandleFunc("/api/broadcast/cancel", methods(http.MethodPost, auth.RequireAuth(handlers.CancelBroadcast)))
	http.HandleFunc("/api/broadcast/retry", methods(http.MethodPost, auth.RequireAuth(handlers.RetryBroadcast)))
	http.HandleFunc("/api/broadcast/status", methods(http.MethodGet, auth.RequireAuth(handlers.GetBroadcastStatus)))
	http.HandleFunc("/api/message-operation", methods(http.MethodGet, auth.RequireAuth(handlers.GetMessageOperationStatus)))
	http.HandleFunc("/api/message-operation/retry", methods(http.MethodPost, auth.RequireAuth(handlers.RetryMessageOperation)))
	http.HandleFunc("/api/message-operation/cancel", methods(http.MethodPost, auth.RequireAuth(handlers.CancelMessageOperation)))

	server := newHTTPServer(cfg.ListenAddr, security.Middleware(http.DefaultServeMux))

	go func() {
		slog.Info("HTTP server started", "listen_addr", cfg.ListenAddr)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("HTTP server failed", "error", err)
			os.Exit(1)
		}
	}()
	if *openBrowserOnStart {
		if url := browserURL(cfg.ListenAddr); url != "" {
			openBrowser(url)
		}
	}

	<-ctx.Done()
	slog.Info("shutdown signal received")

	ready.Store(false)
	cancelSSE()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := server.Shutdown(shutdownCtx); err != nil {
		slog.Error("HTTP server shutdown failed", "error", err)
	}
	if err := broadcastQueue.Shutdown(shutdownCtx); err != nil {
		slog.Warn("broadcast queue shutdown incomplete", "error", err)
	}
	if err := messageOperations.Shutdown(shutdownCtx); err != nil {
		slog.Warn("message operations shutdown incomplete", "error", err)
	}
	if db := database.GetDB(); db != nil {
		if err := db.Close(); err != nil {
			slog.Warn("database close failed", "error", err)
		}
	}
}

func servePage(fsys fs.FS, name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(data)
	}
}

// methods разрешает только указанный HTTP-метод и отдаёт 405 с заголовком
// Allow для остальных. Так GET не может случайно вызвать изменяющий API.
func methods(method string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			w.Header().Set("Allow", method)
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		next(w, r)
	}
}

// sseShutdownHandler завершает SSE-поток при остановке сервера, не отменяя
// контекст обычных запросов: их должен дождаться server.Shutdown.
func sseShutdownHandler(shutdown context.Context, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		stop := context.AfterFunc(shutdown, cancel)
		defer stop()
		next(w, r.WithContext(ctx))
	}
}

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Minute,
		// SSE-поток живёт долго; EventSource переподключается после таймаута.
		WriteTimeout: 30 * time.Minute,
		IdleTimeout:  120 * time.Second,
	}
}

// exactPath отдаёт 404 для любого пути, кроме указанного: маршрут "/"
// иначе перехватывает все несуществующие адреса и отдаёт index.html.
func exactPath(path string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			http.NotFound(w, r)
			return
		}
		next(w, r)
	}
}

// runHistoryCleanup раз в interval удаляет записи истории старше
// retentionDays. Первый прогон делает main до запуска сервера, поэтому
// здесь только периодические запуски.
func runHistoryCleanup(ctx context.Context, retentionDays int, interval time.Duration) {
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := database.CleanOldMessages(retentionDays); err != nil {
				slog.Error("failed to prune message history", "error", err)
			}
		}
	}
}

// checkUnexpectedArgs отклоняет позиционные аргументы. Go-flag прекращает
// разбор на первом не-флаге, поэтому лишний путь к бинарнику
// (`/app/eho-center -reset-admin-password`) молча запускал HTTP-сервер.
func checkUnexpectedArgs(args []string) error {
	if len(args) == 0 {
		return nil
	}
	return fmt.Errorf("неожиданные аргументы: %s; возможно, вы указали путь к бинарнику повторно",
		strings.Join(args, " "))
}

// openExistingDatabase проверяет, что файл БД существует, и открывает его.
// Так CLI-команды не создают пустую базу по опечатке в DB_PATH.
func openExistingDatabase(cfg config.Config) error {
	if _, err := os.Stat(cfg.DBPath); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("database not found: %s", cfg.DBPath)
		}
		return fmt.Errorf("check database: %w", err)
	}
	if err := database.Init(database.Config{Path: cfg.DBPath, Password: cfg.DBPassword}); err != nil {
		return fmt.Errorf("open database %s: %w", cfg.DBPath, err)
	}
	return nil
}

func closeDatabase() {
	if db := database.GetDB(); db != nil {
		_ = db.Close()
	}
}

// vacuumDatabase пишет снимок базы в dest и печатает путь в out.
// Снимок создаётся как dest.partial, проверяется и только потом
// переименовывается: недописанный файл не должен выглядеть готовым бэкапом.
func vacuumDatabase(cfg config.Config, dest string, out io.Writer) error {
	if err := openExistingDatabase(cfg); err != nil {
		return err
	}
	defer closeDatabase()

	partial := dest + ".partial"
	if err := os.Remove(partial); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale partial backup: %w", err)
	}
	published := false
	defer func() {
		if !published {
			_ = os.Remove(partial)
		}
	}()

	if err := database.VacuumInto(partial); err != nil {
		return err
	}
	if err := database.VerifyBackup(partial, cfg.DBPassword); err != nil {
		return fmt.Errorf("verify backup %s: %w", partial, err)
	}
	if err := os.Rename(partial, dest); err != nil {
		return fmt.Errorf("publish backup %s: %w", dest, err)
	}
	published = true
	_, err := fmt.Fprintln(out, dest)
	return err
}

// verifyBackupFile проверяет готовый бэкап, не открывая рабочую базу.
func verifyBackupFile(cfg config.Config, path string, out io.Writer) error {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("backup not found: %s", path)
		}
		return fmt.Errorf("check backup: %w", err)
	}
	if err := database.VerifyBackup(path, cfg.DBPassword); err != nil {
		return fmt.Errorf("verify backup %s: %w", path, err)
	}
	_, err := fmt.Fprintf(out, "verified: %s\n", path)
	return err
}

// resetAdminPassword открывает БД по обычной конфигурации, задаёт выбранному
// пользователю новый пароль, требует его смены и завершает все сессии. Пароль
// печатается только в out (stdout), в логи он не попадает.
func resetAdminPassword(cfg config.Config, username string, out io.Writer) error {
	if err := openExistingDatabase(cfg); err != nil {
		return err
	}
	defer closeDatabase()

	db := database.GetDB()
	var (
		userID   int64
		userName string
	)
	var err error
	if username != "" {
		err = db.QueryRow(`SELECT id, username FROM users WHERE username = ?`, username).
			Scan(&userID, &userName)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("user %q not found", username)
		}
	} else {
		err = db.QueryRow(`SELECT id, username FROM users ORDER BY id LIMIT 1`).
			Scan(&userID, &userName)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("administrator not found; start the application once to create it")
		}
	}
	if err != nil {
		return fmt.Errorf("look up user: %w", err)
	}

	password, err := config.GenerateBootstrapPassword()
	if err != nil {
		return err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}
	if err := database.ResetUserPassword(userID, string(hash)); err != nil {
		return fmt.Errorf("save password: %w", err)
	}
	if _, err := fmt.Fprintln(out, password); err != nil {
		return fmt.Errorf("write password: %w", err)
	}
	return nil
}

const (
	// exitConfig — EX_CONFIG из sysexits.h. Docker с restart: unless-stopped
	// перезапускает контейнер с растущей паузой; код остаётся различимым.
	exitConfig = 78
	// msgWrongDBPassword намеренно без деталей драйвера: пользователю нужно
	// вернуть прежний пароль, а не пересоздавать базу.
	msgWrongDBPassword = "Не удалось расшифровать БД: вероятно, изменился DB_PASSWORD. Файл БД не повреждён. Верните прежнее значение. Ничего не пересоздавайте"
)

// databaseFileExists сообщает, что база уже есть. Ошибка доступа считается
// «файл есть»: лучше остановиться, чем пересоздать базу поверх рабочей.
func databaseFileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil || !os.IsNotExist(err)
}

// classifyDatabaseOpenError выбирает сообщение и код возврата. Неверный
// пароль при существующем файле — EX_CONFIG (78); остальные ошибки — 1.
func classifyDatabaseOpenError(dbExisted bool, err error) (string, int) {
	if dbExisted && errors.Is(err, database.ErrNotADatabase) {
		return msgWrongDBPassword, exitConfig
	}
	return "failed to open database", 1
}

// configExitDelay — пауза перед выходом с EX_CONFIG. Docker перезапускает
// контейнер и без неё, но 30 секунд снижают частоту одинаковых сообщений.
const configExitDelay = 30 * time.Second

// sleepIfConfigError ждёт только при коде 78; sleep передаётся параметром,
// чтобы тест не спал реальные 30 секунд.
func sleepIfConfigError(code int, sleep func(time.Duration)) {
	if code == exitConfig {
		sleep(configExitDelay)
	}
}

func ensureAdminUser(cfg config.Config) (bool, error) {
	db := database.GetDB()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM users").Scan(&count); err != nil {
		return false, fmt.Errorf("check administrator account: %w", err)
	}
	if count > 0 {
		if cfg.AdminPassword != "" {
			// Значение пароля в лог не попадает: переменная действует
			// только при создании первого администратора в пустой БД.
			slog.Info("ADMIN_PASSWORD игнорируется: администратор уже создан")
		}
		return false, nil
	}

	// В пустой БД старый bootstrap-файл относится к удалённому
	// пользователю. Удаляем его, иначе saveBootstrapPassword с O_EXCL
	// упадёт, а при ADMIN_PASSWORD файл вводил бы в заблуждение.
	if err := os.Remove(config.BootstrapPasswordPath()); err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("remove stale bootstrap password file: %w", err)
	}

	if cfg.AdminPassword != "" {
		if err := auth.ValidatePassword(cfg.AdminPassword); err != nil {
			return false, fmt.Errorf("ADMIN_PASSWORD: %w", err)
		}
	}

	password := cfg.AdminPassword
	generated := password == ""
	if generated {
		var err error
		password, err = config.GenerateBootstrapPassword()
		if err != nil {
			return false, err
		}
		if err := saveBootstrapPassword(password); err != nil {
			return false, err
		}
	}
	if err := auth.CreateUserWithMustChange(cfg.AdminUsername, password, generated); err != nil {
		if generated {
			_ = os.Remove(config.BootstrapPasswordPath())
		}
		return false, err
	}
	return generated, nil
}

func saveBootstrapPassword(password string) error {
	path := config.BootstrapPasswordPath()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fmt.Errorf("create local administrator bootstrap file: %w", err)
	}
	if _, err := file.WriteString(password + "\n"); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return fmt.Errorf("write local administrator bootstrap file: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("close local administrator bootstrap file: %w", err)
	}
	return nil
}

// browserURL подменяет wildcard-адрес на loopback, чтобы браузер не пытался
// открыть 0.0.0.0 или [::].
func browserURL(listenAddr string) string {
	host, port, err := net.SplitHostPort(listenAddr)
	if err == nil {
		host = strings.Trim(host, "[]")
		if host == "" || host == "0.0.0.0" || host == "::" {
			host = "127.0.0.1"
		}
		return "http://" + net.JoinHostPort(host, port)
	}
	host = strings.Trim(listenAddr, "[]")
	if host == "" || host == "0.0.0.0" || host == "::" {
		return "http://127.0.0.1"
	}
	return "http://" + listenAddr
}

func openBrowser(url string) {
	var err error
	switch runtime.GOOS {
	case "linux":
		err = exec.Command("xdg-open", url).Start()
	case "windows":
		err = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "darwin":
		err = exec.Command("open", url).Start()
	default:
		err = fmt.Errorf("unsupported platform")
	}
	if err != nil {
		slog.Warn("application operation failed", "error", err)
	}
}
