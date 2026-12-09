package collectors

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTerraformS3State(t *testing.T) {
	tests := []struct {
		name, backend, workspace, envFile, wantKey string
		wantErr                                    bool
	}{
		{name: "default", backend: `{"backend":{"type":"s3","config":{"bucket":"b","key":"qa/app.tfstate","access_key":"secret"}}}`, wantKey: "qa/app.tfstate"},
		{name: "env var workspace", backend: `{"backend":{"type":"s3","config":{"bucket":"b","key":"qa/app.tfstate"}}}`, workspace: "blue", wantKey: "env:/blue/qa/app.tfstate"},
		{name: "environment file with prefix", backend: `{"backend":{"type":"s3","config":{"bucket":"b","key":"app.tfstate","workspace_key_prefix":"ws"}}}`, envFile: "green\n", wantKey: "ws/green/app.tfstate"},
		{name: "not s3", backend: `{"backend":{"type":"local","config":{}}}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TF_DATA_DIR", dir)
			t.Setenv("TF_WORKSPACE", tt.workspace)
			if err := os.WriteFile(filepath.Join(dir, "terraform.tfstate"), []byte(tt.backend), 0o600); err != nil {
				t.Fatal(err)
			}
			if tt.envFile != "" {
				if err := os.WriteFile(filepath.Join(dir, "environment"), []byte(tt.envFile), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			bucket, key, err := TerraformS3State()
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error")
				}
				return
			}
			if err != nil || bucket != "b" || key != tt.wantKey {
				t.Fatalf("got %q %q %v; want b %q", bucket, key, err, tt.wantKey)
			}
		})
	}
}
