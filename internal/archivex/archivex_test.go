package archivex

import (
	"archive/tar"
	"archive/zip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTarDirRoundTrip(t *testing.T) {
	root := t.TempDir()
	mk := func(rel, body string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("public/index.php", "hello")
	mk(".env", "APP_KEY=secret\n") // dotfiles must survive
	mk("storage/logs/laravel.log", "log line")

	out := t.TempDir()
	tarf, err := os.Create(filepath.Join(out, "t.tar"))
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(tarf)
	if err := TarDir(root, tw); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	tarf.Close()

	r, err := os.Open(tarf.Name())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	names := map[string]string{}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		names[hdr.Name] = string(b)
	}
	if names["public/index.php"] != "hello" || names[".env"] != "APP_KEY=secret\n" {
		t.Fatalf("round trip mismatch: %v", names)
	}
	if _, ok := names["storage/logs/laravel.log"]; !ok {
		t.Fatal("nested dir missing")
	}
}

func TestUnzipAndEscapeRejection(t *testing.T) {
	zipPath := filepath.Join(t.TempDir(), "t.zip")
	zf, _ := os.Create(zipPath)
	zw := zip.NewWriter(zf)
	w, _ := zw.Create("app/public/index.php")
	w.Write([]byte("hi"))
	evil, _ := zw.Create("../escape.txt")
	evil.Write([]byte("nope"))
	zw.Close()
	zf.Close()

	dest := t.TempDir()
	if err := Unzip(zipPath, dest); err == nil || !strings.Contains(err.Error(), "escapes") {
		t.Fatalf("expected escape rejection, got %v", err)
	}

	// clean zip
	zf2, _ := os.Create(zipPath)
	zw2 := zip.NewWriter(zf2)
	w2, _ := zw2.Create("app/public/index.php")
	w2.Write([]byte("hi"))
	zw2.Close()
	zf2.Close()

	if err := Unzip(zipPath, dest); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dest, "app", "public", "index.php"))
	if err != nil || string(b) != "hi" {
		t.Fatalf("unzip mismatch: %v %q", err, b)
	}
}
