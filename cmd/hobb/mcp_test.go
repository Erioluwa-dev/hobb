package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestMCPSnippet(t *testing.T) {
	var out bytes.Buffer
	if err := json.NewEncoder(&out).Encode(mcpSnippet(`C:\bin\hobb.exe`)); err != nil {
		t.Fatal(err)
	}
	var got struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	fp, ok := got.MCPServers["hobb"]
	if !ok || len(got.MCPServers) != 1 || fp.Command != `C:\bin\hobb.exe` || len(fp.Args) != 1 || fp.Args[0] != "mcp" {
		t.Fatalf("snippet %+v", got)
	}
}

func TestMCPRejectsExtraArgs(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := mcpCmd([]string{"serve"}, bytes.NewReader(nil), &out, &errOut); code != 2 || out.Len() != 0 {
		t.Fatalf("exit %d, stdout %q", code, out.String())
	}
}
