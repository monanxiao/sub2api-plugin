package managed

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"iqguard/internal/authrecovery/config"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func archive(t *testing.T, path string, entries map[string]string) {
	t.Helper()
	f, e := os.Create(path)
	if e != nil {
		t.Fatal(e)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range entries {
		if e = tw.WriteHeader(&tar.Header{Name: name, Mode: 0700, Size: int64(len(body))}); e != nil {
			t.Fatal(e)
		}
		if _, e = tw.Write([]byte(body)); e != nil {
			t.Fatal(e)
		}
	}
	tw.Close()
	gz.Close()
	f.Close()
}
func TestExtractRejectsTraversal(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "bad.tar.gz")
	archive(t, file, map[string]string{"../outside": "blocked"})
	if extract(file, filepath.Join(dir, "runtime")) == nil {
		t.Fatal("traversal accepted")
	}
}
func TestSupervisorLaunchesViaPipeWithoutWritingCredentials(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("native Windows supervisor fixture")
	}
	node, e := exec.LookPath("node")
	if e != nil {
		t.Skip("node unavailable")
	}
	t.Setenv("AUTHRECOVERY_TEST_NODE", node)
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "assets"), 0700)
	fixture := `let b='';process.stdin.on('data',d=>b+=d);process.stdin.on('end',()=>{const c=JSON.parse(b);if(c.admin_api_key!=='fixture-key'||c.imported_accounts[0].password!=='fixture-password')process.exit(2);console.log(JSON.stringify({ready:true,port:19876,imported:1,failed:0}));setInterval(()=>{},1000);});`
	archive(t, filepath.Join(root, "assets", "worker.tar.gz"), map[string]string{"managed.cjs": fixture})
	m := New()
	m.root = root
	m.data = filepath.Join(root, "private")
	defer m.Close()
	c := config.Default()
	c.AdminAPIKey = "fixture-key"
	c.LoginAccounts = []config.LoginAccount{{Email: "fixture@example.test", Password: "fixture-password"}}
	out, e := m.Prepare(context.Background(), c)
	if e != nil {
		t.Fatal(e)
	}
	if out.LoginWorkerURL != "http://127.0.0.1:19876" || len(out.LoginWorkerToken) != 64 {
		t.Fatal("invalid internal endpoint")
	}
	first := m.cmd.Process.Pid
	if _, e = m.Prepare(context.Background(), c); e != nil || m.cmd.Process.Pid != first {
		t.Fatal("unchanged config restarted child")
	}
	filepath.WalkDir(m.data, func(path string, d os.DirEntry, e error) error {
		if e == nil && !d.IsDir() {
			raw, _ := os.ReadFile(path)
			if string(raw) == "fixture-password" {
				t.Fatal("secret persisted")
			}
		}
		return nil
	})
	m.Close()
	if m.cmd != nil {
		t.Fatal("child survived close")
	}
}
