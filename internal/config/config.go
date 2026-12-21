package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Config struct {
	Env            string
	HTTPAddr       string
	DatabaseURL    string
	LogLevel       string
	AutoMigrate    bool
	WorkerMaxTries int
	WorkerQueues   int

	RateLimitRPS   float64
	RateLimitBurst int
	PresignTTL     time.Duration

	S3Endpoint       string
	S3PublicEndpoint string
	S3Region         string
	S3Bucket         string
	S3AccessKey      string
	S3SecretKey      string
	S3ForcePathStyle bool

	SMTP SMTPConfig

	LLMProvider     string
	ErrorWebhookURL string
}

type SMTPConfig struct {
	Host     string
	Port     int
	User     string
	Password string
	From     string
}

// Load reads configuration from environment variables and Docker secret files (*_FILE).
// *_FILE variables take precedence so production secrets never live in plain env vars or git.
func Load() (Config, error) {
	cfg := Config{
		Env:              strings.ToLower(getEnv("APP_ENV", "development")),
		HTTPAddr:         getEnv("HTTP_ADDR", ":8080"),
		DatabaseURL:      getSecret("DATABASE_URL"),
		LogLevel:         strings.ToLower(getEnv("LOG_LEVEL", "info")),
		AutoMigrate:      getEnvBool("AUTO_MIGRATE", false),
		WorkerMaxTries:   getEnvInt("WORKER_MAX_ATTEMPTS", 3),
		WorkerQueues:     getEnvInt("WORKER_CONCURRENCY", 4),
		RateLimitRPS:     getEnvFloat("RATE_LIMIT_RPS", 10),
		RateLimitBurst:   getEnvInt("RATE_LIMIT_BURST", 20),
		PresignTTL:       getEnvDuration("PRESIGN_TTL", 5*time.Minute),
		S3Endpoint:       os.Getenv("S3_ENDPOINT"),
		S3PublicEndpoint: os.Getenv("S3_PUBLIC_ENDPOINT"),
		S3Region:         getEnv("S3_REGION", "us-east-1"),
		S3Bucket:         os.Getenv("S3_BUCKET"),
		S3AccessKey:      getSecret("S3_ACCESS_KEY"),
		S3SecretKey:      getSecret("S3_SECRET_KEY"),
		S3ForcePathStyle: getEnvBool("S3_FORCE_PATH_STYLE", false),
		SMTP: SMTPConfig{
			Host:     os.Getenv("SMTP_HOST"),
			Port:     getEnvInt("SMTP_PORT", 587),
			User:     os.Getenv("SMTP_USER"),
			Password: getSecret("SMTP_PASSWORD"),
			From:     os.Getenv("SMTP_FROM"),
		},
		LLMProvider:     strings.ToLower(getEnv("LLM_PROVIDER", "fake")),
		ErrorWebhookURL: getSecret("ERROR_WEBHOOK_URL"),
	}
	if cfg.DatabaseURL == "" {
		return Config{}, fmt.Errorf("DATABASE_URL (or DATABASE_URL_FILE) is required")
	}
	if cfg.S3Bucket == "" {
		return Config{}, fmt.Errorf("S3_BUCKET is required")
	}
	if cfg.WorkerMaxTries < 1 {
		return Config{}, fmt.Errorf("WORKER_MAX_ATTEMPTS must be >= 1")
	}
	if cfg.RateLimitRPS <= 0 {
		return Config{}, fmt.Errorf("RATE_LIMIT_RPS must be > 0")
	}
	if cfg.RateLimitBurst < 1 {
		return Config{}, fmt.Errorf("RATE_LIMIT_BURST must be >= 1")
	}
	return cfg, nil
}

// getSecret checks KEY_FILE (Docker secret path) before falling back to KEY.
func getSecret(key string) string {
	if path := strings.TrimSpace(os.Getenv(key + "_FILE")); path != "" {
		b, err := os.ReadFile(path)
		if err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return strings.TrimSpace(os.Getenv(key))
}

func getEnv(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return fallback
	}
	return n
}

func getEnvFloat(key string, fallback float64) float64 {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return fallback
	}
	return f
}

func getEnvBool(key string, fallback bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return fallback
	}
	return b
}

func getEnvDuration(key string, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return fallback
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return fallback
	}
	return d
}
