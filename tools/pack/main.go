package main

import (
	"archive/zip"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	defaultPackage   = "./releases/iq-guard-0.3.20.s2plugin"
	defaultPublisher = "./publisher-config.yaml"
	manifestName     = "manifest.json"
	signatureName    = "signature.json"
	maxFiles         = 512
	maxUpload        = 128 << 20
	maxExtracted     = 256 << 20
)

var runtimePaths = []string{"runtimes/linux-amd64/iqguard", "runtimes/linux-arm64/iqguard"}
var requiredAssets = []string{"assets/worker.tar.gz", "assets/runtime-amd64.json", "assets/runtime-arm64.json"}

// The installer loads the complete manifest and verifies every declared file.
type manifestSignature struct {
	Algorithm string `json:"algorithm"`
	KeyID     string `json:"key_id"`
	Signature string `json:"signature"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("pack", flag.ContinueOnError)
	key := flags.String("key", "", "existing IQ Guard Ed25519 private key file")
	root := flags.String("root", ".", "source and staged runtimes")
	output := flags.String("out", defaultPackage, "single published plugin package")
	publisher := flags.String("public-config", defaultPublisher, "existing publisher trust configuration, checked without writing it")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *key == "" || !strings.HasSuffix(*output, ".s2plugin") {
		return fmt.Errorf("-key and an .s2plugin output path are required")
	}
	if err := pack(*root, *key, *publisher, *output); err != nil {
		return err
	}
	fmt.Println("Signed and verified:", *output)
	return nil
}

func signingKey(keyPath, publisherPath string) (ed25519.PrivateKey, string, error) {
	keyBytes, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, "", err
	}
	if len(keyBytes) != ed25519.PrivateKeySize {
		return nil, "", fmt.Errorf("invalid Ed25519 private key length")
	}
	key := ed25519.PrivateKey(keyBytes)
	public := key.Public().(ed25519.PublicKey)
	publicHash := sha256.Sum256(public)
	keyID := "iqguard-" + hex.EncodeToString(publicHash[:6])
	publisherBytes, err := os.ReadFile(publisherPath)
	if err != nil {
		return nil, "", err
	}
	var publisher struct {
		Plugins struct {
			TrustedPublishers map[string]string `yaml:"trusted_publishers"`
		} `yaml:"plugins"`
	}
	if err := yaml.Unmarshal(publisherBytes, &publisher); err != nil {
		return nil, "", fmt.Errorf("read trusted publishers: %w", err)
	}
	if strings.TrimSpace(publisher.Plugins.TrustedPublishers[keyID]) != base64.StdEncoding.EncodeToString(public) {
		return nil, "", fmt.Errorf("signing key does not match the existing IQ Guard publisher trust configuration")
	}
	return key, keyID, nil
}

func packagePaths(root string) ([]string, error) {
	paths := append([]string{}, runtimePaths...)
	paths = append(paths, requiredAssets...)
	if err := filepath.WalkDir(filepath.Join(root, "ui"), func(p string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		relative = filepath.ToSlash(relative)
		if !entry.Type().IsRegular() || !fs.ValidPath(relative) || strings.ContainsAny(relative, "\\:\x00") {
			return fmt.Errorf("invalid UI asset path: %s", relative)
		}
		switch filepath.Ext(relative) {
		case ".html", ".js", ".css", ".png", ".jpg", ".jpeg", ".webp", ".svg", ".ico", ".woff", ".woff2":
			paths = append(paths, relative)
		default:
			return fmt.Errorf("unexpected file in packaged UI directory: %s", relative)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if len(paths)+2 > maxFiles {
		return nil, fmt.Errorf("too many files for the plugin installer")
	}
	return paths, nil
}

func pack(root, keyPath, publisherPath, output string) error {
	key, keyID, err := signingKey(keyPath, publisherPath)
	if err != nil {
		return err
	}
	manifestBytes, err := os.ReadFile(filepath.Join(root, "manifest.source.json"))
	if err != nil {
		return err
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil || manifest == nil {
		return fmt.Errorf("invalid source manifest")
	}
	paths, err := packagePaths(root)
	if err != nil {
		return err
	}
	hashes := make(map[string]string, len(paths))
	contents := make(map[string][]byte, len(paths)+2)
	var extractedBytes int64
	for _, name := range paths {
		fullPath := filepath.Join(root, filepath.FromSlash(name))
		info, err := os.Lstat(fullPath)
		if err != nil {
			return err
		}
		extractedBytes += info.Size()
		if !info.Mode().IsRegular() || info.Size() == 0 || extractedBytes > maxExtracted {
			return fmt.Errorf("invalid or too large package file: %s", name)
		}
		data, err := os.ReadFile(fullPath)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(data)
		hashes[name] = hex.EncodeToString(digest[:])
		contents[name] = data
	}
	for _, required := range []string{"ui/index.html", "ui/iq/app.js", "ui/login/app.js", "ui/login/account-import.js"} {
		if _, ok := hashes[required]; !ok {
			return fmt.Errorf("missing combined UI asset: %s", required)
		}
	}
	manifest["files"], err = json.Marshal(hashes)
	if err != nil {
		return err
	}
	manifestBytes, err = json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	manifestBytes = append(manifestBytes, '\n')
	contents[manifestName] = manifestBytes
	signature := manifestSignature{
		Algorithm: "ed25519",
		KeyID:     keyID,
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifestBytes)),
	}
	signatureBytes, err := json.MarshalIndent(signature, "", "  ")
	if err != nil {
		return err
	}
	contents[signatureName] = append(signatureBytes, '\n')
	if extractedBytes+int64(len(contents[manifestName])+len(contents[signatureName])) > maxExtracted {
		return fmt.Errorf("package exceeds the default extraction limit")
	}

	outputDir := filepath.Dir(output)
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return fmt.Errorf("create package output directory: %w", err)
	}
	file, err := os.CreateTemp(outputDir, ".iq-guard-*.s2plugin.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	writeErr := writeZip(file, contents)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	if err := verifyZip(file.Name(), key.Public().(ed25519.PublicKey), keyID); err != nil {
		return err
	}
	return os.Rename(file.Name(), output)
}

func writeZip(dst io.Writer, contents map[string][]byte) error {
	writer := zip.NewWriter(dst)
	keys := make([]string, 0, len(contents))
	for name := range contents {
		keys = append(keys, name)
	}
	sort.Strings(keys)
	for _, name := range keys {
		header := &zip.FileHeader{Name: name, Method: zip.Deflate}
		header.SetModTime(time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC))
		header.SetMode(0644)
		for _, runtimePath := range runtimePaths {
			if name == runtimePath {
				header.SetMode(0755)
			}
		}
		entry, err := writer.CreateHeader(header)
		if err != nil {
			return err
		}
		if _, err = entry.Write(contents[name]); err != nil {
			return err
		}
	}
	return writer.Close()
}

func verifyZip(output string, public ed25519.PublicKey, keyID string) error {
	info, err := os.Stat(output)
	if err != nil {
		return err
	}
	if info.Size() > maxUpload {
		return fmt.Errorf("package exceeds the default upload limit")
	}
	archive, err := zip.OpenReader(output)
	if err != nil {
		return err
	}
	defer archive.Close()
	if len(archive.File) == 0 || len(archive.File) > maxFiles {
		return fmt.Errorf("invalid archive file count")
	}
	hashes := make(map[string]string, len(archive.File))
	var manifestBytes, signatureBytes []byte
	var extracted uint64
	for _, file := range archive.File {
		if _, duplicate := hashes[file.Name]; duplicate || !file.Mode().IsRegular() {
			return fmt.Errorf("invalid archive entry: %s", file.Name)
		}
		extracted += file.UncompressedSize64
		if extracted > maxExtracted {
			return fmt.Errorf("package exceeds the default extraction limit")
		}
		data, err := readZipFile(file)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(data)
		hashes[file.Name] = hex.EncodeToString(digest[:])
		switch file.Name {
		case manifestName:
			manifestBytes = data
		case signatureName:
			signatureBytes = data
		}
	}
	var signature manifestSignature
	if err := json.Unmarshal(signatureBytes, &signature); err != nil {
		return fmt.Errorf("invalid package signature file: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(signature.Signature)
	if err != nil || signature.Algorithm != "ed25519" || signature.KeyID != keyID || !ed25519.Verify(public, manifestBytes, sig) {
		return fmt.Errorf("archive manifest signature verification failed")
	}
	var manifest struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		return err
	}
	delete(hashes, manifestName)
	delete(hashes, signatureName)
	if len(hashes) != len(manifest.Files) {
		return fmt.Errorf("archive file count does not match the manifest")
	}
	for name, expected := range manifest.Files {
		if actual, present := hashes[name]; !present || actual != expected {
			return fmt.Errorf("archive file missing or hash mismatch: %s", name)
		}
	}
	return nil
}

func readZipFile(file *zip.File) ([]byte, error) {
	reader, err := file.Open()
	if err != nil {
		return nil, err
	}
	defer reader.Close()
	return io.ReadAll(reader)
}
