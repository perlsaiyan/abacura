package mcp

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// RunStdioBridge proxies newline-delimited JSON-RPC 2.0 MCP traffic between stdio (in/out)
// and a running Abacura TUI's local Streamable HTTP MCP endpoint.
func RunStdioBridge(endpointURL, authToken string, in io.Reader, out io.Writer) error {
	if endpointURL == "" {
		endpointURL = "http://127.0.0.1:7331/mcp"
	}
	client := &http.Client{Timeout: 60 * time.Second}
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		req, err := http.NewRequest(http.MethodPost, endpointURL, bytes.NewReader([]byte(line)))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		if authToken != "" {
			req.Header.Set("Authorization", "Bearer "+authToken)
		}

		resp, err := client.Do(req)
		if err != nil {
			_, _ = fmt.Fprintf(out, `{"jsonrpc":"2.0","error":{"code":-32000,"message":%q}}`+"\n", err.Error())
			continue
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) > 0 {
			_, _ = out.Write(append(trimmed, '\n'))
		}
	}
	return scanner.Err()
}
