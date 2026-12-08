package adapterutil

import (
	"net/url"
	"strings"
	"time"
)

func HasFeature(features []string, name string) bool {
	for _, f := range features {
		if f == name {
			return true
		}
	}
	return false
}

// MapKeys returns the keys of a map[string]interface{} for logging.
func MapKeys(m map[string]interface{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// MCPToolTimeout matches the per-turn ceiling in api.dispatchUserMessage.
const MCPToolTimeout = 5 * time.Hour

func WithMCPSession(raw, session string) string {
	if session == "" {
		return raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	query := parsed.Query()
	query.Set("session", session)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

func FirstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
