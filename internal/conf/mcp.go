package conf

import (
	"fmt"
	"path/filepath"
	"time"

	"github.com/alist-org/alist/v3/cmd/flags"
)

type MCPConfig struct {
	Enabled                    bool   `json:"enabled" env:"ENABLED"`
	DocsRoot                   string `json:"docs_root" env:"DOCS_ROOT"`
	TokenHash                  string `json:"token_hash" env:"TOKEN_HASH"`
	IndexDir                   string `json:"index_dir" env:"INDEX_DIR"`
	MaxReadBytes               int64  `json:"max_read_bytes" env:"MAX_READ_BYTES"`
	DefaultReadBytes           int64  `json:"default_read_bytes" env:"DEFAULT_READ_BYTES"`
	MaxWriteBytes              int64  `json:"max_write_bytes" env:"MAX_WRITE_BYTES"`
	HistoryLimit               int    `json:"history_limit" env:"HISTORY_LIMIT"`
	ContextBudgetChars         int    `json:"context_budget_chars"`
	QueryBudgetChars           int    `json:"query_budget_chars"`
	ChunkChars                 int    `json:"chunk_chars"`
	DefaultSearchLimit         int    `json:"default_search_limit"`
	MaintenanceIntervalMinutes int    `json:"maintenance_interval_minutes"`
}

func DefaultMCPConfig() MCPConfig {
	return MCPConfig{
		IndexDir:                   filepath.Join(flags.DataDir, "docs-bleve"),
		MaxReadBytes:               1024 * 1024,
		DefaultReadBytes:           4096,
		MaxWriteBytes:              1024 * 1024,
		HistoryLimit:               50,
		ContextBudgetChars:         8000,
		QueryBudgetChars:           1600,
		ChunkChars:                 1200,
		DefaultSearchLimit:         5,
		MaintenanceIntervalMinutes: 60,
	}
}

// WithDefaults supports callers and saved settings predating the tuning fields.
func (c MCPConfig) WithDefaults() MCPConfig {
	d := DefaultMCPConfig()
	for _, pair := range [][2]*int{
		{&c.ContextBudgetChars, &d.ContextBudgetChars}, {&c.QueryBudgetChars, &d.QueryBudgetChars},
		{&c.ChunkChars, &d.ChunkChars}, {&c.DefaultSearchLimit, &d.DefaultSearchLimit},
		{&c.MaintenanceIntervalMinutes, &d.MaintenanceIntervalMinutes},
	} {
		if *pair[0] == 0 {
			*pair[0] = *pair[1]
		}
	}
	return c
}

func (c MCPConfig) ValidateTuning() error {
	for _, field := range []struct {
		name       string
		value, max int
	}{
		{"context_budget_chars", c.ContextBudgetChars, 16000},
		{"query_budget_chars", c.QueryBudgetChars, 4000},
		{"chunk_chars", c.ChunkChars, 16000},
		{"default_search_limit", c.DefaultSearchLimit, 10},
		{"maintenance_interval_minutes", c.MaintenanceIntervalMinutes, int((1<<63 - 1) / time.Minute)},
	} {
		if field.value < 1 || field.value > field.max {
			return fmt.Errorf("%s must be between 1 and %d", field.name, field.max)
		}
	}
	return nil
}
