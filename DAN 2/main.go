package main

import (
	"crypto/tls"
	"crypto/x509"
	"embed"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"runtime"

	"github.com/joho/godotenv"

	"EHO_Center/auth"
	database "EHO_Center/database_module"
	"EHO_Center/handlers"
	"EHO_Center/scheduler"
)

//go:embed static
var staticFiles embed.FS

func init() {
	// Читаем сертификат
	certData, err := os.ReadFile("ministry_certs.pem")
	if err != nil {
		panic(err)
	}

	certPool, err := x509.SystemCertPool()
	if err != nil {
		// На Linux/WSL это может не сработать — тогда создаём пустой
		certPool = x509.NewCertPool()
	}

	if !certPool.AppendCertsFromPEM(certData) {
		panic("не удалось добавить сертификаты Минцифры")
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	if transport.TLSClientConfig == nil {
		transport.TLSClientConfig = &tls.Config{}
	}
	transport.TLSClientConfig.RootCAs = certPool
	http.DefaultTransport = transport
}

func main() {
	staticFS, err := fs.Sub(staticFiles, "static")
	if err != nil {
		log.Fatalf("fs.Sub: %v", err)
	}

	// Статика (css, js, картинки)
	http.Handle("/static/", http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))))

	if err := godotenv.Load(); err != nil && !os.IsNotExist(err) {
		log.Fatal("Ошибка загрузки .env файла")
	}

	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "db/eho.db"
	}
	dbPassword := os.Getenv("DB_PASSWORD")
	if dbPassword == "" {
		log.Fatal("DB_PASSWORD is required")
	}

	if err := database.Init(database.Config{
		Path:     dbPath,
		Password: dbPassword,
	}); err != nil {
		log.Fatalf("не удалось открыть БД: %v", err)
	}

	if _, err := database.CleanOldMessages(14); err != nil {
		fmt.Printf("не удалось отчистить БД: %v\n", err)
	}

	h := handlers.NewHandler(database.GetDB())

	if err := ensureAdminUser("admin", "admin"); err != nil {
		log.Fatal(err)
	}

	// Запуск фонового воркера отложенных рассылок.
	go scheduler.Start()

	defer database.GetDB().Close()

	// Отдельные страницы
	http.HandleFunc("/", auth.RequireAuth(servePage(staticFS, "index.html")))
	http.HandleFunc("/login", servePage(staticFS, "index1.html"))

	// Обработчик для API
	// Публичные
	http.HandleFunc("/api/login", handlers.LoginAPI)

	// Защищённые
	http.HandleFunc("/api/logout", auth.RequireAuth(handlers.LogoutAPI))
	http.HandleFunc("/api/change-password", auth.RequireAuth(h.ChangePasswordAPI))

	// ==================== API: ОТЛОЖЕННАЯ ОТПРАВКА ====================
	http.HandleFunc("/api/schedule-message", auth.RequireAuth(handlers.ScheduleMessages))
	http.HandleFunc("/db/get_scheduled", auth.RequireAuth(handlers.GetScheduledList))
	http.HandleFunc("/db/delete_scheduled", auth.RequireAuth(handlers.DeleteScheduled))

	http.HandleFunc("/api/upload_file", auth.RequireAuth(handlers.UploadFile))
	http.HandleFunc("/api/send-message", auth.RequireAuth(handlers.SendMessages))
	http.HandleFunc("/api/edit-message", auth.RequireAuth(handlers.EditMessages))
	http.HandleFunc("/api/delete-message", auth.RequireAuth(handlers.DeleteMessages))
	http.HandleFunc("/api/events", auth.RequireAuth(handlers.EventsStream))

	http.HandleFunc("/db/add_chat", auth.RequireAuth(handlers.AddChatToDb))
	http.HandleFunc("/db/get_search", auth.RequireAuth(handlers.GetSearch))
	http.HandleFunc("/db/get_messages", auth.RequireAuth(handlers.GetMessages))
	http.HandleFunc("/db/delete_chat", auth.RequireAuth(handlers.DeleteChatToDb))
	http.HandleFunc("/db/edit_chat", auth.RequireAuth(handlers.EditChatToDb))
	http.HandleFunc("/api/export/excel", auth.RequireAuth(handlers.ExportExcel))
	http.HandleFunc("/api/import/excel", auth.RequireAuth(handlers.ImportExcel))

	// Запускаем сервер в фоне
	go func() {
		log.Println("Сервер запущен на http://localhost:3000")
		if err := http.ListenAndServe("127.0.0.1:3000", nil); err != nil {
			log.Fatal(err)
		}
	}()

	// Открываем браузер автоматически
	openBrowser("http://localhost:3000")

	// Блокируем main, чтобы сервер работал бесконечно
	select {}
}

// Функция открытия браузера (кроссплатформенно)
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
		log.Printf("Не удалось открыть браузер: %v", err)
	}
}

// Хелпер
func servePage(fsys fs.FS, name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(data)
	}
}

// Создать админа, если нет пользователей
func ensureAdminUser(username, password string) error {
	db := database.GetDB()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil // пользователи уже есть
	}
	log.Printf("создан пользователь %v/%v, смените пароль через /profile\n", username, password)
	return auth.CreateUser(username, password)
}
