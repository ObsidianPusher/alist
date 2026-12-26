package mcp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/alist-org/alist/v3/internal/conf"
)

func TestTuningConfigDefaultsOverridesAndBounds(t *testing.T) {
	sum := sha256.Sum256([]byte("secret"))
	defaults := map[string]int{"context_budget_chars": 8000, "query_budget_chars": 1600, "chunk_chars": 1200, "default_search_limit": 5, "maintenance_interval_minutes": 60}
	for field, want := range defaults {
		t.Run(field, func(t *testing.T) {
			for _, raw := range []string{"", "2", "0", "-1", "1.5", "9223372036854775808"} {
				values := map[string]string{conf.MCPEnabled: "true", conf.MCPDocsRoot: "/docs", conf.MCPTokenHash: hex.EncodeToString(sum[:]), "mcp_" + field: raw}
				cfg, err := configFromValues(values)
				if raw != "" && raw != "2" {
					if err == nil {
						t.Errorf("accepted invalid %s=%s", field, raw)
					}
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				data, _ := json.Marshal(cfg)
				var result map[string]any
				if err := json.Unmarshal(data, &result); err != nil {
					t.Fatal(err)
				}
				expected := want
				if raw == "2" {
					expected = 2
				}
				if result[field] != float64(expected) {
					t.Errorf("%s: got %v, want %d", field, result[field], expected)
				}
			}
		})
	}
	for field, value := range map[string]string{"context_budget_chars": "16001", "query_budget_chars": "4001", "default_search_limit": "11", "maintenance_interval_minutes": "153722868"} {
		_, err := configFromValues(map[string]string{conf.MCPEnabled: "true", conf.MCPDocsRoot: "/docs", conf.MCPTokenHash: hex.EncodeToString(sum[:]), "mcp_" + field: value})
		if err == nil {
			t.Errorf("accepted excessive %s=%s", field, value)
		}
	}
}

func TestChunkSizeUsesSeparateIndexAcrossReloads(t *testing.T) {
	sum := sha256.Sum256([]byte("secret"))
	values := map[string]string{conf.MCPEnabled: "true", conf.MCPDocsRoot: "/docs", conf.MCPTokenHash: hex.EncodeToString(sum[:])}
	before, err := configFromValues(values)
	if err != nil {
		t.Fatal(err)
	}
	values["mcp_chunk_chars"] = "600"
	after, err := configFromValues(values)
	if err != nil {
		t.Fatal(err)
	}
	if before.IndexDir == after.IndexDir {
		t.Fatal("different chunk layouts must not share an index during reload")
	}
}

func TestConfigDefaultReadBytes(t *testing.T) {
	sum := sha256.Sum256([]byte("secret"))
	for _, tc := range []struct {
		name, value string
		want        int64
		invalid     bool
	}{
		{name: "legacy", want: 4096},
		{name: "configured", value: "8192", want: 8192},
		{name: "zero", value: "0", invalid: true},
		{name: "negative", value: "-1", invalid: true},
		{name: "fraction", value: "1.5", invalid: true},
		{name: "overflow", value: "9223372036854775808", invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := configFromValues(map[string]string{
				conf.MCPEnabled: "true", conf.MCPDocsRoot: "/docs", conf.MCPTokenHash: hex.EncodeToString(sum[:]),
				"mcp_default_read_bytes": tc.value,
			})
			if tc.invalid {
				if err == nil {
					t.Fatal("expected invalid default read size to be rejected")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.DefaultReadBytes != tc.want {
				t.Fatalf("unexpected default read size: %d", cfg.DefaultReadBytes)
			}
		})
	}
}

func TestConfigFromValues(t *testing.T) {
	sum := sha256.Sum256([]byte("secret"))
	cfg, err := configFromValues(map[string]string{
		conf.MCPEnabled: "true", conf.MCPDocsRoot: "/docs", conf.MCPTokenHash: hex.EncodeToString(sum[:]),
		conf.MCPMaxReadBytes: "1024", conf.MCPMaxWriteBytes: "2048", conf.MCPHistoryLimit: "2",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Enabled || cfg.DocsRoot != "/docs" || cfg.MaxReadBytes != 1024 || cfg.MaxWriteBytes != 2048 || cfg.HistoryLimit != 2 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestConfigFromValuesRejectsInvalidEnabledConfig(t *testing.T) {
	_, err := configFromValues(map[string]string{conf.MCPEnabled: "true", conf.MCPDocsRoot: "docs", conf.MCPTokenHash: "bad"})
	if err == nil {
		t.Fatal("expected invalid configuration error")
	}
}
