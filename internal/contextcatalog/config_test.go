package contextcatalog

import (
	"os"
	"path/filepath"
	"testing"
)

func writeConfig(t *testing.T, body string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfig(t *testing.T) {
	if cfg, err := LoadConfig(""); err != nil || cfg.Enabled {
		t.Fatalf("no file must disable registration: %+v %v", cfg, err)
	}
	for name, test := range map[string]struct {
		body string
		want Config
	}{
		"registration":  {`{"schema_version":1,"catalog_dir":"/c","registration":{"mode":"client_declared"}}`, Config{Enabled: true, CatalogDir: "/c"}},
		"no version":    {`{"catalog_dir":"/c","registration":{"mode":"client_declared"}}`, Config{Enabled: true, CatalogDir: "/c"}},
		"off":           {`{"schema_version":1,"catalog_dir":"/c","registration":{"mode":"off"}}`, Config{}},
		"removed layer": {`{"schema_version":1,"catalog_dir":"/c","state_dir":"/s","registration":{"mode":"client_declared"},"maintenance":{"enabled":true,"profile":"p","interval_seconds":60},"write":{"mode":"shadow","provider":"decisions","profile":"p"},"read":{"mode":"on"},"profiles":{"p":{"model":"m"}},"egress":{"allowed_namespaces":["projects"]},"limits":{"daily_calls":1}}`, Config{Enabled: true, CatalogDir: "/c"}},
	} {
		if got, err := LoadConfig(writeConfig(t, test.body, 0o600)); err != nil || got != test.want {
			t.Fatalf("%s: got %+v, err %v", name, got, err)
		}
	}
}

func TestLoadConfigRejects(t *testing.T) {
	for name, body := range map[string]string{
		"schema":         `{"schema_version":2}`,
		"mode":           `{"schema_version":1,"registration":{"mode":"auto"}}`,
		"no catalog":     `{"schema_version":1,"registration":{"mode":"client_declared"}}`,
		"unknown field":  `{"schema_version":1,"registraton":{}}`,
		"trailing value": `{"schema_version":1} {}`,
	} {
		if _, err := LoadConfig(writeConfig(t, body, 0o600)); err == nil {
			t.Fatalf("%s was accepted", name)
		}
	}
	if _, err := LoadConfig(writeConfig(t, `{"schema_version":1}`, 0o644)); err == nil {
		t.Fatal("a file readable by others was accepted")
	}
}
