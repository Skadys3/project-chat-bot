package config

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

const (
	// BootstrapPasswordFile — имя файла с временным паролем администратора.
	// По умолчанию лежит рядом с базой, то есть в том же томе, что и БД.
	BootstrapPasswordFile = ".admin-bootstrap-password"
	defaultDBPath         = "db/eho.db"
)

// BootstrapPasswordPath возвращает путь к файлу временного пароля. По
// умолчанию это каталог DB_PATH: файл должен переживать restart контейнера,
// поэтому tmpfs для него не подходит. Явный BOOTSTRAP_PASSWORD_FILE имеет
// приоритет.
func BootstrapPasswordPath() string {
	if path := strings.TrimSpace(os.Getenv("BOOTSTRAP_PASSWORD_FILE")); path != "" {
		return path
	}
	dbPath := strings.TrimSpace(os.Getenv("DB_PATH"))
	if dbPath == "" {
		dbPath = defaultDBPath
	}
	return filepath.Join(filepath.Dir(dbPath), BootstrapPasswordFile)
}

// RemoveBootstrapPassword удаляет файл временного пароля. Отсутствие файла
// ошибкой не считается: пароль мог быть задан через ADMIN_PASSWORD.
// Возвращает true, только если файл действительно был удалён.
func RemoveBootstrapPassword() (bool, error) {
	if err := os.Remove(BootstrapPasswordPath()); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

type Config struct {
	MaxBotToken          string
	DBPath               string
	DBPassword           string
	ListenAddr           string
	SessionTTL           time.Duration
	CookieSecure         bool
	TrustedProxies       []string
	AllowedOrigins       []string
	HistoryRetentionDays int
	SchedulerInterval    time.Duration
	SendConcurrency      int
	MaxRPS               float64
	MaxRPSBurst          int
	MaxUploadMB          int
	MaxRecipients        int
	MaxTextRunes         int
	UploadAllowedHosts   []string
	AdminUsername        string
	AdminPassword        string
	HealthDetailToken    string
}

func Load() (Config, error) {
	cfg, err := load()
	if err != nil {
		return Config{}, err
	}
	if cfg.MaxBotToken, err = required("MAX_BOT_TOKEN"); err != nil {
		return Config{}, err
	}
	if cfg.DBPassword, err = required("DB_PASSWORD"); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// LoadCLI читает конфигурацию автономных команд (-reset-admin-password,
// -vacuum-into, -verify-backup). Токен бота им не нужен: достаточно
// DB_PATH и DB_PASSWORD.
func LoadCLI() (Config, error) {
	cfg, err := load()
	if err != nil {
		return Config{}, err
	}
	if cfg.DBPassword, err = required("DB_PASSWORD"); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

func load() (Config, error) {
	if err := godotenv.Load(); err != nil {
		if !os.IsNotExist(err) {
			return Config{}, fmt.Errorf("load .env: %w", err)
		}
		if err := godotenv.Load(filepath.Join("..", ".env")); err != nil && !os.IsNotExist(err) {
			return Config{}, fmt.Errorf("load parent .env: %w", err)
		}
	}

	var cfg Config
	var err error

	cfg.DBPath = valueOr("DB_PATH", defaultDBPath)
	cfg.ListenAddr = valueOr("LISTEN_ADDR", "127.0.0.1:3000")
	cfg.AdminUsername = valueOr("ADMIN_USERNAME", "admin")

	if cfg.SessionTTL, err = duration("SESSION_TTL", "168h"); err != nil {
		return Config{}, err
	}
	if cfg.SchedulerInterval, err = duration("SCHEDULER_INTERVAL", "30s"); err != nil {
		return Config{}, err
	}
	if cfg.CookieSecure, err = boolean("COOKIE_SECURE", "false"); err != nil {
		return Config{}, err
	}
	if cfg.TrustedProxies, err = proxyList("TRUSTED_PROXIES"); err != nil {
		return Config{}, err
	}
	if cfg.AllowedOrigins, err = originList("ALLOWED_ORIGINS"); err != nil {
		return Config{}, err
	}
	if cfg.HistoryRetentionDays, err = positiveInt("HISTORY_RETENTION_DAYS", "14"); err != nil {
		return Config{}, err
	}
	if cfg.SendConcurrency, err = intRange("SEND_CONCURRENCY", "3", 1, 10); err != nil {
		return Config{}, err
	}
	if cfg.MaxRPS, err = floatRange("MAX_RPS", "20", 1, 30); err != nil {
		return Config{}, err
	}
	if cfg.MaxRPSBurst, err = intRange("MAX_RPS_BURST", "3", 1, 10); err != nil {
		return Config{}, err
	}
	if cfg.MaxUploadMB, err = positiveInt("MAX_UPLOAD_MB", "250"); err != nil {
		return Config{}, err
	}
	if cfg.MaxRecipients, err = positiveInt("MAX_RECIPIENTS", "5000"); err != nil {
		return Config{}, err
	}
	if cfg.MaxTextRunes, err = positiveInt("MAX_TEXT_RUNES", "4000"); err != nil {
		return Config{}, err
	}
	if cfg.UploadAllowedHosts, err = hostList("UPLOAD_ALLOWED_HOSTS", "max.ru,*.max.ru,fu.oneme.ru,iu.oneme.ru,omub.okcdn.ru"); err != nil {
		return Config{}, err
	}

	cfg.AdminPassword = strings.TrimSpace(os.Getenv("ADMIN_PASSWORD"))
	if cfg.AdminPassword == "CHANGE_ME" {
		cfg.AdminPassword = ""
	}
	cfg.HealthDetailToken = strings.TrimSpace(os.Getenv("HEALTH_DETAIL_TOKEN"))
	if strings.TrimSpace(cfg.AdminUsername) == "" {
		return Config{}, fmt.Errorf("ADMIN_USERNAME must not be empty")
	}
	return cfg, nil
}

func GenerateBootstrapPassword() (string, error) {
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", fmt.Errorf("generate initial administrator password: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(entropy[:]), nil
}

func required(name string) (string, error) {
	value := strings.TrimSpace(os.Getenv(name))
	if value == "" || value == "CHANGE_ME" {
		return "", fmt.Errorf("%s is required; set it in the environment or .env", name)
	}
	return value, nil
}

func valueOr(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func duration(name, fallback string) (time.Duration, error) {
	value := valueOr(name, fallback)
	parsed, err := time.ParseDuration(value)
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("%s must be a positive duration", name)
	}
	return parsed, nil
}

func boolean(name, fallback string) (bool, error) {
	value := valueOr(name, fallback)
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s must be true or false", name)
	}
	return parsed, nil
}

func proxyList(name string) ([]string, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	proxies := make([]string, 0, len(parts))
	for _, part := range parts {
		entry := strings.TrimSpace(part)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			if _, _, err := net.ParseCIDR(entry); err != nil {
				return nil, fmt.Errorf("%s: invalid CIDR %q", name, entry)
			}
		} else if net.ParseIP(entry) == nil {
			return nil, fmt.Errorf("%s: invalid IP address %q", name, entry)
		}
		proxies = append(proxies, entry)
	}
	return proxies, nil
}

// originList разбирает ALLOWED_ORIGINS: список источников вида
// https://example.com[,https://example.org:8443]. Путь, query, fragment и
// userinfo запрещены: Origin в браузере их не содержит.
func originList(name string) ([]string, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	origins := make([]string, 0, len(parts))
	for _, part := range parts {
		entry := strings.TrimSpace(part)
		if entry == "" {
			continue
		}
		u, err := url.Parse(entry)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" ||
			(u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
			return nil, fmt.Errorf("%s: invalid origin %q", name, entry)
		}
		origins = append(origins, strings.ToLower(u.Scheme+"://"+u.Host))
	}
	return origins, nil
}

// hostList разбирает список допустимых хостов загрузки. Поддерживаются
// точные имена и маска "*.domain"; схема, порт, путь и userinfo запрещены.
func hostList(name, fallback string) ([]string, error) {
	raw := valueOr(name, fallback)
	parts := strings.Split(raw, ",")
	hosts := make([]string, 0, len(parts))
	for _, part := range parts {
		entry := strings.ToLower(strings.TrimSpace(part))
		if entry == "" {
			continue
		}
		host := strings.TrimPrefix(entry, "*.")
		if entry == "*" || host == "" ||
			strings.ContainsAny(host, "/:@?#\\ \t") ||
			strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") ||
			strings.Contains(host, "..") {
			return nil, fmt.Errorf("%s: invalid host %q", name, part)
		}
		for _, r := range host {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '.' {
				return nil, fmt.Errorf("%s: invalid host %q", name, part)
			}
		}
		hosts = append(hosts, entry)
	}
	if len(hosts) == 0 {
		return nil, fmt.Errorf("%s must contain at least one host", name)
	}
	return hosts, nil
}

func positiveInt(name, fallback string) (int, error) {
	value := valueOr(name, fallback)
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return parsed, nil
}

func intRange(name, fallback string, min, max int) (int, error) {
	value := valueOr(name, fallback)
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < min || parsed > max {
		return 0, fmt.Errorf("%s must be between %d and %d", name, min, max)
	}
	return parsed, nil
}

func floatRange(name, fallback string, min, max float64) (float64, error) {
	value := valueOr(name, fallback)
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < min || parsed > max {
		return 0, fmt.Errorf("%s must be between %g and %g", name, min, max)
	}
	return parsed, nil
}
