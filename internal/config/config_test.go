package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseDotEnv(t *testing.T) {
	// Use keys no real environment is likely to define, and clean them up.
	const (
		kPlain    = "TEST_DOTENV_PLAIN"
		kQuoted   = "TEST_DOTENV_QUOTED"
		kSingle   = "TEST_DOTENV_SINGLE"
		kExported = "TEST_DOTENV_EXPORTED"
		kKept     = "TEST_DOTENV_KEPT"
	)
	t.Cleanup(func() {
		for _, k := range []string{kPlain, kQuoted, kSingle, kExported, kKept} {
			os.Unsetenv(k)
		}
	})
	t.Setenv(kKept, "from-process-env")

	src := strings.Join([]string{
		"# a comment",
		"",
		kPlain + "=value",
		`  ` + kQuoted + ` = "Sandbox <no-reply@localhost>"  `,
		kSingle + "='single quoted'",
		"export " + kExported + "=exported",
		kKept + "=from-dotenv",
		"not a valid line",
	}, "\n")

	n, err := parseDotEnv(strings.NewReader(src))
	if err != nil {
		t.Fatalf("parseDotEnv: %v", err)
	}
	if n != 4 {
		t.Fatalf("applied %d vars, want 4", n)
	}
	for k, want := range map[string]string{
		kPlain:    "value",
		kQuoted:   "Sandbox <no-reply@localhost>",
		kSingle:   "single quoted",
		kExported: "exported",
		kKept:     "from-process-env", // process env wins
	} {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestResolvePath(t *testing.T) {
	base := t.TempDir()

	tests := []struct {
		name, in, base, want string
	}{
		{"relative against dotenv dir", "./data/engine.db", base, filepath.Join(base, "data", "engine.db")},
		{"bare relative", "data", base, filepath.Join(base, "data")},
		{"absolute untouched", "/var/lib/engine/engine.db", base, "/var/lib/engine/engine.db"},
		{"empty stays empty", "", base, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolvePath(tt.in, tt.base); got != tt.want {
				t.Errorf("resolvePath(%q, %q) = %q, want %q", tt.in, tt.base, got, tt.want)
			}
		})
	}
}

// The point of the change: a relative ENGINE_DATA_DIR must resolve against the
// .env's directory, not the cwd, so the two invocation styles agree.
func TestLoadResolvesStorageAgainstDotEnv(t *testing.T) {
	for _, k := range []string{"ENGINE_DB_PATH", "ENGINE_DATA_DIR", "ENGINE_SKIP_DOTENV"} {
		old, had := os.LookupEnv(k)
		os.Unsetenv(k)
		t.Cleanup(func() {
			if had {
				os.Setenv(k, old)
			}
		})
	}

	dir := t.TempDir()
	env := "ENGINE_DB_PATH=./mydb/engine.db\nENGINE_DATA_DIR=./mydata\n"
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(env), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)

	cfg := Load()
	if want := filepath.Join(dir, "mydb", "engine.db"); cfg.DBPath != want {
		t.Errorf("DBPath = %q, want %q", cfg.DBPath, want)
	}
	if want := filepath.Join(dir, "mydata"); cfg.DataDir != want {
		t.Errorf("DataDir = %q, want %q", cfg.DataDir, want)
	}
}

func TestDotenvCandidatesStartWithCwd(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	cands := dotenvCandidates()
	if len(cands) == 0 || cands[0] != filepath.Join(wd, ".env") {
		t.Fatalf("first candidate = %q, want %q", cands[0], filepath.Join(wd, ".env"))
	}
	// The executable's parent is included so `cd bin && ./engine` finds it.
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	parent := filepath.Join(filepath.Dir(filepath.Dir(exe)), ".env")
	found := false
	for _, c := range cands {
		if c == parent {
			found = true
		}
	}
	if !found {
		t.Errorf("candidates %v do not include executable parent %q", cands, parent)
	}
}
