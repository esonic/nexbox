package acp

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

func ValidateWorkDir(workDir string) error {
	if workDir == "" {
		return nil
	}
	info, err := os.Stat(workDir)
	if err != nil {
		return fmt.Errorf("cannot access work directory %s: %w", workDir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("work directory path is not a directory: %s", workDir)
	}
	return nil
}

func RenderRawValue(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var compact interface{}
	if json.Unmarshal(raw, &compact) == nil {
		if data, err := json.Marshal(compact); err == nil {
			return string(data)
		}
	}
	return string(raw)
}

func ContentText(raw json.RawMessage) string {
	var content struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &content) != nil {
		return ""
	}
	return content.Text
}

func WithStderr(err error, stderr string) error {
	stderr = strings.TrimSpace(stderr)
	if stderr == "" {
		return err
	}
	const maxStderr = 2000
	if len(stderr) > maxStderr {
		stderr = stderr[len(stderr)-maxStderr:]
	}
	return fmt.Errorf("%w: %s", err, stderr)
}
