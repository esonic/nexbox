package acp

import (
	"encoding/base64"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/esonic/nexbox/agent"
	"github.com/esonic/nexbox/agent/internal/adapterutil"
)

// PromptBlocks builds the ACP prompt. Image paths stay in the text (the
// model can re-read them with its file tools) and are also attached as image
// blocks for direct vision input.
func PromptBlocks(req agent.Request, isNewSession bool) ([]interface{}, error) {
	text := agent.BuildPrompt(req.StaticContext, req.DynamicContext, req.Message, isNewSession, req.Images)
	blocks := []interface{}{map[string]interface{}{"type": "text", "text": text}}
	for _, imagePath := range req.Images {
		data, err := os.ReadFile(imagePath)
		if err != nil {
			return nil, fmt.Errorf("read attached image %s: %w", imagePath, err)
		}
		mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(imagePath)))
		if mimeType == "" {
			mimeType = http.DetectContentType(data)
		}
		blocks = append(blocks, map[string]interface{}{"type": "image", "mimeType": mimeType, "data": base64.StdEncoding.EncodeToString(data)})
	}
	return blocks, nil
}

func MCPServers(req agent.Request, nexboxURL string) []map[string]interface{} {
	servers := []map[string]interface{}{}
	http := func(name, url string, headers map[string]string) {
		servers = append(servers, map[string]interface{}{"type": "http", "name": name, "url": url, "headers": acpNamedPairs(headers)})
	}
	if nexboxURL != "" {
		http("nexbox", adapterutil.WithMCPSession(nexboxURL, req.ConversationID), nil)
	}
	if adapterutil.HasFeature(req.Features, "chrome_devtools") && req.ChromeMCPURL != "" {
		http("chrome", req.ChromeMCPURL, nil)
	}
	for _, mcp := range req.ExtraMCPServers {
		switch {
		case mcp.Type == "http" && mcp.URL != "":
			serverURL := mcp.URL
			if mcp.AppendSessionURL {
				serverURL = adapterutil.WithMCPSession(serverURL, req.ConversationID)
			}
			http(mcp.Key, serverURL, mcp.Headers)
		case mcp.Type == "stdio" && mcp.Cmd != "":
			servers = append(servers, map[string]interface{}{"name": mcp.Key, "command": mcp.Cmd, "args": append([]string{}, mcp.Args...), "env": acpNamedPairs(mcp.Env)})
		}
	}
	return servers
}

// acpNamedPairs converts a map to ACP's ordered {name, value} list.
func acpNamedPairs(values map[string]string) []map[string]string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	pairs := make([]map[string]string, 0, len(keys))
	for _, key := range keys {
		pairs = append(pairs, map[string]string{"name": key, "value": values[key]})
	}
	return pairs
}
