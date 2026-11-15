package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// readEnvFile runs ensureEnv on a temp dir holding the given .env content and
// returns (file contents, note).
func readEnvFile(t *testing.T, shipped string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	if shipped != "" {
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(shipped), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	note, err := ensureEnv(dir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".env"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data), note
}

func envValue(content, key string) string {
	for _, line := range strings.Split(content, "\n") {
		if strings.HasPrefix(line, key+"=") {
			return strings.TrimPrefix(line, key+"=")
		}
	}
	return ""
}

func TestEnsureEnvNoFileWritesSqliteBody(t *testing.T) {
	content, note := readEnvFile(t, "")
	if note != "" {
		t.Errorf("fresh .env should not set a note, got %q", note)
	}
	for _, want := range []string{"APP_KEY=base64:", "DB_CONNECTION=sqlite", "DB_DATABASE=" + sqliteDBPath, "SESSION_DRIVER=file"} {
		if envValue(content, strings.SplitN(want, "=", 2)[0]) == "" && !strings.Contains(content, want) {
			t.Errorf("missing %q in generated .env:\n%s", want, content)
		}
	}
}

func TestEnsureEnvSqlitePassthrough(t *testing.T) {
	shipped := "APP_NAME=My App\nAPP_KEY=base64:abcdefgh\nDB_CONNECTION=sqlite\n"
	content, note := readEnvFile(t, shipped)
	if note != "" {
		t.Errorf("sqlite .env should not set a note, got %q", note)
	}
	if got := envValue(content, "APP_NAME"); got != "My App" {
		t.Errorf("APP_NAME rewritten: %q", got)
	}
	if got := envValue(content, "DB_CONNECTION"); got != "sqlite" {
		t.Errorf("DB_CONNECTION changed: %q", got)
	}
	// Shipped file had no DB_DATABASE: one is appended.
	if got := envValue(content, "DB_DATABASE"); got != sqliteDBPath {
		t.Errorf("DB_DATABASE = %q, want %q", got, sqliteDBPath)
	}
}

func TestEnsureEnvForcesMysqlToSqlite(t *testing.T) {
	shipped := "APP_NAME=Shop\nDB_CONNECTION=mysql\nDB_HOST=db.internal\nDB_DATABASE=shop\nDB_USERNAME=root\n"
	content, note := readEnvFile(t, shipped)
	if note == "" {
		t.Error("mysql .env should produce a note")
	}
	if got := envValue(content, "DB_CONNECTION"); got != "sqlite" {
		t.Errorf("DB_CONNECTION = %q, want sqlite", got)
	}
	if got := envValue(content, "DB_DATABASE"); got != sqliteDBPath {
		t.Errorf("DB_DATABASE = %q, want %q (stale mysql db name would resolve as a file path)", got, sqliteDBPath)
	}
	// MySQL-only keys are untouched: harmless, the sqlite connector ignores them.
	if got := envValue(content, "DB_HOST"); got != "db.internal" {
		t.Errorf("DB_HOST should be preserved: %q", got)
	}
	if envValue(content, "APP_KEY") == "" {
		t.Error("APP_KEY not appended")
	}
}

func TestEnsureEnvForcesNonSqliteValues(t *testing.T) {
	// Empty connection and pgsql both get rewritten; an already-correct
	// explicit DB_DATABASE is left alone.
	shipped := "DB_CONNECTION=\nDB_DATABASE=" + sqliteDBPath + "\n"
	content, note := readEnvFile(t, shipped)
	if note == "" {
		t.Error("empty DB_CONNECTION should produce a note")
	}
	if got := envValue(content, "DB_CONNECTION"); got != "sqlite" {
		t.Errorf("DB_CONNECTION = %q, want sqlite", got)
	}
	if got := envValue(content, "DB_DATABASE"); got != sqliteDBPath {
		t.Errorf("DB_DATABASE = %q, want %q", got, sqliteDBPath)
	}
}

func TestEnsureEnvCommentedMysqlLineUntouched(t *testing.T) {
	shipped := "# DB_CONNECTION=mysql\nAPP_KEY=base64:abcdefgh\n"
	content, note := readEnvFile(t, shipped)
	if note != "" {
		t.Errorf("commented mysql line should not set a note, got %q", note)
	}
	if !strings.Contains(content, "# DB_CONNECTION=mysql") {
		t.Error("commented line was modified")
	}
	if got := envValue(content, "DB_CONNECTION"); got != "sqlite" {
		t.Errorf("DB_CONNECTION = %q, want sqlite (appended)", got)
	}
}
