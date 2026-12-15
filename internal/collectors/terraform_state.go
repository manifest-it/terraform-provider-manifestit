package collectors

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// TerraformS3State reads the initialized S3 backend bucket and workspace-resolved key.
// Only bucket, key and workspace_key_prefix are read; credentials are ignored.
func TerraformS3State() (bucket, key string, err error) {
	dataDir := os.Getenv("TF_DATA_DIR")
	if dataDir == "" {
		dataDir = ".terraform"
	}
	data, err := os.ReadFile(filepath.Join(dataDir, "terraform.tfstate"))
	if err != nil {
		return "", "", fmt.Errorf("terraform backend metadata: %w", err)
	}
	var meta struct {
		Backend struct {
			Type   string `json:"type"`
			Config struct {
				Bucket             string `json:"bucket"`
				Key                string `json:"key"`
				WorkspaceKeyPrefix string `json:"workspace_key_prefix"`
			} `json:"config"`
		} `json:"backend"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return "", "", fmt.Errorf("terraform backend metadata: %w", err)
	}
	cfg := meta.Backend.Config
	if meta.Backend.Type != "s3" || cfg.Bucket == "" || cfg.Key == "" {
		return "", "", fmt.Errorf("terraform backend is %q, want s3 with bucket and key", meta.Backend.Type)
	}

	workspace := os.Getenv("TF_WORKSPACE")
	if workspace == "" {
		if b, err := os.ReadFile(filepath.Join(dataDir, "environment")); err == nil {
			workspace = strings.TrimSpace(string(b))
		}
	}
	if workspace == "" || workspace == "default" {
		return cfg.Bucket, cfg.Key, nil
	}
	prefix := cfg.WorkspaceKeyPrefix
	if prefix == "" {
		prefix = "env:"
	}
	return cfg.Bucket, prefix + "/" + workspace + "/" + cfg.Key, nil
}
