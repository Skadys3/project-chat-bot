package config

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/joho/godotenv"
)

const (
	// BootstrapPasswordFile — файл с временным паролем администратора.
	// Создаётся при первом запуске и удаляется после смены пароля.
	BootstrapPasswordFile = ".admin-bootstrap-password"
)

// RemoveBootstrapPassword удаляет файл временного пароля. Отсутствие файла
// ошибкой не считается: пароль мог быть задан через ADMIN_PASSWORD.
func RemoveBootstrapPassword() error {
	if err := os.Remove(BootstrapPasswordFile); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

type Config struct {
	MaxBotToken          string
	DBPath               string
	DBPassword           string
	ListenAddr           string
	SessionTTL           time.Duration
	CookieSecure         bool
	HistoryRetentionDays int
	SchedulerInterval    time.Duration
	SendConcurrency      int
	MaxUploadMB          int
	AdminUsername        string
	AdminPassword        string
}

func Load() (Config, error) {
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
	if cfg.MaxBotToken, err = required("MAX_BOT_TOKEN"); err != nil {
		return Config{}, err
	}
	if cfg.DBPassword, err = required("DB_PASSWORD"); err != nil {
		return Config{}, err
	}

	cfg.DBPath = valueOr("DB_PATH", "db/eho.db")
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
	if cfg.HistoryRetentionDays, err = positiveInt("HISTORY_RETENTION_DAYS", "14"); err != nil {
		return Config{}, err
	}
	if cfg.SendConcurrency, err = positiveInt("SEND_CONCURRENCY", "3"); err != nil {
		return Config{}, err
	}
	if cfg.MaxUploadMB, err = positiveInt("MAX_UPLOAD_MB", "250"); err != nil {
		return Config{}, err
	}

	cfg.AdminPassword = strings.TrimSpace(os.Getenv("ADMIN_PASSWORD"))
	if cfg.AdminPassword == "CHANGE_ME" {
		cfg.AdminPassword = ""
	}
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

func positiveInt(name, fallback string) (int, error) {
	value := valueOr(name, fallback)
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return parsed, nil
}
