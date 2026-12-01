package managed

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type runtimePackage struct {
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}
type runtimeManifest struct {
	Packages []runtimePackage `json:"packages"`
	Arch     string           `json:"arch"`
}

func bootstrap(ctx context.Context, manifestFile, target, cache string, progress func(string)) error {
	raw, err := os.ReadFile(manifestFile)
	if err != nil {
		return errors.New("缺少已签名的内置运行环境清单")
	}
	var manifest runtimeManifest
	if json.Unmarshal(raw, &manifest) != nil || len(manifest.Packages) == 0 || len(manifest.Packages) > 400 {
		return errors.New("运行环境清单无效")
	}
	if err = os.MkdirAll(cache, 0700); err != nil {
		return err
	}
	client := &http.Client{Timeout: 180 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || req.URL.Hostname() != "dl-cdn.alpinelinux.org" {
			return errors.New("unexpected runtime download redirect")
		}
		if len(via) > 5 {
			return errors.New("too many redirects")
		}
		return nil
	}}
	for i, p := range manifest.Packages {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		progress(fmt.Sprintf("首次初始化：下载并校验运行依赖 %d/%d", i+1, len(manifest.Packages)))
		digest, e := hex.DecodeString(p.SHA256)
		u, e2 := url.Parse(p.URL)
		if e != nil || len(digest) != 32 || e2 != nil || u.Scheme != "https" || u.Hostname() != "dl-cdn.alpinelinux.org" || !strings.HasSuffix(u.Path, ".apk") {
			return errors.New("运行环境下载清单不可信")
		}
		file := filepath.Join(cache, p.SHA256+".apk")
		valid := false
		if f, e := os.Open(file); e == nil {
			h := sha256.New()
			_, e = io.Copy(h, f)
			f.Close()
			valid = e == nil && hex.EncodeToString(h.Sum(nil)) == p.SHA256
		}
		if !valid {
			req, _ := http.NewRequestWithContext(ctx, "GET", p.URL, nil)
			res, e := client.Do(req)
			if e != nil {
				return errors.New("下载运行环境失败，请检查宿主服务器网络")
			}
			if res.StatusCode != 200 {
				res.Body.Close()
				return fmt.Errorf("运行环境下载返回 HTTP %d", res.StatusCode)
			}
			out, e := os.OpenFile(file+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
			if e != nil {
				res.Body.Close()
				return e
			}
			h := sha256.New()
			count, e := io.Copy(io.MultiWriter(out, h), io.LimitReader(res.Body, 300*1024*1024+1))
			out.Close()
			res.Body.Close()
			if e != nil || count > 300*1024*1024 || hex.EncodeToString(h.Sum(nil)) != p.SHA256 {
				return errors.New("官方运行依赖完整性校验失败")
			}
			if e = os.Rename(file+".tmp", file); e != nil {
				return e
			}
		}
		progress(fmt.Sprintf("首次初始化：解包运行依赖 %d/%d", i+1, len(manifest.Packages)))
		if err = extractAPK(file, target); err != nil {
			return fmt.Errorf("解包运行依赖 %s 失败", p.Name)
		}
	}
	return nil
}
func extractAPK(file, target string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	br := bufio.NewReader(f)
	for {
		_, e := br.Peek(1)
		if e == io.EOF {
			return nil
		}
		if e != nil {
			return e
		}
		gz, e := gzip.NewReader(br)
		if e != nil {
			return e
		}
		gz.Multistream(false)
		tr := tar.NewReader(gz)
		for {
			h, e := tr.Next()
			if e == io.EOF {
				break
			}
			if e != nil {
				gz.Close()
				return e
			}
			name := strings.TrimPrefix(h.Name, "./")
			if strings.HasPrefix(name, ".") {
				continue
			}
			clean := filepath.Clean(filepath.FromSlash(name))
			if filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
				return errors.New("invalid APK path")
			}
			dest := filepath.Join(target, clean)
			// Parent symlinks are uncommon in APK data; reject instead of following them.
			for p := filepath.Dir(dest); p != target && p != filepath.Dir(p); p = filepath.Dir(p) {
				st, e := os.Lstat(p)
				if e == nil && st.Mode()&os.ModeSymlink != 0 {
					return errors.New("APK parent symlink")
				}
			}
			switch h.Typeflag {
			case tar.TypeDir:
				if e = os.MkdirAll(dest, 0700); e != nil {
					return e
				}
			case tar.TypeReg:
				if h.Size > 350*1024*1024 {
					return errors.New("APK entry too large")
				}
				if e = os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
					return e
				}
				st, e := os.Lstat(dest)
				if e == nil && st.Mode()&os.ModeSymlink != 0 {
					return errors.New("APK writes symlink")
				}
				out, e := os.OpenFile(dest, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, (os.FileMode(h.Mode)&0700)|0600)
				if e != nil {
					return e
				}
				_, e = io.Copy(out, tr)
				ce := out.Close()
				if e != nil {
					return e
				}
				if ce != nil {
					return ce
				}
			case tar.TypeSymlink:
				link := filepath.FromSlash(h.Linkname)
				if filepath.IsAbs(link) {
					link, e = filepath.Rel(filepath.Dir(dest), filepath.Join(target, strings.TrimPrefix(h.Linkname, "/")))
					if e != nil {
						return e
					}
				}
				resolved := filepath.Clean(filepath.Join(filepath.Dir(clean), link))
				if resolved == ".." || strings.HasPrefix(resolved, ".."+string(filepath.Separator)) {
					return errors.New("APK link escapes runtime")
				}
				if e = os.MkdirAll(filepath.Dir(dest), 0700); e != nil {
					return e
				}
				if _, e = os.Lstat(dest); os.IsNotExist(e) {
					if e = os.Symlink(link, dest); e != nil {
						return e
					}
				}
			case tar.TypeLink:
				src := filepath.Join(target, filepath.FromSlash(strings.TrimPrefix(h.Linkname, "/")))
				relative, e := filepath.Rel(target, src)
				if e != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
					return errors.New("APK hardlink escapes runtime")
				}
				if e = os.Link(src, dest); e != nil {
					return e
				}
			case tar.TypeXHeader, tar.TypeXGlobalHeader:
				continue
			default:
				continue
			}
		}
		_, e = io.Copy(io.Discard, gz)
		gz.Close()
		if e != nil {
			return e
		}
	}
}
