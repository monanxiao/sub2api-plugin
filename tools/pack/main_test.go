package main

import (
	"archive/zip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"iqguard/internal/guard"
)

type packFixture struct {
	root, key, publisher, output string
	public                       ed25519.PublicKey
	keyID                        string
}

func newFixture(t *testing.T) packFixture {
	t.Helper()
	root := t.TempDir()
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	publicDigest := sha256.Sum256(public)
	f := packFixture{
		root:      root,
		key:       filepath.Join(root, "signing.ed25519"),
		publisher: filepath.Join(root, "publisher-config.yaml"),
		output:    filepath.Join(root, "combined.s2plugin"),
		public:    public,
		keyID:     "iqguard-" + hex.EncodeToString(publicDigest[:6]),
	}
	f.write(t, "signing.ed25519", private)
	f.write(t, "publisher-config.yaml", []byte(fmt.Sprintf("plugins:\n  trusted_publishers:\n    %s: %q\n", f.keyID, base64.StdEncoding.EncodeToString(public))))
	manifest, err := os.ReadFile("../../manifest.source.json")
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, "manifest.source.json", manifest)
	for _, paths := range [][]string{runtimePaths, requiredAssets, {"ui/index.html", "ui/iq/app.js", "ui/login/app.js", "ui/login/account-import.js", "ui/login/style.css", "ui/totp/totp.js", "ui/totp/app.js", "ui/totp/style.css"}} {
		for _, name := range paths {
			f.write(t, name, []byte("fixture: "+name))
		}
	}
	return f
}

func (f packFixture) write(t *testing.T, name string, contents []byte) {
	t.Helper()
	path := filepath.Join(f.root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
}

func (f packFixture) contents(t *testing.T) map[string][]byte {
	t.Helper()
	archive, err := zip.OpenReader(f.output)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	files := make(map[string][]byte, len(archive.File))
	for _, entry := range archive.File {
		data, err := readZipFile(entry)
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name] = data
	}
	return files
}

func TestCombinedPackageKeepsIQGuardIdentityAndSignsAllAssets(t *testing.T) {
	f := newFixture(t)
	publisher, err := os.ReadFile(f.publisher)
	if err != nil {
		t.Fatal(err)
	}
	f.write(t, "runtimes/windows-amd64/iqguard.exe", []byte("development binary"))
	f.write(t, "login-worker/config.json", []byte("local config fixture"))
	t.Chdir(f.root)
	f.output = filepath.Join(f.root, "releases", "iq-guard-"+guard.Version+".s2plugin")
	if err := run([]string{"-key", f.key}); err != nil {
		t.Fatal(err)
	}
	files := f.contents(t)
	var manifest struct {
		ID           string              `json:"id"`
		Version      string              `json:"version"`
		Files        map[string]string   `json:"files"`
		Capabilities []map[string]string `json:"capabilities"`
		Requires     struct {
			Tested []string `json:"tested_sub2api_versions"`
		} `json:"requires"`
	}
	if err := json.Unmarshal(files[manifestName], &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ID != "local.iq-guard" || manifest.Version != guard.Version || len(manifest.Requires.Tested) != 0 {
		t.Fatalf("incorrect release identity: %+v", manifest)
	}
	if got := manifest.Capabilities; len(got) != 1 || got[0]["id"] != "openai.oauth.outbound_transport.v1" || got[0]["platform"] != "openai" || got[0]["account_type"] != "oauth" {
		t.Fatalf("host capability changed: %v", got)
	}
	if got := len(files); got != len(manifest.Files)+2 {
		t.Fatalf("unexpected archive files: %d", got)
	}
	for _, name := range append(append([]string{}, requiredAssets...), "ui/iq/app.js", "ui/login/app.js", "ui/login/style.css", "ui/totp/totp.js", "ui/totp/app.js", "ui/totp/style.css") {
		if manifest.Files[name] == "" || len(files[name]) == 0 {
			t.Errorf("missing packaged asset: %s", name)
		}
	}
	for _, absent := range []string{"runtimes/windows-amd64/iqguard.exe", "login-worker/config.json", "signing.ed25519", "publisher-config.yaml"} {
		if _, ok := files[absent]; ok {
			t.Errorf("unexpected packaged file: %s", absent)
		}
	}
	var signature manifestSignature
	if err := json.Unmarshal(files[signatureName], &signature); err != nil {
		t.Fatal(err)
	}
	decoded, err := base64.StdEncoding.DecodeString(signature.Signature)
	if err != nil || signature.KeyID != f.keyID || !ed25519.Verify(f.public, files[manifestName], decoded) {
		t.Fatal("archive manifest is not signed by the configured publisher")
	}
	after, err := os.ReadFile(f.publisher)
	if err != nil || string(after) != string(publisher) {
		t.Fatal("publisher trust configuration was changed")
	}
}

func TestPackRejectsUntrustedKeyAndMissingModuleAssets(t *testing.T) {
	t.Run("wrong signing key", func(t *testing.T) {
		f := newFixture(t)
		_, other, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		f.write(t, "signing.ed25519", other)
		if err := pack(f.root, f.key, f.publisher, f.output); err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("untrusted signing key accepted: %v", err)
		}
		if _, err := os.Stat(f.output); !os.IsNotExist(err) {
			t.Fatalf("unexpected output after rejected key: %v", err)
		}
	})
	t.Run("missing module", func(t *testing.T) {
		f := newFixture(t)
		if err := os.Remove(filepath.Join(f.root, "ui", "login", "app.js")); err != nil {
			t.Fatal(err)
		}
		if err := pack(f.root, f.key, f.publisher, f.output); err == nil || !strings.Contains(err.Error(), "ui/login/app.js") {
			t.Fatalf("incomplete UI accepted: %v", err)
		}
		if _, err := os.Stat(f.output); !os.IsNotExist(err) {
			t.Fatalf("unexpected output after missing module: %v", err)
		}
	})
}

func TestVerifyZipDetectsChangedPackagedFile(t *testing.T) {
	f := newFixture(t)
	if err := pack(f.root, f.key, f.publisher, f.output); err != nil {
		t.Fatal(err)
	}
	files := f.contents(t)
	files["ui/login/app.js"] = []byte("different fixture payload")
	bad := filepath.Join(f.root, "changed.s2plugin")
	file, err := os.Create(bad)
	if err != nil {
		t.Fatal(err)
	}
	writeErr := writeZip(file, files)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatalf("writing changed package fixture: %v, %v", writeErr, closeErr)
	}
	if err := verifyZip(bad, f.public, f.keyID); err == nil || !strings.Contains(err.Error(), "hash mismatch: ui/login/app.js") {
		t.Fatalf("modified file accepted: %v", err)
	}
}
