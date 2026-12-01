package managed

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPinnedAlpineExtraction(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("fixture cached on Windows build host")
	}
	cache := filepath.Clean(filepath.Join("..", "..", "..", ".tools", "runtime-apk", "x86_64"))
	manifestPath := filepath.Join("..", "..", "..", "assets", "runtime-amd64.json")
	raw, e := os.ReadFile(manifestPath)
	if e != nil {
		t.Skip("runtime lock absent")
	}
	var manifest runtimeManifest
	if json.Unmarshal(raw, &manifest) != nil {
		t.Fatal("bad lock")
	}
	for _, p := range manifest.Packages {
		if p.Name != "nodejs" {
			continue
		}
		name := p.URL[strings.LastIndex(p.URL, "/")+1:]
		source := filepath.Join(cache, name)
		if _, e = os.Stat(source); e != nil {
			t.Skip("verified apk cache absent")
		}
		target := t.TempDir()
		if e = extractAPK(source, target); e != nil {
			t.Fatalf("%s: %v", p.Name, e)
		}
	}
}
func TestBootstrapRejectsUnexpectedSource(t *testing.T) {
	d := t.TempDir()
	path := filepath.Join(d, "manifest.json")
	os.WriteFile(path, []byte(`{"packages":[{"name":"test","url":"http://example.test/test.apk","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}]}`), 0600)
	if bootstrap(context.Background(), path, filepath.Join(d, "target"), filepath.Join(d, "cache"), func(string) {}) == nil {
		t.Fatal("untrusted source accepted")
	}
}
