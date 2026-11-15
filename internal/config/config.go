// Package config loads engine configuration from the environment.
//
// Values come from, in order of precedence:
//
//  1. the process environment (a container's env_file, `KEY=val ./engine`, ...)
//  2. the first .env found in the working directory, the executable's
//     directory, or the executable's parent directory
//
// The .env lookup makes the binary independent of where it was started from:
// `./bin/engine` (cwd = engine/) and `cd bin && ./engine` (cwd = engine/bin/)
// both pick up engine/.env. Relative storage paths are resolved against that
// .env's directory, so "./data" means the same thing either way.
package config

import (
	"bufio"
	"io"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	// SandboxBindHost is the interface sandbox ports are published on. Empty
	// means "auto": loopback on a bare host, the container network gateway
	// inside a container (so probes and the web preview proxy can reach it).
	SandboxBindHost string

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

	// Storefront merchandising sync (see internal/merchsync): pull names,
	// prices, thumbnails and active flags from the cyamoon backend into
	// SQLite. Empty URL or token disables the loop.
	CyamoonURL        string
	CyamoonSyncToken  string
	MerchSyncInterval time.Duration
	MerchSyncTimeout  time.Duration
}

func Load() *Config {
	dotenvDir := loadDotEnv()

	cfg := &Config{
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
		SandboxBindHost:  getStr("SANDBOX_BIND_HOST", ""),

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

		CyamoonURL:        getStr("CYAMOON_URL", ""),
		CyamoonSyncToken:  getStr("CYAMOON_SYNC_TOKEN", ""),
		MerchSyncInterval: getDur("MERCH_SYNC_INTERVAL", 5*time.Minute),
		MerchSyncTimeout:  getDur("MERCH_SYNC_TIMEOUT", 5*time.Second),
	}

	// Resolve the two storage paths exactly once, here. Everything downstream
	// (DB, sandbox work dirs, export tarballs, host bind mounts) derives from
	// them, and a relative path would otherwise mean "relative to the cwd" —
	// the reason `./bin/engine` and `cd bin && ./engine` used two databases.
	cfg.DBPath = resolvePath(cfg.DBPath, dotenvDir)
	cfg.DataDir = resolvePath(cfg.DataDir, dotenvDir)

	return cfg
}

// resolvePath makes p absolute, resolving a relative p against base (the
// directory of the loaded .env, or the cwd when there is none).
func resolvePath(p, base string) string {
	if p == "" {
		return p
	}
	if !filepath.IsAbs(p) {
		if base == "" {
			if wd, err := os.Getwd(); err == nil {
				base = wd
			}
		}
		p = filepath.Join(base, p)
	}
	if abs, err := filepath.Abs(p); err == nil {
		return abs
	}
	return p
}

// dotenvCandidates lists where a .env is looked for, in order of precedence.
//
// The cwd comes first so `go run ./cmd/engine` (which puts the binary in a
// temp dir) still finds the project's .env; the executable's own directory and
// its parent cover `./bin/engine` and `cd bin && ./engine`, which differ only
// in cwd.
func dotenvCandidates() []string {
	var dirs []string
	if wd, err := os.Getwd(); err == nil {
		dirs = append(dirs, wd)
	}
	if exe, err := os.Executable(); err == nil {
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		dir := filepath.Dir(exe)
		dirs = append(dirs, dir, filepath.Dir(dir))
	}

	out := make([]string, 0, len(dirs))
	seen := make(map[string]bool, len(dirs))
	for _, d := range dirs {
		if d == "" || seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, filepath.Join(d, ".env"))
	}
	return out
}

// loadDotEnv applies the first .env it finds and returns the directory it
// lives in ("" when none was found). Variables already present in the process
// environment win, so an explicit ENGINE_DB_PATH=... or a container env_file
// always takes precedence. Set ENGINE_SKIP_DOTENV=1 to disable the lookup.
func loadDotEnv() string {
	if v := os.Getenv("ENGINE_SKIP_DOTENV"); v != "" {
		if b, err := strconv.ParseBool(v); err == nil && b {
			return ""
		}
	}
	for _, path := range dotenvCandidates() {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		n, err := parseDotEnv(f)
		f.Close()
		if err != nil {
			log.Printf("config: %s: %v", path, err)
		}
		log.Printf("config: loaded %s (%d vars)", path, n)
		return filepath.Dir(path)
	}
	return ""
}

// parseDotEnv applies KEY=VALUE lines to the environment without overwriting
// anything already set. It understands blank lines, `#` comments, an optional
// `export ` prefix, and single- or double-quoted values.
func parseDotEnv(r io.Reader) (int, error) {
	sc := bufio.NewScanner(r)
	applied := 0
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")

		key, val, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		val = strings.TrimSpace(val)
		if key == "" || strings.ContainsAny(key, " \t") {
			continue
		}
		if len(val) >= 2 {
			if q := val[0]; (q == '"' || q == '\'') && val[len(val)-1] == q {
				val = val[1 : len(val)-1]
			}
		}
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		if err := os.Setenv(key, val); err != nil {
			continue
		}
		applied++
	}
	return applied, sc.Err()
}

// InContainer reports whether the process is running inside a container.
func InContainer() bool {
	for _, marker := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(marker); err == nil {
			return true
		}
	}
	return false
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
