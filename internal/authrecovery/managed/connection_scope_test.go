package managed

import (
	"os"
	"path/filepath"
	"testing"

	"iqguard/internal/authrecovery/config"
)

func TestWorkerProfilesAreIsolatedByHostAndKeyWithoutMovingLegacyFiles(t *testing.T) {
	data := t.TempDir()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey = "https://first.example.test", "first-key"
	legacy := filepath.Join(data, "jobs", "account-profiles.v1.json")
	first := filepath.Join(workerStateDir(data, c), "account-profiles.v1.json")
	for _, file := range []string{legacy, first} {
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(`[{"id":7,"email":"one@example.test","plan_type":"plus"}]`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	c.AdminBaseURL = "https://second.example.test"
	second := workerStateDir(data, c)
	c.AdminAPIKey = "second-key"
	third := workerStateDir(data, c)
	for _, directory := range []string{second, third} {
		if _, err := os.Stat(filepath.Join(directory, "account-profiles.v1.json")); !os.IsNotExist(err) {
			t.Fatalf("new connection inherited an old profile: %s %v", directory, err)
		}
	}
	if second == third || filepath.Dir(first) == second {
		t.Fatal("host and key changes must each have independent state")
	}
	if _, err := os.Stat(legacy); err != nil {
		t.Fatal("legacy task files were removed", err)
	}
}
