package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type manifest struct {
	Arch, Loader, Node, Chromium string
	Packages                     []struct{ Name, URL, SHA256 string }
}

type fileEntry struct {
	kind       byte
	mode       int64
	link       string
	machine    elf.Machine
	interp     string
	needed     []string
	searchDirs []string
}

func elfEntry(file io.Reader, size int64, mode int64) (fileEntry, error) {
	e := fileEntry{kind: tar.TypeReg, mode: mode}
	if size < 4 {
		return e, nil
	}
	var magic [4]byte
	if _, err := io.ReadFull(file, magic[:]); err != nil {
		return e, err
	}
	if string(magic[:]) != "\x7fELF" {
		return e, nil
	}
	data := make([]byte, size)
	copy(data, magic[:])
	if _, err := io.ReadFull(file, data[4:]); err != nil {
		return e, err
	}
	binary, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return e, err
	}
	defer binary.Close()
	e.machine = binary.Machine
	for _, program := range binary.Progs {
		if program.Type == elf.PT_INTERP {
			interp, err := io.ReadAll(program.Open())
			if err != nil {
				return e, err
			}
			e.interp = strings.TrimRight(string(interp), "\x00")
		}
	}
	e.needed, err = binary.ImportedLibraries()
	if err != nil {
		return e, err
	}
	e.searchDirs, err = binary.DynString(elf.DT_RUNPATH)
	if len(e.searchDirs) == 0 && err == nil {
		e.searchDirs, err = binary.DynString(elf.DT_RPATH)
	}
	return e, err
}

// Read each gzip member independently, matching the extraction order on Linux.
func inventory(apk io.Reader, files map[string]fileEntry) (int64, error) {
	stream := bufio.NewReader(apk)
	var total int64
	for {
		if _, err := stream.Peek(1); errors.Is(err, io.EOF) {
			return total, nil
		} else if err != nil {
			return total, err
		}
		gz, err := gzip.NewReader(stream)
		if err != nil {
			return total, err
		}
		gz.Multistream(false)
		reader := tar.NewReader(gz)
		for {
			header, err := reader.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return total, err
			}
			name := strings.TrimPrefix(header.Name, "./")
			if strings.HasPrefix(name, ".") {
				continue
			}
			name = path.Clean(name)
			if !localPath(name) {
				return total, fmt.Errorf("archive path escapes runtime: %s", name)
			}
			for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
				if files[parent].kind == tar.TypeSymlink {
					return total, fmt.Errorf("archive parent is a symlink: %s", parent)
				}
			}
			switch header.Typeflag {
			case tar.TypeReg:
				if files[name].kind == tar.TypeSymlink {
					return total, fmt.Errorf("archive writes a symlink: %s", name)
				}
				entry, err := elfEntry(reader, header.Size, header.Mode)
				if err != nil {
					return total, fmt.Errorf("reading %s: %w", name, err)
				}
				files[name] = entry
				total += header.Size
			case tar.TypeDir:
				files[name] = fileEntry{kind: tar.TypeDir}
			case tar.TypeSymlink:
				link := strings.TrimPrefix(header.Linkname, "/")
				if !path.IsAbs(header.Linkname) {
					link = path.Join(path.Dir(name), link)
				}
				link = path.Clean(link)
				if !localPath(link) {
					return total, fmt.Errorf("symlink escapes runtime: %s", name)
				}
				if _, exists := files[name]; !exists {
					files[name] = fileEntry{kind: tar.TypeSymlink, link: link}
				}
			case tar.TypeLink:
				link := path.Clean(strings.TrimPrefix(header.Linkname, "/"))
				src, exists := files[link]
				if !localPath(link) || !exists {
					return total, fmt.Errorf("hardlink target missing: %s -> %s", name, link)
				}
				if _, exists := files[name]; exists {
					return total, fmt.Errorf("hardlink destination already exists: %s", name)
				}
				files[name] = src
			}
		}
		_, err = io.Copy(io.Discard, gz)
		gz.Close()
		if err != nil {
			return total, err
		}
	}
}

func localPath(name string) bool {
	return !path.IsAbs(name) && name != ".." && !strings.HasPrefix(name, "../")
}

func resolveFile(files map[string]fileEntry, name string) (string, fileEntry) {
	for range 40 {
		entry := files[name]
		if entry.kind != tar.TypeSymlink {
			return name, entry
		}
		name = entry.link
	}
	return name, fileEntry{}
}

func verifyELF(m manifest, files map[string]fileEntry) error {
	machine := map[string]elf.Machine{"x86_64": elf.EM_X86_64, "aarch64": elf.EM_AARCH64}[m.Arch]
	if machine == elf.EM_NONE {
		return fmt.Errorf("unsupported APK architecture: %s", m.Arch)
	}
	visited := make(map[string]bool)
	var visit func(string) error
	visit = func(name string) error {
		name, entry := resolveFile(files, name)
		if visited[name] {
			return nil
		}
		if entry.machine != machine {
			return fmt.Errorf("wrong or missing ELF: %s", name)
		}
		visited[name] = true
		if entry.interp != "" && strings.TrimPrefix(entry.interp, "/") != m.Loader {
			return fmt.Errorf("unexpected ELF interpreter for %s: %s", name, entry.interp)
		}
		dirs := []string{"lib", "usr/lib"}
		for _, search := range entry.searchDirs {
			for _, dir := range strings.Split(search, ":") {
				dir = strings.NewReplacer("${ORIGIN}", path.Dir(name), "$ORIGIN", path.Dir(name)).Replace(dir)
				dirs = append(dirs, strings.TrimPrefix(dir, "/"))
			}
		}
		for _, library := range entry.needed {
			found := ""
			for _, dir := range dirs {
				candidate, resolved := resolveFile(files, path.Join(dir, library))
				if resolved.machine != elf.EM_NONE {
					found = candidate
					break
				}
			}
			if found == "" {
				return fmt.Errorf("%s needs missing library %s", name, library)
			}
			if err := visit(found); err != nil {
				return err
			}
		}
		return nil
	}
	for _, entrypoint := range []string{m.Loader, m.Node, m.Chromium} {
		if err := visit(entrypoint); err != nil {
			return err
		}
		_, entry := resolveFile(files, entrypoint)
		if entry.mode&0100 == 0 {
			return fmt.Errorf("entrypoint is not executable: %s", entrypoint)
		}
		fmt.Printf("ELF %s %s mode=%#o interpreter=%s runpath=%q direct_dependencies=%d\n", machine, entrypoint, entry.mode, entry.interp, entry.searchDirs, len(entry.needed))
	}
	fmt.Printf("Verified %d ELF files transitively from the loader and entrypoints\n", len(visited))
	return nil
}

func run() error {
	if len(os.Args) != 3 {
		return errors.New("usage: go run verify.go <manifest.json> <APK cache root>")
	}
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		return err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	files := make(map[string]fileEntry)
	var compressed, expanded int64
	for _, pkg := range m.Packages {
		file, err := os.ReadFile(filepath.Join(os.Args[2], m.Arch, path.Base(pkg.URL)))
		if err != nil {
			return err
		}
		digest := sha256.Sum256(file)
		if hex.EncodeToString(digest[:]) != pkg.SHA256 {
			return fmt.Errorf("digest mismatch: %s", pkg.Name)
		}
		compressed += int64(len(file))
		written, err := inventory(bytes.NewReader(file), files)
		if err != nil {
			return fmt.Errorf("reading %s: %w", pkg.Name, err)
		}
		expanded += written
	}
	fmt.Printf("APK %s packages=%d files=%d compressed_bytes=%d extracted_bytes=%d\n", m.Arch, len(m.Packages), len(files), compressed, expanded)
	return verifyELF(m, files)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
