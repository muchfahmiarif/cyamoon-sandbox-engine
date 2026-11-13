// Package config loads engine configuration from the environment.
package config

import (
	"log"
	"os"
	"strconv"
	"time"
)

type Config struct {
	HTTPAddr      string
	PublicBaseURL string
	BaseDomain    string // wildcard suffix for sandbox URLs

	NodeName  string
	MaxActive int

	SandboxMemoryMB   int
	SandboxCPUs       float64
	SandboxPids       int
	SandboxTTLMinutes int
	SweepInterval     time.Duration

	DBPath  string
	DataDir string

	DockerRuntime    string
	SandboxBaseImage string

	S4Endpoint  string
	S4Bucket    string
	S4AccessKey string
	S4SecretKey string
	S4UseSSL    bool
	S4Region    string

	ExportTTLDays    int
	ExportPresignTTL time.Duration
	PaywallEnforced  bool

	SMTPHost string
	SMTPPort int
	SMTPUser string
	SMTPPass string
	MailFrom string

	DemoUserEmail string
	DemoAPIToken  string
}

func Load() *Config {
	return &Config{
		HTTPAddr:      getStr("ENGINE_HTTP_ADDR", ":8080"),
		PublicBaseURL: getStr("PUBLIC_BASE_URL", "http://localhost:8080"),
		BaseDomain:    getStr("BASE_DOMAIN", "sandbox.localhost"),

		NodeName:  getStr("NODE_NAME", "node-1"),
		MaxActive: getInt("MAX_ACTIVE", 8),

		SandboxMemoryMB:   getInt("SANDBOX_MEMORY_MB", 140),
		SandboxCPUs:       getFloat("SANDBOX_CPUS", 0.25),
		SandboxPids:       getInt("SANDBOX_PIDS", 40),
		SandboxTTLMinutes: getInt("SANDBOX_TTL_MINUTES", 30),
		SweepInterval:     getDur("SWEEP_INTERVAL", 30*time.Second),

		DBPath:  getStr("ENGINE_DB_PATH", "./data/engine.db"),
		DataDir: getStr("ENGINE_DATA_DIR", "./data"),

		DockerRuntime:    getStr("DOCKER_RUNTIME", "runsc"),
		SandboxBaseImage: getStr("SANDBOX_BASE_IMAGE", "sandbox-base:latest"),

		S4Endpoint:  getStr("S4_ENDPOINT", ""),
		S4Bucket:    getStr("S4_BUCKET", ""),
		S4AccessKey: getStr("S4_ACCESS_KEY", ""),
		S4SecretKey: getStr("S4_SECRET_KEY", ""),
		S4UseSSL:    getBool("S4_USE_SSL", true),
		S4Region:    getStr("S4_REGION", ""),

		ExportTTLDays:    getInt("EXPORT_TTL_DAYS", 7),
		ExportPresignTTL: getDur("EXPORT_PRESIGN_TTL", 15*time.Minute),
		PaywallEnforced:  getBool("PAYWALL_ENFORCED", false),

		SMTPHost: getStr("SMTP_HOST", ""),
		SMTPPort: getInt("SMTP_PORT", 587),
		SMTPUser: getStr("SMTP_USER", ""),
		SMTPPass: getStr("SMTP_PASS", ""),
		MailFrom: getStr("MAIL_FROM", "Sandbox <no-reply@localhost>"),

		DemoUserEmail: getStr("DEMO_USER_EMAIL", "demo@example.com"),
		DemoAPIToken:  getStr("DEMO_API_TOKEN", ""),
	}
}

func getStr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func getInt(key string, def int) int {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		log.Printf("config: %s=%q is not an integer, using default %d", key, v, def)
		return def
	}
	return n
}

func getFloat(key string, def float64) float64 {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		log.Printf("config: %s=%q is not a number, using default %v", key, v, def)
		return def
	}
	return f
}

func getBool(key string, def bool) bool {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		log.Printf("config: %s=%q is not a boolean, using default %v", key, v, def)
		return def
	}
	return b
}

func getDur(key string, def time.Duration) time.Duration {
	v := os.Getenv(key)
	if v == "" {
		return def
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		log.Printf("config: %s=%q is not a duration, using default %s", key, v, def)
		return def
	}
	return d
}
